import type { RuntimeStatusSnapshot } from './runtime-status';

export type ControllerDiagnostics = {
  version: string;
  go_version: string;
  os: string;
  arch: string;
  pid: number;
  started_at: string;
  helper_interface: number;
};

export type RouteDiagnostics = {
  observed_at?: string;
  error_code?: string;
  journal_error_code?: string;
  holds: number;
  routes: { profile_id: string; state: string; error_code?: string }[];
};

export type Diagnostics = {
  controller: ControllerDiagnostics;
  runtimes: RuntimeStatusSnapshot;
  routes: RouteDiagnostics;
  operations: { available: boolean; active: boolean };
  endpoints: {
    starting: number;
    serving: number;
    stopping: number;
    faulted: number;
    profiles: number;
    recovering: number;
    supervisors: number;
  };
  collector: {
    last_sampled_at?: string;
    rounds: number;
    live_series: number;
    ended_series: number;
    interval_ms: number;
  };
  events: { boot_id: string; kept: number; capacity: number; dropped: number; last_id: number };
  ip_history: number;
};
