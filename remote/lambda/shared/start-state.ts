/**
 * The record a start leaves behind between attempts: a per-environment SSM
 * parameter that says a start is in progress, so every client sees the
 * environment as `starting` while the start waits to retry, not only the
 * client that began it.
 *
 * A start holds the wake lock for the whole poll and releases it in a
 * `finally` before the reply goes out. Between attempts — a capacity wait,
 * a seeding wait — no lock exists, and the state read would report the node
 * as idle. The record is the one thing that can close that window, and it is
 * a marker rather than a lock: it needs no compare-and-set, is overwritten
 * by the next reply, and is cleared on ready.
 *
 * The value records the state, the time it was written, and when it expires.
 * The expiry is the moment the wait it describes ends, plus a grace, so a
 * start that dies before its reply is not reported as in progress for longer
 * than the wait it named — the same shape as the lock's own expiry.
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
 * not claim a start is in progress once the wait it named has elapsed.
 */
const START_RECORD_GRACE_SECONDS = 60;

/** SSM parameter holding an environment's start record. */
export function startStateParam(env: string): string {
  return `/cloud-vm-llm/${env}/start-state`;
}

interface RecordValue {
  state: string;
  at: string;
  expiresAt: string;
}

/** The record a stored value describes, or null when it cannot be read as one. */
function parseRecord(raw: string | undefined): RecordValue | null {
  if (!raw) {
    return null;
  }
  try {
    const parsed = JSON.parse(raw) as Partial<RecordValue>;
    if (typeof parsed.expiresAt === 'string') {
      return { state: typeof parsed.state === 'string' ? parsed.state : 'starting', at: typeof parsed.at === 'string' ? parsed.at : '', expiresAt: parsed.expiresAt };
    }
  } catch {
    // Fall through: a value that is not JSON is not a record anyone could read.
  }
  return null;
}

/**
 * Leave the record that a start is in progress, expiring at the end of the
 * wait the reply named plus the grace. Best-effort: a failure to write the
 * record is logged and never fails the reply.
 */
export async function recordStart(env: string, retryAfterSeconds: number): Promise<void> {
  const at = new Date();
  const expiresAt = new Date(at.getTime() + (Math.max(retryAfterSeconds, 0) + START_RECORD_GRACE_SECONDS) * 1000);
  const value: RecordValue = { state: 'starting', at: at.toISOString(), expiresAt: expiresAt.toISOString() };
  try {
    await ssm.send(
      new PutParameterCommand({
        Name: startStateParam(env),
        Value: JSON.stringify(value),
        Type: 'String',
        Overwrite: true,
      }),
    );
  } catch (err) {
    console.log(JSON.stringify({ phase: 'start-record', environment: env, error: errorName(err) }));
  }
}

/**
 * Whether a start is in progress: the record exists, reads as one, and has
 * not expired. Writes nothing. A failure to read it is logged and reported as
 * no start — a state read must not fail over the record.
 */
export async function recordFresh(env: string, now: Date = new Date()): Promise<boolean> {
  try {
    const out = await ssm.send(new GetParameterCommand({ Name: startStateParam(env) }));
    const record = parseRecord(out.Parameter?.Value);
    if (record === null) {
      return false;
    }
    return new Date(record.expiresAt).getTime() > now.getTime();
  } catch (err) {
    console.log(JSON.stringify({ phase: 'start-record-read', environment: env, error: errorName(err) }));
    return false;
  }
}

/**
 * Clear the record — a start finished or failed without a retryable reply.
 * Best-effort: a failure to delete the record is logged and never fails the
 * reply. A record that is already gone is not an error.
 */
export async function clearStartRecord(env: string): Promise<void> {
  try {
    await ssm.send(new DeleteParameterCommand({ Name: startStateParam(env) }));
  } catch (err) {
    if (errorName(err) !== 'ParameterNotFound') {
      console.log(JSON.stringify({ phase: 'start-record-clear', environment: env, error: errorName(err) }));
    }
  }
}
