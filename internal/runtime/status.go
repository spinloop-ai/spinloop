// Reading what is deployed: the document `agentcore status --json` prints for
// a project, and the harness scaffold the deploy wrote into that project.
// Neither read reaches AWS or a credential — the document comes from the
// AgentCore CLI's own stdout, the scaffold is a file on disk — and the
// scaffold carries the credential provider's ARN, a resource address, never
// the token that lives in it.
package runtime

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// The two states the CLI's status document reports for a resource: the stack
// published it, or the project carries it with no deployment behind it.
const (
	DeployedState = "deployed"
	LocalState    = "local-only"
)

// StatusResource is one resource the project declares — a harness, a runtime,
// a memory, a gateway — with the name the project gives it, the state the
// stack reports for it, and the ARN it deployed as where it deployed at all.
type StatusResource struct {
	Type  string
	Name  string
	State string
	Arn   string
}

// Deployed reports whether the stack published the resource. A resource the
// project carries without a deployment is not deployed — the state the status
// command exists to say out loud.
func (r StatusResource) Deployed() bool { return r.State == DeployedState }

// StatusReport is the CLI's answer for one target of one project: the names
// it was read against, the region those live in, and every resource the
// project declares with its state.
type StatusReport struct {
	Project   string
	Target    string
	Region    string
	Resources []StatusResource
}

// Resource finds the resource the project declares under name. A project
// carrying no such resource is the answer the status command fails on: the
// harness was never added.
func (r StatusReport) Resource(name string) (StatusResource, bool) {
	for _, res := range r.Resources {
		if res.Name == name {
			return res, true
		}
	}
	return StatusResource{}, false
}

// ParseStatus decodes the document `agentcore status --json` prints. Fields
// the CLI does not print are left empty rather than guessed at, so a CLI that
// answers with less still reports the deployment it does describe.
func ParseStatus(output string) (StatusReport, error) {
	var doc struct {
		ProjectName string `json:"projectName"`
		Target      string `json:"target"`
		Region      string `json:"region"`
		Resources   []struct {
			ResourceType    string `json:"resourceType"`
			Name            string `json:"name"`
			DeploymentState string `json:"deploymentState"`
			Arn             string `json:"arn"`
		} `json:"resources"`
	}
	if err := json.Unmarshal([]byte(output), &doc); err != nil {
		return StatusReport{}, fmt.Errorf("reading the AgentCore CLI's status reply: %v", err)
	}
	report := StatusReport{Project: doc.ProjectName, Target: doc.Target, Region: doc.Region}
	for _, res := range doc.Resources {
		report.Resources = append(report.Resources, StatusResource{
			Type:  res.ResourceType,
			Name:  res.Name,
			State: res.DeploymentState,
			Arn:   res.Arn,
		})
	}
	return report, nil
}

// Scaffold is what the harness configuration the deploy wrote into the
// project carries: the model the harness asks the gateway for, the gateway's
// base URL, the credential provider the gateway's token lives in, the memory
// setting, the per-invocation limits and how many skills it carries.
type Scaffold struct {
	Model          string
	APIBase        string
	CredentialArn  string
	Memory         string
	MaxIterations  int
	MaxTokens      int
	TimeoutSeconds int
	Skills         int
}

// ReadScaffold reads app/<name>/harness.yaml — the configuration
// `spinloop runtime deploy` writes and the AgentCore CLI scaffolds — and
// reports what it carries. It is tolerant by design: a project spinloop never
// deployed, a scaffold missing keys, and a file that is not the shape any
// more all read as no scaffold, because the state a caller reads from the
// live document stands on its own and a line with nothing behind is omitted
// rather than guessed.
func ReadScaffold(project, name string) (Scaffold, bool) {
	data, err := os.ReadFile(filepath.Join(project, "app", name, "harness.yaml"))
	if err != nil {
		return Scaffold{}, false
	}
	var doc struct {
		Model struct {
			LiteLlmModelConfig struct {
				ModelID   string `yaml:"modelId"`
				APIKeyArn string `yaml:"apiKeyArn"`
				APIBase   string `yaml:"apiBase"`
			} `yaml:"liteLlmModelConfig"`
		} `yaml:"model"`
		Memory         map[string]any `yaml:"memory"`
		MaxIterations  int            `yaml:"maxIterations"`
		MaxTokens      int            `yaml:"maxTokens"`
		TimeoutSeconds int            `yaml:"timeoutSeconds"`
		Skills         []any          `yaml:"skills"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return Scaffold{}, false
	}
	model := strings.TrimPrefix(doc.Model.LiteLlmModelConfig.ModelID, litellmProxyPrefix)
	return Scaffold{
		Model:          model,
		APIBase:        doc.Model.LiteLlmModelConfig.APIBase,
		CredentialArn:  doc.Model.LiteLlmModelConfig.APIKeyArn,
		Memory:         scaffoldMemory(doc.Memory),
		MaxIterations:  doc.MaxIterations,
		MaxTokens:      doc.MaxTokens,
		TimeoutSeconds: doc.TimeoutSeconds,
		Skills:         len(doc.Skills),
	}, true
}

// scaffoldMemory reads the scaffold's memory configuration back as the words
// the deploy takes: the service-managed memory is on, a disabled one is off,
// and a scaffold that says nothing says nothing here either.
func scaffoldMemory(memory map[string]any) string {
	if _, ok := memory["disabled"]; ok {
		return "off"
	}
	if _, ok := memory["managedMemoryConfiguration"]; ok {
		return "on"
	}
	return ""
}
