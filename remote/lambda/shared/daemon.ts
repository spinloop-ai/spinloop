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
 * One daemon engine's /v1/engines/{instanceId}/metrics reply — the same stats dialect the Go formatters
 * render (spinloop's internal/metrics.Stats), minus what only the control
 * plane knows (environment, instance id/type).
 */
export interface DaemonMetrics {
  instanceId?: string;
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
   * The same activity pair the instance status route reports, from the same record on the
   * instance. Present whatever the engine's state — a stopped engine still
   * says when it last worked — and absent until an engine has run.
   * `idleSeconds` is absent at zero too, so gate on `lastActiveAt`.
   */
  lastActiveAt?: string;
  idleSeconds?: number;
}

/**
 * One daemon engine's instance status reply (spinloop's internal/daemon.StatusResponse).
 * `lastActiveAt` and `idleSeconds` are the daemon's own answer to "has this
 * engine been working?", derived on the instance from counters it samples
 * every few seconds — which is why the idle check reads this rather than
 * comparing raw counters at whatever rate it happens to run. Both are absent
 * until an engine has run.
 */
export interface DaemonStatus {
  instanceId?: string;
  state: string;
  runner?: string;
  model?: string;
  /**
   * The name the engine answers to beside the model id — the served name the
   * deploy named it. Absent when the deploy gave the engine no other name.
   */
  servedName?: string;
  contextSize?: number;
  uptimeSeconds?: number;
  logPath?: string;
  lastActiveAt?: string;
  idleSeconds?: number;
  /** The spinloop binary's build-time version string, reported by the daemon. */
  version?: string;
  /** The running engine's endpoint, never its credentials. */
  engine?: {
    host?: string;
    port: number;
    path?: string;
    loopbackOnly?: boolean;
    requiresKey?: boolean;
  };
}

/** One instance's bounded log reply. */
export interface DaemonLogs {
  content?: string;
  nextOffset?: number;
  size?: number;
  missing?: boolean;
  staleOffset?: boolean;
}

/** A daemon engine status together with its own metrics, for cloud relays. */
export interface DaemonEngineReading extends DaemonStatus {
  metrics?: DaemonMetrics | null;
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

  /** List every daemon engine instance. Null when the API cannot be read. */
  async engines(): Promise<DaemonStatus[] | null> {
    try {
      const res = await this.fetch('/v1/engines');
      if (!res.ok) {
        return null;
      }
      const body = JSON.parse(await res.text()) as { instances?: DaemonStatus[] };
      if (!Array.isArray(body.instances)) {
        return null;
      }
      const ids = new Set<string>();
      for (const engine of body.instances) {
        if (!engine.instanceId?.trim() || ids.has(engine.instanceId)) {
          return null;
        }
        ids.add(engine.instanceId);
      }
      return body.instances;
    } catch {
      return null;
    }
  }

  /** Fetch metrics for one explicit instance, or the sole instance. Multiple instances are ambiguous. */
  async metrics(instanceId?: string): Promise<DaemonMetrics | null> {
    try {
      if (instanceId === undefined) {
        const instances = await this.engines();
        if (instances?.length !== 1) {
          return null;
        }
        instanceId = instances[0].instanceId;
      }
      if (!instanceId?.trim()) {
        return null;
      }
      const path = `/v1/engines/${encodeURIComponent(instanceId)}/metrics`;
      const res = await this.fetch(path);
      if (!res.ok) {
        return null;
      }
      const metrics = parseDaemonMetrics(await res.text());
      if (!metrics || (metrics.instanceId !== undefined && metrics.instanceId !== instanceId)) {
        return null;
      }
      return metrics;
    } catch {
      return null;
    }
  }

  /** Fetch one instance's status, or the sole instance. Multiple instances are ambiguous. */
  async status(instanceId?: string): Promise<DaemonStatus | null> {
    try {
      if (instanceId === undefined) {
        const instances = await this.engines();
        return instances?.length === 1 ? instances[0] : null;
      }
      if (!instanceId.trim()) {
        return null;
      }
      const path = `/v1/engines/${encodeURIComponent(instanceId)}`;
      const res = await this.fetch(path);
      if (!res.ok) {
        return null;
      }
      const status = parseDaemonStatus(await res.text());
      if (!status || (status.instanceId !== undefined && status.instanceId !== instanceId)) {
        return null;
      }
      return status;
    } catch {
      return null;
    }
  }

  /** Read one explicit instance's bounded log slice. */
  async logs(instanceId: string, offset?: number, limit?: number): Promise<DaemonLogs | null> {
    if (!instanceId.trim()) {
      return null;
    }
    try {
      const query = new URLSearchParams();
      if (offset !== undefined) {
        query.set('offset', String(offset));
      }
      if (limit !== undefined) {
        query.set('limit', String(limit));
      }
      const suffix = query.size > 0 ? `?${query.toString()}` : '';
      const path = `/v1/engines/${encodeURIComponent(instanceId)}/logs${suffix}`;
      const res = await this.fetch(path);
      if (!res.ok) {
        return null;
      }
      const body = JSON.parse(await res.text()) as DaemonLogs;
      return typeof body === 'object' && body !== null ? body : null;
    } catch {
      return null;
    }
  }

  /** Stop one explicit instance. An empty ID is rejected without a request. */
  async stop(instanceId: string): Promise<boolean> {
    if (!instanceId.trim()) {
      return false;
    }
    try {
      await this.fetch('/v1/stop', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ instanceId }),
      });
      return true;
    } catch {
      return false;
    }
  }

  /** Explicitly stop every instance on the node. */
  async stopAll(): Promise<boolean> {
    try {
      await this.fetch('/v1/stop', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ all: true }),
      });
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
