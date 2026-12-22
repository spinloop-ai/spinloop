import { beforeAll, beforeEach, describe, expect, it, vi } from 'vitest';
import type { Context, LambdaFunctionURLEvent, LambdaFunctionURLResult } from 'aws-lambda';

// The status branch of the start Lambda is the only place the control plane
// asks the daemon "when did this engine last do work?". These tests drive that
// branch with the AWS calls stubbed, covering what it reports, what it does
// when the daemon cannot answer, and that it does not serialise the two
// probes it makes. The daemon and health probes are direct HTTP fetches now,
// so the tests stub the global fetch rather than SSM commands.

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
  SCHEDULE_GROUP: 'test-group',
  SCHEDULER_ROLE_ARN: 'arn:aws:iam::0:role/scheduler',
  AWS_ACCOUNT_ID: '0',
  AWS_PARTITION: 'aws',
  AWS_LAMBDA_FUNCTION_NAME: 'start',
};

const findManagedInstance = vi.fn();
const runShellCommand = vi.fn();
const readDeployConfig = vi.fn();
const findEnvEip = vi.fn();
const readEnvDaemonToken = vi.fn();
const fetchMock = vi.fn();
vi.stubGlobal('fetch', fetchMock);

vi.mock('../lambda/shared/aws', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../lambda/shared/aws')>()),
  findManagedInstance: (...args: unknown[]) => findManagedInstance(...args),
  runShellCommand: (...args: unknown[]) => runShellCommand(...args),
  readDeployConfig: (...args: unknown[]) => readDeployConfig(...args),
}));

vi.mock('../lambda/shared/environments', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../lambda/shared/environments')>()),
  findEnvEip: (...args: unknown[]) => findEnvEip(...args),
  readEnvDaemonToken: (...args: unknown[]) => readEnvDaemonToken(...args),
}));

vi.mock('../lambda/shared/seed', () => ({
  // The weights gate asks this on every wake; these tests are about the wake
  // itself, so the weights are always present.
  weightsPresent: async () => true,
}));

// These tests are about what the status reports from the instance and daemon,
// so no start holds the environment's lock.
vi.mock('../lambda/shared/wake-lock', () => ({
  acquireWakeLock: async () => true,
  releaseWakeLock: async () => undefined,
  wakeLockHeld: async () => false,
}));

let handler: (event: LambdaFunctionURLEvent, context: Context) => Promise<LambdaFunctionURLResult>;

beforeAll(async () => {
  Object.assign(process.env, LAMBDA_ENV);
  ({ handler } = await import('../lambda/start/index'));
});

/** A GET on the start URL is what `spinloop cloud status` sends. */
const statusEvent = {
  queryStringParameters: { env: 'dev' },
  requestContext: { http: { method: 'GET' } },
} as unknown as LambdaFunctionURLEvent;

/** Narrow the result union to the structured reply these handlers return. */
function structured(result: LambdaFunctionURLResult): { statusCode: number; body: string } {
  return result as { statusCode: number; body: string };
}

function bodyOf(result: LambdaFunctionURLResult): Record<string, unknown> {
  return JSON.parse(structured(result).body);
}

/** A healthy engine: the health curl answers 200. */
const healthy = () => new Response('', { status: 200 });

/** Route the daemon instance list and the engine's health probe. */
function route(daemon: Response | Promise<Response> | Error, health: Response = healthy()) {
  return async (url: string | URL) => {
    const u = String(url);
    if (u.endsWith('/v1/engines')) {
      if (daemon instanceof Error) {
        throw daemon;
      }
      const response = await daemon;
      if (!response.ok) {
        return response;
      }
      const status = JSON.parse(await response.clone().text()) as Record<string, unknown>;
      return new Response(
        JSON.stringify({ instances: [{ instanceId: 'engine-1', ...status }] }),
        { status: response.status },
      );
    }
    if (u.endsWith('/health')) {
      return health;
    }
    return new Response('', { status: 404 });
  };
}

/** A stored deploy config the status branch reads its model facts from. */
const deployConfig = (fields: Record<string, unknown> = {}) =>
  readDeployConfig.mockResolvedValue({
    runner: 'llamacpp',
    modelId: 'org/Qwen3.8-27B',
    servedModelName: 'qwen3.8-27b',
    contextSize: 196608,
    ...fields,
  });

beforeEach(() => {
  vi.clearAllMocks();
  findEnvEip.mockResolvedValue({ publicIp: '198.51.100.7' });
  findManagedInstance.mockResolvedValue({ instanceId: 'i-abc', state: 'running', privateIp: '10.0.0.7' });
  readEnvDaemonToken.mockResolvedValue('daemon-token-test');
  // A deploy config is present for a running environment by default; tests
  // that care about the model facts override it, the rest ignore it.
  deployConfig();
});

describe('remote status activity reporting', () => {
  it('reports the daemon’s last-active time for a running endpoint', async () => {
    fetchMock.mockImplementation(
      route(
        new Response(
          JSON.stringify({ state: 'running', lastActiveAt: '2026-08-09T12:00:00Z', idleSeconds: 42 }),
          { status: 200 },
        ),
      ),
    );

    const body = bodyOf(await handler(statusEvent, {} as Context));
    expect(body.state).toBe('running');
    expect(body.healthy).toBe(true);
    expect(body.lastActiveAt).toBe('2026-08-09T12:00:00Z');
    expect(body.idleSeconds).toBe(42);
  });

  it('reports what the environment is serving alongside its activity', async () => {
    // The model facts come from the stored deploy config (the default one
    // here); the daemon supplies only the activity.
    fetchMock.mockImplementation(
      route(
        new Response(
          JSON.stringify({ state: 'running', lastActiveAt: '2026-08-09T12:00:00Z', idleSeconds: 42 }),
          { status: 200 },
        ),
      ),
    );

    const body = bodyOf(await handler(statusEvent, {} as Context));
    expect(body.state).toBe('running');
    expect(body.runner).toBe('llamacpp');
    expect(body.modelId).toBe('org/Qwen3.8-27B');
    expect(body.servedName).toBe('qwen3.8-27b');
    expect(body.contextSize).toBe(196608);
    expect(body.lastActiveAt).toBe('2026-08-09T12:00:00Z');
    expect(body.idleSeconds).toBe(42);
  });

  it('reports the model before the engine has done any work', async () => {
    // The model facts come from the deploy config, so they are present
    // whenever the instance is running — even before the engine has answered a
    // request. That is the case a router needs, so the model is not gated on
    // activity.
    fetchMock.mockImplementation(route(new Response(JSON.stringify({ state: 'running' }), { status: 200 })));

    const body = bodyOf(await handler(statusEvent, {} as Context));
    expect(body.state).toBe('running');
    expect(body.modelId).toBe('org/Qwen3.8-27B');
    expect(body.servedName).toBe('qwen3.8-27b');
    expect(body).not.toHaveProperty('lastActiveAt');
    expect(body).not.toHaveProperty('idleSeconds');
  });

  it('omits the served name when the deploy named none', async () => {
    // A deploy before the served-name feature stored no servedModelName, so
    // the report carries the model id but no served name.
    deployConfig({ servedModelName: '' });
    fetchMock.mockImplementation(
      route(
        new Response(
          JSON.stringify({ state: 'running', lastActiveAt: '2026-08-09T12:00:00Z', idleSeconds: 5 }),
          { status: 200 },
        ),
      ),
    );

    const body = bodyOf(await handler(statusEvent, {} as Context));
    expect(body.modelId).toBe('org/Qwen3.8-27B');
    expect(body).not.toHaveProperty('servedName');
  });

  it('omits the model facts when the deploy config cannot be read', async () => {
    readDeployConfig.mockRejectedValue(new Error('InvalidParameter'));
    fetchMock.mockImplementation(
      route(
        new Response(
          JSON.stringify({ state: 'running', lastActiveAt: '2026-08-09T12:00:00Z', idleSeconds: 5 }),
          { status: 200 },
        ),
      ),
    );

    const result = await handler(statusEvent, {} as Context);
    expect(structured(result).statusCode).toBe(200);
    const body = bodyOf(result);
    expect(body.lastActiveAt).toBe('2026-08-09T12:00:00Z');
    expect(body).not.toHaveProperty('runner');
    expect(body).not.toHaveProperty('modelId');
    expect(body).not.toHaveProperty('servedName');
    expect(body).not.toHaveProperty('contextSize');
  });

  it('treats an omitted idleSeconds as zero, not as absent', async () => {
    // The daemon omits idleSeconds rather than sending 0 while the engine is
    // working right now. The timestamp is the gate, so this must survive.
    fetchMock.mockImplementation(
      route(
        new Response(
          JSON.stringify({ state: 'running', lastActiveAt: '2026-08-09T12:00:00Z' }),
          { status: 200 },
        ),
      ),
    );

    const body = bodyOf(await handler(statusEvent, {} as Context));
    expect(body.lastActiveAt).toBe('2026-08-09T12:00:00Z');
    expect(body.idleSeconds).toBe(0);
  });

  it('asks the daemon and the health endpoint concurrently, not in sequence', async () => {
    const inFlight = new Set<string>();
    let seenTogether = false;
    fetchMock.mockImplementation(async (url: string | URL) => {
      const u = String(url);
      const key = u.endsWith('/health') ? 'health' : 'daemon';
      inFlight.add(key);
      // Yield so the other call can start if it was issued concurrently.
      await new Promise((resolve) => setTimeout(resolve, 5));
      if (inFlight.size > 1) {
        seenTogether = true;
      }
      inFlight.delete(key);
      return key === 'health'
        ? healthy()
        : new Response(JSON.stringify({ state: 'running', lastActiveAt: '2026-08-09T12:00:00Z', idleSeconds: 1 }), { status: 200 });
    });

    await handler(statusEvent, {} as Context);
    // The status reply also relays the instance list for fleet consumers.
    expect(fetchMock).toHaveBeenCalledTimes(3);
    expect(seenTogether).toBe(true);
  });

  it('omits the fields when the engine has done no work yet', async () => {
    fetchMock.mockImplementation(
      route(new Response(JSON.stringify({ state: 'idle' }), { status: 200 })),
    );

    const body = bodyOf(await handler(statusEvent, {} as Context));
    expect(body.healthy).toBe(true);
    expect(body).not.toHaveProperty('lastActiveAt');
    expect(body).not.toHaveProperty('idleSeconds');
  });

  it.each([
    ['unreachable', new Error('connection refused')],
    ['unparseable', new Response('curl: (7) Failed to connect', { status: 200 })],
    ['a non-ok reply', new Response('', { status: 500 })],
  ])('degrades quietly when the daemon reply is %s', async (_name, daemon) => {
    fetchMock.mockImplementation(route(daemon));

    const result = await handler(statusEvent, {} as Context);
    expect(structured(result).statusCode).toBe(200);
    const body = bodyOf(result);
    // The rest of the report is untouched: this must never be able to turn a
    // working status into a failing one.
    expect(body.state).toBe('running');
    expect(body.healthy).toBe(true);
    expect(body.base_url).toContain('198.51.100.7');
    expect(body).not.toHaveProperty('lastActiveAt');
  });

  it('survives a fetch error without failing the report', async () => {
    fetchMock.mockImplementation(async (url: string | URL) => {
      const u = String(url);
      if (u.endsWith('/health')) {
        return healthy();
      }
      throw new Error('InvalidInstanceId');
    });

    const result = await handler(statusEvent, {} as Context);
    expect(structured(result).statusCode).toBe(200);
    const body = bodyOf(result);
    expect(body.healthy).toBe(true);
    expect(body).not.toHaveProperty('lastActiveAt');
  });

  it('carries the instance’s private IP, so a VPC-resident caller can reach the engine', async () => {
    findManagedInstance.mockResolvedValue({ instanceId: 'i-abc', state: 'running', privateIp: '10.0.0.7' });

    fetchMock.mockImplementation(route(new Response(JSON.stringify({ state: 'running' }), { status: 200 })));

    const body = bodyOf(await handler(statusEvent, {} as Context));
    expect(body.state).toBe('running');
    expect(body.private_ip).toBe('10.0.0.7');
  });

  it('carries the private IP for a stopped instance too', async () => {
    findManagedInstance.mockResolvedValue({ instanceId: 'i-abc', state: 'stopped', privateIp: '10.0.0.7' });

    const body = bodyOf(await handler(statusEvent, {} as Context));
    expect(body.state).toBe('stopped');
    expect(body.private_ip).toBe('10.0.0.7');
  });

  it('omits the private IP when the instance reports none', async () => {
    findManagedInstance.mockResolvedValue({ instanceId: 'i-abc', state: 'running' });

    fetchMock.mockImplementation(route(new Response(JSON.stringify({ state: 'running' }), { status: 200 })));

    const body = bodyOf(await handler(statusEvent, {} as Context));
    expect(body).not.toHaveProperty('private_ip');
  });

  it('makes no daemon call at all for a stopped instance', async () => {
    findManagedInstance.mockResolvedValue({ instanceId: 'i-abc', state: 'stopped' });

    const body = bodyOf(await handler(statusEvent, {} as Context));
    expect(body.state).toBe('stopped');
    expect(body.healthy).toBe(false);
    expect(body).not.toHaveProperty('lastActiveAt');
    // Reaching the daemon needs a running box, so the branch returns before
    // making any call to learn nothing.
    expect(fetchMock).not.toHaveBeenCalled();
    expect(runShellCommand).not.toHaveBeenCalled();
  });

  it('reports nothing when the instance is undeployed', async () => {
    findManagedInstance.mockResolvedValue(null);
    findEnvEip.mockResolvedValue(null);

    const body = bodyOf(await handler(statusEvent, {} as Context));
    expect(body.state).toBe('undeployed');
    expect(body).not.toHaveProperty('lastActiveAt');
    expect(fetchMock).not.toHaveBeenCalled();
    expect(runShellCommand).not.toHaveBeenCalled();
  });

  it('skips the daemon when the token cannot be read', async () => {
    readEnvDaemonToken.mockRejectedValue(new Error('ResourceNotFoundException'));

    const body = bodyOf(await handler(statusEvent, {} as Context));
    expect(body.state).toBe('running');
    expect(body.healthy).toBe(true);
    expect(body).not.toHaveProperty('lastActiveAt');
    // The health probe still runs; only the daemon is skipped.
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });
});
