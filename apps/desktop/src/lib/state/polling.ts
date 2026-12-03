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
