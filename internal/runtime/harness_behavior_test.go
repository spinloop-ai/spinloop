package runtime

import (
	"strings"
	"testing"
)

func TestGeneratedScaffoldUsesSnapshotSafeUUIDAndOuterCacheCleanup(t *testing.T) {
	dir := writeReviewScaffold(t)
	invocation := readReviewScaffoldFile(t, dir, "invocation.ts")
	if !strings.Contains(invocation, "randomUUID({ disableEntropyCache: true })") {
		t.Fatal("generated UUID helper does not disable the Runtime V2 entropy cache")
	}
	server := readReviewScaffoldFile(t, dir, "infrastructure/http/server.ts")
	if strings.Contains(server, "randomUUID()") || !strings.Contains(server, "runtimeUUID()") {
		t.Fatal("HTTP delivery identity does not use the snapshot-safe UUID helper")
	}
	schema := readReviewScaffoldFile(t, dir, "infrastructure/http/invocation-schema.ts")
	if !strings.Contains(schema, "factoryApiSecretArn: z.string().optional()") {
		t.Error("invocation schema does not allow a trusted control-plane secret reference")
	}
	execution := readReviewScaffoldFile(t, dir, "application/attempt-execution.ts")
	for _, want := range []string{"this.ports.policy.invocationSignal(input)", "this.ports.factory.start(input, invocationSignal)", "this.runClaimedAttempt(input", "this.ports.policy.canonicalOutcome(agentOutcome.result, agentOutcome.transcript)"} {
		if !strings.Contains(execution, want) {
			t.Errorf("attempt execution does not propagate the effective timeout: %q", want)
		}
	}
	agent := readReviewScaffoldFile(t, dir, "agent.ts")
	if !strings.Contains(agent, "AbortSignal.any([parentSignal, timeoutSignal])") {
		t.Error("agent-loop timeout is not combined with the session signal")
	}
	completion := readReviewScaffoldFile(t, dir, "completion.ts")
	if strings.Contains(completion, "randomUUID()") || !strings.Contains(completion, "runtimeUUID()") {
		t.Fatal("start idempotency identity does not use the snapshot-safe UUID helper")
	}
	for _, want := range []string{"'idempotency-key': completionIdempotencyKey(input)", "input.attemptId + ':completion:' + input.claim"} {
		if !strings.Contains(completion, want) {
			t.Errorf("completion idempotency key is not attempt/claim scoped: %q", want)
		}
	}
	outerFinally := strings.LastIndex(execution, "async execute(input")
	if outerFinally < 0 {
		t.Fatal("attempt execution entrypoint is missing")
	}
	clear := strings.Index(execution[outerFinally:], "this.ports.factory.clearCredential(input.attemptId)")
	complete := strings.Index(execution[outerFinally:], "this.activeAttempts.complete(input.attemptId)")
	if clear < 0 || complete < 0 || clear > complete {
		t.Fatal("attempt execution outer finally does not clear credentials before completing the active task")
	}
}
