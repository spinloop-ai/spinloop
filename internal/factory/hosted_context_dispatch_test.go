package factory

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/factorycontext"
)

// stagedContextResolverForTest builds the same durable-manifest/process-local
// asset split used by a hosted deployment. The returned manifest retains its
// original asset paths for comparison with the resolver's result.
func stagedContextResolverForTest(t *testing.T) (factorycontext.Registry, ContextResolver, *ContextManifest) {
	t.Helper()
	manifest := contextDispatchManifest(t)
	configDir := t.TempDir()
	registry := factorycontext.Registry{
		Path:   filepath.Join(configDir, factorycontext.FileName),
		Repos:  []factorycontext.Item{{ID: "repo", Source: "owner/repo"}},
		Skills: []factorycontext.Item{{ID: "skills", Source: "owner/repo"}},
	}
	staged := *manifest
	staged.Items = append([]ContextItem(nil), manifest.Items...)
	for i := range staged.Items {
		asset := staged.Items[i].Asset
		staged.Items[i].Asset = ""
		destination := filepath.Join(configDir, ContextAssetsDirectory, staged.Items[i].ID)
		if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := copyContextTree(asset, destination); err != nil {
			t.Fatal(err)
		}
	}
	data, err := json.Marshal(&staged)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, ContextManifestFile), data, 0o600); err != nil {
		t.Fatal(err)
	}
	resolver, err := NewStagedContextResolver(registry, configDir)
	if err != nil {
		t.Fatal(err)
	}
	return registry, resolver, manifest
}

func hostedContextPayloadAttempt(manifest *ContextManifest) Attempt {
	deployment := testRecordedAgentcoreDeployment()
	recorded := *manifest
	recorded.Items = append([]ContextItem(nil), manifest.Items...)
	for i := range recorded.Items {
		recorded.Items[i].Asset = ""
	}
	authored := Item{ID: "a", Prompt: "do"}
	launch := dispatchItemFromItem(Item{ID: "a", Prompt: "do", Context: &recorded})
	return Attempt{AttemptRecord: AttemptRecord{
		AttemptID: "att_hosted_context", ItemID: "a", ClaimID: "claim_hosted_context", SessionID: "ses_hosted_context",
		FactoryAPIURL: deployment.FactoryAPIURL, CredentialRef: deployment.FactoryAPISecretArn,
		CredentialHash: "stored-hash", CredentialVersion: "version-1",
		Dispatch: DispatchIntent{ItemID: "a", Item: authoredDispatchItemFromItem(authored), Launch: &launch},
	}}
}

func TestHostedAgentcorePayloadReattachesStagedContextWithoutGit(t *testing.T) {
	_, resolver, manifest := stagedContextResolverForTest(t)
	launcher, _ := testCustomAgentcoreLauncher(t)
	deployment := testRecordedAgentcoreDeployment()
	deployment.ScaffoldContractVersion = contextBundleContractVersion
	deployment.Workspace.Bucket = "bucket"
	deployment.Workspace.Prefix = "workspaces"
	deployment.Region = "us-east-1"
	launcher.deployment = &deployment
	launcher.contractVersion = contextBundleContractVersion
	launcher.factoryAPIURL = deployment.FactoryAPIURL
	launcher.factoryConfig.Workspace = &WorkspaceConfig{Store: "s3", Bucket: "bucket", Prefix: "workspaces"}
	launcher.contextResolver = resolver
	objects := newMemObjects()
	oldObjects := newContextBundleObjects
	newContextBundleObjects = func(context.Context, string, string, string) (logObjectStore, error) { return objects, nil }
	t.Cleanup(func() { newContextBundleObjects = oldObjects })
	// A fallback to cloneContextRepository would now fail. Successful bundle
	// creation therefore proves that the staged assets were reattached.
	t.Setenv("PATH", t.TempDir())
	attempt := hostedContextPayloadAttempt(manifest)
	data, err := launcher.runtimePayload(Item{ID: "a", Prompt: "do"}, attempt)
	if err != nil {
		t.Fatal(err)
	}
	var input agentcoreRuntimeInput
	if err := json.Unmarshal(data, &input); err != nil {
		t.Fatal(err)
	}
	if input.ContextBundle == "" || input.ContextHash == "" || input.ContextManifestHash != contextHash(manifest) {
		t.Fatalf("hosted context payload = %+v", input)
	}
	if len(objects.objs["attempts/att_hosted_context/context.tar.gz"]) == 0 {
		t.Fatal("hosted context bundle was not uploaded")
	}
}

func TestHostedWorkflowReplayRetainsStagedContext(t *testing.T) {
	_, resolver, manifest := stagedContextResolverForTest(t)
	recorded := *manifest
	recorded.Items = append([]ContextItem(nil), manifest.Items...)
	for i := range recorded.Items {
		recorded.Items[i].Asset = ""
	}
	workflows := map[string][]WorkflowStep{"wf": {
		{Name: "one", Prompt: "first", Context: []string{"repo", "skills"}},
		{Name: "two", Prompt: "second", Context: []string{"repo", "skills"}},
	}}
	authored := Item{ID: "wf", Workflow: "wf", Dir: "./wf", Model: "org/m"}
	snapshot := snapshotWorkflowDefinition("wf", workflows["wf"])
	authored.DefinitionSnapshot = &snapshot
	firstDispatch := durableRegressionLaunch(authored, workflows, 0, "first", &recorded)
	firstIndex := 0
	record := AttemptRecord{
		AttemptID: "att_first", ItemID: "wf", FactoryAPIURL: "https://factory.test", Status: AttemptStatusDone,
		Step: "one", StepIndex: &firstIndex,
		Dispatch: DispatchIntent{
			ItemID: "wf", Operation: OutboxOperationDispatch, Dispatch: true, Async: true,
			Item: authoredDispatchItemFromItem(authored), Launch: &firstDispatch,
		},
		State: ItemState{
			State: StateDone, ContextHash: contextHash(&recorded),
			Steps: []StepState{{Name: "one", State: StepDone}, {Name: "two", State: StepPending}},
		},
	}
	secondDispatch := durableRegressionLaunch(authored, workflows, 1, "second", &recorded)
	secondIndex := 1
	existing := AttemptRecord{
		AttemptID: "att_second", ItemID: "wf", SessionID: deterministicAgentcoreSessionID("workflow:att_first"),
		FactoryAPIURL: record.FactoryAPIURL, Status: AttemptStatusActive, Step: "two", StepIndex: &secondIndex,
		Dispatch: DispatchIntent{
			ItemID: "wf", Operation: OutboxOperationDispatch, Dispatch: true, Async: true,
			Item: authoredDispatchItemFromItem(authored), Launch: &secondDispatch,
		},
	}
	state := NewDynamoDurableState(nil, "ns", nil, DurableStateOptions{
		Workflows: workflows, ContextResolver: resolver, FactoryAPIURL: record.FactoryAPIURL,
	})
	matches, err := state.hostedWorkflowReplayMatches(record, existing)
	if err != nil {
		t.Fatal(err)
	}
	if !matches {
		t.Fatal("hosted workflow replay did not preserve the staged context launch")
	}
}

func TestLocalHostedRecoveryStateRetainsContextResolver(t *testing.T) {
	resolver := &StagedContextResolver{}
	dispatcher := &AgentcoreDispatcher{
		attempts: &DynamoAttemptStore{contextResolver: resolver},
		table:    newHostedMemTable(),
		config: FactoryConfig{
			Dispatch: DispatchAgentcore,
			State:    &StateConfig{Store: StateDynamoDB, Table: "table", Namespace: "ns"},
		},
	}
	state, err := dispatcher.localHostedRecoveryState()
	if err != nil {
		t.Fatal(err)
	}
	if state.contextResolver != resolver {
		t.Fatal("recovery state lost the dispatcher's context resolver")
	}
}

func TestHostedAgentcorePayloadRefusesMissingStagedAssets(t *testing.T) {
	_, resolver, manifest := stagedContextResolverForTest(t)
	launcher, _ := testCustomAgentcoreLauncher(t)
	deployment := testRecordedAgentcoreDeployment()
	deployment.ScaffoldContractVersion = contextBundleContractVersion
	deployment.Workspace.Bucket = "bucket"
	deployment.Workspace.Prefix = "workspaces"
	launcher.deployment = &deployment
	launcher.contractVersion = contextBundleContractVersion
	launcher.factoryAPIURL = deployment.FactoryAPIURL
	launcher.factoryConfig.Workspace = &WorkspaceConfig{Store: "s3", Bucket: "bucket", Prefix: "workspaces"}
	launcher.contextResolver = resolver
	// Remove one immutable asset after the resolver was constructed. The
	// invocation must refuse rather than silently cloning the source again.
	staged := resolver.(*StagedContextResolver)
	if err := os.RemoveAll(filepath.Join(staged.assetRoot, "repo")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	_, err := launcher.runtimePayload(Item{ID: "a", Prompt: "do"}, hostedContextPayloadAttempt(manifest))
	if err == nil || !strings.Contains(err.Error(), "staged asset") {
		t.Fatalf("missing staged asset error = %v", err)
	}
}
