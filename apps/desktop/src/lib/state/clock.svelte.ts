import { apiConfig } from '$lib/api/config';

const clock = $state({ now: Date.now() });

export function currentTime(): number {
  return clock.now;
}

export function startClock(intervalMs: number = apiConfig.clockTickMs): () => void {
  clock.now = Date.now();
  const timer = window.setInterval(() => (clock.now = Date.now()), intervalMs);
  return () => window.clearInterval(timer);
}
