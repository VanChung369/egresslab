import type { Tone } from '../tone';

export type Toast = { id: number; tone: Tone; title: string; body?: string };

const maxToasts = 4;
const lifetimeMs = 5000;

let nextId = 0;
const timers = new Map<number, number>();

export const toasts = $state<Toast[]>([]);

export function showToast(toast: Omit<Toast, 'id'>): number {
  const id = ++nextId;
  toasts.push({ ...toast, id });
  while (toasts.length > maxToasts) dismissToast(toasts[0].id);
  timers.set(
    id,
    window.setTimeout(() => dismissToast(id), lifetimeMs)
  );
  return id;
}

export function dismissToast(id: number): void {
  window.clearTimeout(timers.get(id));
  timers.delete(id);
  const index = toasts.findIndex((toast) => toast.id === id);
  if (index >= 0) toasts.splice(index, 1);
}
