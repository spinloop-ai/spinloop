/**
 * The one-shot retry schedule a start leaves behind between attempts.
 *
 * A start that replies retryable holds no lock between attempts, so nothing
 * would continue it once the client that began it is gone. The control plane
 * takes ownership of the loop: on every retryable reply it schedules a
 * one-shot EventBridge Scheduler invocation of the start Lambda at the
 * reply's retry time. The scheduled invocation re-checks the record before
 * waking — absent, stale, or naming a stop — and is a no-op, so an abort
 * and a finished start both outrun the retry cleanly.
 *
 * The schedule is deliberately named so it never matches the user-schedule
 * prefix (`e-<hash>-`), which is what the schedule mirror lists and
 * reconciles: the retry schedule is the start Lambda's own, never the user's.
 */

import { createHash } from 'node:crypto';
import {
  CreateScheduleCommand,
  DeleteScheduleCommand,
  SchedulerClient,
  UpdateScheduleCommand,
} from '@aws-sdk/client-scheduler';
import { errorName } from './aws';

const scheduler = new SchedulerClient({});

/** The event source a scheduled retry fires with. */
export const START_RETRY_EVENT_SOURCE = 'spinloop.start-retry';

/** A scheduled retry's event: the same shape as a user-defined schedule's. */
export interface StartRetryEvent {
  source: typeof START_RETRY_EVENT_SOURCE;
  environment: string;
}

export function isStartRetryEvent(event: unknown): event is StartRetryEvent {
  if (typeof event !== 'object' || event === null) {
    return false;
  }
  return (event as { source?: unknown }).source === START_RETRY_EVENT_SOURCE;
}

/**
 * The retry schedule's name: `retry-<hash>-start`, deliberately outside the
 * user-schedule prefix (`e-<hash>-`) so the schedule mirror's list and
 * reconcile leave it alone. The hash keeps the name within Scheduler's
 * 64-character limit for long environment names.
 */
export function startRetryScheduleName(env: string): string {
  return `retry-${createHash('sha256').update(env).digest('hex').slice(0, 16)}-start`;
}

/** The Scheduler target a retry invokes: the start Lambda, as the schedule Lambda does. */
export interface RetryTarget {
  group: string;
  startFnArn: string;
  schedulerRoleArn: string;
}

/**
 * Schedule a one-shot re-invocation of the start Lambda at `at`. The name is
 * deterministic per environment, so a retry that already exists is updated
 * rather than created twice — the last reply wins, which is the record's own
 * rule. Best-effort: a failure is logged and never fails the reply.
 */
export async function scheduleStartRetry(env: string, at: Date, target: RetryTarget): Promise<void> {
  const input = {
    source: START_RETRY_EVENT_SOURCE,
    environment: env,
  } satisfies StartRetryEvent;
  const params = {
    Name: startRetryScheduleName(env),
    GroupName: target.group,
    ScheduleExpression: `at(${at.toISOString().slice(0, 19)})`,
    ScheduleExpressionTimezone: 'UTC',
    FlexibleTimeWindow: { Mode: 'OFF' as const },
    Target: {
      Arn: target.startFnArn,
      RoleArn: target.schedulerRoleArn,
      Input: JSON.stringify(input),
    },
  };
  try {
    await scheduler.send(new CreateScheduleCommand(params));
    return;
  } catch (err) {
    if (!isDuplicateError(err)) {
      console.log(JSON.stringify({ phase: 'retry-schedule', environment: env, error: errorName(err) }));
      return;
    }
  }
  try {
    await scheduler.send(new UpdateScheduleCommand(params));
  } catch (err) {
    console.log(JSON.stringify({ phase: 'retry-schedule-update', environment: env, error: errorName(err) }));
  }
}

/** Whether an error is Scheduler's duplicate-schedule refusal. */
function isDuplicateError(err: unknown): boolean {
  const name = errorName(err);
  return name === 'ValidationException' || name === 'ConflictException';
}

/**
 * Delete the pending retry schedule. Best-effort: a failure is logged and
 * never fails the reply; a schedule that is already gone is not an error.
 */
export async function deleteStartRetry(env: string, target: RetryTarget): Promise<void> {
  try {
    await scheduler.send(
      new DeleteScheduleCommand({ Name: startRetryScheduleName(env), GroupName: target.group }),
    );
  } catch (err) {
    if (errorName(err) !== 'ResourceNotFoundException') {
      console.log(JSON.stringify({ phase: 'retry-schedule-delete', environment: env, error: errorName(err) }));
    }
  }
}
