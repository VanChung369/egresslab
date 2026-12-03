export const runtimeProviders = ['lima', 'wsl', 'native'] as const;

export type RuntimeProvider = (typeof runtimeProviders)[number];

export type RuntimeStatus =
  | 'not_installed'
  | 'stopped'
  | 'starting'
  | 'online'
  | 'incompatible'
  | 'untrusted'
  | 'unreachable'
  | 'recovery_required'
  | 'unknown';

export type TunnelStatus =
  | 'unconfigured'
  | 'sealed'
  | 'connecting'
  | 'verifying'
  | 'reserving'
  | 'ready'
  | 'disconnecting'
  | 'recovering'
  | 'faulted'
  | 'unknown';

export type EndpointStatus =
  | 'draft'
  | 'starting'
  | 'listening'
  | 'ready'
  | 'degraded'
  | 'stopping'
  | 'stopped'
  | 'faulted'
  | 'unknown';
