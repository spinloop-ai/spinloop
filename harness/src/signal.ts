// spinloop-managed by spinloop runtime deploy.

export function throwIfAborted(signal?: AbortSignal): void {
  if (signal?.aborted) throw signal.reason ?? new Error('the operation was aborted');
}

// Some Node and SDK operations do not accept an AbortSignal. Racing those
// promises still bounds the caller, while the operation's own abortSignal (when
// available) provides cancellation underneath.
export async function withinSignal<T>(promise: Promise<T>, signal?: AbortSignal): Promise<T> {
  if (!signal) return await promise;
  let listener: (() => void) | undefined;
  const aborted = new Promise<never>((_, reject) => {
    listener = () => reject(signal.reason ?? new Error('the operation was aborted'));
    signal.addEventListener('abort', listener, { once: true });
  });
  // Attach handlers to the operation before checking an already-aborted signal.
  // Otherwise a later SDK rejection has no handler and becomes unhandled.
  const raced = Promise.race([promise, aborted]);
  if (signal.aborted && listener) listener();
  try {
    return await raced;
  } finally {
    if (listener) signal.removeEventListener('abort', listener);
  }
}

export async function sleep(milliseconds: number, signal?: AbortSignal): Promise<void> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  const delayed = new Promise<void>((resolve) => {
    timer = setTimeout(resolve, milliseconds);
  });
  try {
    await withinSignal(delayed, signal);
  } finally {
    if (timer) clearTimeout(timer);
  }
}

export function anySignal(signals: Array<AbortSignal | undefined>): AbortSignal | undefined {
  const present = signals.filter((signal): signal is AbortSignal => Boolean(signal));
  if (present.length === 0) return undefined;
  if (present.length === 1) return present[0];
  return AbortSignal.any(present);
}
