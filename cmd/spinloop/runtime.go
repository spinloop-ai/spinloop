// spinloop runtime: deploy spinloop's custom Node.js 22 TypeScript Strands
// agent as an AgentCore Runtime V2. The group itself does nothing; init,
// deploy and status are its subcommands.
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

// runtimeCmd builds the `runtime` command group.
func runtimeCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "runtime",
		Short: "deploy a custom AgentCore Runtime V2 agent",
		Long: `deploys a spinloop-managed Node.js 22 TypeScript Strands agent
as a custom AgentCore Runtime V2, so the factory can dispatch items to it.
The AgentCore CLI performs the custom add runtime, build and deploy flow.
The group does nothing on its own — init, deploy and status are its subcommands.`,
		Args:          groupArgs,
		SilenceErrors: true,
		SilenceUsage:  true,
		RunE:          groupFallback,
	}
	c.AddCommand(runtimeInitCmd())
	c.AddCommand(runtimeDeployCmd())
	c.AddCommand(runtimeStatusCmd())
	return c
}

// runtimeInitCmd builds the `init` subcommand.
func runtimeInitCmd() *cobra.Command {
	var overwrite bool
	c := &cobra.Command{
		Use:   "init <project-name>",
		Short: "create the custom runtime project and factory configuration",
		Long: `creates an empty AgentCore project named <project-name> and writes
factory.yaml and workflows.yaml in the working directory. The files select the
custom agentcore runtime backend and carry the project, runtime, model, gateway,
workspace and invocation settings shared by deploy and factory. An existing
project or configuration file is refused unless --overwrite is supplied.
Nothing is deployed.`,
		Args:          cobra.ExactArgs(1),
		SilenceErrors: true,
		SilenceUsage:  true,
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
const factoryConfigTemplate = `# factory.yaml — shared by 'spinloop runtime deploy' and
# 'spinloop factory'. An explicit flag wins over the file, field by field.

# The local harness used by bare/docker launches. The custom AgentCore runtime
# has its own Strands agent loop and does not use a managed harness.
harness: strands

# bare (a host process), docker (a container), fargate (hosted ECS), or
# agentcore (the custom Runtime V2 deployed by spinloop runtime deploy).
# An explicit --dispatch wins.
#
# dispatch: bare
# dispatch: docker
# dispatch: fargate
dispatch: agentcore

# The empty AgentCore project created by spinloop runtime init.
dispatch-agentcore-project: ./myproject

# The custom Runtime V2 name, not a managed harness name.
dispatch-agentcore-runtime: strands

# The model alias the custom Strands agent asks the fleet gateway for.
model: qwen3.6-27b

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
# instructions: |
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

# Durable state required by asynchronous agentcore attempts. Create the table
# before the first factory run; attempt logs use the workspace bucket unless a
# separate logs-bucket is added here.
state:
  store: dynamodb
  table: my-state
  namespace: my-backlog
  # logs-bucket: my-logs
  # logs-prefix: logs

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
#     instructions: >
#       Plan the work, writing to PLAN.md in the workspace.
#   - name: implement
#     instructions: >
#       Implement the plan in PLAN.md.
#   - name: review
#     instructions: >
#       Review the changes against PLAN.md
`

var agentcoreProjectNamePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]*$`)

// runRuntimeInit creates the named empty AgentCore project and the two custom
// runtime configuration files. Overwrite is limited to the local project
// scaffold and those files; deployed AWS resources are never removed.
func runRuntimeInit(projectName string, overwrite bool) error {
	if !agentcoreProjectNamePattern.MatchString(projectName) {
		return fmt.Errorf("invalid AgentCore project name %q — use a letter followed by letters and numbers", projectName)
	}
	projectDir := projectName
	for _, name := range []string{factoryConfigName, workflowsConfigName} {
		if _, err := os.Stat(name); err == nil {
			if !overwrite {
				return fmt.Errorf("%s already exists — pass --overwrite to replace it", name)
			}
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

	backupParent, backupPath := "", ""
	if projectExists {
		var err error
		backupParent, err = os.MkdirTemp(".", ".spinloop-init-backup-")
		if err != nil {
			return fmt.Errorf("preparing project overwrite: %v", err)
		}
		backupPath = filepath.Join(backupParent, projectName)
		if err := os.Rename(projectDir, backupPath); err != nil {
			_ = os.RemoveAll(backupParent)
			return fmt.Errorf("preparing project overwrite: %v", err)
		}
	}
	rollback := func() {
		if backupPath != "" {
			_ = os.RemoveAll(projectDir)
			_ = os.Rename(backupPath, projectDir)
		} else {
			_ = os.RemoveAll(projectDir)
		}
		if backupParent != "" {
			_ = os.RemoveAll(backupParent)
		}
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
	if err := os.WriteFile(factoryConfigName, []byte(config), 0o600); err != nil {
		rollback()
		return fmt.Errorf("writing %s: %v", factoryConfigName, err)
	}
	if err := os.WriteFile(workflowsConfigName, []byte(workflowsConfigTemplate), 0o600); err != nil {
		rollback()
		return fmt.Errorf("writing %s: %v", workflowsConfigName, err)
	}
	if backupParent != "" {
		_ = os.RemoveAll(backupParent)
	}
	fmt.Printf("Created empty AgentCore project %q.\n", projectName)
	fmt.Printf("Wrote %s and %s — custom Runtime V2 configuration and workflow definitions.\n\n", factoryConfigName, workflowsConfigName)
	fmt.Print(`getting started with spinloop runtime:

  1. Install Node.js 22 and the AgentCore CLI if needed:
       npm install -g @aws/agentcore
     Node.js 22 includes npm; ensure its global bin directory is on PATH.

  2. Deploy the fleet gateway and name its Function URL in fleet.yaml:
       spinloop gateway deploy --fleet ./fleet.yaml

  3. Create the durable state table (partition key ns, sort key k):
       aws dynamodb create-table --table-name my-state \
         --billing-mode PAY_PER_REQUEST \
         --attribute-definitions AttributeName=ns,AttributeType=S AttributeName=k,AttributeType=S \
         --key-schema AttributeName=ns,KeyType=HASH AttributeName=k,KeyType=RANGE

  4. Validate the S3 workspace and deploy the custom Runtime V2 agent:
       spinloop runtime deploy --fleet ./fleet.yaml

  5. Check the deployment and its recorded ARN:
       spinloop runtime status

  6. If the workspace bucket is missing, either create it yourself or allow
     the explicit workspace.create-if-not-exists setting in factory.yaml:
       aws s3api create-bucket --bucket my-workspaces

  7. Dispatch items through the custom runtime:
       spinloop factory

see 'spinloop runtime deploy --help' for the full flag set.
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
	instructions    string
	factoryAPIURL   string
	maxIterations   int
	maxTokens       int
	timeoutSeconds  int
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

// runtimeDeployCmd builds the `deploy` subcommand.
func runtimeDeployCmd() *cobra.Command {
	var f runtimeDeployFlags
	c := &cobra.Command{
		Use:   "deploy",
		Short: "build and deploy a custom AgentCore Runtime V2 agent",
		Long: `validates the custom runtime configuration and S3 workspace, then
uses the AgentCore CLI to add a Node.js 22 TypeScript Strands runtime with
platform version V2, build it, and deploy it. The generated application serves
/invocations and /ping and reports asynchronous attempt completion through the
factory API. No managed harness or harness.yaml is created.

Configuration resolves field by field: an explicit flag wins, then the file
--factory-config names (default ./factory.yaml), then the default. The runtime
ARN, region, target, model and endpoint are recorded in agentcore/spinloop-runtime.json
for dispatch. Gateway credentials are stored only in Secrets Manager; factory
credentials are supplied per attempt and are never written to the project.`,
		Args:              cobra.NoArgs,
		SilenceErrors:     true,
		SilenceUsage:      true,
		ValidArgsFunction: noPositionals,
		RunE: func(c *cobra.Command, _ []string) error {
			resolve(c)
			f.fleet = resolvedFleetFile()
			return runRuntimeDeploy(f)
		},
	}
	fs := c.Flags()
	fs.StringVar(&f.factoryConfig, "factory-config", "", "the factory.yaml to read (default: ./factory.yaml, where one exists)")
	fs.StringVar(&f.ref, "ref", "", "git ref of the harness sources to download (default: matches this binary)")
	fs.StringVar(&f.project, "project", "", "the existing AgentCore project; factory.yaml's dispatch-agentcore-project where not given")
	fs.StringVar(&f.name, "name", "", "the custom runtime name; factory.yaml's dispatch-agentcore-runtime where not given")
	fs.StringVar(&f.fleet, "fleet", "", "the fleet file whose gateway the runtime carries (default: ./fleet.yaml)")
	fs.StringVar(&f.gateway, "gateway", "", "the gateway endpoint override; factory.yaml's dispatch-agentcore-gateway where not given")
	fs.StringVar(&f.gatewayTokenEnv, "gateway-token-env", "", "environment variable holding the gateway token for --gateway; never the token itself")
	fs.StringVar(&f.region, "region", "", "the AWS region; factory.yaml's dispatch-agentcore-region, AWS_REGION, or a recorded target where not given")
	fs.StringVar(&f.target, "target", "", "the AgentCore deployment target; factory.yaml's dispatch-agentcore-target or the recorded target where not given")
	fs.StringVar(&f.model, "model", "", "the model alias the runtime asks the gateway for; factory.yaml's model where not given")
	fs.StringVar(&f.instructions, "instructions", "", "the custom agent's system prompt; factory.yaml's instructions where not given")
	fs.StringVar(&f.factoryAPIURL, "factory-api-url", "", "the factory completion API address; factory.yaml's dispatch-agentcore-factory-api-url where not given")
	fs.IntVar(&f.maxIterations, "max-iterations", 0, "max agent loop iterations per invocation; factory.yaml's max-iterations where not given")
	fs.IntVar(&f.maxTokens, "max-tokens", 0, "max output tokens per invocation; factory.yaml's max-tokens where not given")
	fs.IntVar(&f.timeoutSeconds, "timeout-seconds", 0, "max duration in seconds per invocation; factory.yaml's timeout-seconds where not given")
	compRegister(c, "factory-config", compFiles)
	compRegister(c, "project", compFiles)
	compRegister(c, "fleet", compFiles)
	return c
}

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
	if endpoint != "" {
		if tokenEnv == "" {
			return "", runtimeGatewayCredential{}, fmt.Errorf("--gateway-token-env is required with --gateway (name the environment variable, never the token)")
		}
		token := os.Getenv(tokenEnv)
		if token == "" {
			path := fleetPath
			if path == "" {
				path = fleet.DefaultFile
			}
			if cfg, err := fleet.Load(path); err == nil {
				token, err = cfg.GatewayToken(tokenEnv)
				if err != nil {
					return "", runtimeGatewayCredential{}, err
				}
			}
		}
		if token == "" {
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
	token, err := cfg.GatewayToken(gw.TokenEnv)
	if err != nil {
		return "", runtimeGatewayCredential{}, err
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
			return runtime.DeployOptions{}, runtimeGatewayCredential{}, fmt.Errorf("the AgentCore project %q is missing — run `spinloop runtime init %s` first", project, filepath.Base(filepath.Clean(project)))
		}
		return runtime.DeployOptions{}, runtimeGatewayCredential{}, err
	}
	if err := runtime.ValidateRuntimeProject(project); err != nil {
		if strings.Contains(err.Error(), "has no agentcore/agentcore.json") {
			return runtime.DeployOptions{}, runtimeGatewayCredential{}, fmt.Errorf("%v; run `spinloop runtime init %s` to create it", err, filepath.Base(filepath.Clean(project)))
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
	gatewayURL, credential, err := resolveDeployGateway(f.fleet, gateway, tokenEnv)
	if err != nil {
		return runtime.DeployOptions{}, runtimeGatewayCredential{}, err
	}
	gatewayURL = fleet.EndpointBaseURL(gatewayURL)
	if err := validateRuntimeHTTPURL(gatewayURL, "the gateway URL"); err != nil {
		return runtime.DeployOptions{}, runtimeGatewayCredential{}, err
	}
	instructions := f.instructions
	if instructions == "" {
		instructions = hc.Instructions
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
		Instructions: instructions, Workspace: workspaceConfig, MaxIterations: maxIterations,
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

// validateRuntimeRedeploy refuses compatibility-changing in-place redeploys.
// Active attempts and workflow gaps can still hold the old payload and object
// destinations, and this command has no drain/migration protocol. Use a new
// runtime name or project after draining instead.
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
	return nil
}

// runRuntimeDeploy is the body of `spinloop runtime deploy`.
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
		if err := validateRuntimeRedeploy(previous, opts); err != nil {
			return err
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
		return fmt.Errorf("the runtime was deployed but its ARN could not be read — rerun `spinloop runtime deploy` to reconcile it: %v", err)
	}
	report, err := runtime.ParseStatus(out)
	if err != nil {
		return fmt.Errorf("the runtime was deployed but its status reply was unreadable: %v", err)
	}
	resource, found := report.Runtime(opts.Name)
	if !found {
		return fmt.Errorf("the runtime was deployed but the status reply names no Runtime V2 ARN for %q — rerun `spinloop runtime deploy`", opts.Name)
	}
	if resource.State != runtime.DeployedState {
		return fmt.Errorf("the runtime status is %s, not deployed — rerun `spinloop runtime deploy`", resource.State)
	}
	arn := resource.Arn
	if arn == "" {
		return fmt.Errorf("the runtime was deployed but its matching Runtime V2 resource has no ARN — rerun `spinloop runtime deploy`")
	}
	if report.Target == "" || report.Region == "" {
		return fmt.Errorf("the runtime was deployed but its status reply omits the target or region — rerun `spinloop runtime deploy`")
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
