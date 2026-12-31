// Reading live AgentCore status and the local custom-runtime deployment
// record. Both surfaces are non-secret: live state comes from the CLI's JSON
// stdout, while the local record contains only addresses and configuration.
package runtime

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws/arn"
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

// ValidateStatusTarget refuses a live reply for a different deployment target
// or region. Empty fields in older CLI replies remain diagnostics, not proof of
// a match; the caller still validates the selected runtime ARN separately.
func ValidateStatusTarget(report StatusReport, target, region string) error {
	if target != "" && !targetNamePattern.MatchString(target) {
		return fmt.Errorf("the selected deployment target %q is invalid", target)
	}
	if region != "" && !validAWSRegion(region) {
		return fmt.Errorf("the selected AWS region %q is invalid", region)
	}
	if report.Target != "" && !targetNamePattern.MatchString(report.Target) {
		return fmt.Errorf("the AgentCore status reply names invalid target %q", report.Target)
	}
	if report.Region != "" && !validAWSRegion(report.Region) {
		return fmt.Errorf("the AgentCore status reply names invalid region %q", report.Region)
	}
	if target != "" && report.Target != "" && report.Target != target {
		return fmt.Errorf("the AgentCore status reply names target %q, not %q", report.Target, target)
	}
	if region != "" && report.Region != "" && report.Region != region {
		return fmt.Errorf("the AgentCore status reply names region %q, not %q", report.Region, region)
	}
	return nil
}

// ValidateRuntimeARNRegion checks that a live runtime ARN belongs to the
// selected region and is a Runtime V2 resource, not a managed harness ARN.
func ValidateRuntimeARNRegion(raw, region string) error {
	return ValidateRuntimeARNRegionAccount(raw, region, "")
}

// ValidateRuntimeARNRegionAccount also pins the selected AWS account when the
// deployment target names one. An empty account retains the legacy ambient-
// credential behaviour; a named account is never inferred from the ARN.
func ValidateRuntimeARNRegionAccount(raw, region, account string) error {
	return ValidateRuntimeARNIdentity(raw, region, account, "")
}

// ValidateRuntimeARNIdentity validates the complete Runtime V2 identity. In
// particular, an endpoint ARN is not a runtime ARN even though it contains the
// same "runtime/" substring.
func ValidateRuntimeARNIdentity(raw, region, account, name string) error {
	if name != "" && !runtimeNamePattern.MatchString(name) {
		return fmt.Errorf("the requested runtime name %q is invalid", name)
	}
	parsed, err := arn.Parse(raw)
	if err != nil {
		return fmt.Errorf("parsing the runtime ARN: %v", err)
	}
	if !supportedAWSPartition(parsed.Partition) {
		return fmt.Errorf("the runtime ARN uses unsupported partition %q", parsed.Partition)
	}
	if !validAWSRegion(parsed.Region) {
		return fmt.Errorf("the runtime ARN has invalid region %q", parsed.Region)
	}
	if partitionForAWSRegion(parsed.Region) != parsed.Partition {
		return fmt.Errorf("the runtime ARN partition %q does not match region %q", parsed.Partition, parsed.Region)
	}
	if !validDeploymentAccount(parsed.AccountID) {
		return fmt.Errorf("the runtime ARN has invalid account %q", parsed.AccountID)
	}
	if parsed.Service != "bedrock-agentcore" {
		return fmt.Errorf("the status ARN is not a Bedrock AgentCore Runtime V2 ARN")
	}
	parts := strings.Split(parsed.Resource, "/")
	if len(parts) != 2 || (parts[0] != "runtime" && parts[0] != "agent") || !runtimeResourcePattern.MatchString(parts[1]) {
		return fmt.Errorf("the status ARN is not a base custom Runtime V2 ARN")
	}
	if name != "" && parts[1] != name && !strings.HasPrefix(parts[1], name+"-") && !qualifiedRuntimeARNResource(parts[1], name) {
		return fmt.Errorf("the runtime ARN names %q, not %q", parts[1], name)
	}
	if region != "" && parsed.Region != region {
		return fmt.Errorf("the runtime ARN names region %q, not %q", parsed.Region, region)
	}
	if account != "" && parsed.AccountID != account {
		return fmt.Errorf("the runtime ARN names account %q, not %q", parsed.AccountID, account)
	}
	return nil
}

var agentcoreProjectNamePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]*$`)

// qualifiedRuntimeARNResource recognises the AgentCore CLI's current
// project_target_runtime-suffix resource form. The base runtime form remains
// valid too. A qualified resource must name the requested runtime at the end
// of its project/target prefix; a different runtime or an endpoint is not a
// compatibility fallback.
func qualifiedRuntimeARNResource(resource, name string) bool {
	marker := "_" + name
	for offset := 0; offset < len(resource); {
		index := strings.Index(resource[offset:], marker)
		if index < 0 {
			return false
		}
		index += offset
		prefix := resource[:index]
		remainder := resource[index+len(marker):]
		project, target, found := strings.Cut(prefix, "_")
		if found && agentcoreProjectNamePattern.MatchString(project) && targetNamePattern.MatchString(target) {
			if remainder == "" {
				return true
			}
			if strings.HasPrefix(remainder, "-") && secretSuffixPattern.MatchString(strings.TrimPrefix(remainder, "-")) {
				return true
			}
		}
		offset = index + 1
	}
	return false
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
		recordName := ""
		if candidate, ok := value["name"].(string); ok {
			recordName = candidate
		}
		// A named record for another runtime is not a fallback source, and its
		// children (including endpoint ARNs) are not searched either.
		if recordName != "" && name != "" && recordName != name {
			return ""
		}
		for key, child := range value {
			if text, ok := child.(string); ok && (key == "arn" || key == "runtimeArn" || key == "runtime") {
				if (name == "" || recordName == name) && isRuntimeARN(text, recordName) {
					return text
				}
			}
		}
		for _, child := range value {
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

func isRuntimeARN(raw, name string) bool {
	return ValidateRuntimeARNIdentity(raw, "", "", name) == nil
}

func containsRuntimeResource(raw string) bool {
	return isRuntimeARN(raw, "")
}
