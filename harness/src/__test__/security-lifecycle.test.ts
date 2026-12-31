import assert from 'node:assert/strict';
import {
  AttemptCredentialCache, canonicalJSON, canonicalOutcome, canonicalTranscript, effectiveTimeoutSeconds, factoryAPIBase,
  factorySecretArn, invocationTimeoutSignal, isUnsafeFactoryHost, parseJSONResult, redactCredentials,
  registerCredential, runtimeUUID,
} from '../invocation.ts';
import {
  joinS3Key, logBucketAndPrefix, normalizeS3Prefix, stagingWorkspaceLocation, validateS3Key,
  validateStagedWorkspaceLocation, workspaceBucketAndPrefix,
} from '../keys.ts';
import { withinSignal } from '../signal.ts';
import { clearFactoryApiCredential, completeAttempt, completionIdempotencyKey, factoryApiCredential, writeAttemptLog } from '../completion.ts';

const arn = 'arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop/runtime/strands/factory-api-abc123';
const rotatedArn = 'arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop/runtime/strands/factory-api-def456';
const input = {
  attemptId: 'attempt-hmac', claim: 'claim-1', prompt: 'p', itemId: 'item-1',
  factoryApiUrl: 'https://factory.example/v1', factoryApiSecretArn: arn,
  sessionId: 'session-1', workspaceBucket: 'workspaces', workspacePrefix: 'workspaces',
  logBucket: 'logs', logPrefix: 'logs',
};
const clearEnv = () => {
  for (const name of [
    'SPINLOOP_RUNTIME_NAME', 'SPINLOOP_REGION', 'SPINLOOP_ACCOUNT',
    'SPINLOOP_FACTORY_API_URL', 'SPINLOOP_FACTORY_API_SECRET_ARN',
    'SPINLOOP_WORKSPACE_BUCKET', 'SPINLOOP_WORKSPACE_PREFIX',
    'SPINLOOP_LOG_BUCKET', 'SPINLOOP_LOG_PREFIX', 'SPINLOOP_TIMEOUT_SECONDS',
  ]) delete process.env[name];
};

clearEnv();
for (const bad of ['.', '..', './item', '../item', 'a/./b', 'a/../b', '/a', 'a//b', 'a/%2e%2e/b', 'a/%2e%2e%2fb']) {
  assert.throws(() => validateS3Key(bad), bad);
}
assert.equal(normalizeS3Prefix('/workspaces/', 'workspaces'), 'workspaces');
assert.equal(joinS3Key('/workspaces/', 'items/a.tar.gz'), 'workspaces/items/a.tar.gz');
assert.equal(stagingWorkspaceLocation(input), 's3://workspaces/workspaces/staging/item-1/attempt-hmac/claim-1.tar.gz');
assert.throws(() => validateStagedWorkspaceLocation(input, 's3://workspaces/workspaces/staging/item-1/../claim-1.tar.gz'));
assert.match(runtimeUUID(), /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/);
assert.notEqual(runtimeUUID(), runtimeUUID());

process.env.SPINLOOP_TIMEOUT_SECONDS = '0.05';
assert.equal(effectiveTimeoutSeconds({}), 0.05);
const timeout = invocationTimeoutSignal({});
assert.ok(timeout);
await new Promise((resolve) => setTimeout(resolve, 80));
assert.equal(timeout.aborted, true);
assert.equal(effectiveTimeoutSeconds({ timeoutSeconds: 3 }), 3);
process.env.SPINLOOP_TIMEOUT_SECONDS = 'not-a-number';
assert.throws(() => effectiveTimeoutSeconds({}));
delete process.env.SPINLOOP_TIMEOUT_SECONDS;

clearEnv();
// With no deployment URL, the factory's per-attempt URL remains valid, but
// credential-bearing requests may not target local or link-local destinations.
assert.equal(factoryAPIBase({ ...input, factoryApiUrl: 'http://factory.test/v1/' }), 'http://factory.test/v1');
assert.equal(factorySecretArn(input), arn);
for (const unsafe of [
  'http://127.0.0.1/v1', 'http://localhost/v1', 'http://169.254.169.254/v1',
  'http://10.0.0.1/v1', 'http://192.168.1.1/v1', 'http://[::1]/v1', 'http://[fe80::1]/v1',
  'http://[::ffff:127.0.0.1]/v1', 'http://0.0.0.0/v1', 'http://100.64.0.1/v1',
]) {
  assert.throws(() => factoryAPIBase({ ...input, factoryApiUrl: unsafe }), unsafe);
}
assert.equal(isUnsafeFactoryHost('factory.example'), false);
assert.equal(isUnsafeFactoryHost('127.0.0.1'), true);

clearEnv();
process.env.SPINLOOP_RUNTIME_NAME = 'strands';
process.env.SPINLOOP_REGION = 'us-east-1';
process.env.SPINLOOP_ACCOUNT = '123456789012';
process.env.SPINLOOP_FACTORY_API_URL = 'https://factory.example/v1';
process.env.SPINLOOP_FACTORY_API_SECRET_ARN = arn;
assert.equal(factoryAPIBase({ ...input, factoryApiUrl: 'https://factory.example/v1/' }), 'https://factory.example/v1');
assert.equal(factorySecretArn({ ...input, factoryApiSecretArn: undefined }), arn);
assert.throws(() => factoryAPIBase({ ...input, factoryApiUrl: 'https://evil.example/v1' }));
assert.throws(() => factoryAPIBase({ ...input, factoryApiUrl: 'https://user:pass@factory.example/v1' }));
assert.throws(() => factoryAPIBase({ ...input, factoryApiUrl: 'https://factory.example/v1/../other' }));
assert.throws(() => factoryAPIBase({ ...input, factoryApiUrl: 'https:factory.example/v1' }));
assert.throws(() => factorySecretArn({ ...input, factoryApiSecretArn: rotatedArn }));
assert.throws(() => factorySecretArn({ ...input, factoryApiSecretArn: arn.replace(/-abc123$/, '') }));

clearEnv();
let secretReads = 0;
globalThis.__secretSend = async () => {
  secretReads += 1;
  return { SecretString: '{"token":"factory-canary"}' };
};
const first = await factoryApiCredential(input);
assert.equal(first, __EXPECTED_CREDENTIAL__);
assert.equal(await factoryApiCredential(input), first);
assert.equal(secretReads, 1);
await factoryApiCredential({ ...input, factoryApiSecretArn: rotatedArn });
assert.equal(secretReads, 2, 'a rotated reference must not reuse the old promise');
clearFactoryApiCredential(input.attemptId);
await factoryApiCredential(input);
assert.equal(secretReads, 3, 'clear must evict every reference for the attempt');
registerCredential('gateway-canary');
const redacted = redactCredentials(new Error('gateway-canary factory-canary'));
assert.equal(redacted.includes('gateway-canary'), false);
assert.equal(redacted.includes('factory-canary'), false);
const safeJSON = canonicalJSON({ z: 'factory-canary', a: 'gateway-canary' });
assert.equal(safeJSON.includes('canary'), false);
assert.throws(() => canonicalJSON({ 'factory-canary': 'safe' }));
assert.ok(safeJSON.indexOf('"a"') < safeJSON.indexOf('"z"'));
assert.deepEqual(parseJSONResult('{"b":2,"a":1}'), { a: 1, b: 2 });
assert.deepEqual(parseJSONResult('{"z":"safe","a":"factory-canary"}'), { a: '[redacted]', z: 'safe' });
assert.equal(parseJSONResult('factory-canary'), '[redacted]');
assert.equal(parseJSONResult('"factory-canary"'), '[redacted]');
assert.equal(canonicalJSON(parseJSONResult('factory-canary')), '"[redacted]"');
assert.equal(canonicalJSON({ z: 'safe', a: 1 }), '{"a":1,"z":"safe"}');
const frozen = canonicalOutcome('factory-canary', '{"z":1,"a":2}');
assert.equal(frozen.result, '"[redacted]"');
assert.equal(frozen.transcript, '{"a":2,"z":1}');
assert.deepEqual(canonicalOutcome(frozen.result, frozen.transcript), frozen);

const controller = new AbortController();
controller.abort(new Error('already aborted'));
let rejectLater;
const later = new Promise((_, reject) => { rejectLater = reject; });
const unhandled = [];
const onUnhandled = (error) => unhandled.push(error);
process.on('unhandledRejection', onUnhandled);
await assert.rejects(withinSignal(later, controller.signal), /already aborted/);
rejectLater(new Error('late rejection'));
await new Promise((resolve) => setImmediate(resolve));
process.off('unhandledRejection', onUnhandled);
assert.deepEqual(unhandled, []);

clearEnv();
process.env.SPINLOOP_RUNTIME_NAME = 'strands';
process.env.SPINLOOP_REGION = 'us-east-1';
process.env.SPINLOOP_ACCOUNT = '123456789012';
process.env.SPINLOOP_FACTORY_API_URL = 'https://factory.example/v1';
process.env.SPINLOOP_FACTORY_API_SECRET_ARN = arn;
process.env.SPINLOOP_WORKSPACE_BUCKET = 'workspaces';
process.env.SPINLOOP_WORKSPACE_PREFIX = '/workspaces/';
process.env.SPINLOOP_LOG_BUCKET = 'logs';
process.env.SPINLOOP_LOG_PREFIX = '/logs/';
assert.throws(() => workspaceBucketAndPrefix({ ...input, workspaceBucket: 'other-bucket' }));
assert.throws(() => logBucketAndPrefix({ ...input, logPrefix: 'other-prefix' }));
const evidenceInput = {
  ...input,
  attemptId: 'attempt-evidence',
  stagedWorkspaceLocation: stagingWorkspaceLocation({ ...input, attemptId: 'attempt-evidence' }),
};
let putBody = '';
let puts = 0;
globalThis.__s3Send = async (command) => {
  if (command.operation === 'HeadObject') return { ContentLength: 123 };
  if (command.operation === 'PutObject') {
    puts += 1;
    putBody = command.input.Body;
    return {};
  }
  throw new Error('unexpected S3 operation');
};
const logLocation = await writeAttemptLog(evidenceInput, 'succeeded', '{"z":"gateway-canary","a":1}', '{"z":"factory-canary","a":1}');
assert.equal(logLocation, 's3://logs/logs/attempts/attempt-evidence/transcript.json');
const evidence = JSON.parse(putBody);
assert.equal(evidence.workspaceLocation, evidenceInput.stagedWorkspaceLocation);
assert.deepEqual(evidence.result, { a: 1, z: '[redacted]' });
assert.equal(evidence.transcript, '{"a":1,"z":"[redacted]"}');
assert.equal(putBody.includes('factory-canary'), false);
assert.equal(putBody.includes('gateway-canary'), false);
assert.ok(putBody.indexOf('"a"') < putBody.indexOf('"z"'));
assert.equal(canonicalTranscript(evidence.transcript), evidence.transcript);
let completionBody = '';
let completionKey = '';
globalThis.fetch = async (_url, init) => {
  completionBody = init.body;
  completionKey = init.headers['idempotency-key'];
  return new Response(null, { status: 202 });
};
await completeAttempt(evidenceInput, 'succeeded', '{"z":"factory-canary","a":1}', logLocation, 'explicit-credential');
const completion = JSON.parse(completionBody);
assert.deepEqual(completion.result, evidence.result);
assert.equal(completion.workspaceLocation, evidence.workspaceLocation);
assert.equal(completion.logLocation, logLocation);
assert.equal(completionKey, completionIdempotencyKey(evidenceInput));
assert.equal(completionKey, 'attempt-evidence:completion:claim-1');
assert.equal(completionIdempotencyKey({ ...evidenceInput, deliveryId: 'delivery-one' }), completionIdempotencyKey({ ...evidenceInput, deliveryId: 'delivery-two' }));
globalThis.__s3Send = async (command) => {
  if (command.operation === 'HeadObject') throw Object.assign(new Error('missing'), { name: 'NotFound' });
  if (command.operation === 'PutObject') puts += 1;
  return {};
};
await assert.rejects(writeAttemptLog(evidenceInput, 'succeeded', '{}', '{}'));
assert.equal(puts, 1, 'a missing staging object must not produce a final transcript');

clearEnv();
const cache = new AttemptCredentialCache();
let resolvePending;
const pending = new Promise((resolve) => { resolvePending = resolve; });
cache.set('a', 'one', pending);
cache.set('a', 'two', Promise.resolve('two'));
assert.equal(cache.get('a', 'one'), pending);
cache.clear('a');
assert.equal(cache.get('a', 'one'), undefined);
resolvePending('one');
let rejectOld;
const old = new Promise((_, reject) => { rejectOld = reject; });
cache.set('b', 'old', old);
cache.clear('b');
const replacement = Promise.resolve('replacement');
cache.set('b', 'new', replacement);
rejectOld(new Error('old failure'));
await new Promise((resolve) => setImmediate(resolve));
assert.equal(cache.get('b', 'new'), replacement);
