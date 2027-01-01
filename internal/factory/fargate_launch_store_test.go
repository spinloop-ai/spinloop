package factory

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type recordingFargateLaunchStore struct {
	mu sync.Mutex

	puts []recordedFargateLaunchPut
	// constructorCalls records the destinations resolved by the host. The
	// constructor itself is deliberately not an access probe.
	constructorCalls []fargateLaunchStoreDestination
}

type fargateLaunchStoreDestination struct {
	bucket string
	prefix string
}

type recordedFargateLaunchPut struct {
	key  string
	body []byte
}

func (s *recordingFargateLaunchStore) put(_ context.Context, key string, body []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.puts = append(s.puts, recordedFargateLaunchPut{key: key, body: append([]byte(nil), body...)})
	return nil
}

func (s *recordingFargateLaunchStore) get(_ context.Context, key string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.puts) - 1; i >= 0; i-- {
		if s.puts[i].key == key {
			return append([]byte(nil), s.puts[i].body...), nil
		}
	}
	return nil, fmt.Errorf("launch object %q not found", key)
}

func (s *recordingFargateLaunchStore) snapshot() ([]recordedFargateLaunchPut, []fargateLaunchStoreDestination) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]recordedFargateLaunchPut(nil), s.puts...), append([]fargateLaunchStoreDestination(nil), s.constructorCalls...)
}

func installRecordingFargateLaunchStore(t *testing.T) *recordingFargateLaunchStore {
	t.Helper()
	store := &recordingFargateLaunchStore{}
	old := newFargateLaunchStore
	newFargateLaunchStore = func(_ context.Context, bucket, prefix string) (fargateLaunchObjectStore, error) {
		store.mu.Lock()
		store.constructorCalls = append(store.constructorCalls, fargateLaunchStoreDestination{bucket: bucket, prefix: prefix})
		store.mu.Unlock()
		return store, nil
	}
	t.Cleanup(func() { newFargateLaunchStore = old })
	return store
}

func oversizedFargateContext(t *testing.T) *ContextManifest {
	t.Helper()
	items := make([]ContextItem, 0, 80)
	for i := 0; i < 80; i++ {
		id := fmt.Sprintf("repo-%03d", i)
		items = append(items, ContextItem{
			ID: id, Kind: ContextRepoKind, Source: "owner/repo",
			Repository: "https://github.com/owner/repo.git",
			Commit:     strings.Repeat("a", 40), ContentHash: strings.Repeat("b", 64),
			Destination: ".spinloop/context/" + id,
		})
	}
	manifest := NewContextManifest(items)
	if err := validateContextManifest(manifest); err != nil {
		t.Fatalf("test context is not valid: %v", err)
	}
	return manifest
}

func TestUploadFargateLaunchPreservesExactBytes(t *testing.T) {
	store := installRecordingFargateLaunchStore(t)
	launcher, _, _ := newFargateTestLauncher(t)
	launcher.WithFactoryConfig(FactoryConfig{Workspace: &WorkspaceConfig{
		Store: "s3", Bucket: "workspace-bucket", Prefix: "workspace-prefix",
	}})
	spec := fargateLaunchSpec{
		AttemptID: "att_exact", WorkspaceStore: "s3",
		WorkspaceBucket: "workspace-bucket", WorkspacePrefix: "workspace-prefix",
	}
	// Deliberately retain whitespace and a non-canonical field order. Uploading
	// a re-marshalled document would not reproduce these bytes.
	original := []byte("{\n  \"attemptId\": \"att_exact\", \"version\": 1\n}\n")
	_, _, err := launcher.uploadFargateLaunch(spec, original)
	if err != nil {
		t.Fatalf("uploadFargateLaunch: %v", err)
	}
	puts, _ := store.snapshot()
	if len(puts) != 1 {
		t.Fatalf("launch uploads = %d, want 1", len(puts))
	}
	if !bytes.Equal(puts[0].body, original) {
		t.Errorf("uploaded bytes differ from the original launchJSON:\n got %q\nwant %q", puts[0].body, original)
	}
}

func TestFargateLaunch_OversizedContextStagesExactLaunchAndUsesSmallReference(t *testing.T) {
	store := installRecordingFargateLaunchStore(t)
	launcher, ecs, work := newFargateTestLauncher(t)
	launcher.WithFactoryConfig(FactoryConfig{Workspace: &WorkspaceConfig{
		Store: "s3", Bucket: "workspace-bucket", Prefix: "workspace-prefix",
	}})
	item := fargateTestItem(t, work, "large")
	item.Context = oversizedFargateContext(t)
	attemptID := "attempt-large"

	_, _, err := launcher.LaunchAttempt(item, filepath.Join(work, "large.log"), attemptID)
	if err != nil {
		t.Fatalf("LaunchAttempt: %v", err)
	}
	puts, destinations := store.snapshot()
	if len(puts) != 1 {
		t.Fatalf("launch uploads = %d, want 1", len(puts))
	}
	if len(destinations) != 1 || destinations[0].bucket != "workspace-bucket" || destinations[0].prefix != "workspace-prefix" {
		t.Fatalf("launch store destinations = %+v", destinations)
	}
	if got, want := puts[0].key, "attempts/attempt-large/launch.json"; got != want {
		t.Errorf("relative launch key = %q, want %q", got, want)
	}

	env := fargateTestEnvironment(t, ecs.runInputs[0])
	if got := env[fargateLaunchEnv]; got != "" {
		t.Errorf("inline launch was not cleared: %d bytes", len(got))
	}
	var reference fargateLaunchReference
	if err := json.Unmarshal([]byte(env[fargateLaunchRefEnv]), &reference); err != nil {
		t.Fatalf("decoding launch reference: %v", err)
	}
	if reference.Version != 1 || reference.Bucket != "workspace-bucket" || reference.Prefix != "workspace-prefix" || reference.Key != puts[0].key {
		t.Errorf("launch reference = %+v", reference)
	}
	digest := sha256.Sum256(puts[0].body)
	if reference.SHA256 != hex.EncodeToString(digest[:]) {
		t.Errorf("reference sha256 = %q, want %q", reference.SHA256, hex.EncodeToString(digest[:]))
	}
	objectKey, err := reference.objectKey()
	if err != nil {
		t.Fatalf("resolving reference object key: %v", err)
	}
	if got, want := objectKey, "workspace-prefix/attempts/attempt-large/launch.json"; got != want {
		t.Errorf("full object key = %q, want %q", got, want)
	}

	// Re-marshalling the decoded document must reproduce the uploaded bytes
	// exactly. This catches accidentally uploading a different, credentialed or
	// re-rendered representation rather than the original launchJSON.
	var staged fargateLaunchSpec
	if err := json.Unmarshal(puts[0].body, &staged); err != nil {
		t.Fatalf("decoding staged launch: %v", err)
	}
	remarshalled, err := json.Marshal(staged)
	fargateLaunchTestNoError(t, err)
	if string(remarshalled) != string(puts[0].body) {
		t.Error("uploaded bytes are not the exact marshalled foreground launchJSON")
	}
	if !strings.Contains(string(puts[0].body), "repo-079") {
		t.Error("the staged launch does not contain the oversized valid context")
	}
	if strings.Contains(string(puts[0].body), "the-token") {
		t.Error("the staged launch contains the provider token")
	}
	if strings.Contains(env[fargateLaunchRefEnv], "the-token") {
		t.Error("the launch reference contains the provider token")
	}
	override, err := json.Marshal(ecs.runInputs[0].Overrides)
	fargateLaunchTestNoError(t, err)
	if len(override) > fargateOverrideLimit {
		t.Errorf("final ECS override = %d characters, limit %d", len(override), fargateOverrideLimit)
	}
}

func TestFargateLaunch_SmallLaunchStaysInlineWithoutUpload(t *testing.T) {
	store := installRecordingFargateLaunchStore(t)
	launcher, ecs, work := newFargateTestLauncher(t)
	launcher.WithFactoryConfig(FactoryConfig{Workspace: &WorkspaceConfig{
		Store: "s3", Bucket: "workspace-bucket", Prefix: "workspace-prefix",
	}})
	item := fargateTestItem(t, work, "small")

	_, _, err := launcher.LaunchAttempt(item, filepath.Join(work, "small.log"), "attempt-small")
	if err != nil {
		t.Fatalf("LaunchAttempt: %v", err)
	}
	puts, destinations := store.snapshot()
	if len(puts) != 0 || len(destinations) != 0 {
		t.Fatalf("small launch opened/uploaded to S3: puts=%d destinations=%d", len(puts), len(destinations))
	}
	env := fargateTestEnvironment(t, ecs.runInputs[0])
	if env[fargateLaunchEnv] == "" {
		t.Fatal("small launch did not retain its inline launch document")
	}
	if got := env[fargateLaunchRefEnv]; got != "" {
		t.Errorf("small launch unexpectedly carries a launch reference: %q", got)
	}
	override, err := json.Marshal(ecs.runInputs[0].Overrides)
	fargateLaunchTestNoError(t, err)
	if len(override) > fargateOverrideLimit {
		t.Errorf("small ECS override = %d characters, limit %d", len(override), fargateOverrideLimit)
	}
}

func TestFargateLaunch_OversizedLaunchRequiresS3Workspace(t *testing.T) {
	store := installRecordingFargateLaunchStore(t)
	launcher, ecs, work := newFargateTestLauncher(t)
	item := fargateTestItem(t, work, "large")
	item.Context = oversizedFargateContext(t)

	_, _, err := launcher.LaunchAttempt(item, filepath.Join(work, "large.log"), "attempt-large")
	if err == nil || !strings.Contains(err.Error(), "S3 workspace") {
		t.Fatalf("oversized launch without S3 workspace error = %v", err)
	}
	if len(ecs.runInputs) != 0 {
		t.Fatal("an oversized launch without its required workspace started ECS")
	}
	puts, destinations := store.snapshot()
	if len(puts) != 0 || len(destinations) != 0 {
		t.Fatal("an invalid workspace destination opened or wrote a launch store")
	}
}

func TestFargateEnvironmentClearsLaunchReferenceCollision(t *testing.T) {
	env := fargateEnvironment(fargateLaunchSpec{ItemID: "a", AttemptID: "att_a"}, []byte(`{"attemptId":"att_a"}`), []string{
		fargateLaunchRefEnv + `={"version":1}`,
		fargateLaunchEnv + `={"attemptId":"other"}`,
		"SPINLOOP_FACTORY_REGION=eu-west-1",
	})
	if got := env[fargateLaunchRefEnv]; got != "" {
		t.Errorf("factory environment supplied a launch reference: %q", got)
	}
	if got := env[fargateLaunchEnv]; got != `{"attemptId":"att_a"}` {
		t.Errorf("factory environment replaced the inline launch: %q", got)
	}
	if _, present := env["SPINLOOP_FACTORY_REGION"]; present {
		t.Error("factory environment overrode the deployment region")
	}
}

func TestFargateLaunchReference_PathEscapesAttemptID(t *testing.T) {
	spec := fargateLaunchSpec{
		AttemptID: "attempt/with space", WorkspaceStore: "s3",
		WorkspaceBucket: "workspace-bucket", WorkspacePrefix: "workspace-prefix",
	}
	reference, err := makeFargateLaunchReference(spec, []byte(`{"launch":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := reference.Key, "attempts/attempt%2Fwith%20space/launch.json"; got != want {
		t.Errorf("reference key = %q, want %q", got, want)
	}
}

func fargateLaunchTestNoError(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
