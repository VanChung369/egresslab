import { isTauri } from '@tauri-apps/api/core';
import { ApiError, clientErrorCodes } from '../errors';
import { desktopTransport } from './desktop';
import { httpTransport } from './http';
import type { Transport } from './types';

export function currentTransport(): Transport {
  if (isTauri()) return desktopTransport;
  if (import.meta.env.DEV) return httpTransport;
  throw new ApiError(clientErrorCodes.desktopRequired, '', 0);
}
