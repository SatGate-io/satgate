import { AsyncLocalStorage } from 'node:async_hooks';

export const DEFAULT_TIMEOUT = 30_000;

// The client supplies a per-payment signal without changing the wallet interface
// or setting a timeout on an instance that another client may also use.
export const walletDeadline = new AsyncLocalStorage<AbortSignal>();

export async function withDeadline<T>(
  timeout: number,
  timeoutError: Error,
  run: (signal: AbortSignal) => Promise<T>,
  parent?: AbortSignal | null,
): Promise<T> {
  parent?.throwIfAborted();
  const controller = new AbortController();
  const forwardAbort = () => controller.abort(parent?.reason);
  parent?.addEventListener('abort', forwardAbort, { once: true });
  const timer = setTimeout(() => controller.abort(timeoutError), timeout);
  const { signal } = controller;
  const stopped = new Promise<never>((_, reject) => {
    signal.addEventListener('abort', () => reject(signal.reason), { once: true });
  });
  try {
    // A custom wallet may not support cancellation. Stop waiting without
    // treating it as refused or starting another payment.
    return await Promise.race([stopped, Promise.resolve().then(() => run(signal))]);
  } finally {
    clearTimeout(timer);
    parent?.removeEventListener('abort', forwardAbort);
  }
}

export function withWalletDeadline<T>(timeoutError: Error, run: (signal: AbortSignal) => Promise<T>): Promise<T> {
  const signal = walletDeadline.getStore();
  return signal ? run(signal) : withDeadline(DEFAULT_TIMEOUT, timeoutError, run);
}
