import { isTauri } from '@tauri-apps/api/core';
import { getCurrentWindow } from '@tauri-apps/api/window';

// WebView2 leaves document.hidden false while the Tauri window is minimised, so the window's own
// state is read too, on each resize and focus change. Every failure there (no listener, a refused or
// unanswered read) counts as shown: a missed pause only costs reads.
const readWaitMs = 2_000;

let minimized = false;
let watching = false;
let reading = false;
let readAgain = false;
const windowListeners = new Set<() => void>();

export function pageHidden(): boolean {
  watchWindow();
  return document.hidden || minimized;
}

async function minimizedNow(): Promise<boolean> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  try {
    return await Promise.race([
      getCurrentWindow().isMinimized(),
      new Promise<boolean>((resolve) => (timer = setTimeout(() => resolve(false), readWaitMs)))
    ]);
  } catch {
    return false;
  } finally {
    clearTimeout(timer);
  }
}

// One read at a time; changes meanwhile (a drag) are folded into one more read after it.
async function readMinimized(): Promise<void> {
  if (reading) {
    readAgain = true;
    return;
  }
  reading = true;
  try {
    do {
      readAgain = false;
      const now = await minimizedNow();
      if (now !== minimized) {
        minimized = now;
        for (const listener of windowListeners) listener();
      }
    } while (readAgain);
  } finally {
    reading = false;
  }
}

// Windows sends a resize on minimise and on restore; focus is the backstop where a restore sends none.
// The first read waits for a listener, so that no change falls between the two.
function watchWindow(): void {
  if (watching) return;
  watching = true;
  if (!isTauri()) return;
  const reread = () => void readMinimized();
  let listening: Promise<unknown>[];
  try {
    const current = getCurrentWindow();
    listening = [current.onResized(reread), current.onFocusChanged(reread)];
  } catch {
    return;
  }
  void Promise.allSettled(listening).then((results) => {
    if (results.some((result) => result.status === 'fulfilled')) reread();
  });
}

// listener runs when the page is hidden or shown, by the document or by the window.
export function onVisibilityChange(listener: () => void): () => void {
  watchWindow();
  windowListeners.add(listener);
  document.addEventListener('visibilitychange', listener);
  return () => {
    windowListeners.delete(listener);
    document.removeEventListener('visibilitychange', listener);
  };
}
