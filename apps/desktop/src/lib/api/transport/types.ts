export const httpMethod = {
  get: 'GET',
  post: 'POST',
  patch: 'PATCH',
  put: 'PUT',
  delete: 'DELETE'
} as const;

export type HttpMethod = (typeof httpMethod)[keyof typeof httpMethod];

export type ApiRequest = { method: HttpMethod; path: string; body?: unknown };

export type ApiResponse = { status: number; body: unknown };

export type Transport = (request: ApiRequest) => Promise<ApiResponse>;
