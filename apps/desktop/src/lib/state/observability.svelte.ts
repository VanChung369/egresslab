import { getDashboard } from '$lib/api/services/dashboard';
import { getDiagnostics } from '$lib/api/services/diagnostics';
import { getIPStatus } from '$lib/api/services/ip-status';
import { getTopology } from '$lib/api/services/topology';
import { createSnapshot } from './snapshot.svelte';

export const dashboard = createSnapshot(getDashboard);
export const topology = createSnapshot(getTopology);
export const ipStatus = createSnapshot(getIPStatus);
export const diagnostics = createSnapshot(getDiagnostics);
