// spinloop-managed by spinloop runtime deploy.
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
