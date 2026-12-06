import { runtimeProviders } from '$lib/types/runtime';
import {
  observedStatuses,
  type RuntimeObservation,
  type RuntimeStatusSnapshot
} from '$lib/types/runtime-status';
import { array, boolean, object, oneOf, optional, string, timestamp } from '../decode';

const decodeObservation = object<RuntimeObservation>({
  id: string,
  provider: oneOf(runtimeProviders),
  target: string,
  status: oneOf(observedStatuses),
  helper_epoch: optional(string),
  config_import: optional(boolean),
  route_config_import: optional(boolean)
});

export const decodeRuntimeStatus = object<RuntimeStatusSnapshot>({
  observed_at: optional(timestamp),
  runtimes: array(decodeObservation),
  error_code: optional(string)
});
