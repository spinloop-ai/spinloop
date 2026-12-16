package main

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/runtime"
)

// statusDocument is the `agentcore status --json` answer for the project: the
// harness in whatever state the stack holds it, a memory beside it, and the
// names the read was made against.
func statusDocument(harnessState string) string {
	arn := ""
	if harnessState == "deployed" {
		arn = `,"arn":"arn:aws:bedrock-agentcore:us-east-1:1:harness/myproject-default-strands"`
	}
	return `{"projectName":"myproject","target":"default","region":"us-east-1","resources":[` +
		`{"resourceType":"harness","name":"strands","deploymentState":"` + harnessState + `"` + arn + `},` +
		`{"resourceType":"memory","name":"agent-memory","deploymentState":"local-only"}]}`
}

// The fixture is the contract these tests read, so it had better parse: a
// broken document here reads as an unreadable CLI, not a broken expectation.
func TestStatusDocumentIsValid(t *testing.T) {
	for _, state := range []string{"deployed", "local-only"} {
		if !json.Valid([]byte(statusDocument(state))) {
			t.Errorf("the %s fixture is not JSON:\n%s", state, statusDocument(state))
		}
	}
}

// statusProject stages an AgentCore project the way a deploy leaves it: the
// registry carrying the harness, and app/strands/harness.yaml carrying the
// model, the gateway and the limits. A project spinloop never deployed
// carries neither; one whose scaffold was hand-written carries the registry
// alone.
func statusProject(t *testing.T, registered, scaffold bool) string {
	t.Helper()
	dir := runtimeProject(t)
	registry := `{"name":"myproject","harnesses":[]}`
	if registered {
		registry = `{"name":"myproject","harnesses":[{"name":"strands"}]}`
	}
	if err := os.WriteFile(filepath.Join(dir, "agentcore", "agentcore.json"), []byte(registry), 0o644); err != nil {
		t.Fatal(err)
	}
	if !scaffold {
		return dir
	}
	body, err := runtime.HarnessYAML(runtime.AddHarnessOptions{
		Name:           "strands",
		Model:          "qwen3.6-27b",
		GatewayURL:     "https://gw.lambda-url.us-east-1.on.aws/v1",
		CredentialArn:  "arn:aws:bedrock-agentcore:us-east-1:1:token-vault/default/apikeycredentialprovider/strands-gateway",
		Memory:         "on",
		Skills:         `[{"type":"awsSkills","name":"docx"}]`,
		MaxIterations:  25,
		MaxTokens:      4096,
		TimeoutSeconds: 600,
	})
	if err != nil {
		t.Fatal(err)
	}
	harnessDir := filepath.Join(dir, "app", "strands")
	if err := os.MkdirAll(harnessDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(harnessDir, "harness.yaml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// stubRuntimeStatusRead pins the AgentCore CLI's status read to one answer and
// records the invocations the command made.
func stubRuntimeStatusRead(t *testing.T, doc string, err error) *[]string {
	t.Helper()
	var calls []string
	orig := runRuntimeCapture
	t.Cleanup(func() { runRuntimeCapture = orig })
	runRuntimeCapture = func(_ string, args []string) (string, error) {
		calls = append(calls, strings.Join(args, " "))
		return doc, err
	}
	return &calls
}

// execStatus runs the command through the tree, returning stdout and stderr.
func execStatus(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	var out string
	var err error
	stderr := captureStderr(t, func() {
		out, err = rootExec(t, append([]string{"runtime", "status"}, args...)...)
	})
	return out, stderr, err
}

// The deployed harness's state comes from the CLI, the model and the endpoint
// from the scaffold the deploy wrote — the pair of facts an operator reads to
// know where a harness lives and what it asks for.
func TestRuntimeStatus_DeployedHarness(t *testing.T) {
	isolateConfig(t)
	calls := stubRuntimeStatusRead(t, statusDocument("deployed"), nil)
	project := statusProject(t, true, true)

	out, _, err := execStatus(t, "--project", project, "--name", "strands")
	if err != nil {
		t.Fatalf("runtime status: %v", err)
	}
	if len(*calls) != 1 || (*calls)[0] != "status --json" {
		t.Errorf("the state should be one status read, got %v", *calls)
	}
	for _, want := range []string{
		"project:     " + project,
		"harness:     strands",
		"target:      default",
		"region:      us-east-1",
		"state:       deployed",
		"arn:         arn:aws:bedrock-agentcore:us-east-1:1:harness/myproject-default-strands",
		"model:       qwen3.6-27b",
		"endpoint:    https://gw.lambda-url.us-east-1.on.aws/v1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("status output missing %q:\n%s", want, out)
		}
	}
	// Plain status is the deployment facts; the harness's own configuration
	// and its sibling resources are what --verbose is for.
	for _, not := range []string{"memory:", "max iterations", "max tokens", "timeout:", "credential:", "resources:", "token-vault"} {
		if strings.Contains(out, not) {
			t.Errorf("plain status should not print %q:\n%s", not, out)
		}
	}
}

// The project and the harness resolve in the deploy's order, so a bare
// `spinloop runtime status` answers about the harness the same directory's
// factory.yaml deploys.
func TestRuntimeStatus_ResolvesProjectFromFactoryYaml(t *testing.T) {
	isolateConfig(t)
	stubRuntimeStatusRead(t, statusDocument("deployed"), nil)
	project := statusProject(t, true, true)
	t.Chdir(t.TempDir())
	mustWrite(t, "factory.yaml", "dispatch: agentcore\ndispatch-agentcore-project: "+project+"\ndispatch-agentcore-harness: strands\nmodel: qwen3.6-27b\n")

	out, _, err := execStatus(t)
	if err != nil {
		t.Fatalf("runtime status: %v", err)
	}
	for _, want := range []string{"project:     " + project, "harness:     strands", "state:       deployed"} {
		if !strings.Contains(out, want) {
			t.Errorf("status should read its target from factory.yaml, missing %q:\n%s", want, out)
		}
	}
}

// Nothing to report on fails naming both the flag and the file's field, the
// way the deploy's own failure does.
func TestRuntimeStatus_NothingNamesTheProject(t *testing.T) {
	isolateConfig(t)
	stubRuntimeStatusRead(t, statusDocument("deployed"), nil)
	t.Chdir(t.TempDir())

	_, _, err := execStatus(t)
	if err == nil {
		t.Fatal("with nothing naming the project the command should fail")
	}
	for _, want := range []string{"--project", "dispatch-agentcore-project"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the failure should name %q: %v", want, err)
		}
	}
}

// A project that is not an AgentCore project fails the way every verb that
// takes one does — the directory named, nothing read.
func TestRuntimeStatus_ProjectMustBeAProject(t *testing.T) {
	isolateConfig(t)
	stubRuntimeStatusRead(t, statusDocument("deployed"), nil)
	dir := t.TempDir()

	_, _, err := execStatus(t, "--project", filepath.Join(dir, "nowhere"), "--name", "strands")
	if err == nil || !strings.Contains(err.Error(), "nowhere") {
		t.Fatalf("err = %v, want the failure naming the directory", err)
	}
}

// factory.yaml that will not parse is the command's own failure, file named —
// the resolution the deploy makes, made the same way.
func TestRuntimeStatus_UnparsableFactoryYamlNamesTheFile(t *testing.T) {
	isolateConfig(t)
	stubRuntimeStatusRead(t, statusDocument("deployed"), nil)
	t.Chdir(t.TempDir())
	mustWrite(t, "factory.yaml", "dispatch: agentcore\ndispatch-agentcore-project [")

	_, _, err := execStatus(t)
	if err == nil || !strings.Contains(err.Error(), "factory.yaml") {
		t.Fatalf("err = %v, want the failure naming factory.yaml", err)
	}
}

// The harness resolves the same way, and its failure reads the same way: the
// flag it needs and the factory.yaml field that would carry it.
func TestRuntimeStatus_NothingNamesTheHarness(t *testing.T) {
	isolateConfig(t)
	stubRuntimeStatusRead(t, statusDocument("deployed"), nil)
	project := statusProject(t, true, true)
	t.Chdir(t.TempDir())

	_, _, err := execStatus(t, "--project", project)
	if err == nil {
		t.Fatal("with nothing naming the harness the command should fail")
	}
	for _, want := range []string{"--name", "dispatch-agentcore-harness"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the failure should name %q: %v", want, err)
		}
	}
}

// An answer that is not the document is a read that failed, not a project with
// nothing on it: the reason is noted and the project's own facts are printed.
func TestRuntimeStatus_UnparsableAnswerStillPrintsTheProject(t *testing.T) {
	isolateConfig(t)
	stubRuntimeStatusRead(t, "updating the AgentCore CLI…", nil)
	project := statusProject(t, true, true)

	out, stderr, err := execStatus(t, "--project", project, "--name", "strands")
	if err != nil {
		t.Fatalf("an unreadable answer should not fail the command: %v", err)
	}
	if !strings.Contains(stderr, "the deployment state was not read") {
		t.Errorf("the note should say the state went unread:\n%s", stderr)
	}
	for _, want := range []string{"harness:     strands", "model:       qwen3.6-27b"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "state:") {
		t.Errorf("a state that was not read should not be printed:\n%s", out)
	}
}

// A harness the project does not carry was never deployed: the failure names
// the command that deploys it.
func TestRuntimeStatus_UnknownHarnessFailsNamingDeploy(t *testing.T) {
	isolateConfig(t)
	stubRuntimeStatusRead(t, `{"projectName":"myproject","target":"default","region":"us-east-1","resources":[`+
		`{"resourceType":"memory","name":"agent-memory","deploymentState":"deployed"}]}`, nil)
	project := statusProject(t, true, true)

	_, _, err := execStatus(t, "--project", project, "--name", "strands")
	if err == nil || !strings.Contains(err.Error(), "spinloop runtime deploy") {
		t.Fatalf("err = %v, want the failure naming spinloop runtime deploy", err)
	}
}

// A harness registered but not deployed is an answer, not a failure: the state
// says so and the note names the deploy that would change it.
func TestRuntimeStatus_LocalOnlyHarnessNamesDeploy(t *testing.T) {
	isolateConfig(t)
	stubRuntimeStatusRead(t, statusDocument("local-only"), nil)
	project := statusProject(t, true, true)

	out, stderr, err := execStatus(t, "--project", project, "--name", "strands")
	if err != nil {
		t.Fatalf("an undeployed harness is the answer, not a failure: %v", err)
	}
	if !strings.Contains(out, "state:       local-only (not deployed)") {
		t.Errorf("output missing the undeployed state:\n%s", out)
	}
	if !strings.Contains(stderr, "spinloop runtime deploy") {
		t.Errorf("the note should name the deploy that would stand it up:\n%s", stderr)
	}
	if strings.Contains(out, "arn:") {
		t.Errorf("an undeployed harness has no ARN to print:\n%s", out)
	}
}

// With no AgentCore CLI the live state cannot be read, and the project still
// answers with what it carries — the reason noted, the command succeeding.
func TestRuntimeStatus_CliAbsentStillPrintsTheProject(t *testing.T) {
	isolateConfig(t)
	stubRuntimeStatusRead(t, "", exec.ErrNotFound)
	project := statusProject(t, true, true)

	out, stderr, err := execStatus(t, "--project", project, "--name", "strands")
	if err != nil {
		t.Fatalf("a project offline should still report itself: %v", err)
	}
	if !strings.Contains(stderr, "agentcore not found") {
		t.Errorf("the note should name the missing CLI:\n%s", stderr)
	}
	for _, want := range []string{
		"project:     " + project,
		"harness:     strands",
		"model:       qwen3.6-27b",
		"endpoint:    https://gw.lambda-url.us-east-1.on.aws/v1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "state:") || strings.Contains(out, "region:") {
		t.Errorf("the state that was not read should not be printed:\n%s", out)
	}
}

// The same read failing on a project that carries no such harness is not a
// degraded report — it is nothing deployed at all.
func TestRuntimeStatus_CliAbsentAndNoHarnessFailsNamingDeploy(t *testing.T) {
	isolateConfig(t)
	stubRuntimeStatusRead(t, "", errors.New("no credentials"))
	project := statusProject(t, false, false)

	_, _, err := execStatus(t, "--project", project, "--name", "strands")
	if err == nil || !strings.Contains(err.Error(), "spinloop runtime deploy") {
		t.Fatalf("err = %v, want the failure naming spinloop runtime deploy", err)
	}
}

// A project spinloop did not deploy has no scaffold of the shape the deploy
// writes; the state it does have is still reported.
func TestRuntimeStatus_NoScaffoldOmitsItsLines(t *testing.T) {
	isolateConfig(t)
	stubRuntimeStatusRead(t, statusDocument("deployed"), nil)
	project := statusProject(t, true, false)

	out, _, err := execStatus(t, "--project", project, "--name", "strands")
	if err != nil {
		t.Fatalf("runtime status: %v", err)
	}
	if !strings.Contains(out, "state:       deployed") {
		t.Errorf("the live state should still be reported:\n%s", out)
	}
	for _, not := range []string{"model:", "endpoint:"} {
		if strings.Contains(out, not) {
			t.Errorf("a scaffold that does not stand should print no %q:\n%s", not, out)
		}
	}
}

// Verbose adds the harness's own configuration and the resources deployed
// beside it — the diagnostics a harness that will not answer is read with.
// The credential is the provider's address; the token inside it is never
// printed by anything.
func TestRuntimeStatus_VerboseAddsConfigAndResources(t *testing.T) {
	isolateConfig(t)
	stubRuntimeStatusRead(t, statusDocument("deployed"), nil)
	project := statusProject(t, true, true)

	out, _, err := execStatus(t, "--project", project, "--name", "strands", "--verbose")
	if err != nil {
		t.Fatalf("runtime status --verbose: %v", err)
	}
	for _, want := range []string{
		"memory:      on",
		"max iterations: 25",
		"max tokens:  4096",
		"timeout:     600 s",
		"skills:      1",
		"credential:  arn:aws:bedrock-agentcore:us-east-1:1:token-vault/default/apikeycredentialprovider/strands-gateway",
		"  harness        strands              deployed",
		"  memory         agent-memory         local-only",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("verbose output missing %q:\n%s", want, out)
		}
	}
}

// A project answers with what the CLI said: a resource the reply left without
// a state is `unknown`, and a project that declares nothing prints no resource
// list at all rather than an empty one.
func TestRuntimeStatus_ResourcesReadAsTheyCome(t *testing.T) {
	isolateConfig(t)
	project := statusProject(t, true, true)
	var doc string
	var readErr error
	orig := runRuntimeCapture
	t.Cleanup(func() { runRuntimeCapture = orig })
	runRuntimeCapture = func(_ string, _ []string) (string, error) { return doc, readErr }

	doc = `{"projectName":"myproject","target":"default","region":"us-east-1","resources":[` +
		`{"resourceType":"harness","name":"strands","arn":"arn:aws:bedrock-agentcore:us-east-1:1:harness/x"}]}`
	out, _, err := execStatus(t, "--project", project, "--name", "strands", "-v")
	if err != nil {
		t.Fatalf("runtime status: %v", err)
	}
	if !strings.Contains(out, "state:       unknown (not deployed)") {
		t.Errorf("a resource with no state should say so, not print a blank:\n%s", out)
	}
	if !strings.Contains(out, "arn:         arn:aws:bedrock-agentcore:us-east-1:1:harness/x") {
		t.Errorf("an ARN the reply carried is a fact worth printing:\n%s", out)
	}
	if !strings.Contains(out, "harness        strands              unknown") {
		t.Errorf("the resource list should carry the same word:\n%s", out)
	}

	// With no live read there is no topology to list — the project's own
	// facts and the verbose configuration, and nothing invented.
	doc, readErr = "", errors.New("no credentials")
	out, _, err = execStatus(t, "--project", project, "--name", "strands", "-v")
	if err != nil {
		t.Fatalf("runtime status: %v", err)
	}
	if strings.Contains(out, "resources:") {
		t.Errorf("a state that was not read should list no resources:\n%s", out)
	}
	for _, want := range []string{"memory:      on", "credential:  arn:aws:"} {
		if !strings.Contains(out, want) {
			t.Errorf("the scaffold still answers under --verbose, missing %q:\n%s", want, out)
		}
	}
}

// The command appears in --help and in tab completion, like its siblings.
func TestRuntimeStatusHelpAndCompletion(t *testing.T) {
	isolateConfig(t)
	stubRuntimeStatusRead(t, statusDocument("deployed"), nil)

	out, err := rootExec(t, "runtime", "--help")
	if err != nil {
		t.Fatalf("runtime --help: %v", err)
	}
	for _, want := range []string{"init", "deploy", "status"} {
		if !strings.Contains(out, want) {
			t.Errorf("runtime --help should list %q:\n%s", want, out)
		}
	}

	candidates, _ := complete(t, "runtime", "")
	if !hasAll(candidates, "init", "deploy", "status") {
		t.Errorf("runtime completion should offer init, deploy and status, got: %v", candidates)
	}
}
