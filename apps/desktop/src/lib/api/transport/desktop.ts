import { invoke } from '@tauri-apps/api/core';
import { apiConfig } from '../config';
import { ApiError, clientErrorCodes } from '../errors';
import type { ApiResponse, Transport } from './types';

export const desktopTransport: Transport = async ({ method, path, body }) => {
  try {
    return await invoke<ApiResponse>(apiConfig.desktopCommand, {
      request: { method, path, body: body ?? null }
    });
  } catch (error) {
    throw new ApiError(
      clientErrorCodes.desktopUnavailable,
      '',
      0,
      typeof error === 'string' ? error : undefined
    );
  }
};
