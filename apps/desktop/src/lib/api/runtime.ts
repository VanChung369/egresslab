import type { RuntimeProvider } from '$lib/types/runtime';
import { api } from './client';

export type TrustedRuntime = {
  id: string;
  provider: RuntimeProvider;
  target?: string;
  public_key_sha256: string;
  trusted_at: string;
};

export type RuntimeBinding = {
  profile_id: string;
  runtime_id: string;
  namespace?: string;
  helper_epoch?: string;
  updated_at: string;
};

export type RuntimeConfig = {
  runtimes: TrustedRuntime[];
  bindings: RuntimeBinding[];
};

export type Health = {
  status: string;
  version: string;
  platform: string;
  uptime_seconds: number;
  mode: string;
  capabilities: Record<string, boolean>;
};

export const getRuntimeConfig = () => api<RuntimeConfig>('/runtime-config');
export const getHealth = () => api<Health>('/health');
