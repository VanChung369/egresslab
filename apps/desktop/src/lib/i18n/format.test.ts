import { afterEach, describe, expect, it, vi } from 'vitest';
import { formatDate, formatNumber } from './format';
import { locales } from './index.svelte';

// The cached formatters must read exactly as the toLocale*String calls they replace, in every locale.
describe('cached formatters', () => {
  const at = '2026-01-02T21:05:07.025Z';
  const clock = { hour: '2-digit', minute: '2-digit', hour12: false } as const;

  const dates: [string, Intl.DateTimeFormatOptions, (date: Date, locale: string) => string][] = [
    [
      'clock',
      { ...clock, second: '2-digit' },
      (d, l) => d.toLocaleTimeString(l, { ...clock, second: '2-digit' })
    ],
    [
      'clock without seconds',
      { ...clock, second: undefined },
      (d, l) => d.toLocaleTimeString(l, clock)
    ],
    [
      'milliseconds',
      { ...clock, second: '2-digit', fractionalSecondDigits: 3 },
      (d, l) => d.toLocaleTimeString(l, { ...clock, second: '2-digit', fractionalSecondDigits: 3 })
    ],
    [
      'short date',
      { day: '2-digit', month: '2-digit' },
      (d, l) => d.toLocaleDateString(l, { day: '2-digit', month: '2-digit' })
    ]
  ];

  const numbers: [number, number][] = [
    [0, 0],
    [1234.5678, 0],
    [1234.5678, 1],
    [0.05, 1],
    [99.95, 1]
  ];

  for (const { code } of locales) {
    it.each(dates)(`${code}: %s`, (_, options, legacy) => {
      expect(formatDate(at, code, options)).toBe(legacy(new Date(at), code));
      expect(formatDate(Date.parse(at), code, options)).toBe(legacy(new Date(at), code));
      expect(formatDate('', code, options)).toBe(legacy(new Date(''), code));
    });

    it.each(numbers)(`${code}: %d with %d digits`, (value, digits) => {
      const options = { maximumFractionDigits: digits };
      expect(formatNumber(value, code, options)).toBe(value.toLocaleString(code, options));
    });
  }
});

describe('a time zone changed while the app runs', () => {
  afterEach(() => {
    vi.unstubAllEnvs();
    vi.useRealTimers();
  });

  it('is followed within a second', () => {
    const at = '2026-01-02T21:05:07.025Z';
    const options = { hour: '2-digit', minute: '2-digit', hour12: false } as const;
    vi.useFakeTimers();
    vi.setSystemTime(0);
    expect(formatDate(at, 'en', options)).toBe('21:05');
    vi.stubEnv('TZ', 'Asia/Ho_Chi_Minh');
    vi.setSystemTime(1000);
    expect(formatDate(at, 'en', options)).toBe('04:05');
  });
});
