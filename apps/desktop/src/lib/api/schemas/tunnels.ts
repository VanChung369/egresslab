import { routeStates, type ManagedTunnel } from '$lib/types/tunnels';
import { object, oneOf, optional, string } from '../decode';
import { listing } from './listing';

const decodeManagedTunnel = object<ManagedTunnel>({
  profile_id: string,
  runtime_id: optional(string),
  namespace: optional(string),
  lab_state: optional(string),
  generation: optional(string),
  state: oneOf(routeStates),
  error_code: optional(string)
});

export const decodeManagedTunnels = listing(decodeManagedTunnel);
