package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeReviewScaffold(t *testing.T) string {
	t.Helper()
	project := t.TempDir()
	if err := WriteScaffold(project, testRuntimeOptions(project)); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(project, "app", "strands")
}

func readReviewScaffoldFile(t *testing.T, dir, name string) string {
	t.Helper()
	if strings.HasSuffix(name, ".ts") {
		name = filepath.Join("src", name)
	}
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestScaffoldStagingKeyUsesFactoryPathEscape(t *testing.T) {
	dir := writeReviewScaffold(t)
	keys := readReviewScaffoldFile(t, dir, "keys.ts")
	for _, want := range []string{
		"new TextEncoder().encode(value)",
		"'-_.~'.includes(char)",
		"'$&+:=@'.includes(char)",
	} {
		if !strings.Contains(keys, want) {
			t.Errorf("keys.ts missing %q", want)
		}
	}
	for _, want := range []string{
		"pathEscape(input.itemId!)",
		"pathEscape(input.attemptId)",
		"pathEscape(input.claim)",
	} {
		if !strings.Contains(keys, want) {
			t.Errorf("keys.ts missing %q", want)
		}
	}
	workspace := readReviewScaffoldFile(t, dir, "workspace.ts")
	if strings.Contains(workspace, "encodeURIComponent") {
		t.Error("workspace still uses a different URI-component encoder for staging keys")
	}
	completion := readReviewScaffoldFile(t, dir, "completion.ts")
	if !strings.Contains(completion, "'attempts/' + pathEscape(input.attemptId) + '/transcript.json'") {
		t.Error("attempt log key does not use the factory path escaper")
	}
}

func TestScaffoldStagingIntentPrecedesAmbiguousUploadAndFinalTranscript(t *testing.T) {
	dir := writeReviewScaffold(t)
	main := readReviewScaffoldFile(t, dir, "main.ts")
	for _, want := range []string{
		"stagingWorkspaceLocation(input)",
		"writeAttemptLog(stagedInput, 'staged'",
		"workspace.sync(sessionSignal, async () =>",
		"isAmbiguousWorkspaceUpload(error)",
		"preserveStagedIntent(stagedInput, outcome, deliverySignal())",
		"writeAttemptLog(committedInput, 'staged'",
		"writeAttemptLog(committedInput, 'succeeded'",
	} {
		if !strings.Contains(main, want) {
			t.Errorf("main.ts missing %q", want)
		}
	}
	preUpload := strings.Index(main, "writeAttemptLog(stagedInput, 'staged'")
	upload := strings.Index(main, "stagedWorkspaceLocation = await workspace.sync(sessionSignal, async () =>")
	postUpload := strings.Index(main, "writeAttemptLog(committedInput, 'staged'")
	final := strings.Index(main, "writeAttemptLog(committedInput, 'succeeded'")
	if preUpload < 0 || upload < 0 || postUpload < 0 || final < 0 || !(upload < preUpload && preUpload < postUpload && postUpload < final) {
		t.Fatalf("staging intent/final transcript order is not durable: %d %d %d %d", preUpload, upload, postUpload, final)
	}
}

func TestScaffoldFailureDeliveryAndHeartbeatAreBoundedAndVisible(t *testing.T) {
	dir := writeReviewScaffold(t)
	main := readReviewScaffoldFile(t, dir, "main.ts")
	for _, want := range []string{
		"const deliverySignal = () => AbortSignal.timeout(240_000)",
		"parentSignal && !parentSignal.aborted",
		"await failAttempt(input, error, credential, deliverySignal())",
		"heartbeatFailure = error",
		"sessionController.abort(error)",
		"await fail(heartbeatFailure ?? error)",
	} {
		if !strings.Contains(main, want) {
			t.Errorf("main.ts missing %q", want)
		}
	}
	if strings.Contains(main, "heartbeat().catch(() => undefined)") {
		t.Error("heartbeat failures are silently discarded")
	}
	completion := readReviewScaffoldFile(t, dir, "completion.ts")
	for _, want := range []string{
		"await sleep(Math.min(backoff, remaining), operationSignal)",
		"withinSignal(response.json(), operationSignal)",
		"withinSignal(response.text(), operationSignal)",
	} {
		if !strings.Contains(completion, want) {
			t.Errorf("completion.ts missing %q", want)
		}
	}
}

func TestScaffoldWorkspaceRejectsLinksWithNoFollowOperations(t *testing.T) {
	dir := writeReviewScaffold(t)
	workspace := readReviewScaffoldFile(t, dir, "workspace.ts")
	for _, want := range []string{
		"lstatNoFollow",
		"constants.O_NOFOLLOW",
		"info.isSymbolicLink()",
		"type === 'Link'",
		"follow: false",
		"unlink: true",
		"assertNoLinks(dir, parentSignal)",
	} {
		if !strings.Contains(workspace, want) {
			t.Errorf("workspace.ts missing %q", want)
		}
	}
}
