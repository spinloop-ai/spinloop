// Factory-owned custom AgentCore Runtime V2 lifecycle. The named-project
// scaffold and deployment implementation live here; the commands are registered
// under `spinloop factory`, never as a top-level runtime alias.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsarn "github.com/aws/aws-sdk-go-v2/aws/arn"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	dynamotypes "github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/spf13/cobra"
	"github.com/spinloop-ai/spinloop/internal/cloud"
	"github.com/spinloop-ai/spinloop/internal/factory"
	"github.com/spinloop-ai/spinloop/internal/fleet"
	"github.com/spinloop-ai/spinloop/internal/harnesssrc"
	"github.com/spinloop-ai/spinloop/internal/runtime"
	"github.com/spinloop-ai/spinloop/internal/workspace"
	"gopkg.in/yaml.v3"
)

// factoryInitCmd builds the factory-owned `init <project-name>` subcommand.
// It reuses the named-project scaffold and its overwrite safeguards; the old
// top-level runtime command is deliberately not registered as an alias.
func factoryInitCmd() *cobra.Command {
	var overwrite bool
	c := &cobra.Command{
		Use:   "init <project-name>",
		Short: "create the custom runtime project and factory configuration",
		Long: `creates an empty AgentCore project named <project-name> and writes
factory.yaml and workflows.yaml in the working directory. The files select the
custom agentcore runtime backend and carry the project, runtime, model, gateway,
workspace and invocation settings shared by deploy and factory. The boilerplate
includes commented context examples; context.yaml is not created implicitly. An
existing project or configuration file is refused unless --overwrite is supplied.
Nothing is deployed and no deployed AWS resource is removed.`,
		Args:              cobra.ExactArgs(1),
		SilenceErrors:     true,
		SilenceUsage:      true,
		ValidArgsFunction: noPositionals,
		RunE: func(c *cobra.Command, args []string) error {
			return runRuntimeInit(args[0], overwrite)
		},
	}
	c.Flags().BoolVar(&overwrite, "overwrite", false, "replace the named project and generated configuration files")
	return c
}

const factoryConfigName = "factory.yaml"

// factoryConfigTemplate is the custom Runtime V2 starting configuration.
// Credentials are deliberately absent: the gateway token is read from its
// environment variable and stored only in Secrets Manager by deploy.
const factoryConfigTemplate = `# factory.yaml — shared by 'spinloop factory deploy' and
# 'spinloop factory'. An explicit flag wins over the file, field by field.

# The local harness used by bare/docker launches. The custom AgentCore runtime
# has its own Strands agent loop and does not use a managed harness.
harness: strands

# bare (a host process), docker (a container), fargate (hosted ECS), or
# agentcore (the custom Runtime V2 deployed by spinloop factory deploy).
# An explicit --dispatch wins.
#
# dispatch: bare
# dispatch: docker
# dispatch: fargate
dispatch: agentcore

# The empty AgentCore project created by spinloop factory init.
dispatch-agentcore-project: ./myproject

# The custom Runtime V2 name, not a managed harness name.
dispatch-agentcore-runtime: strands

# The model alias the custom Strands agent asks the fleet gateway for.
model: qwen3.6-27b

# Optional reusable context is declared in a separate context.yaml beside this
# file. Create it with skills and repositories, then select their IDs from a
# workflow in workflows.yaml. Example context.yaml:
# skills:
#   - id: documentation
#     source: git@github.com:example/agent-skills
# repos:
#   - id: shared-library
#     source: git@github.com:example/shared-library

# Optional endpoint and token-variable overrides. With no endpoint, deploy
# reads the gateway section from --fleet (default ./fleet.yaml).
# dispatch-agentcore-gateway: https://abc123.lambda-url.us-east-1.on.aws
# dispatch-agentcore-gateway-token-env: FLEET_GATEWAY_TOKEN
# dispatch-agentcore-region: us-east-1
# dispatch-agentcore-target: default

# Optional factory completion API address. The factory can also provide it per
# attempt; no API credential is written to this file or the runtime scaffold.
# dispatch-agentcore-factory-api-url: https://factory.example

# The custom agent's system prompt and per-invocation limits.
# prompt: |
#   You are a helpful coding agent.
# max-iterations: 25
# max-tokens: 4096
# timeout-seconds: 600

# The custom remote runtime requires an S3 workspace. Snapshots live at
# <prefix>/items/<item-id>.tar.gz; attempt transcripts and results live under
# the log prefix. create-if-not-exists is deploy's explicit permission to create
# a missing bucket. The factory never creates it.
workspace:
  store: s3
  bucket: my-workspaces
  create-if-not-exists: true
  # prefix: workspaces
  # excludes:
  #   - node_modules
  #   - .venv

# Durable state required by asynchronous agentcore attempts. 'spinloop factory
# bootstrap' creates the hosted table and outbox; attempt logs use the concrete
# logs bucket below unless it is overridden.
state:
  store: dynamodb
  table: my-state
  namespace: my-backlog
  logs-bucket: my-factory-logs
  logs-prefix: logs

# bare/docker/fargate options; agentcore carries its own remote configuration.
# baseDir: ./items
# env:
#   EXAMPLE: value
# startup: |
#   echo "starting"
# shutdown: |
#   echo "done"
`

const workflowsConfigName = "workflows.yaml"

const workflowsConfigTemplate = `# workflows.yaml — workflow definitions read by 'spinloop factory'.
# Each workflow is a named sequence of agent steps. Everything below is a
# commented example; an item names a workflow with 'workflow: design-build'.

# design-build:
#   - name: design
#     prompt: >
#       Plan the work, writing to PLAN.md in the workspace.
#   - name: implement
#     prompt: >
#       Implement the plan in PLAN.md.
#   - name: review
#     prompt: >
#       Review the changes against PLAN.md
#
# Optional context: declare matching IDs in context.yaml beside factory.yaml,
# then select them at workflow level using the object form:
#
# design-with-context:
#   steps:
#     - name: design
#       instructions: >
#         Plan the work using the documentation and shared-library context.
#   context:
#     - documentation
#     - shared-library
`

var agentcoreProjectNamePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]*$`)

// runtimeInitProjectHint returns a command that the init command accepts. A
// path such as "." or a hyphenated directory is not a valid project name, so
// the guidance must ask for a valid name rather than repeating the path.
func runtimeInitProjectHint(project string) string {
	clean := filepath.Clean(project)
	name := filepath.Base(clean)
	if clean != "." && agentcoreProjectNamePattern.MatchString(name) {
		return "spinloop factory init " + name
	}
	return "spinloop factory init <project-name> with a valid project name"
}

// runRuntimeInit creates the named empty AgentCore project and the two custom
// runtime configuration files. Overwrite is limited to the local project
// scaffold and those files; deployed AWS resources are never removed.
func runRuntimeInit(projectName string, overwrite bool) error {
	if !agentcoreProjectNamePattern.MatchString(projectName) {
		return fmt.Errorf("invalid AgentCore project name %q — use a letter followed by letters and numbers", projectName)
	}
	projectDir := projectName
	configNames := []string{factoryConfigName, workflowsConfigName}
	existingConfigs := map[string]bool{}
	for _, name := range configNames {
		if info, err := os.Stat(name); err == nil {
			if !overwrite {
				return fmt.Errorf("%s already exists — pass --overwrite to replace it", name)
			}
			if !info.Mode().IsRegular() {
				return fmt.Errorf("%s already exists and is not a regular file — refusing to overwrite it", name)
			}
			existingConfigs[name] = true
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("checking %s: %v", name, err)
		}
	}

	projectExists := false
	if info, err := os.Stat(projectDir); err == nil {
		if !info.IsDir() {
			return fmt.Errorf("AgentCore project path %q is not a directory", projectDir)
		}
		projectExists = true
		if !overwrite {
			return fmt.Errorf("AgentCore project %q already exists — pass --overwrite to replace it", projectName)
		}
		if err := runtime.ValidateRuntimeProject(projectDir); err != nil {
			return fmt.Errorf("refusing to overwrite AgentCore project %q: %v", projectName, err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("checking AgentCore project %q: %v", projectDir, err)
	}

	backupParent, err := os.MkdirTemp(".", ".spinloop-init-backup-")
	if err != nil {
		return fmt.Errorf("preparing project overwrite: %v", err)
	}
	backupPath := ""
	projectBackedUp := false
	if projectExists {
		backupPath = filepath.Join(backupParent, projectName)
		if err := os.Rename(projectDir, backupPath); err != nil {
			_ = os.RemoveAll(backupParent)
			return fmt.Errorf("preparing project overwrite: %v", err)
		}
		projectBackedUp = true
	}
	configBackups := map[string]string{}
	configWriteStarted := map[string]bool{}
	rollback := func() {
		if projectBackedUp || !projectExists {
			_ = os.RemoveAll(projectDir)
		}
		if projectBackedUp {
			_ = os.Rename(backupPath, projectDir)
		}
		for _, name := range configNames {
			if backup, ok := configBackups[name]; ok {
				_ = os.RemoveAll(name)
				_ = os.Rename(backup, name)
			} else if configWriteStarted[name] {
				_ = os.RemoveAll(name)
			}
		}
		_ = os.RemoveAll(backupParent)
	}
	for _, name := range configNames {
		if !existingConfigs[name] {
			continue
		}
		backup := filepath.Join(backupParent, name)
		if err := os.Rename(name, backup); err != nil {
			rollback()
			return fmt.Errorf("preparing %s overwrite: %v", name, err)
		}
		configBackups[name] = backup
	}

	if err := runRuntimeStep(".", []string{"create", "--name", projectName, "--template", "empty"}, nil, nil); err != nil {
		rollback()
		return fmt.Errorf("creating AgentCore project %q: %v", projectName, err)
	}
	if err := runtime.ValidateRuntimeProject(projectDir); err != nil {
		rollback()
		return fmt.Errorf("validating created AgentCore project %q: %v", projectName, err)
	}

	config := strings.ReplaceAll(factoryConfigTemplate, "myproject", projectName)
	configWriteStarted[factoryConfigName] = true
	if err := os.WriteFile(factoryConfigName, []byte(config), 0o600); err != nil {
		rollback()
		return fmt.Errorf("writing %s: %v", factoryConfigName, err)
	}
	configWriteStarted[workflowsConfigName] = true
	if err := os.WriteFile(workflowsConfigName, []byte(workflowsConfigTemplate), 0o600); err != nil {
		rollback()
		return fmt.Errorf("writing %s: %v", workflowsConfigName, err)
	}
	_ = os.RemoveAll(backupParent)
	fmt.Printf("Created empty AgentCore project %q.\n", projectName)
	fmt.Printf("Wrote %s and %s — custom Runtime V2 configuration and workflow definitions.\n\n", factoryConfigName, workflowsConfigName)
	fmt.Print(`getting started with spinloop factory:

  1. Install Node.js 22 and the AgentCore CLI if needed:
       npm install -g @aws/agentcore
     Node.js 22 includes npm; ensure its global bin directory is on PATH.

  2. Deploy the fleet gateway and name its Function URL in fleet.yaml:
       spinloop gateway deploy --fleet ./fleet.yaml

  3. Provision the hosted API, durable state, logs and dispatcher (the plan is
     reviewed before anything is changed; the generated log bucket is
     my-factory-logs):
       spinloop factory bootstrap --fleet ./fleet.yaml

  4. Validate the S3 workspace, deploy the custom Runtime V2 agent and
     configure the dispatcher using the bootstrapped Function URL:
       spinloop factory deploy --fleet ./fleet.yaml

  5. Check the hosted factory and custom runtime together:
       spinloop factory status

  6. If the workspace bucket is missing, either create it yourself or allow
     the explicit workspace.create-if-not-exists setting in factory.yaml:
       aws s3api create-bucket --bucket my-workspaces

  7. Dispatch items through the custom runtime:
       spinloop factory

see 'spinloop factory deploy --help' for the full flag set.
`)
	return nil
}

// runtimeDeployFlags carries explicit flags. Each wins over factory.yaml's
// corresponding custom runtime field.
type runtimeDeployFlags struct {
	factoryConfig   string
	ref             string
	project         string
	name            string
	fleet           string
	gateway         string
	gatewayTokenEnv string
	region          string
	target          string
	model           string
	prompt          string
	promptSet       bool
	factoryAPIURL   string
	maxIterations   int
	maxTokens       int
	timeoutSeconds  int

	// gatewayToken is supplied only by the combined factory deploy path after
	// resolving the hosted gateway credential. It is never a CLI argument or a
	// staged value. allowMissingGatewayToken is used for dry-run plans.
	gatewayToken             string
	allowMissingGatewayToken bool
}

// runtimeHarnessRef resolves the harness source ref for this binary. An
// explicit deploy flag wins; otherwise clean releases use their tag and
// development builds use the default branch, matching the CDK source flow.
func runtimeHarnessRef(override string) string {
	return cloud.ResolveRef(version, override)
}

var (
	runtimeHarnessDownload  = harnesssrc.Download
	runtimeHarnessSourceDir = harnesssrc.SourceDir
)

// runtimeGatewayCredential is the resolved gateway credential metadata. The
// token stays in memory for the secret write; tokenEnv lets every local
// subprocess remove both the named variable and copies of the token value.
type runtimeGatewayCredential struct {
	tokenEnv string
	token    string
}

// sanitizeRuntimeSubprocessEnv removes the gateway credential without
// rebuilding the environment from an allowlist. PATH, AWS settings and unrelated
// variables therefore retain their existing values.
func sanitizeRuntimeSubprocessEnv(env []string, tokenEnv, token string) []string {
	filtered := make([]string, 0, len(env))
	for _, entry := range env {
		name, value, hasValue := strings.Cut(entry, "=")
		if hasValue && tokenEnv != "" && name == tokenEnv {
			continue
		}
		if hasValue && token != "" && value == token {
			continue
		}
		filtered = append(filtered, entry)
	}
	return filtered
}

// runtimeSubprocessEnv takes an explicit snapshot for one subprocess. In
// particular, a token read from the fleet's .env is removed by value even when
// it was not present in the parent process environment under that name.
func runtimeSubprocessEnv(tokenEnv, token string) []string {
	return sanitizeRuntimeSubprocessEnv(os.Environ(), tokenEnv, token)
}

// runtimeNPMSubprocessEnv removes the AWS configuration and credential chain
// from npm subprocesses. Dependency installation does not need AWS access; the
// AgentCore subprocesses retain it for their own deployment operations.
func runtimeNPMSubprocessEnv(env []string) []string {
	filtered := make([]string, 0, len(env))
	for _, entry := range env {
		name, _, hasValue := strings.Cut(entry, "=")
		if hasValue && strings.HasPrefix(strings.ToUpper(name), "AWS_") {
			continue
		}
		filtered = append(filtered, entry)
	}
	return filtered
}

// runtimeCallerAccountFn verifies the ambient credential identity before any
// bucket or secret mutation. Tests replace this seam; production uses STS.
var runtimeCallerAccountFn = func(ctx context.Context, region string) (string, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
	if err != nil {
		return "", err
	}
	out, err := sts.NewFromConfig(cfg).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		return "", err
	}
	return aws.ToString(out.Account), nil
}

// runRuntimeStep runs one `agentcore <args...>` invocation in project. The
// seam tests replace it; the token value is never passed as an argument.
var runRuntimeStep = func(project string, args []string, stdin []byte, env []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "agentcore", args...)
	cmd.Dir = project
	cmd.Env = env
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	} else {
		cmd.Stdin = os.Stdin
	}
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("agentcore not found — install the AgentCore CLI (@aws/agentcore) and add it to PATH")
		}
		return fmt.Errorf("agentcore %s failed: %v", args[0], err)
	}
	return nil
}

// runRuntimeCapture runs one `agentcore <args...>` invocation and captures
// stdout. CLI notices stay on stderr so JSON parsing never sees them.
var runRuntimeCapture = func(project string, args []string, env []string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "agentcore", args...)
	cmd.Dir = project
	cmd.Env = env
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return out.String(), err
	}
	return out.String(), nil
}

// runRuntimeNPM installs the generated application's dependencies. It is a
// separate seam so deploy tests remain hermetic and no credentials can ride in
// an AgentCore CLI argument.
var runRuntimeNPM = func(dir string, args []string, env []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "npm", args...)
	cmd.Dir = dir
	cmd.Env = runtimeNPMSubprocessEnv(env)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("npm %s failed in %s: %v", args[0], dir, err)
	}
	return nil
}

// checkRuntimePackageManager verifies that npm, included with Node.js, is
// available and runnable before any AWS or runtime provisioning. The neutral
// probe directory keeps an ancestor project's configuration out of the check.
var checkRuntimePackageManager = func(env []string) error {
	if env == nil {
		return fmt.Errorf("a sanitized environment is required for the npm probe")
	}
	path, err := exec.LookPath("npm")
	if err != nil {
		return fmt.Errorf("npm not found on PATH — install Node.js 22 (which includes npm) and ensure npm is on PATH")
	}
	probeDir, err := os.MkdirTemp("", "spinloop-npm-preflight-")
	if err != nil {
		return fmt.Errorf("creating a neutral npm probe directory: %v", err)
	}
	defer os.RemoveAll(probeDir)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	npmEnv := runtimeNPMSubprocessEnv(env)
	probeEnv := make([]string, 0, len(npmEnv)+1)
	for _, entry := range npmEnv {
		name, _, ok := strings.Cut(entry, "=")
		if ok && strings.EqualFold(name, "npm_config_manage_package_manager_versions") {
			continue
		}
		probeEnv = append(probeEnv, entry)
	}
	probeEnv = append(probeEnv, "npm_config_manage_package_manager_versions=false")
	cmd := exec.CommandContext(ctx, path, "--version")
	cmd.Dir = probeDir
	cmd.Env = probeEnv
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("checking npm version: %v", err)
	}
	if strings.TrimSpace(string(out)) == "" {
		return fmt.Errorf("npm version is unreadable — install Node.js 22 (which includes npm)")
	}
	return nil
}

// ensureWorkspaceBucket validates or explicitly creates the S3 workspace
// before any runtime or secret resource is provisioned.
var ensureWorkspaceBucket = func(bucket, prefix string, create bool, region string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	normalizedPrefix, err := runtime.NormalizeS3Prefix(prefix, runtime.DefaultWorkspacePrefix)
	if err != nil {
		return err
	}
	created, err := workspace.EnsureBucketWithRegionAndPrefix(ctx, bucket, normalizedPrefix, create, region)
	if created {
		fmt.Printf("Created workspace bucket %s — to make every step boundary a restore point, turn on versioning:\n  aws s3api put-bucket-versioning --bucket %s --versioning-configuration Status=Enabled\n", bucket, bucket)
	}
	return err
}

// ensureGatewaySecret is the AWS SDK seam used by deploy tests.
var ensureGatewaySecret = func(ctx context.Context, region, name, token string) (string, error) {
	return runtime.EnsureGatewaySecret(ctx, region, name, token)
}

// ensureFactoryAPISecret creates the shared deployment secret used to derive
// attempt credentials. Its value never enters a CLI argument or local file.
var ensureFactoryAPISecret = func(ctx context.Context, region, name string) (string, error) {
	return runtime.EnsureFactoryAPISecret(ctx, region, name)
}

var runtimeNamePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,47}$`)
var runtimeAccountPattern = regexp.MustCompile(`^[0-9]{12}$`)

// normalizeRuntimeDeploymentIdentity fills fields that older spinloop records
// did not carry when the runtime ARN already proves them. It never overwrites a
// supplied field: a conflicting region, account or target is still rejected by
// ValidateDeploymentIdentity rather than being silently repaired.
func normalizeRuntimeDeploymentIdentity(deployment runtime.Deployment) runtime.Deployment {
	return runtime.NormalizeDeploymentIdentity(deployment)
}

type runtimeTargetFileEntry struct {
	Name      string `json:"name"`
	Region    string `json:"region"`
	Account   string `json:"account"`
	AccountID string `json:"accountId"`
}

// readRuntimeTargetFile reads the AgentCore target inventory without treating
// an absent file as an empty inventory. The boolean reports whether the file
// exists; an existing empty inventory is still distinguishable from a legacy
// project with no inventory at all.
func readRuntimeTargetFile(project string) ([]runtimeTargetFileEntry, bool, error) {
	path := filepath.Join(project, "agentcore", "aws-targets.json")
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("reading the AgentCore deployment targets: %v", err)
	}
	var entries []runtimeTargetFileEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, true, fmt.Errorf("reading the AgentCore deployment targets: %v", err)
	}
	return entries, true, nil
}

// runtimeFactoryFields are the custom runtime fields not yet needed by the
// generic factory loader. Keeping this small YAML view here lets the runtime
// command and the factory workstream share the same file without a package
// import cycle.
type runtimeFactoryFields struct {
	Project         string `yaml:"dispatch-agentcore-project"`
	Runtime         string `yaml:"dispatch-agentcore-runtime"`
	Gateway         string `yaml:"dispatch-agentcore-gateway"`
	GatewayTokenEnv string `yaml:"dispatch-agentcore-gateway-token-env"`
	Region          string `yaml:"dispatch-agentcore-region"`
	Target          string `yaml:"dispatch-agentcore-target"`
	FactoryAPIURL   string `yaml:"dispatch-agentcore-factory-api-url"`

	// The factory loader applies defaults while validating its config. Keep
	// whether the raw file explicitly named these values so a redeploy can
	// distinguish an omitted destination from an explicit change.
	WorkspacePrefixExplicit bool `yaml:"-"`
	LogsPrefixExplicit      bool `yaml:"-"`
}

func loadRuntimeFactoryConfig(path string) (factory.FactoryConfig, runtimeFactoryFields, error) {
	hc, err := factory.LoadFactoryConfig(path, "")
	if err != nil {
		return factory.FactoryConfig{}, runtimeFactoryFields{}, err
	}
	configPath := path
	if configPath == "" {
		configPath = factoryConfigName
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		if os.IsNotExist(err) {
			return hc, runtimeFactoryFields{}, nil
		}
		return factory.FactoryConfig{}, runtimeFactoryFields{}, fmt.Errorf("reading %s: %v", configPath, err)
	}
	var raw map[string]yaml.Node
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return factory.FactoryConfig{}, runtimeFactoryFields{}, fmt.Errorf("parsing %s: %v", configPath, err)
	}
	var rawDestinations struct {
		Workspace *struct {
			Prefix *string `yaml:"prefix"`
		} `yaml:"workspace"`
		State *struct {
			LogsPrefix *string `yaml:"logs-prefix"`
		} `yaml:"state"`
	}
	if err := yaml.Unmarshal(data, &rawDestinations); err != nil {
		return factory.FactoryConfig{}, runtimeFactoryFields{}, fmt.Errorf("parsing %s: %v", configPath, err)
	}
	if _, stale := raw["dispatch-agentcore-harness"]; stale {
		return factory.FactoryConfig{}, runtimeFactoryFields{}, fmt.Errorf("%s carries dispatch-agentcore-harness, which configured a managed harness; use dispatch-agentcore-runtime for the custom Runtime V2 agent", configPath)
	}
	var fields runtimeFactoryFields
	if err := yaml.Unmarshal(data, &fields); err != nil {
		return factory.FactoryConfig{}, runtimeFactoryFields{}, fmt.Errorf("parsing %s: %v", configPath, err)
	}
	fields.WorkspacePrefixExplicit = rawDestinations.Workspace != nil &&
		rawDestinations.Workspace.Prefix != nil && *rawDestinations.Workspace.Prefix != ""
	fields.LogsPrefixExplicit = rawDestinations.State != nil &&
		rawDestinations.State.LogsPrefix != nil && *rawDestinations.State.LogsPrefix != ""
	return hc, fields, nil
}

// resolveDeployGateway resolves an endpoint and its token without ever
// returning the token to an AgentCore CLI argument. An explicit endpoint uses
// --gateway-token-env (or the named file field); otherwise the fleet gateway
// section supplies both.
func resolveDeployGateway(fleetPath, endpoint, tokenEnv string) (string, runtimeGatewayCredential, error) {
	return resolveDeployGatewayWithToken(fleetPath, endpoint, tokenEnv, "", false)
}

// resolveDeployGatewayWithToken also accepts a credential already resolved by
// the combined factory command. The value stays in memory; it is never added
// to subprocess arguments or staged configuration. Dry-run plans may omit the
// token, while real deployment still requires it.
func resolveDeployGatewayWithToken(fleetPath, endpoint, tokenEnv, suppliedToken string, allowMissingToken bool) (string, runtimeGatewayCredential, error) {
	if endpoint != "" {
		if tokenEnv == "" {
			return "", runtimeGatewayCredential{}, fmt.Errorf("--gateway-token-env is required with --gateway (name the environment variable, never the token)")
		}
		token := suppliedToken
		if token == "" {
			token = os.Getenv(tokenEnv)
		}
		if token == "" {
			path := fleetPath
			if path == "" {
				path = fleet.DefaultFile
			}
			if cfg, err := fleet.Load(path); err == nil {
				resolved, resolveErr := cfg.GatewayToken(tokenEnv)
				if resolveErr != nil {
					if allowMissingToken && strings.Contains(resolveErr.Error(), "is not set") {
						return endpoint, runtimeGatewayCredential{tokenEnv: tokenEnv}, nil
					}
					return "", runtimeGatewayCredential{}, resolveErr
				}
				token = resolved
			}
		}
		if token == "" {
			if allowMissingToken {
				return endpoint, runtimeGatewayCredential{tokenEnv: tokenEnv}, nil
			}
			return "", runtimeGatewayCredential{}, fmt.Errorf("the gateway token is not set in %s", tokenEnv)
		}
		return endpoint, runtimeGatewayCredential{tokenEnv: tokenEnv, token: token}, nil
	}
	path := fleetPath
	if path == "" {
		path = fleet.DefaultFile
	}
	if _, err := os.Stat(path); err != nil {
		return "", runtimeGatewayCredential{}, fmt.Errorf("the fleet file %s does not exist: name one with --fleet <path> or set --gateway", path)
	}
	cfg, err := fleet.Load(path)
	if err != nil {
		return "", runtimeGatewayCredential{}, err
	}
	gw, ok := cfg.GatewaySection()
	if !ok {
		return "", runtimeGatewayCredential{}, fmt.Errorf("the fleet file %s names no gateway: add a gateway section or set --gateway", path)
	}
	token := suppliedToken
	if token == "" {
		resolved, resolveErr := cfg.GatewayToken(gw.TokenEnv)
		if resolveErr != nil {
			if allowMissingToken && strings.Contains(resolveErr.Error(), "is not set") {
				return gw.URL, runtimeGatewayCredential{tokenEnv: gw.TokenEnv}, nil
			}
			return "", runtimeGatewayCredential{}, resolveErr
		}
		token = resolved
	}
	if token == "" && allowMissingToken {
		return gw.URL, runtimeGatewayCredential{tokenEnv: gw.TokenEnv}, nil
	}
	return gw.URL, runtimeGatewayCredential{tokenEnv: gw.TokenEnv, token: token}, nil
}

// resolveRuntimeDeploy resolves and validates everything before provisioning.
func validateRuntimeHTTPURL(raw, label string) error {
	return runtime.ValidateHTTPURL(raw, label)
}

func resolveRuntimeDeploy(f runtimeDeployFlags) (runtime.DeployOptions, runtimeGatewayCredential, error) {
	hc, fields, err := loadRuntimeFactoryConfig(f.factoryConfig)
	if err != nil {
		return runtime.DeployOptions{}, runtimeGatewayCredential{}, err
	}
	project := f.project
	if project == "" {
		project = hc.DispatchAgentcoreProject
	}
	if project == "" {
		return runtime.DeployOptions{}, runtimeGatewayCredential{}, fmt.Errorf("--project is required (the existing AgentCore project), or carry dispatch-agentcore-project in factory.yaml")
	}
	if _, err := os.Stat(project); err != nil {
		if os.IsNotExist(err) {
			return runtime.DeployOptions{}, runtimeGatewayCredential{}, fmt.Errorf("the AgentCore project %q is missing — run `%s` first", project, runtimeInitProjectHint(project))
		}
		return runtime.DeployOptions{}, runtimeGatewayCredential{}, err
	}
	if err := runtime.ValidateRuntimeProject(project); err != nil {
		if strings.Contains(err.Error(), "has no agentcore/agentcore.json") {
			return runtime.DeployOptions{}, runtimeGatewayCredential{}, fmt.Errorf("%v; run `%s` to create it", err, runtimeInitProjectHint(project))
		}
		return runtime.DeployOptions{}, runtimeGatewayCredential{}, err
	}
	name := f.name
	if name == "" {
		name = fields.Runtime
	}
	if !runtimeNamePattern.MatchString(name) {
		return runtime.DeployOptions{}, runtimeGatewayCredential{}, fmt.Errorf("--name %q is not a valid custom runtime name (a letter followed by letters, numbers or underscores, up to 48 characters), or carry dispatch-agentcore-runtime in factory.yaml", name)
	}
	model := f.model
	if model == "" {
		model = hc.Model
	}
	if model == "" {
		return runtime.DeployOptions{}, runtimeGatewayCredential{}, fmt.Errorf("--model is required (the model alias the runtime asks the gateway for), or carry model in factory.yaml")
	}
	var previous *runtime.Deployment
	if existing, readErr := runtime.ReadDeployment(project); readErr == nil {
		if existing.Runtime != name {
			return runtime.DeployOptions{}, runtimeGatewayCredential{}, fmt.Errorf("the project deployment record names runtime %q, not %q", existing.Runtime, name)
		}
		if existing.Project != "" && existing.Project != project {
			return runtime.DeployOptions{}, runtimeGatewayCredential{}, fmt.Errorf("the project deployment record names project %q, not %q", existing.Project, project)
		}
		existing = normalizeRuntimeDeploymentIdentity(existing)
		if err := runtime.ValidateDeploymentIdentity(existing); err != nil {
			return runtime.DeployOptions{}, runtimeGatewayCredential{}, fmt.Errorf("the recorded custom runtime deployment is invalid: %v", err)
		}
		previous = &existing
	} else if readErr != nil && !os.IsNotExist(readErr) {
		return runtime.DeployOptions{}, runtimeGatewayCredential{}, fmt.Errorf("reading the existing custom runtime deployment: %v", readErr)
	}
	var workspaceBucket, workspacePrefix string
	var excludes []string
	createBucket := false
	if hc.Workspace != nil {
		workspaceBucket = hc.Workspace.Bucket
		workspacePrefix = hc.Workspace.Prefix
		excludes = hc.Workspace.Excludes
		createBucket = hc.Workspace.CreateIfNotExists
	}
	if previous != nil {
		if workspaceBucket == "" {
			workspaceBucket = previous.Workspace.Bucket
		}
		// LoadFactoryConfig may have supplied the default prefix. Only an
		// explicit nonempty YAML value is a redeploy destination change.
		if workspacePrefix == "" || hc.Workspace != nil && !fields.WorkspacePrefixExplicit {
			workspacePrefix = previous.Workspace.Prefix
		}
		if excludes == nil {
			excludes = previous.Workspace.Excludes
		}
	}
	if workspaceBucket == "" || hc.Workspace != nil && hc.Workspace.StoreName() != "s3" || hc.Workspace == nil && previous == nil {
		return runtime.DeployOptions{}, runtimeGatewayCredential{}, fmt.Errorf("the custom runtime needs an S3 workspace: set workspace.store: s3 and workspace.bucket in factory.yaml")
	}
	if workspacePrefix == "" {
		workspacePrefix = runtime.DefaultWorkspacePrefix
	}
	logsBucket := workspaceBucket
	logsPrefix := runtime.DefaultLogPrefix
	if previous != nil {
		if previous.Workspace.LogsBucket != "" {
			logsBucket = previous.Workspace.LogsBucket
		}
		if previous.Workspace.LogsPrefix != "" {
			logsPrefix = previous.Workspace.LogsPrefix
		}
	}
	if hc.State != nil {
		if hc.State.LogsBucket != "" {
			logsBucket = hc.State.LogsBucket
		}
		// As with the workspace prefix, an omitted logs prefix may have been
		// defaulted by the shared loader; it is not an explicit redeploy change.
		if hc.State.LogsPrefix != "" && (previous == nil || fields.LogsPrefixExplicit) {
			logsPrefix = hc.State.LogsPrefix
		}
	}
	workspaceConfig := runtime.WorkspaceConfig{
		Bucket: workspaceBucket, Prefix: workspacePrefix,
		LogsBucket: logsBucket, LogsPrefix: logsPrefix,
		Excludes:          excludes,
		CreateIfNotExists: createBucket,
	}
	workspaceConfig, err = runtime.NormalizeWorkspaceConfig(workspaceConfig)
	if err != nil {
		return runtime.DeployOptions{}, runtimeGatewayCredential{}, err
	}
	gateway := f.gateway
	if gateway == "" {
		gateway = fields.Gateway
	}
	tokenEnv := f.gatewayTokenEnv
	if tokenEnv == "" {
		tokenEnv = fields.GatewayTokenEnv
	}
	var gatewayURL string
	var credential runtimeGatewayCredential
	if gateway == "" && f.fleet == "" && previous != nil && previous.Endpoint != "" {
		// An omitted gateway inherits the recorded endpoint rather than
		// requiring an unrelated fleet file during redeploy. This is a
		// non-secret identity fallback; a real deployment still needs the
		// corresponding token before it can rotate the gateway secret.
		gatewayURL = fleet.EndpointBaseURL(previous.Endpoint)
		if tokenEnv == "" {
			tokenEnv = fleet.DefaultGatewayTokenEnv
		}
		credential.tokenEnv = tokenEnv
		credential.token = f.gatewayToken
		if credential.token == "" {
			credential.token = os.Getenv(tokenEnv)
		}
		if credential.token == "" && !f.allowMissingGatewayToken {
			return runtime.DeployOptions{}, runtimeGatewayCredential{}, fmt.Errorf("the gateway token is not set in %s", tokenEnv)
		}
	} else {
		gatewayURL, credential, err = resolveDeployGatewayWithToken(f.fleet, gateway, tokenEnv, f.gatewayToken, f.allowMissingGatewayToken)
		if err != nil {
			return runtime.DeployOptions{}, runtimeGatewayCredential{}, err
		}
	}
	gatewayURL = fleet.EndpointBaseURL(gatewayURL)
	if err := validateRuntimeHTTPURL(gatewayURL, "the gateway URL"); err != nil {
		return runtime.DeployOptions{}, runtimeGatewayCredential{}, err
	}
	prompt := f.prompt
	if prompt == "" && !f.promptSet {
		prompt = hc.Prompt
	}
	factoryAPIURL := f.factoryAPIURL
	if factoryAPIURL == "" {
		factoryAPIURL = fields.FactoryAPIURL
	}
	if factoryAPIURL != "" {
		normalized, err := agentcoreFactoryAPIURL(factoryAPIURL, "")
		if err != nil {
			return runtime.DeployOptions{}, runtimeGatewayCredential{}, err
		}
		factoryAPIURL = normalized
	}
	region := f.region
	if region == "" {
		region = fields.Region
	}
	targetName := f.target
	if targetName == "" {
		targetName = fields.Target
	}
	if previous != nil {
		if targetName == "" {
			targetName = previous.Target
		}
		if region == "" {
			region = previous.Region
		}
	}
	resolvedTarget, err := runtime.ResolveDeploymentTarget(project, targetName, region)
	if err != nil {
		return runtime.DeployOptions{}, runtimeGatewayCredential{}, err
	}
	if previous != nil && previous.State == runtime.DeployedState && targetName == previous.Target {
		if err := validateRuntimeRecordedTarget(project, *previous, resolvedTarget); err != nil {
			return runtime.DeployOptions{}, runtimeGatewayCredential{}, err
		}
	}
	region = resolvedTarget.Region
	maxIterations := f.maxIterations
	if maxIterations == 0 {
		maxIterations = hc.MaxIterations
	}
	maxTokens := f.maxTokens
	if maxTokens == 0 {
		maxTokens = hc.MaxTokens
	}
	timeoutSeconds := f.timeoutSeconds
	if timeoutSeconds == 0 {
		timeoutSeconds = hc.TimeoutSeconds
	}
	if maxIterations < 0 || maxTokens < 0 || timeoutSeconds < 0 {
		return runtime.DeployOptions{}, runtimeGatewayCredential{}, fmt.Errorf("invocation limits must be positive when supplied")
	}
	opts := runtime.DeployOptions{
		Project: project, Name: name, Model: model, GatewayURL: gatewayURL,
		FactoryAPIURL: factoryAPIURL, Region: region, Target: resolvedTarget.Name, Account: resolvedTarget.Account,
		Prompt: prompt, Workspace: workspaceConfig, MaxIterations: maxIterations,
		MaxTokens: maxTokens, TimeoutSeconds: timeoutSeconds,
	}
	if err := runtime.ValidateDeployOptions(opts); err != nil {
		return runtime.DeployOptions{}, runtimeGatewayCredential{}, err
	}
	return opts, credential, nil
}

// validateRuntimeRecordedTarget prevents the legacy implicit-default fallback
// in ResolveDeploymentTarget from hiding a stale recorded target when an
// inventory now exists. A missing inventory remains valid legacy behavior.
func validateRuntimeRecordedTarget(project string, previous runtime.Deployment, resolved runtime.DeploymentTarget) error {
	entries, exists, err := readRuntimeTargetFile(project)
	if err != nil {
		return err
	}
	if !exists || len(entries) == 0 {
		return nil
	}
	found := false
	for _, entry := range entries {
		if entry.Name == previous.Target {
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("the recorded deployment target %q is not present in agentcore/aws-targets.json", previous.Target)
	}
	if resolved.Name != previous.Target || previous.Region != "" && resolved.Region != previous.Region {
		return fmt.Errorf("the recorded target %q in %s conflicts with the resolved target %q in %s", previous.Target, previous.Region, resolved.Name, resolved.Region)
	}
	if previous.Account != "" && resolved.Account != "" && previous.Account != resolved.Account {
		return fmt.Errorf("the recorded account %q conflicts with the resolved target account %q", previous.Account, resolved.Account)
	}
	return nil
}

func sameRuntimeWorkspaceDestination(a, b runtime.WorkspaceConfig) bool {
	if a.Bucket == "" {
		a.Bucket = b.Bucket
	}
	if b.Bucket == "" {
		b.Bucket = a.Bucket
	}
	normalizedA, errA := runtime.NormalizeWorkspaceConfig(a)
	normalizedB, errB := runtime.NormalizeWorkspaceConfig(b)
	if errA != nil || errB != nil {
		return false
	}
	return normalizedA.Bucket == normalizedB.Bucket && normalizedA.Prefix == normalizedB.Prefix &&
		normalizedA.LogsBucket == normalizedB.LogsBucket && normalizedA.LogsPrefix == normalizedB.LogsPrefix
}

// runtimeScaffoldContractChange identifies the one redeploy compatibility
// change that can be made safely after the factory's active attempts drain.
// Keeping it distinct lets runRuntimeDeploy perform that drain check without
// weakening the other in-place redeployment refusals.
type runtimeScaffoldContractChange struct {
	previous int
	current  int
}

func (e *runtimeScaffoldContractChange) Error() string {
	return fmt.Sprintf("the deployed runtime's scaffold contract version %d differs from the current version %d; drain active attempts before redeploying", e.previous, e.current)
}

// runtimeActiveAttemptIDsFn is the durable-attempt read seam used only when a
// scaffold contract changes. It returns active attempt IDs, never credentials
// or attempt documents. Tests replace it; production reads the same DynamoDB
// rows as the factory's ActiveAttempts method without opening the run lease or
// performing recovery.
var runtimeActiveAttemptIDsFn = queryRuntimeActiveAttemptIDs

// validateRuntimeRedeploy refuses compatibility-changing in-place redeploys.
// Destination changes still require a new runtime name or project after
// draining. A scaffold contract change is returned as a distinct gate so the
// caller can require the durable active-attempt drain before allowing it.
func validateRuntimeRedeploy(previous *runtime.Deployment, opts runtime.DeployOptions) error {
	if previous == nil || previous.State != runtime.DeployedState {
		return nil
	}
	previousTarget := previous.Target
	if previousTarget == "" {
		previousTarget = "default"
	}
	previousAccount := previous.Account
	if previousAccount == "" && previous.RuntimeArn != "" {
		if parsed, parseErr := awsarn.Parse(previous.RuntimeArn); parseErr == nil {
			previousAccount = parsed.AccountID
		}
	}
	previousEndpoint := fleet.EndpointBaseURL(previous.Endpoint)
	previousFactoryAPIURL := strings.TrimRight(previous.FactoryAPIURL, "/")
	if opts.Target != previousTarget || opts.Region != previous.Region || previousAccount != "" && opts.Account != previousAccount || opts.GatewayURL != previousEndpoint || opts.FactoryAPIURL != previousFactoryAPIURL || !sameRuntimeWorkspaceDestination(opts.Workspace, previous.Workspace) {
		return fmt.Errorf("the deployed runtime's target, region, gateway, factory API or S3 destinations cannot change in place; drain active work and use a new runtime name or project")
	}
	if err := runtime.ValidateScaffoldContractVersion(previous.ScaffoldContractVersion); err != nil {
		return err
	}
	if previous.ScaffoldContractVersion != runtime.ScaffoldContractVersion {
		return &runtimeScaffoldContractChange{previous: previous.ScaffoldContractVersion, current: runtime.ScaffoldContractVersion}
	}
	return nil
}

// checkRuntimeRedeployDrained is the active-attempt gate for a scaffold
// contract change. File-backed state cannot carry AgentCore attempts; shared
// state is inspected read-only. A read failure fails closed rather than
// allowing a contract change with unknown in-flight work.
func checkRuntimeRedeployDrained(f runtimeDeployFlags, region string) error {
	hc, err := factory.LoadFactoryConfig(f.factoryConfig, "")
	if err != nil {
		return err
	}
	if hc.State == nil || hc.State.StoreName() != factory.StateDynamoDB {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ids, err := runtimeActiveAttemptIDsFn(ctx, region, hc.State.Table, hc.State.Namespace)
	if err != nil {
		return fmt.Errorf("checking active attempts before scaffold contract redeployment: %v; drain active work and retry", err)
	}
	if len(ids) > 0 {
		return fmt.Errorf("active attempt %s is still running; drain active attempts before redeploying the scaffold contract", ids[0])
	}
	return nil
}

// queryRuntimeActiveAttemptIDs reads active attempt rows directly, without
// opening the factory lease, recovering attempts, or touching workspace,
// secret, policy or scaffold resources. The row shape is the factory's durable
// attempt contract: ns/k is the table key and attempt# is the row prefix.
func queryRuntimeActiveAttemptIDs(ctx context.Context, region, table, namespace string) ([]string, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
	if err != nil {
		return nil, err
	}
	client := dynamodb.NewFromConfig(cfg)
	var ids []string
	var start map[string]dynamotypes.AttributeValue
	for {
		out, err := client.Query(ctx, &dynamodb.QueryInput{
			TableName:              aws.String(table),
			ConsistentRead:         aws.Bool(true),
			KeyConditionExpression: aws.String("#ns = :ns AND begins_with (#k, :prefix)"),
			ExpressionAttributeNames: map[string]string{
				"#ns": "ns", "#k": "k",
			},
			ExpressionAttributeValues: map[string]dynamotypes.AttributeValue{
				":ns":     &dynamotypes.AttributeValueMemberS{Value: namespace},
				":prefix": &dynamotypes.AttributeValueMemberS{Value: "attempt#"},
			},
			ExclusiveStartKey: start,
		})
		if err != nil {
			return nil, err
		}
		for _, row := range out.Items {
			id, active, err := runtimeAttemptRowActive(row)
			if err != nil {
				return nil, err
			}
			if active {
				ids = append(ids, id)
			}
		}
		if out.LastEvaluatedKey == nil {
			return ids, nil
		}
		start = out.LastEvaluatedKey
	}
}

// runtimeAttemptRowActive decodes only the status and identity needed by the
// redeploy gate. It deliberately checks the document/index agreement just as
// the factory does: a malformed row is an error, never proof that work drained.
func runtimeAttemptRowActive(row map[string]dynamotypes.AttributeValue) (string, bool, error) {
	stringAttribute := func(name string) (string, error) {
		raw, present := row[name]
		if !present {
			return "", fmt.Errorf("the durable attempt row is missing the %s index", name)
		}
		value, ok := raw.(*dynamotypes.AttributeValueMemberS)
		if !ok || value.Value == "" {
			return "", fmt.Errorf("the durable attempt row has an invalid %s index", name)
		}
		return value.Value, nil
	}
	doc, err := stringAttribute("doc")
	if err != nil {
		return "", false, err
	}
	var record struct {
		AttemptID string `json:"attemptId"`
		Status    string `json:"status"`
	}
	if err := json.Unmarshal([]byte(doc), &record); err != nil {
		return "", false, fmt.Errorf("decoding the durable attempt record: %v", err)
	}
	status, err := stringAttribute("status")
	if err != nil {
		return "", false, err
	}
	if record.Status == "" || record.Status != status {
		return "", false, fmt.Errorf("the durable attempt row status does not match its document")
	}
	attemptID, err := stringAttribute("attemptId")
	if err != nil {
		return "", false, err
	}
	key, err := stringAttribute("k")
	if err != nil {
		return "", false, err
	}
	if record.AttemptID == "" || record.AttemptID != attemptID || !strings.HasPrefix(key, "attempt#") || strings.TrimPrefix(key, "attempt#") != record.AttemptID {
		return "", false, fmt.Errorf("the durable attempt row key, index and document identity do not match")
	}
	switch status {
	case factory.AttemptStatusDone, factory.AttemptStatusFailed, factory.AttemptStatusAborted, factory.AttemptStatusRemoved:
		return "", false, nil
	case factory.AttemptStatusActive:
		return record.AttemptID, true, nil
	default:
		return "", false, fmt.Errorf("the durable attempt row has unknown status %q", status)
	}
}

// runRuntimeDeploy is the body of `spinloop factory deploy`.
func runRuntimeDeploy(f runtimeDeployFlags) (retErr error) {
	opts, credential, err := resolveRuntimeDeploy(f)
	if err != nil {
		return err
	}
	normalizedWorkspace, err := runtime.NormalizeWorkspaceConfig(opts.Workspace)
	if err != nil {
		return err
	}
	opts.Workspace = normalizedWorkspace
	env := runtimeSubprocessEnv(credential.tokenEnv, credential.token)
	var previous *runtime.Deployment
	existing, readErr := runtime.ReadDeployment(opts.Project)
	if readErr == nil {
		if existing.Runtime != opts.Name {
			return fmt.Errorf("the project deployment record names runtime %q, not %q; use a separate project or choose the recorded runtime", existing.Runtime, opts.Name)
		}
		if existing.Project != "" && existing.Project != opts.Project {
			return fmt.Errorf("the project deployment record names project %q, not %q", existing.Project, opts.Project)
		}
		existing = normalizeRuntimeDeploymentIdentity(existing)
		previous = &existing
	} else if !os.IsNotExist(readErr) {
		return fmt.Errorf("reading the existing custom runtime deployment: %v", readErr)
	}
	if previous != nil && opts.FactoryAPIURL == "" && previous.FactoryAPIURL != "" {
		// Redeployment must not silently remove the completion endpoint when the
		// current factory.yaml omits it. The previous non-secret metadata is the
		// fallback, just as it is for the factory API secret reference.
		normalized, err := agentcoreFactoryAPIURL(previous.FactoryAPIURL, "")
		if err != nil {
			return err
		}
		opts.FactoryAPIURL = normalized
	}
	if previous != nil {
		// Validate the complete recorded identity locally before STS, bucket or
		// state access. A damaged record is never a reason to call AWS.
		if err := runtime.ValidateDeploymentIdentity(*previous); err != nil {
			return fmt.Errorf("the recorded custom runtime deployment is invalid: %v", err)
		}
		if previous.State == runtime.DeployedState && previous.FactoryAPISecretArn == "" {
			return fmt.Errorf("the deployed runtime record has no factory API secret reference; redeploy with a new runtime name")
		}
		if opts.Account == "" {
			opts.Account = previous.Account
		}
		if opts.Account == "" && previous.RuntimeArn != "" {
			if parsed, parseErr := awsarn.Parse(previous.RuntimeArn); parseErr == nil {
				opts.Account = parsed.AccountID
			}
		}
		opts.FactoryAPISecretArn = previous.FactoryAPISecretArn
		if err := runtime.ValidateDeployOptions(opts); err != nil {
			return err
		}
		contractChanged := false
		if err := validateRuntimeRedeploy(previous, opts); err != nil {
			var change *runtimeScaffoldContractChange
			if !errors.As(err, &change) {
				return err
			}
			contractChanged = true
		}
		if previous.State == runtime.DeployedState && opts.Target == previous.Target {
			resolved := runtime.DeploymentTarget{Name: opts.Target, Region: opts.Region, Account: opts.Account}
			if err := validateRuntimeRecordedTarget(opts.Project, *previous, resolved); err != nil {
				return err
			}
		}
		if previous.FactoryAPISecretArn != "" {
			if err := runtime.ValidateSecretARN(previous.FactoryAPISecretArn, opts.Region, opts.Account, opts.Name, "factory-api"); err != nil {
				return fmt.Errorf("the recorded factory API secret is incompatible with this deployment: %v", err)
			}
		}
		if contractChanged {
			// The contract change is allowed only after the existing durable
			// attempt drain has completed. This check precedes npm, STS, bucket,
			// secret, policy and scaffold writes.
			if err := checkRuntimeRedeployDrained(f, opts.Region); err != nil {
				return err
			}
		}
	} else if err := runtime.ValidateDeployOptions(opts); err != nil {
		return err
	}
	// Fail before STS, workspace, secret, or runtime provisioning when the
	// required local package manager is unavailable or unsupported.
	if err := checkRuntimePackageManager(runtimeNPMSubprocessEnv(env)); err != nil {
		return err
	}
	// Retrieve and validate the harness before any AWS caller, workspace,
	// secret, or runtime operation. A bad ref or archive therefore leaves the
	// deployment untouched.
	harnessRef := runtimeHarnessRef(f.ref)
	harnessDir, err := runtimeHarnessSourceDir(harnessRef)
	if err != nil {
		return fmt.Errorf("resolving harness source cache: %w", err)
	}
	downloadCtx, downloadCancel := context.WithTimeout(context.Background(), 2*time.Minute)
	err = runtimeHarnessDownload(downloadCtx, harnessRef, harnessDir)
	downloadCancel()
	if err != nil {
		return fmt.Errorf("fetching harness sources at %s: %w", harnessRef, err)
	}
	if err := runtime.ValidateScaffoldSource(harnessDir); err != nil {
		return fmt.Errorf("validating harness sources at %s: %w", harnessRef, err)
	}
	identityCtx, identityCancel := context.WithTimeout(context.Background(), 30*time.Second)
	callerAccount, err := runtimeCallerAccountFn(identityCtx, opts.Region)
	identityCancel()
	if err != nil {
		return fmt.Errorf("verifying the AWS caller for the selected deployment target: %v", err)
	}
	if !runtimeAccountPattern.MatchString(callerAccount) {
		return fmt.Errorf("verifying the AWS caller for the selected deployment target returned an invalid account")
	}
	if opts.Account != "" && callerAccount != opts.Account {
		return fmt.Errorf("the selected deployment target belongs to account %s, but the AWS caller is account %s; choose the matching target or credentials", opts.Account, callerAccount)
	}
	if opts.Account == "" {
		opts.Account = callerAccount
	}
	if err := runtime.ValidateDeployOptions(opts); err != nil {
		return err
	}
	// This is deliberately before add runtime, build, deploy, or secret
	// creation. A missing bucket and no creation permission costs no resources.
	if err := ensureWorkspaceBucket(opts.Workspace.Bucket, opts.Workspace.Prefix, opts.Workspace.CreateIfNotExists, opts.Region); err != nil {
		return err
	}
	secretCtx, secretCancel := context.WithTimeout(context.Background(), 60*time.Second)
	secretARN, err := ensureGatewaySecret(secretCtx, opts.Region, opts.Name, credential.token)
	secretCancel()
	if err != nil {
		message := err.Error()
		if credential.token != "" {
			message = strings.ReplaceAll(message, credential.token, "[redacted]")
		}
		return errors.New(message)
	}
	if err := runtime.ValidateSecretARN(secretARN, opts.Region, opts.Account, opts.Name, "gateway"); err != nil {
		return fmt.Errorf("the gateway secret ARN does not belong to the selected deployment target: %v", err)
	}
	opts.GatewaySecretArn = secretARN
	factorySecretARN := ""
	if previous != nil && previous.FactoryAPISecretArn != "" {
		factorySecretARN = previous.FactoryAPISecretArn
	}
	if factorySecretARN == "" {
		factoryCtx, factoryCancel := context.WithTimeout(context.Background(), 60*time.Second)
		factorySecretARN, err = ensureFactoryAPISecret(factoryCtx, opts.Region, opts.Name)
		factoryCancel()
		if err != nil {
			return err
		}
	}
	if err := runtime.ValidateSecretARN(factorySecretARN, opts.Region, opts.Account, opts.Name, "factory-api"); err != nil {
		return fmt.Errorf("the factory API secret ARN does not belong to the selected deployment target: %v", err)
	}
	opts.FactoryAPISecretArn = factorySecretARN
	policyPath, err := runtime.WritePolicy(opts.Project, opts)
	if err != nil {
		return err
	}
	opts.PolicyPath = policyPath
	deployment := runtime.NewDeployment(opts, "deploying")
	preservePrevious := false
	if previous != nil {
		deployment.RuntimeArn = previous.RuntimeArn
		if previous.Target != "" {
			deployment.Target = previous.Target
		}
		// A deployed record remains the on-disk source of truth throughout a
		// redeploy. Do not replace it with "deploying" and then attempt a
		// best-effort rollback if the new deployment fails.
		preservePrevious = previous.State == runtime.DeployedState
	}
	metadataWritten := false
	if !preservePrevious {
		if err := runtime.WriteDeployment(opts.Project, deployment); err != nil {
			return err
		}
		metadataWritten = true
	}
	defer func() {
		if retErr != nil && metadataWritten {
			deployment.State = "failed"
			if writeErr := runtime.WriteDeployment(opts.Project, deployment); writeErr != nil {
				retErr = errors.Join(retErr, fmt.Errorf("recording the failed runtime deployment: %v", writeErr))
			}
		}
	}()

	if !runtime.ProjectRuntimeExists(opts.Project, opts.Name) {
		args, err := runtime.AddRuntimeArgs(opts)
		if err != nil {
			return err
		}
		if err := runRuntimeStep(opts.Project, args, nil, env); err != nil {
			return err
		}
	}
	if err := runtime.WriteScaffoldFromDir(opts.Project, opts, harnessDir); err != nil {
		return err
	}
	if err := runtime.ConfigureRuntime(opts.Project, opts); err != nil {
		return err
	}
	appDir := filepath.Join(opts.Project, "app", opts.Name)
	if err := runRuntimeNPMInstall(appDir, runtimeNPMSubprocessEnv(env)); err != nil {
		return err
	}
	if err := runRuntimeStep(opts.Project, []string{"build", "--region", opts.Region}, nil, env); err != nil {
		return err
	}
	if err := runRuntimeStep(opts.Project, []string{"deploy", "--target", opts.Target, "--region", opts.Region}, nil, env); err != nil {
		return err
	}

	out, err := runRuntimeCapture(opts.Project, []string{"status", "--target", opts.Target, "--region", opts.Region, "--json"}, env)
	if err != nil {
		return fmt.Errorf("the runtime was deployed but its ARN could not be read — rerun `spinloop factory deploy` to reconcile it: %v", err)
	}
	report, err := runtime.ParseStatus(out)
	if err != nil {
		return fmt.Errorf("the runtime was deployed but its status reply was unreadable: %v", err)
	}
	resource, found := report.Runtime(opts.Name)
	if !found {
		return fmt.Errorf("the runtime was deployed but the status reply names no Runtime V2 ARN for %q — rerun `spinloop factory deploy`", opts.Name)
	}
	if resource.State != runtime.DeployedState {
		return fmt.Errorf("the runtime status is %s, not deployed — rerun `spinloop factory deploy`", resource.State)
	}
	arn := resource.Arn
	if arn == "" {
		return fmt.Errorf("the runtime was deployed but its matching Runtime V2 resource has no ARN — rerun `spinloop factory deploy`")
	}
	if report.Target == "" || report.Region == "" {
		return fmt.Errorf("the runtime was deployed but its status reply omits the target or region — rerun `spinloop factory deploy`")
	}
	if err := runtime.ValidateStatusTarget(report, opts.Target, opts.Region); err != nil {
		return fmt.Errorf("the runtime was deployed but its status does not match the selected target: %v", err)
	}
	if err := runtime.ValidateRuntimeARNIdentity(arn, opts.Region, opts.Account, opts.Name); err != nil {
		return fmt.Errorf("the runtime was deployed but its status ARN is invalid: %v", err)
	}
	deployment.RuntimeArn = arn
	deployment.State = runtime.DeployedState
	if report.Region != "" {
		deployment.Region = report.Region
	}
	if report.Target != "" {
		deployment.Target = report.Target
	} else if deployment.Target == "" {
		deployment.Target = "default"
	}
	if err := runtime.WriteDeployment(opts.Project, deployment); err != nil {
		return err
	}

	fmt.Printf("Deployed custom runtime %q to %s.\n\n", opts.Name, opts.Project)
	fmt.Printf("runtime ARN: %s\n", arn)
	fmt.Printf("target:      %s\n", deployment.Target)
	fmt.Printf("region:      %s\n", deployment.Region)
	fmt.Printf("model:       %s\n", opts.Model)
	fmt.Printf("endpoint:    %s\n", opts.GatewayURL)
	fmt.Printf("\nDispatch items through it:\n  spinloop factory --dispatch agentcore --dispatch-agentcore-project %s --dispatch-agentcore-runtime %s\n", opts.Project, opts.Name)
	return nil
}
