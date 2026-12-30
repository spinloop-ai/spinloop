package factory

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

var attemptPollInterval = 100 * time.Millisecond

// agentcoreAttemptChild waits on durable attempt state rather than on the
// runtime's acceptance response. It is used both for a newly accepted runtime
// invocation and for a claim recovered after a factory restart.
type agentcoreAttemptChild struct {
	record AttemptRecord
	store  AttemptStore

	// The identity is immutable for the lifetime of a watcher. A store record
	// may be refreshed while polling, but a watcher must never follow a new
	// attempt or claim into its stop path.
	attemptID string
	claimID   string

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	mu  sync.Mutex
	err error
}

func newAgentcoreAttemptChild(record AttemptRecord, store AttemptStore) *agentcoreAttemptChild {
	ctx, cancel := context.WithCancel(context.Background())
	child := &agentcoreAttemptChild{
		record: record, store: store, attemptID: record.AttemptID, claimID: record.ClaimID,
		ctx: ctx, cancel: cancel, done: make(chan struct{}),
	}
	if store == nil {
		child.setErr(errors.New("the attempt store is not configured"))
		close(child.done)
		return child
	}
	go child.run()
	return child
}

func permanentAttemptRecoveryError(err error) bool {
	return permanentAttemptRecoveryErrorForRecord(err, AttemptRecord{})
}

func permanentAttemptRecoveryErrorForRecord(err error, latest AttemptRecord) bool {
	var invalid *errInvalid
	if errors.As(err, &invalid) {
		return true
	}
	var conflict *errConflict
	if !errors.As(err, &conflict) {
		return false
	}
	message := strings.ToLower(err.Error())
	if strings.Contains(message, "identity") || strings.Contains(message, "location") ||
		strings.Contains(message, "workspace") || strings.Contains(message, "unknown") ||
		strings.Contains(message, "no longer owns") || strings.Contains(message, "ownership") ||
		strings.Contains(message, "removed") {
		return true
	}
	if latest.AttemptID != "" {
		if latest.ItemID != "" && latest.State.AttemptID != "" && latest.State.AttemptID != latest.AttemptID {
			return true
		}
		if latest.ClaimID != "" && latest.State.ClaimID != "" && latest.State.ClaimID != latest.ClaimID {
			return true
		}
	}
	return false
}

func (c *agentcoreAttemptChild) run() {
	defer close(c.done)
	for {
		record, err := c.getLatest()
		if err == nil {
			c.mu.Lock()
			if record.ClaimID != c.claimID {
				c.mu.Unlock()
				c.setErr(&errConflict{msg: fmt.Sprintf("attempt %s claim changed while it was being watched", record.AttemptID)})
				return
			}
			c.record = record
			c.mu.Unlock()
			if attemptTerminal(record) {
				c.setErr(AttemptError(record))
				return
			}
			if attemptClaimExpired(record) {
				// The runtime may have written its final transcript just before
				// disappearing. Try that durable completion before considering
				// any stale-claim policy; a transient API error is retried on the
				// next poll. An ambiguous invocation is different: expiry must
				// not fail a live remote session before StopRuntimeSession has
				// been confirmed, even when no final transcript exists.
				canFail := !attemptRemoteStopRequired(record)
				if recovery, ok := c.store.(AttemptRecoveryStore); ok {
					recoveryCtx, cancelRecovery := context.WithTimeout(c.ctx, attemptOperationTimeout)
					latest, recovered, recoveryErr := recovery.RecoverAttempt(recoveryCtx, record)
					cancelRecovery()
					if recoveryErr == nil && recovered {
						c.setErr(AttemptError(latest))
						return
					}
					if recoveryErr != nil {
						latestRead, getErr := c.getLatest()
						if getErr == nil {
							if latestRead.ClaimID != c.claimID || latestRead.ItemID != record.ItemID {
								c.setErr(&errConflict{msg: fmt.Sprintf("attempt %s identity changed during recovery", record.AttemptID)})
								return
							}
							if attemptTerminal(latestRead) {
								c.setErr(AttemptError(latestRead))
								return
							}
							if permanentAttemptRecoveryErrorForRecord(recoveryErr, latestRead) {
								c.setErr(recoveryErr)
								return
							}
						} else if permanentAttemptRecoveryError(recoveryErr) {
							c.setErr(recoveryErr)
							return
						}
						canFail = false
					}
				}
				if canFail {
					fenceCtx, cancelFence := context.WithTimeout(c.ctx, attemptOperationTimeout)
					failErr := fenceRecoveredAttempt(fenceCtx, c.store, record, errors.New("the attempt claim expired before completion"), true)
					cancelFence()
					latest, getErr := c.getLatest()
					if getErr == nil && attemptTerminal(latest) {
						c.setErr(AttemptError(latest))
						return
					}
					if failErr != nil && permanentAttemptRecoveryErrorForRecord(failErr, latest) {
						c.setErr(failErr)
						return
					}
				}
			}
		} else {
			if c.ctx.Err() != nil {
				c.abortOnShutdown()
				return
			}
			var missing *errMissing
			var conflict *errConflict
			if errors.As(err, &missing) || errors.As(err, &conflict) {
				c.setErr(err)
				return
			}
		}
		// A transient read or recovery failure leaves the durable claim
		// untouched. Retry with the same identity; never invoke a second agent.
		timer := time.NewTimer(attemptPollInterval)
		select {
		case <-c.ctx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			c.abortOnShutdown()
			return
		case <-timer.C:
		}
	}
}

func (c *agentcoreAttemptChild) getLatest() (AttemptRecord, error) {
	ctx, cancel := context.WithTimeout(c.ctx, attemptOperationTimeout)
	defer cancel()
	return c.store.GetAttempt(ctx, c.attemptID)
}

func (c *agentcoreAttemptChild) abortOnShutdown() {
	current := c.recordSnapshot()
	// The durable fence must still be attempted after either a graceful stop
	// or a hard kill. In particular, do not derive it from the watcher context
	// that Stop/Kill has just cancelled.
	abortCtx, cancel := context.WithTimeout(context.Background(), attemptOperationTimeout)
	defer cancel()
	abortErr := c.store.AbortAttempt(abortCtx, current.ItemID, c.attemptID, c.claimID)
	if abortErr != nil {
		c.setErr(fmt.Errorf("the item was stopped, but the durable abort fence failed: %w", abortErr))
	} else {
		c.setErr(errors.New("the item was stopped"))
	}
}

func (c *agentcoreAttemptChild) recordSnapshot() AttemptRecord {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.record
}

func attemptClaimExpired(record AttemptRecord) bool {
	if record.ClaimExpiresAt == "" {
		return false
	}
	expiry, err := time.Parse(time.RFC3339Nano, record.ClaimExpiresAt)
	if err != nil {
		// A malformed lease cannot be renewed by a valid heartbeat. Treat it as
		// expired so recovery fails closed instead of polling forever.
		return true
	}
	return !time.Now().Before(expiry)
}

// remoteAttemptChild adds remote termination confirmation to the durable
// watcher. Stop still fences the durable attempt locally, but WorkList cannot
// release its admission fence until the runtime session stop succeeds.
type remoteAttemptChild struct {
	*agentcoreAttemptChild
	stopRemote func(context.Context, AttemptRecord) error

	mu          sync.Mutex
	stopDone    chan struct{}
	stopRunning bool
	stopErr     error
}

func (c *remoteAttemptChild) Stop() {
	c.agentcoreAttemptChild.Stop()
	c.mu.Lock()
	if c.stopRemote == nil {
		c.stopErr = errors.New("remote runtime termination cannot be confirmed")
		if c.stopDone == nil {
			c.stopDone = make(chan struct{})
			close(c.stopDone)
		}
		c.mu.Unlock()
		return
	}
	if c.stopRunning {
		done := c.stopDone
		c.mu.Unlock()
		_ = done
		return
	}
	c.stopRunning = true
	c.stopDone = make(chan struct{})
	done := c.stopDone
	record := c.agentcoreAttemptChild.recordSnapshot()
	c.mu.Unlock()
	go func() {
		// Remote confirmation is independent of the local watcher's stop
		// context. Kill may cancel that context while the AWS stop and its
		// durable confirmation still need a bounded, live context.
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		err := c.stopRemote(ctx, record)
		c.mu.Lock()
		c.stopErr = err
		c.stopRunning = false
		close(done)
		c.mu.Unlock()
	}()
}

func (c *remoteAttemptChild) Kill() {
	// The watcher abort and remote confirmation use independent bounded
	// contexts, so a hard kill cannot cancel either operation.
	c.agentcoreAttemptChild.cancel()
	c.Stop()
}

func (c *remoteAttemptChild) WaitForStop() error {
	c.mu.Lock()
	done := c.stopDone
	c.mu.Unlock()
	if done == nil {
		return errors.New("remote runtime termination was not requested")
	}
	<-done
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stopErr
}

func (c *agentcoreAttemptChild) setErr(err error) {
	c.mu.Lock()
	c.err = err
	c.mu.Unlock()
}

func (c *agentcoreAttemptChild) Wait() error {
	<-c.done
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// Stop and Kill fence the durable attempt and end only the local wait. They do
// not assert that the remote runtime has terminated.
func (c *agentcoreAttemptChild) Stop() { c.cancel() }
func (c *agentcoreAttemptChild) Kill() { c.cancel() }
