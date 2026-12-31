package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
)

func writeRuntimeNPMTestJSON(t *testing.T, path string, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRuntimeNPMInstallIsolatesWorkspaceAndSkipsLifecycleScripts(t *testing.T) {
	if _, err := exec.LookPath("npm"); err != nil {
		t.Skip("npm is not available for the install integration test")
	}
	parent := t.TempDir()
	child := filepath.Join(parent, "app", "agent")
	dep := filepath.Join(parent, "dep")
	canary := filepath.Join(parent, "postinstall-ran")
	writeRuntimeNPMTestJSON(t, filepath.Join(parent, "package.json"), map[string]any{
		"name": "parent", "private": true, "workspaces": []string{"app/*"},
	})
	script := fmt.Sprintf("node -e \"require('fs').writeFileSync(%s, 'ran')\"", strconv.Quote(canary))
	writeRuntimeNPMTestJSON(t, filepath.Join(dep, "package.json"), map[string]any{
		"name": "dep", "version": "1.0.0", "scripts": map[string]string{"postinstall": script},
	})
	if err := os.WriteFile(filepath.Join(dep, "index.js"), []byte("module.exports = 1;\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeRuntimeNPMTestJSON(t, filepath.Join(child, "package.json"), map[string]any{
		"name": "agent", "version": "1.0.0", "private": true,
		"dependencies": map[string]string{"dep": "file:../../dep"},
	})
	stale := filepath.Join(child, "node_modules", ".pnpm", "old", "marker")
	if err := os.MkdirAll(filepath.Dir(stale), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, []byte("old pnpm artifact\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(child, "pnpm-lock.yaml"), []byte("lockfileVersion: '9.0'\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	env := append(os.Environ(), "AWS_ACCESS_KEY_ID=runtime-npm-canary")
	if err := runRuntimeNPMInstall(child, env); err != nil {
		t.Fatalf("runRuntimeNPMInstall: %v", err)
	}
	for _, path := range []string{
		filepath.Join(child, "node_modules", "dep"),
		filepath.Join(child, "package-lock.json"),
	} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("expected npm output %s: %v", path, err)
		}
	}
	for _, path := range []string{
		filepath.Join(parent, "package-lock.json"),
		filepath.Join(parent, "node_modules"),
		canary,
		filepath.Join(child, "pnpm-lock.yaml"),
		filepath.Join(child, "node_modules", ".pnpm"),
	} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("unexpected path %s (err = %v)", path, err)
		}
	}
}

func TestRuntimeNPMInstallRestoresPnpmArtifactsOnFailure(t *testing.T) {
	child := t.TempDir()
	stale := filepath.Join(child, "node_modules", ".pnpm", "old", "marker")
	if err := os.MkdirAll(filepath.Dir(stale), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, []byte("old pnpm artifact\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(child, "pnpm-lock.yaml")
	if err := os.WriteFile(lock, []byte("lockfileVersion: '9.0'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	npmLock := filepath.Join(child, "package-lock.json")
	if err := os.WriteFile(npmLock, []byte("original npm lock\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	script := "#!/bin/sh\nmkdir -p node_modules/partial\nprintf 'partial\\n' > node_modules/partial/marker\nprintf 'partial lock\\n' > package-lock.json\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "npm"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	path := bin + string(os.PathListSeparator) + os.Getenv("PATH")
	t.Setenv("PATH", path)
	if err := runRuntimeNPMInstall(child, []string{"PATH=" + path}); err == nil {
		t.Fatal("expected the fake npm installation to fail")
	}
	for path, want := range map[string]string{stale: "old pnpm artifact\n", lock: "lockfileVersion: '9.0'\n", npmLock: "original npm lock\n"} {
		data, err := os.ReadFile(path)
		if err != nil || string(data) != want {
			t.Errorf("artifact %s was not restored: %q, %v", path, data, err)
		}
	}
	if _, err := os.Stat(filepath.Join(child, "node_modules", "partial", "marker")); !os.IsNotExist(err) {
		t.Errorf("partial npm output remains after rollback (err = %v)", err)
	}
}
