import { apiConfig } from '$lib/api/config';
import { isUnreachable, toApiError, type ApiError } from '$lib/api/errors';
import {
  getOperation,
  getOperations,
  importWireGuardConfig,
  submitOperation
} from '$lib/api/services/operations';
import { showToast } from '$lib/components/feedback/toasts.svelte';
import { t } from '$lib/i18n/index.svelte';
import { createRefreshGate } from '$lib/refresh';
import {
  endpointKinds,
  isActive,
  runtimeKinds,
  type Operation,
  type OperationRequest
} from '$lib/types/operations';
import { operationTone } from '$lib/features/presentation';
import { profilesState, refreshProfiles } from './profiles.svelte';
import { endpointsState, refreshEndpoints } from './proxy-endpoints.svelte';
import { refreshRuntimes, runtimeState } from './runtime.svelte';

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
// Counts operations a submit added, so that a list read that started before one is not applied over it.
let submitted = 0;
// Operations this app saw queued or running: whichever read first sees one end announces it.
const watched = new Set<string>();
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

export function latestForEndpoint(endpointId: string): Operation | undefined {
  return state.items.find((op) => op.endpoint_id === endpointId);
}

// The stage a connect used, or one an import staged since.
export function latestStageFor(profileId: string): string | undefined {
  return state.items.find(
    (op) =>
      op.profile_id === profileId &&
      op.stage_id !== undefined &&
      (op.kind === 'connect_profile' ||
        (op.kind === 'import_wireguard' && op.status === 'succeeded'))
  )?.stage_id;
}

export async function refreshOperations(quiet = false): Promise<void> {
  const ticket = refreshes.start(quiet);
  if (ticket === undefined) return;
  const before = submitted;

  try {
    const items = await getOperations();
    if (!refreshes.isLatest(ticket)) return;
    if (before === submitted) state.items = items;
    state.error = null;
  } catch (error) {
    if (refreshes.isLatest(ticket)) state.error = toApiError(error);
    return;
  } finally {
    if (refreshes.isLatest(ticket)) state.loaded = true;
    refreshes.finish();
  }

  for (const op of state.items) if (watched.has(op.id) && !isActive(op)) finished(op);

  const active = activeOperation();
  if (active) void follow(active.id);
}

async function launch<T extends Operation | null>(send: () => Promise<T>): Promise<T> {
  state.submitting = true;
  try {
    const op = await send();
    if (op) {
      submitted += 1;
      upsert(op);
      void follow(op.id);
    }
    return op;
  } catch (error) {
    if (toApiError(error).code === 'OPERATION_ACTIVE') void refreshOperations();
    throw error;
  } finally {
    state.submitting = false;
  }
}

export function submit(request: OperationRequest): Promise<Operation> {
  return launch(() => submitOperation(request));
}

// Mutations stay locked while the picker is open. Null: the user cancelled it.
export function importConfig(profileId: string, runtimeId: string): Promise<Operation | null> {
  return launch(() => importWireGuardConfig(profileId, runtimeId));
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
  watched.add(id);

  let wait = apiConfig.operationPollMs;
  try {
    for (;;) {
      await delay(wait);
      if (following !== id) return;

      let op: Operation;
      try {
        op = await getOperation(id);
      } catch (error) {
        const failure = toApiError(error);
        state.error = failure;
        wait *= 2;
        // The operations poll follows it again once a read succeeds.
        if (failure.code === 'OPERATION_NOT_FOUND' || isUnreachable(failure)) return;
        if (wait > apiConfig.refreshIntervalMs) return;
        continue;
      }

      state.error = null;
      wait = apiConfig.operationPollMs;
      upsert(op);

      if (!isActive(op)) {
        finished(op);
        return;
      }
    }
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

  void refreshOperations(true);
  void settle(op);
}

// An operation ends before the controller reconciles and reads its runtimes again: wait for reads
// observed after it. A failed read ends the wait, and the pages show the routes unread.
async function settle(op: Operation): Promise<void> {
  const ended = Date.parse(op.completed_at ?? new Date().toISOString());
  const deadline = Date.now() + apiConfig.settleTimeoutMs;
  const fresh = (at: string | undefined) => at !== undefined && Date.parse(at) >= ended;

  state.settling = true;
  try {
    for (;;) {
      await Promise.all([refreshProfiles(), refreshRuntimes(), refreshEndpoints()]);

      const routes = profilesState();
      const runtimes = runtimeState();
      const endpoints = endpointsState();
      const trust = runtimeKinds.includes(op.kind);
      const proxy = endpointKinds.includes(op.kind);
      const failed = trust ? runtimes.statusError : proxy ? endpoints.error : routes.routesError;
      if (failed || Date.now() > deadline) return;

      const settled = trust
        ? fresh(runtimes.status?.observed_at)
        : fresh((proxy ? endpoints.view : routes.routes)?.observed_at);
      if (settled) return;

      await delay(apiConfig.operationPollMs);
    }
  } finally {
    state.settling = false;
  }
}
