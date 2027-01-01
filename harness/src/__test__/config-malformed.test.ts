import assert from 'node:assert/strict';
import { configString } from '../config.ts';

assert.throws(
  () => configString('SPINLOOP_TEST_UNSET', 'model'),
  /could not read spinloop.config.json|invalid spinloop configuration/,
);
