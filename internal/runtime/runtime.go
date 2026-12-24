// Package runtime deploys spinloop's custom AgentCore Runtime V2 agent.
//
// The package owns the non-secret project contract: a Node.js 22 TypeScript
// Strands application, the AgentCore CLI invocation, a least-privilege policy
// document, and the local deployment metadata the factory reads. It never
// puts a gateway or factory credential in that contract. Gateway credentials
// live in Secrets Manager; factory credentials are supplied for each attempt.
package runtime

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager/types"
)

const (
	// MetadataFile is the dispatch contract written beside agentcore.json.
	// It deliberately contains addresses and configuration, never credentials.
	MetadataFile = "spinloop-runtime.json"
	// DefaultWorkspacePrefix is the S3 prefix used when factory.yaml omits one.
	DefaultWorkspacePrefix = "workspaces"
	// DefaultLogPrefix is the S3 prefix used for attempt transcripts/results.
	DefaultLogPrefix = "logs"
)

// WorkspaceConfig is the S3 contract shared by the runtime and the factory.
// LogsBucket may differ from Bucket when the factory mirrors logs separately.
type WorkspaceConfig struct {
	Bucket            string   `json:"bucket" yaml:"bucket"`
	Prefix            string   `json:"prefix" yaml:"prefix"`
	LogsBucket        string   `json:"logsBucket,omitempty" yaml:"logsBucket,omitempty"`
	LogsPrefix        string   `json:"logsPrefix,omitempty" yaml:"logsPrefix,omitempty"`
	Excludes          []string `json:"excludes" yaml:"excludes,omitempty"`
	CreateIfNotExists bool     `json:"-" yaml:"-"`
}

// DeployOptions is the resolved, non-secret configuration for one runtime.
type DeployOptions struct {
	Project             string
	Name                string
	Model               string
	GatewayURL          string
	GatewaySecretArn    string
	FactoryAPIURL       string
	FactoryAPISecretArn string
	Region              string
	Instructions        string
	Workspace           WorkspaceConfig
	MaxIterations       int
	MaxTokens           int
	TimeoutSeconds      int
	PolicyPath          string
}

// Deployment is the local record consumed by agentcore dispatch and status.
// RuntimeArn is the AgentCore Runtime V2 ARN, not a managed harness ARN.
type Deployment struct {
	Version             int             `json:"version"`
	Project             string          `json:"project"`
	Runtime             string          `json:"runtime"`
	RuntimeArn          string          `json:"runtimeArn,omitempty"`
	Region              string          `json:"region,omitempty"`
	Target              string          `json:"target,omitempty"`
	State               string          `json:"state"`
	Model               string          `json:"model,omitempty"`
	Endpoint            string          `json:"endpoint,omitempty"`
	FactoryAPIURL       string          `json:"factoryApiUrl,omitempty"`
	FactoryAPISecretArn string          `json:"factoryApiSecretArn,omitempty"`
	Workspace           WorkspaceConfig `json:"workspace"`
	MaxIterations       int             `json:"maxIterations,omitempty"`
	MaxTokens           int             `json:"maxTokens,omitempty"`
	TimeoutSeconds      int             `json:"timeoutSeconds,omitempty"`
}

// MetadataPath returns the local dispatch metadata path for project.
func MetadataPath(project string) string {
	return filepath.Join(project, "agentcore", MetadataFile)
}

// NewDeployment starts the local record for a resolved deployment.
func NewDeployment(opts DeployOptions, state string) Deployment {
	return Deployment{
		Version:             1,
		Project:             opts.Project,
		Runtime:             opts.Name,
		Region:              opts.Region,
		Target:              "default",
		State:               state,
		Model:               opts.Model,
		Endpoint:            opts.GatewayURL,
		FactoryAPIURL:       opts.FactoryAPIURL,
		FactoryAPISecretArn: opts.FactoryAPISecretArn,
		Workspace:           opts.Workspace,
		MaxIterations:       opts.MaxIterations,
		MaxTokens:           opts.MaxTokens,
		TimeoutSeconds:      opts.TimeoutSeconds,
	}
}

// WriteDeployment atomically replaces the non-secret dispatch metadata.
func WriteDeployment(project string, deployment Deployment) error {
	if deployment.Version == 0 {
		deployment.Version = 1
	}
	data, err := json.MarshalIndent(deployment, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding runtime deployment metadata: %v", err)
	}
	data = append(data, '\n')
	path := MetadataPath(project)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("creating runtime metadata directory: %v", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".spinloop-runtime-*.json")
	if err != nil {
		return fmt.Errorf("creating runtime metadata: %v", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("setting runtime metadata permissions: %v", err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("writing runtime metadata: %v", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("closing runtime metadata: %v", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("replacing runtime metadata: %v", err)
	}
	return nil
}

// ReadDeployment reads the dispatch metadata. A missing file wraps
// os.ErrNotExist so callers can distinguish an undeployed project from a
// damaged local record.
func ReadDeployment(project string) (Deployment, error) {
	data, err := os.ReadFile(MetadataPath(project))
	if err != nil {
		return Deployment{}, err
	}
	var deployment Deployment
	if err := json.Unmarshal(data, &deployment); err != nil {
		return Deployment{}, fmt.Errorf("reading %s: %v", MetadataPath(project), err)
	}
	if deployment.Runtime == "" {
		return Deployment{}, fmt.Errorf("reading %s: metadata names no runtime", MetadataPath(project))
	}
	return deployment, nil
}

// ProjectMarkers is retained for the factory's generic project check. Custom
// runtime deployment uses ValidateRuntimeProject, which requires the CLI
// registry rather than accepting a Python project by accident.
var ProjectMarkers = []string{
	"agentcore/agentcore.json",
	"pyproject.toml",
}

// ValidateProject checks the generic AgentCore project markers used by the
// factory command. It does not imply that a managed harness exists.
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

// ValidateRuntimeProject checks the project shape required by the custom
// Runtime V2 CLI flow. The operator creates the empty project first; spinloop
// does not silently create or replace a project.
func ValidateRuntimeProject(dir string) error {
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
	if _, err := os.Stat(filepath.Join(dir, "agentcore", "agentcore.json")); err != nil {
		return fmt.Errorf("the AgentCore project %s has no agentcore/agentcore.json — create an empty project with `agentcore create --name <project> --template empty`", dir)
	}
	return nil
}

// ProjectRuntimeExists reports whether agentcore.json already declares the
// custom runtime. Unknown or damaged registry content is left for the CLI to
// diagnose rather than being silently rewritten.
func ProjectRuntimeExists(dir, name string) bool {
	data, err := os.ReadFile(filepath.Join(dir, "agentcore", "agentcore.json"))
	if err != nil {
		return false
	}
	var doc struct {
		Runtimes []struct {
			Name string `json:"name"`
		} `json:"runtimes"`
		Agents []struct {
			Name string `json:"name"`
		} `json:"agents"`
	}
	if json.Unmarshal(data, &doc) != nil {
		return false
	}
	for _, runtime := range doc.Runtimes {
		if runtime.Name == name {
			return true
		}
	}
	for _, agent := range doc.Agents {
		if agent.Name == name {
			return true
		}
	}
	return false
}

// AddRuntimeArgs builds the AgentCore CLI custom-runtime registration. No
// credential value is accepted by this function or appears in its arguments.
func AddRuntimeArgs(opts DeployOptions) ([]string, error) {
	if opts.Name == "" {
		return nil, fmt.Errorf("--name is required (the custom runtime name)")
	}
	if opts.Model == "" {
		return nil, fmt.Errorf("--model is required (the model alias the runtime asks the gateway for)")
	}
	if opts.GatewayURL == "" {
		return nil, fmt.Errorf("--gateway or --fleet is required (the fleet gateway endpoint)")
	}
	if opts.GatewaySecretArn == "" {
		return nil, fmt.Errorf("the gateway secret ARN is required (the runtime reads its credential from Secrets Manager)")
	}
	if opts.Workspace.Bucket == "" {
		return nil, fmt.Errorf("workspace.bucket is required for the custom runtime")
	}
	env := runtimeEnvironment(opts)
	envJSON, err := json.Marshal(env)
	if err != nil {
		return nil, fmt.Errorf("encoding runtime environment: %v", err)
	}
	args := []string{
		"add", "runtime", "--name", opts.Name,
		"--language", "typescript", "--protocol", "HTTP", "--platform-version", "V2",
		"--environment-variables", string(envJSON),
	}
	if opts.PolicyPath != "" {
		args = append(args, "--additional-policies", opts.PolicyPath)
	}
	if opts.Region != "" {
		args = append(args, "--region", opts.Region)
	}
	return args, nil
}

// runtimeEnvironment returns only non-secret values supplied to the runtime.
func runtimeEnvironment(opts DeployOptions) map[string]string {
	env := map[string]string{
		"SPINLOOP_MODEL":              opts.Model,
		"SPINLOOP_GATEWAY_URL":        opts.GatewayURL,
		"SPINLOOP_GATEWAY_SECRET_ARN": opts.GatewaySecretArn,
		"SPINLOOP_WORKSPACE_BUCKET":   opts.Workspace.Bucket,
		"SPINLOOP_WORKSPACE_PREFIX":   opts.Workspace.Prefix,
		"SPINLOOP_LOG_BUCKET":         opts.Workspace.LogsBucket,
		"SPINLOOP_LOG_PREFIX":         opts.Workspace.LogsPrefix,
	}
	if opts.FactoryAPIURL != "" {
		env["SPINLOOP_FACTORY_API_URL"] = opts.FactoryAPIURL
	}
	if opts.FactoryAPISecretArn != "" {
		env["SPINLOOP_FACTORY_API_SECRET_ARN"] = opts.FactoryAPISecretArn
	}
	if opts.MaxIterations > 0 {
		env["SPINLOOP_MAX_ITERATIONS"] = fmt.Sprintf("%d", opts.MaxIterations)
	}
	if opts.MaxTokens > 0 {
		env["SPINLOOP_MAX_TOKENS"] = fmt.Sprintf("%d", opts.MaxTokens)
	}
	if opts.TimeoutSeconds > 0 {
		env["SPINLOOP_TIMEOUT_SECONDS"] = fmt.Sprintf("%d", opts.TimeoutSeconds)
	}
	return env
}

// ConfigureRuntime reconciles the existing custom runtime entry after a
// redeploy. Unrelated resources, environment variables and policies are kept;
// only spinloop's managed runtime settings are replaced.
func ConfigureRuntime(project string, opts DeployOptions) error {
	path := filepath.Join(project, "agentcore", "agentcore.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("reading the AgentCore registry: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("parsing the AgentCore registry: %v", err)
	}
	items, ok := doc["runtimes"].([]any)
	if !ok {
		return fmt.Errorf("the AgentCore registry has no runtimes array")
	}
	var found map[string]any
	for _, item := range items {
		entry, ok := item.(map[string]any)
		if ok && entry["name"] == opts.Name {
			found = entry
			break
		}
	}
	if found == nil {
		return fmt.Errorf("the AgentCore registry does not carry runtime %q; run add runtime first", opts.Name)
	}
	found["build"] = "CodeZip"
	found["entrypoint"] = "main.js"
	found["codeLocation"] = "app/" + opts.Name
	found["runtimeVersion"] = "NODE_22"
	found["platformVersion"] = "V2"
	found["protocol"] = "HTTP"

	existingEnv, _ := found["envVars"].([]any)
	envByName := make(map[string]string)
	for _, item := range existingEnv {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name, _ := entry["name"].(string)
		value, _ := entry["value"].(string)
		if name != "" {
			envByName[name] = value
		}
	}
	for _, name := range []string{
		"SPINLOOP_MODEL", "SPINLOOP_GATEWAY_URL", "SPINLOOP_GATEWAY_SECRET_ARN",
		"SPINLOOP_WORKSPACE_BUCKET", "SPINLOOP_WORKSPACE_PREFIX", "SPINLOOP_LOG_BUCKET",
		"SPINLOOP_LOG_PREFIX", "SPINLOOP_FACTORY_API_URL", "SPINLOOP_FACTORY_API_SECRET_ARN",
		"SPINLOOP_MAX_ITERATIONS", "SPINLOOP_MAX_TOKENS", "SPINLOOP_TIMEOUT_SECONDS",
	} {
		delete(envByName, name)
	}
	for name, value := range runtimeEnvironment(opts) {
		envByName[name] = value
	}
	names := make([]string, 0, len(envByName))
	for name := range envByName {
		names = append(names, name)
	}
	sort.Strings(names)
	envVars := make([]any, 0, len(names))
	for _, name := range names {
		envVars = append(envVars, map[string]any{"name": name, "value": envByName[name]})
	}
	found["envVars"] = envVars

	if opts.PolicyPath != "" {
		policies, _ := found["additionalPolicies"].([]any)
		seen := false
		for _, policy := range policies {
			if policy == opts.PolicyPath {
				seen = true
				break
			}
		}
		if !seen {
			policies = append(policies, opts.PolicyPath)
		}
		found["additionalPolicies"] = policies
	}
	encoded, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding the AgentCore registry: %v", err)
	}
	encoded = append(encoded, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(path), ".agentcore-registry-*.json")
	if err != nil {
		return fmt.Errorf("creating the AgentCore registry temporary file: %v", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("setting the AgentCore registry permissions: %v", err)
	}
	if _, err := tmp.Write(encoded); err != nil {
		tmp.Close()
		return fmt.Errorf("writing the AgentCore registry: %v", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("closing the AgentCore registry: %v", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("replacing the AgentCore registry: %v", err)
	}
	return nil
}

// PolicyStatement is one IAM statement in the generated runtime policy.
type PolicyStatement struct {
	Sid       string         `json:"Sid"`
	Effect    string         `json:"Effect"`
	Action    []string       `json:"Action"`
	Resource  []string       `json:"Resource"`
	Condition map[string]any `json:"Condition,omitempty"`
}

// PolicyDocument is the additional policy attached to the runtime execution
// role by the AgentCore CLI. HTTP factory/gateway calls use their bearer
// credentials; no DynamoDB permission is ever emitted.
type PolicyDocument struct {
	Version   string            `json:"Version"`
	Statement []PolicyStatement `json:"Statement"`
}

// RuntimePolicy returns the scoped S3 and secret-read permissions required by
// the custom agent. Factory API and gateway network access is authenticated
// by the per-attempt factory credential and the Secrets Manager gateway
// credential respectively, rather than by an invented broad IAM grant.
func RuntimePolicy(opts DeployOptions) PolicyDocument {
	bucket := opts.Workspace.Bucket
	prefix := strings.Trim(opts.Workspace.Prefix, "/")
	if prefix == "" {
		prefix = DefaultWorkspacePrefix
	}
	logsBucket := opts.Workspace.LogsBucket
	if logsBucket == "" {
		logsBucket = bucket
	}
	logsPrefix := strings.Trim(opts.Workspace.LogsPrefix, "/")
	if logsPrefix == "" {
		logsPrefix = DefaultLogPrefix
	}
	objectARN := func(name, keyPrefix string) string {
		return "arn:aws:s3:::" + name + "/" + strings.Trim(keyPrefix, "/") + "/*"
	}
	statements := []PolicyStatement{
		{
			Sid:      "SpinloopWorkspaceObjects",
			Effect:   "Allow",
			Action:   []string{"s3:GetObject", "s3:PutObject"},
			Resource: []string{objectARN(bucket, prefix), objectARN(logsBucket, logsPrefix)},
		},
	}
	if opts.GatewaySecretArn != "" {
		statements = append(statements, PolicyStatement{
			Sid:      "SpinloopGatewaySecretRead",
			Effect:   "Allow",
			Action:   []string{"secretsmanager:GetSecretValue"},
			Resource: []string{opts.GatewaySecretArn},
		})
	}
	if opts.FactoryAPISecretArn != "" {
		statements = append(statements, PolicyStatement{
			Sid:      "SpinloopFactoryAPISecretRead",
			Effect:   "Allow",
			Action:   []string{"secretsmanager:GetSecretValue"},
			Resource: []string{opts.FactoryAPISecretArn},
		})
	}
	return PolicyDocument{Version: "2012-10-17", Statement: statements}
}

// WritePolicy writes the policy document consumed by add runtime's
// --additional-policies flag. The path is relative to the project root.
func WritePolicy(project string, opts DeployOptions) (string, error) {
	name := strings.NewReplacer("_", "-").Replace(opts.Name)
	rel := filepath.Join("agentcore", "spinloop-"+name+"-policy.json")
	path := filepath.Join(project, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", fmt.Errorf("creating policy directory: %v", err)
	}
	data, err := json.MarshalIndent(RuntimePolicy(opts), "", "  ")
	if err != nil {
		return "", fmt.Errorf("encoding runtime policy: %v", err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return "", fmt.Errorf("writing runtime policy: %v", err)
	}
	// AgentCore resolves additionalPolicies from the runtime's codeLocation
	// (app/<name>), not from the project root. Keep the policy in agentcore/
	// and return the path that reaches it from that directory.
	return filepath.ToSlash(filepath.Join("..", "..", rel)), nil
}

// ResolveRegion resolves the region needed for the gateway secret and the CLI
// invocation. Explicit flags and the environment win; otherwise the project's
// recorded target is used, then the standard AWS configuration.
func ResolveRegion(project, explicit string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	for _, key := range []string{"AWS_REGION", "AWS_DEFAULT_REGION"} {
		if region := os.Getenv(key); region != "" {
			return region, nil
		}
	}
	data, err := os.ReadFile(filepath.Join(project, "agentcore", "aws-targets.json"))
	if err == nil {
		var targets []struct {
			Name   string `json:"name"`
			Region string `json:"region"`
		}
		if json.Unmarshal(data, &targets) == nil {
			var chosen string
			for _, target := range targets {
				if target.Name == "default" {
					chosen = target.Region
					break
				}
			}
			if chosen == "" && len(targets) == 1 {
				chosen = targets[0].Region
			}
			if chosen != "" {
				return chosen, nil
			}
		}
	}
	cfg, err := config.LoadDefaultConfig(context.Background())
	if err == nil && cfg.Region != "" {
		return cfg.Region, nil
	}
	return "", fmt.Errorf("--region is required (the AWS region for the runtime and gateway secret), or set AWS_REGION or configure a deployment target")
}

// EnsureGatewaySecret creates or updates the deterministic gateway secret and
// returns its ARN. The token is passed only to the AWS SDK; it is never included
// in a file, CLI argument, metadata record, or command output. Errors are
// redacted before they reach the CLI.
func EnsureGatewaySecret(ctx context.Context, region, runtimeName, token string) (string, error) {
	if region == "" {
		return "", fmt.Errorf("the AWS region is required for the gateway secret")
	}
	if runtimeName == "" {
		return "", fmt.Errorf("the runtime name is required for the gateway secret")
	}
	if token == "" {
		return "", fmt.Errorf("the gateway token is required; set the variable named by the fleet gateway section")
	}
	return ensureSecret(ctx, region, "spinloop/runtime/"+runtimeName+"/gateway", token, "gateway")
}

// EnsureFactoryAPISecret creates or rotates the shared secret from which the
// factory and custom runtime derive attempt-scoped completion credentials. A
// fresh random value is generated here and passed only to the AWS SDK; neither
// the value nor the secret appears in metadata, arguments, or output.
func EnsureFactoryAPISecret(ctx context.Context, region, runtimeName string) (string, error) {
	if region == "" {
		return "", fmt.Errorf("the AWS region is required for the factory API secret")
	}
	if runtimeName == "" {
		return "", fmt.Errorf("the runtime name is required for the factory API secret")
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generating the factory API secret: %v", err)
	}
	token := hex.EncodeToString(raw[:])
	return ensureSecret(ctx, region, "spinloop/runtime/"+runtimeName+"/factory-api", token, "factory API")
}

func ensureSecret(ctx context.Context, region, secretName, token, kind string) (string, error) {
	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(region))
	if err != nil {
		return "", fmt.Errorf("loading AWS configuration for the %s secret: %v", kind, redactSecret(err, token))
	}
	client := secretsmanager.NewFromConfig(cfg)
	create, err := client.CreateSecret(ctx, &secretsmanager.CreateSecretInput{
		Name:         aws.String(secretName),
		SecretString: aws.String(token),
	})
	if err == nil {
		if create.ARN == nil || aws.ToString(create.ARN) == "" {
			return "", fmt.Errorf("creating the %s secret returned no ARN", kind)
		}
		return aws.ToString(create.ARN), nil
	}
	var exists *types.ResourceExistsException
	if !errors.As(err, &exists) {
		return "", fmt.Errorf("creating the %s secret: %v", kind, redactSecret(err, token))
	}
	update, err := client.UpdateSecret(ctx, &secretsmanager.UpdateSecretInput{
		SecretId:     aws.String(secretName),
		SecretString: aws.String(token),
	})
	if err != nil {
		return "", fmt.Errorf("updating the %s secret: %v", kind, redactSecret(err, token))
	}
	if update.ARN == nil || aws.ToString(update.ARN) == "" {
		return "", fmt.Errorf("updating the %s secret returned no ARN", kind)
	}
	return aws.ToString(update.ARN), nil
}

func redactSecret(err error, token string) string {
	if err == nil {
		return ""
	}
	message := err.Error()
	if token != "" {
		message = strings.ReplaceAll(message, token, "[redacted]")
	}
	return message
}

// WorkspaceContract is the instruction appended to the custom agent's system
// prompt. It is kept as a small pure helper for callers that compose prompts.
func WorkspaceContract(instructions string) string {
	const contract = "Your task names a workspace directory. Use the workspace tools to read and write files beneath that directory; do not use direct DynamoDB access for factory state."
	if instructions == "" {
		return contract
	}
	return instructions + "\n\n" + contract
}
