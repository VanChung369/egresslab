import { invoke, isTauri } from '@tauri-apps/api/core';
import { apiConfig } from '../config';
import { ApiError, clientErrorCodes, configFileCodes } from '../errors';
import type { ApiResponse } from './types';
import type { RouteStageRole } from '$lib/types/profile';

export type ConfigSource = 'clipboard' | 'file';
export type WireGuardPreview = {
  private_key_format_valid: boolean;
  endpoint: string | null;
  address: string | null;
  peer_public_key: string | null;
  allowed_ips: string | null;
  keepalive: number | null;
};

async function invokeImport<T>(command: string, args?: Record<string, unknown>): Promise<T> {
  if (!isTauri()) throw new ApiError(clientErrorCodes.desktopRequired, '', 0);
  try {
    return await invoke<T>(command, args);
  } catch (error) {
    const detail = typeof error === 'string' ? error : undefined;
    if (detail && configFileCodes.has(detail)) throw new ApiError(detail, '', 0);
    throw new ApiError(clientErrorCodes.desktopUnavailable, '', 0, detail);
  }
}

export const prepareWireGuardConfig = (source: ConfigSource, stageRole?: RouteStageRole) =>
  invokeImport<WireGuardPreview | null>('prepare_wireguard_config', { source, stageRole });

export const discardWireGuardConfig = (stageRole?: RouteStageRole) =>
  invokeImport<void>('discard_wireguard_config', { stageRole });

export const stageNativeWireGuardConfig = (
  profileId: string,
  runtimeId: string,
  stageRole?: RouteStageRole
) => invokeImport<ApiResponse>('stage_wireguard_config', { profileId, runtimeId, stageRole });

// The app picks, reads and sends the file itself, so the config never reaches the webview. Null:
// the picker was cancelled.
export async function importConfigFile(
  profileId: string,
  runtimeId: string,
  stageRole?: RouteStageRole
): Promise<ApiResponse | null> {
  return invokeImport<ApiResponse | null>(apiConfig.importCommand, {
    profileId,
    runtimeId,
    stageRole
  });
}
