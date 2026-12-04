export type Decoder<T> = (value: unknown, path: string) => T;

export class DecodeError extends Error {
  constructor(
    public readonly path: string,
    public readonly expected: string
  ) {
    super(`${path}: expected ${expected}`);
    this.name = 'DecodeError';
  }
}

function fail(path: string, expected: string): never {
  throw new DecodeError(path, expected);
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

export const string: Decoder<string> = (value, path) =>
  typeof value === 'string' ? value : fail(path, 'string');

export const boolean: Decoder<boolean> = (value, path) =>
  typeof value === 'boolean' ? value : fail(path, 'boolean');

export const integer: Decoder<number> = (value, path) =>
  Number.isSafeInteger(value) ? (value as number) : fail(path, 'integer');

export const number: Decoder<number> = (value, path) =>
  typeof value === 'number' && Number.isFinite(value) ? value : fail(path, 'number');

export const timestamp: Decoder<string> = (value, path) =>
  typeof value === 'string' && !Number.isNaN(Date.parse(value)) ? value : fail(path, 'timestamp');

export const noContent: Decoder<null> = (value, path) =>
  value === null ? null : fail(path, 'no content');

export function oneOf<const T extends readonly string[]>(values: T): Decoder<T[number]> {
  return (value, path) =>
    values.includes(value as string) ? (value as T[number]) : fail(path, values.join(' | '));
}

export function optional<T>(decode: Decoder<T>): Decoder<T | undefined> {
  return (value, path) => (value === undefined ? undefined : decode(value, path));
}

export function nullable<T>(decode: Decoder<T>): Decoder<T | null> {
  return (value, path) => (value === null ? null : decode(value, path));
}

export function array<T>(decode: Decoder<T>): Decoder<T[]> {
  return (value, path) =>
    Array.isArray(value)
      ? value.map((item, index) => decode(item, `${path}[${index}]`))
      : fail(path, 'array');
}

export function record<T>(decode: Decoder<T>): Decoder<Record<string, T>> {
  return (value, path) => {
    if (!isRecord(value)) return fail(path, 'object');
    return Object.fromEntries(
      Object.entries(value).map(([key, item]) => [key, decode(item, `${path}.${key}`)])
    );
  };
}

export function object<T extends object>(shape: { [K in keyof T]-?: Decoder<T[K]> }): Decoder<T> {
  return (value, path) => {
    if (!isRecord(value)) return fail(path, 'object');
    const result: Record<string, unknown> = {};
    for (const key of Object.keys(shape) as (keyof T & string)[]) {
      const decoded = shape[key](
        Object.hasOwn(value, key) ? value[key] : undefined,
        `${path}.${key}`
      );
      if (decoded !== undefined) result[key] = decoded;
    }
    return result as T;
  };
}
