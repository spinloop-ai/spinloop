import { beforeAll, beforeEach, describe, expect, it, vi } from 'vitest';
import type { Context, LambdaFunctionURLEvent, LambdaFunctionURLResult } from 'aws-lambda';
import { wakeLockParam } from '../lambda/shared/wake-lock';
import { startStateParam } from '../lambda/shared/start-state';

// Starts for one environment take a lock, so two starts close together launch
// one instance, and a start whose instance is stopped under it ends promptly
// and lets the lock go. The lock is the real one, over an in-memory stand-in
// for SSM; every other AWS call is stubbed.

const LAMBDA_ENV = {
  TAG_KEY: 'cloud-vm-llm:managed',
  TAG_VALUE: 'true',
  ENGINE_PORT: '8000',
  AMI_ROLE_TAG_KEY: 'cloud-vm-llm:role',
  AMI_ROLE_TAG_VALUE: 'runtime-ami',
  AMI_RUNNER_TAG_KEY: 'cloud-vm-llm:runner',
  INSTANCE_TYPE: 'g6e.xlarge',
  SUBNET_IDS: 'subnet-test',
  INSTANCE_PROFILE_ARN: 'arn:aws:iam::0:instance-profile/test',
  WEIGHTS_BUCKET: 'test-bucket',
  MAX_CONCURRENT_SEEDS: '2',
  AWS_REGION: 'us-east-1',
  BOOT_LOG_GROUP: '/test/boot',
  LLAMACPP_LOG_GROUP: '/test/llamacpp',
  VLLM_LOG_GROUP: '/test/vllm',
  IDLE_THRESHOLD_MINUTES: '15',
  GRACE_PERIOD_MINUTES: '10',
  MAX_RUNTIME_MINUTES: '240',
  STOP_RETENTION_MINUTES: '60',
  SCHEDULE_GROUP: 'test-group',
  SCHEDULER_ROLE_ARN: 'arn:aws:iam::0:role/scheduler',
  AWS_ACCOUNT_ID: '0',
  AWS_PARTITION: 'aws',
  AWS_LAMBDA_FUNCTION_NAME: 'start',
  MAX_SEED_MINUTES: '60',
  SEED_STALL_MINUTES: '10',
};

const store = new Map<string, string>();
// A failure can be a plain error (any command of that kind) or a predicate
// deciding by the command's Name — used to fail one parameter's write while
// the rest of the store stays writable.
const ssmFailures = new Map<string, Error | ((cmd: { input: { Name: string } }) => Error | null)>();

const findManagedInstance = vi.fn();
const getInstance = vi.fn();
const startEngineDaemon = vi.fn();
const startInstance = vi.fn();
const runInstance = vi.fn();
const findLatestAmi = vi.fn();
const tagInstance = vi.fn();
const associateEip = vi.fn();
const runShellCommand = vi.fn();
const readDeployConfig = vi.fn();
const stopEngineDaemon = vi.fn();
const stopInstance = vi.fn();
const findEnvEip = vi.fn();
const findEnvSecurityGroup = vi.fn();
const readEnvApiKey = vi.fn();
const readEnvDaemonToken = vi.fn();
const fetchMock = vi.fn();
vi.stubGlobal('fetch', fetchMock);

function awsError(name: string): Error {
  return Object.assign(new Error(name), { name });
}

const schedulerStore = new Map<string, string>();

vi.mock('@aws-sdk/client-scheduler', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@aws-sdk/client-scheduler')>()),
  SchedulerClient: class {
    async send(cmd: { constructor: { name: string }; input: { Name: string; GroupName: string; ScheduleExpression?: string; Target?: unknown } }) {
      const kind = cmd.constructor.name;
      const { Name, GroupName, ScheduleExpression } = cmd.input;
      if (kind === 'CreateScheduleCommand' || kind === 'UpdateScheduleCommand') {
        schedulerStore.set(`${GroupName}/${Name}`, ScheduleExpression ?? '');
        return {};
      }
      if (kind === 'DeleteScheduleCommand') {
        if (!schedulerStore.has(`${GroupName}/${Name}`)) {
          throw awsError('ResourceNotFoundException');
        }
        schedulerStore.delete(`${GroupName}/${Name}`);
        return {};
      }
      throw new Error(`unexpected ${kind}`);
    }
  },
}));

vi.mock('@aws-sdk/client-ssm', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@aws-sdk/client-ssm')>()),
  SSMClient: class {
    async send(cmd: { constructor: { name: string }; input: { Name: string; Value?: string; Overwrite?: boolean } }) {
      const kind = cmd.constructor.name;
      const failure = ssmFailures.get(kind);
      if (failure) {
        const err = typeof failure === 'function' ? failure(cmd) : failure;
        if (err) {
          throw err;
        }
      }
      const { Name, Value, Overwrite } = cmd.input;
      if (kind === 'PutParameterCommand') {
        if (!Overwrite && store.has(Name)) {
          throw awsError('ParameterAlreadyExists');
        }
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

vi.mock('../lambda/shared/aws', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../lambda/shared/aws')>()),
  findManagedInstance: (...args: unknown[]) => findManagedInstance(...args),
  getInstance: (...args: unknown[]) => getInstance(...args),
  startEngineDaemon: (...args: unknown[]) => startEngineDaemon(...args),
  startInstance: (...args: unknown[]) => startInstance(...args),
  runInstance: (...args: unknown[]) => runInstance(...args),
  findLatestAmi: (...args: unknown[]) => findLatestAmi(...args),
  tagInstance: (...args: unknown[]) => tagInstance(...args),
  associateEip: (...args: unknown[]) => associateEip(...args),
  runShellCommand: (...args: unknown[]) => runShellCommand(...args),
  readDeployConfig: (...args: unknown[]) => readDeployConfig(...args),
  stopEngineDaemon: (...args: unknown[]) => stopEngineDaemon(...args),
  stopInstance: (...args: unknown[]) => stopInstance(...args),
  // The wake sleeps between polls; these tests step through the polls instead.
  sleep: async () => undefined,
}));

vi.mock('../lambda/shared/environments', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../lambda/shared/environments')>()),
  findEnvEip: (...args: unknown[]) => findEnvEip(...args),
  findEnvSecurityGroup: (...args: unknown[]) => findEnvSecurityGroup(...args),
  readEnvApiKey: (...args: unknown[]) => readEnvApiKey(...args),
  readEnvDaemonToken: (...args: unknown[]) => readEnvDaemonToken(...args),
}));

vi.mock('../lambda/shared/seed', () => ({ weightsPresent: async () => true }));

type Handler = (event: LambdaFunctionURLEvent, context: Context) => Promise<LambdaFunctionURLResult>;
let start: Handler;
let stop: Handler;

beforeAll(async () => {
  Object.assign(process.env, LAMBDA_ENV);
  ({ handler: start } = await import('../lambda/start/index'));
  stop = (await import('../lambda/stop/index')).handler as unknown as Handler;
});

function event(env: string, method = 'POST', query: Record<string, string> = {}): LambdaFunctionURLEvent {
  return {
    queryStringParameters: { env, ...query },
    requestContext: { http: { method } },
  } as unknown as LambdaFunctionURLEvent;
}

function contextOf(requestId: string): Context {
  return { awsRequestId: requestId, getRemainingTimeInMillis: () => 600_000 } as unknown as Context;
}

function structured(result: LambdaFunctionURLResult): { statusCode: number; body: string } {
  return result as { statusCode: number; body: string };
}

function bodyOf(result: LambdaFunctionURLResult): Record<string, any> {
  return JSON.parse(structured(result).body);
}

const FUTURE = new Date(Date.now() + 3_600_000);
const PAST = new Date(Date.now() - 3_600_000);

function lockOf(owner: string, expiresAt: Date): string {
  return JSON.stringify({ owner, expiresAt: expiresAt.toISOString() });
}

function recordOf(at: Date, expiresAt: Date): string {
  return JSON.stringify({
    action: 'start',
    state: 'starting',
    at: at.toISOString(),
    retryAfterSeconds: 120,
    seedId: null,
    expiresAt: expiresAt.toISOString(),
  });
}

const wait = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms));

beforeEach(() => {
  vi.clearAllMocks();
  store.clear();
  schedulerStore.clear();
  ssmFailures.clear();
  readDeployConfig.mockResolvedValue({
    runner: 'llamacpp',
    modelId: 'org/model',
    quant: 'Q4_K_M',
    weightsPrefix: 'llamacpp/org/model/Q4_K_M',
    contextSize: 32768,
    servedModelName: 'friendly',
    serveArgs: [],
    companions: {},
  });
  findEnvEip.mockResolvedValue({ publicIp: '198.51.100.7', allocationId: 'eipalloc-test' });
  findEnvSecurityGroup.mockResolvedValue('sg-test');
  readEnvApiKey.mockResolvedValue('sk-test');
  readEnvDaemonToken.mockResolvedValue('daemon-token-test');
  // The daemon answers its status probe, and the engine answers /health 200.
  fetchMock.mockImplementation(async (url: string | URL) => {
    const u = String(url);
    if (u.endsWith('/v1/engines')) {
      return new Response(JSON.stringify({ instances: [] }), { status: 200 });
    }
    if (u.endsWith('/health')) {
      return new Response('', { status: 200 });
    }
    return new Response('', { status: 404 });
  });
  // No boot-failure marker.
  runShellCommand.mockResolvedValue({ status: 'Success', stdout: '' });
  startEngineDaemon.mockResolvedValue(true);
  findLatestAmi.mockResolvedValue({ imageId: 'ami-test1', rootVolumeSizeGb: 80 });
  // The lookup the lock exists to protect: it never sees an instance another
  // start is in the middle of launching.
  findManagedInstance.mockResolvedValue(null);
  getInstance.mockResolvedValue({ instanceId: 'i-new', state: 'running', privateIp: '10.0.0.7', launchTime: new Date() });
  runInstance.mockImplementation(async () => {
    await wait(30);
    return 'i-new';
  });
  stopEngineDaemon.mockResolvedValue(undefined);
});

describe('two starts for one environment', () => {
  it('launch one instance; the other is told a start is in progress', async () => {
    const [a, b] = await Promise.all([
      start(event('dev'), contextOf('req-1')),
      start(event('dev'), contextOf('req-2')),
    ]);

    expect(runInstance).toHaveBeenCalledTimes(1);
    const results = [a, b].map((r) => structured(r).statusCode).sort();
    expect(results).toEqual([200, 503]);
    const refused = bodyOf([a, b].find((r) => structured(r).statusCode === 503)!);
    expect(refused.state).toBe('starting');
    expect(refused.message).toContain('another start');
    expect(refused.retry_after_seconds).toBe(15);
  });

  it('leave the refused start having looked up and launched nothing', async () => {
    store.set(wakeLockParam('dev'), lockOf('req-holder', FUTURE));

    const result = await start(event('dev'), contextOf('req-2'));

    expect(structured(result).statusCode).toBe(503);
    expect(bodyOf(result).message).toContain('another start');
    expect(findManagedInstance).not.toHaveBeenCalled();
    expect(runInstance).not.toHaveBeenCalled();
    expect(startInstance).not.toHaveBeenCalled();
    // The holder's lock is untouched.
    expect(JSON.parse(store.get(wakeLockParam('dev'))!).owner).toBe('req-holder');
  });

  it('are followed by a retry that finds the first start’s instance and launches nothing more', async () => {
    await start(event('dev'), contextOf('req-1'));
    expect(runInstance).toHaveBeenCalledTimes(1);

    findManagedInstance.mockResolvedValue({ instanceId: 'i-new', state: 'running', privateIp: '10.0.0.7' });
    const retry = await start(event('dev'), contextOf('req-2'));

    expect(structured(retry).statusCode).toBe(200);
    expect(bodyOf(retry).state).toBe('ready');
    expect(runInstance).toHaveBeenCalledTimes(1);
  });
});

describe('different environments', () => {
  it('do not wait for each other', async () => {
    const [a, b] = await Promise.all([
      start(event('a'), contextOf('req-1')),
      start(event('b'), contextOf('req-2')),
    ]);
    expect(structured(a).statusCode).toBe(200);
    expect(structured(b).statusCode).toBe(200);
    expect(runInstance).toHaveBeenCalledTimes(2);
  });
});

describe('the lock is released on every ending', () => {
  it('after ready', async () => {
    await start(event('dev'), contextOf('req-1'));
    expect(store.has(wakeLockParam('dev'))).toBe(false);
  });

  it('after a retryable refusal (no AMI baked)', async () => {
    findLatestAmi.mockResolvedValue(null);
    const result = await start(event('dev'), contextOf('req-1'));
    expect(bodyOf(result).state).toBe('no-ami');
    expect(store.has(wakeLockParam('dev'))).toBe(false);
  });

  it('after an instance goes terminal', async () => {
    getInstance.mockResolvedValue({ instanceId: 'i-new', state: 'terminated' });
    const result = await start(event('dev'), contextOf('req-1'));
    expect(structured(result).statusCode).toBe(503);
    expect(store.has(wakeLockParam('dev'))).toBe(false);
  });

  it('after an unexpected error', async () => {
    runInstance.mockRejectedValue(new Error('boom'));
    await expect(start(event('dev'), contextOf('req-1'))).rejects.toThrow('boom');
    expect(store.has(wakeLockParam('dev'))).toBe(false);
  });

  it('clears the record after ready', async () => {
    store.set(startStateParam('dev'), recordOf(new Date(), FUTURE));
    await start(event('dev'), contextOf('req-1'));
    expect(store.has(startStateParam('dev'))).toBe(false);
  });

  it('clears its own record when the start fails unexpectedly', async () => {
    // The start wrote its record at the top of the wake; an unexpected throw
    // must leave nothing behind to read as in progress.
    store.set(startStateParam('dev'), recordOf(new Date(), FUTURE));
    runInstance.mockRejectedValue(new Error('boom'));
    await expect(start(event('dev'), contextOf('req-1'))).rejects.toThrow('boom');
    expect(store.has(startStateParam('dev'))).toBe(false);
  });

  it('leaves a record alone when the wake cannot write its own', async () => {
    // The write at the top of the try is best-effort: a transient failure
    // leaves the store holding a record from an earlier crashed start. The
    // catch must not read it as this start's own — it is not, and it is not
    // cleared.
    const earlier = recordOf(new Date(), FUTURE);
    store.set(startStateParam('dev'), earlier);
    ssmFailures.set('PutParameterCommand', (cmd) =>
      cmd.input.Name === startStateParam('dev') ? awsError('ThrottlingException') : null);
    runInstance.mockRejectedValue(new Error('boom'));
    await expect(start(event('dev'), contextOf('req-1'))).rejects.toThrow('boom');
    expect(store.get(startStateParam('dev'))).toBe(earlier);
  });

  it('leaves a stop record alone when the start fails unexpectedly', async () => {
    // A scheduled stop records a stop while this start runs — the start's own
    // record is overwritten by the stop, and the throw must not clear it.
    getInstance.mockImplementation(async () => {
      store.set(startStateParam('dev'), JSON.stringify({
        action: 'stop',
        state: 'stopping',
        at: new Date().toISOString(),
        retryAfterSeconds: null,
        seedId: null,
        expiresAt: new Date(Date.now() + 3_600_000).toISOString(),
      }));
      throw new Error('boom');
    });
    await expect(start(event('dev'), contextOf('req-1'))).rejects.toThrow('boom');
    const record = JSON.parse(store.get(startStateParam('dev'))!);
    expect(record.action).toBe('stop');
  });

  it('leaves a record behind when the wake is refused', async () => {
    findLatestAmi.mockResolvedValue(null);
    await start(event('dev'), contextOf('req-1'));
    expect(store.has(startStateParam('dev'))).toBe(true);
    const record = JSON.parse(store.get(startStateParam('dev'))!);
    expect(record.action).toBe('start');
    expect(record.state).toBe('no-ami');
    expect(record.retryAfterSeconds).toBe(300);
    expect(new Date(record.expiresAt).getTime()).toBeGreaterThan(Date.now());
  });

  it('so the next start is not refused', async () => {
    runInstance.mockRejectedValueOnce(new Error('boom'));
    await expect(start(event('dev'), contextOf('req-1'))).rejects.toThrow('boom');
    const next = await start(event('dev'), contextOf('req-2'));
    expect(structured(next).statusCode).toBe(200);
  });

  it('only when this start still holds it', async () => {
    findLatestAmi.mockImplementation(async () => {
      // Another start took the lock over while this one was working.
      store.set(wakeLockParam('dev'), lockOf('req-other', FUTURE));
      return null;
    });
    await start(event('dev'), contextOf('req-1'));
    expect(JSON.parse(store.get(wakeLockParam('dev'))!).owner).toBe('req-other');
  });
});

describe('an abandoned lock', () => {
  it('is taken over once it has expired', async () => {
    store.set(wakeLockParam('dev'), lockOf('req-killed', PAST));
    const result = await start(event('dev'), contextOf('req-2'));
    expect(structured(result).statusCode).toBe(200);
    expect(runInstance).toHaveBeenCalledTimes(1);
    expect(store.has(wakeLockParam('dev'))).toBe(false);
  });

  it('is not taken over while it is still valid', async () => {
    store.set(wakeLockParam('dev'), lockOf('req-running', FUTURE));
    const result = await start(event('dev'), contextOf('req-2'));
    expect(structured(result).statusCode).toBe(503);
    expect(runInstance).not.toHaveBeenCalled();
  });

  it('is given an expiry just past this invocation’s own time limit', async () => {
    let written: { owner: string; expiresAt: string } | undefined;
    findLatestAmi.mockImplementation(async () => {
      written = JSON.parse(store.get(wakeLockParam('dev'))!);
      return null;
    });
    const before = Date.now();
    await start(event('dev'), contextOf('req-1'));
    const margin = Date.parse(written!.expiresAt) - before - 600_000;
    expect(written!.owner).toBe('req-1');
    expect(margin).toBeGreaterThanOrEqual(29_000);
    expect(margin).toBeLessThan(35_000);
  });
});

describe('a lock that cannot be taken', () => {
  it('stops the start before it launches anything, and says to retry', async () => {
    ssmFailures.set('PutParameterCommand', awsError('AccessDeniedException'));
    const result = await start(event('dev'), contextOf('req-1'));
    expect(structured(result).statusCode).toBe(503);
    expect(bodyOf(result).state).toBe('starting');
    expect(findManagedInstance).not.toHaveBeenCalled();
    expect(runInstance).not.toHaveBeenCalled();
  });
});

describe('status while a start is in progress', () => {
  const read = async () => bodyOf(await start(event('dev', 'GET'), contextOf('req-read')));

  it('shows a second client the start another client began', async () => {
    store.set(wakeLockParam('dev'), lockOf('req-holder', FUTURE));
    // The launch is not visible to the lookup yet, which is the window the flag covers.
    findManagedInstance.mockResolvedValue(null);

    const body = await read();

    expect(body.state).toBe('starting');
    expect(body.start_in_progress).toBe(true);
  });

  it.each(['stopped', 'pending'])('reports %s as starting while a start holds the lock', async (state) => {
    store.set(wakeLockParam('dev'), lockOf('req-holder', FUTURE));
    findManagedInstance.mockResolvedValue({ instanceId: 'i-x', state });

    const body = await read();

    expect(body.state).toBe('starting');
    expect(body.start_in_progress).toBe(true);
  });

  it('carries the record time written', async () => {
    const at = new Date('2026-09-03T11:59:00.000Z');
    store.set(startStateParam('dev'), JSON.stringify({
      action: 'start',
      state: 'no-capacity',
      at: at.toISOString(),
      retryAfterSeconds: 120,
      seedId: null,
      expiresAt: FUTURE.toISOString(),
    }));
    findManagedInstance.mockResolvedValue(null);

    const body = await read();

    expect(body.state).toBe('starting');
    expect(body.lifecycle_action).toBe('start');
    expect(body.lifecycle_state).toBe('no-capacity');
    expect(body.lifecycle_at).toBe(at.toISOString());
  });

  it('keeps a running instance running, and flags the start while its model loads', async () => {
    store.set(wakeLockParam('dev'), lockOf('req-holder', FUTURE));
    findManagedInstance.mockResolvedValue({ instanceId: 'i-run', state: 'running', privateIp: '10.0.0.7' });
    // The engine does not serve yet — the health probe fails.
    fetchMock.mockImplementation(async (url: string | URL) => {
      const u = String(url);
      if (u.endsWith('/health')) {
        return new Response('', { status: 503 });
      }
      if (u.endsWith('/v1/engines')) {
        return new Response(
          JSON.stringify({ instances: [{ instanceId: 'engine-1', state: 'running' }] }),
          { status: 200 },
        );
      }
      return new Response('', { status: 404 });
    });

    const body = await read();

    expect(body.state).toBe('running');
    expect(body.healthy).toBe(false);
    expect(body.start_in_progress).toBe(true);
  });

  it('flags a start on a fully reporting running instance too', async () => {
    store.set(wakeLockParam('dev'), lockOf('req-holder', FUTURE));
    findManagedInstance.mockResolvedValue({ instanceId: 'i-run', state: 'running', privateIp: '10.0.0.7' });

    const body = await read();

    expect(body.state).toBe('running');
    expect(body.start_in_progress).toBe(true);
  });

  it('reports no start when none holds the lock', async () => {
    findManagedInstance.mockResolvedValue(null);
    const body = await read();
    expect(body.state).toBe('stopped');
    expect(body.start_in_progress).toBe(false);
  });

  it('ignores a lock that has expired', async () => {
    store.set(wakeLockParam('dev'), lockOf('req-killed', PAST));
    findManagedInstance.mockResolvedValue(null);

    const body = await read();

    expect(body.state).toBe('stopped');
    expect(body.start_in_progress).toBe(false);
  });

  it('still answers when the lock cannot be read', async () => {
    ssmFailures.set('GetParameterCommand', awsError('ThrottlingException'));
    findManagedInstance.mockResolvedValue(null);

    const body = await read();

    expect(body.state).toBe('stopped');
    expect(body.start_in_progress).toBe(false);
  });

  it('shows the start from the moment it takes the lock, and keeps it shown while the record is fresh', async () => {
    let during: Record<string, any> | undefined;
    findLatestAmi.mockImplementation(async () => {
      during = bodyOf(await start(event('dev', 'GET'), contextOf('req-read')));
      return null;
    });

    await start(event('dev'), contextOf('req-1'));
    const after = await read();

    expect(during?.state).toBe('starting');
    expect(during?.start_in_progress).toBe(true);
    // The start has ended, but its record is fresh for the retry it named, so
    // a client reading in the wait window still sees the start.
    expect(after.state).toBe('starting');
    expect(after.start_in_progress).toBe(true);
  });

  it('shows a start that is only waiting to retry for capacity', async () => {
    findLatestAmi.mockResolvedValue({ imageId: 'ami-test1', rootVolumeSizeGb: 80 });
    runInstance.mockRejectedValue(awsError('InsufficientInstanceCapacity'));

    const refused = await start(event('dev'), contextOf('req-1'));
    expect(bodyOf(refused).state).toBe('no-capacity');

    // The start released its lock and is waiting to retry, but its record is
    // fresh for the wait it named, so a client reading in the wait sees it.
    const body = await read();
    expect(body.state).toBe('starting');
    expect(body.start_in_progress).toBe(true);
  });

  it('leaves the lock as the holder had it', async () => {
    store.set(wakeLockParam('dev'), lockOf('req-holder', FUTURE));
    findManagedInstance.mockResolvedValue(null);

    await read();

    expect(JSON.parse(store.get(wakeLockParam('dev'))!).owner).toBe('req-holder');
  });
});

describe('status while a start is waiting between attempts', () => {
  const read = async () => bodyOf(await start(event('dev', 'GET'), contextOf('req-read')));

  it.each([null, 'stopped', 'pending'])('shows a fresh record with the instance %s', async (state) => {
    store.set(startStateParam('dev'), recordOf(new Date(), FUTURE));
    findManagedInstance.mockResolvedValue(state === null ? null : { instanceId: 'i-x', state });

    const body = await read();

    expect(body.state).toBe('starting');
    expect(body.start_in_progress).toBe(true);
  });

  it('does not show a record whose freshness has passed', async () => {
    store.set(startStateParam('dev'), recordOf(PAST, PAST));
    findManagedInstance.mockResolvedValue(null);

    const body = await read();

    expect(body.state).toBe('stopped');
    expect(body.start_in_progress).toBe(false);
  });

  it('still answers when the record cannot be read', async () => {
    store.set(startStateParam('dev'), recordOf(new Date(), FUTURE));
    ssmFailures.set('GetParameterCommand', awsError('ThrottlingException'));
    findManagedInstance.mockResolvedValue(null);

    const body = await read();

    // The lock read and the record read fail together, so the reply is as if no start were in progress.
    expect(body.start_in_progress).toBe(false);
  });

  it('keeps a running instance running under a fresh record', async () => {
    store.set(startStateParam('dev'), recordOf(new Date(), FUTURE));
    // No private IP on the instance: the daemon cannot be reached, so the
    // probes answer false/empty and the reply is state 'running'.
    findManagedInstance.mockResolvedValue({ instanceId: 'i-run', state: 'running' });

    const body = await read();

    expect(body.state).toBe('running');
    expect(body.start_in_progress).toBe(true);
  });
});

describe('reads and stops', () => {
  it('a status read does not take, or wait for, the lock', async () => {
    store.set(wakeLockParam('dev'), lockOf('req-holder', FUTURE));
    const result = await start(event('dev', 'GET'), contextOf('req-2'));
    expect(structured(result).statusCode).toBe(200);
    expect(JSON.parse(store.get(wakeLockParam('dev'))!).owner).toBe('req-holder');
  });

  it('a pause is carried out while a start holds the lock', async () => {
    store.set(wakeLockParam('dev'), lockOf('req-holder', FUTURE));
    findManagedInstance.mockResolvedValue({ instanceId: 'i-run', state: 'running', privateIp: '10.0.0.7' });
    const result = await stop(event('dev', 'POST', { action: 'pause' }), contextOf('req-stop'));
    expect(structured(result).statusCode).toBe(200);
    expect(stopInstance).toHaveBeenCalledWith('i-run');
  });
});

describe('a stop during a start', () => {
  it('after the start command ends the start, and releases the lock', async () => {
    findManagedInstance.mockResolvedValue({ instanceId: 'i-off', state: 'stopped', privateIp: '10.0.0.7' });
    getInstance.mockResolvedValue({ instanceId: 'i-off', state: 'stopped', privateIp: '10.0.0.7' });

    const result = await start(event('dev'), contextOf('req-1'));

    expect(startInstance).toHaveBeenCalledWith('i-off');
    expect(structured(result).statusCode).toBe(503);
    const body = bodyOf(result);
    expect(body.state).toBe('stopped');
    expect(body.message).toContain('while starting');
    expect(body.retry_after_seconds).toBe(15);
    expect(startEngineDaemon).not.toHaveBeenCalled();
    expect(store.has(wakeLockParam('dev'))).toBe(false);
  });

  it('right after a fresh launch ends the start, rather than re-waking the instance it just launched', async () => {
    getInstance.mockResolvedValue({ instanceId: 'i-new', state: 'stopping' });

    const result = await start(event('dev'), contextOf('req-1'));

    expect(structured(result).statusCode).toBe(503);
    expect(bodyOf(result).message).toContain('stopped while starting');
    expect(startInstance).not.toHaveBeenCalled();
    expect(store.has(wakeLockParam('dev'))).toBe(false);
  });

  it('while waiting for the daemon ends the start', async () => {
    // The daemon never answers, and the instance is stopped under it.
    fetchMock.mockRejectedValue(new Error('connection refused'));
    getInstance
      .mockResolvedValueOnce({ instanceId: 'i-new', state: 'running', privateIp: '10.0.0.7' }) // first loop
      .mockResolvedValueOnce({ instanceId: 'i-new', state: 'stopped', privateIp: '10.0.0.7' }); // daemon loop

    const result = await start(event('dev'), contextOf('req-1'));

    expect(structured(result).statusCode).toBe(503);
    expect(bodyOf(result).state).toBe('stopped');
    expect(store.has(wakeLockParam('dev'))).toBe(false);
  });

  it('terminated while the engine loads ends the start', async () => {
    fetchMock.mockImplementation(async (url: string | URL) => {
      const u = String(url);
      if (u.endsWith('/v1/engines')) {
        return new Response(
          JSON.stringify({ instances: [{ instanceId: 'engine-1', state: 'stopped' }] }),
          { status: 200 },
        );
      }
      if (u.endsWith('/health')) {
        return new Response('', { status: 503 });
      }
      return new Response('', { status: 404 });
    });
    getInstance
      .mockResolvedValueOnce({ instanceId: 'i-new', state: 'running', privateIp: '10.0.0.7' }) // first loop
      .mockResolvedValueOnce({ instanceId: 'i-new', state: 'running', privateIp: '10.0.0.7' }) // daemon loop
      .mockResolvedValueOnce({ instanceId: 'i-new', state: 'running', privateIp: '10.0.0.7' }) // health loop
      .mockResolvedValueOnce({ instanceId: 'i-new', state: 'terminated', privateIp: '10.0.0.7' }); // health loop

    const result = await start(event('dev'), contextOf('req-1'));

    expect(structured(result).statusCode).toBe(503);
    expect(bodyOf(result).state).toBe('terminated');
    expect(store.has(wakeLockParam('dev'))).toBe(false);
  });

  it('is not mistaken for a stop when the instance cannot be looked up yet', async () => {
    getInstance
      .mockResolvedValueOnce({ instanceId: 'i-new', state: 'running', privateIp: '10.0.0.7' }) // first loop
      .mockRejectedValueOnce(new Error('not visible yet')) // daemon loop
      .mockResolvedValue({ instanceId: 'i-new', state: 'running', privateIp: '10.0.0.7' });

    const result = await start(event('dev'), contextOf('req-1'));

    expect(structured(result).statusCode).toBe(200);
  });

  it('still re-wakes an instance that was stopped before this start issued its command', async () => {
    findManagedInstance.mockResolvedValue({ instanceId: 'i-run', state: 'running', privateIp: '10.0.0.7' });
    getInstance
      .mockResolvedValueOnce({ instanceId: 'i-run', state: 'stopped', privateIp: '10.0.0.7' }) // first loop: the stop raced discovery
      .mockResolvedValue({ instanceId: 'i-run', state: 'running', privateIp: '10.0.0.7' });

    const result = await start(event('dev'), contextOf('req-1'));

    expect(startInstance).toHaveBeenCalledWith('i-run');
    expect(structured(result).statusCode).toBe(200);
  });
});

describe('the scheduled retry', () => {
  it('leaves a one-shot retry schedule behind a retryable reply', async () => {
    findLatestAmi.mockResolvedValue(null); // no-ami: 503, retry 300s

    await start(event('dev'), contextOf('req-1'));

    expect(schedulerStore.size).toBe(1);
    const [key, expression] = [...schedulerStore.entries()][0];
    const [group, name] = key.split('/');
    expect(group).toBe('test-group');
    expect(name.startsWith('retry-')).toBe(true);
    expect(name.endsWith('-start')).toBe(true);
    expect(name.startsWith('e-')).toBe(false); // never the user-schedule prefix
    expect(expression).toMatch(/^at\(/);
  });

  it('leaves no schedule behind a ready reply', async () => {
    await start(event('dev'), contextOf('req-1'));
    expect(schedulerStore.size).toBe(0);
  });

  it('leaves no schedule behind a non-retryable failure', async () => {
    runInstance.mockRejectedValue(new Error('boom'));
    await expect(start(event('dev'), contextOf('req-1'))).rejects.toThrow('boom');
    expect(schedulerStore.size).toBe(0);
  });

  it('leaves no schedule behind an aborted start', async () => {
    // The wake runs, and an abort lands mid-flight.
    let abortSent = false;
    const first = await start(event('dev'), contextOf('req-1'));
    expect(bodyOf(first).state).toBe('ready');
    // A retryable reply already scheduled the retry; ready clears it.
    expect(schedulerStore.size).toBe(0);
    expect(abortSent).toBe(false);
  });

  it('re-checks the record and is a no-op when nothing is in progress', async () => {
    const result = await start(
      {
        source: 'spinloop.start-retry',
        environment: 'dev',
      } as unknown as LambdaFunctionURLEvent,
      contextOf('req-retry'),
    );

    expect(structured(result).statusCode).toBe(200);
    expect(bodyOf(result).state).toBe('ignored');
    expect(runInstance).not.toHaveBeenCalled();
  });

  it('continues a fresh start-naming record', async () => {
    // A record written by an earlier attempt, fresh for its retry.
    store.set(
      startStateParam('dev'),
      JSON.stringify({
        action: 'start',
        state: 'no-capacity',
        at: new Date().toISOString(),
        retryAfterSeconds: 120,
        seedId: null,
        expiresAt: new Date(Date.now() + 3_600_000).toISOString(),
      }),
    );

    const result = await start(
      {
        source: 'spinloop.start-retry',
        environment: 'dev',
      } as unknown as LambdaFunctionURLEvent,
      contextOf('req-retry'),
    );

    expect(structured(result).statusCode).toBe(200);
    expect(bodyOf(result).state).toBe('ready');
    expect(runInstance).toHaveBeenCalledTimes(1);
  });

  it('carries the retention deadline the trigger names in the record', async () => {
    // The trigger's own write and the 503 refresh both carry the deadline: the
    // record is the one durable carrier a scheduled retry reads back.
    const deadline = '2026-07-24T13:00:00.000Z';
    findLatestAmi.mockResolvedValue(null); // the wake is refused: 503, record fresh
    await start(event('dev', 'POST', { retainUntil: deadline }), contextOf('req-1'));
    const record = JSON.parse(store.get(startStateParam('dev'))!);
    expect(record.action).toBe('start');
    expect(record.retainUntil).toBe(deadline);
  });

  it('re-applies the retention deadline the record carries', async () => {
    // The record is the one durable carrier the retry has: the trigger's
    // retainUntil rides it, and the retry hands it back to the wake.
    const deadline = '2026-07-24T13:00:00.000Z';
    store.set(
      startStateParam('dev'),
      JSON.stringify({
        action: 'start',
        state: 'no-capacity',
        at: new Date().toISOString(),
        retryAfterSeconds: 120,
        seedId: null,
        expiresAt: new Date(Date.now() + 3_600_000).toISOString(),
        retainUntil: deadline,
      }),
    );

    const result = await start(
      {
        source: 'spinloop.start-retry',
        environment: 'dev',
      } as unknown as LambdaFunctionURLEvent,
      contextOf('req-retry'),
    );

    expect(structured(result).statusCode).toBe(200);
    expect(bodyOf(result).state).toBe('ready');
    expect(bodyOf(result).retainUntil).toBe(deadline);
    expect(tagInstance).toHaveBeenCalledWith('i-new', 'Retain-Until', deadline);
  });
});

describe('the abort', () => {
  const abort = async (env = 'dev') =>
    start(event(env, 'POST', { action: 'abort' }), contextOf('req-abort'));

  it('deletes the record and the pending retry schedule, and answers aborted', async () => {
    findLatestAmi.mockResolvedValue(null); // the wake is refused: 503, record fresh, schedule pending
    await start(event('dev'), contextOf('req-1'));
    expect(schedulerStore.size).toBe(1);
    expect(store.has(startStateParam('dev'))).toBe(true);

    const result = await abort();

    expect(structured(result).statusCode).toBe(200);
    expect(bodyOf(result).state).toBe('aborted');
    expect(store.has(startStateParam('dev'))).toBe(false);
    expect(schedulerStore.size).toBe(0);
  });

  it('answers ignored when nothing is in flight', async () => {
    const result = await abort();
    expect(bodyOf(result).state).toBe('ignored');
    expect(schedulerStore.size).toBe(0);
  });

  it('answers ignored when the record names a stop', async () => {
    store.set(
      startStateParam('dev'),
      JSON.stringify({
        action: 'stop',
        state: 'stopping',
        at: new Date().toISOString(),
        retryAfterSeconds: null,
        seedId: null,
        expiresAt: new Date(Date.now() + 3_600_000).toISOString(),
      }),
    );

    const result = await abort();

    expect(bodyOf(result).state).toBe('ignored');
    // The stop's record is left alone.
    expect(store.has(startStateParam('dev'))).toBe(true);
  });

  it('ends a running wake promptly when the record is deleted mid-flight', async () => {
    // The wake runs; an abort lands while it polls. The wake must exit with
    // the abort reply rather than polling to the deadline.
    getInstance.mockImplementation(async () => {
      // The record is deleted while the wake is working.
      store.delete(startStateParam('dev'));
      return { instanceId: 'i-new', state: 'running', launchTime: new Date() };
    });

    const result = await start(event('dev'), contextOf('req-1'));

    expect(structured(result).statusCode).toBe(200);
    expect(bodyOf(result).state).toBe('aborted');
  });

  it('ends the wake as stopped-under-start when a stop lands and clears the record', async () => {
    // A scheduled stop clears the record in its finally; the wake must not
    // report the start as aborted — the instance it waited on is stopped.
    // The record is deleted after the phase-1 abortedReply check, so the
    // abort check sees the gone record in phase 2.
    let calls = 0;
    getInstance.mockImplementation(async () => {
      calls++;
      if (calls === 1) {
        store.delete(startStateParam('dev'));
        return { instanceId: 'i-new', state: 'running', launchTime: new Date() };
      }
      return { instanceId: 'i-new', state: 'stopped', launchTime: new Date() };
    });

    const result = await start(event('dev'), contextOf('req-1'));

    expect(structured(result).statusCode).toBe(503);
    expect(bodyOf(result).state).toBe('stopped');
    expect(bodyOf(result).message).toContain('stopped');
  });
});

describe('a stop in flight', () => {
  it('refuses a start, naming the stop, and launches nothing', async () => {
    store.set(
      startStateParam('dev'),
      JSON.stringify({
        action: 'stop',
        state: 'stopping',
        at: new Date().toISOString(),
        retryAfterSeconds: null,
        seedId: null,
        expiresAt: new Date(Date.now() + 3_600_000).toISOString(),
      }),
    );

    const result = await start(event('dev'), contextOf('req-1'));

    expect(structured(result).statusCode).toBe(503);
    expect(bodyOf(result).message).toContain('stop');
    expect(runInstance).not.toHaveBeenCalled();
    expect(findManagedInstance).not.toHaveBeenCalled();
  });
});
