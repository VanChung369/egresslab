import { describe, expect, it } from 'vitest';
import { parseOpenVpnConfig } from './openvpn';

describe('parseOpenVpnConfig', () => {
  it('extracts directives, inline certs, and ignored/managed options from a valid .ovpn file', () => {
    const sample = [
      'client',
      'dev tun',
      'proto udp',
      'remote 203.0.113.160 1194',
      'data-ciphers AES-256-GCM',
      'auth SHA256',
      'auth-user-pass',
      'redirect-gateway def1',
      'script-security 2',
      'dhcp-option DNS 10.9.0.1',
      '<ca>',
      '-----BEGIN CERTIFICATE-----',
      '</ca>',
      '<tls-crypt>',
      '-----BEGIN OpenVPN Static key V1-----',
      '</tls-crypt>'
    ].join('\n');

    const parsed = parseOpenVpnConfig('amsterdam-udp.ovpn', sample);
    expect(parsed.valid).toBe(true);
    expect(parsed.suggestedName).toBe('amsterdam udp');
    expect(parsed.remote).toBe('203.0.113.160 1194');
    expect(parsed.proto).toBe('UDP');
    expect(parsed.cipher).toBe('AES-256-GCM');
    expect(parsed.hasInlineCa).toBe(true);
    expect(parsed.hasInlineTls).toBe(true);
    expect(parsed.hasAuthUserPass).toBe(true);
    expect(parsed.hasRedirectGateway).toBe(true);
    expect(parsed.hasScriptHook).toBe(true);
    expect(parsed.dnsServer).toBe('10.9.0.1');

    const redirect = parsed.checks.find((c) => c.key === 'redirect-gateway');
    expect(redirect?.status).toBe('warn');
    expect(redirect?.tag).toBe('ignored');

    const dns = parsed.checks.find((c) => c.key === 'dhcp-option DNS 10.9.0.1');
    expect(dns?.status).toBe('warn');
    expect(dns?.tag).toBe('managed');
  });

  it('marks config invalid when remote directive is missing', () => {
    const parsed = parseOpenVpnConfig('broken.ovpn', 'client\ndev tun\ncipher AES-256-GCM\n');
    expect(parsed.valid).toBe(false);
    const remoteCheck = parsed.checks.find((c) => c.key === 'remote');
    expect(remoteCheck?.status).toBe('fail');
  });
});
