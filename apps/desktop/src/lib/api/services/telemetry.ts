import type { MetricsRange } from '$lib/types/telemetry';
import { endpoints, withQuery } from '../endpoints';
import { request } from '../request';
import { decodeMetrics, decodeMetricsHistory } from '../schemas/telemetry';

export const getMetrics = () => request(endpoints.metrics, decodeMetrics);

export const getMetricsHistory = (range: MetricsRange) =>
  request(withQuery(endpoints.metricsHistory, { range }), decodeMetricsHistory);
