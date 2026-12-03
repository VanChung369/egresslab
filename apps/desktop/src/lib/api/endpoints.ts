export const endpoints = {
  health: '/health',
  runtimeConfig: '/runtime-config',
  runtimeStatus: '/runtime-status',
  profiles: '/profiles',
  profile: (id: string) => `/profiles/${encodeURIComponent(id)}`,
  managedTunnels: '/managed-tunnels',
  reservations: '/reservations',
  leaseStatus: '/lease-status',
  operations: '/operations',
  operation: (id: string) => `/operations/${encodeURIComponent(id)}`
} as const;

export function withQuery(path: string, query: Record<string, string | number>): string {
  const params = new URLSearchParams();
  for (const [key, value] of Object.entries(query)) params.append(key, String(value));
  return `${path}?${params}`;
}
