package factory

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/aws/aws-lambda-go/lambda"
)

const (
	// HostedRecoveryLambdaEnvVar selects the internal, IAM-invoked recovery
	// entrypoint. It is deliberately separate from the public Function URL
	// adapter, whose bearer-token surface remains unchanged.
	HostedRecoveryLambdaEnvVar = "SPINLOOP_FACTORY_RECOVERY_LAMBDA"
	// HostedRecoveryFunctionARNEnv tells the dispatcher which exact factory
	// recovery function may be invoked. The dispatcher has no S3 or secret-read
	// permission; this function uses the factory API role instead.
	HostedRecoveryFunctionARNEnv = "SPINLOOP_FACTORY_RECOVERY_FUNCTION_ARN"
)

// HostedRecoveryEvent is the complete internal recovery input. It contains
// identity and an optimistic revision only; no evidence or credential is
// accepted from the dispatcher.
type HostedRecoveryEvent struct {
	AttemptID        string `json:"attemptId"`
	ClaimID          string `json:"claimId"`
	ExpectedRevision int64  `json:"expectedRevision,omitempty"`
}

// HostedRecoveryResult is a non-secret durable outcome. Terminal is true only
// when no exact-session stop remains pending.
type HostedRecoveryResult struct {
	AttemptID string `json:"attemptId"`
	ClaimID   string `json:"claimId"`
	Revision  int64  `json:"revision"`
	Status    string `json:"status"`
	Recovered bool   `json:"recovered"`
	Terminal  bool   `json:"terminal"`
}

type HostedRecoveryHandler func(context.Context, json.RawMessage) (HostedRecoveryResult, error)

// ParseHostedRecoveryEvent strictly validates the internal event shape. The
// current row is always read again by the factory; these fields are fences,
// not a substitute for durable state.
func ParseHostedRecoveryEvent(raw json.RawMessage) (HostedRecoveryEvent, error) {
	var event HostedRecoveryEvent
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&event); err != nil {
		return HostedRecoveryEvent{}, fmt.Errorf("parsing the factory recovery event: %v", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return HostedRecoveryEvent{}, fmt.Errorf("parsing the factory recovery event: trailing JSON")
	}
	id, ok := normalizeAgentcoreAttemptID(event.AttemptID)
	if !ok {
		return HostedRecoveryEvent{}, fmt.Errorf("the factory recovery event has an invalid attempt id")
	}
	event.AttemptID = id
	if event.ClaimID == "" || len(event.ClaimID) > 256 || strings.TrimSpace(event.ClaimID) != event.ClaimID || strings.ContainsAny(event.ClaimID, "\r\n\t") {
		return HostedRecoveryEvent{}, fmt.Errorf("the factory recovery event has an invalid claim identity")
	}
	if event.ExpectedRevision < 0 {
		return HostedRecoveryEvent{}, fmt.Errorf("the factory recovery event has a negative revision")
	}
	return event, nil
}

// RecoverHostedAttempt is the factory-side recovery boundary. It reads the
// current row, applies the observed claim/revision fence, uses the existing
// final-transcript recovery, and then performs the same hosted workflow replay
// as ordinary completion. A pending remote stop is never acknowledged.
func (s *DynamoDurableState) RecoverHostedAttempt(ctx context.Context, event HostedRecoveryEvent) (AttemptRecord, bool, error) {
	if s == nil || s.attempts == nil {
		return AttemptRecord{}, false, fmt.Errorf("the durable factory state has no asynchronous attempt store")
	}
	record, err := s.attempts.GetAttempt(ctx, event.AttemptID)
	if err != nil {
		return AttemptRecord{}, false, err
	}
	if event.ClaimID != "" && record.ClaimID != event.ClaimID {
		return record, false, &errConflict{msg: fmt.Sprintf("attempt %s claim changed before recovery", event.AttemptID)}
	}
	if event.ExpectedRevision != 0 && record.Revision != event.ExpectedRevision {
		return record, false, &errConflict{msg: fmt.Sprintf("attempt %s revision changed before recovery", event.AttemptID)}
	}
	if attemptRemoteStopPending(record) {
		return record, false, &errConflict{msg: fmt.Sprintf("attempt %s is waiting for exact-session stop confirmation", event.AttemptID)}
	}
	if IsAttemptTerminal(record.Status) {
		return s.finishRecoveredHostedAttempt(ctx, record, false)
	}
	latest, recovered, err := s.attempts.RecoverAttempt(ctx, record)
	if err != nil {
		return latest, false, err
	}
	return s.finishRecoveredHostedAttempt(ctx, latest, recovered)
}

// finishRecoveredHostedAttempt proves terminal workflow replay before the
// recovery response is acknowledged. In particular, a lost response after the
// next attempt was admitted must not create a sibling or hide a replacement.
func (s *DynamoDurableState) finishRecoveredHostedAttempt(ctx context.Context, record AttemptRecord, recovered bool) (AttemptRecord, bool, error) {
	if (record.Status == AttemptStatusDone || record.Status == AttemptStatusFailed) && record.Completion == nil {
		return record, false, &errConflict{msg: fmt.Sprintf("attempt %s has no recorded completion for authenticated recovery", record.AttemptID)}
	}
	if record.Status == AttemptStatusDone && record.Completion != nil && s.dispatch == DispatchAgentcore {
		credential, _, credentialVersion, err := s.attempts.credentialForAttempt(ctx, record.AttemptID, record.CredentialHash, record.CredentialRef, record.CredentialVersion)
		if err != nil {
			return record, false, err
		}
		if record.CredentialVersion == "" && credentialVersion != "" {
			if err := s.attempts.backfillAttemptCredentialVersion(ctx, record, credentialVersion); err != nil {
				return record, false, fmt.Errorf("backfilling the attempt credential version during recovery: %v", err)
			}
			record.CredentialVersion = credentialVersion
		}
		key := expectedAttemptCompletionKey(record.AttemptID, record.ClaimID)
		replay, replayed, err := s.replayHostedCompletion(ctx, record.AttemptID, credential, *record.Completion, key, true)
		if err != nil {
			return record, false, err
		}
		if !replayed {
			return record, false, &errConflict{msg: fmt.Sprintf("attempt %s terminal recovery could not prove its workflow admission", record.AttemptID)}
		}
		return replay, true, nil
	}
	if IsAttemptTerminal(record.Status) && record.Status != AttemptStatusDone {
		replaced, err := s.attempts.replacementAttemptExists(ctx, record)
		if err != nil {
			return record, false, err
		}
		if replaced {
			return record, false, &errConflict{msg: fmt.Sprintf("attempt %s was replaced before recovery", record.AttemptID)}
		}
	}
	return record, recovered, nil
}

// NewHostedRecoveryHandlerFromEnvironment constructs the internal Lambda
// handler. It reuses the hosted environment's secret and S3 permissions but
// opens a separate evidence-enabled state without seeding new backlog items.
func NewHostedRecoveryHandlerFromEnvironment() (HostedRecoveryHandler, error) {
	httpHandler, err := NewHostedHandlerFromEnvironment()
	if err != nil {
		return nil, err
	}
	h, ok := httpHandler.(*HostedHandler)
	if !ok {
		return nil, fmt.Errorf("the hosted factory recovery handler is not configured")
	}
	return func(ctx context.Context, raw json.RawMessage) (HostedRecoveryResult, error) {
		event, err := ParseHostedRecoveryEvent(raw)
		if err != nil {
			return HostedRecoveryResult{}, err
		}
		state, err := h.recoveryStateForRequest(ctx)
		if err != nil {
			return HostedRecoveryResult{}, err
		}
		durable, ok := state.(*DynamoDurableState)
		if !ok {
			return HostedRecoveryResult{}, fmt.Errorf("the hosted factory recovery state does not support durable attempts")
		}
		record, recovered, err := durable.RecoverHostedAttempt(ctx, event)
		if err != nil {
			return HostedRecoveryResult{}, err
		}
		return HostedRecoveryResult{
			AttemptID: record.AttemptID, ClaimID: record.ClaimID, Revision: record.Revision,
			Status: record.Status, Recovered: recovered,
			Terminal: IsAttemptTerminal(record.Status) && !attemptRemoteStopPending(record),
		}, nil
	}, nil
}

// RunHostedRecoveryFromEnvironment serves only direct Lambda invokes. It does
// not start a listener, Function URL adapter, foreground work list or child
// process.
func RunHostedRecoveryFromEnvironment() error {
	handler, err := NewHostedRecoveryHandlerFromEnvironment()
	if err != nil {
		return err
	}
	lambda.Start(handler)
	return nil
}
