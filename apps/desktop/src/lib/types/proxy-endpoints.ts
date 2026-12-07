export const endpointState = {
  stopped: 'stopped',
  starting: 'starting',
  listening: 'listening',
  ready: 'ready',
  degraded: 'degraded',
  faulted: 'faulted',
  recovering: 'recovering',
  stopping: 'stopping'
} as const;

export const endpointStates = Object.values(endpointState);

export type EndpointState = (typeof endpointStates)[number];

export const proxyProtocol = {
  socks5: 'socks5',
  httpConnect: 'http-connect'
} as const;

export const proxyProtocols = Object.values(proxyProtocol);

export type ProxyProtocol = (typeof proxyProtocols)[number];

export const isProxyProtocol = (value: string): value is ProxyProtocol =>
  proxyProtocols.some((protocol) => protocol === value);

// The URL scheme a client is given: socks5h resolves names through the proxy, not its own DNS.
export const proxyUrlSchemes: Record<ProxyProtocol, string> = {
  [proxyProtocol.socks5]: 'socks5h',
  [proxyProtocol.httpConnect]: 'http'
};

export type ProxyEndpoint = {
  id: string;
  name: string;
  protocol: ProxyProtocol;
  listen_host: string;
  no_authentication?: boolean;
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
  listen_host: string;
  no_authentication?: boolean;
  port: number;
  state: EndpointState;
  listener_id?: string;
  reservation_id?: string;
  started_at?: string;
  error_code?: string;
  metrics?: EndpointMetrics;
};

export type EndpointMetrics = {
  active_connections: number;
  accepted: number;
  failures: number;
  bytes_sent: number;
  bytes_received: number;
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

export type EndpointAuthentication =
  { mode: 'none' | 'random' } | ({ mode: 'custom' } & EndpointCredentials);

export type NewProxyEndpoint = {
  name: string;
  protocol: ProxyProtocol;
  profile_id: string;
  port: number;
  authentication?: EndpointAuthentication;
};

export const proxyPortRange = { min: 1024, max: 65535 } as const;
