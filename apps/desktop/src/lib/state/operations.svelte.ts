import { apiConfig } from '$lib/api/config';
import { toApiError, type ApiError } from '$lib/api/errors';
import { getOperation, getOperations, submitOperation } from '$lib/api/services/operations';
import { showToast } from '$lib/components/feedback/toasts.svelte';
import { t } from '$lib/i18n/index.svelte';
import { createRefreshGate } from '$lib/refresh';
import { isActive, type Operation, type OperationRequest } from '$lib/types/operations';
import { operationTone } from '$lib/features/presentation';
import { profilesState, refreshProfiles } from './profiles.svelte';
import { refreshRuntimes } from './runtime.svelte';

type OperationsState = {
  items: Operation[];
  error: ApiError | null;
  loaded: boolean;
  submitting: boolean;
  settling: boolean;
};

const state = $state<OperationsState>({
  items: [],
  error: null,
  loaded: false,
  submitting: false,
  settling: false
});

const refreshes = createRefreshGate();

let following: string | null = null;
const announced = new Set<string>();

export function operationsState(): Readonly<OperationsState> {
  return state;
}

// The controller admits one operation at a time; the app offers no mutation meanwhile.
export function activeOperation(): Operation | undefined {
  return state.items.find(isActive);
}

export function mutationsLocked(): boolean {
  return state.submitting || state.settling || activeOperation() !== undefined;
}

export function latestFor(profileId: string): Operation | undefined {
  return state.items.find((op) => op.profile_id === profileId);
}

export async function refreshOperations(quiet = false): Promise<void> {
  const ticket = refreshes.start(quiet);
  if (ticket === undefined) return;

  try {
    const items = await getOperations();
    if (!refreshes.isLatest(ticket)) return;
    state.items = items;
    state.error = null;
  } catch (error) {
    if (refreshes.isLatest(ticket)) state.error = toApiError(error);
  } finally {
    if (refreshes.isLatest(ticket)) state.loaded = true;
    refreshes.finish();
  }

  const active = activeOperation();
  if (active) void follow(active.id);
}

export async function submit(request: OperationRequest): Promise<Operation> {
  state.submitting = true;
  try {
    const op = await submitOperation(request);
    upsert(op);
    void follow(op.id);
    return op;
  } catch (error) {
    if (toApiError(error).code === 'OPERATION_ACTIVE') void refreshOperations();
    throw error;
  } finally {
    state.submitting = false;
  }
}

function upsert(op: Operation): void {
  const index = state.items.findIndex((item) => item.id === op.id);
  if (index >= 0) state.items[index] = op;
  else state.items.unshift(op);
}

const delay = (ms: number) => new Promise((resolve) => window.setTimeout(resolve, ms));

async function follow(id: string): Promise<void> {
  if (following === id) return;
  following = id;

  try {
    for (;;) {
      await delay(apiConfig.operationPollMs);
      if (following !== id) return;

      const op = await getOperation(id);
      upsert(op);

      if (!isActive(op)) {
        finished(op);
        return;
      }
    }
  } catch (error) {
    state.error = toApiError(error);
  } finally {
    if (following === id) following = null;
  }
}

function finished(op: Operation): void {
  if (announced.has(op.id)) return;
  announced.add(op.id);

  showToast({
    tone: operationTone(op.status),
    title: t(`operations.kind.${op.kind}`),
    body: t(`operations.status.${op.status}`)
  });

  void refreshRuntimes(true);
  void refreshOperations(true);
  void settle(op);
}

// An operation is recorded as ended before the controller reconciles; the reads count once they
// were observed after it ended.
async function settle(op: Operation): Promise<void> {
  const ended = Date.parse(op.completed_at ?? new Date().toISOString());
  const deadline = Date.now() + apiConfig.settleTimeoutMs;

  state.settling = true;
  try {
    for (;;) {
      await refreshProfiles();
      const observed = profilesState().tunnels?.observed_at;
      if ((observed && Date.parse(observed) >= ended) || Date.now() > deadline) return;
      await delay(apiConfig.operationPollMs);
    }
  } finally {
    state.settling = false;
  }
}
