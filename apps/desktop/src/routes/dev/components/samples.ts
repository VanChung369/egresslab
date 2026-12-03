export const sample = {
  title: 'Component gallery',
  description:
    'Every component built from design/DesignSystem.html, with sample data. Dev builds only.',
  sections: {
    color: 'Color',
    typography: 'Typography',
    spacing: 'Spacing & shape',
    icons: 'Icons',
    buttons: 'Buttons',
    inputs: 'Inputs & selection',
    status: 'Status',
    feedback: 'Banners, toasts & states',
    data: 'Cards, tables & tabs',
    overlays: 'Menus, tooltips, modals & drawers',
    navigation: 'Navigation',
    patterns: 'Network patterns & charts'
  },
  color: {
    description:
      'Values are dark / light, read from tokens.css. Swatches show the active theme; switch it with the theme button in the top bar. Text and status colors show their contrast on the color behind them.',
    contrast: 'Contrast',
    groups: {
      surface: 'Surfaces, borders & overlays',
      text: 'Text',
      status: 'Accent & status',
      chart: 'Data series'
    }
  },
  spacing: {
    scale: 'Spacing scale',
    steps: [
      { token: '--space-xs', use: 'icon gaps, tag padding' },
      { token: '--space-sm', use: 'control gaps, row rhythm' },
      { token: '--space-md', use: 'toolbar gaps, field spacing' },
      { token: '--space-lg', use: 'card padding, grid gaps' },
      { token: '--space-xl', use: 'section spacing' },
      { token: '--space-2xl', use: 'page-level separation' }
    ],
    radius: 'Radius',
    radii: [
      { token: '--radius-tag', use: 'tag' },
      { token: '--radius-control', use: 'control' },
      { token: '--radius-node', use: 'node' },
      { token: '--radius-card', use: 'card' },
      { token: '--radius-pill', use: 'pill · exit IP' }
    ],
    layout: 'Layout',
    layouts: [
      { token: '--layout-sidebar-width', use: 'Sidebar · narrower under 1240 px' },
      { token: '--layout-topbar-height', use: 'Top bar' },
      { token: '--layout-table-row-height', use: 'Table row' },
      { token: '--layout-table-row-height-compact', use: 'Compact table row' },
      { token: '--layout-drawer-width', use: 'Inspector drawer · non-modal' }
    ],
    elevation: 'Elevation',
    elevationNote:
      '1 px borders by default; a shadow only on floating layers: menus, drawers, modals and toasts.',
    flat: 'Card · 1 px border',
    floating: 'Floating layer · shadow'
  },
  brand:
    'Logo: one source fanning out to three distinct exits. Master file src/lib/assets/brand/egresslab-logo.svg; yarn brand:icons regenerates the favicon and the app icons.',
  typography: {
    fonts:
      'Inter for English, Be Vietnam Pro for Vietnamese, the system monospace font for technical values. Font now:',
    scale: 'Type scale',
    roles: [
      { variant: 'page-title', sample: 'Page title' },
      { variant: 'section-title', sample: 'Section title' },
      { variant: 'card-title', sample: 'Card title' },
      { variant: 'body', sample: 'Body · routes are verified before use' },
      { variant: 'default', sample: 'Table and UI text' },
      { variant: 'label', sample: 'Label' },
      { variant: 'caption', sample: 'Caption and helper text' },
      { variant: 'overline', sample: 'Overline' },
      { variant: 'metric', sample: '6.9 MB/s' },
      { variant: 'code', sample: '198.51.100.24 · 127.0.0.1:1080 · wg-use1' },
      { variant: 'code-small', sample: 'rp-tokyo · ns-tokyo · table 105' }
    ],
    tones: 'Tones',
    toneSamples: [
      { tone: 'default', sample: 'Default' },
      { tone: 'secondary', sample: 'Secondary' },
      { tone: 'muted', sample: 'Muted' },
      { tone: 'success', sample: 'Verified' },
      { tone: 'warning', sample: 'Degraded' },
      { tone: 'critical', sample: 'Blocked' },
      { tone: 'info', sample: 'Informational' },
      { tone: 'accent', sample: 'Accent' }
    ],
    truncate: 'Truncate',
    truncateSample:
      'US Research Proxy through Frankfurt Web on Germany Frankfurt, a name too long for its column',
    vietnamese: 'Vietnamese diacritics',
    vietnameseSample: 'Định tuyến đã được xác minh trước khi dùng · Ứng dụng · Tiếng Việt'
  },
  buttons: {
    create: 'Create proxy',
    verify: 'Re-verify',
    ghost: 'Ghost',
    delete: 'Delete',
    disabled: 'Activate endpoint',
    large: 'Large 38',
    medium: 'Default 32',
    small: 'Small 28',
    tiny: 'XS 24',
    more: 'More',
    busy: 'Verifying',
    link: 'Text link'
  },
  inputs: {
    name: 'Endpoint name',
    namePlaceholder: 'US Research Proxy',
    port: 'Port',
    portError: 'Port 1080 is used by US Research Proxy.',
    portHint: 'Listeners bind to 127.0.0.1 only.',
    search: 'Search endpoints, IPs…',
    location: 'Location',
    locations: [
      { value: 'all', label: 'All locations' },
      { value: 'jp', label: 'Japan' },
      { value: 'us', label: 'United States' }
    ],
    config: 'Config',
    configValue: '[Peer]\nEndpoint = 203.0.113.150:51820',
    enforced: 'Enforced',
    killSwitch: 'Kill-switch',
    redact: 'Redact secrets in exports',
    range: 'Range',
    protocol: 'Protocol',
    ranges: [
      { value: 'live', label: 'Live' },
      { value: '1h', label: '1 hour' },
      { value: '24h', label: '24 hours' }
    ],
    errors: 'Errors',
    warnings: 'Warnings',
    socks: { title: 'SOCKS5', description: 'TCP CONNECT; hostnames resolved in the tunnel.' },
    http: { title: 'HTTP CONNECT', description: 'For HTTP-only clients. TLS stays end to end.' }
  },
  status: {
    active: 'Active',
    connecting: 'Connecting',
    degraded: 'Degraded',
    blocked: 'Blocked',
    unverified: 'Unverified',
    stopped: 'Stopped',
    info: 'Informational',
    tagSocks: 'SOCKS5',
    tagHttp: 'HTTP CONNECT',
    flagJapan: 'Japan',
    flagUs: 'United States',
    kbd: 'Ctrl K',
    live: 'Live dot (always with text)',
    copyValue: 'socks5://127.0.0.1:1080'
  },
  feedback: {
    collisionTitle: 'Egress IP collision',
    collisionBody: 'rp-us-qa resolves to 198.51.100.24, leased by rp-us-research. No override.',
    rotate: 'Rotate server',
    rebind: 'Rebind profile',
    dnsTitle: 'DNS verification failing',
    dnsBody: 'Resolver 10.64.0.1 times out. Host fallback blocked — nothing leaks.',
    sharedTitle: 'Shared exit',
    sharedBody:
      'Two endpoints share one exit IP. They are separate listeners, not separate identities.',
    verifiedTitle: 'Route verified',
    verifiedBody: '203.0.113.58 confirmed unique by 3 of 3 sources.',
    showSuccess: 'Show success toast',
    showError: 'Show error toast',
    toastOkTitle: 'Route verified',
    toastOkBody: '203.0.113.58 confirmed unique by 3/3 sources',
    toastCritTitle: 'Activation unavailable',
    toastCritBody: 'Egress uniqueness failed: 198.51.100.24 is leased by rp-us-research',
    emptyTitle: 'No proxy endpoints yet',
    emptyBody: 'An endpoint only forwards once its route passes verification.',
    emptyAction: 'Create proxy endpoint',
    progress: 'Verifying exit IP'
  },
  data: {
    cardTitle: 'Proxy endpoints',
    tiles: [
      { label: 'Active proxy endpoints', value: '4', unit: '/ 8' },
      { label: 'Download', value: '6.9', unit: 'MB/s' },
      { label: 'Verified exits', value: '3', unit: '/ 3' }
    ],
    keyValues: [
      { label: 'Profile', value: 'rp-tokyo · ns-tokyo', mono: true },
      { label: 'Exit IP', value: '203.0.113.58', mono: true },
      { label: 'Secret', value: 'Keychain · never displayed' }
    ],
    columns: {
      endpoint: 'Endpoint',
      listen: 'Listen',
      exit: 'Exit IP',
      status: 'Status',
      traffic: 'Traffic'
    },
    rows: [
      {
        id: 'px-01',
        name: 'US Research Proxy',
        protocol: 'SOCKS5',
        listen: '127.0.0.1:1080',
        exit: '198.51.100.24',
        traffic: '3.6 MB/s',
        ok: true
      },
      {
        id: 'px-03',
        name: 'Tokyo Test Proxy',
        protocol: 'SOCKS5',
        listen: '127.0.0.1:1081',
        exit: '203.0.113.58',
        traffic: '1.7 MB/s',
        ok: true
      },
      {
        id: 'px-07',
        name: 'US QA Proxy',
        protocol: 'SOCKS5',
        listen: '127.0.0.1:1083',
        exit: '198.51.100.24',
        traffic: '0 B/s',
        ok: false
      }
    ],
    selected: '1 selected',
    start: 'Start',
    stop: 'Stop',
    tabsLabel: 'Group by',
    tabs: [
      { value: 'proxy', label: 'By proxy', count: 8 },
      { value: 'tunnel', label: 'By tunnel', count: 6 },
      { value: 'profile', label: 'By routing profile', count: 5 }
    ],
    code: '[Interface]\nAddress = 10.64.0.2/32\n\n[Peer]\nEndpoint = 203.0.113.150:51820'
  },
  overlays: {
    menu: 'Endpoint actions',
    open: 'Open inspector',
    copy: 'Copy endpoint address',
    verify: 'Re-verify route',
    newProxy: 'New proxy endpoint',
    newShortcut: 'Alt N',
    offline: 'Start (offline)',
    remove: 'Delete endpoint…',
    tooltip: 'Copy address',
    openModal: 'Open modal',
    modalTitle: 'Delete Bench Proxy?',
    modalBody:
      'The listener on 127.0.0.1:9050 stops and its credentials leave the keychain. Routing profile rp-singapore is unaffected.',
    cancel: 'Cancel',
    confirm: 'Delete endpoint',
    openDrawer: 'Open drawer',
    drawerTitle: 'Tokyo Test Proxy',
    drawerSubtitle: 'socks5://127.0.0.1:1081',
    popover: 'Filters',
    popoverBody: 'Popover content: any small form or detail.'
  },
  navigation: {
    group: 'Network Lab',
    overview: 'Overview',
    proxies: 'Proxy Endpoints',
    tunnels: 'VPN Tunnels',
    crumbs: [{ label: 'Network Lab' }, { label: 'Proxy Endpoints' }, { label: 'US QA Proxy' }],
    degraded: 'Degraded · 5 issues',
    healthy: 'All routes verified'
  },
  patterns: {
    lifecycleLabel: 'Tunnel lifecycle',
    lifecycle: [
      { label: 'Configured', state: 'done' },
      { label: 'Handshake', state: 'done' },
      { label: 'Tunnel up', state: 'done' },
      { label: 'Exit verified', state: 'current' },
      { label: 'Routes enabled', state: 'pending' }
    ],
    guarantees: [
      {
        label: 'Isolation',
        value: 'ns-us-qa',
        detail: 'table 105',
        tone: 'success',
        icon: 'layers'
      },
      { label: 'Tunnel', value: 'Connected', detail: '88 ms', tone: 'success' },
      {
        label: 'Egress IP',
        value: 'Collision',
        detail: 'leased elsewhere',
        tone: 'critical',
        icon: 'ban'
      },
      {
        label: 'Enforcement',
        value: 'Route blocked',
        detail: 'policy block',
        tone: 'critical',
        icon: 'shield-x'
      }
    ],
    pathLabel: 'Routing path',
    path: [
      {
        icon: 'plug',
        label: 'Proxy endpoint',
        value: 'socks5://127.0.0.1:1080',
        mono: true,
        link: 'success',
        status: { tone: 'success', label: 'Active' }
      },
      {
        icon: 'route',
        label: 'Routing profile',
        value: 'Frankfurt Web',
        link: 'critical',
        status: { tone: 'critical', label: 'Kill-switch engaged', icon: 'zap' }
      },
      {
        icon: 'shield-check',
        label: 'VPN tunnel',
        value: 'Germany Frankfurt',
        link: 'critical',
        status: { tone: 'critical', label: 'Disconnected', icon: 'unplug' }
      }
    ],
    strip: 'Active proxy endpoints',
    stages: 'Stage 4 of 5 · Exit verified',
    share: 'Share of traffic',
    sparkline: 'Download, last 60 s',
    legend: [
      { label: 'Download', series: 'download', value: '3.4 MB/s' },
      { label: 'Upload', series: 'upload', value: '410 KB/s' }
    ]
  }
} as const;
