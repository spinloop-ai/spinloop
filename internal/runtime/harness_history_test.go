package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteScaffoldMigratesHistoricalModelLoad(t *testing.T) {
	legacy := harnessTestAsset(t, "src/__test__/support/legacy-model-load.ts")
	for _, flat := range []bool{false, true} {
		name := "current layout"
		if flat {
			name = "flat legacy layout"
		}
		t.Run(name, func(t *testing.T) {
			project := t.TempDir()
			opts := testRuntimeOptions(project)
			if err := WriteScaffold(project, opts); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(project, "app", "strands")
			path := filepath.Join(dir, "src", "model", "load.ts")
			if flat {
				path = filepath.Join(dir, "model", "load.ts")
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := WriteScaffold(project, opts); err != nil {
				t.Fatalf("pristine historical model was refused: %v", err)
			}
			if flat {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("flat historical model was not migrated: %v", err)
				}
			}
			current, err := os.ReadFile(filepath.Join(dir, "src", "model", "load.ts"))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(current), "configString('SPINLOOP_MODEL', 'model')") {
				t.Error("historical model was not replaced with the current implementation")
			}
		})
	}
}

func TestWriteScaffoldRefusesModifiedHistoricalModelLoad(t *testing.T) {
	project := t.TempDir()
	opts := testRuntimeOptions(project)
	if err := WriteScaffold(project, opts); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(project, "app", "strands", "src", "model", "load.ts")
	modified := harnessTestAsset(t, "src/__test__/support/legacy-model-load.ts") + "// local edit\n"
	if err := os.WriteFile(path, []byte(modified), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteScaffold(project, opts); err == nil || !strings.Contains(err.Error(), "modified generated file") {
		t.Fatalf("modified historical model error = %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != modified {
		t.Fatalf("modified historical model was changed: %q, %v", after, err)
	}
}

func TestWriteScaffoldNormalizesOnlyHistoricalPromptAssignment(t *testing.T) {
	legacy := harnessTestAsset(t, "src/__test__/support/legacy-agent.ts")
	for _, tc := range []struct {
		name        string
		replacement string
		wantRefusal bool
	}{
		{name: "pristine prompt change", replacement: `"Updated prompt"`},
		{name: "trailing code is a local edit", replacement: `"prompt"; malicious();`, wantRefusal: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			project := t.TempDir()
			opts := testRuntimeOptions(project)
			if err := WriteScaffold(project, opts); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(project, "app", "strands", "src", "agent.ts")
			body := strings.Replace(legacy, "__SYSTEM_PROMPT__", tc.replacement, 1)
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			err := WriteScaffold(project, opts)
			if tc.wantRefusal {
				if err == nil {
					t.Fatal("trailing code on the prompt assignment was overwritten")
				}
				after, readErr := os.ReadFile(path)
				if readErr != nil || string(after) != body {
					t.Fatalf("modified prompt assignment was changed: %q, %v", after, readErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("pristine historical prompt was refused: %v", err)
			}
		})
	}
}

func TestWriteScaffoldAcceptsHistoricalPackageManifest(t *testing.T) {
	project := t.TempDir()
	opts := testRuntimeOptions(project)
	if err := WriteScaffold(project, opts); err != nil {
		t.Fatal(err)
	}
	source := harnessTestAsset(t, "package.json")
	legacy := strings.Replace(source, `"name": "spinloop-runtime"`, `"name": "strands"`, 1)
	path := filepath.Join(project, "app", "strands", "package.json")
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteScaffold(project, opts); err != nil {
		t.Fatalf("pristine historical package manifest was refused: %v", err)
	}
}
