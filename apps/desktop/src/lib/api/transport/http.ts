import { apiConfig } from '../config';
import { ApiError, clientErrorCodes } from '../errors';
import type { Transport } from './types';

export const httpTransport: Transport = async ({ method, path, body }) => {
  const headers = new Headers();
  if (body !== undefined) headers.set('Content-Type', 'application/json');
  if (import.meta.env.DEV && import.meta.env.VITE_EGRESSLAB_CONTROL_TOKEN) {
    headers.set('Authorization', `Bearer ${import.meta.env.VITE_EGRESSLAB_CONTROL_TOKEN}`);
  }
  let response: Response;
  try {
    response = await fetch(`${apiConfig.httpRoot}${apiConfig.httpPrefix}${path}`, {
      method,
      signal: AbortSignal.timeout(apiConfig.httpTimeoutMs),
      headers,
      body: body === undefined ? undefined : JSON.stringify(body)
    });
  } catch {
    throw new ApiError(clientErrorCodes.unreachable, '', 0);
  }

  const data: unknown = response.status === 204 ? null : await response.json().catch(() => null);
  return { status: response.status, body: data };
};
