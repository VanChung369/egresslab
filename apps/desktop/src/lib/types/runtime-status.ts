import type { RuntimeProvider } from './runtime';

export const observedStatus = {
  online: 'online',
  incompatible: 'incompatible',
  untrusted: 'untrusted',
  unreachable: 'unreachable',
  unknown: 'unknown'
} as const;

export const observedStatuses = Object.values(observedStatus);

export type ObservedStatus = (typeof observedStatuses)[number];

export type RuntimeObservation = {
  id: string;
  provider: RuntimeProvider;
  target: string;
  status: ObservedStatus;
  helper_epoch?: string;
  config_import?: boolean;
  route_config_import?: boolean;
};

export type RuntimeStatusSnapshot = {
  observed_at?: string;
  runtimes: RuntimeObservation[];
  error_code?: string;
};
