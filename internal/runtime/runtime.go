// Package runtime drives the AgentCore CLI's managed-harness deployment
// flow: validating an existing AgentCore project, building the
// `agentcore add harness` invocation, and reading the ARN the CLI reports.
//
// The package never creates a project, a harness, or a resource of any
// kind — the operator creates the project with the AgentCore CLI first —
// and never carries credentials: the harness carries the gateway as its
// model endpoint, and the gateway's token is piped to the CLI on stdin,
// never on a command line or in the arguments.
package runtime

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// workspaceContract is the system-prompt clause the deploy appends when
// factory.yaml names an S3 workspace store: the agentcore agent must
// work in the directory its task names, because that is where the
// session mirrored its workspace and where the sync-back will read from.
// A deploy without the S3 store carries no contract and says nothing of
// directories.
const workspaceContract = "Your task names a workspace directory. Work in that directory: read the files your earlier steps left there, write your outputs there, and leave the rest of the filesystem alone."

// WorkspaceContract composes the workspace contract into the system
// prompt the deploy carries: appended where a prompt already stands,
// standing alone where none does.
func WorkspaceContract(instructions string) string {
	if instructions == "" {
		return workspaceContract
	}
	return instructions + "\n\n" + workspaceContract
}

// ProjectMarkers is the set of paths that mark a directory as an AgentCore
// project: the CLI's registry, or a Python project's own marker.
var ProjectMarkers = []string{
	"agentcore/agentcore.json",
	"pyproject.toml",
}

// ValidateProject checks that dir exists and is an AgentCore project. The
// caller names the flag that supplies dir — the deploy command's --project,
// the factory's --dispatch-agentcore-project — where the directory
// itself is required.
func ValidateProject(dir string) error {
	if dir == "" {
		return fmt.Errorf("the AgentCore project is required")
	}
	fi, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("the AgentCore project %s: %v", dir, err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("the AgentCore project %s is not a directory", dir)
	}
	for _, marker := range ProjectMarkers {
		if _, err := os.Stat(filepath.Join(dir, marker)); err == nil {
			return nil
		}
	}
	return fmt.Errorf("the directory %s is not an AgentCore project (it carries neither %s nor %s)", dir, ProjectMarkers[0], ProjectMarkers[1])
}

// ProjectHarnessExists reports whether the project's registry — the CLI's
// agentcore.json — already carries a harness named name. An unreadable or
// unexpected registry reads as "no harness": the add that follows surfaces
// the CLI's own already-exists error where there is one.
func ProjectHarnessExists(dir, name string) bool {
	data, err := os.ReadFile(filepath.Join(dir, "agentcore", "agentcore.json"))
	if err != nil {
		return false
	}
	var doc struct {
		Harnesses []struct {
			Name string `json:"name"`
		} `json:"harnesses"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return false
	}
	for _, h := range doc.Harnesses {
		if h.Name == name {
			return true
		}
	}
	return false
}

// AddHarnessOptions carries the arguments `agentcore add harness` is run
// with: the harness name, the model alias the harness asks the gateway for,
// the gateway's OpenAI-compatible base URL — the apiBase the harness carries
// as its model endpoint — the credential provider ARN the harness carries as
// its model endpoint's credential, the memory setting (on or off), the
// optional system prompt, skills JSON, and the optional per-invocation
// limits.
type AddHarnessOptions struct {
	Name           string
	Model          string
	GatewayURL     string
	CredentialArn  string
	Memory         string
	Instructions   string
	Skills         string
	MaxIterations  int
	MaxTokens      int
	TimeoutSeconds int
}

// AddHarnessArgs builds the `agentcore add harness` invocation. The model
// config is the CLI's own lite_llm shape: the provider, the model alias the
// gateway serves (the CLI prepends its own litellm_proxy/ prefix), the
// gateway's OpenAI-compatible base URL as apiBase — the gateway carries the
// routing, the harness only names what it asks for — and the credential
// provider ARN the harness carries as its model endpoint's credential. The
// credential is created ahead of the harness, so no token is piped here;
// the ARN is a resource address, not a secret. The memory setting is passed
// as the CLI's own memory config: on is the service-managed memory the CLI
// scaffolds by default, off disables it.
func AddHarnessArgs(opts AddHarnessOptions) ([]string, error) {
	if opts.Name == "" {
		return nil, fmt.Errorf("--name is required (the harness to add)")
	}
	if opts.Model == "" {
		return nil, fmt.Errorf("--model is required (the model alias the harness asks the gateway for)")
	}
	if opts.GatewayURL == "" {
		return nil, fmt.Errorf("--fleet is required (the fleet file whose gateway the harness carries)")
	}
	if opts.CredentialArn == "" {
		return nil, fmt.Errorf("the credential provider ARN is required (the provider the gateway's token lives in)")
	}
	memoryJSON, err := MemoryConfigJSON(opts.Memory)
	if err != nil {
		return nil, err
	}
	// The model config's shape matches the CLI's own flag: the provider,
	// the model alias, the gateway's address and the credential's ARN.
	type litellmModel struct {
		Provider  string `json:"provider"`
		ModelID   string `json:"modelId"`
		APIBase   string `json:"apiBase"`
		APIKeyArn string `json:"apiKeyArn"`
	}
	modelJSON, err := json.Marshal(litellmModel{Provider: "lite_llm", ModelID: opts.Model, APIBase: opts.GatewayURL, APIKeyArn: opts.CredentialArn})
	if err != nil {
		return nil, fmt.Errorf("building the model config: %v", err)
	}
	args := []string{"add", "harness", "--name", opts.Name, "--model", string(modelJSON), "--memory", memoryJSON}
	if opts.Instructions != "" {
		args = append(args, "--system-prompt", opts.Instructions)
	}
	if opts.Skills != "" {
		if !json.Valid([]byte(opts.Skills)) {
			return nil, fmt.Errorf("--skills must be a JSON string of skill sources (the same shape factory.yaml carries)")
		}
		args = append(args, "--skills", opts.Skills)
	}
	if opts.MaxIterations > 0 {
		args = append(args, "--max-iterations", strconv.Itoa(opts.MaxIterations))
	}
	if opts.MaxTokens > 0 {
		args = append(args, "--max-tokens", strconv.Itoa(opts.MaxTokens))
	}
	if opts.TimeoutSeconds > 0 {
		args = append(args, "--timeout-seconds", strconv.Itoa(opts.TimeoutSeconds))
	}
	return args, nil
}

// litellmProxyPrefix is the prefix the AgentCore CLI puts on a lite_llm
// harness's model id when it scaffolds app/<name>/harness.yaml — the model
// the gateway's litellm proxy serves. A redeploy writes the scaffold itself
// (the CLI offers no flag-driven in-project update), so it carries the
// prefix the CLI's own scaffolder would.
const litellmProxyPrefix = "litellm_proxy/"

// scaffoldHeader opens the app/<name>/harness.yaml a redeploy writes: the
// file is spinloop's generated artifact, regenerated from spinloop's
// factory.yaml on every deploy, and not the place a change is made.
const scaffoldHeader = `# This file is managed by spinloop — 'spinloop runtime deploy' regenerates it
# from spinloop's factory.yaml on every deploy. Do not edit: changes here are
# overwritten by the next deploy. Edit spinloop's factory.yaml (or pass the
# matching flag to 'spinloop runtime deploy') and redeploy instead.
#
# Harness configuration: https://docs.aws.amazon.com/bedrock-agentcore/latest/devguide/harness.html
`

// HarnessYAML writes the app/<name>/harness.yaml scaffold a redeploy updates
// in place — the file 'agentcore add harness' scaffolds on a first deploy,
// written here from the deploy's resolved configuration because the CLI
// offers no flag-driven in-project update and refuses a name the project
// already carries. The shape mirrors the CLI's scaffold: the nested API
// field names (model.liteLlmModelConfig, not the flat --model JSON), the
// litellm_proxy/ prefix on the model id, the memory configuration in its
// API form (managedMemoryConfiguration / disabled, not the --memory flag's
// mode union), and the defaults the CLI's template carries (tools,
// allowedTools, truncation, environment, tags) so a redeployed scaffold
// behaves as a freshly added one. The per-invocation limits appear only
// when the deploy resolved them, as the CLI's scaffold does.
func HarnessYAML(opts AddHarnessOptions) (string, error) {
	var skills any = []any{}
	if opts.Skills != "" {
		if err := json.Unmarshal([]byte(opts.Skills), &skills); err != nil {
			return "", fmt.Errorf("--skills must be a JSON array of skill sources: %v", err)
		}
	}
	// The memory configuration in its API form: the service-managed memory
	// the CLI scaffolds by default, or disabled for a stateless harness.
	mode, err := memoryMode(opts.Memory)
	if err != nil {
		return "", err
	}
	memory := any(map[string]any{"managedMemoryConfiguration": map[string]any{}})
	if mode == "disabled" {
		memory = map[string]any{"disabled": map[string]any{}}
	}
	doc := map[string]any{
		"name": opts.Name,
		"model": map[string]any{
			"liteLlmModelConfig": map[string]any{
				"modelId":   litellmProxyPrefix + opts.Model,
				"apiKeyArn": opts.CredentialArn,
				"apiBase":   opts.GatewayURL,
			},
		},
		"tools":                []any{},
		"allowedTools":         []any{"*"},
		"skills":               skills,
		"memory":               memory,
		"truncation":           map[string]any{"strategy": "sliding_window"},
		"environmentVariables": map[string]any{},
		"tags":                 map[string]any{},
	}
	if opts.MaxIterations > 0 {
		doc["maxIterations"] = opts.MaxIterations
	}
	if opts.MaxTokens > 0 {
		doc["maxTokens"] = opts.MaxTokens
	}
	if opts.TimeoutSeconds > 0 {
		doc["timeoutSeconds"] = opts.TimeoutSeconds
	}
	body, err := yaml.Marshal(doc)
	if err != nil {
		return "", fmt.Errorf("writing the harness scaffold: %v", err)
	}
	return scaffoldHeader + string(body), nil
}

// MemoryConfigJSON maps the --memory flag's value to the CLI's memory
// configuration JSON: "on" (or empty, the default) is the service-managed
// memory the CLI scaffolds by default — the harness persists its turns and
// retrieves context across invocations — "off" disables memory, so the
// harness runs stateless. Anything else is rejected, naming the two values.
// The CLI's memory configuration is a tagged union on "mode" — managed,
// existing, disabled — so the values it carries are mode keys, not the
// configuration names an older CLI took.
func MemoryConfigJSON(memory string) (string, error) {
	mode, err := memoryMode(memory)
	if err != nil {
		return "", err
	}
	return `{"mode":"` + mode + `"}`, nil
}

// memoryMode resolves the --memory flag's value to the CLI's memory mode
// key — "managed" (the service-managed memory, the default) or "disabled"
// (stateless). The flag takes on and off; the CLI's configuration is a
// tagged union on mode, so the values it carries are mode keys, not the
// configuration names an older CLI took.
func memoryMode(memory string) (string, error) {
	switch memory {
	case "", "on":
		return "managed", nil
	case "off":
		return "disabled", nil
	default:
		return "", fmt.Errorf("--memory must be on or off (on: the service-managed memory, off: no memory)")
	}
}

// CredentialProviderName derives the name of the API key credential provider
// the gateway's token lives in: the address the harness carries as its model
// endpoint's credential. The name must fit the Harness resource's ARN pattern
// ([a-zA-Z0-9-.]+), so the harness name's underscores become hyphens and the
// provider is suffixed -gateway — the name the harness reaches, not the
// harness's own name.
func CredentialProviderName(harnessName string) string {
	return strings.NewReplacer("_", "-").Replace(harnessName) + "-gateway"
}

// ParseCredentialProviderArn reads the credential provider ARN from the JSON
// the CLI prints for `identity api-key-credential-provider get` or `create`:
// the shape the identity commands report — name, credentialProviderArn, and
// the rest — with the ARN the harness carries as its model endpoint's
// credential.
func ParseCredentialProviderArn(output string) (string, error) {
	var doc struct {
		CredentialProviderArn string `json:"credentialProviderArn"`
	}
	if err := json.Unmarshal([]byte(output), &doc); err != nil {
		return "", fmt.Errorf("reading the CLI's reply for the credential provider: %v", err)
	}
	if doc.CredentialProviderArn == "" {
		return "", fmt.Errorf("the CLI's reply names no credential provider ARN")
	}
	return doc.CredentialProviderArn, nil
}

// FindHarnessARN finds the ARN of the harness named name in a parsed
// `agentcore status --json` document, searching the tree for any string
// that looks like an ARN whose key hints at a harness. It returns "" when
// the document carries no such value — the caller prints the report
// without the ARN.
func FindHarnessARN(doc any, name string) string {
	switch v := doc.(type) {
	case map[string]any:
		for key, value := range v {
			if strings.Contains(strings.ToLower(key), "arn") {
				if s, ok := value.(string); ok && strings.HasPrefix(s, "arn:") && arnMentionsName(s, name) {
					return s
				}
			}
			if s := FindHarnessARN(value, name); s != "" {
				return s
			}
		}
	case []any:
		for _, item := range v {
			if s := FindHarnessARN(item, name); s != "" {
				return s
			}
		}
	}
	return ""
}

// arnMentionsName reports whether an ARN plausibly names a harness carrying
// the given name — the harness's own name or id appears somewhere in the
// ARN string.
func arnMentionsName(arn, name string) bool {
	if name == "" {
		return true
	}
	return strings.Contains(arn, name)
}
