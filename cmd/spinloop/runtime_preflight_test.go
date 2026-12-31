package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/runtime"
)

func TestRuntimeDeployRejectsInvalidDestinationBeforeAWSOrProvisioning(t *testing.T) {
	calls := stubRuntimeSeams(t)
	project := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	mustWrite(t, "factory.yaml", "dispatch: agentcore\n"+
		"dispatch-agentcore-project: "+project+"\n"+
		"dispatch-agentcore-runtime: strands\nmodel: m\n"+
		"workspace:\n  store: s3\n  bucket: ws-bucket\n  prefix: ../escape\n")
	runtimeCallerAccountFn = func(context.Context, string) (string, error) {
		t.Fatal("STS was called for an invalid workspace destination")
		return "", nil
	}
	err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath})
	if err == nil || !strings.Contains(err.Error(), "invalid S3 prefix") {
		t.Fatalf("invalid destination error = %v", err)
	}
	if len(*calls) != 0 {
		t.Fatalf("AWS/secret/runtime calls occurred for an invalid destination: %+v", *calls)
	}
}

func TestRuntimeDeployMissingNPMStopsBeforeAWS(t *testing.T) {
	calls := stubRuntimeSeams(t)
	project := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	writeRuntimeFactory(t, project, "")
	checkRuntimePackageManager = func([]string) error { return errors.New("npm not found on PATH") }
	runtimeCallerAccountFn = func(context.Context, string) (string, error) {
		t.Fatal("STS was called with a missing npm prerequisite")
		return "", nil
	}
	err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath})
	if err == nil || !strings.Contains(err.Error(), "npm not found") {
		t.Fatalf("missing npm error = %v", err)
	}
	if len(*calls) != 0 {
		t.Fatalf("AWS/secret/runtime calls occurred with missing npm: %+v", *calls)
	}
}

func TestCheckRuntimePackageManagerRejectsMissingOrUnusableNPM(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		if err := checkRuntimePackageManager([]string{"PATH=" + os.Getenv("PATH")}); err == nil || !strings.Contains(err.Error(), "npm not found") {
			t.Fatalf("missing npm error = %v", err)
		}
	})
	t.Run("unusable", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "npm"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", dir)
		if err := checkRuntimePackageManager([]string{"PATH=" + dir}); err == nil || !strings.Contains(err.Error(), "checking npm version") {
			t.Fatalf("unusable npm error = %v", err)
		}
	})
	t.Run("empty version", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "npm"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", dir)
		if err := checkRuntimePackageManager([]string{"PATH=" + dir}); err == nil || !strings.Contains(err.Error(), "npm version is unreadable") {
			t.Fatalf("empty npm version error = %v", err)
		}
	})
}

func TestCheckRuntimePackageManagerUsesNeutralDirectory(t *testing.T) {
	caller := t.TempDir()
	if err := os.WriteFile(filepath.Join(caller, "package.json"), []byte(`{"packageManager":"npm@0.0.0"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(caller)
	t.Setenv("TMPDIR", caller)
	bin := t.TempDir()
	script := `#!/bin/sh
if [ -f package.json ] || [ "$npm_config_manage_package_manager_versions" != "false" ] || [ -n "$NPM_CONFIG_MANAGE_PACKAGE_MANAGER_VERSIONS" ]; then
  exit 1
fi
echo 11.0.0
`
	if err := os.WriteFile(filepath.Join(bin, "npm"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	env := []string{"PATH=" + bin, "TMPDIR=" + caller, "npm_config_manage_package_manager_versions=true", "NPM_CONFIG_MANAGE_PACKAGE_MANAGER_VERSIONS=true"}
	if err := checkRuntimePackageManager(env); err != nil {
		t.Fatalf("caller configuration affected the neutral probe: %v", err)
	}
}

func TestRuntimeDeployLegacyRecordedIdentityIsNormalized(t *testing.T) {
	stubRuntimeSeams(t)
	project := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	writeRuntimeFactory(t, project, "")
	deployment := runtime.NewDeployment(runtime.DeployOptions{
		Project: project, Name: "strands", Model: "m",
		GatewayURL:          "https://abc123.lambda-url.us-east-1.on.aws",
		FactoryAPISecretArn: "arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop/runtime/strands/factory-api-abc123",
		Region:              "us-east-1", Target: "default", Account: "123456789012",
		Workspace: runtime.WorkspaceConfig{Bucket: "ws-bucket", Prefix: "workspaces", LogsBucket: "ws-bucket", LogsPrefix: "logs"},
	}, runtime.DeployedState)
	deployment.RuntimeArn = "arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc"
	// These fields were absent from older records; the ARN proves region and
	// account, and the original record used the implicit default target.
	deployment.Region = ""
	deployment.Account = ""
	deployment.Target = ""
	if err := runtime.WriteDeployment(project, deployment); err != nil {
		t.Fatal(err)
	}
	captureStdout(t, func() {
		if err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath}); err != nil {
			t.Fatalf("legacy recorded identity should remain deployable: %v", err)
		}
	})
	after, err := runtime.ReadDeployment(project)
	if err != nil {
		t.Fatal(err)
	}
	if after.Region != "us-east-1" || after.Account != "123456789012" || after.Target != "default" {
		t.Fatalf("legacy identity was not normalized: %+v", after)
	}
}

func TestRuntimeDeployPassesNormalizedWorkspacePrefixToPreflight(t *testing.T) {
	calls := stubRuntimeSeams(t)
	project := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	mustWrite(t, "factory.yaml", "dispatch: agentcore\n"+
		"dispatch-agentcore-project: "+project+"\n"+
		"dispatch-agentcore-runtime: strands\nmodel: m\n"+
		"workspace:\n  store: s3\n  bucket: ws-bucket\n  prefix: /team/workspaces/\n")
	var gotPrefix string
	ensureWorkspaceBucket = func(_, prefix string, _ bool, _ string) error {
		gotPrefix = prefix
		return errors.New("stop after capturing the workspace prefix")
	}
	err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath})
	if err == nil || !strings.Contains(err.Error(), "stop after capturing") {
		t.Fatalf("preflight error = %v", err)
	}
	if gotPrefix != "team/workspaces" {
		t.Fatalf("preflight prefix = %q, want normalized custom prefix", gotPrefix)
	}
	if len(*calls) != 0 {
		t.Fatalf("secret/runtime calls occurred after prefix capture: %+v", *calls)
	}
}

func TestRuntimeDeployUnverifiableWorkspaceStopsBeforeSecretsOrRuntime(t *testing.T) {
	calls := stubRuntimeSeams(t)
	project := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	writeRuntimeFactory(t, project, "")
	ensureWorkspaceBucket = func(bucket, prefix string, create bool, region string) error {
		*calls = append(*calls, recordedCall{Args: []string{"workspace-bucket", bucket}})
		return errors.New("HeadBucket returned 403 and object access could not be verified")
	}
	err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath})
	if err == nil || !strings.Contains(err.Error(), "object access could not be verified") {
		t.Fatalf("unverifiable workspace error = %v", err)
	}
	for _, call := range *calls {
		if len(call.Args) == 0 || call.Args[0] != "workspace-bucket" {
			t.Fatalf("provisioning occurred after workspace verification failed: %+v", *calls)
		}
	}
}

func TestRuntimeDeployRejectsStaleRecordedTargetBeforeAWS(t *testing.T) {
	calls := stubRuntimeSeams(t)
	project := statusProject(t)
	deployment, err := runtime.ReadDeployment(project)
	if err != nil {
		t.Fatal(err)
	}
	deployment.FactoryAPISecretArn = "arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop/runtime/strands/factory-api-abc123"
	if err := runtime.WriteDeployment(project, deployment); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(project, "agentcore", "aws-targets.json"), `[{"name":"prod","region":"us-east-1","account":"123456789012"}]`)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	writeRuntimeFactory(t, project, "")
	runtimeCallerAccountFn = func(context.Context, string) (string, error) {
		t.Fatal("STS was called for a stale recorded target")
		return "", nil
	}
	err = runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath})
	if err == nil || !strings.Contains(err.Error(), "not present in agentcore/aws-targets.json") {
		t.Fatalf("stale recorded target error = %v", err)
	}
	if len(*calls) != 0 {
		t.Fatalf("AWS/secret/runtime calls occurred for a stale target: %+v", *calls)
	}
}

func TestSameRuntimeWorkspaceDestinationUsesCanonicalPrefixes(t *testing.T) {
	a := runtime.WorkspaceConfig{Bucket: "ws-bucket", Prefix: "/workspaces/", LogsBucket: "logs-bucket", LogsPrefix: "/logs/"}
	b := runtime.WorkspaceConfig{Bucket: "ws-bucket", Prefix: "workspaces", LogsBucket: "logs-bucket", LogsPrefix: "logs"}
	if !sameRuntimeWorkspaceDestination(a, b) {
		t.Fatal("equivalent canonical destinations were treated as a redeploy change")
	}
	b.Prefix = "../escape"
	if sameRuntimeWorkspaceDestination(a, b) {
		t.Fatal("an invalid destination compared equal")
	}
}

func TestRuntimeDeployRejectsRecordedIdentityBeforeSTSOrWorkspace(t *testing.T) {
	calls := stubRuntimeSeams(t)
	project := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	writeRuntimeFactory(t, project, "")
	deployment := runtime.NewDeployment(runtime.DeployOptions{
		Project: project, Name: "strands", Model: "model",
		GatewayURL:          "https://abc123.lambda-url.us-east-1.on.aws",
		FactoryAPIURL:       "https://factory.example",
		FactoryAPISecretArn: "not-an-arn",
		Region:              "us-east-1", Target: "default", Account: "123456789012",
		Workspace: runtime.WorkspaceConfig{Bucket: "ws-bucket", Prefix: "workspaces", LogsBucket: "ws-bucket", LogsPrefix: "logs"},
	}, runtime.DeployedState)
	deployment.RuntimeArn = "arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc"
	if err := runtime.WriteDeployment(project, deployment); err != nil {
		t.Fatal(err)
	}
	runtimeCallerAccountFn = func(context.Context, string) (string, error) {
		t.Fatal("STS was called before recorded identity validation")
		return "", nil
	}
	err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath})
	if err == nil || !strings.Contains(err.Error(), "recorded custom runtime deployment is invalid") {
		t.Fatalf("invalid recorded identity error = %v", err)
	}
	if len(*calls) != 0 {
		t.Fatalf("AWS/workspace calls occurred before identity validation: %+v", *calls)
	}
}
