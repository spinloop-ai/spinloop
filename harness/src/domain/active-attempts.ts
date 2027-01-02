// spinloop-managed by spinloop runtime deploy.

// Active delivery state is process-local; durable attempt state remains with
// the factory. The registry only coordinates duplicate HTTP deliveries and
// the runtime health response.
export class ActiveAttemptRegistry {
  private readonly attempts = new Map<string, { identity: string }>();
  private lastHealth = 'Healthy';
  private lastHealthUpdate = 0;
  private readonly now: () => number;

  constructor(now: () => number = () => Date.now()) {
    this.now = now;
  }

  identity(attemptId: string): string | undefined {
    return this.attempts.get(attemptId)?.identity;
  }

  start(attemptId: string, identity: string): void {
    this.attempts.set(attemptId, { identity });
    this.payload();
  }

  complete(attemptId: string): void {
    this.attempts.delete(attemptId);
    this.payload();
  }

  payload(): Record<string, unknown> {
    const status = this.attempts.size > 0 ? 'HealthyBusy' : 'Healthy';
    const payload: Record<string, unknown> = { status };
    let changed = false;
    if (status !== this.lastHealth) {
      this.lastHealth = status;
      this.lastHealthUpdate = Math.floor(this.now() / 1000);
      changed = true;
    }
    if (changed) payload.time_of_last_update = this.lastHealthUpdate;
    return payload;
  }
}
