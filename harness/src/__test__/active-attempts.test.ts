import assert from 'node:assert/strict';
import { ActiveAttemptRegistry } from '../domain/active-attempts.ts';

let now = 1_000;
const registry = new ActiveAttemptRegistry(() => now);
assert.deepEqual(registry.payload(), { status: 'Healthy' });
registry.start('attempt-1', '{"attemptId":"attempt-1"}');
assert.equal(registry.identity('attempt-1'), '{"attemptId":"attempt-1"}');
assert.deepEqual(registry.payload(), { status: 'HealthyBusy' });
now = 2_000;
registry.complete('attempt-1');
assert.equal(registry.identity('attempt-1'), undefined);
assert.deepEqual(registry.payload(), { status: 'Healthy' });
registry.start('attempt-2', 'body-2');
registry.start('attempt-2', 'body-2');
assert.equal(registry.identity('attempt-2'), 'body-2');
registry.complete('attempt-2');
assert.deepEqual(registry.payload(), { status: 'Healthy' });
