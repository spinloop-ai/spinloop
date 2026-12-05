package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// recordedCall is one `agentcore <args...>` invocation as the seam saw it:
// the arguments, and the bytes piped to the CLI's stdin.
type recordedCall struct {
	Args  []string
	Stdin []byte
}

// stubRuntimeSeams wires the deploy seams to hermetic fakes: no AWS, no
// CLI, no network. It returns a pointer to the recorded invocations. The
// credential provider does not exist yet, so the get fails and the create
// succeeds — the fresh-deploy path.
func stubRuntimeSeams(t *testing.T) *[]recordedCall {
	t.Helper()
	var calls []recordedCall

	origStep, origCapture, origCaptureStdin := runRuntimeStep, runRuntimeCapture, runRuntimeCaptureStdin
	t.Cleanup(func() {
		runRuntimeStep, runRuntimeCapture, runRuntimeCaptureStdin = origStep, origCapture, origCaptureStdin
	})

	runRuntimeCaptureStdin = func(_ string, args []string, stdin []byte) (string, error) {
		calls = append(calls, recordedCall{Args: args, Stdin: stdin})
		if strings.Contains(strings.Join(args, " "), " get ") {
			return "", errors.New("not found")
		}
		return `{"name":"strands-gateway","credentialProviderArn":"arn:aws:bedrock-agentcore:us-east-1:1:token-vault/default/apikeycredentialprovider/strands-gateway"}`, nil
	}
	runRuntimeStep = func(_ string, args []string, stdin []byte) error {
		calls = append(calls, recordedCall{Args: args, Stdin: stdin})
		return nil
	}
	runRuntimeCapture = func(_ string, _ []string) (string, error) {
		return `{"harnesses":[{"name":"strands","arn":"arn:aws:bedrock-agentcore:us-east-1:1:harness/strands-abc123"}]}`, nil
	}
	return &calls
}

// stubRuntimeSeamsExisting is stubRuntimeSeams for a project whose credential
// provider already exists: the get succeeds and the update refreshes the
// secret to the current token.
func stubRuntimeSeamsExisting(t *testing.T) *[]recordedCall {
	t.Helper()
	var calls []recordedCall

	origStep, origCapture, origCaptureStdin := runRuntimeStep, runRuntimeCapture, runRuntimeCaptureStdin
	t.Cleanup(func() {
		runRuntimeStep, runRuntimeCapture, runRuntimeCaptureStdin = origStep, origCapture, origCaptureStdin
	})

	runRuntimeCaptureStdin = func(_ string, args []string, stdin []byte) (string, error) {
		calls = append(calls, recordedCall{Args: args, Stdin: stdin})
		if strings.Contains(strings.Join(args, " "), " get ") {
			return `{"name":"strands-gateway","credentialProviderArn":"arn:aws:bedrock-agentcore:us-east-1:1:token-vault/default/apikeycredentialprovider/strands-gateway"}`, nil
		}
		return "", errors.New("unexpected call")
	}
	runRuntimeStep = func(_ string, args []string, stdin []byte) error {
		calls = append(calls, recordedCall{Args: args, Stdin: stdin})
		return nil
	}
	runRuntimeCapture = func(_ string, _ []string) (string, error) {
		return `{"harnesses":[{"name":"strands","arn":"arn:aws:bedrock-agentcore:us-east-1:1:harness/strands-abc123"}]}`, nil
	}
	return &calls
}

// runtimeProject writes a directory carrying the registry marker, so
// ValidateProject accepts it.
func runtimeProject(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "agentcore"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agentcore", "agentcore.json"), []byte(`{"name":"p"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// runtimeFleet writes a fleet file naming a gateway section, and sets the
// token variable the section names, so the deploy resolves the gateway it
// carries. It returns the file's path.
func runtimeFleet(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "fleet.yaml")
	content := `gateway:
  url: https://abc123.lambda-url.us-east-1.on.aws
  tokenEnv: FLEET_GATEWAY_TOKEN

nodes:
  - name: qwen
    kind: cloud
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLEET_GATEWAY_TOKEN", "the-gateway-token")
	return path
}

func TestRuntimeDeploy_HappyPath(t *testing.T) {
	calls := stubRuntimeSeams(t)
	dir := runtimeProject(t)
	fleetPath := runtimeFleet(t)

	stdout := captureStdout(t, func() {
		if err := runRuntimeDeploy(dir, "strands", fleetPath, "qwen3.6-27b", "", "", "on", 0, 0, 0); err != nil {
			t.Fatalf("runRuntimeDeploy: %v", err)
		}
	})

	// The get (which misses), the create, the add harness and the deploy — the
	// credential provider is created ahead of the harness, the harness is
	// added carrying its ARN, and the deploy provisions the project.
	if len(*calls) != 4 {
		t.Fatalf("CLI invocations = %d, want 4 (get, create, add harness, deploy): %v", len(*calls), *calls)
	}
	create := strings.Join((*calls)[1].Args, " ")
	if !strings.Contains(create, "identity api-key-credential-provider create --name strands-gateway --api-key -") {
		t.Errorf("create invocation = %q", create)
	}
	// The gateway's token is piped to the credential provider's create — never
	// passed as an argument.
	if (*calls)[1].Stdin == nil || string((*calls)[1].Stdin) != "the-gateway-token" {
		t.Errorf("create invocation should carry the gateway token on stdin: %v", (*calls)[1].Stdin)
	}
	add := strings.Join((*calls)[2].Args, " ")
	if !strings.Contains(add, "add harness --name strands --model") {
		t.Errorf("add invocation = %q", add)
	}
	if !strings.Contains(add, `"provider":"lite_llm"`) || !strings.Contains(add, `"modelId":"qwen3.6-27b"`) || !strings.Contains(add, `"apiBase":"https://abc123.lambda-url.us-east-1.on.aws/v1"`) {
		t.Errorf("add invocation should carry the lite_llm model config: %q", add)
	}
	if !strings.Contains(add, `"apiKeyArn":"arn:aws:bedrock-agentcore:us-east-1:1:token-vault/default/apikeycredentialprovider/strands-gateway"`) {
		t.Errorf("add invocation should carry the credential provider ARN: %q", add)
	}
	if !strings.Contains(add, `--memory {"managedMemoryConfiguration":{}}`) {
		t.Errorf("add invocation should carry the managed memory config by default: %q", add)
	}
	if strings.Contains(add, "--api-key") {
		t.Errorf("add invocation should not pass --api-key: %q", add)
	}
	for _, call := range *calls {
		joined := strings.Join(call.Args, " ")
		if strings.Contains(joined, "the-gateway-token") {
			t.Errorf("the token never appears in the arguments: %v", call.Args)
		}
	}
	if (*calls)[3].Args[0] != "deploy" {
		t.Errorf("fourth invocation = %v, want deploy", (*calls)[3].Args)
	}
	if !strings.Contains(stdout, "Deployed harness \"strands\"") {
		t.Errorf("output missing the deployed-harness line:\n%s", stdout)
	}
	if !strings.Contains(stdout, "https://abc123.lambda-url.us-east-1.on.aws/v1") {
		t.Errorf("output missing the gateway the harness carries:\n%s", stdout)
	}
	if !strings.Contains(stdout, "--dispatch-agentcore-harness strands") {
		t.Errorf("output missing the dispatch guidance:\n%s", stdout)
	}
	if !strings.Contains(stdout, "arn:aws:bedrock-agentcore:us-east-1:1:harness/strands-abc123") {
		t.Errorf("output missing the ARN:\n%s", stdout)
	}
}

func TestRuntimeDeploy_PassesEverythingThrough(t *testing.T) {
	calls := stubRuntimeSeams(t)
	dir := runtimeProject(t)
	fleetPath := runtimeFleet(t)

	captureStdout(t, func() {
		if err := runRuntimeDeploy(dir, "strands", fleetPath, "qwen3.6-27b", "You are a helpful assistant.", `[{"url":"https://github.com/anthropics/skills.git","path":"skills/docx"}]`, "on", 15, 20000, 300); err != nil {
			t.Fatalf("runRuntimeDeploy: %v", err)
		}
	})
	joined := strings.Join((*calls)[2].Args, " ")
	for _, want := range []string{
		"--system-prompt You are a helpful assistant.",
		"--skills",
		"--max-iterations 15",
		"--max-tokens 20000",
		"--timeout-seconds 300",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("add invocation missing %q:\n%s", want, joined)
		}
	}
}

func TestRuntimeDeploy_URLCarryingPathIsUsedAsIs(t *testing.T) {
	calls := stubRuntimeSeams(t)
	dir := runtimeProject(t)
	fleetPath := filepath.Join(t.TempDir(), "fleet.yaml")
	content := `gateway:
  url: https://gw.example.com/v1
  tokenEnv: FLEET_GATEWAY_TOKEN

nodes:
  - name: qwen
    kind: cloud
`
	if err := os.WriteFile(fleetPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLEET_GATEWAY_TOKEN", "the-gateway-token")

	captureStdout(t, func() {
		if err := runRuntimeDeploy(dir, "strands", fleetPath, "qwen3.6-27b", "", "", "on", 0, 0, 0); err != nil {
			t.Fatalf("runRuntimeDeploy: %v", err)
		}
	})
	joined := strings.Join((*calls)[2].Args, " ")
	if !strings.Contains(joined, `"apiBase":"https://gw.example.com/v1"`) {
		t.Errorf("a URL carrying a path should be used as-is, not /v1-appended: %q", joined)
	}
}

func TestRuntimeDeploy_RequiresProject(t *testing.T) {
	if err := runRuntimeDeploy("", "strands", "", "m", "", "", "on", 0, 0, 0); err == nil {
		t.Error("deploy with no project should fail")
	}
}

func TestRuntimeDeploy_RejectsNonProject(t *testing.T) {
	dir := t.TempDir() // no agentcore markers
	err := runRuntimeDeploy(dir, "strands", "", "m", "", "", "on", 0, 0, 0)
	if err == nil {
		t.Fatal("deploy into a non-project directory should fail")
	}
	if !strings.Contains(err.Error(), "agentcore/agentcore.json") {
		t.Errorf("error should name the markers: %v", err)
	}
}

func TestRuntimeDeploy_RejectsBadName(t *testing.T) {
	dir := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	for _, name := range []string{"", "1bad", "has-dash", "with space"} {
		if err := runRuntimeDeploy(dir, name, fleetPath, "m", "", "", "on", 0, 0, 0); err == nil {
			t.Errorf("name %q should be rejected", name)
		}
	}
}

func TestRuntimeDeploy_RequiresModel(t *testing.T) {
	dir := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	err := runRuntimeDeploy(dir, "strands", fleetPath, "", "", "", "on", 0, 0, 0)
	if err == nil {
		t.Error("deploy without a model should fail")
	}
	if !strings.Contains(err.Error(), "--model") {
		t.Errorf("error should name the flag: %v", err)
	}
}

func TestRuntimeDeploy_RejectsMissingGatewaySection(t *testing.T) {
	stubRuntimeSeams(t)
	dir := runtimeProject(t)
	fleetPath := filepath.Join(t.TempDir(), "fleet.yaml")
	if err := os.WriteFile(fleetPath, []byte("nodes:\n  - name: qwen\n    kind: cloud\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := runRuntimeDeploy(dir, "strands", fleetPath, "m", "", "", "on", 0, 0, 0)
	if err == nil {
		t.Fatal("deploy against a fleet file with no gateway section should fail")
	}
	if !strings.Contains(err.Error(), "no gateway") {
		t.Errorf("error should name the missing gateway: %v", err)
	}
}

func TestRuntimeDeploy_RejectsMissingFleetFile(t *testing.T) {
	stubRuntimeSeams(t)
	dir := runtimeProject(t)
	err := runRuntimeDeploy(dir, "strands", filepath.Join(t.TempDir(), "nope.yaml"), "m", "", "", "on", 0, 0, 0)
	if err == nil {
		t.Fatal("deploy against a missing fleet file should fail")
	}
}

func TestRuntimeDeploy_RejectsUnresolvableToken(t *testing.T) {
	stubRuntimeSeams(t)
	dir := runtimeProject(t)
	fleetPath := filepath.Join(t.TempDir(), "fleet.yaml")
	content := `gateway:
  url: https://abc123.lambda-url.us-east-1.on.aws
  tokenEnv: UNSET_GATEWAY_TOKEN

nodes:
  - name: qwen
    kind: cloud
`
	if err := os.WriteFile(fleetPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	err := runRuntimeDeploy(dir, "strands", fleetPath, "m", "", "", "on", 0, 0, 0)
	if err == nil {
		t.Fatal("deploy with an unresolvable gateway token should fail")
	}
	if !strings.Contains(err.Error(), "UNSET_GATEWAY_TOKEN") {
		t.Errorf("error should name the variable the token is read under: %v", err)
	}
}

func TestRuntimeDeploy_RejectsBadSkills(t *testing.T) {
	stubRuntimeSeams(t)
	dir := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	err := runRuntimeDeploy(dir, "strands", fleetPath, "m", "", "not json", "on", 0, 0, 0)
	if err == nil {
		t.Error("deploy with a non-JSON skills string should fail")
	}
	if !strings.Contains(err.Error(), "--skills") {
		t.Errorf("error should name the flag: %v", err)
	}
}

func TestRuntimeDeploy_MemoryOff(t *testing.T) {
	calls := stubRuntimeSeams(t)
	dir := runtimeProject(t)
	fleetPath := runtimeFleet(t)

	captureStdout(t, func() {
		if err := runRuntimeDeploy(dir, "strands", fleetPath, "qwen3.6-27b", "", "", "off", 0, 0, 0); err != nil {
			t.Fatalf("runRuntimeDeploy: %v", err)
		}
	})
	// get, create, add harness, deploy — the add invocation carries the
	// disabled memory config.
	if len(*calls) != 4 {
		t.Fatalf("CLI invocations = %d, want 4: %v", len(*calls), *calls)
	}
	add := strings.Join((*calls)[2].Args, " ")
	if !strings.Contains(add, `--memory {"disabled":{}}`) {
		t.Errorf("add invocation should carry the disabled memory config: %q", add)
	}
	if strings.Contains(add, "managedMemoryConfiguration") {
		t.Errorf("add invocation should not carry the managed memory config: %q", add)
	}
}

func TestRuntimeDeploy_RejectsBadMemory(t *testing.T) {
	calls := stubRuntimeSeams(t)
	dir := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	err := runRuntimeDeploy(dir, "strands", fleetPath, "m", "", "", "maybe", 0, 0, 0)
	if err == nil {
		t.Error("deploy with an invalid --memory value should fail")
	}
	if !strings.Contains(err.Error(), "--memory") || !strings.Contains(err.Error(), "on or off") {
		t.Errorf("error should name the flag and its values: %v", err)
	}
	// The bad value is rejected before any AWS call is made.
	if len(*calls) != 0 {
		t.Errorf("no CLI invocations should be made for an invalid --memory: %v", *calls)
	}
}

func TestRuntimeDeploy_CLIFailureSurfaces(t *testing.T) {
	origStep, origCapture, origCaptureStdin := runRuntimeStep, runRuntimeCapture, runRuntimeCaptureStdin
	t.Cleanup(func() {
		runRuntimeStep, runRuntimeCapture, runRuntimeCaptureStdin = origStep, origCapture, origCaptureStdin
	})
	runRuntimeCaptureStdin = func(_ string, args []string, _ []byte) (string, error) {
		if strings.Contains(strings.Join(args, " "), " get ") {
			return "", errors.New("not found")
		}
		return `{"name":"strands-gateway","credentialProviderArn":"arn:aws:bedrock-agentcore:us-east-1:1:token-vault/default/apikeycredentialprovider/strands-gateway"}`, nil
	}
	runRuntimeCapture = func(_ string, _ []string) (string, error) { return "", nil }
	runRuntimeStep = func(_ string, _ []string, _ []byte) error {
		return os.ErrNotExist
	}
	dir := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	if err := runRuntimeDeploy(dir, "strands", fleetPath, "m", "", "", "on", 0, 0, 0); err == nil {
		t.Error("deploy with a failing CLI should fail")
	}
}

func TestRuntimeDeploy_MissingARNIsNotAnError(t *testing.T) {
	origStep, origCapture, origCaptureStdin := runRuntimeStep, runRuntimeCapture, runRuntimeCaptureStdin
	t.Cleanup(func() {
		runRuntimeStep, runRuntimeCapture, runRuntimeCaptureStdin = origStep, origCapture, origCaptureStdin
	})
	runRuntimeCaptureStdin = func(_ string, _ []string, _ []byte) (string, error) {
		return `{"name":"strands-gateway","credentialProviderArn":"arn:aws:bedrock-agentcore:us-east-1:1:token-vault/default/apikeycredentialprovider/strands-gateway"}`, nil
	}
	runRuntimeStep = func(_ string, _ []string, _ []byte) error { return nil }
	runRuntimeCapture = func(_ string, _ []string) (string, error) {
		return "not json", nil
	}
	dir := runtimeProject(t)
	fleetPath := runtimeFleet(t)

	stdout := captureStdout(t, func() {
		if err := runRuntimeDeploy(dir, "strands", fleetPath, "m", "", "", "on", 0, 0, 0); err != nil {
			t.Fatalf("runRuntimeDeploy: %v", err)
		}
	})
	if strings.Contains(stdout, "ARN:") {
		t.Errorf("no ARN should be reported when status is unreadable:\n%s", stdout)
	}
}

// A bare `runtime` shows the group's help and deploys nothing; a first
// word that is not a subcommand is the unknown-subcommand error.
func TestRuntimeGroupDoesNotDeploy(t *testing.T) {
	isolateConfig(t)
	calls := stubRuntimeSeams(t)

	out, err := rootExec(t, "runtime")
	if err != nil {
		t.Fatalf("bare runtime: %v", err)
	}
	if !strings.Contains(out, "Available Commands") {
		t.Errorf("bare runtime should list its subcommands:\n%s", out)
	}
	if len(*calls) != 0 {
		t.Errorf("a bare runtime should not invoke the CLI, got %v", *calls)
	}

	if _, err := rootExec(t, "runtime", "nope"); err == nil ||
		!strings.Contains(err.Error(), `unknown command "nope" for "spinloop runtime"`) {
		t.Errorf("runtime nope: error = %v, want the unknown-subcommand error", err)
	}
	if len(*calls) != 0 {
		t.Errorf("an unknown runtime subcommand should not invoke the CLI, got %v", *calls)
	}
}

// runtime init prints the getting-started instructions and deploys nothing.
func TestRuntimeInit_PrintsInstructions(t *testing.T) {
	isolateConfig(t)
	calls := stubRuntimeSeams(t)

	out, err := rootExec(t, "runtime", "init")
	if err != nil {
		t.Fatalf("runtime init: %v", err)
	}
	for _, want := range []string{
		"npm install -g @aws/agentcore",
		"agentcore create --name myproject --template empty",
		"spinloop gateway deploy --fleet ./fleet.yaml",
		"spinloop runtime deploy --project . --name strands",
		"--fleet ./fleet.yaml",
		"agentcore status --json",
		"spinloop orchestrator --dispatch agentcore",
		"--dispatch-agentcore .",
		"--dispatch-agentcore-harness strands",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("runtime init missing %q:\n%s", want, out)
		}
	}
	if len(*calls) != 0 {
		t.Errorf("runtime init should not invoke the CLI, got %v", *calls)
	}
}

func TestRuntimeInit_RejectsPositionalArgs(t *testing.T) {
	isolateConfig(t)
	if _, err := rootExec(t, "runtime", "init", "anything"); err == nil {
		t.Error("runtime init should reject positional arguments")
	}
}

func TestRuntimeDeploy_ExistingProviderIsRefreshed(t *testing.T) {
	// A project whose credential provider already exists: the get succeeds,
	// the update refreshes its secret to the current token, and no create is
	// made.
	calls := stubRuntimeSeamsExisting(t)
	dir := runtimeProject(t)
	fleetPath := runtimeFleet(t)

	captureStdout(t, func() {
		if err := runRuntimeDeploy(dir, "strands", fleetPath, "qwen3.6-27b", "", "", "on", 0, 0, 0); err != nil {
			t.Fatalf("runRuntimeDeploy: %v", err)
		}
	})
	// get, update, add harness, deploy
	if len(*calls) != 4 {
		t.Fatalf("CLI invocations = %d, want 4 (get, update, add harness, deploy): %v", len(*calls), *calls)
	}
	get := strings.Join((*calls)[0].Args, " ")
	if !strings.Contains(get, "identity api-key-credential-provider get --name strands-gateway") {
		t.Errorf("get invocation = %q", get)
	}
	update := strings.Join((*calls)[1].Args, " ")
	if !strings.Contains(update, "identity api-key-credential-provider update --name strands-gateway --api-key -") {
		t.Errorf("update invocation = %q", update)
	}
	if (*calls)[1].Stdin == nil || string((*calls)[1].Stdin) != "the-gateway-token" {
		t.Errorf("update invocation should carry the gateway token on stdin: %v", (*calls)[1].Stdin)
	}
	add := strings.Join((*calls)[2].Args, " ")
	if !strings.Contains(add, `"apiKeyArn":"arn:aws:bedrock-agentcore:us-east-1:1:token-vault/default/apikeycredentialprovider/strands-gateway"`) {
		t.Errorf("add invocation should carry the credential provider ARN: %q", add)
	}
	for _, call := range *calls {
		joined := strings.Join(call.Args, " ")
		if strings.Contains(joined, "the-gateway-token") {
			t.Errorf("the token never appears in the arguments: %v", call.Args)
		}
	}
	if (*calls)[3].Args[0] != "deploy" {
		t.Errorf("fourth invocation = %v, want deploy", (*calls)[3].Args)
	}
}

func TestRuntimeDeploy_ProviderCreateFailureSurfaces(t *testing.T) {
	origStep, origCapture, origCaptureStdin := runRuntimeStep, runRuntimeCapture, runRuntimeCaptureStdin
	t.Cleanup(func() {
		runRuntimeStep, runRuntimeCapture, runRuntimeCaptureStdin = origStep, origCapture, origCaptureStdin
	})
	runRuntimeCaptureStdin = func(_ string, _ []string, _ []byte) (string, error) {
		return "", errors.New("no credentials")
	}
	runRuntimeCapture = func(_ string, _ []string) (string, error) { return "", nil }
	runRuntimeStep = func(_ string, _ []string, _ []byte) error { return nil }
	dir := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	err := runRuntimeDeploy(dir, "strands", fleetPath, "m", "", "", "on", 0, 0, 0)
	if err == nil {
		t.Fatal("deploy with a failing provider create should fail")
	}
	if !strings.Contains(err.Error(), "credential provider") {
		t.Errorf("error should name the credential provider: %v", err)
	}
}
