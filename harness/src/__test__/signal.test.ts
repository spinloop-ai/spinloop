import assert from 'node:assert/strict';
import { anySignal, sleep, throwIfAborted, withinSignal } from '../signal.ts';

assert.equal(await withinSignal(Promise.resolve(3)), 3);
assert.doesNotThrow(() => throwIfAborted());
const controller = new AbortController();
controller.abort(new Error('stop'));
assert.throws(() => throwIfAborted(controller.signal), /stop/);

assert.equal(anySignal([]), undefined);
assert.equal(anySignal([undefined]), undefined);
const first = new AbortController();
const second = new AbortController();
assert.equal(anySignal([first.signal]), first.signal);
const combined = anySignal([first.signal, second.signal]);
assert.ok(combined);
second.abort(new Error('second stopped'));
assert.equal(combined.aborted, true);

await sleep(1);
const sleeping = new AbortController();
const pendingSleep = sleep(1_000, sleeping.signal);
sleeping.abort(new Error('wake'));
await assert.rejects(pendingSleep, /wake/);
