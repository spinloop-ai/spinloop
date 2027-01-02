// spinloop-managed by spinloop runtime deploy.
import type { ActiveAttemptRegistry } from '../domain/active-attempts.js';
import type { AttemptInput, AttemptStartDecision, PreparedWorkspace } from '../domain/attempt.js';
import { anySignal, withinSignal } from '../domain/signals.js';
import { AttemptDelivery } from './attempt-delivery.js';
import type { AttemptExecution, AttemptExecutionPorts } from './ports.js';

// AttemptExecutor is the application use case for one accepted invocation. It
// coordinates durable claim, execution, evidence and completion through ports;
// it knows nothing about HTTP, S3, Secrets Manager or the agent SDK.
export class AttemptExecutor implements AttemptExecution {
  private readonly delivery: AttemptDelivery;
  private readonly ports: AttemptExecutionPorts;
  private readonly activeAttempts: ActiveAttemptRegistry;

  constructor(ports: AttemptExecutionPorts, activeAttempts: ActiveAttemptRegistry) {
    this.ports = ports;
    this.activeAttempts = activeAttempts;
    this.delivery = new AttemptDelivery(ports.factory, ports.policy);
  }

  async execute(input: AttemptInput): Promise<void> {
    try {
      // Only the payload timeout bounds the invocation. The environment fallback
      // belongs to the agent loop, not to start, workspace or final delivery.
      const invocationSignal = this.ports.policy.invocationSignal(input);
      const decision = await this.ports.factory.start(input, invocationSignal);
      if (!decision.started) return;
      // This signal is independent of the invocation deadline so a timeout can
      // still produce a bounded failure log and completion request.
      const deliverySignal = () => AbortSignal.timeout(240_000);
      await this.runClaimedAttempt(input, invocationSignal, decision, deliverySignal);
    } catch {
      // An unknown start or claim decision is not permission to execute or to
      // fail another process's claim. Leave it for durable factory recovery.
      console.error('attempt execution failed; durable recovery remains authoritative');
    } finally {
      // Start failures and no-start duplicates must not leave a credential cached
      // for a later attempt or a rotated secret reference.
      this.ports.factory.clearCredential(input.attemptId);
      this.activeAttempts.complete(input.attemptId);
    }
  }

  private async runClaimedAttempt(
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
        heartbeatPromise = this.ports.factory.heartbeat(input, credential, sessionSignal).finally(() => {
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
      await this.delivery.fail(input, error, credential, deliverySignal());
    };
    try {
      credential = await withinSignal(this.ports.factory.credential(input, sessionSignal), sessionSignal);
      // A start decision is not a continuing claim. Await a successful heartbeat
      // before mirror-in or agent startup.
      await heartbeat();
      workspace = await this.ports.workspace.prepare(input, sessionSignal, {
        location: decision.workspaceLocation || '',
        pointer: decision.workspacePointer === true,
      });
      const agentOutcome = input.run
        ? await this.ports.shell.run(input, workspace.dir, sessionSignal, async (output) => {
          // Staged snapshots make partial output durable while the command runs;
          // the final transcript below replaces the last snapshot atomically.
          await this.ports.factory.writeLog(
            input,
            'staged',
            this.ports.policy.canonicalJSON({ output }),
            output,
            sessionSignal,
          );
        }, workspace.parentDir)
        : await this.ports.agent.run(input, workspace.dir, sessionSignal);
      const outcome = this.ports.policy.canonicalOutcome(agentOutcome.result, agentOutcome.transcript);
      // Revalidate the durable claim before publishing any workspace state.
      await heartbeat();
      const stagedWorkspaceLocation = this.ports.workspace.stagingLocation(input);
      const stagedInput = { ...input, stagedWorkspaceLocation };
      let nextStagedWorkspaceLocation = stagedWorkspaceLocation;
      try {
        // The callback runs after local tar creation and immediately before the
        // first S3 write. Thus local errors are ordinary failures, while an S3
        // error is marked ambiguous and retains this exact staging intent.
        nextStagedWorkspaceLocation = await workspace.sync(sessionSignal, async () => {
          await this.ports.factory.writeLog(
            stagedInput,
            'staged',
            outcome.transcript,
            outcome.result,
            sessionSignal,
          );
        });
      } catch (error) {
        if (this.ports.workspace.isAmbiguousUpload(error)) {
          await this.delivery.preserveStagedIntent(stagedInput, outcome, deliverySignal());
        } else {
          await fail(heartbeatFailure ?? error);
        }
        return;
      }
      const committedInput = { ...input, stagedWorkspaceLocation: nextStagedWorkspaceLocation };
      let finalDeliverySignal = deliverySignal();
      const nextFinalDeliverySignal = () => {
        if (finalDeliverySignal.aborted) finalDeliverySignal = deliverySignal();
        return finalDeliverySignal;
      };
      let logLocation: string;
      try {
        if (heartbeatFailure) throw heartbeatFailure;
        // Final delivery uses a fresh bounded signal, not the invocation deadline.
        await this.ports.factory.heartbeat(input, credential, nextFinalDeliverySignal());
        // Write a post-upload staged intent before the final transcript. If the
        // final write fails, this durable object still names the uploaded snapshot
        // and result for factory reconciliation; if it succeeds ambiguously, the
        // final object simply replaces it with the stronger final evidence.
        await this.ports.factory.writeLog(
          committedInput,
          'staged',
          outcome.transcript,
          outcome.result,
          nextFinalDeliverySignal(),
        );
        logLocation = await this.ports.factory.writeLog(
          committedInput,
          'succeeded',
          outcome.transcript,
          outcome.result,
          nextFinalDeliverySignal(),
        );
      } catch {
        // The upload is already durable. Never misreport it as an ordinary failed
        // attempt; the staged intent/final transcript is recovery evidence.
        console.error('workspace finalization failed; staged snapshot requires factory reconciliation');
        return;
      }
      try {
        await this.ports.factory.complete(
          committedInput,
          'succeeded',
          outcome.result,
          logLocation,
          credential,
          nextFinalDeliverySignal(),
        );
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
        this.ports.factory.clearCredential(input.attemptId);
      }
    }
  }
}
