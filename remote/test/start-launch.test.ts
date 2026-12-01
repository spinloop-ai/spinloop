import { beforeAll, beforeEach, describe, expect, it, vi } from 'vitest';
import type { Context, LambdaFunctionURLEvent, LambdaFunctionURLResult } from 'aws-lambda';
// The wake path: a fresh launch, the daemon answers and the engine serves.
// The daemon and health probes are direct HTTP fetches now, so the tests
// stub the global fetch rather than SSM commands.

// The fresh-launch branch of the start Lambda: with no existing instance it
// launches from the newest baked AMI, provisioning the root volume's gp3
// throughput so the weights sync and the model load run at the volume's real
// ceiling. All AWS calls are stubbed.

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

const fetchMock = vi.fn();
vi.stubGlobal('fetch', fetchMock);

const runShellCommand = vi.fn();
const findManagedInstance = vi.fn();
const getInstance = vi.fn();
const startEngineDaemon = vi.fn();
const runInstance = vi.fn();
const findLatestAmi = vi.fn();
const tagInstance = vi.fn();
const associateEip = vi.fn();
const readDeployConfig = vi.fn();
const findEnvEip = vi.fn();
const findEnvSecurityGroup = vi.fn();
const readEnvApiKey = vi.fn();
const readEnvDaemonToken = vi.fn();

vi.mock('../lambda/shared/aws', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../lambda/shared/aws')>()),
  findManagedInstance: (...args: unknown[]) => findManagedInstance(...args),
  getInstance: (...args: unknown[]) => getInstance(...args),
  startEngineDaemon: (...args: unknown[]) => startEngineDaemon(...args),
  runInstance: (...args: unknown[]) => runInstance(...args),
  findLatestAmi: (...args: unknown[]) => findLatestAmi(...args),
  tagInstance: (...args: unknown[]) => tagInstance(...args),
  associateEip: (...args: unknown[]) => associateEip(...args),
  readDeployConfig: (...args: unknown[]) => readDeployConfig(...args),
  runShellCommand: (...args: unknown[]) => runShellCommand(...args),
}));

vi.mock('../lambda/shared/environments', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../lambda/shared/environments')>()),
  findEnvEip: (...args: unknown[]) => findEnvEip(...args),
  findEnvSecurityGroup: (...args: unknown[]) => findEnvSecurityGroup(...args),
  readEnvApiKey: (...args: unknown[]) => readEnvApiKey(...args),
  readEnvDaemonToken: (...args: unknown[]) => readEnvDaemonToken(...args),
}));

vi.mock('../lambda/shared/seed', () => ({
  // The weights gate asks this on every wake; these tests are about the wake
  // itself, so the weights are always present.
  weightsPresent: async () => true,
}));

// These tests are about the launch itself, so the environment's lock is always free.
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

const wakeEvent = {
  queryStringParameters: { env: 'dev' },
  requestContext: { http: { method: 'POST' } },
} as unknown as LambdaFunctionURLEvent;

const context = { getRemainingTimeInMillis: () => 600_000 } as unknown as Context;

function structured(result: LambdaFunctionURLResult): { statusCode: number; body: string } {
  return result as { statusCode: number; body: string };
}

beforeEach(() => {
  vi.clearAllMocks();
  // A parsed config, whole: the boot script iterates it, and the start's body
  // renders it — a minimal mock would survive neither.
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
  // No boot-failure marker: the wake never reads it (the daemon answers).
  runShellCommand.mockResolvedValue({ status: 'Success', stdout: '' });
  // The daemon answers its status probe, and the engine answers /health 200.
  fetchMock.mockImplementation(async (url: string | URL) => {
    const u = String(url);
    if (u.endsWith('/v1/status')) {
      return new Response(JSON.stringify({ state: 'running' }), { status: 200 });
    }
    if (u.endsWith('/health')) {
      return new Response('', { status: 200 });
    }
    return new Response('', { status: 404 });
  });
  startEngineDaemon.mockResolvedValue(true);
  findManagedInstance.mockResolvedValue(null);
  getInstance.mockResolvedValue({ instanceId: 'i-new', state: 'running', privateIp: '10.0.0.5', launchTime: new Date() });
  runInstance.mockResolvedValue('i-new');
});

describe('fresh launch', () => {
  it('provisions the root volume throughput, at the AMI root size', async () => {
    findLatestAmi.mockResolvedValue({ imageId: 'ami-test1', rootVolumeSizeGb: 80 });

    const result = await handler(wakeEvent, context);
    expect(structured(result).statusCode).toBe(200);

    // EC2 caps gp3 throughput at 0.25 MiB/s per provisioned IOP, so the
    // ceiling throughput needs 4x it in IOPS — 3,000 baseline IOPS with
    // 1,000 MiB/s is rejected with InvalidParameterValue.
    expect(runInstance).toHaveBeenCalledWith(
      expect.objectContaining({
        imageId: 'ami-test1',
        rootVolume: { volumeSize: 80, iops: 4000, throughput: 1000 },
      }),
    );
  });

  it('launches the AMI root as-is when its size is unreadable', async () => {
    findLatestAmi.mockResolvedValue({ imageId: 'ami-test1', rootVolumeSizeGb: 0 });

    const result = await handler(wakeEvent, context);
    expect(structured(result).statusCode).toBe(200);

    const spec = runInstance.mock.calls[0][0] as { rootVolume?: unknown };
    expect(spec.rootVolume).toBeUndefined();
  });

  it('fails retryably when no AMI has been baked', async () => {
    findLatestAmi.mockResolvedValue(null);

    const result = await handler(wakeEvent, context);
    expect(structured(result).statusCode).toBe(503);
    expect(JSON.parse(structured(result).body).state).toBe('no-ami');
    expect(runInstance).not.toHaveBeenCalled();
  });

  it('issues the engine start itself, with the deploy config as its body', async () => {
    findLatestAmi.mockResolvedValue({ imageId: 'ami-test1', rootVolumeSizeGb: 80 });

    const result = await handler(wakeEvent, context);
    expect(structured(result).statusCode).toBe(200);

    // The control plane owns the start on a fresh boot — the boot's user data
    // starts no engine — and the start carries the config it will run.
    expect(startEngineDaemon).toHaveBeenCalledWith(
      expect.anything(),
      expect.stringContaining('"runner": "llamacpp"'),
    );
    const body = startEngineDaemon.mock.calls[0][1] as string;
    expect(body).toContain('"modelId": "/opt/llm/model/model.gguf"');
  });
});

describe('instance type', () => {
  // A fresh launch reads the type from the deploy config; a re-wake never
  // reaches this path, so only these tests exercise the choice.
  it('launches as the deploy config type when it names one', async () => {
    readDeployConfig.mockResolvedValue({
      runner: 'llamacpp',
      modelId: 'org/model',
      quant: 'Q4_K_M',
      weightsPrefix: 'llamacpp/org/model/Q4_K_M',
      contextSize: 32768,
      servedModelName: 'friendly',
      serveArgs: [],
      companions: {},
      spinloopVersion: 'latest',
      instanceType: 'g6e.2xlarge',
    });
    findLatestAmi.mockResolvedValue({ imageId: 'ami-test1', rootVolumeSizeGb: 80 });

    const result = await handler(wakeEvent, context);
    expect(structured(result).statusCode).toBe(200);

    expect(runInstance).toHaveBeenCalledWith(
      expect.objectContaining({ instanceType: 'g6e.2xlarge' }),
    );
  });

  it('launches as the env-var default when the config names none', async () => {
    // The beforeEach config carries no instanceType, so the control plane's
    // default (LAMBDA_ENV.INSTANCE_TYPE) is what the launch uses.
    findLatestAmi.mockResolvedValue({ imageId: 'ami-test1', rootVolumeSizeGb: 80 });

    const result = await handler(wakeEvent, context);
    expect(structured(result).statusCode).toBe(200);

    expect(runInstance).toHaveBeenCalledWith(
      expect.objectContaining({ instanceType: 'g6e.xlarge' }),
    );
  });

  it('names the type it was trying when no AZ has capacity', async () => {
    readDeployConfig.mockResolvedValue({
      runner: 'llamacpp',
      modelId: 'org/model',
      quant: 'Q4_K_M',
      weightsPrefix: 'llamacpp/org/model/Q4_K_M',
      contextSize: 32768,
      servedModelName: 'friendly',
      serveArgs: [],
      companions: {},
      spinloopVersion: 'latest',
      instanceType: 'g6e.2xlarge',
    });
    findLatestAmi.mockResolvedValue({ imageId: 'ami-test1', rootVolumeSizeGb: 80 });
    runInstance.mockRejectedValue(
      Object.assign(new Error('no capacity'), { name: 'InsufficientInstanceCapacity' }),
    );

    const result = await handler(wakeEvent, context);
    const reply = JSON.parse(structured(result).body);
    expect(structured(result).statusCode).toBe(503);
    expect(reply.state).toBe('no-capacity');
    // The reply names the machine it was trying to launch, not a hard-coded one.
    expect(reply.message).toContain('g6e.2xlarge');
  });
});
