import type { RuntimeProvider } from './runtime';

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
