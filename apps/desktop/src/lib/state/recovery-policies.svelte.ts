import { toApiError, type ApiError } from '$lib/api/errors';
import { getRecoveryPolicies, setRecoveryPolicy } from '$lib/api/services/recovery-policies';
import { createRefreshGate } from '$lib/refresh';
import { supportsAutomaticRecovery, type RoutingProfile } from '$lib/types/profile';
import type { RecoveryPolicy, RecoveryPolicyView } from '$lib/types/recovery-policies';

type PoliciesState = {
  items: RecoveryPolicyView[];
  error: ApiError | null;
  loaded: boolean;
};

const state = $state<PoliciesState>({ items: [], error: null, loaded: false });

const refreshes = createRefreshGate();

export function policiesState(): Readonly<PoliciesState> {
  return state;
}

export async function refreshPolicies(quiet = false): Promise<void> {
  const ticket = refreshes.start(quiet);
  if (ticket === undefined) return;

  try {
    const items = await getRecoveryPolicies();
    if (!refreshes.isLatest(ticket)) return;
    state.items = items;
    state.error = null;
  } catch (error) {
    if (!refreshes.isLatest(ticket)) return;
    state.items = [];
    state.error = toApiError(error);
  } finally {
    if (refreshes.isLatest(ticket)) state.loaded = true;
    refreshes.finish();
  }
}

export function policyFor(profileId: string): RecoveryPolicyView | undefined {
  return state.items.find((item) => item.profile_id === profileId);
}

export function endpointRecoveryAllowsStart(profile: RoutingProfile): boolean {
  return supportsAutomaticRecovery(profile.route) || policyFor(profile.id)?.enabled === false;
}

export async function savePolicy(profileId: string, policy: RecoveryPolicy): Promise<void> {
  await setRecoveryPolicy(profileId, policy);
  await refreshPolicies();
}
