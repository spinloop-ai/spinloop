// spinloop agentcore: deploy the strands harness onto an existing AWS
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
	"github.com/spinloop-ai/spinloop/internal/agentcore"
)

// agentcoreCmd builds the `agentcore` command group. The parent does
// nothing itself — see groupFallback.
func agentcoreCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "agentcore",
		Short: "deploy the strands harness onto a Bedrock AgentCore project",
		Long: `deploys the strands harness onto an existing Bedrock AgentCore
project in an AWS account, via the AgentCore CLI's managed-harness
approach, so the orchestrator can run items on the deployed harness. The
group does nothing on its own — ` + "`deploy`" + ` is its only subcommand.
The operator creates the project with the AgentCore CLI first; spinloop
never creates a project or a resource of any kind.`,
		Args:          groupArgs,
		SilenceErrors: true,
		SilenceUsage:  true,
		RunE:          groupFallback,
	}
	c.AddCommand(agentcoreDeployCmd())
	return c
}

// agentcoreDeployCmd builds the `deploy` subcommand.
func agentcoreDeployCmd() *cobra.Command {
	var project, name, model, instructions, skills string
	var maxIterations, maxTokens, timeoutSeconds int
	c := &cobra.Command{
		Use:   "deploy",
		Short: "deploy the strands harness onto an existing AgentCore project",
		Long: `adds the strands harness to an existing AgentCore project and
deploys it — the AgentCore CLI writes app/<name>/harness.yaml and
system-prompt.md, registers the harness in agentcore.json, then
'agentcore deploy' packages and provisions it. The project is created
first, with the AgentCore CLI; spinloop never creates a project.

The deployed harness carries the model, system prompt and skills this
command passes it — the dispatcher runs items on it with --dispatch
agentcore (see the orchestrator's --help).`,
		Args:              cobra.NoArgs,
		SilenceErrors:     true,
		SilenceUsage:      true,
		ValidArgsFunction: noPositionals,
		RunE: func(c *cobra.Command, _ []string) error {
			return runAgentcoreDeploy(project, name, model, instructions, skills, maxIterations, maxTokens, timeoutSeconds)
		},
	}
	fs := c.Flags()
	fs.StringVar(&project, "project", "", "the existing AgentCore project to deploy into")
	fs.StringVar(&name, "name", "", "the name of the harness to add to the project")
	fs.StringVar(&model, "model", "", "the Bedrock model id the harness carries (e.g. global.anthropic.claude-opus-5-5)")
	fs.StringVar(&instructions, "instructions", "", "the system prompt the harness carries")
	fs.StringVar(&skills, "skills", "", "a JSON string of skill sources the harness carries (passed through to the CLI)")
	fs.IntVar(&maxIterations, "max-iterations", 0, "max agent loop iterations per invocation")
	fs.IntVar(&maxTokens, "max-tokens", 0, "max total output tokens per invocation")
	fs.IntVar(&timeoutSeconds, "timeout-seconds", 0, "max duration in seconds per invocation")
	compRegister(c, "project", compFiles)
	return c
}

// runAgentcoreStep runs one `agentcore <args...>` invocation in project,
// streaming its stdio — the seam tests replace.
var runAgentcoreStep = func(project string, args []string) error {
	cmd := exec.Command("agentcore", args...)
	cmd.Dir = project
	cmd.Stdin = os.Stdin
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

// runAgentcoreCapture runs one `agentcore <args...>` invocation in project,
// capturing its output — the seam tests replace.
var runAgentcoreCapture = func(project string, args []string) (string, error) {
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

// runAgentcoreDeploy is the body of `spinloop agentcore deploy`.
func runAgentcoreDeploy(project, name, model, instructions, skills string, maxIterations, maxTokens, timeoutSeconds int) error {
	if project == "" {
		return fmt.Errorf("--project is required (the existing AgentCore project to deploy into)")
	}
	if err := agentcore.ValidateProject(project); err != nil {
		return err
	}
	if !harnessNamePattern.MatchString(name) {
		return fmt.Errorf("--name %q is not a valid harness name (it must start with a letter and contain letters, numbers or underscores)", name)
	}
	args, err := agentcore.AddHarnessArgs(agentcore.AddHarnessOptions{
		Name:           name,
		Model:          model,
		Instructions:   instructions,
		Skills:         skills,
		MaxIterations:  maxIterations,
		MaxTokens:      maxTokens,
		TimeoutSeconds: timeoutSeconds,
	})
	if err != nil {
		return err
	}
	if err := runAgentcoreStep(project, args); err != nil {
		return err
	}
	if err := runAgentcoreStep(project, []string{"deploy"}); err != nil {
		return err
	}

	fmt.Printf("Deployed harness %q to %s.\n\n", name, project)
	fmt.Printf("Dispatch items through it:\n  spinloop orchestrator --dispatch agentcore --dispatch-agentcore %s --dispatch-agentcore-harness %s\n", project, name)
	if arn := agentcoreHarnessARN(project, name); arn != "" {
		fmt.Printf("\nARN: %s\n", arn)
	}
	return nil
}

// agentcoreHarnessARN best-effort reads the deployed harness's ARN from
// `agentcore status --json`; it returns "" where the call fails or no
// ARN is found.
func agentcoreHarnessARN(project, name string) string {
	out, err := runAgentcoreCapture(project, []string{"status", "--json"})
	if err != nil {
		return ""
	}
	var doc any
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		return ""
	}
	return agentcore.FindHarnessARN(doc, name)
}
