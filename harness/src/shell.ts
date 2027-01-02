// spinloop-managed by spinloop runtime deploy.
import { spawn, spawnSync, type SpawnOptions } from 'node:child_process';
import { chmod, lchown, lstat, readdir } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import type { Writable } from 'node:stream';
import type { AttemptInput } from './domain/attempt.js';
import { canonicalJSON, redactCredentials } from './invocation.js';
import { withinSignal } from './domain/signals.js';

function shellBaselineEnvironment(): Record<string, string> {
  // Do not inherit the runtime's host paths or credential endpoint variables.
  return {
    PATH: '/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin',
    HOME: '/tmp',
    TMPDIR: '/tmp',
    LANG: 'C',
    LC_ALL: 'C',
    AWS_EC2_METADATA_DISABLED: 'true',
  };
}

function shellEnvironment(input: AttemptInput, workspaceDir: string): Record<string, string> {
  return {
    ...shellBaselineEnvironment(),
    SPINLOOP_WORKFLOW: input.workflow || '',
    SPINLOOP_STEP: input.step || '',
    SPINLOOP_ITEM_ID: input.itemId || '',
    SPINLOOP_WORKSPACE: workspaceDir,
    SPINLOOP_STEP_INDEX: String(input.stepIndex || 0),
    SPINLOOP_STEP_COUNT: String(input.stepCount || 0),
    SPINLOOP_DISPATCH: 'agentcore',
  };
}

const shellIsolationError = 'shell steps require a root AgentCore runtime or Linux user namespaces with unshare and setpriv; redeploy with an isolated runtime';
// unshare --map-root-user deliberately gives the wrapper namespace-root
// capabilities and implies setgroups=deny. Do not call setgroups here: drop
// and lock capabilities instead, and verify that no inherited supplementary
// groups survive in the probe below.
const shellCapabilityDrop = 'setpriv --inh-caps=-all --ambient-caps=-all --bounding-set=-all --no-new-privs --securebits=+noroot,+noroot_locked,+no_setuid_fixup,+no_setuid_fixup_locked,+no_cap_ambient_raise,+no_cap_ambient_raise_locked';
const shellCapabilityCheck = [
  'set -eu',
  'seen=0',
  'while read key value rest; do',
  '  case "$key" in',
  '    CapInh:|CapPrm:|CapEff:|CapBnd:|CapAmb:)',
  '      [ "$value" = 0000000000000000 ] || exit 125',
  '      seen=$((seen + 1)) ;;',
  '    NoNewPrivs:)',
  '      [ "$value" = 1 ] || exit 125',
  '      seen=$((seen + 1)) ;;',
  '    Groups:)',
  '      [ -z "$value" ] || { [ "$value" = 0 ] && [ -z "$rest" ]; } || exit 125',
  '      seen=$((seen + 1)) ;;',
  '  esac',
  'done < /proc/self/status',
  '[ "$seen" -eq 7 ] || exit 125',
].join('\n');
const shellNamespaceScript = [
  'set -eu',
  'parent=$1',
  'workspace=$2',
  'mount --rbind "$parent" "$parent" >/dev/null',
  'mount -o remount,bind,ro "$parent" >/dev/null',
  'mount --bind "$workspace" "$workspace" >/dev/null',
  'mount -o remount,bind,rw "$workspace" >/dev/null',
  'cd "$workspace"',
  shellCapabilityDrop + " /bin/sh -c '",
  shellCapabilityCheck,
  'exec /bin/sh -s <&3',
  "' spinloop-shell-no-caps",
].join('\n');
const shellPrivilegeProbe = [
  'set -eu',
  'command -v setpriv >/dev/null 2>&1',
  shellCapabilityDrop + " /bin/sh -c '",
  shellCapabilityCheck,
  "' spinloop-shell-privilege-probe",
].join('\n');
type ShellIsolation = 'root' | 'user-namespace';
let shellIsolationPromise: Promise<ShellIsolation> | undefined;

function shellIsolation(): Promise<ShellIsolation> {
  if (!shellIsolationPromise) {
    shellIsolationPromise = (async (): Promise<ShellIsolation> => {
      if (process.geteuid?.() === 0) return 'root';
      if (process.platform !== 'linux') throw new Error(shellIsolationError);
      // A new user/PID/mount namespace hides the credential-bearing
      // supervisor from /proc even when both processes have the same UID
      // outside the namespace. Probe before running operator-authored code;
      // never fall back to an unisolated same-UID shell.
      const probe = spawnSync('unshare', [
        '--user', '--map-root-user', '--mount', '--pid', '--fork', '--mount-proc',
        '/bin/sh', '-c', shellPrivilegeProbe,
      ], { env: shellBaselineEnvironment(), stdio: 'ignore', timeout: 2000 });
      if (probe.error || probe.status !== 0) throw new Error(shellIsolationError);
      return 'user-namespace';
    })();
  }
  return shellIsolationPromise;
}

// probeShellIsolation runs the same fail-closed probe used before an actual
// shell launch. The generated behaviour tests use it to distinguish an
// unavailable namespace from a shell-command failure.
export async function probeShellIsolation(): Promise<void> {
  await shellIsolation();
}

// A root AgentCore runtime isolates the shell from its credential-bearing
// supervisor by running it as nobody. Make the staged workspace writable by
// that UID and make only its private mkdtemp parent traversable; never chmod or
// chown a shared temporary directory such as /tmp.
async function prepareShellWorkspace(workspaceDir: string, parentDir?: string): Promise<void> {
  const workspaceInfo = await lstat(workspaceDir);
  if (!workspaceInfo.isDirectory() || workspaceInfo.isSymbolicLink()) throw new Error('the shell workspace root is not a real directory');
  if (process.geteuid?.() !== 0) return;
  if (!parentDir || parentDir === tmpdir() || parentDir === '/') {
    throw new Error('root shell execution requires a private workspace parent');
  }
  if (parentDir !== dirname(workspaceDir)) throw new Error('the shell workspace parent does not match its private scratch directory');
  const parentInfo = await lstat(parentDir);
  if (!parentInfo.isDirectory() || parentInfo.isSymbolicLink()) throw new Error('the shell workspace parent is not a real directory');
  const change = async (path: string): Promise<void> => {
    await lchown(path, 65534, 65534);
    const info = await lstat(path);
    if (!info.isDirectory()) return;
    for (const entry of await readdir(path)) {
      await change(join(path, entry));
    }
  };
  await change(workspaceDir);
  // Keep the parent root-owned. Mode 0711 lets nobody traverse to the
  // workspace without listing, writing, or replacing its siblings.
  await lchown(parentDir, 0, 0);
  await chmod(parentDir, 0o711);
}

function terminateShell(child: ReturnType<typeof spawn>, signal: 'SIGTERM' | 'SIGKILL' = 'SIGTERM'): void {
  if (child.pid) {
    try {
      // Always signal the group, even when the shell leader has exited but a
      // grandchild still holds the output pipes open.
      process.kill(-child.pid, signal);
      return;
    } catch {
      // Fall back to the direct child if the group has already disappeared.
    }
  }
  if (child.exitCode === null && child.signalCode === null) child.kill(signal);
}

function shellGroupExists(pid: number | undefined): boolean {
  if (!pid) return false;
  try {
    process.kill(-pid, 0);
    return true;
  } catch (error) {
    // ESRCH means the group is gone. EPERM is not proof of that; keep the
    // bounded kill path rather than assuming the processes are safe.
    return (error as NodeJS.ErrnoException).code !== 'ESRCH';
  }
}

function shellDelay(milliseconds: number): Promise<void> {
  return new Promise<void>((resolve) => setTimeout(resolve, milliseconds));
}

async function terminateShellGroup(child: ReturnType<typeof spawn>): Promise<void> {
  if (!child.pid) {
    terminateShell(child);
    return;
  }
  terminateShell(child, 'SIGTERM');
  const termDeadline = Date.now() + 1000;
  while (shellGroupExists(child.pid) && Date.now() < termDeadline) {
    await shellDelay(25);
  }
  // Do not clear this forced kill when the direct child's close event wins:
  // a grandchild can ignore SIGTERM and close its output descriptors.
  if (shellGroupExists(child.pid)) {
    terminateShell(child, 'SIGKILL');
    const killDeadline = Date.now() + 1000;
    while (shellGroupExists(child.pid) && Date.now() < killDeadline) {
      await shellDelay(25);
    }
  }
}

export async function runShell(
  input: AttemptInput,
  workspaceDir: string,
  parentSignal?: AbortSignal,
  onOutput?: (output: string) => Promise<void>,
  workspaceParentDir?: string,
): Promise<{ result: string; transcript: string }> {
  if (!input.run || input.prompt !== undefined) throw new Error('exactly one of prompt or run is required');
  const chunks: Buffer[] = [];
  let writeChain = Promise.resolve();
  let writeFailure: unknown;
  const append = (chunk: Buffer) => {
    chunks.push(chunk);
    if (!onOutput) return;
    const snapshot = redactCredentials(Buffer.concat(chunks).toString('utf8'));
    // S3 writes are serialized: each staged object contains the complete
    // output seen so far, and the final transcript replaces the last snapshot.
    writeChain = writeChain.then(() => {
      if (writeFailure) return;
      return onOutput(snapshot);
    }).catch((error) => {
      writeFailure = writeFailure ?? error;
    });
  };
  const isolation = await shellIsolation();
  await prepareShellWorkspace(workspaceDir, workspaceParentDir);
  const options: SpawnOptions = {
    cwd: workspaceDir,
    env: shellEnvironment(input, workspaceDir),
    stdio: ['ignore', 'pipe', 'pipe'],
    detached: true,
  };
  let command = '/bin/sh';
  let args = ['-c', input.run];
  if (isolation === 'user-namespace') {
    if (!workspaceParentDir) throw new Error('user-namespace shell execution requires a private workspace parent');
    command = 'unshare';
    args = [
      '--user', '--map-root-user', '--mount', '--pid', '--fork', '--mount-proc',
      '/bin/sh', '-c', shellNamespaceScript,
      'spinloop-shell-isolation', workspaceParentDir, workspaceDir,
    ];
    // The script arrives on fd 3, not in the environment or argv. The wrapper
    // keeps the workspace writable while making the staging parent read-only.
    options.stdio = ['ignore', 'pipe', 'pipe', 'pipe'];
  } else {
    options.uid = 65534;
    options.gid = 65534;
  }
  const child = spawn(command, args, options);
  child.stdout?.on('data', (chunk) => append(Buffer.from(chunk)));
  child.stderr?.on('data', (chunk) => append(Buffer.from(chunk)));
  const completion = new Promise<number>((resolve, reject) => {
    child.once('error', reject);
    child.once('close', (code) => resolve(code ?? 1));
  });
  let exitCode = 1;
  let runFailure: unknown;
  if (isolation === 'user-namespace') {
    const scriptInput = child.stdio[3] as Writable | null;
    if (!scriptInput) {
      runFailure = new Error('could not pass the shell script to its isolated runtime');
      child.kill('SIGKILL');
    } else {
      scriptInput.on('error', (error) => {
        // A failed namespace/setup can close fd 3 before the complete script
        // is written. Treat that as a launch failure, never as a clean exit.
        runFailure = error;
        terminateShell(child, 'SIGKILL');
      });
      try {
        scriptInput.end(input.run);
      } catch (error) {
        runFailure = error;
        terminateShell(child, 'SIGKILL');
      }
    }
  }
  try {
    if (!runFailure) exitCode = await withinSignal(completion, parentSignal);
  } catch (error) {
    runFailure = error;
  } finally {
    // A failed/cancelled step must not leave grandchildren writing into the
    // workspace. Also clean up a background group after a clean shell leader
    // exits; a successful command does not get to leave a writer behind.
    if (runFailure || exitCode !== 0 || shellGroupExists(child.pid)) {
      await terminateShellGroup(child);
    }
    // The direct child's close event is only a bound on its stdio, not on the
    // rest of the group. The group kill above is unconditional after grace.
    await Promise.race([completion.catch(() => undefined), shellDelay(1000)]);
  }
  await writeChain;
  if (writeFailure) throw writeFailure;
  if (runFailure) throw runFailure;
  const output = redactCredentials(Buffer.concat(chunks).toString('utf8'));
  if (exitCode !== 0) throw new Error('shell step exited with code ' + exitCode + ': ' + output);
  return {
    result: output,
    transcript: canonicalJSON({ exitCode, output }),
  };
}
