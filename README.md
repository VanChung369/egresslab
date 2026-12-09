# EgressLab

Verified network isolation and proxy routing engine. EgressLab manages isolated WireGuard routes and exposes authenticated local SOCKS5 endpoints backed by verified public IPv4 reservations.

## Features

- Linux network namespace isolation and managed WireGuard tunnels.
- Kernel-enforced, default-deny firewall.
- Continuous multi-source public IP verification.
- Durable and exclusive IP reservation authority.
- Generation-bound authorization and recovery.
- Multi-runtime, multi-stream SOCKS5 proxy routing.
- Isolated DNS-over-HTTPS hostname resolution.
- Cross-platform controller for Windows, macOS and Linux.
- Encrypted WireGuard configuration storage.

## Release status

Network Engine MVP, Alpha. Use it for evaluation and testing.

- The network engine has been exercised on macOS with Lima and Windows with WSL2.
- The desktop interface manages configuration definitions. The release archives carry no desktop app, so privileged network activation requires explicitly approved CLI operations. Double-hop desktop activation also needs a test helper started with the opt-in experimental route flags.

## Architecture

```text
SOCKS5 Client
    |
Host Controller
    |
Authenticated Runtime Transport
    |
Privileged Linux Helper
    |
Kernel Firewall + WireGuard
    |
VPN Egress
```

Details: [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) and [docs/PRIVILEGED-HELPER.md](docs/PRIVILEGED-HELPER.md).

## Supported environments

- Windows with WSL2.
- macOS with Lima.
- Native Linux builds are available but have not completed equivalent end-to-end validation.

## Quickstart (macOS with Lima)

Each step is detailed in [docs/DEV-LINUX-VM.md](docs/DEV-LINUX-VM.md), including release archive verification. Windows users can follow the [Windows and WSL2 quickstart](docs/DEV-LINUX-VM.md#windows-and-wsl2-quickstart).

1. **Install.** Verify the release archives, install the controller on the host and the runtime in an Ubuntu 24.04 Lima VM named `egresslab` ("Installing a release", "Install Linux Networking Tools").
2. **Key.** On the host run `egresslab-controller-lab init-key`, then install the output of `egresslab-controller-lab public-key` as `/etc/egresslab/helper-auth.pub` in the VM ("Controller lab CLI").
3. **Runtime setup, once, in the VM:** the `egresslab-probe` and `egresslab-proxy` system users ("Managed probe worker", "Kernel traffic gate test"), the ident.me pin ("Multi-source helper"), and `egresslab-helper vault-init` ("Managed WireGuard vault").
4. **Profile and endpoint.** The desktop app creates both, but the release archives do not include it yet (build it from `apps/desktop`). For the loopback HTTP API, set a control token (64 hex characters; the controller refuses any other) and start `egresslab-controller` at `127.0.0.1:8787`.
   ```sh
   export EGRESSLAB_CONTROL_TOKEN=$(openssl rand -hex 32)
   egresslab-controller &
   api_curl() { printf 'header = "Authorization: Bearer %s"\n' "$EGRESSLAB_CONTROL_TOKEN" | curl -q --config - "$@"; }
   api_curl -sS -X POST -H 'Content-Type: application/json' -d '{"name":"Main"}' http://127.0.0.1:8787/api/v1/profiles
   api_curl -sS -X POST -H 'Content-Type: application/json' \
     -d '{"name":"Main","protocol":"socks5","profile_id":"PROFILE_ID","port":1080}' http://127.0.0.1:8787/api/v1/endpoints
   ```
   The first prints the profile's `id` (`PROFILE_ID` below), the second the endpoint's `ENDPOINT_ID`. `protocol` is `socks5` or `http-connect`; `port` is 1024 to 65535.
5. **WireGuard config.** With the helper stopped, install the config as `/var/lib/egresslab/vault/import.conf` (mode 0600), then run `sudo egresslab-helper vault-stage PROFILE_ID`.
6. **Helper.** Start it with `-enable-lab-lifecycle -enable-vault -enable-tunnel -enable-multi-probe -enable-proxy` and the key, probe and proxy identities ("Multi-source helper").
7. **Host, once:** `egresslab-controller-lab -approve trust-runtime` and `egresslab-controller-lab -approve init-reservations`.
8. **Route:** `-approve create-lab PROFILE_ID`, `-approve connect-tunnel PROFILE_ID NAMESPACE STAGE_ID`, `-approve -retry-evidence reserve-egress PROFILE_ID NAMESPACE`. The reservation runs its own signed multi-source probe.
9. **Serve:** `egresslab-controller-lab -approve -recover serve-endpoint ENDPOINT_ID` prints the listener and its credentials; point an application at `socks5h://USER:PASS@127.0.0.1:PORT`.
10. **Stop:** end the listener, then `-approve release-egress RESERVATION_ID` and `-approve delete-lab PROFILE_ID NAMESPACE`.

## Security boundaries

- No automatic direct-network fallback.
- Reservations stay held until confirmed retirement or authorized reboot-bound recovery.
- Public IP verification is periodic; it cannot detect a VPN provider's address change instantly.
- IP uniqueness is coordinated within one shared reservation authority, not across independent installations.
- SOCKS5 supports IPv4 TCP and hostname resolution. UDP and IPv6 routing are not supported.

## License

MIT. See [LICENSE](LICENSE).
