// spinloop-managed by spinloop runtime deploy.
import { readFileSync } from 'node:fs';
import { z } from 'zod';

const workspaceSchema = z.object({
  bucket: z.string().min(1),
  prefix: z.string().min(1),
  logsBucket: z.string().optional(),
  logsPrefix: z.string().optional(),
  excludes: z.array(z.string()).optional(),
}).passthrough();

const configSchema = z.object({
  'x-spinloop-managed': z.literal('spinloop runtime deploy'),
  scaffoldContractVersion: z.number().int().positive(),
  runtimeName: z.string().min(1),
  packageName: z.string().min(1),
  systemPrompt: z.string(),
  model: z.string().min(1),
  gatewayUrl: z.string().min(1),
  gatewaySecretArn: z.string().min(1),
  factoryApiUrl: z.string().optional(),
  factoryApiSecretArn: z.string().optional(),
  region: z.string().optional(),
  account: z.string().optional(),
  workspace: workspaceSchema,
  maxIterations: z.number().int().positive().optional(),
  maxTokens: z.number().int().positive().optional(),
  timeoutSeconds: z.number().int().positive().optional(),
  configSha256: z.string().optional(),
}).passthrough();

export type RuntimeConfig = z.infer<typeof configSchema>;
export type WorkspaceConfig = RuntimeConfig['workspace'];
type StringKey = 'model' | 'gatewayUrl' | 'gatewaySecretArn' | 'factoryApiUrl' | 'factoryApiSecretArn' | 'region' | 'account';
type NumberKey = 'maxIterations' | 'maxTokens' | 'timeoutSeconds';

export function parseRuntimeConfig(parsed: unknown): RuntimeConfig {
  const result = configSchema.safeParse(parsed);
  if (!result.success) {
    const details = result.error.issues.map((issue) => issue.path.join('.') + ': ' + issue.message).join('; ');
    throw new Error('invalid spinloop configuration: ' + details);
  }
  return result.data;
}

function loadConfig(): RuntimeConfig {
  let parsed: unknown;
  try {
    parsed = JSON.parse(readFileSync(new URL('../spinloop.config.json', import.meta.url), 'utf8'));
  } catch (error) {
    throw new Error('could not read spinloop.config.json: ' + (error instanceof Error ? error.message : String(error)));
  }
  return parseRuntimeConfig(parsed);
}

// Environment values are read at call time. Empty values have the same
// fallback behaviour as the previous environment-only implementation.
export function configString(envName: string, key: StringKey): string | undefined {
  const environment = process.env[envName];
  if (environment) return environment;
  const value = loadConfig()[key];
  return typeof value === 'string' && value.length > 0 ? value : undefined;
}

export function configNumber(envName: string, key: NumberKey): number | undefined {
  const environment = process.env[envName];
  if (environment) {
    const value = Number(environment);
    return Number.isFinite(value) && value > 0 ? value : undefined;
  }
  return loadConfig()[key];
}

export function configNumberStrict(envName: string, key: NumberKey): number | undefined {
  const environment = process.env[envName];
  if (environment) {
    const value = Number(environment);
    if (!Number.isFinite(value) || value <= 0) throw new Error(envName + ' must be a positive number');
    return value;
  }
  return loadConfig()[key];
}

export function systemPrompt(): string {
  return loadConfig().systemPrompt;
}

export function workspaceConfig(): WorkspaceConfig {
  return loadConfig().workspace;
}

export function workspaceExcludes(input: { workspaceExcludes?: string[] }): string[] {
  return workspaceConfig().excludes ?? input.workspaceExcludes ?? ['node_modules', '.venv'];
}
