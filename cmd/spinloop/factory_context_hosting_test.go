package main

import (
	"archive/zip"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/factory"
	"github.com/spinloop-ai/spinloop/internal/factorycontext"
)

func TestFactoryStageZipIncludesImmutableContextAssets(t *testing.T) {
	isolateConfig(t)
	_, configPath, itemsPath, workflowsPath := writeHostedFactoryFiles(t)
	mustWrite(t, filepath.Join(filepath.Dir(configPath), factoryStagedContextName), `skills:
  - id: docs
    source: owner/skills
`)
	mustWrite(t, workflowsPath, `design:
  steps:
    - name: implement
      instructions: implement the parser fix
  context: [docs]
`)
	in, err := loadFactoryDeployInput(factoryDeployOptions{ConfigPath: configPath, ItemsPath: itemsPath, WorkflowsPath: workflowsPath})
	if err != nil {
		t.Fatal(err)
	}
	oldStage := factoryStageContextAssetsFn
	factoryStageContextAssetsFn = func(registry factorycontext.Registry, configDir string) (*factory.ContextManifest, error) {
		if len(registry.Skills) != 1 || registry.Skills[0].ID != "docs" {
			t.Fatalf("staged registry = %#v", registry)
		}
		asset := filepath.Join(configDir, factory.ContextAssetsDirectory, "docs")
		if err := os.MkdirAll(asset, 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(asset, "README.md"), []byte("context\n"), 0o644); err != nil {
			return nil, err
		}
		manifest := factory.NewContextManifest([]factory.ContextItem{{
			ID: "docs", Kind: factory.ContextSkillKind, Source: "owner/skills",
			Repository: "https://github.com/owner/skills.git", Path: "skills", Commit: strings.Repeat("a", 40),
			Destination: ".agents/skills", ContentHash: strings.Repeat("b", 64),
			Skills: []factory.ContextSkill{{Name: "foo", Path: "skills/foo", Destination: ".agents/skills/foo", ContentHash: strings.Repeat("c", 64)}},
		}})
		data, err := json.Marshal(manifest)
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(configDir, factory.ContextManifestFile), data, 0o644); err != nil {
			return nil, err
		}
		return manifest, nil
	}
	t.Cleanup(func() { factoryStageContextAssetsFn = oldStage })

	stagingDir, err := stageFactoryAsset(context.Background(), factoryStageOptions{
		Input: in, Version: "1.30.0", GatewayURL: "https://gateway.example/",
		GatewayTokenEnv: "OPENAI_API_KEY", APIToken: "factory-api-token-secret", GatewayToken: "gateway-token-secret",
	}, func(_ context.Context, _ string, dest string) error {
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
	names := map[string]bool{}
	for _, file := range reader.File {
		names[file.Name] = true
	}
	for _, want := range []string{
		"config/context.yaml", "config/context-manifest.json",
		"config/context-assets/docs/README.md",
	} {
		if !names[want] {
			t.Errorf("ZIP missing %s; has %v", want, names)
		}
	}
	for _, path := range []string{
		filepath.Join(stagingDir, "supervisor", "config", factoryStagedContextName),
		filepath.Join(stagingDir, "supervisor", "config", factory.ContextManifestFile),
		filepath.Join(stagingDir, "supervisor", "config", factory.ContextAssetsDirectory, "docs", "README.md"),
	} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("supervisor asset %s: %v", path, err)
		}
	}
	dockerfile, err := os.ReadFile(filepath.Join(stagingDir, "supervisor", "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(dockerfile), "chmod -R a-w /var/task/config") || strings.Contains(string(dockerfile), "chown -R agent:agent /item /var/task/config") {
		t.Fatalf("supervisor context is writable by the harness:\n%s", dockerfile)
	}
}

func TestFactoryStageContextFailurePrecedesBinaryAndZip(t *testing.T) {
	isolateConfig(t)
	_, configPath, itemsPath, workflowsPath := writeHostedFactoryFiles(t)
	mustWrite(t, filepath.Join(filepath.Dir(configPath), factoryStagedContextName), `repos:
  - id: missing
    source: owner/missing
`)
	in, err := loadFactoryDeployInput(factoryDeployOptions{ConfigPath: configPath, ItemsPath: itemsPath, WorkflowsPath: workflowsPath})
	if err != nil {
		t.Fatal(err)
	}
	oldStage := factoryStageContextAssetsFn
	factoryStageContextAssetsFn = func(factorycontext.Registry, string) (*factory.ContextManifest, error) {
		return nil, os.ErrNotExist
	}
	t.Cleanup(func() { factoryStageContextAssetsFn = oldStage })
	binaryCalled := false
	_, err = stageFactoryAsset(context.Background(), factoryStageOptions{Input: in, Version: "1.30.0"}, func(context.Context, string, string) error {
		binaryCalled = true
		return nil
	}, func(context.Context, string, string) error {
		binaryCalled = true
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "staging hosted context") {
		t.Fatalf("context staging error = %v", err)
	}
	if binaryCalled {
		t.Fatal("binary download/build ran before context preflight failed")
	}
}
