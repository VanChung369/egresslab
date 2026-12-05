import { object, record, type Decoder } from '../decode';
import { endpoints } from '../endpoints';
import { request } from '../request';

// Each part is its route's own reply, {status, body}, read later as that route's.
const reply: Decoder<unknown> = (value) => value;
const decodeShellSnapshot = object<{ parts: Record<string, unknown> }>({ parts: record(reply) });

export const getShellSnapshot = async () =>
  (await request(endpoints.shellSnapshot, decodeShellSnapshot)).parts;
