import { toApiError, type ApiError } from '$lib/api/errors';
import { getRuntimeConfig } from '$lib/api/services/runtime-config';
import { getRuntimeStatus } from '$lib/api/services/runtime-status';
import { getRuntimeTargets } from '$lib/api/services/runtime-targets';
import { createRefreshGate } from '$lib/refresh';
import type { RuntimeConfig, TrustedRuntime } from '$lib/types/runtime-config';
import type { RuntimeObservation, RuntimeStatusSnapshot } from '$lib/types/runtime-status';
import type { RuntimeTargets } from '$lib/types/runtime-targets';

type RuntimeState = {
  config: RuntimeConfig | null;
  status: RuntimeStatusSnapshot | null;
  configError: ApiError | null;
  statusError: ApiError | null;
  loaded: boolean;
  targets: RuntimeTargets | null;
  targetsError: ApiError | null;
};

const state = $state<RuntimeState>({
  config: null,
  status: null,
  configError: null,
  statusError: null,
  loaded: false,
  targets: null,
  targetsError: null
});

const refreshes = createRefreshGate();
const targetReads = createRefreshGate();

export function runtimeState(): Readonly<RuntimeState> {
  return state;
}

const readRuntimes = () => Promise.allSettled([getRuntimeConfig(), getRuntimeStatus()]);

// read is the shell snapshot's in its periodic poll.
export async function refreshRuntimes(quiet = false, read = readRuntimes): Promise<void> {
  const ticket = refreshes.start(quiet);
  if (ticket === undefined) return;

  try {
    const [config, status] = await read();
    if (!refreshes.isLatest(ticket)) return;

    if (config.status === 'fulfilled') {
      state.config = config.value;
      state.configError = null;
    } else {
      state.config = null;
      state.configError = toApiError(config.reason);
    }

    if (status.status === 'fulfilled') {
      state.status = status.value;
      state.statusError = null;
    } else {
      state.statusError = toApiError(status.reason);
    }
  } finally {
    if (refreshes.isLatest(ticket)) state.loaded = true;
    refreshes.finish();
  }
}

// Not polled, and never two at once: each read runs limactl or wsl.exe and holds the controller's
// one request at a time for up to 8 s: 5 s for the list, 3 s for the helpers.
export async function refreshRuntimeTargets(): Promise<void> {
  const ticket = targetReads.start(true);
  if (ticket === undefined) return;

  try {
    const targets = await getRuntimeTargets();
    if (!targetReads.isLatest(ticket)) return;
    state.targets = targets;
    state.targetsError = null;
  } catch (error) {
    if (!targetReads.isLatest(ticket)) return;
    state.targets = null;
    state.targetsError = toApiError(error);
  } finally {
    targetReads.finish();
  }
}

export function trustedRuntime(id: string | undefined): TrustedRuntime | undefined {
  return id === undefined ? undefined : state.config?.runtimes.find((r) => r.id === id);
}

export function observation(id: string): RuntimeObservation | undefined {
  return state.status?.runtimes.find((r) => r.id === id);
}

export function runtimeLabel(id: string | undefined): string {
  const runtime = trustedRuntime(id);
  if (!runtime) return id ?? '';
  return runtime.target ? `${runtime.provider} · ${runtime.target}` : runtime.provider;
}
