package factory

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	body := `{"runtime":"strands","runtimeArn":"arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc","region":"us-east-1","state":"deployed"}`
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

func TestAgentcoreSessionIDIsUUID(t *testing.T) {
	id, err := newAgentcoreSessionID()
	if err != nil {
		t.Fatal(err)
	}
	if len(id) != 36 || id[14] != '4' {
		t.Fatalf("session id = %q", id)
	}
}
