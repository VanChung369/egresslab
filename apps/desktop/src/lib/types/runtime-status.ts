import type { RuntimeProvider } from './runtime';

export const observedStatuses = [
  'online',
  'incompatible',
  'untrusted',
  'unreachable',
  'unknown'
] as const;

export type ObservedStatus = (typeof observedStatuses)[number];

export type RuntimeObservation = {
  id: string;
  provider: RuntimeProvider;
  target: string;
  status: ObservedStatus;
  helper_epoch?: string;
};

export type RuntimeStatusSnapshot = {
  observed_at?: string;
  runtimes: RuntimeObservation[];
  error_code?: string;
};
