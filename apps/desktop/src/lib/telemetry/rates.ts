export type TrafficSample = {
  listener_id: string;
  sampled_at: string;
  bytes_sent: number;
  bytes_received: number;
};

export type TrafficRate = { upload: number; download: number };

const millisecondsPerSecond = 1000;

// Two listeners, no time between the samples, or a counter that went down give no rate: a restarted
// endpoint is a new listener whose counters start at zero, never a spike.
export function calculateRate(previous: TrafficSample, current: TrafficSample): TrafficRate | null {
  if (previous.listener_id !== current.listener_id) return null;
  const elapsed =
    (Date.parse(current.sampled_at) - Date.parse(previous.sampled_at)) / millisecondsPerSecond;
  const sent = current.bytes_sent - previous.bytes_sent;
  const received = current.bytes_received - previous.bytes_received;
  if (!Number.isFinite(elapsed) || elapsed <= 0 || sent < 0 || received < 0) return null;
  return { upload: sent / elapsed, download: received / elapsed };
}

// The bytes between two samples of one listener, under the same rules as a rate.
export function calculateTransfer(
  previous: TrafficSample,
  current: TrafficSample
): TrafficRate | null {
  const rate = calculateRate(previous, current);
  if (!rate) return null;
  return {
    upload: current.bytes_sent - previous.bytes_sent,
    download: current.bytes_received - previous.bytes_received
  };
}
