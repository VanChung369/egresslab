import { invoke, isTauri } from '@tauri-apps/api/core';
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

async function invokeNative<T>(command: string, args?: Record<string, unknown>): Promise<T> {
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
  invokeNative<WireGuardPreview | null>('prepare_wireguard_config', { source, stageRole });

export const discardWireGuardConfig = (stageRole?: RouteStageRole) =>
  invokeNative<void>('discard_wireguard_config', { stageRole });

export const stageNativeWireGuardConfig = (
  profileId: string,
  runtimeId: string,
  stageRole?: RouteStageRole
) => invokeNative<ApiResponse>('stage_wireguard_config', { profileId, runtimeId, stageRole });

export const expireCopiedSecret = (secret: string) =>
  invokeNative<void>('expire_copied_secret', { secret });
