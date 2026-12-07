import {
  endpointStates,
  proxyProtocols,
  type EndpointCredentials,
  type EndpointMetrics,
  type EndpointStatus,
  type EndpointView,
  type ProxyEndpoint
} from '$lib/types/proxy-endpoints';
import { array, boolean, integer, object, oneOf, optional, string, timestamp } from '../decode';

export const decodeProxyEndpoint = object<ProxyEndpoint>({
  id: string,
  name: string,
  protocol: oneOf(proxyProtocols),
  listen_host: string,
  no_authentication: optional(boolean),
  port: integer,
  profile_id: string,
  status: string,
  created_at: timestamp
});

const decodeEndpointMetrics = object<EndpointMetrics>({
  active_connections: integer,
  accepted: integer,
  failures: integer,
  bytes_sent: integer,
  bytes_received: integer
});

const decodeEndpointStatus = object<EndpointStatus>({
  endpoint_id: string,
  name: string,
  profile_id: string,
  protocol: string,
  listen_host: string,
  no_authentication: optional(boolean),
  port: integer,
  state: oneOf(endpointStates),
  listener_id: optional(string),
  reservation_id: optional(string),
  started_at: optional(timestamp),
  error_code: optional(string),
  metrics: optional(decodeEndpointMetrics)
});

export const decodeEndpointView = object<EndpointView>({
  observed_at: optional(timestamp),
  items: array(decodeEndpointStatus),
  error_code: optional(string)
});

export const decodeEndpointCredentials = object<EndpointCredentials>({
  username: string,
  password: string
});
