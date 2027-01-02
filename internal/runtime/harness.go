package runtime

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	runtimeharness "github.com/spinloop-ai/spinloop/harness"
)

// WriteScaffold writes the spinloop-managed TypeScript application from the
// embedded assets used by local callers and tests. Deployment uses
// WriteScaffoldFromDir so it can write the source retrieved at deploy time.
func WriteScaffold(project string, opts DeployOptions) error {
	return writeScaffold(project, opts, runtimeharness.Assets)
}

// WriteScaffoldFromDir writes the application from a downloaded harness
// directory. The source is read before the transaction starts, and existing
// files are replaced only when they carry spinloop's generated-file marker.
func WriteScaffoldFromDir(project string, opts DeployOptions, sourceDir string) error {
	if sourceDir == "" {
		return fmt.Errorf("the harness source directory is required for the scaffold")
	}
	return writeScaffold(project, opts, os.DirFS(sourceDir))
}

// ValidateScaffoldSource performs source asset and manifest validation without
// changing the application or requiring deployment secrets. Deploy calls it
// before AWS provisioning so an invalid downloaded source cannot cause partial
// resources.
func ValidateScaffoldSource(sourceDir string) error {
	if sourceDir == "" {
		return fmt.Errorf("the harness source directory is required for the scaffold")
	}
	files := scaffoldFileDefinitions("", "")
	for i := range files {
		if files[i].asset == "spinloop.config.json" {
			// This file is generated from deployment options, not downloaded.
			files[i].body = "{}"
		}
	}
	_, err := readScaffoldFiles(files, os.DirFS(sourceDir), "spinloop-runtime", "")
	return err
}

func scaffoldFileDefinitions(dir, configBody string) []generatedFile {
	return []generatedFile{
		{path: filepath.Join(dir, "main.ts"), asset: "main.ts", marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "src", "types.ts"), asset: "src/types.ts", marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "src", "config.ts"), asset: "src/config.ts", marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "src", "invocation.ts"), asset: "src/invocation.ts", marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "src", "keys.ts"), asset: "src/keys.ts", marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "src", "signal.ts"), asset: "src/signal.ts", marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "src", "model", "load.ts"), asset: "src/model/load.ts", marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "src", "workspace.ts"), asset: "src/workspace.ts", marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "src", "agent.ts"), asset: "src/agent.ts", marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "src", "shell.ts"), asset: "src/shell.ts", marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "src", "completion.ts"), asset: "src/completion.ts", marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "src", "domain", "attempt.ts"), asset: "src/domain/attempt.ts", marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "src", "domain", "active-attempts.ts"), asset: "src/domain/active-attempts.ts", marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "src", "domain", "signals.ts"), asset: "src/domain/signals.ts", marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "src", "application", "ports.ts"), asset: "src/application/ports.ts", marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "src", "application", "attempt-delivery.ts"), asset: "src/application/attempt-delivery.ts", marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "src", "application", "attempt-execution.ts"), asset: "src/application/attempt-execution.ts", marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "src", "infrastructure", "http", "invocation-schema.ts"), asset: "src/infrastructure/http/invocation-schema.ts", marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "src", "infrastructure", "http", "server.ts"), asset: "src/infrastructure/http/server.ts", marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "src", "main.ts"), asset: "src/main.ts", marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "package.json"), asset: "package.json", marker: `"x-spinloop-managed"`},
		{path: filepath.Join(dir, "spinloop.config.json"), asset: "spinloop.config.json", marker: `"x-spinloop-managed"`, body: configBody},
		{path: filepath.Join(dir, "tsconfig.json"), asset: "tsconfig.json", marker: "// spinloop-managed"},
		{path: filepath.Join(dir, ".gitignore"), asset: "gitignore", marker: "# spinloop-managed"},
		{path: filepath.Join(dir, "README.md"), asset: "README.md", marker: "# spinloop-managed", allowExisting: true},
	}
}

func prepareScaffoldFiles(project string, opts DeployOptions, assets fs.FS) ([]generatedFile, map[string]string, error) {
	if opts.Name == "" {
		return nil, nil, fmt.Errorf("the runtime name is required for the scaffold")
	}
	if opts.Model == "" || opts.GatewayURL == "" || opts.GatewaySecretArn == "" {
		return nil, nil, fmt.Errorf("the model, gateway endpoint and gateway secret ARN are required for the scaffold")
	}
	if err := ValidateDeployOptions(opts); err != nil {
		return nil, nil, err
	}
	dir := filepath.Join(project, "app", opts.Name)
	packageName := harnessPackageName(opts.Name)
	systemPrompt := WorkspaceContract(opts.Prompt)
	configBody, err := marshalHarnessConfig(opts, packageName, systemPrompt)
	if err != nil {
		return nil, nil, err
	}
	files := scaffoldFileDefinitions(dir, string(configBody))
	bodyByAsset, err := readScaffoldFiles(files, assets, packageName, systemPrompt)
	if err != nil {
		return nil, nil, err
	}
	return files, bodyByAsset, nil
}

func readScaffoldFiles(files []generatedFile, assets fs.FS, packageName, systemPrompt string) (map[string]string, error) {
	bodyByAsset := make(map[string]string, len(files))
	for i := range files {
		if files[i].body == "" {
			data, err := fs.ReadFile(assets, files[i].asset)
			if err != nil {
				return nil, fmt.Errorf("reading harness asset %s: %v", files[i].asset, err)
			}
			if strings.TrimSpace(string(data)) == "" {
				return nil, fmt.Errorf("harness asset %s is empty", files[i].asset)
			}
			files[i].body = string(data)
			switch files[i].asset {
			case "src/agent.ts":
				files[i].body = strings.ReplaceAll(files[i].body, "__SYSTEM_PROMPT__", jsString(systemPrompt))
			case "src/keys.ts":
				// Preserve the generated keys.ts ending without a blank line in the source.
				files[i].body += "\n"
			case "package.json":
				legacy := strings.Replace(files[i].body, `"name": "spinloop-runtime"`, `"name": `+jsString(packageName), 1)
				legacy = strings.Replace(legacy, `"scaffoldContractVersion": 1`, fmt.Sprintf(`"scaffoldContractVersion": %d`, ScaffoldContractVersion), 1)
				files[i].legacyBody = legacy
				rendered, err := renderPackageManifest([]byte(files[i].body), packageName)
				if err != nil {
					return nil, err
				}
				files[i].body = rendered
			}
		}
		bodyByAsset[files[i].asset] = files[i].body
	}
	return bodyByAsset, nil
}

func writeScaffold(project string, opts DeployOptions, assets fs.FS) error {
	files, bodyByAsset, err := prepareScaffoldFiles(project, opts, assets)
	if err != nil {
		return err
	}
	dir := filepath.Join(project, "app", opts.Name)
	mutations := make([]scaffoldMutation, 0, len(files)+10)
	for _, file := range files {
		state, err := readScaffoldFileState(file.path)
		if err != nil {
			return err
		}
		if state.exists {
			if file.allowExisting && !strings.Contains(string(state.data), file.marker) {
				continue
			}
			if !strings.Contains(string(state.data), file.marker) {
				return fmt.Errorf("refusing to overwrite %s: it is not a spinloop-generated file; choose another runtime name or move the hand-written file", file.path)
			}
			if !scaffoldFileBodyMatches(file, string(state.data), bodyByAsset) {
				return fmt.Errorf("refusing to overwrite modified generated file %s: it has local changes; choose another runtime name or move the file", file.path)
			}
		}
		mutations = append(mutations, scaffoldMutation{path: file.path, body: []byte(file.body), state: state})
	}

	// The flat layout predates src/. Pristine generated modules can be moved to
	// the new layout; a hand-written or locally edited module must be refused
	// rather than silently bypassed by the new src implementation.
	for _, asset := range []string{
		"src/types.ts", "src/invocation.ts", "src/keys.ts", "src/signal.ts",
		"src/model/load.ts", "src/workspace.ts", "src/agent.ts", "src/shell.ts", "src/completion.ts",
	} {
		path := filepath.Join(dir, filepath.FromSlash(strings.TrimPrefix(asset, "src/")))
		state, err := readScaffoldFileState(path)
		if err != nil {
			return err
		}
		if !state.exists {
			continue
		}
		if !legacyScaffoldBodyMatches(asset, string(state.data), bodyByAsset[asset]) {
			if strings.Contains(string(state.data), "// spinloop-managed") {
				return fmt.Errorf("refusing to migrate modified legacy file %s: it has local changes; choose another runtime name or move the file", path)
			}
			return fmt.Errorf("refusing to overwrite hand-written legacy file %s: choose another runtime name or move the file", path)
		}
		mutations = append(mutations, scaffoldMutation{path: path, remove: true, state: state})
	}

	const legacyPNPMWorkspace = "# spinloop-managed by spinloop runtime deploy.\nallowBuilds:\n  esbuild: true\n"
	workspacePath := filepath.Join(dir, "pnpm-workspace.yaml")
	state, err := readScaffoldFileState(workspacePath)
	if err != nil {
		return err
	}
	if state.exists {
		switch {
		case string(state.data) == legacyPNPMWorkspace:
			mutations = append(mutations, scaffoldMutation{path: workspacePath, remove: true, state: state})
		case strings.Contains(string(state.data), "# spinloop-managed"):
			return fmt.Errorf("refusing to remove modified legacy file %s: it has local changes; choose another runtime name or move the file", workspacePath)
		}
	}

	transaction := scaffoldTransaction{}
	for _, mutation := range mutations {
		if err := transaction.apply(mutation); err != nil {
			return transaction.rollback(err)
		}
	}
	return nil
}

type generatedFile struct {
	path       string
	asset      string
	body       string
	legacyBody string
	marker     string
	// allowExisting preserves documentation written by the AgentCore CLI.
	// Code and configuration still refuse to overwrite hand-written files.
	allowExisting bool
}

const legacyScaffoldReadme = `# spinloop-managed custom Runtime V2 agent

This application is generated by spinloop runtime deploy. It serves
POST /invocations and GET /ping on port 8080 (or PORT). Invocation
acceptance is asynchronous; the factory completion API is the durable
completion boundary. Do not add credentials to this directory.

Run npm install, then agentcore build and agentcore deploy from the
containing AgentCore project.
`

// previousScaffoldSHA256 identifies the exact generated files from the
// pre-simplification scaffold. It lets a pristine generated application be
// redeployed without treating a local edit as generated content.
var previousScaffoldSHA256 = map[string]string{
	"src/agent.ts":      "8c235e2a7f5fea58b565e15aa5b709fcb141196bafa141f59368e6730e7384a3",
	"src/completion.ts": "5c6775e3058131f4c4a8394c548b9cf45c926c86eb0efc93678a7c5536fba6d3",
	"src/invocation.ts": "031b97ead245752e1aada3454e1dc09f7887c2ca32b5f1cdc7b8c41f98bfe687",
	"src/keys.ts":       "c4076d7497c95daedb72bec30a1df32ca09d6f648cafa419029dcf35b6762bd0",
	"src/main.ts":       "7687c7931afa663105f5a7319b4bd8f5da95ec5a1fa3eaae9c7c2be11d1c00cd",
	"src/types.ts":      "135eb8ccff36386679fbf7db4ed7bb47ead4570a2d4dc043e439910d3962f349",
	"src/workspace.ts":  "bc657c81cc2d1a0fc184990cb586a44fc9e794441416f6315ec2a24dad516b84",
}

// historicalScaffoldSHA256 covers the exact generated files immediately before
// the config-driven scaffold change. Keep these as exact hashes: a marker or a
// similar file is never sufficient to authorize overwriting local edits.
var historicalScaffoldSHA256 = map[string]string{
	"main.ts":           "9a47ae719a0d3864c72046011bc73ae2969c877c8c1a307a43e201e84d73ffef",
	"README.md":         "71c7e89bd42ef05aa77c48e32c8e9a8a15bc90bad284f78b0ac101dd18c9f1ee",
	"src/agent.ts":      "c1ad44946bf07faed39d0523a55f383d7860d23e0d989f3c5f61bc5fc205843a",
	"src/completion.ts": "28407c484466aea6aa3cb680e368820263d96753e3ac741e6c2d7130379461dc",
	"src/invocation.ts": "5435a8bf15e58c29f72ec9472c7860b14b11d91f6768308599008b7c4f915cf7",
	"src/keys.ts":       "2363e9a8066d638055d8202dfe9f8974101425705bb887ee0748a5af21843749",
	"src/main.ts":       "c46483b7056e2078181ff53f80ad57a13f7acfb4784f7d17824bd27a484c1462",
	"src/model/load.ts": "be25b370714883a239ef4329a5d08488d6511c6b7e9017c10a5cff6d9844cd6a",
	"src/signal.ts":     "2ef3d5e4492aba6133c34e2ce8bcf4dd3dbbdecfc9cbd0eb4329966ef489d58f",
	"src/types.ts":      "3c8602b91e54736362a9e031b9a0d549ab32fa90277ed8ed6456286532cef865",
	"src/workspace.ts":  "827838796bc790d01a674c7acc18f27151509ba68712fa018273db37e89a28f5",
	"tsconfig.json":     "7d5768017aa808d0e1927c31f5f4e1c8d423651a6d84f027e6cf484e1765fb5c",
	"gitignore":         "013089adcb512e0f3e201fc10491df30648a576dc49093b3ad108d27c319a486",
}

func previousScaffoldBodyMatches(asset, actual string) bool {
	if asset == "src/agent.ts" {
		actual = normalizeLegacyAgentPrompt(actual)
	}
	actualHash := fmt.Sprintf("%x", sha256.Sum256([]byte(actual)))
	if expected, ok := previousScaffoldSHA256[asset]; ok && actualHash == expected {
		return true
	}
	expected, ok := historicalScaffoldSHA256[asset]
	return ok && actualHash == expected
}

// scaffoldFileBodyMatches recognises pristine current files and the known
// generated legacy variants. A marker alone is not proof that a file is
// unchanged: local edits must be refused rather than silently discarded.
func scaffoldFileBodyMatches(file generatedFile, actual string, bodyByAsset map[string]string) bool {
	if actual == file.body || previousScaffoldBodyMatches(file.asset, actual) {
		return true
	}
	switch file.asset {
	case "src/agent.ts":
		return normalizeLegacyAgentPrompt(actual) == normalizeLegacyAgentPrompt(file.body)
	case "main.ts":
		return actual == bodyByAsset["src/main.ts"] || previousScaffoldBodyMatches("src/main.ts", actual) || previousScaffoldBodyMatches("main.ts", actual)
	case "tsconfig.json":
		legacy := strings.Replace(file.body, `"include": ["main.ts", "src/**/*.ts"]`, `"include": ["**/*.ts"]`, 1)
		return actual == legacy
	case "package.json":
		if packageManifestMatches(actual, file.body) {
			return true
		}
		bodies := []string{file.body}
		if file.legacyBody != "" && file.legacyBody != file.body {
			bodies = append(bodies, file.legacyBody)
		}
		for _, body := range bodies {
			if actual == body {
				return true
			}
			legacy := strings.Replace(body, "  \"main\": \"main.ts\",\n", "  \"main\": \"main.ts\",\n  \"packageManager\": \"pnpm@10.33.0\",\n", 1)
			if actual == legacy {
				return true
			}
		}
		return false
	case "spinloop.config.json":
		return validHarnessConfig(actual)
	case "README.md":
		return actual == legacyScaffoldReadme
	default:
		return false
	}
}

// packageManifestMatches recognises deployment-owned contract migration and
// harmless JSON formatting changes. Every other field must be identical;
// local dependency, script or metadata edits remain refusal cases.
func packageManifestMatches(actual, expected string) bool {
	var actualDocument, expectedDocument map[string]any
	if err := json.Unmarshal([]byte(actual), &actualDocument); err != nil {
		return false
	}
	if err := json.Unmarshal([]byte(expected), &expectedDocument); err != nil {
		return false
	}
	actualContract, actualOK := actualDocument["scaffoldContractVersion"].(float64)
	expectedContract, expectedOK := expectedDocument["scaffoldContractVersion"].(float64)
	if !actualOK || !expectedOK {
		return false
	}
	legacyOnly := int(actualContract) == LegacyScaffoldContractVersion && int(expectedContract) == ScaffoldContractVersion
	if int(actualContract) != int(expectedContract) && !legacyOnly {
		return false
	}
	if legacyOnly {
		delete(actualDocument, "scaffoldContractVersion")
		delete(expectedDocument, "scaffoldContractVersion")
		// Contract v1 predates the YAML parser used by skill frontmatter.
		// Accept that exact dependency-list transition, but no other edit.
		actualDependencies, actualHasDependencies := actualDocument["dependencies"].(map[string]any)
		expectedDependencies, expectedHasDependencies := expectedDocument["dependencies"].(map[string]any)
		if actualHasDependencies && expectedHasDependencies {
			if _, actualHasYAML := actualDependencies["yaml"]; !actualHasYAML {
				delete(expectedDependencies, "yaml")
			}
		}
	}
	actualCanonical, err := json.Marshal(actualDocument)
	if err != nil {
		return false
	}
	expectedCanonical, err := json.Marshal(expectedDocument)
	if err != nil {
		return false
	}
	return bytes.Equal(actualCanonical, expectedCanonical)
}

func legacyScaffoldBodyMatches(asset, actual, expected string) bool {
	if previousScaffoldBodyMatches(asset, actual) {
		return true
	}
	if asset == "src/agent.ts" {
		actual = normalizeLegacyAgentPrompt(actual)
		expected = normalizeLegacyAgentPrompt(expected)
	}
	return actual == expected
}

// Prompts are deployment-owned and may change between redeploys. Normalize
// only that generated assignment when recognising a pristine legacy agent.ts.
func normalizeLegacyAgentPrompt(body string) string {
	const prefix = "const SYSTEM_PROMPT = "
	lines := strings.Split(body, "\n")
	for i, line := range lines {
		if !strings.HasPrefix(line, prefix) || !strings.HasSuffix(line, ";") {
			continue
		}
		literal := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(line, prefix), ";"))
		var value any
		if err := json.Unmarshal([]byte(literal), &value); err != nil {
			continue
		}
		if _, ok := value.(string); !ok {
			continue
		}
		lines[i] = prefix + "__SYSTEM_PROMPT__;"
	}
	return strings.Join(lines, "\n")
}

type scaffoldFileState struct {
	data   []byte
	mode   os.FileMode
	exists bool
}

type scaffoldMutation struct {
	path   string
	body   []byte
	remove bool
	state  scaffoldFileState
}

type scaffoldTransaction struct {
	applied     []scaffoldMutation
	createdDirs []string
}

func readScaffoldFileState(path string) (scaffoldFileState, error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return scaffoldFileState{}, nil
	}
	if err != nil {
		return scaffoldFileState{}, fmt.Errorf("reading the existing scaffold file %s: %v", path, err)
	}
	if !info.Mode().IsRegular() {
		return scaffoldFileState{}, fmt.Errorf("refusing to use non-regular scaffold file %s", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return scaffoldFileState{}, fmt.Errorf("reading the existing scaffold file %s: %v", path, err)
	}
	return scaffoldFileState{data: data, mode: info.Mode().Perm(), exists: true}, nil
}

func (tx *scaffoldTransaction) apply(mutation scaffoldMutation) error {
	tx.applied = append(tx.applied, mutation)
	if mutation.remove {
		if err := os.Remove(mutation.path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("removing the obsolete generated file %s: %v", mutation.path, err)
		}
		return nil
	}
	if err := tx.makeDirs(filepath.Dir(mutation.path)); err != nil {
		return err
	}
	if err := os.WriteFile(mutation.path, mutation.body, 0o600); err != nil {
		return fmt.Errorf("writing %s: %v", mutation.path, err)
	}
	return nil
}

func (tx *scaffoldTransaction) makeDirs(path string) error {
	missing := make([]string, 0)
	for current := path; ; current = filepath.Dir(current) {
		if _, err := os.Stat(current); err == nil {
			break
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("checking the scaffold directory %s: %v", current, err)
		}
		missing = append(missing, current)
		if parent := filepath.Dir(current); parent == current {
			break
		}
	}
	for i := len(missing) - 1; i >= 0; i-- {
		tx.createdDirs = append(tx.createdDirs, missing[i])
	}
	if err := os.MkdirAll(path, 0o755); err != nil {
		return fmt.Errorf("creating the runtime scaffold directory %s: %v", path, err)
	}
	return nil
}

func (tx *scaffoldTransaction) rollback(cause error) error {
	var errs []error
	for i := len(tx.applied) - 1; i >= 0; i-- {
		mutation := tx.applied[i]
		if mutation.state.exists {
			if err := os.WriteFile(mutation.path, mutation.state.data, mutation.state.mode); err != nil {
				errs = append(errs, fmt.Errorf("restoring %s: %v", mutation.path, err))
				continue
			}
			if err := os.Chmod(mutation.path, mutation.state.mode); err != nil {
				errs = append(errs, fmt.Errorf("restoring permissions on %s: %v", mutation.path, err))
			}
		} else if err := os.Remove(mutation.path); err != nil && !os.IsNotExist(err) {
			errs = append(errs, fmt.Errorf("removing the partial scaffold file %s: %v", mutation.path, err))
		}
	}
	for i := len(tx.createdDirs) - 1; i >= 0; i-- {
		if err := os.Remove(tx.createdDirs[i]); err != nil && !os.IsNotExist(err) {
			errs = append(errs, fmt.Errorf("removing the partial scaffold directory %s: %v", tx.createdDirs[i], err))
		}
	}
	return errors.Join(cause, errors.Join(errs...))
}

func jsString(value string) string {
	data, _ := json.Marshal(value)
	return string(data)
}
