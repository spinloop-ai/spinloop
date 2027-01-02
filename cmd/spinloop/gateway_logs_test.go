package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/spinloop-ai/spinloop/internal/cloud"
	"github.com/spinloop-ai/spinloop/internal/fleet"
)

// gatewayFleet writes a fleet file naming one daemon node and a gateway
// section, and chdirs to it — the shape `spinloop logs --node gateway` reads.
func gatewayFleet(t *testing.T) string {
	t.Helper()
	return writeFleetFile(t, `
nodes:
  - name: box
    host: 127.0.0.1
    port: 1
gateway:
  url: http://gateway.internal:4000
`)
}

// stubGatewayLog substitutes the two seams the gateway log path uses — the
// stack probe and the log read — and returns them for the test to assert on.
type gatewayLogStub struct {
	group  string
	probe  func(ctx context.Context) (string, error)
	events []cloud.LogEvent
	err    error

	mu      sync.Mutex
	calls   []gatewayLogCall
	limit   int
	regions []string
}

type gatewayLogCall struct {
	group string
	limit int
	start time.Time
}

func (s *gatewayLogStub) install(t *testing.T) {
	t.Helper()
	origProbe, origFetch := probeGatewayStack, fetchGatewayLogsFn
	t.Cleanup(func() { probeGatewayStack, fetchGatewayLogsFn = origProbe, origFetch })
	probe := s.probe
	if probe == nil {
		probe = func(ctx context.Context) (string, error) { return s.group, nil }
	}
	probeGatewayStack = probe
	fetchGatewayLogsFn = func(ctx context.Context, region, group string, limit int, start time.Time) (cloud.LogResult, error) {
		s.mu.Lock()
		s.calls = append(s.calls, gatewayLogCall{group: group, limit: limit, start: start})
		s.regions = append(s.regions, region)
		s.mu.Unlock()
		if s.err != nil {
			return cloud.LogResult{}, s.err
		}
		return cloud.LogResult{Events: s.events}, nil
	}
}

func (s *gatewayLogStub) pollCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

// gatewayEvents builds log events, one id per distinct message: the follow
// cursor suppresses by id, so a test that re-reads an event needs the id the
// first read gave it.
func gatewayEvents(messages ...string) []cloud.LogEvent {
	events := make([]cloud.LogEvent, 0, len(messages))
	now := time.Now()
	for i, m := range messages {
		events = append(events, cloud.LogEvent{
			Timestamp: now.Add(time.Duration(i) * time.Millisecond),
			Source:    cloud.LogSourceGateway,
			Message:   m,
			ID:        m,
		})
	}
	return events
}

// The one-shot read prints the gateway's backlog, unlabelled: a single source
// reads like its own log.
func TestCmdLogsGatewayPrintsTheBacklog(t *testing.T) {
	gatewayFleet(t)
	stub := &gatewayLogStub{group: "/cloud-vm-llm/lambda/gateway", events: gatewayEvents("serving", "woken a node")}
	stub.install(t)

	out := captureStdout(t, func() {
		if err := cmdLogs([]string{"--node", "gateway"}); err != nil {
			t.Errorf("logs --node gateway returned %v", err)
		}
	})
	if out != "serving\nwoken a node\n" {
		t.Errorf("output = %q, want the gateway's lines with no prefix", out)
	}
	if stub.pollCount() != 1 {
		t.Errorf("polls = %d, want one read", stub.pollCount())
	}
	if call := stub.calls[0]; call.group != "/cloud-vm-llm/lambda/gateway" {
		t.Errorf("read group = %q, want the function's own", call.group)
	}
}

// The positional spelling takes the same path as the flag.
func TestCmdLogsGatewayTakesThePositional(t *testing.T) {
	gatewayFleet(t)
	stub := &gatewayLogStub{group: "/gw", events: gatewayEvents("hello")}
	stub.install(t)

	out := captureStdout(t, func() {
		if err := cmdLogs([]string{"gateway"}); err != nil {
			t.Errorf("logs gateway returned %v", err)
		}
	})
	if out != "hello\n" {
		t.Errorf("output = %q, want the gateway's line", out)
	}
}

// --node gateway and a positional naming a different node are the same
// conflict the node path words.
func TestCmdLogsGatewayConflictsWithAnotherNode(t *testing.T) {
	gatewayFleet(t)
	stub := &gatewayLogStub{group: "/gw"}
	stub.install(t)

	err := cmdLogs([]string{"--node", "box", "gateway"})
	if err == nil || !strings.Contains(err.Error(), "different nodes") {
		t.Errorf("err = %v, want the two-way naming conflict", err)
	}
	if stub.pollCount() != 0 {
		t.Error("the log was read despite the conflict")
	}
}

// A gateway that is not cloud-deployed — the ordinary foreground case — has
// no log to stream, and the read says so with the probe's reason.
func TestCmdLogsGatewayNotDeployed(t *testing.T) {
	gatewayFleet(t)
	stub := &gatewayLogStub{probe: func(ctx context.Context) (string, error) {
		return "", errors.New(`stack "cloud-vm-llm-gateway" is not deployed`)
	}}
	stub.install(t)

	err := cmdLogs([]string{"--node", "gateway"})
	if err == nil {
		t.Fatal("a foreground gateway's log read succeeded")
	}
	if !strings.Contains(err.Error(), "only streamable for a cloud-deployed gateway") {
		t.Errorf("err = %v, want the streaming limit named", err)
	}
	if !strings.Contains(err.Error(), "is not deployed") {
		t.Errorf("err = %v, want the probe's reason carried", err)
	}
}

// A probe failure that is not the missing stack is the read's own failure,
// passed through as it came.
func TestCmdLogsGatewayProbeFailurePassesThrough(t *testing.T) {
	gatewayFleet(t)
	stub := &gatewayLogStub{probe: func(ctx context.Context) (string, error) {
		return "", errors.New("no credentials found")
	}}
	stub.install(t)

	err := cmdLogs([]string{"--node", "gateway"})
	if err == nil || !strings.Contains(err.Error(), "no credentials found") {
		t.Errorf("err = %v, want the probe's failure itself", err)
	}
	if err != nil && strings.Contains(err.Error(), "cloud-deployed") {
		t.Errorf("err = %v, should not claim a streaming limit for a credential failure", err)
	}
}

// A fleet file naming no gateway section has nothing for the name to read.
func TestCmdLogsGatewayNoSection(t *testing.T) {
	writeFleetFile(t, "nodes:\n  - name: box\n    host: 127.0.0.1\n    port: 1\n")
	stub := &gatewayLogStub{group: "/gw"}
	stub.install(t)

	err := cmdLogs([]string{"--node", "gateway"})
	if err == nil {
		t.Fatal("a file with no gateway section was read as one")
	}
	if !strings.Contains(err.Error(), "no gateway section") {
		t.Errorf("err = %v, want the missing section named", err)
	}
	if stub.pollCount() != 0 {
		t.Error("the log was read despite the missing section")
	}
}

// With no fleet file anywhere, the read fails naming the file it looked for —
// and never falls through to the control plane for a cloud node of that name.
func TestCmdLogsGatewayNoFleetFile(t *testing.T) {
	t.Chdir(t.TempDir())
	stub := &gatewayLogStub{group: "/gw"}
	stub.install(t)

	err := cmdLogs([]string{"--node", "gateway"})
	if err == nil {
		t.Fatal("logs --node gateway succeeded with no fleet file")
	}
	if !strings.Contains(err.Error(), fleet.DefaultFile) {
		t.Errorf("err = %v, want it to name %s", err, fleet.DefaultFile)
	}
	if stub.pollCount() != 0 {
		t.Error("the log was read with no fleet file")
	}
}

// --since is the window the tail is read from, and --limit the size of the
// backlog; --source and --instance narrow nothing here and are ignored.
func TestCmdLogsGatewayQuery(t *testing.T) {
	gatewayFleet(t)
	stub := &gatewayLogStub{group: "/gw", events: gatewayEvents("one")}
	stub.install(t)

	before := time.Now()
	captureStdout(t, func() {
		if err := cmdLogs([]string{"--node", "gateway", "--since", "30m", "--limit", "7", "--source", "boot", "--instance", "i-1"}); err != nil {
			t.Errorf("logs --node gateway returned %v", err)
		}
	})
	after := time.Now()

	if stub.pollCount() != 1 {
		t.Fatalf("polls = %d, want one", stub.pollCount())
	}
	call := stub.calls[0]
	if call.limit != 7 {
		t.Errorf("limit = %d, want the --limit passed through", call.limit)
	}
	want := before.Add(-30 * time.Minute)
	if call.start.Before(want.Add(-time.Minute)) || call.start.After(after.Add(-30*time.Minute+time.Minute)) {
		t.Errorf("start = %v, want about 30m before the read", call.start)
	}
}

// The machine-readable shape is the one node reads already use: one entry,
// under the gateway's name.
func TestCmdLogsGatewayJSON(t *testing.T) {
	gatewayFleet(t)
	stub := &gatewayLogStub{group: "/gw", events: gatewayEvents("serving")}
	stub.install(t)

	out := captureStdout(t, func() {
		if err := cmdLogs([]string{"--node", "gateway", "--format", "json"}); err != nil {
			t.Errorf("logs --node gateway --format json returned %v", err)
		}
	})
	var entries []fleetLogJSON
	if err := json.Unmarshal([]byte(out), &entries); err != nil {
		t.Fatalf("output is not the json shape: %v (%q)", err, out)
	}
	if len(entries) != 1 || entries[0].Node != "gateway" || entries[0].Outcome != "ok" || entries[0].Content != "serving\n" {
		t.Errorf("entries = %+v, want one ok entry named gateway", entries)
	}
}

// The signpost fails naming the command that reads the gateway's logs, with
// the fleet file in play so the pointer can be run verbatim.
func TestCmdGatewayLogsSignposts(t *testing.T) {
	err := cmdGateway([]string{"logs"})
	if err == nil {
		t.Fatal("gateway logs succeeded without pointing anywhere")
	}
	if want := "spinloop logs --node gateway --fleet ./fleet.yaml"; !strings.Contains(err.Error(), want) {
		t.Errorf("err = %v, does not name %q", err, want)
	}
}

func TestCmdGatewayLogsFleetPrecedence(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, tt := range []struct {
		name string
		env  string
		args []string
		want string
	}{
		{name: "working directory", want: "./fleet.yaml"},
		{name: "environment", env: "./cluster.yaml", want: "./cluster.yaml"},
		{name: "flag", args: []string{"--fleet", "./flag.yaml"}, want: "./flag.yaml"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("SPINLOOP_FLEET", tt.env)
			args := append([]string{"logs"}, tt.args...)
			err := cmdGateway(args)
			if err == nil {
				t.Fatal("gateway logs succeeded without pointing anywhere")
			}
			want := "spinloop logs --node gateway --fleet " + tt.want
			if !strings.Contains(err.Error(), want) {
				t.Errorf("err = %v, does not name %q", err, want)
			}
		})
	}
}

// An explicit --fleet is carried into the pointer.
func TestCmdGatewayLogsSignpostNamesTheGivenFleet(t *testing.T) {
	err := cmdGateway([]string{"logs", "--fleet", "./cluster.yaml"})
	if err == nil {
		t.Fatal("gateway logs succeeded without pointing anywhere")
	}
	if want := "spinloop logs --node gateway --fleet ./cluster.yaml"; !strings.Contains(err.Error(), want) {
		t.Errorf("err = %v, does not name %q", err, want)
	}
	if strings.Contains(err.Error(), fleet.DefaultFile) {
		t.Errorf("err = %v, still names the default file beside the given one", err)
	}
}

// The signpost is visible in the gateway's help, so whoever looks for the
// gateway's logs finds the pointer without running it first.
func TestGatewayHelpListsTheSignpost(t *testing.T) {
	for _, sub := range gatewayCmd().Commands() {
		if sub.Name() == "logs" {
			return
		}
	}
	t.Error("the gateway command does not list a logs subcommand")
}

// A follow prints the backlog, then only what is new: the cursor suppresses
// the overlap an event id already printed, and the quiet passes say nothing.
func TestFollowGatewayLogsResumesFromTheCursor(t *testing.T) {
	prev := fleetLogsInterval
	fleetLogsInterval = 10 * time.Millisecond
	t.Cleanup(func() { fleetLogsInterval = prev })

	origProbe := probeGatewayStack
	probeGatewayStack = func(ctx context.Context) (string, error) { return "/gw", nil }
	t.Cleanup(func() { probeGatewayStack = origProbe })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var mu sync.Mutex
	poll := 0
	origFetch := fetchGatewayLogsFn
	fetchGatewayLogsFn = func(ctx context.Context, region, group string, limit int, start time.Time) (cloud.LogResult, error) {
		mu.Lock()
		poll++
		n := poll
		mu.Unlock()
		switch n {
		case 1:
			return cloud.LogResult{Events: gatewayEvents("one", "two")}, nil
		case 2:
			// The overlap re-reads "one"; only "three" is new.
			return cloud.LogResult{Events: gatewayEvents("one", "three")}, nil
		default:
			cancel()
			return cloud.LogResult{}, ctx.Err()
		}
	}
	t.Cleanup(func() { fetchGatewayLogsFn = origFetch })

	var buf bytes.Buffer
	if err := followGatewayLogsLoop(ctx, fleet.LogQuery{Since: time.Hour}, 200, "text", &buf); err != nil {
		t.Fatalf("follow returned %v", err)
	}
	out := buf.String()
	for _, want := range []string{"one\n", "two\n", "three\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("output %q is missing %q", out, want)
		}
	}
	if n := strings.Count(out, "one\n"); n != 1 {
		t.Errorf("the already-seen event printed %d times, want once: %q", n, out)
	}
}

// The follow wired to the command ends cleanly on interrupt, the way every
// follow does: the signal stops it, and stopping is not a failure.
func TestCmdLogsGatewayFollowEndsOnInterrupt(t *testing.T) {
	gatewayFleet(t)
	prev := fleetLogsInterval
	fleetLogsInterval = 20 * time.Millisecond
	t.Cleanup(func() { fleetLogsInterval = prev })

	var mu sync.Mutex
	polls := 0
	origProbe := probeGatewayStack
	probeGatewayStack = func(ctx context.Context) (string, error) { return "/gw", nil }
	t.Cleanup(func() { probeGatewayStack = origProbe })
	origFetch := fetchGatewayLogsFn
	fetchGatewayLogsFn = func(ctx context.Context, region, group string, limit int, start time.Time) (cloud.LogResult, error) {
		mu.Lock()
		polls++
		mu.Unlock()
		return cloud.LogResult{Events: gatewayEvents("hello")}, nil
	}
	t.Cleanup(func() { fetchGatewayLogsFn = origFetch })

	done := make(chan error, 1)
	go func() { done <- cmdLogs([]string{"--node", "gateway", "-f"}) }()

	deadline := time.Now().Add(10 * time.Second)
	for {
		mu.Lock()
		n := polls
		mu.Unlock()
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no poll arrived; the command did not enter follow mode")
		}
		select {
		case err := <-done:
			t.Fatalf("the command exited before any poll: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("an interrupted follow is a clean exit, got %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the follow did not stop on interrupt")
	}
}

// A fetch failure mid-follow is the follow's failure, not a quiet exit —
// the quiet exit belongs to the cancelled context alone.
func TestFollowGatewayLogsFetchFailureFails(t *testing.T) {
	origProbe := probeGatewayStack
	probeGatewayStack = func(ctx context.Context) (string, error) { return "/gw", nil }
	t.Cleanup(func() { probeGatewayStack = origProbe })
	origFetch := fetchGatewayLogsFn
	fetchGatewayLogsFn = func(ctx context.Context, region, group string, limit int, start time.Time) (cloud.LogResult, error) {
		return cloud.LogResult{}, errors.New("the log group does not exist")
	}
	t.Cleanup(func() { fetchGatewayLogsFn = origFetch })

	var buf bytes.Buffer
	err := followGatewayLogsLoop(context.Background(), fleet.LogQuery{}, 200, "text", &buf)
	if err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("follow returned %v, want the fetch's failure", err)
	}
}

// The json follow speaks the command's json shape on every round: one entry
// under the gateway's name, carrying only what is new.
func TestFollowGatewayLogsJSON(t *testing.T) {
	origProbe := probeGatewayStack
	probeGatewayStack = func(ctx context.Context) (string, error) { return "/gw", nil }
	t.Cleanup(func() { probeGatewayStack = origProbe })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var mu sync.Mutex
	poll := 0
	origFetch := fetchGatewayLogsFn
	fetchGatewayLogsFn = func(ctx context.Context, region, group string, limit int, start time.Time) (cloud.LogResult, error) {
		mu.Lock()
		poll++
		n := poll
		mu.Unlock()
		switch n {
		case 1:
			return cloud.LogResult{Events: gatewayEvents("hello")}, nil
		case 2:
			return cloud.LogResult{Events: gatewayEvents("hello", "world")}, nil
		default:
			cancel()
			return cloud.LogResult{}, ctx.Err()
		}
	}
	t.Cleanup(func() { fetchGatewayLogsFn = origFetch })

	var buf bytes.Buffer
	if err := followGatewayLogsLoop(ctx, fleet.LogQuery{Since: time.Hour}, 200, "json", &buf); err != nil {
		t.Fatalf("follow returned %v", err)
	}
	dec := json.NewDecoder(&buf)
	rounds := 0
	for {
		var entries []fleetLogJSON
		if err := dec.Decode(&entries); err != nil {
			break
		}
		rounds++
		if len(entries) != 1 || entries[0].Node != "gateway" || entries[0].Outcome != "ok" {
			t.Errorf("round %d entries = %+v, want one ok entry named gateway", rounds, entries)
		}
	}
	if rounds != 2 {
		t.Fatalf("wrote %d json rounds, want the two that carried output", rounds)
	}
}

// A failed read is the command's failure, worded as it came.
func TestCmdLogsGatewayReadFailure(t *testing.T) {
	gatewayFleet(t)
	stub := &gatewayLogStub{group: "/gw", err: errors.New("reading logs failed: credentials expired")}
	stub.install(t)

	err := cmdLogs([]string{"--node", "gateway"})
	if err == nil || !strings.Contains(err.Error(), "credentials expired") {
		t.Errorf("err = %v, want the read's failure", err)
	}
}

// --since 0 names no window: the tail is read from the beginning of the log.
func TestCmdLogsGatewaySinceZeroReadsFromTheBeginning(t *testing.T) {
	gatewayFleet(t)
	stub := &gatewayLogStub{group: "/gw", events: gatewayEvents("one")}
	stub.install(t)

	captureStdout(t, func() {
		if err := cmdLogs([]string{"--node", "gateway", "--since", "0s"}); err != nil {
			t.Errorf("logs --node gateway returned %v", err)
		}
	})
	if stub.pollCount() != 1 {
		t.Fatalf("polls = %d, want one", stub.pollCount())
	}
	if start := stub.calls[0].start; !start.IsZero() {
		t.Errorf("start = %v, want the zero time", start)
	}
}
