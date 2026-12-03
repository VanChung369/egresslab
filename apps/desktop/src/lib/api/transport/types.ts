export type HttpMethod = 'GET' | 'POST' | 'PATCH' | 'DELETE';

export type ApiRequest = { method: HttpMethod; path: string; body?: unknown };

export type ApiResponse = { status: number; body: unknown };

export type Transport = (request: ApiRequest) => Promise<ApiResponse>;
