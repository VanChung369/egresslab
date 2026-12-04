import type { RuntimeProvider } from './runtime';

export type RuntimeTarget = {
  name: string;
  running: boolean;
  helper: boolean;
};

export type RuntimeTargets = {
  provider?: RuntimeProvider;
  items: RuntimeTarget[];
  error_code?: string;
};
