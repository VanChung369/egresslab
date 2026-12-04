import type { Diagnostics } from '$lib/types/diagnostics';
import { array, boolean, integer, object, optional, string, timestamp } from '../decode';
import { decodeRuntimeStatus } from './runtime-status';

export const decodeDiagnostics = object<Diagnostics>({
  controller: object<Diagnostics['controller']>({
    version: string,
    go_version: string,
    os: string,
    arch: string,
    pid: integer,
    started_at: timestamp,
    helper_interface: integer
  }),
  runtimes: decodeRuntimeStatus,
  routes: object<Diagnostics['routes']>({
    observed_at: optional(timestamp),
    error_code: optional(string),
    journal_error_code: optional(string),
    holds: integer,
    routes: array(
      object<Diagnostics['routes']['routes'][number]>({
        profile_id: string,
        state: string,
        error_code: optional(string)
      })
    )
  }),
  operations: object<Diagnostics['operations']>({ available: boolean, active: boolean }),
  endpoints: object<Diagnostics['endpoints']>({
    starting: integer,
    serving: integer,
    stopping: integer,
    faulted: integer,
    profiles: integer,
    recovering: integer,
    supervisors: integer
  }),
  collector: object<Diagnostics['collector']>({
    last_sampled_at: optional(timestamp),
    rounds: integer,
    live_series: integer,
    ended_series: integer,
    interval_ms: integer
  }),
  events: object<Diagnostics['events']>({
    boot_id: string,
    kept: integer,
    capacity: integer,
    dropped: integer,
    last_id: integer
  }),
  ip_history: integer
});
