package main

import (
	"archive/zip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/spinloop-ai/spinloop/internal/cloud"
	"github.com/spinloop-ai/spinloop/internal/factory"
	"github.com/spinloop-ai/spinloop/internal/workspace"
)

// stubFactoryHostingSeams replaces every AWS, build, download and run seam
// used by the hosted factory commands. The shared wrappers delegate to the
// existing gateway seams, so replacing either layer remains hermetic.
func stubFactoryHostingSeams(t *testing.T) *[]recordedStep {
	t.Helper()
	var steps []recordedStep
	origRun := factoryRunStepFn
	origDownload := factoryDownloadFn
	origAccount := factoryAccountFn
	origStack := factoryStackDeployedFn
	origPreflight := factoryPreflightFn
	origOutputs := factoryOutputsFn
	origStackInfo := factoryStackInfoFn
	origDownloadBinary := factoryDownloadBinaryFn
	origBuildBinary := factoryBuildBinaryFn
	origCreds := factoryLoadCredsFn
	origFunction := factoryFunctionInfoFn
	origInspectTable := factoryInspectTableFn
	origInspectBucket := factoryInspectBucketFn
	origValidateAdoption := factoryValidateAdoptionFn
	origVerifyWorkspace := factoryVerifyWorkspaceFn
	origVerifyLogBucket := factoryVerifyLogBucketFn
	origCheckDocker := factoryCheckDockerFn
	origEnsureSecrets := factoryEnsureSecretsFn
	origDeleteSecrets := factoryDeleteSecretsFn
	origDeleteSecretsCreated := factoryDeleteSecretsCreatedFn
	origDisablePipe := factoryDisablePipeFn
	origDrainTasks := factoryDrainTasksFn
	origDrainAgentcore := factoryDrainAgentcoreFn
	origClearAgentcoreDrain := factoryClearAgentcoreDrainFn
	origVersion := version
	t.Cleanup(func() {
		factoryRunStepFn = origRun
		factoryDownloadFn = origDownload
		factoryAccountFn = origAccount
		factoryStackDeployedFn = origStack
		factoryPreflightFn = origPreflight
		factoryOutputsFn = origOutputs
		factoryStackInfoFn = origStackInfo
		factoryDownloadBinaryFn = origDownloadBinary
		factoryBuildBinaryFn = origBuildBinary
		factoryLoadCredsFn = origCreds
		factoryFunctionInfoFn = origFunction
		factoryInspectTableFn = origInspectTable
		factoryInspectBucketFn = origInspectBucket
		factoryValidateAdoptionFn = origValidateAdoption
		factoryVerifyWorkspaceFn = origVerifyWorkspace
		factoryVerifyLogBucketFn = origVerifyLogBucket
		factoryCheckDockerFn = origCheckDocker
		factoryEnsureSecretsFn = origEnsureSecrets
		factoryDeleteSecretsFn = origDeleteSecrets
		factoryDeleteSecretsCreatedFn = origDeleteSecretsCreated
		factoryDisablePipeFn = origDisablePipe
		factoryDrainTasksFn = origDrainTasks
		factoryDrainAgentcoreFn = origDrainAgentcore
		factoryClearAgentcoreDrainFn = origClearAgentcoreDrain
		version = origVersion
	})
	version = "1.30.0"
	factoryLoadCredsFn = func(context.Context, string) (aws.Config, error) { return aws.Config{}, nil }
	factoryAccountFn = func(context.Context, aws.Config) (string, error) { return "123456789012", nil }
	factoryStackDeployedFn = func(context.Context, aws.Config, string) (bool, error) { return true, nil }
	factoryPreflightFn = func(name string, _ bool) (packageManager, error) {
		return managerByName(name), nil
	}
	factoryDownloadBinaryFn = func(_ context.Context, _ string, dest string) error {
		return os.WriteFile(dest, []byte("#!/bin/sh\n"), 0o755)
	}
	factoryBuildBinaryFn = func(_ context.Context, _ string, dest string) error {
		return os.WriteFile(dest, []byte("#!/bin/sh\n"), 0o755)
	}
	factoryDownloadFn = func(_ context.Context, _, destDir string) error {
		if err := os.MkdirAll(destDir, 0o755); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(destDir, "package.json"), []byte(`{"name":"cloud-vm-llm"}`), 0o644)
	}
	factoryRunStepFn = func(_ context.Context, _ string, argv []string, workDir string, env []string) error {
		steps = append(steps, recordedStep{argv: argv, dir: workDir, env: env})
		return nil
	}
	factoryOutputsFn = func(_ context.Context, _ aws.Config, stack string) (map[string]string, error) {
		if stack == controlPlaneStackName {
			return map[string]string{
				"VpcId": "vpc-test", "PrivateSubnetIds": "subnet-a,subnet-b",
				"PrivateSubnetAZs": "us-east-1a,us-east-1b",
			}, nil
		}
		if stack != factoryStackName {
			return nil, nil
		}
		return map[string]string{
			"FactoryUrl":         "https://factory.lambda-url.us-east-1.on.aws/",
			"FactoryTable":       "factory-state",
			"FactoryNamespace":   "nightly",
			"FactoryLogBucket":   "factory-logs",
			"FactoryClusterName": "factory-cluster",
		}, nil
	}
	factoryStackInfoFn = func(context.Context, aws.Config, string) (cloud.StackInfo, error) {
		return cloud.StackInfo{Status: "CREATE_COMPLETE", Outputs: map[string]string{
			"FactoryUrl":       "https://factory.lambda-url.us-east-1.on.aws/",
			"FactoryTable":     "factory-state",
			"FactoryNamespace": "nightly",
			"FactoryLogBucket": "factory-logs",
		}}, nil
	}
	factoryInspectTableFn = func(context.Context, aws.Config, string) (cloud.FactoryTableInfo, error) {
		return cloud.FactoryTableInfo{}, nil
	}
	factoryInspectBucketFn = func(context.Context, aws.Config, string) (bool, error) {
		return false, nil
	}
	factoryValidateAdoptionFn = func(context.Context, aws.Config, string, string) error { return nil }
	factoryVerifyWorkspaceFn = func(workspace.Store) error { return nil }
	factoryVerifyLogBucketFn = func(context.Context, aws.Config, string, string) error { return nil }
	factoryCheckDockerFn = func() error { return nil }
	factoryEnsureSecretsFn = func(context.Context, aws.Config, string, string, map[string]string) (cloud.FactorySecretArns, error) {
		return cloud.FactorySecretArns{APIToken: "arn:aws:secretsmanager:us-east-1:123456789012:secret:factory-api", RuntimeEnvironment: "arn:aws:secretsmanager:us-east-1:123456789012:secret:factory-runtime"}, nil
	}
	factoryDeleteSecretsFn = func(context.Context, aws.Config, string) error { return nil }
	factoryDeleteSecretsCreatedFn = func(context.Context, aws.Config, string, cloud.FactorySecretArns) error { return nil }
	factoryDisablePipeFn = func(context.Context, aws.Config, string) error { return nil }
	factoryDrainTasksFn = func(context.Context, aws.Config, string) error { return nil }
	factoryDrainAgentcoreFn = func(context.Context, aws.Config, string) error { return nil }
	factoryClearAgentcoreDrainFn = func(context.Context, aws.Config, string, string) error { return nil }
	factoryFunctionInfoFn = func(context.Context, aws.Config) (factoryFunctionInfo, error) {
		return factoryFunctionInfo{
			Name: "cloud-vm-llm-factory-api", Runtime: "provided.al2023", MemoryMB: 512,
			TimeoutSeconds: 30, LogGroup: "/aws/lambda/factory", VpcID: "vpc-factory",
			SubnetIDs: []string{"subnet-a"}, SecurityGroupIDs: []string{"sg-factory"},
		}, nil
	}
	return &steps
}

func writeHostedFactoryFiles(t *testing.T) (dir, configPath, itemsPath, workflowsPath string) {
	t.Helper()
	dir = t.TempDir()
	configPath = filepath.Join(dir, "factory.yaml")
	itemsPath = filepath.Join(dir, "work.yaml")
	workflowsPath = filepath.Join(dir, "workflows.yaml")
	mustWrite(t, configPath, `dispatch: fargate
harness: opencode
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
env:
  GH_TOKEN: ghp_factory_secret_value
  Ordinary: ordinary-value
`)
	mustWrite(t, itemsPath, `- id: fix-parser
  workflow: design
  dir: ./parser
`)
	mustWrite(t, workflowsPath, `design:
  - name: implement
    prompt: implement the parser fix
`)
	// These files sit beside the configuration but are not explicit staging
	// inputs. They must not be walked into the ZIP.
	mustWrite(t, filepath.Join(dir, ".env"), "GH_TOKEN=ghp_factory_secret_value\n")
	mustWrite(t, filepath.Join(dir, "credentials"), "aws_secret_access_key=credential-file-secret\n")
	t.Setenv(factory.TokenEnvVar, "factory-api-token-secret")
	return dir, configPath, itemsPath, workflowsPath
}

func factoryDeployArgs(configPath, itemsPath, workflowsPath, cdkDir string, extra ...string) []string {
	args := []string{
		"--factory-config", configPath,
		"--items", itemsPath,
		"--workflows", workflowsPath,
		"--dir", cdkDir,
		"--region", "us-east-1",
	}
	return append(args, extra...)
}

func TestFactoryHostingConstructorsAreAddCommandReady(t *testing.T) {
	parent := factoryCmd()
	for _, name := range []string{"deploy", "status", "destroy"} {
		found := false
		for _, cmd := range parent.Commands() {
			if cmd.Name() == name {
				found = true
			}
		}
		if !found {
			t.Errorf("factory constructor %q was not added", name)
		}
	}
}

func TestFactoryDeployDryRunPrintsPlanAndRunsNothing(t *testing.T) {
	isolateConfig(t)
	steps := stubFactoryHostingSeams(t)
	_, configPath, itemsPath, workflowsPath := writeHostedFactoryFiles(t)
	cdkDir := t.TempDir()
	factoryDownloadBinaryFn = func(context.Context, string, string) error {
		t.Error("dry-run downloaded a bootstrap")
		return nil
	}
	factoryBuildBinaryFn = func(context.Context, string, string) error {
		t.Error("dry-run built a bootstrap")
		return nil
	}
	factoryDownloadFn = func(context.Context, string, string) error {
		t.Error("dry-run downloaded CDK sources")
		return nil
	}
	factoryInspectBucketFn = func(context.Context, aws.Config, string) (bool, error) {
		return true, nil
	}
	factoryVerifyWorkspaceFn = func(workspace.Store) error {
		t.Error("dry-run wrote a workspace access probe")
		return nil
	}
	factoryVerifyLogBucketFn = func(context.Context, aws.Config, string, string) error {
		t.Error("dry-run wrote a log access probe")
		return nil
	}

	var stdout string
	plan := captureStderr(t, func() {
		stdout = captureStdout(t, func() {
			if err := execCmd(factoryDeployCmd(), factoryDeployArgs(configPath, itemsPath, workflowsPath, cdkDir, "--dry-run")); err != nil {
				t.Fatal(err)
			}
		})
	})
	_ = stdout
	if len(*steps) != 0 {
		t.Fatalf("dry-run ran commands: %v", *steps)
	}
	// The plan is on stderr, as are the other deployment commands' plans.
	for _, want := range []string{"AWS account:  123456789012", "us-east-1", factoryStackName, "DynamoDB", "Fargate", "Cost:", "sanitized"} {
		if !strings.Contains(plan, want) {
			t.Errorf("plan missing %q:\n%s", want, plan)
		}
	}
}

func TestFactoryDeployRejectsForegroundConfigBeforeAnything(t *testing.T) {
	isolateConfig(t)
	steps := stubFactoryHostingSeams(t)
	_, configPath, itemsPath, workflowsPath := writeHostedFactoryFiles(t)
	mustWrite(t, configPath, `dispatch: docker
state:
  store: dynamodb
  table: factory-state
  namespace: nightly
  logs-bucket: factory-logs
workspace:
  store: s3
  bucket: factory-workspaces
`)
	cdkDir := t.TempDir()
	err := execCmd(factoryDeployCmd(), factoryDeployArgs(configPath, itemsPath, workflowsPath, cdkDir, "--dry-run"))
	if err == nil || !strings.Contains(err.Error(), "dispatch") || !strings.Contains(err.Error(), "fargate") {
		t.Fatalf("invalid hosted config error = %v", err)
	}
	if len(*steps) != 0 {
		t.Fatalf("invalid config ran commands: %v", *steps)
	}
}

func TestFactoryDeployRequiresAPIToken(t *testing.T) {
	isolateConfig(t)
	steps := stubFactoryHostingSeams(t)
	_, configPath, itemsPath, workflowsPath := writeHostedFactoryFiles(t)
	t.Setenv(factory.TokenEnvVar, "")
	err := execCmd(factoryDeployCmd(), factoryDeployArgs(configPath, itemsPath, workflowsPath, t.TempDir(), "--dry-run"))
	if err == nil || !strings.Contains(err.Error(), factory.TokenEnvVar) {
		t.Fatalf("missing API token error = %v", err)
	}
	if len(*steps) != 0 {
		t.Fatalf("missing token ran commands: %v", *steps)
	}
}

func TestFactoryDeployRequiresItems(t *testing.T) {
	isolateConfig(t)
	steps := stubFactoryHostingSeams(t)
	dir, configPath, _, workflowsPath := writeHostedFactoryFiles(t)
	if err := os.Remove(filepath.Join(dir, "work.yaml")); err != nil {
		t.Fatal(err)
	}
	err := execCmd(factoryDeployCmd(), factoryDeployArgs(configPath, filepath.Join(dir, "work.yaml"), workflowsPath, t.TempDir(), "--dry-run"))
	if err == nil || !strings.Contains(err.Error(), "work.yaml") {
		t.Fatalf("missing items error = %v", err)
	}
	if len(*steps) != 0 {
		t.Fatalf("missing items ran commands: %v", *steps)
	}
}

func TestFactoryDeployDeclineRunsNothing(t *testing.T) {
	isolateConfig(t)
	steps := stubFactoryHostingSeams(t)
	factoryInspectBucketFn = func(context.Context, aws.Config, string) (bool, error) {
		return true, nil
	}
	factoryVerifyWorkspaceFn = func(workspace.Store) error {
		t.Error("declining wrote a workspace access probe")
		return nil
	}
	factoryVerifyLogBucketFn = func(context.Context, aws.Config, string, string) error {
		t.Error("declining wrote a log access probe")
		return nil
	}
	_, configPath, itemsPath, workflowsPath := writeHostedFactoryFiles(t)
	t.Setenv("OPENAI_API_KEY", "gateway-token-secret")
	withStdin(t, "n\n")
	if err := execCmd(factoryDeployCmd(), factoryDeployArgs(configPath, itemsPath, workflowsPath, t.TempDir(), "--gateway", "https://gateway.example/v1")); err != nil {
		t.Fatal(err)
	}
	if len(*steps) != 0 {
		t.Fatalf("declining ran commands: %v", *steps)
	}
}

func TestFactoryDeployStagesSanitizedZipAndPrintsAddresses(t *testing.T) {
	isolateConfig(t)
	steps := stubFactoryHostingSeams(t)
	_, configPath, itemsPath, workflowsPath := writeHostedFactoryFiles(t)
	t.Setenv(factory.TokenEnvVar, "factory-api-token-secret")
	t.Setenv("OPENAI_API_KEY", "gateway-token-secret")
	cdkDir := t.TempDir()
	var zipPath string
	origRun := factoryRunStepFn
	factoryRunStepFn = func(ctx context.Context, name string, argv []string, workDir string, env []string) error {
		for _, arg := range argv {
			if strings.HasPrefix(arg, factoryAssetContext+"=") {
				zipPath = strings.TrimPrefix(arg, factoryAssetContext+"=")
			}
		}
		return origRun(ctx, name, argv, workDir, env)
	}

	var stdout string
	plan := captureStderr(t, func() {
		stdout = captureStdout(t, func() {
			if err := execCmd(factoryDeployCmd(), factoryDeployArgs(configPath, itemsPath, workflowsPath, cdkDir, "--yes", "--gateway", "https://gateway.example/v1")); err != nil {
				t.Fatal(err)
			}
		})
	})
	for _, secret := range []string{"ghp_factory_secret_value", "factory-api-token-secret", "gateway-token-secret", "credential-file-secret"} {
		if strings.Contains(plan, secret) {
			t.Errorf("plan printed secret %q", secret)
		}
	}
	if len(*steps) == 0 {
		t.Fatal("deploy ran no CDK steps")
	}
	var deployStep *recordedStep
	for i := range *steps {
		if strings.Contains(strings.Join((*steps)[i].argv, " "), "deploy:factory") {
			deployStep = &(*steps)[i]
		}
	}
	if deployStep == nil {
		t.Fatalf("no factory deploy step: %v", *steps)
	}
	joined := strings.Join(deployStep.argv, " ")
	for _, want := range []string{"deploy:factory", factoryAssetContext + "=", factoryTableContext + "=factory-state", factoryNamespaceContext + "=nightly", factoryWorkspaceBucketContext + "=factory-workspaces", "region=us-east-1"} {
		if !strings.Contains(joined, want) {
			t.Errorf("deploy arguments missing %q: %s", want, joined)
		}
	}
	for _, secret := range []string{"ghp_factory_secret_value", "factory-api-token-secret", "gateway-token-secret", "credential-file-secret"} {
		if strings.Contains(joined, secret) || strings.Contains(stdout, secret) {
			t.Errorf("secret %q reached arguments or stdout", secret)
		}
	}
	if !strings.Contains(stdout, "https://factory.lambda-url.us-east-1.on.aws/") || !strings.Contains(stdout, "dynamodb table factory-state, namespace nightly") || !strings.Contains(stdout, "s3://factory-logs/logs/") {
		t.Errorf("deploy did not print Function URL and shared-state addresses:\n%s", stdout)
	}
	if zipPath == "" {
		t.Fatal("deploy did not pass factoryAsset")
	}
	if _, err := os.Stat(zipPath); !os.IsNotExist(err) {
		t.Errorf("staging directory was not cleaned up: %v", err)
	}
}

func TestFactoryStageZipLayoutAndSecretSanitization(t *testing.T) {
	isolateConfig(t)
	_, configPath, itemsPath, workflowsPath := writeHostedFactoryFiles(t)
	in, err := loadFactoryDeployInput(factoryDeployOptions{ConfigPath: configPath, ItemsPath: itemsPath, WorkflowsPath: workflowsPath})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(factory.TokenEnvVar, "factory-api-token-secret")
	t.Setenv("OPENAI_API_KEY", "gateway-token-secret")
	stagingDir, err := stageFactoryAsset(context.Background(), factoryStageOptions{
		Input: in, Version: "1.30.0", GatewayURL: "https://gateway.example/",
		GatewayTokenEnv: "OPENAI_API_KEY", APIToken: "factory-api-token-secret", GatewayToken: "gateway-token-secret",
	}, func(_ context.Context, _ string, dest string) error {
		return os.WriteFile(dest, []byte("#!/bin/sh\n"), 0o755)
	}, func(_ context.Context, _ string, dest string) error {
		return os.WriteFile(dest, []byte("#!/bin/sh\n"), 0o755)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(stagingDir)
	r, err := zip.OpenReader(filepath.Join(stagingDir, factoryStagedZipName))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	names := map[string]bool{}
	contents := map[string]string{}
	for _, file := range r.File {
		names[file.Name] = true
		rc, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		contents[file.Name] = string(body)
		if file.Name == "bootstrap" && file.Mode().Perm()&0o111 == 0 {
			t.Errorf("bootstrap is not executable: %v", file.Mode())
		}
	}
	for _, want := range []string{"bootstrap", "config/factory.yaml", "config/work.yaml", "config/workflows.yaml", "config/metadata.json"} {
		if !names[want] {
			t.Errorf("ZIP missing %s; has %v", want, names)
		}
	}
	for name := range names {
		if strings.Contains(name, ".env") || strings.Contains(name, "credential") || strings.Contains(name, "token") {
			t.Errorf("ZIP contains a credential or token file: %s", name)
		}
	}
	for _, secret := range []string{"ghp_factory_secret_value", "factory-api-token-secret", "gateway-token-secret", "credential-file-secret"} {
		for name, body := range contents {
			if strings.Contains(body, secret) {
				t.Errorf("ZIP file %s contains secret %q", name, secret)
			}
		}
	}
	if !strings.Contains(contents["config/factory.yaml"], "{env:GH_TOKEN}") {
		t.Errorf("factory.yaml did not retain an environment reference:\n%s", contents["config/factory.yaml"])
	}
	if !strings.Contains(contents["config/metadata.json"], "GH_TOKEN") || strings.Contains(contents["config/metadata.json"], "ghp_factory_secret_value") {
		t.Errorf("metadata is not a name-only environment list:\n%s", contents["config/metadata.json"])
	}
	dockerfile, err := os.ReadFile(filepath.Join(stagingDir, "supervisor", "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"mkdir -p /item/workspace /item/config",
		"chown -R agent:agent /item/workspace /item/config /var/task/config",
		"chown root:root /item",
		"chmod 0755 /item",
	} {
		if !strings.Contains(string(dockerfile), want) {
			t.Errorf("supervisor image missing %q:\n%s", want, dockerfile)
		}
	}
}

func TestFactoryCDKDeployArgsIncludesResourceAdoption(t *testing.T) {
	_, configPath, itemsPath, workflowsPath := writeHostedFactoryFiles(t)
	in, err := loadFactoryDeployInput(factoryDeployOptions{ConfigPath: configPath, ItemsPath: itemsPath, WorkflowsPath: workflowsPath})
	if err != nil {
		t.Fatal(err)
	}
	args := factoryCDKDeployArgs("factory.zip", "supervisor", "", in, "https://gateway.example/v1", managerByName("pnpm"), factoryResourceAdoption{
		TableExisting: true, TableStreamARN: "arn:aws:dynamodb:us-east-1:123456789012:table/factory-state/stream/test", LogBucketExisting: true,
	}, cloud.FactorySecretArns{})
	joined := strings.Join(args, " ")
	for _, want := range []string{"factoryTableExisting=true", "factoryTableStreamArn=arn:aws:dynamodb", "factoryLogBucketExisting=true"} {
		if !strings.Contains(joined, want) {
			t.Errorf("deploy arguments missing %q: %s", want, joined)
		}
	}
}

func TestFactoryStatusReadsLiveDiagnosticsWithoutSecrets(t *testing.T) {
	isolateConfig(t)
	stubFactoryHostingSeams(t)
	t.Setenv(factory.TokenEnvVar, "status-token-secret")
	t.Setenv("OPENAI_API_KEY", "status-gateway-secret")
	out := captureStdout(t, func() {
		if err := execCmd(factoryStatusCmd(), []string{"--items", filepath.Join(t.TempDir(), "missing", "work.yaml"), "--region", "us-east-1", "--verbose"}); err != nil {
			t.Fatal(err)
		}
	})
	for _, want := range []string{"https://factory.lambda-url.us-east-1.on.aws/", "CREATE_COMPLETE", "factory-state", "nightly", "s3://factory-logs/logs/", "cloud-vm-llm-factory-api", "/aws/lambda/factory", "vpc-factory"} {
		if !strings.Contains(out, want) {
			t.Errorf("status missing %q:\n%s", want, out)
		}
	}
	for _, secret := range []string{"status-token-secret", "status-gateway-secret"} {
		if strings.Contains(out, secret) {
			t.Errorf("status printed secret %q", secret)
		}
	}
}

func TestFactoryDestroyRetainsStateAndRemovesOnlyFactoryStack(t *testing.T) {
	isolateConfig(t)
	steps := stubFactoryHostingSeams(t)
	var quiescenceCalls []string
	factoryDisablePipeFn = func(_ context.Context, _ aws.Config, name string) error {
		quiescenceCalls = append(quiescenceCalls, "pipe:"+name)
		return nil
	}
	factoryDrainTasksFn = func(context.Context, aws.Config, string) error {
		quiescenceCalls = append(quiescenceCalls, "drain")
		return nil
	}
	_, configPath, itemsPath, _ := writeHostedFactoryFiles(t)
	var out string
	plan := captureStderr(t, func() {
		out = captureStdout(t, func() {
			if err := execCmd(factoryDestroyCmd(), []string{"--factory-config", configPath, "--items", itemsPath, "--dir", t.TempDir(), "--region", "us-east-1", "--yes"}); err != nil {
				t.Fatal(err)
			}
		})
	})
	for _, want := range []string{"Explicitly retained:", "DynamoDB table factory-state", "S3 log bucket s3://factory-logs/logs/", "S3 workspace bucket s3://factory-workspaces/workspaces/", "destroy:factory", "region=us-east-1", "--force"} {
		if !strings.Contains(plan, want) {
			t.Errorf("destroy plan missing %q:\n%s", want, plan)
		}
	}
	if len(*steps) == 0 {
		t.Fatal("destroy ran no steps")
	}
	if len(quiescenceCalls) != 2 || quiescenceCalls[0] != "pipe:"+factoryDefaultPipeName || quiescenceCalls[1] != "drain" {
		t.Fatalf("destroy quiescence calls = %v, want pipe stop then drain", quiescenceCalls)
	}
	var destroyStep *recordedStep
	for i := range *steps {
		if strings.Contains(strings.Join((*steps)[i].argv, " "), "destroy") {
			destroyStep = &(*steps)[i]
		}
	}
	if destroyStep == nil || !strings.Contains(strings.Join(destroyStep.argv, " "), "destroy:factory") || !strings.Contains(strings.Join(destroyStep.argv, " "), "--force") || !strings.Contains(strings.Join(destroyStep.argv, " "), "region=us-east-1") {
		t.Fatalf("wrong destroy step: %v", *steps)
	}
	for _, step := range *steps {
		joined := strings.Join(step.argv, " ")
		if strings.Contains(joined, "cloud-vm-llm-gateway") || strings.Contains(joined, "bootstrap") || strings.Contains(joined, "deploy:image") {
			t.Errorf("destroy touched another stack: %s", joined)
		}
	}
	if !strings.Contains(out, "retained") || !strings.Contains(out, "factory-state") || !strings.Contains(out, "factory-logs") || !strings.Contains(out, "factory-workspaces") {
		t.Errorf("destroy completion did not name retained state:\n%s", out)
	}
}

func TestFactoryDeployRefusesChangedRetainedIdentity(t *testing.T) {
	isolateConfig(t)
	steps := stubFactoryHostingSeams(t)
	_, configPath, itemsPath, workflowsPath := writeHostedFactoryFiles(t)
	t.Setenv("OPENAI_API_KEY", "gateway-token-secret")
	factoryOutputsFn = func(context.Context, aws.Config, string) (map[string]string, error) {
		return map[string]string{
			"FactoryTable": "old-table", "FactoryNamespace": "old-namespace",
			"FactoryLogBucket": "factory-logs",
		}, nil
	}
	err := execCmd(factoryDeployCmd(), factoryDeployArgs(configPath, itemsPath, workflowsPath, t.TempDir(), "--yes", "--gateway", "https://gateway.example/v1"))
	if err == nil || !strings.Contains(err.Error(), "old-table") || !strings.Contains(err.Error(), "factory-state") {
		t.Fatalf("changed retained identity error = %v", err)
	}
	if len(*steps) != 0 {
		t.Fatalf("identity refusal ran commands: %v", *steps)
	}
}

func TestFactoryDestroyFailsClosedOnAWSReadErrors(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func()
	}{
		{"stack probe", func() {
			factoryStackDeployedFn = func(context.Context, aws.Config, string) (bool, error) {
				return false, errors.New("transient describe failure")
			}
		}},
		{"retained outputs", func() {
			factoryOutputsFn = func(context.Context, aws.Config, string) (map[string]string, error) {
				return nil, errors.New("transient output failure")
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateConfig(t)
			steps := stubFactoryHostingSeams(t)
			_, configPath, itemsPath, _ := writeHostedFactoryFiles(t)
			tc.setup()
			err := execCmd(factoryDestroyCmd(), []string{"--factory-config", configPath, "--items", itemsPath, "--dir", t.TempDir(), "--region", "us-east-1", "--yes"})
			if err == nil {
				t.Fatal("destroy succeeded despite an AWS read failure")
			}
			if len(*steps) != 0 {
				t.Fatalf("failed destroy ran commands: %v", *steps)
			}
		})
	}
}

func TestFactoryDeployRequiresExplicitAdoptionForFreshExistingResources(t *testing.T) {
	isolateConfig(t)
	steps := stubFactoryHostingSeams(t)
	_, configPath, itemsPath, workflowsPath := writeHostedFactoryFiles(t)
	t.Setenv("OPENAI_API_KEY", "gateway-token-secret")
	factoryStackDeployedFn = func(context.Context, aws.Config, string) (bool, error) { return false, nil }
	factoryInspectTableFn = func(context.Context, aws.Config, string) (cloud.FactoryTableInfo, error) {
		return cloud.FactoryTableInfo{Exists: true, StreamARN: "arn:aws:dynamodb:us-east-1:123456789012:table/factory-state/stream/test"}, nil
	}
	err := execCmd(factoryDeployCmd(), factoryDeployArgs(configPath, itemsPath, workflowsPath, t.TempDir(), "--yes", "--gateway", "https://gateway.example/v1"))
	if err == nil || !strings.Contains(err.Error(), "--adopt-existing") {
		t.Fatalf("fresh adoption error = %v", err)
	}
	if len(*steps) != 0 {
		t.Fatalf("adoption refusal ran commands: %v", *steps)
	}
}

func TestFactoryDeployFreshDryRunRequiresExplicitAdoption(t *testing.T) {
	isolateConfig(t)
	steps := stubFactoryHostingSeams(t)
	_, configPath, itemsPath, workflowsPath := writeHostedFactoryFiles(t)
	factoryStackDeployedFn = func(context.Context, aws.Config, string) (bool, error) { return false, nil }
	factoryInspectBucketFn = func(context.Context, aws.Config, string) (bool, error) { return true, nil }
	err := execCmd(factoryDeployCmd(), factoryDeployArgs(configPath, itemsPath, workflowsPath, t.TempDir(), "--dry-run", "--gateway", "https://gateway.example/v1"))
	if err == nil || !strings.Contains(err.Error(), "--adopt-existing") {
		t.Fatalf("fresh dry-run bypassed adoption validation: %v", err)
	}
	if len(*steps) != 0 {
		t.Fatalf("refused dry-run ran commands: %v", *steps)
	}
}

func TestFactoryDeployRedeployDoesNotImportManagedResources(t *testing.T) {
	isolateConfig(t)
	steps := stubFactoryHostingSeams(t)
	_, configPath, itemsPath, workflowsPath := writeHostedFactoryFiles(t)
	t.Setenv("OPENAI_API_KEY", "gateway-token-secret")
	factoryInspectTableFn = func(context.Context, aws.Config, string) (cloud.FactoryTableInfo, error) {
		return cloud.FactoryTableInfo{Exists: true}, nil
	}
	factoryInspectBucketFn = func(context.Context, aws.Config, string) (bool, error) { return true, nil }
	if err := execCmd(factoryDeployCmd(), factoryDeployArgs(configPath, itemsPath, workflowsPath, t.TempDir(), "--yes", "--gateway", "https://gateway.example/v1")); err != nil {
		t.Fatal(err)
	}
	for _, step := range *steps {
		joined := strings.Join(step.argv, " ")
		if strings.Contains(joined, "factoryTableExisting=true") || strings.Contains(joined, "factoryLogBucketExisting=true") {
			t.Fatalf("ordinary redeploy imported managed resources: %s", joined)
		}
	}
}

func TestFactoryDeploySecretRollbackOnlyBeforeCDK(t *testing.T) {
	for _, tc := range []struct {
		name         string
		failStep     string
		wantRollback int
	}{
		{name: "pre-CDK install failure", failStep: "install", wantRollback: 1},
		{name: "CDK deploy failure", failStep: "deploy:factory", wantRollback: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateConfig(t)
			stubFactoryHostingSeams(t)
			_, configPath, itemsPath, workflowsPath := writeHostedFactoryFiles(t)
			t.Setenv("OPENAI_API_KEY", "gateway-token-secret")
			factoryStackDeployedFn = func(context.Context, aws.Config, string) (bool, error) { return false, nil }
			factoryEnsureSecretsFn = func(context.Context, aws.Config, string, string, map[string]string) (cloud.FactorySecretArns, error) {
				return cloud.FactorySecretArns{APIToken: "api-arn", RuntimeEnvironment: "runtime-arn", APITokenCreated: true, RuntimeEnvironmentCreated: true}, nil
			}
			factoryRunStepFn = func(_ context.Context, name string, _ []string, _ string, _ []string) error {
				if name == tc.failStep {
					return errors.New("step failed")
				}
				return nil
			}
			rollbackCalls := 0
			factoryDeleteSecretsCreatedFn = func(_ context.Context, _ aws.Config, namespace string, arns cloud.FactorySecretArns) error {
				rollbackCalls++
				if namespace != "nightly" || !arns.APITokenCreated || !arns.RuntimeEnvironmentCreated {
					t.Fatalf("wrong rollback identity: namespace=%q arns=%+v", namespace, arns)
				}
				return nil
			}
			fullDeleteCalls := 0
			factoryDeleteSecretsFn = func(context.Context, aws.Config, string) error {
				fullDeleteCalls++
				return nil
			}
			err := execCmd(factoryDeployCmd(), factoryDeployArgs(configPath, itemsPath, workflowsPath, t.TempDir(), "--yes", "--gateway", "https://gateway.example/v1"))
			if err == nil || !strings.Contains(err.Error(), "step failed") {
				t.Fatalf("deploy failure = %v", err)
			}
			if rollbackCalls != tc.wantRollback || fullDeleteCalls != 0 {
				t.Fatalf("rollback calls=%d full deletes=%d, want rollback=%d", rollbackCalls, fullDeleteCalls, tc.wantRollback)
			}
		})
	}
}

func TestFactoryDestroyAbsentStackRetriesCleanup(t *testing.T) {
	isolateConfig(t)
	steps := stubFactoryHostingSeams(t)
	_, configPath, itemsPath, _ := writeHostedFactoryFiles(t)
	factoryStackDeployedFn = func(context.Context, aws.Config, string) (bool, error) { return false, nil }
	factoryPreflightFn = func(string, bool) (packageManager, error) {
		t.Error("absent-stack destroy ran the CDK package-manager preflight")
		return packageManager{}, errors.New("unexpected preflight")
	}
	pipeCalls, drainCalls, deleteCalls := 0, 0, 0
	factoryDisablePipeFn = func(context.Context, aws.Config, string) error { pipeCalls++; return nil }
	factoryDrainTasksFn = func(context.Context, aws.Config, string) error { drainCalls++; return nil }
	factoryDeleteSecretsFn = func(context.Context, aws.Config, string) error { deleteCalls++; return nil }
	factoryDownloadFn = func(context.Context, string, string) error {
		t.Error("absent-stack cleanup downloaded CDK sources")
		return nil
	}
	if err := execCmd(factoryDestroyCmd(), []string{"--factory-config", configPath, "--items", itemsPath, "--dir", t.TempDir(), "--region", "us-east-1", "--yes"}); err != nil {
		t.Fatal(err)
	}
	if pipeCalls != 1 || drainCalls != 1 || deleteCalls != 1 {
		t.Fatalf("absent-stack cleanup calls: pipe=%d drain=%d secrets=%d", pipeCalls, drainCalls, deleteCalls)
	}
	if len(*steps) != 0 {
		t.Fatalf("absent stack ran CDK commands: %v", *steps)
	}
}

func TestFactoryDestroyStopsWhenTaskDrainFails(t *testing.T) {
	isolateConfig(t)
	steps := stubFactoryHostingSeams(t)
	_, configPath, itemsPath, _ := writeHostedFactoryFiles(t)
	factoryDrainTasksFn = func(context.Context, aws.Config, string) error {
		return errors.New("task drain failed")
	}
	err := execCmd(factoryDestroyCmd(), []string{"--factory-config", configPath, "--items", itemsPath, "--dir", t.TempDir(), "--region", "us-east-1", "--yes"})
	if err == nil || !strings.Contains(err.Error(), "draining") {
		t.Fatalf("drain failure error = %v", err)
	}
	for _, step := range *steps {
		if strings.Contains(strings.Join(step.argv, " "), "destroy:factory") {
			t.Fatalf("failed drain ran the CDK destroy: %v", *steps)
		}
	}
}

func TestFactoryDestroyLocalPreflightFailureDoesNotQuiesce(t *testing.T) {
	isolateConfig(t)
	stubFactoryHostingSeams(t)
	_, configPath, itemsPath, _ := writeHostedFactoryFiles(t)
	factoryDownloadFn = func(context.Context, string, string) error {
		return errors.New("source download failed")
	}
	pipeStopped, drained := false, false
	factoryDisablePipeFn = func(context.Context, aws.Config, string) error {
		pipeStopped = true
		return nil
	}
	factoryDrainTasksFn = func(context.Context, aws.Config, string) error {
		drained = true
		return nil
	}
	err := execCmd(factoryDestroyCmd(), []string{"--factory-config", configPath, "--items", itemsPath, "--dir", t.TempDir(), "--region", "us-east-1", "--yes"})
	if err == nil || !strings.Contains(err.Error(), "source download failed") {
		t.Fatalf("local preflight error = %v", err)
	}
	if pipeStopped || drained {
		t.Fatalf("local preflight failure changed AWS: pipe stopped=%v drained=%v", pipeStopped, drained)
	}
}

func TestFactoryGatewayTokenEnvRejectsRuntimeNames(t *testing.T) {
	isolateConfig(t)
	for _, name := range []string{factory.TokenEnvVar, "SPINLOOP_FACTORY_ENV_JSON", "SPINLOOP_FACTORY_CONFIG", "AWS_REGION", "CLOUD_VM_LLM_REGION"} {
		_, _, _, err := resolveFactoryGateway(factoryDeployOptions{TokenEnv: name, Gateway: "https://gateway.example/v1"})
		if err == nil || !strings.Contains(err.Error(), "reserved") {
			t.Errorf("token env %q error = %v", name, err)
		}
	}
}

func TestFactoryDeployRejectsMissingItemModel(t *testing.T) {
	isolateConfig(t)
	steps := stubFactoryHostingSeams(t)
	_, configPath, itemsPath, workflowsPath := writeHostedFactoryFiles(t)
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, configPath, strings.Replace(string(data), "model: org/default\n", "", 1))
	err = execCmd(factoryDeployCmd(), factoryDeployArgs(configPath, itemsPath, workflowsPath, t.TempDir(), "--dry-run"))
	if err == nil || !strings.Contains(err.Error(), "no model") {
		t.Fatalf("missing model error = %v", err)
	}
	if len(*steps) != 0 {
		t.Fatalf("missing model ran commands: %v", *steps)
	}
}

func TestFactoryGatewayRejectsEmbeddedCredentialsWithoutPrintingThem(t *testing.T) {
	for _, raw := range []string{
		"https://user:pass@gateway.example/v1",
		"https://gateway.example/v1?token=secret",
		"https://gateway.example/v1?api_key=secret",
		"https://gateway.example/v1?api-key=secret",
		"https://gateway.example/v1?X-Amz-Credential=secret",
		"https://gateway.example/v1?download=1",
	} {
		err := validateFactoryGateway(raw, "token", true)
		if err == nil {
			t.Fatalf("gateway %q was accepted", raw)
		}
		if strings.Contains(err.Error(), raw) || strings.Contains(err.Error(), "pass") || strings.Contains(err.Error(), "secret") {
			t.Fatalf("gateway error leaked credentials: %v", err)
		}
	}
}
