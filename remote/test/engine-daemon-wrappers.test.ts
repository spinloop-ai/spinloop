import { beforeEach, describe, expect, it, vi } from 'vitest';
import { startEngineDaemon, stopEngineDaemon } from '../lambda/shared/aws';
import { DaemonClient } from '../lambda/shared/daemon';

// The start and stop Lambdas reach the daemon through these two wrappers,
// which tolerate a null client (no private IP, or an unreadable token) and a
// crashed client alike — a refused engine must never abort the Lambda, it
// only decides what the health poll or the idle sweep expects. The wrappers
// are thin on purpose, but their tolerance is the contract the Lambdas rely
// on, so it is pinned here directly rather than left to the module-boundary
// mocks in the Lambda tests.

const fetchMock = vi.fn();
vi.stubGlobal('fetch', fetchMock);

beforeEach(() => {
  vi.clearAllMocks();
});

describe('stopEngineDaemon', () => {
  it('returns false when there is no client to reach the daemon with', async () => {
    expect(await stopEngineDaemon(null)).toBe(false);
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it('returns true when the daemon answers at all — even a refused stop', async () => {
    fetchMock.mockResolvedValue(new Response('', { status: 500 }));
    const client = new DaemonClient('10.0.0.5', 'token-test');

    expect(await stopEngineDaemon(client)).toBe(true);
    const [, init] = fetchMock.mock.calls[0];
    expect(JSON.parse(init.body)).toEqual({ all: true });
  });

  it('returns false when the request is not delivered', async () => {
    fetchMock.mockRejectedValue(new Error('connection refused'));
    const client = new DaemonClient('10.0.0.5', 'token-test');

    expect(await stopEngineDaemon(client)).toBe(false);
  });
});

describe('startEngineDaemon', () => {
  it('returns false when there is no client to reach the daemon with', async () => {
    expect(await startEngineDaemon(null, '{}')).toBe(false);
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it('returns true when the daemon answers at all — even a 409 for an engine already running', async () => {
    fetchMock.mockResolvedValue(new Response('', { status: 409 }));
    const client = new DaemonClient('10.0.0.5', 'token-test');

    expect(await startEngineDaemon(client, '{"runner": "llamacpp"}')).toBe(true);
  });

  it('returns false when the request is not delivered', async () => {
    fetchMock.mockRejectedValue(new Error('connection refused'));
    const client = new DaemonClient('10.0.0.5', 'token-test');

    expect(await startEngineDaemon(client, '{}')).toBe(false);
  });
});
