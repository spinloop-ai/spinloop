package runtime

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// WriteScaffold writes the spinloop-managed TypeScript application. Existing
// files are replaced only when they carry spinloop's generated-file marker;
// hand-written application code is never overwritten.
func WriteScaffold(project string, opts DeployOptions) error {
	if opts.Name == "" {
		return fmt.Errorf("the runtime name is required for the scaffold")
	}
	if opts.Model == "" || opts.GatewayURL == "" || opts.GatewaySecretArn == "" {
		return fmt.Errorf("the model, gateway endpoint and gateway secret ARN are required for the scaffold")
	}
	dir := filepath.Join(project, "app", opts.Name)
	if err := os.MkdirAll(filepath.Join(dir, "model"), 0o755); err != nil {
		return fmt.Errorf("creating the runtime scaffold directory: %v", err)
	}
	packageName := strings.ToLower(opts.Name)
	packageName = strings.NewReplacer("_", "-", ".", "-").Replace(packageName)
	if packageName == "" {
		packageName = "agent"
	}
	systemPrompt := WorkspaceContract(opts.Instructions)
	files := []generatedFile{
		{path: filepath.Join(dir, "types.ts"), body: typesTS, marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "model", "load.ts"), body: modelLoadTS, marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "workspace.ts"), body: workspaceTS, marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "agent.ts"), body: strings.ReplaceAll(agentTS, "__SYSTEM_PROMPT__", jsString(systemPrompt)), marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "completion.ts"), body: completionTS, marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "main.ts"), body: mainTS, marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "package.json"), body: fmt.Sprintf(packageJSONTemplate, packageName), marker: `"x-spinloop-managed"`},
		{path: filepath.Join(dir, "tsconfig.json"), body: tsconfigJSON, marker: "// spinloop-managed"},
		{path: filepath.Join(dir, ".gitignore"), body: gitignore, marker: "# spinloop-managed"},
		{path: filepath.Join(dir, "README.md"), body: readmeMD, marker: "# spinloop-managed", allowExisting: true},
	}
	for _, file := range files {
		if err := writeGeneratedFile(file.path, file.body, file.marker, file.allowExisting); err != nil {
			return err
		}
	}
	return nil
}

type generatedFile struct {
	path   string
	body   string
	marker string
	// allowExisting preserves documentation written by the AgentCore CLI.
	// Code and configuration still refuse to overwrite hand-written files.
	allowExisting bool
}

func writeGeneratedFile(path, body, marker string, allowExisting ...bool) error {
	if data, err := os.ReadFile(path); err == nil {
		if !strings.Contains(string(data), marker) {
			if len(allowExisting) > 0 && allowExisting[0] {
				return nil
			}
			return fmt.Errorf("refusing to overwrite %s: it is not a spinloop-generated file; choose another runtime name or move the hand-written file", path)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("reading the existing scaffold file %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		return fmt.Errorf("writing %s: %v", path, err)
	}
	return nil
}

func jsString(value string) string {
	data, _ := json.Marshal(value)
	return string(data)
}

const typesTS = `// spinloop-managed by spinloop runtime deploy.
// Attempt identity and claim are required so the factory can fence completion.
export interface AttemptInput {
  attemptId: string;
  claim: string;
  prompt: string;
  factoryApiUrl?: string;
  factoryApiSecretArn: string;
  itemId?: string;
  logKey?: string;
  sessionId?: string;
  workspaceBucket?: string;
  workspacePrefix?: string;
  workspaceExcludes?: string[];
  logBucket?: string;
  logPrefix?: string;
  maxIterations?: number;
  maxTokens?: number;
  timeoutSeconds?: number;
}
`

const modelLoadTS = `// spinloop-managed by spinloop runtime deploy.
import { GetSecretValueCommand, SecretsManagerClient } from '@aws-sdk/client-secrets-manager';
import { OpenAIModel } from '@strands-agents/sdk/models/openai';

let modelPromise: Promise<OpenAIModel> | undefined;

async function gatewayToken(): Promise<string> {
  const secretArn = process.env.SPINLOOP_GATEWAY_SECRET_ARN;
  if (!secretArn) throw new Error('SPINLOOP_GATEWAY_SECRET_ARN is not configured');
  const client = new SecretsManagerClient({});
  const response = await client.send(new GetSecretValueCommand({ SecretId: secretArn }));
  const secret = response.SecretString;
  if (!secret) throw new Error('the gateway secret has no string value');
  // Accept either a plain token or a JSON object with a token field. The value
  // is never logged or written to the deployment package.
  try {
    const parsed = JSON.parse(secret) as { token?: unknown };
    if (typeof parsed.token === 'string') return parsed.token;
  } catch {
    // A plain bearer token is not JSON; use it directly.
  }
  return secret;
}

export function loadModel(): Promise<OpenAIModel> {
  if (!modelPromise) {
    modelPromise = (async () => {
      const modelId = process.env.SPINLOOP_MODEL;
      const baseURL = process.env.SPINLOOP_GATEWAY_URL;
      if (!modelId || !baseURL) throw new Error('the runtime model or gateway URL is not configured');
      return new OpenAIModel({
        api: 'chat',
        modelId,
        // An async setter refreshes the credential instead of freezing a token
        // in the Runtime V2 snapshot.
        apiKey: gatewayToken,
        clientConfig: { baseURL },
      });
    })();
  }
  return modelPromise;
}
`

const workspaceTS = `// spinloop-managed by spinloop runtime deploy.
import { mkdir, mkdtemp, readFile, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join, resolve, sep } from 'node:path';
import { GetObjectCommand, PutObjectCommand, S3Client } from '@aws-sdk/client-s3';
import { tool, type ToolList } from '@strands-agents/sdk';
import { c as createTar, x as extractTar } from 'tar';
import { z } from 'zod';
import type { AttemptInput } from './types.js';

const s3 = new S3Client({});

function missingObject(error: unknown): boolean {
  const candidate = error as { name?: string; $metadata?: { httpStatusCode?: number } };
  return candidate?.name === 'NoSuchKey' || candidate?.name === 'NotFound' || candidate?.$metadata?.httpStatusCode === 404;
}

function snapshotKey(input: AttemptInput): { bucket: string; key: string } {
  const bucket = input.workspaceBucket || process.env.SPINLOOP_WORKSPACE_BUCKET;
  if (!bucket) throw new Error('no S3 workspace bucket is configured');
  if (!input.itemId) throw new Error('the workspace invocation has no item id');
  const prefix = input.workspacePrefix || process.env.SPINLOOP_WORKSPACE_PREFIX || 'workspaces';
  return { bucket, key: prefix.replace(/\/+$/, '') + '/items/' + input.itemId + '.tar.gz' };
}

export interface PreparedWorkspace {
  dir: string;
  sync: () => Promise<void>;
  cleanup: () => Promise<void>;
}

// Mirror the item snapshot into a private scratch directory. The archive is
// kept outside that directory so it can never become workspace content.
export async function prepareWorkspace(input: AttemptInput): Promise<PreparedWorkspace> {
  const bucket = input.workspaceBucket || process.env.SPINLOOP_WORKSPACE_BUCKET;
  if (!bucket) return { dir: '', sync: async () => undefined, cleanup: async () => undefined };
  const work = await mkdtemp(join(tmpdir(), 'spinloop-workspace-'));
  const dir = join(work, 'workspace');
  const archive = join(work, 'snapshot.tar.gz');
  await mkdir(dir, { recursive: true });
  let cleaned = false;
  const cleanup = async () => {
    if (!cleaned) {
      cleaned = true;
      await rm(work, { recursive: true, force: true });
    }
  };
  const { bucket: snapshotBucket, key } = snapshotKey(input);
  try {
    const response = await s3.send(new GetObjectCommand({ Bucket: snapshotBucket, Key: key }));
    if (!response.Body) throw new Error('the workspace snapshot has no body');
    const bytes = await response.Body.transformToByteArray();
    await writeFile(archive, bytes);
    await extractTar({ file: archive, cwd: dir, gzip: true, strict: true, preservePaths: false });
  } catch (error) {
    if (!missingObject(error)) {
      await cleanup();
      throw error;
    }
  }
  let synced = false;
  return {
    dir,
    sync: async () => {
      if (synced) return;
      synced = true;
      const configured = input.workspaceExcludes?.length ? input.workspaceExcludes : ['node_modules', '.venv'];
      const excluded = (filePath: string): boolean => filePath.split('/')
        .filter((part) => part && part !== '.')
        .some((part) => configured.includes(part));
      await createTar({ file: archive, cwd: dir, gzip: true, follow: false, portable: true,
        filter: (filePath) => !excluded(filePath) }, ['.']);
      await s3.send(new PutObjectCommand({ Bucket: snapshotBucket, Key: key, Body: await readFile(archive) }));
    },
    cleanup,
  };
}

export function createWorkspaceTools(input: AttemptInput, root: string): ToolList {
  if (!root) return [];
  const safe = (filePath: string): string => {
    if (filePath.startsWith('/')) throw new Error('workspace paths must be relative');
    const target = resolve(root, filePath);
    if (target !== root && !target.startsWith(root + sep)) throw new Error('workspace path escapes its prefix');
    return target;
  };
  const read = tool({
    name: 'read_workspace_file',
    description: 'Read a text file from this attempt workspace.',
    inputSchema: z.object({ path: z.string().min(1) }),
    callback: async ({ path }) => await readFile(safe(path), 'utf8'),
  });
  const write = tool({
    name: 'write_workspace_file',
    description: 'Write a text file to this attempt workspace.',
    inputSchema: z.object({ path: z.string().min(1), content: z.string() }),
    callback: async ({ path, content }) => {
      const target = safe(path);
      await mkdir(join(target, '..'), { recursive: true });
      await writeFile(target, content);
      return 'wrote ' + path;
    },
  });
  return [read, write];
}
`

const agentTS = `// spinloop-managed by spinloop runtime deploy.
import { Agent } from '@strands-agents/sdk';
import type { AttemptInput } from './types.js';
import { loadModel } from './model/load.js';
import { createWorkspaceTools } from './workspace.js';

const SYSTEM_PROMPT = __SYSTEM_PROMPT__;

function envNumber(name: string): number | undefined {
  const value = Number(process.env[name]);
  return Number.isFinite(value) && value > 0 ? value : undefined;
}

export async function runAgent(input: AttemptInput, workspaceDir?: string): Promise<{ result: string; transcript: string }> {
  const model = await loadModel();
  const tools = createWorkspaceTools(input, workspaceDir || '');
  const agent = new Agent({
    model,
    systemPrompt: SYSTEM_PROMPT,
    tools,
    printer: false,
  });
  const maxIterations = input.maxIterations ?? envNumber('SPINLOOP_MAX_ITERATIONS');
  const maxTokens = input.maxTokens ?? envNumber('SPINLOOP_MAX_TOKENS');
  const timeoutSeconds = input.timeoutSeconds ?? envNumber('SPINLOOP_TIMEOUT_SECONDS');
  const result = await agent.invoke(input.prompt, {
    limits: {
      ...(maxIterations ? { turns: maxIterations } : {}),
      ...(maxTokens ? { outputTokens: maxTokens } : {}),
    },
    ...(timeoutSeconds ? { cancelSignal: AbortSignal.timeout(timeoutSeconds * 1000) } : {}),
  });
  return { result: result.toString(), transcript: JSON.stringify(result.toJSON()) };
}
`

const completionTS = `// spinloop-managed by spinloop runtime deploy.
import { createHmac } from 'node:crypto';
import { GetSecretValueCommand, SecretsManagerClient } from '@aws-sdk/client-secrets-manager';
import { PutObjectCommand, S3Client } from '@aws-sdk/client-s3';
import type { AttemptInput } from './types.js';

const s3 = new S3Client({});
const secrets = new SecretsManagerClient({});
const credentialCache = new Map<string, Promise<string>>();

function secretValue(secret: string): string {
  try {
    const parsed = JSON.parse(secret) as { token?: unknown };
    if (typeof parsed.token === 'string') return parsed.token;
  } catch {
    // The deployment writes a plain random value; a JSON token is also accepted.
  }
  return secret;
}

// Resolve the deployment secret once per attempt and derive the same scoped
// bearer value as the Go factory. Only the ARN crosses the invocation boundary;
// the derived value remains in this process and is never logged or persisted.
export function factoryApiCredential(input: AttemptInput): Promise<string> {
  const cached = credentialCache.get(input.attemptId);
  if (cached) return cached;
  const pending = (async () => {
    const response = await secrets.send(new GetSecretValueCommand({ SecretId: input.factoryApiSecretArn }));
    const secret = response.SecretString;
    if (!secret) throw new Error('the factory API secret has no string value');
    return createHmac('sha256', secretValue(secret))
      .update('spinloop-attempt-completion/v1:' + input.attemptId)
      .digest('hex');
  })();
  credentialCache.set(input.attemptId, pending);
  void pending.catch(() => credentialCache.delete(input.attemptId));
  return pending;
}

export async function heartbeatAttempt(input: AttemptInput, credential?: string): Promise<void> {
  const token = credential ?? await factoryApiCredential(input);
  const base = (input.factoryApiUrl || process.env.SPINLOOP_FACTORY_API_URL || '').replace(/\/+$/, '');
  if (!base) throw new Error('no factory API URL is configured');
  const response = await fetch(base + '/v1/attempts/' + encodeURIComponent(input.attemptId) + '/heartbeat', {
    method: 'POST',
    headers: { authorization: 'Bearer ' + token, 'content-type': 'application/json' },
    body: JSON.stringify({ attemptId: input.attemptId, claim: input.claim }),
    signal: AbortSignal.timeout(10_000),
  });
  if (response.status !== 202) throw new Error('factory API heartbeat failed (' + response.status + ')');
}

export async function writeAttemptLog(
  input: AttemptInput,
  status: 'succeeded' | 'failed',
  transcript: string,
  result: string,
): Promise<string> {
  const bucket = input.logBucket || process.env.SPINLOOP_LOG_BUCKET || input.workspaceBucket || process.env.SPINLOOP_WORKSPACE_BUCKET;
  if (!bucket) throw new Error('no S3 log bucket is configured');
  const prefix = input.logPrefix || process.env.SPINLOOP_LOG_PREFIX || 'logs';
  const relativeKey = input.logKey || 'attempts/' + encodeURIComponent(input.attemptId) + '/transcript.json';
  if (relativeKey.startsWith('/') || relativeKey.split('/').includes('..')) {
    throw new Error('the attempt log key must be relative and remain beneath the log prefix');
  }
  const key = prefix.replace(/\/+$/, '') + '/' + relativeKey;
  await s3.send(new PutObjectCommand({
    Bucket: bucket,
    Key: key,
    Body: JSON.stringify({ attemptId: input.attemptId, claim: input.claim, status, transcript, result,
      logLocation: 's3://' + bucket + '/' + key }),
    ContentType: 'application/json',
  }));
  return 's3://' + bucket + '/' + key;
}

// completeAttempt uses the same idempotency key and body on every retry. A
// lost response therefore cannot cause a second state transition. It never
// logs the attempt credential or reads DynamoDB directly.
export async function completeAttempt(
  input: AttemptInput,
  status: 'succeeded' | 'failed',
  result: string,
  logLocation: string,
  credential?: string,
): Promise<void> {
  const token = credential ?? await factoryApiCredential(input);
  const base = (input.factoryApiUrl || process.env.SPINLOOP_FACTORY_API_URL || '').replace(/\/+$/, '');
  if (!base) throw new Error('no factory API URL is configured');
  const url = base + '/v1/attempts/' + encodeURIComponent(input.attemptId) + '/completion';
  const body = JSON.stringify({ attemptId: input.attemptId, claim: input.claim, status, result, logLocation });
  for (let attempt = 0; ; attempt += 1) {
    let response: Response;
    try {
      response = await fetch(url, {
        method: 'POST',
        headers: {
          authorization: 'Bearer ' + token,
          'content-type': 'application/json',
          'idempotency-key': input.attemptId,
        },
        body,
        signal: AbortSignal.timeout(10_000),
      });
    } catch {
      // Keep the same body and idempotency key while the factory is unavailable.
      // The heartbeat remains active until this background task reaches finally.
      await new Promise((resolve) => setTimeout(resolve, Math.min(250 * 2 ** Math.min(attempt, 6), 5000)));
      continue;
    }
    if (response.status === 200 || response.status === 202) return;
    // Authentication, stale-attempt and unknown-attempt responses are not
    // transient. Do not retry them or include the response body in an error.
    if ([400, 401, 403, 404, 409].includes(response.status)) {
      throw new Error('factory API refused completion (' + response.status + ')');
    }
    await new Promise((resolve) => setTimeout(resolve, Math.min(250 * 2 ** Math.min(attempt, 6), 5000)));
  }
}
`

const mainTS = `// spinloop-managed by spinloop runtime deploy.
// This is the AgentCore HTTP Runtime V2 contract. The server is intentionally
// small and explicit: /invocations acknowledges before the Strands loop starts.
import { createServer } from 'node:http';
import { z } from 'zod';
import { runAgent } from './agent.js';
import { completeAttempt, factoryApiCredential, heartbeatAttempt, writeAttemptLog } from './completion.js';
import { prepareWorkspace, type PreparedWorkspace } from './workspace.js';
import type { AttemptInput } from './types.js';

const invocationSchema = z.object({
  attemptId: z.string().min(1),
  claim: z.string().min(1),
  prompt: z.string().min(1),
  factoryApiUrl: z.string().url().optional(),
  factoryApiSecretArn: z.string().min(1),
  itemId: z.string().optional(),
  logKey: z.string().min(1).optional(),
  sessionId: z.string().optional(),
  workspaceBucket: z.string().optional(),
  workspacePrefix: z.string().optional(),
  workspaceExcludes: z.array(z.string().min(1)).optional(),
  logBucket: z.string().optional(),
  logPrefix: z.string().optional(),
  maxIterations: z.number().int().positive().optional(),
  maxTokens: z.number().int().positive().optional(),
  timeoutSeconds: z.number().int().positive().optional(),
}).passthrough();

const activeAttempts = new Map<string, number>();
let lastHealth = 'Healthy';
let lastHealthUpdate = 0;

function healthPayload(): Record<string, unknown> {
  let busy = 0;
  for (const count of activeAttempts.values()) busy += count;
  const status = busy > 0 ? 'HealthyBusy' : 'Healthy';
  const payload: Record<string, unknown> = { status };
  let changed = false;
  if (status !== lastHealth) {
    lastHealth = status;
    lastHealthUpdate = Math.floor(Date.now() / 1000);
    changed = true;
  }
  if (changed) payload.time_of_last_update = lastHealthUpdate;
  return payload;
}

function addAsyncTask(attemptId: string): void {
  activeAttempts.set(attemptId, (activeAttempts.get(attemptId) ?? 0) + 1);
  healthPayload();
}

function completeAsyncTask(attemptId: string): void {
  const count = activeAttempts.get(attemptId) ?? 0;
  if (count <= 1) activeAttempts.delete(attemptId);
  else activeAttempts.set(attemptId, count - 1);
  healthPayload();
}

function sendJson(res: import('node:http').ServerResponse, status: number, body: unknown): void {
  res.writeHead(status, { 'content-type': 'application/json' });
  res.end(JSON.stringify(body));
}

async function readBody(req: import('node:http').IncomingMessage): Promise<string> {
  let body = '';
  for await (const chunk of req) {
    body += chunk.toString();
    if (body.length > 1_000_000) throw new Error('invocation body is too large');
  }
  return body;
}

function redact(error: unknown, credential?: string): string {
  let message = error instanceof Error ? error.message : String(error);
  if (credential) message = message.split(credential).join('[redacted]');
  return message;
}

async function failAttempt(input: AttemptInput, error: unknown, credential?: string): Promise<void> {
  const message = redact(error, credential);
  let logLocation = '';
  try {
    logLocation = await writeAttemptLog(input, 'failed', JSON.stringify({ error: message }), message);
  } catch {
    // The durable attempt remains recoverable when the log store is down.
  }
  try {
    await completeAttempt(input, 'failed', message, logLocation, credential);
  } catch {
    // The factory can recover the attempt; do not claim remote termination.
  }
}

async function runAttempt(input: AttemptInput): Promise<void> {
  let credential: string | undefined;
  try {
    // Resolve once so retries use the same bearer value and redaction never
    // needs the raw invocation payload. A failed read is retried by completion.
    credential = await factoryApiCredential(input);
  } catch {
    // The agent can still produce a transcript; completion will retry the read.
  }
  let workspace: PreparedWorkspace | undefined;
  const heartbeat = (): void => {
    void heartbeatAttempt(input, credential).catch(() => undefined);
  };
  heartbeat();
  const heartbeatTimer = setInterval(heartbeat, 30_000);
  try {
    let outcome: { result: string; transcript: string };
    try {
      workspace = await prepareWorkspace(input);
      outcome = await runAgent(input, workspace.dir);
    } catch (error) {
      // Mirror-in and agent failures never sync a partial workspace back.
      await failAttempt(input, error, credential);
      return;
    }
    let logLocation: string;
    try {
      // Write the durable final transcript before committing the workspace. If
      // this write fails, the attempt fails without publishing partial changes.
      logLocation = await writeAttemptLog(input, 'succeeded', outcome.transcript, outcome.result);
    } catch (error) {
      await failAttempt(input, error, credential);
      return;
    }
    try {
      // A clean agent result and its transcript are the workspace commit
      // boundary. A sync failure leaves the last good snapshot in place.
      await workspace.sync();
    } catch (error) {
      await failAttempt(input, error, credential);
      return;
    }
    try {
      await completeAttempt(input, 'succeeded', outcome.result, logLocation, credential);
    } catch {
      // Non-transient refusal leaves the durable attempt authoritative. The
      // factory can recover a lost response from the final transcript.
    }
  } finally {
    clearInterval(heartbeatTimer);
    if (workspace) await workspace.cleanup();
    completeAsyncTask(input.attemptId);
  }
}

async function handleRequest(req: import('node:http').IncomingMessage, res: import('node:http').ServerResponse): Promise<void> {
  if (req.method === 'GET' && req.url === '/ping') {
    sendJson(res, 200, healthPayload());
    return;
  }
  if (req.method !== 'POST' || req.url !== '/invocations') {
    sendJson(res, 404, { error: 'not found' });
    return;
  }
  let body: string;
  try {
    body = await readBody(req);
  } catch {
    sendJson(res, 413, { error: 'invocation body is too large' });
    return;
  }
  let input: AttemptInput;
  try {
    input = invocationSchema.parse(JSON.parse(body)) as AttemptInput;
  } catch {
    sendJson(res, 400, { error: 'invalid invocation' });
    return;
  }
  addAsyncTask(input.attemptId);
  sendJson(res, 202, { status: 'accepted', attemptId: input.attemptId });
  // Start only after the acceptance response has been handed to the runtime.
  setImmediate(() => {
    void runAttempt(input).catch(() => undefined);
  });
}

const port = Number(process.env.PORT || 8080);
const server = createServer((req, res) => {
  void handleRequest(req, res).catch(() => {
    if (!res.headersSent) sendJson(res, 500, { error: 'internal error' });
    else res.end();
  });
});
server.listen(port, '0.0.0.0');
`

const packageJSONTemplate = `{
  "name": "%s",
  "version": "0.1.0",
  "private": true,
  "type": "module",
  "main": "main.ts",
  "engines": {
    "node": "22.x"
  },
  "x-spinloop-managed": "spinloop runtime deploy",
  "scripts": {
    "build": "tsc --noEmit",
    "dev": "tsx watch main.ts",
    "start": "tsx main.ts"
  },
  "dependencies": {
    "@aws-sdk/client-s3": "^3.900.0",
    "@aws-sdk/client-secrets-manager": "^3.900.0",
    "@strands-agents/sdk": "^1.30.0",
    "openai": "^6.7.0",
    "tar": "^7.4.3",
    "tsx": "^4.19.0",
    "zod": "^4.4.3"
  },
  "devDependencies": {
    "@types/node": "^22.0.0",
    "@types/tar": "^6.1.13",
    "typescript": "^5.6.0"
  }
}
`

const tsconfigJSON = `// spinloop-managed by spinloop runtime deploy.
{
  "compilerOptions": {
    "target": "ES2022",
    "module": "NodeNext",
    "moduleResolution": "NodeNext",
    "strict": true,
    "esModuleInterop": true,
    "skipLibCheck": true,
    "forceConsistentCasingInFileNames": true,
    "resolveJsonModule": true,
    "declaration": false,
    "sourceMap": true,
    "outDir": "dist",
    "rootDir": ".",
    "types": ["node"],
    "noEmit": true
  },
  "include": ["**/*.ts"],
  "exclude": ["node_modules", "dist"]
}
`

const gitignore = `# spinloop-managed by spinloop runtime deploy.
node_modules/
dist/
.env
.env.*
`

const readmeMD = `# spinloop-managed custom Runtime V2 agent

This application is generated by spinloop runtime deploy. It serves
POST /invocations and GET /ping on port 8080 (or PORT). Invocation
acceptance is asynchronous; the factory completion API is the durable
completion boundary. Do not add credentials to this directory.

Run npm install, then agentcore build and agentcore deploy from the
containing AgentCore project.
`
