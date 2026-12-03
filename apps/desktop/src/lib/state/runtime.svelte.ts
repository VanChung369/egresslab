import { toApiError, type ApiError } from '$lib/api/errors';
import { getRuntimeConfig } from '$lib/api/services/runtime-config';
import { getRuntimeStatus } from '$lib/api/services/runtime-status';
import { createRefreshGate } from '$lib/refresh';
import type { RuntimeConfig, TrustedRuntime } from '$lib/types/runtime-config';
import type { RuntimeObservation, RuntimeStatusSnapshot } from '$lib/types/runtime-status';

type RuntimeState = {
  config: RuntimeConfig | null;
  status: RuntimeStatusSnapshot | null;
  configError: ApiError | null;
  statusError: ApiError | null;
  loaded: boolean;
};

const state = $state<RuntimeState>({
  config: null,
  status: null,
  configError: null,
  statusError: null,
  loaded: false
});

const refreshes = createRefreshGate();

export function runtimeState(): Readonly<RuntimeState> {
  return state;
}

export async function refreshRuntimes(quiet = false): Promise<void> {
  const ticket = refreshes.start(quiet);
  if (ticket === undefined) return;

  try {
    const [config, status] = await Promise.allSettled([getRuntimeConfig(), getRuntimeStatus()]);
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
