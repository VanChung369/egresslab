export const apiConfig = {
  desktopCommand: 'controller_request',
  importCommand: 'import_wireguard_config',
  httpRoot: (import.meta.env.VITE_EGRESSLAB_API_URL || 'http://127.0.0.1:8787').replace(/\/$/, ''),
  httpPrefix: '/api/v1',
  httpTimeoutMs: 15_000,
  pageSize: 200,
  healthIntervalMs: 10_000,
  refreshIntervalMs: 15_000,
  operationPollMs: 1_500,
  startupRefreshMs: 30_000,
  settleTimeoutMs: 150_000,
  routeStaleMs: 90_000,
  clockTickMs: 5_000,
  connectionCheckUrl: 'https://api4.ipify.org/'
} as const;
