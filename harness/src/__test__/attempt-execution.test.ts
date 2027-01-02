import assert from 'node:assert/strict';
import { AttemptExecutor } from '../application/attempt-execution.ts';
import { ActiveAttemptRegistry } from '../domain/active-attempts.ts';

const input = { attemptId: 'attempt-1', claim: 'claim-1', prompt: 'do work', itemId: 'item-1' };
const events: string[] = [];
const registry = new ActiveAttemptRegistry();
registry.start(input.attemptId, 'delivery');
const workspace = {
  dir: '/workspace',
  parentDir: '/parent',
  sync: async (_signal, beforeUpload) => {
    events.push('sync');
    await beforeUpload?.();
    return 's3://committed';
  },
  cleanup: async () => { events.push('cleanup'); },
};
const ports = {
  factory: {
    start: async () => {
      events.push('start');
      return { attemptId: input.attemptId, started: true, status: 'active', executionState: 'running' };
    },
    heartbeat: async () => { events.push('heartbeat'); },
    credential: async () => {
      events.push('credential');
      return 'credential';
    },
    clearCredential: () => { events.push('clear'); },
    writeLog: async (_input, status) => {
      events.push(status);
      return 'log-location';
    },
    complete: async (_input, status) => { events.push('complete:' + status); },
  },
  workspace: {
    prepare: async () => {
      events.push('prepare');
      return workspace;
    },
    isAmbiguousUpload: () => false,
    stagingLocation: () => 's3://staged',
  },
  agent: {
    run: async () => {
      events.push('agent');
      return { result: 'result', transcript: '{}' };
    },
  },
  shell: {
    run: async () => { throw new Error('shell should not run for a prompt'); },
  },
  policy: {
    invocationSignal: () => undefined,
    canonicalOutcome: (result, transcript) => ({ result, transcript }),
    canonicalJSON: (value) => JSON.stringify(value),
    redact: (error) => String(error),
  },
};

await new AttemptExecutor(ports, registry).execute(input);
assert.deepEqual(events, [
  'start', 'credential', 'heartbeat', 'prepare', 'agent', 'heartbeat', 'sync', 'staged',
  'heartbeat', 'staged', 'succeeded', 'complete:succeeded', 'cleanup', 'clear', 'clear',
]);
assert.equal(registry.identity(input.attemptId), undefined);

const noStartEvents: string[] = [];
const noStartRegistry = new ActiveAttemptRegistry();
noStartRegistry.start(input.attemptId, 'delivery');
const noStartPorts = {
  ...ports,
  factory: {
    ...ports.factory,
    start: async () => ({ attemptId: input.attemptId, started: false }),
    clearCredential: () => { noStartEvents.push('clear'); },
  },
};
await new AttemptExecutor(noStartPorts, noStartRegistry).execute(input);
assert.deepEqual(noStartEvents, ['clear']);
assert.equal(noStartRegistry.identity(input.attemptId), undefined);
