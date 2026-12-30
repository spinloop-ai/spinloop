// spinloop runtime status: custom Runtime V2 deployment facts from the local
// dispatch record and, when available, the AgentCore CLI's live status.
package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spinloop-ai/spinloop/internal/fleet"
	"github.com/spinloop-ai/spinloop/internal/runtime"
)

// runtimeStatusCmd builds the `status` subcommand.
func runtimeStatusCmd() *cobra.Command {
	var (
		factoryConfig string
		fleet         string
		project       string
		name          string
		target        string
		region        string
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
			resolve(c)
			return runRuntimeStatusSelectedFleet(factoryConfig, project, name, target, region, resolvedFleetFile(), verbose)
		},
	}
	fs := c.Flags()
	fs.StringVar(&factoryConfig, "factory-config", "", "the factory.yaml to read (default: ./factory.yaml, where one exists)")
	fs.StringVar(&fleet, "fleet", "", fleetFileUsage)
	fs.StringVar(&project, "project", "", "the AgentCore project to report on; factory.yaml's dispatch-agentcore-project where not given")
	fs.StringVar(&name, "name", "", "the custom runtime to report on; factory.yaml's dispatch-agentcore-runtime where not given")
	fs.StringVar(&target, "target", "", "the AgentCore deployment target; factory.yaml's dispatch-agentcore-target or the recorded target where not given")
	fs.StringVar(&region, "region", "", "the AWS region; factory.yaml's dispatch-agentcore-region or the recorded region where not given")
	fs.BoolVarP(&verbose, "verbose", "v", false, "print more detailed diagnostic information")
	compRegister(c, "factory-config", compFiles)
	compRegister(c, "fleet", compFiles)
	compRegister(c, "project", compFiles)
	return c
}

// runRuntimeStatus resolves the same project and runtime as deploy, then
// combines the non-secret local record with the live CLI answer.
func runRuntimeStatus(factoryConfig, project, name string, verbose bool) error {
	return runRuntimeStatusSelected(factoryConfig, project, name, "", "", verbose)
}

// runRuntimeStatusSelected is the flag-aware form used by the status command.
// The wrapper above keeps the package's original test and diagnostic entry point.
func runRuntimeStatusSelected(factoryConfig, project, name, target, region string, verbose bool) error {
	return runRuntimeStatusSelectedFleet(factoryConfig, project, name, target, region, fleet.DefaultFile, verbose)
}

func runRuntimeStatusSelectedFleet(factoryConfig, project, name, target, region, fleetPath string, verbose bool) error {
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
	if !runtimeNamePattern.MatchString(name) {
		return fmt.Errorf("--name %q is not a valid custom runtime name", name)
	}

	deployment, metadataErr := runtime.ReadDeployment(project)
	if metadataErr != nil && !errors.Is(metadataErr, os.ErrNotExist) {
		// An unreadable record is not a safe source of local fallback facts. In
		// particular, do not turn a damaged identity into a successful status by
		// silently replacing it with factory.yaml values.
		return fmt.Errorf("reading the local custom runtime deployment: %v", metadataErr)
	}
	hasDeploymentRecord := metadataErr == nil
	if hasDeploymentRecord {
		if deployment.Runtime != name {
			return fmt.Errorf("the recorded custom runtime is %q, not %q; choose the recorded runtime or deploy %q", deployment.Runtime, name, name)
		}
		if deployment.Project != "" && deployment.Project != project {
			return fmt.Errorf("the recorded custom runtime deployment names project %q, not %q", deployment.Project, project)
		}
		deployment = normalizeRuntimeDeploymentIdentity(deployment)
		if err := runtime.ValidateDeploymentIdentity(deployment); err != nil {
			return fmt.Errorf("the recorded custom runtime deployment is invalid: %v", err)
		}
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
	if deployment.Target == "" {
		deployment.Target = fields.Target
	}
	if deployment.Region == "" {
		deployment.Region = fields.Region
	}
	if deployment.Endpoint != "" {
		deployment.Endpoint = fleet.EndpointBaseURL(deployment.Endpoint)
	}
	selection, err := runtimeStatusSelection(project, fields, deployment, target, region)
	if err != nil {
		return err
	}
	selectedTarget, selectedRegion, selectedAccount := selection.Name, selection.Region, selection.Account
	// A legacy local-only record may omit selection fields. Fill only fields
	// that are absent from the resolved target; supplied conflicts were already
	// refused by runtimeStatusSelection.
	if deployment.Target == "" {
		deployment.Target = selectedTarget
	}
	if deployment.Region == "" {
		deployment.Region = selectedRegion
	}
	if deployment.Account == "" {
		deployment.Account = selectedAccount
	}

	report, liveErr := readRuntimeStatusSelected(project, runtimeStatusSubprocessEnvForFleet(fields, fleetPath), selectedTarget, selectedRegion)
	hasLocalRuntime := hasDeploymentRecord || runtime.ProjectRuntimeExists(project, name)
	if liveErr != nil {
		fmt.Fprintf(os.Stderr, "note: the deployment state was not read (%s) — showing what the project carries\n", liveErr)
		if !hasLocalRuntime {
			return noRuntimeError(project, name)
		}
	}

	var liveResource runtime.StatusResource
	liveFound := false
	if liveErr == nil {
		if err := validateRuntimeStatusReport(report, deployment, name, selectedTarget, selectedRegion, selectedAccount); err != nil {
			return fmt.Errorf("the AgentCore status reply does not match the recorded runtime: %v", err)
		}
		liveResource, liveFound = report.Runtime(name)
		if !liveFound {
			// A successful reply is authoritative about the requested identity.
			// It is not an outage, and a local record must not be used to turn a
			// missing or differently named live runtime into a success.
			if !hasLocalRuntime {
				return noRuntimeError(project, name)
			}
			return fmt.Errorf("the AgentCore status reply does not name requested runtime %q in project %s — run `spinloop runtime deploy` to deploy or reconcile it", name, project)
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

// runtimeStatusSelection resolves the target and region used for the live CLI
// read. Recorded metadata is sufficient when no override is supplied; explicit
// selections go through the same target resolver as deploy so conflicting
// region/target combinations cannot be silently accepted.
func runtimeStatusSelection(project string, fields runtimeFactoryFields, deployment runtime.Deployment, target, region string) (runtime.DeploymentTarget, error) {
	selectedTarget, selectedRegion := target, region
	explicit := target != "" || region != ""
	if selectedTarget == "" && fields.Target != "" {
		selectedTarget = fields.Target
		explicit = true
	}
	if selectedTarget == "" {
		selectedTarget = deployment.Target
	}
	if selectedRegion == "" && fields.Region != "" {
		selectedRegion = fields.Region
		explicit = true
	}
	if selectedRegion == "" && (selectedTarget == "" || selectedTarget == deployment.Target) {
		selectedRegion = deployment.Region
	}
	if selectedTarget != "" && deployment.Target != "" && selectedTarget != deployment.Target {
		return runtime.DeploymentTarget{}, fmt.Errorf("the requested target %q conflicts with the recorded target %q", selectedTarget, deployment.Target)
	}
	if selectedRegion != "" && deployment.Region != "" && selectedRegion != deployment.Region {
		return runtime.DeploymentTarget{}, fmt.Errorf("the requested region %q conflicts with the recorded region %q", selectedRegion, deployment.Region)
	}
	hasRecordedSelection := deployment.Target != "" || deployment.Region != ""
	if !explicit && hasRecordedSelection && selectedTarget == deployment.Target && selectedRegion == deployment.Region {
		entries, exists, err := readRuntimeTargetFile(project)
		if err != nil {
			return runtime.DeploymentTarget{}, err
		}
		if !exists || len(entries) == 0 {
			// Older records predate aws-targets.json, and an empty inventory has
			// no newer identity to reconcile.
			return runtime.DeploymentTarget{Name: selectedTarget, Region: selectedRegion, Account: deployment.Account}, nil
		}
		// When the target file is available, resolve the recorded target rather
		// than trusting a stale account. An explicitly recorded target remains
		// valid even when other targets make an unqualified selection ambiguous.
		found := false
		for _, entry := range entries {
			if entry.Name == deployment.Target {
				found = true
				break
			}
		}
		if !found {
			return runtime.DeploymentTarget{}, fmt.Errorf("the recorded deployment target %q is not present in agentcore/aws-targets.json", deployment.Target)
		}
		resolved, resolveErr := runtime.ResolveDeploymentTarget(project, deployment.Target, selectedRegion)
		if resolveErr != nil {
			return runtime.DeploymentTarget{}, resolveErr
		}
		if resolved.Name != deployment.Target || deployment.Region != "" && resolved.Region != deployment.Region {
			return runtime.DeploymentTarget{}, fmt.Errorf("the recorded target %q in %s conflicts with the AgentCore target %q in %s", deployment.Target, deployment.Region, resolved.Name, resolved.Region)
		}
		if deployment.Account != "" && resolved.Account != "" && deployment.Account != resolved.Account {
			return runtime.DeploymentTarget{}, fmt.Errorf("the requested target account %q conflicts with the recorded account %q", resolved.Account, deployment.Account)
		}
		if resolved.Account == "" {
			resolved.Account = deployment.Account
		}
		return resolved, nil
	}
	if selectedTarget == "" && selectedRegion == "" {
		if _, err := os.Stat(filepath.Join(project, "agentcore", "aws-targets.json")); err != nil {
			if os.IsNotExist(err) {
				return runtime.DeploymentTarget{}, nil
			}
			return runtime.DeploymentTarget{}, fmt.Errorf("reading the AgentCore deployment targets: %v", err)
		}
	}
	resolved, err := runtime.ResolveDeploymentTarget(project, selectedTarget, selectedRegion)
	if err != nil {
		return runtime.DeploymentTarget{}, err
	}
	if deployment.Account != "" && resolved.Account != "" && deployment.Account != resolved.Account {
		return runtime.DeploymentTarget{}, fmt.Errorf("the requested target account %q conflicts with the recorded account %q", resolved.Account, deployment.Account)
	}
	return resolved, nil
}

// validateRuntimeStatusReport fails closed when a live reply describes another
// target, region or runtime identity. Older replies with omitted target/region
// fields remain readable, but every supplied or fallback ARN is checked.
func validateRuntimeStatusReport(report runtime.StatusReport, deployment runtime.Deployment, name, target, region, account string) error {
	if target != "" && deployment.Target != "" && target != deployment.Target {
		return fmt.Errorf("the selected target %q is not the recorded target %q", target, deployment.Target)
	}
	if region != "" && deployment.Region != "" && region != deployment.Region {
		return fmt.Errorf("the selected region %q is not the recorded region %q", region, deployment.Region)
	}
	if account != "" && deployment.Account != "" && account != deployment.Account {
		return fmt.Errorf("the selected account %q is not the recorded account %q", account, deployment.Account)
	}
	if deployment.RuntimeArn != "" {
		recordedAccount := deployment.Account
		if recordedAccount == "" {
			recordedAccount = account
		}
		recordedRegion := deployment.Region
		if recordedRegion == "" {
			recordedRegion = region
		}
		if err := runtime.ValidateRuntimeARNIdentity(deployment.RuntimeArn, recordedRegion, recordedAccount, name); err != nil {
			return fmt.Errorf("the recorded runtime ARN is invalid: %v", err)
		}
	}
	if err := runtime.ValidateStatusTarget(report, target, region); err != nil {
		return err
	}
	if deployment.Target != "" && report.Target != "" && deployment.Target != report.Target {
		return fmt.Errorf("the status target %q is not the recorded target %q", report.Target, deployment.Target)
	}
	if deployment.Region != "" && report.Region != "" && deployment.Region != report.Region {
		return fmt.Errorf("the status region %q is not the recorded region %q", report.Region, deployment.Region)
	}
	resource, found := report.Runtime(name)
	if !found {
		return nil
	}
	if resource.Deployed() && resource.Arn == "" {
		return fmt.Errorf("the live deployed runtime resource has no ARN")
	}
	if resource.Arn == "" {
		return nil
	}
	arnRegion := region
	if arnRegion == "" {
		arnRegion = deployment.Region
	}
	if account == "" {
		account = deployment.Account
	}
	if err := runtime.ValidateRuntimeARNIdentity(resource.Arn, arnRegion, account, name); err != nil {
		return err
	}
	if deployment.RuntimeArn != "" && resource.Arn != deployment.RuntimeArn {
		return fmt.Errorf("the status runtime ARN %q is not the recorded ARN %q", resource.Arn, deployment.RuntimeArn)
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

// runtimeStatusFallbackEnv is used only when gateway resolution fails. A full
// inherited environment could contain an unnamed gateway token, so retain just
// the settings needed to locate Node, pnpm and the AWS credential chain.
func runtimeStatusFallbackEnv(env []string) []string {
	allowed := map[string]bool{
		"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "SHELL": true,
		"TERM": true, "LANG": true, "LC_ALL": true, "SYSTEMROOT": true, "COMSPEC": true,
		"PATHEXT": true, "TEMP": true, "TMP": true, "TMPDIR": true,
		"NODE_PATH": true, "NODE_EXTRA_CA_CERTS": true, "NODE_OPTIONS": true,
		"NPM_CONFIG_PREFIX": true, "NPM_CONFIG_CACHE": true, "NPM_CONFIG_USERCONFIG": true, "NPM_CONFIG_GLOBALCONFIG": true,
		"PNPM_HOME": true, "PNPM_CONFIG_CACHE": true, "PNPM_CONFIG_USERCONFIG": true, "PNPM_CONFIG_GLOBALCONFIG": true,
		"HTTP_PROXY": true, "HTTPS_PROXY": true, "ALL_PROXY": true, "NO_PROXY": true,
		"http_proxy": true, "https_proxy": true, "all_proxy": true, "no_proxy": true,
		"AWS_ACCESS_KEY_ID": true, "AWS_SECRET_ACCESS_KEY": true, "AWS_SESSION_TOKEN": true,
		"AWS_REGION": true, "AWS_DEFAULT_REGION": true, "AWS_PROFILE": true, "AWS_DEFAULT_PROFILE": true,
		"AWS_CONFIG_FILE": true, "AWS_SHARED_CREDENTIALS_FILE": true, "AWS_EC2_METADATA_DISABLED": true,
		"AWS_ROLE_ARN": true, "AWS_WEB_IDENTITY_TOKEN_FILE": true,
		"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI": true, "AWS_CONTAINER_CREDENTIALS_FULL_URI": true,
		"AWS_CA_BUNDLE": true, "AWS_ENDPOINT_URL": true,
		"AWS_SDK_LOAD_CONFIG": true, "AWS_SSO_SESSION": true, "AWS_SSO_REGION": true,
		"AWS_SSO_ACCOUNT_ID": true, "AWS_SSO_ROLE_NAME": true, "AWS_SSO_CACHE_DIR": true,
		"AWS_ENDPOINT_URL_S3": true, "AWS_ENDPOINT_URL_SECRETSMANAGER": true,
		"AWS_ENDPOINT_URL_BEDROCK_AGENTCORE": true, "AWS_IGNORE_CONFIGURED_ENDPOINT_URLS": true,
		"AWS_MAX_ATTEMPTS": true, "AWS_RETRY_MODE": true,
	}
	filtered := make([]string, 0, len(env))
	for _, entry := range env {
		name, _, hasValue := strings.Cut(entry, "=")
		if hasValue && allowed[name] {
			filtered = append(filtered, entry)
		}
	}
	return filtered
}

// runtimeStatusSubprocessEnv resolves the gateway credential for the live
// status subprocess. Status deliberately remains useful without a fleet file,
// so resolution is best-effort; a resolvable credential is isolated exactly as
// it is during deploy. If resolution fails, a token variable named by the
// configuration is still removed rather than passed through.
func runtimeStatusSubprocessEnv(fields runtimeFactoryFields) []string {
	return runtimeStatusSubprocessEnvForFleet(fields, fleet.DefaultFile)
}

func runtimeStatusSubprocessEnvForFleet(fields runtimeFactoryFields, fleetPath string) []string {
	if fleetPath == "" {
		fleetPath = fleet.DefaultFile
	}
	_, credential, err := resolveDeployGateway(fleetPath, fields.Gateway, fields.GatewayTokenEnv)
	if err == nil {
		return runtimeSubprocessEnv(credential.tokenEnv, credential.token)
	}
	tokenEnv := fields.GatewayTokenEnv
	if fields.Gateway == "" {
		if cfg, loadErr := fleet.Load(fleetPath); loadErr == nil {
			if gw, ok := cfg.GatewaySection(); ok {
				tokenEnv = gw.TokenEnv
			}
		}
	}
	return runtimeStatusFallbackEnv(runtimeSubprocessEnv(tokenEnv, ""))
}

// readRuntimeStatus asks the AgentCore CLI for live state and decodes it. The
// caller notes the reason and retains the local diagnostics.
func readRuntimeStatus(project string, env []string) (runtime.StatusReport, error) {
	return readRuntimeStatusSelected(project, env, "", "")
}

func readRuntimeStatusSelected(project string, env []string, target, region string) (runtime.StatusReport, error) {
	args := []string{"status"}
	if target != "" {
		args = append(args, "--target", target)
	}
	if region != "" {
		args = append(args, "--region", region)
	}
	args = append(args, "--json")
	out, err := runRuntimeCapture(project, args, env)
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
