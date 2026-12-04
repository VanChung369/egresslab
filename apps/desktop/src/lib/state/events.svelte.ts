import { apiConfig } from '$lib/api/config';
import { toApiError, type ApiError } from '$lib/api/errors';
import { getEvents } from '$lib/api/services/events';
import { createSerialRefresh } from '$lib/refresh';
import type { ControllerEvent } from '$lib/types/events';

type EventsState = {
  items: ControllerEvent[];
  bootId: string | null;
  lastId: number;
  truncated: boolean;
  error: ApiError | null;
  loaded: boolean;
};

const state = $state<EventsState>({
  items: [],
  bootId: null,
  lastId: 0,
  truncated: false,
  error: null,
  loaded: false
});

export function eventsState(): Readonly<EventsState> {
  return state;
}

export const eventSequence = (event: ControllerEvent) => Number(event.id);

// A new boot ID is a restarted controller: its sequence starts again, so what was kept is dropped
// along with the reply, which only holds the events past the old sequence, and all is read from 0.
export const refreshEvents = createSerialRefresh(async () => {
  try {
    let reply = await getEvents(state.lastId);
    if (state.bootId !== null && reply.boot_id !== state.bootId) {
      state.items = [];
      state.lastId = 0;
      state.truncated = false;
      reply = await getEvents(0);
    }

    state.bootId = reply.boot_id;
    if (reply.truncated) state.truncated = true;
    if (reply.items.length > 0) {
      const known = state.lastId;
      const fresh = reply.items.filter((event) => eventSequence(event) > known);
      const merged = [...state.items, ...fresh];
      state.items =
        merged.length > apiConfig.eventsKept ? merged.slice(-apiConfig.eventsKept) : merged;
    }
    state.lastId = Math.max(state.lastId, reply.last_id);
    state.error = null;
  } catch (error) {
    state.error = toApiError(error);
  } finally {
    state.loaded = true;
  }
});
