// Reading live AgentCore status and the local custom-runtime deployment
// record. Both surfaces are non-secret: live state comes from the CLI's JSON
// stdout, while the local record contains only addresses and configuration.
package runtime

import (
	"encoding/json"
	"fmt"
	"strings"
)

const (
	DeployedState = "deployed"
	LocalState    = "local-only"
)

// StatusResource is one resource in the AgentCore CLI's status document.
type StatusResource struct {
	Type  string
	Name  string
	State string
	Arn   string
}

// Deployed reports whether the stack published the resource.
func (r StatusResource) Deployed() bool { return r.State == DeployedState }

// StatusReport is the CLI's answer for one project target.
type StatusReport struct {
	Project   string
	Target    string
	Region    string
	Resources []StatusResource
}

// Resource finds only a custom Runtime V2 resource by name. A managed harness
// with the same name is not a compatibility fallback for the custom backend.
func (r StatusReport) Resource(name string) (StatusResource, bool) {
	return r.Runtime(name)
}

// Runtime finds the custom Runtime V2 resource named name. Older CLI versions
// call the same resource an agent, so both type names are accepted.
func (r StatusReport) Runtime(name string) (StatusResource, bool) {
	for _, res := range r.Resources {
		if res.Name == name && (res.Type == "runtime" || res.Type == "agent") {
			return res, true
		}
	}
	return StatusResource{}, false
}

type statusResourceJSON struct {
	ResourceType    string               `json:"resourceType"`
	Type            string               `json:"type"`
	Name            string               `json:"name"`
	DeploymentState string               `json:"deploymentState"`
	State           string               `json:"state"`
	Arn             string               `json:"arn"`
	RuntimeArn      string               `json:"runtimeArn"`
	Children        []statusResourceJSON `json:"children"`
}

// ParseStatus decodes the CLI's status JSON. The CLI has used both resources
// and runtimes at the top level and has used arn and runtimeArn; accepting
// those shapes keeps diagnostics useful across CLI releases without guessing
// at missing values.
func ParseStatus(output string) (StatusReport, error) {
	var doc struct {
		ProjectName string               `json:"projectName"`
		Target      string               `json:"target"`
		Region      string               `json:"region"`
		Resources   []statusResourceJSON `json:"resources"`
		Runtimes    []statusResourceJSON `json:"runtimes"`
	}
	if err := json.Unmarshal([]byte(output), &doc); err != nil {
		return StatusReport{}, fmt.Errorf("reading the AgentCore CLI's status reply: %v", err)
	}
	report := StatusReport{Project: doc.ProjectName, Target: doc.Target, Region: doc.Region}
	for _, resource := range append(doc.Resources, doc.Runtimes...) {
		report.Resources = appendStatusResource(report.Resources, resource)
	}
	return report, nil
}

func appendStatusResource(resources []StatusResource, resource statusResourceJSON) []StatusResource {
	typeName := resource.ResourceType
	if typeName == "" {
		typeName = resource.Type
	}
	state := resource.DeploymentState
	if state == "" {
		state = resource.State
	}
	arn := resource.Arn
	if arn == "" {
		arn = resource.RuntimeArn
	}
	if resource.Name != "" {
		resources = append(resources, StatusResource{Type: typeName, Name: resource.Name, State: state, Arn: arn})
	}
	for _, child := range resource.Children {
		resources = appendStatusResource(resources, child)
	}
	return resources
}

// FindRuntimeARN is a conservative fallback for CLI replies that nest the
// runtime record under an unfamiliar key. It only accepts an ARN whose key or
// containing record names the requested runtime; it never returns a harness
// ARN as a substitute.
func FindRuntimeARN(doc any, name string) string {
	switch value := doc.(type) {
	case map[string]any:
		for key, child := range value {
			if text, ok := child.(string); ok && isRuntimeARN(text, name) && (key == "arn" || key == "runtimeArn" || key == "runtime" || key == "name") {
				return text
			}
			if found := FindRuntimeARN(child, name); found != "" {
				return found
			}
		}
	case []any:
		for _, child := range value {
			if found := FindRuntimeARN(child, name); found != "" {
				return found
			}
		}
	}
	return ""
}

func isRuntimeARN(arn, name string) bool {
	if !strings.HasPrefix(arn, "arn:") || !containsRuntimeResource(arn) {
		return false
	}
	return name == "" || strings.Contains(arn, name)
}

func containsRuntimeResource(arn string) bool {
	return strings.Contains(arn, ":runtime/") || strings.Contains(arn, ":agent/")
}
