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
	if err := ValidateDeployOptions(opts); err != nil {
		return err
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
		{path: filepath.Join(dir, "invocation.ts"), body: invocationTS, marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "keys.ts"), body: keysTS, marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "signal.ts"), body: signalTS, marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "model", "load.ts"), body: modelLoadTS, marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "workspace.ts"), body: workspaceTS, marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "agent.ts"), body: strings.ReplaceAll(agentTS, "__SYSTEM_PROMPT__", jsString(systemPrompt)), marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "completion.ts"), body: completionTS, marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "main.ts"), body: mainTS, marker: "// spinloop-managed"},
		{path: filepath.Join(dir, "package.json"), body: fmt.Sprintf(packageJSONTemplate, packageName, ScaffoldContractVersion), marker: `"x-spinloop-managed"`},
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
  // Either value may come from the deployment environment or, when no
  // deployment value exists, from the factory's validated attempt payload.
  factoryApiUrl?: string;
  factoryApiSecretArn?: string;
  // The exact secret version whose value produced this attempt's credential.
  factoryApiSecretVersion?: string;
  itemId?: string;
  logKey?: string;
  sessionId?: string;
  // Assigned by the HTTP runtime for each accepted invocation. It is not
  // supplied by the factory and is never a credential.
  deliveryId?: string;
  workspaceBucket?: string;
  workspacePrefix?: string;
  workspaceExcludes?: string[];
  logBucket?: string;
  logPrefix?: string;
  // Set by the runtime before the staging intent and final transcript. It is
  // carried in both so the factory can reconcile or promote the exact object.
  stagedWorkspaceLocation?: string;
  maxIterations?: number;
  maxTokens?: number;
  timeoutSeconds?: number;
}
`

const invocationTS = `// spinloop-managed by spinloop runtime deploy.
import { randomUUID } from 'node:crypto';
import { BlockList, isIP } from 'node:net';
import type { AttemptInput } from './types.js';

// Runtime V2 snapshots can reuse a process-wide entropy cache. Ask for OS
// entropy for every delivery identity so a snapshot cannot replay a UUID.
export function runtimeUUID(): string {
  return randomUUID({ disableEntropyCache: true });
}

// Credentials are registered as they are resolved, never persisted. Redaction
// covers raw Secrets Manager values, parsed tokens and derived bearer values.
const credentialValues = new Set<string>();

export function registerCredential(value: string): void {
  if (value) credentialValues.add(value);
}

function credentialVariants(value: string): string[] {
  const variants = new Set<string>([value]);
  try { variants.add(encodeURIComponent(value)); } catch { /* opaque value */ }
  const escaped = JSON.stringify(value);
  if (escaped.length >= 2) variants.add(escaped.slice(1, -1));
  return [...variants].filter((item) => item.length > 0).sort((a, b) => b.length - a.length);
}

export function redactCredentials(error: unknown, ...explicit: Array<string | undefined>): string {
  let message = error instanceof Error ? error.message : String(error);
  const values = new Set<string>(credentialValues);
  for (const value of explicit) {
    if (value) {
      values.add(value);
      credentialValues.add(value);
    }
  }
  const variants = [...values].flatMap(credentialVariants).sort((a, b) => b.length - a.length);
  for (const variant of variants) message = message.split(variant).join('[redacted]');
  return message;
}

function containsCredential(value: string): boolean {
  const variants = [...credentialValues].flatMap(credentialVariants);
  return variants.some((variant) => value.includes(variant));
}

function assertSafeResultKey(key: string): void {
  // Renaming a key can collide with another key and changes the agent's result
  // contract. Refuse that unsafe evidence instead of silently rewriting it.
  if (containsCredential(key)) throw new Error('the attempt result contains a credential in an object key');
}

// Canonicalization sorts keys but never renames them or changes value types.
function canonicalize(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(canonicalize);
  if (value && typeof value === 'object') {
    const record = value as Record<string, unknown>;
    const result: Record<string, unknown> = {};
    for (const key of Object.keys(record).sort()) {
      assertSafeResultKey(key);
      result[key] = canonicalize(record[key]);
    }
    return result;
  }
  return value;
}

// Redaction is a separate, structure-preserving pass. String values retain
// their type; object keys are checked rather than rewritten.
function redactResult(value: unknown): unknown {
  if (typeof value === 'string') return redactCredentials(value);
  if (Array.isArray(value)) return value.map(redactResult);
  if (value && typeof value === 'object') {
    const record = value as Record<string, unknown>;
    const result: Record<string, unknown> = {};
    for (const key of Object.keys(record)) {
      assertSafeResultKey(key);
      result[key] = redactResult(record[key]);
    }
    return result;
  }
  return value;
}

// Use one deterministic JSON encoding for transcripts, S3 evidence and API
// bodies. Redaction happens before serialization and never renames keys.
export function canonicalJSON(value: unknown): string {
  const encoded = JSON.stringify(canonicalize(redactResult(value)));
  if (encoded === undefined) throw new Error('the attempt result is not JSON serializable');
  return encoded;
}

// A result may be plain text or an already encoded JSON value. Both the log and
// completion path parse it through this same helper before serialization. The
// fallback is redacted too, so a primitive can never leak on a later encode.
export function parseJSONResult(result: string): unknown {
  let parsed: unknown;
  try { parsed = JSON.parse(result); } catch { return redactCredentials(result); }
  return redactResult(canonicalize(parsed));
}

export function canonicalTranscript(transcript: string): string {
  let parsed: unknown;
  try { parsed = JSON.parse(transcript); } catch { return redactCredentials(transcript); }
  return canonicalJSON(parsed);
}

// Freeze one canonical outcome for every later log and completion write, so
// they start from the same value rather than independently parsing SDK result
// representations.
export function canonicalOutcome(result: string, transcript: string): { result: string; transcript: string } {
  return { result: canonicalJSON(parseJSONResult(result)), transcript: canonicalTranscript(transcript) };
}

export function effectiveTimeoutSeconds(input: Pick<AttemptInput, 'timeoutSeconds'>): number | undefined {
  const configured = input.timeoutSeconds ?? process.env.SPINLOOP_TIMEOUT_SECONDS;
  if (configured === undefined || configured === '') return undefined;
  const seconds = Number(configured);
  if (!Number.isFinite(seconds) || seconds <= 0) {
    throw new Error('SPINLOOP_TIMEOUT_SECONDS must be a positive number');
  }
  return seconds;
}

export function invocationTimeoutSignal(input: Pick<AttemptInput, 'timeoutSeconds'>): AbortSignal | undefined {
  const seconds = effectiveTimeoutSeconds(input);
  return seconds === undefined ? undefined : AbortSignal.timeout(Math.max(1, Math.ceil(seconds * 1000)));
}

const unsafeFactoryHosts = new BlockList();
for (const [network, prefix] of [
  ['0.0.0.0', 8], ['10.0.0.0', 8], ['100.64.0.0', 10], ['127.0.0.0', 8],
  ['169.254.0.0', 16], ['172.16.0.0', 12], ['192.168.0.0', 16],
  ['224.0.0.0', 4], ['240.0.0.0', 4],
] as const) unsafeFactoryHosts.addSubnet(network, prefix, 'ipv4');
for (const [network, prefix] of [
  ['::', 128], ['::1', 128], ['::ffff:0:0', 96], ['fe80::', 10],
  ['fc00::', 7], ['ff00::', 8],
] as const) unsafeFactoryHosts.addSubnet(network, prefix, 'ipv6');

export function isUnsafeFactoryHost(hostname: string): boolean {
  const host = hostname.toLowerCase().replace(/^\[|\]$/g, '');
  if (!host || host.endsWith('.')) return true;
  if (host === 'localhost' || host.endsWith('.localhost') ||
      host === 'localhost.localdomain' || host === 'ip6-localhost' || host === 'ip6-loopback' ||
      host === 'metadata.google.internal') return true;
  const family = isIP(host);
  if (family === 4) return unsafeFactoryHosts.check(host, 'ipv4');
  if (family === 6) return unsafeFactoryHosts.check(host, 'ipv6');
  // DNS resolution is deliberately not performed here: an invocation must not
  // trigger network access merely to validate its destination.
  return false;
}

function assertSafeURLPath(path: string): void {
  for (const segment of path.split('/')) {
    let decoded = segment;
    try { decoded = decodeURIComponent(segment); } catch { throw new Error('the factory API URL has invalid encoding'); }
    if (decoded === '.' || decoded === '..' || /[\\/]/.test(decoded)) {
      throw new Error('the factory API URL contains a dot segment or encoded separator');
    }
  }
}

function parseFactoryURL(raw: string, invocationSupplied = false): URL {
  if (!raw || !/^https?:\/\//i.test(raw) || /[\\\s\x00]/.test(raw)) {
    throw new Error('the factory API URL is unsafe');
  }
  let parsed: URL;
  try { parsed = new URL(raw); } catch { throw new Error('the factory API URL is not absolute'); }
  if (!['http:', 'https:'].includes(parsed.protocol) || !parsed.hostname || parsed.username || parsed.password || parsed.search || parsed.hash) {
    throw new Error('the factory API URL must be HTTP(S) without userinfo, query or fragment');
  }
  if (invocationSupplied && isUnsafeFactoryHost(parsed.hostname)) {
    throw new Error('the invocation factory API URL names an unsafe host');
  }
  const authority = raw.slice(raw.indexOf('://') + 3);
  const slash = authority.indexOf('/');
  if (slash >= 0) assertSafeURLPath(authority.slice(slash).split(/[?#]/, 1)[0]);
  assertSafeURLPath(parsed.pathname);
  return parsed;
}

function canonicalFactoryURL(raw: string, invocationSupplied = false): string {
  const parsed = parseFactoryURL(raw, invocationSupplied);
  return parsed.origin + parsed.pathname.replace(/\/+$/, '');
}

// Deployment environment is authoritative. A payload may repeat the same value
// for compatibility, but a different host, path or secret reference is rejected.
export function factoryAPIBase(input: AttemptInput): string {
  const deployed = process.env.SPINLOOP_FACTORY_API_URL || '';
  if (!deployed && !input.factoryApiUrl) throw new Error('no factory API URL is configured');
  if (input.factoryApiUrl) {
    // Every invocation-supplied URL is checked, even when a deployment URL is
    // present. A deployment-owned local endpoint is only used when the payload
    // does not attempt to override it.
    const invocation = canonicalFactoryURL(input.factoryApiUrl, true);
    if (deployed && invocation !== canonicalFactoryURL(deployed)) {
      throw new Error('the invocation factory API URL does not match the deployment');
    }
    if (!deployed) return invocation;
  }
  return canonicalFactoryURL(deployed);
}

export function deploymentGatewayURL(): string {
  const raw = process.env.SPINLOOP_GATEWAY_URL || '';
  if (!raw) throw new Error('no deployment-owned gateway URL is configured');
  return canonicalFactoryURL(raw);
}

const secretARNPattern = /^arn:(aws|aws-us-gov|aws-cn):secretsmanager:([a-z]{2}(?:-[a-z0-9]+)+-[0-9]+):([0-9]{12}):secret:spinloop\/runtime\/([A-Za-z][A-Za-z0-9_]{0,47})\/(gateway|factory-api)-([A-Za-z0-9]+)$/;

function validateSecretArn(raw: string, kind: 'gateway' | 'factory-api'): string {
  const match = secretARNPattern.exec(raw);
  if (!match || match[5] !== kind) throw new Error('the ' + kind + ' secret ARN is invalid');
  const runtimeName = process.env.SPINLOOP_RUNTIME_NAME;
  const region = process.env.SPINLOOP_REGION;
  const account = process.env.SPINLOOP_ACCOUNT;
  if ((runtimeName && match[4] !== runtimeName) || (region && match[2] !== region) || (account && match[3] !== account)) {
    throw new Error('the ' + kind + ' secret ARN does not match the deployment identity');
  }
  return raw;
}

export function factorySecretArn(input: AttemptInput): string {
  const deployed = process.env.SPINLOOP_FACTORY_API_SECRET_ARN || '';
  const candidate = deployed || input.factoryApiSecretArn || '';
  if (!candidate) throw new Error('no factory API secret ARN is configured');
  if (deployed && input.factoryApiSecretArn && input.factoryApiSecretArn !== deployed) {
    throw new Error('the invocation factory secret ARN does not match the deployment');
  }
  return validateSecretArn(candidate, 'factory-api');
}

export function deploymentSecretArn(kind: 'gateway' | 'factory-api'): string {
  const raw = kind === 'gateway' ? process.env.SPINLOOP_GATEWAY_SECRET_ARN || '' : process.env.SPINLOOP_FACTORY_API_SECRET_ARN || '';
  if (!raw) throw new Error('no deployment-owned ' + kind + ' secret ARN is configured');
  return validateSecretArn(raw, kind);
}

// The outer map is attempt identity; the inner map is the secret reference and
// optional version tuple. Rotation therefore cannot reuse a promise derived
// from an older secret version.
export class AttemptCredentialCache {
  private readonly attempts = new Map<string, Map<string, Promise<string>>>();

  get(attemptId: string, secretRef: string): Promise<string> | undefined {
    return this.attempts.get(attemptId)?.get(secretRef);
  }

  set(attemptId: string, secretRef: string, pending: Promise<string>): void {
    let references = this.attempts.get(attemptId);
    if (!references) {
      references = new Map<string, Promise<string>>();
      this.attempts.set(attemptId, references);
    }
    references.set(secretRef, pending);
    void pending.catch(() => {
      if (references?.get(secretRef) === pending) {
        references.delete(secretRef);
        if (references.size === 0 && this.attempts.get(attemptId) === references) {
          this.attempts.delete(attemptId);
        }
      }
    });
  }

  clear(attemptId: string): void {
    this.attempts.delete(attemptId);
  }
}
`

const keysTS = `// spinloop-managed by spinloop runtime deploy.
import type { AttemptInput } from './types.js';

// Go's net/url.PathEscape uses encodePathSegment semantics. In particular it
// leaves $&+:=@ alone but escapes !'()* and every slash. The generic URI-
// component encoder has different ASCII rules and produces different S3 keys.
export function pathEscape(value: string): string {
  let encoded = '';
  for (const byte of new TextEncoder().encode(value)) {
    const char = String.fromCharCode(byte);
    const alphaNumeric = byte >= 0x30 && byte <= 0x39 ||
      byte >= 0x41 && byte <= 0x5a || byte >= 0x61 && byte <= 0x7a;
    if (alphaNumeric || '-_.~'.includes(char) || '$&+:=@'.includes(char)) {
      encoded += char;
    } else {
      encoded += '%' + byte.toString(16).toUpperCase().padStart(2, '0');
    }
  }
  return encoded;
}

// This is the one relative S3 key rule used by workspace, staging and log
// writes. Dot segments are rejected even when percent-encoded; S3 does not
// normalize them, but another caller might.
export function validateS3Key(key: string): void {
  if (!key || key.startsWith('/') || key.includes('\\') || /[\x00-\x1f\x7f]/.test(key)) {
    throw new Error('the S3 key is not a safe relative key');
  }
  for (const segment of key.split('/')) {
    if (!segment || segment === '.' || segment === '..') {
      throw new Error('the S3 key contains an empty or dot segment');
    }
    let decoded = segment;
    try { decoded = decodeURIComponent(segment); } catch { throw new Error('the S3 key has invalid percent encoding'); }
    if (decoded === '.' || decoded === '..' || /[\\/]/.test(decoded)) {
      throw new Error('the S3 key contains an encoded dot segment or separator');
    }
  }
}

export function normalizeS3Prefix(prefix: string, fallback: string): string {
  const normalized = prefix.replace(/^\/+|\/+$/g, '') || fallback;
  validateS3Key(normalized);
  return normalized;
}

export function joinS3Key(prefix: string, relative: string): string {
  validateS3Key(relative);
  if (!prefix) return relative;
  const normalized = normalizeS3Prefix(prefix, '');
  const key = normalized + '/' + relative;
  validateS3Key(key);
  return key;
}

function deploymentValue(deployed: string | undefined, supplied: string | undefined, label: string): string {
  if (deployed !== undefined && supplied !== undefined && supplied !== deployed) {
    throw new Error('the invocation ' + label + ' does not match the deployment');
  }
  return deployed ?? supplied ?? '';
}

export function workspaceBucketAndPrefix(input: AttemptInput): { bucket: string; prefix: string } {
  const deployedBucket = process.env.SPINLOOP_WORKSPACE_BUCKET;
  const bucket = deploymentValue(deployedBucket, input.workspaceBucket, 'workspace bucket');
  if (!bucket) throw new Error('no S3 workspace bucket is configured');
  const deployedPrefix = process.env.SPINLOOP_WORKSPACE_PREFIX;
  const prefix = normalizeS3Prefix(deployedPrefix ?? input.workspacePrefix ?? '', 'workspaces');
  if (deployedPrefix !== undefined && input.workspacePrefix !== undefined &&
      normalizeS3Prefix(input.workspacePrefix, 'workspaces') !== prefix) {
    throw new Error('the invocation workspace prefix does not match the deployment');
  }
  return { bucket, prefix };
}

export function logBucketAndPrefix(input: AttemptInput): { bucket: string; prefix: string } {
  const deployedBucket = process.env.SPINLOOP_LOG_BUCKET;
  const suppliedBucket = deployedBucket === undefined ?
    input.logBucket || input.workspaceBucket || process.env.SPINLOOP_WORKSPACE_BUCKET : input.logBucket;
  const bucket = deploymentValue(deployedBucket, suppliedBucket, 'log bucket');
  if (!bucket) throw new Error('no S3 log bucket is configured');
  const deployedPrefix = process.env.SPINLOOP_LOG_PREFIX;
  const prefix = normalizeS3Prefix(deployedPrefix ?? input.logPrefix ?? '', 'logs');
  if (deployedPrefix !== undefined && input.logPrefix !== undefined &&
      normalizeS3Prefix(input.logPrefix, 'logs') !== prefix) {
    throw new Error('the invocation log prefix does not match the deployment');
  }
  return { bucket, prefix };
}

export function stagingSnapshotKey(input: AttemptInput): { bucket: string; key: string } {
  const { bucket, prefix } = workspaceBucketAndPrefix(input);
  for (const [name, value] of [['item', input.itemId], ['attempt', input.attemptId], ['claim', input.claim]] as const) {
    if (!value || value === '.' || value === '..') {
      throw new Error('the workspace invocation has an unsafe ' + name + ' identity');
    }
  }
  const relative = 'staging/' + pathEscape(input.itemId!) + '/' +
    pathEscape(input.attemptId) + '/' + pathEscape(input.claim) + '.tar.gz';
  return { bucket, key: joinS3Key(prefix, relative) };
}

export function stagingWorkspaceLocation(input: AttemptInput): string {
  const snapshot = stagingSnapshotKey(input);
  return 's3://' + snapshot.bucket + '/' + snapshot.key;
}

export function validateStagedWorkspaceLocation(input: AttemptInput, location: string): { bucket: string; key: string } {
  const expected = stagingWorkspaceLocation(input);
  if (location !== expected) throw new Error('the transcript workspace location is not the immutable staging object');
  const configured = workspaceBucketAndPrefix(input);
  if (!location.startsWith('s3://')) throw new Error('the workspace pointer is not an S3 URI');
  const withoutScheme = location.slice('s3://'.length);
  const slash = withoutScheme.indexOf('/');
  const bucket = slash < 0 ? '' : withoutScheme.slice(0, slash);
  const key = slash < 0 ? '' : withoutScheme.slice(slash + 1);
  validateS3Key(key);
  if (!bucket || bucket !== configured.bucket || !key.startsWith(configured.prefix + '/')) {
    throw new Error('the workspace pointer is outside the configured destination');
  }
  return { bucket, key };
}

export function parseS3Location(location: string, configured: { bucket: string; prefix: string }): { bucket: string; key: string } {
  if (!location.startsWith('s3://')) throw new Error('the workspace pointer is not an S3 URI');
  const withoutScheme = location.slice('s3://'.length);
  const slash = withoutScheme.indexOf('/');
  const bucket = slash < 0 ? '' : withoutScheme.slice(0, slash);
  const key = slash < 0 ? '' : withoutScheme.slice(slash + 1);
  validateS3Key(key);
  if (!bucket || bucket !== configured.bucket || !key.startsWith(configured.prefix + '/')) {
    throw new Error('the workspace pointer is outside the configured destination');
  }
  return { bucket, key };
}

`

const signalTS = `// spinloop-managed by spinloop runtime deploy.

export function throwIfAborted(signal?: AbortSignal): void {
  if (signal?.aborted) throw signal.reason ?? new Error('the operation was aborted');
}

// Some Node and SDK operations do not accept an AbortSignal. Racing those
// promises still bounds the caller, while the operation's own abortSignal (when
// available) provides cancellation underneath.
export async function withinSignal<T>(promise: Promise<T>, signal?: AbortSignal): Promise<T> {
  if (!signal) return await promise;
  let listener: (() => void) | undefined;
  const aborted = new Promise<never>((_, reject) => {
    listener = () => reject(signal.reason ?? new Error('the operation was aborted'));
    signal.addEventListener('abort', listener, { once: true });
  });
  // Attach handlers to the operation before checking an already-aborted signal.
  // Otherwise a later SDK rejection has no handler and becomes unhandled.
  const raced = Promise.race([promise, aborted]);
  if (signal.aborted && listener) listener();
  try {
    return await raced;
  } finally {
    if (listener) signal.removeEventListener('abort', listener);
  }
}

export async function sleep(milliseconds: number, signal?: AbortSignal): Promise<void> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  const delayed = new Promise<void>((resolve) => {
    timer = setTimeout(resolve, milliseconds);
  });
  try {
    await withinSignal(delayed, signal);
  } finally {
    if (timer) clearTimeout(timer);
  }
}

export function anySignal(signals: Array<AbortSignal | undefined>): AbortSignal | undefined {
  const present = signals.filter((signal): signal is AbortSignal => Boolean(signal));
  if (present.length === 0) return undefined;
  if (present.length === 1) return present[0];
  return AbortSignal.any(present);
}
`

const modelLoadTS = `// spinloop-managed by spinloop runtime deploy.
import { GetSecretValueCommand, SecretsManagerClient } from '@aws-sdk/client-secrets-manager';
import { OpenAIModel } from '@strands-agents/sdk/models/openai';
import { deploymentGatewayURL, deploymentSecretArn, registerCredential } from '../invocation.js';
import { withinSignal } from '../signal.js';

let modelPromise: Promise<OpenAIModel> | undefined;

async function gatewayToken(signal?: AbortSignal): Promise<string> {
  const secretArn = deploymentSecretArn('gateway');
  const client = new SecretsManagerClient({});
  const response = await withinSignal(client.send(
    new GetSecretValueCommand({ SecretId: secretArn }),
    signal ? { abortSignal: signal } : {},
  ), signal);
  const secret = response.SecretString;
  if (!secret) throw new Error('the gateway secret has no string value');
  registerCredential(secret);
  // Accept either a plain token or a JSON object with a token field. The value
  // is never logged or written to the deployment package.
  let parsed: { token?: unknown } | undefined;
  try {
    parsed = JSON.parse(secret) as { token?: unknown };
  } catch {
    // A plain bearer token is not JSON; use it directly.
    return secret;
  }
  if (typeof parsed?.token === 'string') {
    if (parsed.token.length === 0) throw new Error('the gateway secret has an empty token');
    registerCredential(parsed.token);
    return parsed.token;
  }
  if (parsed && typeof parsed === 'object') throw new Error('the gateway secret has no token field');
  return secret;
}

function makeModel(signal?: AbortSignal): OpenAIModel {
  const modelId = process.env.SPINLOOP_MODEL;
  const baseURL = deploymentGatewayURL();
  if (!modelId) throw new Error('the runtime model is not configured');
  const options = {
    api: 'chat' as const,
    modelId,
    // An async setter refreshes the credential instead of freezing a token
    // in the Runtime V2 snapshot. A signaled invocation gets its own model so
    // an expired invocation signal cannot poison a later invocation's cache.
    apiKey: gatewayToken,
    clientConfig: { baseURL },
  };
  if (signal) options.apiKey = () => gatewayToken(signal);
  return new OpenAIModel(options);
}

export function loadModel(signal?: AbortSignal): Promise<OpenAIModel> {
  if (signal) return Promise.resolve().then(() => makeModel(signal));
  if (!modelPromise) {
    modelPromise = Promise.resolve().then(() => makeModel()).catch((error) => {
      modelPromise = undefined;
      throw error;
    });
  }
  return modelPromise;
}
`

const workspaceTS = `// spinloop-managed by spinloop runtime deploy.
import { constants, type Stats } from 'node:fs';
import { lstat, mkdir, mkdtemp, open, readdir, readFile, realpath, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join, resolve, sep } from 'node:path';
import { GetObjectCommand, PutObjectCommand, S3Client } from '@aws-sdk/client-s3';
import { tool, type ToolList } from '@strands-agents/sdk';
import { c as createTar, x as extractTar } from 'tar';
import { z } from 'zod';
import { joinS3Key, parseS3Location, stagingSnapshotKey, stagingWorkspaceLocation, workspaceBucketAndPrefix } from './keys.js';
import { throwIfAborted, withinSignal } from './signal.js';
import type { AttemptInput } from './types.js';

export { stagingSnapshotKey, stagingWorkspaceLocation };

const s3 = new S3Client({});

async function lstatNoFollow(path: string, signal?: AbortSignal): Promise<Stats | undefined> {
  try {
    return await withinSignal(lstat(path), signal);
  } catch (error) {
    if ((error as { code?: string }).code === 'ENOENT') return undefined;
    throw error;
  }
}

function rejectArchiveEntry(entry: unknown): void {
  const type = (entry as { type?: unknown } | null)?.type;
  if (type === 'SymbolicLink' || type === 'Link') {
    throw new Error('workspace snapshots may not contain symbolic or hard links');
  }
}

// Check the actual directory entries without following links. This also catches
// a dangling link, for which realpath/stat alone would report ENOENT and could
// accidentally make a later write appear safe.
async function assertNoLinks(root: string, signal?: AbortSignal): Promise<void> {
  const visit = async (directory: string): Promise<void> => {
    throwIfAborted(signal);
    const names = await withinSignal(readdir(directory), signal);
    for (const name of names) {
      throwIfAborted(signal);
      const path = join(directory, name);
      const info = await lstatNoFollow(path, signal);
      if (!info) continue;
      if (info.isSymbolicLink()) {
        throw new Error('workspace paths may not contain symbolic links, including dangling links');
      }
      if (info.isDirectory()) {
        await visit(path);
      } else if (info.nlink > 1) {
        throw new Error('workspace snapshots may not contain hard-link entries');
      }
    }
  };
  await visit(root);
}

export class WorkspaceSyncError extends Error {
  constructor(message: string, readonly phase: 'local' | 'upload', options?: { cause?: unknown }) {
    super(message, options);
    this.name = 'WorkspaceSyncError';
  }
}

export function isAmbiguousWorkspaceUpload(error: unknown): boolean {
  return error instanceof WorkspaceSyncError && error.phase === 'upload';
}

async function writeWorkspaceFile(path: string, content: string, signal?: AbortSignal): Promise<void> {
  // O_NOFOLLOW closes the final-component race left by a check-then-write
  // sequence. The parent components were checked with lstat above.
  const flags = constants.O_WRONLY | constants.O_CREAT | constants.O_TRUNC |
    (constants.O_NOFOLLOW ?? 0);
  const handle = await withinSignal(open(path, flags, 0o600), signal);
  try {
    await withinSignal(handle.writeFile(content, 'utf8'), signal);
    throwIfAborted(signal);
  } finally {
    await handle.close();
  }
}

async function readWorkspaceFile(path: string, signal?: AbortSignal): Promise<string> {
  const flags = constants.O_RDONLY | (constants.O_NOFOLLOW ?? 0);
  const handle = await withinSignal(open(path, flags), signal);
  try {
    return await withinSignal(handle.readFile('utf8'), signal);
  } finally {
    await handle.close();
  }
}

function missingObject(error: unknown): boolean {
  const candidate = error as { name?: string; code?: string; Code?: string; $metadata?: { httpStatusCode?: number } };
  const codes = [candidate?.name, candidate?.code, candidate?.Code];
  if (codes.includes('NoSuchBucket')) return false;
  if (codes.includes('NoSuchKey') || codes.includes('NotFound')) return true;
  return candidate?.$metadata?.httpStatusCode === 404;
}

function regexLiteral(value: string): string {
  return value.replace(/[.+^${}()|[\]\\]/g, '\\$&');
}

function excludeMatch(pattern: string, value: string): boolean {
  let expression = '^';
  for (let index = 0; index < pattern.length; index += 1) {
    const char = pattern[index];
    if (char === '\\') {
      if (index + 1 >= pattern.length) throw new Error('invalid workspace exclude pattern: trailing escape');
      expression += regexLiteral(pattern[index + 1]);
      index += 1;
    } else if (char === '*') {
      expression += '.*';
    } else if (char === '?') {
      expression += '.';
    } else if (char === '[') {
      const end = pattern.indexOf(']', index + 1);
      if (end < 0) throw new Error('invalid workspace exclude pattern: unclosed character class');
      let content = pattern.slice(index + 1, end);
      let negated = false;
      if (content.startsWith('!') || content.startsWith('^')) {
        negated = true;
        content = content.slice(1);
      }
      let safe = '';
      for (let part = 0; part < content.length; part += 1) {
        if (content[part] === '\\' && part + 1 < content.length) {
          safe += regexLiteral(content[part + 1]);
          part += 1;
        } else if (content[part] === '[' || content[part] === ']' || content[part] === '^') {
          safe += '\\' + content[part];
        } else {
          safe += content[part];
        }
      }
      expression += '[' + (negated ? '^' : '') + safe + ']';
      index = end;
    } else {
      expression += regexLiteral(char);
    }
  }
  return new RegExp(expression + '$').test(value);
}

function snapshotKey(input: AttemptInput): { bucket: string; key: string } {
  const { bucket } = workspaceBucketAndPrefix(input);
  if (!input.itemId || input.itemId === '.' || input.itemId === '..' || input.itemId.includes('/') || input.itemId.includes('\\')) {
    throw new Error('the workspace invocation has an unsafe item id');
  }
  const { prefix } = workspaceBucketAndPrefix(input);
  return { bucket, key: joinS3Key(prefix, 'items/' + input.itemId + '.tar.gz') };
}

function pointedSnapshotKey(input: AttemptInput, location: string): { bucket: string; key: string } {
  return parseS3Location(location, workspaceBucketAndPrefix(input));
}

export interface PreparedWorkspace {
  dir: string;
  // beforeUpload runs after the local archive is complete and immediately
  // before the first S3 write. The runtime uses it to persist a staging intent.
  sync: (signal?: AbortSignal, beforeUpload?: () => Promise<void>) => Promise<string>;
  cleanup: () => Promise<void>;
}

export interface WorkspacePointer {
  location: string;
  pointer: boolean;
}

// Mirror the item snapshot into a private scratch directory. The archive is
// kept outside that directory so it can never become workspace content. New
// snapshots are uploaded only to an immutable attempt/claim staging key.
export async function prepareWorkspace(input: AttemptInput, parentSignal?: AbortSignal, pointer?: WorkspacePointer): Promise<PreparedWorkspace> {
  const work = await withinSignal(mkdtemp(join(tmpdir(), 'spinloop-workspace-')), parentSignal);
  const dir = join(work, 'workspace');
  const archive = join(work, 'snapshot.tar.gz');
  let cleaned = false;
  const cleanup = async () => {
    if (!cleaned) {
      await rm(work, { recursive: true, force: true });
      cleaned = true;
    }
  };
  try {
    await withinSignal(mkdir(dir, { recursive: true }), parentSignal);
    let snapshotBucket = '';
    let key = '';
    let hasSnapshot = true;
    if (pointer?.pointer && !pointer.location) {
      hasSnapshot = false;
    } else {
      const snapshot = pointer?.pointer ? pointedSnapshotKey(input, pointer.location) : snapshotKey(input);
      snapshotBucket = snapshot.bucket;
      key = snapshot.key;
    }
    if (hasSnapshot) {
      try {
        const response = await withinSignal(s3.send(
          new GetObjectCommand({ Bucket: snapshotBucket, Key: key }),
          parentSignal ? { abortSignal: parentSignal } : {},
        ), parentSignal);
        if (!response.Body) throw new Error('the workspace snapshot has no body');
        const bytes = await withinSignal(response.Body.transformToByteArray(), parentSignal);
        await withinSignal(writeFile(archive, bytes), parentSignal);
        await withinSignal(extractTar({ file: archive, cwd: dir, gzip: true, strict: true, preservePaths: false, unlink: true,
          filter: (_path, entry) => {
            rejectArchiveEntry(entry);
            return true;
          },
          onentry: (entry) => rejectArchiveEntry(entry),
        }), parentSignal);
        await assertNoLinks(dir, parentSignal);
      } catch (error) {
        if (!missingObject(error)) throw error;
      }
    }
    const staging = stagingSnapshotKey(input);
    let syncPromise: Promise<string> | undefined;
    return {
      dir,
      sync: (signal?: AbortSignal, beforeUpload?: () => Promise<void>) => {
        if (!syncPromise) {
          let uploadStarted = false;
          syncPromise = (async () => {
            const configured = input.workspaceExcludes ? input.workspaceExcludes : ['node_modules', '.venv'];
            type EntryStat = { isDirectory?: () => boolean; isSymbolicLink?: () => boolean; type?: string; nlink?: number };
            const excluded = (filePath: string, stat: EntryStat): boolean => {
              const parts = filePath.split('/').filter((part) => part && part !== '.');
              const directory = typeof stat.isDirectory === 'function' ? stat.isDirectory() : stat.type === 'Directory';
              const directories = directory ? parts : parts.slice(0, -1);
              return directories.some((part) => configured.some((pattern) => excludeMatch(pattern, part)));
            };
            try {
              await assertNoLinks(dir, signal);
              await withinSignal(createTar({ file: archive, cwd: dir, gzip: true, follow: false, portable: true,
                filter: (filePath, stat) => {
                  const entryType = 'type' in stat ? stat.type : undefined;
                  const symbolic = entryType === 'SymbolicLink' ||
                    'isSymbolicLink' in stat && typeof stat.isSymbolicLink === 'function' && stat.isSymbolicLink();
                  const linkCount = 'nlink' in stat ? stat.nlink : undefined;
                  const directory = entryType === 'Directory' ||
                    'isDirectory' in stat && typeof stat.isDirectory === 'function' && stat.isDirectory();
                  const hardLink = entryType === 'Link' ||
                    typeof linkCount === 'number' && linkCount > 1 && !directory;
                  if (symbolic || hardLink) {
                    throw new Error('workspace snapshots may not contain symbolic or hard links');
                  }
                  return !excluded(filePath, stat);
                },
                onWriteEntry: (entry) => rejectArchiveEntry(entry),
              }, ['.']), signal);
              const body = await withinSignal(readFile(archive), signal);
              // Persist the exact staging location before the first S3 write.
              // A local tar/read/intent failure therefore never looks like an
              // ambiguous upload, while an S3 failure is conservatively fenced.
              if (beforeUpload) await withinSignal(beforeUpload(), signal);
              uploadStarted = true;
              await withinSignal(s3.send(
                new PutObjectCommand({ Bucket: staging.bucket, Key: staging.key, Body: body }),
                signal ? { abortSignal: signal } : {},
              ), signal);
              return 's3://' + staging.bucket + '/' + staging.key;
            } catch (error) {
              if (uploadStarted) {
                throw new WorkspaceSyncError('workspace upload outcome is ambiguous; reconcile the staged snapshot', 'upload', { cause: error });
              }
              throw new WorkspaceSyncError('workspace archive preparation failed', 'local', { cause: error });
            }
          })().catch((error) => {
            // Never automatically retry an ambiguous upload: the first request
            // may have committed even though its response was lost.
            if (!(error instanceof WorkspaceSyncError && error.phase === 'upload')) syncPromise = undefined;
            throw error;
          });
        }
        return syncPromise;
      },
      cleanup,
    };
  } catch (error) {
    await cleanup();
    throw error;
  }
}

export function createWorkspaceTools(input: AttemptInput, root: string, parentSignal?: AbortSignal): ToolList {
  if (!root) return [];
  const safe = async (filePath: string, createParent = false): Promise<string> => {
    if (filePath.startsWith('/') || filePath.includes('\0')) throw new Error('workspace paths must be relative');
    const rootReal = await withinSignal(realpath(root), parentSignal);
    const rootInfo = await lstatNoFollow(rootReal, parentSignal);
    if (!rootInfo || rootInfo.isSymbolicLink() || !rootInfo.isDirectory()) {
      throw new Error('the workspace root is not a real directory');
    }
    const target = resolve(root, filePath);
    if (target !== root && !target.startsWith(root + sep)) throw new Error('workspace path escapes its prefix');
    const parts = target === root ? [] : target.slice(root.length + 1).split(sep);
    let current = rootReal;
    // Check every existing parent with lstat. A missing parent is not a reason
    // to call realpath on a dangling link: for reads we return the confined
    // missing path, and for writes we create each directory one at a time.
    const parentParts = parts.slice(0, -1);
    for (let index = 0; index < parentParts.length; index += 1) {
      current = join(current, parentParts[index]);
      let info = await lstatNoFollow(current, parentSignal);
      if (!info) {
        if (!createParent) return join(current, ...parts.slice(index + 1));
        await withinSignal(mkdir(current), parentSignal);
        info = await lstatNoFollow(current, parentSignal);
      }
      if (!info || info.isSymbolicLink()) throw new Error('workspace path crosses a symbolic link');
      if (!info.isDirectory()) throw new Error('workspace path crosses a non-directory');
    }
    if (parts.length === 0) return current;
    const final = join(current, parts[parts.length - 1]);
    const info = await lstatNoFollow(final, parentSignal);
    if (info?.isSymbolicLink()) throw new Error('workspace paths may not contain symbolic links, including dangling links');
    if (info && !info.isDirectory() && info.nlink > 1) throw new Error('workspace paths may not contain hard links');
    return final;
  };
  const read = tool({
    name: 'read_workspace_file',
    description: 'Read a text file from this attempt workspace.',
    inputSchema: z.object({ path: z.string().min(1) }),
    callback: async ({ path }) => await readWorkspaceFile(await safe(path), parentSignal),
  });
  const write = tool({
    name: 'write_workspace_file',
    description: 'Write a text file to this attempt workspace.',
    inputSchema: z.object({ path: z.string().min(1), content: z.string() }),
    callback: async ({ path, content }) => {
      const target = await safe(path, true);
      await writeWorkspaceFile(target, content, parentSignal);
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
import { canonicalJSON, effectiveTimeoutSeconds, redactCredentials } from './invocation.js';
import { withinSignal } from './signal.js';
import { createWorkspaceTools } from './workspace.js';

const SYSTEM_PROMPT = __SYSTEM_PROMPT__;

function envNumber(name: string): number | undefined {
  const value = Number(process.env[name]);
  return Number.isFinite(value) && value > 0 ? value : undefined;
}

export async function runAgent(input: AttemptInput, workspaceDir?: string, parentSignal?: AbortSignal): Promise<{ result: string; transcript: string }> {
  const model = await withinSignal(loadModel(parentSignal), parentSignal);
  const tools = createWorkspaceTools(input, workspaceDir || '', parentSignal);
  const agent = new Agent({
    model,
    systemPrompt: SYSTEM_PROMPT,
    tools,
    printer: false,
  });
  const maxIterations = input.maxIterations ?? envNumber('SPINLOOP_MAX_ITERATIONS');
  const maxTokens = input.maxTokens ?? envNumber('SPINLOOP_MAX_TOKENS');
  const timeoutSeconds = effectiveTimeoutSeconds(input);
  // runAttempt supplies the single effective invocation signal. Direct callers
  // without one get the same payload/environment timeout here.
  const cancelSignal = parentSignal ?? (timeoutSeconds === undefined ? undefined : AbortSignal.timeout(timeoutSeconds * 1000));
  const invocation = agent.invoke(input.prompt, {
    limits: {
      ...(maxIterations ? { turns: maxIterations } : {}),
      ...(maxTokens ? { outputTokens: maxTokens } : {}),
    },
    ...(cancelSignal ? { cancelSignal } : {}),
  });
  // The SDK receives the cancellation signal; the race also bounds SDKs that
  // do not propagate it through every model/tool request.
  const result = await withinSignal(invocation, cancelSignal);
  if (result.stopReason !== 'endTurn' && result.stopReason !== 'stopSequence') {
    throw new Error('agent stopped before completion: ' + result.stopReason);
  }
  return {
    result: redactCredentials(result.toString()),
    transcript: canonicalJSON(result.toJSON()),
  };
}
`

const completionTS = `// spinloop-managed by spinloop runtime deploy.
import { createHmac } from 'node:crypto';
import { GetSecretValueCommand, SecretsManagerClient } from '@aws-sdk/client-secrets-manager';
import { HeadObjectCommand, PutObjectCommand, S3Client } from '@aws-sdk/client-s3';
import { AttemptCredentialCache, canonicalJSON, canonicalTranscript, factoryAPIBase, factorySecretArn, parseJSONResult, registerCredential, runtimeUUID } from './invocation.js';
import { joinS3Key, logBucketAndPrefix, pathEscape, validateS3Key, validateStagedWorkspaceLocation } from './keys.js';
import { sleep, withinSignal } from './signal.js';
import type { AttemptInput } from './types.js';

const s3 = new S3Client({});
const secrets = new SecretsManagerClient({});
const credentialCache = new AttemptCredentialCache();

function secretValue(secret: string): string {
  let parsed: { token?: unknown } | undefined;
  try {
    parsed = JSON.parse(secret) as { token?: unknown };
  } catch {
    // The deployment writes a plain random value; a JSON token is also accepted.
    return secret;
  }
  if (typeof parsed?.token === 'string') {
    if (parsed.token.length === 0) throw new Error('the factory API secret has an empty token');
    return parsed.token;
  }
  if (parsed && typeof parsed === 'object') throw new Error('the factory API secret has no token field');
  return secret;
}

// Resolve the deployment secret once per attempt/secret-reference/version
// tuple and derive the same scoped bearer value as the Go factory. Only the
// ARN and version cross the invocation boundary; raw and derived values stay
// in this process. A rotated AWSCURRENT cannot replace an attempt's credential.
export async function factoryApiCredential(input: AttemptInput, signal?: AbortSignal): Promise<string> {
  const secretArn = factorySecretArn(input);
  const secretVersion = input.factoryApiSecretVersion || '';
  const cacheKey = secretVersion ? secretArn + '@' + secretVersion : secretArn;
  const cached = credentialCache.get(input.attemptId, cacheKey);
  if (cached) return await cached;
  const pending = (async () => {
    const response = await withinSignal(secrets.send(
      new GetSecretValueCommand({ SecretId: secretArn, VersionId: secretVersion || undefined }),
      signal ? { abortSignal: signal } : {},
    ), signal);
    const secret = response.SecretString;
    if (!secret) throw new Error('the factory API secret has no string value');
    registerCredential(secret);
    const key = secretValue(secret);
    registerCredential(key);
    const token = createHmac('sha256', key)
      .update('spinloop-attempt-completion/v1:' + input.attemptId)
      .digest('hex');
    registerCredential(token);
    return token;
  })();
  credentialCache.set(input.attemptId, cacheKey, pending);
  return await pending;
}

export function clearFactoryApiCredential(attemptId: string): void {
  credentialCache.clear(attemptId);
}

async function verifyStagedWorkspace(input: AttemptInput, signal?: AbortSignal): Promise<void> {
  if (!input.stagedWorkspaceLocation) throw new Error('the final transcript has no staged workspace location');
  const snapshot = validateStagedWorkspaceLocation(input, input.stagedWorkspaceLocation);
  const response = await withinSignal(s3.send(
    new HeadObjectCommand({ Bucket: snapshot.bucket, Key: snapshot.key }),
    signal ? { abortSignal: signal } : {},
  ), signal);
  if (!response || response.ContentLength === undefined) {
    throw new Error('the staged workspace object could not be verified');
  }
}

export async function heartbeatAttempt(input: AttemptInput, credential?: string, parentSignal?: AbortSignal): Promise<void> {
  if (credential) registerCredential(credential);
  const signal = parentSignal ? AbortSignal.any([AbortSignal.timeout(10_000), parentSignal]) : AbortSignal.timeout(10_000);
  const token = credential ?? await withinSignal(factoryApiCredential(input, signal), signal);
  const base = factoryAPIBase(input);
  const response = await fetch(base + '/v1/attempts/' + pathEscape(input.attemptId) + '/heartbeat', {
    method: 'POST',
    headers: { authorization: 'Bearer ' + token, 'content-type': 'application/json' },
    body: JSON.stringify({ attemptId: input.attemptId, claim: input.claim }),
    signal,
  });
  if (response.status !== 202) throw new Error('factory API heartbeat failed (' + response.status + ')');
}

export interface AttemptStartDecision {
  attemptId: string;
  started: boolean;
  status?: string;
  executionState?: string;
  workspaceLocation?: string;
  workspacePointer?: boolean;
}

// startAttempt asks the factory for the one durable execution claim. It is
// deliberately before workspace mirror-in or agent startup: a duplicate in
// another process, or after completion, must not repeat any side effect.
export async function startAttempt(input: AttemptInput, credential?: string, parentSignal?: AbortSignal): Promise<AttemptStartDecision> {
  if (credential) registerCredential(credential);
  const base = factoryAPIBase(input);
  const url = base + '/v1/attempts/' + pathEscape(input.attemptId) + '/start';
  const body = JSON.stringify({ attemptId: input.attemptId, claim: input.claim, sessionId: input.sessionId || '' });
  // One accepted HTTP invocation gets one delivery identity. Retries inside
  // startAttempt reuse it; a different invocation gets a different key and
  // therefore cannot recover another delivery's execution decision.
  const startKey = input.attemptId + ':start:' + (input.deliveryId || runtimeUUID());
  const deadline = Date.now() + 240_000;
  const deadlineSignal = AbortSignal.timeout(240_000);
  const operationSignal = parentSignal ? AbortSignal.any([deadlineSignal, parentSignal]) : deadlineSignal;
  let token = credential;
  for (let attempt = 0; ; attempt += 1) {
    if (operationSignal.aborted) throw operationSignal.reason;
    if (Date.now() >= deadline) throw new Error('factory API start retry deadline exceeded');
    let response: Response | undefined;
    try {
      if (!token) token = await withinSignal(factoryApiCredential(input, operationSignal), operationSignal);
      response = await fetch(url, {
        method: 'POST',
        headers: {
          authorization: 'Bearer ' + token,
          'content-type': 'application/json',
          'idempotency-key': startKey,
        },
        body,
        signal: AbortSignal.any([operationSignal, AbortSignal.timeout(10_000)]),
      });
    } catch (error) {
      if (permanentSecretError(error)) throw new Error('factory API credential resolution failed permanently');
      // The decision is unknown, never permission to execute. Retry the same
      // identity and idempotency key within the bounded deadline.
    }
    if (response) {
      if (response.status === 200 || response.status === 202) {
        let decision: AttemptStartDecision | undefined;
        try {
          decision = await withinSignal(response.json(), operationSignal) as AttemptStartDecision | undefined;
        } catch (error) {
          if (operationSignal.aborted) throw error;
          throw new Error('factory API start returned invalid JSON');
        }
        if (!decision || decision.attemptId !== input.attemptId || typeof decision.started !== 'boolean') {
          throw new Error('factory API start returned an invalid decision identity');
        }
        if (decision.started && (decision.status !== 'active' || decision.executionState !== 'running')) {
          throw new Error('factory API start returned an inconsistent execution decision');
        }
        return decision;
      }
      if (response.status === 409) {
        let detail = '';
        try {
          detail = await withinSignal(response.text(), operationSignal);
        } catch (error) {
          if (operationSignal.aborted) throw error;
        }
        if (!/changed|revision|conditional|renewed|retry the request/i.test(detail)) {
          throw new Error('factory API refused start (409)');
        }
      } else if (response.status >= 400 && response.status < 500 && ![408, 425, 429].includes(response.status)) {
        throw new Error('factory API refused start (' + response.status + ')');
      }
    }
    const remaining = deadline - Date.now();
    if (remaining <= 0) throw new Error('factory API start retry deadline exceeded');
    const backoff = Math.min(250 * 2 ** Math.min(attempt, 6), 5000);
    await sleep(Math.min(backoff, remaining), operationSignal);
  }
}

export async function writeAttemptLog(
  input: AttemptInput,
  status: 'staged' | 'succeeded' | 'failed',
  transcript: string,
  result: string,
  parentSignal?: AbortSignal,
): Promise<string> {
  const { bucket, prefix } = logBucketAndPrefix(input);
  const relativeKey = input.logKey || 'attempts/' + pathEscape(input.attemptId) + '/transcript.json';
  validateS3Key(relativeKey);
  const key = joinS3Key(prefix, relativeKey);
  if (input.stagedWorkspaceLocation) validateStagedWorkspaceLocation(input, input.stagedWorkspaceLocation);
  const signal = parentSignal ?? AbortSignal.timeout(240_000);
  // A success transcript is evidence only after the exact immutable staging
  // object exists. A missing object leaves the staged intent for recovery.
  if (status === 'succeeded') await verifyStagedWorkspace(input, signal);
  const evidence = {
    attemptId: input.attemptId, claim: input.claim, status, transcript: canonicalTranscript(transcript),
    result: parseJSONResult(result), workspaceCommitted: status === 'succeeded',
    workspaceLocation: input.stagedWorkspaceLocation,
    logLocation: 's3://' + bucket + '/' + key,
  };
  await withinSignal(s3.send(new PutObjectCommand({
    Bucket: bucket,
    Key: key,
    Body: canonicalJSON(evidence),
    ContentType: 'application/json',
  }), { abortSignal: signal }), signal);
  return 's3://' + bucket + '/' + key;
}

function permanentSecretError(error: unknown): boolean {
  const candidate = error as { name?: string; code?: string; Code?: string };
  return [candidate?.name, candidate?.code, candidate?.Code].some((code) =>
    ['AccessDeniedException', 'UnrecognizedClientException', 'InvalidParameterException'].includes(code ?? ''));
}

// Completion is scoped to the durable attempt and claim, not to an HTTP
// delivery. Every retry and recovery delivery therefore uses the same key.
export function completionIdempotencyKey(input: AttemptInput): string {
  return input.attemptId + ':completion:' + input.claim;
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
  parentSignal?: AbortSignal,
): Promise<void> {
  if (credential) registerCredential(credential);
  const base = factoryAPIBase(input);
  const url = base + '/v1/attempts/' + pathEscape(input.attemptId) + '/completion';
  if (input.stagedWorkspaceLocation) validateStagedWorkspaceLocation(input, input.stagedWorkspaceLocation);
  let token = credential;
  const deadline = Date.now() + 240_000;
  const deadlineSignal = AbortSignal.timeout(240_000);
  const operationSignal = parentSignal ? AbortSignal.any([deadlineSignal, parentSignal]) : deadlineSignal;
  if (status === 'succeeded') await verifyStagedWorkspace(input, operationSignal);
  const body = canonicalJSON({ attemptId: input.attemptId, claim: input.claim, status,
    result: parseJSONResult(result), logLocation,
    workspaceLocation: input.stagedWorkspaceLocation, workspaceCommitted: status === 'succeeded',
    ...(status === 'failed' ? { error: result } : {}) });
  for (let attempt = 0; ; attempt += 1) {
    if (operationSignal.aborted) throw operationSignal.reason;
    if (Date.now() >= deadline) throw new Error('factory API completion retry deadline exceeded');
    let response: Response | undefined;
    try {
      // Secret resolution is inside the retry path too: an initial Secrets
      // Manager failure must not bypass recovery or lose the completion.
      if (!token) token = await withinSignal(factoryApiCredential(input, operationSignal), operationSignal);
      response = await fetch(url, {
        method: 'POST',
        headers: {
          authorization: 'Bearer ' + token,
          'content-type': 'application/json',
          'idempotency-key': completionIdempotencyKey(input),
        },
        body,
        signal: AbortSignal.any([operationSignal, AbortSignal.timeout(10_000)]),
      });
    } catch (error) {
      if (permanentSecretError(error)) throw new Error('factory API credential resolution failed permanently');
      // Network, timeout and transient secret-read failures retry until the
      // same deadline. The request body and idempotency key never change.
    }
    if (response) {
      if (response.status === 200 || response.status === 202) return;
      if (response.status === 409) {
        // Optimistic revision and heartbeat races are retryable with the same
        // body/key. A stale claim or an already-terminal attempt is permanent.
        let detail = '';
        try {
          detail = await withinSignal(response.text(), operationSignal);
        } catch (error) {
          if (operationSignal.aborted) throw error;
        }
        if (!/changed|revision|conditional|renewed|retry the request/i.test(detail)) {
          throw new Error('factory API refused completion (409)');
        }
      } else if (response.status >= 400 && response.status < 500 && ![408, 425, 429].includes(response.status)) {
        // Authentication and other permanent client responses are not transient.
        throw new Error('factory API refused completion (' + response.status + ')');
      }
    }
    const remaining = deadline - Date.now();
    if (remaining <= 0) throw new Error('factory API completion retry deadline exceeded');
    const backoff = Math.min(250 * 2 ** Math.min(attempt, 6), 5000);
    await sleep(Math.min(backoff, remaining), operationSignal);
  }
}
`

const mainTS = `// spinloop-managed by spinloop runtime deploy.
// This is the AgentCore HTTP Runtime V2 contract. The server is intentionally
// small and explicit: /invocations acknowledges before the Strands loop starts.
import { createServer } from 'node:http';
import { z } from 'zod';
import { runAgent } from './agent.js';
import { clearFactoryApiCredential, completeAttempt, factoryApiCredential, heartbeatAttempt, startAttempt, writeAttemptLog, type AttemptStartDecision } from './completion.js';
import { canonicalJSON, canonicalOutcome, effectiveTimeoutSeconds, factoryAPIBase, factorySecretArn, invocationTimeoutSignal, redactCredentials, runtimeUUID } from './invocation.js';
import { logBucketAndPrefix, validateS3Key, validateStagedWorkspaceLocation, workspaceBucketAndPrefix } from './keys.js';
import { anySignal, withinSignal } from './signal.js';
import { isAmbiguousWorkspaceUpload, prepareWorkspace, stagingWorkspaceLocation, type PreparedWorkspace } from './workspace.js';
import type { AttemptInput } from './types.js';

const invocationSchema = z.object({
  attemptId: z.string().min(1),
  claim: z.string().min(1),
  prompt: z.string().min(1),
  factoryApiUrl: z.string().url().optional(),
  factoryApiSecretArn: z.string().min(1).optional(),
  factoryApiSecretVersion: z.string().min(1).optional(),
  itemId: z.string().min(1).refine((id) => id !== '.' && id !== '..' && !id.includes('/') && !id.includes('\\')).optional(),
  logKey: z.string().min(1).optional(),
  sessionId: z.string().optional(),
  workspaceBucket: z.string().optional(),
  workspacePrefix: z.string().optional(),
  workspaceExcludes: z.array(z.string().min(1)).optional(),
  logBucket: z.string().optional(),
  logPrefix: z.string().optional(),
  stagedWorkspaceLocation: z.string().optional(),
  maxIterations: z.number().int().positive().optional(),
  maxTokens: z.number().int().positive().optional(),
  timeoutSeconds: z.number().int().positive().optional(),
}).passthrough();

// AgentCore can retry an invocation after a lost response. The active guard
// suppresses only the same active attempt identity; it never suppresses a retry
// after a failed delivery. Durable attempt state is authoritative across
// runtime processes and after completion.
const activeAttempts = new Map<string, { identity: string }>();
let lastHealth = 'Healthy';
let lastHealthUpdate = 0;

function healthPayload(): Record<string, unknown> {
  const status = activeAttempts.size > 0 ? 'HealthyBusy' : 'Healthy';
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

function addAsyncTask(attemptId: string, identity: string): void {
  activeAttempts.set(attemptId, { identity });
  healthPayload();
}

function completeAsyncTask(attemptId: string): void {
  activeAttempts.delete(attemptId);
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
  return redactCredentials(error, credential);
}

async function failAttempt(input: AttemptInput, error: unknown, credential?: string, parentSignal?: AbortSignal): Promise<void> {
  const message = redact(error, credential);
  // The invocation deadline may already have fired. Failure delivery gets a
  // fresh bounded signal rather than inheriting that aborted signal.
  const deliverySignal = parentSignal && !parentSignal.aborted ? parentSignal : AbortSignal.timeout(240_000);
  let logLocation = '';
  try {
    logLocation = await writeAttemptLog(input, 'failed', canonicalJSON({ error: message }), message, deliverySignal);
  } catch {
    // The durable attempt remains recoverable when the log store is down.
  }
  const completionSignal = deliverySignal.aborted ? AbortSignal.timeout(240_000) : deliverySignal;
  try {
    await completeAttempt(input, 'failed', message, logLocation, credential, completionSignal);
  } catch {
    // The factory can recover the attempt; do not claim remote termination.
  }
}

// Keep an exact, durable staging intent after an ambiguous upload or a failed
// final transcript. The factory's recovery pass reconciles this object; an
// ambiguous S3 result must never be turned into an ordinary failed completion.
async function preserveStagedIntent(
  input: AttemptInput,
  outcome: { result: string; transcript: string },
  signal: AbortSignal,
): Promise<void> {
  try {
    await writeAttemptLog(input, 'staged', outcome.transcript, outcome.result, signal);
  } catch {
    // Do not overwrite the intent with a misleading terminal result. Report a
    // constant message; the invocation and credentials stay private.
    console.error('could not refresh staged workspace intent; factory reconciliation required');
  }
}

async function runAttempt(input: AttemptInput): Promise<void> {
  try {
    // Resolve payload and deployment environment once. The resulting value is
    // carried in the input and signal used by start, session, workspace and logs.
    const effectiveInput = { ...input, timeoutSeconds: effectiveTimeoutSeconds(input) };
    const invocationSignal = invocationTimeoutSignal(effectiveInput);
    const decision = await startAttempt(effectiveInput, undefined, invocationSignal);
    if (!decision.started) return;
    // This signal is independent of the invocation deadline so a timeout can
    // still produce a bounded failure log and completion request.
    const deliverySignal = () => AbortSignal.timeout(240_000);
    await runClaimedAttempt(effectiveInput, invocationSignal, decision, deliverySignal);
  } catch {
    // An unknown start or claim decision is not permission to execute or to
    // fail another process's claim. Leave it for durable factory recovery.
    console.error('attempt execution failed; durable recovery remains authoritative');
  } finally {
    // Start failures and no-start duplicates must not leave a credential cached
    // for a later attempt or a rotated secret reference.
    clearFactoryApiCredential(input.attemptId);
    completeAsyncTask(input.attemptId);
  }
}

async function runClaimedAttempt(
  input: AttemptInput,
  parentSignal: AbortSignal | undefined,
  decision: AttemptStartDecision,
  deliverySignal: () => AbortSignal,
): Promise<void> {
  const sessionController = new AbortController();
  const sessionSignal = anySignal([parentSignal, sessionController.signal]) ?? sessionController.signal;
  let credential: string | undefined;
  let workspace: PreparedWorkspace | undefined;
  let heartbeatPromise: Promise<void> | undefined;
  let heartbeatFailure: unknown;
  const heartbeat = (): Promise<void> => {
    if (!heartbeatPromise) {
      heartbeatPromise = heartbeatAttempt(input, credential, sessionSignal).finally(() => {
        heartbeatPromise = undefined;
      });
    }
    return heartbeatPromise;
  };
  const heartbeatTimer = setInterval(() => {
    void heartbeat().catch((error) => {
      // A live agent must not continue after its lease can no longer be
      // renewed. Abort the session signal and deliver a failure with the
      // independent delivery signal instead of ignoring the heartbeat error.
      heartbeatFailure = error;
      sessionController.abort(error);
    });
  }, 30_000);
  const fail = async (error: unknown): Promise<void> => {
    sessionController.abort(error);
    await failAttempt(input, error, credential, deliverySignal());
  };
  try {
    credential = await withinSignal(factoryApiCredential(input, sessionSignal), sessionSignal);
    // A start decision is not a continuing claim. Await a successful heartbeat
    // before mirror-in or agent startup.
    await heartbeat();
    workspace = await prepareWorkspace(input, sessionSignal, {
      location: decision.workspaceLocation || '',
      pointer: decision.workspacePointer === true,
    });
    const agentOutcome = await runAgent(input, workspace.dir, sessionSignal);
    const outcome = canonicalOutcome(agentOutcome.result, agentOutcome.transcript);
    // Revalidate the durable claim before publishing any workspace state.
    await heartbeat();
    const stagedInput = { ...input, stagedWorkspaceLocation: stagingWorkspaceLocation(input) };
    let stagedWorkspaceLocation = stagedInput.stagedWorkspaceLocation!;
    try {
      // The callback runs after local tar creation and immediately before the
      // first S3 write. Thus local errors are ordinary failures, while an S3
      // error is marked ambiguous and retains this exact staging intent.
      stagedWorkspaceLocation = await workspace.sync(sessionSignal, async () => {
        await writeAttemptLog(stagedInput, 'staged', outcome.transcript, outcome.result, sessionSignal);
      });
    } catch (error) {
      if (isAmbiguousWorkspaceUpload(error)) {
        await preserveStagedIntent(stagedInput, outcome, deliverySignal());
      } else {
        await fail(heartbeatFailure ?? error);
      }
      return;
    }
    const committedInput = { ...input, stagedWorkspaceLocation };
    let finalDeliverySignal = deliverySignal();
    const nextFinalDeliverySignal = () => {
      if (finalDeliverySignal.aborted) finalDeliverySignal = deliverySignal();
      return finalDeliverySignal;
    };
    let logLocation: string;
    try {
      if (heartbeatFailure) throw heartbeatFailure;
      // Final delivery uses a fresh bounded signal, not the invocation deadline.
      await heartbeatAttempt(input, credential, nextFinalDeliverySignal());
      // Write a post-upload staged intent before the final transcript. If the
      // final write fails, this durable object still names the uploaded snapshot
      // and result for factory reconciliation; if it succeeds ambiguously, the
      // final object simply replaces it with the stronger final evidence.
      await writeAttemptLog(committedInput, 'staged', outcome.transcript, outcome.result, nextFinalDeliverySignal());
      logLocation = await writeAttemptLog(committedInput, 'succeeded', outcome.transcript, outcome.result, nextFinalDeliverySignal());
    } catch {
      // The upload is already durable. Never misreport it as an ordinary failed
      // attempt; the staged intent/final transcript is recovery evidence.
      console.error('workspace finalization failed; staged snapshot requires factory reconciliation');
      return;
    }
    try {
      await completeAttempt(committedInput, 'succeeded', outcome.result, logLocation, credential, nextFinalDeliverySignal());
    } catch {
      // A final transcript is durable recovery evidence if the response or
      // completion request is lost. The factory remains authoritative.
      console.error('attempt completion delivery failed; final transcript remains recovery evidence');
    }
  } catch (error) {
    await fail(heartbeatFailure ?? error);
  } finally {
    clearInterval(heartbeatTimer);
    const pendingHeartbeat = heartbeatPromise;
    if (pendingHeartbeat) {
      try {
        await pendingHeartbeat;
      } catch (error) {
        heartbeatFailure = heartbeatFailure ?? error;
        sessionController.abort(error);
      }
    }
    try {
      if (workspace) await workspace.cleanup();
    } catch {
      // Cleanup is best effort and must not hide the durable attempt outcome.
    } finally {
      clearFactoryApiCredential(input.attemptId);
    }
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
  try {
    // Refuse tampered endpoints, secret references and destinations before an
    // invocation is acknowledged or any background side effect is scheduled.
    factoryAPIBase(input);
    factorySecretArn(input);
    workspaceBucketAndPrefix(input);
    logBucketAndPrefix(input);
    if (input.logKey) validateS3Key(input.logKey);
    if (input.stagedWorkspaceLocation) validateStagedWorkspaceLocation(input, input.stagedWorkspaceLocation);
  } catch {
    sendJson(res, 400, { error: 'invalid invocation' });
    return;
  }
  // Do not trust a delivery identity supplied in the invocation payload.
  // AgentCore retries are separate HTTP deliveries; retries within startAttempt
  // retain the identity assigned here.
  input.deliveryId = runtimeUUID();
  const active = activeAttempts.get(input.attemptId);
  if (active) {
    if (active.identity !== body) {
      sendJson(res, 409, { error: 'attempt identity conflict' });
      return;
    }
    // Acknowledge only the identical active invocation. A different claim or
    // payload is never treated as a duplicate.
    sendJson(res, 202, { status: 'accepted', attemptId: input.attemptId, duplicate: true });
    return;
  }
  addAsyncTask(input.attemptId, body);
  sendJson(res, 202, { status: 'accepted', attemptId: input.attemptId });
  // Start only after the acceptance response has been handed to the runtime.
  setImmediate(() => {
    void runAttempt(input).catch(() => {
      // Keep unexpected failures visible without logging the invocation or any
      // credential. Durable attempt state remains the recovery authority.
      console.error('runtime invocation failed; durable recovery remains authoritative');
    });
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
  "scaffoldContractVersion": %d,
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
    "@aws-sdk/client-s3": "^3.1078.0",
    "@aws-sdk/client-secrets-manager": "^3.1078.0",
    "@strands-agents/sdk": "^1.30.0",
    "openai": "^6.45.0",
    "tar": "^7.4.3",
    "tsx": "^4.19.0",
    "zod": "^4.5.4"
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
