package runtime

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func previousV1Asset(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "previous-v1", filepath.FromSlash(name)))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// writePreviousV1Scaffold starts with the current generated application and
// restores only the files that changed between contract v1 and v2. The other
// generated files are byte-for-byte identical in the two contracts.
func writePreviousV1Scaffold(t *testing.T, project string, opts DeployOptions, flat bool) string {
	t.Helper()
	var dir string
	if flat {
		dir = writeLegacyFlatScaffold(t, project, opts)
	} else {
		if err := WriteScaffold(project, opts); err != nil {
			t.Fatal(err)
		}
		dir = filepath.Join(project, "app", opts.Name)
	}
	for _, asset := range []string{"src/types.ts", "src/workspace.ts", "src/agent.ts", "src/main.ts"} {
		body := previousV1Asset(t, asset)
		if asset == "src/agent.ts" {
			body = strings.ReplaceAll(body, "__SYSTEM_PROMPT__", jsString(WorkspaceContract(opts.Prompt)))
		}
		path := filepath.Join(dir, filepath.FromSlash(asset))
		if flat {
			path = filepath.Join(dir, filepath.FromSlash(strings.TrimPrefix(asset, "src/")))
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	packagePath := filepath.Join(dir, "package.json")
	packageName := strings.ToLower(opts.Name)
	packageName = strings.NewReplacer("_", "-", ".", "-").Replace(packageName)
	if packageName == "" {
		packageName = "agent"
	}
	body := fmt.Sprintf(previousV1Asset(t, "package.json"), packageName, LegacyScaffoldContractVersion)
	if err := os.WriteFile(packagePath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestWriteScaffoldAcceptsImmediatelyPreviousV1(t *testing.T) {
	for _, flat := range []bool{false, true} {
		name := "current layout"
		if flat {
			name = "flat legacy layout"
		}
		t.Run(name, func(t *testing.T) {
			project := t.TempDir()
			opts := testRuntimeOptions(project)
			dir := writePreviousV1Scaffold(t, project, opts, flat)
			if err := WriteScaffold(project, opts); err != nil {
				t.Fatalf("pristine contract-v1 scaffold was refused: %v", err)
			}
			data, err := os.ReadFile(filepath.Join(dir, "package.json"))
			if err != nil {
				t.Fatal(err)
			}
			var pkg struct {
				Contract int `json:"scaffoldContractVersion"`
			}
			if err := json.Unmarshal(data, &pkg); err != nil {
				t.Fatal(err)
			}
			if pkg.Contract != ScaffoldContractVersion {
				t.Fatalf("redeployed contract = %d, want %d", pkg.Contract, ScaffoldContractVersion)
			}
			if flat {
				for _, name := range []string{"types.ts", "workspace.ts", "agent.ts", "invocation.ts", "keys.ts", "signal.ts", "completion.ts", "model/load.ts"} {
					if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(name))); !os.IsNotExist(err) {
						t.Errorf("flat previous module %s remains after migration (err = %v)", name, err)
					}
				}
			}
		})
	}
}

func TestWriteScaffoldKeepsNoContextInvocationCompatible(t *testing.T) {
	project := t.TempDir()
	opts := testRuntimeOptions(project)
	if err := WriteScaffold(project, opts); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(project, "app", opts.Name, "src", "infrastructure", "http", "invocation-schema.ts"))
	if err != nil {
		t.Fatal(err)
	}
	body := string(data)
	for _, field := range []string{"contextBundle", "contextHash", "contextManifestHash"} {
		if !strings.Contains(body, field+": z.string().min(1).optional()") {
			t.Errorf("no-context invocation requires %s; schema = %s", field, body)
		}
	}
	if !strings.Contains(body, "if (!input.contextBundle && input.contextHash)") ||
		!strings.Contains(body, "if (!input.contextBundle && input.contextManifestHash)") {
		t.Error("context coordinates must remain optional as a group for older invocations")
	}
}

func TestWriteScaffoldRefusesModifiedPreviousV1(t *testing.T) {
	project := t.TempDir()
	opts := testRuntimeOptions(project)
	dir := writePreviousV1Scaffold(t, project, opts, false)
	path := filepath.Join(dir, "src", "workspace.ts")
	body := previousV1Asset(t, "src/workspace.ts") + "// local edit\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteScaffold(project, opts); err == nil || !strings.Contains(err.Error(), "modified generated file") {
		t.Fatalf("modified previous generated file error = %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != body {
		t.Fatalf("modified previous file was changed: %q, %v", after, err)
	}
}
