// spinloop-managed by spinloop runtime deploy.
import type { AttemptInput, AttemptOutcome } from '../domain/attempt.js';
import type { ExecutionPolicyPort, FactoryAttemptPort } from './ports.js';

// Delivery is an application service: it uses ports for durable evidence and
// completion, while keeping the recovery rules independent of HTTP and AWS.
export class AttemptDelivery {
  private readonly factory: FactoryAttemptPort;
  private readonly policy: ExecutionPolicyPort;

  constructor(factory: FactoryAttemptPort, policy: ExecutionPolicyPort) {
    this.factory = factory;
    this.policy = policy;
  }

  async fail(
    input: AttemptInput,
    error: unknown,
    credential?: string,
    parentSignal?: AbortSignal,
  ): Promise<void> {
    const message = this.policy.redact(error, credential);
    // The invocation deadline may already have fired. Failure delivery gets a
    // fresh bounded signal rather than inheriting that aborted signal.
    const deliverySignal = parentSignal && !parentSignal.aborted ? parentSignal : AbortSignal.timeout(240_000);
    let logLocation = '';
    try {
      logLocation = await this.factory.writeLog(
        input,
        'failed',
        this.policy.canonicalJSON({ error: message }),
        message,
        deliverySignal,
      );
    } catch {
      // The durable attempt remains recoverable when the log store is down.
    }
    const completionSignal = deliverySignal.aborted ? AbortSignal.timeout(240_000) : deliverySignal;
    try {
      await this.factory.complete(input, 'failed', message, logLocation, credential, completionSignal);
    } catch {
      // The factory can recover the attempt; do not claim remote termination.
    }
  }

  // Keep an exact, durable staging intent after an ambiguous upload or a failed
  // final transcript. The factory's recovery pass reconciles this object; an
  // ambiguous S3 result must never be turned into an ordinary failed completion.
  async preserveStagedIntent(input: AttemptInput, outcome: AttemptOutcome, signal: AbortSignal): Promise<void> {
    try {
      await this.factory.writeLog(input, 'staged', outcome.transcript, outcome.result, signal);
    } catch {
      // Do not overwrite the intent with a misleading terminal result. Report a
      // constant message; the invocation and credentials stay private.
      console.error('could not refresh staged workspace intent; factory reconciliation required');
    }
  }
}
