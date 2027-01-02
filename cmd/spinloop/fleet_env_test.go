// SPINLOOP_FLEET: the fleet file every command that takes --fleet names when
// the flag is absent. These tests drive the command seams the way a user
// drives the CLI — the variable set with t.Setenv, competing fleet files in
// the working directory — and read the output or the failure to see which
// file was acted on.

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/fleet"
)

// env-node, dir-node and flag-node say which fleet file a command acted on:
// the variable's, the working directory's, and the --fleet flag's.
const (
	envFleetBody  = "nodes:\n  - name: env-node\n    host: 127.0.0.1\n    port: 1\n"
	dirFleetBody  = "nodes:\n  - name: dir-node\n    host: 127.0.0.1\n    port: 1\n"
	flagFleetBody = "nodes:\n  - name: flag-node\n    host: 127.0.0.1\n    port: 1\n"
)

// The flag beats the variable: --fleet names the fleet acted on, and neither
// the variable's file nor the working directory's is read.
func TestStatusFlagBeatsTheFleetVariable(t *testing.T) {
	isolateConfig(t)
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, fleet.DefaultFile), dirFleetBody)
	mustWrite(t, filepath.Join(dir, "cluster.yaml"), envFleetBody)
	mustWrite(t, filepath.Join(dir, "other.yaml"), flagFleetBody)
	t.Chdir(dir)
	t.Setenv("SPINLOOP_FLEET", filepath.Join(dir, "cluster.yaml"))

	out := captureStdout(t, func() {
		if err := cmdStatus([]string{"--fleet", filepath.Join(dir, "other.yaml")}); err != nil {
			t.Errorf("cmdStatus returned %v", err)
		}
	})
	if !strings.Contains(out, "flag-node") {
		t.Errorf("the flag's fleet should be the one acted on, got:\n%s", out)
	}
	if strings.Contains(out, "env-node") || strings.Contains(out, "dir-node") {
		t.Errorf("neither the variable's nor the directory's fleet should be acted on, got:\n%s", out)
	}
}

// The variable beats the working directory's file: the two name different
// nodes, so the row proves which was read.
func TestStatusVariableBeatsTheDirectoryFile(t *testing.T) {
	isolateConfig(t)
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, fleet.DefaultFile), dirFleetBody)
	mustWrite(t, filepath.Join(dir, "cluster.yaml"), envFleetBody)
	t.Chdir(dir)
	t.Setenv("SPINLOOP_FLEET", "cluster.yaml")

	out := captureStdout(t, func() {
		if err := cmdStatus(nil); err != nil {
			t.Errorf("cmdStatus returned %v", err)
		}
	})
	if !strings.Contains(out, "env-node") {
		t.Errorf("the variable's fleet should be the one acted on, got:\n%s", out)
	}
	if strings.Contains(out, "dir-node") {
		t.Errorf("the directory's fleet should not be acted on, got:\n%s", out)
	}
}

// An empty variable changes nothing: the working directory's fleet.yaml is
// used, exactly as before. (An unset variable is the suite's standing state —
// every other test runs without it.)
func TestStatusEmptyVariableChangesNothing(t *testing.T) {
	isolateConfig(t)
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, fleet.DefaultFile), dirFleetBody)
	mustWrite(t, filepath.Join(dir, "cluster.yaml"), envFleetBody)
	t.Chdir(dir)
	t.Setenv("SPINLOOP_FLEET", "")

	out := captureStdout(t, func() {
		if err := cmdStatus(nil); err != nil {
			t.Errorf("cmdStatus returned %v", err)
		}
	})
	if !strings.Contains(out, "dir-node") {
		t.Errorf("the directory's fleet should be the one acted on, got:\n%s", out)
	}
	if strings.Contains(out, "env-node") {
		t.Errorf("an empty variable should not name a fleet, got:\n%s", out)
	}
}

// The variable counts as a stated fleet for --node: the name narrows within
// the file it names, and a name the file lacks fails naming the file — even
// when the plane holds the name, because the plane answers only a discovered
// fleet.
func TestStatusNodeNarrowsWithinTheVariableNamedFile(t *testing.T) {
	isolateConfig(t)
	registerTargetCloudNode(t, "prod")
	dir := t.TempDir()
	cluster := filepath.Join(dir, "cluster.yaml")
	mustWrite(t, cluster, envFleetBody)
	t.Chdir(dir) // no fleet.yaml in the directory
	t.Setenv("SPINLOOP_FLEET", cluster)

	err := cmdStatus([]string{"--node", "prod"})
	if err == nil {
		t.Fatal("--node prod should fail: the variable's file is the stated fleet")
	}
	if !strings.Contains(err.Error(), "no node of") {
		t.Errorf("the failure should be the named file's refusal, not a plane lookup, got %v", err)
	}
	for _, want := range []string{"prod", cluster, "env-node"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
}

// The variable feeds metrics the same way it feeds status.
func TestMetricsVariableNamesTheFleet(t *testing.T) {
	isolateConfig(t)
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, fleet.DefaultFile), dirFleetBody)
	mustWrite(t, filepath.Join(dir, "cluster.yaml"), envFleetBody)
	t.Chdir(dir)
	t.Setenv("SPINLOOP_FLEET", "cluster.yaml")

	out := captureStdout(t, func() {
		if err := cmdMetrics(nil); err != nil {
			t.Errorf("cmdMetrics returned %v", err)
		}
	})
	if !strings.Contains(out, "env-node") {
		t.Errorf("the variable's fleet should be the one sampled, got:\n%s", out)
	}
	if strings.Contains(out, "dir-node") {
		t.Errorf("the directory's fleet should not be sampled, got:\n%s", out)
	}
}

// The variable feeds logs, and -f on logs is still --follow, not a fleet
// flag: with no fleet in force the command fails for want of one, which is
// only reachable if -f was consumed as follow.
func TestLogsVariableNamesTheFleet(t *testing.T) {
	isolateConfig(t)
	dir := t.TempDir()
	cluster := filepath.Join(dir, "cluster.yaml")
	mustWrite(t, cluster, envFleetBody)
	t.Chdir(dir) // no fleet.yaml in the directory

	t.Setenv("SPINLOOP_FLEET", "")
	err := cmdLogs(nil)
	if err == nil || !strings.Contains(err.Error(), "no fleet at") {
		t.Errorf("with no variable and no fleet.yaml, want the missing-fleet failure, got %v", err)
	}
	err = cmdLogs([]string{"-f"})
	if err == nil || !strings.Contains(err.Error(), "no fleet at") {
		t.Errorf("-f should mean --follow, not a fleet flag: want the missing-fleet failure, got %v", err)
	}

	t.Setenv("SPINLOOP_FLEET", cluster)
	out := captureStdout(t, func() {
		if err := cmdLogs(nil); err != nil {
			t.Errorf("cmdLogs with SPINLOOP_FLEET returned %v", err)
		}
	})
	if !strings.Contains(out, "env-node") {
		t.Errorf("the variable's fleet's node should be read, got:\n%s", out)
	}
	if strings.Contains(out, "dir-node") {
		t.Errorf("there is no directory fleet to read here, got:\n%s", out)
	}
}

// The variable feeds fleet route: the report names the file the variable
// names, and a gateway section in it is reported as such.
func TestFleetRouteVariableNamesTheFleet(t *testing.T) {
	isolateConfig(t)
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "Spinloop"), "PROVIDER llamacpp\nMODEL qwen3-27b\n")
	cluster := filepath.Join(dir, "cluster.yaml")
	mustWrite(t, cluster, "gateway:\n  url: http://env-gw.internal:4000\n"+envFleetBody)
	t.Chdir(dir)
	t.Setenv("SPINLOOP_FLEET", cluster)

	out := captureStdout(t, func() {
		if err := cmdFleet([]string{"route"}); err != nil {
			t.Errorf("cmdFleet route returned %v", err)
		}
	})
	if !strings.Contains(out, cluster) {
		t.Errorf("the report should name the variable's fleet file, got:\n%s", out)
	}
	if !strings.Contains(out, "names a gateway") {
		t.Errorf("the report should say the fleet names a gateway, got:\n%s", out)
	}
}

// With no fleet in force, the route refusal names every way to give one: the
// flag, the variable, and the node.
func TestFleetRouteNoFleetNamesTheVariable(t *testing.T) {
	isolateConfig(t)
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "Spinloop"), "PROVIDER llamacpp\nMODEL qwen3-27b\n")
	t.Chdir(dir)
	t.Setenv("SPINLOOP_FLEET", "")

	err := cmdFleet([]string{"route"})
	if err == nil {
		t.Fatal("route with no fleet in force should fail")
	}
	for _, want := range []string{"--fleet", "SPINLOOP_FLEET", "--node"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
}

// The variable narrows fleet stop within the file it names: a name the file
// lacks fails naming the file with no fall-through to the plane, and a name
// the file holds is driven.
func TestFleetStopVariableNarrowsWithinTheNamedFile(t *testing.T) {
	isolateConfig(t)
	registerTargetCloudNode(t, "ghost")
	dir := t.TempDir()
	cluster := filepath.Join(dir, "cluster.yaml")
	mustWrite(t, cluster, envFleetBody)
	t.Chdir(dir)
	t.Setenv("SPINLOOP_FLEET", cluster)

	err := cmdFleet([]string{"stop", "--node", "ghost"})
	if err == nil {
		t.Fatal("--node ghost should fail: the variable's file is the stated fleet")
	}
	if !strings.Contains(err.Error(), "no node of") || !strings.Contains(err.Error(), cluster) {
		t.Errorf("the failure should be the named file's refusal, got %v", err)
	}

	// The dead node's outcome names it: the drive reached the variable's file.
	out := captureStdout(t, func() {
		_ = cmdFleet([]string{"stop", "env-node"})
	})
	if !strings.Contains(out, "env-node") {
		t.Errorf("the variable's fleet's node should be driven, got:\n%s", out)
	}
}

// The variable feeds the factory's gateway lookup: the file it names
// supplies the gateway section and its token variable. Without it, the
// working directory's (absent) fleet.yaml is what fails.
func TestFactoryVariableNamesTheFleetFile(t *testing.T) {
	isolateConfig(t)
	t.Setenv("ORCH_ENV_TOKEN", "")
	t.Setenv("OPENAI_API_KEY", "")
	node := newRoutableNode(t, "qwen3-27b", true, 300)
	dir := t.TempDir()
	t.Chdir(dir)
	mustWrite(t, "work.yaml", "- id: a\n  prompt: do\n  dir: .\n")
	cluster := filepath.Join(dir, "cluster.yaml")
	mustWrite(t, cluster, "gateway:\n  url: http://gw:4000\n  tokenEnv: ORCH_ENV_TOKEN\nnodes:\n"+node.entry("gpu-box"))

	t.Setenv("SPINLOOP_FLEET", "")
	err := cmdFactory(nil)
	if err == nil || !strings.Contains(err.Error(), fleet.DefaultFile) {
		t.Errorf("without the variable, the working directory's fleet.yaml should be what fails, got %v", err)
	}

	t.Setenv("SPINLOOP_FLEET", cluster)
	err = cmdFactory(nil)
	if err == nil || !strings.Contains(err.Error(), "ORCH_ENV_TOKEN") {
		t.Errorf("the variable's file's gateway section should be in force, got %v", err)
	}
}

// The foreground gateway serves the file the variable names: the directory's
// fleet.yaml resolves cleanly, the variable's fails the token check, so only
// that failure proves which file was served.
func TestGatewayServesTheVariableNamedFleet(t *testing.T) {
	isolateConfig(t)
	clearGatewayTokens(t)
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, fleet.DefaultFile), dirFleetBody)
	mustWrite(t, filepath.Join(dir, "cluster.yaml"),
		"nodes:\n  - name: env-node\n    host: 127.0.0.1\n    port: 1\n    tokenEnv: GW_ENV_TOKEN_UNSET\n")
	t.Chdir(dir)
	t.Setenv("SPINLOOP_FLEET", "cluster.yaml")

	err := cmdGateway(nil)
	if err == nil {
		t.Fatal("the gateway should fail on the variable's file's unset token")
	}
	if !strings.Contains(err.Error(), "env-node") || !strings.Contains(err.Error(), "GW_ENV_TOKEN_UNSET") {
		t.Errorf("the failure should be the variable's file's, got %v", err)
	}
	if strings.Contains(err.Error(), "dir-node") {
		t.Errorf("the directory's fleet should not be the one served, got %v", err)
	}
}

// The deploy's required fleet file comes from the variable when the flag is
// absent: the dry-run plan names the file the variable names, and runs
// nothing.
func TestGatewayDeployDryRunUsesTheVariableNamedFleet(t *testing.T) {
	isolateConfig(t)
	stubAWSEnv(t)
	steps := stubGatewaySeams(t)
	dir, _ := gatewayFleetDir(t, "nodes:\n  - name: gpu-box\n    host: 192.168.1.10\n    port: 4242\n    file: node1/Spinloop\n")
	cluster := filepath.Join(dir, "cluster.yaml")
	mustWrite(t, cluster, "nodes:\n  - name: gpu-box\n    host: 192.168.1.10\n    port: 4242\n    file: node1/Spinloop\n")
	t.Chdir(dir)
	t.Setenv("SPINLOOP_GATEWAY_API_TOKEN", "sekrit")
	t.Setenv("SPINLOOP_FLEET", cluster)

	out := captureStderr(t, func() {
		if err := cmdGateway([]string{"deploy", "--dry-run"}); err != nil {
			t.Fatalf("deploy with SPINLOOP_FLEET returned %v", err)
		}
	})
	if !strings.Contains(out, "cluster.yaml") {
		t.Errorf("the plan should name the variable's fleet file, got:\n%s", out)
	}
	if len(*steps) != 0 {
		t.Errorf("--dry-run should run no commands, got %v", *steps)
	}
}

func TestGatewayDeployDryRunUsesTheWorkingDirectoryFleet(t *testing.T) {
	isolateConfig(t)
	stubAWSEnv(t)
	steps := stubGatewaySeams(t)
	dir, _ := gatewayFleetDir(t, "nodes:\n  - name: gpu-box\n    host: 192.168.1.10\n    port: 4242\n    file: node1/Spinloop\n")
	t.Chdir(dir)
	t.Setenv("SPINLOOP_GATEWAY_API_TOKEN", "sekrit")
	t.Setenv("SPINLOOP_FLEET", "")

	out := captureStderr(t, func() {
		if err := cmdGateway([]string{"deploy", "--dry-run"}); err != nil {
			t.Fatalf("deploy with the working directory fleet returned %v", err)
		}
	})
	if !strings.Contains(out, "fleet.yaml") {
		t.Errorf("the plan should name the working directory's fleet file, got:\n%s", out)
	}
	if len(*steps) != 0 {
		t.Errorf("--dry-run should run no commands, got %v", *steps)
	}
}

func TestGatewayDeployResolvesFleetPathBeforeLoading(t *testing.T) {
	isolateConfig(t)
	stubAWSEnv(t)
	steps := stubGatewaySeams(t)
	dir, _ := gatewayFleetDir(t, "nodes:\n  - name: gpu-box\n    host: 192.168.1.10\n    port: 4242\n    file: node1/Spinloop\n")
	t.Chdir(dir)
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Skipf("symlinks are not available: %v", err)
	}
	t.Setenv("SPINLOOP_GATEWAY_API_TOKEN", "sekrit")
	t.Setenv("SPINLOOP_FLEET", "")

	out := captureStderr(t, func() {
		if err := cmdGateway([]string{"deploy", "--fleet", "link/../fleet.yaml", "--dry-run"}); err != nil {
			t.Fatalf("deploy with a cleaned fleet path returned %v", err)
		}
	})
	if !strings.Contains(out, "fleet.yaml") {
		t.Errorf("the plan should name the resolved fleet file, got:\n%s", out)
	}
	if len(*steps) != 0 {
		t.Errorf("--dry-run should run no commands, got %v", *steps)
	}
}

// Neither the flag nor the variable fails the deploy naming both ways.
func TestGatewayDeployNeitherFlagNorVariableNamesBoth(t *testing.T) {
	isolateConfig(t)
	stubAWSEnv(t)
	stubGatewaySeams(t)
	t.Chdir(t.TempDir())
	t.Setenv("SPINLOOP_FLEET", "")
	err := cmdGateway([]string{"deploy", "--dry-run"})
	if err == nil {
		t.Fatal("deploy with neither --fleet nor SPINLOOP_FLEET should fail")
	}
	for _, want := range []string{"fleet.yaml", "--fleet", "SPINLOOP_FLEET"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "--node") {
		t.Errorf("deploy's error should not recommend the unsupported --node flag, got: %v", err)
	}
}

// The variable feeds gateway status: the directory's fleet.yaml names a
// gateway, the variable's does not, so only the variable's file's failure
// proves which was read.
func TestGatewayStatusReadsTheVariableNamedFleetFile(t *testing.T) {
	isolateConfig(t)
	stubPlaneUnresolvable(t)
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, fleet.DefaultFile),
		"gateway:\n  url: http://gw.internal:4000\nnodes:\n  - name: dir-node\n    host: 127.0.0.1\n    port: 1\n")
	mustWrite(t, filepath.Join(dir, "cluster.yaml"), dirFleetBody)
	t.Chdir(dir)
	t.Setenv("SPINLOOP_FLEET", "cluster.yaml")

	err := cmdGateway([]string{"status"})
	if err == nil {
		t.Fatal("status should fail on the variable's file's missing gateway section")
	}
	if !strings.Contains(err.Error(), "cluster.yaml") {
		t.Errorf("the failure should name the variable's fleet file, got %v", err)
	}
	if strings.Contains(err.Error(), fleet.DefaultFile) {
		t.Errorf("the directory's fleet should not be the one read, got %v", err)
	}
}

// The gateway logs signpost carries the variable's path as the fleet in
// play, so the command it names can be run verbatim.
func TestGatewayLogsSignpostCarriesTheVariableNamedFleet(t *testing.T) {
	t.Setenv("SPINLOOP_FLEET", "./cluster.yaml")
	err := cmdGateway([]string{"logs"})
	if err == nil {
		t.Fatal("gateway logs succeeded without pointing anywhere")
	}
	if want := "spinloop logs --node gateway --fleet ./cluster.yaml"; !strings.Contains(err.Error(), want) {
		t.Errorf("err = %v, does not name %q", err, want)
	}
	if strings.Contains(err.Error(), fleet.DefaultFile) {
		t.Errorf("err = %v, still names the default file beside the variable's", err)
	}
}

// A launch routes through the file the variable names: the directory's
// fleet.yaml names a different gateway, so only the variable's file's
// address in the launch proves which was routed.
func TestCodeLaunchRoutesThroughTheVariableNamedFleet(t *testing.T) {
	isolateConfig(t)
	t.Setenv("CODE_ENV_GW_TOKEN", "env-token")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("OPENAI_BASE_URL", "")
	argsFile := filepath.Join(t.TempDir(), "args")
	envFile := filepath.Join(t.TempDir(), "env")
	stubHarnessBinaryWithEnv(t, argsFile, envFile)

	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, fleet.DefaultFile),
		"gateway:\n  url: http://dir-gw.internal:4000\n  tokenEnv: CODE_ENV_GW_TOKEN\nnodes:\n  - name: dir-node\n    host: 127.0.0.1\n    port: 1\n")
	mustWrite(t, filepath.Join(dir, "cluster.yaml"),
		"gateway:\n  url: http://env-gw.internal:4000\n  tokenEnv: CODE_ENV_GW_TOKEN\nnodes:\n  - name: env-node\n    host: 127.0.0.1\n    port: 1\n")
	mustWrite(t, filepath.Join(dir, "Spinloop"), "PROVIDER llamacpp\nMODEL qwen3-27b\n")
	t.Chdir(dir)
	t.Setenv("SPINLOOP_FLEET", "cluster.yaml")

	stderr := captureStderr(t, func() {
		captureStdout(t, func() {
			if err := cmdCode([]string{"-O"}); err != nil {
				t.Fatalf("cmdCode: %v", err)
			}
		})
	})
	if !strings.Contains(stderr, "Routing at http://env-gw.internal:4000/v1") {
		t.Errorf("the launch should route at the variable's fleet's gateway, got:\n%s", stderr)
	}
	if strings.Contains(stderr, "dir-gw") {
		t.Errorf("the directory's fleet should not be routed, got:\n%s", stderr)
	}
	if _, err := os.ReadFile(argsFile); err != nil {
		t.Fatalf("the harness was not launched: %v", err)
	}
}

// The Lambda-hosted gateway keeps its own chain: SPINLOOP_FLEET_PATH names
// the file the function serves, and the CLI's variable — set in the operator's
// shell, never in the function's environment — must not reach it.
func TestLambdaGatewayIgnoresTheCliFleetVariable(t *testing.T) {
	isolateConfig(t)
	t.Setenv("SPINLOOP_LAMBDA", "1")
	clearGatewayTokens(t)
	functionFile := filepath.Join(t.TempDir(), "fleet.yaml")
	cliFile := filepath.Join(t.TempDir(), "cluster.yaml")
	t.Setenv("SPINLOOP_FLEET_PATH", functionFile)
	t.Setenv("SPINLOOP_FLEET", cliFile)

	err := run([]string{})
	if err == nil {
		t.Fatal("the Lambda entrypoint should fail the same way the foreground gateway does")
	}
	if !strings.Contains(err.Error(), functionFile) {
		t.Errorf("the failure should name SPINLOOP_FLEET_PATH's file, got %v", err)
	}
	if strings.Contains(err.Error(), cliFile) {
		t.Errorf("SPINLOOP_FLEET should not reach the Lambda gateway, got %v", err)
	}
}
