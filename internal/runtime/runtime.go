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
// the orchestrator's --dispatch-agentcore — where the directory itself is
// required.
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

// AddHarnessOptions carries the arguments `agentcore add harness` is run
// with: the harness name, the model alias the harness asks the gateway for,
// the gateway's OpenAI-compatible base URL — the apiBase the harness carries
// as its model endpoint — the optional system prompt, skills JSON, and the
// optional per-invocation limits.
type AddHarnessOptions struct {
	Name           string
	Model          string
	GatewayURL     string
	Instructions   string
	Skills         string
	MaxIterations  int
	MaxTokens      int
	TimeoutSeconds int
}

// AddHarnessArgs builds the `agentcore add harness` invocation. The model
// config is the CLI's own lite_llm shape: the provider, the model alias the
// gateway serves (the CLI prepends its own litellm_proxy/ prefix), and the
// gateway's OpenAI-compatible base URL as apiBase — the gateway carries the
// routing, the harness only names what it asks for. The `--api-key -` flag
// reads the gateway's token from stdin; the token itself is piped by the
// caller and never appears in the arguments.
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
	// The model config's shape matches the CLI's own flag: the provider,
	// the model alias and the gateway's address.
	type litellmModel struct {
		Provider string `json:"provider"`
		ModelID  string `json:"modelId"`
		APIBase  string `json:"apiBase"`
	}
	modelJSON, err := json.Marshal(litellmModel{Provider: "lite_llm", ModelID: opts.Model, APIBase: opts.GatewayURL})
	if err != nil {
		return nil, fmt.Errorf("building the model config: %v", err)
	}
	args := []string{"add", "harness", "--name", opts.Name, "--model", string(modelJSON), "--api-key", "-"}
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
