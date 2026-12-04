import type { Tone } from '$lib/components/tone';
import { hasMessage, t } from '$lib/i18n/index.svelte';
import { operationStatus, type OperationStatus } from '$lib/types/operations';
import { observedStatus, type ObservedStatus } from '$lib/types/runtime-status';
import { endpointState, type EndpointState } from '$lib/types/proxy-endpoints';
import { routeState, type RouteState } from '$lib/types/routes';

export const idLength = { short: 16, generation: 22 } as const;

export function shortId(value: string, length: number = idLength.short): string {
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
  [routeState.ready]: 'success',
  [routeState.attention]: 'warning',
  [routeState.unknown]: 'neutral',
  [routeState.disconnected]: 'neutral'
};

export const endpointTone: Record<EndpointState, Tone> = {
  [endpointState.ready]: 'success',
  [endpointState.listening]: 'info',
  [endpointState.starting]: 'info',
  [endpointState.degraded]: 'warning',
  [endpointState.faulted]: 'critical',
  [endpointState.stopped]: 'neutral',
  [endpointState.recovering]: 'warning',
  [endpointState.stopping]: 'info'
};

const byteUnits = ['B', 'KB', 'MB', 'GB', 'TB'] as const;
const bytesPerUnit = 1024;
const wholeFrom = 100;

export function bytesParts(bytes: number, locale: string): { value: string; unit: string } {
  let value = bytes;
  let unit = 0;
  while (value >= bytesPerUnit && unit < byteUnits.length - 1) {
    value /= bytesPerUnit;
    unit += 1;
  }
  const digits = unit === 0 || value >= wholeFrom ? 0 : 1;
  return {
    value: value.toLocaleString(locale, { maximumFractionDigits: digits }),
    unit: byteUnits[unit]
  };
}

export function bytesText(bytes: number, locale: string): string {
  const { value, unit } = bytesParts(bytes, locale);
  return `${value} ${unit}`;
}

export const observedTone: Record<ObservedStatus, Tone> = {
  [observedStatus.online]: 'success',
  [observedStatus.incompatible]: 'warning',
  [observedStatus.untrusted]: 'critical',
  [observedStatus.unreachable]: 'critical',
  [observedStatus.unknown]: 'neutral'
};

export function operationTone(status: OperationStatus): Tone {
  switch (status) {
    case operationStatus.succeeded:
      return 'success';
    case operationStatus.failed:
      return 'critical';
    case operationStatus.uncertain:
    case operationStatus.interrupted:
      return 'warning';
    default:
      return 'info';
  }
}
