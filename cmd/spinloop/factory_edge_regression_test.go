package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/spinloop-ai/spinloop/internal/cloud"
	"github.com/spinloop-ai/spinloop/internal/runtime"
)

func TestFactoryStagingKeepsMaxTokensNumeric(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "factory.yaml")
	mustWrite(t, configPath, "max-tokens: 4096\napiToken: raw-secret\n")
	secrets := factoryYAMLSecretValues(configPath)
	for _, value := range secrets {
		if value == "4096" {
			t.Fatal("the numeric invocation limit was collected as a secret")
		}
	}
	stagedYAML := filepath.Join(dir, "staged-factory.yaml")
	if err := writeFactorySanitizedYAML(configPath, stagedYAML, secrets); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(stagedYAML)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "max-tokens: 4096") || strings.Contains(string(data), "max-tokens: '[redacted]'") {
		t.Fatalf("max-tokens was not preserved as an integer:\n%s", data)
	}

	metadataPath := filepath.Join(dir, "runtime.json")
	mustWrite(t, metadataPath, `{"maxTokens":4096,"factoryApiSecretArn":"arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop/runtime/strands/factory-api-abc123"}`)
	stagedMetadata := filepath.Join(dir, "staged-runtime.json")
	if err := stageFactoryRuntimeMetadata(metadataPath, stagedMetadata, append(secrets, "raw-secret")); err != nil {
		t.Fatalf("staging valid invocation metadata: %v", err)
	}
	data, err = os.ReadFile(stagedMetadata)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"maxTokens":4096`) {
		t.Fatalf("staged metadata lost maxTokens:\n%s", data)
	}
}

func TestRuntimeInitOverwriteFailureRestoresProjectAndConfiguration(t *testing.T) {
	isolateConfig(t)
	stubRuntimeSeams(t)
	t.Chdir(t.TempDir())
	writeInitProject(t, "myproject", `{"name":"old","runtimes":[]}`)
	mustWrite(t, factoryConfigName, "old factory\n")
	mustWrite(t, workflowsConfigName, "old workflows\n")

	originalStep := runRuntimeStep
	runRuntimeStep = func(project string, args []string, stdin []byte, env []string) error {
		if err := originalStep(project, args, stdin, env); err != nil {
			return err
		}
		// The old workflows file has been backed up at this point. Make the
		// second write fail after the first configuration write succeeded.
		return os.Mkdir(workflowsConfigName, 0o755)
	}
	if _, err := rootExec(t, "factory", "init", "myproject", "--overwrite"); err == nil || !strings.Contains(err.Error(), "writing "+workflowsConfigName) {
		t.Fatalf("overwrite failure = %v", err)
	}
	for name, want := range map[string]string{factoryConfigName: "old factory\n", workflowsConfigName: "old workflows\n"} {
		data, err := os.ReadFile(name)
		if err != nil || string(data) != want {
			t.Errorf("%s was not restored: %q, %v", name, data, err)
		}
	}
	projectData, err := os.ReadFile(filepath.Join("myproject", "agentcore", "agentcore.json"))
	if err != nil || !strings.Contains(string(projectData), `"name":"old"`) {
		t.Fatalf("project was not restored: %q, %v", projectData, err)
	}
	backups, err := filepath.Glob(".spinloop-init-backup-*")
	if err != nil || len(backups) != 0 {
		t.Errorf("failed overwrite left backups %v, %v", backups, err)
	}
}

func TestFactoryDestroyUsesLiveAgentcoreBackend(t *testing.T) {
	for _, withLocalConfig := range []bool{false, true} {
		name := "missing local config"
		if withLocalConfig {
			name = "stale Fargate local config"
		}
		t.Run(name, func(t *testing.T) {
			isolateConfig(t)
			steps := stubFactoryHostingSeams(t)
			factoryOutputsFn = func(_ context.Context, _ aws.Config, stack string) (map[string]string, error) {
				if stack != factoryStackName {
					return nil, nil
				}
				return map[string]string{
					"FactoryUrl":                    "https://factory.lambda-url.us-east-1.on.aws/",
					"FactoryAgentCoreDispatcherArn": "arn:aws:lambda:us-east-1:123456789012:function:dispatcher",
					"FactoryTable":                  "factory-state",
					"FactoryNamespace":              "nightly",
					"FactoryLogBucket":              "factory-logs",
				}, nil
			}
			drainCalls := 0
			factoryDrainTasksFn = func(context.Context, aws.Config, string) error {
				drainCalls++
				return nil
			}
			agentcoreDrainCalls := 0
			factoryDrainAgentcoreFn = func(_ context.Context, _ aws.Config, arn string) error {
				agentcoreDrainCalls++
				if arn == "" {
					t.Error("AgentCore drain did not use the live dispatcher ARN")
				}
				return nil
			}
			itemsPath := filepath.Join(t.TempDir(), "missing", "work.yaml")
			args := []string{"--items", itemsPath, "--dir", t.TempDir(), "--region", "us-east-1", "--yes"}
			if withLocalConfig {
				_, configPath, itemsPath, _ := writeHostedFactoryFiles(t)
				args = []string{"--factory-config", configPath, "--items", itemsPath, "--dir", t.TempDir(), "--region", "us-east-1", "--yes"}
			}
			if err := execCmd(factoryDestroyCmd(), args); err != nil {
				t.Fatal(err)
			}
			if drainCalls != 0 {
				t.Fatalf("AgentCore destroy drained Fargate tasks %d times", drainCalls)
			}
			if agentcoreDrainCalls != 1 {
				t.Fatalf("AgentCore destroy drain calls = %d, want one", agentcoreDrainCalls)
			}
			if len(*steps) == 0 {
				t.Fatal("destroy did not remove the live stack")
			}
		})
	}
}

func TestFactoryDestroyRefusesUnknownLiveBackendBeforePipe(t *testing.T) {
	for _, withLocalConfig := range []bool{false, true} {
		t.Run(map[bool]string{false: "missing local config", true: "stale local config"}[withLocalConfig], func(t *testing.T) {
			isolateConfig(t)
			steps := stubFactoryHostingSeams(t)
			factoryOutputsFn = func(context.Context, aws.Config, string) (map[string]string, error) {
				return map[string]string{"FactoryUrl": "https://factory.lambda-url.us-east-1.on.aws/"}, nil
			}
			pipeCalls := 0
			factoryDisablePipeFn = func(context.Context, aws.Config, string) error {
				pipeCalls++
				return nil
			}
			args := []string{"--items", filepath.Join(t.TempDir(), "missing", "work.yaml"), "--dir", t.TempDir(), "--region", "us-east-1", "--yes"}
			if withLocalConfig {
				_, configPath, itemsPath, _ := writeHostedFactoryFiles(t)
				args = []string{"--factory-config", configPath, "--items", itemsPath, "--dir", t.TempDir(), "--region", "us-east-1", "--yes"}
			}
			err := execCmd(factoryDestroyCmd(), args)
			if err == nil || !strings.Contains(err.Error(), "identifiable dispatch backend") {
				t.Fatalf("unknown live backend error = %v", err)
			}
			if pipeCalls != 0 {
				t.Fatal("unknown live backend disabled the pipe before refusing destroy")
			}
			for _, step := range *steps {
				if strings.Contains(strings.Join(step.argv, " "), "destroy:factory") {
					t.Fatal("unknown live backend reached CDK destroy")
				}
			}
		})
	}
}

func TestFactoryDestroyDrainsBothLiveBackends(t *testing.T) {
	isolateConfig(t)
	stubFactoryHostingSeams(t)
	factoryOutputsFn = func(context.Context, aws.Config, string) (map[string]string, error) {
		return map[string]string{
			"FactoryAgentCoreDispatcherArn": "arn:aws:lambda:us-east-1:123456789012:function:dispatcher",
			"FactoryClusterName":            "factory-cluster",
		}, nil
	}
	var calls []string
	factoryDisablePipeFn = func(context.Context, aws.Config, string) error {
		calls = append(calls, "pipe")
		return nil
	}
	factoryDrainAgentcoreFn = func(context.Context, aws.Config, string) error {
		calls = append(calls, "agentcore")
		return nil
	}
	factoryDrainTasksFn = func(context.Context, aws.Config, string) error {
		calls = append(calls, "fargate")
		return nil
	}
	if err := execCmd(factoryDestroyCmd(), []string{"--items", filepath.Join(t.TempDir(), "missing", "work.yaml"), "--dir", t.TempDir(), "--region", "us-east-1", "--yes"}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(calls, ",") != "pipe,agentcore,fargate" {
		t.Fatalf("live backend drain calls = %v", calls)
	}
}

func TestFactoryAgentcoreBootstrapDoesNotProvisionGatewaySecret(t *testing.T) {
	isolateConfig(t)
	t.Chdir(t.TempDir())
	project := filepath.Join(t.TempDir(), "not-created")
	_, configPath, itemsPath, workflowsPath := writeAgentcoreHostedFiles(t, project)
	steps := stubFactoryHostingSeams(t)
	factoryStackDeployedFn = func(context.Context, aws.Config, string) (bool, error) { return false, nil }
	t.Setenv("OPENAI_API_KEY", "")
	var runtimeEnv map[string]string
	factoryEnsureSecretsFn = func(_ context.Context, _ aws.Config, _ string, _ string, env map[string]string) (cloud.FactorySecretArns, error) {
		runtimeEnv = env
		return cloud.FactorySecretArns{APIToken: "api-arn"}, nil
	}
	if err := execCmd(factoryBootstrapCmd(), factoryDeployArgs(configPath, itemsPath, workflowsPath, t.TempDir(), "--yes", "--gateway", "https://gateway.example/v1")); err != nil {
		t.Fatalf("AgentCore bootstrap required an unused gateway credential: %v", err)
	}
	if len(runtimeEnv) != 0 {
		t.Fatalf("AgentCore bootstrap provisioned a supervisor environment: %+v", runtimeEnv)
	}
	for _, step := range *steps {
		joined := strings.Join(step.argv, " ")
		if strings.Contains(joined, "factoryRuntimeEnvironmentSecretArn") || strings.Contains(joined, "gateway-token") {
			t.Errorf("AgentCore bootstrap passed an unused gateway secret: %s", joined)
		}
	}
}

func TestFactoryAgentcoreBootstrapAfterDestroyDoesNotValidateAgainstMissingURL(t *testing.T) {
	isolateConfig(t)
	t.Chdir(t.TempDir())
	project := statusProject(t)
	writeBootstrapRuntimeRecord(t, project)
	_, configPath, itemsPath, workflowsPath := writeAgentcoreHostedFiles(t, project)
	steps := stubFactoryHostingSeams(t)
	factoryStackDeployedFn = func(context.Context, aws.Config, string) (bool, error) { return false, nil }
	t.Setenv("OPENAI_API_KEY", "")
	if err := execCmd(factoryBootstrapCmd(), factoryDeployArgs(configPath, itemsPath, workflowsPath, t.TempDir(), "--yes")); err != nil {
		t.Fatalf("bootstrap after destroy with retained runtime metadata: %v", err)
	}
	for _, step := range *steps {
		joined := strings.Join(step.argv, " ")
		if strings.Contains(joined, "factoryRuntimeArn") || strings.Contains(joined, "factoryApiUrl=") {
			t.Errorf("fresh bootstrap staged an unverified runtime identity: %s", joined)
		}
	}
}

func TestFactoryDeployInvalidProjectPathHasValidInitHint(t *testing.T) {
	isolateConfig(t)
	t.Chdir(t.TempDir())
	err := execCmd(factoryDeployCmd(), []string{"--dispatch", "agentcore", "--project", ".", "--dry-run"})
	if err == nil || strings.Contains(err.Error(), "factory init .") || !strings.Contains(err.Error(), "valid project name") {
		t.Fatalf("invalid project path produced misleading init guidance: %v", err)
	}
}

func TestRuntimeDeployRedeployInheritsRecordedGatewayWithoutFleet(t *testing.T) {
	isolateConfig(t)
	stubRuntimeSeams(t)
	project := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	writeRuntimeFactory(t, project, "")
	captureStdout(t, func() {
		if err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath}); err != nil {
			t.Fatalf("initial deploy: %v", err)
		}
	})
	deployment, err := runtime.ReadDeployment(project)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLEET_GATEWAY_TOKEN", "")
	opts, credential, err := resolveRuntimeDeploy(runtimeDeployFlags{gatewayTokenEnv: "FLEET_GATEWAY_TOKEN", allowMissingGatewayToken: true})
	if err != nil {
		t.Fatalf("recorded gateway fallback required a fleet file: %v", err)
	}
	if opts.GatewayURL != deployment.Endpoint || credential.token != "" {
		t.Fatalf("recorded gateway fallback = %q, credential token %q; want %q and no token", opts.GatewayURL, credential.token, deployment.Endpoint)
	}
	if _, _, err := resolveRuntimeDeploy(runtimeDeployFlags{gatewayTokenEnv: "FLEET_GATEWAY_TOKEN"}); err == nil || !strings.Contains(err.Error(), "gateway token") {
		t.Fatalf("real redeploy did not require the gateway token: %v", err)
	}
}
