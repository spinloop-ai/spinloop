package main

import (
	"archive/zip"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/spinloop-ai/spinloop/internal/cloud"
	"github.com/spinloop-ai/spinloop/internal/fleet"
)

// stubGatewaySeams wires the gateway's own seams to hermetic fakes: no AWS,
// no network, no package manager, no binary build. The binary stage writes a
// stand-in bootstrap; the outputs read answers with a fixed URL. It returns
// the recorded cdk/install steps.
func stubGatewaySeams(t *testing.T) *[]recordedStep {
	t.Helper()
	var steps []recordedStep

	origRun, origDl := runStep, downloadFn
	origAcct, origStack := accountFn, stackDeployedFn
	origPre := preflightFn
	origDlBinary, origBuildBinary, origOutputs := downloadBinaryFn, buildBinaryFn, outputsFn
	origVersion := version
	t.Cleanup(func() {
		runStep, downloadFn = origRun, origDl
		accountFn, stackDeployedFn = origAcct, origStack
		preflightFn = origPre
		downloadBinaryFn, buildBinaryFn, outputsFn = origDlBinary, origBuildBinary, origOutputs
		version = origVersion
	})
	// A clean release version: the deploy takes the release-download path for
	// the binary, which the stub fills in.
	version = "1.30.0"

	downloadBinaryFn = func(_ context.Context, _ string, dest string) error {
		return os.WriteFile(dest, []byte("#!/bin/sh\n"), 0o755)
	}
	buildBinaryFn = func(_ context.Context, _ string, dest string) error {
		return os.WriteFile(dest, []byte("#!/bin/sh\n"), 0o755)
	}
	outputsFn = func(_ context.Context, _ aws.Config, stack string) (map[string]string, error) {
		if stack == controlPlaneStackName {
			return map[string]string{
				"StartFnArn":       "arn:aws:lambda:us-east-1:1:function:start",
				"StatsFnArn":       "arn:aws:lambda:us-east-1:1:function:stats",
				"EnvFnArn":         "arn:aws:lambda:us-east-1:1:function:env",
				"VpcId":            "vpc-abc123",
				"PrivateSubnetIds": "subnet-a,subnet-b",
				"PrivateSubnetAZs": "us-east-1b,us-east-1c",
				"StartUrl":         "https://start.lambda-url.us-east-1.on.aws/",
				"StopUrl":          "https://stop.lambda-url.us-east-1.on.aws/",
				"StatsUrl":         "https://stats.lambda-url.us-east-1.on.aws/",
				"EnvUrl":           "https://env.lambda-url.us-east-1.on.aws/",
			}, nil
		}
		return map[string]string{"GatewayUrl": "https://abc123.lambda-url.us-east-1.on.aws/"}, nil
	}
	runStep = func(_ context.Context, _ string, argv []string, workDir string, env []string) error {
		steps = append(steps, recordedStep{argv: argv, dir: workDir, env: env})
		return nil
	}
	downloadFn = func(_ context.Context, _, destDir string) error {
		if err := os.MkdirAll(destDir, 0o755); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(destDir, "package.json"), []byte(`{"name":"cloud-vm-llm"}`), 0o644)
	}
	accountFn = func(context.Context, aws.Config) (string, error) { return "1", nil }
	stackDeployedFn = func(context.Context, aws.Config, string) (bool, error) { return true, nil }
	preflightFn = func(name string, _ bool) (packageManager, error) { return managerByName(name), nil }
	return &steps
}

// gatewayFleetDir writes a fleet file and a node source beside it, returning
// the directory and the fleet file's path. The node is a daemon node with a
// file: source.
func gatewayFleetDir(t *testing.T, body string) (dir, fleetPath string) {
	t.Helper()
	dir = t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "node1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "node1", "Spinloop"), []byte("PROVIDER llamacpp\nALIAS node1\nCONTEXT 32768\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fleetPath = filepath.Join(dir, "fleet.yaml")
	mustWrite(t, fleetPath, body)
	return dir, fleetPath
}

// gatewaySteps is the deploy's cdk steps, filtered to the one that names the
// gateway stack.
func gatewaySteps(steps *[]recordedStep) []recordedStep {
	var out []recordedStep
	for _, s := range *steps {
		if strings.Contains(strings.Join(s.argv, " "), gatewayStackName) {
			out = append(out, s)
		}
	}
	return out
}

func TestGatewayDeploy_PlanOutput(t *testing.T) {
	out := captureStderr(t, func() {
		renderGatewayPlan("1", "us-east-1", "/tmp/fleet.yaml", "v1.10.0", "/tmp/cdk/v1.10.0", false, pnpmManager)
	})
	for _, want := range []string{"AWS account:  1\n", "us-east-1", "fleet.yaml", "gateway stack", "Cost:", "pnpm run cdk deploy"} {
		if !strings.Contains(out, want) {
			t.Errorf("plan missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "bake") {
		t.Errorf("plan should never mention bakes:\n%s", out)
	}
	if strings.Contains(out, "$") {
		t.Errorf("plan should carry no dollar figures:\n%s", out)
	}
}

func TestGatewayDestroyPlan_NamesOnlyTheGatewayStack(t *testing.T) {
	out := captureStderr(t, func() {
		renderGatewayDestroyPlan("1", "us-east-1", "v1.10.0", "/tmp/cdk/v1.10.0", true, pnpmManager)
	})
	for _, want := range []string{gatewayStackName, "nothing else", "pnpm run cdk destroy"} {
		if !strings.Contains(out, want) {
			t.Errorf("destroy plan missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "bootstrap") {
		t.Errorf("destroy plan should not touch the control plane:\n%s", out)
	}
}

func TestGatewayDeploy_DryRunRunsNothing(t *testing.T) {
	isolateConfig(t)
	stubAWSEnv(t)
	steps := stubGatewaySeams(t)
	dir, fleetPath := gatewayFleetDir(t, "nodes:\n  - name: gpu-box\n    host: 192.168.1.10\n    port: 4242\n    file: node1/Spinloop\n")
	t.Chdir(dir)
	t.Setenv("SPINLOOP_GATEWAY_API_TOKEN", "sekrit")

	if err := cmdGateway([]string{"deploy", "--fleet", fleetPath, "--dry-run"}); err != nil {
		t.Fatal(err)
	}
	if len(*steps) != 0 {
		t.Errorf("--dry-run should run no commands, got %v", *steps)
	}
}

func TestGatewayDeploy_RequiresAFleetFile(t *testing.T) {
	isolateConfig(t)
	stubAWSEnv(t)
	stubGatewaySeams(t)
	t.Chdir(t.TempDir())
	t.Setenv("SPINLOOP_FLEET", "")
	err := cmdGateway([]string{"deploy", "--dry-run"})
	if err == nil {
		t.Fatal("deploy without --fleet should fail")
	}
	if !strings.Contains(err.Error(), "fleet.yaml") {
		t.Errorf("error should name the expected fleet file, got: %v", err)
	}
	if !strings.Contains(err.Error(), "--fleet") {
		t.Errorf("error should name --fleet, got: %v", err)
	}
	if !strings.Contains(err.Error(), "SPINLOOP_FLEET") {
		t.Errorf("error should name SPINLOOP_FLEET, got: %v", err)
	}
	if strings.Contains(err.Error(), "--node") {
		t.Errorf("deploy's error should not recommend the unsupported --node flag, got: %v", err)
	}
}

func TestGatewayDeploy_RequiresAToken(t *testing.T) {
	isolateConfig(t)
	stubAWSEnv(t)
	steps := stubGatewaySeams(t)
	dir, fleetPath := gatewayFleetDir(t, "nodes:\n  - name: gpu-box\n    host: 192.168.1.10\n    port: 4242\n    file: node1/Spinloop\n")
	t.Chdir(dir)
	clearGatewayTokens(t)

	err := cmdGateway([]string{"deploy", "--fleet", fleetPath, "--dry-run"})
	if err == nil {
		t.Fatal("deploy without a token should fail")
	}
	if !strings.Contains(err.Error(), "SPINLOOP_GATEWAY_API_TOKEN") {
		t.Errorf("error should name SPINLOOP_GATEWAY_API_TOKEN, got: %v", err)
	}
	if len(*steps) != 0 {
		t.Errorf("a missing token should fail before any build, got: %v", *steps)
	}
}

func TestGatewayDeploy_RefusesAnAliasSource(t *testing.T) {
	isolateConfig(t)
	stubAWSEnv(t)
	stubGatewaySeams(t)
	dir := t.TempDir()
	fleetPath := fleetFileIn(t, dir, "nodes:\n  - name: qwen3-27b\n    host: 192.168.1.10\n    port: 4242\n")
	t.Chdir(dir)
	t.Setenv("SPINLOOP_GATEWAY_API_TOKEN", "sekrit")
	if err := cmdAlias([]string{"--force", "--name", "qwen3-27b", "./node1/Spinloop"}); err != nil {
		// The node1/Spinloop does not exist in this directory; register the
		// alias against an existing file instead.
		if err := os.MkdirAll("node1", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile("node1/Spinloop", []byte("PROVIDER llamacpp\nALIAS qwen3-27b\nCONTEXT 32768\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := cmdAlias([]string{"--force", "--name", "qwen3-27b", "./node1/Spinloop"}); err != nil {
			t.Fatal(err)
		}
	}

	err := cmdGateway([]string{"deploy", "--fleet", fleetPath, "--dry-run"})
	if err == nil {
		t.Fatal("an alias-sourced node should fail the deploy")
	}
	if !strings.Contains(err.Error(), "qwen3-27b") || !strings.Contains(err.Error(), "alias") {
		t.Errorf("error should name the node and the alias problem, got: %v", err)
	}
}

func TestGatewayDeploy_StagesTheZipAndCleansUp(t *testing.T) {
	isolateConfig(t)
	stubAWSEnv(t)
	stubGatewaySeams(t)
	dir, fleetPath := gatewayFleetDir(t, "nodes:\n  - name: gpu-box\n    host: 192.168.1.10\n    port: 4242\n    file: node1/Spinloop\n")
	t.Chdir(dir)
	t.Setenv("SPINLOOP_GATEWAY_API_TOKEN", "sekrit")

	var zipPath string
	origRun := runStep
	runStep = func(ctx context.Context, name string, argv []string, workDir string, env []string) error {
		for _, a := range argv {
			if strings.HasPrefix(a, "gatewayAsset=") {
				zipPath = strings.TrimPrefix(a, "gatewayAsset=")
			}
		}
		return origRun(ctx, name, argv, workDir, env)
	}
	t.Cleanup(func() { runStep = origRun })

	if err := cmdGateway([]string{"deploy", "--fleet", fleetPath, "--yes"}); err != nil {
		t.Fatal(err)
	}
	if zipPath == "" {
		t.Fatal("the deploy did not pass a gatewayAsset to cdk")
	}
	// The staging directory is removed after the run.
	if _, err := os.Stat(zipPath); !os.IsNotExist(err) {
		t.Errorf("the staging directory should be removed after the run, ZIP still present")
	}
}

func TestGatewayDeploy_ZipLayout(t *testing.T) {
	isolateConfig(t)
	dir, fleetPath := gatewayFleetDir(t, "nodes:\n  - name: gpu-box\n    host: 192.168.1.10\n    port: 4242\n    file: node1/Spinloop\n")
	t.Chdir(dir)
	mustWrite(t, ".env", "SPINLOOP_GATEWAY_API_TOKEN=dotenv-secret\n")
	cfg, err := fleet.Load(fleetPath)
	if err != nil {
		t.Fatal(err)
	}
	downloadBinaryFn = func(_ context.Context, _ string, dest string) error {
		return os.WriteFile(dest, []byte("#!/bin/sh\n"), 0o755)
	}
	buildBinaryFn = func(_ context.Context, _ string, dest string) error {
		return os.WriteFile(dest, []byte("#!/bin/sh\n"), 0o755)
	}
	t.Cleanup(func() {
		downloadBinaryFn = cloud.DownloadBinary
		buildBinaryFn = buildGatewayBinary
	})
	stagingDir, err := stageGatewayAsset(context.Background(), cfg, fleetPath, "1.10.0", downloadBinaryFn, buildBinaryFn)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(stagingDir)

	zipPath := filepath.Join(stagingDir, "gateway.zip")
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	names := map[string]bool{}
	for _, f := range r.File {
		names[f.Name] = true
		if strings.Contains(f.Name, ".env") {
			t.Errorf("the ZIP carries a dotenv file: %s", f.Name)
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(body), "dotenv-secret") {
			t.Errorf("the ZIP carries the dotenv token: %s", f.Name)
		}
	}
	for _, want := range []string{"bootstrap", "config/fleet.yaml", "config/node1/Spinloop"} {
		if !names[want] {
			t.Errorf("the ZIP is missing %s, has: %v", want, names)
		}
	}
	for _, f := range r.File {
		if f.Name == "bootstrap" && f.Mode().Perm()&0o111 == 0 {
			t.Errorf("bootstrap should be executable, got mode %v", f.Mode().Perm())
		}
		if f.Name == "config/fleet.yaml" {
			rc, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(rc)
			rc.Close()
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(body), "gpu-box") {
				t.Errorf("the baked fleet file should be the fleet file, got:\n%s", body)
			}
		}
	}
}

func TestGatewayDeploy_ZipExcludesDotEnvFromSourceDirectories(t *testing.T) {
	for _, tt := range []struct {
		name      string
		fleetBody string
		wantErr   bool
		symlink   string
		fleetLink bool
	}{
		{
			name:      "node subdirectory",
			fleetBody: "nodes:\n  - name: node1\n    host: 192.168.1.10\n    port: 4242\n",
		},
		{
			name:      "current directory source",
			fleetBody: "nodes:\n  - name: gpu-box\n    host: 192.168.1.10\n    port: 4242\n    file: .\n",
		},
		{
			name:      "root dotenv source",
			fleetBody: "nodes:\n  - name: gpu-box\n    host: 192.168.1.10\n    port: 4242\n    file: .env\n",
			wantErr:   true,
		},
		{
			name:      "nested dotenv source",
			fleetBody: "nodes:\n  - name: gpu-box\n    host: 192.168.1.10\n    port: 4242\n    file: nested/.env\n",
			wantErr:   true,
		},
		{
			name:      "root symlink source",
			fleetBody: "nodes:\n  - name: gpu-box\n    host: 192.168.1.10\n    port: 4242\n    file: link\n",
			wantErr:   true,
			symlink:   "link",
		},
		{
			name:      "nested symlink source",
			fleetBody: "nodes:\n  - name: gpu-box\n    host: 192.168.1.10\n    port: 4242\n    file: nested/link\n",
			wantErr:   true,
			symlink:   "nested/link",
		},
		{
			name:      "symlinked fleet file",
			fleetBody: "nodes:\n  - name: gpu-box\n    host: 192.168.1.10\n    port: 4242\n    file: node1/Spinloop\n",
			wantErr:   true,
			fleetLink: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			isolateConfig(t)
			dir, fleetPath := gatewayFleetDir(t, tt.fleetBody)
			if tt.fleetLink {
				linked := filepath.Join(dir, "linked-fleet.yaml")
				if err := os.Symlink(fleetPath, linked); err != nil {
					t.Skipf("symlinks are not available: %v", err)
				}
				fleetPath = linked
			}
			t.Chdir(dir)
			mustWrite(t, ".env", "SPINLOOP_GATEWAY_API_TOKEN=dotenv-secret\n")
			mustWrite(t, filepath.Join(dir, "node1", ".env"), "NODE_TOKEN=dotenv-secret\n")
			if err := os.MkdirAll(filepath.Join(dir, "node1", "nested"), 0o755); err != nil {
				t.Fatal(err)
			}
			mustWrite(t, filepath.Join(dir, "node1", "nested", ".env"), "NESTED_TOKEN=dotenv-secret\n")
			if err := os.MkdirAll(filepath.Join(dir, "nested"), 0o755); err != nil {
				t.Fatal(err)
			}
			mustWrite(t, filepath.Join(dir, "nested", ".env"), "NESTED_TOKEN=dotenv-secret\n")
			if tt.symlink != "" {
				if err := os.Symlink(filepath.Join(dir, ".env"), filepath.Join(dir, tt.symlink)); err != nil {
					t.Skipf("symlinks are not available: %v", err)
				}
			}

			cfg, err := fleet.Load(fleetPath)
			if err != nil {
				t.Fatal(err)
			}
			downloadBinaryFn = func(_ context.Context, _ string, dest string) error {
				return os.WriteFile(dest, []byte("#!/bin/sh\n"), 0o755)
			}
			buildBinaryFn = func(_ context.Context, _ string, dest string) error {
				return os.WriteFile(dest, []byte("#!/bin/sh\n"), 0o755)
			}
			t.Cleanup(func() {
				downloadBinaryFn = cloud.DownloadBinary
				buildBinaryFn = buildGatewayBinary
			})
			stagingDir, err := stageGatewayAsset(context.Background(), cfg, fleetPath, "1.10.0", downloadBinaryFn, buildBinaryFn)
			if tt.wantErr {
				if err == nil {
					t.Fatal("a dotenv source should be refused")
				}
				if tt.symlink != "" || tt.fleetLink {
					if !strings.Contains(err.Error(), "symlink") {
						t.Errorf("the error should name the symlink and the fix, got: %v", err)
					}
				} else if !strings.Contains(err.Error(), ".env") || !strings.Contains(err.Error(), "Spinloop") {
					t.Errorf("the error should name the dotenv source and the fix, got: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(stagingDir)

			r, err := zip.OpenReader(filepath.Join(stagingDir, "gateway.zip"))
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			for _, f := range r.File {
				if strings.Contains(f.Name, ".env") {
					t.Errorf("the ZIP carries a dotenv file: %s", f.Name)
				}
				rc, err := f.Open()
				if err != nil {
					t.Fatal(err)
				}
				body, err := io.ReadAll(rc)
				rc.Close()
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(body), "dotenv-secret") {
					t.Errorf("the ZIP carries a source dotenv token: %s", f.Name)
				}
			}
		})
	}
}

func TestGatewaySourceRelRejectsSymlinkedParent(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	mustWrite(t, filepath.Join(outside, "Spinloop"), "PROVIDER llamacpp\n")
	if err := os.Symlink(outside, filepath.Join(root, "linkdir")); err != nil {
		t.Skipf("symlinks are not available: %v", err)
	}
	_, err := gatewaySourceRel(root, filepath.Join(root, "linkdir", "Spinloop"))
	if err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("gatewaySourceRel() error = %v, want a symlink refusal", err)
	}
}

func TestResolveGatewayFleetPathRejectsSymlinkedParent(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	outside := t.TempDir()
	mustWrite(t, filepath.Join(outside, "fleet.yaml"), "nodes: []\n")
	if err := os.Symlink(outside, filepath.Join(cwd, "linkdir")); err != nil {
		t.Skipf("symlinks are not available: %v", err)
	}
	_, err := resolveGatewayFleetPath("linkdir/fleet.yaml")
	if err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("resolveGatewayFleetPath() error = %v, want a symlink refusal", err)
	}
}

func TestGatewayDeploy_PassesPrivateSubnetsAndPlaneUrls(t *testing.T) {
	isolateConfig(t)
	stubAWSEnv(t)
	steps := stubGatewaySeams(t)
	dir, fleetPath := gatewayFleetDir(t, "nodes:\n  - name: gpu-box\n    host: 192.168.1.10\n    port: 4242\n    file: node1/Spinloop\n")
	t.Chdir(dir)
	t.Setenv("SPINLOOP_GATEWAY_API_TOKEN", "sekrit")

	if err := cmdGateway([]string{"deploy", "--fleet", fleetPath, "--yes"}); err != nil {
		t.Fatal(err)
	}
	deploySteps := gatewaySteps(steps)
	if len(deploySteps) == 0 {
		t.Fatalf("no cdk deploy step ran: %v", *steps)
	}
	deployStep := deploySteps[0]
	for _, want := range []string{
		"gatewayPrivateSubnetIds=subnet-a,subnet-b",
		"gatewayPrivateSubnetAZs=us-east-1b,us-east-1c",
		"gatewayStartUrl=https://start.lambda-url.us-east-1.on.aws/",
		"gatewayStopUrl=https://stop.lambda-url.us-east-1.on.aws/",
		"gatewayStatsUrl=https://stats.lambda-url.us-east-1.on.aws/",
		"gatewayEnvUrl=https://env.lambda-url.us-east-1.on.aws/",
	} {
		found := false
		for _, a := range deployStep.argv {
			if a == want {
				found = true
			}
		}
		if !found {
			t.Errorf("the deploy did not pass %s to cdk: %v", want, deployStep.argv)
		}
	}
	// The public subnets are no longer needed — the gateway runs in the
	// private subnets.
	for _, a := range deployStep.argv {
		if strings.Contains(a, "PublicSubnet") {
			t.Errorf("the deploy still passes a public subnet argument: %s", a)
		}
	}
}

func TestGatewayDeploy_TokenGoesToTheCdkInvocation(t *testing.T) {
	isolateConfig(t)
	stubAWSEnv(t)
	steps := stubGatewaySeams(t)
	dir, fleetPath := gatewayFleetDir(t, "nodes:\n  - name: gpu-box\n    host: 192.168.1.10\n    port: 4242\n    file: node1/Spinloop\n")
	t.Chdir(dir)
	t.Setenv("SPINLOOP_GATEWAY_API_TOKEN", "sekrit-token")

	if err := cmdGateway([]string{"deploy", "--fleet", fleetPath, "--yes"}); err != nil {
		t.Fatal(err)
	}
	deploySteps := gatewaySteps(steps)
	if len(deploySteps) == 0 {
		t.Fatalf("no cdk deploy step ran: %v", *steps)
	}
	deployStep := deploySteps[0]
	// The token is passed to cdk as an environment variable...
	found := false
	for _, e := range deployStep.env {
		if e == "SPINLOOP_GATEWAY_API_TOKEN=sekrit-token" {
			found = true
		}
		if strings.Contains(e, "sekrit-token") && e != "SPINLOOP_GATEWAY_API_TOKEN=sekrit-token" {
			t.Errorf("the token reached the cdk step in an unexpected form: %s", e)
		}
	}
	if !found {
		t.Errorf("the deploy did not pass the token to cdk as SPINLOOP_GATEWAY_API_TOKEN: %v", deployStep.env)
	}
	// ...never as an argument.
	for _, a := range deployStep.argv {
		if strings.Contains(a, "sekrit-token") {
			t.Errorf("the token reached the cdk command as an argument: %s", a)
		}
	}
}

func TestGatewayDeploy_DotEnvTokenStaysOutOfCommandOutput(t *testing.T) {
	isolateConfig(t)
	stubAWSEnv(t)
	steps := stubGatewaySeams(t)
	dir, fleetPath := gatewayFleetDir(t, "nodes:\n  - name: gpu-box\n    host: 192.168.1.10\n    port: 4242\n    file: node1/Spinloop\n")
	t.Chdir(dir)
	clearGatewayTokens(t)
	mustWrite(t, ".env", "SPINLOOP_GATEWAY_API_TOKEN=dotenv-secret\n")

	var stdout, stderr string
	stderr = captureStderr(t, func() {
		stdout = captureStdout(t, func() {
			if err := cmdGateway([]string{"deploy", "--fleet", fleetPath, "--yes"}); err != nil {
				t.Fatal(err)
			}
		})
	})
	for _, output := range []string{stdout, stderr} {
		if strings.Contains(output, "dotenv-secret") {
			t.Errorf("the dotenv token reached command output: %s", output)
		}
	}

	deploySteps := gatewaySteps(steps)
	if len(deploySteps) == 0 {
		t.Fatalf("no cdk deploy step ran: %v", *steps)
	}
	for _, a := range deploySteps[0].argv {
		if strings.Contains(a, "dotenv-secret") {
			t.Errorf("the dotenv token reached the cdk command as an argument: %s", a)
		}
	}
	found := false
	for _, e := range deploySteps[0].env {
		if e == "SPINLOOP_GATEWAY_API_TOKEN=dotenv-secret" {
			found = true
		} else if strings.Contains(e, "dotenv-secret") {
			t.Errorf("the dotenv token reached the cdk step in an unexpected form: %s", e)
		}
	}
	if !found {
		t.Errorf("the dotenv token should reach cdk as SPINLOOP_GATEWAY_API_TOKEN: %v", deploySteps[0].env)
	}
}

func TestGatewayDeploy_PrintsTheFunctionUrl(t *testing.T) {
	isolateConfig(t)
	stubAWSEnv(t)
	stubGatewaySeams(t)
	dir, fleetPath := gatewayFleetDir(t, "nodes:\n  - name: gpu-box\n    host: 192.168.1.10\n    port: 4242\n    file: node1/Spinloop\n")
	t.Chdir(dir)
	t.Setenv("SPINLOOP_GATEWAY_API_TOKEN", "sekrit")

	out := captureStdout(t, func() {
		if err := cmdGateway([]string{"deploy", "--fleet", fleetPath, "--yes"}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "https://abc123.lambda-url.us-east-1.on.aws/") {
		t.Errorf("the deploy should print the Function URL:\n%s", out)
	}
}

func TestGatewayDeploy_DecliningRunsNothing(t *testing.T) {
	isolateConfig(t)
	stubAWSEnv(t)
	steps := stubGatewaySeams(t)
	dir, fleetPath := gatewayFleetDir(t, "nodes:\n  - name: gpu-box\n    host: 192.168.1.10\n    port: 4242\n    file: node1/Spinloop\n")
	t.Chdir(dir)
	t.Setenv("SPINLOOP_GATEWAY_API_TOKEN", "sekrit")
	withStdin(t, "n\n")

	if err := cmdGateway([]string{"deploy", "--fleet", fleetPath}); err != nil {
		t.Fatal(err)
	}
	if len(*steps) != 0 {
		t.Errorf("declining should run no commands, got %v", *steps)
	}
}

func TestGatewayDeploy_ControlPlaneRequired(t *testing.T) {
	isolateConfig(t)
	stubAWSEnv(t)
	stubGatewaySeams(t)
	// The gateway stack imports the control plane's outputs, so the plane must
	// exist first.
	stackDeployedFn = func(_ context.Context, _ aws.Config, stack string) (bool, error) {
		if stack == controlPlaneStackName {
			return false, nil
		}
		return true, nil
	}
	dir, fleetPath := gatewayFleetDir(t, "nodes:\n  - name: gpu-box\n    host: 192.168.1.10\n    port: 4242\n    file: node1/Spinloop\n")
	t.Chdir(dir)
	t.Setenv("SPINLOOP_GATEWAY_API_TOKEN", "sekrit")

	err := cmdGateway([]string{"deploy", "--fleet", fleetPath, "--yes"})
	if err == nil {
		t.Fatal("deploy without a control plane should fail")
	}
	if !strings.Contains(err.Error(), "bootstrap") {
		t.Errorf("error should name bootstrap as the fix, got: %v", err)
	}
}

func TestGatewayDestroy_DryRunRunsNothing(t *testing.T) {
	isolateConfig(t)
	stubAWSEnv(t)
	steps := stubGatewaySeams(t)

	if err := cmdGateway([]string{"destroy", "--dry-run"}); err != nil {
		t.Fatal(err)
	}
	if len(*steps) != 0 {
		t.Errorf("--dry-run should run no commands, got %v", *steps)
	}
}

func TestGatewayDestroy_ConfirmsAndRemovesOnlyTheGatewayStack(t *testing.T) {
	isolateConfig(t)
	stubAWSEnv(t)
	steps := stubGatewaySeams(t)

	if err := cmdGateway([]string{"destroy", "--yes"}); err != nil {
		t.Fatal(err)
	}
	destroySteps := gatewaySteps(steps)
	if len(destroySteps) == 0 {
		t.Fatalf("no destroy step ran: %v", *steps)
	}
	destroyStep := destroySteps[0]
	got := strings.Join(destroyStep.argv, " ")
	if !strings.Contains(got, "destroy") {
		t.Errorf("destroy should remove the gateway stack, got: %s", got)
	}
	for _, s := range *steps {
		got := strings.Join(s.argv, " ")
		if strings.Contains(got, "bootstrap") || strings.Contains(got, "bake") || strings.Contains(got, "deploy:image") {
			t.Errorf("destroy should not run other stacks' commands, got: %s", got)
		}
	}
}

func TestGatewayDestroy_NotDeployedIsANoOp(t *testing.T) {
	isolateConfig(t)
	stubAWSEnv(t)
	steps := stubGatewaySeams(t)
	// The stack is absent: destroy should exit cleanly without running anything.
	stackDeployedFn = func(context.Context, aws.Config, string) (bool, error) { return false, nil }

	if err := cmdGateway([]string{"destroy", "--yes"}); err != nil {
		t.Fatal(err)
	}
	if len(*steps) != 0 {
		t.Errorf("a missing stack should run no commands, got %v", *steps)
	}
}

func TestGatewayDeploy_DevBuildFailsOutsideTheSourceTree(t *testing.T) {
	isolateConfig(t)
	stubAWSEnv(t)
	stubGatewaySeams(t)
	// A dev build has no release artifact and no source tree here: the deploy
	// must say so rather than fail on a missing go build.
	version = "dev"
	dir, fleetPath := gatewayFleetDir(t, "nodes:\n  - name: gpu-box\n    host: 192.168.1.10\n    port: 4242\n    file: node1/Spinloop\n")
	t.Chdir(dir)
	t.Setenv("SPINLOOP_GATEWAY_API_TOKEN", "sekrit")

	err := cmdGateway([]string{"deploy", "--fleet", fleetPath, "--yes"})
	if err == nil {
		t.Fatal("a dev build outside the source tree should fail")
	}
	if !strings.Contains(err.Error(), "development build") {
		t.Errorf("error should name the fix, got: %v", err)
	}
}

func TestGatewayDeploy_DevBuildTakesTheSourceTreePath(t *testing.T) {
	isolateConfig(t)
	dir, fleetPath := gatewayFleetDir(t, "nodes:\n  - name: gpu-box\n    host: 192.168.1.10\n    port: 4242\n    file: node1/Spinloop\n")
	t.Chdir(dir)
	// A fake source tree: the dev build builds from the current directory,
	// which must hold go.mod and cmd/spinloop/main.go.
	if err := os.MkdirAll("cmd/spinloop", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("go.mod", []byte("module test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("cmd/spinloop/main.go", []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := fleet.Load(fleetPath)
	if err != nil {
		t.Fatal(err)
	}
	// A dev build: the deploy takes the go build path, not the release
	// download. The stub records the call.
	built := false
	buildBinaryFn = func(_ context.Context, repoDir, dest string) error {
		built = true
		return os.WriteFile(dest, []byte("#!/bin/sh\n"), 0o755)
	}
	downloadBinaryFn = func(_ context.Context, _ string, _ string) error {
		t.Error("a dev build must not download a release binary")
		return nil
	}
	t.Cleanup(func() {
		downloadBinaryFn = cloud.DownloadBinary
		buildBinaryFn = buildGatewayBinary
	})

	stagingDir, err := stageGatewayAsset(context.Background(), cfg, fleetPath, "dev", downloadBinaryFn, buildBinaryFn)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(stagingDir)
	if !built {
		t.Error("a dev build should take the go build path")
	}
}

// The command appears in --help and in tab completion, like its siblings.
func TestGatewayHelpAndCompletion(t *testing.T) {
	isolateConfig(t)

	out := captureStdout(t, func() {
		if err := execCmd(gatewayCmd(), []string{"--help"}); err != nil {
			t.Fatal(err)
		}
	})
	for _, want := range []string{"deploy", "status", "destroy"} {
		if !strings.Contains(out, want) {
			t.Errorf("gateway --help should list %q:\n%s", want, out)
		}
	}

	// Tab completion offers the subcommands — and no longer the verb that
	// `status` replaced.
	candidates, _ := complete(t, "gateway", "")
	if !hasAll(candidates, "deploy", "status", "destroy") {
		t.Errorf("gateway completion should offer deploy, status and destroy, got: %v", candidates)
	}
	for _, cand := range candidates {
		if cand == "show" {
			t.Errorf("gateway completion should not offer the removed verb show, got: %v", candidates)
		}
	}
}

// The deploy's --fleet flag completes files, like the fleet file flags of its
// siblings.
func TestGatewayDeployFleetCompletesFiles(t *testing.T) {
	isolateConfig(t)
	candidates, directive := complete(t, "gateway", "deploy", "--fleet", "")
	if directive != directiveFile {
		t.Errorf("--fleet completion directive = %q, want %q", directive, directiveFile)
	}
	_ = candidates
}

// A node's source outside the fleet file's directory cannot ride in the ZIP:
// the deploy must fail naming the node and the problem.
func TestGatewayDeploy_RejectsASourceOutsideTheFleetDirectory(t *testing.T) {
	isolateConfig(t)
	downloadBinaryFn = func(_ context.Context, _ string, dest string) error {
		return os.WriteFile(dest, []byte("#!/bin/sh\n"), 0o755)
	}
	buildBinaryFn = func(_ context.Context, _ string, dest string) error {
		return os.WriteFile(dest, []byte("#!/bin/sh\n"), 0o755)
	}
	t.Cleanup(func() {
		downloadBinaryFn = cloud.DownloadBinary
		buildBinaryFn = buildGatewayBinary
	})
	dir, fleetPath := gatewayFleetDir(t, "nodes:\n  - name: gpu-box\n    host: 192.168.1.10\n    port: 4242\n    file: ../escape/Spinloop\n")
	t.Chdir(dir)
	cfg, err := fleet.Load(fleetPath)
	if err != nil {
		t.Fatal(err)
	}
	stagingDir, err := stageGatewayAsset(context.Background(), cfg, fleetPath, "1.10.0", downloadBinaryFn, buildBinaryFn)
	if err == nil {
		os.RemoveAll(stagingDir)
		t.Fatal("a source outside the fleet directory should fail the staging")
	}
	if !strings.Contains(err.Error(), "gpu-box") {
		t.Errorf("error should name the node, got: %v", err)
	}
}

// A node with no file: — a subdirectory beside the fleet file — rides in the
// ZIP as a directory, not a single file.
func TestGatewayDeploy_SubdirectorySourceRidesInTheZip(t *testing.T) {
	isolateConfig(t)
	dir, fleetPath := gatewayFleetDir(t, "nodes:\n  - name: gpu-box\n    host: 192.168.1.10\n    port: 4242\n")
	// No file: field: the node's source is the gpu-box/ subdirectory beside the
	// fleet file. Move node1/ there, named after the node.
	if err := os.MkdirAll(filepath.Join(dir, "gpu-box"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, "node1", "Spinloop"), filepath.Join(dir, "gpu-box", "Spinloop")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(dir, "node1")); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	cfg, err := fleet.Load(fleetPath)
	if err != nil {
		t.Fatal(err)
	}
	downloadBinaryFn = func(_ context.Context, _ string, dest string) error {
		return os.WriteFile(dest, []byte("#!/bin/sh\n"), 0o755)
	}
	buildBinaryFn = func(_ context.Context, _ string, dest string) error {
		return os.WriteFile(dest, []byte("#!/bin/sh\n"), 0o755)
	}
	t.Cleanup(func() {
		downloadBinaryFn = cloud.DownloadBinary
		buildBinaryFn = buildGatewayBinary
	})
	stagingDir, err := stageGatewayAsset(context.Background(), cfg, fleetPath, "1.10.0", downloadBinaryFn, buildBinaryFn)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(stagingDir)

	zipPath := filepath.Join(stagingDir, "gateway.zip")
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	names := map[string]bool{}
	for _, f := range r.File {
		names[f.Name] = true
	}
	if !names["config/gpu-box/Spinloop"] {
		t.Errorf("the ZIP should carry the subdirectory source, has: %v", names)
	}
}

func TestGatewayDeployTokenFallsBackToOpenAIKey(t *testing.T) {
	clearGatewayTokens(t)
	t.Setenv("SPINLOOP_API_TOKEN", "daemon-token")
	t.Setenv("OPENAI_API_KEY", "fallback-token")
	token, err := resolveGatewayToken("")
	if err != nil || token != "fallback-token" {
		t.Fatalf("resolveGatewayToken() = %q, %v; want fallback-token", token, err)
	}
}

func TestGatewayDeployTokenReadsWorkingDirectoryDotEnv(t *testing.T) {
	for _, tt := range []struct {
		name     string
		dotenv   string
		flag     string
		env      string
		fallback string
		want     string
	}{
		{
			name:   "gateway token from dotenv",
			dotenv: "SPINLOOP_GATEWAY_API_TOKEN=dotenv-primary\nOPENAI_API_KEY=dotenv-fallback\n",
			want:   "dotenv-primary",
		},
		{
			name:   "fallback token from dotenv",
			dotenv: "OPENAI_API_KEY=dotenv-fallback\n",
			want:   "dotenv-fallback",
		},
		{
			name:   "exported gateway token beats dotenv",
			dotenv: "SPINLOOP_GATEWAY_API_TOKEN=dotenv-primary\n",
			env:    "exported-primary",
			want:   "exported-primary",
		},
		{
			name:     "exported fallback beats dotenv gateway token",
			dotenv:   "SPINLOOP_GATEWAY_API_TOKEN=dotenv-primary\n",
			fallback: "exported-fallback",
			want:     "exported-fallback",
		},
		{
			name:   "flag beats exported and dotenv tokens",
			dotenv: "SPINLOOP_GATEWAY_API_TOKEN=dotenv-primary\n",
			flag:   "flag-token",
			env:    "exported-primary",
			want:   "flag-token",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			clearGatewayTokens(t)
			dir := t.TempDir()
			t.Chdir(dir)
			mustWrite(t, ".env", tt.dotenv)
			t.Setenv("SPINLOOP_GATEWAY_API_TOKEN", tt.env)
			t.Setenv("OPENAI_API_KEY", tt.fallback)

			token, err := resolveGatewayToken(tt.flag)
			if err != nil || token != tt.want {
				t.Fatalf("resolveGatewayToken() = %q, %v; want %q", token, err, tt.want)
			}
		})
	}
}

// The token from --api-token wins over the environment.
func TestGatewayDeploy_ApiTokenFlagWins(t *testing.T) {
	isolateConfig(t)
	stubAWSEnv(t)
	steps := stubGatewaySeams(t)
	dir, fleetPath := gatewayFleetDir(t, "nodes:\n  - name: gpu-box\n    host: 192.168.1.10\n    port: 4242\n    file: node1/Spinloop\n")
	t.Chdir(dir)
	t.Setenv("SPINLOOP_GATEWAY_API_TOKEN", "env-token")

	if err := cmdGateway([]string{"deploy", "--fleet", fleetPath, "--api-token", "flag-token", "--yes"}); err != nil {
		t.Fatal(err)
	}
	deploySteps := gatewaySteps(steps)
	if len(deploySteps) == 0 {
		t.Fatalf("no cdk deploy step ran: %v", *steps)
	}
	found := false
	for _, e := range deploySteps[0].env {
		if e == "SPINLOOP_GATEWAY_API_TOKEN=flag-token" {
			found = true
		}
		if strings.Contains(e, "env-token") {
			t.Errorf("the env token reached the cdk step: %s", e)
		}
	}
	if !found {
		t.Errorf("the flag token should reach cdk as SPINLOOP_GATEWAY_API_TOKEN, got: %v", deploySteps[0].env)
	}
}

// runGatewayLambda rejects an unusable --max-request-bytes before touching
// the fleet file.
func TestGatewayLambdaRejectsABadMaxRequestBytes(t *testing.T) {
	if err := runGatewayLambda("", "tok", "", 0, 0); err == nil {
		t.Fatal("a zero --max-request-bytes should fail")
	} else if !strings.Contains(err.Error(), "--max-request-bytes") {
		t.Errorf("error should name the flag, got: %v", err)
	}
}

// A control plane whose outputs are missing (an older deploy) fails the deploy
// naming the fix, rather than rolling back the gateway stack at creation.
func TestGatewayDeploy_MissingControlPlaneOutputs(t *testing.T) {
	isolateConfig(t)
	stubAWSEnv(t)
	stubGatewaySeams(t)
	// The plane exists but predates the ARN outputs: the deploy must fail here,
	// naming the fix, before the ZIP is built.
	outputsFn = func(_ context.Context, _ aws.Config, stack string) (map[string]string, error) {
		if stack == controlPlaneStackName {
			return map[string]string{"StartUrl": "https://abc123.lambda-url.us-east-1.on.aws/"}, nil
		}
		return map[string]string{"GatewayUrl": "https://abc123.lambda-url.us-east-1.on.aws/"}, nil
	}
	dir, fleetPath := gatewayFleetDir(t, "nodes:\n  - name: gpu-box\n    host: 192.168.1.10\n    port: 4242\n    file: node1/Spinloop\n")
	t.Chdir(dir)
	t.Setenv("SPINLOOP_GATEWAY_API_TOKEN", "sekrit")

	err := cmdGateway([]string{"deploy", "--fleet", fleetPath, "--yes"})
	if err == nil {
		t.Fatal("a control plane without the ARN outputs should fail the deploy")
	}
	if !strings.Contains(err.Error(), "bootstrap") {
		t.Errorf("error should name bootstrap as the fix, got: %v", err)
	}
	if !strings.Contains(err.Error(), "StartFnArn") {
		t.Errorf("error should name the missing outputs, got: %v", err)
	}
}

// A control plane deployed before the env function was exported has every
// other output: the deploy fails naming EnvFnArn and bootstrap as the fix,
// rather than deploying a gateway that cannot read the nodes' keys.
func TestGatewayDeploy_PlaneWithoutTheEnvExport(t *testing.T) {
	isolateConfig(t)
	stubAWSEnv(t)
	stubGatewaySeams(t)
	full := outputsFn
	outputsFn = func(ctx context.Context, cfg aws.Config, stack string) (map[string]string, error) {
		out, err := full(ctx, cfg, stack)
		if stack == controlPlaneStackName {
			delete(out, "EnvFnArn")
		}
		return out, err
	}
	dir, fleetPath := gatewayFleetDir(t, "nodes:\n  - name: gpu-box\n    host: 192.168.1.10\n    port: 4242\n    file: node1/Spinloop\n")
	t.Chdir(dir)
	t.Setenv("SPINLOOP_GATEWAY_API_TOKEN", "sekrit")

	err := cmdGateway([]string{"deploy", "--fleet", fleetPath, "--yes"})
	if err == nil {
		t.Fatal("a control plane without the EnvFnArn output should fail the deploy")
	}
	for _, want := range []string{"EnvFnArn", "bootstrap"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error should name %q, got: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "StartFnArn") {
		t.Errorf("error should name only what is missing, got: %v", err)
	}
}
