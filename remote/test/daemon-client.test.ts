import { beforeEach, describe, expect, it, vi } from 'vitest';
import { DAEMON_API_PORT, DaemonClient } from '../lambda/shared/daemon';

// The DaemonClient is the one way the control plane reaches the daemon, so
// its tolerance rules are the behaviour the Lambdas rely on: metrics and
// status report "nothing observed" (null) when the daemon cannot be reached
// or answers unrecognisably, and start and stop report whether the request
// was delivered — never whether the engine did anything. These tests pin the
// client's own rules directly, the way the Lambda tests reach the same paths
// through their fetch stubs.

const fetchMock = vi.fn();
vi.stubGlobal('fetch', fetchMock);

const client = new DaemonClient('10.0.0.5', 'token-test');

beforeEach(() => {
  vi.clearAllMocks();
});

describe('DaemonClient', () => {
  it('targets the private IP on the default daemon port with the bearer token', async () => {
    fetchMock.mockResolvedValue(new Response(JSON.stringify({ state: 'running' }), { status: 200 }));

    await client.status();

    const [url, init] = fetchMock.mock.calls[0];
    expect(String(url)).toBe(`http://10.0.0.5:${DAEMON_API_PORT}/v1/status`);
    expect(init.headers.Authorization).toBe('Bearer token-test');
  });

  it('honours an explicit port', async () => {
    const portClient = new DaemonClient('10.0.0.5', 'token-test', { port: 1234 });
    fetchMock.mockResolvedValue(new Response(JSON.stringify({ state: 'running' }), { status: 200 }));

    await portClient.status();

    expect(String(fetchMock.mock.calls[0][0])).toContain(':1234/');
  });

  it('returns parsed metrics from a 200 reply', async () => {
    fetchMock.mockResolvedValue(new Response(JSON.stringify({ state: 'running', uptimeSeconds: 42 }), { status: 200 }));

    const metrics = await client.metrics();

    expect(metrics?.state).toBe('running');
    expect(metrics?.uptimeSeconds).toBe(42);
  });

  it('returns null metrics when the daemon answers with a non-ok status', async () => {
    fetchMock.mockResolvedValue(new Response('nope', { status: 500 }));

    expect(await client.metrics()).toBeNull();
  });

  it('returns null metrics when the body is not the daemon’s JSON', async () => {
    fetchMock.mockResolvedValue(new Response('not json at all', { status: 200 }));

    expect(await client.metrics()).toBeNull();
  });

  it('returns null metrics when the daemon cannot be reached', async () => {
    fetchMock.mockRejectedValue(new Error('connection refused'));

    expect(await client.metrics()).toBeNull();
  });

  it('returns parsed status from a 200 reply', async () => {
    fetchMock.mockResolvedValue(
      new Response(JSON.stringify({ state: 'running', idleSeconds: 120 }), { status: 200 }),
    );

    const status = await client.status();

    expect(status?.state).toBe('running');
    expect(status?.idleSeconds).toBe(120);
  });

  it('returns null status when the daemon answers with a non-ok status', async () => {
    fetchMock.mockResolvedValue(new Response('', { status: 503 }));

    expect(await client.status()).toBeNull();
  });

  it('returns null status when the daemon cannot be reached', async () => {
    fetchMock.mockRejectedValue(new Error('connection refused'));

    expect(await client.status()).toBeNull();
  });

  it('reports a stop as delivered when the daemon answers at all — even a refused stop', async () => {
    fetchMock.mockResolvedValue(new Response('', { status: 500 }));

    expect(await client.stop()).toBe(true);
  });

  it('reports a stop as not delivered when the daemon cannot be reached', async () => {
    fetchMock.mockRejectedValue(new Error('connection refused'));

    expect(await client.stop()).toBe(false);
  });

  it('posts the deploy config to /v1/start with the JSON content type', async () => {
    fetchMock.mockResolvedValue(new Response('', { status: 200 }));

    await client.start('{"runner": "llamacpp"}');

    const [url, init] = fetchMock.mock.calls[0];
    expect(String(url)).toContain('/v1/start');
    expect(init.method).toBe('POST');
    expect(init.headers['Content-Type']).toBe('application/json');
    expect(init.body).toBe('{"runner": "llamacpp"}');
    expect(init.headers.Authorization).toBe('Bearer token-test');
  });

  it('reports a start as delivered even when the daemon refuses it (a 409)', async () => {
    // An engine already running is a 409 — the request was delivered, so the
    // caller proceeds and lets its health poll decide.
    fetchMock.mockResolvedValue(new Response('', { status: 409 }));

    expect(await client.start('{}')).toBe(true);
  });

  it('reports a start as not delivered when the daemon cannot be reached', async () => {
    fetchMock.mockRejectedValue(new Error('connection refused'));

    expect(await client.start('{}')).toBe(false);
  });
});
