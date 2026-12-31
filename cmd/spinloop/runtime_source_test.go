package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRuntimeDeployInvalidHarnessManifestPrecedesProvisioning(t *testing.T) {
	calls := stubRuntimeSeams(t)
	project := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	writeRuntimeFactory(t, project, "")
	sourceDir := t.TempDir()
	if err := os.CopyFS(sourceDir, os.DirFS(runtimeTestHarnessDir(t))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourceDir, "package.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	runtimeHarnessSourceDir = func(string) (string, error) { return sourceDir, nil }
	err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath})
	if err == nil || !strings.Contains(err.Error(), "package manifest") {
		t.Fatalf("deploy error = %v", err)
	}
	if len(*calls) != 0 {
		t.Fatalf("provisioning calls occurred after source validation failure: %+v", *calls)
	}
	if _, statErr := os.Stat(filepath.Join(project, "app", "strands")); !os.IsNotExist(statErr) {
		t.Fatalf("scaffold was written after source validation failure: %v", statErr)
	}
}

func TestRuntimeDeployHarnessFetchFailurePrecedesProvisioning(t *testing.T) {
	calls := stubRuntimeSeams(t)
	project := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	writeRuntimeFactory(t, project, "")
	originalVersion := version
	version = "1.13.0"
	t.Cleanup(func() { version = originalVersion })
	var sourceRef, downloadRef string
	runtimeHarnessSourceDir = func(ref string) (string, error) {
		sourceRef = ref
		return t.TempDir(), nil
	}
	runtimeHarnessDownload = func(_ context.Context, ref, _ string) error {
		downloadRef = ref
		return errors.New("archive unavailable")
	}
	runtimeCallerAccountFn = func(context.Context, string) (string, error) {
		*calls = append(*calls, recordedCall{Args: []string{"sts"}})
		return "123456789012", nil
	}
	err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath, ref: "feature/harness"})
	if err == nil || !strings.Contains(err.Error(), "feature/harness") || !strings.Contains(err.Error(), "archive unavailable") {
		t.Fatalf("deploy error = %v", err)
	}
	if sourceRef != "feature/harness" || downloadRef != "feature/harness" {
		t.Fatalf("refs = source %q, download %q", sourceRef, downloadRef)
	}
	if len(*calls) != 0 {
		t.Fatalf("provisioning calls occurred after fetch failure: %+v", *calls)
	}
	if _, statErr := os.Stat(filepath.Join(project, "app", "strands")); !os.IsNotExist(statErr) {
		t.Fatalf("scaffold was written after fetch failure: %v", statErr)
	}
}
