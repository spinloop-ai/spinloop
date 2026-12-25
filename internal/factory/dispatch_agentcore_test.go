package factory

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/bedrockagentcore"
	"github.com/spinloop-ai/spinloop/internal/harness"
)

func testCustomAgentcoreLauncher(t *testing.T) (*agentcoreLauncher, *MemoryAttemptStore) {
	t.Helper()
	h, ok := harness.Lookup("strands")
	if !ok {
		t.Fatal("strands should be registered")
	}
	store := NewMemoryAttemptStore()
	launcher := NewAgentcoreLauncher(h, "http://gateway:4000", "token", t.TempDir(), "strands", false).
		WithAttemptStore(store).WithFactoryAPIURL("http://factory.test")
	launcher.contractVersion = 1
	launcher.resolve = func(context.Context) (string, string, error) {
		return "arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc", "us-east-1", nil
	}
	return launcher, store
}

func beginTestAttempt(t *testing.T, store *MemoryAttemptStore, item Item) Attempt {
	t.Helper()
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{
		Item: item, Launch: item, SessionID: "ses_test", FactoryAPIURL: "http://factory.test", LogKey: item.ID + ".log",
	})
	if err != nil {
		t.Fatal(err)
	}
	return attempt
}

func TestAgentcoreDeploymentMetadataResolvesRuntimeV2(t *testing.T) {
	project := t.TempDir()
	if err := os.MkdirAll(filepath.Join(project, "agentcore"), 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"scaffoldContractVersion":1,"runtime":"strands","runtimeArn":"arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc","region":"us-east-1","state":"deployed"}`
	if err := os.WriteFile(filepath.Join(project, "agentcore", "spinloop-runtime.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	deployment, err := readAgentcoreDeployment(project, "strands")
	if err != nil {
		t.Fatal(err)
	}
	if deployment.RuntimeARN == "" || deployment.Region != "us-east-1" {
		t.Fatalf("deployment = %+v", deployment)
	}
	if _, err := readAgentcoreDeployment(project, "other"); err == nil || !strings.Contains(err.Error(), "other") {
		t.Fatalf("wrong runtime was not refused: %v", err)
	}
}

func TestAgentcoreDeploymentRejectsCallerAccountMismatch(t *testing.T) {
	project := t.TempDir()
	if err := os.MkdirAll(filepath.Join(project, "agentcore"), 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"scaffoldContractVersion":1,"runtime":"strands","runtimeArn":"arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc","region":"us-east-1","account":"123456789012","factoryApiSecretArn":"arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop/runtime/strands/factory-api-abc123","state":"deployed"}`
	if err := os.WriteFile(filepath.Join(project, "agentcore", "spinloop-runtime.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	h, ok := harness.Lookup("strands")
	if !ok {
		t.Fatal("strands should be registered")
	}
	launcher := NewAgentcoreLauncher(h, "http://gateway:4000", "token", project, "strands", false)
	original := agentcoreCallerAccountFn
	t.Cleanup(func() { agentcoreCallerAccountFn = original })
	agentcoreCallerAccountFn = func(context.Context, aws.Config) (string, error) { return "999999999999", nil }
	if _, _, err := launcher.resolveDeployment(context.Background()); err == nil || !strings.Contains(err.Error(), "AWS caller is account 999999999999") {
		t.Fatalf("caller account mismatch error = %v", err)
	}
}

func TestAgentcoreDeploymentMetadataRequiresCustomRuntime(t *testing.T) {
	if err := CheckAgentcoreDeployment(t.TempDir()); err == nil || !strings.Contains(err.Error(), "spinloop runtime deploy") {
		t.Fatalf("missing deployment error = %v", err)
	}
}

func TestAgentcoreLaunchAttemptCommitsClaimBeforeInvoke(t *testing.T) {
	launcher, store := testCustomAgentcoreLauncher(t)
	item := Item{ID: "a", Instructions: "do the work", Dir: t.TempDir()}
	attempt := beginTestAttempt(t, store, item)
	launcher.invoke = func(_ context.Context, inv agentcoreRuntimeInvocation) (agentcoreRuntimeAcceptance, error) {
		var payload agentcoreRuntimeInput
		if err := json.Unmarshal(inv.payload, &payload); err != nil {
			t.Fatal(err)
		}
		record, err := store.GetAttempt(context.Background(), payload.AttemptID)
		if err != nil {
			t.Fatalf("attempt was not durable before invoke: %v", err)
		}
		if record.Status != AttemptStatusActive || record.ClaimID != payload.Claim || record.CredentialHash == "" {
			t.Fatalf("attempt was not claimed before invoke: %+v", record)
		}
		if payload.FactoryAPISecretArn != attempt.CredentialRef || payload.FactoryAPIURL != "http://factory.test" || payload.Prompt != item.Instructions {
			t.Fatalf("payload = %+v", payload)
		}
		if strings.Contains(string(inv.payload), attempt.Credential) {
			t.Fatal("raw attempt credential appeared in the invocation payload")
		}
		return agentcoreRuntimeAcceptance{StatusCode: 202}, nil
	}
	child, sessionID, err := launcher.LaunchAttempt(item, filepath.Join(t.TempDir(), "a.log"), attempt)
	if err != nil {
		t.Fatal(err)
	}
	if sessionID != attempt.SessionID {
		t.Fatalf("session = %q, want %q", sessionID, attempt.SessionID)
	}
	if _, err := store.CompleteAttempt(context.Background(), attempt.AttemptID, attempt.Credential, AttemptCompletion{
		ClaimID: attempt.ClaimID, Status: "succeeded", Result: "done", LogLocation: "s3://logs/a.log",
	}); err != nil {
		t.Fatal(err)
	}
	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}
}

func TestAgentcoreLaunchAttemptWaitsForDurableCompletion(t *testing.T) {
	launcher, store := testCustomAgentcoreLauncher(t)
	launcher.invoke = func(context.Context, agentcoreRuntimeInvocation) (agentcoreRuntimeAcceptance, error) {
		return agentcoreRuntimeAcceptance{StatusCode: 202}, nil
	}
	item := Item{ID: "a", Instructions: "do the work", Dir: t.TempDir()}
	attempt := beginTestAttempt(t, store, item)
	child, _, err := launcher.LaunchAttempt(item, filepath.Join(t.TempDir(), "a.log"), attempt)
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { result <- child.Wait() }()
	select {
	case err := <-result:
		t.Fatalf("acceptance was treated as completion: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	store.PutAttemptLog(attempt.AttemptID, attempt.LogKey, "runtime transcript\n")
	if _, err := store.CompleteAttempt(context.Background(), attempt.AttemptID, attempt.Credential, AttemptCompletion{
		ClaimID: attempt.ClaimID, Status: "succeeded", Result: "answer", LogLocation: "s3://logs/attempts/a/transcript.json",
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("Wait: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("child did not observe durable completion")
	}
}

func TestAgentcoreLaunchAttemptReplayWatchesWithoutInvokingAgain(t *testing.T) {
	launcher, store := testCustomAgentcoreLauncher(t)
	item := Item{ID: "a", Instructions: "do", Dir: t.TempDir()}
	req := AttemptRequest{
		Item: item, Launch: item, SessionID: "ses_replay", FactoryAPIURL: "http://factory.test", LogKey: item.ID + ".log",
	}
	first, err := store.BeginAttempt(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.MarkAttemptInvoking(context.Background(), first.AttemptID, first.ClaimID); err != nil {
		t.Fatal(err)
	}
	replayed, err := store.BeginAttempt(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !replayed.Reused {
		t.Fatal("the repeated admission was not marked as a replay")
	}
	launcher.invoke = func(context.Context, agentcoreRuntimeInvocation) (agentcoreRuntimeAcceptance, error) {
		t.Fatal("a replay invoked the runtime a second time")
		return agentcoreRuntimeAcceptance{}, nil
	}
	child, _, err := launcher.LaunchAttempt(item, filepath.Join(t.TempDir(), "a.log"), replayed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CompleteAttempt(context.Background(), replayed.AttemptID, replayed.Credential, AttemptCompletion{
		ClaimID: replayed.ClaimID, Status: "done", Result: "finished",
	}); err != nil {
		t.Fatal(err)
	}
	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}
}

func TestAgentcoreLaunchAttemptStaleClaimDoesNotInvokeAfterCompletion(t *testing.T) {
	launcher, store := testCustomAgentcoreLauncher(t)
	item := Item{ID: "a", Instructions: "do", Dir: t.TempDir()}
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item, SessionID: "ses_stale"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CompleteAttempt(context.Background(), attempt.AttemptID, attempt.Credential, AttemptCompletion{
		ClaimID: attempt.ClaimID, Status: "done", Result: "finished",
	}); err != nil {
		t.Fatal(err)
	}
	launcher.invoke = func(context.Context, agentcoreRuntimeInvocation) (agentcoreRuntimeAcceptance, error) {
		t.Fatal("a stale claimed snapshot invoked after completion")
		return agentcoreRuntimeAcceptance{}, nil
	}
	child, _, err := launcher.LaunchAttempt(item, filepath.Join(t.TempDir(), "stale.log"), attempt)
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}
}

type failingInvocationClaimStore struct {
	*MemoryAttemptStore
	err error
}

func (s *failingInvocationClaimStore) TryMarkAttemptInvoking(context.Context, string, string) (bool, error) {
	return false, s.err
}

func TestAgentcoreLaunchAttemptClaimErrorDoesNotSilentlyWatch(t *testing.T) {
	launcher, base := testCustomAgentcoreLauncher(t)
	attempts := &failingInvocationClaimStore{MemoryAttemptStore: base, err: errors.New("injected claim transaction failure")}
	launcher.WithAttemptStore(attempts)
	item := Item{ID: "a", Instructions: "do", Dir: t.TempDir()}
	attempt, err := base.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item, SessionID: "ses_claim_error"})
	if err != nil {
		t.Fatal(err)
	}
	launcher.invoke = func(context.Context, agentcoreRuntimeInvocation) (agentcoreRuntimeAcceptance, error) {
		t.Fatal("an invocation-claim error invoked the runtime")
		return agentcoreRuntimeAcceptance{}, nil
	}
	child, _, err := launcher.LaunchAttempt(item, filepath.Join(t.TempDir(), "claim-error.log"), attempt)
	if err == nil || child != nil {
		t.Fatalf("claim error became a silent watch: child=%v err=%v", child, err)
	}
	record, getErr := base.GetAttempt(context.Background(), attempt.AttemptID)
	if getErr != nil || record.Status != AttemptStatusFailed {
		t.Fatalf("pre-invocation claim error was not fenced: %+v, %v", record, getErr)
	}
}

func TestAgentcoreLaunchAttemptConcurrentClaimInvokesOnce(t *testing.T) {
	launcher, store := testCustomAgentcoreLauncher(t)
	item := Item{ID: "a", Instructions: "do", Dir: t.TempDir()}
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{
		Item: item, Launch: item, SessionID: "ses_race", FactoryAPIURL: "http://factory.test",
	})
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	launcher.invoke = func(context.Context, agentcoreRuntimeInvocation) (agentcoreRuntimeAcceptance, error) {
		calls.Add(1)
		started <- struct{}{}
		<-release
		return agentcoreRuntimeAcceptance{StatusCode: 202}, nil
	}
	type launchResult struct {
		child Child
		err   error
	}
	first := make(chan launchResult, 1)
	go func() {
		child, _, err := launcher.LaunchAttempt(item, filepath.Join(t.TempDir(), "first.log"), attempt)
		first <- launchResult{child: child, err: err}
	}()
	<-started
	secondChild, _, err := launcher.LaunchAttempt(item, filepath.Join(t.TempDir(), "second.log"), attempt)
	if err != nil {
		t.Fatal(err)
	}
	close(release)
	firstResult := <-first
	if firstResult.err != nil {
		t.Fatal(firstResult.err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("runtime invocations = %d, want 1", got)
	}
	if _, err := store.CompleteAttempt(context.Background(), attempt.AttemptID, attempt.Credential, AttemptCompletion{
		ClaimID: attempt.ClaimID, Status: "done", Result: "finished",
	}); err != nil {
		t.Fatal(err)
	}
	for _, child := range []Child{firstResult.child, secondChild} {
		done := make(chan error, 1)
		go func() { done <- child.Wait() }()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(time.Second):
			t.Fatal("watch did not observe completion")
		}
	}
}

func TestAgentcoreInvokeFailureLeavesRecoverableAttempt(t *testing.T) {
	launcher, store := testCustomAgentcoreLauncher(t)
	launcher.invoke = func(context.Context, agentcoreRuntimeInvocation) (agentcoreRuntimeAcceptance, error) {
		return agentcoreRuntimeAcceptance{}, errors.New("data plane refused")
	}
	item := Item{ID: "a", Instructions: "do", Dir: t.TempDir()}
	_, _, err := launcher.Launch(item, filepath.Join(t.TempDir(), "a.log"))
	if err != nil {
		t.Fatalf("an ambiguous invoke response must remain recoverable: %v", err)
	}
	records, err := store.ActiveAttempts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || records[0].InvocationState != AttemptInvocationInvoking {
		t.Fatalf("ambiguous invocation was not left recoverable: %+v", records)
	}
	if err := store.FailAttempt(context.Background(), records[0].AttemptID, records[0].ClaimID, errors.New("recovery failed the unconfirmed invocation")); err != nil {
		t.Fatal(err)
	}
	records, err = store.ActiveAttempts(context.Background())
	if err != nil || len(records) != 0 {
		t.Fatalf("fenced invocation remained active: %+v, %v", records, err)
	}
}

func TestRemoteAttemptChildStopConfirmationCanRetry(t *testing.T) {
	_, store := testCustomAgentcoreLauncher(t)
	item := Item{ID: "a", Instructions: "do", Dir: t.TempDir()}
	attempt, err := store.BeginAttempt(context.Background(), AttemptRequest{Item: item, Launch: item, SessionID: "ses_stop"})
	if err != nil {
		t.Fatal(err)
	}
	remote := &remoteAttemptChild{agentcoreAttemptChild: newAgentcoreAttemptChild(attempt.AttemptRecord, store)}
	remote.stopRemote = func(context.Context, AttemptRecord) error { return errors.New("stop refused") }
	remote.Stop()
	if err := remote.WaitForStop(); err == nil || !strings.Contains(err.Error(), "stop refused") {
		t.Fatalf("failed remote stop = %v", err)
	}
	remote.stopRemote = func(context.Context, AttemptRecord) error { return nil }
	remote.Stop()
	if err := remote.WaitForStop(); err != nil {
		t.Fatalf("confirmed remote stop = %v", err)
	}
	_ = remote.Wait()
}

type fakeAgentcoreStopClient struct {
	output *bedrockagentcore.StopRuntimeSessionOutput
	input  *bedrockagentcore.StopRuntimeSessionInput
	err    error
}

func (f *fakeAgentcoreStopClient) StopRuntimeSession(_ context.Context, input *bedrockagentcore.StopRuntimeSessionInput, _ ...func(*bedrockagentcore.Options)) (*bedrockagentcore.StopRuntimeSessionOutput, error) {
	f.input = input
	return f.output, f.err
}

func TestAgentcoreStopTokenAndConfirmationContract(t *testing.T) {
	token := agentcoreStopClientToken("att_abc:123", "clm_def:456")
	if token != agentcoreStopClientToken("att_abc:123", "clm_def:456") || token == agentcoreStopClientToken("att_abc:123", "clm_other") {
		t.Fatal("stop token is not stable and attempt/claim specific")
	}
	for _, r := range token {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
			t.Fatalf("stop token contains invalid character %q", r)
		}
	}
	inv := agentcoreRuntimeStopInvocation{arn: "arn", sessionID: "session-a", clientToken: token}
	for _, test := range []struct {
		name string
		out  *bedrockagentcore.StopRuntimeSessionOutput
	}{
		{name: "nil response"},
		{name: "non-200", out: &bedrockagentcore.StopRuntimeSessionOutput{StatusCode: aws.Int32(202), RuntimeSessionId: aws.String("session-a")}},
		{name: "missing session", out: &bedrockagentcore.StopRuntimeSessionOutput{StatusCode: aws.Int32(200)}},
		{name: "wrong session", out: &bedrockagentcore.StopRuntimeSessionOutput{StatusCode: aws.Int32(200), RuntimeSessionId: aws.String("session-b")}},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := &fakeAgentcoreStopClient{output: test.out}
			if err := stopAgentcoreRuntimeSessionWithClient(context.Background(), inv, client); err == nil {
				t.Fatal("invalid stop confirmation was accepted")
			}
		})
	}
	client := &fakeAgentcoreStopClient{output: &bedrockagentcore.StopRuntimeSessionOutput{StatusCode: aws.Int32(200), RuntimeSessionId: aws.String("session-a")}}
	if err := stopAgentcoreRuntimeSessionWithClient(context.Background(), inv, client); err != nil {
		t.Fatalf("valid stop confirmation refused: %v", err)
	}
	if client.input.ClientToken == nil || *client.input.ClientToken != token {
		t.Fatal("stop request did not carry the stable token")
	}
}

func TestAgentcoreSessionIDIsUUID(t *testing.T) {
	id, err := newAgentcoreSessionID()
	if err != nil {
		t.Fatal(err)
	}
	if len(id) != 36 || id[14] != '4' {
		t.Fatalf("session id = %q", id)
	}
}
