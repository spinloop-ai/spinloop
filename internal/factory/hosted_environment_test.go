package factory

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeHostedEnvironmentFiles(t *testing.T, dispatch string) string {
	t.Helper()
	dir := t.TempDir()
	config := `dispatch: ` + dispatch + `
model: org/default
state:
  store: dynamodb
  table: file-table
  namespace: file-namespace
  logs-bucket: file-logs
workspace:
  store: s3
  bucket: file-workspaces
`
	if err := os.WriteFile(filepath.Join(dir, "factory.yaml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	items := "- id: staged\n  prompt: do staged work\n  dir: ./staged\n  model: org/staged\n"
	if err := os.WriteFile(filepath.Join(dir, "work.yaml"), []byte(items), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func clearHostedEnvironment(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		TokenEnvVar, "SPINLOOP_FACTORY_API_TOKEN", "SPINLOOP_API_TOKEN",
		HostedConfigDirEnv, HostedConfigPathEnv, "SPINLOOP_FACTORY_CONFIG_PATH",
		HostedItemsPathEnv, "SPINLOOP_FACTORY_ITEMS_PATH", HostedWorkflowsPathEnv,
		"SPINLOOP_FACTORY_WORKFLOWS_PATH", HostedContextPathEnv, "SPINLOOP_FACTORY_CONTEXT_PATH",
		HostedTableEnv, HostedNamespaceEnv,
		HostedLogBucketEnv, HostedLogPrefixEnv, HostedDispatchEnv, HostedWorkspaceEnv,
		"SPINLOOP_FACTORY_WORKSPACE_STORE", HostedModelEnv, HostedBaseDirEnv,
		HostedAPISecretARNEnv, HostedRuntimeSecretARNEnv,
		AgentcoreDispatcherEnvVar, AgentcoreRuntimeMetadataEnv,
		AgentcoreFactoryAPIURLEnv, AgentcoreFactoryAPISecretARNEnv,
		AgentcoreRuntimeARNEnv, AgentcoreRuntimeQualifierEnv,
		AgentcoreRuntimeRegionEnv, AgentcoreRuntimeTargetEnv,
	} {
		t.Setenv(name, "")
	}
}

func TestNewHostedHandlerFromEnvironment_UsesStagedConfigAndDoesNotTakeLease(t *testing.T) {
	clearHostedEnvironment(t)
	dir := writeHostedEnvironmentFiles(t, DispatchFargate)
	t.Setenv(HostedConfigDirEnv, dir)
	t.Setenv(TokenEnvVar, "factory-secret")
	t.Setenv(HostedTableEnv, "env-table")
	t.Setenv(HostedNamespaceEnv, "env-namespace")
	t.Setenv(HostedLogBucketEnv, "env-logs")
	t.Setenv(HostedLogPrefixEnv, "env-prefix")

	tbl := newHostedMemTable()
	objects := newMemObjects()
	if err := tbl.put(context.Background(), "env-namespace", dynamoRowItem+"staged", durableItemAttrs(fileItemFromItem(Item{
		ID: "staged", Prompt: "do staged work", Dir: "./staged", Model: "org/staged",
	}), 0, "2026-01-01T00:00:00Z")); err != nil {
		t.Fatal(err)
	}
	oldTable, oldObjects := newDynamoTable, newLogObjects
	var gotTable, gotBucket, gotPrefix string
	newDynamoTable = func(_ context.Context, table string) (dynamoTable, error) {
		gotTable = table
		return tbl, nil
	}
	newLogObjects = func(_ context.Context, bucket, prefix string) (logObjectStore, error) {
		gotBucket, gotPrefix = bucket, prefix
		return objects, nil
	}
	t.Cleanup(func() { newDynamoTable, newLogObjects = oldTable, oldObjects })

	handler, err := NewHostedHandlerFromEnvironment()
	if err != nil {
		t.Fatal(err)
	}
	if handler == nil {
		t.Fatal("the environment constructor returned a nil handler")
	}
	if tbl.leaseCalls != 0 {
		t.Fatalf("the stateless API acquired %d namespace leases", tbl.leaseCalls)
	}
	rec := hostedRequest(t, handler, "", http.MethodGet, "/v1/items", "")
	if rec.Code != http.StatusUnauthorized || gotTable != "" {
		t.Fatalf("an unauthenticated cold start opened state: status=%d table=%q", rec.Code, gotTable)
	}
	rec = hostedRequest(t, handler, "factory-secret", http.MethodGet, "/v1/items", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"id":"staged"`) {
		t.Fatalf("the handler did not read the configured namespace: %d %s", rec.Code, rec.Body.String())
	}
	if gotTable != "env-table" || gotBucket != "env-logs" || gotPrefix != "env-prefix" {
		t.Errorf("environment overrides were not applied: table=%q bucket=%q prefix=%q", gotTable, gotBucket, gotPrefix)
	}
	rec = hostedRequest(t, handler, "", http.MethodGet, "/v1/items", "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("the environment handler allowed an unauthenticated request: %d", rec.Code)
	}
}

func TestNewHostedHandlerFromEnvironment_AllowsSupervisorOnlyEnvReferences(t *testing.T) {
	clearHostedEnvironment(t)
	dir := writeHostedEnvironmentFiles(t, DispatchFargate)
	const missing = "SPINLOOP_TEST_HOSTED_API_MISSING_REFERENCE"
	t.Setenv(missing, "temporary")
	if err := os.Unsetenv(missing); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "factory.yaml")
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, []byte("env:\n  "+missing+": \"{env:"+missing+"}\"\n")...)
	if err := os.WriteFile(configPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(HostedConfigDirEnv, dir)
	t.Setenv(TokenEnvVar, "factory-secret")
	handler, err := NewHostedHandlerFromEnvironment()
	if err != nil {
		t.Fatalf("the API depended on the supervisor-only environment secret: %v", err)
	}
	if handler == nil {
		t.Fatal("the environment constructor returned a nil handler")
	}
}

func TestRecoveryStateDoesNotSeedStagedBacklog(t *testing.T) {
	clearHostedEnvironment(t)
	dir := writeHostedEnvironmentFiles(t, DispatchFargate)
	t.Setenv(HostedConfigDirEnv, dir)
	t.Setenv(TokenEnvVar, "factory-secret")
	t.Setenv(HostedTableEnv, "env-table")
	t.Setenv(HostedNamespaceEnv, "env-namespace")
	t.Setenv(HostedLogBucketEnv, "env-logs")

	tbl := newHostedMemTable()
	oldTable, oldObjects := newDynamoTable, newLogObjects
	newDynamoTable = func(context.Context, string) (dynamoTable, error) {
		return tbl, nil
	}
	newLogObjects = func(context.Context, string, string) (logObjectStore, error) {
		return newMemObjects(), nil
	}
	t.Cleanup(func() { newDynamoTable, newLogObjects = oldTable, oldObjects })

	httpHandler, err := NewHostedHandlerFromEnvironment()
	if err != nil {
		t.Fatal(err)
	}
	handler, ok := httpHandler.(*HostedHandler)
	if !ok {
		t.Fatalf("handler has type %T", httpHandler)
	}
	if _, err := handler.recoveryStateForRequest(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, found, err := tbl.get(context.Background(), "env-namespace", dynamoRowItem+"staged"); err != nil || found {
		t.Fatalf("recovery seeded a staged item: found=%v err=%v", found, err)
	}
}

func TestApplyHostedEnvironmentResolvesStagedReferencesAndPrefix(t *testing.T) {
	clearHostedEnvironment(t)
	t.Setenv("GH_TOKEN", "actual-token")
	t.Setenv("SPINLOOP_FACTORY_WORKSPACE_PREFIX", "runtime-workspaces")
	hc := FactoryConfig{Env: map[string]string{
		"GH_TOKEN": "{env:GH_TOKEN}", "MISSING": "{env:MISSING}", "PLAIN": "value",
	}, Workspace: &WorkspaceConfig{Store: "s3", Bucket: "bucket"}}
	applyHostedEnvironment(&hc)
	if hc.Env["GH_TOKEN"] != "actual-token" {
		t.Fatalf("staged environment reference = %q", hc.Env["GH_TOKEN"])
	}
	if _, present := hc.Env["MISSING"]; present {
		t.Fatal("a missing environment reference became a literal placeholder")
	}
	if hc.Env["PLAIN"] != "value" || hc.Workspace.Prefix != "runtime-workspaces" {
		t.Fatalf("hosted environment overlay = %+v, workspace %+v", hc.Env, hc.Workspace)
	}
}

func TestNewHostedHandlerFromEnvironment_RequiresFactoryTokenBeforeOpeningState(t *testing.T) {
	clearHostedEnvironment(t)
	// The gateway's token is a different surface and must not satisfy this
	// constructor's mandatory factory bearer requirement.
	t.Setenv("SPINLOOP_API_TOKEN", "gateway-secret")
	oldTable := newDynamoTable
	called := false
	newDynamoTable = func(context.Context, string) (dynamoTable, error) {
		called = true
		return newHostedMemTable(), nil
	}
	t.Cleanup(func() { newDynamoTable = oldTable })
	if _, err := NewHostedHandlerFromEnvironment(); err == nil || !strings.Contains(err.Error(), TokenEnvVar) {
		t.Fatalf("missing factory token error = %v", err)
	}
	if called {
		t.Fatal("the constructor opened state before refusing a missing token")
	}
}

func TestValidateHostedEnvReferences(t *testing.T) {
	t.Setenv("PRESENT_TOKEN", "value")
	hc := FactoryConfig{Env: map[string]string{
		"PRESENT": "{env:PRESENT_TOKEN}", "MISSING": "{env:MISSING_TOKEN}",
	}}
	if err := ValidateHostedEnvReferences(hc); err == nil || !strings.Contains(err.Error(), "MISSING_TOKEN") {
		t.Fatalf("missing reference error = %v", err)
	}
	delete(hc.Env, "MISSING")
	if err := ValidateHostedEnvReferences(hc); err != nil {
		t.Fatalf("present reference was refused: %v", err)
	}
}

func TestNewHostedHandlerFromEnvironment_RejectsForegroundConfiguration(t *testing.T) {
	clearHostedEnvironment(t)
	dir := writeHostedEnvironmentFiles(t, "bare")
	t.Setenv(HostedConfigDirEnv, dir)
	t.Setenv(TokenEnvVar, "factory-secret")
	oldTable := newDynamoTable
	called := false
	newDynamoTable = func(context.Context, string) (dynamoTable, error) {
		called = true
		return newHostedMemTable(), nil
	}
	t.Cleanup(func() { newDynamoTable = oldTable })
	if _, err := NewHostedHandlerFromEnvironment(); err == nil || !strings.Contains(err.Error(), "dispatch: fargate") {
		t.Fatalf("foreground configuration error = %v", err)
	}
	if called {
		t.Fatal("an invalid hosted configuration opened the table")
	}
}
