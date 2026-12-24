package factory

import (
	"context"
	"errors"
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

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	mu  sync.Mutex
	err error
}

func newAgentcoreAttemptChild(record AttemptRecord, store AttemptStore) *agentcoreAttemptChild {
	ctx, cancel := context.WithCancel(context.Background())
	child := &agentcoreAttemptChild{
		record: record, store: store, ctx: ctx, cancel: cancel, done: make(chan struct{}),
	}
	if store == nil {
		child.setErr(errors.New("the attempt store is not configured"))
		close(child.done)
		return child
	}
	go child.run()
	return child
}

func (c *agentcoreAttemptChild) run() {
	defer close(c.done)
	for {
		record, err := c.store.GetAttempt(c.ctx, c.record.AttemptID)
		if err == nil {
			c.record = record
			if IsAttemptTerminal(record.Status) {
				c.setErr(AttemptError(record))
				return
			}
			if attemptClaimExpired(record) {
				// The runtime may have written its final transcript just before
				// disappearing. Try that durable completion before failing the
				// claim; a transient API error is retried on the next poll.
				canFail := true
				if recovery, ok := c.store.(AttemptRecoveryStore); ok {
					latest, recovered, recoveryErr := recovery.RecoverAttempt(context.Background(), record)
					if recoveryErr == nil && recovered {
						c.setErr(AttemptError(latest))
						return
					}
					if recoveryErr != nil {
						canFail = false
					}
				}
				if canFail {
					fencer, ok := c.store.(AttemptFencer)
					if !ok {
						c.setErr(errors.New("the attempt claim expired and the store cannot fence it"))
						return
					}
					if failErr := fencer.FailAttempt(context.Background(), record.AttemptID, record.ClaimID, errors.New("the attempt claim expired before completion")); failErr == nil {
						latest, getErr := c.store.GetAttempt(context.Background(), record.AttemptID)
						if getErr == nil {
							c.setErr(AttemptError(latest))
							return
						}
					} else if latest, getErr := c.store.GetAttempt(context.Background(), record.AttemptID); getErr == nil && IsAttemptTerminal(latest.Status) {
						c.setErr(AttemptError(latest))
						return
					}
				}
			}
		} else {
			if c.ctx.Err() != nil {
				c.setErr(c.ctx.Err())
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
			abortCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = c.store.AbortAttempt(abortCtx, c.record.ItemID, c.record.AttemptID, c.record.ClaimID)
			cancel()
			c.setErr(errors.New("the item was stopped"))
			return
		case <-timer.C:
		}
	}
}

func attemptClaimExpired(record AttemptRecord) bool {
	if record.ClaimExpiresAt == "" {
		return false
	}
	expiry, err := time.Parse(time.RFC3339Nano, record.ClaimExpiresAt)
	return err == nil && !time.Now().Before(expiry)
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
