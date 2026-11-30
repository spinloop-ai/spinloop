import { beforeAll, beforeEach, describe, expect, it, vi } from 'vitest';

// The start record: a per-environment marker that a start is in progress, so
// every client sees the environment as `starting` while the start waits to
// retry. The record is the real one, over an in-memory stand-in for SSM.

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

type RecordStart = (env: string, retryAfterSeconds: number) => Promise<void>;
type RecordFresh = (env: string, now?: Date) => Promise<boolean>;
type ClearStartRecord = (env: string) => Promise<void>;
type StartStateParam = (env: string) => string;

let recordStart: RecordStart;
let recordFresh: RecordFresh;
let clearStartRecord: ClearStartRecord;
let startStateParam: StartStateParam;

beforeAll(async () => {
  const mod = await import('../lambda/shared/start-state');
  recordStart = mod.recordStart;
  recordFresh = mod.recordFresh;
  clearStartRecord = mod.clearStartRecord;
  startStateParam = mod.startStateParam;
});

beforeEach(() => {
  store.clear();
  ssmFailures.clear();
});

describe('recordStart', () => {
  it('writes a record that is fresh for the wait plus the grace', async () => {
    await recordStart('dev', 120);

    const raw = store.get(startStateParam('dev'));
    expect(raw).toBeDefined();
    const record = JSON.parse(raw!);
    expect(record.state).toBe('starting');
    const expiresAt = new Date(record.expiresAt).getTime();
    const now = Date.now();
    // The expiry is the named wait plus the grace: not before the wait ends,
    // and no later than the wait plus the grace.
    expect(expiresAt).toBeGreaterThanOrEqual(now + 120_000);
    expect(expiresAt).toBeLessThanOrEqual(now + 180_000 + 5_000);
  });

  it('overwrites a record a previous reply left behind', async () => {
    await recordStart('dev', 120);
    await recordStart('dev', 60);

    const raw = store.get(startStateParam('dev'));
    expect(raw).toBeDefined();
    const record = JSON.parse(raw!);
    const expiresAt = new Date(record.expiresAt).getTime();
    expect(expiresAt).toBeLessThanOrEqual(Date.now() + 120_000 + 5_000);
  });

  it('does not throw when the write fails', async () => {
    ssmFailures.set('PutParameterCommand', awsError('AccessDenied'));
    await expect(recordStart('dev', 120)).resolves.toBeUndefined();
  });
});

describe('recordFresh', () => {
  it('reports a fresh record as in progress', async () => {
    await recordStart('dev', 120);
    expect(await recordFresh('dev')).toBe(true);
  });

  it('reports an expired record as absent', async () => {
    await recordStart('dev', 0);
    // Force the record to be stale by reading it against a clock far in the future.
    const future = new Date(Date.now() + 3_600_000);
    expect(await recordFresh('dev', future)).toBe(false);
  });

  it('reports a missing record as absent', async () => {
    expect(await recordFresh('dev')).toBe(false);
  });

  it('reports an unreadable record as absent, without failing', async () => {
    ssmFailures.set('GetParameterCommand', awsError('AccessDenied'));
    expect(await recordFresh('dev')).toBe(false);
  });

  it('reports an unparseable record as absent', async () => {
    store.set(startStateParam('dev'), 'not json');
    expect(await recordFresh('dev')).toBe(false);
  });
});

describe('clearStartRecord', () => {
  it('deletes the record', async () => {
    await recordStart('dev', 120);
    await clearStartRecord('dev');
    expect(store.has(startStateParam('dev'))).toBe(false);
  });

  it('does not throw when the record is already gone', async () => {
    await expect(clearStartRecord('dev')).resolves.toBeUndefined();
  });

  it('does not throw when the delete fails', async () => {
    await recordStart('dev', 120);
    ssmFailures.set('DeleteParameterCommand', awsError('AccessDenied'));
    await expect(clearStartRecord('dev')).resolves.toBeUndefined();
  });
});
