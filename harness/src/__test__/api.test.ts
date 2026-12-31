import assert from 'node:assert/strict';
import { completeAttempt, heartbeatAttempt, startAttempt } from '../completion.ts';
import { deploymentGatewayURL, deploymentSecretArn, factoryAPIBase, factorySecretArn } from '../invocation.ts';

const arn = 'arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop/runtime/strands/factory-api-abc123';
const input = {
  attemptId: 'attempt-api', claim: 'claim-api', prompt: 'p', itemId: 'item-api',
  factoryApiUrl: 'https://factory.example/v1', factoryApiSecretArn: arn,
  sessionId: 'session-api', deliveryId: 'delivery-api',
  workspaceBucket: 'workspaces', workspacePrefix: 'workspaces',
  logBucket: 'logs', logPrefix: 'logs',
};
for (const name of [
  'SPINLOOP_FACTORY_API_URL', 'SPINLOOP_FACTORY_API_SECRET_ARN',
  'SPINLOOP_WORKSPACE_BUCKET', 'SPINLOOP_WORKSPACE_PREFIX',
  'SPINLOOP_LOG_BUCKET', 'SPINLOOP_LOG_PREFIX', 'SPINLOOP_GATEWAY_URL',
  'SPINLOOP_GATEWAY_SECRET_ARN',
]) delete process.env[name];
Object.assign(process.env, {
  SPINLOOP_FACTORY_API_URL: 'https://factory.example/v1',
  SPINLOOP_FACTORY_API_SECRET_ARN: arn,
  SPINLOOP_WORKSPACE_BUCKET: 'workspaces',
  SPINLOOP_WORKSPACE_PREFIX: 'workspaces',
  SPINLOOP_LOG_BUCKET: 'logs',
  SPINLOOP_LOG_PREFIX: 'logs',
});

let startRequest: { url: string; init: RequestInit } | undefined;
globalThis.fetch = async (url, init = {}) => {
  if (String(url).endsWith('/start')) {
    startRequest = { url: String(url), init };
    return new Response(JSON.stringify({
      attemptId: input.attemptId, started: true, status: 'active', executionState: 'running',
    }), { status: 202 });
  }
  if (String(url).endsWith('/heartbeat')) return new Response(null, { status: 202 });
  throw new Error('unexpected request: ' + String(url));
};
const decision = await startAttempt(input, 'explicit-credential');
assert.equal(decision.started, true);
assert.equal(new Headers(startRequest?.init.headers).get('idempotency-key'), 'attempt-api:start:delivery-api');
assert.equal(JSON.parse(String(startRequest?.init.body)).claim, 'claim-api');
await heartbeatAttempt(input, 'explicit-credential');

globalThis.fetch = async () => new Response(JSON.stringify({ attemptId: 'other', started: true }), { status: 200 });
await assert.rejects(startAttempt({ ...input, deliveryId: 'delivery-invalid' }, 'explicit-credential'), /invalid decision identity/);
globalThis.fetch = async () => new Response('no', { status: 400 });
await assert.rejects(startAttempt({ ...input, deliveryId: 'delivery-refused' }, 'explicit-credential'), /refused start \(400\)/);
globalThis.fetch = async () => new Response(null, { status: 500 });
await assert.rejects(heartbeatAttempt(input, 'explicit-credential'), /heartbeat failed \(500\)/);

let completionBody = '';
globalThis.fetch = async (_url, init = {}) => {
  completionBody = String(init.body);
  return new Response(null, { status: 202 });
};
await completeAttempt(input, 'failed', 'boom', '', 'explicit-credential');
assert.equal(JSON.parse(completionBody).status, 'failed');
assert.equal(JSON.parse(completionBody).error, 'boom');

process.env.SPINLOOP_GATEWAY_URL = 'https://gateway.example/';
process.env.SPINLOOP_GATEWAY_SECRET_ARN = 'gateway-arn';
assert.equal(deploymentGatewayURL(), 'https://gateway.example');
assert.equal(deploymentSecretArn('gateway'), 'gateway-arn');
delete process.env.SPINLOOP_FACTORY_API_URL;
delete process.env.SPINLOOP_FACTORY_API_SECRET_ARN;
// The generated deployment file is authoritative over invocation fallbacks.
assert.equal(factoryAPIBase(input), 'https://factory.example');
assert.equal(factorySecretArn(input), arn);
assert.equal(factoryAPIBase({ ...input, factoryApiUrl: undefined }), 'https://factory.example');
assert.equal(factorySecretArn({ ...input, factoryApiSecretArn: undefined }), arn);
