import { reportConnection } from './connection';
import { DecodeError, type Decoder } from './decode';
import { ApiError, clientErrorCodes, errorFromResponse, toApiError } from './errors';
import { currentTransport } from './transport';
import type { ApiResponse, HttpMethod } from './transport/types';

export type RequestOptions = { method?: HttpMethod; body?: unknown };

function isResponse(value: unknown): value is ApiResponse {
  return (
    typeof value === 'object' &&
    value !== null &&
    Number.isInteger((value as { status?: unknown }).status)
  );
}

export async function request<T>(
  path: string,
  decode: Decoder<T>,
  options: RequestOptions = {}
): Promise<T> {
  let response: unknown;
  try {
    response = await currentTransport()({
      method: options.method ?? 'GET',
      path,
      body: options.body
    });
  } catch (error) {
    const failure = toApiError(error);
    reportConnection({ reachable: false, error: failure });
    throw failure;
  }
  reportConnection({ reachable: true });

  if (!isResponse(response))
    throw new ApiError(clientErrorCodes.invalidResponse, '', 0, 'reply: expected status');
  if (response.status < 200 || response.status >= 300)
    throw errorFromResponse(response.status, response.body);

  try {
    return decode(response.body, '$');
  } catch (error) {
    if (error instanceof DecodeError)
      throw new ApiError(clientErrorCodes.invalidResponse, '', response.status, error.message);
    throw error;
  }
}
