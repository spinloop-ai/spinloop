import { beforeAll, beforeEach, describe, expect, it, vi } from 'vitest';
import type { LambdaFunctionURLEvent, LambdaFunctionURLResult } from 'aws-lambda';

// The stats Lambda is a relay: everything measured comes from the instance's
// daemon, and the control plane adds only what it alone knows. These tests
// cover the activity pair making that hop intact, and staying absent when the
// daemon has nothing to say. The daemon is reached by direct fetch, so the
// stub answers the metrics and status paths over the stubbed global fetch.

const LAMBDA_ENV = {
  TAG_KEY: 'cloud-vm-llm:managed',
  TAG_VALUE: 'true',
  ENGINE_PORT: '8000',
  AWS_REGION: 'us-east-1',
};

const findManagedInstance = vi.fn();
const readDeployConfig = vi.fn();
const readEnvDaemonToken = vi.fn();
const fetchMock = vi.fn();
vi.stubGlobal('fetch', fetchMock);

vi.mock('../lambda/shared/aws', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../lambda/shared/aws')>()),
  findManagedInstance: (...args: unknown[]) => findManagedInstance(...args),
  readDeployConfig: (...args: unknown[]) => readDeployConfig(...args),
}));

vi.mock('../lambda/shared/environments', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../lambda/shared/environments')>()),
  readEnvDaemonToken: (...args: unknown[]) => readEnvDaemonToken(...args),
}));

let handler: (event: LambdaFunctionURLEvent) => Promise<LambdaFunctionURLResult>;

beforeAll(async () => {
  Object.assign(process.env, LAMBDA_ENV);
  ({ handler } = await import('../lambda/stats/index'));
});

const statsEvent = { queryStringParameters: { env: 'dev' } } as unknown as LambdaFunctionURLEvent;

/** Narrow the result union to the structured reply these handlers return. */
function structured(result: LambdaFunctionURLResult): { statusCode: number; body: string } {
  return result as { statusCode: number; body: string };
}

function bodyOf(result: LambdaFunctionURLResult): Record<string, unknown> {
  return JSON.parse(structured(result).body);
}

/** Answer the instance list and one engine's metrics path, the way the relay calls them. */
function stubDaemon(metrics: string, status = JSON.stringify({ state: 'running' })) {
  fetchMock.mockImplementation(async (url: string | URL) => {
    const u = String(url);
    if (u.endsWith('/v1/engines')) {
      const engine = { ...JSON.parse(status), instanceId: 'engine-a' };
      return new Response(JSON.stringify({ instances: [engine] }), { status: 200 });
    }
    if (u.endsWith('/v1/engines/engine-a/metrics')) {
      return new Response(metrics, { status: 200 });
    }
    return new Response('', { status: 404 });
  });
}

beforeEach(() => {
  vi.clearAllMocks();
  readDeployConfig.mockResolvedValue({ runner: 'llamacpp', modelId: 'org/model' });
  readEnvDaemonToken.mockResolvedValue('daemon-token-test');
  findManagedInstance.mockResolvedValue({
    instanceId: 'i-abc',
    state: 'running',
    instanceType: 'g6e.xlarge',
    privateIp: '10.0.0.5',
    launchTime: new Date(),
  });
});

describe('stats relays the daemon’s activity record', () => {
  it('carries lastActiveAt and idleSeconds through unchanged', async () => {
    stubDaemon(
      JSON.stringify({
        state: 'running',
        tokens: { running: 1, counter: 10, promptTokens: 5, generationTokens: 5, requests: 2 },
        lastActiveAt: '2026-08-09T12:00:00Z',
        idleSeconds: 42,
      }),
    );

    const body = bodyOf(await handler(statsEvent));
    expect(body.lastActiveAt).toBe('2026-08-09T12:00:00Z');
    expect(body.idleSeconds).toBe(42);
    expect(body.tokens).toBeDefined();
  });

  it('leaves them absent when the engine has done no work', async () => {
    stubDaemon(JSON.stringify({ state: 'running', cpu: { utilization: 5 } }));

    const body = bodyOf(await handler(statsEvent));
    expect(body).not.toHaveProperty('lastActiveAt');
    expect(body).not.toHaveProperty('idleSeconds');
    expect(body.cpu).toBeDefined();
  });

  it('leaves them absent when the daemon is unreachable', async () => {
    fetchMock.mockRejectedValue(new Error('connection refused'));

    const result = await handler(statsEvent);
    expect(structured(result).statusCode).toBe(200);
    const body = bodyOf(result);
    expect(body).not.toHaveProperty('lastActiveAt');
    expect(body.errors).toContain('daemon: unreachable or unrecognisable instance list');
  });

  it('reports nothing measured for a stopped instance', async () => {
    findManagedInstance.mockResolvedValue({ instanceId: 'i-abc', state: 'stopped', privateIp: '10.0.0.5' });

    const body = bodyOf(await handler(statsEvent));
    expect(body.state).toBe('stopped');
    expect(body).not.toHaveProperty('lastActiveAt');
    expect(body).not.toHaveProperty('version');
    // Reaching the daemon needs a running box.
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it('reports the unreachable message when the metrics scrape fails', async () => {
    fetchMock.mockImplementation(async (url: string | URL) => {
      const u = String(url);
      if (u.endsWith('/v1/engines')) {
        return new Response(
          JSON.stringify({ instances: [{ instanceId: 'engine-a', state: 'idle' }] }),
          { status: 200 },
        );
      }
      if (u.endsWith('/v1/engines/engine-a/metrics')) {
        throw new Error('ssm: access denied');
      }
      return new Response('', { status: 404 });
    });

    const result = await handler(statsEvent);
    expect(structured(result).statusCode).toBe(200);
    const body = bodyOf(result);
    // A metrics fetch failure is the same "nothing observed" gate the
    // unreachable case takes — the reply names the daemon as the failure.
    expect(body.errors).toContain('daemon: unreachable or unrecognisable metrics reply');
    expect(body).not.toHaveProperty('version');
  });
});

describe('stats relays the daemon’s retained history', () => {
  it('carries it through unchanged', async () => {
    const history = [
      { t: 1785000000, c: 12.5, m: 37.5, g: [{ i: 0, u: 88, m: 51.3 }] },
      { t: 1785000015, c: 62, m: 37.5, g: [{ i: 0, u: 95 }] },
    ];
    stubDaemon(JSON.stringify({ state: 'running', cpu: { utilization: 62 }, history }));

    const body = bodyOf(await handler(statsEvent));
    expect(body.history).toEqual(history);
    expect(body.cpu).toBeDefined();
  });

  it('leaves it absent when the daemon predates the field', async () => {
    stubDaemon(JSON.stringify({ state: 'running', cpu: { utilization: 5 } }));

    const body = bodyOf(await handler(statsEvent));
    expect(body).not.toHaveProperty('history');
    expect(body.cpu).toBeDefined();
  });

  it('leaves it absent when the daemon is unreachable', async () => {
    fetchMock.mockRejectedValue(new Error('connection refused'));

    const body = bodyOf(await handler(statsEvent));
    expect(body).not.toHaveProperty('history');
    expect(body.errors).toContain('daemon: unreachable or unrecognisable instance list');
  });
});

describe('stats relays the daemon’s generation speed', () => {
  it('carries it through unchanged', async () => {
    stubDaemon(JSON.stringify({ state: 'running', cpu: { utilization: 62 }, speed: 5.29 }));

    const body = bodyOf(await handler(statsEvent));
    expect(body.speed).toBe(5.29);
    expect(body.cpu).toBeDefined();
  });

  it('carries the speed points in the history unchanged', async () => {
    const history = [
      { t: 1785000000, c: 12.5, s: 5.29, g: [{ i: 0, u: 88, m: 51.3 }] },
      { t: 1785000015, c: 62, g: [{ i: 0, u: 95 }] },
    ];
    stubDaemon(JSON.stringify({ state: 'running', cpu: { utilization: 62 }, speed: 5.29, history }));

    const body = bodyOf(await handler(statsEvent));
    expect(body.speed).toBe(5.29);
    expect(body.history).toEqual(history);
  });

  it('leaves it absent when the daemon reports none', async () => {
    stubDaemon(JSON.stringify({ state: 'running', cpu: { utilization: 5 } }));

    const body = bodyOf(await handler(statsEvent));
    expect(body).not.toHaveProperty('speed');
    expect(body.cpu).toBeDefined();
  });

  it('leaves it absent when the daemon is unreachable', async () => {
    fetchMock.mockRejectedValue(new Error('connection refused'));

    const body = bodyOf(await handler(statsEvent));
    expect(body).not.toHaveProperty('speed');
    expect(body.errors).toContain('daemon: unreachable or unrecognisable instance list');
  });

  it('leaves it absent for a stopped instance', async () => {
    findManagedInstance.mockResolvedValue({ instanceId: 'i-abc', state: 'stopped' });

    const body = bodyOf(await handler(statsEvent));
    expect(body).not.toHaveProperty('speed');
    // Reaching the daemon needs a running box.
    expect(fetchMock).not.toHaveBeenCalled();
  });
});

describe('stats relays the daemon’s prompt progress', () => {
  it('carries it and its estimate through unchanged', async () => {
    stubDaemon(
      JSON.stringify({ state: 'running', cpu: { utilization: 62 }, promptProgress: 6, promptEtaSeconds: 1942.67 }),
    );

    const body = bodyOf(await handler(statsEvent));
    expect(body.promptProgress).toBe(6);
    expect(body.promptEtaSeconds).toBe(1942.67);
    expect(body.cpu).toBeDefined();
  });

  it('carries the progress points in the history unchanged', async () => {
    const history = [
      { t: 1785000000, c: 12.5, p: 3, g: [{ i: 0, u: 88, m: 51.3 }] },
      { t: 1785000015, c: 62, g: [{ i: 0, u: 95 }] },
    ];
    stubDaemon(JSON.stringify({ state: 'running', cpu: { utilization: 62 }, promptProgress: 6, history }));

    const body = bodyOf(await handler(statsEvent));
    expect(body.promptProgress).toBe(6);
    expect(body.history).toEqual(history);
  });

  it('leaves it absent when the daemon reports none', async () => {
    stubDaemon(JSON.stringify({ state: 'running', cpu: { utilization: 5 } }));

    const body = bodyOf(await handler(statsEvent));
    expect(body).not.toHaveProperty('promptProgress');
    expect(body).not.toHaveProperty('promptEtaSeconds');
    expect(body.cpu).toBeDefined();
  });

  it('leaves it absent when the daemon is unreachable', async () => {
    fetchMock.mockRejectedValue(new Error('connection refused'));

    const body = bodyOf(await handler(statsEvent));
    expect(body).not.toHaveProperty('promptProgress');
    expect(body.errors).toContain('daemon: unreachable or unrecognisable instance list');
  });

  it('leaves it absent for a stopped instance', async () => {
    findManagedInstance.mockResolvedValue({ instanceId: 'i-abc', state: 'stopped' });

    const body = bodyOf(await handler(statsEvent));
    expect(body).not.toHaveProperty('promptProgress');
    // Reaching the daemon needs a running box.
    expect(fetchMock).not.toHaveBeenCalled();
  });
});

describe('stats relays the daemon’s version', () => {
  it('carries it through unchanged', async () => {
    stubDaemon(
      JSON.stringify({ state: 'running', cpu: { utilization: 5 } }),
      JSON.stringify({ state: 'running', version: '1.18.0' }),
    );

    const body = bodyOf(await handler(statsEvent));
    expect(body.version).toBe('1.18.0');
    expect(body.cpu).toBeDefined();
  });

  it('leaves it absent when the daemon reports none', async () => {
    stubDaemon(JSON.stringify({ state: 'running', cpu: { utilization: 5 } }));

    const body = bodyOf(await handler(statsEvent));
    expect(body).not.toHaveProperty('version');
    expect(body.cpu).toBeDefined();
  });

  it('leaves it absent without an error when the instance status has no version', async () => {
    stubDaemon(JSON.stringify({ state: 'running', cpu: { utilization: 5 } }));

    const result = await handler(statsEvent);
    expect(structured(result).statusCode).toBe(200);
    const body = bodyOf(result);
    expect(body).not.toHaveProperty('version');
    expect(body.cpu).toBeDefined();
    // The version is an add-on, not a health signal — the metrics reply is
    // still fully reported.
    expect(body.errors).toBeUndefined();
  });

  it('leaves it absent when the daemon is unreachable', async () => {
    fetchMock.mockRejectedValue(new Error('connection refused'));

    const body = bodyOf(await handler(statsEvent));
    expect(body).not.toHaveProperty('version');
    // The instance list is the discovery gate, so its failure is the error
    // entry for the whole daemon read.
    expect(body.errors).toContain('daemon: unreachable or unrecognisable instance list');
  });

  it('leaves it absent when the instance list returns a failure', async () => {
    fetchMock.mockImplementation(async (url: string | URL) => {
      const u = String(url);
      if (u.endsWith('/v1/engines')) {
        return new Response('', { status: 500 });
      }
      return new Response(JSON.stringify({ state: 'running', cpu: { utilization: 5 } }), { status: 200 });
    });

    const result = await handler(statsEvent);
    expect(structured(result).statusCode).toBe(200);
    const body = bodyOf(result);
    expect(body).not.toHaveProperty('version');
    expect(body.errors).toContain('daemon: unreachable or unrecognisable instance list');
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  it('leaves it absent when the instance list is unrecognisable', async () => {
    fetchMock.mockImplementation(async (url: string | URL) => {
      const u = String(url);
      if (u.endsWith('/v1/engines')) {
        return new Response('not json', { status: 200 });
      }
      return new Response(JSON.stringify({ state: 'running', cpu: { utilization: 5 } }), { status: 200 });
    });

    const result = await handler(statsEvent);
    expect(structured(result).statusCode).toBe(200);
    const body = bodyOf(result);
    expect(body).not.toHaveProperty('version');
    expect(body.errors).toContain('daemon: unreachable or unrecognisable instance list');
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  it('leaves it absent when the daemon reports an empty version', async () => {
    stubDaemon(
      JSON.stringify({ state: 'running', cpu: { utilization: 5 } }),
      JSON.stringify({ state: 'running', version: '' }),
    );

    const body = bodyOf(await handler(statsEvent));
    expect(body).not.toHaveProperty('version');
    expect(body.cpu).toBeDefined();
  });

  it('relays every daemon engine separately without aggregating metrics', async () => {
    fetchMock.mockImplementation(async (url: string | URL) => {
      const u = String(url);
      if (u.endsWith('/v1/engines')) {
        return new Response(JSON.stringify({ instances: [
          { instanceId: 'engine-b', state: 'running', model: 'org/b' },
          { instanceId: 'engine-a', state: 'running', model: 'org/a' },
        ] }), { status: 200 });
      }
      if (u.includes('/v1/engines/engine-a/metrics')) {
        return new Response(JSON.stringify({ instanceId: 'engine-a', state: 'running', tokens: { running: 1 } }), { status: 200 });
      }
      if (u.includes('/v1/engines/engine-b/metrics')) {
        return new Response(JSON.stringify({ instanceId: 'engine-b', state: 'running', tokens: { running: 2 } }), { status: 200 });
      }
      return new Response('', { status: 404 });
    });

    const body = bodyOf(await handler(statsEvent));
    const readings = body.engineInstances as Array<{ metrics: { tokens: { running: number } } }>;
    expect(readings).toHaveLength(2);
    expect(readings[0].metrics.tokens.running).toBe(2);
    expect(readings[1].metrics.tokens.running).toBe(1);
    expect(body).not.toHaveProperty('tokens');
    expect(body.errors).toContain('daemon: multiple engine instances; instanceId required for metrics');
  });

  it('relays one daemon engine log with a daemon ID, not the EC2 ID', async () => {
    fetchMock.mockImplementation(async (url: string | URL) => {
      const u = String(url);
      if (u.includes('/v1/engines/engine-a/logs')) {
        expect(u).toContain('offset=5');
        expect(u).toContain('limit=100');
        return new Response(JSON.stringify({ content: 'engine-a output\\n', nextOffset: 17 }), { status: 200 });
      }
      return new Response('', { status: 404 });
    });

    const body = bodyOf(await handler({
      queryStringParameters: { env: 'dev', daemonLog: 'engine-a', offset: '5', limit: '100' },
    } as unknown as LambdaFunctionURLEvent));
    expect(body.engineInstanceId).toBe('engine-a');
    expect((body.logs as { content: string }).content).toBe('engine-a output\\n');
    expect(body.instanceId).toBeUndefined();
  });
});
