package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	awsarn "github.com/aws/aws-sdk-go-v2/aws/arn"
	"github.com/spinloop-ai/spinloop/internal/factory"
	"github.com/spinloop-ai/spinloop/internal/runtime"
)

// validateFactoryProjectHint preserves the named-project init guidance at the
// factory deploy boundary. It does not create a project or require the rest of
// the hosted configuration before reporting a missing project scaffold.
func validateFactoryProjectHint(opts factoryDeployOptions) error {
	project := opts.Project
	if opts.DispatchProject != "" {
		project = opts.DispatchProject
	}
	dispatch := opts.Dispatch
	if dispatch == "" || project == "" {
		hc, err := factory.LoadFactoryConfig(opts.ConfigPath, opts.ItemsPath)
		if err == nil {
			if dispatch == "" {
				dispatch = hc.Dispatch
			}
			if project == "" {
				project = hc.DispatchAgentcoreProject
			}
		}
	}
	if dispatch != "agentcore" || project == "" {
		return nil
	}
	if _, err := os.Stat(project); err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("the AgentCore project %q is missing — run `%s` first", project, runtimeInitProjectHint(project))
		}
		return err
	}
	if err := runtime.ValidateRuntimeProject(project); err != nil && strings.Contains(err.Error(), "has no agentcore/agentcore.json") {
		return fmt.Errorf("%v; run `%s` to create it", err, runtimeInitProjectHint(project))
	}
	return nil
}

// factoryRuntimeDeployFlags translates the hosted deploy flags into the existing
// custom-runtime deployment input. Explicit project/name and token-variable
// spellings must not silently select two different runtimes or credentials.
func factoryRuntimeDeployFlagsForHosting(opts factoryDeployOptions, in factoryHostingInput, gatewayURL, gatewayTokenEnv, gatewayToken, factoryAPIURL string) (runtimeDeployFlags, error) {
	project := opts.Project
	if opts.DispatchProject != "" {
		if project != "" && project != opts.DispatchProject {
			return runtimeDeployFlags{}, fmt.Errorf("--project and --dispatch-agentcore-project name different AgentCore projects")
		}
		project = opts.DispatchProject
	}
	name := opts.Name
	if opts.DispatchRuntime != "" {
		if name != "" && name != opts.DispatchRuntime {
			return runtimeDeployFlags{}, fmt.Errorf("--name and --dispatch-agentcore-runtime name different custom runtimes")
		}
		name = opts.DispatchRuntime
	}
	tokenEnv := opts.TokenEnv
	if opts.GatewayTokenEnv != "" {
		if tokenEnv != "" && tokenEnv != opts.GatewayTokenEnv {
			return runtimeDeployFlags{}, fmt.Errorf("--token-env and --gateway-token-env name different environment variables")
		}
		tokenEnv = opts.GatewayTokenEnv
	}
	if tokenEnv == "" {
		tokenEnv = gatewayTokenEnv
	}
	return runtimeDeployFlags{
		factoryConfig:            in.ConfigPath,
		ref:                      opts.Ref,
		project:                  project,
		name:                     name,
		fleet:                    opts.FleetPath,
		gateway:                  gatewayURL,
		gatewayTokenEnv:          tokenEnv,
		region:                   opts.Region,
		target:                   opts.Target,
		model:                    opts.Model,
		prompt:                   opts.Prompt,
		promptSet:                opts.PromptSet,
		factoryAPIURL:            factoryAPIURL,
		maxIterations:            opts.MaxIterations,
		maxTokens:                opts.MaxTokens,
		timeoutSeconds:           opts.TimeoutSeconds,
		gatewayToken:             gatewayToken,
		allowMissingGatewayToken: opts.DryRun,
	}, nil
}

// validateFactoryRuntimeDeploy performs the existing local validation without
// provisioning. In particular, a missing project retains PR #384's hint to run
// `spinloop factory init <project-name>`.
func validateFactoryRuntimeDeploy(f runtimeDeployFlags) error {
	_, _, err := resolveRuntimeDeploy(f)
	return err
}

// runFactoryAgentcoreRuntimePhase runs the existing custom Runtime V2 flow and
// then reads only its sanitized deployment record. The record is the single
// source for both the staged ZIP metadata and the CDK dispatcher context.
func runFactoryAgentcoreRuntimePhase(f runtimeDeployFlags) (runtime.Deployment, string, error) {
	if err := runFactoryRuntimeDeployFn(f); err != nil {
		return runtime.Deployment{}, "", fmt.Errorf("deploying the custom AgentCore runtime after factory bootstrap: %w", err)
	}
	hc, _, err := loadRuntimeFactoryConfig(f.factoryConfig)
	if err != nil {
		return runtime.Deployment{}, "", err
	}
	project := f.project
	if project == "" {
		project = hc.DispatchAgentcoreProject
	}
	if project == "" {
		return runtime.Deployment{}, "", fmt.Errorf("the custom runtime deployment has no project metadata path")
	}
	deployment, err := runtime.ReadDeployment(project)
	if err != nil {
		return runtime.Deployment{}, "", fmt.Errorf("reading the deployed custom runtime metadata: %w", err)
	}
	deployment = runtime.NormalizeDeploymentIdentity(deployment)
	if deployment.State != runtime.DeployedState {
		return runtime.Deployment{}, "", fmt.Errorf("the custom runtime deployment state is %q, not deployed", deployment.State)
	}
	if err := runtime.ValidateDeploymentIdentity(deployment); err != nil {
		return runtime.Deployment{}, "", fmt.Errorf("the deployed custom runtime metadata is invalid: %w", err)
	}
	if err := runtime.ValidateScaffoldContractVersion(deployment.ScaffoldContractVersion); err != nil {
		return runtime.Deployment{}, "", err
	}
	if deployment.FactoryAPIURL == "" || deployment.FactoryAPISecretArn == "" {
		return runtime.Deployment{}, "", fmt.Errorf("the deployed custom runtime metadata lacks its factory API URL or secret reference")
	}
	if normalized, err := agentcoreFactoryAPIURL(deployment.FactoryAPIURL, ""); err != nil {
		return runtime.Deployment{}, "", err
	} else if normalized != strings.TrimRight(f.factoryAPIURL, "/") {
		return runtime.Deployment{}, "", fmt.Errorf("the deployed custom runtime records factory API URL %q, not the bootstrapped Function URL %q", normalized, f.factoryAPIURL)
	}
	if err := runtime.ValidateRuntimeARNIdentity(deployment.RuntimeArn, deployment.Region, deployment.Account, deployment.Runtime); err != nil {
		return runtime.Deployment{}, "", fmt.Errorf("the deployed custom runtime ARN is invalid: %w", err)
	}
	if err := runtime.ValidateSecretARN(deployment.FactoryAPISecretArn, deployment.Region, deployment.Account, deployment.Runtime, "factory-api"); err != nil {
		return runtime.Deployment{}, "", fmt.Errorf("the deployed factory API secret reference is invalid: %w", err)
	}
	metadataPath := runtime.MetadataPath(project)
	info, err := os.Lstat(metadataPath)
	if err != nil {
		return runtime.Deployment{}, "", fmt.Errorf("reading the deployed custom runtime metadata file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return runtime.Deployment{}, "", fmt.Errorf("refusing to stage %s: runtime metadata must be a regular file", filepath.Base(metadataPath))
	}
	return deployment, metadataPath, nil
}

// factoryExistingRuntimeDeployment finds and validates a runtime record during
// infrastructure-only bootstrap. A missing record is not an error; an existing
// record must remain usable with the bootstrapped API and current identity.
func factoryExistingRuntimeDeployment(opts factoryDeployOptions, in factoryHostingInput, gatewayURL, gatewayTokenEnv, gatewayToken, bootstrappedURL string) (runtime.Deployment, string, bool, error) {
	hc, fields, err := loadRuntimeFactoryConfig(in.ConfigPath)
	if err != nil {
		return runtime.Deployment{}, "", false, err
	}
	project := opts.Project
	if opts.DispatchProject != "" {
		if project != "" && project != opts.DispatchProject {
			return runtime.Deployment{}, "", false, fmt.Errorf("--project and --dispatch-agentcore-project name different AgentCore projects")
		}
		project = opts.DispatchProject
	}
	if project == "" {
		project = hc.DispatchAgentcoreProject
	}
	if project == "" {
		return runtime.Deployment{}, "", false, nil
	}
	metadataPath, found, err := factoryRuntimeMetadataSource(project)
	if err != nil {
		return runtime.Deployment{}, "", found, err
	}
	if !found {
		return runtime.Deployment{}, "", false, nil
	}
	deployment, err := runtime.ReadDeployment(project)
	if os.IsNotExist(err) {
		return runtime.Deployment{}, "", false, nil
	}
	if err != nil {
		return runtime.Deployment{}, "", true, fmt.Errorf("reading the existing custom runtime deployment for bootstrap: %w", err)
	}
	deployment = runtime.NormalizeDeploymentIdentity(deployment)
	name := opts.Name
	if opts.DispatchRuntime != "" {
		if name != "" && name != opts.DispatchRuntime {
			return runtime.Deployment{}, "", true, fmt.Errorf("--name and --dispatch-agentcore-runtime name different custom runtimes")
		}
		name = opts.DispatchRuntime
	}
	if name == "" {
		name = fields.Runtime
	}
	if name == "" {
		name = deployment.Runtime
	}
	if deployment.Runtime != name {
		return runtime.Deployment{}, "", true, fmt.Errorf("the existing custom runtime deployment names runtime %q, not %q", deployment.Runtime, name)
	}
	if deployment.Project != "" && deployment.Project != project {
		return runtime.Deployment{}, "", true, fmt.Errorf("the existing custom runtime deployment names project %q, not %q", deployment.Project, project)
	}
	if deployment.State != runtime.DeployedState {
		return runtime.Deployment{}, "", true, fmt.Errorf("the existing custom runtime deployment state is %q, not deployed", deployment.State)
	}
	if err := runtime.ValidateDeploymentIdentity(deployment); err != nil {
		return runtime.Deployment{}, "", true, fmt.Errorf("the existing custom runtime deployment is invalid: %w", err)
	}
	if err := runtime.ValidateScaffoldContractVersion(deployment.ScaffoldContractVersion); err != nil {
		return runtime.Deployment{}, "", true, err
	}
	if deployment.FactoryAPIURL == "" || deployment.FactoryAPISecretArn == "" {
		return runtime.Deployment{}, "", true, fmt.Errorf("the existing custom runtime deployment lacks its factory API URL or secret reference")
	}
	if bootstrappedURL == "" {
		return runtime.Deployment{}, "", true, fmt.Errorf("the existing custom runtime deployment cannot be verified without the bootstrapped Function URL — run `spinloop factory bootstrap` first")
	}
	recordedURL, err := agentcoreFactoryAPIURL(deployment.FactoryAPIURL, "")
	if err != nil {
		return runtime.Deployment{}, "", true, err
	}
	bootstrappedURL, err = agentcoreFactoryAPIURL(bootstrappedURL, "")
	if err != nil {
		return runtime.Deployment{}, "", true, fmt.Errorf("the bootstrapped Function URL is invalid: %w", err)
	}
	if recordedURL != bootstrappedURL {
		return runtime.Deployment{}, "", true, fmt.Errorf("the existing custom runtime deployment uses factory API URL %q, not the bootstrapped Function URL %q; use a new runtime name or project for migration", recordedURL, bootstrappedURL)
	}
	if err := runtime.ValidateRuntimeARNIdentity(deployment.RuntimeArn, deployment.Region, deployment.Account, deployment.Runtime); err != nil {
		return runtime.Deployment{}, "", true, fmt.Errorf("the existing custom runtime ARN is invalid: %w", err)
	}
	if err := runtime.ValidateSecretARN(deployment.FactoryAPISecretArn, deployment.Region, deployment.Account, deployment.Runtime, "factory-api"); err != nil {
		return runtime.Deployment{}, "", true, fmt.Errorf("the existing factory API secret reference is invalid: %w", err)
	}
	flags, err := factoryRuntimeDeployFlagsForHosting(opts, in, gatewayURL, gatewayTokenEnv, gatewayToken, bootstrappedURL)
	if err != nil {
		return runtime.Deployment{}, "", true, err
	}
	if flags.project == "" {
		flags.project = project
	}
	if flags.name == "" {
		flags.name = name
	}
	// Bootstrap only validates the recorded identity; it does not rotate the
	// gateway secret. The later runtime deploy performs the strict credential
	// check and may inherit the recorded endpoint through resolveRuntimeDeploy.
	flags.allowMissingGatewayToken = true
	resolved, _, err := resolveRuntimeDeploy(flags)
	if err != nil {
		return runtime.Deployment{}, "", true, fmt.Errorf("validating the existing custom runtime deployment for bootstrap: %w", err)
	}
	if resolved.Account == "" {
		resolved.Account = deployment.Account
	}
	if resolved.Account == "" && deployment.RuntimeArn != "" {
		if parsed, parseErr := awsarn.Parse(deployment.RuntimeArn); parseErr == nil {
			resolved.Account = parsed.AccountID
		}
	}
	if err := validateRuntimeRedeploy(&deployment, resolved); err != nil {
		return runtime.Deployment{}, "", true, fmt.Errorf("the existing custom runtime deployment cannot be preserved during bootstrap: %w", err)
	}
	return deployment, metadataPath, true, nil
}

// factoryRuntimeQualifier maps the recorded AgentCore target to the qualifier
// used by the dispatcher. The default target is DEFAULT; a named target remains
// explicit rather than silently falling back to DEFAULT.
func factoryRuntimeQualifier(target string) string {
	if target == "" || strings.EqualFold(target, "default") {
		return "DEFAULT"
	}
	return target
}
