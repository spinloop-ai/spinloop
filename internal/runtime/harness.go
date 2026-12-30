package runtime

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
		{path: filepath.Join(dir, "src", "types.ts"), body: typesTS, marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "src", "invocation.ts"), body: invocationTS, marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "src", "keys.ts"), body: keysTS, marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "src", "signal.ts"), body: signalTS, marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "src", "model", "load.ts"), body: modelLoadTS, marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "src", "workspace.ts"), body: workspaceTS, marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "src", "agent.ts"), body: strings.ReplaceAll(agentTS, "__SYSTEM_PROMPT__", jsString(systemPrompt)), marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "src", "completion.ts"), body: completionTS, marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "src", "main.ts"), body: mainTS, marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "package.json"), body: fmt.Sprintf(packageJSONTemplate, packageName, ScaffoldContractVersion), marker: `"x-spinloop-managed"`},
		{path: filepath.Join(dir, "tsconfig.json"), body: tsconfigJSON, marker: "// spinloop-managed"},
		{path: filepath.Join(dir, ".gitignore"), body: gitignore, marker: "# spinloop-managed"},
		{path: filepath.Join(dir, "README.md"), body: readmeMD, marker: "# spinloop-managed", allowExisting: true},
	}
	for _, file := range files {
		if err := writeGeneratedFile(file.path, file.body, file.marker, file.allowExisting); err != nil {
			return err
		}
	}
	return nil
}

type generatedFile struct {
	path   string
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

func jsString(value string) string {
	data, _ := json.Marshal(value)
	return string(data)
}

// Harness assets are ordinary source files embedded into the binary at build time.
//
//go:embed harness/src/types.ts
var typesTS string

//go:embed harness/src/invocation.ts
var invocationTS string

//go:embed harness/src/keys.ts
var keysTSAsset string

// Preserve the generated keys.ts ending without a blank line in the source.
var keysTS = keysTSAsset + "\n"

//go:embed harness/src/signal.ts
var signalTS string

//go:embed harness/src/model/load.ts
var modelLoadTS string

//go:embed harness/src/workspace.ts
var workspaceTS string

//go:embed harness/src/agent.ts
var agentTS string

//go:embed harness/src/completion.ts
var completionTS string

//go:embed harness/src/main.ts
var mainTS string

//go:embed harness/package.json
var packageJSONTemplate string

//go:embed harness/tsconfig.json
var tsconfigJSON string

//go:embed harness/gitignore
var gitignore string

//go:embed harness/README.md
var readmeMD string
