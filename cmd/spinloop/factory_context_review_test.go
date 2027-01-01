package main

import (
	"archive/zip"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/spinloop-ai/spinloop/internal/cloud"
	"github.com/spinloop-ai/spinloop/internal/factory"
	"github.com/spinloop-ai/spinloop/internal/factorycontext"
	"github.com/spinloop-ai/spinloop/internal/workspace"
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
