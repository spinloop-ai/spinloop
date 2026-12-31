package runtime

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	runtimeharness "github.com/spinloop-ai/spinloop/harness"
)

// WriteScaffold writes the spinloop-managed TypeScript application. Existing
// files are replaced only when they carry spinloop's generated-file marker;
// hand-written application code is never overwritten.
func WriteScaffold(project string, opts DeployOptions) error {
	if opts.Name == "" {
		return fmt.Errorf("the runtime name is required for the scaffold")
	}
	if opts.Model == "" || opts.GatewayURL == "" || opts.GatewaySecretArn == "" {
		return fmt.Errorf("the model, gateway endpoint and gateway secret ARN are required for the scaffold")
	}
	if err := ValidateDeployOptions(opts); err != nil {
		return err
	}
	dir := filepath.Join(project, "app", opts.Name)
	if err := os.MkdirAll(filepath.Join(dir, "src", "model"), 0o755); err != nil {
		return fmt.Errorf("creating the runtime scaffold directory: %v", err)
	}
	packageName := strings.ToLower(opts.Name)
	packageName = strings.NewReplacer("_", "-", ".", "-").Replace(packageName)
	if packageName == "" {
		packageName = "agent"
	}
	systemPrompt := WorkspaceContract(opts.Instructions)
	files := []generatedFile{
		{path: filepath.Join(dir, "main.ts"), asset: "main.ts", marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "src", "types.ts"), asset: "src/types.ts", marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "src", "invocation.ts"), asset: "src/invocation.ts", marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "src", "keys.ts"), asset: "src/keys.ts", marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "src", "signal.ts"), asset: "src/signal.ts", marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "src", "model", "load.ts"), asset: "src/model/load.ts", marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "src", "workspace.ts"), asset: "src/workspace.ts", marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "src", "agent.ts"), asset: "src/agent.ts", marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "src", "completion.ts"), asset: "src/completion.ts", marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "src", "main.ts"), asset: "src/main.ts", marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "package.json"), asset: "package.json", marker: `"x-spinloop-managed"`},
		{path: filepath.Join(dir, "tsconfig.json"), asset: "tsconfig.json", marker: "// spinloop-managed"},
		{path: filepath.Join(dir, ".gitignore"), asset: "gitignore", marker: "# spinloop-managed"},
		{path: filepath.Join(dir, "README.md"), asset: "README.md", marker: "# spinloop-managed", allowExisting: true},
	}
	for i := range files {
		data, err := runtimeharness.Assets.ReadFile(files[i].asset)
		if err != nil {
			return fmt.Errorf("reading embedded harness asset %s: %v", files[i].asset, err)
		}
		files[i].body = string(data)
		switch files[i].asset {
		case "src/agent.ts":
			files[i].body = strings.ReplaceAll(files[i].body, "__SYSTEM_PROMPT__", jsString(systemPrompt))
		case "src/keys.ts":
			// Preserve the generated keys.ts ending without a blank line in the source.
			files[i].body += "\n"
		case "package.json":
			files[i].body = fmt.Sprintf(files[i].body, packageName, ScaffoldContractVersion)
		}
	}
	for _, file := range files {
		if err := writeGeneratedFile(file.path, file.body, file.marker, file.allowExisting); err != nil {
			return err
		}
	}
	// npm replaced the old pnpm workspace approval file. Remove it only when
	// it is still spinloop-generated; a hand-written file is left untouched.
	if err := removeGeneratedFile(filepath.Join(dir, "pnpm-workspace.yaml"), "# spinloop-managed"); err != nil {
		return err
	}
	return nil
}

type generatedFile struct {
	path   string
	asset  string
	body   string
	marker string
	// allowExisting preserves documentation written by the AgentCore CLI.
	// Code and configuration still refuse to overwrite hand-written files.
	allowExisting bool
}

func writeGeneratedFile(path, body, marker string, allowExisting ...bool) error {
	if data, err := os.ReadFile(path); err == nil {
		if !strings.Contains(string(data), marker) {
			if len(allowExisting) > 0 && allowExisting[0] {
				return nil
			}
			return fmt.Errorf("refusing to overwrite %s: it is not a spinloop-generated file; choose another runtime name or move the hand-written file", path)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("reading the existing scaffold file %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		return fmt.Errorf("writing %s: %v", path, err)
	}
	return nil
}

func removeGeneratedFile(path, marker string) error {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading the obsolete scaffold file %s: %v", path, err)
	}
	if !strings.Contains(string(data), marker) {
		return nil
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("removing the obsolete generated file %s: %v", path, err)
	}
	return nil
}

func jsString(value string) string {
	data, _ := json.Marshal(value)
	return string(data)
}
