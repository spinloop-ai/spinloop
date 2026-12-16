package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/factory"
	"github.com/spinloop-ai/spinloop/internal/runtime"
)

// stubWorkspaceBucket records a bucket check the way the CLI
// invocations are recorded, so tests can assert the check ran, for
// which bucket, and with whose word to create.
func stubWorkspaceBucket(calls *[]recordedCall) func(string, bool) error {
	return func(bucket string, create bool) error {
		*calls = append(*calls, recordedCall{Args: []string{"workspace-bucket", bucket, fmt.Sprintf("create=%v", create)}})
		return nil
	}
}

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
	origBucket := ensureWorkspaceBucket
	t.Cleanup(func() { ensureWorkspaceBucket = origBucket })
	ensureWorkspaceBucket = stubWorkspaceBucket(&calls)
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
	origBucket := ensureWorkspaceBucket
	t.Cleanup(func() { ensureWorkspaceBucket = origBucket })
	ensureWorkspaceBucket = stubWorkspaceBucket(&calls)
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
	t.Chdir(t.TempDir()) // no factory.yaml: the flags carry the deploy

	stdout := captureStdout(t, func() {
		if err := runRuntimeDeploy(runtimeDeployFlags{project: dir, name: "strands", fleet: fleetPath, model: "qwen3.6-27b", memory: "on"}); err != nil {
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
	if !strings.Contains(add, `--memory {"mode":"managed"}`) {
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
	if !strings.Contains(stdout, "--dispatch-agentcore-project "+dir) {
		t.Errorf("output missing the dispatch guidance (project):\n%s", stdout)
	}
	if !strings.Contains(stdout, "--dispatch-agentcore-harness strands") {
		t.Errorf("output missing the dispatch guidance:\n%s", stdout)
	}
	if !strings.Contains(stdout, "arn:aws:bedrock-agentcore:us-east-1:1:harness/strands-abc123") {
		t.Errorf("output missing the ARN:\n%s", stdout)
	}
}

// The ARN the deploy reports comes from the status document's own harness
// record. A real record's ARN is an opaque id that names nothing the harness
// is called by, so the shape-guessing walk could not have found it: the typed
// read is what fired here, and the walk stays the fallback it did not need.
func TestRuntimeDeploy_ReadsTheARNFromTheStatusDocument(t *testing.T) {
	stubRuntimeSeams(t)
	dir := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())

	const arn = "arn:aws:bedrock-agentcore:us-east-1:1:harness/0f4a9c2e-6b1d-4c3a-9e77-1a2b3c4d5e6f"
	orig := runRuntimeCapture
	t.Cleanup(func() { runRuntimeCapture = orig })
	runRuntimeCapture = func(_ string, args []string) (string, error) {
		if len(args) > 0 && args[0] == "status" {
			return `{"projectName":"p","target":"default","region":"us-east-1","resources":[` +
				`{"resourceType":"harness","name":"strands","deploymentState":"deployed","arn":"` + arn + `"}]}`, nil
		}
		return "", errors.New("unexpected invocation")
	}

	stdout := captureStdout(t, func() {
		if err := runRuntimeDeploy(runtimeDeployFlags{project: dir, name: "strands", fleet: fleetPath, model: "qwen3.6-27b", memory: "on"}); err != nil {
			t.Fatalf("runRuntimeDeploy: %v", err)
		}
	})
	if !strings.Contains(stdout, arn) {
		t.Errorf("output missing the harness's own ARN from the document:\n%s", stdout)
	}
	if strings.Contains(stdout, "strands-abc123") {
		t.Errorf("the shape-guessing walk should not have been needed:\n%s", stdout)
	}
}

// A redeploy updates the harness in place — the flow AWS documents for
// changing a deployed project harness: the scaffold is rewritten from the
// resolved configuration and 'agentcore deploy' reconciles it. The CLI is
// never asked to add or remove the harness, the registry entry is untouched,
// and the scaffold carries the spinloop-managed header.
func TestRuntimeDeploy_RewritesScaffoldInPlace(t *testing.T) {
	calls := stubRuntimeSeams(t)
	dir := runtimeProject(t)
	// The project's registry carries the harness, and the scaffold the CLI
	// scaffolded for it — the redeploy rewrites the scaffold in place.
	mustWrite(t, filepath.Join(dir, "agentcore", "agentcore.json"), `{"name":"p","version":2,"harnesses":[{"name":"strands","path":"app/strands"}]}`)
	if err := os.MkdirAll(filepath.Join(dir, "app", "strands"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(dir, "app", "strands", "harness.yaml"), "name: strands\nmodel:\n  liteLlmModelConfig:\n    modelId: litellm_proxy/oldmodel\n")
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())

	stdout := captureStdout(t, func() {
		if err := runRuntimeDeploy(runtimeDeployFlags{project: dir, name: "strands", fleet: fleetPath, model: "newmodel", memory: "on", instructions: "Be kind."}); err != nil {
			t.Fatalf("runRuntimeDeploy: %v", err)
		}
	})
	// The credential provider is created (get misses, create), then deploy —
	// no add, no remove: the harness is updated in place.
	if len(*calls) != 3 {
		t.Fatalf("CLI invocations = %d, want 3 (get, create, deploy): %v", len(*calls), *calls)
	}
	for _, call := range *calls {
		joined := strings.Join(call.Args, " ")
		if strings.Contains(joined, "add harness") || strings.Contains(joined, "remove harness") {
			t.Errorf("an in-place redeploy should not add or remove the harness: %q", joined)
		}
	}
	if (*calls)[2].Args[0] != "deploy" {
		t.Errorf("third invocation = %v, want deploy", (*calls)[2].Args)
	}
	if !strings.Contains(stdout, "rewriting its scaffold in place") {
		t.Errorf("output should say the scaffold is being rewritten in place:\n%s", stdout)
	}
	// The registry entry is untouched.
	registry, err := os.ReadFile(filepath.Join(dir, "agentcore", "agentcore.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(registry), `"name":"strands"`) {
		t.Errorf("the registry entry should be untouched: %s", registry)
	}
	// The scaffold is rewritten from the resolved configuration.
	scaffold, err := os.ReadFile(filepath.Join(dir, "app", "strands", "harness.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(scaffold)
	if !strings.Contains(s, "managed by spinloop") {
		t.Errorf("the scaffold should carry the spinloop-managed header:\n%s", s)
	}
	if !strings.Contains(s, "litellm_proxy/newmodel") {
		t.Errorf("the scaffold should carry the resolved model (with the litellm proxy prefix):\n%s", s)
	}
	if strings.Contains(s, "oldmodel") {
		t.Errorf("the scaffold should not carry the old model:\n%s", s)
	}
	if !strings.Contains(s, "managedMemoryConfiguration") {
		t.Errorf("the scaffold should carry the managed memory configuration:\n%s", s)
	}
	// The system prompt is written beside the scaffold.
	prompt, err := os.ReadFile(filepath.Join(dir, "app", "strands", "system-prompt.md"))
	if err != nil {
		t.Fatalf("system-prompt.md should be written: %v", err)
	}
	if string(prompt) != "Be kind." {
		t.Errorf("system-prompt.md = %q, want %q", prompt, "Be kind.")
	}
}

func TestRuntimeDeploy_PassesEverythingThrough(t *testing.T) {
	calls := stubRuntimeSeams(t)
	dir := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())

	captureStdout(t, func() {
		if err := runRuntimeDeploy(runtimeDeployFlags{
			project: dir, name: "strands", fleet: fleetPath, model: "qwen3.6-27b",
			instructions: "You are a helpful assistant.",
			skills:       `[{"url":"https://github.com/anthropics/skills.git","path":"skills/docx"}]`,
			memory:       "on", maxIterations: 15, maxTokens: 20000, timeoutSeconds: 300,
		}); err != nil {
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
	t.Chdir(t.TempDir())

	captureStdout(t, func() {
		if err := runRuntimeDeploy(runtimeDeployFlags{project: dir, name: "strands", fleet: fleetPath, model: "qwen3.6-27b", memory: "on"}); err != nil {
			t.Fatalf("runRuntimeDeploy: %v", err)
		}
	})
	joined := strings.Join((*calls)[2].Args, " ")
	if !strings.Contains(joined, `"apiBase":"https://gw.example.com/v1"`) {
		t.Errorf("a URL carrying a path should be used as-is, not /v1-appended: %q", joined)
	}
}

func TestRuntimeDeploy_RequiresProject(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := runRuntimeDeploy(runtimeDeployFlags{name: "strands", model: "m", memory: "on"}); err == nil {
		t.Error("deploy with no project should fail")
	}
}

func TestRuntimeDeploy_RejectsNonProject(t *testing.T) {
	dir := t.TempDir() // no agentcore markers
	t.Chdir(t.TempDir())
	err := runRuntimeDeploy(runtimeDeployFlags{project: dir, name: "strands", model: "m", memory: "on"})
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
	t.Chdir(t.TempDir())
	for _, name := range []string{"", "1bad", "has-dash", "with space"} {
		if err := runRuntimeDeploy(runtimeDeployFlags{project: dir, name: name, fleet: fleetPath, model: "m", memory: "on"}); err == nil {
			t.Errorf("name %q should be rejected", name)
		}
	}
}

func TestRuntimeDeploy_RequiresModel(t *testing.T) {
	dir := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	err := runRuntimeDeploy(runtimeDeployFlags{project: dir, name: "strands", fleet: fleetPath, memory: "on"})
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
	t.Chdir(t.TempDir())
	err := runRuntimeDeploy(runtimeDeployFlags{project: dir, name: "strands", fleet: fleetPath, model: "m", memory: "on"})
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
	t.Chdir(t.TempDir())
	err := runRuntimeDeploy(runtimeDeployFlags{project: dir, name: "strands", fleet: filepath.Join(t.TempDir(), "nope.yaml"), model: "m", memory: "on"})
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
	t.Chdir(t.TempDir())
	err := runRuntimeDeploy(runtimeDeployFlags{project: dir, name: "strands", fleet: fleetPath, model: "m", memory: "on"})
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
	t.Chdir(t.TempDir())
	err := runRuntimeDeploy(runtimeDeployFlags{project: dir, name: "strands", fleet: fleetPath, model: "m", skills: "not json", memory: "on"})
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
	t.Chdir(t.TempDir())

	captureStdout(t, func() {
		if err := runRuntimeDeploy(runtimeDeployFlags{project: dir, name: "strands", fleet: fleetPath, model: "qwen3.6-27b", memory: "off"}); err != nil {
			t.Fatalf("runRuntimeDeploy: %v", err)
		}
	})
	// get, create, add harness, deploy — the add invocation carries the
	// disabled memory config.
	if len(*calls) != 4 {
		t.Fatalf("CLI invocations = %d, want 4: %v", len(*calls), *calls)
	}
	add := strings.Join((*calls)[2].Args, " ")
	if !strings.Contains(add, `--memory {"mode":"disabled"}`) {
		t.Errorf("add invocation should carry the disabled memory config: %q", add)
	}
	if strings.Contains(add, `"mode":"managed"`) {
		t.Errorf("add invocation should not carry the managed memory config: %q", add)
	}
}

func TestRuntimeDeploy_RejectsBadMemory(t *testing.T) {
	calls := stubRuntimeSeams(t)
	dir := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	err := runRuntimeDeploy(runtimeDeployFlags{project: dir, name: "strands", fleet: fleetPath, model: "m", memory: "maybe"})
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
	t.Chdir(t.TempDir())
	if err := runRuntimeDeploy(runtimeDeployFlags{project: dir, name: "strands", fleet: fleetPath, model: "m", memory: "on"}); err == nil {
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
	t.Chdir(t.TempDir())

	stdout := captureStdout(t, func() {
		if err := runRuntimeDeploy(runtimeDeployFlags{project: dir, name: "strands", fleet: fleetPath, model: "m", memory: "on"}); err != nil {
			t.Fatalf("runRuntimeDeploy: %v", err)
		}
	})
	if strings.Contains(stdout, "ARN:") {
		t.Errorf("no ARN should be reported when status is unreadable:\n%s", stdout)
	}
}

// The ARN read is best effort in a second way: the CLI can fail outright —
// credentials that died mid-deploy, a target that stopped answering. The
// harness is deployed either way, so the line is dropped and the deploy's own
// success is what the command reports.
func TestRuntimeHarnessARN_ACLIThatFailsReportsNothing(t *testing.T) {
	orig := runRuntimeCapture
	t.Cleanup(func() { runRuntimeCapture = orig })
	runRuntimeCapture = func(_ string, _ []string) (string, error) {
		return "", errors.New("exit status 1")
	}

	if arn := runtimeHarnessARN(t.TempDir(), "strands"); arn != "" {
		t.Errorf("a failed status read reports no ARN, got %q", arn)
	}
}

// The deploy reads factory.yaml where the flags do not: the project, the
// harness name and the model come from the file beside the working
// directory, and a bare `spinloop runtime deploy` deploys from it alone.
func TestRuntimeDeploy_ReadsFactoryYaml(t *testing.T) {
	calls := stubRuntimeSeams(t)
	dir := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	mustWrite(t, "factory.yaml", "dispatch: agentcore\ndispatch-agentcore-project: "+dir+"\ndispatch-agentcore-harness: strands\nmodel: qwen3.6-27b\n")

	stdout := captureStdout(t, func() {
		if err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath}); err != nil {
			t.Fatalf("runRuntimeDeploy: %v", err)
		}
	})
	if len(*calls) != 4 {
		t.Fatalf("CLI invocations = %d, want 4: %v", len(*calls), *calls)
	}
	add := strings.Join((*calls)[2].Args, " ")
	if !strings.Contains(add, "add harness --name strands") {
		t.Errorf("the deploy should carry factory.yaml's harness name: %q", add)
	}
	if !strings.Contains(add, `"modelId":"qwen3.6-27b"`) {
		t.Errorf("the deploy should carry factory.yaml's model: %q", add)
	}
	if !strings.Contains(stdout, "Deployed harness \"strands\"") {
		t.Errorf("output missing the deployed-harness line:\n%s", stdout)
	}
}

// An explicit flag wins over factory.yaml's field, field by field — the
// way an explicit --dispatch wins over factory.yaml's dispatch:.
func TestRuntimeDeploy_FlagsWinOverFactoryYaml(t *testing.T) {
	calls := stubRuntimeSeams(t)
	dir := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	mustWrite(t, "factory.yaml", "dispatch-agentcore-project: "+dir+"\ndispatch-agentcore-harness: yamlharness\nmodel: yamlmodel\n")

	captureStdout(t, func() {
		if err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath, name: "flagharness", model: "flagmodel"}); err != nil {
			t.Fatalf("runRuntimeDeploy: %v", err)
		}
	})
	add := strings.Join((*calls)[2].Args, " ")
	if !strings.Contains(add, "add harness --name flagharness") {
		t.Errorf("an explicit --name should win over factory.yaml's: %q", add)
	}
	if !strings.Contains(add, `"modelId":"flagmodel"`) {
		t.Errorf("an explicit --model should win over factory.yaml's: %q", add)
	}
}

// factory.yaml carries the deploy's whole configuration: the memory
// setting, the system prompt, the skills and the limits reach the
// harness the same way the flags would.
func TestRuntimeDeploy_FactoryYamlCarriesDeployConfig(t *testing.T) {
	calls := stubRuntimeSeams(t)
	dir := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	mustWrite(t, "factory.yaml", "dispatch-agentcore-project: "+dir+"\ndispatch-agentcore-harness: strands\nmodel: qwen3.6-27b\nmemory: off\ninstructions: be kind\nskills: '[]'\nmax-iterations: 15\nmax-tokens: 20000\ntimeout-seconds: 300\n")

	captureStdout(t, func() {
		if err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath}); err != nil {
			t.Fatalf("runRuntimeDeploy: %v", err)
		}
	})
	joined := strings.Join((*calls)[2].Args, " ")
	for _, want := range []string{
		`--memory {"mode":"disabled"}`,
		"--system-prompt be kind",
		"--skills []",
		"--max-iterations 15",
		"--max-tokens 20000",
		"--timeout-seconds 300",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("add invocation missing %q:\n%s", want, joined)
		}
	}
}

// --factory-config names the file to read, in place of ./factory.yaml.
func TestRuntimeDeploy_FactoryConfigFlagNamesTheFile(t *testing.T) {
	calls := stubRuntimeSeams(t)
	dir := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	// A factory.yaml beside the working directory that is NOT read...
	mustWrite(t, "factory.yaml", "dispatch-agentcore-project: not-this-one\n")
	// ...the file --factory-config names is.
	named := filepath.Join(t.TempDir(), "deploy.yaml")
	mustWrite(t, named, "dispatch-agentcore-project: "+dir+"\ndispatch-agentcore-harness: strands\nmodel: qwen3.6-27b\n")

	captureStdout(t, func() {
		if err := runRuntimeDeploy(runtimeDeployFlags{factoryConfig: named, fleet: fleetPath}); err != nil {
			t.Fatalf("runRuntimeDeploy: %v", err)
		}
	})
	add := strings.Join((*calls)[2].Args, " ")
	if !strings.Contains(add, "add harness --name strands") {
		t.Errorf("the named factory.yaml should be read, not the default: %q", add)
	}
}

// A factory.yaml still carrying the moved workflows section is refused
// by the deploy too, naming workflows.yaml, before the CLI is invoked:
// the deploy reads the same file and must not shrug at the stale shape.
func TestRuntimeDeploy_AStaleWorkflowsSectionIsRefused(t *testing.T) {
	calls := stubRuntimeSeams(t)
	runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	mustWrite(t, "factory.yaml", "dispatch-agentcore-harness: strands\nmodel: qwen3.6-27b\nworkflows:\n  design-build:\n    - name: design\n      instructions: design\n")

	err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath})
	if err == nil || !strings.Contains(err.Error(), "workflows.yaml") {
		t.Errorf("a stale workflows section should be refused naming workflows.yaml, got %v", err)
	}
	if len(*calls) != 0 {
		t.Errorf("the refusal stands before the CLI, got %v", *calls)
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

// runtime init creates factory.yaml — a factory.yaml the factory and
// the deploy both read, the agentcore flow active and every other option
// a commented example — and the workflows.yaml beside it carrying the
// commented workflow example, and prints the getting-started
// instructions. It deploys nothing and never invokes the CLI.
func TestRuntimeInit_CreatesFactoryYaml(t *testing.T) {
	isolateConfig(t)
	calls := stubRuntimeSeams(t)
	t.Chdir(t.TempDir())

	out, err := rootExec(t, "runtime", "init")
	if err != nil {
		t.Fatalf("runtime init: %v", err)
	}
	data, err := os.ReadFile("factory.yaml")
	if err != nil {
		t.Fatalf("factory.yaml was not created: %v", err)
	}
	// The template is a factory.yaml both commands read: it parses, and
	// carries the agentcore flow active.
	hc, err := factory.LoadFactoryConfig("factory.yaml", "")
	if err != nil {
		t.Fatalf("the template should parse as factory.yaml: %v", err)
	}
	if hc.Dispatch != "agentcore" || hc.Harness != "strands" {
		t.Errorf("the template should carry the agentcore flow active, got %+v", hc)
	}
	if hc.DispatchAgentcoreProject == "" || hc.DispatchAgentcoreHarness == "" || hc.Model == "" {
		t.Errorf("the template should name the project, the harness and the model, got %+v", hc)
	}
	for _, want := range []string{
		"Wrote factory.yaml and workflows.yaml",
		"npm install -g @aws/agentcore",
		"agentcore create --name myproject --template empty",
		"spinloop gateway deploy --fleet ./fleet.yaml",
		"spinloop runtime deploy --fleet ./fleet.yaml",
		"spinloop runtime status",
		"workspace.create-if-not-exists",
		"aws s3api create-bucket --bucket my-workspaces",
		"spinloop factory",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("runtime init missing %q:\n%s", want, out)
		}
	}
	// The scaffold carries the workspace store the file's own agentcore
	// dispatch requires: an active s3 section whose bucket the steps'
	// instructions lead to. A scaffold without it would fail its first
	// spinloop factory with the agentcore+local refusal.
	if hc.Workspace.StoreName() != "s3" || hc.Workspace.Bucket != "my-workspaces" {
		t.Errorf("the template should carry an active s3 workspace store, got %+v", hc.Workspace)
	}
	// The scaffold believes in a bucket-creating deploy: the deploy
	// creates the bucket it checks for, and the instructions say so
	// and name the locked-down alternative beside it.
	if !hc.Workspace.CreateIfNotExists {
		t.Error("the template should set create-if-not-exists: the deploy stands the bucket up")
	}
	// The scaffold shows the design/implement/review shape a first
	// workflow takes — in workflows.yaml, commented out, an example to
	// uncomment, never a definition the run imposes. factory.yaml no
	// longer carries definitions at all.
	wfBody, err := os.ReadFile("workflows.yaml")
	if err != nil {
		t.Fatalf("workflows.yaml was not created: %v", err)
	}
	for _, want := range []string{"design-build:", "name: design", "PLAN.md", "name: implement", "name: review"} {
		if !strings.Contains(string(wfBody), want) {
			t.Errorf("the workflows template should carry the workflow example %q", want)
		}
	}
	if defs, err := factory.LoadWorkflows("", "."); err != nil || len(defs) != 0 {
		t.Errorf("the example stays commented: an active definition would bind the first item, got %+v, %v", defs, err)
	}
	if strings.Contains(string(data), "workflows:") {
		t.Error("factory.yaml no longer carries a workflows section")
	}
	for _, want := range []string{"create-if-not-exists: true"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("the scaffold should carry %q", want)
		}
	}
	// The file carries commented examples of the other harness options,
	// the way the operator's starting point reads.
	for _, want := range []string{
		"# dispatch: bare",
		"# dispatch: docker",
		"dispatch: agentcore",
		"workspace:",
		"  store: s3",
		"  bucket: my-workspaces",
		"#   store: local",
		"# memory:",
		"# instructions:",
		"# skills:",
		"# max-iterations:",
		"# baseDir:",
		"# env:",
		"# startup:",
		"# shutdown:",
	} {
		if !strings.Contains(string(data), want) {
			t.Errorf("factory.yaml missing %q:\n%s", want, string(data))
		}
	}
	if len(*calls) != 0 {
		t.Errorf("runtime init should not invoke the CLI, got %v", *calls)
	}
}

// A factory.yaml that already exists is refused, naming --force, and
// left untouched.
func TestRuntimeInit_RefusesAnExistingFactoryYaml(t *testing.T) {
	isolateConfig(t)
	calls := stubRuntimeSeams(t)
	t.Chdir(t.TempDir())
	mustWrite(t, "factory.yaml", "harness: opencode\n")

	if _, err := rootExec(t, "runtime", "init"); err == nil ||
		!strings.Contains(err.Error(), "--force") {
		t.Errorf("runtime init with an existing factory.yaml should fail naming --force, got %v", err)
	}
	data, err := os.ReadFile("factory.yaml")
	if err != nil || string(data) != "harness: opencode\n" {
		t.Errorf("the existing factory.yaml should be untouched, got %q, %v", string(data), err)
	}
	// The refusal stands before any write: no workflows.yaml appears
	// beside the file that caused it.
	if _, err := os.Stat("workflows.yaml"); !os.IsNotExist(err) {
		t.Errorf("a refused init writes neither file, workflows.yaml: %v", err)
	}
	if len(*calls) != 0 {
		t.Errorf("runtime init should not invoke the CLI, got %v", *calls)
	}
}

// --force replaces an existing factory.yaml with the template — and the
// workflows.yaml beside it is written from its template too.
func TestRuntimeInit_ForceReplaces(t *testing.T) {
	isolateConfig(t)
	calls := stubRuntimeSeams(t)
	t.Chdir(t.TempDir())
	mustWrite(t, "factory.yaml", "harness: opencode\n")
	mustWrite(t, "workflows.yaml", "# a working file the operator outgrew\n")

	if _, err := rootExec(t, "runtime", "init", "--force"); err != nil {
		t.Fatalf("runtime init --force: %v", err)
	}
	data, err := os.ReadFile("factory.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "dispatch: agentcore") {
		t.Errorf("--force should replace factory.yaml with the template, got:\n%s", string(data))
	}
	wf, err := os.ReadFile("workflows.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(wf), "design-build:") || strings.Contains(string(wf), "outgrew") {
		t.Errorf("--force should rewrite workflows.yaml from its template too, got:\n%s", string(wf))
	}
	if len(*calls) != 0 {
		t.Errorf("runtime init should not invoke the CLI, got %v", *calls)
	}
}

func TestRuntimeInit_RejectsPositionalArgs(t *testing.T) {
	isolateConfig(t)
	t.Chdir(t.TempDir())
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
	t.Chdir(t.TempDir())

	captureStdout(t, func() {
		if err := runRuntimeDeploy(runtimeDeployFlags{project: dir, name: "strands", fleet: fleetPath, model: "qwen3.6-27b", memory: "on"}); err != nil {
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
	t.Chdir(t.TempDir())
	err := runRuntimeDeploy(runtimeDeployFlags{project: dir, name: "strands", fleet: fleetPath, model: "m", memory: "on"})
	if err == nil {
		t.Fatal("deploy with a failing provider create should fail")
	}
	if !strings.Contains(err.Error(), "credential provider") {
		t.Errorf("error should name the credential provider: %v", err)
	}
}

// agentcoreStubWithNotice stands in for the real CLI on PATH: it answers
// with the JSON the identity command answers with, then prints the update
// notice on stderr — the notice the CLI shows once a day, which is what
// made deploys fail only some mornings.
func agentcoreStubWithNotice(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	stub := "#!/bin/sh\n" +
		"printf '{\"credentialProviderArn\":\"arn:aws:iam::123456789012:credential-provider/x\"}\\n'\n" +
		"printf 'Update available: 1.6.0 -> 1.7.0\\nRun agentcore update to update.\\n' >&2\n"
	if err := os.WriteFile(filepath.Join(bin, "agentcore"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

// The captures feed their stdout to a JSON parser; the CLI's notices ride
// stderr. Merging the two makes a deploy parse a notice as a reply — the
// failure reads "invalid character 'U' after top-level value" and names
// nothing an operator can fix. The real capture keeps the reply whole and
// streams the notice past, to the terminal the operator watches.
func TestRunRuntimeCapturesKeepTheCLINoticeOutOfJSON(t *testing.T) {
	bin := agentcoreStubWithNotice(t)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	dir := t.TempDir()

	for _, tc := range []struct {
		name    string
		capture func(string, []string) (string, error)
	}{
		{"stdin", func(p string, args []string) (string, error) {
			out, err := runRuntimeCaptureStdin(p, args, nil)
			return out, err
		}},
		{"plain", func(p string, args []string) (string, error) { return runRuntimeCapture(p, args) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := tc.capture(dir, []string{"identity", "api-key-credential-provider", "get"})
			if err != nil {
				t.Fatalf("capture: %v", err)
			}
			arn, err := runtime.ParseCredentialProviderArn(out)
			if err != nil {
				t.Fatalf("the capture let the CLI's notice into the parsed reply: %v\ngot: %q", err, out)
			}
			if !strings.HasPrefix(arn, "arn:") {
				t.Fatalf("parsed ARN = %q; want the ARN the stub printed", arn)
			}
		})
	}
}

// An s3 deploy checks the bucket before spending minutes and IAM on a
// harness: the check is the deploy's first act, it names the file's
// bucket, and without the file's word it does not create — the default
// is false, and no deploy takes it upon itself.
func TestRuntimeDeploy_ChecksTheWorkspaceBucketFirst(t *testing.T) {
	calls := stubRuntimeSeams(t)
	dir := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	mustWrite(t, "factory.yaml", "dispatch: agentcore\ndispatch-agentcore-project: "+dir+
		"\ndispatch-agentcore-harness: strands\nmodel: qwen3.6-27b\nworkspace:\n  store: s3\n  bucket: ws-bucket\n")

	captureStdout(t, func() {
		if err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath}); err != nil {
			t.Fatalf("runRuntimeDeploy: %v", err)
		}
	})
	if len(*calls) != 5 {
		t.Fatalf("invocations = %d, want 5 (bucket, get, create, add, status): %v", len(*calls), *calls)
	}
	first := (*calls)[0].Args
	if first[0] != "workspace-bucket" || first[1] != "ws-bucket" || first[2] != "create=false" {
		t.Errorf("the bucket check must come first, on the file's bucket, uncreating: %v", first)
	}
}

// create-if-not-exists is the file's word that a missing bucket is the
// deploy's job: the check carries it through.
func TestRuntimeDeploy_CarriesCreateIfNotExistsToTheBucketCheck(t *testing.T) {
	calls := stubRuntimeSeams(t)
	dir := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	mustWrite(t, "factory.yaml", "dispatch: agentcore\ndispatch-agentcore-project: "+dir+
		"\ndispatch-agentcore-harness: strands\nmodel: qwen3.6-27b\nworkspace:\n  store: s3\n  bucket: ws-bucket\n  create-if-not-exists: true\n")

	captureStdout(t, func() {
		if err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath}); err != nil {
			t.Fatalf("runRuntimeDeploy: %v", err)
		}
	})
	if got := (*calls)[0].Args; len(got) != 3 || got[2] != "create=true" {
		t.Errorf("the file said the deploy creates; the check lost it: %v", got)
	}
}

// A refused bucket fails the deploy before any AWS standing begins:
// no credential provider, no harness — the check is first precisely so
// a refusal costs nothing.
func TestRuntimeDeploy_BucketRefusalAbortsBeforeTheProvider(t *testing.T) {
	calls := stubRuntimeSeams(t)
	ensureWorkspaceBucket = func(_ string, _ bool) error {
		return errors.New(`the workspace bucket "ws-bucket" does not exist — create it, or set workspace.create-if-not-exists: true`)
	}
	dir := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	mustWrite(t, "factory.yaml", "dispatch: agentcore\ndispatch-agentcore-project: "+dir+
		"\ndispatch-agentcore-harness: strands\nmodel: qwen3.6-27b\nworkspace:\n  store: s3\n  bucket: ws-bucket\n")

	err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath})
	if err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("the refusal should surface: %v", err)
	}
	for _, c := range *calls {
		if s := strings.Join(c.Args, " "); strings.Contains(s, "identity") || strings.Contains(s, "harness") {
			t.Errorf("the deploy spent AWS calls after a refused bucket: %v", s)
		}
	}
}

// The local store has no bucket to check: the deploy that works it
// never asks S3 anything.
func TestRuntimeDeploy_LocalStoreChecksNoBucket(t *testing.T) {
	calls := stubRuntimeSeams(t)
	dir := runtimeProject(t)
	fleetPath := runtimeFleet(t)
	t.Chdir(t.TempDir())
	mustWrite(t, "factory.yaml", "dispatch: agentcore\ndispatch-agentcore-project: "+dir+
		"\ndispatch-agentcore-harness: strands\nmodel: qwen3.6-27b\nworkspace:\n  store: local\n")

	captureStdout(t, func() {
		if err := runRuntimeDeploy(runtimeDeployFlags{fleet: fleetPath}); err != nil {
			t.Fatalf("runRuntimeDeploy: %v", err)
		}
	})
	for _, c := range *calls {
		if c.Args[0] == "workspace-bucket" {
			t.Errorf("the local store checked a bucket: %v", c.Args)
		}
	}
}
