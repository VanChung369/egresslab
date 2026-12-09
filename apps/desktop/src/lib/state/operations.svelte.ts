import { apiConfig } from '$lib/api/config';
import { controllerErrorCodes, isUnreachable, toApiError, type ApiError } from '$lib/api/errors';
import {
  getOperation,
  getOperations,
  stageWireGuardConfig,
  submitOperation
} from '$lib/api/services/operations';
import { showToast } from '$lib/components/feedback/toasts.svelte';
import { t } from '$lib/i18n/index.svelte';
import { createRefreshGate } from '$lib/refresh';
import {
  controllerKinds,
  endpointKinds,
  isActive,
  operationKind,
  operationStatus,
  runtimeKinds,
  type Operation,
  type OperationRequest
} from '$lib/types/operations';
import { endpointState, type EndpointStatus } from '$lib/types/proxy-endpoints';
import type { RouteStageRole } from '$lib/types/profile';
import { operationTone } from '$lib/features/presentation';
import { profilesState, readRoutes, refreshProfiles } from './profiles.svelte';
import { endpointsFor, endpointsState, refreshEndpoints } from './proxy-endpoints.svelte';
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

// Each operation followed has its own poll: a wait for one is not dropped when another starts.
const following = new Set<string>();
// Settles running now: a recovery's may overlap a user operation's, and the first to end unlocks nothing.
let settles = 0;
// Counts operations a submit added, so that a list read that started before one is not applied over it.
let submitted = 0;
// Operations this app saw queued or running: whichever read first sees one end announces it.
const watched = new Set<string>();
const announced = new Set<string>();

export function operationsState(): Readonly<OperationsState> {
  return state;
}

// The controller admits one operation at a time; the app offers no mutation meanwhile. A recovery
// the controller runs on its own locks nothing: the endpoints it recovers can still be stopped.
export function activeOperation(): Operation | undefined {
  return state.items.find((op) => isActive(op) && !controllerKinds.includes(op.kind));
}

export function recoveryFor(profileId: string): Operation | undefined {
  return state.items.find(
    (op) => op.kind === operationKind.recoverProfile && op.profile_id === profileId && isActive(op)
  );
}

// A profile recovers from the moment its endpoints read recovering, before its operation exists.
export function profileRecovering(profileId: string): boolean {
  return (
    recoveryFor(profileId) !== undefined ||
    endpointsFor(profileId).some((item) => item.state === endpointState.recovering)
  );
}

export function mutationsLocked(): boolean {
  return state.submitting || state.settling || activeOperation() !== undefined;
}

export function routeSettling(profileId: string): boolean {
  const operation = state.items.find(
    (op) =>
      op.profile_id === profileId &&
      (op.kind === operationKind.connectProfile ||
        op.kind === operationKind.connectMonitoredRoute ||
        op.kind === operationKind.disconnectProfile ||
        op.kind === operationKind.recoverProfile ||
        op.kind === operationKind.reconnectProfile)
  );
  if (!operation) return false;
  if (isActive(operation)) return true;
  const observed = readRoutes()?.observed_at;
  return Boolean(
    observed && operation.completed_at && Date.parse(observed) < Date.parse(operation.completed_at)
  );
}

export function latestFor(profileId: string): Operation | undefined {
  return state.items.find((op) => op.profile_id === profileId);
}

export function latestForEndpoint(endpointId: string): Operation | undefined {
  return state.items.find((op) => op.endpoint_id === endpointId);
}

// The exit address the last check read through the endpoint, while the endpoint has not been started
// again and its profile has not recovered since.
export function checkedAddress(item: EndpointStatus): string | undefined {
  const check = state.items.find(
    (op) => op.kind === operationKind.checkConnection && op.endpoint_id === item.endpoint_id
  );
  if (check?.status !== operationStatus.succeeded || !check.egress_ip || !check.completed_at)
    return undefined;
  if (!item.started_at) return undefined;

  const checked = Date.parse(check.completed_at);
  if (checked < Date.parse(item.started_at)) return undefined;

  const recovered = state.items.some(
    (op) =>
      op.kind === operationKind.recoverProfile &&
      op.profile_id === item.profile_id &&
      (isActive(op) || (op.completed_at !== undefined && Date.parse(op.completed_at) > checked))
  );
  return recovered ? undefined : check.egress_ip;
}

// The stage a connect used, or one an import staged since.
export function latestStageFor(profileId: string): string | undefined {
  return state.items.find(
    (op) =>
      op.profile_id === profileId &&
      op.stage_id !== undefined &&
      (op.kind === operationKind.connectProfile ||
        (op.kind === operationKind.importWireguard && op.status === operationStatus.succeeded))
  )?.stage_id;
}

export function latestImportFor(
  profileId: string,
  runtimeId: string,
  role?: RouteStageRole
): Operation | undefined {
  return state.items.find(
    (op) =>
      op.kind === operationKind.importWireguard &&
      op.profile_id === profileId &&
      op.runtime_id === runtimeId &&
      op.stage_role === role
  );
}

// read is the shell snapshot's in its periodic poll.
export async function refreshOperations(quiet = false, read = getOperations): Promise<void> {
  const ticket = refreshes.start(quiet);
  if (ticket === undefined) return;
  const before = submitted;

  try {
    const items = await read();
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

  for (const op of state.items) {
    if (isActive(op)) watched.add(op.id);
    else if (watched.has(op.id)) finished(op);
  }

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
    if (toApiError(error).code === controllerErrorCodes.operationActive) void refreshOperations();
    throw error;
  } finally {
    state.submitting = false;
  }
}

export function submit(request: OperationRequest): Promise<Operation> {
  return launch(() => submitOperation(request));
}

export function stagePreparedConfig(
  profileId: string,
  runtimeId: string,
  stageRole?: RouteStageRole
): Promise<Operation | null> {
  return launch(() => stageWireGuardConfig(profileId, runtimeId, stageRole));
}

function upsert(op: Operation): void {
  const index = state.items.findIndex((item) => item.id === op.id);
  if (index >= 0) state.items[index] = op;
  else state.items.unshift(op);
}

const delay = (ms: number) => new Promise((resolve) => window.setTimeout(resolve, ms));

type Waiter = { resolve: (op: Operation) => void; reject: (reason: unknown) => void };

// Callers waiting for an operation share the one poll that follows it.
const waiters = new Map<string, Set<Waiter>>();

function release(id: string, outcome: { op: Operation } | { error: unknown }): void {
  const waiting = waiters.get(id);
  if (!waiting) return;
  waiters.delete(id);
  for (const waiter of waiting) {
    if ('op' in outcome) waiter.resolve(outcome.op);
    else waiter.reject(outcome.error);
  }
}

export async function waitForOperation(
  initial: Operation,
  signal: AbortSignal
): Promise<Operation> {
  signal.throwIfAborted();
  const known = state.items.find((item) => item.id === initial.id);
  const latest = known && !isActive(known) ? known : initial;
  if (!isActive(latest)) {
    upsert(latest);
    finished(latest);
    return latest;
  }

  return new Promise<Operation>((resolve, reject) => {
    const waiter: Waiter = {
      resolve: (op) => {
        signal.removeEventListener('abort', abort);
        resolve(op);
      },
      reject: (reason) => {
        signal.removeEventListener('abort', abort);
        reject(reason);
      }
    };
    const abort = () => {
      const waiting = waiters.get(initial.id);
      waiting?.delete(waiter);
      if (waiting?.size === 0) waiters.delete(initial.id);
      reject(signal.reason);
    };
    signal.addEventListener('abort', abort, { once: true });
    const waiting = waiters.get(initial.id) ?? new Set<Waiter>();
    waiting.add(waiter);
    waiters.set(initial.id, waiting);
    void follow(initial.id);
  });
}

async function follow(id: string): Promise<void> {
  if (following.has(id)) return;
  following.add(id);
  watched.add(id);

  let wait = apiConfig.operationPollMs;
  try {
    for (;;) {
      await delay(wait);

      let op: Operation;
      try {
        op = await getOperation(id);
      } catch (error) {
        const failure = toApiError(error);
        state.error = failure;
        wait *= 2;
        // The operations poll follows it again once a read succeeds.
        if (
          failure.code === controllerErrorCodes.operationNotFound ||
          isUnreachable(failure) ||
          wait > apiConfig.refreshIntervalMs
        ) {
          release(id, { error: failure });
          return;
        }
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
    following.delete(id);
  }
}

function finished(op: Operation): void {
  release(op.id, { op });
  if (announced.has(op.id)) return;
  announced.add(op.id);

  showToast({
    tone: operationTone(op.status),
    title: t(`operations.kind.${op.kind}`),
    body: t(`operations.status.${op.status}`)
  });

  // Not quiet: a poll sent before the operation ended may still be in flight, and must not win.
  void refreshOperations();
  void settle(op);
}

// Wait for the relevant read to report an observation after the operation completed. A failed
// read ends the wait, and the affected views report the observation error.
async function settle(op: Operation): Promise<void> {
  const ended = Date.parse(op.completed_at ?? new Date().toISOString());
  const deadline = Date.now() + apiConfig.settleTimeoutMs;
  const fresh = (at: string | undefined) => at !== undefined && Date.parse(at) >= ended;

  // A recovery the controller ran on its own locks nothing, as while it runs.
  const locks = !controllerKinds.includes(op.kind);
  if (locks) {
    settles += 1;
    state.settling = true;
  }
  try {
    for (;;) {
      await Promise.all([refreshProfiles(), refreshRuntimes(), refreshEndpoints()]);

      const routes = profilesState();
      const runtimes = runtimeState();
      const endpoints = endpointsState();
      const trust = runtimeKinds.includes(op.kind);
      const proxy = endpointKinds.includes(op.kind);
      const observation = trust ? runtimes.status : proxy ? endpoints.view : routes.routes;
      const failed = trust ? runtimes.statusError : proxy ? endpoints.error : routes.routesError;
      if (failed || observation?.error_code || fresh(observation?.observed_at)) return;

      const remaining = deadline - Date.now();
      if (remaining <= 0) return;
      await delay(Math.min(apiConfig.operationPollMs, remaining));
    }
  } finally {
    if (locks) {
      settles -= 1;
      state.settling = settles > 0;
    }
  }
}
