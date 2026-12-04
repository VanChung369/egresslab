import { apiConfig } from '$lib/api/config';

export function startPolling(
  refresh: (quiet: boolean) => Promise<void>,
  intervalMs: number = apiConfig.refreshIntervalMs
): () => void {
  void refresh(false);
  const timer = window.setInterval(() => {
    if (!document.hidden) void refresh(true);
  }, intervalMs);
  return () => window.clearInterval(timer);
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
