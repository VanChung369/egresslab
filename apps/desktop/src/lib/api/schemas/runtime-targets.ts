import { runtimeProviders } from '$lib/types/runtime';
import type { RuntimeTarget, RuntimeTargets } from '$lib/types/runtime-targets';
import { array, boolean, object, oneOf, optional, string } from '../decode';

const decodeTarget = object<RuntimeTarget>({
  name: string,
  running: boolean,
  helper: boolean
});

export const decodeRuntimeTargets = object<RuntimeTargets>({
  provider: optional(oneOf(runtimeProviders)),
  items: array(decodeTarget),
  error_code: optional(string)
});
