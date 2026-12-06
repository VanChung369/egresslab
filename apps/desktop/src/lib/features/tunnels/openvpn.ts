import type { CheckRowStatus } from '$lib/components/patterns/CheckRow.svelte';

export type OpenVpnCheck = {
  status: CheckRowStatus;
  key: string;
  detailKey: string;
  detailParams?: Record<string, string>;
  tag?: 'ignored' | 'managed';
};

export type OpenVpnSummary = {
  filename: string;
  suggestedName: string;
  remote?: string;
  proto?: string;
  cipher?: string;
  auth?: string;
  hasInlineCa: boolean;
  hasInlineTls: boolean;
  hasAuthUserPass: boolean;
  hasRedirectGateway: boolean;
  hasScriptHook: boolean;
  dnsServer?: string;
  checks: OpenVpnCheck[];
  valid: boolean;
};

export function parseOpenVpnConfig(filename: string, content: string): OpenVpnSummary {
  const lines = content.split(/\r?\n/);
  let remote: string | undefined;
  let proto: string | undefined;
  let cipher: string | undefined;
  let auth: string | undefined;
  let hasInlineCa = false;
  let hasInlineTls = false;
  let hasAuthUserPass = false;
  let hasRedirectGateway = false;
  let hasScriptHook = false;
  let dnsServer: string | undefined;

  for (const raw of lines) {
    const line = raw.split(/[#;]/)[0].trim();
    if (!line) continue;
    const lower = line.toLowerCase();

    if (lower.startsWith('<ca>')) hasInlineCa = true;
    else if (
      lower.startsWith('<tls-crypt>') ||
      lower.startsWith('<tls-auth>') ||
      lower.startsWith('<tls-crypt-v2>')
    ) {
      hasInlineTls = true;
    } else if (lower.startsWith('remote ')) {
      if (!remote) remote = line.slice(7).trim();
    } else if (lower.startsWith('proto ')) {
      proto = line.slice(6).trim().toUpperCase();
    } else if (lower.startsWith('data-ciphers ') || lower.startsWith('cipher ')) {
      cipher = line.replace(/^(data-ciphers|cipher)\s+/i, '').trim();
    } else if (lower.startsWith('auth ')) {
      auth = line.slice(5).trim();
    } else if (lower === 'auth-user-pass' || lower.startsWith('auth-user-pass ')) {
      hasAuthUserPass = true;
    } else if (lower.startsWith('redirect-gateway')) {
      hasRedirectGateway = true;
    } else if (
      lower.startsWith('script-security') ||
      lower.startsWith('up ') ||
      lower.startsWith('down ')
    ) {
      hasScriptHook = true;
    } else if (lower.startsWith('dhcp-option')) {
      const m = /dhcp-option\s+DNS\s+([0-9a-fA-F.:]+)/i.exec(line);
      if (m) dnsServer = m[1];
    }
  }

  const checks: OpenVpnCheck[] = [
    remote
      ? {
          status: 'pass',
          key: 'remote',
          detailKey: 'tunnels.ovpn.check.remoteOk',
          detailParams: { value: proto ? `${remote} (${proto})` : remote }
        }
      : { status: 'fail', key: 'remote', detailKey: 'tunnels.ovpn.check.remoteMissing' },
    cipher
      ? {
          status: 'pass',
          key: 'cipher',
          detailKey: 'tunnels.ovpn.check.value',
          detailParams: { value: cipher }
        }
      : { status: 'warn', key: 'cipher', detailKey: 'tunnels.ovpn.check.cipherMissing' },
    {
      status: hasInlineCa ? 'pass' : 'warn',
      key: 'ca',
      detailKey: hasInlineCa ? 'tunnels.ovpn.check.caOk' : 'tunnels.ovpn.check.caMissing'
    }
  ];

  if (hasInlineTls) {
    checks.push({
      status: 'pass',
      key: 'tls-crypt',
      detailKey: 'tunnels.ovpn.check.tlsOk'
    });
  }
  if (hasRedirectGateway) {
    checks.push({
      status: 'warn',
      key: 'redirect-gateway',
      detailKey: 'tunnels.ovpn.check.redirectIgnored',
      tag: 'ignored'
    });
  }
  if (hasScriptHook) {
    checks.push({
      status: 'warn',
      key: 'script-security',
      detailKey: 'tunnels.ovpn.check.scriptIgnored',
      tag: 'ignored'
    });
  }
  if (dnsServer) {
    checks.push({
      status: 'warn',
      key: `dhcp-option DNS ${dnsServer}`,
      detailKey: 'tunnels.ovpn.check.dnsManaged',
      tag: 'managed'
    });
  }
  if (hasAuthUserPass) {
    checks.push({
      status: 'pass',
      key: 'auth-user-pass',
      detailKey: 'tunnels.ovpn.check.authRequired'
    });
  }

  const stem = filename
    .replace(/\.[^.]+$/, '')
    .replace(/[-_]+/g, ' ')
    .trim();

  return {
    filename,
    suggestedName: stem || filename,
    remote,
    proto,
    cipher,
    auth,
    hasInlineCa,
    hasInlineTls,
    hasAuthUserPass,
    hasRedirectGateway,
    hasScriptHook,
    dnsServer,
    checks,
    valid: Boolean(remote)
  };
}
