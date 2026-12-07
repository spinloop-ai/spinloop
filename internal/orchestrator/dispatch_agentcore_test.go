package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	bedrocktypes "github.com/aws/aws-sdk-go-v2/service/bedrockagentcore/types"
	"github.com/spinloop-ai/spinloop/internal/harness"
)

// agentcoreResolveRecorder is the fake ARN-resolution seam: it records how
// often a run resolved, and answers with the ARN and region a test
// configures (or a resolution failure).
type agentcoreResolveRecorder struct {
	calls  int
	arn    string
	region string
	err    error
}

func (r *agentcoreResolveRecorder) resolve(ctx context.Context) (string, string, error) {
	r.calls++
	if r.err != nil {
		return "", "", r.err
	}
	return r.arn, r.region, nil
}

// agentcoreInvokeRecorder is the fake invocation seam: it records each
// invocation's inputs and answers with the stream a test configures (or an
// empty, closed one).
type agentcoreInvokeRecorder struct {
	calls []agentcoreInvocation
	err   error
	// stream is what each invocation answers with; nil answers with an
	// empty, closed stream.
	stream agentcoreStream
}

func (r *agentcoreInvokeRecorder) invoke(ctx context.Context, inv agentcoreInvocation) (agentcoreStream, error) {
	r.calls = append(r.calls, inv)
	if r.err != nil {
		return nil, r.err
	}
	if r.stream != nil {
		return r.stream, nil
	}
	return newFakeAgentcoreStream(), nil
}

// fakeAgentcoreStream is a finished stream: its events, already queued,
// then its end error (if any).
type fakeAgentcoreStream struct {
	events chan bedrocktypes.InvokeHarnessStreamOutput
	err    error
}

func newFakeAgentcoreStream(events ...bedrocktypes.InvokeHarnessStreamOutput) *fakeAgentcoreStream {
	ch := make(chan bedrocktypes.InvokeHarnessStreamOutput, len(events))
	for _, ev := range events {
		ch <- ev
	}
	close(ch)
	return &fakeAgentcoreStream{events: ch}
}

func (f *fakeAgentcoreStream) Events() <-chan bedrocktypes.InvokeHarnessStreamOutput { return f.events }
func (f *fakeAgentcoreStream) Err() error                                            { return f.err }
func (f *fakeAgentcoreStream) Close() error                                          { return nil }

// openAgentcoreStream is a stream that never ends on its own: the events
// channel stays empty, so only the item's stop ends the invocation.
type openAgentcoreStream struct {
	events chan bedrocktypes.InvokeHarnessStreamOutput
}

func (s *openAgentcoreStream) Events() <-chan bedrocktypes.InvokeHarnessStreamOutput { return s.events }
func (s *openAgentcoreStream) Err() error                                            { return nil }
func (s *openAgentcoreStream) Close() error                                          { return nil }

func testAgentcoreLauncher(t *testing.T) (*agentcoreLauncher, *agentcoreResolveRecorder, *agentcoreInvokeRecorder, string) {
	t.Helper()
	work := t.TempDir()
	project := filepath.Join(work, "project")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	h, ok := harness.Lookup("strands")
	if !ok {
		t.Fatal("strands should be registered")
	}
	l := NewAgentcoreLauncher(h, "http://gateway:4000", "the-token", project, "my-harness", false)
	res := &agentcoreResolveRecorder{arn: "arn:aws:bedrock-agentcore:us-east-1:123456789012:harness/testproject_default_my-harness", region: "us-east-1"}
	inv := &agentcoreInvokeRecorder{}
	l.resolve = res.resolve
	l.invoke = inv.invoke
	return l, res, inv, project
}

func TestAgentcoreLaunch_InvokesTheDeployedHarness(t *testing.T) {
	l, res, inv, project := testAgentcoreLauncher(t)
	inv.stream = newFakeAgentcoreStream(textDelta(0, "the answer"))
	work := filepath.Join(project, "..")
	dir := filepath.Join(work, "item")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	item := Item{ID: "item-1", Instructions: "do the thing", Dir: dir}
	node := runningNode("n", "org/model", nil)
	logPath := filepath.Join(work, "item-1.log")

	child, sessionID, err := l.Launch(item, node, logPath)
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if child == nil {
		t.Fatal("Launch returned no child")
	}
	if !validSessionID(sessionID) {
		t.Errorf("the launch should run under a fresh v4 UUID session, got %q", sessionID)
	}
	if err := child.Wait(); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if res.calls != 1 {
		t.Fatalf("resolve calls = %d, want 1", res.calls)
	}
	if len(inv.calls) != 1 {
		t.Fatalf("invoke calls = %d, want 1", len(inv.calls))
	}
	call := inv.calls[0]
	if call.arn != res.arn {
		t.Errorf("invoked ARN = %q, want the resolved %q", call.arn, res.arn)
	}
	if call.region != "us-east-1" {
		t.Errorf("region = %q, want the resolved one", call.region)
	}
	if call.prompt != "do the thing" {
		t.Errorf("prompt = %q, want the item's instructions", call.prompt)
	}
	if !validSessionID(call.sessionID) {
		t.Errorf("session id %q is not a fresh v4 UUID", call.sessionID)
	}
	if call.sessionID != sessionID {
		t.Errorf("the invocation ran under %q, but the launch returned %q", call.sessionID, sessionID)
	}
	// The workspace subdirectory is created even though nothing runs there.
	if fi, err := os.Stat(filepath.Join(dir, "workspace")); err != nil || !fi.IsDir() {
		t.Errorf("workspace directory missing: %v", err)
	}
	// The kept log is the invocation's JSON: the session, the turn, and the
	// user's prompt first in the transcript.
	var log agentcoreLog
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("reading the kept log: %v", err)
	}
	if err := json.Unmarshal(data, &log); err != nil {
		t.Fatalf("the kept log is not the invocation's JSON: %v", err)
	}
	if log.SessionID != call.sessionID {
		t.Errorf("log session = %q, want %q", log.SessionID, call.sessionID)
	}
	if len(log.Transcript) != 2 || log.Transcript[0].Kind != "user" || log.Transcript[0].Text != "do the thing" {
		t.Errorf("transcript = %+v, want the user's prompt first", log.Transcript)
	}
	if len(log.Transcript) == 2 && (log.Transcript[1].Kind != "text" || log.Transcript[1].Text != "the answer") {
		t.Errorf("transcript's second item = %+v, want the agent's text", log.Transcript[1])
	}
}

func TestAgentcoreLaunch_ResolvesTheArnOncePerRun(t *testing.T) {
	l, res, inv, project := testAgentcoreLauncher(t)
	work := filepath.Join(project, "..")
	node := runningNode("n", "org/model", nil)
	for i, id := range []string{"item-1", "item-2"} {
		dir := filepath.Join(work, id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		child, _, err := l.Launch(Item{ID: id, Instructions: "x", Dir: dir}, node, filepath.Join(work, id+".log"))
		if err != nil {
			t.Fatalf("Launch %s: %v", id, err)
		}
		if err := child.Wait(); err != nil {
			t.Fatalf("Wait %s: %v", id, err)
		}
		if i == 0 {
			continue
		}
	}
	if res.calls != 1 {
		t.Errorf("resolve calls = %d, want 1: the deployment does not change under a run", res.calls)
	}
	if len(inv.calls) != 2 {
		t.Errorf("invoke calls = %d, want 2: every item invokes", len(inv.calls))
	}
	if inv.calls[0].sessionID == inv.calls[1].sessionID {
		t.Error("every item's invocation should run under a fresh session")
	}
}

func TestAgentcoreLaunch_FailureNamesTheItem(t *testing.T) {
	l, _, _, _ := testAgentcoreLauncher(t)
	item := Item{ID: "missing", Instructions: "x", Dir: filepath.Join(t.TempDir(), "nope")}
	node := runningNode("n", "org/model", nil)

	if _, _, err := l.Launch(item, node, filepath.Join(t.TempDir(), "log")); err == nil {
		t.Error("Launch with a missing directory should fail")
	} else if !strings.Contains(err.Error(), "missing") {
		t.Errorf("error should name the item: %v", err)
	}
}

func TestAgentcoreLaunch_ResolveFailureEndsTheItem(t *testing.T) {
	l, res, inv, _ := testAgentcoreLauncher(t)
	res.err = errors.New("no deployed state")
	dir := t.TempDir()
	item := Item{ID: "item-1", Instructions: "x", Dir: dir}
	node := runningNode("n", "org/model", nil)
	logPath := filepath.Join(t.TempDir(), "log")

	child, _, err := l.Launch(item, node, logPath)
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	err = child.Wait()
	if err == nil {
		t.Fatal("a resolution failure should end the item")
	}
	if !strings.Contains(err.Error(), "item-1") || !strings.Contains(err.Error(), "no deployed state") {
		t.Errorf("error should name the item and the cause: %v", err)
	}
	if len(inv.calls) != 0 {
		t.Error("a failed resolution should not invoke")
	}
	// The log still keeps the failure, the way every outcome is kept.
	var log agentcoreLog
	data, rerr := os.ReadFile(logPath)
	if rerr != nil {
		t.Fatalf("reading the kept log: %v", rerr)
	}
	if uerr := json.Unmarshal(data, &log); uerr != nil {
		t.Fatalf("the kept log is not the invocation's JSON: %v", uerr)
	}
	if len(log.Transcript) == 0 || log.Transcript[len(log.Transcript)-1].Kind != "error" {
		t.Errorf("transcript = %+v, want the failure kept last", log.Transcript)
	}
}

func TestAgentcoreLaunch_InvokeFailureEndsTheItem(t *testing.T) {
	l, _, inv, _ := testAgentcoreLauncher(t)
	inv.err = errors.New("boom")
	dir := t.TempDir()
	item := Item{ID: "item-1", Instructions: "x", Dir: dir}
	node := runningNode("n", "org/model", nil)

	child, _, err := l.Launch(item, node, filepath.Join(t.TempDir(), "log"))
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	err = child.Wait()
	if err == nil {
		t.Fatal("a failing invocation should end the item")
	}
	if !strings.Contains(err.Error(), "item-1") || !strings.Contains(err.Error(), "invoking the harness") || !strings.Contains(err.Error(), "boom") {
		t.Errorf("error should name the item, the act and the cause: %v", err)
	}
}

func TestAgentcoreLaunch_StreamFailureEndsTheItem(t *testing.T) {
	l, _, inv, _ := testAgentcoreLauncher(t)
	stream := newFakeAgentcoreStream()
	stream.err = errors.New("the connection dropped")
	inv.stream = stream
	dir := t.TempDir()
	item := Item{ID: "item-1", Instructions: "x", Dir: dir}
	node := runningNode("n", "org/model", nil)

	child, _, err := l.Launch(item, node, filepath.Join(t.TempDir(), "log"))
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	err = child.Wait()
	if err == nil {
		t.Fatal("a failed stream should end the item")
	}
	if !strings.Contains(err.Error(), "the connection dropped") {
		t.Errorf("error should carry the stream's own failure: %v", err)
	}
}

func TestAgentcoreLaunch_StopEndsTheItemAndKeepsWhatReached(t *testing.T) {
	l, _, inv, _ := testAgentcoreLauncher(t)
	inv.stream = &openAgentcoreStream{events: make(chan bedrocktypes.InvokeHarnessStreamOutput)}
	dir := t.TempDir()
	item := Item{ID: "item-1", Instructions: "x", Dir: dir}
	node := runningNode("n", "org/model", nil)
	logPath := filepath.Join(t.TempDir(), "log")

	child, _, err := l.Launch(item, node, logPath)
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	// Let the goroutine reach its wait on the stream, then stop the item.
	child.Stop()
	err = child.Wait()
	if err == nil {
		t.Fatal("a stopped item should end with an error, the way a killed process does")
	}
	if !strings.Contains(err.Error(), "stopped") {
		t.Errorf("error should say the item was stopped: %v", err)
	}
	// Kill after a Stop has had its grace is the same act on a remote
	// invocation, and must not hang or panic.
	child.Kill()
	var log agentcoreLog
	data, rerr := os.ReadFile(logPath)
	if rerr != nil {
		t.Fatalf("reading the kept log: %v", rerr)
	}
	if uerr := json.Unmarshal(data, &log); uerr != nil {
		t.Fatalf("the kept log is not the invocation's JSON: %v", uerr)
	}
	if len(log.Transcript) == 0 || log.Transcript[len(log.Transcript)-1].Kind != "notice" {
		t.Errorf("transcript = %+v, want the stop kept as a notice", log.Transcript)
	}
}

func TestAgentcoreLauncher_WithBaseDir(t *testing.T) {
	l, _, _, _ := testAgentcoreLauncher(t)
	base := t.TempDir()
	l.WithBaseDir(base)
	// A relative item dir resolves against the base dir.
	if err := os.MkdirAll(filepath.Join(base, "relative"), 0o755); err != nil {
		t.Fatal(err)
	}
	item := Item{ID: "item-1", Instructions: "x", Dir: "relative"}
	node := runningNode("n", "org/model", nil)
	child, _, err := l.Launch(item, node, filepath.Join(t.TempDir(), "log"))
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if err := child.Wait(); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if fi, err := os.Stat(filepath.Join(base, "relative", "workspace")); err != nil || !fi.IsDir() {
		t.Errorf("workspace should resolve against the base dir: %v", err)
	}
}

// -- the turn accumulator --

func TestAgentcoreTurn_KeepsTheTranscript(t *testing.T) {
	turn := newAgentcoreTurn()
	turn.sessionID = "sess"
	turn.add(&agentcoreTranscriptItem{Kind: "user", Text: "do the thing"})
	turn.apply(messageStart())
	turn.apply(textDelta(0, "let me "))
	turn.apply(textDelta(0, "search"))
	turn.apply(reasoningDelta(1, "thinking hard"))
	turn.apply(toolUseStart(2, "tu-1", "search"))
	turn.apply(toolUseInputDelta(2, `{"q":"cats"`))
	turn.apply(toolUseInputDelta(2, `}`))
	turn.apply(contentBlockStop(2))
	turn.apply(toolResultStart(3, "tu-1"))
	turn.apply(toolResultTextDelta(3, "two cats"))
	turn.apply(messageStop(bedrocktypes.HarnessStopReasonEndTurn))
	turn.apply(metadata(123, 45))

	if turn.stopReason != "end_turn" {
		t.Errorf("stopReason = %q, want end_turn", turn.stopReason)
	}
	if turn.usage == nil || turn.usage.TotalTokens == nil || *turn.usage.TotalTokens != 123 {
		t.Errorf("usage = %+v, want the metadata's", turn.usage)
	}
	if turn.latencyMs == nil || *turn.latencyMs != 45 {
		t.Errorf("latencyMs = %v, want 45", turn.latencyMs)
	}
	want := []string{"user", "text", "reasoning", "tool"}
	if len(turn.items) != len(want) {
		t.Fatalf("transcript has %d items, want %d: %+v", len(turn.items), len(want), turn.items)
	}
	for i, kind := range want {
		if turn.items[i].Kind != kind {
			t.Errorf("item %d kind = %q, want %q", i, turn.items[i].Kind, kind)
		}
	}
	if turn.items[1].Text != "let me search" {
		t.Errorf("text = %q, want the deltas joined", turn.items[1].Text)
	}
	if turn.items[2].Text != "thinking hard" {
		t.Errorf("reasoning = %q, want the delta", turn.items[2].Text)
	}
	tool := turn.items[3]
	if tool.ToolUseID != "tu-1" || tool.Name != "search" {
		t.Errorf("tool = %+v, want the named tool", tool)
	}
	if tool.Input != `{"q":"cats"}` {
		t.Errorf("tool input = %q, want the compacted JSON", tool.Input)
	}
	if tool.Status != "success" {
		t.Errorf("tool status = %q, want success", tool.Status)
	}
	if tool.Result != "two cats" {
		t.Errorf("tool result = %q, want the streamed text", tool.Result)
	}
}

func TestAgentcoreTurn_UnnormalStopReasonIsKeptAsANotice(t *testing.T) {
	turn := newAgentcoreTurn()
	turn.apply(messageStop(bedrocktypes.HarnessStopReason("max_tokens")))
	if turn.stopReason != "max_tokens" {
		t.Fatalf("stopReason = %q", turn.stopReason)
	}
	if len(turn.items) != 1 || turn.items[0].Kind != "notice" || !strings.Contains(turn.items[0].Text, "max_tokens") {
		t.Errorf("items = %+v, want a notice naming the reason", turn.items)
	}
}

func TestAgentcoreTurn_ToolResultErrorStatus(t *testing.T) {
	turn := newAgentcoreTurn()
	turn.apply(toolUseStart(0, "tu-1", "search"))
	turn.apply(&bedrocktypes.InvokeHarnessStreamOutputMemberContentBlockStart{
		Value: bedrocktypes.HarnessContentBlockStartEvent{
			ContentBlockIndex: int32Ptr(1),
			Start: &bedrocktypes.HarnessContentBlockStartMemberToolResult{
				Value: bedrocktypes.HarnessToolResultBlockStart{
					ToolUseId: strPtr("tu-1"),
					Status:    bedrocktypes.HarnessToolUseStatusError,
				},
			},
		},
	})
	if turn.items[0].Status != "error" {
		t.Errorf("tool status = %q, want error", turn.items[0].Status)
	}
}

func TestCompactAgentcoreJSON(t *testing.T) {
	if got := compactAgentcoreJSON(`{ "q":  "cats" }`); got != `{"q":"cats"}` {
		t.Errorf("compact = %q", got)
	}
	if got := compactAgentcoreJSON("not json  "); got != "not json" {
		t.Errorf("non-JSON should be kept trimmed, got %q", got)
	}
}

// -- resolution --

func TestStackExportName(t *testing.T) {
	got := stackExportName("AgentCore-testproject-default", "Harness", "my_harness", "Arn")
	want := "AgentCore-testproject-default-Harness-my-harness-Arn"
	if got != want {
		t.Errorf("export name = %q, want %q", got, want)
	}
	if got := stackExportName("Stack", "we!rd_name"); got != "Stack-werd-name" {
		t.Errorf("invalid characters should drop out, got %q", got)
	}
}

func TestPickAgentcoreTarget(t *testing.T) {
	writeState := func(t *testing.T, state string) string {
		t.Helper()
		project := t.TempDir()
		dir := filepath.Join(project, "agentcore", ".cli")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "deployed-state.json"), []byte(state), 0o600); err != nil {
			t.Fatal(err)
		}
		return project
	}

	t.Run("no recorded deployment", func(t *testing.T) {
		if _, err := pickAgentcoreTarget(t.TempDir()); err == nil || !strings.Contains(err.Error(), "agentcore deploy") {
			t.Errorf("err = %v, want one naming the deploy", err)
		}
	})

	t.Run("no targets", func(t *testing.T) {
		project := writeState(t, `{"targets":{}}`)
		if _, err := pickAgentcoreTarget(project); err == nil {
			t.Error("a deployment with no targets should fail")
		}
	})

	t.Run("the single target", func(t *testing.T) {
		project := writeState(t, `{"targets":{"eu-west":{"stackArn":"arn:aws:cloudformation:eu-west-1:1:stack/S"}}}`)
		target, err := pickAgentcoreTarget(project)
		if err != nil {
			t.Fatal(err)
		}
		if target.name != "eu-west" || target.stackRef != "arn:aws:cloudformation:eu-west-1:1:stack/S" {
			t.Errorf("target = %+v, want the single recorded one", target)
		}
	})

	t.Run("the default among several", func(t *testing.T) {
		project := writeState(t, `{"targets":{"prod":{"stackArn":"arn:p"},"default":{"stackArn":"arn:d"}}}`)
		target, err := pickAgentcoreTarget(project)
		if err != nil {
			t.Fatal(err)
		}
		if target.name != "default" || target.stackRef != "arn:d" {
			t.Errorf("target = %+v, want the default", target)
		}
	})

	t.Run("several and no default", func(t *testing.T) {
		project := writeState(t, `{"targets":{"prod":{"stackArn":"arn:p"},"staging":{"stackArn":"arn:s"}}}`)
		_, err := pickAgentcoreTarget(project)
		if err == nil || !strings.Contains(err.Error(), "prod") || !strings.Contains(err.Error(), "staging") {
			t.Errorf("err = %v, want one naming the targets", err)
		}
	})

	t.Run("the stack name fallback", func(t *testing.T) {
		project := writeState(t, `{"targets":{"default":{"resources":{"stackName":"AgentCore-p-default"}}}}`)
		target, err := pickAgentcoreTarget(project)
		if err != nil {
			t.Fatal(err)
		}
		if target.stackRef != "AgentCore-p-default" {
			t.Errorf("stackRef = %q, want the recorded stack name", target.stackRef)
		}
	})

	t.Run("no stack recorded", func(t *testing.T) {
		project := writeState(t, `{"targets":{"default":{}}}`)
		if _, err := pickAgentcoreTarget(project); err == nil {
			t.Error("a target with no stack should fail")
		}
	})

	t.Run("the region from the targets file", func(t *testing.T) {
		project := writeState(t, `{"targets":{"default":{"stackArn":"arn:d"}}}`)
		if err := os.WriteFile(filepath.Join(project, "agentcore", "aws-targets.json"), []byte(`[{"name":"default","account":"123456789012","region":"us-east-1"}]`), 0o600); err != nil {
			t.Fatal(err)
		}
		target, err := pickAgentcoreTarget(project)
		if err != nil {
			t.Fatal(err)
		}
		if target.region != "us-east-1" {
			t.Errorf("region = %q, want the recorded one", target.region)
		}
	})
}

func TestCheckAgentcoreDeployment(t *testing.T) {
	project := t.TempDir()
	if err := CheckAgentcoreDeployment(project); err == nil || !strings.Contains(err.Error(), "deployed-state.json") {
		t.Errorf("err = %v, want one naming the deployed state", err)
	}
	dir := filepath.Join(project, "agentcore", ".cli")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "deployed-state.json"), []byte(`{"targets":{"default":{"stackArn":"arn:d"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CheckAgentcoreDeployment(project); err != nil {
		t.Errorf("a deployed project should pass: %v", err)
	}
}

func TestNewSessionID(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 100; i++ {
		id, err := newAgentcoreSessionID()
		if err != nil {
			t.Fatal(err)
		}
		if !validSessionID(id) {
			t.Fatalf("session id %q is not a v4 UUID", id)
		}
		if seen[id] {
			t.Fatal("session ids should not repeat")
		}
		seen[id] = true
	}
}

func validSessionID(id string) bool {
	if len(id) != 36 {
		return false
	}
	if id[14] != '4' {
		return false // version 4
	}
	switch id[19] {
	case '8', '9', 'a', 'b':
		return true // variant 1
	}
	return false
}

// -- event builders --

func strPtr(s string) *string { return &s }
func int32Ptr(i int32) *int32 { return &i }
func int64Ptr(i int64) *int64 { return &i }

func messageStart() bedrocktypes.InvokeHarnessStreamOutput {
	return &bedrocktypes.InvokeHarnessStreamOutputMemberMessageStart{}
}

func textDelta(idx int32, text string) bedrocktypes.InvokeHarnessStreamOutput {
	return &bedrocktypes.InvokeHarnessStreamOutputMemberContentBlockDelta{
		Value: bedrocktypes.HarnessContentBlockDeltaEvent{
			ContentBlockIndex: &idx,
			Delta:             &bedrocktypes.HarnessContentBlockDeltaMemberText{Value: text},
		},
	}
}

func reasoningDelta(idx int32, text string) bedrocktypes.InvokeHarnessStreamOutput {
	return &bedrocktypes.InvokeHarnessStreamOutputMemberContentBlockDelta{
		Value: bedrocktypes.HarnessContentBlockDeltaEvent{
			ContentBlockIndex: &idx,
			Delta: &bedrocktypes.HarnessContentBlockDeltaMemberReasoningContent{
				Value: &bedrocktypes.HarnessReasoningContentBlockDeltaMemberText{Value: text},
			},
		},
	}
}

func toolUseStart(idx int32, useID, name string) bedrocktypes.InvokeHarnessStreamOutput {
	return &bedrocktypes.InvokeHarnessStreamOutputMemberContentBlockStart{
		Value: bedrocktypes.HarnessContentBlockStartEvent{
			ContentBlockIndex: &idx,
			Start: &bedrocktypes.HarnessContentBlockStartMemberToolUse{
				Value: bedrocktypes.HarnessToolUseBlockStart{ToolUseId: &useID, Name: &name},
			},
		},
	}
}

func toolUseInputDelta(idx int32, input string) bedrocktypes.InvokeHarnessStreamOutput {
	return &bedrocktypes.InvokeHarnessStreamOutputMemberContentBlockDelta{
		Value: bedrocktypes.HarnessContentBlockDeltaEvent{
			ContentBlockIndex: &idx,
			Delta: &bedrocktypes.HarnessContentBlockDeltaMemberToolUse{
				Value: bedrocktypes.HarnessToolUseBlockDelta{Input: &input},
			},
		},
	}
}

func toolResultStart(idx int32, useID string) bedrocktypes.InvokeHarnessStreamOutput {
	return &bedrocktypes.InvokeHarnessStreamOutputMemberContentBlockStart{
		Value: bedrocktypes.HarnessContentBlockStartEvent{
			ContentBlockIndex: &idx,
			Start: &bedrocktypes.HarnessContentBlockStartMemberToolResult{
				Value: bedrocktypes.HarnessToolResultBlockStart{ToolUseId: &useID},
			},
		},
	}
}

func toolResultTextDelta(idx int32, text string) bedrocktypes.InvokeHarnessStreamOutput {
	return &bedrocktypes.InvokeHarnessStreamOutputMemberContentBlockDelta{
		Value: bedrocktypes.HarnessContentBlockDeltaEvent{
			ContentBlockIndex: &idx,
			Delta: &bedrocktypes.HarnessContentBlockDeltaMemberToolResult{
				Value: []bedrocktypes.HarnessToolResultBlockDelta{
					&bedrocktypes.HarnessToolResultBlockDeltaMemberText{Value: text},
				},
			},
		},
	}
}

func contentBlockStop(idx int32) bedrocktypes.InvokeHarnessStreamOutput {
	return &bedrocktypes.InvokeHarnessStreamOutputMemberContentBlockStop{
		Value: bedrocktypes.HarnessContentBlockStopEvent{ContentBlockIndex: &idx},
	}
}

func messageStop(reason bedrocktypes.HarnessStopReason) bedrocktypes.InvokeHarnessStreamOutput {
	return &bedrocktypes.InvokeHarnessStreamOutputMemberMessageStop{
		Value: bedrocktypes.HarnessMessageStopEvent{StopReason: reason},
	}
}

func metadata(totalTokens int32, latencyMs int64) bedrocktypes.InvokeHarnessStreamOutput {
	return &bedrocktypes.InvokeHarnessStreamOutputMemberMetadata{
		Value: bedrocktypes.HarnessMetadataEvent{
			Usage:   &bedrocktypes.HarnessTokenUsage{TotalTokens: &totalTokens},
			Metrics: &bedrocktypes.HarnessStreamMetrics{LatencyMs: &latencyMs},
		},
	}
}
