import { beforeEach, describe, expect, it, vi } from 'vitest';
import {
  array,
  boolean,
  DecodeError,
  integer,
  noContent,
  nullable,
  number,
  object,
  oneOf,
  optional,
  record,
  string,
  timestamp,
  type Decoder
} from './decode';
import { onConnection, type ConnectionEvent } from './connection';
import { ApiError, clientErrorCodes } from './errors';
import { request } from './request';
import { currentTransport } from './transport';

vi.mock('./transport', () => ({ currentTransport: vi.fn() }));

const pair = object<{ a: number; b?: string }>({ a: integer, b: optional(string) });

describe('decoders', () => {
  const accepted: [string, Decoder<unknown>, unknown, unknown?][] = [
    ['string', string, ''],
    ['boolean', boolean, false],
    ['integer', integer, -3],
    ['integer', integer, Number.MAX_SAFE_INTEGER],
    ['number', number, -0.25],
    ['timestamp', timestamp, '2026-12-05T10:00:00Z'],
    ['noContent', noContent, null],
    ['oneOf', oneOf(['a', 'b']), 'b'],
    ['optional', optional(string), undefined],
    ['nullable', nullable(string), null],
    ['array', array(integer), [1, 2]],
    ['record', record(boolean), { x: true }],
    ['object', pair, { a: 1, b: 'x' }],
    ['object, an optional field absent', pair, { a: 1 }],
    ['object, an unknown key dropped', pair, { a: 1, c: true }, { a: 1 }]
  ];

  it.each(accepted)('%s accepts %o', (_, decode, value, expected = value) => {
    expect(decode(value, '$')).toStrictEqual(expected);
  });

  const refused: [string, Decoder<unknown>, unknown, string, string][] = [
    ['string', string, 1, '$', 'string'],
    ['boolean', boolean, 0, '$', 'boolean'],
    ['integer', integer, 1.5, '$', 'integer'],
    ['integer', integer, 2 ** 53, '$', 'integer'],
    ['integer', integer, '1', '$', 'integer'],
    ['number', number, Number.NaN, '$', 'number'],
    ['number', number, Number.NEGATIVE_INFINITY, '$', 'number'],
    ['number', number, '1', '$', 'number'],
    ['timestamp', timestamp, 'soon', '$', 'timestamp'],
    ['timestamp', timestamp, 0, '$', 'timestamp'],
    ['noContent', noContent, {}, '$', 'no content'],
    ['noContent', noContent, undefined, '$', 'no content'],
    ['oneOf', oneOf(['a', 'b']), 'c', '$', 'a | b'],
    ['optional', optional(string), null, '$', 'string'],
    ['nullable', nullable(string), undefined, '$', 'string'],
    ['array', array(integer), { 0: 1 }, '$', 'array'],
    ['array item', array(integer), [1, 'two'], '$[1]', 'integer'],
    ['record', record(boolean), [], '$', 'object'],
    ['record value', record(boolean), { x: 1 }, '$.x', 'boolean'],
    ['object', pair, null, '$', 'object'],
    ['object', pair, [], '$', 'object'],
    ['object field', pair, { a: 1, b: 2 }, '$.b', 'string'],
    ['object, an inherited field not read', pair, Object.create({ a: 1 }), '$.a', 'integer'],
    ['nested', array(record(pair)), [{ k: { a: 1 } }, { k: { a: 'x' } }], '$[1].k.a', 'integer']
  ];

  it.each(refused)('%s refuses %o at %s', (_, decode, value, path, expected) => {
    const run = () => decode(value, '$');
    expect(run).toThrow(DecodeError);
    expect(run).toThrow(`${path}: expected ${expected}`);
  });
});

describe('request', () => {
  const send = vi.fn();
  const seen: ConnectionEvent[] = [];
  onConnection((event) => seen.push(event));

  beforeEach(() => {
    vi.mocked(currentTransport).mockReturnValue(send);
    send.mockReset();
    seen.length = 0;
  });

  const unreachable = new ApiError(clientErrorCodes.desktopUnavailable, '', 0);

  // [case, transport outcome, decoded value or the error's code/status/detail, reachable reported]
  const cases: [string, () => Promise<unknown>, unknown, boolean | undefined][] = [
    ['a 2xx reply decodes', async () => ({ status: 200, body: { a: 1 } }), { a: 1 }, true],
    [
      'a reply the decoder refuses names the path',
      async () => ({ status: 200, body: { a: 1, b: 2 } }),
      { code: clientErrorCodes.invalidResponse, status: 200, detail: '$.b: expected string' },
      true
    ],
    [
      'a controller error keeps its code',
      async () => ({ status: 409, body: { error: { code: 'OPERATION_ACTIVE', message: 'busy' } } }),
      { code: 'OPERATION_ACTIVE', status: 409, detail: undefined },
      true
    ],
    [
      'an error body without a code',
      async () => ({ status: 500, body: 'oops' }),
      { code: clientErrorCodes.unknown, status: 500, detail: undefined },
      true
    ],
    [
      'a reply without a status',
      async () => ({ body: {} }),
      { code: clientErrorCodes.invalidResponse, status: 0, detail: 'reply: expected status' },
      true
    ],
    [
      'an unreachable controller is reported',
      async () => Promise.reject(unreachable),
      { code: clientErrorCodes.desktopUnavailable, status: 0, detail: undefined },
      false
    ],
    [
      'any other transport failure is not',
      async () => Promise.reject(new Error('boom')),
      { code: clientErrorCodes.unknown, status: 0, detail: undefined },
      undefined
    ]
  ];

  it.each(cases)('%s', async (_, outcome, expected, reachable) => {
    send.mockImplementation(outcome);
    const result = await request('/x', pair).catch((error: unknown) => {
      expect(error).toBeInstanceOf(ApiError);
      const { code, status, detail } = error as ApiError;
      return { code, status, detail };
    });
    expect(result).toStrictEqual(expected);
    expect(seen.map((event) => event.reachable)).toEqual(
      reachable === undefined ? [] : [reachable]
    );
  });
});
