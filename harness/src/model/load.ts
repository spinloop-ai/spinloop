// spinloop-managed by spinloop runtime deploy.
import { GetSecretValueCommand, SecretsManagerClient } from '@aws-sdk/client-secrets-manager';
import { OpenAIModel } from '@strands-agents/sdk/models/openai';
import { configString } from '../config.js';
import { deploymentGatewayURL, deploymentSecretArn, registerCredential } from '../invocation.js';
import { withinSignal } from '../domain/signals.js';

let modelPromise: Promise<OpenAIModel> | undefined;

async function gatewayToken(signal?: AbortSignal): Promise<string> {
  const secretArn = deploymentSecretArn('gateway');
  const client = new SecretsManagerClient({});
  const response = await withinSignal(client.send(
    new GetSecretValueCommand({ SecretId: secretArn }),
    signal ? { abortSignal: signal } : {},
  ), signal);
  const secret = response.SecretString;
  if (!secret) throw new Error('the gateway secret has no string value');
  registerCredential(secret);
  // Accept either a plain token or a JSON object with a token field. The value
  // is never logged or written to the deployment package.
  let parsed: { token?: unknown } | undefined;
  try {
    parsed = JSON.parse(secret) as { token?: unknown };
  } catch {
    // A plain bearer token is not JSON; use it directly.
    return secret;
  }
  if (typeof parsed?.token === 'string') {
    if (parsed.token.length === 0) throw new Error('the gateway secret has an empty token');
    registerCredential(parsed.token);
    return parsed.token;
  }
  if (parsed && typeof parsed === 'object') throw new Error('the gateway secret has no token field');
  return secret;
}

function makeModel(signal?: AbortSignal): OpenAIModel {
  const modelId = configString('SPINLOOP_MODEL', 'model');
  const baseURL = deploymentGatewayURL();
  if (!modelId) throw new Error('the runtime model is not configured');
  const options = {
    api: 'chat' as const,
    modelId,
    // An async setter refreshes the credential instead of freezing a token
    // in the Runtime V2 snapshot. A signaled invocation gets its own model so
    // an expired invocation signal cannot poison a later invocation's cache.
    apiKey: gatewayToken,
    clientConfig: { baseURL },
  };
  if (signal) options.apiKey = () => gatewayToken(signal);
  return new OpenAIModel(options);
}

export function loadModel(signal?: AbortSignal): Promise<OpenAIModel> {
  if (signal) return Promise.resolve().then(() => makeModel(signal));
  if (!modelPromise) {
    modelPromise = Promise.resolve().then(() => makeModel()).catch((error) => {
      modelPromise = undefined;
      throw error;
    });
  }
  return modelPromise;
}
