package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/factory"
)

func TestFactorySupervisorStagingPreservesOnlyAssetExecutableModes(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	assetDir := filepath.Join(configDir, factory.ContextAssetsDirectory, "docs")
	if err := os.MkdirAll(assetDir, 0o755); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(assetDir, "run.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ordinary := filepath.Join(assetDir, "README.md")
	if err := os.WriteFile(ordinary, []byte("context\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Even an executable-looking source configuration must not become an
	// executable staged secret/config file through the asset mode fix.
	config := filepath.Join(configDir, factoryStagedConfigName)
	if err := os.WriteFile(config, []byte("dispatch: fargate\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(root, "bootstrap")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	supervisorDir := filepath.Join(root, "supervisor")
	if err := writeFactorySupervisorContext(supervisorDir, binary, configDir, "1.30.0"); err != nil {
		t.Fatal(err)
	}

	assertMode := func(path string, executable bool) {
		t.Helper()
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		got := info.Mode().Perm() & 0o111
		if executable && got == 0 {
			t.Errorf("%s lost its executable mode: %o", path, info.Mode().Perm())
		}
		if !executable && got != 0 {
			t.Errorf("%s unexpectedly became executable: %o", path, info.Mode().Perm())
		}
	}
	assertMode(filepath.Join(supervisorDir, factoryStagedConfigDir, factory.ContextAssetsDirectory, "docs", "run.sh"), true)
	assertMode(filepath.Join(supervisorDir, factoryStagedConfigDir, factory.ContextAssetsDirectory, "docs", "README.md"), false)
	assertMode(filepath.Join(supervisorDir, factoryStagedConfigDir, factoryStagedConfigName), false)
}
