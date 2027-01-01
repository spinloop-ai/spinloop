import assert from 'node:assert/strict';
import { configNumber, configNumberStrict, configString, parseRuntimeConfig, systemPrompt, workspaceConfig, workspaceExcludes } from '../config.ts';

assert.equal(configString('SPINLOOP_TEST_UNSET', 'model'), 'qwen3.6-27b');
process.env.SPINLOOP_MODEL = '';
assert.equal(configString('SPINLOOP_MODEL', 'model'), 'qwen3.6-27b');
delete process.env.SPINLOOP_MODEL;
assert.throws(() => parseRuntimeConfig({}), /invalid spinloop configuration/);
assert.throws(() => parseRuntimeConfig(null), /invalid spinloop configuration/);
assert.match(systemPrompt(), /Be concise/);
assert.equal(workspaceConfig().bucket, 'workspaces');
assert.equal(workspaceConfig().prefix, 'workspaces');
assert.deepEqual(workspaceExcludes({}), ['node_modules', '.venv']);
assert.deepEqual(workspaceExcludes({ workspaceExcludes: ['payload'] }), ['payload']);
assert.deepEqual(workspaceExcludes({ workspaceExcludes: [] }), []);

const previousModel = process.env.SPINLOOP_MODEL;
process.env.SPINLOOP_MODEL = 'environment-model';
assert.equal(configString('SPINLOOP_MODEL', 'model'), 'environment-model');
if (previousModel === undefined) delete process.env.SPINLOOP_MODEL;
else process.env.SPINLOOP_MODEL = previousModel;
assert.equal(configString('SPINLOOP_MODEL', 'model'), 'qwen3.6-27b');

assert.equal(configNumber('SPINLOOP_MAX_ITERATIONS', 'maxIterations'), 25);
process.env.SPINLOOP_MAX_ITERATIONS = '50';
assert.equal(configNumber('SPINLOOP_MAX_ITERATIONS', 'maxIterations'), 50);
process.env.SPINLOOP_MAX_ITERATIONS = 'not-a-number';
assert.equal(configNumber('SPINLOOP_MAX_ITERATIONS', 'maxIterations'), undefined);
process.env.SPINLOOP_MAX_ITERATIONS = '0';
assert.equal(configNumber('SPINLOOP_MAX_ITERATIONS', 'maxIterations'), undefined);
delete process.env.SPINLOOP_MAX_ITERATIONS;
assert.equal(configNumber('SPINLOOP_MAX_ITERATIONS', 'maxIterations'), 25);

process.env.SPINLOOP_TIMEOUT_SECONDS = 'not-a-number';
assert.throws(() => configNumberStrict('SPINLOOP_TIMEOUT_SECONDS', 'timeoutSeconds'), /positive number/);
delete process.env.SPINLOOP_TIMEOUT_SECONDS;
assert.equal(configNumberStrict('SPINLOOP_TIMEOUT_SECONDS', 'timeoutSeconds'), 600);
