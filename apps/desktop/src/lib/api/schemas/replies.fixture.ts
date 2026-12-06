// One valid reply per route, holding every optional field at least once and no key the decoders
// drop, so that a decoded reply equals its input.
const at = '2026-12-05T10:00:00.000Z';
const later = '2026-12-05T10:00:01.000Z';

const sample = {
  sampled_at: at,
  active_connections: 2,
  accepted: 40,
  failures: 1,
  bytes_sent: 1_000,
  bytes_received: 9_000
};

const totals = {
  active_connections: 2,
  accepted: 40,
  failures: 1,
  bytes_sent: 1_000,
  bytes_received: 9_000,
  upload: 12.5,
  download: 250
};

const event = {
  id: '7',
  timestamp: at,
  level: 'warning',
  code: 'route.attention',
  profile_id: 'p1',
  runtime_id: 'rt1',
  endpoint_id: 'e1',
  operation_id: 'op1',
  reservation_id: 'res1',
  error_code: 'MONITOR_UNHEALTHY'
};

const operation = {
  id: 'op1',
  kind: 'check_connection',
  status: 'succeeded',
  profile_id: 'p1',
  runtime_id: 'rt1',
  stage_id: 'stage1',
  endpoint_id: 'e1',
  egress_ip: '203.0.113.10',
  step: 'request',
  error_code: 'STATE_UNCERTAIN',
  created_at: at,
  started_at: at,
  completed_at: later
};

const runtimeStatus = {
  observed_at: at,
  runtimes: [
    {
      id: 'rt1',
      provider: 'wsl',
      target: 'Ubuntu',
      status: 'online',
      helper_epoch: 'h1',
      config_import: true
    }
  ],
  error_code: 'RUNTIME_PROBE_FAILED'
};

const check = {
  at,
  kind: 'check_matched',
  profile_id: 'p1',
  runtime_id: 'rt1',
  reservation_id: 'res1',
  endpoint_id: 'e1',
  egress_ipv4: '203.0.113.10',
  error_code: 'CONNECTION_CHECK_FAILED'
};

const count = { total: 3, healthy: 2, problem: 1 };

export const replies = {
  health: {
    status: 'ok',
    version: '0.3.0',
    platform: 'windows',
    uptime_seconds: 7_200,
    mode: 'desktop',
    capabilities: { wsl: true, lima: false }
  },
  runtimeConfig: {
    runtimes: [
      { id: 'rt1', provider: 'wsl', target: 'Ubuntu', public_key_sha256: 'f0', trusted_at: at }
    ],
    bindings: [
      {
        profile_id: 'p1',
        runtime_id: 'rt1',
        namespace: 'egl-1',
        helper_epoch: 'h1',
        updated_at: at
      }
    ]
  },
  runtimeStatus,
  runtimeTargets: {
    provider: 'wsl',
    items: [{ name: 'Ubuntu', running: true, helper: false }],
    error_code: 'TARGETS_UNAVAILABLE'
  },
  profile: {
    id: 'p1',
    name: 'Office',
    status: 'active',
    unique_ip_required: true,
    kill_switch_required: false,
    tunnel_id: 't1',
    route: { topology: 'single_hop', transport: 'direct', provider_multi_hop: true },
    created_at: at
  },
  routes: {
    observed_at: at,
    tunnels: [
      {
        profile_id: 'p1',
        runtime_id: 'rt1',
        namespace: 'egl-1',
        lab_state: 'tunnel_configured',
        generation: 'g1',
        state: 'attention',
        error_code: 'MONITOR_UNHEALTHY',
        desired_topology: 'double_hop',
        observed_topology: 'single_hop'
      }
    ],
    reservations: [
      {
        id: 'res1',
        profile_id: 'p1',
        runtime_id: 'rt1',
        namespace: 'egl-1',
        generation: 'g1',
        egress_ipv4: '203.0.113.10',
        reserved_at: at
      }
    ],
    leases: [
      {
        profile_id: 'p1',
        reservation_id: 'res1',
        prepared: true,
        monitor_healthy: false,
        error_code: 'MONITOR_UNHEALTHY'
      }
    ],
    error_code: 'ROUTES_UNREAD'
  },
  proxyEndpoint: {
    id: 'e1',
    name: 'Browser',
    protocol: 'socks5',
    listen_host: '127.0.0.1',
    port: 1080,
    profile_id: 'p1',
    status: 'active',
    created_at: at
  },
  endpointStatus: {
    observed_at: at,
    items: [
      {
        endpoint_id: 'e1',
        name: 'Browser',
        profile_id: 'p1',
        protocol: 'socks5',
        listen_host: '127.0.0.1',
        port: 1080,
        state: 'ready',
        listener_id: 'l1',
        reservation_id: 'res1',
        started_at: at,
        error_code: 'ENDPOINT_NOT_FOUND',
        metrics: {
          active_connections: 2,
          accepted: 40,
          failures: 1,
          bytes_sent: 1_000,
          bytes_received: 9_000
        }
      }
    ],
    error_code: 'ENDPOINTS_UNREAD'
  },
  credentials: { username: 'u', password: 'secret' },
  operation,
  operations: { items: [operation] },
  recoveryPolicy: { profile_id: 'p1', enabled: true, same_ip: false, max_attempts: 3 },
  recoveryPolicies: {
    items: [{ profile_id: 'p1', enabled: true, same_ip: false, max_attempts: 3 }]
  },
  dashboard: {
    observed_at: at,
    runtimes_observed_at: at,
    sampled_at: at,
    error_code: 'ROUTES_UNREAD',
    runtimes: count,
    profiles: count,
    tunnels: count,
    endpoints: count,
    exit_ips: count,
    traffic: totals,
    incidents: [
      {
        level: 'error',
        code: 'endpoint.faulted',
        profile_id: 'p1',
        runtime_id: 'rt1',
        endpoint_id: 'e1',
        error_code: 'ENDPOINT_FAILED'
      }
    ],
    recent: [event]
  },
  topology: {
    observed_at: at,
    error_code: 'ROUTES_UNREAD',
    nodes: [
      {
        id: 'endpoint:e1',
        kind: 'endpoint',
        label: 'Browser',
        detail: 'socks5 127.0.0.1:1080',
        state: 'ready',
        health: 'ok',
        profile_id: 'p1',
        runtime_id: 'rt1',
        endpoint_id: 'e1',
        reservation_id: 'res1',
        error_code: 'ENDPOINT_NOT_FOUND'
      }
    ],
    edges: [{ from: 'endpoint:e1', to: 'profile:p1', health: 'warn' }]
  },
  metrics: {
    sampled_at: at,
    items: [
      {
        listener_id: 'l1',
        endpoint_id: 'e1',
        profile_id: 'p1',
        runtime_id: 'rt1',
        protocol: 'socks5',
        ...sample,
        rate: { upload: 12.5, download: 250, accepts: 0.5, failures: 0 }
      }
    ],
    totals
  },
  history: {
    range: 'day',
    window_s: 86_400,
    resolution_s: 900,
    sampled_at: at,
    omitted: 0,
    series: [
      {
        listener_id: 'l1',
        endpoint_id: 'e1',
        profile_id: 'p1',
        runtime_id: 'rt1',
        protocol: 'socks5',
        started_at: at,
        ended_at: later,
        samples: [sample]
      }
    ]
  },
  ipStatus: {
    observed_at: at,
    error_code: 'ROUTES_UNREAD',
    items: [
      {
        reservation_id: 'res1',
        profile_id: 'p1',
        runtime_id: 'rt1',
        namespace: 'egl-1',
        generation: 'g1',
        egress_ipv4: '203.0.113.10',
        reserved_at: at,
        probed_at: at,
        route_state: 'ready',
        lease_prepared: true,
        monitor_healthy: true,
        endpoint_ids: ['e1'],
        last_check: check
      }
    ],
    history: [check]
  },
  events: { boot_id: 'boot1', last_id: 7, truncated: false, items: [event] },
  diagnostics: {
    controller: {
      version: '0.3.0',
      go_version: 'go1.24',
      os: 'windows',
      arch: 'amd64',
      pid: 4242,
      started_at: at,
      helper_interface: 1
    },
    runtimes: runtimeStatus,
    routes: {
      observed_at: at,
      error_code: 'ROUTES_UNREAD',
      journal_error_code: 'JOURNAL_UNREADABLE',
      holds: 1,
      routes: [{ profile_id: 'p1', state: 'ready', error_code: 'MONITOR_UNHEALTHY' }]
    },
    operations: { available: true, active: false },
    endpoints: {
      starting: 0,
      serving: 1,
      stopping: 0,
      faulted: 0,
      profiles: 1,
      recovering: 0,
      supervisors: 1
    },
    collector: {
      last_sampled_at: at,
      rounds: 10,
      live_series: 1,
      ended_series: 0,
      interval_ms: 1_000
    },
    events: { boot_id: 'boot1', kept: 7, capacity: 1_000, dropped: 0, last_id: 7 },
    ip_history: 1
  }
};
