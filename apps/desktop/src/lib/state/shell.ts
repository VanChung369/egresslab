import type { Decoder } from '$lib/api/decode';
import { isUnreachable, toApiError } from '$lib/api/errors';
import { decodePage, type Page } from '$lib/api/pagination';
import { settle } from '$lib/api/request';
import { decodeOperations } from '$lib/api/schemas/operations';
import { decodeRoutingProfile } from '$lib/api/schemas/profile';
import { decodeEndpointView } from '$lib/api/schemas/proxy-endpoints';
import { decodeRouteView } from '$lib/api/schemas/routes';
import { decodeRuntimeConfig } from '$lib/api/schemas/runtime-config';
import { decodeRuntimeStatus } from '$lib/api/schemas/runtime-status';
import { getOperations } from '$lib/api/services/operations';
import { getProfiles } from '$lib/api/services/profiles';
import { getEndpointStatus } from '$lib/api/services/proxy-endpoints';
import { getRoutes } from '$lib/api/services/routes';
import { getRuntimeConfig } from '$lib/api/services/runtime-config';
import { getRuntimeStatus } from '$lib/api/services/runtime-status';
import { getShellSnapshot } from '$lib/api/services/shell';
import type { RoutingProfile } from '$lib/types/profile';
import { refreshOperations } from './operations.svelte';
import { refreshProfiles } from './profiles.svelte';
import { refreshEndpoints } from './proxy-endpoints.svelte';
import { refreshRuntimes } from './runtime.svelte';

// The shell's periodic reads in one request. Each store takes its ticket as for its own read. A
// snapshot that did not reach the controller fails every part alike; any other failure of it (a
// reply over the IPC limit, a controller without the route) leaves each store to its own reads.
export function refreshShell(quiet = false): Promise<void> {
  const snapshot = getShellSnapshot().then(
    (parts) => ({ parts }),
    (error: unknown) => ({ error: toApiError(error) })
  );

  function part<T>(name: string, decode: Decoder<T>, own: () => Promise<T>): () => Promise<T> {
    return async () => {
      const result = await snapshot;
      if ('error' in result) {
        if (isUnreachable(result.error)) throw result.error;
        return own();
      }
      return name in result.parts ? settle(result.parts[name], decode) : own();
    };
  }

  const runtimeConfig = part('runtime_config', decodeRuntimeConfig, getRuntimeConfig);
  const runtimeStatus = part('runtime_status', decodeRuntimeStatus, getRuntimeStatus);
  const firstPage = part<Page<RoutingProfile>>(
    'profiles',
    decodePage(decodeRoutingProfile),
    async () => ({
      items: await getProfiles()
    })
  );
  const routes = part('routes', decodeRouteView, getRoutes);
  const endpointStatus = part('endpoint_status', decodeEndpointView, getEndpointStatus);
  const operations = part('operations', decodeOperations, async () => ({
    items: await getOperations()
  }));

  // More than one page: the whole list is read as before.
  const profiles = async () => {
    const page = await firstPage();
    return page.next_offset !== undefined && page.next_offset > 0 ? getProfiles() : page.items;
  };

  return Promise.all([
    refreshRuntimes(quiet, () => Promise.allSettled([runtimeConfig(), runtimeStatus()])),
    refreshProfiles(quiet, () => Promise.allSettled([profiles(), routes()])),
    refreshEndpoints(quiet, endpointStatus),
    refreshOperations(quiet, async () => (await operations()).items)
  ]).then(() => undefined);
}
