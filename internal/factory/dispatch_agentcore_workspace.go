package factory

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/bedrockagentcore"
	bedrocktypes "github.com/aws/aws-sdk-go-v2/service/bedrockagentcore/types"
	"github.com/spinloop-ai/spinloop/internal/workspace"
)

// The agentcore workspace lives where the agent runs: a directory on the
// session microVM, mirrored from the S3 store before the invoke and
// synced back after a clean turn, through InvokeAgentRuntimeCommand —
// AWS's own pattern for deterministic pre- and post-invocation work, no
// model reasoning and no tokens between. The session needs curl and tar
// and nothing else: the transfers ride presigned URLs the factory signs,
// so the execution role is asked for nothing and the image no AWS CLI.

const (
	// sessionWorkspaceRoot is where one item's scratch stands on the
	// session microVM.
	sessionWorkspaceRoot = "/workspace"
	// sessionSyncTmp is the tarball's temporary home at both ends of a
	// transfer: curl and tar each do their one job on a real file, so
	// no half-fetched snapshot is ever unpacked.
	sessionSyncTmp = "/tmp/spinloop-workspace.tgz"
)

// sessionWorkspaceDir is one item's scratch on the session.
func sessionWorkspaceDir(itemID string) string {
	return sessionWorkspaceRoot + "/" + itemID
}

// sessionWorkspaceNote is the line the step's prompt carries: the agent
// works where the session put its files, and the deploy's system prompt
// has told it to read its task for exactly that directory.
func sessionWorkspaceNote(dir string) string {
	return "Work in the directory " + dir + ": it is your workspace — the files your earlier steps left stand in it, and the files the steps after you look for belong in it. Read and write there, not elsewhere."
}

// agentcoreCommand is one InvokeAgentRuntimeCommand: a shell command run
// in a session of a deployed harness, its output gathered for the
// caller. The exec seam stands in for the SDK call.
type agentcoreCommand struct {
	arn       string
	region    string
	sessionID string
	command   string
}

// shq quotes one argument for the session's shell.
func shq(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// cleanCommand wipes the session's scratch to empty: an attempt's
// mirror starts from nothing, whatever the session's last attempt left.
func cleanCommand(itemID string) string {
	dir := shq(sessionWorkspaceDir(itemID))
	return fmt.Sprintf("set -e; rm -rf %s; mkdir -p %s", dir, dir)
}

// pullCommand fetches the snapshot and unpacks it into a wiped scratch,
// printing the transferred byte count.
func pullCommand(itemID, url string) string {
	dir := shq(sessionWorkspaceDir(itemID))
	tmp := shq(sessionSyncTmp)
	return fmt.Sprintf("set -e; rm -rf %s; mkdir -p %s; curl -fsSL -o %s %s; tar xzf %s -C %s; wc -c < %s; rm -f %s",
		dir, dir, tmp, shq(url), tmp, dir, tmp, tmp)
}

// pushCommand tars the scratch with the store's excludes, prints the
// packed byte count, and uploads the snapshot.
func pushCommand(itemID, url string, excludes []string) string {
	dir := shq(sessionWorkspaceDir(itemID))
	tmp := shq(sessionSyncTmp)
	var excl strings.Builder
	for _, e := range excludes {
		excl.WriteString(" --exclude=")
		excl.WriteString(shq(e))
	}
	return fmt.Sprintf("set -e; tar czf %s -C %s%s .; wc -c < %s; curl -fsSL -T %s %s; rm -f %s",
		tmp, dir, excl.String(), tmp, tmp, shq(url), tmp)
}

// bytesReported reads the byte count a wc -c line printed; a command
// whose count could not be read reports zero — the transfer stands, the
// note is just less precise.
func bytesReported(out string) int64 {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	n, err := strconv.ParseInt(strings.TrimSpace(lines[len(lines)-1]), 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// pullWorkspace brackets the front of the invocation: the session's
// scratch becomes an exact mirror of the store — a clean directory
// where the store holds no snapshot, which is a clean start, not a
// fault. Presigning happens immediately before the command, so a URL
// lives no longer than its own transfer.
func (l *agentcoreLauncher) pullWorkspace(ctx context.Context, arn, region, sessionID, itemID string, turn *agentcoreTurn) error {
	has, err := l.workspace.HasSnapshot(ctx, workspace.Scope{ID: itemID})
	if err != nil {
		return fmt.Errorf("workspace: %v", err)
	}
	cmd := cleanCommand(itemID)
	if has {
		url, err := l.workspace.PresignGet(ctx, itemID)
		if err != nil {
			return fmt.Errorf("workspace: %v", err)
		}
		cmd = pullCommand(itemID, url)
	}
	out, err := l.exec(ctx, agentcoreCommand{arn: arn, region: region, sessionID: sessionID, command: cmd})
	if err != nil {
		return fmt.Errorf("workspace mirror-in failed: %w", workspace.MaskURLsErr(err))
	}
	if has {
		turn.add(&agentcoreTranscriptItem{Kind: "notice", Text: fmt.Sprintf("workspace: mirrored %s from the store", workspace.FormatBytes(bytesReported(out)))})
	} else {
		turn.add(&agentcoreTranscriptItem{Kind: "notice", Text: "workspace: clean start — the store holds no snapshot"})
	}
	return nil
}

// pushWorkspace brackets the back of a clean invocation. It runs only
// where the turn ended well: a failed, stopped or interrupted attempt
// syncs nothing, and the retry mirrors clean from the store as it stood.
// A push that cannot complete fails the step — the work is not durable,
// so the step did not durably succeed.
func (l *agentcoreLauncher) pushWorkspace(ctx context.Context, arn, region, sessionID, itemID string, turn *agentcoreTurn) error {
	url, err := l.workspace.PresignPut(ctx, itemID)
	if err != nil {
		return fmt.Errorf("workspace: %v", err)
	}
	out, err := l.exec(ctx, agentcoreCommand{arn: arn, region: region, sessionID: sessionID, command: pushCommand(itemID, url, l.workspace.SnapshotExcludes())})
	if err != nil {
		return fmt.Errorf("workspace sync-back failed: %w", workspace.MaskURLsErr(err))
	}
	turn.add(&agentcoreTranscriptItem{Kind: "notice", Text: fmt.Sprintf("workspace: synced %s back to the store", workspace.FormatBytes(bytesReported(out)))})
	return nil
}

// invokeAgentcoreCommand runs one shell command in an invoked session
// and gathers its stdout; the exit code the stream ends with decides the
// outcome, and the failure's echo carries no presigned URL.
func invokeAgentcoreCommand(ctx context.Context, cmd agentcoreCommand) (string, error) {
	cfg, err := loadAgentcoreAWSConfig(ctx, cmd.region)
	if err != nil {
		return "", err
	}
	out, err := bedrockagentcore.NewFromConfig(cfg).InvokeAgentRuntimeCommand(ctx, &bedrockagentcore.InvokeAgentRuntimeCommandInput{
		AgentRuntimeArn:  aws.String(cmd.arn),
		Qualifier:        aws.String("DEFAULT"),
		RuntimeSessionId: aws.String(cmd.sessionID),
		Body:             &bedrocktypes.InvokeAgentRuntimeCommandRequestBody{Command: aws.String(cmd.command)},
	})
	if err != nil {
		return "", err
	}
	stream := out.GetStream()
	if stream == nil {
		return "", errors.New("the command returned no event stream")
	}
	defer stream.Close()
	var stdout, stderr strings.Builder
	exit := -1
	events := stream.Events()
	for {
		select {
		case <-ctx.Done():
			return "", errors.New("the item was stopped mid-sync")
		case ev, ok := <-events:
			if !ok {
				if serr := stream.Err(); serr != nil {
					return "", workspace.MaskURLsErr(fmt.Errorf("the command's stream ended in error: %w", serr))
				}
				switch {
				case exit == 0:
					return stdout.String(), nil
				case exit < 0:
					return "", errors.New("the command's stream ended without a completion")
				default:
					joined := stdout.String() + "\n" + stderr.String()
					if len(joined) > 400 {
						joined = joined[:400]
					}
					return "", fmt.Errorf("the command exited %d: %s", exit, workspace.MaskURLs(strings.TrimSpace(joined)))
				}
			}
			chunk, ok := ev.(*bedrocktypes.InvokeAgentRuntimeCommandStreamOutputMemberChunk)
			if !ok {
				continue
			}
			if d := chunk.Value.ContentDelta; d != nil {
				if d.Stdout != nil {
					stdout.WriteString(*d.Stdout)
				}
				if d.Stderr != nil {
					stderr.WriteString(*d.Stderr)
				}
			}
			if stop := chunk.Value.ContentStop; stop != nil {
				if stop.ExitCode != nil {
					exit = int(*stop.ExitCode)
				}
			}
		}
	}
}
