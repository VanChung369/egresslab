import { describe, expect, it } from 'vitest';
import { commandShortcutKey } from './platform';

describe('the command palette shortcut', () => {
  const cases: [string, string, string][] = [
    ['macOS', 'MacIntel', 'app.commandShortcutMac'],
    ['an iPad', 'iPad', 'app.commandShortcutMac'],
    ['Windows', 'Win32', 'app.commandShortcut'],
    ['Linux', 'Linux x86_64', 'app.commandShortcut'],
    ['unknown', '', 'app.commandShortcut']
  ];

  it.each(cases)('%s', (_, platform, key) => {
    expect(commandShortcutKey(platform)).toBe(key);
  });
});
