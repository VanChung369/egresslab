export const clientErrorCodes = {
  desktopUnavailable: 'DESKTOP_CONTROLLER_UNAVAILABLE',
  desktopRequired: 'DESKTOP_RUNTIME_REQUIRED',
  unreachable: 'CONTROLLER_UNREACHABLE',
  invalidResponse: 'INVALID_RESPONSE',
  unknown: 'UNKNOWN_ERROR'
} as const;

export class ApiError extends Error {
  constructor(
    public readonly code: string,
    message: string,
    public readonly status: number,
    public readonly detail?: string
  ) {
    super(message);
    this.name = 'ApiError';
  }
}

function field(value: unknown, key: string): unknown {
  return typeof value === 'object' && value !== null
    ? (value as Record<string, unknown>)[key]
    : undefined;
}

export function errorFromResponse(status: number, body: unknown): ApiError {
  const error = field(body, 'error');
  const code = field(error, 'code');
  const message = field(error, 'message');
  return new ApiError(
    typeof code === 'string' ? code : clientErrorCodes.unknown,
    typeof message === 'string' ? message : '',
    status
  );
}

export function toApiError(error: unknown): ApiError {
  if (error instanceof ApiError) return error;
  return new ApiError(
    clientErrorCodes.unknown,
    error instanceof Error ? error.message : String(error),
    0
  );
}
