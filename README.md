# EgressLab

Verified network isolation and proxy routing engine.

EgressLab manages isolated WireGuard routes and exposes authenticated local SOCKS5 endpoints backed by verified public IPv4 reservations.

## Features

- Linux network namespace isolation.
- Managed WireGuard tunnels.
- Kernel-enforced, default-deny firewall.
- Continuous multi-source public IP verification.
- Durable and exclusive IP reservation authority.
- Generation-bound authorization and recovery.
- Multi-runtime and multi-stream SOCKS5 proxy routing.
- Isolated DNS-over-HTTPS hostname resolution.
- Cross-platform controller for Windows, macOS and Linux.
- Encrypted WireGuard configuration storage.

## Release status

Network Engine MVP — Alpha.

The network engine has been exercised on macOS with Lima and Windows with WSL2.

The desktop interface manages configuration definitions. Privileged network activation requires explicitly approved CLI operations.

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

## Supported environments

- Windows with WSL2.
- macOS with Lima.
- Native Linux builds are available but have not completed equivalent end-to-end validation.

## Quickstart (macOS with Lima)

The steps of a first route, each detailed in [docs/DEV-LINUX-VM.md](docs/DEV-LINUX-VM.md). On Windows the runtime is a WSL2 distribution instead, and the lab commands take `-wsl-distro NAME`.

1. **Install.** Verify the release archives and install the controller on the host and the runtime in an Ubuntu 24.04 Lima VM named `egresslab` ("Installing a release", "Install Linux Networking Tools").
2. **Key.** On the host: `egresslab-controller-lab init-key`, then install the output of `egresslab-controller-lab public-key` as `/etc/egresslab/helper-auth.pub` in the VM ("Controller lab CLI").
3. **Runtime setup, once, in the VM:** the `egresslab-probe` and `egresslab-proxy` system users ("Managed probe worker", "Kernel traffic gate test"), the ident.me pin ("Multi-source helper"), and `egresslab-helper vault-init` ("Managed WireGuard vault").
4. **Profile and endpoint.** The desktop app creates both, but the release archives do not include it yet; it is built from `apps/desktop`. Without it, start `egresslab-controller` (it listens on `127.0.0.1:8787`) and create them through its API:
   ```sh
   curl -sS -X POST -H 'Content-Type: application/json' -d '{"name":"Main"}' http://127.0.0.1:8787/api/v1/profiles
   curl -sS -X POST -H 'Content-Type: application/json' \
     -d '{"name":"Main","protocol":"socks5","profile_id":"PROFILE_ID","port":1080}' http://127.0.0.1:8787/api/v1/endpoints
   ```
   The first prints the profile's `id`, the `PROFILE_ID` of the steps below; the second, the endpoint's `ENDPOINT_ID`. `protocol` is `socks5` or `http-connect`, and `port` 1024 to 65535.
5. **WireGuard config.** With the helper stopped: install the config as `/var/lib/egresslab/vault/import.conf` (mode 0600), then `sudo egresslab-helper vault-stage PROFILE_ID`.
6. **Helper.** Start it with `-enable-lab-lifecycle -enable-vault -enable-tunnel -enable-multi-probe -enable-proxy` and the key, probe and proxy identities ("Multi-source helper").
7. **Host, once:** `egresslab-controller-lab -approve trust-runtime` and `egresslab-controller-lab -approve init-reservations`.
8. **Route:** `-approve create-lab PROFILE_ID`, `-approve connect-tunnel PROFILE_ID NAMESPACE STAGE_ID`, `-approve probe-egress-multi PROFILE_ID NAMESPACE`, `-approve reserve-egress PROFILE_ID NAMESPACE`.
9. **Serve:** `egresslab-controller-lab -approve -recover serve-endpoint ENDPOINT_ID` prints the listener and its credentials; point an application at `socks5h://USER:PASS@127.0.0.1:PORT`.
10. **Stop:** end the listener, then `-approve release-egress RESERVATION_ID` and `-approve delete-lab PROFILE_ID NAMESPACE`.

## Getting started

See [docs/DEV-LINUX-VM.md](docs/DEV-LINUX-VM.md) for runtime provisioning, trusted controller setup, WireGuard staging, reservation management and proxy activation. To verify and install the release archives, start with its section "Installing a release".

## Security boundaries

EgressLab does not allow automatic direct-network fallback.

Reservations remain held until confirmed retirement or authorized reboot-bound recovery.

Public IP verification is periodic. It cannot guarantee instantaneous detection of VPN provider address changes.

IP uniqueness is coordinated within one shared reservation authority, not across independent installations.

SOCKS5 supports IPv4 TCP and hostname resolution. UDP and IPv6 routing are not supported.

## License

MIT. See [LICENSE](LICENSE).
