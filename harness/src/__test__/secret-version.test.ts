import assert from 'node:assert/strict';
import { factoryApiCredential } from '../completion.ts';
const arn = 'arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop/runtime/strands/factory-api-abc123';
const input = {
  attemptId: 'attempt-version', claim: 'claim-1', prompt: 'p',
  factoryApiSecretArn: arn, factoryApiSecretVersion: 'version-1',
};
const versions = [];
globalThis.__secretSend = async (command) => {
  versions.push(command.input.VersionId);
  return { SecretString: 'secret', VersionId: command.input.VersionId };
};
const first = await factoryApiCredential(input);
assert.equal(await factoryApiCredential(input), first);
assert.deepEqual(versions, ['version-1']);
await factoryApiCredential({ ...input, factoryApiSecretVersion: 'version-2' });
assert.deepEqual(versions, ['version-1', 'version-2']);
await factoryApiCredential(input);
assert.deepEqual(versions, ['version-1', 'version-2'], 'the original version must remain cached independently');

globalThis.__secretSend = async () => ({ SecretString: 'secret', VersionId: 'version-other' });
await assert.rejects(
  factoryApiCredential({ ...input, attemptId: 'attempt-version-mismatch', factoryApiSecretVersion: 'version-1' }),
  /different factory API secret version/,
);
