// spinloop-managed by spinloop runtime deploy.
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
    if (secretVersion && response.VersionId !== secretVersion) {
      throw new Error('Secrets Manager returned a different factory API secret version');
    }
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
