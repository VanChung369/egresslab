import { apiConfig } from '$lib/api/config';
import { toApiError, type ApiError } from '$lib/api/errors';
import { getMetrics, getMetricsHistory } from '$lib/api/services/telemetry';
import { createRefreshGate, createSerialRefresh } from '$lib/refresh';
import { pageHidden } from './visibility';
import {
  metricsRange,
  type CurrentMetrics,
  type MetricsHistory,
  type MetricsRange,
  type MetricsSample,
  type MetricsSeries,
  type MetricsView
} from '$lib/types/telemetry';

// The live range's shape, until the seed says otherwise.
const liveWindowS = 180;
const liveResolutionS = 2;
const millisecondsPerSecond = 1000;

// The series and the reply are replaced whole on each read, never changed in place: raw state, so
// that the screens deriving from thousands of samples read them without a proxy.
class LiveState {
  series = $state.raw<MetricsSeries[]>([]);
  current = $state.raw<MetricsView | null>(null);
  windowS = $state(liveWindowS);
  resolutionS = $state(liveResolutionS);
  omitted = $state(0);
  error = $state<ApiError | null>(null);
  loaded = $state(false);
}

const live = new LiveState();

const liveReads = createRefreshGate();
const subscribers = new Map<number, number>();
let nextSubscriber = 0;
let generation = 0;
let seeded = false;
let timer: number | undefined;
let timerMs = 0;
let release: number | undefined;

export function liveTelemetry(): Readonly<LiveState> {
  return live;
}

const sampleOf = (item: CurrentMetrics): MetricsSample => ({
  sampled_at: item.sampled_at,
  active_connections: item.active_connections,
  accepted: item.accepted,
  failures: item.failures,
  bytes_sent: item.bytes_sent,
  bytes_received: item.bytes_received
});

function trim(series: MetricsSeries[], latest: number): MetricsSeries[] {
  const from = latest - (live.windowS + live.resolutionS) * millisecondsPerSecond;
  return series
    .map((item) => ({
      ...item,
      samples: item.samples.filter((sample) => Date.parse(sample.sampled_at) >= from)
    }))
    .filter((item) => item.samples.length > 0);
}

// Appends each listener's last sample; a listener missing from the read has ended, and a new
// listener ID starts a new series.
function append(view: MetricsView): void {
  const series = live.series.map((item) => ({ ...item, samples: [...item.samples] }));
  const served = new Set(view.items.map((item) => item.listener_id));

  for (const item of view.items) {
    let entry = series.find((candidate) => candidate.listener_id === item.listener_id);
    if (!entry) {
      entry = {
        listener_id: item.listener_id,
        endpoint_id: item.endpoint_id,
        profile_id: item.profile_id,
        runtime_id: item.runtime_id,
        protocol: item.protocol,
        started_at: item.sampled_at,
        samples: []
      };
      series.push(entry);
    }
    const last = entry.samples.at(-1);
    if (!last || Date.parse(item.sampled_at) > Date.parse(last.sampled_at))
      entry.samples.push(sampleOf(item));
  }

  const ended = view.sampled_at;
  for (const entry of series)
    if (!served.has(entry.listener_id) && !entry.ended_at && ended) entry.ended_at = ended;

  const latest = Date.parse(view.sampled_at ?? '') || Date.now();
  live.series = trim(series, latest);
  live.current = view;
}

async function seed(run: number): Promise<void> {
  const ticket = liveReads.start(true);
  if (ticket === undefined) return;
  try {
    const history = await getMetricsHistory(metricsRange.live);
    if (run !== generation) return;
    live.series = history.series;
    live.windowS = history.window_s;
    live.resolutionS = history.resolution_s;
    live.omitted = history.omitted;
    live.error = null;
    seeded = true;
  } catch (error) {
    if (run === generation) live.error = toApiError(error);
  } finally {
    if (run === generation) live.loaded = true;
    liveReads.finish();
  }
}

async function poll(run: number): Promise<void> {
  const ticket = liveReads.start(true);
  if (ticket === undefined) return;
  try {
    const view = await getMetrics();
    if (run !== generation) return;
    append(view);
    live.error = null;
  } catch (error) {
    if (run === generation) live.error = toApiError(error);
  } finally {
    if (run === generation) live.loaded = true;
    liveReads.finish();
  }
}

// The seed comes first; a failed one is tried again on the next tick. A hidden tick reads nothing and
// drops the seed, so the first one shown again fills the gap from the controller's history.
function tick(): void {
  if (pageHidden()) {
    seeded = false;
    return;
  }
  const run = generation;
  void (seeded ? poll(run) : seed(run));
}

function schedule(): void {
  const wanted = Math.min(...subscribers.values());
  if (timer !== undefined && wanted === timerMs) return;
  window.clearInterval(timer);
  timerMs = wanted;
  timer = window.setInterval(tick, wanted);
}

// Reads the live counters while at least one screen shows them, at the fastest interval asked. The
// handle changes this screen's interval; stop releases it.
export function startLiveTelemetry(intervalMs: number) {
  const id = (nextSubscriber += 1);
  subscribers.set(id, intervalMs);
  window.clearTimeout(release);

  if (timer === undefined) {
    generation += 1;
    seeded = false;
    live.series = [];
    live.current = null;
    live.omitted = 0;
    live.error = null;
    live.loaded = false;
    tick();
  }
  schedule();

  return {
    retime(next: number): void {
      if (!subscribers.has(id)) return;
      subscribers.set(id, next);
      schedule();
    },
    stop(): void {
      if (!subscribers.delete(id)) return;
      if (subscribers.size > 0) {
        schedule();
        return;
      }
      // Not before the navigation ends: a screen it opens that shows the counters too keeps the
      // series rather than reading the seed again.
      release = window.setTimeout(() => {
        generation += 1;
        window.clearInterval(timer);
        timer = undefined;
      });
    }
  };
}

// The view is raw for the same reason as the live series.
class HistoryState {
  range = $state<MetricsRange | null>(null);
  view = $state.raw<MetricsHistory | null>(null);
  error = $state<ApiError | null>(null);
  loaded = $state(false);
}

const history = new HistoryState();

export function telemetryHistory(): Readonly<HistoryState> {
  return history;
}

const readHistory = createSerialRefresh(async () => {
  const range = history.range;
  if (!range) return;
  try {
    const view = await getMetricsHistory(range);
    if (history.range !== range) return;
    history.view = view;
    history.error = null;
  } catch (error) {
    if (history.range !== range) return;
    history.view = null;
    history.error = toApiError(error);
  } finally {
    if (history.range === range) history.loaded = true;
  }
});

// A range picked while another is read is read right after it.
export function refreshHistory(range: MetricsRange, quiet = false): Promise<void> {
  if (history.range !== range) {
    history.range = range;
    history.view = null;
    history.error = null;
    history.loaded = false;
    return readHistory(false);
  }
  return readHistory(quiet);
}

// A read still running when the range is cleared is dropped when it lands.
export function clearHistory(): void {
  history.range = null;
  history.view = null;
  history.error = null;
  history.loaded = false;
}

export const telemetryIntervals = {
  live: apiConfig.trafficLiveMs,
  slow: apiConfig.trafficSlowMs,
  overview: apiConfig.overviewTrafficMs
} as const;
