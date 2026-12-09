import type { MessageKey } from '$lib/i18n/index.svelte';

const applePlatform = /^(Mac|iPhone|iPad|iPod)/;

const currentPlatform = () => (typeof navigator === 'undefined' ? '' : navigator.platform);

// Command on Apple platforms, Control elsewhere: the shortcut takes either.
export function commandShortcutKey(platform: string = currentPlatform()): MessageKey {
  return applePlatform.test(platform) ? 'app.commandShortcutMac' : 'app.commandShortcut';
}
