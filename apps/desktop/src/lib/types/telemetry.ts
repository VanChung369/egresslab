export const metricsRange = {
  live: 'live',
  hour: 'hour',
  day: 'day'
} as const;

export const metricsRanges = Object.values(metricsRange);

export type MetricsRange = (typeof metricsRanges)[number];

// Counts since the listener started. Sent is written to the tunnel (upload), received is read from it
// for the clients (download).
export type Counters = {
  active_connections: number;
  accepted: number;
  failures: number;
  bytes_sent: number;
  bytes_received: number;
};

export type ListenerMeta = {
  listener_id: string;
  endpoint_id: string;
  profile_id: string;
  runtime_id?: string;
  protocol: string;
};

export type Rate = {
  upload: number;
  download: number;
  accepts: number;
  failures: number;
};

export type CurrentMetrics = ListenerMeta &
  Counters & {
    sampled_at: string;
    rate: Rate | null;
  };

export type Totals = {
  active_connections: number;
  accepted: number;
  failures: number;
  bytes_sent: number;
  bytes_received: number;
  upload: number;
  download: number;
};

export type MetricsView = {
  sampled_at?: string;
  items: CurrentMetrics[];
  totals: Totals;
};

// One of a series' samples: the series' listener_id covers them all.
export type MetricsSample = Counters & {
  sampled_at: string;
};

export type MetricsSeries = ListenerMeta & {
  started_at: string;
  ended_at?: string;
  samples: MetricsSample[];
};

// Omitted: series left out of the reply, which holds the live listeners first, then the most
// recently ended.
export type MetricsHistory = {
  range: MetricsRange;
  window_s: number;
  resolution_s: number;
  sampled_at?: string;
  omitted: number;
  series: MetricsSeries[];
};
