import { beforeAll, beforeEach, describe, expect, it, vi } from 'vitest';

// The one-shot retry schedule a retryable start leaves behind: a deterministic
// name the user-schedule reconciler ignores, a one-shot `at(...)` expression
// targeting the start Lambda, and best-effort create/update/delete.

const schedulerSend = vi.fn();

vi.mock('@aws-sdk/client-scheduler', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@aws-sdk/client-scheduler')>()),
  SchedulerClient: class {
    send = (cmd: unknown) => schedulerSend(cmd);
  },
}));

type RetrySchedule = {
  startRetryScheduleName: (env: string) => string;
  isStartRetryEvent: (event: unknown) => boolean;
  scheduleStartRetry: (
    env: string,
    at: Date,
    target: { group: string; startFnArn: string; schedulerRoleArn: string },
  ) => Promise<void>;
  deleteStartRetry: (
    env: string,
    target: { group: string; startFnArn: string; schedulerRoleArn: string },
  ) => Promise<void>;
};

let mod: RetrySchedule;

beforeAll(async () => {
  mod = await import('../lambda/shared/retry-schedule');
});

function awsError(name: string): Error {
  return Object.assign(new Error(name), { name });
}

const TARGET = {
  group: 'test-group',
  startFnArn: 'arn:aws:lambda:us-east-1:0:function:start',
  schedulerRoleArn: 'arn:aws:iam::0:role/scheduler',
};

beforeEach(() => {
  vi.clearAllMocks();
  schedulerSend.mockResolvedValue({});
});

describe('startRetryScheduleName', () => {
  it('never matches the user-schedule prefix', () => {
    const name = mod.startRetryScheduleName('dev');
    expect(name.startsWith('e-')).toBe(false);
    expect(name.startsWith('retry-')).toBe(true);
  });

  it('is deterministic per environment', () => {
    expect(mod.startRetryScheduleName('dev')).toBe(mod.startRetryScheduleName('dev'));
    expect(mod.startRetryScheduleName('dev')).not.toBe(mod.startRetryScheduleName('prod'));
  });

  it('stays within Scheduler’s 64-character limit', () => {
    const long = 'x'.repeat(200);
    expect(mod.startRetryScheduleName(long).length).toBeLessThanOrEqual(64);
  });
});

describe('isStartRetryEvent', () => {
  it('recognises a retry event', () => {
    expect(mod.isStartRetryEvent({ source: 'spinloop.start-retry', environment: 'dev' })).toBe(true);
  });

  it('does not recognise a user-schedule event', () => {
    expect(mod.isStartRetryEvent({ source: 'spinloop.schedule', action: 'start', environment: 'dev' })).toBe(false);
  });

  it('does not recognise a random event', () => {
    expect(mod.isStartRetryEvent({})).toBe(false);
    expect(mod.isStartRetryEvent(null)).toBe(false);
    expect(mod.isStartRetryEvent('spinloop.start-retry')).toBe(false);
  });
});

describe('scheduleStartRetry', () => {
  it('creates a one-shot schedule naming the retry time and the start Lambda', async () => {
    const at = new Date(Date.now() + 120_000);
    await mod.scheduleStartRetry('dev', at, TARGET);

    expect(schedulerSend).toHaveBeenCalledTimes(1);
    const cmd = schedulerSend.mock.calls[0][0];
    expect(cmd.constructor.name).toBe('CreateScheduleCommand');
    expect(cmd.input.Name).toBe(mod.startRetryScheduleName('dev'));
    expect(cmd.input.GroupName).toBe('test-group');
    expect(cmd.input.ScheduleExpression).toBe(`at(${at.toISOString().slice(0, 19)})`);
    expect(cmd.input.Target.Arn).toBe(TARGET.startFnArn);
    expect(cmd.input.Target.RoleArn).toBe(TARGET.schedulerRoleArn);
    const input = JSON.parse(cmd.input.Target.Input);
    expect(input).toEqual({ source: 'spinloop.start-retry', environment: 'dev' });
  });

  it('updates the schedule when one already exists — the last reply wins', async () => {
    schedulerSend.mockImplementation(async (cmd: { constructor: { name: string } }) => {
      if (cmd.constructor.name === 'CreateScheduleCommand') {
        throw awsError('ValidationException');
      }
      return {};
    });
    await mod.scheduleStartRetry('dev', new Date(Date.now() + 120_000), TARGET);

    const names = schedulerSend.mock.calls.map(([cmd]) => cmd.constructor.name);
    expect(names).toEqual(['CreateScheduleCommand', 'UpdateScheduleCommand']);
  });

  it('does not throw when the create fails', async () => {
    schedulerSend.mockRejectedValue(awsError('AccessDeniedException'));
    await expect(mod.scheduleStartRetry('dev', new Date(), TARGET)).resolves.toBeUndefined();
  });
});

describe('deleteStartRetry', () => {
  it('deletes the pending schedule by its deterministic name', async () => {
    await mod.deleteStartRetry('dev', TARGET);

    expect(schedulerSend).toHaveBeenCalledTimes(1);
    const cmd = schedulerSend.mock.calls[0][0];
    expect(cmd.constructor.name).toBe('DeleteScheduleCommand');
    expect(cmd.input.Name).toBe(mod.startRetryScheduleName('dev'));
    expect(cmd.input.GroupName).toBe('test-group');
  });

  it('does not throw when the schedule is already gone', async () => {
    schedulerSend.mockRejectedValue(awsError('ResourceNotFoundException'));
    await expect(mod.deleteStartRetry('dev', TARGET)).resolves.toBeUndefined();
  });

  it('does not throw when the delete fails', async () => {
    schedulerSend.mockRejectedValue(awsError('AccessDeniedException'));
    await expect(mod.deleteStartRetry('dev', TARGET)).resolves.toBeUndefined();
  });
});
