import { beforeAll, beforeEach, describe, expect, it, vi } from 'vitest';

// The lifecycle record: a per-environment marker that a start or stop is in
// progress, so every client sees the environment as `starting` or `stopping`
// while the action waits to retry. The record is the real one, over an
// in-memory stand-in for SSM.

const store = new Map<string, string>();
const ssmFailures = new Map<string, Error>();

function awsError(name: string): Error {
  return Object.assign(new Error(name), { name });
}

vi.mock('@aws-sdk/client-ssm', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@aws-sdk/client-ssm')>()),
  SSMClient: class {
    async send(cmd: { constructor: { name: string }; input: { Name: string; Value?: string } }) {
      const kind = cmd.constructor.name;
      const failure = ssmFailures.get(kind);
      if (failure) {
        throw failure;
      }
      const { Name, Value } = cmd.input;
      if (kind === 'PutParameterCommand') {
        store.set(Name, Value as string);
        return {};
      }
      if (kind === 'GetParameterCommand') {
        if (!store.has(Name)) {
          throw awsError('ParameterNotFound');
        }
        return { Parameter: { Value: store.get(Name) } };
      }
      if (kind === 'DeleteParameterCommand') {
        if (!store.has(Name)) {
          throw awsError('ParameterNotFound');
        }
        store.delete(Name);
        return {};
      }
      throw new Error(`unexpected ${kind}`);
    }
  },
}));

type LifecycleAction = 'start' | 'stop';
type RecordLifecycle = (
  env: string,
  action: LifecycleAction,
  state: string,
  retryAfterSeconds: number | null,
  seedId?: string | null,
  expiresAtSeconds?: number,
) => Promise<boolean>;
type ReadRecord = (env: string, now?: Date) => Promise<{ action: string; state: string; retryAfterSeconds: number | null; seedId: string | null; expiresAt: string } | null>;
type RecordPresent = (env: string) => Promise<boolean>;
type ClearRecord = (env: string) => Promise<void>;
type StartStateParam = (env: string) => string;

let recordLifecycle: RecordLifecycle;
let readLifecycleRecord: ReadRecord;
let recordPresent: RecordPresent;
let clearLifecycleRecord: ClearRecord;
let startStateParam: StartStateParam;

beforeAll(async () => {
  const mod = await import('../lambda/shared/start-state');
  recordLifecycle = mod.recordLifecycle;
  readLifecycleRecord = mod.readLifecycleRecord;
  recordPresent = mod.recordPresent;
  clearLifecycleRecord = mod.clearLifecycleRecord;
  startStateParam = mod.startStateParam;
});

beforeEach(() => {
  store.clear();
  ssmFailures.clear();
});

describe('recordLifecycle', () => {
  it('writes a record that is fresh for the wait plus the grace', async () => {
    await recordLifecycle('dev', 'start', 'no-capacity', 120);

    const raw = store.get(startStateParam('dev'));
    expect(raw).toBeDefined();
    const record = JSON.parse(raw!);
    expect(record.action).toBe('start');
    expect(record.state).toBe('no-capacity');
    expect(record.retryAfterSeconds).toBe(120);
    const expiresAt = new Date(record.expiresAt).getTime();
    const now = Date.now();
    // The expiry is the named wait plus the grace: not before the wait ends,
    // and no later than the wait plus the grace.
    expect(expiresAt).toBeGreaterThanOrEqual(now + 120_000);
    expect(expiresAt).toBeLessThanOrEqual(now + 180_000 + 5_000);
  });

  it('carries the seed id when the weights are still seeding', async () => {
    await recordLifecycle('dev', 'start', 'seeding', 60, 'vllm--org-model');

    const record = JSON.parse(store.get(startStateParam('dev'))!);
    expect(record.seedId).toBe('vllm--org-model');
  });

  it('carries the stop action and no retry time', async () => {
    await recordLifecycle('dev', 'stop', 'stopping', null, null, 120);

    const record = JSON.parse(store.get(startStateParam('dev'))!);
    expect(record.action).toBe('stop');
    expect(record.state).toBe('stopping');
    expect(record.retryAfterSeconds).toBeNull();
    expect(record.seedId).toBeNull();
  });

  it('uses the explicit expiry when the caller names one', async () => {
    // The expiry is computed from the call's own clock, so the bound is
    // asserted against the clock read before the call, not after it.
    const now = Date.now();
    await recordLifecycle('dev', 'stop', 'stopping', null, null, 120);

    const record = JSON.parse(store.get(startStateParam('dev'))!);
    const expiresAt = new Date(record.expiresAt).getTime();
    expect(expiresAt).toBeGreaterThanOrEqual(now + 120_000);
    expect(expiresAt).toBeLessThanOrEqual(now + 120_000 + 5_000);
  });

  it('overwrites a record a previous reply left behind', async () => {
    await recordLifecycle('dev', 'start', 'no-capacity', 120);
    await recordLifecycle('dev', 'start', 'seeding', 60, 'seed-x');

    const record = JSON.parse(store.get(startStateParam('dev'))!);
    expect(record.state).toBe('seeding');
    expect(record.retryAfterSeconds).toBe(60);
  });

  it('reports a write failure and does not throw', async () => {
    ssmFailures.set('PutParameterCommand', awsError('AccessDenied'));
    await expect(recordLifecycle('dev', 'start', 'starting', 120)).resolves.toBe(false);
  });
});

describe('readLifecycleRecord', () => {
  it('reports a fresh record as in progress', async () => {
    await recordLifecycle('dev', 'start', 'no-capacity', 120);
    const record = await readLifecycleRecord('dev');
    expect(record?.action).toBe('start');
    expect(record?.state).toBe('no-capacity');
  });

  it('reports an expired record as absent', async () => {
    await recordLifecycle('dev', 'start', 'no-capacity', 0);
    const future = new Date(Date.now() + 3_600_000);
    expect(await readLifecycleRecord('dev', future)).toBeNull();
  });

  it('reports a missing record as absent', async () => {
    expect(await readLifecycleRecord('dev')).toBeNull();
  });

  it('reports an unreadable record as absent, without failing', async () => {
    ssmFailures.set('GetParameterCommand', awsError('AccessDenied'));
    expect(await readLifecycleRecord('dev')).toBeNull();
  });

  it('reports an unparseable record as absent', async () => {
    store.set(startStateParam('dev'), 'not json');
    expect(await readLifecycleRecord('dev')).toBeNull();
  });

  it('reports a record that names an unknown action as absent', async () => {
    store.set(startStateParam('dev'), JSON.stringify({ action: 'delete', state: 'starting', expiresAt: new Date(Date.now() + 60_000).toISOString() }));
    expect(await readLifecycleRecord('dev')).toBeNull();
  });
});

describe('recordPresent', () => {
  it('reports a written record as present', async () => {
    await recordLifecycle('dev', 'start', 'starting', null);
    expect(await recordPresent('dev')).toBe(true);
  });

  it('reports an expired record as present — the loops never false-abort a slow boot', async () => {
    await recordLifecycle('dev', 'start', 'starting', 0);
    expect(await recordPresent('dev')).toBe(true);
  });

  it('reports a missing record as absent', async () => {
    expect(await recordPresent('dev')).toBe(false);
  });

  it('reports a read failure as present — never an abort', async () => {
    ssmFailures.set('GetParameterCommand', awsError('ThrottlingException'));
    expect(await recordPresent('dev')).toBe(true);
  });
});

describe('clearLifecycleRecord', () => {
  it('deletes the record', async () => {
    await recordLifecycle('dev', 'start', 'starting', 120);
    await clearLifecycleRecord('dev');
    expect(store.has(startStateParam('dev'))).toBe(false);
  });

  it('does not throw when the record is already gone', async () => {
    await expect(clearLifecycleRecord('dev')).resolves.toBeUndefined();
  });

  it('does not throw when the delete fails', async () => {
    await recordLifecycle('dev', 'start', 'starting', 120);
    ssmFailures.set('DeleteParameterCommand', awsError('AccessDenied'));
    await expect(clearLifecycleRecord('dev')).resolves.toBeUndefined();
  });
});
