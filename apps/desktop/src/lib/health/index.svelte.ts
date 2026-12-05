import { apiConfig } from '$lib/api/config';
import { onConnection, type ConnectionEvent } from '$lib/api/connection';
import { toApiError, type ApiError } from '$lib/api/errors';
import { getHealth } from '$lib/api/services/health';
import { onVisibilityChange, pageHidden } from '$lib/state/visibility';
import type { Health } from '$lib/types/health';

type ControllerHealth = { health: Health | null; error: ApiError | null; checking: boolean };

const state = $state<ControllerHealth>({ health: null, error: null, checking: false });

let contactSinceTick = false;

export function controllerHealth(): Readonly<ControllerHealth> {
  return state;
}

async function check(): Promise<void> {
  if (state.checking) return;
  state.checking = true;
  try {
    state.health = await getHealth();
    state.error = null;
  } catch (reason) {
    state.health = null;
    state.error = toApiError(reason);
  } finally {
    state.checking = false;
  }
}

function tick(): void {
  if (pageHidden()) return;
  const reachedMeanwhile = contactSinceTick && state.health;
  contactSinceTick = false;
  if (!reachedMeanwhile) void check();
}

function follow(event: ConnectionEvent): void {
  if (!event.reachable) {
    state.health = null;
    state.error = event.error;
    return;
  }
  if (state.checking) return;
  if (state.health) contactSinceTick = true;
  else void check();
}

function shownAgain(): void {
  if (!pageHidden()) void check();
}

export function startHealthMonitor(): () => void {
  const stopFollowing = onConnection(follow);
  const timer = window.setInterval(tick, apiConfig.healthIntervalMs);
  const stopWatching = onVisibilityChange(shownAgain);
  void check();
  return () => {
    window.clearInterval(timer);
    stopWatching();
    stopFollowing();
  };
}
