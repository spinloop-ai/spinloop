import { spawn } from 'node:child_process';
import { createHmac } from 'node:crypto';
import { copyFile, mkdir, mkdtemp, readFile, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

const supportDir = fileURLToPath(new URL('.', import.meta.url));
const sourceTestsDir = fileURLToPath(new URL('../', import.meta.url));
const harnessDir = fileURLToPath(new URL('../../../', import.meta.url));

const productionFiles = [
  'main.ts', 'package.json', 'tsconfig.json', 'gitignore', 'README.md',
  'src/types.ts', 'src/config.ts', 'src/invocation.ts', 'src/keys.ts',
  'src/signal.ts', 'src/workspace.ts', 'src/agent.ts', 'src/shell.ts', 'src/completion.ts',
  'src/main.ts', 'src/model/load.ts',
  'src/domain/attempt.ts', 'src/domain/active-attempts.ts', 'src/domain/signals.ts',
  'src/application/ports.ts', 'src/application/attempt-delivery.ts', 'src/application/attempt-execution.ts',
  'src/infrastructure/http/invocation-schema.ts', 'src/infrastructure/http/server.ts',
];
const defaultTests = [
  'active-attempts.test.ts', 'attempt-execution.test.ts', 'api.test.ts', 'config.test.ts', 'keys.test.ts', 'secret-version.test.ts',
  'security-lifecycle.test.ts', 'signal.test.ts',
];

const packageJson = JSON.parse(await readFile(join(harnessDir, 'package.json'), 'utf8'));
const defaultConfig = {
  'x-spinloop-managed': 'spinloop runtime deploy',
  scaffoldContractVersion: packageJson.scaffoldContractVersion,
  runtimeName: 'strands',
  packageName: 'strands',
  systemPrompt: 'Be concise.',
  model: 'qwen3.6-27b',
  gatewayUrl: 'https://gw.example/v1',
  gatewaySecretArn: 'arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop/runtime/strands/gateway-abc123',
  factoryApiUrl: 'https://factory.example',
  factoryApiSecretArn: 'arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop/runtime/strands/factory-api-abc123',
  region: 'us-east-1',
  account: '123456789012',
  workspace: {
    bucket: 'workspaces', prefix: 'workspaces', logsBucket: 'logs', logsPrefix: 'logs',
  },
  maxIterations: 25,
  maxTokens: 4096,
  timeoutSeconds: 600,
};
const expectedCredential = createHmac('sha256', 'factory-canary')
  .update('spinloop-attempt-completion/v1:attempt-hmac')
  .digest('hex');

const root = await mkdtemp(join(tmpdir(), 'spinloop-harness-test-'));
const appDir = join(root, 'app');
const configPath = join(appDir, 'spinloop.config.json');
const testDir = join(appDir, 'src', '__test__');
const loader = join(testDir, 'support', 'loader.mjs');

async function writeStub(modulePath, fixture) {
  const dir = join(appDir, 'node_modules', ...modulePath.split('/'));
  await mkdir(dir, { recursive: true });
  await writeFile(join(dir, 'package.json'), '{"type":"module","exports":"./index.js"}\n');
  await copyFile(join(supportDir, fixture), join(dir, 'index.js'));
}

async function runNode(files) {
  const args = ['--no-warnings', '--loader', loader, '--test',
    ...files.map((file) => join(testDir, file))];
  await new Promise((resolve, reject) => {
    const child = spawn(process.execPath, args, { cwd: appDir, stdio: 'inherit' });
    child.once('error', reject);
    child.once('exit', (code, signal) => {
      if (code === 0) resolve();
      else reject(new Error(`Node behaviour tests failed (exit ${code ?? signal})`));
    });
  });
}

async function runTests(files, config = defaultConfig) {
  await writeFile(configPath, typeof config === 'string' ? config : JSON.stringify(config, null, 2) + '\n');
  for (const file of files) {
    let body = await readFile(join(sourceTestsDir, file), 'utf8');
    if (file === 'security-lifecycle.test.ts') {
      body = body.replace('__EXPECTED_CREDENTIAL__', JSON.stringify(expectedCredential));
    }
    await writeFile(join(testDir, file), body);
  }
  await runNode(files);
}

try {
  for (const name of productionFiles) {
    const destination = join(appDir, ...name.split('/'));
    await mkdir(dirname(destination), { recursive: true });
    await copyFile(join(harnessDir, ...name.split('/')), destination);
  }
  await mkdir(join(testDir, 'support'), { recursive: true });
  await copyFile(join(supportDir, 'node-loader.mjs'), loader);
  await writeStub('@aws-sdk/client-secrets-manager', 'secrets-manager-stub.js');
  await writeStub('@aws-sdk/client-s3', 's3-stub.js');
  await writeStub('zod', 'zod-stub.js');

  await runTests(defaultTests);

  const fallback = structuredClone(defaultConfig);
  delete fallback.factoryApiUrl;
  delete fallback.factoryApiSecretArn;
  await runTests(['config-fallback.test.ts'], fallback);
  await runTests(['config-malformed.test.ts'], '{not json');

  const configured = structuredClone(defaultConfig);
  configured.workspace.excludes = ['secrets'];
  await runTests(['workspace-excludes.test.ts'], configured);
  const empty = structuredClone(defaultConfig);
  empty.workspace.excludes = [];
  await runTests(['workspace-excludes-empty.test.ts'], empty);
} finally {
  await rm(root, { recursive: true, force: true });
}
