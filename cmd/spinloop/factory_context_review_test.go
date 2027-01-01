package main

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/spinloop-ai/spinloop/internal/cloud"
	"github.com/spinloop-ai/spinloop/internal/factory"
	"github.com/spinloop-ai/spinloop/internal/factorycontext"
	"github.com/spinloop-ai/spinloop/internal/runtime"
	"github.com/spinloop-ai/spinloop/internal/workspace"
	"gopkg.in/yaml.v3"
)

func TestFactoryStageZipIncludesResolvedQualifiedWorkflows(t *testing.T) {
	isolateConfig(t)
	_, configPath, itemsPath, workflowsPath := writeHostedFactoryFiles(t)
	mustWrite(t, itemsPath, "- id: fix-parser\n  workflow: owner/repo/path\n  dir: ./parser\n")
	if err := os.Remove(workflowsPath); err != nil {
		t.Fatal(err)
	}
	oldResolve := factoryResolveWorkflowsFn
	factoryResolveWorkflowsFn = func(_ []factory.Item, _ map[string][]factory.WorkflowStep, _ string, _ ...factory.WorkflowResolver) (map[string][]factory.WorkflowStep, factory.WorkflowResolver, error) {
		return map[string][]factory.WorkflowStep{
			"owner/repo/path": {{Name: "remote", Instructions: "remote instructions"}},
		}, nil, nil
	}
	t.Cleanup(func() { factoryResolveWorkflowsFn = oldResolve })
	in, err := loadFactoryDeployInput(factoryDeployOptions{ConfigPath: configPath, ItemsPath: itemsPath})
	if err != nil {
		t.Fatal(err)
	}
	if in.WorkflowsExists || !in.ResolvedWorkflowsExists {
		t.Fatalf("qualified workflow input = %+v", in)
	}
	stagingDir, err := stageFactoryAsset(context.Background(), factoryStageOptions{Input: in, Version: "1.30.0"}, func(_ context.Context, _ string, dest string) error {
		return os.WriteFile(dest, []byte("#!/bin/sh\n"), 0o755)
	}, func(_ context.Context, _ string, dest string) error {
		return os.WriteFile(dest, []byte("#!/bin/sh\n"), 0o755)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(stagingDir)

	reader, err := zip.OpenReader(filepath.Join(stagingDir, factoryStagedZipName))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	contents := map[string]string{}
	for _, file := range reader.File {
		rc, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		contents[file.Name] = string(body)
	}
	if _, ok := contents["config/workflows.yaml"]; ok {
		t.Fatal("qualified-only deployment unexpectedly staged an authored workflows file")
	}
	var resolved map[string][]factory.WorkflowStep
	if err := json.Unmarshal([]byte(contents["config/"+factory.ResolvedWorkflowsFile]), &resolved); err != nil {
		t.Fatalf("resolved workflow sidecar: %v\n%s", err, contents["config/"+factory.ResolvedWorkflowsFile])
	}
	if got := resolved["owner/repo/path"][0].Instructions; got != "remote instructions" {
		t.Fatalf("staged qualified workflow = %+v", resolved)
	}
	if !strings.Contains(contents["config/metadata.json"], "workflowsResolved") {
		t.Fatalf("metadata does not name the resolved workflow sidecar: %s", contents["config/metadata.json"])
	}
	authored, err := os.ReadFile(itemsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(authored), "owner/repo/path") {
		t.Fatalf("authored items were rewritten: %s", authored)
	}

	// A cold hosted load has no Git executable and no operator cache. The
	// sidecar must satisfy the qualified item without calling the real resolver.
	t.Setenv("PATH", t.TempDir())
	configDir := filepath.Join(stagingDir, "asset", factoryStagedConfigDir)
	workflows, workflowResolver, err := factory.LoadHostedWorkflows("", configDir)
	if err != nil {
		t.Fatal(err)
	}
	items, err := factory.LoadItemsWithWorkflowDefault(filepath.Join(configDir, factoryStagedItemsName), "")
	if err != nil {
		t.Fatal(err)
	}
	workflows, workflowResolver, err = factory.ResolveWorkflowReferencesWithDefault(items, workflows, "", workflowResolver)
	if err != nil {
		t.Fatal(err)
	}
	if got := workflows["owner/repo/path"][0].Instructions; got != "remote instructions" {
		t.Fatalf("cold hosted workflow = %+v", workflows)
	}
}

func TestFactoryContextFailurePrecedesAgentcoreRuntimeAndProbes(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "gateway-token-secret")
	project := runtimeProject(t)
	_, configPath, itemsPath, workflowsPath := writeAgentcoreHostedFiles(t, project)
	mustWrite(t, filepath.Join(filepath.Dir(configPath), factoryStagedContextName), "repos:\n  - id: missing\n    source: owner/missing\n")
	steps := stubFactoryHostingSeams(t)
	stubRuntimeSeams(t)
	preserveFactoryRuntimeDeploy(t)
	runtimeCalled := false
	runFactoryRuntimeDeployFn = func(runtimeDeployFlags) error {
		runtimeCalled = true
		return nil
	}
	oldStage := factoryStageContextAssetsFn
	factoryStageContextAssetsFn = func(factorycontext.Registry, string) (*factory.ContextManifest, error) {
		return nil, os.ErrNotExist
	}
	t.Cleanup(func() { factoryStageContextAssetsFn = oldStage })
	workspaceCalled := false
	factoryVerifyWorkspaceFn = func(workspace.Store) error {
		workspaceCalled = true
		return nil
	}
	logCalled := false
	factoryVerifyLogBucketFn = func(context.Context, aws.Config, string, string) error {
		logCalled = true
		return nil
	}
	secretsCalled := false
	factoryEnsureSecretsFn = func(context.Context, aws.Config, string, string, map[string]string) (cloud.FactorySecretArns, error) {
		secretsCalled = true
		return cloud.FactorySecretArns{}, nil
	}
	var err error
	captureStderr(t, func() {
		_ = captureStdout(t, func() {
			err = execCmd(factoryDeployCmd(), factoryDeployArgs(configPath, itemsPath, workflowsPath, t.TempDir(), "--yes", "--gateway", "https://gateway.example/v1"))
		})
	})
	if err == nil || !strings.Contains(err.Error(), "staging hosted context") {
		t.Fatalf("context failure = %v", err)
	}
	if runtimeCalled || workspaceCalled || logCalled || secretsCalled || len(*steps) != 0 {
		t.Fatalf("hosted side effects ran before context preflight: runtime=%v workspace=%v log=%v secrets=%v steps=%v", runtimeCalled, workspaceCalled, logCalled, secretsCalled, *steps)
	}
}

func TestFactoryDryRunDoesNotResolveRepositoryWorkflows(t *testing.T) {
	isolateConfig(t)
	steps := stubFactoryHostingSeams(t)
	_, configPath, itemsPath, workflowsPath := writeHostedFactoryFiles(t)
	mustWrite(t, itemsPath, "- id: remote\n  workflow: owner/repo/path\n  dir: ./remote\n")
	oldResolve := factoryResolveWorkflowsFn
	resolveCalls := 0
	factoryResolveWorkflowsFn = func(_ []factory.Item, _ map[string][]factory.WorkflowStep, _ string, _ ...factory.WorkflowResolver) (map[string][]factory.WorkflowStep, factory.WorkflowResolver, error) {
		resolveCalls++
		return nil, nil, os.ErrInvalid
	}
	t.Cleanup(func() { factoryResolveWorkflowsFn = oldResolve })

	var err error
	captureStderr(t, func() {
		_ = captureStdout(t, func() {
			err = execCmd(factoryDeployCmd(), factoryDeployArgs(configPath, itemsPath, workflowsPath, t.TempDir(), "--dry-run"))
		})
	})
	if err != nil {
		t.Fatalf("dry-run failed while planning: %v", err)
	}
	if resolveCalls != 0 {
		t.Fatalf("dry-run resolved %d repository workflow sets", resolveCalls)
	}
	if len(*steps) != 0 {
		t.Fatalf("dry-run ran commands: %v", *steps)
	}
}

func TestFactoryContextFailurePrecedesFargateProbes(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "gateway-token-secret")
	_, configPath, itemsPath, workflowsPath := writeHostedFactoryFiles(t)
	mustWrite(t, filepath.Join(filepath.Dir(configPath), factoryStagedContextName), "repos:\n  - id: missing\n    source: owner/missing\n")
	steps := stubFactoryHostingSeams(t)
	factoryStackDeployedFn = func(context.Context, aws.Config, string) (bool, error) { return false, nil }
	factoryInspectBucketFn = func(context.Context, aws.Config, string) (bool, error) { return true, nil }
	oldStage := factoryStageContextAssetsFn
	factoryStageContextAssetsFn = func(factorycontext.Registry, string) (*factory.ContextManifest, error) {
		return nil, os.ErrNotExist
	}
	t.Cleanup(func() { factoryStageContextAssetsFn = oldStage })
	workspaceCalled := false
	factoryVerifyWorkspaceFn = func(workspace.Store) error {
		workspaceCalled = true
		return nil
	}
	logCalled := false
	factoryVerifyLogBucketFn = func(context.Context, aws.Config, string, string) error {
		logCalled = true
		return nil
	}
	secretsCalled := false
	factoryEnsureSecretsFn = func(context.Context, aws.Config, string, string, map[string]string) (cloud.FactorySecretArns, error) {
		secretsCalled = true
		return cloud.FactorySecretArns{}, nil
	}
	var err error
	captureStderr(t, func() {
		_ = captureStdout(t, func() {
			err = execCmd(factoryDeployCmd(), factoryDeployArgs(configPath, itemsPath, workflowsPath, t.TempDir(), "--yes", "--adopt-existing", "--gateway", "https://gateway.example/v1"))
		})
	})
	if err == nil || !strings.Contains(err.Error(), "staging hosted context") {
		t.Fatalf("context failure = %v", err)
	}
	if workspaceCalled || logCalled || secretsCalled || len(*steps) != 0 {
		t.Fatalf("Fargate side effects ran before context preflight: workspace=%v log=%v secrets=%v steps=%v", workspaceCalled, logCalled, secretsCalled, *steps)
	}
}

func TestFactoryRejectsSymlinkedWorkflowBeforeHostedSideEffects(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "gateway-token-secret")
	dir, configPath, itemsPath, workflowsPath := writeHostedFactoryFiles(t)
	realWorkflows := filepath.Join(dir, "real-workflows.yaml")
	if err := os.Rename(workflowsPath, realWorkflows); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realWorkflows, workflowsPath); err != nil {
		t.Fatal(err)
	}
	steps := stubFactoryHostingSeams(t)
	oldResolve := factoryResolveWorkflowsFn
	resolveCalls := 0
	factoryResolveWorkflowsFn = func(_ []factory.Item, _ map[string][]factory.WorkflowStep, _ string, _ ...factory.WorkflowResolver) (map[string][]factory.WorkflowStep, factory.WorkflowResolver, error) {
		resolveCalls++
		return nil, nil, os.ErrInvalid
	}
	t.Cleanup(func() { factoryResolveWorkflowsFn = oldResolve })
	workspaceCalled := false
	factoryVerifyWorkspaceFn = func(workspace.Store) error {
		workspaceCalled = true
		return nil
	}
	logCalled := false
	factoryVerifyLogBucketFn = func(context.Context, aws.Config, string, string) error {
		logCalled = true
		return nil
	}
	secretsCalled := false
	factoryEnsureSecretsFn = func(context.Context, aws.Config, string, string, map[string]string) (cloud.FactorySecretArns, error) {
		secretsCalled = true
		return cloud.FactorySecretArns{}, nil
	}
	var err error
	captureStderr(t, func() {
		_ = captureStdout(t, func() {
			err = execCmd(factoryDeployCmd(), factoryDeployArgs(configPath, itemsPath, workflowsPath, t.TempDir(), "--yes", "--gateway", "https://gateway.example/v1"))
		})
	})
	if err == nil || !strings.Contains(err.Error(), "regular files") {
		t.Fatalf("symlinked workflow error = %v", err)
	}
	if workspaceCalled || logCalled || secretsCalled || len(*steps) != 0 || resolveCalls != 0 {
		t.Fatalf("hosted side effects or Git resolution ran before source validation: workspace=%v log=%v secrets=%v steps=%v resolveCalls=%d", workspaceCalled, logCalled, secretsCalled, *steps, resolveCalls)
	}
}

func TestFactoryRejectsSecretContextAssetBeforeHostedSideEffects(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "gateway-token-secret")
	_, configPath, itemsPath, workflowsPath := writeHostedFactoryFiles(t)
	mustWrite(t, filepath.Join(filepath.Dir(configPath), factoryStagedContextName), "repos:\n  - id: repo\n    source: owner/repo\n")
	steps := stubFactoryHostingSeams(t)
	oldStage := factoryStageContextAssetsFn
	factoryStageContextAssetsFn = func(_ factorycontext.Registry, configDir string) (*factory.ContextManifest, error) {
		asset := filepath.Join(configDir, factory.ContextAssetsDirectory, "repo")
		if err := os.MkdirAll(asset, 0o755); err != nil {
			return nil, err
		}
		return nil, os.WriteFile(filepath.Join(asset, "README.md"), []byte("gateway-token-secret\n"), 0o644)
	}
	t.Cleanup(func() { factoryStageContextAssetsFn = oldStage })
	workspaceCalled := false
	factoryVerifyWorkspaceFn = func(workspace.Store) error {
		workspaceCalled = true
		return nil
	}
	logCalled := false
	factoryVerifyLogBucketFn = func(context.Context, aws.Config, string, string) error {
		logCalled = true
		return nil
	}
	secretsCalled := false
	factoryEnsureSecretsFn = func(context.Context, aws.Config, string, string, map[string]string) (cloud.FactorySecretArns, error) {
		secretsCalled = true
		return cloud.FactorySecretArns{}, nil
	}
	var err error
	captureStderr(t, func() {
		_ = captureStdout(t, func() {
			err = execCmd(factoryDeployCmd(), factoryDeployArgs(configPath, itemsPath, workflowsPath, t.TempDir(), "--yes", "--gateway", "https://gateway.example/v1"))
		})
	})
	if err == nil || !strings.Contains(err.Error(), "secret value") {
		t.Fatalf("secret context asset error = %v", err)
	}
	if workspaceCalled || logCalled || secretsCalled || len(*steps) != 0 {
		t.Fatalf("hosted side effects ran before context secret validation: workspace=%v log=%v secrets=%v steps=%v", workspaceCalled, logCalled, secretsCalled, *steps)
	}
}

func TestFactorySidecarExcludesUnusedQualifiedWorkflow(t *testing.T) {
	isolateConfig(t)
	_, configPath, itemsPath, workflowsPath := writeHostedFactoryFiles(t)
	mustWrite(t, workflowsPath, `design:
  - name: implement
    instructions: local instructions
https://github.com/owner/repo/unused:
  - name: unused
    instructions: unused instructions
`)
	oldResolve := factoryResolveWorkflowsFn
	factoryResolveWorkflowsFn = func(_ []factory.Item, workflows map[string][]factory.WorkflowStep, _ string, _ ...factory.WorkflowResolver) (map[string][]factory.WorkflowStep, factory.WorkflowResolver, error) {
		return workflows, nil, nil
	}
	t.Cleanup(func() { factoryResolveWorkflowsFn = oldResolve })
	in, err := loadFactoryDeployInput(factoryDeployOptions{ConfigPath: configPath, ItemsPath: itemsPath, WorkflowsPath: workflowsPath})
	if err != nil {
		t.Fatal(err)
	}
	if in.ResolvedWorkflowsExists || len(in.ResolvedWorkflows) != 0 {
		t.Fatalf("unused qualified workflow was staged: %+v", in.ResolvedWorkflows)
	}
	staged := filepath.Join(t.TempDir(), "workflows.yaml")
	if err := writeFactorySanitizedWorkflowsYAML(workflowsPath, staged, nil); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(staged)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "github.com/owner/repo/unused") || !strings.Contains(string(data), "design:") {
		t.Fatalf("staged authored workflows did not retain only local definitions: %s", data)
	}
}

func TestFactorySanitizedWorkflowsRejectAliasBypass(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "workflows.yaml")
	body := "owner/repo/path: &remote\n  - name: remote\n    instructions: remote\nlocal: *remote\n"
	if err := os.WriteFile(src, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeFactorySanitizedWorkflowsYAML(src, filepath.Join(dir, "staged.yaml"), nil); err == nil {
		t.Fatal("an alias reintroduced a filtered qualified workflow")
	}
}

func TestFactorySecretScanDecodesJSONEscapes(t *testing.T) {
	for _, test := range []struct {
		name   string
		body   string
		secret string
	}{
		{name: "unicode escape", body: `{"instructions":"abc\u0026def"}`, secret: "abc&def"},
		{name: "escaped slash", body: `{"instructions":"abc\/def"}`, secret: "abc/def"},
		{name: "surrogate pair", body: `{"instructions":"\ud83d\ude00"}`, secret: "😀"},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "metadata.json")
			if err := os.WriteFile(path, []byte(test.body), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := factoryAssertNoSecrets(path, []string{test.secret}); err == nil {
				t.Fatal("JSON-escaped secret bypassed the staged-file scan")
			}
		})
	}
}

func TestFactorySecretScanDecodesEveryYAMLDocument(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	body := "first: ok\n---\nsecond: \"abc\\u0026def\"\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := factoryAssertNoSecrets(path, []string{"abc&def"}); err == nil {
		t.Fatal("secret in a later YAML document bypassed the scan")
	}
}

func TestFactorySecretScanDecodesYAMLComments(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	body := "instructions: ok\n# apiToken: \"abc\\u0026def\"\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := factoryAssertNoSecrets(path, []string{"abc&def"}); err == nil {
		t.Fatal("escaped secret in a YAML comment bypassed the scan")
	}
}

func TestFactoryYAMLSecretValuesIncludesNestedAndComments(t *testing.T) {
	path := filepath.Join(t.TempDir(), "work.yaml")
	body := "token: &credentials [supersecret]\ncopy: *credentials\ninstructions: supersecret\n# apiToken: commentsecret\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	secrets := factoryYAMLSecretValues(path)
	for _, want := range []string{"supersecret", "commentsecret"} {
		found := false
		for _, value := range secrets {
			if value == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("secret values %q do not include %q", secrets, want)
		}
	}
	staged := filepath.Join(t.TempDir(), "work.yaml")
	if err := writeFactorySanitizedYAML(path, staged, secrets); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(staged)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "supersecret") || strings.Contains(string(data), "commentsecret") || strings.Contains(string(data), "# apiToken") {
		t.Fatalf("staged YAML retained a secret or sensitive comment: %s", data)
	}
	var stagedDocument yaml.Node
	if err := yaml.Unmarshal(data, &stagedDocument); err != nil {
		t.Fatalf("staged YAML is malformed after alias sanitization: %v\n%s", err, data)
	}
	if strings.Contains(string(data), "*credentials") || strings.Contains(string(data), "&credentials") {
		t.Fatalf("staged YAML retained a dangling alias or anchor: %s", data)
	}
}

func TestFactorySecretScanRejectsDuplicateJSONKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metadata.json")
	body := `{"instructions":"abc\u0026def","instructions":"safe"}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := factoryAssertNoSecrets(path, []string{"abc&def"}); err == nil {
		t.Fatal("a duplicate JSON key hid an escaped secret")
	}
}

func TestFactorySecretScanRejectsMalformedJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), "asset.json")
	body := `{"instructions":"abc\u0026def",}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := factoryAssertNoSecrets(path, []string{"abc&def"}); err == nil {
		t.Fatal("malformed JSON bypassed the decoded-secret scan")
	}
}

func TestFactorySecretScanRejectsMalformedYAMLCommentEscape(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	body := "instructions: ok\n# apiToken: \"abc\\u0026def\" [\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := factoryAssertNoSecrets(path, []string{"abc&def"}); err == nil {
		t.Fatal("a malformed comment hid an escaped secret")
	}
}

func TestFactoryYAMLSecretValuesCollectsMappingKeysAndSpacedNames(t *testing.T) {
	path := filepath.Join(t.TempDir(), "work.yaml")
	body := "credentials: {supersecret: value}\napi key: othersecret\ninstructions: supersecret\n# apiToken: safe\n# apiToken: \"commentsecret\" [\n# apiToken: [nestedsecret] [\n# apiToken: safe [nestedsecret\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	secrets := factoryYAMLSecretValues(path)
	for _, want := range []string{"supersecret", "othersecret", "commentsecret", "nestedsecret"} {
		found := false
		for _, value := range secrets {
			if value == want {
				found = true
			}
		}
		if !found {
			t.Errorf("secret values %q do not include %q", secrets, want)
		}
	}
}

func TestFactorySecretScanRejectsDuplicateYAMLKeys(t *testing.T) {
	for _, body := range []string{"first: one\nfirst: two\n", "&key first: one\n*key: two\n", "1: one\n!!str 1: two\n"} {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := factoryAssertNoSecrets(path, nil); err == nil {
			t.Fatal("duplicate YAML keys were accepted")
		}
	}
}

func TestFactoryYAMLAliasExpansionHasBudget(t *testing.T) {
	var previous *yaml.Node
	for i := 0; i < 30; i++ {
		node := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Anchor: "a"}
		if previous == nil {
			node.Content = []*yaml.Node{{Kind: yaml.ScalarNode, Tag: "!!str", Value: "x"}}
		} else {
			node.Content = []*yaml.Node{{Kind: yaml.AliasNode, Alias: previous}, {Kind: yaml.AliasNode, Alias: previous}}
		}
		previous = node
	}
	document := &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{previous}}
	if _, err := cloneFactoryYAMLNode(document, make(map[*yaml.Node]bool)); err == nil {
		t.Fatal("exponential YAML alias expansion was not bounded")
	}
}

func TestFactorySanitizedYAMLPreservesAgentCoreGatewayTokenEnv(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "factory.yaml")
	if err := os.WriteFile(src, []byte("dispatch-agentcore-gateway-token-env: FLEET_GATEWAY_TOKEN\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "staged.yaml")
	if err := writeFactorySanitizedYAML(src, dst, nil); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "FLEET_GATEWAY_TOKEN") || strings.Contains(string(data), "[redacted]") {
		t.Fatalf("gateway token variable was corrupted: %s", data)
	}
	badSrc := filepath.Join(dir, "bad-factory.yaml")
	if err := os.WriteFile(badSrc, []byte("dispatch-agentcore-gateway-token-env: NOT A VARIABLE\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeFactorySanitizedYAML(badSrc, filepath.Join(dir, "bad-staged.yaml"), nil); err == nil {
		t.Fatal("invalid gateway token variable name was staged")
	}
}

func TestFactoryRedactionUsesLongestSecretFirst(t *testing.T) {
	if got := redactFactoryString("abcdefgh", []string{"abcd", "abcdefgh"}); got != "[redacted]" {
		t.Fatalf("redaction left a secret suffix: %q", got)
	}
}

func TestFactorySanitizedYAMLRefusesExecutableIdentitySecrets(t *testing.T) {
	for _, test := range []struct {
		name, source, body string
		workflows          bool
	}{
		{name: "item id", source: "work.yaml", body: "- id: supersecret\n  instructions: ok\n"},
		{name: "item directory", source: "work.yaml", body: "- id: item\n  dir: supersecret\n  instructions: ok\n"},
		{name: "step name", source: "workflows.yaml", body: "design:\n  - name: supersecret\n    instructions: ok\n", workflows: true},
		{name: "context id", source: "context.yaml", body: "repos:\n  - id: supersecret\n    source: owner/repo\n"},
		{name: "default workflow", source: "factory.yaml", body: "workflow:\n  default: supersecret\n"},
		{name: "startup script", source: "factory.yaml", body: "startup: supersecret\n"},
		{name: "workspace excludes", source: "factory.yaml", body: "workspace:\n  excludes: [supersecret]\n"},
		{name: "AgentCore gateway", source: "factory.yaml", body: "dispatch-agentcore-gateway: supersecret\n"},
		{name: "AgentCore region", source: "factory.yaml", body: "dispatch-agentcore-region: supersecret\n"},
		{name: "AgentCore target", source: "factory.yaml", body: "dispatch-agentcore-target: supersecret\n"},
		{name: "state region", source: "factory.yaml", body: "state:\n  region: supersecret\n"},
		{name: "workspace region", source: "factory.yaml", body: "workspace:\n  region: supersecret\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			src := filepath.Join(dir, test.source)
			if err := os.WriteFile(src, []byte(test.body), 0o600); err != nil {
				t.Fatal(err)
			}
			dst := filepath.Join(dir, "staged.yaml")
			var err error
			if test.workflows {
				err = writeFactorySanitizedWorkflowsYAML(src, dst, []string{"supersecret"})
			} else {
				err = writeFactorySanitizedYAML(src, dst, []string{"supersecret"})
			}
			if err == nil {
				t.Fatal("secret in an executable identity field was silently redacted")
			}
		})
	}
}

func TestFactoryResolvedWorkflowRefusesIdentitySecrets(t *testing.T) {
	workflows := map[string][]factory.WorkflowStep{
		"owner/repo/path": {{Name: "supersecret", Instructions: "instructions"}},
	}
	if _, err := redactFactoryResolvedWorkflows(workflows, []string{"supersecret"}); err == nil {
		t.Fatal("secret in a workflow step name was silently rewritten")
	}
	if workflows["owner/repo/path"][0].Name != "supersecret" {
		t.Fatal("redaction mutated the authored workflow")
	}
}

func TestFactoryRuntimeMetadataPreflightRejectsCredentialsAndDanglingLinks(t *testing.T) {
	dir := t.TempDir()
	metadata := filepath.Join(dir, "runtime.json")
	if err := os.WriteFile(metadata, []byte(`{"workspace":{"access_key":"raw-secret"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := validateFactoryRuntimeMetadataSource(metadata, nil); err == nil || !strings.Contains(err.Error(), "credential field") {
		t.Fatalf("runtime metadata credential preflight error = %v", err)
	}

	project := filepath.Join(dir, "project")
	path := runtime.MetadataPath(project)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "missing.json"), path); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := recordedFactoryAgentcoreDeployment(factoryDeployOptions{Project: project}, factory.FactoryConfig{}); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("dangling runtime metadata was not rejected before reading: %v", err)
	}
}

func TestFactoryBinaryFailurePrecedesAgentcoreRuntimeAndProbes(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "gateway-token-secret")
	project := runtimeProject(t)
	_, configPath, itemsPath, workflowsPath := writeAgentcoreHostedFiles(t, project)
	steps := stubFactoryHostingSeams(t)
	stubRuntimeSeams(t)
	preserveFactoryRuntimeDeploy(t)
	runtimeCalled := false
	runFactoryRuntimeDeployFn = func(runtimeDeployFlags) error {
		runtimeCalled = true
		return nil
	}
	factoryDownloadBinaryFn = func(context.Context, string, string) error {
		return errors.New("binary failed")
	}
	workspaceCalled := false
	factoryVerifyWorkspaceFn = func(workspace.Store) error {
		workspaceCalled = true
		return nil
	}
	var err error
	captureStderr(t, func() {
		_ = captureStdout(t, func() {
			err = execCmd(factoryDeployCmd(), factoryDeployArgs(configPath, itemsPath, workflowsPath, t.TempDir(), "--yes", "--gateway", "https://gateway.example/v1"))
		})
	})
	if err == nil || !strings.Contains(err.Error(), "binary failed") {
		t.Fatalf("binary failure error = %v", err)
	}
	if runtimeCalled || workspaceCalled || len(*steps) != 0 {
		t.Fatalf("runtime or probes ran after binary preflight failure: runtime=%v workspace=%v steps=%v", runtimeCalled, workspaceCalled, *steps)
	}
}

func TestFactoryBootstrapRejectsDanglingItemsSymlink(t *testing.T) {
	isolateConfig(t)
	project := filepath.Join(t.TempDir(), "not-created")
	dir, configPath, itemsPath, workflowsPath := writeAgentcoreHostedFiles(t, project)
	if err := os.Remove(itemsPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "missing-work.yaml"), itemsPath); err != nil {
		t.Fatal(err)
	}
	steps := stubFactoryHostingSeams(t)
	var err error
	captureStderr(t, func() {
		_ = captureStdout(t, func() {
			err = execCmd(factoryBootstrapCmd(), factoryDeployArgs(configPath, itemsPath, workflowsPath, t.TempDir(), "--dry-run", "--gateway", "https://gateway.example/v1"))
		})
	})
	if err == nil || !strings.Contains(err.Error(), "regular files") {
		t.Fatalf("dangling items symlink error = %v", err)
	}
	if len(*steps) != 0 {
		t.Fatalf("dangling symlink reached CDK: %v", *steps)
	}
}

func TestFactoryResolvedWorkflowRejectsCredentialReference(t *testing.T) {
	_, err := redactFactoryResolvedWorkflows(map[string][]factory.WorkflowStep{
		"https://github.com/owner/repo/path?token=secret": {{Name: "one", Instructions: "instructions"}},
	}, []string{"secret"})
	if err == nil || !strings.Contains(err.Error(), "query or fragment") {
		t.Fatalf("credential-bearing workflow reference error = %v", err)
	}
	if strings.Contains(err.Error(), "secret") {
		t.Fatalf("credential-bearing reference leaked in error: %v", err)
	}
}
