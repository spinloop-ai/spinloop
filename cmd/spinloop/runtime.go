// spinloop runtime: deploy the strands harness onto an existing AWS
// Bedrock AgentCore project, via the AgentCore CLI's managed-harness
// approach. The group itself does nothing — see groupFallback.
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
	"time"

	"github.com/spf13/cobra"
	"github.com/spinloop-ai/spinloop/internal/factory"
	"github.com/spinloop-ai/spinloop/internal/fleet"
	"github.com/spinloop-ai/spinloop/internal/runtime"
	"github.com/spinloop-ai/spinloop/internal/workspace"
)

// runtimeCmd builds the `runtime` command group. The parent does
// nothing itself — see groupFallback.
func runtimeCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "runtime",
		Short: "deploy the strands harness onto a Bedrock AgentCore runtime",
		Long: `deploys the strands harness onto an existing Bedrock AgentCore
project in an AWS account, via the AgentCore CLI's managed-harness
approach, so the factory can run items on the deployed harness. The
group does nothing on its own — ` + "`init`, `deploy` and `status`" + ` are its subcommands.
The operator creates the project with the AgentCore CLI first; spinloop
never creates a project or a resource of any kind.`,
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

// runtimeInitCmd builds the `init` subcommand: it creates factory.yaml —
// the config both `spinloop runtime deploy` and the factory read — and
// the workflows.yaml beside it, and prints the instructions for getting
// started. It deploys nothing.
func runtimeInitCmd() *cobra.Command {
	var force bool
	c := &cobra.Command{
		Use:   "init",
		Short: "create factory.yaml and workflows.yaml and print the instructions for getting started",
		Long: `creates factory.yaml in the working directory — the config both
'spinloop runtime deploy' and 'spinloop factory' read: the harness
the agents run with, how an admitted item's agent runs, and what the
deploy puts on the AgentCore harness — and the workflows.yaml beside
it, where 'spinloop factory' reads its workflow definitions — and
prints the instructions for getting started with the runtime backend.
A factory.yaml that already exists is refused; --force replaces both
files. Nothing is deployed and the AgentCore CLI is never invoked.`,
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

// factoryConfigName is the file `spinloop runtime init` creates and
// `spinloop runtime deploy` reads from the working directory.
const factoryConfigName = "factory.yaml"

// factoryConfigTemplate is the factory.yaml `spinloop runtime init`
// creates: the agentcore flow active — what `spinloop runtime` is for —
// and every other option a commented example, the way the file reads as
// the operator's starting point.
const factoryConfigTemplate = `# factory.yaml — the config 'spinloop runtime deploy' and
# 'spinloop factory' read: the harness the agents run with, how an
# admitted item's agent runs, where its files live between attempts, and
# what the deploy puts on the AgentCore harness. An explicit flag always
# wins over the file.

# The harness the agents run with (the factory's --harness/-H).
harness: strands

# How an admitted item's agent runs: bare (a host process), docker (a
# container) or agentcore (a deployed AgentCore harness — what
# 'spinloop runtime deploy' prepares). An explicit --dispatch wins.
#
# bare:
# dispatch: bare
#
# docker:
# dispatch: docker
#
# agentcore:
dispatch: agentcore

# The AgentCore project the agentcore backend invokes — the directory
# 'spinloop runtime deploy' deploys into. It must already exist: the
# AgentCore CLI creates it ('agentcore create --name myproject
# --template empty'); spinloop never creates one.
dispatch-agentcore-project: ./myproject

# The harness the agentcore backend invokes — the name
# 'spinloop runtime deploy' deploys under.
dispatch-agentcore-harness: strands

# The model alias the deployed harness asks the gateway for — the served
# name of the model your fleet serves.
model: qwen3.6-27b

# The harness's agent memory: on (the default) uses the service-managed
# memory — the harness persists its turns and retrieves context across
# invocations; off runs it stateless.
# memory: on

# The system prompt the deployed harness carries.
# instructions: |
#   You are a helpful coding agent.

# A JSON string of skill sources the deployed harness carries.
# skills: '[{"type":"awsSkills","name":"docx","s3Bucket":"my-bucket"}]'

# The per-invocation limits the deployed harness carries.
# max-iterations: 25
# max-tokens: 4096
# timeout-seconds: 600

# --- the workspace store ---

# Where an item's files live between its attempts. Every attempt works a
# scratch mirrored exactly from this store and syncs it back only on a
# clean end — so a failed attempt's half-written files never reach the
# next one, and an item starts clean. It is a second axis, chosen
# independently of the dispatch above.
#
# The agentcore dispatch needs the s3 store: the agent runs on a session
# microVM that cannot see this machine's disk, so the local store is
# refused at startup. Snapshots land at <prefix>/items/<item-id>.tar.gz,
# moved by short-lived presigned URLs, so the agent's execution role is
# asked for nothing and the image needs no AWS CLI.
#
# create-if-not-exists is the deploy's permission to stand the bucket up:
# 'spinloop runtime deploy' creates the bucket when it is missing, which
# is what a scaffold for a bucket-creating identity wants. It belongs to
# the deploy alone — 'spinloop factory' never creates anything, and
# instead verifies at startup that its identity can read and write the
# items' snapshots, refusing with the missing grant named. With
# credentials that must not create buckets, drop the key (the default is
# false), create the bucket yourself, and grant the factory's identity
# s3:GetObject and s3:PutObject on <prefix>/*.
workspace:
  store: s3
  bucket: my-workspaces
  create-if-not-exists: true

# prefix (default 'workspaces') and excludes (default 'node_modules' and
# '.venv') are optional:
#   prefix: workspaces
#   excludes:
#     - node_modules
#     - .venv

# Switch dispatch to bare or docker and a local store becomes available —
# a workspace-store directory beside each item's scratch on this machine,
# no bucket involved, and the default where no workspace section stands:
#   store: local

# --- the bare and docker backends ---

# baseDir: an item's own relative dir resolves against it, in place of
# the factory's working directory; a relative baseDir resolves
# against this file's own directory.
# baseDir: ./items

# env: variables added to every bare/docker/fargate launch. The agentcore
# backend runs remotely and carries its own configuration, so env does
# not apply to it.
# env:
#   EXAMPLE: value

// startup and shutdown: shell scripts bracketing a bare/docker/fargate launch.
# startup: |
#   echo "starting"
# shutdown: |
#   echo "done"
`

// workflowsConfigName is the file `spinloop runtime init` creates beside
// factory.yaml, and the name the factory resolves where --workflows does
// not name one.
const workflowsConfigName = "workflows.yaml"

// workflowsConfigTemplate is the workflows.yaml `spinloop runtime init`
// creates: the design/implement/review shape a first workflow takes,
// commented — an example to uncomment, never a definition the run
// imposes.
const workflowsConfigTemplate = `# workflows.yaml — the workflow definitions 'spinloop factory' reads:
# named sequences of steps an item can run in place of its own
# instructions — each step its own agent turn in the item's workspace,
# the files one step wrote the handoff the next reads. An item names one
# with 'workflow: design-build' in work.yaml; an item may carry its own
# instructions alongside, which lead the first step. The factory reads
# this file beside its factory.yaml; --workflows names one elsewhere.
#
# The file is the map itself: a workflow name to its ordered steps.
# Everything below is commented — an example to uncomment, never a
# definition the run imposes.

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

// runRuntimeInit creates factory.yaml and the workflows.yaml beside it in
// the working directory — refusing where a factory.yaml already exists,
// unless force names a replacement — and prints the getting-started
// instructions. The CLI is the deploy mechanism throughout — spinloop
// never creates a project, a harness or a resource of any kind.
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
	fmt.Printf("Wrote %s and %s — the config both 'spinloop runtime deploy' and 'spinloop factory' read, and the workflow definitions the factory reads beside it.\n\n", factoryConfigName, workflowsConfigName)
	fmt.Print(`getting started with spinloop runtime:

  1. Install the AgentCore CLI (Node.js 20.x or newer):
       npm install -g @aws/agentcore

  2. Create the project — an empty scaffold, with no harness of its own
     (the default template); the name must start with a letter and
     contain only alphanumeric characters, up to 23:
       agentcore create --name myproject --template empty

  3. Deploy the fleet gateway — the harness's model endpoint — and name
     the Function URL it prints in the fleet file's gateway section:
       spinloop gateway deploy --fleet ./fleet.yaml

  4. Deploy the strands harness into the project, carrying the fleet's
     gateway as its model endpoint — factory.yaml carries the project,
     the harness name and the model:
       spinloop runtime deploy --fleet ./fleet.yaml

  5. Check the deployment:
       spinloop runtime status

  6. Items' workspaces live in an S3 bucket. The scaffold sets
     workspace.create-if-not-exists, so 'spinloop runtime deploy'
     creates my-workspaces when it is missing; with an identity that
     must not create buckets, drop that key and create it yourself:
       aws s3api create-bucket --bucket my-workspaces

  7. Run items on the deployed harness — the factory reads the
     dispatch, the project, the harness name and the workspace store
     from factory.yaml:
       spinloop factory

see 'spinloop runtime deploy --help' for the full flag set, and the
AgentCore CLI's own docs for the create flow.
`)
	return nil
}

// runtimeDeployFlags carries what `spinloop runtime deploy` was given:
// the flags, each of which wins over factory.yaml's own field where the
// flag is not given.
type runtimeDeployFlags struct {
	factoryConfig  string
	project        string
	name           string
	fleet          string
	model          string
	instructions   string
	skills         string
	memory         string
	maxIterations  int
	maxTokens      int
	timeoutSeconds int
}

// runtimeDeployCmd builds the `deploy` subcommand.
func runtimeDeployCmd() *cobra.Command {
	var f runtimeDeployFlags
	c := &cobra.Command{
		Use:   "deploy",
		Short: "deploy the strands harness onto an existing AgentCore project",
		Long: `adds the strands harness to an existing AgentCore project and
deploys it — the AgentCore CLI writes app/<name>/harness.yaml and
system-prompt.md, registers the harness in agentcore.json, then
'agentcore deploy' packages and provisions it. The project is created
first, with the AgentCore CLI; spinloop never creates a project.

The deploy's configuration comes from factory.yaml — the file
--factory-config names, else ./factory.yaml — where the flags do not:
the project, the harness name, the model, the memory setting, the system
prompt, the skills and the limits. An explicit flag wins over the file,
field by field; a directory with no factory.yaml at all proceeds on the
flags alone, as the command always has.

The deployed harness carries the fleet's gateway as its model endpoint —
the gateway serves the model the harness asks for, and routes it to the
node the fleet declares — plus the system prompt, skills and memory
setting the deploy resolves. The factory runs items on it reading
the same factory.yaml (see the factory's --help).`,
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
	fs.StringVar(&f.project, "project", "", "the existing AgentCore project to deploy into; factory.yaml's dispatch-agentcore-project where not given")
	fs.StringVar(&f.name, "name", "", "the name of the harness to add to the project; factory.yaml's dispatch-agentcore-harness where not given")
	fs.StringVar(&f.fleet, "fleet", "", "the fleet file whose gateway the harness carries (default: ./fleet.yaml)")
	fs.StringVar(&f.model, "model", "", "the model alias the harness asks the gateway for (the served name of the model the fleet serves); factory.yaml's model where not given")
	fs.StringVar(&f.instructions, "instructions", "", "the system prompt the harness carries; factory.yaml's instructions where not given")
	fs.StringVar(&f.skills, "skills", "", "a JSON string of skill sources the harness carries (passed through to the CLI); factory.yaml's skills where not given")
	fs.StringVar(&f.memory, "memory", "", "the harness's agent memory: on uses the service-managed memory, off disables it; factory.yaml's memory where not given, on where neither says")
	fs.IntVar(&f.maxIterations, "max-iterations", 0, "max agent loop iterations per invocation; factory.yaml's max-iterations where not given")
	fs.IntVar(&f.maxTokens, "max-tokens", 0, "max total output tokens per invocation; factory.yaml's max-tokens where not given")
	fs.IntVar(&f.timeoutSeconds, "timeout-seconds", 0, "max duration in seconds per invocation; factory.yaml's timeout-seconds where not given")
	compRegister(c, "factory-config", compFiles)
	compRegister(c, "project", compFiles)
	compRegister(c, "fleet", compFiles)
	return c
}

// runRuntimeStep runs one `agentcore <args...>` invocation in project,
// streaming its stdio — the seam tests replace. A non-nil stdin is piped
// to the CLI: the gateway's token, read from the fleet file's environment
// or .env and never passed as an argument.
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

// runRuntimeCapture runs one `agentcore <args...>` invocation in project,
// capturing its stdout — the seam tests replace. The CLI's own chatter
// (the update notice, progress lines) rides stderr and streams to the
// terminal: a reply this command parses as JSON must never carry it, or
// the parse trips over the notice the CLI only prints once a day —
// which is exactly the bug that makes deploys fail on Mondays.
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

// runRuntimeCaptureStdin runs one `agentcore <args...>` invocation in project,
// piping stdin to it and capturing its stdout — the seam tests replace. The
// gateway's token is piped this way: never an argument, never in the output
// the caller prints. As in runRuntimeCapture, stderr streams past: the
// captured stdout is parsed as JSON and the CLI's notices are not JSON.
var runRuntimeCaptureStdin = func(project string, args []string, stdin []byte) (string, error) {
	cmd := exec.Command("agentcore", args...)
	cmd.Dir = project
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return out.String(), err
	}
	return out.String(), nil
}

// ensureWorkspaceBucket is the deploy's bucket check: it stands where it
// stands, is created where create-if-not-exists says the deploy makes
// it, and is refused naming the fix where it does not stand and nobody
// said. Creation gets narrated — a new bucket deserves the versioning
// hint — and the deploy is the only command in spinloop that creates
// one at all. The seam tests replace.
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

// harnessNamePattern is the harness name shape the CLI accepts: a letter
// followed by letters, numbers or underscores.
var harnessNamePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*$`)

// resolveDeployGateway loads the fleet file the deploy names, returns the
// gateway's URL and its bearer token, and fails naming the fix where the
// file is missing or names no gateway section.
func resolveDeployGateway(fleetPath string) (string, string, error) {
	path := fleetPath
	if path == "" {
		path = fleet.DefaultFile
	}
	if _, err := os.Stat(path); err != nil {
		return "", "", fmt.Errorf("the fleet file %s does not exist: name one with --fleet <path> — it must name the gateway the harness carries", path)
	}
	cfg, err := fleet.Load(path)
	if err != nil {
		return "", "", err
	}
	gw, ok := cfg.GatewaySection()
	if !ok {
		return "", "", fmt.Errorf("the fleet file %s names no gateway: add a gateway section naming the gateway's URL — the address the harness carries as its model endpoint", path)
	}
	token, err := cfg.GatewayToken(gw.TokenEnv)
	if err != nil {
		return "", "", err
	}
	return gw.URL, token, nil
}

// ensureCredentialProvider creates the API key credential provider the
// gateway's token lives in — or refreshes its secret to the current token —
// and returns the ARN the harness carries as its model endpoint's
// credential. The provider is created ahead of the harness, with the CLI's
// own identity commands: the harness then carries the ARN directly, so the
// CLI never has to provision a project credential at deploy time (its
// synthesized provider name fails the Harness resource's ARN pattern). The
// token itself is piped to the CLI's stdin, never passed as an argument.
func ensureCredentialProvider(project, providerName, token string) (string, error) {
	out, err := runRuntimeCaptureStdin(project, []string{"identity", "api-key-credential-provider", "get", "--name", providerName}, nil)
	if err == nil {
		arn, err := runtime.ParseCredentialProviderArn(out)
		if err != nil {
			return "", err
		}
		// The provider already exists: refresh its secret to the token the
		// fleet file names, so the harness carries the current credential.
		if err := runRuntimeStep(project, []string{"identity", "api-key-credential-provider", "update", "--name", providerName, "--api-key", "-"}, []byte(token)); err != nil {
			return "", fmt.Errorf("refreshing the gateway's credential provider: %v", err)
		}
		return arn, nil
	}
	out, err = runRuntimeCaptureStdin(project, []string{"identity", "api-key-credential-provider", "create", "--name", providerName, "--api-key", "-"}, []byte(token))
	if err != nil {
		return "", fmt.Errorf("creating the gateway's credential provider: %v", err)
	}
	arn, err := runtime.ParseCredentialProviderArn(out)
	if err != nil {
		return "", err
	}
	return arn, nil
}

// writeHarnessScaffold rewrites app/<name> under project — the scaffold
// 'agentcore add harness' creates on a first deploy — from the deploy's
// resolved configuration: factory.yaml, and system-prompt.md where the
// deploy resolved a system prompt. The registry entry in agentcore.json is
// untouched (the harness is already registered), so a redeploy is an in-place
// rewrite of the scaffold — the flow AWS documents for changing a deployed
// harness — and 'agentcore deploy' reconciles the change. The scaffold is
// spinloop's generated artifact: hand edits to it are overwritten by the next
// deploy, which resolves its configuration from flags and factory.yaml.
func writeHarnessScaffold(project string, opts runtime.AddHarnessOptions) error {
	dir := filepath.Join(project, "app", opts.Name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("creating the harness scaffold directory %s: %v", dir, err)
	}
	yamlContent, err := runtime.HarnessYAML(opts)
	if err != nil {
		return err
	}
	harnessPath := filepath.Join(dir, "harness.yaml")
	if err := os.WriteFile(harnessPath, []byte(yamlContent), 0o600); err != nil {
		return fmt.Errorf("writing %s: %v", harnessPath, err)
	}
	// The system prompt lives beside the scaffold, and only where the deploy
	// resolved one: an absent system prompt leaves any existing
	// system-prompt.md in place rather than clearing it.
	if opts.Instructions != "" {
		promptPath := filepath.Join(dir, "system-prompt.md")
		if err := os.WriteFile(promptPath, []byte(opts.Instructions), 0o600); err != nil {
			return fmt.Errorf("writing %s: %v", promptPath, err)
		}
	}
	return nil
}

// runRuntimeDeploy is the body of `spinloop runtime deploy`. The deploy's
// configuration is resolved field by field: an explicit flag wins, then
// factory.yaml's own field — the file --factory-config names, else
// ./factory.yaml — then the default. A directory with no factory.yaml at
// all proceeds on the flags alone.
func runRuntimeDeploy(f runtimeDeployFlags) error {
	hc, err := factory.LoadFactoryConfig(f.factoryConfig, "")
	if err != nil {
		return err
	}
	project := f.project
	if project == "" {
		project = hc.DispatchAgentcoreProject
	}
	if project == "" {
		return fmt.Errorf("--project is required (the existing AgentCore project to deploy into), or carry dispatch-agentcore-project in factory.yaml")
	}
	if err := runtime.ValidateProject(project); err != nil {
		return err
	}
	name := f.name
	if name == "" {
		name = hc.DispatchAgentcoreHarness
	}
	if !harnessNamePattern.MatchString(name) {
		return fmt.Errorf("--name %q is not a valid harness name (it must start with a letter and contain letters, numbers or underscores), or carry dispatch-agentcore-harness in factory.yaml", name)
	}
	gatewayURL, token, err := resolveDeployGateway(f.fleet)
	if err != nil {
		return err
	}
	// Fail fast on bad values, before any AWS call is made: the checks
	// AddHarnessArgs applies, run early so a bad model, skills or memory
	// does not create a credential provider first.
	model := f.model
	if model == "" {
		model = hc.Model
	}
	if model == "" {
		return fmt.Errorf("--model is required (the model alias the harness asks the gateway for), or carry model in factory.yaml")
	}
	skills := f.skills
	if skills == "" {
		skills = hc.Skills
	}
	if skills != "" && !json.Valid([]byte(skills)) {
		return fmt.Errorf("--skills must be a JSON string of skill sources (the same shape factory.yaml carries)")
	}
	memory := f.memory
	if memory == "" {
		memory = hc.Memory
	}
	if _, err := runtime.MemoryConfigJSON(memory); err != nil {
		return err
	}
	instructions := f.instructions
	if instructions == "" {
		instructions = hc.Instructions
	}
	// The workspace contract rides the system prompt where the run's
	// store is the S3 one: the agent works in the directory its task
	// names, because that is where the session puts its files. Without
	// the S3 store the prompt carries no contract.
	if hc.Workspace.StoreName() == "s3" {
		instructions = runtime.WorkspaceContract(instructions)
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
	// The harness's apiBase is the gateway's OpenAI-compatible base URL —
	// the /v1 prefix added when the file's URL names no path, the same
	// derivation a launch makes.
	apiBase := fleet.EndpointBaseURL(gatewayURL)
	// The workspace bucket before anything is stood up: the deploy is the
	// only command in spinloop that may create one, and
	// create-if-not-exists says whether a missing bucket is its job or
	// the operator's. A bucket named by a file the factory will work
	// against must at least stand before the deploy spends minutes and
	// IAM secrets deploying into it. The factory itself never creates —
	// it verifies its access before admitting items.
	if hc.Workspace.StoreName() == "s3" {
		if err := ensureWorkspaceBucket(hc.Workspace.Bucket, hc.Workspace.CreateIfNotExists); err != nil {
			return err
		}
	}
	// The harness carries the gateway as its model endpoint: the credential
	// provider holding the gateway's token, created (or refreshed) before
	// the harness is added, so the harness carries the ARN directly.
	providerName := runtime.CredentialProviderName(name)
	arn, err := ensureCredentialProvider(project, providerName, token)
	if err != nil {
		return err
	}
	opts := runtime.AddHarnessOptions{
		Name:           name,
		Model:          model,
		GatewayURL:     apiBase,
		CredentialArn:  arn,
		Memory:         memory,
		Instructions:   instructions,
		Skills:         skills,
		MaxIterations:  maxIterations,
		MaxTokens:      maxTokens,
		TimeoutSeconds: timeoutSeconds,
	}
	if runtime.ProjectHarnessExists(project, name) {
		// A redeploy updates the harness in place — the flow AWS documents
		// for changing a deployed project harness: the scaffold spinloop
		// generated is rewritten from the resolved configuration, and
		// 'agentcore deploy' reconciles the change (the harness keeps its
		// identity and gains a version). The CLI offers no flag-driven
		// in-project update and refuses a name the project already carries,
		// so the scaffold is written here; the registry entry is untouched.
		// The scaffold is spinloop's generated artifact, never hand-edited.
		fmt.Printf("The project already carries harness %q — rewriting its scaffold in place.\n", name)
		if err := writeHarnessScaffold(project, opts); err != nil {
			return err
		}
	} else {
		// The first deploy: the CLI creates the registry entry and the
		// scaffold, validating the configuration as it goes.
		args, err := runtime.AddHarnessArgs(opts)
		if err != nil {
			return err
		}
		if err := runRuntimeStep(project, args, nil); err != nil {
			return err
		}
	}
	if err := runRuntimeStep(project, []string{"deploy"}, nil); err != nil {
		return err
	}

	fmt.Printf("Deployed harness %q to %s.\n\n", name, project)
	fmt.Printf("The harness carries %s as its model endpoint.\n", apiBase)
	fmt.Printf("Dispatch items through it:\n  spinloop factory --dispatch agentcore --dispatch-agentcore-project %s --dispatch-agentcore-harness %s\n", project, name)
	if arn := runtimeHarnessARN(project, name); arn != "" {
		fmt.Printf("\nARN: %s\n", arn)
	}
	return nil
}

// runtimeHarnessARN best-effort reads the deployed harness's ARN from
// `agentcore status --json`; it returns "" where the call fails or no
// ARN is found.
func runtimeHarnessARN(project, name string) string {
	out, err := runRuntimeCapture(project, []string{"status", "--json"})
	if err != nil {
		return ""
	}
	// The typed read names the harness the project deployed. Where the
	// document does not carry it the way this CLI's does, the tree walk
	// still finds the ARN by shape, so the line survives a CLI change.
	if report, err := runtime.ParseStatus(out); err == nil {
		if res, ok := report.Resource(name); ok && res.Arn != "" {
			return res.Arn
		}
	}
	var doc any
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		return ""
	}
	return runtime.FindHarnessARN(doc, name)
}
