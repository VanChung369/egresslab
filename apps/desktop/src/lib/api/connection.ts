import type { ApiError } from './errors';

export type ConnectionEvent = { reachable: true } | { reachable: false; error: ApiError };

type Listener = (event: ConnectionEvent) => void;

const listeners = new Set<Listener>();

export function onConnection(listener: Listener): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

export function reportConnection(event: ConnectionEvent): void {
  for (const listener of listeners) listener(event);
}
