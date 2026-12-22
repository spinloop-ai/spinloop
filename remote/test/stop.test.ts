import { beforeAll, beforeEach, describe, expect, it, vi } from 'vitest';
import type { Context, LambdaFunctionURLEvent, LambdaFunctionURLResult } from 'aws-lambda';

// The Function URL branch of the stop Lambda: GET reports, POST without an
// action terminates, POST with action=pause stops (never terminates). All
// AWS calls are stubbed, so the tests cover the choice of action, not EC2.

const LAMBDA_ENV = {
  TAG_KEY: 'cloud-vm-llm:managed',
  TAG_VALUE: 'true',
  IDLE_THRESHOLD_MINUTES: '15',
  GRACE_PERIOD_MINUTES: '10',
  MAX_RUNTIME_MINUTES: '240',
  STOP_RETENTION_MINUTES: '60',
  MAX_SEED_MINUTES: '60',
  SEED_STALL_MINUTES: '10',
  // Undeploy clears a node's schedules through the Scheduler mirror.
  SCHEDULE_GROUP: 'test-group',
};

const findManagedInstance = vi.fn();
const findManagedInstances = vi.fn();
const stopEngineDaemon = vi.fn();
const stopInstance = vi.fn();
const startInstance = vi.fn();
const terminateInstance = vi.fn();
const tagInstance = vi.fn();
const readDeployConfig = vi.fn();
const readEnvDaemonToken = vi.fn();
const fetchMock = vi.fn();
vi.stubGlobal('fetch', fetchMock);

const store = new Map<string, string>();

vi.mock('@aws-sdk/client-ssm', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@aws-sdk/client-ssm')>()),
  SSMClient: class {
    async send(cmd: { constructor: { name: string }; input: { Name: string; Value?: string } }) {
      const kind = cmd.constructor.name;
      const { Name, Value } = cmd.input;
      if (kind === 'PutParameterCommand') {
        store.set(Name, Value as string);
        return {};
      }
      if (kind === 'GetParameterCommand') {
        if (!store.has(Name)) {
          throw Object.assign(new Error('ParameterNotFound'), { name: 'ParameterNotFound' });
        }
        return { Parameter: { Value: store.get(Name) } };
      }
      if (kind === 'DeleteParameterCommand') {
        if (!store.has(Name)) {
          throw Object.assign(new Error('ParameterNotFound'), { name: 'ParameterNotFound' });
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
  findManagedInstances: (...args: unknown[]) => findManagedInstances(...args),
  stopEngineDaemon: (...args: unknown[]) => stopEngineDaemon(...args),
  stopInstance: (...args: unknown[]) => stopInstance(...args),
  startInstance: (...args: unknown[]) => startInstance(...args),
  terminateInstance: (...args: unknown[]) => terminateInstance(...args),
  tagInstance: (...args: unknown[]) => tagInstance(...args),
  readDeployConfig: (...args: unknown[]) => readDeployConfig(...args),
}));

vi.mock('../lambda/shared/environments', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../lambda/shared/environments')>()),
  readEnvDaemonToken: (...args: unknown[]) => readEnvDaemonToken(...args),
}));

let handler: (
  event: LambdaFunctionURLEvent,
  context?: Context,
) => Promise<LambdaFunctionURLResult | void>;

beforeAll(async () => {
  Object.assign(process.env, LAMBDA_ENV);
  ({ handler } = await import('../lambda/stop/index'));
});

/** The stop URL as `spinloop cloud <verb>` calls it: one environment, an optional mode. */
function stopEvent(action?: string, method: 'GET' | 'POST' = 'POST', force?: boolean) {
  const query: Record<string, string> = { env: 'dev' };
  if (action) {
    query.action = action;
  }
  if (force) {
    query.force = 'true';
  }
  return {
    queryStringParameters: query,
    requestContext: { http: { method } },
  } as unknown as LambdaFunctionURLEvent;
}

function bodyOf(result: LambdaFunctionURLResult | void): Record<string, unknown> {
  return JSON.parse((result as { statusCode: number; body: string }).body);
}

beforeEach(() => {
  vi.clearAllMocks();
  store.clear();
});

describe('manual stop (terminate)', () => {
  it('stops the engine then terminates the instance', async () => {
    readEnvDaemonToken.mockResolvedValue('daemon-token-test');
    findManagedInstance.mockResolvedValue({ instanceId: 'i-run', state: 'running', privateIp: '10.0.0.7' });
    stopEngineDaemon.mockResolvedValue(true);

    const body = bodyOf(await handler(stopEvent(), {} as Context));
    expect(body.state).toBe('terminating');
    expect(stopEngineDaemon).toHaveBeenCalledWith(expect.anything());
    expect(terminateInstance).toHaveBeenCalledWith('i-run');
    expect(stopInstance).not.toHaveBeenCalled();
  });

  it('proceeds to terminate even when daemon is unreachable', async () => {
    readEnvDaemonToken.mockResolvedValue('daemon-token-test');
    findManagedInstance.mockResolvedValue({ instanceId: 'i-run', state: 'running', privateIp: '10.0.0.7' });
    stopEngineDaemon.mockResolvedValue(false);

    const body = bodyOf(await handler(stopEvent(), {} as Context));
    expect(body.state).toBe('terminating');
    expect(stopEngineDaemon).toHaveBeenCalledWith(expect.anything());
    expect(terminateInstance).toHaveBeenCalledWith('i-run');
  });

  it('does nothing when no instance exists', async () => {
    findManagedInstance.mockResolvedValue(null);

    const body = bodyOf(await handler(stopEvent(), {} as Context));
    expect(body.state).toBe('stopped');
    expect(terminateInstance).not.toHaveBeenCalled();
    expect(stopInstance).not.toHaveBeenCalled();
  });
});

describe('manual pause (stop, never terminate)', () => {
  it('records the stop time, stops the engine, then stops the instance', async () => {
    readEnvDaemonToken.mockResolvedValue('daemon-token-test');
    findManagedInstance.mockResolvedValue({ instanceId: 'i-run', state: 'running', privateIp: '10.0.0.7' });
    stopEngineDaemon.mockResolvedValue(true);

    const body = bodyOf(await handler(stopEvent('pause'), {} as Context));
    expect(body.state).toBe('stopping');
    expect(stopEngineDaemon).toHaveBeenCalledWith(expect.anything());
    expect(stopInstance).toHaveBeenCalledWith('i-run');
    expect(terminateInstance).not.toHaveBeenCalled();
    expect(tagInstance).toHaveBeenCalledWith(
      'i-run',
      'Stopped-At',
      expect.stringMatching(/^\d{4}-\d{2}-\d{2}T/),
    );
  });

  it('proceeds to stop instance even when daemon is unreachable', async () => {
    readEnvDaemonToken.mockResolvedValue('daemon-token-test');
    findManagedInstance.mockResolvedValue({ instanceId: 'i-run', state: 'running', privateIp: '10.0.0.7' });
    stopEngineDaemon.mockResolvedValue(false);

    const body = bodyOf(await handler(stopEvent('pause'), {} as Context));
    expect(body.state).toBe('stopping');
    expect(stopEngineDaemon).toHaveBeenCalledWith(expect.anything());
    expect(stopInstance).toHaveBeenCalledWith('i-run');
  });

  it('is a noop for an already-stopped instance whose stop time is recorded', async () => {
    findManagedInstance.mockResolvedValue({
      instanceId: 'i-off',
      state: 'stopped',
      stoppedAt: new Date('2026-08-17T10:00:00Z'),
    });

    const body = bodyOf(await handler(stopEvent('pause'), {} as Context));
    expect(body.state).toBe('stopped');
    expect(stopEngineDaemon).not.toHaveBeenCalled();
    expect(stopInstance).not.toHaveBeenCalled();
    expect(terminateInstance).not.toHaveBeenCalled();
    expect(tagInstance).not.toHaveBeenCalled();
  });

  it('self-heals the stop time of an already-stopped instance that lacks it', async () => {
    findManagedInstance.mockResolvedValue({ instanceId: 'i-off', state: 'stopped' });

    const body = bodyOf(await handler(stopEvent('pause'), {} as Context));
    expect(body.state).toBe('stopped');
    expect(stopEngineDaemon).not.toHaveBeenCalled();
    expect(stopInstance).not.toHaveBeenCalled();
    expect(terminateInstance).not.toHaveBeenCalled();
    expect(tagInstance).toHaveBeenCalledWith(
      'i-off',
      'Stopped-At',
      expect.stringMatching(/^\d{4}-\d{2}-\d{2}T/),
    );
  });

  it('is a noop when no instance exists', async () => {
    findManagedInstance.mockResolvedValue(null);

    const body = bodyOf(await handler(stopEvent('pause'), {} as Context));
    expect(body.state).toBe('stopped');
    expect(stopEngineDaemon).not.toHaveBeenCalled();
    expect(stopInstance).not.toHaveBeenCalled();
    expect(terminateInstance).not.toHaveBeenCalled();
  });
});

describe('manual stop (forced)', () => {
  it('terminates without stopping the engine first', async () => {
    findManagedInstance.mockResolvedValue({ instanceId: 'i-run', state: 'running' });

    const body = bodyOf(await handler(stopEvent(undefined, 'POST', true), {} as Context));
    expect(body.state).toBe('terminating');
    expect(stopEngineDaemon).not.toHaveBeenCalled();
    expect(terminateInstance).toHaveBeenCalledWith('i-run');
    expect(stopInstance).not.toHaveBeenCalled();
  });

  it('records the stop time and stops the instance without stopping the engine', async () => {
    findManagedInstance.mockResolvedValue({ instanceId: 'i-run', state: 'running' });

    const body = bodyOf(await handler(stopEvent('pause', 'POST', true), {} as Context));
    expect(body.state).toBe('stopping');
    expect(stopEngineDaemon).not.toHaveBeenCalled();
    expect(stopInstance).toHaveBeenCalledWith('i-run');
    expect(terminateInstance).not.toHaveBeenCalled();
    expect(tagInstance).toHaveBeenCalledWith(
      'i-run',
      'Stopped-At',
      expect.stringMatching(/^\d{4}-\d{2}-\d{2}T/),
    );
  });

  it('is a noop for an already-stopped instance whose stop time is recorded', async () => {
    findManagedInstance.mockResolvedValue({
      instanceId: 'i-off',
      state: 'stopped',
      stoppedAt: new Date('2026-08-17T10:00:00Z'),
    });

    const body = bodyOf(await handler(stopEvent('pause', 'POST', true), {} as Context));
    expect(body.state).toBe('stopped');
    expect(stopEngineDaemon).not.toHaveBeenCalled();
    expect(stopInstance).not.toHaveBeenCalled();
    expect(terminateInstance).not.toHaveBeenCalled();
    expect(tagInstance).not.toHaveBeenCalled();
  });
});

describe('manual status (GET)', () => {
  it('reports the stopped state of a re-wakeable instance', async () => {
    findManagedInstance.mockResolvedValue({ instanceId: 'i-off', state: 'stopped' });

    const body = bodyOf(await handler(stopEvent(undefined, 'GET'), {} as Context));
    expect(body.state).toBe('stopped');
  });
});

describe('idle sweep (stop running instance)', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    readDeployConfig.mockResolvedValue({ runner: 'llamacpp' } as never);
  });

  it('stops the engine then stops the instance when idle', async () => {
    // The scheduled handler also runs the seed sweep, which calls this same
    // mock with the seed tag value — discriminate, or that pass "reaps" this
    // endpoint instance too, since it has no seed record and looks stalled.
    findManagedInstances.mockImplementation((_tagKey: string, tagValue: string) =>
      Promise.resolve(
        tagValue === LAMBDA_ENV.TAG_VALUE
          ? [
              {
                instanceId: 'i-idle',
                state: 'running',
                environment: 'dev',
                privateIp: '10.0.0.7',
                launchTime: new Date(Date.now() - 30 * 60 * 1000),
              },
            ]
          : [],
      ),
    );
    readEnvDaemonToken.mockResolvedValue('daemon-token-test');
    // The daemon reports 20 minutes idle.
    fetchMock.mockImplementation(async (url: string | URL) => {
      const u = String(url);
      if (u.endsWith('/v1/engines')) {
        return new Response(
          JSON.stringify({
            instances: [{
              instanceId: 'engine-1',
              state: 'running',
              lastActiveAt: new Date(Date.now() - 20 * 60 * 1000).toISOString(),
              idleSeconds: 1200,
            }],
          }),
          { status: 200 },
        );
      }
      return new Response('', { status: 404 });
    });
    stopEngineDaemon.mockResolvedValue(true);

    // Trigger idle sweep via scheduled event
    await handler({ source: 'aws.events' } as never);

    expect(stopEngineDaemon).toHaveBeenCalledWith(expect.anything());
    expect(stopInstance).toHaveBeenCalledWith('i-idle');
    expect(terminateInstance).not.toHaveBeenCalled();
  });

  it('proceeds to stop instance even when daemon is unreachable during idle sweep', async () => {
    // Same discrimination as above: the seed sweep shares this mock.
    findManagedInstances.mockImplementation((_tagKey: string, tagValue: string) =>
      Promise.resolve(
        tagValue === LAMBDA_ENV.TAG_VALUE
          ? [
              {
                instanceId: 'i-idle',
                state: 'running',
                environment: 'dev',
                privateIp: '10.0.0.7',
                launchTime: new Date(Date.now() - 30 * 60 * 1000),
              },
            ]
          : [],
      ),
    );
    readEnvDaemonToken.mockResolvedValue('daemon-token-test');
    // The daemon is unreachable — the sweep judges by launch age, not the scrape.
    fetchMock.mockRejectedValue(new Error('connection refused'));
    stopEngineDaemon.mockResolvedValue(false);

    await handler({ source: 'aws.events' } as never);

    expect(stopEngineDaemon).toHaveBeenCalledWith(expect.anything());
    expect(stopInstance).toHaveBeenCalledWith('i-idle');
  });
});


describe('the stop record', () => {
  it('is written at the start of the stop and cleared when the stop returns', async () => {
    const { startStateParam } = await import('../lambda/shared/start-state');
    let during: Record<string, unknown> | undefined;
    stopInstance.mockImplementation(async () => {
      // The record is visible while the stop is in flight.
      during = JSON.parse(store.get(startStateParam('dev'))!);
    });
    findManagedInstance.mockResolvedValue({ instanceId: 'i-run', state: 'running' });

    await handler(stopEvent('pause'));

    expect(during).toBeDefined();
    expect(during!.action).toBe('stop');
    expect(during!.state).toBe('stopping');
    // The record is cleared when the stop returns.
    expect(store.has(startStateParam('dev'))).toBe(false);
  });

  it('refuses a stop while a start is in flight, naming the start', async () => {
    const { startStateParam } = await import('../lambda/shared/start-state');
    store.set(
      startStateParam('dev'),
      JSON.stringify({
        action: 'start',
        state: 'starting',
        at: new Date().toISOString(),
        retryAfterSeconds: 120,
        seedId: null,
        expiresAt: new Date(Date.now() + 3_600_000).toISOString(),
      }),
    );
    findManagedInstance.mockResolvedValue({ instanceId: 'i-run', state: 'running' });

    const result = await handler(stopEvent('pause'));

    expect((result as { statusCode: number }).statusCode).toBe(503);
    expect(bodyOf(result as LambdaFunctionURLResult).message).toContain('start');
    expect(stopInstance).not.toHaveBeenCalled();
    expect(terminateInstance).not.toHaveBeenCalled();
  });

  it('is left alone by the refused stop', async () => {
    const { startStateParam } = await import('../lambda/shared/start-state');
    store.set(
      startStateParam('dev'),
      JSON.stringify({
        action: 'start',
        state: 'starting',
        at: new Date().toISOString(),
        retryAfterSeconds: 120,
        seedId: null,
        expiresAt: new Date(Date.now() + 3_600_000).toISOString(),
      }),
    );
    findManagedInstance.mockResolvedValue({ instanceId: 'i-run', state: 'running' });

    await handler(stopEvent('pause'));

    // The start's record survives the refusal — the stop never touched it.
    expect(store.has(startStateParam('dev'))).toBe(true);
  });
});
