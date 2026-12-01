import { beforeAll, beforeEach, describe, expect, it, vi } from 'vitest';
import type { LambdaFunctionURLEvent } from 'aws-lambda';

// Controlled per test: what the secret's state makes the action, and what the
// Lambda handed it.
const keyCalls: (string | undefined)[] = [];
let keyAction = 'rotated';
const persisted: unknown[] = [];
const gatewaySgCalls: (string | null | undefined)[] = [];
const controlPlaneSgCalls: (string | null | undefined)[] = [];
const daemonTokenCalls: string[] = [];

vi.mock('../lambda/shared/aws', () => ({
  requireEnv: (name: string) => (name === 'ENGINE_PORT' ? '8000' : `stub-${name}`),
  readDeployConfig: vi.fn(),
  writeDeployConfig: vi.fn(async (_param: string, cfg: unknown) => {
    persisted.push(cfg);
  }),
  errorName: (err: unknown) => (err instanceof Error ? err.name : String(err)),
}));

vi.mock('../lambda/shared/environments', () => ({
  environmentFrom: (_q: unknown, body: unknown) => (body as string) ?? 'default',
  deployConfigParam: (env: string) => `/cloud-vm-llm/${env}/deploy-config`,
  baseUrlFor: (ip: string, port: number) => `http://${ip}:${port}/v1`,
  ensureEnvEip: async () => ({ publicIp: '198.51.100.7' }),
  ensureEnvSecurityGroup: async (_env: string, _vpc: string, _port: number, _cidr: string, gatewaySgId?: string | null, controlPlaneSgId?: string | null) => {
    gatewaySgCalls.push(gatewaySgId);
    controlPlaneSgCalls.push(controlPlaneSgId);
  },
  findEnvSecurityGroup: async () => 'sg-1',
  findGatewaySecurityGroupId: async () => 'sg-gateway',
  findControlPlaneSecurityGroupId: async () => 'sg-control-plane',
  ensureEnvDaemonToken: async (env: string) => {
    daemonTokenCalls.push(env);
    return 'created';
  },
  ensureEnvApiKey: async (_env: string, key?: string) => {
    keyCalls.push(key);
    return keyAction;
  },
}));

vi.mock('../lambda/shared/seed', () => ({
  weightsPresent: async () => true,
}));

vi.mock('../lambda/shared/seed/launch', () => ({
  seedInfraFromEnv: () => ({ bucket: 'weights' }),
  buildSeedJob: (cfg: unknown) => ({ seedId: 'llamacpp--m', cfg }),
  launchSeedInstance: async (job: { seedId: string }, _infra: unknown, _opts?: { force?: boolean }) => {
    return { seedId: job.seedId, instanceId: 'i-seed', started: true };
  },
}));

let handler: (event: LambdaFunctionURLEvent) => Promise<{ statusCode: number; body: string }>;

beforeAll(async () => {
  ({ handler } = (await import('../lambda/deploy/index')) as never);
});

const CONFIG = {
  environment: 'glimmer',
  runner: 'llamacpp',
  modelId: 'meta-models/Muse-Glimmer-30B-GGUF',
  quant: 'kquant-dynamic',
  contextSize: 524288,
  servedModelName: 'muse-glimmer-30b',
  serveArgs: [],
  allowedCidr: '203.0.113.7/32',
};

function post(body: Record<string, unknown>): LambdaFunctionURLEvent {
  return {
    requestContext: { http: { method: 'POST' } },
    body: JSON.stringify(body),
    isBase64Encoded: false,
  } as unknown as LambdaFunctionURLEvent;
}

beforeEach(() => {
  keyCalls.length = 0;
  persisted.length = 0;
  keyAction = 'rotated';
  gatewaySgCalls.length = 0;
  controlPlaneSgCalls.length = 0;
  daemonTokenCalls.length = 0;
});

describe('deploy', () => {
  beforeEach(() => {
    gatewaySgCalls.length = 0;
  });

  it('admits the gateway security group alongside the deploying machine', async () => {
    const res = await handler(post(CONFIG));
    expect(res.statusCode).toBe(200);
    expect(gatewaySgCalls).toEqual(['sg-gateway']);
  });

  it('admits the control plane alongside the gateway and the deploying machine', async () => {
    const res = await handler(post(CONFIG));
    expect(res.statusCode).toBe(200);
    expect(controlPlaneSgCalls).toEqual(['sg-control-plane']);
  });

  it('ensures the daemon token and reports its action, never its value', async () => {
    const res = await handler(post(CONFIG));
    expect(res.statusCode).toBe(200);
    expect(daemonTokenCalls).toEqual(['glimmer']);
    const reply = JSON.parse(res.body);
    expect(reply.daemonTokenAction).toBe('created');
    expect(res.body).not.toContain('daemon-token-test');
  });
});

describe('deploy with a supplied key', () => {
  it('stores the key in the environment\'s secret and reports the action', async () => {
    const res = await handler(post({ ...CONFIG, apiKey: 'sk-supplied' }));
    expect(res.statusCode).toBe(200);
    expect(keyCalls).toEqual(['sk-supplied']);
    const reply = JSON.parse(res.body);
    expect(reply.apiKeyAction).toBe('rotated');
    // The action, never the value.
    expect(res.body).not.toContain('sk-supplied');
  });

  it('reports a created key the same way', async () => {
    keyAction = 'created';
    const res = await handler(post({ ...CONFIG, apiKey: 'sk-supplied' }));
    expect(res.statusCode).toBe(200);
    expect(JSON.parse(res.body).apiKeyAction).toBe('created');
  });

  it('never persists the key into the stored deploy-config', async () => {
    // Stored, it would be re-sent on every wake that read the config back.
    await handler(post({ ...CONFIG, apiKey: 'sk-supplied' }));
    expect(persisted).toHaveLength(1);
    expect(persisted[0]).not.toHaveProperty('apiKey');
  });

  it('leaves the secret alone when no key is sent', async () => {
    const res = await handler(post(CONFIG));
    expect(res.statusCode).toBe(200);
    expect(keyCalls).toEqual([undefined]);
    expect(JSON.parse(res.body)).not.toHaveProperty('apiKeyAction');
  });

  it('rejects a non-string apiKey', async () => {
    const res = await handler(post({ ...CONFIG, apiKey: 42 }));
    expect(res.statusCode).toBe(400);
    expect(JSON.parse(res.body).error).toMatch(/apiKey must be a string/);
  });
});
