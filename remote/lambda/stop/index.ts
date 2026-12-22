import type { LambdaFunctionURLEvent, LambdaFunctionURLResult, ScheduledEvent } from 'aws-lambda';
import {
  deleteParameterIfPresent,
  errorName,
  findManagedInstance,
  findManagedInstances,
  findParameter,
  readDeployConfig,
  requireEnv,
  STOPPED_AT_TAG,
  stopEngineDaemon,
  stopInstance,
  tagInstance,
  terminateInstance,
  type InstanceInfo,
} from '../shared/aws';
import {
  deleteEnvApiKey,
  deleteEnvDaemonToken,
  deleteSecurityGroup,
  deployConfigParam,
  ENV_TAG_KEY,
  environmentFrom,
  findEnvEip,
  findEnvSecurityGroup,
  readEnvDaemonToken,
  releaseEip,
} from '../shared/environments';
import { DaemonClient } from '../shared/daemon';
import { decideIdle, idleFromDaemonStatus, type MetricsResult } from '../shared/idle';
import { jsonResponse } from '../shared/http';
import { clearEnvSchedules, describeEnvSchedules } from '../shared/schedule-mirror';
import { SEED_ID_TAG_KEY, SEED_TAG_VALUE } from '../shared/seed/identity';
import { isScheduledRunEvent, type ScheduledRunEvent } from '../shared/schedules';
import { decideSeedReap } from '../shared/seed/reap';
import { latestStream, writeTerminalRecord } from '../shared/seed/status';
import { wakeLockParam } from '../shared/wake-lock';
import {
  clearLifecycleRecord,
  readLifecycleRecord,
  recordLifecycle,
  startStateParam,
} from '../shared/start-state';

const TAG_KEY = requireEnv('TAG_KEY');
const TAG_VALUE = requireEnv('TAG_VALUE');
const IDLE_THRESHOLD_MINUTES = Number(requireEnv('IDLE_THRESHOLD_MINUTES'));
const GRACE_PERIOD_MINUTES = Number(requireEnv('GRACE_PERIOD_MINUTES'));
const MAX_RUNTIME_MINUTES = Number(requireEnv('MAX_RUNTIME_MINUTES'));
const MAX_SEED_MINUTES = Number(requireEnv('MAX_SEED_MINUTES'));
const SEED_STALL_MINUTES = Number(requireEnv('SEED_STALL_MINUTES'));
const STOP_RETENTION_MINUTES = Number(requireEnv('STOP_RETENTION_MINUTES'));
// An undeploy clears the node's schedules through the same mirror the
// schedule Lambda writes.
const SCHEDULE_GROUP = requireEnv('SCHEDULE_GROUP');
// The record a stop leaves behind expires at the stop's own time limit plus a
// grace, so an action that dies before its reply is not reported as in flight
// for longer than the stop it named — the same shape as the lock's own expiry.
const STOP_RECORD_SECONDS = 120;


type StopEvent = ScheduledEvent | LambdaFunctionURLEvent | ScheduledRunEvent;

export function isScheduledEvent(event: StopEvent): event is ScheduledEvent {
  return (event as ScheduledEvent).source === 'aws.events';
}

export async function handler(event: StopEvent): Promise<LambdaFunctionURLResult | void> {
  if (isScheduledRunEvent(event)) {
    // A user-defined schedule firing, not the sweep. Only `stop` schedules
    // target this Lambda; anything else is ignored rather than acted on.
    if (event.action === 'stop') {
      await scheduledStop(event.environment);
    } else {
      console.log(JSON.stringify({ mode: 'scheduled', action: 'ignored', scheduledAction: event.action }));
    }
    return;
  }
  if (isScheduledEvent(event)) {
    // Two passes over two disjoint populations, keyed on different tag values
    // and judged by different signals. A seed runs no spinloop daemon, so it must
    // never reach the daemon scrape below; an inference instance has no seed
    // records, so it must never be judged by their absence.
    await idleSweep();
    await seedSweep();
    return;
  }
  return manualStop(event);
}

/**
 * Function URL — POST stops one environment's instance; GET reports it. The
 * `action` query parameter chooses the shutdown: `pause` (the default for a
 * manual `spinloop cloud pause`) stops without terminating, so the instance can
 * be re-woken; `undeploy` takes the whole node apart (see
 * undeployEnvironment); anything else terminates, which is what a manual
 * `spinloop cloud stop` wants. A further query parameter, `force=true`, marks
 * the stop as forced: the engine is not asked to shut down first, so a wedged
 * engine or daemon cannot prevent the box from going down (a manual
 * `spinloop cloud restart -F`). The stop-time tag, the EC2 call and the reply
 * are the same either way.
 */
async function manualStop(event: LambdaFunctionURLEvent): Promise<LambdaFunctionURLResult> {
  let env: string;
  try {
    env = environmentFrom(event.queryStringParameters);
  } catch (err) {
    return jsonResponse(400, { error: (err as Error).message });
  }
  const method = event.requestContext?.http?.method ?? 'POST';
  if (method === 'GET') {
    const instance = await findManagedInstance(TAG_KEY, TAG_VALUE, [
      { Name: `tag:${ENV_TAG_KEY}`, Values: [env] },
    ]);
    return jsonResponse(200, { state: instance?.state ?? 'stopped', environment: env });
  }
  // Fleet clients can stop daemon engines without stopping the EC2 host. This
  // is a separate, explicit operation from the node's graceful EC2 shutdown;
  // `engineInstanceId` is never populated with the EC2 instance ID.
  const daemonStop = event.queryStringParameters?.daemonStop;
  if (daemonStop === 'instance' || daemonStop === 'all') {
    const daemonInstance = event.queryStringParameters?.daemonInstance;
    if (daemonStop === 'instance' && !daemonInstance?.trim()) {
      return jsonResponse(400, { error: 'daemonInstance is required for a targeted daemon stop' });
    }
    const host = await findManagedInstance(TAG_KEY, TAG_VALUE, [
      { Name: `tag:${ENV_TAG_KEY}`, Values: [env] },
    ]);
    if (!host || host.state !== 'running') {
      return jsonResponse(404, { error: 'the cloud host is not running' });
    }
    const client = await daemonClient(env, host);
    const stopped = daemonStop === 'all'
      ? await (client?.stopAll() ?? Promise.resolve(false))
      : await (client?.stop(daemonInstance!) ?? Promise.resolve(false));
    return jsonResponse(200, {
      engineInstanceId: daemonStop === 'instance' ? daemonInstance : null,
      stopped,
    });
  }
  const force = event.queryStringParameters?.force === 'true';
  if (event.queryStringParameters?.action === 'undeploy') {
    return undeployEnvironment(env, event.queryStringParameters?.dryRun === 'true');
  }
  // A start and a stop are never in flight together: a fresh record naming a
  // start refuses the stop, naming the start. A record that cannot be read is
  // reported as no start in flight — the stop proceeds and the start's own
  // loops end it promptly, the backstop.
  const record = await readLifecycleRecord(env);
  if (record && record.action === 'start') {
    console.log(JSON.stringify({ mode: 'manual', action: 'refused', environment: env }));
    return jsonResponse(503, {
      state: 'starting',
      environment: env,
      message: `a start for node ${JSON.stringify(env)} is in progress — wait for it or abort it`,
      retry_after_seconds: record.retryAfterSeconds ?? 15,
    });
  }
  await recordLifecycle(env, 'stop', 'stopping', null, null, STOP_RECORD_SECONDS);
  try {
    const instance = await findManagedInstance(TAG_KEY, TAG_VALUE, [
      { Name: `tag:${ENV_TAG_KEY}`, Values: [env] },
    ]);
    if (instance) {
      if (event.queryStringParameters?.action === 'pause') {
        return await pauseInstance(instance, env, force);
      }
      if (!force) {
        await stopEngineDaemon(await daemonClient(env, instance));
      }
      await terminateInstance(instance.instanceId);
      console.log(
        JSON.stringify({
          mode: 'manual',
          action: 'terminate',
          environment: env,
          instanceId: instance.instanceId,
          force,
        }),
      );
      return jsonResponse(200, { state: 'terminating', environment: env });
    }
    console.log(JSON.stringify({ mode: 'manual', action: 'noop', environment: env }));
    return jsonResponse(200, { state: 'stopped', environment: env });
  } finally {
    // The stop is done; the record it left behind is cleared on every ending.
    await clearLifecycleRecord(env);
  }
}

/**
 * A `stop` schedule firing: pause the environment's instance, as a manual
 * `pause` does. Nothing is done when there is no running instance, or when the
 * instance's `Retain-Until` deadline has not passed; a skipped stop is not
 * retried, the idle sweep still applies later.
 */
async function scheduledStop(env: string): Promise<void> {
  const instance = await findManagedInstance(TAG_KEY, TAG_VALUE, [
    { Name: `tag:${ENV_TAG_KEY}`, Values: [env] },
  ]);
  if (!instance || instance.state !== 'running') {
    console.log(
      JSON.stringify({ mode: 'scheduled', action: 'noop', environment: env, state: instance?.state ?? 'none' }),
    );
    return;
  }
  if (instance.retainUntil && instance.retainUntil.getTime() > Date.now()) {
    console.log(
      JSON.stringify({
        mode: 'scheduled',
        action: 'skip',
        reason: 'retained',
        environment: env,
        instanceId: instance.instanceId,
        retainUntil: instance.retainUntil.toISOString(),
      }),
    );
    return;
  }
  // The scheduled stop records the action the way a manual stop does: a stop
  // in flight is visible to every client. It is not refused — a scheduled
  // stop lands anyway, and the start's own loops end it promptly.
  await recordLifecycle(env, 'stop', 'stopping', null, null, STOP_RECORD_SECONDS);
  try {
    await pauseInstance(instance, env, false, 'scheduled');
  } finally {
    await clearLifecycleRecord(env);
  }
}

/**
 * Stop (never terminate) one environment's instance. Tagging before the stop
 * means a crash in between leaves a stopped instance with its stop time
 * recorded; a tagless already-stopped instance is self-healed the same way the
 * sweep does. The sweep then owns the eventual termination after retention.
 * When force is set the engine is not asked to shut down first — the EC2 stop
 * takes the box down with the engine still in it, which is what a wedged
 * engine needs — but everything else about the stop is unchanged.
 */
async function pauseInstance(
  instance: InstanceInfo,
  env: string,
  force: boolean,
  mode: 'manual' | 'scheduled' = 'manual',
): Promise<LambdaFunctionURLResult> {
  if (instance.state === 'stopped') {
    if (!instance.stoppedAt) {
      await tagInstance(instance.instanceId, STOPPED_AT_TAG, new Date().toISOString());
    }
    console.log(
      JSON.stringify({ mode, action: 'noop', environment: env, instanceId: instance.instanceId }),
    );
    return jsonResponse(200, { state: 'stopped', environment: env });
  }
  await tagInstance(instance.instanceId, STOPPED_AT_TAG, new Date().toISOString());
  if (!force) {
    await stopEngineDaemon(await daemonClient(env, instance));
  }
  await stopInstance(instance.instanceId);
  console.log(
    JSON.stringify({
      mode,
      action: 'stop',
      environment: env,
      instanceId: instance.instanceId,
      force,
    }),
  );
  return jsonResponse(200, { state: 'stopping', environment: env });
}

/**
 * `spinloop cloud undeploy`: take one named cloud node apart entirely — its
 * instance(s), Elastic IP, security group, API-key secret, schedules and SSM
 * state — and nothing else. Every lookup and every deletion carries the
 * node's name or the env tag, so this shared credential cannot touch
 * another node or the plane's own resources (Lambdas, roles, VPC,
 * bucket, the seed security group). Resources already gone are not failures;
 * the reply names only what was actually there. `dryRun=true` reports the
 * same list having deleted nothing. An unknown node — no deploy-config,
 * nothing tagged to it — is refused with a 404 before any delete is issued.
 */
async function undeployEnvironment(env: string, dryRun: boolean): Promise<LambdaFunctionURLResult> {
  // Existence and inventory first, by name and tag: refuse a node
  // this plane never held without issuing a single deletion.
  const instances = await findManagedInstances(TAG_KEY, TAG_VALUE, [
    { Name: `tag:${ENV_TAG_KEY}`, Values: [env] },
  ]);
  const eip = await findEnvEip(env);
  const securityGroupId = await findEnvSecurityGroup(env);
  const storedConfig = await findParameter(deployConfigParam(env));
  if (instances.length === 0 && !eip && !securityGroupId && storedConfig === null) {
    console.log(
      JSON.stringify({ mode: 'manual', action: 'undeploy', environment: env, error: 'no node named' }),
    );
    return jsonResponse(404, {
      error: `no node named ${JSON.stringify(env)}: no deploy-config and nothing tagged to it — nothing deleted`,
    });
  }

  const released: string[] = [];
  for (const instance of instances) {
    if (!dryRun) {
      await terminateInstance(instance.instanceId);
    }
    released.push(`instance:${instance.instanceId}`);
  }
  if (eip) {
    if (!dryRun) {
      await releaseEip(eip.allocationId);
    }
    released.push(`elastic-ip:${eip.allocationId}`);
  }
  if (securityGroupId) {
    // Only after the instances that used it are gone; deleteSecurityGroup
    // rides out the brief DependencyViolation window they leave behind.
    if (!dryRun) {
      await deleteSecurityGroup(securityGroupId);
    }
    released.push(`security-group:${securityGroupId}`);
  }
  if (await deleteEnvApiKey(env, dryRun)) {
    released.push('api-key');
  }
  if (await deleteEnvDaemonToken(env, dryRun)) {
    released.push('daemon-token');
  }
  const schedules = dryRun
    ? await describeEnvSchedules(env, SCHEDULE_GROUP)
    : await clearEnvSchedules(env, SCHEDULE_GROUP);
  if (schedules.parameter) {
    released.push('schedules-parameter');
  }
  released.push(...schedules.names.map((name) => `schedule:${name}`));
  if (storedConfig !== null) {
    if (!dryRun) {
      await deleteParameterIfPresent(deployConfigParam(env));
    }
    released.push('deploy-config');
  }
  const hadWakeLock = dryRun
    ? (await findParameter(wakeLockParam(env))) !== null
    : await deleteParameterIfPresent(wakeLockParam(env));
  if (hadWakeLock) {
    released.push('wake-lock');
  }
  const hadStartState = dryRun
    ? (await findParameter(startStateParam(env))) !== null
    : await deleteParameterIfPresent(startStateParam(env));
  if (hadStartState) {
    released.push('start-state');
  }

  console.log(
    JSON.stringify({
      mode: 'manual',
      action: dryRun ? 'undeploy-dry-run' : 'undeploy',
      environment: env,
      released,
    }),
  );
  return jsonResponse(200, { node: env, released, ...(dryRun ? { dryRun: true } : {}) });
}

/**
 * EventBridge tick — one shared sweep covers every environment: each running
 * instance is judged on its own environment's activity and idle ones are
 * stopped (not terminated, so a re-wake is fast), and each stopped instance is
 * terminated once its stop retention passes.
 */
async function idleSweep(): Promise<void> {
  const instances = await findManagedInstances(TAG_KEY, TAG_VALUE);
  if (instances.length === 0) {
    console.log(JSON.stringify({ mode: 'idle', action: 'noop', state: 'none' }));
    return;
  }
  for (const instance of instances) {
    try {
      await idleCheck(instance);
    } catch (err) {
      console.log(
        JSON.stringify({ mode: 'idle', environment: instance.environment, error: errorName(err) }),
      );
    }
  }
}

/** Judge one instance: stop a running idle one, terminate one stopped past its retention. */
async function idleCheck(instance: InstanceInfo): Promise<void> {
  const env = instance.environment;
  const now = new Date();
  // Session start: the re-wake time when the instance was recently re-woken,
  // else its first launch. Max runtime and the grace period bound one running
  // session, so a stop/start cycle must not inherit the previous one's age.
  const sessionStart = instance.startedAt ?? instance.launchTime;
  if (!sessionStart) {
    console.log(
      JSON.stringify({ mode: 'idle', action: 'noop', environment: env, state: instance.state }),
    );
    return;
  }
  if (instance.state !== 'running' && instance.state !== 'stopped') {
    // stopping/shutting-down are transient: acting here could race the
    // transition, so the sweep waits them out.
    console.log(
      JSON.stringify({ mode: 'idle', action: 'noop', environment: env, state: instance.state }),
    );
    return;
  }

  if (instance.state === 'stopped') {
    await idleCheckStopped(instance, env, now, sessionStart);
    return;
  }

  // The idle signal comes from the on-instance daemon's status reply: it
  // samples its engine every few seconds, so it can tell a lull between
  // requests from real idleness in a way one scrape per sweep never could.
  // An instance with no environment tag is an anomaly (launched outside the
  // deploy flow): nothing is assumed for it — no scrape — so it is judged on
  // launch time alone and cleaned up at the threshold rather than burning
  // GPU-hours. For a tagged instance whose config is unreadable, decideIdle
  // likewise treats "nothing observed" as no activity.
  let metrics: MetricsResult = { ok: false };
  if (env) {
    try {
      await readDeployConfig(deployConfigParam(env));
      metrics = await scrapeIdle(env, instance);
    } catch (err) {
      console.log(
        JSON.stringify({
          mode: 'idle',
          environment: env,
          warning: `deploy-config unreadable: ${errorName(err)}`,
        }),
      );
    }
  } else {
    console.log(
      JSON.stringify({ mode: 'idle', warning: `untagged instance ${instance.instanceId}` }),
    );
  }
  const decision = decideIdle({
    now,
    launchTime: sessionStart,
    metrics,
    idleThresholdMinutes: IDLE_THRESHOLD_MINUTES,
    gracePeriodMinutes: GRACE_PERIOD_MINUTES,
    maxRuntimeMinutes: MAX_RUNTIME_MINUTES,
    retainUntil: instance.retainUntil,
    instanceState: 'running',
  });
  console.log(
    JSON.stringify({ mode: 'idle', environment: env, decision: decision.action, reason: decision.reason }),
  );

  if (decision.action === 'stop') {
    // Tag before the stop: a Lambda crash between the two then leaves a
    // stopped instance with its stop time already recorded, and a stale tag on
    // a still-running instance is ignored by the running path.
    await tagInstance(instance.instanceId, STOPPED_AT_TAG, now.toISOString());
    await stopEngineDaemon(await daemonClient(env, instance));
    await stopInstance(instance.instanceId);
    console.log(
      JSON.stringify({ mode: 'idle', action: 'stop', environment: env, instanceId: instance.instanceId }),
    );
  }
}

/**
 * A stopped instance is judged on stop retention alone — it holds no running
 * engine, so there is no activity to scrape. Without a stop time it is
 * self-healed: a stop issued outside the control plane (or a crash between the
 * stop call and its tag) buys the full retention from now rather than an
 * immediate death.
 */
async function idleCheckStopped(
  instance: InstanceInfo,
  env: string | undefined,
  now: Date,
  sessionStart: Date,
): Promise<void> {
  if (!instance.stoppedAt) {
    console.log(
      JSON.stringify({
        mode: 'idle',
        action: 'self-heal',
        environment: env,
        instanceId: instance.instanceId,
        warning: `stopped instance has no ${STOPPED_AT_TAG} tag; recording now and retrying after retention`,
      }),
    );
    await tagInstance(instance.instanceId, STOPPED_AT_TAG, now.toISOString());
    return;
  }
  const decision = decideIdle({
    now,
    launchTime: sessionStart,
    metrics: { ok: false },
    idleThresholdMinutes: IDLE_THRESHOLD_MINUTES,
    gracePeriodMinutes: GRACE_PERIOD_MINUTES,
    maxRuntimeMinutes: MAX_RUNTIME_MINUTES,
    retainUntil: instance.retainUntil,
    stopRetentionMinutes: STOP_RETENTION_MINUTES,
    stoppedSince: instance.stoppedAt,
    instanceState: 'stopped',
  });
  console.log(
    JSON.stringify({ mode: 'idle', environment: env, decision: decision.action, reason: decision.reason }),
  );
  if (decision.action === 'terminate') {
    await terminateInstance(instance.instanceId);
    console.log(
      JSON.stringify({ mode: 'idle', action: 'terminate', environment: env, instanceId: instance.instanceId }),
    );
  }
}

/**
 * The seed pass. Disjoint from the idle sweep by tag value, so the two never
 * see each other's instances.
 */
export async function seedSweep(): Promise<void> {
  const instances = await findManagedInstances(TAG_KEY, SEED_TAG_VALUE);
  if (instances.length === 0) {
    console.log(JSON.stringify({ mode: 'seed', action: 'noop', state: 'none' }));
    return;
  }
  for (const instance of instances) {
    const seedId = instance.tags?.[SEED_ID_TAG_KEY] ?? '';
    try {
      // Liveness comes from the seed's own records — one DescribeLogStreams,
      // which returns the last event timestamp without reading any log data.
      const stream = seedId ? await latestStream(seedId) : null;
      const decision = decideSeedReap({
        now: new Date(),
        launchTime: instance.launchTime,
        lastReportAt: stream?.lastEventTimestamp
          ? new Date(stream.lastEventTimestamp)
          : undefined,
        maxSeedMinutes: MAX_SEED_MINUTES,
        stallMinutes: SEED_STALL_MINUTES,
        retainUntil: instance.retainUntil,
      });
      console.log(
        JSON.stringify({ mode: 'seed', seedId, decision: decision.action, reason: decision.reason }),
      );
      if (decision.action === 'reap') {
        await terminateInstance(instance.instanceId);
        // Say the last word on the seed's behalf. Without this, status would
        // keep reporting whatever the seed was doing when it stopped talking.
        if (seedId) {
          await writeTerminalRecord(seedId, instance.instanceId, 'failed', decision.reason);
        }
      }
    } catch (err) {
      console.log(JSON.stringify({ mode: 'seed', seedId, error: errorName(err) }));
    }
  }
}

/**
 * The daemon the control plane reaches the instance through — a direct client
 * on the instance's VPC-private IP, authenticated with the environment's
 * daemon token. Null when the instance has no environment, no private IP to
 * address, or its token cannot be read — every caller treats that as "the
 * daemon cannot be reached" rather than failing the sweep.
 */
async function daemonClient(env: string | undefined, instance: InstanceInfo): Promise<DaemonClient | null> {
  if (!env || !instance.privateIp) {
    return null;
  }
  try {
    const token = await readEnvDaemonToken(env);
    if (!token) {
      return null;
    }
    return new DaemonClient(instance.privateIp, token);
  } catch (err) {
    console.log(JSON.stringify({ mode: 'idle', warning: `daemon-token ${errorName(err)}` }));
    return null;
  }
}

async function scrapeIdle(env: string | undefined, instance: InstanceInfo): Promise<MetricsResult> {
  try {
    const client = await daemonClient(env, instance);
    const daemon = client ? await client.status() : null;
    if (!daemon) {
      console.log(JSON.stringify({ mode: 'idle', warning: 'daemon unreachable' }));
      return { ok: false };
    }
    const idle = idleFromDaemonStatus(daemon);
    if (!idle.ok) {
      // Either the reply was not the daemon's, or it carried no last-active
      // time — an spinloop baked before daemon-owned idle detection. Both mean
      // no activity observed; there is deliberately no second way to judge it.
      console.log(JSON.stringify({ mode: 'idle', warning: 'daemon reported no activity time' }));
    }
    return idle;
  } catch (err) {
    // Treated as "no activity observed" by decideIdle: a crashed container
    // gets terminated at the threshold rather than running up GPU-hours.
    console.log(JSON.stringify({ mode: 'idle', warning: `scrape error ${errorName(err)}` }));
    return { ok: false };
  }
}
