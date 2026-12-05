import { reportConnection } from './connection';
import { DecodeError, type Decoder } from './decode';
import { ApiError, clientErrorCodes, errorFromResponse, isUnreachable, toApiError } from './errors';
import { currentTransport } from './transport';
import { httpMethod, type ApiResponse, type HttpMethod } from './transport/types';

export type RequestOptions = { method?: HttpMethod; body?: unknown };

function isResponse(value: unknown): value is ApiResponse {
  return (
    typeof value === 'object' &&
    value !== null &&
    Number.isInteger((value as { status?: unknown }).status)
  );
}

async function receive(send: () => Promise<unknown>): Promise<unknown> {
  let response: unknown;
  try {
    response = await send();
  } catch (error) {
    const failure = toApiError(error);
    if (isUnreachable(failure)) reportConnection({ reachable: false, error: failure });
    throw failure;
  }
  if (response !== null) reportConnection({ reachable: true });
  return response;
}

// Reads a reply as request does: a value, or the ApiError the reply carries.
export function settle<T>(response: unknown, decode: Decoder<T>): T {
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

export async function request<T>(
  path: string,
  decode: Decoder<T>,
  options: RequestOptions = {}
): Promise<T> {
  const response = await receive(() =>
    currentTransport()({ method: options.method ?? httpMethod.get, path, body: options.body })
  );
  return settle(response, decode);
}

// For a native command that may end without asking the controller anything: null then.
export async function requestOptional<T>(
  send: () => Promise<ApiResponse | null>,
  decode: Decoder<T>
): Promise<T | null> {
  const response = await receive(send);
  return response === null ? null : settle(response, decode);
}
