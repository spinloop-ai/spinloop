/**
 * The on-instance spinloop daemon's control API, as seen from the control
 * plane. The instance runs `spinloop daemon --api-addr 0.0.0.0:4242
 * --api-token-file <root-only path>` (non-loopback, behind the environment's
 * bearer token — see the exposure rule in spinloop), so every call here is an
 * HTTP fetch to the instance's VPC-private IP, authenticated with the
 * environment's token. Metric collection lives in the daemon (spinloop's
 * internal/metrics); the Lambdas only relay its JSON.
 */

import type { CpuStat, GpuStat, HistorySample, MemoryStat, TokenStats } from './stats';

/**
 * The daemon's control API port — the same constant the daemon binds by
 * default. Shared by every caller rather than repeated per call site, so the
 * port the control plane aims at cannot drift from the one the boot writes.
 */
export const DAEMON_API_PORT = 4242;

/**
 * The daemon's /v1/metrics reply — the same stats dialect the Go formatters
 * render (spinloop's internal/metrics.Stats), minus what only the control
 * plane knows (environment, instance id/type).
 */
export interface DaemonMetrics {
  state: string;
  runner?: string;
  modelId?: string;
  uptimeSeconds?: number;
  tokens?: TokenStats;
  gpus?: GpuStat[];
  cpu?: CpuStat;
  memory?: MemoryStat;
  /**
   * The daemon's retained system readings, relayed verbatim — the data the
   * bar format draws. Absent for a daemon that predates the field or has
   * never run an engine; they survive a stop, so the field can be present
   * while the running-engine figures above are not.
   */
  history?: HistorySample[];
  /**
   * The engine's current generation rate in tokens per second, parsed by the
   * daemon from the timing lines its output carried — llama.cpp's print_timing
   * figure today. Present only while the engine runs and has printed a figure
   * since the last sampling tick: absent for a stopped or quiet engine, an
   * engine that prints no rate, and a daemon that predates the field.
   */
  speed?: number;
  /**
   * How far through a prompt the engine is, as a percent (0–100), parsed by
   * the daemon from the progress lines its output carried — llama.cpp's
   * print_timing `prompt processing` figure today. Present only while the
   * engine runs and has printed a figure since the last sampling tick:
   * absent for a stopped or quiet engine, an engine that prints no
   * progress, and a daemon that predates the field.
   */
  promptProgress?: number;
  /**
   * The estimated time remaining to complete the prompt, in seconds, from
   * how fast the progress fraction has been advancing. Present only
   * alongside `promptProgress` and once two observations have established
   * a rate of advance.
   */
  promptEtaSeconds?: number;
  errors?: string[];
  /**
   * The same activity pair `/v1/status` reports, from the same record on the
   * instance. Present whatever the engine's state — a stopped engine still
   * says when it last worked — and absent until an engine has run.
   * `idleSeconds` is absent at zero too, so gate on `lastActiveAt`.
   */
  lastActiveAt?: string;
  idleSeconds?: number;
}

/**
 * The daemon's /v1/status reply (spinloop's internal/daemon.StatusResponse).
 * `lastActiveAt` and `idleSeconds` are the daemon's own answer to "has this
 * engine been working?", derived on the instance from counters it samples
 * every few seconds — which is why the idle check reads this rather than
 * comparing raw counters at whatever rate it happens to run. Both are absent
 * until an engine has run.
 */
export interface DaemonStatus {
  state: string;
  runner?: string;
  model?: string;
  /**
   * The name the engine answers to beside the model id — the served name the
   * deploy named it. Absent when the deploy gave the engine no other name.
   */
  servedName?: string;
  uptimeSeconds?: number;
  logPath?: string;
  lastActiveAt?: string;
  idleSeconds?: number;
  /** The spinloop binary's build-time version string, reported by the daemon. */
  version?: string;
}

/**
 * Parse a daemon metrics scrape. Returns null when the body is not the
 * daemon's JSON — the caller treats that as no metrics observed.
 */
export function parseDaemonMetrics(body: string): DaemonMetrics | null {
  return parseDaemonReply<DaemonMetrics>(body);
}

/**
 * Parse a daemon status scrape. Null on the same terms as the metrics parse.
 */
export function parseDaemonStatus(body: string): DaemonStatus | null {
  return parseDaemonReply<DaemonStatus>(body);
}

/**
 * Both daemon replies are gated the same way: empty output and anything
 * without a string `state` mean "nothing observed".
 */
function parseDaemonReply<T extends { state: string }>(body: string): T | null {
  const trimmed = body.trim();
  if (!trimmed) {
    return null;
  }
  try {
    const parsed = JSON.parse(trimmed) as T;
    if (typeof parsed !== 'object' || parsed === null || typeof parsed.state !== 'string') {
      return null;
    }
    return parsed;
  } catch {
    return null;
  }
}

/**
 * A direct-HTTP client for the on-instance daemon's control API — the one way
 * the control plane reaches it now. Every method tolerates an unreachable
 * daemon: metrics and status return null (the same "nothing observed" gate
 * the SSM path gave), and stop and start return false (the request was not
 * delivered). The caller decides what an absent answer means.
 */
export class DaemonClient {
  private readonly baseUrl: string;
  private readonly token: string;
  private readonly timeoutMs: number;

  constructor(
    privateIp: string,
    token: string,
    options: { port?: number; timeoutMs?: number } = {},
  ) {
    this.baseUrl = `http://${privateIp}:${options.port ?? DAEMON_API_PORT}`;
    this.token = token;
    this.timeoutMs = options.timeoutMs ?? 10_000;
  }

  /** Fetch the daemon's collected metrics. Null when it cannot be reached or answers unrecognisably. */
  async metrics(): Promise<DaemonMetrics | null> {
    try {
      const res = await this.fetch('/v1/metrics');
      if (!res.ok) {
        return null;
      }
      return parseDaemonMetrics(await res.text());
    } catch {
      return null;
    }
  }

  /** Fetch the daemon's status — the idle check's source. Null on the same terms as metrics. */
  async status(): Promise<DaemonStatus | null> {
    try {
      const res = await this.fetch('/v1/status');
      if (!res.ok) {
        return null;
      }
      return parseDaemonStatus(await res.text());
    } catch {
      return null;
    }
  }

  /** Ask the daemon to stop its engine. True when the daemon answered at all — a refused stop is still a delivered request. */
  async stop(): Promise<boolean> {
    try {
      await this.fetch('/v1/stop', { method: 'POST' });
      return true;
    } catch {
      return false;
    }
  }

  /**
   * Ask the daemon to start its engine with the deploy config as the start's
   * body — push-then-start in one call. The daemon answers whenever it is up,
   * including with a reply that is not a success (an engine already running is
   * a 409), so the request being delivered is all this reports; the caller's
   * health poll gates on the outcome.
   */
  async start(body: string): Promise<boolean> {
    try {
      await this.fetch('/v1/start', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body,
      });
      return true;
    } catch {
      return false;
    }
  }

  private async fetch(path: string, init?: RequestInit): Promise<Response> {
    const controller = new AbortController();
    const timer = setTimeout(() => controller.abort(), this.timeoutMs);
    try {
      return await fetch(`${this.baseUrl}${path}`, {
        ...init,
        signal: controller.signal,
        headers: {
          Authorization: `Bearer ${this.token}`,
          ...init?.headers,
        },
      });
    } finally {
      clearTimeout(timer);
    }
  }
}
