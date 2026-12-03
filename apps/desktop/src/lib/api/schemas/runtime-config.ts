import { runtimeProviders } from '$lib/types/runtime';
import type { RuntimeBinding, RuntimeConfig, TrustedRuntime } from '$lib/types/runtime-config';
import { array, object, oneOf, optional, string, timestamp } from '../decode';

const decodeTrustedRuntime = object<TrustedRuntime>({
  id: string,
  provider: oneOf(runtimeProviders),
  target: optional(string),
  public_key_sha256: string,
  trusted_at: timestamp
});

const decodeRuntimeBinding = object<RuntimeBinding>({
  profile_id: string,
  runtime_id: string,
  namespace: optional(string),
  helper_epoch: optional(string),
  updated_at: timestamp
});

export const decodeRuntimeConfig = object<RuntimeConfig>({
  runtimes: array(decodeTrustedRuntime),
  bindings: array(decodeRuntimeBinding)
});
