// Building an Intl formatter is most of what a toLocale*String call costs, and a screen formats
// hundreds of values on each poll or clock tick: one formatter per locale and options, kept.
const formatters = new Map<string, Intl.DateTimeFormat | Intl.NumberFormat>();

function formatter<T extends Intl.DateTimeFormat | Intl.NumberFormat>(
  key: string,
  make: () => T
): T {
  let found = formatters.get(key) as T | undefined;
  if (!found) {
    found = make();
    formatters.set(key, found);
  }
  return found;
}

// A date formatter keeps the system time zone it was built in, and toLocale*String follows a zone
// changed while the app runs: the zone is part of the key, read again at most once a second.
let zone = '';
let zoneReadAt = Number.NaN;

function systemZone(): string {
  const now = Date.now();
  if (!(Math.abs(now - zoneReadAt) < 1000)) {
    zone = new Intl.DateTimeFormat().resolvedOptions().timeZone;
    zoneReadAt = now;
  }
  return zone;
}

export function formatDate(
  value: string | number,
  locale: string,
  options: Intl.DateTimeFormatOptions
): string {
  const date = new Date(value);
  // A formatter throws on an invalid date where toLocale*String gave "Invalid Date": keep the text.
  if (Number.isNaN(date.getTime())) return String(date);
  const key = `date|${locale}|${systemZone()}|${JSON.stringify(options)}`;
  return formatter(key, () => new Intl.DateTimeFormat(locale, options)).format(date);
}

export function formatNumber(
  value: number,
  locale: string,
  options: Intl.NumberFormatOptions
): string {
  const key = `number|${locale}|${JSON.stringify(options)}`;
  return formatter(key, () => new Intl.NumberFormat(locale, options)).format(value);
}
