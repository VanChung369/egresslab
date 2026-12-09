export const clientErrorCodes = {
  desktopUnavailable: 'DESKTOP_CONTROLLER_UNAVAILABLE',
  desktopRequired: 'DESKTOP_RUNTIME_REQUIRED',
  unreachable: 'CONTROLLER_UNREACHABLE',
  invalidResponse: 'INVALID_RESPONSE',
  unknown: 'UNKNOWN_ERROR'
} as const;

// The controller's codes the app acts on, beyond showing them.
export const controllerErrorCodes = {
  endpointNotFound: 'ENDPOINT_NOT_FOUND',
  operationActive: 'OPERATION_ACTIVE',
  operationNotFound: 'OPERATION_NOT_FOUND',
  stageNotFound: 'STAGE_NOT_FOUND',
  stateUnsynced: 'STATE_UNSYNCED'
} as const;

// The desktop app's own refusals of a picked config file, before anything is sent.
export const configFileCodes: ReadonlySet<string> = new Set([
  'CONFIG_EMPTY',
  'CONFIG_TOO_LARGE',
  'CONFIG_UNREADABLE',
  'CONFIG_CLIPBOARD_UNAVAILABLE',
  'CONFIG_NOT_LOADED',
  'CONFIG_INVALID'
]);

const unreachableCodes: ReadonlySet<string> = new Set([
  clientErrorCodes.desktopUnavailable,
  clientErrorCodes.desktopRequired,
  clientErrorCodes.unreachable
]);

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

export function isUnreachable(error: ApiError): boolean {
  return unreachableCodes.has(error.code);
}
