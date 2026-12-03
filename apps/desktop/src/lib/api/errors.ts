export const clientErrorCodes = {
  desktopUnavailable: 'DESKTOP_CONTROLLER_UNAVAILABLE',
  desktopRequired: 'DESKTOP_RUNTIME_REQUIRED',
  unreachable: 'CONTROLLER_UNREACHABLE',
  unknown: 'UNKNOWN_ERROR'
} as const;

type ErrorBody = { error?: { code?: string; message?: string } };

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

export function errorFromResponse(status: number, body: unknown): ApiError {
  const error = (body as ErrorBody | null)?.error;
  return new ApiError(error?.code ?? clientErrorCodes.unknown, error?.message ?? '', status);
}

export function toApiError(error: unknown): ApiError {
  if (error instanceof ApiError) return error;
  return new ApiError(
    clientErrorCodes.unknown,
    error instanceof Error ? error.message : String(error),
    0
  );
}
