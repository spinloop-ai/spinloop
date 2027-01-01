import assert from 'node:assert/strict';
import { workspaceExcludes } from '../config.ts';

assert.deepEqual(workspaceExcludes({}), ['secrets']);
assert.deepEqual(workspaceExcludes({ workspaceExcludes: ['payload'] }), ['secrets']);
