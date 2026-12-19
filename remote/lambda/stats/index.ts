import type { LambdaFunctionURLEvent, LambdaFunctionURLResult } from 'aws-lambda';
import {
  errorName,
  findManagedInstance,
  findParameter,
  type InstanceInfo,
  readDeployConfig,
  requireEnv,
} from '../shared/aws';
import { type DeployConfig, parseDeployConfig } from '../shared/deploy-config';
import { DaemonClient } from '../shared/daemon';
import {
  baseUrlFor,
  deployConfigParam,
  ENV_TAG_KEY,
  environmentFrom,
  findEnvEip,
  listEnvDeployConfigs,
  readEnvDaemonToken,
  taggedEnvNames,
} from '../shared/environments';
import { jsonResponse } from '../shared/http';
import { wakeLockHeld } from '../shared/wake-lock';
import {
  readLifecycleRecord,
  startInProgress as recordStartInProgress,
} from '../shared/start-state';
import { type StatsResult } from '../shared/stats';

const TAG_KEY = requireEnv('TAG_KEY');
const TAG_VALUE = requireEnv('TAG_VALUE');
const PORT = Number(requireEnv('ENGINE_PORT'));

/** Narrow instance discovery to one environment's instance. */
function envFilter(env: string) {
  return [{ Name: `tag:${ENV_TAG_KEY}`, Values: [env] }];
}

/**
 * The retention deadline to carry in a reply, or nothing: present only while
 * the instance's Retain-Until tag is still a time in the future. A passed
 * deadline keeps nothing, so the reply drops it there; an untagged instance and
 * a not-yet-deployed environment have none. The judgement lives here, not in the
 * formatters, so a reader of the reply need not re-check the clock — and it
 * applies to every reply branch, since a stopped, retained instance still
 * reports its deadline.
 */
function retainUntilIfActive(instance: InstanceInfo | null): string | undefined {
  const until = instance?.retainUntil;
  if (until && until.getTime() > Date.now()) {
    return until.toISOString();
  }
  return undefined;
}

/**
 * Whether a start is in progress: the environment's lock is held, or a fresh
 * record names a start — whichever client began the start. A start waiting
 * between attempts holds no lock, so the record is the only thing that shows
 * it. A read that fails is reported as no start in progress: a stats read must
 * not fail over either.
 */
async function startInProgress(env: string): Promise<boolean> {
  let lockHeld = false;
  try {
    lockHeld = await wakeLockHeld(env);
  } catch (err) {
    console.log(JSON.stringify({ phase: 'lock-read', environment: env, error: errorName(err) }));
  }
  return lockHeld || (await recordStartInProgress(env));
}

/** The lifecycle fields carried in a stats reply while a start or stop is in progress. */
function lifecycleFields(record: {
  action: string;
  state: string;
  at: string;
  retryAfterSeconds: number | null;
  seedId: string | null;
} | null): Record<string, unknown> {
  if (!record) {
    return {};
  }
  const fields: Record<string, unknown> = {
    lifecycle_action: record.action,
    lifecycle_state: record.state,
  };
  if (record.at) {
    fields.lifecycle_at = record.at;
  }
  if (record.retryAfterSeconds !== null) {
    fields.lifecycle_retry_after_seconds = record.retryAfterSeconds;
  }
  if (record.seedId) {
    fields.lifecycle_seed_id = record.seedId;
  }
  return fields;
}

/**
 * The stats Lambda called by `spinloop cloud metrics`. The control plane
 * contributes what only it knows — environment, instance id/type, uptime
 * since launch — and everything measured (engine token counters, GPU, CPU,
 * RAM) comes from the on-instance spinloop daemon's /v1/metrics, fetched
 * directly over the VPC network; the daemon's version rides along from
 * /v1/status in a parallel second. Collection itself lives in spinloop's
 * internal/metrics.
 *
 * Without an `env` query parameter the same URL answers the plane's
 * inventory instead — every node it holds — because an inventory is a
 * question about the plane, not about one endpoint. Older CLIs always send
 * `env`, so their behaviour is unchanged.
 */
export async function handler(event: LambdaFunctionURLEvent): Promise<LambdaFunctionURLResult> {
  if (event.queryStringParameters?.env === undefined) {
    return inventory();
  }
  let env: string;
  try {
    env = environmentFrom(event.queryStringParameters);
  } catch (err) {
    return jsonResponse(400, { error: (err as Error).message });
  }

  // Read deploy config for runner and model info.
  let deployConfig: DeployConfig;
  try {
    deployConfig = await readDeployConfig(deployConfigParam(env));
  } catch (err) {
    return jsonResponse(400, {
      error: `cannot read deploy config: ${(err as Error).message}. Run \`spinloop cloud deploy\` first.`,
    });
  }

  // Find the instance.
  const instance = await findManagedInstance(TAG_KEY, TAG_VALUE, envFilter(env));

  const record = await readLifecycleRecord(env);
  const stopping = record !== null && record.action === 'stop';
  const lifecycle = lifecycleFields(record);
  if (!instance || instance.state !== 'running') {
    const starting = await startInProgress(env);
    const comingUp = !instance || instance.state === 'stopped' || instance.state === 'pending';
    const state = stopping
      ? 'stopping'
      : starting && comingUp
        ? 'starting'
        : (instance?.state ?? (instance ? 'stopped' : 'undeployed'));
    const result: StatsResult = {
      environment: env,
      state,
      runner: deployConfig.runner,
      modelId: deployConfig.modelId,
      servedName: deployConfig.servedModelName,
      contextSize: deployConfig.contextSize,
      ...lifecycle,
    };
    // A stopped environment can still be retained: its deadline is the control
    // plane's, not the engine's, so it rides this branch too.
    result.retainUntil = retainUntilIfActive(instance);
    return jsonResponse(200, result);
  }

  const result: StatsResult = {
    environment: env,
    state: stopping ? 'stopping' : 'running',
    instanceId: instance.instanceId,
    runner: deployConfig.runner,
    modelId: deployConfig.modelId,
    servedName: deployConfig.servedModelName,
    contextSize: deployConfig.contextSize,
    ...lifecycle,
  };
  if (instance.instanceType) {
    result.instanceType = instance.instanceType;
  }
  // The retention deadline is the instance's, so it is set here, with the
  // other instance facts, rather than alongside the daemon's figures.
  result.retainUntil = retainUntilIfActive(instance);
  // Uptime from launch time — the instance's, not the engine's, since cost
  // estimation multiplies it by the on-demand price.
  if (instance.launchTime) {
    result.uptimeSeconds = Math.floor((Date.now() - instance.launchTime.getTime()) / 1000);
  }

  const errors: string[] = [];
  try {
    const client = await daemonClient(env, instance);
    // Both scrapes go over the VPC network, so they run side by side — the
    // same composition the start Lambda uses for its daemon probe — keeping
    // the handler within its existing latency budget.
    const [metrics, version] = await Promise.all([
      client?.metrics() ?? Promise.resolve(null),
      readDaemonVersion(client),
    ]);
    if (metrics) {
      result.tokens = metrics.tokens;
      result.gpus = metrics.gpus;
      result.cpu = metrics.cpu;
      result.memory = metrics.memory;
      // Relayed verbatim, like the activity pair below: the daemon decides
      // what counts — the window, the cadence, the retention — and the relay
      // does not reshape the readings.
      result.history = metrics.history;
      // Relayed verbatim, like the history above: the daemon decides what
      // counts as a figure, and an absent speed means "not reported" rather
      // than a rate of zero.
      result.speed = metrics.speed;
      // Relayed verbatim, like the speed above: the daemon decides what
      // counts as a figure, and an absent progress means "not reported"
      // rather than a prompt at zero.
      result.promptProgress = metrics.promptProgress;
      result.promptEtaSeconds = metrics.promptEtaSeconds;
      // Relayed verbatim: the daemon decides what counts as activity, and an
      // absent pair means "nothing to report" rather than "idle since boot".
      result.lastActiveAt = metrics.lastActiveAt;
      result.idleSeconds = metrics.idleSeconds;
      if (metrics.errors?.length) {
        errors.push(...metrics.errors);
      }
    } else {
      errors.push('daemon: unreachable or unrecognisable metrics reply');
    }
    if (version) {
      result.version = version;
    }
  } catch (err) {
    errors.push(`daemon: ${errorName(err)}`);
  }
  if (errors.length > 0) {
    result.errors = errors;
  }

  return jsonResponse(200, result);
}

/**
 * Ask the instance's daemon which spinloop build it runs, for the report's
 * version line. Every failure — an unreachable daemon, an older daemon
 * without the field — yields undefined, so a working metrics reply never
 * degrades because the version is an add-on, not a health signal.
 */
async function readDaemonVersion(client: DaemonClient | null): Promise<string | undefined> {
  if (!client) {
    return undefined;
  }
  try {
    const daemon = await client.status();
    return daemon?.version || undefined;
  } catch (err) {
    console.log(JSON.stringify({ phase: 'daemon-version', error: errorName(err) }));
    return undefined;
  }
}

/**
 * The daemon the control plane reaches the instance through — a direct client
 * on the instance's VPC-private IP, authenticated with the environment's
 * daemon token. Null when the instance has no private IP to address, or the
 * environment's token cannot be read — every caller treats that as "the
 * daemon cannot be reached" rather than failing the reply.
 */
async function daemonClient(env: string, instance: InstanceInfo): Promise<DaemonClient | null> {
  if (!instance.privateIp) {
    return null;
  }
  try {
    const token = await readEnvDaemonToken(env);
    if (!token) {
      return null;
    }
    return new DaemonClient(instance.privateIp, token);
  } catch (err) {
    console.log(JSON.stringify({ phase: 'daemon-token', environment: env, error: errorName(err) }));
    return null;
  }
}

/** One node in the inventory reply. Unknown facts are empty strings; `partial` marks a node the plane could name but not fully read. */
interface InventoryEntry {
  node: string;
  deployedBy: string;
  deployedAt: string;
  runner: string;
  modelId: string;
  servedName: string;
  baseUrl: string;
  state: string;
  instanceType: string;
  instanceId: string;
  partial: boolean;
}

/**
 * `GET {statsUrl}` with no `env`: every node this plane holds. The
 * names are the union of the deploy-config parameters under `/cloud-vm-llm/`
 * and the `cloud-vm-llm:env` tag values on Elastic IPs, security groups and
 * instances — a node with a config but no instance is still listed,
 * and one tagged but never deployed cannot go unmentioned. Each
 * per-node read is best-effort: one failure marks that entry partial
 * and is noted in `errors`, never failing the listing. A plane with nothing
 * answers `{"nodes":[]}`.
 */
async function inventory(): Promise<LambdaFunctionURLResult> {
  const errors: string[] = [];
  const names = new Set<string>();
  const storedConfigs = new Map<string, string>();
  try {
    for (const [env, raw] of await listEnvDeployConfigs()) {
      names.add(env);
      storedConfigs.set(env, raw);
    }
  } catch (err) {
    errors.push(`deploy-configs: ${errorName(err)}`);
  }
  try {
    for (const env of await taggedEnvNames()) {
      names.add(env);
    }
  } catch (err) {
    errors.push(`node tags: ${errorName(err)}`);
  }

  // The per-node reads are independent, and this Lambda answers a listing a
  // fan-out waits on: ask every node at once rather than paying two-plus
  // EC2 round-trips in series per node. The entries come back in name order
  // regardless, and each node's own notes are appended beside its entry so
  // the error list stays as deterministic as the serial version's was.
  const namesSorted = [...names].sort();
  const assembled = await Promise.all(
    namesSorted.map((env) => inventoryEntry(env, storedConfigs.get(env))),
  );
  const nodes: InventoryEntry[] = [];
  for (const { entry, notes } of assembled) {
    nodes.push(entry);
    errors.push(...notes);
  }
  return jsonResponse(200, { nodes, ...(errors.length > 0 ? { errors } : {}) });
}

/** Assemble one inventory entry. Never throws: a failed read marks the entry partial and is returned among the entry's own notes instead. */
async function inventoryEntry(
  env: string,
  storedConfig: string | undefined,
): Promise<{ entry: InventoryEntry; notes: string[] }> {
  const errors: string[] = [];
  let partial = false;
  let config: DeployConfig | null = null;
  try {
    // Reuse the value the enumeration read when it has one; a node
    // known only from a tag that has no parameter was never deployed, which
    // is a fact, not a read failure.
    const raw = storedConfig ?? (await findParameter(deployConfigParam(env)));
    if (raw !== null) {
      config = parseDeployConfig(raw);
    }
  } catch (err) {
    partial = true;
    errors.push(`${env}: deploy-config ${errorName(err)}`);
  }
  let publicIp = '';
  try {
    publicIp = (await findEnvEip(env))?.publicIp ?? '';
  } catch (err) {
    partial = true;
    errors.push(`${env}: elastic IP ${errorName(err)}`);
  }
  let instance: InstanceInfo | null = null;
  try {
    instance = await findManagedInstance(TAG_KEY, TAG_VALUE, envFilter(env));
  } catch (err) {
    partial = true;
    errors.push(`${env}: instance lookup ${errorName(err)}`);
  }
  return {
    entry: {
      node: env,
      deployedBy: config?.deployedBy ?? '',
      deployedAt: config?.deployedAt ?? '',
      runner: config?.runner ?? '',
      modelId: config?.modelId ?? '',
      servedName: config?.servedModelName ?? '',
      baseUrl: publicIp ? baseUrlFor(publicIp, PORT) : '',
      // No instance is the stopped plane-state; the inventory is about what the
      // control plane holds, not what EC2 happens to be carrying right now.
      state: instance?.state ?? 'stopped',
      instanceType: instance?.instanceType ?? '',
      instanceId: instance?.instanceId ?? '',
      partial,
    },
    notes: errors,
  };
}
