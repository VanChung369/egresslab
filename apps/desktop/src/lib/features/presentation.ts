import type { Tone } from '$lib/components/tone';
import { hasMessage, t } from '$lib/i18n/index.svelte';
import type { OperationStatus } from '$lib/types/operations';
import type { ObservedStatus } from '$lib/types/runtime-status';
import type { EndpointState } from '$lib/types/proxy-endpoints';
import type { RouteState } from '$lib/types/routes';

export function shortId(value: string, length = 16): string {
  return value.length > length ? `${value.slice(0, length)}…` : value;
}

// A known code reads as its message; an unknown one as the code itself.
export function codeText(code: string): string {
  const key = `errors.${code}`;
  return hasMessage(key) ? t(key) : code;
}

export function stepText(step: string): string {
  const key = `operations.step.${step}`;
  return hasMessage(key) ? t(key) : step;
}

export const routeTone: Record<RouteState, Tone> = {
  ready: 'success',
  attention: 'warning',
  unknown: 'neutral',
  disconnected: 'neutral'
};

export const endpointTone: Record<EndpointState, Tone> = {
  ready: 'success',
  listening: 'info',
  starting: 'info',
  degraded: 'warning',
  faulted: 'critical',
  stopped: 'neutral'
};

export const observedTone: Record<ObservedStatus, Tone> = {
  online: 'success',
  incompatible: 'warning',
  untrusted: 'critical',
  unreachable: 'critical',
  unknown: 'neutral'
};

export function operationTone(status: OperationStatus): Tone {
  switch (status) {
    case 'succeeded':
      return 'success';
    case 'failed':
      return 'critical';
    case 'uncertain':
    case 'interrupted':
      return 'warning';
    default:
      return 'info';
  }
}
