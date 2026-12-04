export const endpointStates = [
  'stopped',
  'starting',
  'listening',
  'ready',
  'degraded',
  'faulted'
] as const;

export type EndpointState = (typeof endpointStates)[number];

export const proxyProtocols = ['socks5', 'http-connect'] as const;

export type ProxyProtocol = (typeof proxyProtocols)[number];

export type ProxyEndpoint = {
  id: string;
  name: string;
  protocol: ProxyProtocol;
  listen_host: string;
  port: number;
  profile_id: string;
  status: string;
  created_at: string;
};

export type EndpointStatus = {
  endpoint_id: string;
  name: string;
  profile_id: string;
  protocol: string;
  port: number;
  state: EndpointState;
  reservation_id?: string;
  started_at?: string;
  error_code?: string;
};

export type EndpointView = {
  observed_at?: string;
  items: EndpointStatus[];
  error_code?: string;
};

export type EndpointCredentials = {
  username: string;
  password: string;
};

export type NewProxyEndpoint = {
  name: string;
  protocol: ProxyProtocol;
  profile_id: string;
  port: number;
};

export const proxyPortRange = { min: 1024, max: 65535 } as const;
