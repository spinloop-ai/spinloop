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
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/arn"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager/types"
	"github.com/spinloop-ai/spinloop/internal/scaffoldcontract"
)

const (
	// MetadataFile is the dispatch contract written beside agentcore.json.
	// It deliberately contains addresses and configuration, never credentials.
	MetadataFile = "spinloop-runtime.json"
	// ScaffoldContractVersion identifies the generated runtime's durable
	// attempt execution, completion and evidence contract. Older scaffolds did
	// not carry this marker and must be redeployed rather than dispatched blindly.
	ScaffoldContractVersion = scaffoldcontract.Version
	// LegacyScaffoldContractVersion is the immediately preceding generated
	// contract. Feature-specific checks enforce the current version where needed.
	LegacyScaffoldContractVersion = scaffoldcontract.LegacyVersion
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

var (
	awsRegionPattern       = regexp.MustCompile(`^[a-z]{2}(?:-[a-z0-9]+)+-[0-9]+$`)
	secretSuffixPattern    = regexp.MustCompile(`^[A-Za-z0-9]+$`)
	runtimeNamePattern     = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,47}$`)
	targetNamePattern      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
	runtimeResourcePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)
)

func supportedAWSPartition(partition string) bool {
	switch partition {
	case "aws", "aws-us-gov", "aws-cn":
		return true
	default:
		return false
	}
}

func validAWSRegion(region string) bool {
	return awsRegionPattern.MatchString(region)
}

func partitionForAWSRegion(region string) string {
	if strings.HasPrefix(region, "cn-") {
		return "aws-cn"
	}
	if strings.HasPrefix(region, "us-gov-") {
		return "aws-us-gov"
	}
	return "aws"
}

// ValidateS3Key applies the single relative-key rule shared by runtime writes
// and deployment validation. S3 keys are not filesystem paths: reject ambiguous
// dot segments (including percent-encoded ones), empty segments and absolute
// paths rather than letting different callers interpret them differently.
func ValidateS3Key(key string) error {
	if key == "" {
		return fmt.Errorf("the S3 key is empty")
	}
	if strings.HasPrefix(key, "/") || strings.Contains(key, "\\") {
		return fmt.Errorf("the S3 key %q is not a safe relative key", key)
	}
	for _, char := range key {
		if char < 0x20 || char == 0x7f {
			return fmt.Errorf("the S3 key %q contains a control character", key)
		}
	}
	for _, segment := range strings.Split(key, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return fmt.Errorf("the S3 key %q contains an empty or dot segment", key)
		}
		decoded, err := url.PathUnescape(segment)
		if err != nil {
			return fmt.Errorf("the S3 key %q has invalid percent encoding", key)
		}
		if decoded == "." || decoded == ".." || strings.ContainsAny(decoded, "/\\") {
			return fmt.Errorf("the S3 key %q contains an encoded dot segment or separator", key)
		}
	}
	return nil
}

// NormalizeS3Prefix canonicalizes a prefix for both IAM and object writes.
// Leading/trailing slashes are deployment syntax, not part of the key prefix.
func NormalizeS3Prefix(prefix, fallback string) (string, error) {
	normalized := strings.Trim(prefix, "/")
	if normalized == "" {
		normalized = fallback
	}
	if err := ValidateS3Key(normalized); err != nil {
		return "", fmt.Errorf("invalid S3 prefix %q: %v", prefix, err)
	}
	return normalized, nil
}

// NormalizeWorkspaceConfig resolves the effective destinations shared by the
// generated runtime, its IAM policy and the factory payload.
func NormalizeWorkspaceConfig(config WorkspaceConfig) (WorkspaceConfig, error) {
	if config.Bucket == "" {
		return WorkspaceConfig{}, fmt.Errorf("workspace.bucket is required")
	}
	prefix, err := NormalizeS3Prefix(config.Prefix, DefaultWorkspacePrefix)
	if err != nil {
		return WorkspaceConfig{}, err
	}
	logsBucket := config.LogsBucket
	if logsBucket == "" {
		logsBucket = config.Bucket
	}
	logsPrefix, err := NormalizeS3Prefix(config.LogsPrefix, DefaultLogPrefix)
	if err != nil {
		return WorkspaceConfig{}, err
	}
	config.Prefix = prefix
	config.LogsBucket = logsBucket
	config.LogsPrefix = logsPrefix
	return config, nil
}

// JoinS3Key joins a canonical prefix and a relative object key without
// introducing leading slashes or dot segments.
func JoinS3Key(prefix, relative string) (string, error) {
	if err := ValidateS3Key(relative); err != nil {
		return "", err
	}
	if prefix == "" {
		return relative, nil
	}
	normalized, err := NormalizeS3Prefix(prefix, "")
	if err != nil {
		return "", err
	}
	key := normalized + "/" + relative
	if err := ValidateS3Key(key); err != nil {
		return "", err
	}
	return key, nil
}

// ValidateHTTPURL rejects ambiguous URLs before they cross a deployment
// boundary. In particular, URL parsers normalize dot segments, so inspect both
// the raw and parsed paths.
func ValidateHTTPURL(raw, label string) error {
	lower := strings.ToLower(raw)
	if raw == "" || (!strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://")) || strings.ContainsAny(raw, "\\\x00\r\n\t ") {
		return fmt.Errorf("%s must be an absolute HTTP(S) URL without userinfo, query or fragment", label)
	}
	parsed, err := url.Parse(raw)
	if err != nil || (!strings.EqualFold(parsed.Scheme, "http") && !strings.EqualFold(parsed.Scheme, "https")) || parsed.Hostname() == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return fmt.Errorf("%s must be an absolute HTTP(S) URL without userinfo, query or fragment", label)
	}
	for _, char := range raw {
		if char < 0x20 || char == 0x7f {
			return fmt.Errorf("%s contains a control character", label)
		}
	}
	for _, path := range []string{parsed.Path, parsed.EscapedPath()} {
		for _, segment := range strings.Split(path, "/") {
			decoded, decodeErr := url.PathUnescape(segment)
			if decodeErr == nil && (decoded == "." || decoded == ".." || strings.ContainsAny(decoded, "/\\")) {
				return fmt.Errorf("%s contains a dot segment or encoded separator", label)
			}
		}
	}
	return nil
}

// ValidateDeployOptions validates all non-secret identities before deploy makes
// an AWS or AgentCore call. Secret values themselves are never inspected here.
func ValidateDeployOptions(opts DeployOptions) error {
	if opts.Name == "" {
		return fmt.Errorf("the runtime name is required")
	}
	if !runtimeNamePattern.MatchString(opts.Name) {
		return fmt.Errorf("the runtime name %q is invalid", opts.Name)
	}
	if opts.Region != "" && !validAWSRegion(opts.Region) {
		return fmt.Errorf("the AWS region %q is invalid", opts.Region)
	}
	if opts.Account != "" && !validDeploymentAccount(opts.Account) {
		return fmt.Errorf("the AWS account %q is invalid", opts.Account)
	}
	if opts.Target != "" && !targetNamePattern.MatchString(opts.Target) {
		return fmt.Errorf("the deployment target %q is invalid", opts.Target)
	}
	if opts.MaxIterations < 0 || opts.MaxTokens < 0 || opts.TimeoutSeconds < 0 {
		return fmt.Errorf("invocation limits must be positive when supplied")
	}
	if opts.GatewayURL != "" {
		if err := ValidateHTTPURL(opts.GatewayURL, "the gateway URL"); err != nil {
			return err
		}
	}
	if opts.FactoryAPIURL != "" {
		if err := ValidateHTTPURL(opts.FactoryAPIURL, "the factory API URL"); err != nil {
			return err
		}
	}
	if opts.GatewaySecretArn != "" {
		if err := ValidateSecretARN(opts.GatewaySecretArn, opts.Region, opts.Account, opts.Name, "gateway"); err != nil {
			return fmt.Errorf("the gateway secret ARN is invalid: %v", err)
		}
	}
	if opts.FactoryAPISecretArn != "" {
		if err := ValidateSecretARN(opts.FactoryAPISecretArn, opts.Region, opts.Account, opts.Name, "factory-api"); err != nil {
			return fmt.Errorf("the factory API secret ARN is invalid: %v", err)
		}
	}
	_, err := NormalizeWorkspaceConfig(opts.Workspace)
	return err
}

// NormalizeDeploymentIdentity fills legacy fields that the runtime ARN already
// proves. It never overwrites a supplied value; conflicting identities are still
// rejected by ValidateDeploymentIdentity.
func NormalizeDeploymentIdentity(deployment Deployment) Deployment {
	if deployment.Target == "" {
		deployment.Target = "default"
	}
	if deployment.RuntimeArn != "" {
		if parsed, err := arn.Parse(deployment.RuntimeArn); err == nil {
			if deployment.Region == "" {
				deployment.Region = parsed.Region
			}
			if deployment.Account == "" {
				deployment.Account = parsed.AccountID
			}
		}
	}
	return deployment
}

// ValidateScaffoldContractVersion fails closed for a missing or unknown
// generated scaffold. The immediately preceding contract remains dispatchable
// for invocations that do not use features added by the current contract;
// feature-specific checks enforce the current version where required.
func ValidateScaffoldContractVersion(version int) error {
	if version != LegacyScaffoldContractVersion && version != ScaffoldContractVersion {
		return fmt.Errorf("the custom runtime scaffold contract version %d is missing or unsupported (required %d or legacy %d); run `spinloop factory deploy` again or use a new runtime/project", version, ScaffoldContractVersion, LegacyScaffoldContractVersion)
	}
	return nil
}

// ValidateShellScaffoldContractVersion refuses a runtime that predates shell
// workflow steps. Prompt-only deployments may remain on the legacy contract.
func ValidateShellScaffoldContractVersion(version int) error {
	if version < ScaffoldContractVersion {
		return fmt.Errorf("shell workflow steps require custom runtime scaffold contract version %d; redeploy with `spinloop factory deploy` or use a new runtime/project", ScaffoldContractVersion)
	}
	return nil
}

// ValidateDeploymentIdentity validates a recorded deployment before it is used
// for STS, workspace, state or credential-provider construction.
func ValidateDeploymentIdentity(deployment Deployment) error {
	switch deployment.State {
	case DeployedState, LocalState, "deploying", "failed":
	default:
		return fmt.Errorf("the recorded deployment state %q is invalid", deployment.State)
	}
	if !runtimeNamePattern.MatchString(deployment.Runtime) {
		return fmt.Errorf("the recorded runtime name %q is invalid", deployment.Runtime)
	}
	if deployment.State == DeployedState {
		if deployment.Region == "" || deployment.Target == "" || deployment.Account == "" || deployment.RuntimeArn == "" {
			return fmt.Errorf("the deployed runtime record is missing its region, target, account or runtime ARN")
		}
	}
	if deployment.Region != "" && !validAWSRegion(deployment.Region) {
		return fmt.Errorf("the recorded AWS region %q is invalid", deployment.Region)
	}
	if deployment.Account != "" && !validDeploymentAccount(deployment.Account) {
		return fmt.Errorf("the recorded AWS account %q is invalid", deployment.Account)
	}
	if deployment.Target != "" && !targetNamePattern.MatchString(deployment.Target) {
		return fmt.Errorf("the recorded deployment target %q is invalid", deployment.Target)
	}
	if deployment.RuntimeArn != "" {
		if err := ValidateRuntimeARNIdentity(deployment.RuntimeArn, deployment.Region, deployment.Account, deployment.Runtime); err != nil {
			return fmt.Errorf("the recorded runtime ARN is invalid: %v", err)
		}
	}
	if deployment.Endpoint != "" {
		if err := ValidateHTTPURL(deployment.Endpoint, "the recorded gateway URL"); err != nil {
			return err
		}
	}
	if deployment.FactoryAPIURL != "" {
		if err := ValidateHTTPURL(deployment.FactoryAPIURL, "the recorded factory API URL"); err != nil {
			return err
		}
	}
	if deployment.FactoryAPISecretArn != "" {
		if err := ValidateSecretARN(deployment.FactoryAPISecretArn, deployment.Region, deployment.Account, deployment.Runtime, "factory-api"); err != nil {
			return fmt.Errorf("the recorded factory API secret ARN is invalid: %v", err)
		}
	}
	_, err := NormalizeWorkspaceConfig(deployment.Workspace)
	return err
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
	Target              string
	Account             string
	Prompt              string
	Workspace           WorkspaceConfig
	MaxIterations       int
	MaxTokens           int
	TimeoutSeconds      int
	PolicyPath          string
}

// Deployment is the local record consumed by agentcore dispatch and status.
// RuntimeArn is the AgentCore Runtime V2 ARN, not a managed harness ARN.
type Deployment struct {
	Version                 int             `json:"version"`
	ScaffoldContractVersion int             `json:"scaffoldContractVersion,omitempty"`
	Project                 string          `json:"project"`
	Runtime                 string          `json:"runtime"`
	RuntimeArn              string          `json:"runtimeArn,omitempty"`
	Region                  string          `json:"region,omitempty"`
	Target                  string          `json:"target,omitempty"`
	Account                 string          `json:"account,omitempty"`
	State                   string          `json:"state"`
	Model                   string          `json:"model,omitempty"`
	Endpoint                string          `json:"endpoint,omitempty"`
	FactoryAPIURL           string          `json:"factoryApiUrl,omitempty"`
	FactoryAPISecretArn     string          `json:"factoryApiSecretArn,omitempty"`
	Workspace               WorkspaceConfig `json:"workspace"`
	MaxIterations           int             `json:"maxIterations,omitempty"`
	MaxTokens               int             `json:"maxTokens,omitempty"`
	TimeoutSeconds          int             `json:"timeoutSeconds,omitempty"`
}

// MetadataPath returns the local dispatch metadata path for project.
func MetadataPath(project string) string {
	return filepath.Join(project, "agentcore", MetadataFile)
}

// NewDeployment starts the local record for a resolved deployment.
func NewDeployment(opts DeployOptions, state string) Deployment {
	target := opts.Target
	if target == "" {
		target = "default"
	}
	return Deployment{
		Version:                 1,
		ScaffoldContractVersion: ScaffoldContractVersion,
		Project:                 opts.Project,
		Runtime:                 opts.Name,
		Region:                  opts.Region,
		Target:                  target,
		Account:                 opts.Account,
		State:                   state,
		Model:                   opts.Model,
		Endpoint:                opts.GatewayURL,
		FactoryAPIURL:           opts.FactoryAPIURL,
		FactoryAPISecretArn:     opts.FactoryAPISecretArn,
		Workspace:               opts.Workspace,
		MaxIterations:           opts.MaxIterations,
		MaxTokens:               opts.MaxTokens,
		TimeoutSeconds:          opts.TimeoutSeconds,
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
	if err := ValidateDeployOptions(opts); err != nil {
		return nil, err
	}
	env, err := runtimeEnvironment(opts)
	if err != nil {
		return nil, err
	}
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
func runtimeEnvironment(opts DeployOptions) (map[string]string, error) {
	workspace, err := NormalizeWorkspaceConfig(opts.Workspace)
	if err != nil {
		return nil, err
	}
	env := map[string]string{
		"SPINLOOP_MODEL":              opts.Model,
		"SPINLOOP_GATEWAY_URL":        opts.GatewayURL,
		"SPINLOOP_GATEWAY_SECRET_ARN": opts.GatewaySecretArn,
		"SPINLOOP_RUNTIME_NAME":       opts.Name,
		"SPINLOOP_WORKSPACE_BUCKET":   workspace.Bucket,
		"SPINLOOP_WORKSPACE_PREFIX":   workspace.Prefix,
		"SPINLOOP_LOG_BUCKET":         workspace.LogsBucket,
		"SPINLOOP_LOG_PREFIX":         workspace.LogsPrefix,
	}
	if opts.Region != "" {
		env["SPINLOOP_REGION"] = opts.Region
	}
	if opts.Account != "" {
		env["SPINLOOP_ACCOUNT"] = opts.Account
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
	if opts.Region != "" {
		// The generated S3 and Secrets Manager clients use the same resolved
		// region as the deployment, rather than an ambient runtime default.
		env["AWS_REGION"] = opts.Region
	}
	return env, nil
}

// ConfigureRuntime reconciles the existing custom runtime entry after a
// redeploy. Unrelated resources, environment variables and policies are kept;
// only spinloop's managed runtime settings are replaced.
func ConfigureRuntime(project string, opts DeployOptions) error {
	if err := ValidateDeployOptions(opts); err != nil {
		return err
	}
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
		"SPINLOOP_RUNTIME_NAME", "SPINLOOP_REGION", "SPINLOOP_ACCOUNT",
		"SPINLOOP_MAX_ITERATIONS", "SPINLOOP_MAX_TOKENS", "SPINLOOP_TIMEOUT_SECONDS", "AWS_REGION",
	} {
		delete(envByName, name)
	}
	env, err := runtimeEnvironment(opts)
	if err != nil {
		return err
	}
	for name, value := range env {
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
	workspace, err := NormalizeWorkspaceConfig(opts.Workspace)
	if err != nil {
		// The compatibility signature cannot return an error. Fail closed for
		// direct callers; WritePolicy/AddRuntimeArgs/ConfigureRuntime validate
		// first and return the actionable error to deployment users.
		return PolicyDocument{Version: "2012-10-17", Statement: []PolicyStatement{}}
	}
	if (opts.Region != "" && !validAWSRegion(opts.Region)) || (opts.Account != "" && !validDeploymentAccount(opts.Account)) {
		return PolicyDocument{Version: "2012-10-17", Statement: []PolicyStatement{}}
	}
	for _, secret := range []struct {
		raw, kind string
	}{{opts.GatewaySecretArn, "gateway"}, {opts.FactoryAPISecretArn, "factory-api"}} {
		if secret.raw != "" && (opts.Name == "" || ValidateSecretARN(secret.raw, opts.Region, opts.Account, opts.Name, secret.kind) != nil) {
			return PolicyDocument{Version: "2012-10-17", Statement: []PolicyStatement{}}
		}
	}
	bucket := workspace.Bucket
	prefix := workspace.Prefix
	if prefix == "" {
		prefix = DefaultWorkspacePrefix
	}
	logsBucket := workspace.LogsBucket
	if logsBucket == "" {
		logsBucket = bucket
	}
	logsPrefix := workspace.LogsPrefix
	if logsPrefix == "" {
		logsPrefix = DefaultLogPrefix
	}
	partition := deploymentPartition(opts)
	bucketARN := func(name string) string { return "arn:" + partition + ":s3:::" + name }
	objectARN := func(name, keyPrefix string) string {
		return "arn:" + partition + ":s3:::" + name + "/" + strings.Trim(keyPrefix, "/") + "/*"
	}
	statements := []PolicyStatement{
		{
			Sid:      "SpinloopWorkspaceObjects",
			Effect:   "Allow",
			Action:   []string{"s3:GetObject"},
			Resource: []string{objectARN(bucket, prefix)},
		},
		{
			Sid:      "SpinloopWorkspaceStagingPut",
			Effect:   "Allow",
			Action:   []string{"s3:PutObject"},
			Resource: []string{objectARN(bucket, prefix+"/staging")},
		},
		{
			Sid:      "SpinloopLogObjects",
			Effect:   "Allow",
			Action:   []string{"s3:PutObject"},
			Resource: []string{objectARN(logsBucket, logsPrefix)},
		},
	}
	// S3 uses ListBucket permission to distinguish an absent object from an
	// access refusal. Without it, GetObject can return 403 for a missing
	// snapshot, which the runtime must not mistake for an empty workspace.
	// Keep enumeration scoped to the prefixes the runtime actually uses.
	for _, list := range []struct {
		sid, bucket, prefix string
	}{
		{sid: "SpinloopWorkspaceList", bucket: bucket, prefix: prefix},
		{sid: "SpinloopLogsList", bucket: logsBucket, prefix: logsPrefix},
	} {
		statements = append(statements, PolicyStatement{
			Sid:      list.sid,
			Effect:   "Allow",
			Action:   []string{"s3:ListBucket"},
			Resource: []string{bucketARN(list.bucket)},
			Condition: map[string]any{
				"StringLike": map[string]any{"s3:prefix": []string{list.prefix + "/*"}},
			},
		})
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
	if err := ValidateDeployOptions(opts); err != nil {
		return "", err
	}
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

// DeploymentTarget is one AgentCore CLI target and the AWS identity/region
// that target selects. Account is empty when the target relies on its ambient
// credential profile.
type DeploymentTarget struct {
	Name    string
	Region  string
	Account string
}

func validDeploymentAccount(account string) bool {
	if len(account) != 12 {
		return false
	}
	for _, char := range account {
		if char < '0' || char > '9' {
			return false
		}
	}
	return true
}

func deploymentPartition(opts DeployOptions) string {
	for _, raw := range []string{opts.GatewaySecretArn, opts.FactoryAPISecretArn} {
		if raw == "" {
			continue
		}
		if parsed, err := arn.Parse(raw); err == nil && supportedAWSPartition(parsed.Partition) {
			return parsed.Partition
		}
	}
	return partitionForAWSRegion(opts.Region)
}

func loadRuntimeAWSConfig(region string) (aws.Config, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if region != "" {
		return config.LoadDefaultConfig(ctx, config.WithRegion(region))
	}
	return config.LoadDefaultConfig(ctx)
}

func ambientDeploymentTarget(region string) (DeploymentTarget, error) {
	if !validAWSRegion(region) {
		return DeploymentTarget{}, fmt.Errorf("the AWS region %q is invalid", region)
	}
	return DeploymentTarget{Name: "default", Region: region}, nil
}

// ResolveDeploymentTarget resolves the target used by every AgentCore CLI
// step. A named target is authoritative for its region: an explicit region
// that disagrees with it is rejected instead of silently deploying elsewhere.
// With no named target, an unambiguous sole/default target is selected; multiple
// targets without a default require --target.
func ResolveDeploymentTarget(project, explicitTarget, explicitRegion string) (DeploymentTarget, error) {
	if explicitRegion != "" && !validAWSRegion(explicitRegion) {
		return DeploymentTarget{}, fmt.Errorf("the AWS region %q is invalid", explicitRegion)
	}
	type targetEntry struct {
		Name      string `json:"name"`
		Region    string `json:"region"`
		Account   string `json:"account"`
		AccountID string `json:"accountId"`
	}
	var entries []targetEntry
	data, err := os.ReadFile(filepath.Join(project, "agentcore", "aws-targets.json"))
	if err == nil {
		if err := json.Unmarshal(data, &entries); err != nil {
			return DeploymentTarget{}, fmt.Errorf("reading the AgentCore deployment targets: %v", err)
		}
	} else if !os.IsNotExist(err) {
		return DeploymentTarget{}, fmt.Errorf("reading the AgentCore deployment targets: %v", err)
	}
	seenTargets := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if entry.Name == "" || seenTargets[entry.Name] {
			return DeploymentTarget{}, fmt.Errorf("the AgentCore deployment targets contain a missing or duplicate target name %q", entry.Name)
		}
		seenTargets[entry.Name] = true
		if entry.Region == "" {
			return DeploymentTarget{}, fmt.Errorf("the AgentCore deployment target %q has no region", entry.Name)
		}
		if !validAWSRegion(entry.Region) {
			return DeploymentTarget{}, fmt.Errorf("the AgentCore deployment target %q has invalid region %q", entry.Name, entry.Region)
		}
		account, accountID := entry.Account, entry.AccountID
		if account != "" && accountID != "" && account != accountID {
			return DeploymentTarget{}, fmt.Errorf("the AgentCore deployment target %q has conflicting account fields", entry.Name)
		}
		if account == "" {
			account = accountID
		}
		if account != "" && !validDeploymentAccount(account) {
			return DeploymentTarget{}, fmt.Errorf("the AgentCore deployment target %q has invalid account %q", entry.Name, account)
		}
	}
	entryFor := func(name string) (targetEntry, bool) {
		for _, entry := range entries {
			if entry.Name == name {
				return entry, true
			}
		}
		return targetEntry{}, false
	}
	makeTarget := func(entry targetEntry) (DeploymentTarget, error) {
		if entry.Region == "" {
			return DeploymentTarget{}, fmt.Errorf("the AgentCore deployment target %q has no region", entry.Name)
		}
		if !validAWSRegion(entry.Region) {
			return DeploymentTarget{}, fmt.Errorf("the AgentCore deployment target %q has invalid region %q", entry.Name, entry.Region)
		}
		account := entry.Account
		if account == "" {
			account = entry.AccountID
		}
		if account != "" && !validDeploymentAccount(account) {
			return DeploymentTarget{}, fmt.Errorf("the AgentCore deployment target %q has invalid account %q", entry.Name, account)
		}
		return DeploymentTarget{Name: entry.Name, Region: entry.Region, Account: account}, nil
	}
	if explicitTarget != "" {
		entry, found := entryFor(explicitTarget)
		if !found {
			// Older spinloop metadata records the CLI's implicit default target
			// even when aws-targets.json has not been written yet. Preserve that
			// deployment only when its recorded or ambient region is available.
			if explicitTarget == "default" {
				region := explicitRegion
				if region == "" {
					region = os.Getenv("AWS_REGION")
				}
				if region == "" {
					region = os.Getenv("AWS_DEFAULT_REGION")
				}
				if region != "" {
					return ambientDeploymentTarget(region)
				}
			}
			return DeploymentTarget{}, fmt.Errorf("the AgentCore deployment target %q is not present in agentcore/aws-targets.json", explicitTarget)
		}
		if explicitRegion != "" && explicitRegion != entry.Region {
			return DeploymentTarget{}, fmt.Errorf("the requested region %s conflicts with deployment target %q in %s; choose one", explicitRegion, explicitTarget, entry.Region)
		}
		return makeTarget(entry)
	}
	if len(entries) > 0 {
		if explicitRegion != "" {
			var matches []targetEntry
			for _, entry := range entries {
				if entry.Region == explicitRegion {
					matches = append(matches, entry)
				}
			}
			if len(matches) == 0 {
				return DeploymentTarget{}, fmt.Errorf("no AgentCore deployment target uses region %s; choose --target or a matching --region", explicitRegion)
			}
			if len(matches) > 1 {
				return DeploymentTarget{}, fmt.Errorf("region %s matches multiple AgentCore deployment targets; choose --target", explicitRegion)
			}
			return makeTarget(matches[0])
		}
		if entry, found := entryFor("default"); found {
			return makeTarget(entry)
		}
		if len(entries) == 1 {
			return makeTarget(entries[0])
		}
		return DeploymentTarget{}, fmt.Errorf("multiple AgentCore deployment targets are present; choose --target")
	}
	if explicitRegion != "" {
		return ambientDeploymentTarget(explicitRegion)
	}
	// Ambient region is a fallback only after an explicit target, explicit
	// region, recorded default, or sole target has had a chance to select.
	for _, key := range []string{"AWS_REGION", "AWS_DEFAULT_REGION"} {
		if region := os.Getenv(key); region != "" {
			return ambientDeploymentTarget(region)
		}
	}
	cfg, err := loadRuntimeAWSConfig("")
	if err == nil && cfg.Region != "" {
		return ambientDeploymentTarget(cfg.Region)
	}
	return DeploymentTarget{}, fmt.Errorf("--region or --target is required (the AWS deployment target), or set AWS_REGION or configure a deployment target")
}

// ResolveRegion resolves the region needed for the gateway secret and the CLI
// invocation. Explicit flags and the environment win; otherwise the project's
// recorded target is used, then the standard AWS configuration.
func ResolveRegion(project, explicit string) (string, error) {
	if explicit != "" {
		if !validAWSRegion(explicit) {
			return "", fmt.Errorf("the AWS region %q is invalid", explicit)
		}
		return explicit, nil
	}
	for _, key := range []string{"AWS_REGION", "AWS_DEFAULT_REGION"} {
		if region := os.Getenv(key); region != "" {
			if !validAWSRegion(region) {
				return "", fmt.Errorf("the AWS region %q from %s is invalid", region, key)
			}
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
				if !validAWSRegion(chosen) {
					return "", fmt.Errorf("the recorded AWS region %q is invalid", chosen)
				}
				return chosen, nil
			}
		}
	}
	cfg, err := loadRuntimeAWSConfig("")
	if err == nil && cfg.Region != "" {
		if !validAWSRegion(cfg.Region) {
			return "", fmt.Errorf("the configured AWS region %q is invalid", cfg.Region)
		}
		return cfg.Region, nil
	}
	return "", fmt.Errorf("--region is required (the AWS region for the runtime and gateway secret), or set AWS_REGION or configure a deployment target")
}

func parseSecretsManagerARN(raw, kind string) (arn.ARN, error) {
	parsed, err := arn.Parse(raw)
	if err != nil {
		return arn.ARN{}, fmt.Errorf("parsing the %s secret ARN: %v", kind, err)
	}
	if !supportedAWSPartition(parsed.Partition) {
		return arn.ARN{}, fmt.Errorf("the %s secret ARN uses unsupported partition %q", kind, parsed.Partition)
	}
	if !validAWSRegion(parsed.Region) {
		return arn.ARN{}, fmt.Errorf("the %s secret ARN has invalid region %q", kind, parsed.Region)
	}
	if partitionForAWSRegion(parsed.Region) != parsed.Partition {
		return arn.ARN{}, fmt.Errorf("the %s secret ARN partition %q does not match region %q", kind, parsed.Partition, parsed.Region)
	}
	if !validDeploymentAccount(parsed.AccountID) {
		return arn.ARN{}, fmt.Errorf("the %s secret ARN has invalid account %q", kind, parsed.AccountID)
	}
	if parsed.Service != "secretsmanager" {
		return arn.ARN{}, fmt.Errorf("the %s credential ARN is not a Secrets Manager ARN", kind)
	}
	if parsed.Resource == "" {
		return arn.ARN{}, fmt.Errorf("the %s secret ARN has an empty resource", kind)
	}
	return parsed, nil
}

// SecretARNMatches reports whether a Secrets Manager ARN belongs to the selected
// region and, when supplied, account. Malformed ARNs and non-Secrets Manager
// resources are errors, never a reason to reuse an unexpected credential.
func SecretARNMatches(raw, region, account string) (bool, error) {
	if raw == "" {
		return false, nil
	}
	parsed, err := parseSecretsManagerARN(raw, "recorded")
	if err != nil {
		return false, err
	}
	if region != "" && parsed.Region != region {
		return false, nil
	}
	if account != "" && parsed.AccountID != account {
		return false, nil
	}
	return true, nil
}

// ValidateSecretARN checks both the selected AWS identity and the deterministic
// secret name/kind. A same-account ARN for another runtime or for the gateway
// is never a valid factory credential reference. Secrets Manager's random
// suffix is required; the bare deterministic name is not an ARN returned by
// Secrets Manager and must not be accepted as a credential reference.
func ValidateSecretARN(raw, region, account, runtimeName, kind string) error {
	if raw == "" {
		return fmt.Errorf("the %s secret ARN is empty", kind)
	}
	if runtimeName == "" || !runtimeNamePattern.MatchString(runtimeName) || (kind != "gateway" && kind != "factory-api") {
		return fmt.Errorf("the %s secret identity is incomplete", kind)
	}
	parsed, err := parseSecretsManagerARN(raw, kind)
	if err != nil {
		return err
	}
	if region != "" && parsed.Region != region {
		return fmt.Errorf("the %s secret ARN names region %q, not %q", kind, parsed.Region, region)
	}
	if account != "" && parsed.AccountID != account {
		return fmt.Errorf("the %s secret ARN names account %q, not %q", kind, parsed.AccountID, account)
	}
	expected := "secret:spinloop/runtime/" + runtimeName + "/" + kind + "-"
	suffix, ok := strings.CutPrefix(parsed.Resource, expected)
	if !ok || !secretSuffixPattern.MatchString(suffix) {
		return fmt.Errorf("the %s secret ARN does not name %s with a valid random suffix", kind, strings.TrimSuffix(expected, "-"))
	}
	return nil
}

// EnsureGatewaySecret creates or updates the deterministic gateway secret and
// returns its ARN. The token is passed only to the AWS SDK; it is never included
// in a file, CLI argument, metadata record, or command output. Errors are
// redacted before they reach the CLI.
func EnsureGatewaySecret(ctx context.Context, region, runtimeName, token string) (string, error) {
	if !validAWSRegion(region) {
		return "", fmt.Errorf("a valid AWS region is required for the gateway secret")
	}
	if !runtimeNamePattern.MatchString(runtimeName) {
		return "", fmt.Errorf("a valid runtime name is required for the gateway secret")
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
	if !validAWSRegion(region) {
		return "", fmt.Errorf("a valid AWS region is required for the factory API secret")
	}
	if !runtimeNamePattern.MatchString(runtimeName) {
		return "", fmt.Errorf("a valid runtime name is required for the factory API secret")
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generating the factory API secret: %v", err)
	}
	token := hex.EncodeToString(raw[:])
	return ensureSecret(ctx, region, "spinloop/runtime/"+runtimeName+"/factory-api", token, "factory API")
}

func ensureSecret(ctx context.Context, region, secretName, token, kind string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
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
func WorkspaceContract(prompt string) string {
	const contract = "Your task names a workspace directory. Use the workspace tools to read and write files beneath that directory; do not use direct DynamoDB access for factory state."
	if prompt == "" {
		return contract
	}
	return prompt + "\n\n" + contract
}
