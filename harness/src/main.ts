// spinloop-managed by spinloop runtime deploy.
// This is the AgentCore HTTP Runtime V2 contract. The server is intentionally
// small and explicit: /invocations acknowledges before the Strands loop starts.
import { createServer } from 'node:http';
import { z } from 'zod';
import { runAgent } from './agent.js';
import { runShell } from './shell.js';
import { clearFactoryApiCredential, completeAttempt, factoryApiCredential, heartbeatAttempt, startAttempt, writeAttemptLog, type AttemptStartDecision } from './completion.js';
import { canonicalJSON, canonicalOutcome, factoryAPIBase, factorySecretArn, invocationTimeoutSignal, redactCredentials, runtimeUUID } from './invocation.js';
import { logBucketAndPrefix, validateS3Key, validateStagedWorkspaceLocation, workspaceBucketAndPrefix } from './keys.js';
import { anySignal, withinSignal } from './signal.js';
import { isAmbiguousWorkspaceUpload, prepareWorkspace, stagingWorkspaceLocation, type PreparedWorkspace } from './workspace.js';
import type { AttemptInput } from './types.js';

export const invocationSchema = z.object({
  attemptId: z.string().min(1),
  claim: z.string().min(1),
  prompt: z.string().min(1).optional(),
  run: z.string().min(1).optional(),
  instructions: z.never().optional(),
  workflow: z.string().optional(),
  step: z.string().optional(),
  stepIndex: z.number().int().positive().optional(),
  stepCount: z.number().int().positive().optional(),
  // Trusted control-plane compatibility fields. Deployment environment values
  // take precedence; these are not independently authenticated config sources.
  factoryApiUrl: z.string().optional(),
  factoryApiSecretArn: z.string().optional(),
  factoryApiSecretVersion: z.string().optional(),
  itemId: z.string().min(1).refine((id) => id !== '.' && id !== '..' && !id.includes('/') && !id.includes('\\')).optional(),
  logKey: z.string().min(1).optional(),
  sessionId: z.string().optional(),
  workspaceBucket: z.string().optional(),
  workspacePrefix: z.string().optional(),
  workspaceExcludes: z.array(z.string().min(1)).optional(),
  // Context coordinates are locations and digests, never credentials or inline
  // repository contents. They are optional so older invocations stay valid.
  contextBundle: z.string().min(1).optional(),
  contextHash: z.string().min(1).optional(),
  contextManifestHash: z.string().min(1).optional(),
  logBucket: z.string().optional(),
  logPrefix: z.string().optional(),
  stagedWorkspaceLocation: z.string().optional(),
  maxIterations: z.number().int().positive().optional(),
  maxTokens: z.number().int().positive().optional(),
  timeoutSeconds: z.number().int().positive().optional(),
}).passthrough().refine((value) => (value.prompt !== undefined) !== (value.run !== undefined), {
  message: 'exactly one of prompt or run is required',
}).superRefine((input, context) => {
  if (input.contextBundle && !input.contextHash) {
    context.addIssue({ code: 'custom', path: ['contextHash'], message: 'contextHash is required with contextBundle' });
  }
  if (!input.contextBundle && input.contextHash) {
    context.addIssue({ code: 'custom', path: ['contextBundle'], message: 'contextBundle is required with contextHash' });
  }
  if (!input.contextBundle && input.contextManifestHash) {
    context.addIssue({ code: 'custom', path: ['contextBundle'], message: 'contextBundle is required with contextManifestHash' });
  }
});

// AgentCore can retry an invocation after a lost response. The active guard
// suppresses only the same active attempt identity; it never suppresses a retry
// after a failed delivery. Durable attempt state is authoritative across
// runtime processes and after completion.
const activeAttempts = new Map<string, { identity: string }>();
let lastHealth = 'Healthy';
let lastHealthUpdate = 0;

function healthPayload(): Record<string, unknown> {
  const status = activeAttempts.size > 0 ? 'HealthyBusy' : 'Healthy';
  const payload: Record<string, unknown> = { status };
  let changed = false;
  if (status !== lastHealth) {
    lastHealth = status;
    lastHealthUpdate = Math.floor(Date.now() / 1000);
    changed = true;
  }
  if (changed) payload.time_of_last_update = lastHealthUpdate;
  return payload;
}

function addAsyncTask(attemptId: string, identity: string): void {
  activeAttempts.set(attemptId, { identity });
  healthPayload();
}

function completeAsyncTask(attemptId: string): void {
  activeAttempts.delete(attemptId);
  healthPayload();
}

function sendJson(res: import('node:http').ServerResponse, status: number, body: unknown): void {
  res.writeHead(status, { 'content-type': 'application/json' });
  res.end(JSON.stringify(body));
}

async function readBody(req: import('node:http').IncomingMessage): Promise<string> {
  let body = '';
  for await (const chunk of req) {
    body += chunk.toString();
    if (body.length > 1_000_000) throw new Error('invocation body is too large');
  }
  return body;
}

function redact(error: unknown, credential?: string): string {
  return redactCredentials(error, credential);
}

async function failAttempt(input: AttemptInput, error: unknown, credential?: string, parentSignal?: AbortSignal): Promise<void> {
  const message = redact(error, credential);
  // The invocation deadline may already have fired. Failure delivery gets a
  // fresh bounded signal rather than inheriting that aborted signal.
  const deliverySignal = parentSignal && !parentSignal.aborted ? parentSignal : AbortSignal.timeout(240_000);
  let logLocation = '';
  try {
    logLocation = await writeAttemptLog(input, 'failed', canonicalJSON({ error: message }), message, deliverySignal);
  } catch {
    // The durable attempt remains recoverable when the log store is down.
  }
  const completionSignal = deliverySignal.aborted ? AbortSignal.timeout(240_000) : deliverySignal;
  try {
    await completeAttempt(input, 'failed', message, logLocation, credential, completionSignal);
  } catch {
    // The factory can recover the attempt; do not claim remote termination.
  }
}

// Keep an exact, durable staging intent after an ambiguous upload or a failed
// final transcript. The factory's recovery pass reconciles this object; an
// ambiguous S3 result must never be turned into an ordinary failed completion.
async function preserveStagedIntent(
  input: AttemptInput,
  outcome: { result: string; transcript: string },
  signal: AbortSignal,
): Promise<void> {
  try {
    await writeAttemptLog(input, 'staged', outcome.transcript, outcome.result, signal);
  } catch {
    // Do not overwrite the intent with a misleading terminal result. Report a
    // constant message; the invocation and credentials stay private.
    console.error('could not refresh staged workspace intent; factory reconciliation required');
  }
}

async function runAttempt(input: AttemptInput): Promise<void> {
  try {
    // Only the payload timeout bounds the invocation. The environment fallback
    // belongs to the agent loop, not to start, workspace or final delivery.
    const invocationSignal = invocationTimeoutSignal(input);
    const decision = await startAttempt(input, undefined, invocationSignal);
    if (!decision.started) return;
    // This signal is independent of the invocation deadline so a timeout can
    // still produce a bounded failure log and completion request.
    const deliverySignal = () => AbortSignal.timeout(240_000);
    await runClaimedAttempt(input, invocationSignal, decision, deliverySignal);
  } catch {
    // An unknown start or claim decision is not permission to execute or to
    // fail another process's claim. Leave it for durable factory recovery.
    console.error('attempt execution failed; durable recovery remains authoritative');
  } finally {
    // Start failures and no-start duplicates must not leave a credential cached
    // for a later attempt or a rotated secret reference.
    clearFactoryApiCredential(input.attemptId);
    completeAsyncTask(input.attemptId);
  }
}

async function runClaimedAttempt(
  input: AttemptInput,
  parentSignal: AbortSignal | undefined,
  decision: AttemptStartDecision,
  deliverySignal: () => AbortSignal,
): Promise<void> {
  const sessionController = new AbortController();
  const sessionSignal = anySignal([parentSignal, sessionController.signal]) ?? sessionController.signal;
  let credential: string | undefined;
  let workspace: PreparedWorkspace | undefined;
  let heartbeatPromise: Promise<void> | undefined;
  let heartbeatFailure: unknown;
  const heartbeat = (): Promise<void> => {
    if (!heartbeatPromise) {
      heartbeatPromise = heartbeatAttempt(input, credential, sessionSignal).finally(() => {
        heartbeatPromise = undefined;
      });
    }
    return heartbeatPromise;
  };
  const heartbeatTimer = setInterval(() => {
    void heartbeat().catch((error) => {
      // A live agent must not continue after its lease can no longer be
      // renewed. Abort the session signal and deliver a failure with the
      // independent delivery signal instead of ignoring the heartbeat error.
      heartbeatFailure = error;
      sessionController.abort(error);
    });
  }, 30_000);
  const fail = async (error: unknown): Promise<void> => {
    sessionController.abort(error);
    await failAttempt(input, error, credential, deliverySignal());
  };
  try {
    credential = await withinSignal(factoryApiCredential(input, sessionSignal), sessionSignal);
    // A start decision is not a continuing claim. Await a successful heartbeat
    // before mirror-in or agent startup.
    await heartbeat();
    workspace = await prepareWorkspace(input, sessionSignal, {
      location: decision.workspaceLocation || '',
      pointer: decision.workspacePointer === true,
    });
    const agentOutcome = input.run
      ? await runShell(input, workspace.dir, sessionSignal, async (output) => {
        // Staged snapshots make partial output durable while the command runs;
        // the final transcript below replaces the last snapshot atomically.
        await writeAttemptLog(input, 'staged', canonicalJSON({ output }), output, sessionSignal);
      }, workspace.parentDir)
      : await runAgent(input, workspace.dir, sessionSignal);
    const outcome = canonicalOutcome(agentOutcome.result, agentOutcome.transcript);
    // Revalidate the durable claim before publishing any workspace state.
    await heartbeat();
    const stagedInput = { ...input, stagedWorkspaceLocation: stagingWorkspaceLocation(input) };
    let stagedWorkspaceLocation = stagedInput.stagedWorkspaceLocation!;
    try {
      // The callback runs after local tar creation and immediately before the
      // first S3 write. Thus local errors are ordinary failures, while an S3
      // error is marked ambiguous and retains this exact staging intent.
      stagedWorkspaceLocation = await workspace.sync(sessionSignal, async () => {
        await writeAttemptLog(stagedInput, 'staged', outcome.transcript, outcome.result, sessionSignal);
      });
    } catch (error) {
      if (isAmbiguousWorkspaceUpload(error)) {
        await preserveStagedIntent(stagedInput, outcome, deliverySignal());
      } else {
        await fail(heartbeatFailure ?? error);
      }
      return;
    }
    const committedInput = { ...input, stagedWorkspaceLocation };
    let finalDeliverySignal = deliverySignal();
    const nextFinalDeliverySignal = () => {
      if (finalDeliverySignal.aborted) finalDeliverySignal = deliverySignal();
      return finalDeliverySignal;
    };
    let logLocation: string;
    try {
      if (heartbeatFailure) throw heartbeatFailure;
      // Final delivery uses a fresh bounded signal, not the invocation deadline.
      await heartbeatAttempt(input, credential, nextFinalDeliverySignal());
      // Write a post-upload staged intent before the final transcript. If the
      // final write fails, this durable object still names the uploaded snapshot
      // and result for factory reconciliation; if it succeeds ambiguously, the
      // final object simply replaces it with the stronger final evidence.
      await writeAttemptLog(committedInput, 'staged', outcome.transcript, outcome.result, nextFinalDeliverySignal());
      logLocation = await writeAttemptLog(committedInput, 'succeeded', outcome.transcript, outcome.result, nextFinalDeliverySignal());
    } catch {
      // The upload is already durable. Never misreport it as an ordinary failed
      // attempt; the staged intent/final transcript is recovery evidence.
      console.error('workspace finalization failed; staged snapshot requires factory reconciliation');
      return;
    }
    try {
      await completeAttempt(committedInput, 'succeeded', outcome.result, logLocation, credential, nextFinalDeliverySignal());
    } catch {
      // A final transcript is durable recovery evidence if the response or
      // completion request is lost. The factory remains authoritative.
      console.error('attempt completion delivery failed; final transcript remains recovery evidence');
    }
  } catch (error) {
    await fail(heartbeatFailure ?? error);
  } finally {
    clearInterval(heartbeatTimer);
    const pendingHeartbeat = heartbeatPromise;
    if (pendingHeartbeat) {
      try {
        await pendingHeartbeat;
      } catch (error) {
        heartbeatFailure = heartbeatFailure ?? error;
        sessionController.abort(error);
      }
    }
    try {
      if (workspace) await workspace.cleanup();
    } catch {
      // Cleanup is best effort and must not hide the durable attempt outcome.
    } finally {
      clearFactoryApiCredential(input.attemptId);
    }
  }
}

async function handleRequest(req: import('node:http').IncomingMessage, res: import('node:http').ServerResponse): Promise<void> {
  if (req.method === 'GET' && req.url === '/ping') {
    sendJson(res, 200, healthPayload());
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
    input = invocationSchema.parse(JSON.parse(body)) as AttemptInput;
  } catch {
    sendJson(res, 400, { error: 'invalid invocation' });
    return;
  }
  try {
    // The control plane is trusted. Check only that its configuration is
    // present before acknowledging; storage confinement remains in the writers.
    factoryAPIBase(input);
    factorySecretArn(input);
    workspaceBucketAndPrefix(input);
    logBucketAndPrefix(input);
    if (input.logKey) validateS3Key(input.logKey);
    if (input.stagedWorkspaceLocation) validateStagedWorkspaceLocation(input, input.stagedWorkspaceLocation);
  } catch {
    sendJson(res, 400, { error: 'invalid invocation' });
    return;
  }
  // Do not trust a delivery identity supplied in the invocation payload.
  // AgentCore retries are separate HTTP deliveries; retries within startAttempt
  // retain the identity assigned here.
  input.deliveryId = runtimeUUID();
  const active = activeAttempts.get(input.attemptId);
  if (active) {
    if (active.identity !== body) {
      sendJson(res, 409, { error: 'attempt identity conflict' });
      return;
    }
    // Acknowledge only the identical active invocation. A different claim or
    // payload is never treated as a duplicate.
    sendJson(res, 202, { status: 'accepted', attemptId: input.attemptId, duplicate: true });
    return;
  }
  addAsyncTask(input.attemptId, body);
  sendJson(res, 202, { status: 'accepted', attemptId: input.attemptId });
  // Start only after the acceptance response has been handed to the runtime.
  setImmediate(() => {
    void runAttempt(input).catch(() => {
      // Keep unexpected failures visible without logging the invocation or any
      // credential. Durable attempt state remains the recovery authority.
      console.error('runtime invocation failed; durable recovery remains authoritative');
    });
  });
}

const port = Number(process.env.PORT || 8080);
const server = createServer((req, res) => {
  void handleRequest(req, res).catch(() => {
    if (!res.headersSent) sendJson(res, 500, { error: 'internal error' });
    else res.end();
  });
});
server.listen(port, '0.0.0.0');
