import assert from 'node:assert/strict';
import { factoryAPIBase, factorySecretArn } from '../invocation.ts';

const input = {
  attemptId: 'legacy-attempt', claim: 'legacy-claim', prompt: 'p',
  factoryApiUrl: 'https://legacy.example/v1/', factoryApiSecretArn: 'legacy-arn',
};
assert.equal(factoryAPIBase(input), 'https://legacy.example/v1');
assert.equal(factorySecretArn(input), 'legacy-arn');
process.env.SPINLOOP_FACTORY_API_URL = 'https://deployment.example/';
assert.equal(factoryAPIBase(input), 'https://deployment.example');
delete process.env.SPINLOOP_FACTORY_API_URL;
