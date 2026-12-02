/**
 * The lifecycle record a start (or stop) leaves behind between attempts: a
 * per-environment SSM parameter that says a lifecycle action is in progress,
 * so every client sees the environment as `starting` or `stopping` while the
 * action waits to retry, not only the client that began it.
 *
 * A start holds the wake lock for the whole poll and releases it in a
 * `finally` before the reply goes out. Between attempts — a capacity wait,
 * a seeding wait — no lock exists, and the state read would report the node
 * as idle. The record is the one thing that can close that window, and it is
 * a marker rather than a lock: it needs no compare-and-set, is overwritten
 * by the next reply, and is cleared on ready.
 *
 * The value records the action (`start` or `stop`), the phase the control
 * plane is in, the time it was written, the nominal retry time (when the
 * action waits), the seed id (when the weights are still seeding), the
 * retention deadline the start was given, and when the record expires. The
 * expiry is the moment the wait it describes ends, plus a grace, so an action
 * that dies before its reply is not reported as in progress for longer than
 * the wait it named — the same shape as the lock's own expiry. The retention
 * deadline travels with the record because it is the one durable carrier the
 * scheduled retry reads back: the retry re-applies it to the instance it
 * wakes, so a `--keep` survives the retry the trigger alone started.
 */

import {
  DeleteParameterCommand,
  GetParameterCommand,
  PutParameterCommand,
  SSMClient,
} from '@aws-sdk/client-ssm';
import { errorName } from './aws';

const ssm = new SSMClient({});

/**
 * The grace past the named wait that a record stays fresh for. A reply's
 * retry time is when the next attempt is due; the grace covers the reply's
 * journey to the client and the seconds either side of it, so a record does
 * not claim an action is in progress once the wait it named has elapsed.
 */
const RECORD_GRACE_SECONDS = 60;

/** SSM parameter holding an environment's lifecycle record. */
export function startStateParam(env: string): string {
  return `/cloud-vm-llm/${env}/start-state`;
}

/** The actions the record can name. A stop is single-shot and carries no retry. */
export type LifecycleAction = 'start' | 'stop';

interface LifecycleRecord {
  action: LifecycleAction;
  state: string;
  at: string;
  retryAfterSeconds: number | null;
  seedId: string | null;
  expiresAt: string;
  /** The instance retention deadline the start was given, RFC 3339, or null. */
  retainUntil: string | null;
}

/** The record a stored value describes, or null when it cannot be read as one. */
function parseRecord(raw: string | undefined): LifecycleRecord | null {
  if (!raw) {
    return null;
  }
  try {
    const parsed = JSON.parse(raw) as Partial<LifecycleRecord>;
    if (
      (parsed.action === 'start' || parsed.action === 'stop') &&
      typeof parsed.expiresAt === 'string' &&
      typeof parsed.state === 'string'
    ) {
      return {
        action: parsed.action,
        state: parsed.state,
        at: typeof parsed.at === 'string' ? parsed.at : '',
        retryAfterSeconds: typeof parsed.retryAfterSeconds === 'number' ? parsed.retryAfterSeconds : null,
        seedId: typeof parsed.seedId === 'string' ? parsed.seedId : null,
        expiresAt: parsed.expiresAt,
        retainUntil: typeof parsed.retainUntil === 'string' ? parsed.retainUntil : null,
      };
    }
  } catch {
    // Fall through: a value that is not JSON is not a record anyone could read.
  }
  return null;
}

/**
 * Leave the record that a lifecycle action is in progress, expiring at the
 * end of the wait the action named plus the grace. Best-effort: a failure to
 * write the record is logged and never fails the reply.
 */
export async function recordLifecycle(
  env: string,
  action: LifecycleAction,
  state: string,
  retryAfterSeconds: number | null,
  seedId?: string | null,
  expiresAtSeconds?: number,
  retainUntil?: string | null,
): Promise<boolean> {
  const at = new Date();
  const expirySeconds = expiresAtSeconds ?? Math.max(retryAfterSeconds ?? 0, 0) + RECORD_GRACE_SECONDS;
  const expiresAt = new Date(at.getTime() + expirySeconds * 1000);
  const value: LifecycleRecord = {
    action,
    state,
    at: at.toISOString(),
    retryAfterSeconds: retryAfterSeconds ?? null,
    seedId: seedId ?? null,
    expiresAt: expiresAt.toISOString(),
    retainUntil: retainUntil ?? null,
  };
  try {
    await ssm.send(
      new PutParameterCommand({
        Name: startStateParam(env),
        Value: JSON.stringify(value),
        Type: 'String',
        Overwrite: true,
      }),
    );
    return true;
  } catch (err) {
    console.log(JSON.stringify({ phase: 'lifecycle-record', environment: env, error: errorName(err) }));
    return false;
  }
}

/**
 * Read the record for an environment, or null when there is none, or the
 * record cannot be read, or its expiry has passed. Writes nothing. A
 * failure to read the record is logged and reported as no record — a state
 * read must not fail over it.
 */
export async function readLifecycleRecord(
  env: string,
  now: Date = new Date(),
): Promise<LifecycleRecord | null> {
  try {
    const out = await ssm.send(new GetParameterCommand({ Name: startStateParam(env) }));
    const record = parseRecord(out.Parameter?.Value);
    if (record === null) {
      return null;
    }
    if (new Date(record.expiresAt).getTime() <= now.getTime()) {
      return null;
    }
    return record;
  } catch (err) {
    console.log(JSON.stringify({ phase: 'lifecycle-record-read', environment: env, error: errorName(err) }));
    return null;
  }
}

/**
 * Clear the record — a lifecycle action finished or was aborted. Best-effort:
 * a failure to delete the record is logged and never fails the reply. A
 * record that is already gone is not an error.
 */
export async function clearLifecycleRecord(env: string): Promise<void> {
  try {
    await ssm.send(new DeleteParameterCommand({ Name: startStateParam(env) }));
  } catch (err) {
    if (errorName(err) !== 'ParameterNotFound') {
      console.log(JSON.stringify({ phase: 'lifecycle-record-clear', environment: env, error: errorName(err) }));
    }
  }
}

/**
 * Whether a start is in progress: the record is fresh and names a start.
 * The lock is the caller's own judgement — the two are combined by the
 * readers, never by this module.
 */
export async function startInProgress(env: string, now?: Date): Promise<boolean> {
  const record = await readLifecycleRecord(env, now);
  return record !== null && record.action === 'start';
}

/** Whether a stop is in progress: the record is fresh and names a stop. */
export async function stopInProgress(env: string, now?: Date): Promise<boolean> {
  const record = await readLifecycleRecord(env, now);
  return record !== null && record.action === 'stop';
}

/**
 * Whether the record parameter exists at all — the wake's abort signal. The
 * loops check presence, not freshness: a stale record cannot false-abort a
 * slow in-flight boot, and a read failure is never an abort.
 */
export async function recordPresent(env: string): Promise<boolean> {
  try {
    const out = await ssm.send(new GetParameterCommand({ Name: startStateParam(env) }));
    return out.Parameter !== undefined;
  } catch (err) {
    if (errorName(err) === 'ParameterNotFound') {
      return false;
    }
    console.log(JSON.stringify({ phase: 'lifecycle-record-check', environment: env, error: errorName(err) }));
    return true;
  }
}
