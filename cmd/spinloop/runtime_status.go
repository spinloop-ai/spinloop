// spinloop runtime status: the deployment facts of the harness
// `spinloop runtime deploy` put on an AgentCore project — the state the stack
// reports, the ARN it deployed as, and the model and gateway endpoint the
// harness carries. The live read is the AgentCore CLI's own status document;
// what the harness carries is the scaffold the deploy wrote, so a project
// offline still answers with what it knows.

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"

	"github.com/spf13/cobra"
	"github.com/spinloop-ai/spinloop/internal/factory"
	"github.com/spinloop-ai/spinloop/internal/runtime"
)

// runtimeStatusCmd builds the `status` subcommand.
func runtimeStatusCmd() *cobra.Command {
	var (
		factoryConfig string
		project       string
		name          string
		verbose       bool
	)
	c := &cobra.Command{
		Use:   "status",
		Short: "report the deployed harness's state",
		Long: `reports the AgentCore harness the deploy configured: the project it
lives in, the target and region it was deployed to, whether the stack has
published it, the ARN it deployed as, and the model and gateway endpoint it
carries. The project and the harness are resolved the way 'spinloop runtime
deploy' resolves them — a flag wins, then factory.yaml's field. The live
state is the AgentCore CLI's own status answer; where the CLI cannot answer,
what the project carries is printed and the reason noted. --verbose adds the
harness's memory setting and per-invocation limits, the credential provider
holding the gateway's token, and every other resource the project deploys.`,
		Args:              cobra.NoArgs,
		SilenceErrors:     true,
		SilenceUsage:      true,
		ValidArgsFunction: noPositionals,
		RunE: func(c *cobra.Command, _ []string) error {
			return runRuntimeStatus(factoryConfig, project, name, verbose)
		},
	}
	fs := c.Flags()
	fs.StringVar(&factoryConfig, "factory-config", "", "the factory.yaml to read (default: ./factory.yaml, where one exists)")
	fs.StringVar(&project, "project", "", "the AgentCore project to report on; factory.yaml's dispatch-agentcore-project where not given")
	fs.StringVar(&name, "name", "", "the harness to report on; factory.yaml's dispatch-agentcore-harness where not given")
	fs.BoolVarP(&verbose, "verbose", "v", false, "print more detailed diagnostic information")
	compRegister(c, "factory-config", compFiles)
	compRegister(c, "project", compFiles)
	return c
}

// runRuntimeStatus is the body of `spinloop runtime status`. The project and
// the harness resolve in the deploy's order — the flag, then factory.yaml —
// because the two commands must answer about the same harness; what each
// prints is the deploy's leftover, read from the project it wrote.
func runRuntimeStatus(factoryConfig, project, name string, verbose bool) error {
	hc, err := factory.LoadFactoryConfig(factoryConfig, "")
	if err != nil {
		return err
	}
	if project == "" {
		project = hc.DispatchAgentcoreProject
	}
	if project == "" {
		return fmt.Errorf("--project is required (the AgentCore project to report on), or carry dispatch-agentcore-project in factory.yaml")
	}
	if err := runtime.ValidateProject(project); err != nil {
		return err
	}
	if name == "" {
		name = hc.DispatchAgentcoreHarness
	}
	if name == "" {
		return fmt.Errorf("--name is required (the harness to report on), or carry dispatch-agentcore-harness in factory.yaml")
	}

	// The scaffold needs no CLI and no credentials: it is the deploy's own
	// record of what it put on the harness. The live read is the state the
	// stack holds today, and a read that cannot be made is noted rather than
	// failed — the project's facts are worth printing without it.
	scaffold, hasScaffold := runtime.ReadScaffold(project, name)
	report, liveErr := readRuntimeStatus(project)
	if liveErr != nil {
		fmt.Fprintf(os.Stderr, "note: the deployment state was not read (%s) — showing what the project carries\n", liveErr)
		if !runtime.ProjectHarnessExists(project, name) {
			return noHarnessError(project, name)
		}
	}

	fmt.Printf("project:     %s\n", project)
	fmt.Printf("harness:     %s\n", name)
	if report.Target != "" {
		fmt.Printf("target:      %s\n", report.Target)
	}
	if report.Region != "" {
		fmt.Printf("region:      %s\n", report.Region)
	}

	if liveErr == nil {
		res, ok := report.Resource(name)
		if !ok {
			return noHarnessError(project, name)
		}
		if res.Deployed() {
			fmt.Printf("state:       %s\n", res.State)
		} else {
			fmt.Printf("state:       %s (not deployed)\n", stateWord(res))
			fmt.Fprintf(os.Stderr, "note: harness %q is registered in the project but not deployed — run `spinloop runtime deploy`\n", name)
		}
		if res.Arn != "" {
			fmt.Printf("arn:         %s\n", res.Arn)
		}
	}

	printRuntimeScaffold(scaffold, hasScaffold, verbose)
	if verbose {
		printRuntimeResources(report)
	}
	return nil
}

// noHarnessError is the failure every "nothing here to report" answer takes,
// naming the command that would change it.
func noHarnessError(project, name string) error {
	return fmt.Errorf("the project %s carries no harness %q — run `spinloop runtime deploy` to deploy it", project, name)
}

// printRuntimeScaffold prints what the deploy left on the harness — what the
// project asks the gateway for, and, under --verbose, the limits and the
// credential provider holding the gateway's token. A line with nothing behind
// it is omitted: a project spinloop never deployed carries no scaffold, and
// a hand-written one carries what its author put in it and no more.
func printRuntimeScaffold(scaffold runtime.Scaffold, hasScaffold, verbose bool) {
	if !hasScaffold {
		return
	}
	if scaffold.Model != "" {
		fmt.Printf("model:       %s\n", scaffold.Model)
	}
	if scaffold.APIBase != "" {
		fmt.Printf("endpoint:    %s\n", scaffold.APIBase)
	}
	if !verbose {
		return
	}
	if scaffold.Memory != "" {
		fmt.Printf("memory:      %s\n", scaffold.Memory)
	}
	if scaffold.MaxIterations > 0 {
		fmt.Printf("max iterations: %d\n", scaffold.MaxIterations)
	}
	if scaffold.MaxTokens > 0 {
		fmt.Printf("max tokens:  %d\n", scaffold.MaxTokens)
	}
	if scaffold.TimeoutSeconds > 0 {
		fmt.Printf("timeout:     %d s\n", scaffold.TimeoutSeconds)
	}
	if scaffold.Skills > 0 {
		fmt.Printf("skills:      %d\n", scaffold.Skills)
	}
	// The provider, never the token inside it: an address the operator can
	// look up, not a secret to be copied out of a terminal.
	if scaffold.CredentialArn != "" {
		fmt.Printf("credential:  %s\n", scaffold.CredentialArn)
	}
}

// stateWord is the one word a resource's state takes — where the CLI named
// none, that is worth saying rather than leaving a line blank.
func stateWord(res runtime.StatusResource) string {
	if res.State == "" {
		return "unknown"
	}
	return res.State
}

// printRuntimeResources lists every resource the project deploys, so a harness
// that will not answer can be read beside the memory or gateway it depends on.
func printRuntimeResources(report runtime.StatusReport) {
	if len(report.Resources) == 0 {
		return
	}
	fmt.Println("resources:")
	for _, res := range report.Resources {
		fmt.Printf("  %-14s %-20s %s\n", res.Type, res.Name, stateWord(res))
	}
}

// readRuntimeStatus asks the AgentCore CLI for the project's deployed state
// and decodes it. The error names what stopped the read — no CLI, credentials
// that do not resolve, an answer that is not the document — so the caller can
// note it and carry on with the project's own facts.
func readRuntimeStatus(project string) (runtime.StatusReport, error) {
	out, err := runRuntimeCapture(project, []string{"status", "--json"})
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return runtime.StatusReport{}, fmt.Errorf("agentcore not found — install the AgentCore CLI (@aws/agentcore) and add it to PATH")
		}
		return runtime.StatusReport{}, err
	}
	report, err := runtime.ParseStatus(out)
	if err != nil {
		return runtime.StatusReport{}, err
	}
	return report, nil
}
