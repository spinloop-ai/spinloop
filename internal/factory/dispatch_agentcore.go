package factory

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/bedrockagentcore"
	bedrocktypes "github.com/aws/aws-sdk-go-v2/service/bedrockagentcore/types"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/spinloop-ai/spinloop/internal/harness"
	"github.com/spinloop-ai/spinloop/internal/workspace"
)

// agentcoreLauncher is the agentcore Launcher: it runs an admitted item on a
// deployed Bedrock AgentCore harness, invoked through the AgentCore data
// plane (InvokeHarness) the way the AgentCore CLI invokes it — the harness
// ARN resolved from the project's recorded deployment — and keeps the
// invocation's transcript as the item's kept log. No AgentCore CLI is
// needed to run an item: the CLI deploys the project (`spinloop runtime
// deploy` drives it), the data plane runs it. The item's own directory holds
// the kept log and a workspace (created but unused — nothing runs there);
// the harness carries its own model and tools, so the node's model is never
// applied to it, and the lifecycle wrapper and factory.yaml env never apply —
// there is no local process to wrap.
type agentcoreLauncher struct {
	dispatchConfig

	project     string // the AgentCore project directory
	harnessName string // the deployed harness to invoke

	mu     sync.Mutex
	arn    string // the harness ARN, resolved once per run and cached
	region string // the region the project's stack was deployed to

	// syncTool is how the session packs its mirror — tar, python3 or
	// node — probed once per run at the first attempt's mirror-in and
	// held for every transfer after. Empty until probed.
	syncTool string

	// resolve resolves the deployed harness's ARN and the region its stack
	// sits in, from the project's recorded deployment; a test seam standing
	// in for the CloudFormation lookup. resolveDeployment is the default.
	resolve func(ctx context.Context) (arn, region string, err error)

	// invoke begins one InvokeHarness on the data plane and returns its
	// event stream; a test seam standing in for the SDK call.
	invoke func(ctx context.Context, inv agentcoreInvocation) (agentcoreStream, error)

	// workspace is the S3 store the session's scratch mirrors from and
	// syncs back to, through presigned commands in the session's own
	// turn. Nil — the default — leaves the launcher exactly as it was:
	// nothing runs locally and nothing syncs.
	workspace sessionWorkspace

	// exec runs one shell command in an invoked session; a test seam
	// standing in for InvokeAgentRuntimeCommand. invokeCommand is the
	// default.
	exec func(ctx context.Context, cmd agentcoreCommand) (string, error)
}

// NewAgentcoreLauncher builds an agentcore launcher for the active harness,
// pointed at the project the deployed harness lives in and holding the name
// of the harness to invoke. The token is carried for the dispatchConfig
// contract but never used: the deployed harness carries its own
// configuration, and the gateway is the run's only view of the fleet for
// admission, not a model endpoint. Where createItemDirs is set, a missing
// item directory is created rather than failing the item.
func NewAgentcoreLauncher(h harness.Harness, gateway, token, project, harnessName string, createItemDirs bool) *agentcoreLauncher {
	l := &agentcoreLauncher{
		dispatchConfig: dispatchConfig{h: h, gateway: gateway, token: token, createItemDirs: createItemDirs},
		project:        project,
		harnessName:    harnessName,
	}
	l.resolve = l.resolveDeployment
	l.invoke = invokeAgentcoreHarness
	l.exec = invokeAgentcoreCommand
	return l
}

// sessionWorkspace is what the agentcore launcher asks of the workspace
// store: whether the item's snapshot stands, and signed URLs for
// fetching and replacing it. The session's own curl and tar do the
// transferring, so the store is never asked to move bytes through this
// process.
type sessionWorkspace interface {
	HasSnapshot(ctx context.Context, s workspace.Scope) (bool, error)
	PresignGet(ctx context.Context, itemID string) (string, error)
	PresignPut(ctx context.Context, itemID string) (string, error)
	SnapshotExcludes() []string
}

// WithWorkspace gives the launcher the S3 store the session's scratch
// mirrors from and syncs back to: each attempt's invocation is bracketed
// by presigned pull and push commands in the session's own identity,
// and the step's prompt names the directory the pull unpacked to.
func (l *agentcoreLauncher) WithWorkspace(store sessionWorkspace) *agentcoreLauncher {
	l.workspace = store
	return l
}

// sessionSyncedWorkspace marks the backend that moves its own
// workspace — the bracket's mirror and sync-back live here, at the
// session, not on the factory host.
func (*agentcoreLauncher) sessionSyncedWorkspace() bool { return true }

// WithBaseDir sets factory.yaml's own baseDir — see dispatchConfig's
// baseDir field. Unset (empty) means unchanged behavior.
func (l *agentcoreLauncher) WithBaseDir(dir string) *agentcoreLauncher {
	l.baseDir = dir
	return l
}

// Launch runs the item on the deployed harness. Only local work happens
// here — the item's directory and a fresh session id; resolving the harness
// and invoking it run in the child's own goroutine, so a slow or failing
// AWS never blocks the run's admission. A failure names the item and the
// cause — a missing directory — and the caller records it failed rather
// than retrying it; a resolution or invocation failure ends the child, and
// Wait reports it. The second answer is the session ID the invocation runs
// under: the run notes it in the item's kept log, the way a launched
// harness's does, and the kept log carries it in the invocation's own JSON.
func (l *agentcoreLauncher) Launch(item Item, logPath string) (Child, string, error) {
	dir, err := resolveItemDir(l.dispatchConfig, item)
	if err != nil {
		return nil, "", err
	}
	sessionID, err := newAgentcoreSessionID()
	if err != nil {
		return nil, "", fmt.Errorf("item %q: %v", item.ID, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	child := &agentcoreChild{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(child.done)
		child.setErr(l.runItem(ctx, item, logPath, sessionID))
	}()
	return withItemLogCopy(child, logPath, ItemLogFile(dir)), sessionID, nil
}

// runItem works one item end to end: it resolves the harness, invokes it
// with the item's instructions as the prompt, and keeps the turn's
// transcript as the item's log — whatever the outcome, so a stopped or
// failing item's log still says how far it got. The error it reports names
// the item and the cause, and the caller records it failed.
func (l *agentcoreLauncher) runItem(ctx context.Context, item Item, logPath, sessionID string) error {
	turn := newAgentcoreTurn()
	prompt := item.Instructions
	if l.workspace != nil {
		prompt += "\n\n" + sessionWorkspaceNote(sessionWorkspaceDir(item.ID))
	}
	err := l.work(ctx, item.ID, prompt, sessionID, turn)
	if werr := writeAgentcoreLog(logPath, turn); werr != nil && err == nil {
		err = werr
	}
	if err != nil {
		return fmt.Errorf("item %q: %v", item.ID, err)
	}
	return nil
}

// work resolves the harness, invokes it, and gathers the streamed turn into
// the transcript until the invocation ends, the stream fails, or the item
// is stopped. The user's prompt stands in the transcript first, the way the
// AgentCore CLI's own invoke keeps it.
func (l *agentcoreLauncher) work(ctx context.Context, itemID, prompt, sessionID string, turn *agentcoreTurn) error {
	turn.sessionID = sessionID
	turn.add(&agentcoreTranscriptItem{Kind: "user", Text: prompt})
	arn, region, err := l.harness(ctx)
	if err != nil {
		turn.fail(err)
		return err
	}
	// The workspace syncs bracket the invoke: the pull runs before the
	// agent sees a prompt, and the push only ever runs where the turn
	// ended cleanly — a stopped or failing item syncs nothing.
	if l.workspace != nil {
		if err := l.pullWorkspace(ctx, arn, region, sessionID, itemID, turn); err != nil {
			turn.fail(err)
			return err
		}
	}
	stream, err := l.invoke(ctx, agentcoreInvocation{arn: arn, region: region, sessionID: sessionID, prompt: prompt})
	if err != nil {
		turn.fail(err)
		return fmt.Errorf("invoking the harness: %v", err)
	}
	defer stream.Close()
	events := stream.Events()
	for {
		select {
		case <-ctx.Done():
			turn.add(&agentcoreTranscriptItem{Kind: "notice", Text: "the item was stopped before the harness ended its turn"})
			return errors.New("the item was stopped")
		case ev, ok := <-events:
			if !ok {
				if serr := stream.Err(); serr != nil {
					turn.fail(serr)
					return fmt.Errorf("the invocation's stream ended in error: %v", serr)
				}
				if l.workspace != nil {
					if err := l.pushWorkspace(ctx, arn, region, sessionID, itemID, turn); err != nil {
						turn.fail(err)
						return err
					}
				}
				return nil
			}
			turn.apply(ev)
		}
	}
}

// harness returns the deployed harness's ARN and its region, resolving them
// on first use and caching the result for the run: the deployment does not
// change under a run, and every item invokes the same harness. A failure is
// not cached — a later launch tries again, the way a retried item retries
// everything else.
func (l *agentcoreLauncher) harness(ctx context.Context) (arn, region string, err error) {
	l.mu.Lock()
	arn, region = l.arn, l.region
	l.mu.Unlock()
	if arn != "" {
		return arn, region, nil
	}
	arn, region, err = l.resolve(ctx)
	if err != nil {
		return "", "", err
	}
	l.mu.Lock()
	l.arn, l.region = arn, region
	l.mu.Unlock()
	return arn, region, nil
}

// agentcoreChild is one item's invocation: the work the launcher's goroutine
// does, and the context that ends it. There is no local process to signal —
// Stop and Kill alike end the invocation here, promptly; the agent's own
// turn, once the service holds it, runs to its end whatever happens locally,
// the way stopping a remote agent has always been only a local stop.
type agentcoreChild struct {
	cancel context.CancelFunc
	done   chan struct{}

	mu  sync.Mutex
	err error
}

func (c *agentcoreChild) setErr(err error) {
	c.mu.Lock()
	c.err = err
	c.mu.Unlock()
}

// Wait blocks until the invocation ends, reporting its error, if any. The
// kept log is fully written by the time Wait returns, the way every backend's
// is (see logCopyChild).
func (c *agentcoreChild) Wait() error {
	<-c.done
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// Stop ends the invocation's local side: the stream stops being read, and
// the item's log keeps whatever the turn had reached.
func (c *agentcoreChild) Stop() { c.cancel() }

// Kill ends the invocation hard — after a Stop has had its grace, which for
// a remote invocation is the same act: the context is already cancelled.
func (c *agentcoreChild) Kill() { c.cancel() }

// agentcoreInvocation is one InvokeHarness call's inputs: the harness to
// run, the region its stack sits in, the session the item's turn runs
// under, and the prompt — the item's instructions, and all of it.
type agentcoreInvocation struct {
	arn       string
	region    string
	sessionID string
	prompt    string
}

// agentcoreStream is the event stream one invocation reports: the events as
// they come, the stream's own end error, and the close that ends it early.
// The AgentCore data plane's stream satisfies it; a test's fake does too.
type agentcoreStream interface {
	Events() <-chan bedrocktypes.InvokeHarnessStreamOutput
	Err() error
	Close() error
}

// invokeAgentcoreHarness begins one invocation on the AgentCore data plane:
// the harness's own configuration carries the run — the item's instructions
// are the only prompt, a fresh session per item, the default qualifier, the
// way the AgentCore CLI invokes a harness it has deployed.
func invokeAgentcoreHarness(ctx context.Context, inv agentcoreInvocation) (agentcoreStream, error) {
	cfg, err := loadAgentcoreAWSConfig(ctx, inv.region)
	if err != nil {
		return nil, err
	}
	out, err := bedrockagentcore.NewFromConfig(cfg).InvokeHarness(ctx, &bedrockagentcore.InvokeHarnessInput{
		HarnessArn:       aws.String(inv.arn),
		Qualifier:        aws.String("DEFAULT"),
		RuntimeSessionId: aws.String(inv.sessionID),
		Messages: []bedrocktypes.HarnessMessage{{
			Role: bedrocktypes.HarnessConversationRoleUser,
			Content: []bedrocktypes.HarnessContentBlock{
				&bedrocktypes.HarnessContentBlockMemberText{Value: inv.prompt},
			},
		}},
	})
	if err != nil {
		return nil, err
	}
	stream := out.GetStream()
	if stream == nil {
		return nil, errors.New("the invocation returned no event stream")
	}
	return stream, nil
}

// loadAgentcoreAWSConfig resolves the AWS configuration a call signs with,
// pinned to the project's deployed region where the project records one —
// the region the CLI signs with too — and left to the standard chain's own
// resolution where it does not.
func loadAgentcoreAWSConfig(ctx context.Context, region string) (aws.Config, error) {
	if region != "" {
		return awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
	}
	return awsconfig.LoadDefaultConfig(ctx)
}

// resolveDeployment resolves the harness's ARN the way the AgentCore CLI's
// own invoke does: the project's recorded deployment names the stack the
// project deployed to, and the stack exports the harness's ARN under a name
// the CLI's CDK gives it. The region comes from the project's deployment
// targets, the region the CLI deploys — and invokes — in.
func (l *agentcoreLauncher) resolveDeployment(ctx context.Context) (string, string, error) {
	target, err := pickAgentcoreTarget(l.project)
	if err != nil {
		return "", "", err
	}
	cfg, err := loadAgentcoreAWSConfig(ctx, target.region)
	if err != nil {
		return "", "", err
	}
	out, err := cloudformation.NewFromConfig(cfg).DescribeStacks(ctx, &cloudformation.DescribeStacksInput{
		StackName: aws.String(target.stackRef),
	})
	if err != nil {
		return "", "", fmt.Errorf("reading the project's deployed stack %s: %v", target.stackRef, err)
	}
	if len(out.Stacks) == 0 {
		return "", "", fmt.Errorf("the project's deployed stack %s: CloudFormation reports no stack", target.stackRef)
	}
	stack := out.Stacks[0]
	want := stackExportName(aws.ToString(stack.StackName), "Harness", l.harnessName, "Arn")
	for _, o := range stack.Outputs {
		if aws.ToString(o.ExportName) == want {
			if arn := aws.ToString(o.OutputValue); arn != "" {
				return arn, target.region, nil
			}
		}
	}
	return "", "", fmt.Errorf("the deployed stack %s exports no ARN for harness %q — redeploy the project (`agentcore deploy`) so the stack carries it", aws.ToString(stack.StackName), l.harnessName)
}

// agentcoreTarget is the project's recorded deployment: the stack the
// harness lives on, and the region it was deployed to.
type agentcoreTarget struct {
	name     string
	stackRef string
	region   string
}

// pickAgentcoreTarget reads the project's recorded deployment — the CLI's
// deployed-state.json — and picks the target the way the AgentCore CLI does:
// the one target where there is exactly one, the default target where the
// project carries several. The stack is the target's recorded stack ARN, or
// its stack name where that is what the deployment recorded; the region
// comes from the project's deployment targets (aws-targets.json), where the
// CLI records it.
func pickAgentcoreTarget(project string) (agentcoreTarget, error) {
	statePath := filepath.Join(project, "agentcore", ".cli", "deployed-state.json")
	data, err := os.ReadFile(statePath)
	if err != nil {
		return agentcoreTarget{}, fmt.Errorf("the project's deployed state (%s) cannot be read: has the project been deployed? run `agentcore deploy` in it first", statePath)
	}
	var state struct {
		Targets map[string]struct {
			StackArn  *string `json:"stackArn"`
			Resources *struct {
				StackName *string `json:"stackName"`
			} `json:"resources"`
		} `json:"targets"`
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return agentcoreTarget{}, fmt.Errorf("reading the project's deployed state (%s): %v", statePath, err)
	}
	names := make([]string, 0, len(state.Targets))
	for name := range state.Targets {
		names = append(names, name)
	}
	sort.Strings(names)
	var chosen string
	switch {
	case len(names) == 0:
		return agentcoreTarget{}, fmt.Errorf("the project's deployed state (%s) names no deployment target: run `agentcore deploy` in the project first", statePath)
	case len(names) == 1:
		chosen = names[0]
	default:
		if _, ok := state.Targets["default"]; !ok {
			return agentcoreTarget{}, fmt.Errorf("the project is deployed to several targets (%s) and none is the default: the agentcore backend invokes one harness — deploy the project to a default target", strings.Join(names, ", "))
		}
		chosen = "default"
	}
	ts := state.Targets[chosen]
	var stackRef string
	switch {
	case ts.StackArn != nil && *ts.StackArn != "":
		stackRef = *ts.StackArn
	case ts.Resources != nil && ts.Resources.StackName != nil && *ts.Resources.StackName != "":
		stackRef = *ts.Resources.StackName
	default:
		return agentcoreTarget{}, fmt.Errorf("the project's deployed state records no stack for target %q: run `agentcore deploy` in the project first", chosen)
	}
	return agentcoreTarget{name: chosen, stackRef: stackRef, region: agentcoreTargetRegion(project, chosen)}, nil
}

// agentcoreTargetRegion reads the region the project's deployment targets
// record for one target — an unreadable or unexpected targets file leaves
// the region unset, and the standard chain resolves it instead.
func agentcoreTargetRegion(project, target string) string {
	data, err := os.ReadFile(filepath.Join(project, "agentcore", "aws-targets.json"))
	if err != nil {
		return ""
	}
	var targets []struct {
		Name   string `json:"name"`
		Region string `json:"region"`
	}
	if json.Unmarshal(data, &targets) != nil {
		return ""
	}
	for _, t := range targets {
		if t.Name == target {
			return t.Region
		}
	}
	return ""
}

// stackExportName builds the CloudFormation export name the AgentCore CDK
// gives a stack's outputs: each part's underscores become hyphens, any other
// character drops out, and the parts join on hyphens — the way the CDK's own
// exportName builds them, so the lookup finds the harness's ARN on any
// stack the CLI deploys.
func stackExportName(parts ...string) string {
	cleaned := make([]string, 0, len(parts))
	for _, part := range parts {
		var b strings.Builder
		for _, r := range strings.ReplaceAll(part, "_", "-") {
			if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == ':' || r == '-' {
				b.WriteRune(r)
			}
		}
		cleaned = append(cleaned, b.String())
	}
	return strings.Join(cleaned, "-")
}

// CheckAgentcoreDeployment checks the project is deployed, the way
// CheckDockerReachable checks the docker daemon once: a project with no
// recorded deployment is refused before any item is worked, naming the fix,
// rather than failing the first item and leaving the rest to fail the same
// way one at a time. Only the project's own files are read — the harness
// ARN's own lookup waits for the first item, where a failure names the item.
func CheckAgentcoreDeployment(project string) error {
	_, err := pickAgentcoreTarget(project)
	return err
}

// newAgentcoreSessionID makes the session id one invocation runs under: a
// random v4 UUID, the shape the AgentCore CLI gives each of its
// invocations, and well inside the service's 33-to-100-character bounds. A
// fresh session per item: one item's work never continues another's
// conversation. The launch returns it, so the item's log notes the session
// beside the model the item runs against, the way a launched harness's does.
func newAgentcoreSessionID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("making a session id: %v", err)
	}
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // variant 1
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// agentcoreLog is the item's kept log: the invocation's session, how the
// agent's turn ended, what it cost, and the turn's transcript — the same
// shape the AgentCore CLI's own invoke renders, so a log reads the same
// whichever backend ran the item.
type agentcoreLog struct {
	SessionID  string                     `json:"sessionId"`
	StopReason string                     `json:"stopReason,omitempty"`
	Usage      *agentcoreUsage            `json:"usage,omitempty"`
	LatencyMs  *int64                     `json:"latencyMs,omitempty"`
	Transcript []*agentcoreTranscriptItem `json:"transcript"`
}

// agentcoreUsage is what the invocation cost, in the service's own counts.
type agentcoreUsage struct {
	InputTokens           *int32 `json:"inputTokens,omitempty"`
	OutputTokens          *int32 `json:"outputTokens,omitempty"`
	TotalTokens           *int32 `json:"totalTokens,omitempty"`
	CacheReadInputTokens  *int32 `json:"cacheReadInputTokens,omitempty"`
	CacheWriteInputTokens *int32 `json:"cacheWriteInputTokens,omitempty"`
}

// agentcoreTranscriptItem is one entry of the turn's transcript: the user's
// prompt, the agent's text or reasoning, a tool the agent called and what
// it returned, or the notice or error that ended the turn.
type agentcoreTranscriptItem struct {
	Kind       string `json:"kind"`
	Text       string `json:"text,omitempty"`
	Message    string `json:"message,omitempty"`
	ToolUseID  string `json:"toolUseId,omitempty"`
	Name       string `json:"name,omitempty"`
	ServerName string `json:"serverName,omitempty"`
	Input      string `json:"input,omitempty"`
	Status     string `json:"status,omitempty"`
	Result     string `json:"result,omitempty"`
}

// writeAgentcoreLog keeps the turn as the item's log: the transcript in the
// order the stream reported it, the way the AgentCore CLI keeps its own.
func writeAgentcoreLog(logPath string, turn *agentcoreTurn) error {
	data, err := json.MarshalIndent(agentcoreLog{
		SessionID:  turn.sessionID,
		StopReason: turn.stopReason,
		Usage:      turn.usage,
		LatencyMs:  turn.latencyMs,
		Transcript: turn.items,
	}, "", "  ")
	if err != nil {
		return fmt.Errorf("keeping the invocation's log: %v", err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(logPath, data, 0o600); err != nil {
		return fmt.Errorf("writing the item's log: %v", err)
	}
	return nil
}

// agentcoreTurn gathers one invocation's streamed events into the transcript
// the item's log keeps, the way the AgentCore CLI gathers them: text and
// reasoning blocks accumulate, a tool block accumulates its input and
// result, and the turn ends with its stop reason, its usage and its latency.
type agentcoreTurn struct {
	sessionID  string
	items      []*agentcoreTranscriptItem
	blocks     map[int32]*agentcoreTranscriptItem // by content block index
	toolsByID  map[string]*agentcoreTranscriptItem
	stopReason string
	usage      *agentcoreUsage
	latencyMs  *int64
}

func newAgentcoreTurn() *agentcoreTurn {
	return &agentcoreTurn{
		blocks:    map[int32]*agentcoreTranscriptItem{},
		toolsByID: map[string]*agentcoreTranscriptItem{},
	}
}

func (t *agentcoreTurn) add(item *agentcoreTranscriptItem) {
	t.items = append(t.items, item)
}

// fail records the invocation's own failure in the transcript, the way the
// CLI records a stream's error events.
func (t *agentcoreTurn) fail(err error) {
	t.add(&agentcoreTranscriptItem{Kind: "error", Message: err.Error()})
}

// agentcoreNormalStopReasons are the reasons an agent's turn ends the way a
// turn is meant to: the agent is done, or it handed off to a tool or took a
// tool's result. Any other reason stopped the agent early, and the log says
// so.
var agentcoreNormalStopReasons = map[string]bool{
	"end_turn":    true,
	"tool_use":    true,
	"tool_result": true,
}

// apply folds one streamed event into the turn.
func (t *agentcoreTurn) apply(ev bedrocktypes.InvokeHarnessStreamOutput) {
	switch e := ev.(type) {
	case *bedrocktypes.InvokeHarnessStreamOutputMemberMessageStart:
		// A new message starts a fresh set of content blocks.
		t.blocks = map[int32]*agentcoreTranscriptItem{}
	case *bedrocktypes.InvokeHarnessStreamOutputMemberContentBlockStart:
		t.blockStart(e.Value)
	case *bedrocktypes.InvokeHarnessStreamOutputMemberContentBlockDelta:
		t.blockDelta(e.Value)
	case *bedrocktypes.InvokeHarnessStreamOutputMemberContentBlockStop:
		if e.Value.ContentBlockIndex == nil {
			return
		}
		if item := t.blocks[*e.Value.ContentBlockIndex]; item != nil && item.Kind == "tool" {
			item.Input = compactAgentcoreJSON(item.Input)
		}
	case *bedrocktypes.InvokeHarnessStreamOutputMemberMessageStop:
		t.stopReason = string(e.Value.StopReason)
		if t.stopReason != "" && !agentcoreNormalStopReasons[t.stopReason] {
			t.add(&agentcoreTranscriptItem{Kind: "notice", Text: "agent stopped: " + t.stopReason})
		}
	case *bedrocktypes.InvokeHarnessStreamOutputMemberMetadata:
		if u := e.Value.Usage; u != nil {
			t.usage = &agentcoreUsage{
				InputTokens:           u.InputTokens,
				OutputTokens:          u.OutputTokens,
				TotalTokens:           u.TotalTokens,
				CacheReadInputTokens:  u.CacheReadInputTokens,
				CacheWriteInputTokens: u.CacheWriteInputTokens,
			}
		}
		if m := e.Value.Metrics; m != nil {
			t.latencyMs = m.LatencyMs
		}
	}
}

func (t *agentcoreTurn) blockStart(v bedrocktypes.HarnessContentBlockStartEvent) {
	idx := int32(-1)
	if v.ContentBlockIndex != nil {
		idx = *v.ContentBlockIndex
	}
	switch s := v.Start.(type) {
	case *bedrocktypes.HarnessContentBlockStartMemberToolUse:
		tool := &agentcoreTranscriptItem{Kind: "tool", Status: "running"}
		tu := s.Value
		if tu.ToolUseId != nil {
			tool.ToolUseID = *tu.ToolUseId
		}
		if tu.Name != nil {
			tool.Name = *tu.Name
		}
		if tu.ServerName != nil {
			tool.ServerName = *tu.ServerName
		}
		t.add(tool)
		if tool.ToolUseID != "" {
			t.toolsByID[tool.ToolUseID] = tool
		}
		if idx >= 0 {
			t.blocks[idx] = tool
		}
	case *bedrocktypes.HarnessContentBlockStartMemberToolResult:
		tr := s.Value
		if tr.ToolUseId == nil {
			return
		}
		tool := t.toolsByID[*tr.ToolUseId]
		if tool == nil {
			return
		}
		tool.Status = "success"
		if tr.Status == bedrocktypes.HarnessToolUseStatusError {
			tool.Status = "error"
		}
		if idx >= 0 {
			t.blocks[idx] = tool
		}
	}
}

func (t *agentcoreTurn) blockDelta(v bedrocktypes.HarnessContentBlockDeltaEvent) {
	if v.ContentBlockIndex == nil {
		return
	}
	idx := *v.ContentBlockIndex
	switch d := v.Delta.(type) {
	case *bedrocktypes.HarnessContentBlockDeltaMemberText:
		t.streamItem(idx, "text").Text += d.Value
	case *bedrocktypes.HarnessContentBlockDeltaMemberReasoningContent:
		if txt, ok := d.Value.(*bedrocktypes.HarnessReasoningContentBlockDeltaMemberText); ok {
			t.streamItem(idx, "reasoning").Text += txt.Value
		}
	case *bedrocktypes.HarnessContentBlockDeltaMemberToolUse:
		if item := t.blocks[idx]; item != nil && item.Kind == "tool" && d.Value.Input != nil {
			item.Input += *d.Value.Input
		}
	case *bedrocktypes.HarnessContentBlockDeltaMemberToolResult:
		item := t.blocks[idx]
		if item == nil || item.Kind != "tool" {
			return
		}
		for _, chunk := range d.Value {
			switch c := chunk.(type) {
			case *bedrocktypes.HarnessToolResultBlockDeltaMemberText:
				item.Result += c.Value
			case *bedrocktypes.HarnessToolResultBlockDeltaMemberJson:
				if c.Value == nil {
					continue
				}
				if item.Result != "" && !strings.HasSuffix(item.Result, "\n") {
					item.Result += "\n"
				}
				if data, merr := json.Marshal(c.Value); merr == nil {
					item.Result += string(data) + "\n"
				}
			}
		}
	}
}

// streamItem returns the text or reasoning item content block idx is
// streaming into, opening one where the block has none yet.
func (t *agentcoreTurn) streamItem(idx int32, kind string) *agentcoreTranscriptItem {
	if existing := t.blocks[idx]; existing != nil && existing.Kind == kind {
		return existing
	}
	item := &agentcoreTranscriptItem{Kind: kind}
	t.add(item)
	t.blocks[idx] = item
	return item
}

// compactAgentcoreJSON renders accumulated tool input as one compact JSON
// document, the way the AgentCore CLI compacts it when the block closes;
// input that is not JSON is kept as it streamed, trimmed.
func compactAgentcoreJSON(text string) string {
	var v any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		return strings.TrimSpace(text)
	}
	out, err := json.Marshal(v)
	if err != nil {
		return strings.TrimSpace(text)
	}
	return string(out)
}
