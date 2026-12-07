package orchestrator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/harness"
)

// TestOneShot_Strands: the one-shot form for strands is print mode, the
// wrapper as the agent, the session the run minted, the instructions as the
// prompt.
func TestOneShot_Strands(t *testing.T) {
	t.Setenv("SPINLOOP_CONFIG_DIR", t.TempDir())
	form, ok := oneShot["strands"]
	if !ok {
		t.Fatal("strands should be in the one-shot table")
	}
	if !form.session {
		t.Error("strands' form should run under a session the run mints")
	}
	args, err := form.args("spinloop-orchestrator-n", "org/model", "do the thing", "ses_test123")
	if err != nil {
		t.Fatalf("form: %v", err)
	}
	if args[0] != "--print" || args[1] != "--agent" {
		t.Errorf("args = %v, want --print --agent <path> --session-id <id> <instructions>", args)
	}
	if !strings.HasSuffix(args[2], "spinloop-orchestrator-n.agent.ts") {
		t.Errorf("--agent path = %q, want the provider's own wrapper", args[2])
	}
	if args[3] != "--session-id" || args[4] != "ses_test123" {
		t.Errorf("--session-id = %q, want the session the run minted", args[3:] )
	}
	if args[5] != "do the thing" {
		t.Errorf("instructions = %q", args[5])
	}
}

// TestDockerLaunch_Strands: the docker backend renders the wrapper fresh,
// mounts it at a fixed container path, and rewrites the --agent argument to
// the container path — with no env-var redirect.
func TestDockerLaunch_Strands(t *testing.T) {
	t.Setenv("SPINLOOP_CONFIG_DIR", t.TempDir())
	h, ok := harness.Lookup("strands")
	if !ok {
		t.Fatal("strands should be registered")
	}
	work := t.TempDir()
	l := NewDockerLauncher(h, "http://gateway:4000", "gw", "the-token", "spinloop/agent:test", false)
	rec := &dockerRunRecorder{}
	l.run = rec.run

	dir := filepath.Join(work, "item")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	item := Item{ID: "item-1", Instructions: "do the thing", Dir: dir}
	node := runningNode("n", "org/model", nil)

	if _, _, err := l.Launch(item, node, filepath.Join(work, "item-1.log")); err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if len(rec.calls) != 1 {
		t.Fatalf("docker run calls = %d, want 1", len(rec.calls))
	}
	args := rec.calls[0].args
	joined := strings.Join(args, " ")

	// The wrapper is mounted at the fixed container path.
	mount := "-v " + filepath.Join(dir, "config", "agent.ts") + ":/item/config/agent.ts"
	if !strings.Contains(joined, mount) {
		t.Errorf("args missing the wrapper mount %q:\n%s", mount, joined)
	}
	// The args reference the container path, not the host's.
	if !strings.Contains(joined, "--agent /item/config/agent.ts") {
		t.Errorf("args missing the container --agent path:\n%s", joined)
	}
	if strings.Contains(joined, "/item/config/../strands") {
		t.Errorf("args reference a host path:\n%s", joined)
	}
	// No env-var redirect is passed for strands.
	if strings.Contains(joined, "XDG_CONFIG_HOME") || strings.Contains(joined, "PI_CODING_AGENT_DIR") {
		t.Errorf("args carry an env-var redirect:\n%s", joined)
	}
	// The rendered wrapper is on disk, carrying the provider's model.
	data, err := os.ReadFile(filepath.Join(dir, "config", "agent.ts"))
	if err != nil {
		t.Fatalf("read the rendered wrapper: %v", err)
	}
	if !strings.Contains(string(data), `modelId: "org/model"`) {
		t.Errorf("rendered wrapper should carry the model:\n%s", data)
	}
}
