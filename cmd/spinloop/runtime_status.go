// spinloop runtime status: custom Runtime V2 deployment facts from the local
// dispatch record and, when available, the AgentCore CLI's live status.
package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"

	"github.com/spf13/cobra"
	"github.com/spinloop-ai/spinloop/internal/fleet"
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
		Short: "report the custom runtime's state",
		Long: `reports the custom AgentCore Runtime V2 configured by spinloop:
project, runtime name, target, region, live state, runtime ARN, model and
fleet gateway endpoint. The local agentcore/spinloop-runtime.json record is
printed when the CLI cannot answer, with the reason noted on stderr.
--verbose adds invocation limits, workspace/log locations and deployed
resources without printing credentials.`,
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
	fs.StringVar(&name, "name", "", "the custom runtime to report on; factory.yaml's dispatch-agentcore-runtime where not given")
	fs.BoolVarP(&verbose, "verbose", "v", false, "print more detailed diagnostic information")
	compRegister(c, "factory-config", compFiles)
	compRegister(c, "project", compFiles)
	return c
}

// runRuntimeStatus resolves the same project and runtime as deploy, then
// combines the non-secret local record with the live CLI answer.
func runRuntimeStatus(factoryConfig, project, name string, verbose bool) error {
	hc, fields, err := loadRuntimeFactoryConfig(factoryConfig)
	if err != nil {
		return err
	}
	if project == "" {
		project = hc.DispatchAgentcoreProject
	}
	if project == "" {
		return fmt.Errorf("--project is required (the AgentCore project to report on), or carry dispatch-agentcore-project in factory.yaml")
	}
	if err := runtime.ValidateRuntimeProject(project); err != nil {
		return err
	}
	if name == "" {
		name = fields.Runtime
	}
	if name == "" {
		return fmt.Errorf("--name is required (the custom runtime to report on), or carry dispatch-agentcore-runtime in factory.yaml")
	}

	deployment, metadataErr := runtime.ReadDeployment(project)
	if metadataErr != nil && !errors.Is(metadataErr, os.ErrNotExist) {
		fmt.Fprintf(os.Stderr, "note: the local runtime record was not read (%s) — using the project configuration\n", metadataErr)
	}
	if deployment.Runtime == "" {
		deployment.Runtime = name
		deployment.Project = project
		deployment.Model = hc.Model
		deployment.Endpoint = fields.Gateway
		deployment.FactoryAPIURL = fields.FactoryAPIURL
		if hc.Workspace != nil {
			deployment.Workspace.Bucket = hc.Workspace.Bucket
			deployment.Workspace.Prefix = hc.Workspace.Prefix
		}
		deployment.MaxIterations = hc.MaxIterations
		deployment.MaxTokens = hc.MaxTokens
		deployment.TimeoutSeconds = hc.TimeoutSeconds
	}
	if deployment.Endpoint != "" {
		deployment.Endpoint = fleet.EndpointBaseURL(deployment.Endpoint)
	}

	report, liveErr := readRuntimeStatus(project)
	hasLocalRuntime := metadataErr == nil || runtime.ProjectRuntimeExists(project, name)
	if liveErr != nil {
		fmt.Fprintf(os.Stderr, "note: the deployment state was not read (%s) — showing what the project carries\n", liveErr)
		if !hasLocalRuntime {
			return noRuntimeError(project, name)
		}
	}

	var liveResource runtime.StatusResource
	liveFound := false
	if liveErr == nil {
		liveResource, liveFound = report.Runtime(name)
		if !liveFound && !hasLocalRuntime {
			return noRuntimeError(project, name)
		}
	}

	fmt.Printf("project:     %s\n", project)
	fmt.Printf("runtime:     %s\n", name)
	if liveErr == nil && report.Target != "" {
		fmt.Printf("target:      %s\n", report.Target)
	} else if deployment.Target != "" {
		fmt.Printf("target:      %s\n", deployment.Target)
	}
	if liveErr == nil && report.Region != "" {
		fmt.Printf("region:      %s\n", report.Region)
	} else if deployment.Region != "" {
		fmt.Printf("region:      %s\n", deployment.Region)
	}

	switch {
	case liveErr == nil && liveFound:
		if liveResource.Deployed() {
			fmt.Printf("state:       %s\n", liveResource.State)
			arn := liveResource.Arn
			if arn == "" {
				arn = deployment.RuntimeArn
			}
			if arn != "" {
				fmt.Printf("arn:         %s\n", arn)
			}
		} else {
			fmt.Printf("state:       %s (not deployed)\n", stateWord(liveResource))
			fmt.Fprintf(os.Stderr, "note: runtime %q is registered but not deployed — run `spinloop runtime deploy`\n", name)
		}
	case liveErr == nil && !liveFound:
		fmt.Fprintf(os.Stderr, "note: the live status reply does not name runtime %q — showing the local record\n", name)
		printLocalRuntimeState(deployment)
	case deployment.State != "":
		printLocalRuntimeState(deployment)
	case runtime.ProjectRuntimeExists(project, name):
		fmt.Println("state:       local-only (not deployed)")
	}

	if deployment.Model != "" {
		fmt.Printf("model:       %s\n", deployment.Model)
	}
	if deployment.Endpoint != "" {
		fmt.Printf("endpoint:    %s\n", deployment.Endpoint)
	}
	if verbose {
		printRuntimeDeploymentDetails(deployment)
		printRuntimeResources(report)
	}
	return nil
}

func printLocalRuntimeState(deployment runtime.Deployment) {
	if deployment.State == "" {
		return
	}
	fmt.Printf("state:       %s\n", deployment.State)
	if deployment.State == runtime.DeployedState && deployment.RuntimeArn != "" {
		fmt.Printf("arn:         %s\n", deployment.RuntimeArn)
	}
}

// noRuntimeError is the failure every "nothing here to report" answer takes,
// naming the command that would change it.
func noRuntimeError(project, name string) error {
	return fmt.Errorf("the project %s carries no custom runtime %q — run `spinloop runtime deploy` to deploy it", project, name)
}

func printRuntimeDeploymentDetails(deployment runtime.Deployment) {
	if deployment.MaxIterations > 0 {
		fmt.Printf("max iterations: %d\n", deployment.MaxIterations)
	}
	if deployment.MaxTokens > 0 {
		fmt.Printf("max tokens:  %d\n", deployment.MaxTokens)
	}
	if deployment.TimeoutSeconds > 0 {
		fmt.Printf("timeout:     %d s\n", deployment.TimeoutSeconds)
	}
	if deployment.Workspace.Bucket != "" {
		fmt.Printf("workspace:   s3://%s/%s/\n", deployment.Workspace.Bucket, deployment.Workspace.Prefix)
	}
	if deployment.Workspace.LogsBucket != "" {
		fmt.Printf("logs:        s3://%s/%s/\n", deployment.Workspace.LogsBucket, deployment.Workspace.LogsPrefix)
	}
	if deployment.FactoryAPIURL != "" {
		fmt.Printf("factory API: %s\n", deployment.FactoryAPIURL)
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

// printRuntimeResources lists the live resources without environment values or
// credentials. A failed live read has no topology to list.
func printRuntimeResources(report runtime.StatusReport) {
	if len(report.Resources) == 0 {
		return
	}
	fmt.Println("resources:")
	for _, res := range report.Resources {
		fmt.Printf("  %-14s %-20s %s\n", res.Type, res.Name, stateWord(res))
	}
}

// readRuntimeStatus asks the AgentCore CLI for live state and decodes it. The
// caller notes the reason and retains the local diagnostics.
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
