import { invoke, isTauri } from '@tauri-apps/api/core';
import { apiConfig } from '../config';
import { ApiError, clientErrorCodes, configFileCodes } from '../errors';
import type { ApiResponse } from './types';
import type { RouteStageRole } from '$lib/types/profile';

// The app picks, reads and sends the file itself, so the config never reaches the webview. Null:
// the picker was cancelled.
export async function importConfigFile(
  profileId: string,
  runtimeId: string,
  stageRole?: RouteStageRole
): Promise<ApiResponse | null> {
  if (!isTauri()) throw new ApiError(clientErrorCodes.desktopRequired, '', 0);

  try {
    return await invoke<ApiResponse | null>(apiConfig.importCommand, {
      profileId,
      runtimeId,
      stageRole
    });
  } catch (error) {
    const detail = typeof error === 'string' ? error : undefined;
    if (detail && configFileCodes.has(detail)) throw new ApiError(detail, '', 0);
    throw new ApiError(clientErrorCodes.desktopUnavailable, '', 0, detail);
  }
}
