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
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"time"

	"github.com/spf13/cobra"
	"github.com/spinloop-ai/spinloop/internal/factory"
	"github.com/spinloop-ai/spinloop/internal/fleet"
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
	var force bool
	c := &cobra.Command{
		Use:   "init",
		Short: "create the custom runtime factory configuration",
		Long: `creates factory.yaml and workflows.yaml in the working directory.
The file selects the custom agentcore runtime backend and carries the project,
runtime, model, gateway, workspace and invocation settings shared by deploy
and factory. An existing factory.yaml is refused unless --force is supplied.
Nothing is deployed and the AgentCore CLI is never invoked.`,
		Args:              cobra.NoArgs,
		SilenceErrors:     true,
		SilenceUsage:      true,
		ValidArgsFunction: noPositionals,
		RunE: func(c *cobra.Command, _ []string) error {
			return runRuntimeInit(force)
		},
	}
	c.Flags().BoolVar(&force, "force", false, "replace factory.yaml where one already exists")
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

# The existing AgentCore CLI project. Create it first with:
#   agentcore create --name myproject --template empty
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

// runRuntimeInit creates the two configuration files without invoking AWS or
// the AgentCore CLI.
func runRuntimeInit(force bool) error {
	if _, err := os.Stat(factoryConfigName); err == nil {
		if !force {
			return fmt.Errorf("%s already exists — pass --force to replace it", factoryConfigName)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("checking %s: %v", factoryConfigName, err)
	}
	if err := os.WriteFile(factoryConfigName, []byte(factoryConfigTemplate), 0o600); err != nil {
		return fmt.Errorf("writing %s: %v", factoryConfigName, err)
	}
	if err := os.WriteFile(workflowsConfigName, []byte(workflowsConfigTemplate), 0o600); err != nil {
		return fmt.Errorf("writing %s: %v", workflowsConfigName, err)
	}
	fmt.Printf("Wrote %s and %s — custom Runtime V2 configuration and workflow definitions.\n\n", factoryConfigName, workflowsConfigName)
	fmt.Print(`getting started with spinloop runtime:

  1. Install Node.js 22 and the AgentCore CLI:
       npm install -g @aws/agentcore

  2. Create an empty AgentCore project (spinloop does not create it):
       agentcore create --name myproject --template empty

  3. Deploy the fleet gateway and name its Function URL in fleet.yaml:
       spinloop gateway deploy --fleet ./fleet.yaml

  4. Create the durable state table (partition key ns, sort key k):
       aws dynamodb create-table --table-name my-state \
         --billing-mode PAY_PER_REQUEST \
         --attribute-definitions AttributeName=ns,AttributeType=S AttributeName=k,AttributeType=S \
         --key-schema AttributeName=ns,KeyType=HASH AttributeName=k,KeyType=RANGE

  5. Validate the S3 workspace and deploy the custom Runtime V2 agent:
       spinloop runtime deploy --fleet ./fleet.yaml

  6. Check the deployment and its recorded ARN:
       spinloop runtime status

  7. If the workspace bucket is missing, either create it yourself or allow
     the explicit workspace.create-if-not-exists setting in factory.yaml:
       aws s3api create-bucket --bucket my-workspaces

  8. Dispatch items through the custom runtime:
       spinloop factory

see 'spinloop runtime deploy --help' for the full flag set.
`)
	return nil
}

// runtimeDeployFlags carries explicit flags. Each wins over factory.yaml's
// corresponding custom runtime field.
type runtimeDeployFlags struct {
	factoryConfig   string
	project         string
	name            string
	fleet           string
	gateway         string
	gatewayTokenEnv string
	region          string
	model           string
	instructions    string
	factoryAPIURL   string
	maxIterations   int
	maxTokens       int
	timeoutSeconds  int
}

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
			return runRuntimeDeploy(f)
		},
	}
	fs := c.Flags()
	fs.StringVar(&f.factoryConfig, "factory-config", "", "the factory.yaml to read (default: ./factory.yaml, where one exists)")
	fs.StringVar(&f.project, "project", "", "the existing AgentCore project; factory.yaml's dispatch-agentcore-project where not given")
	fs.StringVar(&f.name, "name", "", "the custom runtime name; factory.yaml's dispatch-agentcore-runtime where not given")
	fs.StringVar(&f.fleet, "fleet", "", "the fleet file whose gateway the runtime carries (default: ./fleet.yaml)")
	fs.StringVar(&f.gateway, "gateway", "", "the gateway endpoint override; factory.yaml's dispatch-agentcore-gateway where not given")
	fs.StringVar(&f.gatewayTokenEnv, "gateway-token-env", "", "environment variable holding the gateway token for --gateway; never the token itself")
	fs.StringVar(&f.region, "region", "", "the AWS region; factory.yaml's dispatch-agentcore-region, AWS_REGION, or a recorded target where not given")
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

// runRuntimeStep runs one `agentcore <args...>` invocation in project. The
// seam tests replace it; credentials are never passed through this function.
var runRuntimeStep = func(project string, args []string, stdin []byte) error {
	cmd := exec.Command("agentcore", args...)
	cmd.Dir = project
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
var runRuntimeCapture = func(project string, args []string) (string, error) {
	cmd := exec.Command("agentcore", args...)
	cmd.Dir = project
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
var runRuntimeNPM = func(dir string, args []string) error {
	cmd := exec.Command("npm", args...)
	cmd.Dir = dir
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("npm %s failed in %s: %v", args[0], dir, err)
	}
	return nil
}

// ensureWorkspaceBucket validates or explicitly creates the S3 workspace
// before any runtime or secret resource is provisioned.
var ensureWorkspaceBucket = func(bucket string, create bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	created, err := workspace.EnsureBucket(ctx, bucket, create)
	if err != nil {
		return err
	}
	if created {
		fmt.Printf("Created workspace bucket %s — to make every step boundary a restore point, turn on versioning:\n  aws s3api put-bucket-versioning --bucket %s --versioning-configuration Status=Enabled\n", bucket, bucket)
	}
	return nil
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
	FactoryAPIURL   string `yaml:"dispatch-agentcore-factory-api-url"`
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
	if _, stale := raw["dispatch-agentcore-harness"]; stale {
		return factory.FactoryConfig{}, runtimeFactoryFields{}, fmt.Errorf("%s carries dispatch-agentcore-harness, which configured a managed harness; use dispatch-agentcore-runtime for the custom Runtime V2 agent", configPath)
	}
	var fields runtimeFactoryFields
	if err := yaml.Unmarshal(data, &fields); err != nil {
		return factory.FactoryConfig{}, runtimeFactoryFields{}, fmt.Errorf("parsing %s: %v", configPath, err)
	}
	return hc, fields, nil
}

// resolveDeployGateway resolves an endpoint and its token without ever
// returning the token to an AgentCore CLI argument. An explicit endpoint uses
// --gateway-token-env (or the named file field); otherwise the fleet gateway
// section supplies both.
func resolveDeployGateway(fleetPath, endpoint, tokenEnv string) (string, string, error) {
	if endpoint != "" {
		if tokenEnv == "" {
			return "", "", fmt.Errorf("--gateway-token-env is required with --gateway (name the environment variable, never the token)")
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
					return "", "", err
				}
			}
		}
		if token == "" {
			return "", "", fmt.Errorf("the gateway token is not set in %s", tokenEnv)
		}
		return endpoint, token, nil
	}
	path := fleetPath
	if path == "" {
		path = fleet.DefaultFile
	}
	if _, err := os.Stat(path); err != nil {
		return "", "", fmt.Errorf("the fleet file %s does not exist: name one with --fleet <path> or set --gateway", path)
	}
	cfg, err := fleet.Load(path)
	if err != nil {
		return "", "", err
	}
	gw, ok := cfg.GatewaySection()
	if !ok {
		return "", "", fmt.Errorf("the fleet file %s names no gateway: add a gateway section or set --gateway", path)
	}
	token, err := cfg.GatewayToken(gw.TokenEnv)
	if err != nil {
		return "", "", err
	}
	return gw.URL, token, nil
}

// resolveRuntimeDeploy resolves and validates everything before provisioning.
func validateRuntimeHTTPURL(raw, label string) error {
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return fmt.Errorf("%s must be an absolute HTTP(S) URL without userinfo, query or fragment", label)
	}
	return nil
}

func resolveRuntimeDeploy(f runtimeDeployFlags) (runtime.DeployOptions, string, error) {
	hc, fields, err := loadRuntimeFactoryConfig(f.factoryConfig)
	if err != nil {
		return runtime.DeployOptions{}, "", err
	}
	project := f.project
	if project == "" {
		project = hc.DispatchAgentcoreProject
	}
	if project == "" {
		return runtime.DeployOptions{}, "", fmt.Errorf("--project is required (the existing AgentCore project), or carry dispatch-agentcore-project in factory.yaml")
	}
	if err := runtime.ValidateRuntimeProject(project); err != nil {
		return runtime.DeployOptions{}, "", err
	}
	name := f.name
	if name == "" {
		name = fields.Runtime
	}
	if !runtimeNamePattern.MatchString(name) {
		return runtime.DeployOptions{}, "", fmt.Errorf("--name %q is not a valid custom runtime name (a letter followed by letters, numbers or underscores, up to 48 characters), or carry dispatch-agentcore-runtime in factory.yaml", name)
	}
	model := f.model
	if model == "" {
		model = hc.Model
	}
	if model == "" {
		return runtime.DeployOptions{}, "", fmt.Errorf("--model is required (the model alias the runtime asks the gateway for), or carry model in factory.yaml")
	}
	if hc.Workspace.StoreName() != "s3" || hc.Workspace.Bucket == "" {
		return runtime.DeployOptions{}, "", fmt.Errorf("the custom runtime needs an S3 workspace: set workspace.store: s3 and workspace.bucket in factory.yaml")
	}
	prefix := hc.Workspace.Prefix
	if prefix == "" {
		prefix = runtime.DefaultWorkspacePrefix
	}
	logsBucket := hc.Workspace.Bucket
	logsPrefix := runtime.DefaultLogPrefix
	if hc.State != nil && hc.State.LogsBucket != "" {
		logsBucket = hc.State.LogsBucket
		if hc.State.LogsPrefix != "" {
			logsPrefix = hc.State.LogsPrefix
		}
	}
	workspaceConfig := runtime.WorkspaceConfig{
		Bucket: hc.Workspace.Bucket, Prefix: prefix,
		LogsBucket: logsBucket, LogsPrefix: logsPrefix,
		Excludes:          hc.Workspace.Excludes,
		CreateIfNotExists: hc.Workspace.CreateIfNotExists,
	}
	gateway := f.gateway
	if gateway == "" {
		gateway = fields.Gateway
	}
	tokenEnv := f.gatewayTokenEnv
	if tokenEnv == "" {
		tokenEnv = fields.GatewayTokenEnv
	}
	gatewayURL, token, err := resolveDeployGateway(f.fleet, gateway, tokenEnv)
	if err != nil {
		return runtime.DeployOptions{}, "", err
	}
	gatewayURL = fleet.EndpointBaseURL(gatewayURL)
	if err := validateRuntimeHTTPURL(gatewayURL, "the gateway URL"); err != nil {
		return runtime.DeployOptions{}, "", err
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
		if err := validateRuntimeHTTPURL(factoryAPIURL, "the factory API URL"); err != nil {
			return runtime.DeployOptions{}, "", err
		}
	}
	region := f.region
	if region == "" {
		region = fields.Region
	}
	region, err = runtime.ResolveRegion(project, region)
	if err != nil {
		return runtime.DeployOptions{}, "", err
	}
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
		return runtime.DeployOptions{}, "", fmt.Errorf("invocation limits must be positive when supplied")
	}
	opts := runtime.DeployOptions{
		Project: project, Name: name, Model: model, GatewayURL: gatewayURL,
		FactoryAPIURL: factoryAPIURL, Region: region, Instructions: instructions,
		Workspace: workspaceConfig, MaxIterations: maxIterations,
		MaxTokens: maxTokens, TimeoutSeconds: timeoutSeconds,
	}
	return opts, token, nil
}

// runRuntimeDeploy is the body of `spinloop runtime deploy`.
func runRuntimeDeploy(f runtimeDeployFlags) (retErr error) {
	opts, token, err := resolveRuntimeDeploy(f)
	if err != nil {
		return err
	}
	var previous *runtime.Deployment
	existing, readErr := runtime.ReadDeployment(opts.Project)
	if readErr == nil {
		if existing.Runtime != opts.Name {
			return fmt.Errorf("the project deployment record names runtime %q, not %q; use a separate project or choose the recorded runtime", existing.Runtime, opts.Name)
		}
		previous = &existing
	} else if !os.IsNotExist(readErr) {
		return fmt.Errorf("reading the existing custom runtime deployment: %v", readErr)
	}
	if previous != nil && opts.FactoryAPIURL == "" && previous.FactoryAPIURL != "" {
		// Redeployment must not silently remove the completion endpoint when the
		// current factory.yaml omits it. The previous non-secret metadata is the
		// fallback, just as it is for the factory API secret reference.
		opts.FactoryAPIURL = previous.FactoryAPIURL
		if err := validateRuntimeHTTPURL(opts.FactoryAPIURL, "the factory API URL"); err != nil {
			return err
		}
	}
	// This is deliberately before add runtime, build, deploy, or secret
	// creation. A missing bucket and no creation permission costs no resources.
	if err := ensureWorkspaceBucket(opts.Workspace.Bucket, opts.Workspace.CreateIfNotExists); err != nil {
		return err
	}
	secretARN, err := ensureGatewaySecret(context.Background(), opts.Region, opts.Name, token)
	if err != nil {
		return err
	}
	opts.GatewaySecretArn = secretARN
	factorySecretARN := ""
	if previous != nil {
		factorySecretARN = previous.FactoryAPISecretArn
	}
	if factorySecretARN == "" {
		factorySecretARN, err = ensureFactoryAPISecret(context.Background(), opts.Region, opts.Name)
		if err != nil {
			return err
		}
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
		preservePrevious = previous.State == runtime.DeployedState && previous.RuntimeArn != ""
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
		if err := runRuntimeStep(opts.Project, args, nil); err != nil {
			return err
		}
	}
	if err := runtime.WriteScaffold(opts.Project, opts); err != nil {
		return err
	}
	if err := runtime.ConfigureRuntime(opts.Project, opts); err != nil {
		return err
	}
	appDir := filepath.Join(opts.Project, "app", opts.Name)
	if err := runRuntimeNPM(appDir, []string{"install", "--no-audit", "--no-fund"}); err != nil {
		return err
	}
	if err := runRuntimeStep(opts.Project, []string{"build"}, nil); err != nil {
		return err
	}
	if err := runRuntimeStep(opts.Project, []string{"deploy"}, nil); err != nil {
		return err
	}

	out, err := runRuntimeCapture(opts.Project, []string{"status", "--json"})
	if err != nil {
		return fmt.Errorf("the runtime was deployed but its ARN could not be read — rerun `spinloop runtime deploy` to reconcile it: %v", err)
	}
	report, err := runtime.ParseStatus(out)
	if err != nil {
		return fmt.Errorf("the runtime was deployed but its status reply was unreadable: %v", err)
	}
	resource, found := report.Runtime(opts.Name)
	arn := resource.Arn
	if !found {
		var doc any
		if json.Unmarshal([]byte(out), &doc) == nil {
			arn = runtime.FindRuntimeARN(doc, opts.Name)
		}
	}
	if arn == "" {
		return fmt.Errorf("the runtime was deployed but the status reply names no Runtime V2 ARN for %q — rerun `spinloop runtime deploy`", opts.Name)
	}
	if found && resource.State != "" && resource.State != runtime.DeployedState {
		return fmt.Errorf("the runtime status is %s, not deployed — rerun `spinloop runtime deploy`", resource.State)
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
