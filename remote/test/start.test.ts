import { beforeAll, describe, expect, it } from 'vitest';
import type { DeployConfig } from '../lambda/shared/deploy-config';

// The start Lambda reads its wiring from the environment at import time, so
// stub every required variable before the module loads.
const LAMBDA_ENV = {
  TAG_KEY: 'cloud-vm-llm:managed',
  TAG_VALUE: 'true',
  ENGINE_PORT: '8000',
  AMI_ROLE_TAG_KEY: 'cloud-vm-llm:role',
  AMI_ROLE_TAG_VALUE: 'runtime-ami',
  AMI_RUNNER_TAG_KEY: 'cloud-vm-llm:runner',
  INSTANCE_TYPE: 'g6e.xlarge',
  SUBNET_IDS: 'subnet-test',
  // A single-digit account id: the sanctioned fake that the cloud-identifier
  // guard's 12-digit patterns can never mistake for a real ARN.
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

let buildInferenceUserData: (env: string, cfg: DeployConfig) => string;

beforeAll(async () => {
  Object.assign(process.env, LAMBDA_ENV);
  ({ buildInferenceUserData } = await import('../lambda/start/index'));
});

const LLAMACPP: DeployConfig = {
  runner: 'llamacpp',
  modelId: 'org/model',
  quant: 'Q4_K_M',
  weightsPrefix: 'llamacpp/org/model/Q4_K_M',
  contextSize: 32768,
  servedModelName: 'friendly',
  serveArgs: ['--flash-attn'],
  companions: {},
  spinloopVersion: 'latest',
};

const VLLM: DeployConfig = {
  ...LLAMACPP,
  runner: 'vllm',
  serveArgs: ['--kv-cache-dtype', 'fp8'],
};

describe('buildInferenceUserData', () => {
  it('boots the engine through the spinloop daemon, not a per-runner unit', () => {
    for (const cfg of [LLAMACPP, VLLM]) {
      const data = buildInferenceUserData('prod', cfg);
      expect(data).toContain('spinloop-daemon.service');
      expect(data).toContain('systemctl enable --now spinloop-daemon.service');
      expect(data).toContain('spinloop-nudge.timer');
      expect(data).not.toContain('llama-server.service');
      expect(data).not.toContain('vllm.service');
      expect(data).toContain('spinloop daemon --api-addr 0.0.0.0:4242 --api-token-file');
      // The boot starts no engine: the control plane's start request issues
      // the start on every path, and the daemon's first answer is the boot's
      // signal that its deploy config is stored. Only the crash-nudge script
      // the boot writes may mention /v1/start — that is its own periodic ask.
      const bootTail = data.split('cat >/usr/local/bin/spinloop-nudge')[0];
      expect(bootTail).not.toContain('/v1/start');
    }
  });

  it('installs spinloop at boot, before the daemon unit is written and enabled', () => {
    for (const cfg of [LLAMACPP, VLLM]) {
      const data = buildInferenceUserData('prod', cfg);
      // The release's own checksums gate the install, and the binary lands by
      // rename — an interruption never leaves a partial one in place.
      expect(data).toContain('sha256sum -c');
      expect(data).toContain('install -m 0755 /tmp/spinloop-dl/spinloop /usr/local/bin/spinloop');
      // A re-run against an already-correct install skips the download.
      expect(data).toContain('already installed');
      // The binary must be in place before the unit that runs it is enabled.
      expect(data.indexOf('SPINLOOP_VERSION=')).toBeGreaterThanOrEqual(0);
      expect(data.indexOf('SPINLOOP_VERSION=')).toBeLessThan(data.indexOf('spinloop-daemon.service'));
    }
  });

  it('resolves latest at boot when the deploy config names no pin', () => {
    const data = buildInferenceUserData('prod', LLAMACPP);
    expect(data).toContain("SPINLOOP_VERSION=''");
    expect(data).toContain('api.github.com/repos/spinloop-ai/spinloop/releases/latest');
  });

  it('installs the pinned release directly when the deploy config pins one', () => {
    const data = buildInferenceUserData('prod', { ...LLAMACPP, spinloopVersion: '1.26.1' });
    // A non-empty pin skips the latest lookup at run time; the asset URL is
    // composed from it, re-adding the v the stamped version omits.
    expect(data).toContain("SPINLOOP_VERSION='1.26.1'");
    expect(data).toContain('releases/download/v${SPINLOOP_VERSION}');
  });

  it("keeps the pin out of the daemon's stored deploy config", () => {
    // The pin is a property of the deployment (it drives the boot's install
    // step), not of the engine the daemon serves.
    const data = buildInferenceUserData('prod', { ...LLAMACPP, spinloopVersion: '1.26.1' });
    expect(data).not.toContain('"spinloopVersion"');
  });

  it('pins the daemon config dir so it does not depend on $HOME', () => {
    for (const cfg of [LLAMACPP, VLLM]) {
      const data = buildInferenceUserData('prod', cfg);
      // The unit sets SPINLOOP_CONFIG_DIR and the boot writes the deploy config
      // under it — the same location the daemon then reads.
      expect(data).toContain('Environment=SPINLOOP_CONFIG_DIR=/var/lib/spinloop');
      expect(data).toContain('/var/lib/spinloop/daemon/deploy-config.json');
      expect(data).not.toContain('/root/.config/spinloop');
    }
  });

  it('renders the daemon deploy config with cloud-owned settings resolved', () => {
    const data = buildInferenceUserData('prod', LLAMACPP);
    expect(data).toContain('deploy-config.json');
    expect(data).toContain('"runner": "llamacpp"');
    // The synced local weights file is the model — path-shaped, so the daemon
    // builds --model rather than an HF download.
    expect(data).toContain('"modelId": "/opt/llm/model/model.gguf"');
    expect(data).toContain('"servedModelName": "friendly"');
    expect(data).toContain('"contextSize": 32768');
    for (const arg of ['"--host"', '"0.0.0.0"', '"--port"', '"8000"', '"--api-key-file"', '"/etc/llm/api-key"', '"--flash-attn"']) {
      expect(data).toContain(arg);
    }
    // The daemon switches the metrics endpoint on itself.
    expect(data).not.toContain('--metrics');
  });

  it('names a companion drafter at its synced path', () => {
    const data = buildInferenceUserData('prod', {
      ...LLAMACPP,
      companions: { draft: 'dflash-kquant.gguf' },
    });
    // The deployment owns *where* the drafter is; the source filename never
    // reaches the instance, only the normalised name.
    expect(data).toContain('"--spec-draft-model"');
    expect(data).toContain('"/opt/llm/model/draft.gguf"');
    expect(data).not.toContain('dflash-kquant.gguf');
  });

  it('leaves the command unchanged when no companions are named', () => {
    // The compatibility guarantee: a pre-companion deployment must produce
    // byte-identical boot data.
    const { companions, ...preCompanions } = LLAMACPP;
    expect(buildInferenceUserData('prod', preCompanions as DeployConfig)).toBe(
      buildInferenceUserData('prod', LLAMACPP),
    );
    expect(buildInferenceUserData('prod', LLAMACPP)).not.toContain('--spec-draft-model');
  });

  it('ignores a companion for vllm rather than failing', () => {
    const data = buildInferenceUserData('prod', {
      ...VLLM,
      companions: { draft: 'dflash-kquant.gguf' },
    });
    expect(data).not.toContain('--spec-draft-model');
    expect(data).toContain('"modelId": "/opt/llm/model"');
  });

  it('omits parallel from the rendered deploy config when unset', () => {
    const data = buildInferenceUserData('prod', LLAMACPP);
    expect(data).not.toContain('"parallel"');
  });

  it('carries parallel through to the rendered deploy config when set', () => {
    const data = buildInferenceUserData('prod', { ...LLAMACPP, parallel: 2 });
    expect(data).toContain('"parallel": 2');
  });

  it('renders the vllm deploy config with the model dir and env-file key delivery', () => {
    const data = buildInferenceUserData('prod', VLLM);
    expect(data).toContain('"modelId": "/opt/llm/model"');
    expect(data).toContain('EnvironmentFile=/etc/vllm.env');
    expect(data).toContain('VLLM_API_KEY=$API_KEY');
    for (const arg of ['"--gpu-memory-utilization"', '"0.92"', '"--kv-cache-dtype"', '"fp8"']) {
      expect(data).toContain(arg);
    }
    // The slim AMI ships no CUDA toolkit, so FlashInfer's request-time JIT is
    // unusable; the runner pins the Triton attention backend for every vLLM
    // deployment.
    for (const arg of ['"--attention-backend"', '"TRITON_ATTN"']) {
      expect(data).toContain(arg);
    }
  });

  it('tails the daemon engine log into the runner log group', () => {
    const data = buildInferenceUserData('prod', LLAMACPP);
    expect(data).toContain('/var/lib/spinloop/daemon/engine.log');
    expect(data).toContain('/test/llamacpp');
    expect(data).not.toContain('/var/log/llm/llama-server.log');
  });

  it('fetches the daemon token at boot and writes it root-only, never in the script', () => {
    const data = buildInferenceUserData('prod', LLAMACPP);
    // The token crosses the boot as a shell variable (fetched from the
    // environment's secret by the boot's own secrets step) and lands in a
    // root-only file — never as a literal in the boot script.
    expect(data).toContain('DAEMON_TOKEN');
    expect(data).toContain('/var/lib/spinloop/daemon/token');
    expect(data).not.toContain('daemon-token-test');
    // The daemon authenticates with the file, not a literal, and the nudge
    // script reads the file at runtime.
    expect(data).toContain('--api-token-file');
    expect(data).toContain('TOKEN=$(cat /var/lib/spinloop/daemon/token)');
  });
});
