package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/runtime"
)

func assertRuntimeDeploySourceFailure(t *testing.T, mutate func(*testing.T, string), want string) {
	t.Helper()
	calls := stubRuntimeSeams(t)
	project := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	writeRuntimeFactory(t, project, "")
	sourceDir := t.TempDir()
	if err := os.CopyFS(sourceDir, os.DirFS(runtimeTestHarnessDir(t))); err != nil {
		t.Fatal(err)
	}
	mutate(t, sourceDir)
	runtimeHarnessSourceDir = func(string) (string, error) { return sourceDir, nil }
	err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath})
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("deploy error = %v, want text %q", err, want)
	}
	if len(*calls) != 0 {
		t.Fatalf("provisioning calls occurred after source validation failure: %+v", *calls)
	}
	if _, statErr := os.Stat(filepath.Join(project, "app", "strands")); !os.IsNotExist(statErr) {
		t.Fatalf("scaffold was written after source validation failure: %v", statErr)
	}
}

func TestRuntimeDeployInvalidHarnessManifestPrecedesProvisioning(t *testing.T) {
	assertRuntimeDeploySourceFailure(t, func(t *testing.T, dir string) {
		if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
	}, "package manifest")
}

func TestRuntimeDeployInvalidHarnessSourcePrecedesProvisioning(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*testing.T, string)
		want   string
	}{
		{
			name: "empty asset",
			mutate: func(t *testing.T, dir string) {
				if err := os.WriteFile(filepath.Join(dir, "src", "agent.ts"), []byte(" \n"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			want: "empty",
		},
		{
			name: "incompatible contract",
			mutate: func(t *testing.T, dir string) {
				path := filepath.Join(dir, "package.json")
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				body := strings.Replace(string(data), fmt.Sprintf(`"scaffoldContractVersion": %d`, runtime.ScaffoldContractVersion), fmt.Sprintf(`"scaffoldContractVersion": %d`, runtime.ScaffoldContractVersion+1), 1)
				if body == string(data) {
					t.Fatal("could not construct incompatible manifest fixture")
				}
				if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			want: "contract",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertRuntimeDeploySourceFailure(t, tc.mutate, tc.want)
		})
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
