import { invoke, isTauri } from '@tauri-apps/api/core';
import { ApiError } from './errors';

const ROOT = (import.meta.env.VITE_EGRESSLAB_API_URL || 'http://127.0.0.1:8787').replace(/\/$/, '');

type ErrorBody = { error?: { code?: string; message?: string } };

type DesktopResponse = { version: number; status: number; body: unknown };

export type RequestOptions = { method?: 'GET' | 'POST' | 'DELETE'; body?: unknown };

function failure(status: number, body: unknown): ApiError {
  const error = (body as ErrorBody | null)?.error;
  return new ApiError(
    error?.code ?? 'UNKNOWN_ERROR',
    error?.message ?? `Request failed (${status})`,
    status
  );
}

async function desktopRequest(path: string, method: string, body: unknown): Promise<unknown> {
  let response: DesktopResponse;
  try {
    response = await invoke<DesktopResponse>('controller_request', {
      request: { method, path, body: body ?? null }
    });
  } catch (error) {
    throw new ApiError(
      'DESKTOP_CONTROLLER_UNAVAILABLE',
      typeof error === 'string' ? error : 'Desktop controller unavailable',
      0
    );
  }

  if (response.status < 200 || response.status >= 300)
    throw failure(response.status, response.body);
  return response.body;
}

async function developmentRequest(path: string, method: string, body: unknown): Promise<unknown> {
  let response: Response;
  try {
    response = await fetch(`${ROOT}/api/v1${path}`, {
      method,
      signal: AbortSignal.timeout(15_000),
      headers: body === undefined ? {} : { 'Content-Type': 'application/json' },
      body: body === undefined ? undefined : JSON.stringify(body)
    });
  } catch {
    throw new ApiError(
      'CONTROLLER_UNREACHABLE',
      'Cannot connect to the local controller on 127.0.0.1:8787.',
      0
    );
  }

  if (response.status === 204) return undefined;
  const data: unknown = await response.json().catch(() => null);
  if (!response.ok) throw failure(response.status, data);
  return data;
}

export async function api<T>(path: string, options: RequestOptions = {}): Promise<T> {
  const method = options.method ?? 'GET';

  if (isTauri()) return (await desktopRequest(path, method, options.body)) as T;

  if (!import.meta.env.DEV) {
    throw new ApiError('DESKTOP_RUNTIME_REQUIRED', 'Desktop runtime is required', 0);
  }

  return (await developmentRequest(path, method, options.body)) as T;
}

let turn: Promise<unknown> = Promise.resolve();

export function inTurn<T>(run: () => Promise<T>): Promise<T> {
  const result = turn.then(run);
  turn = result.catch(() => undefined);
  return result;
}

export function listAll<T>(path: string): Promise<T[]> {
  return inTurn(async () => {
    const items: T[] = [];
    let offset = 0;

    for (;;) {
      const page = await api<{ items: T[]; next_offset?: number }>(
        `${path}?limit=200&offset=${offset}`
      );
      items.push(...page.items);

      if (page.next_offset === undefined || page.next_offset <= offset) return items;
      offset = page.next_offset;
    }
  });
}
