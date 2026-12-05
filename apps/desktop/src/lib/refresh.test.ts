import { describe, expect, it } from 'vitest';
import { createRefreshGate, createSerialRefresh } from './refresh';

// A read that stays open until the test ends it, one at a time, in the order they started.
function controlledReads() {
  const pending: (() => void)[] = [];
  let started = 0;
  const read = () =>
    new Promise<void>((resolve) => {
      started += 1;
      pending.push(resolve);
    });
  const settle = async () => {
    pending.shift()?.();
    await new Promise((resolve) => setTimeout(resolve));
  };
  return { read, settle, started: () => started, open: () => pending.length };
}

describe('createSerialRefresh', () => {
  // [case, refreshes asked while the first read runs (true: quiet), reads in all]
  const cases: [string, boolean[], number][] = [
    ['nothing asked meanwhile', [], 1],
    ['a quiet poll meanwhile is dropped', [true, true], 1],
    ['a refresh meanwhile runs once after it', [false], 2],
    ['several refreshes meanwhile run once after it', [false, true, false, false], 2]
  ];

  it.each(cases)('%s', async (_, meanwhile, reads) => {
    const reader = controlledReads();
    const refresh = createSerialRefresh(reader.read);

    const first = refresh();
    const asked = meanwhile.map((quiet) => refresh(quiet));
    expect(reader.open()).toBe(1);
    await Promise.all(asked);

    while (reader.open() > 0) {
      expect(reader.open()).toBe(1);
      await reader.settle();
    }
    await first;
    expect(reader.started()).toBe(reads);

    // Idle again: the next refresh starts its own read.
    const next = refresh(true);
    expect(reader.started()).toBe(reads + 1);
    await reader.settle();
    await next;
  });

  it('a failed read frees the refresh and reaches its caller', async () => {
    let calls = 0;
    const refresh = createSerialRefresh(async () => {
      calls += 1;
      if (calls === 1) throw new Error('read failed');
    });
    await expect(refresh()).rejects.toThrow('read failed');
    await refresh(true);
    expect(calls).toBe(2);
  });
});

describe('createRefreshGate', () => {
  it('drops a quiet start while one runs, and only the latest ticket applies', () => {
    const gate = createRefreshGate();
    const first = gate.start(true);
    expect(first).toBeDefined();
    expect(gate.start(true)).toBeUndefined();

    const second = gate.start(false);
    expect(second).toBeDefined();
    expect(gate.isLatest(first as number)).toBe(false);
    expect(gate.isLatest(second as number)).toBe(true);

    gate.finish();
    expect(gate.start(true)).toBeUndefined();
    gate.finish();
    const third = gate.start(true);
    expect(third).toBeDefined();
    expect(gate.isLatest(second as number)).toBe(false);
  });
});
