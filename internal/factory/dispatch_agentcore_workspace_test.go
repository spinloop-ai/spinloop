package factory

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	bedrocktypes "github.com/aws/aws-sdk-go-v2/service/bedrockagentcore/types"
	"github.com/spinloop-ai/spinloop/internal/workspace"
)

// fakeSessionWorkspace stands in for the S3 store the agentcore launcher
// brackets its invocations with: presence answers, signed URLs, and no
// byte transfer — the session's curl and tar do that part the launcher
// never sees.
type fakeSessionWorkspace struct {
	has      bool
	getURL   string
	putURL   string
	excludes []string
	hasErr   error
	getErr   error
	putErr   error
	gets     int
	puts     int
}

func (f *fakeSessionWorkspace) HasSnapshot(context.Context, workspace.Scope) (bool, error) {
	return f.has, f.hasErr
}

func (f *fakeSessionWorkspace) PresignGet(_ context.Context, _ string) (string, error) {
	f.gets++
	if f.getErr != nil {
		return "", f.getErr
	}
	if f.getURL == "" {
		return "https://ws.s3.test/ws/items/a.tar.gz?X-Amz-Signature=get", nil
	}
	return f.getURL, nil
}

func (f *fakeSessionWorkspace) PresignPut(_ context.Context, _ string) (string, error) {
	f.puts++
	if f.putErr != nil {
		return "", f.putErr
	}
	if f.putURL == "" {
		return "https://ws.s3.test/ws/items/a.tar.gz?X-Amz-Signature=put", nil
	}
	return f.putURL, nil
}

func (f *fakeSessionWorkspace) SnapshotExcludes() []string {
	if f.excludes == nil {
		return workspace.DefaultExcludes
	}
	return f.excludes
}

// execRecorder records every session command and answers each with the
// next scripted output/error; a spent script answers with the last
// entry, nil when the script is empty. The packer probe is not
// recorded — it is the run's one setup question — and answers with the
// recorder's tool (tar by default, "none" for an image without one).
type execRecorder struct {
	cmds    []agentcoreCommand
	outs    []string
	errs    []error
	stopped chan struct{}
	tool    string
	probes  int
}

func (r *execRecorder) exec(ctx context.Context, cmd agentcoreCommand) (string, error) {
	if cmd.command == workspace.ToolProbe {
		r.probes++
		switch r.tool {
		case "", "tar":
			return "tar\n", nil
		case "none":
			return "", nil
		}
		return r.tool + "\n", nil
	}
	if r.stopped != nil {
		<-ctx.Done()
		return "", errors.New("the item was stopped mid-sync")
	}
	r.cmds = append(r.cmds, cmd)
	i := len(r.cmds) - 1
	var err error
	if i < len(r.errs) {
		err = r.errs[i]
	} else if len(r.errs) > 0 {
		err = r.errs[len(r.errs)-1]
	}
	if err != nil {
		return "", err
	}
	if i < len(r.outs) {
		return r.outs[i], nil
	}
	return "4096\n", nil
}

func testWorkspaceLauncher(t *testing.T, ws sessionWorkspace, execs *execRecorder) (*agentcoreLauncher, string) {
	t.Helper()
	l, _, _, project := testAgentcoreLauncher(t)
	work := filepath.Join(project, "..")
	dir := filepath.Join(work, "item")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	l.exec = execs.exec
	if ws != nil {
		l.WithWorkspace(ws)
	}
	return l, dir
}

func itemIn(dir string) Item {
	return Item{ID: "add-retry", Instructions: "add retry support", Dir: dir}
}

func runAndWait(t *testing.T, l *agentcoreLauncher, item Item) (error, string) {
	t.Helper()
	logPath := filepath.Join(t.TempDir(), "item.log")
	child, _, err := l.Launch(item, logPath)
	if err != nil {
		return err, logPath
	}
	return child.Wait(), logPath
}

func TestAgentcoreWorkspace_BracketsTheInvoke(t *testing.T) {
	ws := &fakeSessionWorkspace{has: true}
	ex := &execRecorder{outs: []string{"4194304\n", "5242880\n"}}
	l, dir := testWorkspaceLauncher(t, ws, ex)

	err, _ := runAndWait(t, l, itemIn(dir))
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if len(ex.cmds) != 2 {
		t.Fatalf("session commands = %d, want pull then push: %v", len(ex.cmds), ex.cmds)
	}
	pull, push := ex.cmds[0].command, ex.cmds[1].command
	for _, want := range []string{"/workspace/add-retry", "curl -fsSL", "tar xzf", ws.getURL, "set -e"} {
		if !strings.Contains(pull, want) {
			t.Errorf("the pull command %q lacks %q", pull, want)
		}
	}
	for _, want := range []string{"/workspace/add-retry", "tar czf", "curl -fsSL -T", ws.putURL, "--exclude='node_modules'", "--exclude='.venv'"} {
		if !strings.Contains(push, want) {
			t.Errorf("the push command %q lacks %q", push, want)
		}
	}
	for i, c := range ex.cmds {
		if c.sessionID == "" || c.arn == "" {
			t.Errorf("command %d runs outside the session: %+v", i, c)
		}
	}
}

func TestAgentcoreWorkspace_StepPromptNamesTheDirectory(t *testing.T) {
	ws := &fakeSessionWorkspace{has: true}
	ex := &execRecorder{}
	l, dir := testWorkspaceLauncher(t, ws, ex)
	var gotPrompt string
	l.invoke = func(_ context.Context, inv agentcoreInvocation) (agentcoreStream, error) {
		gotPrompt = inv.prompt
		return newFakeAgentcoreStream(), nil
	}
	if err, _ := runAndWait(t, l, itemIn(dir)); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if !strings.Contains(gotPrompt, "/workspace/add-retry") {
		t.Fatalf("the prompt does not name the workspace directory: %q", gotPrompt)
	}
	if !strings.HasPrefix(gotPrompt, "add retry support") {
		t.Fatalf("the prompt no longer leads with the instructions: %q", gotPrompt)
	}
}

func TestAgentcoreWorkspace_CleanStartPullsAnEmptyScratch(t *testing.T) {
	ws := &fakeSessionWorkspace{has: false}
	ex := &execRecorder{}
	l, dir := testWorkspaceLauncher(t, ws, ex)
	err, logPath := runAndWait(t, l, itemIn(dir))
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if len(ex.cmds) != 2 {
		t.Fatalf("session commands = %d, want clean + push", len(ex.cmds))
	}
	if strings.Contains(ex.cmds[0].command, "curl") {
		t.Fatalf("the empty-store pull fetched a snapshot that does not stand: %q", ex.cmds[0].command)
	}
	if !strings.Contains(ex.cmds[0].command, "mkdir -p '/workspace/add-retry'") {
		t.Fatalf("the empty-store pull did not provision the scratch: %q", ex.cmds[0].command)
	}
	if ws.gets != 0 {
		t.Error("no GET url should be signed for an absent snapshot")
	}
	if ws.puts != 1 {
		t.Error("the snapshot should be born at the clean end")
	}
	assertLogNotice(t, logPath, "workspace: clean start")
	assertLogNotice(t, logPath, "workspace: synced")
}

func TestAgentcoreWorkspace_SyncsAreNotedInTheLog(t *testing.T) {
	ws := &fakeSessionWorkspace{has: true}
	ex := &execRecorder{outs: []string{"4194304\n", "5242880\n"}}
	l, dir := testWorkspaceLauncher(t, ws, ex)
	err, logPath := runAndWait(t, l, itemIn(dir))
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	text := readFile(t, logPath)
	if strings.Contains(text, "X-Amz-Signature") || strings.Contains(text, "ws.s3.test") {
		t.Fatalf("the kept log carries a presigned URL: %s", text)
	}
	assertLogNotice(t, logPath, "workspace: mirrored 4.0 MB from the store")
	assertLogNotice(t, logPath, "workspace: synced 5.0 MB back to the store")
}

func TestAgentcoreWorkspace_FailedTurnPushesNothing(t *testing.T) {
	ws := &fakeSessionWorkspace{has: true}
	ex := &execRecorder{}
	l, dir := testWorkspaceLauncher(t, ws, ex)
	l.invoke = func(context.Context, agentcoreInvocation) (agentcoreStream, error) {
		return nil, errors.New("the data plane refused")
	}
	err, _ := runAndWait(t, l, itemIn(dir))
	if err == nil {
		t.Fatal("the failed invocation ended the item cleanly")
	}
	if len(ex.cmds) != 1 || !strings.Contains(ex.cmds[0].command, "curl -fsSL -o") {
		t.Fatalf("expected only the pull to have run, got %v", ex.cmds)
	}
	if ws.puts != 0 {
		t.Error("a failed turn pushed a snapshot")
	}
}

func TestAgentcoreWorkspace_StoppedItemPushesNothing(t *testing.T) {
	ws := &fakeSessionWorkspace{has: true}
	ex := &execRecorder{stopped: make(chan struct{})}
	l, dir := testWorkspaceLauncher(t, ws, ex)
	l.invoke = func(context.Context, agentcoreInvocation) (agentcoreStream, error) {
		return &openAgentcoreStream{events: make(chan bedrocktypes.InvokeHarnessStreamOutput)}, nil
	}
	logPath := filepath.Join(t.TempDir(), "item.log")
	child, _, err := l.Launch(itemIn(dir), logPath)
	if err != nil {
		t.Fatal(err)
	}
	child.Stop()
	if err := child.Wait(); err == nil {
		t.Fatal("the stopped item ended cleanly")
	}
	if len(ex.cmds) != 0 || ws.puts != 0 {
		t.Fatalf("a stopped item synced: %d commands, %d pushes", len(ex.cmds), ws.puts)
	}
}

func TestAgentcoreWorkspace_PushFailureFailsTheStep(t *testing.T) {
	ws := &fakeSessionWorkspace{has: true}
	ex := &execRecorder{errs: []error{nil, errors.New("curl: (22) uploaded failed with https://ws.s3.test/ws/items/a.tar.gz?X-Amz-Signature=leak")}}
	l, dir := testWorkspaceLauncher(t, ws, ex)
	err, _ := runAndWait(t, l, itemIn(dir))
	if err == nil {
		t.Fatal("a failed push ended the step clean")
	}
	if !strings.Contains(err.Error(), "workspace sync-back failed") {
		t.Fatalf("the failure does not name the sync: %v", err)
	}
	if strings.Contains(err.Error(), "X-Amz-Signature") {
		t.Fatalf("the failure echoed the presigned URL: %v", err)
	}
}

func TestAgentcoreWorkspace_PullFailureFailsBeforeTheAgent(t *testing.T) {
	ws := &fakeSessionWorkspace{has: true}
	ex := &execRecorder{errs: []error{errors.New("curl: (22) the download failed")}}
	l, dir := testWorkspaceLauncher(t, ws, ex)
	var invoked bool
	l.invoke = func(context.Context, agentcoreInvocation) (agentcoreStream, error) {
		invoked = true
		return newFakeAgentcoreStream(), nil
	}
	err, _ := runAndWait(t, l, itemIn(dir))
	if err == nil || !strings.Contains(err.Error(), "mirror-in failed") {
		t.Fatalf("the pull failure did not fail the attempt naming the mirror: %v", err)
	}
	if invoked {
		t.Error("the agent ran after the mirror failed")
	}
}

func TestAgentcoreWorkspace_NoWorkspaceChangesNothing(t *testing.T) {
	ex := &execRecorder{}
	l, dir := testWorkspaceLauncher(t, nil, ex)
	err, logPath := runAndWait(t, l, itemIn(dir))
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if len(ex.cmds) != 0 {
		t.Fatalf("commands ran without a workspace store: %v", ex.cmds)
	}
	text := readFile(t, logPath)
	if strings.Contains(text, "workspace:") {
		t.Fatalf("the log carries workspace notices without a store: %s", text)
	}
	var log agentcoreLog
	if err := json.Unmarshal([]byte(text), &log); err != nil {
		t.Fatalf("the log is not the invocation's JSON any more: %v", err)
	}
	if len(log.Transcript) == 0 || log.Transcript[0].Text != "add retry support" {
		t.Fatalf("the prompt gained the workspace note without a store: %+v", log.Transcript)
	}
}

func TestAgentcoreWorkspace_CommandQuotingAndBytes(t *testing.T) {
	cmd := pullCommand("it's", "https://x.test/a?sig=1'x", "tar")
	if !strings.Contains(cmd, `it'\''s`) {
		t.Fatalf("the apostrophe in the item id is not shell-quoted: %s", cmd)
	}
	if got := bytesReported("tar: whatever\n4096\n"); got != 4096 {
		t.Fatalf("bytesReported = %d; want 4096", got)
	}
	if got := bytesReported("nonsense"); got != 0 {
		t.Fatalf("bytesReported over junk = %d; want 0", got)
	}
}

func assertLogNotice(t *testing.T, logPath, want string) {
	t.Helper()
	text := readFile(t, logPath)
	if !strings.Contains(text, want) {
		t.Fatalf("the kept log lacks %q:\n%s", want, text)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// The probe settles the packer once per run, and every transfer after it
// speaks the tool that answered: a python3 image packs with python3 -c
// and the arguments in the environment, never tar.
func TestAgentcoreWorkspace_PackerProbeCommandsTheSession(t *testing.T) {
	ws := &fakeSessionWorkspace{has: true}
	ex := &execRecorder{outs: []string{"4194304\n", "5242880\n"}, tool: "python3"}
	l, dir := testWorkspaceLauncher(t, ws, ex)
	item := itemIn(dir)
	item.ID = "one"

	err, _ := runAndWait(t, l, item)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if ex.probes != 1 {
		t.Errorf("probes = %d, want one", ex.probes)
	}
	if len(ex.cmds) != 2 {
		t.Fatalf("commands = %d, want pull then push: %v", len(ex.cmds), ex.cmds)
	}
	pull, push := ex.cmds[0].command, ex.cmds[1].command
	if strings.Contains(pull, "tar ") || strings.Contains(push, "tar ") {
		t.Errorf("a python3 session was commanded tar anyway:\n%s\n%s", pull, push)
	}
	for _, want := range []string{"python3 -c", "SPINLOOP_WORKSPACE_TARBALL="} {
		if !strings.Contains(pull, want) {
			t.Errorf("the pull should carry %q: %s", want, pull)
		}
	}
	for _, want := range []string{"python3 -c", "SPINLOOP_WORKSPACE_ROOT=", "SPINLOOP_WORKSPACE_EXCLUDES="} {
		if !strings.Contains(push, want) {
			t.Errorf("the push should carry %q: %s", want, push)
		}
	}

	// The probe asked once: a second item's attempt speaks the same tool
	// without re-asking.
	if err, _ := runAndWait(t, l, itemWithID(dir, "two")); err != nil {
		t.Fatalf("second Wait: %v", err)
	}
	if ex.probes != 1 {
		t.Errorf("the second attempt re-probed: %d probes, want 1 held from the run", ex.probes)
	}
}

func itemWithID(dir, id string) Item {
	it := itemIn(dir)
	it.ID = id
	return it
}

// An image with none of the three is refused before the mirror runs:
// an item must not work a step whose files can never be durable. The
// refusal names all three tools and where to put one.
func TestAgentcoreWorkspace_NoPackerRefusesTheItem(t *testing.T) {
	ws := &fakeSessionWorkspace{has: true}
	ex := &execRecorder{tool: "none"}
	l, dir := testWorkspaceLauncher(t, ws, ex)

	err, _ := runAndWait(t, l, itemIn(dir))
	if err == nil {
		t.Fatal("an image with no packer should fail the item")
	}
	for _, want := range []string{"tar", "python3", "node", "harness image"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal should name %q: %v", want, err)
		}
	}
	if len(ex.cmds) != 0 {
		t.Errorf("no transfer should run once the probe refused: %v", ex.cmds)
	}
}
