// spinloop-managed by spinloop runtime deploy.
import { createServer, type IncomingMessage, type Server, type ServerResponse } from 'node:http';
import type { AttemptExecution } from '../../application/ports.js';
import type { ActiveAttemptRegistry } from '../../domain/active-attempts.js';
import type { AttemptInput } from '../../domain/attempt.js';
import { factoryAPIBase, factorySecretArn, runtimeUUID } from '../../invocation.js';
import { logBucketAndPrefix, validateS3Key, validateStagedWorkspaceLocation, workspaceBucketAndPrefix } from '../../keys.js';
import { parseInvocation } from './invocation-schema.js';

function sendJson(res: ServerResponse, status: number, body: unknown): void {
  res.writeHead(status, { 'content-type': 'application/json' });
  res.end(JSON.stringify(body));
}

async function readBody(req: IncomingMessage): Promise<string> {
  let body = '';
  for await (const chunk of req) {
    body += chunk.toString();
    if (body.length > 1_000_000) throw new Error('invocation body is too large');
  }
  return body;
}

// RuntimeHttpAdapter is the HTTP interface adapter. It validates and acknowledges
// deliveries before handing them to the application use case.
export class RuntimeHttpAdapter {
  private readonly executor: AttemptExecution;
  private readonly activeAttempts: ActiveAttemptRegistry;

  constructor(executor: AttemptExecution, activeAttempts: ActiveAttemptRegistry) {
    this.executor = executor;
    this.activeAttempts = activeAttempts;
  }

  async handle(req: IncomingMessage, res: ServerResponse): Promise<void> {
    if (req.method === 'GET' && req.url === '/ping') {
      sendJson(res, 200, this.activeAttempts.payload());
      return;
    }
    if (req.method !== 'POST' || req.url !== '/invocations') {
      sendJson(res, 404, { error: 'not found' });
      return;
    }
    let body: string;
    try {
      body = await readBody(req);
    } catch {
      sendJson(res, 413, { error: 'invocation body is too large' });
      return;
    }
    let input: AttemptInput;
    try {
      input = parseInvocation(body);
    } catch {
      sendJson(res, 400, { error: 'invalid invocation' });
      return;
    }
    if (!this.validateInvocation(input, res)) return;
    // Do not trust a delivery identity supplied in the invocation payload.
    // AgentCore retries are separate HTTP deliveries; retries within startAttempt
    // retain the identity assigned here.
    input.deliveryId = runtimeUUID();
    const active = this.activeAttempts.identity(input.attemptId);
    if (active) {
      if (active !== body) {
        sendJson(res, 409, { error: 'attempt identity conflict' });
        return;
      }
      // Acknowledge only the identical active invocation. A different claim or
      // payload is never treated as a duplicate.
      sendJson(res, 202, { status: 'accepted', attemptId: input.attemptId, duplicate: true });
      return;
    }
    this.activeAttempts.start(input.attemptId, body);
    sendJson(res, 202, { status: 'accepted', attemptId: input.attemptId });
    // Start only after the acceptance response has been handed to the runtime.
    setImmediate(() => {
      void this.executor.execute(input).catch(() => {
        // Keep unexpected failures visible without logging the invocation or any
        // credential. Durable attempt state remains the recovery authority.
        console.error('runtime invocation failed; durable recovery remains authoritative');
      });
    });
  }

  private validateInvocation(input: AttemptInput, res: ServerResponse): boolean {
    try {
      // The control plane is trusted. Check only that its configuration is
      // present before acknowledging; storage confinement remains in the writers.
      factoryAPIBase(input);
      factorySecretArn(input);
      workspaceBucketAndPrefix(input);
      logBucketAndPrefix(input);
      if (input.logKey) validateS3Key(input.logKey);
      if (input.stagedWorkspaceLocation) validateStagedWorkspaceLocation(input, input.stagedWorkspaceLocation);
      return true;
    } catch {
      sendJson(res, 400, { error: 'invalid invocation' });
      return false;
    }
  }
}

export function createRuntimeServer(executor: AttemptExecution, activeAttempts: ActiveAttemptRegistry): Server {
  const adapter = new RuntimeHttpAdapter(executor, activeAttempts);
  return createServer((req, res) => {
    void adapter.handle(req, res).catch(() => {
      if (!res.headersSent) sendJson(res, 500, { error: 'internal error' });
      else res.end();
    });
  });
}
