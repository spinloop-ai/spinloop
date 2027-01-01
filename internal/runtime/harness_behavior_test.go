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
	main := readReviewScaffoldFile(t, dir, "main.ts")
	if strings.Contains(main, "randomUUID()") || !strings.Contains(main, "runtimeUUID()") {
		t.Fatal("HTTP delivery identity does not use the snapshot-safe UUID helper")
	}
	if !strings.Contains(main, "factoryApiSecretArn: z.string().optional()") {
		t.Error("invocation schema does not allow a trusted control-plane secret reference")
	}
	for _, want := range []string{"invocationTimeoutSignal(input)", "startAttempt(input", "runClaimedAttempt(input", "canonicalOutcome(agentOutcome.result, agentOutcome.transcript)"} {
		if !strings.Contains(main, want) {
			t.Errorf("runAttempt does not propagate the effective timeout: %q", want)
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
	outerFinally := strings.LastIndex(main, "async function runAttempt")
	clear := strings.Index(main[outerFinally:], "clearFactoryApiCredential(input.attemptId)")
	complete := strings.Index(main[outerFinally:], "completeAsyncTask(input.attemptId)")
	if outerFinally < 0 || clear < 0 || complete < 0 || clear > complete {
		t.Fatal("runAttempt outer finally does not clear credentials before completing the active task")
	}
}
