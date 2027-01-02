package runtime

import (
	"os"
	"strings"
	"testing"
)

func TestGeneratedShellScaffoldContract(t *testing.T) {
	dir := writeReviewScaffold(t)
	shell := readReviewScaffoldFile(t, dir, "shell.ts")
	for _, want := range []string{"/bin/sh", "SPINLOOP_WORKFLOW", "SPINLOOP_STEP_INDEX", "SPINLOOP_DISPATCH", "onOutput", "parentDir", "chmod(parentDir, 0o711)", "lchown(parentDir, 0, 0)", "remount,bind,ro", "setpriv", "CapEff", "NoNewPrivs", "shellPrivilegeProbe", "probeShellIsolation", "Groups:", "[ \"$seen\" -eq 7 ]", "mount --rbind", "exec /bin/sh -s <&3", "scriptInput.on('error'", "scriptInput.end(input.run)"} {
		if !strings.Contains(shell, want) {
			t.Errorf("shell.ts missing %q", want)
		}
	}
	execution := readReviewScaffoldFile(t, dir, "application/attempt-execution.ts")
	for _, want := range []string{"this.ports.shell.run", "workspace.parentDir"} {
		if !strings.Contains(execution, want) {
			t.Errorf("attempt execution missing %q", want)
		}
	}
	schema := readReviewScaffoldFile(t, dir, "infrastructure/http/invocation-schema.ts")
	for _, want := range []string{"instructions: z.never()", "exactly one of prompt or run"} {
		if !strings.Contains(schema, want) {
			t.Errorf("invocation schema missing %q", want)
		}
	}
	workspace := readReviewScaffoldFile(t, dir, "workspace.ts")
	for _, want := range []string{"parentDir: work", "mode: 0o600", "rootInfo.isSymbolicLink()"} {
		if !strings.Contains(workspace, want) {
			t.Errorf("workspace.ts missing %q", want)
		}
	}
	readme := readReviewScaffoldFile(t, dir, "README.md")
	for _, want := range []string{"prompt", "run", "redeploy", "SPINLOOP_WORKSPACE"} {
		if !strings.Contains(readme, want) {
			t.Errorf("generated README missing %q", want)
		}
	}
}

func TestGeneratedShellStepBehavior(t *testing.T) {
	script := `import assert from 'node:assert/strict';
import { access, mkdir, mkdtemp, readFile, stat } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { probeShellIsolation, runShell } from '../shell.ts';

if (process.geteuid?.() !== 0) {
  try {
    await probeShellIsolation();
  } catch {
    console.log('SKIP non-root shell behaviour without an isolated runtime');
    process.exit(0);
  }
}

const parent = await mkdtemp(join(tmpdir(), 'spinloop-shell-parent-'));
const workspace = join(parent, 'workspace');
await mkdir(workspace);
const runInWorkspace = (stepInput, signal, onOutput) => runShell(stepInput, workspace, signal, onOutput, parent);
process.env.SPINLOOP_TEST_SECRET = 'must-not-leak';
process.env.AWS_SECRET_ACCESS_KEY = 'also-must-not-leak';
const input = {
  attemptId: 'attempt-shell', claim: 'claim-shell', itemId: 'item-1',
  workflow: 'release', step: 'prepare', stepIndex: 2, stepCount: 3,
  run: "printf 'first\\n'; printf 'second\\n'",
};
const snapshots = [];
const outcome = await runInWorkspace(input, undefined, async (output) => {
  snapshots.push(output);
});
assert.equal(outcome.result, 'first\nsecond\n');
assert.ok(snapshots.length > 0, 'output must be staged while the command runs');
assert.equal(snapshots[snapshots.length - 1], outcome.result);
assert.match(outcome.transcript, /"exitCode":0/);

const metadata = await runInWorkspace({
  ...input,
  run: "printf '%s|%s|%s|%s|%s|%s|%s' \"$SPINLOOP_WORKFLOW\" \"$SPINLOOP_STEP\" \"$SPINLOOP_ITEM_ID\" \"$SPINLOOP_WORKSPACE\" \"$SPINLOOP_STEP_INDEX\" \"$SPINLOOP_STEP_COUNT\" \"$SPINLOOP_DISPATCH\"",
});
assert.equal(metadata.result, ['release', 'prepare', 'item-1', workspace, '2', '3', 'agentcore'].join('|'));

await runInWorkspace({ ...input, run: 'printf workspace-ok > RESULT.txt' });
assert.equal(await readFile(join(workspace, 'RESULT.txt'), 'utf8'), 'workspace-ok');

if (process.geteuid?.() === 0) {
  const parentInfo = await stat(parent);
  assert.equal(parentInfo.uid, 0);
  assert.equal(parentInfo.mode & 0o777, 0o711);
  await assert.rejects(
    runInWorkspace({ ...input, run: 'mv "$SPINLOOP_WORKSPACE" "$SPINLOOP_WORKSPACE.saved"' }),
    /code [1-9]/,
  );
}

await runInWorkspace({
  ...input,
  run: "if [ -n \"$SPINLOOP_TEST_SECRET\" ] || [ -n \"$AWS_SECRET_ACCESS_KEY\" ] || [ \"$AWS_EC2_METADATA_DISABLED\" != true ]; then exit 9; fi",
});
await assert.rejects(
  runInWorkspace({ ...input, run: "printf 'partial'; exit 7" }),
  /code 7.*partial/,
);

const controller = new AbortController();
const pending = runInWorkspace({ ...input, run: 'sleep 30' }, controller.signal);
setTimeout(() => controller.abort(new Error('shell cancelled')), 50);
await assert.rejects(pending, /shell cancelled/);

const groupController = new AbortController();
const groupPending = runInWorkspace({ ...input, run: 'sleep 30 & exit 0' }, groupController.signal);
setTimeout(() => groupController.abort(new Error('shell group cancelled')), 50);
await assert.rejects(groupPending, /shell group cancelled/);

const stubbornController = new AbortController();
const stubbornPending = runInWorkspace({
  ...input,
  run: "(trap '' TERM; sleep 2; printf survived > SURVIVED) >/dev/null 2>&1 & sleep 30",
}, stubbornController.signal);
setTimeout(() => stubbornController.abort(new Error('stubborn shell group cancelled')), 50);
await assert.rejects(stubbornPending, /stubborn shell group cancelled/);
await new Promise((resolve) => setTimeout(resolve, 2200));
await assert.rejects(access(join(workspace, 'SURVIVED')), 'a SIGTERM-ignoring grandchild survived cancellation');

if (process.geteuid?.() !== 0) {
  await assert.rejects(
    runInWorkspace({ ...input, run: 'mv "$SPINLOOP_WORKSPACE" "$SPINLOOP_WORKSPACE.saved"' }),
    /code [1-9]/,
  );
  await assert.rejects(
    runInWorkspace({ ...input, run: 'printf tampered > "$SPINLOOP_WORKSPACE/../snapshot.tar.gz"' }),
    /code [1-9]/,
  );
  await assert.rejects(
    runInWorkspace({
      ...input,
      run: 'mount -o remount,bind,rw "$SPINLOOP_WORKSPACE/.." >/dev/null 2>&1 && printf tampered > "$SPINLOOP_WORKSPACE/../snapshot.tar.gz"',
    }),
    /code [1-9]/,
  );
}
`
	runGeneratedNodeTest(t, script)
}

func TestGeneratedShellStepRefusesUnisolatedRuntime(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the root isolation path is covered by the behaviour test")
	}
	script := `import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { mkdtemp } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { runShell } from '../shell.ts';
const probe = spawnSync('unshare', ['--user', '--map-root-user', '--mount', '--pid', '--fork', '--mount-proc', '/bin/sh', '-c', 'command -v setpriv >/dev/null 2>&1'], { stdio: 'ignore', timeout: 2000 });
if (!probe.error && probe.status === 0) {
  console.log('SKIP fail-closed check because user namespaces are available');
  process.exit(0);
}
const workspace = await mkdtemp(join(tmpdir(), 'spinloop-shell-refused-'));
await assert.rejects(
  runShell({ attemptId: 'attempt-refused', claim: 'claim-refused', itemId: 'item-1', run: 'printf should-not-run' }, workspace),
  /root AgentCore runtime or Linux user namespaces with unshare and setpriv/,
);`
	runGeneratedNodeTest(t, script)
}
