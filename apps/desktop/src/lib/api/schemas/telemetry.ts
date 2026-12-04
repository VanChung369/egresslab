import {
  metricsRanges,
  type CurrentMetrics,
  type MetricsHistory,
  type MetricsSample,
  type MetricsSeries,
  type MetricsView,
  type Rate,
  type Totals
} from '$lib/types/telemetry';
import {
  array,
  integer,
  nullable,
  number,
  object,
  oneOf,
  optional,
  string,
  timestamp
} from '../decode';

const decodeRate = object<Rate>({
  upload: number,
  download: number,
  accepts: number,
  failures: number
});

export const decodeTotals = object<Totals>({
  active_connections: integer,
  accepted: integer,
  failures: integer,
  bytes_sent: integer,
  bytes_received: integer,
  upload: number,
  download: number
});

const decodeCurrent = object<CurrentMetrics>({
  listener_id: string,
  endpoint_id: string,
  profile_id: string,
  runtime_id: optional(string),
  protocol: string,
  sampled_at: timestamp,
  active_connections: integer,
  accepted: integer,
  failures: integer,
  bytes_sent: integer,
  bytes_received: integer,
  rate: nullable(decodeRate)
});

export const decodeMetrics = object<MetricsView>({
  sampled_at: optional(timestamp),
  items: array(decodeCurrent),
  totals: decodeTotals
});

const decodeSample = object<MetricsSample>({
  sampled_at: timestamp,
  active_connections: integer,
  accepted: integer,
  failures: integer,
  bytes_sent: integer,
  bytes_received: integer
});

const decodeSeries = object<MetricsSeries>({
  listener_id: string,
  endpoint_id: string,
  profile_id: string,
  runtime_id: optional(string),
  protocol: string,
  started_at: timestamp,
  ended_at: optional(timestamp),
  samples: array(decodeSample)
});

export const decodeMetricsHistory = object<MetricsHistory>({
  range: oneOf(metricsRanges),
  window_s: integer,
  resolution_s: integer,
  sampled_at: optional(timestamp),
  omitted: integer,
  series: array(decodeSeries)
});
