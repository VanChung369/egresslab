import { apiConfig } from '$lib/api/config';
import { onVisibilityChange, pageHidden } from './visibility';

// Reads now, then every intervalMs while the window is shown. Hidden, nothing is read; shown again,
// a read that fell due meanwhile runs at once, and one not yet due keeps its time.
export function startPolling(
  refresh: (quiet: boolean) => Promise<void>,
  intervalMs: number = apiConfig.refreshIntervalMs
): () => void {
  // Monotonic: a wall clock stepped back would hold the next read for as long.
  let last = 0;
  let timer: number | undefined;

  function poll(quiet: boolean): void {
    last = performance.now();
    void refresh(quiet);
    schedule();
  }

  function schedule(): void {
    window.clearTimeout(timer);
    timer = pageHidden()
      ? undefined
      : window.setTimeout(() => poll(true), Math.max(0, last + intervalMs - performance.now()));
  }

  const stopWatching = onVisibilityChange(schedule);
  poll(false);
  return () => {
    window.clearTimeout(timer);
    stopWatching();
  };
}

export function refreshUntil(
  ready: () => boolean,
  refresh: () => Promise<unknown>,
  intervalMs: number = apiConfig.operationPollMs,
  maxMs: number = apiConfig.startupRefreshMs
): () => void {
  const deadline = Date.now() + maxMs;
  let stopped = false;

  void (async () => {
    while (!stopped && Date.now() < deadline) {
      await new Promise((resolve) => window.setTimeout(resolve, intervalMs));
      if (stopped || ready()) return;
      await refresh();
    }
  })();

  return () => {
    stopped = true;
  };
}
