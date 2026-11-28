package orchestrator

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/spinloop-ai/spinloop/internal/harness"
)

// agentcoreLauncher is the agentcore Launcher: it invokes a deployed
// Bedrock AgentCore harness — via the AgentCore CLI, with the project
// directory as the CLI's working directory — and keeps the CLI's output
// as the item's kept log. The item's own directory holds the kept log and
// a workspace (created but unused — nothing runs there); the harness
// carries its own model and tools, so the node's model is never applied
// to it, and the lifecycle wrapper and harness.yaml env never apply —
// there is no local process to wrap.
type agentcoreLauncher struct {
	dispatchConfig

	project     string // the AgentCore project directory (cwd for the CLI)
	harnessName string // the deployed harness to invoke

	// invoke begins `agentcore invoke` as this process's own child, given
	// the full argv and the log path its output is kept at; a test seam
	// standing in for exec, mirroring Dispatcher.start.
	invoke func(args []string, cwd, logPath string) (Child, error)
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
	l.invoke = invokeAgentcore
	return l
}

// WithBaseDir sets harness.yaml's own baseDir — see dispatchConfig's
// baseDir field. Unset (empty) means unchanged behavior.
func (l *agentcoreLauncher) WithBaseDir(dir string) *agentcoreLauncher {
	l.baseDir = dir
	return l
}

// Launch runs the item on the deployed harness. A failure names the item and
// the cause — a missing directory, a missing CLI — and the caller records
// it failed rather than retrying it.
func (l *agentcoreLauncher) Launch(item Item, node Node, logPath string) (Child, error) {
	dir, err := resolveItemDir(l.dispatchConfig, item)
	if err != nil {
		return nil, err
	}
	args := []string{"invoke", "--harness", l.harnessName, "--prompt", item.Instructions}
	child, err := l.invoke(args, l.project, logPath)
	if err != nil {
		return nil, fmt.Errorf("item %q: %v", item.ID, err)
	}
	return withItemLogCopy(child, logPath, ItemLogFile(dir)), nil
}

// invokeAgentcore begins `agentcore invoke` as this process's own child, in
// the foreground, with the project directory as its working directory and
// its output — whatever the outcome — written to the item's log.
func invokeAgentcore(args []string, cwd, logPath string) (Child, error) {
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("opening the item's log: %v", err)
	}
	cmd := exec.Command("agentcore", args...)
	cmd.Dir = cwd
	cmd.Stdout = log
	cmd.Stderr = log
	setProcAttr(cmd)
	if err := cmd.Start(); err != nil {
		log.Close()
		return nil, fmt.Errorf("starting the AgentCore CLI: %v", err)
	}
	log.Close() // the child holds its own copy of the handle
	return &procChild{cmd: cmd}, nil
}

// CheckAgentcoreCLI runs the AgentCore CLI once, the way CheckDockerReachable
// checks the docker daemon once: an unreachable CLI is refused before any
// item is worked, naming the fix, rather than failing the first item and
// leaving the rest to fail the same way one at a time.
func CheckAgentcoreCLI() error {
	cmd := exec.Command("agentcore", "--version")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("the agentcore dispatch backend needs the AgentCore CLI (@aws/agentcore) on PATH: %s", msg)
	}
	return nil
}
