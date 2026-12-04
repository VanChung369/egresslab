import {
  endpointStates,
  proxyProtocols,
  type EndpointCredentials,
  type EndpointStatus,
  type EndpointView,
  type ProxyEndpoint
} from '$lib/types/proxy-endpoints';
import { array, integer, object, oneOf, optional, string, timestamp } from '../decode';

export const decodeProxyEndpoint = object<ProxyEndpoint>({
  id: string,
  name: string,
  protocol: oneOf(proxyProtocols),
  listen_host: string,
  port: integer,
  profile_id: string,
  status: string,
  created_at: timestamp
});

const decodeEndpointStatus = object<EndpointStatus>({
  endpoint_id: string,
  name: string,
  profile_id: string,
  protocol: string,
  port: integer,
  state: oneOf(endpointStates),
  reservation_id: optional(string),
  started_at: optional(timestamp),
  error_code: optional(string)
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
