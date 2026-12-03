import { apiConfig } from '../config';
import { ApiError, clientErrorCodes } from '../errors';
import type { Transport } from './types';

export const httpTransport: Transport = async ({ method, path, body }) => {
  let response: Response;
  try {
    response = await fetch(`${apiConfig.httpRoot}${apiConfig.httpPrefix}${path}`, {
      method,
      signal: AbortSignal.timeout(apiConfig.httpTimeoutMs),
      headers: body === undefined ? {} : { 'Content-Type': 'application/json' },
      body: body === undefined ? undefined : JSON.stringify(body)
    });
  } catch {
    throw new ApiError(clientErrorCodes.unreachable, '', 0);
  }

  const data: unknown = response.status === 204 ? null : await response.json().catch(() => null);
  return { status: response.status, body: data };
};
