export const runtimeProvider = {
  lima: 'lima',
  wsl: 'wsl',
  native: 'native'
} as const;

export const runtimeProviders = Object.values(runtimeProvider);

export type RuntimeProvider = (typeof runtimeProviders)[number];
