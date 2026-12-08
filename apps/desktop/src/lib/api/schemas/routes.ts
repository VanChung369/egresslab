import {
  routeStates,
  type LeaseStatus,
  type ManagedTunnel,
  type ReservedIP,
  type RouteView
} from '$lib/types/routes';
import { array, boolean, object, oneOf, optional, string, timestamp } from '../decode';
import { routeStageRoles } from '$lib/types/profile';

const decodeManagedTunnel = object<ManagedTunnel>({
  profile_id: string,
  runtime_id: optional(string),
  namespace: optional(string),
  lab_state: optional(string),
  generation: optional(string),
  state: oneOf(routeStates),
  error_code: optional(string),
  monitor_only: optional(boolean),
  desired_topology: optional(string),
  observed_topology: optional(string),
  verified_topology: optional(string)
});

const decodeReservedIP = object<ReservedIP>({
  id: string,
  profile_id: string,
  runtime_id: string,
  namespace: string,
  generation: string,
  egress_ipv4: string,
  reserved_at: timestamp
});

const decodeLeaseStatus = object<LeaseStatus>({
  profile_id: string,
  reservation_id: string,
  prepared: boolean,
  monitor_healthy: boolean,
  error_code: optional(string)
});

export const decodeRouteView = object<RouteView>({
  observed_at: optional(timestamp),
  tunnels: array(decodeManagedTunnel),
  reservations: array(decodeReservedIP),
  leases: array(decodeLeaseStatus),
  tunnel_imports: optional(
    array(
      object({
        profile_id: string,
        runtime_id: string,
        stage_role: optional(oneOf(routeStageRoles))
      })
    )
  ),
  error_code: optional(string)
});
