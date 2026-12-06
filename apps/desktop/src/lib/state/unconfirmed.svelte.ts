import { controllerErrorCodes, toApiError } from '$lib/api/errors';

// A configuration change the controller answered STATE_UNSYNCED for is in force but not confirmed on
// disk: a crash could undo it. The warning stays until dismissed; such a change is never retried.
export const unconfirmed = $state({ shown: false });

export function dismissUnconfirmed(): void {
  unconfirmed.shown = false;
}

// settle sends change once, then refreshes. An unconfirmed change counts as made: the warning is
// recorded first, and a failed refresh after it does not turn the change into a failure.
export async function settle<T>(
  change: () => Promise<T>,
  refresh: () => Promise<void>
): Promise<T | undefined> {
  let result: T;
  try {
    result = await change();
  } catch (error) {
    if (toApiError(error).code !== controllerErrorCodes.stateUnsynced) throw error;
    unconfirmed.shown = true;
    await refresh().catch(() => undefined);
    return undefined;
  }
  await refresh();
  return result;
}
