import type { Tone } from '$lib/components/tone';
import { hasMessage, locale, t } from '$lib/i18n/index.svelte';
import { profileName } from '$lib/state/profiles.svelte';
import { endpointName } from '$lib/state/proxy-endpoints.svelte';
import { runtimeLabel } from '$lib/state/runtime.svelte';
import { eventLevel, type EventLevel } from '$lib/types/events';
import { health, type Health } from '$lib/types/topology';
import { bytesText } from './presentation';

export const healthTone: Record<Health, Tone> = {
  [health.ok]: 'success',
  [health.warn]: 'warning',
  [health.crit]: 'critical',
  [health.idle]: 'neutral'
};

export const levelTone: Record<EventLevel, Tone> = {
  [eventLevel.info]: 'info',
  [eventLevel.warning]: 'warning',
  [eventLevel.error]: 'critical'
};

const healthRank: Record<Health, number> = {
  [health.ok]: 0,
  [health.idle]: 1,
  [health.warn]: 2,
  [health.crit]: 3
};

export function worstHealth(values: readonly Health[], fallback: Health = health.idle): Health {
  if (values.length === 0) return fallback;
  return values.reduce((worst, value) => (healthRank[value] > healthRank[worst] ? value : worst));
}

export const eventComponents = [
  'operation',
  'endpoint',
  'runtime',
  'route',
  'reservation',
  'recovery',
  'controller'
] as const;

export type EventComponent = (typeof eventComponents)[number];

export function eventComponent(code: string): EventComponent | undefined {
  const prefix = code.split('.', 1)[0];
  return eventComponents.find((component) => component === prefix);
}

// An operation's code reads as its kind and status; any other code as its own message, or the
// code itself when this app does not know it.
export function eventText(code: string): string {
  const [component, kind, status, ...rest] = code.split('.');
  if (component === 'operation' && status !== undefined && rest.length === 0) {
    const kindKey = `operations.kind.${kind}`;
    const statusKey = `operations.status.${status}`;
    if (hasMessage(kindKey) && hasMessage(statusKey))
      return t('activity.operation', { kind: t(kindKey), status: t(statusKey) });
  }
  const key = `activity.event.${code}`;
  return hasMessage(key) ? t(key) : code;
}

export function incidentText(code: string): string {
  const key = `overview.incident.${code}`;
  return hasMessage(key) ? t(key) : eventText(code);
}

type Subject = { endpoint_id?: string; profile_id?: string; runtime_id?: string };

export function subjectText(subject: Subject): string | undefined {
  if (subject.endpoint_id) return endpointName(subject.endpoint_id);
  if (subject.profile_id) return profileName(subject.profile_id);
  if (subject.runtime_id) return runtimeLabel(subject.runtime_id);
  return undefined;
}

export const rateText = (bytesPerSecond: number) =>
  t('observe.perSecond', { value: bytesText(bytesPerSecond, locale()) });

export function timeWithMilliseconds(value: string): string {
  return new Date(value).toLocaleTimeString(locale(), {
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    fractionalSecondDigits: 3,
    hour12: false
  });
}

export function sameDay(value: string, now: number): boolean {
  return new Date(value).toDateString() === new Date(now).toDateString();
}

export function shortDate(value: string): string {
  return new Date(value).toLocaleDateString(locale(), { day: '2-digit', month: '2-digit' });
}

export function clockTime(value: string | number, seconds = true): string {
  return new Date(value).toLocaleTimeString(locale(), {
    hour: '2-digit',
    minute: '2-digit',
    second: seconds ? '2-digit' : undefined,
    hour12: false
  });
}
