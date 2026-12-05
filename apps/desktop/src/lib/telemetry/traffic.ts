import type { ListenerMeta, MetricsSample, MetricsSeries } from '$lib/types/telemetry';
import { calculateRate, calculateTransfer, type TrafficSample } from './rates';

export type TrafficPoint = { at: number; download: number; upload: number };

export type SeriesFilter = (meta: ListenerMeta) => boolean;

const millisecondsPerSecond = 1000;

// History samples leave the listener to their series.
const traffic = (series: MetricsSeries, sample: MetricsSample): TrafficSample => ({
  listener_id: series.listener_id,
  sampled_at: sample.sampled_at,
  bytes_sent: sample.bytes_sent,
  bytes_received: sample.bytes_received
});

const slotOf = (sample: MetricsSample, slotMs: number) =>
  Math.floor(Date.parse(sample.sampled_at) / slotMs) * slotMs;

// The last sample of each slot: a series sampled faster than the resolution adds one rate per slot.
function perSlot(samples: readonly MetricsSample[], slotMs: number): MetricsSample[] {
  const kept: MetricsSample[] = [];
  let previous: number | undefined;
  for (const sample of samples) {
    const slot = slotOf(sample, slotMs);
    if (slot === previous) kept[kept.length - 1] = sample;
    else kept.push(sample);
    previous = slot;
  }
  return kept;
}

// Rates per series between its consecutive slots, summed per slot across the series kept.
export function trafficPoints(
  series: readonly MetricsSeries[],
  resolutionS: number,
  include: SeriesFilter = () => true
): TrafficPoint[] {
  const slotMs = resolutionS * millisecondsPerSecond;
  const slots = new Map<number, TrafficPoint>();

  for (const item of series) {
    if (!include(item)) continue;
    const kept = perSlot(item.samples, slotMs);
    for (let index = 1; index < kept.length; index += 1) {
      const rate = calculateRate(traffic(item, kept[index - 1]), traffic(item, kept[index]));
      if (!rate) continue;
      const at = slotOf(kept[index], slotMs);
      const point = slots.get(at) ?? { at, download: 0, upload: 0 };
      point.download += rate.download;
      point.upload += rate.upload;
      slots.set(at, point);
    }
  }

  return [...slots.values()].sort((a, b) => a.at - b.at);
}

export type Transferred = { download: number; upload: number };

// The bytes each endpoint moved in the range, never across a listener restart. A listener started
// in the range also moved its first sample's counts: its counters started at zero with it.
export function transferredByEndpoint(
  series: readonly MetricsSeries[],
  rangeStart: number,
  include: SeriesFilter = () => true
): Map<string, Transferred> {
  const out = new Map<string, Transferred>();
  for (const item of series) {
    if (!include(item)) continue;
    const sum = out.get(item.endpoint_id) ?? { download: 0, upload: 0 };
    const first = item.samples[0];
    if (first && Date.parse(item.started_at) >= rangeStart) {
      sum.download += first.bytes_received;
      sum.upload += first.bytes_sent;
    }
    for (let index = 1; index < item.samples.length; index += 1) {
      const moved = calculateTransfer(
        traffic(item, item.samples[index - 1]),
        traffic(item, item.samples[index])
      );
      if (!moved) continue;
      sum.download += moved.download;
      sum.upload += moved.upload;
    }
    out.set(item.endpoint_id, sum);
  }
  return out;
}
