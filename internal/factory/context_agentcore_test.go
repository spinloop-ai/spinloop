package factory

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

func TestAgentcorePayloadUploadsContextBundle(t *testing.T) {
	launcher, _ := testCustomAgentcoreLauncher(t)
	deployment := testRecordedAgentcoreDeployment()
	deployment.ScaffoldContractVersion = contextBundleContractVersion
	deployment.Workspace.Bucket = "bucket"
	deployment.Workspace.Prefix = "workspaces"
	launcher.deployment = &deployment
	launcher.contractVersion = contextBundleContractVersion
	launcher.factoryAPIURL = deployment.FactoryAPIURL
	launcher.factoryConfig.Workspace = &WorkspaceConfig{Store: "s3", Bucket: "bucket", Prefix: "workspaces"}
	attempt := Attempt{AttemptRecord: AttemptRecord{
		AttemptID: "att_a", ClaimID: "claim_a", SessionID: "ses_a",
		FactoryAPIURL: deployment.FactoryAPIURL, CredentialRef: deployment.FactoryAPISecretArn,
		CredentialHash: "stored-hash", CredentialVersion: "version-1",
	}}
	objects := newMemObjects()
	oldObjects := newContextBundleObjects
	newContextBundleObjects = func(context.Context, string, string, string) (logObjectStore, error) { return objects, nil }
	t.Cleanup(func() { newContextBundleObjects = oldObjects })

	manifest := contextDispatchManifest(t)
	data, err := launcher.runtimePayload(Item{ID: "a", Prompt: "do", Context: manifest}, attempt)
	if err != nil {
		t.Fatal(err)
	}
	var input agentcoreRuntimeInput
	if err := json.Unmarshal(data, &input); err != nil {
		t.Fatal(err)
	}
	if input.ContextBundle != "s3://bucket/workspaces/attempts/att_a/context.tar.gz" || input.ContextHash == "" {
		t.Fatalf("context payload = %+v", input)
	}
	bundle := objects.objs["attempts/att_a/context.tar.gz"]
	if len(bundle) == 0 {
		t.Fatal("context bundle was not uploaded")
	}
	digest := sha256.Sum256([]byte(bundle))
	if input.ContextHash != hex.EncodeToString(digest[:]) {
		t.Fatalf("context hash = %q, want the uploaded bundle digest", input.ContextHash)
	}
	if input.ContextManifestHash != contextHash(manifest) {
		t.Fatalf("manifest hash = %q, want %q", input.ContextManifestHash, contextHash(manifest))
	}
	if strings.Contains(string(data), "token") {
		t.Fatal("payload contains a credential")
	}
	for _, hash := range []string{"", strings.Repeat("0", 64)} {
		invalid := *manifest
		invalid.Hash = hash
		if _, err := launcher.runtimePayload(Item{ID: "a", Prompt: "do", Context: &invalid}, attempt); err == nil {
			t.Fatalf("runtime payload accepted context manifest hash %q", hash)
		}
	}
}

func TestAgentcorePayloadRefusesContextOnOlderRuntime(t *testing.T) {
	launcher, _ := testCustomAgentcoreLauncher(t)
	deployment := testRecordedAgentcoreDeployment()
	deployment.ScaffoldContractVersion = 1
	deployment.Workspace.Bucket = "bucket"
	deployment.Workspace.Prefix = "workspaces"
	launcher.deployment = &deployment
	launcher.contractVersion = 1
	launcher.factoryAPIURL = deployment.FactoryAPIURL
	launcher.factoryConfig.Workspace = &WorkspaceConfig{Store: "s3", Bucket: "bucket", Prefix: "workspaces"}
	attempt := Attempt{AttemptRecord: AttemptRecord{
		AttemptID: "att_a", ClaimID: "claim_a", FactoryAPIURL: deployment.FactoryAPIURL,
		CredentialRef: deployment.FactoryAPISecretArn, CredentialHash: "stored-hash", CredentialVersion: "version-1",
	}}
	_, err := launcher.runtimePayload(Item{ID: "a", Context: contextDispatchManifest(t)}, attempt)
	if err == nil || !strings.Contains(err.Error(), "spinloop factory deploy") || strings.Contains(err.Error(), "spinloop runtime deploy") {
		t.Fatalf("expected current redeployment guidance, got %v", err)
	}
}
