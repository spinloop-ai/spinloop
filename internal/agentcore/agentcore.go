// Package agentcore drives the AgentCore CLI's managed-harness deployment
// flow: validating an existing AgentCore project, building the
// `agentcore add harness` invocation, and reading the ARN the CLI reports.
//
// The package never creates a project, a harness, or a resource of any
// kind — the operator creates the project with the AgentCore CLI first —
// and never carries credentials: the managed harness uses the execution
// role the CLI provisions, and the Bedrock model path needs no key.
package agentcore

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
// with: the harness name, the Bedrock model id, the optional system prompt,
// skills JSON, and the optional per-invocation limits.
type AddHarnessOptions struct {
	Name           string
	Model          string
	Instructions   string
	Skills         string
	MaxIterations  int
	MaxTokens      int
	TimeoutSeconds int
}

// AddHarnessArgs builds the `agentcore add harness` invocation. The model
// config is the CLI's own shape: {"provider":"bedrock","modelId":"<id>"}.
func AddHarnessArgs(opts AddHarnessOptions) ([]string, error) {
	if opts.Name == "" {
		return nil, fmt.Errorf("--name is required (the harness to add)")
	}
	if opts.Model == "" {
		return nil, fmt.Errorf("--model is required (the Bedrock model id the harness carries)")
	}
	// The model config's shape matches the CLI's own flag: the provider,
	// then the model id.
	type bedrockModel struct {
		Provider string `json:"provider"`
		ModelID  string `json:"modelId"`
	}
	modelJSON, err := json.Marshal(bedrockModel{Provider: "bedrock", ModelID: opts.Model})
	if err != nil {
		return nil, fmt.Errorf("building the model config: %v", err)
	}
	args := []string{"add", "harness", "--name", opts.Name, "--model", string(modelJSON)}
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
