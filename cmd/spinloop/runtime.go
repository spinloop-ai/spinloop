// spinloop runtime: deploy the strands harness onto an existing AWS
// Bedrock AgentCore project, via the AgentCore CLI's managed-harness
// approach. The group itself does nothing — see groupFallback.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"

	"github.com/spf13/cobra"
	"github.com/spinloop-ai/spinloop/internal/fleet"
	"github.com/spinloop-ai/spinloop/internal/runtime"
)

// runtimeCmd builds the `runtime` command group. The parent does
// nothing itself — see groupFallback.
func runtimeCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "runtime",
		Short: "deploy the strands harness onto a Bedrock AgentCore runtime",
		Long: `deploys the strands harness onto an existing Bedrock AgentCore
project in an AWS account, via the AgentCore CLI's managed-harness
approach, so the orchestrator can run items on the deployed harness. The
group does nothing on its own — ` + "`init` and `deploy`" + ` are its subcommands.
The operator creates the project with the AgentCore CLI first; spinloop
never creates a project or a resource of any kind.`,
		Args:          groupArgs,
		SilenceErrors: true,
		SilenceUsage:  true,
		RunE:          groupFallback,
	}
	c.AddCommand(runtimeInitCmd())
	c.AddCommand(runtimeDeployCmd())
	return c
}

// runtimeInitCmd builds the `init` subcommand: the instructions for
// getting started with the runtime backend. It creates nothing — it
// prints and exits.
func runtimeInitCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "init",
		Short: "print the instructions for getting started",
		Long: `prints the instructions for getting started with the runtime
backend — the AgentCore CLI commands to run, then the deploy, then the
dispatch. Nothing is created and nothing is deployed.`,
		Args:              cobra.NoArgs,
		SilenceErrors:     true,
		SilenceUsage:      true,
		ValidArgsFunction: noPositionals,
		RunE: func(c *cobra.Command, _ []string) error {
			return runRuntimeInit()
		},
	}
	return c
}

// runRuntimeInit prints the getting-started instructions. The CLI is the
// deploy mechanism throughout — spinloop never creates a project, a
// harness or a resource of any kind.
func runRuntimeInit() error {
	fmt.Print(`getting started with spinloop runtime:

  1. Install the AgentCore CLI (Node.js 20.x or newer):
       npm install -g @aws/agentcore

  2. Create the project — an empty scaffold, with no harness of its own
     (the default template); the name must start with a letter and
     contain only alphanumeric characters, up to 23:
       agentcore create --name myproject --template empty
       cd myproject

  3. Deploy the fleet gateway — the harness's model endpoint — and name
     the Function URL it prints in the fleet file's gateway section:
       spinloop gateway deploy --fleet ./fleet.yaml

  4. Deploy the strands harness into the project, carrying the fleet's
     gateway as its model endpoint:
       spinloop runtime deploy --project . --name strands \
         --fleet ./fleet.yaml --model <model-alias>

  5. Check the deployment:
       agentcore status --json

  6. Run items on the deployed harness:
       spinloop orchestrator --dispatch agentcore \
         --dispatch-agentcore . \
         --dispatch-agentcore-harness strands

see 'spinloop runtime deploy --help' for the full flag set, and the
AgentCore CLI's own docs for the create flow.
`)
	return nil
}

// runtimeDeployCmd builds the `deploy` subcommand.
func runtimeDeployCmd() *cobra.Command {
	var project, name, fleetPath, model, instructions, skills string
	var maxIterations, maxTokens, timeoutSeconds int
	c := &cobra.Command{
		Use:   "deploy",
		Short: "deploy the strands harness onto an existing AgentCore project",
		Long: `adds the strands harness to an existing AgentCore project and
deploys it — the AgentCore CLI writes app/<name>/harness.yaml and
system-prompt.md, registers the harness in agentcore.json, then
'agentcore deploy' packages and provisions it. The project is created
first, with the AgentCore CLI; spinloop never creates a project.

The deployed harness carries the fleet's gateway as its model endpoint —
the gateway serves the model the harness asks for, and routes it to the
node the fleet declares — plus the system prompt and skills this command
passes it. The dispatcher runs items on it with --dispatch agentcore (see
the orchestrator's --help).`,
		Args:              cobra.NoArgs,
		SilenceErrors:     true,
		SilenceUsage:      true,
		ValidArgsFunction: noPositionals,
		RunE: func(c *cobra.Command, _ []string) error {
			return runRuntimeDeploy(project, name, fleetPath, model, instructions, skills, maxIterations, maxTokens, timeoutSeconds)
		},
	}
	fs := c.Flags()
	fs.StringVar(&project, "project", "", "the existing AgentCore project to deploy into")
	fs.StringVar(&name, "name", "", "the name of the harness to add to the project")
	fs.StringVar(&fleetPath, "fleet", "", "the fleet file whose gateway the harness carries (default: ./fleet.yaml)")
	fs.StringVar(&model, "model", "", "the model alias the harness asks the gateway for (the served name of the model the fleet serves)")
	fs.StringVar(&instructions, "instructions", "", "the system prompt the harness carries")
	fs.StringVar(&skills, "skills", "", "a JSON string of skill sources the harness carries (passed through to the CLI)")
	fs.IntVar(&maxIterations, "max-iterations", 0, "max agent loop iterations per invocation")
	fs.IntVar(&maxTokens, "max-tokens", 0, "max total output tokens per invocation")
	fs.IntVar(&timeoutSeconds, "timeout-seconds", 0, "max duration in seconds per invocation")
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
// capturing its output — the seam tests replace.
var runRuntimeCapture = func(project string, args []string) (string, error) {
	cmd := exec.Command("agentcore", args...)
	cmd.Dir = project
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		return out.String(), err
	}
	return out.String(), nil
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

// runRuntimeDeploy is the body of `spinloop runtime deploy`.
func runRuntimeDeploy(project, name, fleetPath, model, instructions, skills string, maxIterations, maxTokens, timeoutSeconds int) error {
	if project == "" {
		return fmt.Errorf("--project is required (the existing AgentCore project to deploy into)")
	}
	if err := runtime.ValidateProject(project); err != nil {
		return err
	}
	if !harnessNamePattern.MatchString(name) {
		return fmt.Errorf("--name %q is not a valid harness name (it must start with a letter and contain letters, numbers or underscores)", name)
	}
	gatewayURL, token, err := resolveDeployGateway(fleetPath)
	if err != nil {
		return err
	}
	// The harness's apiBase is the gateway's OpenAI-compatible base URL —
	// the /v1 prefix added when the file's URL names no path, the same
	// derivation a launch makes.
	apiBase := fleet.EndpointBaseURL(gatewayURL)
	args, err := runtime.AddHarnessArgs(runtime.AddHarnessOptions{
		Name:           name,
		Model:          model,
		GatewayURL:     apiBase,
		Instructions:   instructions,
		Skills:         skills,
		MaxIterations:  maxIterations,
		MaxTokens:      maxTokens,
		TimeoutSeconds: timeoutSeconds,
	})
	if err != nil {
		return err
	}
	// The gateway's token is piped to the CLI's stdin, never passed as an
	// argument — the CLI reads it from there and writes it encrypted into
	// the project's .env.local.
	if err := runRuntimeStep(project, args, []byte(token)); err != nil {
		return err
	}
	if err := runRuntimeStep(project, []string{"deploy"}, nil); err != nil {
		return err
	}

	fmt.Printf("Deployed harness %q to %s.\n\n", name, project)
	fmt.Printf("The harness carries %s as its model endpoint.\n", apiBase)
	fmt.Printf("Dispatch items through it:\n  spinloop orchestrator --dispatch agentcore --dispatch-agentcore %s --dispatch-agentcore-harness %s\n", project, name)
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
	var doc any
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		return ""
	}
	return runtime.FindHarnessARN(doc, name)
}
