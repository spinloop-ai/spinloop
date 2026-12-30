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

func TestRuntimeDeployMissingPnpmStopsBeforeAWS(t *testing.T) {
	calls := stubRuntimeSeams(t)
	project := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	writeRuntimeFactory(t, project, "")
	checkRuntimePackageManager = func([]string) error { return errors.New("pnpm not found on PATH") }
	runtimeCallerAccountFn = func(context.Context, string) (string, error) {
		t.Fatal("STS was called with a missing pnpm prerequisite")
		return "", nil
	}
	err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath})
	if err == nil || !strings.Contains(err.Error(), "pnpm not found") {
		t.Fatalf("missing pnpm error = %v", err)
	}
	if len(*calls) != 0 {
		t.Fatalf("AWS/secret/runtime calls occurred with missing pnpm: %+v", *calls)
	}
}

func TestCheckRuntimePackageManagerRejectsMissingOrUnsupportedPnpm(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		if err := checkRuntimePackageManager([]string{"PATH=" + os.Getenv("PATH")}); err == nil || !strings.Contains(err.Error(), "pnpm not found") {
			t.Fatalf("missing pnpm error = %v", err)
		}
	})
	t.Run("unsupported", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "pnpm"), []byte("#!/bin/sh\necho 10.25.0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", dir)
		if err := checkRuntimePackageManager([]string{"PATH=" + os.Getenv("PATH")}); err == nil || !strings.Contains(err.Error(), "requires pnpm 10.26") {
			t.Fatalf("unsupported pnpm error = %v", err)
		}
	})
}

func TestCheckRuntimePackageManagerIgnoresCallerPackageManagerPin(t *testing.T) {
	caller := t.TempDir()
	if err := os.WriteFile(filepath.Join(caller, "package.json"), []byte(`{"packageManager":"pnpm@10.25.0"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(caller)
	bin := t.TempDir()
	script := "#!/bin/sh\nif [ -f package.json ]; then\n  echo 10.25.0\nelse\n  echo 10.33.0\nfi\n"
	if err := os.WriteFile(filepath.Join(bin, "pnpm"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	if err := checkRuntimePackageManager([]string{"PATH=" + bin}); err != nil {
		t.Fatalf("caller packageManager pin affected the neutral probe: %v", err)
	}
}

func TestCheckRuntimePackageManagerIgnoresAncestorPinThroughTMPDIR(t *testing.T) {
	caller := t.TempDir()
	if err := os.WriteFile(filepath.Join(caller, "package.json"), []byte(`{"packageManager":"pnpm@10.25.0"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(caller)
	t.Setenv("TMPDIR", caller)
	bin := t.TempDir()
	script := `#!/bin/sh
if [ -f "$TMPDIR/package.json" ]; then
  if [ "$COREPACK_ENABLE_PROJECT_SPEC" != "0" ] || [ "$COREPACK_ENABLE_AUTO_PIN" != "0" ] || [ "$npm_config_manage_package_manager_versions" != "false" ] || [ "$pnpm_config_pm_on_fail" != "ignore" ]; then
    echo 10.25.0
  else
    echo 10.33.0
  fi
else
  echo 10.33.0
fi
`
	if err := os.WriteFile(filepath.Join(bin, "pnpm"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	env := []string{"PATH=" + bin, "TMPDIR=" + caller, "npm_config_manage_package_manager_versions=true", "pnpm_config_pm_on_fail=download", "COREPACK_ENABLE_PROJECT_SPEC=1", "COREPACK_ENABLE_AUTO_PIN=1"}
	if err := checkRuntimePackageManager(env); err != nil {
		t.Fatalf("ancestor packageManager pin affected the probe: %v", err)
	}
}

func TestCheckRuntimePackageManagerIgnoresAncestorWorkspaceStrictness(t *testing.T) {
	for _, config := range []string{"pnpm-workspace.yaml", ".npmrc"} {
		t.Run(config, func(t *testing.T) {
			caller := t.TempDir()
			if err := os.WriteFile(filepath.Join(caller, "package.json"), []byte(`{"packageManager":"pnpm@10.25.0"}`), 0o600); err != nil {
				t.Fatal(err)
			}
			body := "managePackageManagerVersions: true\npackageManagerStrictVersion: true\n"
			if config == ".npmrc" {
				body = "package-manager-strict-version=true\n"
			}
			if err := os.WriteFile(filepath.Join(caller, config), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Chdir(caller)
			t.Setenv("TMPDIR", caller)
			bin := t.TempDir()
			script := `#!/bin/sh
ignore_workspace=false
for arg in "$@"; do
  if [ "$arg" = "--ignore-workspace" ]; then ignore_workspace=true; fi
done
if [ -f "$TMPDIR/pnpm-workspace.yaml" ] || [ -f "$TMPDIR/.npmrc" ]; then
  if [ "$ignore_workspace" != true ] || [ "$COREPACK_ENABLE_STRICT" != "0" ]; then
    echo 10.25.0
  else
    echo 10.33.0
  fi
else
  echo 10.33.0
fi
`
			if err := os.WriteFile(filepath.Join(bin, "pnpm"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin)
			env := []string{"PATH=" + bin, "TMPDIR=" + caller, "COREPACK_ENABLE_STRICT=1"}
			if err := checkRuntimePackageManager(env); err != nil {
				t.Fatalf("ancestor %s affected the probe: %v", config, err)
			}
		})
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
