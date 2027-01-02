// spinloop-managed by spinloop runtime deploy.
import { randomUUID } from 'node:crypto';
import { configNumberStrict, configString } from './config.js';
import type { AttemptInput } from './domain/attempt.js';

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

// Parse once at the boundary. Serialization performs the single redaction and
// canonicalization pass; plain-text results remain strings and are redacted too.
function parseSerialized(serialized: string): unknown {
  try { return JSON.parse(serialized); } catch { return serialized; }
}

export function parseJSONResult(result: string): unknown {
  return redactResult(parseSerialized(result));
}

export function canonicalTranscript(transcript: string): string {
  return canonicalJSON(parseSerialized(transcript));
}

// Freeze one canonical outcome for every later log and completion write.
export function canonicalOutcome(result: string, transcript: string): { result: string; transcript: string } {
  return { result: canonicalJSON(parseSerialized(result)), transcript: canonicalJSON(parseSerialized(transcript)) };
}

export function effectiveTimeoutSeconds(input: Pick<AttemptInput, 'timeoutSeconds'>): number | undefined {
  const configured = input.timeoutSeconds ?? configNumberStrict('SPINLOOP_TIMEOUT_SECONDS', 'timeoutSeconds');
  if (configured === undefined) return undefined;
  if (!Number.isFinite(configured) || configured <= 0) {
    throw new Error('SPINLOOP_TIMEOUT_SECONDS must be a positive number');
  }
  return configured;
}

export function invocationTimeoutSignal(input: Pick<AttemptInput, 'timeoutSeconds'>): AbortSignal | undefined {
  const seconds = input.timeoutSeconds;
  if (seconds === undefined) return undefined;
  if (!Number.isFinite(seconds) || seconds <= 0) {
    throw new Error('timeoutSeconds must be a positive number');
  }
  return AbortSignal.timeout(Math.max(1, Math.ceil(seconds * 1000)));
}

// The control plane is trusted. Deployment environment values are authoritative;
// invocation fields remain as compatibility fallbacks for existing deployments.
export function factoryAPIBase(input: AttemptInput): string {
  const base = configString('SPINLOOP_FACTORY_API_URL', 'factoryApiUrl') || input.factoryApiUrl || '';
  if (!base) throw new Error('no factory API URL is configured');
  return base.replace(/\/+$/, '');
}

export function deploymentGatewayURL(): string {
  const raw = configString('SPINLOOP_GATEWAY_URL', 'gatewayUrl') || '';
  if (!raw) throw new Error('no deployment-owned gateway URL is configured');
  return raw.replace(/\/+$/, '');
}

export function factorySecretArn(input: AttemptInput): string {
  const arn = configString('SPINLOOP_FACTORY_API_SECRET_ARN', 'factoryApiSecretArn') || input.factoryApiSecretArn || '';
  if (!arn) throw new Error('no factory API secret ARN is configured');
  return arn;
}

export function deploymentSecretArn(kind: 'gateway' | 'factory-api'): string {
  const environment = kind === 'gateway' ? 'SPINLOOP_GATEWAY_SECRET_ARN' : 'SPINLOOP_FACTORY_API_SECRET_ARN';
  const key = kind === 'gateway' ? 'gatewaySecretArn' : 'factoryApiSecretArn';
  const raw = configString(environment, key) || '';
  if (!raw) throw new Error('no deployment-owned ' + kind + ' secret ARN is configured');
  return raw;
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
