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
)

// ProjectMarkers is the set of paths that mark a directory as an AgentCore
// project: the CLI's registry, or a Python project's own marker.
var ProjectMarkers = []string{
	"agentcore/agentcore.json",
	"pyproject.toml",
}

// ValidateProject checks that dir exists and is an AgentCore project. The
// caller names the flag that supplies dir — the deploy command's --project,
// the orchestrator's --dispatch-agentcore-project — where the directory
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
			return nil, fmt.Errorf("--skills must be a JSON string of skill sources (the same shape harness.yaml carries)")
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

// MemoryConfigJSON maps the --memory flag's value to the CLI's memory
// configuration JSON: "on" (or empty, the default) is the service-managed
// memory the CLI scaffolds by default — the harness persists its turns and
// retrieves context across invocations — "off" disables memory, so the
// harness runs stateless. Anything else is rejected, naming the two values.
// The CLI's memory configuration is a tagged union on "mode" — managed,
// existing, disabled — so the values it carries are mode keys, not the
// configuration names an older CLI took.
func MemoryConfigJSON(memory string) (string, error) {
	switch memory {
	case "", "on":
		return `{"mode":"managed"}`, nil
	case "off":
		return `{"mode":"disabled"}`, nil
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
