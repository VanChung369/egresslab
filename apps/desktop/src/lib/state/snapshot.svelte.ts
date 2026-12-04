import { toApiError, type ApiError } from '$lib/api/errors';
import { createSerialRefresh } from '$lib/refresh';

export type SnapshotState<T> = { view: T | null; error: ApiError | null; loaded: boolean };

// One route read whole on each refresh, never two reads of it at once: two screens may share it.
export function createSnapshot<T>(read: () => Promise<T>) {
  const state = $state<SnapshotState<T>>({ view: null, error: null, loaded: false });

  const refresh = createSerialRefresh(async () => {
    try {
      state.view = await read();
      state.error = null;
    } catch (error) {
      state.view = null;
      state.error = toApiError(error);
    } finally {
      state.loaded = true;
    }
  });

  return { state: state as Readonly<SnapshotState<T>>, refresh };
}
