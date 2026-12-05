import { apiConfig } from '$lib/api/config';
import { onVisibilityChange, pageHidden } from './visibility';

const clock = $state({ now: Date.now() });

export function currentTime(): number {
  return clock.now;
}

// Hidden, the clock stands still; shown again, it is set at once.
export function startClock(intervalMs: number = apiConfig.clockTickMs): () => void {
  const tick = () => {
    if (!pageHidden()) clock.now = Date.now();
  };
  tick();
  const timer = window.setInterval(tick, intervalMs);
  const stopWatching = onVisibilityChange(tick);
  return () => {
    window.clearInterval(timer);
    stopWatching();
  };
}
