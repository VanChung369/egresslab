export const endpoints = {
  health: '/health',
  runtimeConfig: '/runtime-config',
  runtimeStatus: '/runtime-status',
  runtimeTargets: '/runtime-targets',
  profiles: '/profiles',
  profile: (id: string) => `/profiles/${encodeURIComponent(id)}`,
  routes: '/routes',
  proxyEndpoints: '/endpoints',
  proxyEndpoint: (id: string) => `/endpoints/${encodeURIComponent(id)}`,
  proxyEndpointCredentials: (id: string) => `/endpoints/${encodeURIComponent(id)}/credentials`,
  endpointStatus: '/endpoint-status',
  recoveryPolicies: '/recovery-policies',
  profileRecovery: (id: string) => `/profiles/${encodeURIComponent(id)}/recovery`,
  operations: '/operations',
  operation: (id: string) => `/operations/${encodeURIComponent(id)}`,
  dashboard: '/dashboard',
  topology: '/topology',
  metrics: '/metrics',
  metricsHistory: '/metrics/history',
  ipStatus: '/ip-status',
  events: '/events',
  diagnostics: '/diagnostics',
  shellSnapshot: '/shell-snapshot'
} as const;

export function withQuery(path: string, query: Record<string, string | number>): string {
  const params = new URLSearchParams();
  for (const [key, value] of Object.entries(query)) params.append(key, String(value));
  return `${path}?${params}`;
}
