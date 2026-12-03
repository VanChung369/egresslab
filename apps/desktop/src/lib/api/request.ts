import { errorFromResponse } from './errors';
import { currentTransport } from './transport';
import type { HttpMethod } from './transport/types';

export type RequestOptions = { method?: HttpMethod; body?: unknown };

export async function request<T>(path: string, options: RequestOptions = {}): Promise<T> {
  const response = await currentTransport()({
    method: options.method ?? 'GET',
    path,
    body: options.body
  });
  if (response.status < 200 || response.status >= 300)
    throw errorFromResponse(response.status, response.body);
  return response.body as T;
}
