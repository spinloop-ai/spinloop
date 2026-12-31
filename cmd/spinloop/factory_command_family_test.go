package main

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/spinloop-ai/spinloop/internal/factory"
	"github.com/spinloop-ai/spinloop/internal/runtime"
	"github.com/spinloop-ai/spinloop/internal/workspace"
)

func writeAgentcoreHostedFiles(t *testing.T, project string) (dir, configPath, itemsPath, workflowsPath string) {
	t.Helper()
	dir, configPath, itemsPath, workflowsPath = writeHostedFactoryFiles(t)
	mustWrite(t, configPath, fmt.Sprintf(`dispatch: agentcore
dispatch-agentcore-project: %s
dispatch-agentcore-runtime: strands
model: org/default
state:
  store: dynamodb
  table: factory-state
  namespace: nightly
  logs-bucket: factory-logs
workspace:
  store: s3
  bucket: factory-workspaces
  prefix: workspaces
`, project))
	return dir, configPath, itemsPath, workflowsPath
}

func preserveFactoryRuntimeDeploy(t *testing.T) {
	t.Helper()
	original := runFactoryRuntimeDeployFn
	t.Cleanup(func() { runFactoryRuntimeDeployFn = original })
}

func TestFactoryBootstrapAgentcoreDryRunNeedsNoRuntimeOrItems(t *testing.T) {
	isolateConfig(t)
	project := filepath.Join(t.TempDir(), "not-created")
	_, configPath, itemsPath, workflowsPath := writeAgentcoreHostedFiles(t, project)
	if err := os.Remove(itemsPath); err != nil {
		t.Fatal(err)
	}
	steps := stubFactoryHostingSeams(t)
	factoryStackDeployedFn = func(context.Context, aws.Config, string) (bool, error) { return false, nil }
	factoryCheckDockerFn = func() error {
		t.Error("AgentCore bootstrap checked for a Fargate supervisor image")
		return nil
	}
	factoryVerifyWorkspaceFn = func(workspace.Store) error {
		t.Error("AgentCore bootstrap wrote a workspace access probe")
		return nil
	}
	controlPlaneReads := 0
	originalOutputs := factoryOutputsFn
	factoryOutputsFn = func(ctx context.Context, cfg aws.Config, stack string) (map[string]string, error) {
		if stack == controlPlaneStackName {
			controlPlaneReads++
		}
		return originalOutputs(ctx, cfg, stack)
	}

	plan := captureStderr(t, func() {
		if err := execCmd(factoryBootstrapCmd(), factoryDeployArgs(configPath, itemsPath, workflowsPath, t.TempDir(), "--dry-run", "--gateway", "https://gateway.example/v1")); err != nil {
			t.Fatal(err)
		}
	})
	for _, want := range []string{"spinloop factory bootstrap", "AgentCore dispatcher", "no custom runtime metadata"} {
		if !strings.Contains(plan, want) {
			t.Errorf("bootstrap plan missing %q:\n%s", want, plan)
		}
	}
	if strings.Contains(plan, "ECS Fargate") {
		t.Errorf("AgentCore bootstrap plan requested Fargate: %s", plan)
	}
	if len(*steps) != 0 || controlPlaneReads != 0 {
		t.Errorf("bootstrap dry-run made changes or read Fargate VPC outputs: steps=%v vpcReads=%d", *steps, controlPlaneReads)
	}
}

func TestFactoryDeployAgentcoreRequiresBootstrapBeforeRuntime(t *testing.T) {
	isolateConfig(t)
	project := runtimeProject(t)
	_, configPath, itemsPath, workflowsPath := writeAgentcoreHostedFiles(t, project)
	steps := stubFactoryHostingSeams(t)
	factoryStackDeployedFn = func(context.Context, aws.Config, string) (bool, error) { return false, nil }
	preserveFactoryRuntimeDeploy(t)
	runFactoryRuntimeDeployFn = func(runtimeDeployFlags) error {
		t.Error("runtime deployment ran before bootstrap")
		return nil
	}
	err := execCmd(factoryDeployCmd(), factoryDeployArgs(configPath, itemsPath, workflowsPath, t.TempDir(), "--dry-run", "--gateway", "https://gateway.example/v1"))
	if err == nil || !strings.Contains(err.Error(), "factory bootstrap") {
		t.Fatalf("missing bootstrap error = %v", err)
	}
	if len(*steps) != 0 {
		t.Fatalf("missing bootstrap ran CDK commands: %v", *steps)
	}
}

func TestFactoryDeployAgentcoreOrdersRuntimeAndStagesMetadata(t *testing.T) {
	isolateConfig(t)
	project := runtimeProject(t)
	_, configPath, itemsPath, workflowsPath := writeAgentcoreHostedFiles(t, project)
	steps := stubFactoryHostingSeams(t)
	clearCalls := 0
	factoryClearAgentcoreDrainFn = func(_ context.Context, _ aws.Config, table, namespace string) error {
		clearCalls++
		if table != "factory-state" || namespace != "nightly" {
			t.Errorf("wrong drain-marker identity: table=%q namespace=%q", table, namespace)
		}
		return nil
	}
	stubRuntimeSeams(t)
	t.Setenv("OPENAI_API_KEY", "gateway-token-secret")
	factoryCheckDockerFn = func() error {
		t.Error("AgentCore deploy checked for a Fargate supervisor image")
		return nil
	}
	originalOutputs := factoryOutputsFn
	factoryOutputsFn = func(ctx context.Context, cfg aws.Config, stack string) (map[string]string, error) {
		if stack == controlPlaneStackName {
			t.Error("AgentCore deploy read control-plane VPC outputs")
			return nil, nil
		}
		return originalOutputs(ctx, cfg, stack)
	}

	preserveFactoryRuntimeDeploy(t)
	originalRuntimeDeploy := runFactoryRuntimeDeployFn
	var order []string
	runFactoryRuntimeDeployFn = func(f runtimeDeployFlags) error {
		order = append(order, "runtime")
		if f.factoryAPIURL != "https://factory.lambda-url.us-east-1.on.aws" {
			t.Errorf("runtime factory API URL = %q, want bootstrapped Function URL", f.factoryAPIURL)
		}
		return originalRuntimeDeploy(f)
	}
	originalRun := factoryRunStepFn
	factoryRunStepFn = func(ctx context.Context, name string, argv []string, workDir string, env []string) error {
		if name == "deploy:factory" {
			for _, arg := range argv {
				if !strings.HasPrefix(arg, factoryAssetContext+"=") {
					continue
				}
				zipPath := strings.TrimPrefix(arg, factoryAssetContext+"=")
				r, err := zip.OpenReader(zipPath)
				if err != nil {
					t.Errorf("opening staged factory ZIP: %v", err)
					continue
				}
				for _, file := range r.File {
					if file.Name != "config/agentcore/spinloop-runtime.json" {
						continue
					}
					rc, err := file.Open()
					if err != nil {
						t.Errorf("opening staged runtime metadata: %v", err)
						continue
					}
					body, err := io.ReadAll(rc)
					rc.Close()
					if err != nil {
						t.Errorf("reading staged runtime metadata: %v", err)
					}
					if strings.Contains(string(body), "gateway-token-secret") {
						t.Error("gateway credential appeared in staged runtime metadata")
					}
					order = append(order, "metadata")
				}
				r.Close()
			}
			order = append(order, "cdk")
		}
		return originalRun(ctx, name, argv, workDir, env)
	}

	var stdout string
	var err error
	captureStderr(t, func() {
		stdout = captureStdout(t, func() {
			err = execCmd(factoryDeployCmd(), factoryDeployArgs(configPath, itemsPath, workflowsPath, t.TempDir(), "--yes", "--gateway", "https://gateway.example/v1"))
		})
	})
	if err != nil {
		t.Fatalf("AgentCore factory deploy: %v", err)
	}
	if clearCalls != 1 {
		t.Fatalf("successful AgentCore deploy released the drain marker %d times, want one", clearCalls)
	}
	if strings.Join(order, ",") != "runtime,metadata,cdk" {
		t.Errorf("deployment order = %v, want runtime then metadata then CDK", order)
	}
	var deployArgs string
	for _, step := range *steps {
		if strings.Contains(strings.Join(step.argv, " "), "deploy:factory") {
			deployArgs = strings.Join(step.argv, " ")
		}
	}
	for _, want := range []string{
		"factoryDispatch=agentcore",
		"factoryRuntimeArn=arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc",
		"factoryRuntimeQualifier=DEFAULT",
		"factoryRuntimeRegion=us-east-1",
		"factoryRuntimeTarget=default",
		"factoryApiSecretArn=arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop/runtime/strands/factory-api-abc123",
		"factoryApiUrl=https://factory.lambda-url.us-east-1.on.aws",
	} {
		if !strings.Contains(deployArgs, want) {
			t.Errorf("CDK arguments missing %q:\n%s", want, deployArgs)
		}
	}
	for _, forbidden := range []string{"factorySupervisorAsset", "factoryVpcId", "factoryRuntimeEnvironmentSecretArn", "gateway-token-secret"} {
		if strings.Contains(deployArgs, forbidden) {
			t.Errorf("AgentCore CDK arguments contain %q: %s", forbidden, deployArgs)
		}
	}
	if strings.Contains(stdout, "gateway-token-secret") {
		t.Error("gateway credential appeared in deploy output")
	}
}

func TestFactoryDeployRuntimeFailurePreservesBootstrapAndMetadata(t *testing.T) {
	isolateConfig(t)
	project := statusProject(t)
	deployment, err := runtime.ReadDeployment(project)
	if err != nil {
		t.Fatal(err)
	}
	deployment.FactoryAPIURL = "https://factory.lambda-url.us-east-1.on.aws/"
	deployment.FactoryAPISecretArn = "arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop/runtime/strands/factory-api-abc123"
	deployment.ScaffoldContractVersion = runtime.ScaffoldContractVersion
	if err := runtime.WriteDeployment(project, deployment); err != nil {
		t.Fatal(err)
	}
	_, configPath, itemsPath, workflowsPath := writeAgentcoreHostedFiles(t, project)
	steps := stubFactoryHostingSeams(t)
	clearCalls := 0
	factoryClearAgentcoreDrainFn = func(context.Context, aws.Config, string, string) error {
		clearCalls++
		return nil
	}
	t.Setenv("OPENAI_API_KEY", "gateway-token-secret")
	before, err := os.ReadFile(runtime.MetadataPath(project))
	if err != nil {
		t.Fatal(err)
	}
	preserveFactoryRuntimeDeploy(t)
	runFactoryRuntimeDeployFn = func(runtimeDeployFlags) error { return errors.New("runtime failed") }
	factoryCheckDockerFn = func() error {
		t.Error("AgentCore deploy checked for a Fargate supervisor image")
		return nil
	}
	factoryVerifyWorkspaceFn = func(workspace.Store) error {
		t.Error("workspace probe ran after runtime deployment failed")
		return nil
	}
	err = execCmd(factoryDeployCmd(), factoryDeployArgs(configPath, itemsPath, workflowsPath, t.TempDir(), "--yes", "--gateway", "https://gateway.example/v1"))
	if err == nil || !strings.Contains(err.Error(), "runtime failed") {
		t.Fatalf("runtime failure error = %v", err)
	}
	after, readErr := os.ReadFile(runtime.MetadataPath(project))
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(before) != string(after) {
		t.Error("runtime failure changed the last good metadata")
	}
	if len(*steps) != 0 {
		t.Errorf("runtime failure reached CDK: %v", *steps)
	}
	if clearCalls != 0 {
		t.Errorf("failed AgentCore deploy released the drain marker %d times", clearCalls)
	}
}

func TestFactoryStatusCombinesRuntimeAndRedactsCredentials(t *testing.T) {
	isolateConfig(t)
	project := statusProject(t)
	_, configPath, itemsPath, _ := writeAgentcoreHostedFiles(t, project)
	stubFactoryHostingSeams(t)
	stubRuntimeStatusRead(t, statusDocument("deployed"), nil)
	t.Setenv(factory.TokenEnvVar, "status-api-token-secret")
	t.Setenv("OPENAI_API_KEY", "status-gateway-token-secret")
	t.Chdir(t.TempDir())
	var stdout, stderr string
	var err error
	stderr = captureStderr(t, func() {
		stdout = captureStdout(t, func() {
			err = execCmd(factoryStatusCmd(), []string{"--factory-config", configPath, "--items", itemsPath, "--region", "us-east-1", "--verbose"})
		})
	})
	if err != nil {
		t.Fatalf("combined factory status: %v", err)
	}
	for _, want := range []string{"https://factory.lambda-url.us-east-1.on.aws/", "custom runtime:", "project:     " + project, "runtime:     strands", "state:       deployed", "arn:         arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc", "model:       qwen3.6-27b", "endpoint:    https://gw.lambda-url.us-east-1.on.aws/v1"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("combined status missing %q:\n%s", want, stdout)
		}
	}
	for _, secret := range []string{"status-api-token-secret", "status-gateway-token-secret"} {
		if strings.Contains(stdout, secret) || strings.Contains(stderr, secret) {
			t.Errorf("status printed credential %q", secret)
		}
	}
}

func TestFactoryStatusHostedFailureStillPrintsLocalRuntimeFacts(t *testing.T) {
	isolateConfig(t)
	project := statusProject(t)
	_, configPath, itemsPath, _ := writeAgentcoreHostedFiles(t, project)
	stubFactoryHostingSeams(t)
	originalHostedStatus := runFactoryHostedStatusFn
	runFactoryHostedStatusFn = func(factoryStatusOptions) error { return errors.New("hosted unavailable") }
	t.Cleanup(func() { runFactoryHostedStatusFn = originalHostedStatus })
	stubRuntimeStatusRead(t, "", errors.New("live unavailable"))
	t.Chdir(t.TempDir())
	var stdout, stderr string
	var err error
	stderr = captureStderr(t, func() {
		stdout = captureStdout(t, func() {
			err = execCmd(factoryStatusCmd(), []string{"--factory-config", configPath, "--items", itemsPath, "--region", "us-east-1"})
		})
	})
	if err == nil || !strings.Contains(err.Error(), "hosted unavailable") {
		t.Fatalf("hosted status error = %v, want the hosted failure after local fallback", err)
	}
	for _, want := range []string{"custom runtime:", "project:     " + project, "runtime:     strands", "state:       deployed", "arn:         arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("local runtime facts missing %q:\n%s", want, stdout)
		}
	}
	if !strings.Contains(stderr, "hosted factory diagnostics were not read") || !strings.Contains(stderr, "the deployment state was not read") {
		t.Errorf("status did not note both live-read failures:\n%s", stderr)
	}
}

func TestFactoryBareCommandRemainsForegroundRunner(t *testing.T) {
	isolateConfig(t)
	t.Chdir(t.TempDir())
	t.Setenv("SPINLOOP_FLEET", filepath.Join(t.TempDir(), "missing-fleet.yaml"))
	out, err := rootExec(t, "factory")
	if err == nil {
		t.Fatalf("bare factory displayed help instead of entering the foreground runner: %s", out)
	}
	if strings.Contains(out, "Available Commands") || strings.Contains(err.Error(), "Usage:") {
		t.Fatalf("bare factory fell back to command-family help: output=%q error=%v", out, err)
	}
	if !strings.Contains(err.Error(), "no gateway named") {
		t.Fatalf("bare factory did not reach foreground gateway validation: %v", err)
	}
}

func TestFactoryCommandFamilyRegistration(t *testing.T) {
	parent := factoryCmd()
	want := map[string]bool{"init": true, "bootstrap": true, "deploy": true, "status": true, "destroy": true}
	for _, cmd := range parent.Commands() {
		delete(want, cmd.Name())
	}
	if len(want) != 0 {
		t.Errorf("factory command family is missing %v", want)
	}
	for _, cmd := range newRootCmd().Commands() {
		if cmd.Name() == "runtime" {
			t.Error("top-level runtime command is still registered")
		}
	}
}

func TestFactoryDeployMissingProjectSuggestsFactoryInit(t *testing.T) {
	isolateConfig(t)
	t.Chdir(t.TempDir())
	err := execCmd(factoryDeployCmd(), []string{"--dispatch", "agentcore", "--project", "missingproject", "--dry-run"})
	if err == nil || !strings.Contains(err.Error(), "spinloop factory init missingproject") {
		t.Fatalf("missing project hint = %v", err)
	}
	if err := os.MkdirAll("incomplete", 0o755); err != nil {
		t.Fatal(err)
	}
	err = execCmd(factoryDeployCmd(), []string{"--dispatch", "agentcore", "--project", "incomplete", "--dry-run"})
	if err == nil || !strings.Contains(err.Error(), "spinloop factory init incomplete") {
		t.Fatalf("missing project marker hint = %v", err)
	}
}

func TestFactoryBootstrapAgentcorePrintsFunctionURLWithoutRuntime(t *testing.T) {
	isolateConfig(t)
	t.Setenv("OPENAI_API_KEY", "gateway-token-secret")
	project := filepath.Join(t.TempDir(), "not-created")
	_, configPath, itemsPath, workflowsPath := writeAgentcoreHostedFiles(t, project)
	steps := stubFactoryHostingSeams(t)
	clearCalls := 0
	factoryClearAgentcoreDrainFn = func(context.Context, aws.Config, string, string) error {
		clearCalls++
		return nil
	}
	factoryStackDeployedFn = func(context.Context, aws.Config, string) (bool, error) { return false, nil }
	preserveFactoryRuntimeDeploy(t)
	runFactoryRuntimeDeployFn = func(runtimeDeployFlags) error {
		t.Error("bootstrap invoked the custom runtime deployment")
		return nil
	}
	factoryCheckDockerFn = func() error {
		t.Error("AgentCore bootstrap checked for a Fargate supervisor image")
		return nil
	}
	controlPlaneReads := 0
	originalOutputs := factoryOutputsFn
	factoryOutputsFn = func(ctx context.Context, cfg aws.Config, stack string) (map[string]string, error) {
		if stack == controlPlaneStackName {
			controlPlaneReads++
		}
		return originalOutputs(ctx, cfg, stack)
	}
	var stdout string
	var err error
	captureStderr(t, func() {
		stdout = captureStdout(t, func() {
			err = execCmd(factoryBootstrapCmd(), factoryDeployArgs(configPath, itemsPath, workflowsPath, t.TempDir(), "--yes", "--gateway", "https://gateway.example/v1"))
		})
	})
	if err != nil {
		t.Fatalf("AgentCore bootstrap: %v", err)
	}
	if !strings.Contains(stdout, "infrastructure is bootstrapped") || !strings.Contains(stdout, "Function URL: https://factory.lambda-url.us-east-1.on.aws/") {
		t.Errorf("bootstrap output missing Function URL:\n%s", stdout)
	}
	if controlPlaneReads != 0 {
		t.Errorf("AgentCore bootstrap read Fargate VPC outputs %d times", controlPlaneReads)
	}
	if clearCalls != 0 {
		t.Errorf("infrastructure-only bootstrap released the drain marker %d times", clearCalls)
	}
	var deployArgs string
	for _, step := range *steps {
		if strings.Contains(strings.Join(step.argv, " "), "deploy:factory") {
			deployArgs = strings.Join(step.argv, " ")
		}
	}
	if !strings.Contains(deployArgs, "factoryDispatch=agentcore") {
		t.Errorf("bootstrap did not select AgentCore dispatch: %s", deployArgs)
	}
	for _, forbidden := range []string{"factoryRuntimeArn", "factorySupervisorAsset", "factoryVpcId"} {
		if strings.Contains(deployArgs, forbidden) {
			t.Errorf("bootstrap supplied runtime/Fargate context %q: %s", forbidden, deployArgs)
		}
	}
}

func TestFactoryBootstrapWithoutRuntimeDoesNotRequireExistingFunctionURL(t *testing.T) {
	for _, tc := range []struct {
		name string
		url  string
	}{
		{name: "missing"},
		{name: "malformed", url: "not a URL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateConfig(t)
			project := filepath.Join(t.TempDir(), "not-created")
			_, configPath, itemsPath, workflowsPath := writeAgentcoreHostedFiles(t, project)
			steps := stubFactoryHostingSeams(t)
			factoryStackDeployedFn = func(context.Context, aws.Config, string) (bool, error) { return true, nil }
			factoryOutputsFn = func(_ context.Context, _ aws.Config, stack string) (map[string]string, error) {
				if stack != factoryStackName {
					return nil, nil
				}
				outputs := map[string]string{
					"FactoryTable":     "factory-state",
					"FactoryNamespace": "nightly",
					"FactoryLogBucket": "factory-logs",
				}
				if tc.url != "" {
					outputs["FactoryUrl"] = tc.url
				}
				return outputs, nil
			}

			var err error
			captureStderr(t, func() {
				err = execCmd(factoryBootstrapCmd(), factoryDeployArgs(configPath, itemsPath, workflowsPath, t.TempDir(), "--dry-run", "--gateway", "https://gateway.example/v1"))
			})
			if err != nil {
				t.Fatalf("infrastructure-only bootstrap required a runtime Function URL: %v", err)
			}
			if len(*steps) != 0 {
				t.Fatalf("dry-run bootstrap ran commands: %v", *steps)
			}
		})
	}
}

func TestFactoryAPIFunctionSelectionIgnoresDispatcher(t *testing.T) {
	api := factoryStackName + "-FactoryApiFn-api123"
	dispatcher := factoryStackName + "-FactoryAgentCoreDispatcherFn-dispatcher123"
	if got := factoryAPIFunctionName([]string{dispatcher, api}); got != api {
		t.Fatalf("API selection = %q, want %q", got, api)
	}
	if got := factoryAPIFunctionName([]string{dispatcher}); got != "" {
		t.Fatalf("dispatcher-only selection = %q, want no API", got)
	}
}

func writeBootstrapRuntimeRecord(t *testing.T, project string) {
	t.Helper()
	deployment, err := runtime.ReadDeployment(project)
	if err != nil {
		t.Fatal(err)
	}
	deployment.FactoryAPIURL = "https://factory.lambda-url.us-east-1.on.aws/"
	deployment.FactoryAPISecretArn = "arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop/runtime/strands/factory-api-abc123"
	deployment.ScaffoldContractVersion = runtime.ScaffoldContractVersion
	deployment.Endpoint = "https://gw.lambda-url.us-east-1.on.aws/v1"
	deployment.Workspace.Bucket = "factory-workspaces"
	deployment.Workspace.Prefix = "workspaces"
	deployment.Workspace.LogsBucket = "factory-logs"
	deployment.Workspace.LogsPrefix = "logs"
	if err := runtime.WriteDeployment(project, deployment); err != nil {
		t.Fatal(err)
	}
}

func TestFactoryBootstrapAfterDeployPreservesRuntimeMetadata(t *testing.T) {
	isolateConfig(t)
	project := statusProject(t)
	writeBootstrapRuntimeRecord(t, project)
	_, configPath, itemsPath, workflowsPath := writeAgentcoreHostedFiles(t, project)
	steps := stubFactoryHostingSeams(t)
	t.Setenv("OPENAI_API_KEY", "gateway-token-secret")
	preserveFactoryRuntimeDeploy(t)
	runFactoryRuntimeDeployFn = func(runtimeDeployFlags) error {
		t.Error("bootstrap invoked runtime deployment instead of preserving the record")
		return nil
	}
	factoryCheckDockerFn = func() error {
		t.Error("bootstrap checked for a Fargate supervisor image")
		return nil
	}
	metadataStaged := false
	originalRun := factoryRunStepFn
	factoryRunStepFn = func(ctx context.Context, name string, argv []string, workDir string, env []string) error {
		if name == "deploy:factory" {
			for _, arg := range argv {
				if !strings.HasPrefix(arg, factoryAssetContext+"=") {
					continue
				}
				r, err := zip.OpenReader(strings.TrimPrefix(arg, factoryAssetContext+"="))
				if err != nil {
					t.Errorf("opening bootstrap ZIP: %v", err)
					continue
				}
				for _, file := range r.File {
					if file.Name == "config/agentcore/spinloop-runtime.json" {
						metadataStaged = true
					}
				}
				r.Close()
			}
		}
		return originalRun(ctx, name, argv, workDir, env)
	}
	var err error
	captureStderr(t, func() {
		captureStdout(t, func() {
			err = execCmd(factoryBootstrapCmd(), factoryDeployArgs(configPath, itemsPath, workflowsPath, t.TempDir(), "--yes", "--gateway", "https://gw.lambda-url.us-east-1.on.aws/v1"))
		})
	})
	if err != nil {
		t.Fatalf("bootstrap after deploy: %v", err)
	}
	if !metadataStaged {
		t.Error("bootstrap did not stage the existing runtime metadata")
	}
	var deployArgs string
	for _, step := range *steps {
		if strings.Contains(strings.Join(step.argv, " "), "deploy:factory") {
			deployArgs = strings.Join(step.argv, " ")
		}
	}
	for _, want := range []string{"factoryDispatch=agentcore", "factoryRuntimeArn=", "factoryRuntimeQualifier=DEFAULT", "factoryRuntimeRegion=us-east-1", "factoryRuntimeTarget=default", "factoryApiSecretArn=", "factoryApiUrl=https://factory.lambda-url.us-east-1.on.aws"} {
		if !strings.Contains(deployArgs, want) {
			t.Errorf("bootstrap CDK arguments missing %q:\n%s", want, deployArgs)
		}
	}
}

func TestFactoryBootstrapRejectsConflictingRuntimeRecord(t *testing.T) {
	isolateConfig(t)
	project := statusProject(t)
	writeBootstrapRuntimeRecord(t, project)
	deployment, err := runtime.ReadDeployment(project)
	if err != nil {
		t.Fatal(err)
	}
	deployment.FactoryAPIURL = "https://different-factory.example"
	if err := runtime.WriteDeployment(project, deployment); err != nil {
		t.Fatal(err)
	}
	_, configPath, itemsPath, workflowsPath := writeAgentcoreHostedFiles(t, project)
	steps := stubFactoryHostingSeams(t)
	t.Setenv("OPENAI_API_KEY", "gateway-token-secret")
	err = execCmd(factoryBootstrapCmd(), factoryDeployArgs(configPath, itemsPath, workflowsPath, t.TempDir(), "--dry-run", "--gateway", "https://gw.lambda-url.us-east-1.on.aws/v1"))
	if err == nil || !strings.Contains(err.Error(), "factory API URL") {
		t.Fatalf("conflicting runtime record error = %v", err)
	}
	if len(*steps) != 0 {
		t.Errorf("conflicting record reached CDK: %v", *steps)
	}
}
