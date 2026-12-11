import {
  routeTopologies,
  routeTransport,
  routeTransports,
  type RouteDefinition,
  type RoutingProfile
} from '$lib/types/profile';
import {
  boolean,
  DecodeError,
  object,
  oneOf,
  optional,
  string,
  timestamp,
  type Decoder
} from '../decode';

const routeKeys = ['topology', 'transport', 'provider_multi_hop'];

const onlyTrue: Decoder<true> = (value, path) => {
  if (value !== true) throw new DecodeError(path, 'true');
  return true;
};

const routeShape = object<RouteDefinition>({
  topology: oneOf(routeTopologies),
  transport: oneOf(routeTransports),
  provider_multi_hop: optional(onlyTrue)
});

// Strict, unlike other replies: an unknown field, or a form the controller never sends, could mean
// another route than the one shown.
const decodeRoute: Decoder<RouteDefinition> = (value, path) => {
  const route = routeShape(value, path);
  const extra = Object.keys(value as object).find((key) => !routeKeys.includes(key));
  if (extra !== undefined) throw new DecodeError(`${path}.${extra}`, 'no such field');
  if (route.provider_multi_hop && route.topology !== 'single_hop')
    throw new DecodeError(`${path}.provider_multi_hop`, 'single_hop only');
  if (
    route.topology === 'single_hop' &&
    route.transport === routeTransport.direct &&
    !route.provider_multi_hop
  )
    throw new DecodeError(path, 'no route for the default');
  return route;
};

export const decodeRoutingProfile = object<RoutingProfile>({
  id: string,
  name: string,
  status: string,
  unique_ip_required: boolean,
  kill_switch_required: boolean,
  tunnel_id: optional(string),
  route: optional(decodeRoute),
  preferred_runtime_id: optional(string),
  created_at: timestamp
});
