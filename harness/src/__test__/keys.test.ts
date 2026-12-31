import assert from 'node:assert/strict';
import { normalizeS3Prefix, parseS3Location, pathEscape, stagingWorkspaceLocation, validateS3Key } from '../keys.ts';

assert.equal(pathEscape('a/b'), 'a%2Fb');
assert.equal(pathEscape('é'), '%C3%A9');
assert.throws(() => validateS3Key('a/%2e%2e/b'), /encoded dot segment/);
assert.throws(() => normalizeS3Prefix('a//b', 'fallback'), /empty or dot segment/);

const configured = { bucket: 'bucket', prefix: 'prefix' };
assert.deepEqual(parseS3Location('s3://bucket/prefix/key', configured), {
  bucket: 'bucket', key: 'prefix/key',
});
for (const location of [
  'https://bucket/prefix/key',
  's3://other/prefix/key',
  's3://bucket/other/key',
  's3://bucket/prefix/../key',
]) {
  assert.throws(() => parseS3Location(location, configured));
}

const attempt = { attemptId: 'attempt', claim: 'claim', prompt: 'p', itemId: 'item' };
assert.throws(() => stagingWorkspaceLocation({ ...attempt, itemId: '.' }), /unsafe item identity/);
assert.throws(() => stagingWorkspaceLocation({ ...attempt, attemptId: '..' }), /unsafe attempt identity/);
assert.throws(() => stagingWorkspaceLocation({ ...attempt, claim: '' }), /unsafe claim identity/);
