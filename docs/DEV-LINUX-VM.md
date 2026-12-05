# EgressLab — Docker-Free Linux Development Environment

## Overview

This document describes how to run the EgressLab Linux Network Agent on macOS using a lightweight Ubuntu virtual machine powered by Lima.

Docker is not required.

### Architecture

```text
macOS Host
├── EgressLab Desktop
├── Go Controller
│   └── 127.0.0.1:8787
└── Lima
    └── Ubuntu Linux VM
        └── Network Agent
            └── 127.0.0.1:8788
```

The Controller manages EgressLab configuration, while the Linux Network Agent discovers and eventually manages Linux networking resources.

## Installing a release

Since v0.3.0-alpha.1, release archives hold prebuilt binaries. With them, this guide's build steps are not needed.

**1. Verify every archive** in the folder that holds `SHA256SUMS`.

Windows (PowerShell):

```powershell
Get-Content SHA256SUMS -ErrorAction Stop | ForEach-Object {
    $expected, $file = $_ -split '\s+', 2
    $actual = (Get-FileHash -Path $file -Algorithm SHA256 -ErrorAction Stop).Hash
    if ($actual.ToLower() -ne $expected.ToLower()) { throw "Checksum mismatch: $file" }
    Write-Host "OK: $file"
}
```

macOS: `shasum -a 256 -c SHA256SUMS`. Linux: `sha256sum -c SHA256SUMS`.

**2. Install the controller** on the host. Extract `egresslab-controller-<os>-<arch>` anywhere, and run `egresslab-controller-lab` and `egresslab-controller` from there.

**3. Install the runtime** in the Linux guest (WSL2 or Lima). Take the archive whose architecture matches `uname -m`: `x86_64` is amd64, `aarch64` is arm64. Upgrade only after every related reservation is released and the old helper has stopped.

The subshell starts from an empty folder and stops at the first failure with a non-zero status, so it never installs stale or partial binaries:

```bash
(
    set -e
    rm -rf runtime-release
    mkdir runtime-release
    tar -xzf egresslab-runtime-linux-amd64.tar.gz -C runtime-release
    cd runtime-release
    for binary in egresslab-agent egresslab-helper egresslab-helperctl egresslab-probe egresslab-proxy-dial egresslab-lab-recover; do
        sudo install -o root -g root -m 0755 "$binary" "/usr/local/bin/$binary"
    done
)
```

**4. Provision only what is new.** An environment that is already provisioned keeps its signing key, vault, trust record and reservation authority; never create them again. A new environment follows the sections below: the helper, `trust-runtime`, the vault stage and `init-reservations`.

**Controllers.** Since Step 37 the HTTP controller and the desktop app's controller take a writer lock on their data directory. Stop a controller from an earlier release before starting a new one: the old one takes no lock.

**Versions.** `RELEASE-INFO.txt` names the release version and commit. Since v0.3.0-alpha.4, `egresslab-controller` reports the release version in its startup log and health response; a build without `build-release.sh` reports `0.3.0-dev`. Earlier releases reported 0.1.0, the control API version.

## Prerequisites

- macOS (Apple Silicon or Intel)
- Homebrew
- Go 1.26.11 or later (`go.mod` names the toolchain; an older Go downloads it)
- Lima
- Ubuntu 24.04 LTS

## Install Lima

```bash
brew install lima
limactl --version
```

## Create the Ubuntu VM

```bash
limactl start \
  --name=egresslab \
  --containerd=none \
  --mount-none \
  --cpus=2 \
  --memory=2 \
  --disk=16 \
  template:ubuntu-24.04
```

Enter the VM:

```bash
limactl shell egresslab
```

Verify the operating system:

```bash
uname -s
uname -m
cat /etc/os-release
```

## Install Linux Networking Tools

Inside the Ubuntu VM:

```bash
sudo apt-get update
sudo apt-get install -y \
  iproute2 \
  wireguard-tools \
  nftables \
  procps \
  curl
```

Verify the installations:

```bash
ip -Version
wg --version
nft --version
```

## Cross-Compile the Network Agent

Run on the macOS host from `services/network-agent`:

```bash
go test ./...

GOOS=linux GOARCH=arm64 CGO_ENABLED=0 \
  go build -trimpath \
  -o /tmp/egresslab-agent-linux \
  ./cmd/egresslab-agent
```

The `GOARCH=arm64` configuration matches the tested ARM64 VM. Use `amd64` when targeting an x86-64 Linux VM.

## Transfer the Executable

On macOS:

```bash
limactl copy \
  --backend=scp \
  /tmp/egresslab-agent-linux \
  egresslab:/tmp/egresslab-agent-linux
```

Inside Ubuntu:

```bash
install -m 755 \
  /tmp/egresslab-agent-linux \
  "$HOME/egresslab-agent"
```

## Environment Configuration

The Agent requires:

```dotenv
EGRESSLAB_AGENT_TOKEN=
```

Generate a cryptographically random 32-byte token, encoded as 64 hexadecimal characters.

Never commit real tokens, private keys, or credentials.

Development secrets are stored in `.env` files ignored by Git. When running inside a VM, securely transfer only the required Agent secret and restrict its file permissions to the owning user.

## Run the Agent

Inside Ubuntu, load the Agent environment configuration and execute:

```bash
"$HOME/egresslab-agent"
```

The Agent listens on:

```text
127.0.0.1:8788
```

It must not be exposed directly to an untrusted network.

## Verify the Agent

Use an authenticated request:

```bash
curl -sS \
  -H "Authorization: Bearer $EGRESSLAB_AGENT_TOKEN" \
  http://127.0.0.1:8788/health
```

Other available read-only endpoints:

```text
GET /system/info
GET /capabilities
GET /network/interfaces
GET /network/links
GET /network/namespaces
```

## Verified Development Environment

Tested configuration:

- Host: macOS
- Guest: Ubuntu Linux (Lima)
- Guest architecture: ARM64
- Go executable version: 1.25.1
- Container runtime: Not required

Observed results:

| Component | Result |
|---|---|
| Agent Health | Running |
| System Discovery | Linux ARM64 |
| iproute2 | Detected |
| WireGuard Tools | Detected |
| nftables | Detected |
| Network Namespace Handle | Detected |
| CAP_NET_ADMIN | Missing |
| Named Namespace Discovery | Working; empty list |

## Current Limitations

The Network Agent's HTTP API is read-only: every route is `GET`, and the controller treats the agent as healthy only when it reports `mode=read-only` and `network_ready=false`. The agent refuses to start as root or with `CAP_NET_ADMIN`, `CAP_NET_RAW` or `CAP_SYS_ADMIN`.

Privileged networking exists as **lab CLIs** that you run by hand with `sudo` on the VM, plus the helper's opt-in sealed lab lifecycle. Nothing triggers either over HTTP:

| Command | What it exercises |
|---|---|
| `egresslab-netns-lab` | Create and delete an owned lab namespace |
| `egresslab-veth-lab` | Veth pair between two lab namespaces |
| `egresslab-firewall-lab` | Sealed nftables table (policy drop; IPv6, DNS and DoT/DoQ drops ahead of loopback) with kernel readback |
| `egresslab-wireguard-lab` | WireGuard between two lab namespaces |
| `egresslab-vpn-lab -file vpn.conf` | Real VPN egress through a sealed namespace (details below) |
| `egresslab-wg-inspect`, `egresslab-wg-vault-lab` | Config import summary; in-memory or opt-in encrypted staging (never against the helper's managed vault) |
| `egresslab-lab-recover [-delete]` | Report (default) leftovers of a crashed session; `-delete` removes only orphan namespaces holding nothing but `lo`/lab veth (never one with WireGuard) and stale markers. Underlay tables are never removed automatically |
| `egresslab-helper -uid <UID> -gid <GID>`, `egresslab-helperctl ping\|recover-scan\|helper-info\|list-labs\|stage-info\|create-lab\|verify-lab\|delete-lab\|connect-tunnel\|disconnect\|probe-egress` | Helper IPC: Unix socket with `SO_PEERCRED`, read-only `Ping`/`RecoverScan`/`HelperInfo`, optional `AuthorizeCheck` dry-run, sealed lab lifecycle, managed WireGuard vault, signed tunnel lifecycle and signed diagnostic probe (details below) |

`egresslab-vpn-lab` runs these steps:

1. Seal the namespace.
2. Install a VM-side underlay table for the tunnel's fwmark.
3. Bring up `wg0`.
4. Verify the underlay policy and the firewall by reading them back.
5. Probe the egress IP and pin it as an active lease.
6. Simulate tunnel loss to prove there is no fallback route.

Still not implemented:

- Tunnels and probes through the privileged helper. The helper can already create, verify and delete sealed, loopback-only lab namespaces when started with `-enable-lab-lifecycle`, and `egresslab-controller-lab` drives them from the host. The design is in `docs/PRIVILEGED-HELPER.md`.
- DNS through the tunnel. DNS (ports 53 and 853, TCP and UDP) and IPv6 are explicitly dropped inside lab namespaces, ahead of loopback (Step 28B); the helper's labs also disable IPv6 on every interface (`sysctl`, Step 28A).
- Multi-peer configs, and hostname endpoints in the legacy VPN lab (`egresslab-vpn-lab`). The importer reports `vpn_lab_compatible=false` for these; the managed tunnel accepts hostnames (`managed_vpn_compatible`, Step 27C.3).
- SOCKS5 runtime activation.

`network_ready` must remain `false` until the required route verification and network enforcement mechanisms are implemented.

### Running the lab code on the VM

The lab code's unit tests use fake command runners. Only a run on the VM exercises the real kernel paths:

```bash
cd services/network-agent
go test ./...
go build -o ~/.local/bin/egresslab-vpn-lab ./cmd/egresslab-vpn-lab
go build -o ~/.local/bin/egresslab-lab-recover ./cmd/egresslab-lab-recover
sudo ~/.local/bin/egresslab-vpn-lab -file ~/.config/egresslab/private/vpn.conf   # IPv4 endpoint, AllowedIPs 0.0.0.0/0
sudo ~/.local/bin/egresslab-lab-recover                                          # should report nothing after a clean exit
```

On WSL, avoid `/tmp` for these binaries: WSL empties it at every distro boot, and it stops the distro when idle. Keep `vpn.conf` on the Linux filesystem, not under `/mnt/<drive>`: files there always show mode 777, so the config is rejected.

The firewall readback tests use real `nft -j` captures. `testdata/nft-lab-sealed-v2.json` is the current seal (Step 28B) from nft 1.0.9 (Ubuntu 24.04 on Lima). `testdata/nft-lab-sealed.json`, taken right after the earlier seal, and `testdata/nft-lab-probe-permitted.json`, taken after PermitEgressProbe, come from nft 1.0.2 (Ubuntu 22.04 on WSL2); the intended policy now refuses the former. nft 1.0.2 prints the current seal the same way as 1.0.9: the Step 30B.2 run on WSL2 passed on it. To refresh them for another nft version, run this from a second terminal while a lab is sealed:

```bash
sudo ip netns exec <egresslab-lab-...> nft -j list ruleset
```

### Helper IPC (Steps 22–25)

The helper runs as root in this lab step. The production design keeps only `CAP_NET_ADMIN`. Install the binaries as root-owned files:

```bash
go build -o /tmp/egresslab-helper ./cmd/egresslab-helper
go build -o /tmp/egresslab-helperctl ./cmd/egresslab-helperctl
sudo install -o root -g root -m 0755 /tmp/egresslab-helper /tmp/egresslab-helperctl /usr/local/bin/

# Terminal 1: allow only your normal user
sudo /usr/local/bin/egresslab-helper -uid "$(id -u)" -gid "$(id -g)"

# Terminal 2: as the same normal user, without sudo
egresslab-helperctl ping           # {"ok": true, "network_ready": false, ...}
egresslab-helperctl recover-scan   # same classification as egresslab-lab-recover, never changes anything
egresslab-helperctl helper-info    # {"helper_info": {"authorization_configured": false}} without a key
```

Other UIDs get no reply. `egresslab-helperctl` refuses to run as root, and also refuses a production socket that is not served by root. Users outside your primary group cannot reach the socket at all.

Ctrl+C, `SIGTERM` or closing the terminal removes the socket. After a `SIGKILL`, the helper refuses to start while `/run/egresslab/helper.sock` exists. Check that `pidof egresslab-helper` prints nothing, then remove the socket with `sudo rm`. (Do not use `pgrep -x egresslab-helper`: Linux truncates process names to 15 characters, so it never matches.)

Started without `-auth-public-key-file`, the helper answers `AuthorizeCheck` with `authorization unavailable`. To enable the dry-run, give it the public key file:

```bash
sudo /usr/local/bin/egresslab-helper -uid "$(id -u)" -gid "$(id -g)" \
  -auth-public-key-file /etc/egresslab/helper-auth.pub
```

The public key file holds the controller's Ed25519 public key as 64 hex characters. The path must be absolute. The file and every directory up to `/` must be owned by root, not writable by group or others, and not symlinks, so a key under `/tmp` is refused. A refused configuration exits before touching `/run/egresslab`. The helper never loads a private key.

At every start, the helper generates a new random helper ID (epoch) and logs it with the key's SHA-256 fingerprint. `egresslab-helperctl helper-info` returns both. Capabilities minted for an earlier start are refused, so after a restart the controller must read the new ID first. The Step 23 `-helper-id` flag no longer exists, and the helper refuses to start with it. To replace the key, stop the helper, write the new public key file and start it again: the fingerprint changes.

If the WSL clock steps backwards between two checks, the helper refuses all capabilities with `authorization denied` until you restart it. Nothing is logged when this happens.

`egresslab-helperctl` cannot send `AuthorizeCheck`. The controller mints capabilities (see "Controller lab CLI" below); the agent does not forward them yet.

Add `-enable-lab-lifecycle` (it requires `-auth-public-key-file`) to let the helper create, verify and delete sealed lab namespaces, at most 8, one per profile. The helper refuses the flag if the kernel would add fallback tunnel devices to new namespaces, and refuses `create-lab` while any lab resource it does not own exists (run `egresslab-lab-recover`). `egresslab-helperctl list-labs`, `verify-lab` and `delete-lab` work directly; `create-lab` reads a signed capability from stdin, which the controller produces. On Ctrl+C the helper deletes its labs. After a `SIGKILL`, `sudo egresslab-lab-recover` reports them as orphans and `-delete` removes them.

Run the socket tests in `internal/helperipc` as a non-root user. Under root, the tests that need a non-root socket client skip. The key-loader and vault tests in `cmd/egresslab-helper` run under both.

### Controller lab CLI (Step 26)

`egresslab-controller-lab` runs on the host (Windows, macOS or Linux) and signs with the controller key. Provision once:

```bash
egresslab-controller-lab init-key            # never replaces an existing key
egresslab-controller-lab public-key          # 64 hex characters: copy them to the helper's key file
```

Then start the helper with `-auth-public-key-file <that file> -enable-lab-lifecycle`, trust the runtime once, and run:

```bash
egresslab-controller-lab runtime-status
egresslab-controller-lab -wsl-distro Ubuntu-22.04 -approve trust-runtime   # Windows; on macOS/Linux omit -wsl-distro
egresslab-controller-lab -approve create-lab <profile ID from the desktop>
egresslab-controller-lab list-labs
egresslab-controller-lab verify-lab <profile ID> <namespace>
egresslab-controller-lab -approve delete-lab <profile ID> <namespace>
egresslab-controller-lab stage-info <profile ID>                              # needs -enable-vault
egresslab-controller-lab -approve connect-tunnel <profile ID> <namespace> <stage ID>   # needs -enable-tunnel
egresslab-controller-lab -approve disconnect <profile ID> <namespace>
egresslab-controller-lab -approve probe-egress <profile ID> <namespace>                # needs -enable-probe
egresslab-controller-lab multi-probe-policy                                           # needs -enable-multi-probe
egresslab-controller-lab multi-probe-target <profile ID> <namespace>                  # needs -enable-multi-probe
egresslab-controller-lab -approve probe-egress-multi <profile ID> <namespace>          # needs -enable-multi-probe
egresslab-controller-lab -approve init-reservations                                     # once per OS user and host
egresslab-controller-lab list-reservations
egresslab-controller-lab -approve reserve-egress <profile ID> <namespace>              # holds the address durably
egresslab-controller-lab -approve release-egress <reservation ID>                       # revokes the generation, then releases
egresslab-controller-lab -approve recover-egress <reservation ID>                       # only after a helper crash and a guest reboot
egresslab-controller-lab -approve serve-socks <reservation ID> 1080                    # SOCKS5 on 127.0.0.1:1080, foreground
egresslab-controller-lab -approve serve-endpoint <endpoint ID>                          # a stored SOCKS5 endpoint, foreground
egresslab-controller-lab -approve -recover [-recover-ip same|any] [-recover-attempts N] [-recover-window D] serve-endpoint <endpoint ID>   # replaces a faulted route; one per profile
```

`disconnect` and `delete-lab` never release a durable reservation; only `release-egress` does, through the runtime and helper process that hold it, or `recover-egress` after that helper crashed and the guest rebooted (Step 31E.3). Do not copy an authority between hosts or run `init-reservations` again to work around a mismatch.

`-runtime auto` uses WSL on Windows (`-wsl-distro`; trust and lab commands need it named), Lima on macOS (`-lima-instance`, default `egresslab`) and the host itself on Linux. A profile stays bound to the runtime it was first used on (`unbind-profile` and `untrust-runtime` release it). Every failure carries a code such as `RECOVERY_REQUIRED` or `RUNTIME_UNTRUSTED`. Install `egresslab-helper` and `egresslab-helperctl` in `/usr/local/bin` inside the runtime (see above). On macOS, the Lima and Keychain paths are verified end to end (macOS 15.3.2, Lima 2.3.0, Ubuntu 24.04 guest with nft 1.0.9); copy the public key into the VM as shown below. If `create-lab` reports an uncertain result, run `list-labs` before retrying.

On macOS, the key lives in the login Keychain. Copy the public key (not secret) into the Lima VM, then install it inside the VM:

```bash
# macOS
egresslab-controller-lab public-key > /tmp/helper-auth.pub
limactl copy /tmp/helper-auth.pub egresslab:/tmp/helper-auth.pub

# Inside the VM
sudo install -d -o root -g root -m 0755 /etc/egresslab
sudo install -o root -g root -m 0644 /tmp/helper-auth.pub /etc/egresslab/helper-auth.pub
```

### Managed WireGuard vault (Step 27A)

Set it up once, with the helper stopped:

```bash
sudo install -d -o root -g root -m 0700 /etc/egresslab/vault /var/lib/egresslab/vault
sudo /usr/local/bin/egresslab-helper vault-init
sudo install -o root -g root -m 0600 ~/.config/egresslab/private/vpn.conf /var/lib/egresslab/vault/import.conf
sudo /usr/local/bin/egresslab-helper vault-stage <profile ID>   # prints the stage ID; consumes import.conf
```

Then add `-enable-vault` to the helper (with `-enable-lab-lifecycle` and the public key) and read the stage with `egresslab-helperctl stage-info <profile ID>`. `vault-stage`, `vault-revoke` and `vault-init` are refused while the helper runs. Your original `vpn.conf` is not touched.

### Managed tunnel (Step 27B.2)

Add `-enable-tunnel` as well (it needs `-enable-vault`). On a sealed lab, `egresslab-helperctl connect-tunnel <profile ID> <namespace> <stage ID> < capability.json` brings the staged config up as `wg0` (`tunnel_configured`: configured only, no handshake or egress checked, no traffic permitted), and `egresslab-helperctl disconnect <profile ID> <namespace>` removes it again. `egresslab-controller-lab -approve connect-tunnel` signs the capability for you (see "Controller lab CLI"). A hostname endpoint is resolved once by `connect-tunnel` and pinned (Step 27C.3); `egresslab-helperctl stage-info` never resolves. `verify-lab` re-checks the IPv6 switches (Step 28A), the peer and the IPv4 addresses, MTU, rules and routes (Step 27C.2); any drift faults the lab and removes the tunnel. One tunnel per helper: while it exists, `create-lab` gets `LAB_BUSY`. Stop the helper normally (`Ctrl+C`, `SIGTERM`) so it removes the tunnel before the namespace; after a crash, the underlay table must be removed by hand.

### Managed probe worker (Step 29B.1)

The diagnostic probe runs `egresslab-probe` as its own system user, through `setpriv` (util-linux, installed on Ubuntu by default). Install it once, root-owned, and create the user:

```bash
# On the macOS host, from services/network-agent
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -o /tmp/egresslab-probe ./cmd/egresslab-probe
limactl copy --backend=scp /tmp/egresslab-probe egresslab:/tmp/egresslab-probe

# Inside the VM
sudo install -o root -g root -m 0755 /tmp/egresslab-probe /usr/local/bin/egresslab-probe
id egresslab-probe >/dev/null 2>&1 || sudo useradd --system --user-group --no-create-home --shell /usr/sbin/nologin egresslab-probe
sudo /usr/local/bin/egresslab-probe   # must print: probe must not run as root
```

On Windows, build it with `GOOS=linux GOARCH=amd64` (or `arm64`, as `uname -m` in the distribution says) and install it from its `/mnt/c/...` path the same way.

Do not reuse the agent's UID: the worker needs neither the helper socket nor the vault. To enable the signed probe (Step 29B.2a), add to the helper started with `-enable-tunnel`:

```bash
-enable-probe -probe-uid "$(id -u egresslab-probe)" -probe-gid "$(id -g egresslab-probe)"
```

The log then reads `signed sealed lab, managed tunnel and diagnostic probe enabled; proxy disabled`. `egresslab-helperctl probe-egress PROFILE_ID NAMESPACE < capability.json` runs one probe of the lab's tunnel; `egresslab-controller-lab -approve probe-egress PROFILE_ID NAMESPACE` signs the capability and prints the observation (Step 29B.2b).

### Managed multi-source worker (Step 29C.3)

The worker now has two modes: with no arguments it is the single-source Cloudflare probe above; with `--source SOURCE_ID IPV4` it makes one request to a built-in source (`cloudflare_trace` or `ident_me`) pinned to that numeric address. Only the helper uses the second mode, inside that source's own timed firewall window; running the worker by hand produces no managed evidence. It still refuses root, supplementary groups, any capability and a missing no_new_privs before any request, and it checks its arguments before that:

```bash
egresslab-probe --source unknown 9.9.9.9        # unknown probe source, exit 1
egresslab-probe --url https://example.com/      # invalid probe arguments, exit 1
egresslab-probe --source ident_me 2001:db8::1   # invalid probe destination, exit 1
```

Build and test it on Linux before installing it. End-to-end multi-source testing over the VPN goes through the controller (Step 29C.4c, see "Multi-source verification from the controller"); do not open the lab firewall by hand to try it.

### Multi-source helper (Step 29C.4b)

Choose the ident.me pin outside the lab namespace (see "Multi-source HTTPS endpoint provisioning"): resolve `4.ident.me` (`getent ahostsv4 4.ident.me` in the VM, `dig +short A 4.ident.me` on the host), do not take the first answer blindly, and verify the chosen address with pinned HTTPS and normal certificate checks. Then install it as root, atomically:

```bash
# Inside the VM, with the new egresslab-helper installed; PIN is the address verified in this
# session. The subshell stops at the first failure, and the working pin is replaced only after the
# helper's own startup rules accepted the staged file.
(
  set -eu
  : "${PIN:?set PIN to the verified address}"
  sudo install -d -o root -g root -m 0755 /etc/egresslab
  stage=$(sudo mktemp -d /etc/egresslab/.multi-probe-pin.XXXXXX)   # unique, root-only, same filesystem
  printf '%s\n' "$PIN" | sudo tee "$stage/multi-probe-pin" > /dev/null
  sudo chmod 0600 "$stage/multi-probe-pin"
  sudo /usr/local/bin/egresslab-helper check-multi-probe-pin "$stage/multi-probe-pin"
  sudo mv -T "$stage/multi-probe-pin" /etc/egresslab/multi-probe-pin
  sudo rmdir "$stage"
  sudo stat -c 'owner=%U group=%G mode=%a type=%F' /etc/egresslab/multi-probe-pin   # owner=root group=root mode=600 type=regular file
)
```

Upgrading from single-source mode also needs the Step 29C.3 worker: rebuild and reinstall `egresslab-probe` with the helper (see "Managed probe worker"). An older worker passes the helper's ownership checks but refuses `--source`, so the first signed attempt would fail and fault the lab. Check it before starting the helper: `/usr/local/bin/egresslab-probe --source unknown 9.9.9.9` must print `unknown probe source` (an older worker prints `probe accepts no arguments`).

The file holds one canonical public IPv4 address other than `1.1.1.1` and at most one trailing LF: no `IDENT_PIN=`, URL, host name or port. `check-multi-probe-pin` applies exactly the rules the helper applies at startup (ownership, directories, size, address policy) to an absolute, canonical path (no `..`, `//` or trailing `/`, so the file checked is the file renamed) and prints the pin; if it refuses, the working pin is untouched and the root-only staging directory `/etc/egresslab/.multi-probe-pin.*` is left for you to inspect and remove. Start the helper with `-enable-multi-probe` instead of `-enable-probe` (never both):

```bash
sudo /usr/local/bin/egresslab-helper -uid "$(id -u)" -gid "$(id -g)" \
  -auth-public-key-file /etc/egresslab/helper-auth.pub \
  -enable-lab-lifecycle -enable-vault -enable-tunnel \
  -enable-multi-probe -probe-uid "$(id -u egresslab-probe)" -probe-gid "$(id -g egresslab-probe)"
```

A missing or unsafe pin file stops the start before the socket exists. `egresslab-helperctl multi-probe-policy` prints the policy version, the pin and the helper epoch, runtime ID and public-key fingerprint; compare the last three with `egresslab-helperctl helper-info`. The policy is metadata, not authorization. `egresslab-helperctl probe-egress-multi PROFILE_ID NAMESPACE < capability.json` takes the signed capability on stdin and no destination argument. Do not hand-craft capabilities or open the managed firewall by hand; the controller signs `PermitMultiProbeV2` (`PermitMultiProbeV1` before Step 30B.2). Changing the pin needs the same provisioning and a helper restart (a new epoch).

### Multi-source verification from the controller (Step 29C.4c)

Start the helper with `-enable-multi-probe` and the pin of Step 29C.4b, with the controller's public key in `/etc/egresslab/helper-auth.pub`. From the host:

```bash
egresslab-controller-lab runtime-status
egresslab-controller-lab helper-info
egresslab-controller-lab multi-probe-policy          # same helper_id, runtime_id and public_key_sha256 as helper-info
egresslab-controller-lab -approve probe-egress-multi <profile ID> <namespace>   # trusted runtime, configured tunnel
```

The answer holds the agreed public IPv4 address, the start and finish times, the earliest observation time (the Cloudflare source), the handshake time and each source's evidence, with `network_ready: false`; both sources must report the same address. Afterwards the tunnel stays configured and its firewall sealed: `verify-lab` says `tunnel_configured`, and read-only checks in the VM (`sudo ip netns pids <ns>`, `sudo ip netns exec <ns> wg show wg0 latest-handshakes`, `sudo ip netns exec <ns> nft list ruleset`) show no process and no `egresslab_probe4` set or permit. Do not retry an uncertain or faulted attempt automatically, and do not fall back to `probe-egress`: inspect `list-labs`, `recover-scan` and the helper log, then delete a faulted lab. Disconnect and delete the lab after a smoke test. The operation allocates no lease, activates no profile and permits no application traffic.

### Sticky IP smoke test (Step 30A)

With one configured tunnel, run two separately approved `-approve probe-egress-multi` attempts without disconnecting in between. The first successful attempt pins the tunnel generation's expected address in the helper; the second must return the same address. A different consensus address faults the tunnel even when both sources agree on it, and a failed attempt returns no evidence and never replaces the pin. The generation and the pin are not printed (no IPC exposes them before Step 30B); the unit tests check them directly. Do not provoke an address change by editing the managed firewall, routes or WireGuard configuration. A `LAB_FAULTED` answer is not necessarily a sticky violation (an HTTPS, consensus or handshake failure looks the same): read the helper log, `list-labs` and `recover-scan`, delete the faulted lab and do not retry on it. Only the helper changed in this step; `egresslab-helperctl`, `egresslab-probe` and the controller stay at Step 29C.4.

Keep the clocks synchronized: the helper checks a capability's `issued_at` with no allowance, so a VM clock behind the host's by more than the request's transit time refuses a fresh capability (`AUTHORIZATION_DENIED`); the 5 s allowance applies only to the evidence the controller checks afterwards. Fix time synchronization rather than the tolerance.

### Generation-bound multi-source verification (Step 30B.2)

Upgrade `egresslab-helper`, `egresslab-helperctl` and the controller together (rebuild `egresslab-probe` from the same revision too). The existing `-enable-multi-probe` flag now enables `PermitMultiProbeV2` only; the start log names `PermitMultiProbeV2`. The provisioned ident.me pin and the controller key stay as they are. Mixed versions refuse each other (no negotiation or fallback): an older controller rejects the V2 policy, and a newer controller gets a usage error from an older helperctl.

```bash
egresslab-controller-lab multi-probe-policy                                   # policy: PermitMultiProbeV2
egresslab-controller-lab multi-probe-target <profile ID> <namespace>          # the configured tunnel's generation
egresslab-controller-lab -approve probe-egress-multi <profile ID> <namespace>
```

`multi-probe-target` is read-only and needs a configured tunnel (a sealed lab answers `INVALID_REQUEST`). The verification result adds `tunnel_generation` and `attempt_nonce` to the evidence of Step 29C.4c, still with `network_ready: false`. Two successful attempts without reconnecting report the same generation and address with different nonces; after a confirmed `disconnect` and `connect-tunnel`, `multi-probe-target` reports a different generation, and capabilities or evidence of the old generation are not accepted for the new tunnel (the unit tests cover the stale capability; do not mint one by hand). The generation, the pin and the nonce never appear in helperctl arguments. Never fall back to a legacy operation. The controller also refuses evidence 60 s or older at receipt, by the host clock against the runtime's `observed_at` with no skew allowance, which is one more reason to keep the clocks synchronized. The output is diagnostic evidence only: no egress lease or application networking is enabled.

### Candidate reservation testing (Step 31A)

`ReserveEgressCandidateV1` is tested with the helper's fake managed tunnel backend, real signatures and real Unix sockets. In Step 31A no client sent it yet; since Step 31D.2 `reserve-egress` does, and Step 31D.3e ran it against the real tunnel on Lima (see "Reservation lifecycle smoke test"). Development stays in the Windows repository; the Linux-only tests run against the same mounted repository through `wsl.exe`, as a normal user (never root). From PowerShell, in `services\network-agent`:

```powershell
go test -count=1 -run 'TestCandidate' ./internal/helperauth ./internal/helperipc
go test -count=100 -run '^TestCandidateConcurrentConsumption$' ./internal/helperipc
wsl -d Ubuntu-22.04 -- bash -lc 'cd /mnt/d/project/egresslab/services/network-agent && go test -race -count=100 -run "^TestCandidateConcurrentConsumption$" ./internal/helperipc && go test -race -count=1 ./...'
```

`-race` needs cgo and a C compiler, which a plain Windows Go install lacks; run it in WSL. Use `bash -lc` there: `wsl --exec go` does not find a Go installed with snap, because `/snap/bin` is set only by a login shell. Do not hand-craft reservation capabilities or open application networking.

### Reservation lifecycle smoke test (Step 31D.3e)

Environment:
- Host OS: macOS 15.3.2 (arm64), Go 1.25.1, controller key in the login Keychain, default data directory (`~/Library/Application Support/EgressLab`, which is also the authority root).
- Lima version: 2.3.0 (`vz`, instance `egresslab`).
- Guest OS and architecture: Ubuntu 24.04.5 LTS, Linux 6.8.0-147-generic, aarch64; iproute2 6.1.0, nftables 1.0.9, wireguard-tools 1.0.20210914.
- Tested commit: `70c7a6e`, controller and the four Linux binaries built from it (hashes compared after install); VM clock within 0.13 s of the host.

The Mac had no controller key and no authority, so `init-key` and `-approve init-reservations` provisioned them; a profile was created through the controller API, the runtime was trusted, and the WireGuard config was staged through `/dev/shm` and shredded. The helper ran with `-enable-multi-probe` (`PermitMultiProbeV2`, the provisioned ident.me pin) for the whole test and was stopped only once `list-reservations` showed no active hold: the append-only journal keeps every hold and release, and a hold whose helper stopped could not be released.

Results:
- Initial reservation and preparation: `-approve reserve-egress` succeeded on its first attempt in 3.8 s (no first-probe worker failure this time): state `prepared`, the reservation on generation A, the prepared lease bound to the same reservation and authority, public IPv4 egress A, `activation_allowed: false`, `network_ready: false`.
- Duplicate reservation refusal: a second `reserve-egress` answered `EGRESS_RESERVATION_HELD` in the preflight, before anything was signed; the generation and the lab were unchanged, and the helper logged nothing.
- Durable ownership inspection: a new CLI process listed exactly that hold (journal 897 bytes).
- Generation retirement and release: after waiting 65 s (the candidate had expired 47 s earlier), `-approve release-egress` released it in 0.5 s; the receipt named generation A and the original helper epoch, with `generation_retired: true`, `state: released`, `network_ready: false`.
- Kernel cleanup verification: before the release the namespace had no process, `wg0`, a 27 s old handshake, no `egresslab_probe4` set or permit, the sealed output chain and the underlay table; afterwards `verify-lab` said `sealed`, the namespace held only `lo`, the underlay table was gone (only `ip nat` remained in the root namespace), and `list-reservations` was empty (journal 1771 bytes).
- Reconnection with a new generation: `connect-tunnel` with the same profile, namespace and stage got generation B, different from A.
- Reservation after release: `reserve-egress` succeeded in 3.4 s with a new reservation ID, the same profile, runtime, helper epoch and namespace, and generation B.
- Same-address reuse: yes, the provider returned egress A again and it was reserved again.
- Stale release refusal: `release-egress` of the first reservation answered `EGRESS_RESERVATION_NOT_FOUND` before any helper call; reservation B and generation B stayed.
- Final recovery scan: after releasing B (journal 3450 bytes: two holds, two releases) and `delete-lab`, `egresslab-lab-recover` found no EgressLab resources.

Afterwards the helper was stopped with SIGTERM and the vault stage revoked. The controller key, the authority marker and journal, `state.json`, `runtimes.json` and `/etc/egresslab/helper-auth.pub` were kept: the journal keeps the history, and the authority has no key rotation. Not run on WSL2 or native Linux, and with one runtime only.

Application networking remained disabled.

### Multi-runtime collision smoke test (Step 31E.1)

Environment:
- Host OS: macOS 15.3.2 (arm64), Go 1.25.1; the controller key, the authority (`authority_547be0819a5b0e116fa546a726da465b`) and the default data directory of Step 31D.3e, reused as they were.
- Tested commit: `f866a75`; the four Linux binaries were built once from it and installed in both VMs (SHA-256 compared). The controller lab CLI, built from the same commit, ran on the Mac and selected each VM with `-lima-instance`, so both runtimes used the one Keychain key and journal.
- Lima instances: Lima 2.3.0, `vz`; `egresslab` (runtime A) and `egresslab-b` (runtime B), each with its own helper, vault and socket, and the same `/etc/egresslab/helper-auth.pub` and ident.me pin; both clocks within 0.1 s of the host.
- Guest OS and architecture: Ubuntu 24.04.5 LTS, Linux 6.8.0-147-generic, aarch64 in both VMs (iproute2 6.1.0, nftables 1.0.9, wireguard-tools 1.0.20210914).

Two Proton VPN Free WireGuard configs with different client keys were available, but they exit through different servers, so two live tunnels could not show the same address. The collision was therefore run with the first config on both runtimes, one after the other: runtime A reserved and then disconnected its tunnel while its hold stayed durable, and runtime B brought the same config up under a third profile (C). The two client identities ran at the same time only in the last phase. Before the helpers started, the first config was staged for profile A on VM A, and both configs for profiles B and C on VM B, through `/dev/shm` and shredded; VM B's vault kept both stages. Both labs on VM B were created before any tunnel there (`create-lab` is refused while the helper has one), and commands that change `runtimes.json` ran one after the other.

Results:
- Distinct runtime identities: `runtime_3932195e…` with `helper_331ebe34…` (A) and `runtime_a9643767…` with `helper_6b62907e…` (B), both with `authorization_configured: true` and `PermitMultiProbeV2`; after `-approve trust-runtime` on B, `runtimes` listed both.
- Shared controller signing key: both helpers reported `d54e6b1e…`, the Mac key.
- Shared reservation authority: every reservation and release of both runtimes went to the one journal in the Mac default data directory.
- Runtime A reservation: `reserve-egress` succeeded in 3.7 s: `prepared`, egress A, `activation_allowed: false`, `network_ready: false`. `disconnect` then answered `sealed` (the namespace kept only `lo`), and `list-reservations` still listed the hold.
- Runtime B observed address: with the same config under profile C, `probe-egress-multi` on runtime B saw egress A from both sources.
- Collision refusal: `reserve-egress` on runtime B exited 1 after 3.2 s with `EGRESS_IP_COLLISION: commit durable reservation: public IPv4 already reserved` and printed no reservation or lease.
- Durable ownership after refusal: the journal was byte for byte unchanged (4257 bytes, same SHA-256), and `list-reservations` listed only A's hold.
- Runtime A retirement and release: after B disconnected its candidate-bearing generation, `release-egress` of A succeeded in 0.3 s, the first real release of a hold whose tunnel was already gone (and before its `eligible_until`): the receipt named A's generation and original helper epoch, with `generation_retired: true`; no hold remained (journal 5131 bytes).
- Runtime B reservation after release: B reconnected profile C (a new generation), and `reserve-egress` succeeded in 3.1 s with a new reservation ID owned by runtime B and its helper epoch.
- Same-address reuse across runtimes: yes, the provider returned egress A again and runtime B held it; it was released in turn (journal 6811 bytes).
- Two client identities at once: with A on the first config and B on the second, both tunnels stayed up together. Each probe kept working after the other runtime connected, and again 150 s later, after both had renewed their handshakes; `reserve-egress` then held egress A (runtime A) and egress B (runtime B) at the same time, two independent owners, both released afterwards. The Free plan did not disconnect either tunnel during the 3 minutes they ran together.
- First-probe failure: the first `probe-egress-multi` on the second config, started right after `connect-tunnel` while A was up, failed (`source cloudflare_trace: managed egress probe failed`) and faulted the lab; after `delete-lab` and `create-lab` it worked alone, and then with A up as well. It matches the open first-probe failure (see "Next Milestone"); the provider's connection limit does not explain it, since both tunnels later ran together.
- Final recovery scans: after every hold was released (journal 10164 bytes; this run added four holds and four releases) and the three labs were deleted, `egresslab-lab-recover` found no EgressLab resources in either VM.

Afterwards both helpers were stopped with SIGTERM, once `list-reservations` was empty, and all three vault stages were revoked. The trust record of runtime B and the profile bindings were kept, like the controller key, the authority and its journal. Not run on WSL2 or native Linux. The collision was between two runtimes using the same client key one after the other, not two live tunnels sharing one address.

Application networking remained disabled.

### Concurrent reservation testing (Step 31E.2)

Environment:
- Host OS: macOS 15.3.2 (arm64), Go 1.25.1; the controller key, authority and default data directory of Steps 31D.3e and 31E.1.
- Tested commit: `9c4672b` with this step's test files; no production code changed, and the controller and network agent sources are unchanged since `f866a75`, so its binaries were reused.
- Lima instances: `egresslab` (runtime A, the first config) and `egresslab-b` (runtime B, the second config) as in Step 31E.1, both already trusted; the helpers were restarted with new epochs, and both clocks were within 0.1 s of the host.

Results:
- V2 concurrent reservation: two processes reserving 8.8.4.4 for different owners: exactly one hold every time, owned by the winner.
- Concurrent release and reserve: the release of the hold against a new owner's reservation of the same address: never two owners, the original hold kept whenever the release lost. A sequential run transferred the address: the new owner's reservation process opened the authority and built its admission before another process committed the release, and was granted once let through; the stale release then answered `ErrReservationNotFound` without touching the new owner.
- Concurrent duplicate release: two processes releasing one hold: exactly one release record, no active hold, the reservation ID and owner kept in the history.
- Stress test repetitions: `-count=50` of the three race tests (150 races) passed on macOS. In every race the loser got `busy`: between two reservations the first child won 22 times and the second 28; between a release and a reservation the release won 29 times, and 21 times the reservation won the lock and answered `collision` while the release got `busy`; between two releases the first child released 23 times and the second 27. With the final test code, all five `TestAuthority*` tests (the three races, the sequential case and the fail-fast lock below) passed 50 times each on macOS and on Linux (Lima VM, arm64). With the `flock` call removed, the reservation and duplicate-release races failed 20 runs out of 20 (duplicate grants, two releases, a corrupt journal), and the release and reserve race did not fail in 20 runs.
- Fail-fast lock: with a child process holding the authority marker and the journal, only the marker, or only the journal, a reservation, a release and a listing answered `ErrReservationBusy` at once, and the release succeeded after the child exited. With a blocking `flock`, this test failed 3 runs out of 3 while every race test still passed; with the V2 journal opened without its lock, the journal-only case failed 3 runs out of 3, and with the marker opened without its lock, the marker-only case did too.
- Race detector: `-race -count=5` passed with no data race; `go test -race ./...` and `go build ./...` passed, `go vet` passed for darwin, linux (arm64, 386) and windows, and staticcheck reported only its two earlier unused-function warnings.
- Real concurrent reservations: two `-approve reserve-egress` processes started within 1 ms of each other. B prepared egress B in 2.8 s; A answered `RESERVATION_BUSY` after 62 ms, when the CLI opened the authority, before any runtime call or signature (its lab stayed `tunnel_configured` on the same generation, and its helper logged nothing). A separate approved `reserve-egress` then prepared egress A for A in 3.5 s on that generation; `activation_allowed` and `network_ready` stayed `false`.
- Real concurrent releases: two `-approve release-egress` processes started together. A was released in 0.4 s with `generation_retired: true`; B answered `RESERVATION_BUSY` after 60 ms, again when the CLI opened the authority, so its helper was not called, its tunnel stayed configured and its hold listed. No `EGRESS_RELEASE_UNCONFIRMED` occurred. A separate approved `release-egress` released B in 0.3 s.
- Final durable ownership: no active hold; this run added two holds and two releases (journal 10164 to 13520 bytes).
- Final recovery scans: after `delete-lab` of both labs, `egresslab-lab-recover` found no EgressLab resources in either VM; the helpers were then stopped and both vault stages revoked.
- First-probe failure: the first `probe-egress-multi` of both new helpers, about a second after `connect-tunnel` (the handshake had already completed), failed on `cloudflare_trace` and faulted both labs. After `delete-lab`, `create-lab` and `connect-tunnel`, both probes succeeded 10 s after connecting; no reservation was attempted on a faulted lab.

Limitations:
- Simultaneous same-address live tunnels: not tested. The two configs exit through different servers, and one client key on two live tunnels would make them take over each other's WireGuard session; the same address is covered only by the synthetic admissions of the subprocess tests.
- Helper restart recovery: not tested. A hold whose helper restarted still cannot be released, so the helpers were restarted and stopped only with no active hold.
- Contention: the CLI opens the authority under the same non-blocking lock, so commands started together often lose immediately with `RESERVATION_BUSY`; the operator runs them again, nothing retries. In both real rounds the loser stopped there, so two real operations never overlapped in their probe or commit phase; only the subprocess tests reach the commit boundary together. Since Step 35 opening the authority is a shared read, so such commands no longer lose at the open; they meet at the exclusive commit instead, as the subprocess tests do.

Application networking remained disabled.

### Helper epoch witness (Step 31E.3a)

Environment:
- Host OS: macOS 15.3.2 (arm64), Go 1.25.1; tested commit `1f4e895` with this step's changes.
- Lima instance: `egresslab` (runtime A of Steps 31E.1 and 31E.2; Ubuntu 24.04.5, kernel 6.8.0-147-generic, arm64). Only its helper was replaced, built with `-trimpath` and `CGO_ENABLED=0`; the controller, helperctl and the IPC protocol are unchanged, and `egresslab-b` was not touched.

Unit tests:
- On Linux (the cross-compiled test binary, run as the normal user without sudo): `TestKernelBootIDParsing`, `TestReadActualKernelBootID`, `TestEpochWitnessRegistersKernelBoot`, `TestEpochWitnessPersistence`, `TestEpochWitnessBootHistory`, `TestEpochWitnessRejectsDuplicate`, `TestEpochWitnessCorruption`, `TestEpochWitnessRejectsUnsafePermissions`, `TestEpochWitnessRejectsSymlink`, `TestEpochWitnessHistoryLimit`, `TestEpochWitnessRejectsNoncanonical` and `TestEpochWitnessDetectsChangedValue` passed; `-count=50` of `^TestEpochWitness` passed, and so did the whole helper test binary. The race detector did not run (no cgo in the cross-compiled binary).
- The upper-case boot ID case first used an all-digit ID, which upper-casing leaves unchanged, so it failed by accepting a valid ID; it now uses an ID with letters.
- On macOS (the new files are Linux-only): `go vet ./...`, `go test ./...` and `go build ./...` passed, and `GOOS=linux go vet` passed for arm64 and amd64.

Real witness persistence (one boot, no hold, no lab), with the final build:
- Before: `list-reservations` showed no hold, no helper ran in either VM, and `egresslab-lab-recover` found nothing. A first build without the checksum had already passed the start, restart and `0644` runs below; the final build refused its three-entry ledger (`invalid or noncanonical epoch witness ledger`, exit status 1, no socket, file unchanged), and that ledger was then removed, since no hold depended on it.
- Leftover socket: with a file at `/run/egresslab/helper.sock`, the helper exited with status 1 (`... already exists`) and created no ledger; the file was then removed.
- First start: the helper logged `Persistent boot-bound helper epoch witness committed` before listening. `helper-epochs.json` was `root root 600` with one link and held one entry whose helper ID, runtime ID and key fingerprint matched `egresslab-helperctl helper-info`, and whose boot ID matched `/proc/sys/kernel/random/boot_id`; its SHA-256, recomputed independently with Python, matched.
- Restart without reboot (SIGTERM, then the same command): a second entry with a new helper ID and the same runtime ID, boot ID and fingerprint; the first entry was unchanged, the checksum matched, and no temporary file was left in the vault directory.
- Fail closed: with the ledger made `0644`, the helper exited with status 1 (`persistent helper epoch registration: read existing helper epochs: vault file must be root-owned, regular, mode 0600, without hard links`) and created no `/run/egresslab/helper.sock`; the ledger's SHA-256 did not change. Back at `0600`, a third start committed its witness and listened: three entries, one boot ID, one runtime ID.
- After: the helper stopped, its socket removed, no reservation, and `egresslab-lab-recover` found nothing; the VM's temporary test directory was removed.

Limitations:
- No guest reboot and no helper crash with a durable hold were tested; that is Step 31E.3d.
- A hold made before this step whose helper is gone stays unreleasable.

Application networking remained disabled.

### Crash and reboot recovery smoke test (Step 31E.3)

Environment:
- Host OS: macOS 15.3.2 (arm64), Go 1.25.1; tested commit `e958131` with this step's changes; the Keychain key, authority and journal of the earlier steps.
- Lima instance: `egresslab` (runtime A; Ubuntu 24.04.5, kernel 6.8.0-147-generic, arm64) with the first config staged for `profile_98e0aaeb5ef3564c`; `egresslab-b` was not touched. The controller CLI, helper, helperctl, probe worker and `egresslab-lab-recover` were built from this tree with `-trimpath` (the Linux ones with `CGO_ENABLED=0`) and installed in `/usr/local/bin`.

Tests:
- macOS: for the controller, `go vet` (darwin, linux, windows), `go test ./...`, `go test -race ./...` and `go build ./...` passed; for the network agent, `go vet` (darwin, linux), `go test ./...` and `go build ./...`. The recovery golden vector (`slPnw8KU…`) matches in both modules.
- Linux (the cross-compiled test binaries of the helper, `helperipc` and `helperauth`, run as the normal user): all passed, including `TestEpochWitnessRecovery` (valid; same boot; missing original or current witness; current epoch not the latest; wrong runtime, key or kernel boot; same epoch) and `TestRecoveredGenerationIPC` (a real socket and real signatures with a synthetic witness proof: success, replay, same boot, the original epoch itself).
- With the controller's distinct-boot check removed, the same-boot recovery flow and the transport test failed.

Real crash and reboot:
- Rehearsal without a hold: `systemctl reboot` restarted the guest (Lima kept it `Running`), changed the boot ID and kept the runtime ID; the guest clock was within 0.03 s of the host.
- The new controller read the real journal (13520 bytes, no hold) before writing anything.
- Hold: `reserve-egress`, 10 s after `connect-tunnel`, prepared egress A as `reservation_15dc65fa…` in 3.7 s, owned by helper epoch `helper_146017d7…`, whose witness named the current boot `6deaa2d7…`; it was the only hold.
- Crash: `kill -KILL` of that helper's PID. Its log had no `EgressLab helper stopped`, `helper.sock` stayed, the hold stayed listed, and `egresslab-lab-recover` reported the orphan namespace (`owner pid 1335 is gone`) and its kept underlay table; neither was removed.
- Same boot (added to the planned run): after the stale socket was removed as the helper's message instructs, a new epoch started (and logged that `CreateLab` is refused until the leftovers are recovered). `release-egress` answered `INVALID_EGRESS_RELEASE` (the original epoch is required) before signing; `recover-egress` answered `EGRESS_REVOCATION_UNCONFIRMED` with the helper's `AUTHORIZATION_DENIED`, and the helper logged `epoch witness: kernel reboot not established`. The hold stayed.
- Reboot: boot `6deaa2d7…` became `d39d0bd8…`; the namespace, underlay table and socket were gone, and `egresslab-lab-recover` found nothing.
- Recovery: a third epoch `helper_d5d0f8c0…` started; `release-egress` still answered `INVALID_EGRESS_RELEASE`, and `-approve recover-egress` released the hold in 0.3 s with a `RecoverRetiredGenerationV1` receipt naming the crashed epoch as `original_helper_id`, the new one as `helper_id`, both boot IDs and `generation_retired: true`; `state` was `released`, and `activation_allowed` and `network_ready` were `false`. The journal grew from 14326 to 15385 bytes and listed no hold; a second `recover-egress` answered `EGRESS_RESERVATION_NOT_FOUND`.
- Lifecycle afterwards: a new lab and tunnel; `reserve-egress`, 10 s after connecting, held the same address for the new epoch, and `release-egress` released it with a normal `RevokeEgressLeaseV1` receipt (no boot IDs). Journal: 17066 bytes.
- No downgrade: a controller built from `e958131` answered `RESERVATION_JOURNAL_CORRUPT` at byte 14326, the recovery's release frame, on `list-reservations`, while the new build listed the journal normally.
- After: `delete-lab`, no labs, `egresslab-lab-recover` found nothing, the helper stopped and the vault stage revoked; the ledger held 7 witnesses over 3 boots and one runtime, with a valid checksum.

Limitations:
- Recovery trusts the guest: a cloned VM, a restored snapshot or root in the runtime is outside the guarantee.
- A helper restarted without a reboot, a hold whose generation the backend contradicted and a hold made before Step 31E.3a stay unreleasable.
- Only Lima ran it; WSL2 and native Linux did not.

Application networking remained disabled.

### Continuous egress monitoring smoke test (Step 32)

Environment:
- Host OS: macOS 15.3.2 (arm64), Go 1.25.1; tested commit `195919a` with this step's changes.
- Lima instance: `egresslab` (runtime A; Ubuntu 24.04.5, kernel 6.8.0-147-generic, arm64) with the first config staged for `profile_98e0aaeb5ef3564c`. Only the helper was replaced (sha256 `f7a25348…`, `-trimpath`, `CGO_ENABLED=0`); the controller CLI, helperctl and probe worker are the Step 31E.3 builds.

Tests:
- macOS: `go vet` (darwin, linux), `go test -race ./...`, `go test -race -count=50 -run '^TestEgressMonitor'` and `go build` (darwin, linux) passed.
- Linux (the cross-compiled test binaries of `internal/agent` with its test data and sources, `internal/helperipc` and the helper, run as the normal user): passed, and `-count=50` of `^TestEgressMonitor` passed.
- The monitor tests cover a renewal that leaves the original evidence, receipt and reservable state untouched; a busy lifecycle (no probe, no renewal); a changed address, a source disagreement, a failed probe, a wrong or drifted generation, a changed policy and expired health, each faulting the lab and dropping the prepared lease, with the generation retired (and `release-egress` confirmable) only after a confirmed, uncontradicted cleanup; an old monitor leaving a new generation alone; and a stalled log sink. Drift is covered only by the fake backend.

Real run:
- Before: no hold, no helper, and the stage revoked in Step 31E.3, so the config was staged again.
- The helper started at 14:16:49 (guest time). `reserve-egress`, 10 s after `connect-tunnel`, prepared egress A as `reservation_94ec6ade…` on `tunnelgen_bf491829…` (14:17:17 to 14:17:21); the original evidence was observed at 14:17:19 and the prepared lease expired at 14:18:18.
- Monitor: `Egress monitor healthy` at 14:17:44, 14:18:07, 14:18:31, 14:18:54, 14:19:18, 14:19:41 and 14:20:04, every 23 to 24 s, all with the same reservation, generation and address; four of them after the original evidence had expired. No monitor fault occurred.
- At 14:19:41, right after a healthy line: `verify-lab` answered `tunnel_configured`, `list-reservations` showed the same reservation, address, generation and helper epoch, `multi-probe-target` the same generation, and `network_ready` stayed `false`.
- At 14:20:04, right after a healthy line, `-approve release-egress` released it with a normal `RevokeEgressLeaseV1` receipt (`generation_retired: true`); no `LAB_BUSY` occurred. Journal: 17066 to 18747 bytes.
- After: `delete-lab`, no labs, `egresslab-lab-recover` found nothing; no healthy line followed the release through 14:21:04 (more than two intervals); the helper then stopped cleanly and the vault stage was revoked.

Limitations:
- The monitor loop and its start and stop wiring are covered only by this run; drift only by the fake backend.
- No probe failed, so the new worker reason codes were not observed.
- While a monitor probe runs, release and disconnect answer `LAB_BUSY` and must be approved again; teardown has no priority.

Application networking remained disabled.

### Kernel traffic gate test (Step 33)

Environment:
- Host OS: macOS 15.3.2 (arm64), Go 1.25.1; tested commit `7356812` with this step's changes.
- Lima instance: `egresslab` (Ubuntu 24.04.5, kernel 6.8.0-147-generic, arm64, nft 1.0.9). No VPN, reservation or managed lab was used, and no managed namespace's firewall was touched; the helper was not reinstalled. The dedicated user `egresslab-proxy` (UID 997) was created with `useradd --system --user-group --no-create-home --shell /usr/sbin/nologin`.

Tests:
- macOS: `go vet` (darwin, linux), `go test -race ./...`, `-race -count=20` of the gate and window tests, and `go build` (darwin, linux) passed.
- Linux (the cross-compiled test binaries of `internal/agent` with its test data and sources, `internal/helperipc` and the helper, run as the normal user): passed, including `TestManagedTrafficGateRealCapture` and `TestTunnelBackendOffersTrafficWindow` (the helper's backend wrapper exposes the gate to the lifecycle).

Real kernel run (two throwaway namespaces joined by a veth pair, the client side named `wg0`, 192.0.2.1 and 192.0.2.2, no default route, so no Internet): the client namespace got exactly `sealLabRules` and the script of `managedTrafficRules(997)`, both written out by the code; a TCP and UDP echo server ran in the peer namespace, and the clients ran through `setpriv` with no supplementary groups.

| Test | Result |
|---|---|
| Gate not open, proxy UID, TCP | blocked (timeout) |
| Gate active, proxy UID, TCP | allowed (echo) |
| Gate active, another UID (999), TCP | blocked |
| Gate active, root, TCP | blocked |
| Gate active, IPv6 TCP | blocked |
| Gate active, UDP | blocked (`EPERM`) |
| Gate active, TCP 53 and 853 | blocked |
| New connection 10.4 s after opening | blocked |
| Connection established while active | after expiry, data the server pushed never arrived, and data the client sent never reached the server |
| Stale flow: UID 999 connected through a temporary unmarked permit (like a probe window), removed before the gate opened | data the server pushed while the gate was open never arrived |
| Gate removed by its handles | no gate object left; the ruleset was byte-identical to the sealed one before the gate; still blocked |

- Review found that the first input permit (any established TCP on `wg0`) also admitted flows opened before the gate. With that permit, the stale-flow row failed: the push **arrived**. The permits now mark admitted connections (`ct mark set`) and accept only marked replies; with them, every row above passed. The first permit passed every other row in two earlier runs.
- The readbacks of the final run while active, after expiry and after removal are the test data `nft-lab-traffic-active.json`, `nft-lab-traffic-expired.json` and `nft-lab-traffic-closed.json`; nft 1.0.9 printed the permits exactly in the expected canonical form (the UID and the mark as numbers, the mark statement as `mangle`), and the expired set had no `elem`. The temporary permits of the stale-flow test used handles 13 and 14, so the gate's are 15 and 16.
- After: both namespaces deleted, and `egresslab-lab-recover` found nothing.

Limitations:
- The gate ran with the code's scripts but not through `WithTrafficWindow` on a live managed tunnel: no caller exists yet, and its open, verify and close sequence is covered by the fake kernel with the real captures.
- No helper crash or hang was simulated while a gate was open; the expiry itself is the kernel's and was observed.

Application networking remained disabled.

### SOCKS5 proxy smoke test (Step 34)

Environment:
- Host OS: macOS 15.3.2 (arm64), Go 1.25.1; tested commit `145f06b` with this step's changes.
- Lima instance: `egresslab` (Ubuntu 24.04.5, kernel 6.8.0-147-generic, arm64, nft 1.0.9), with the first config staged for `profile_98e0aaeb5ef3564c`. The helper, helperctl and `egresslab-proxy-dial` (in `/usr/local/bin`) and the controller CLI were built from this tree; the helper ran with `-enable-proxy -proxy-uid 997 -proxy-gid 987` (`egresslab-proxy`).

Socket handoff in the kernel (two throwaway namespaces as in Step 33, with public-format addresses 11.0.0.1 and 11.0.0.2 and no default route; a scratch test, run as root, called `dialInNamespace` with the installed worker, the code's gate scripts and its verifier):
- With the gate closed the worker could not connect. With it open, the socket was handed over in 0.01 s and `ip netns pids` was empty afterwards.
- A gate for UID 999 did not pass the UID 997 socket: `meta skuid` still matches the creator after `SCM_RIGHTS`. A probe window for another destination did not pass it either.
- Cadence, with a server that pushes every 200 ms while the client stays silent: with 6 s open and 17 s closed (the Step 33 cadence), **no data arrived in four windows** after the first close; with 8 s/4 s, 6 s/6 s and 6 s/10 s, data resumed in every window (after about 2.6 s, 0.6 s and 3.3 s). A client writing every 500 ms recovered within 0.32 s even at 6 s/17 s. Windows therefore chain to the monitor's renewal deadline now (the user's choice), so the gate closes only while the monitor probes.

`limactl shell` as a stream transport: 1 MiB of random bytes went through unchanged, and closing stdin reached the guest as EOF. A killed `limactl` left the guest process running with no EOF (still there 12 s later), and closing stdout, even with stderr, in the guest did not reach the host while the process lived; hence the framing in both directions.

Tests: on macOS `go vet` (darwin, linux, windows for the controller), `go test -race ./...` and `go build` passed for both modules, including the SOCKS5 protocol tests (wrong password, no authentication, fragmented greeting, BIND, UDP ASSOCIATE, domain names, IPv6, port 0, a refused destination, a failed dial, shutdown, a stream ended in the runtime, an idle client after the destination's FIN), the transport (binary data over several frames, FIN, END, refusal, an invalid ack, cancellation) and helperctl's stream mode (an upload after the destination's FIN). On Lima the cross-compiled test binaries of `internal/agent`, `internal/helperipc`, `internal/helperauth`, the helper and helperctl passed, and three runs of the helper's stream tests (an echo across windows, a replay, an expired health, a forged destination, a failed dial, a disabled proxy, a release closing the stream, a replaced stream, an abandoned request, a wait out a busy lifecycle).

Real run (the egress address is compared, never printed):
- `serve-socks` listened on `127.0.0.1:1080` only, with `network_ready: false`.
- Through `curl -4 --socks5` (local name resolution, certificate verification on), `https://api.ipify.org` returned the reserved address (egress A) every time; the first request of a new stream took 2.3 to 11.1 s, later back-to-back requests about 2 s each.
- Refused as expected: a wrong password (RFC 1929 failure); `1.1.1.1`, TCP port 53 and `192.168.1.1` (reply 2, not allowed); a domain name through `--socks5-hostname` (reply 8).
- A download of `https://proof.ovh.net/files/100Mb.dat` limited to 150 KB/s ran 400 s (curl's own limit) and received 61.6 MB at a steady rate across 18 monitor checks, with one stall of about 24 s (t=61 to 83 s) that began well before a check; no monitor fault. `speed.cloudflare.com` answered 403 to the VPN address.
- `kill -KILL` of `serve-socks` during a download: curl got a partial file, the orphaned `limactl` forwarded the controller's closed stdin as EOF, so helperctl exited at once; a restarted `serve-socks` served a new request in 5.5 s.
- `-approve release-egress` during a download: released in 0.5 s (the stream was preempted), with a normal `RevokeEgressLeaseV1` receipt and no hold left; the lab went back to sealed. curl then drained about 3.3 MB already buffered between the helper and its rate-limited reader and ended with a partial file; a new CONNECT answered a general failure (`reservation is not held`).
- Found and fixed during the run: the first CONNECT answered `LAB_BUSY` while the monitor probed (an authorized request now waits up to 5 s for the lock), and back-to-back clients were reset while the previous stream still closed through the tunnel (a client now waits up to 10 s for the slot; closing a stream no longer blocks it).
- After: `serve-socks` stopped on SIGINT (exit 0), `delete-lab`, `egresslab-lab-recover` found nothing, the helper stopped and the stage was revoked. The helper logged 32 healthy checks, no fault and no dial error. Journal: 18747 to 22105 bytes (two holds, two releases).

Limitations:
- One stream per runtime, IPv4 only, no domain names; traffic pauses at each monitor check, and a rate-limited reader saw one 24 s stall (most likely zero-window probes backing off while the gate was closed).
- WSL2 and native Linux did not run it; the handoff harness is a scratch test, not part of the tree.
- The last fixes (the lock wait, the client slot wait, the non-blocking close) came after the review.

Application networking as a whole remained disabled.

### Endpoint integration test on two runtimes (Step 35)

Environment:
- Host OS: macOS 15.3.2 (arm64), Go 1.25.1; tested commit `3613cdb` with this step's controller changes. The helpers, helperctl and workers are the Step 34 builds, installed in both instances (the same SHA-256 in each); `egresslab-b` was upgraded to them and got the `egresslab-proxy` user.
- Route A: `egresslab`, the first config, `profile_98e0aaeb5ef3564c`, endpoint on port 1080. Route B: `egresslab-b`, the second config, `profile_3b12e9450758a345`, endpoint on port 1081. One reservation authority for both.

Tests: on macOS `go vet` (darwin, linux, windows), `go test -race ./...` and `go build ./...` passed, including `TestServeEndpointArguments` (approval, arguments, runtime flags refused), `TestEndpointPlanLifecycle` (no hold, resolution, release) and `TestEndpointPlanRefusesOtherEndpoints`.

Real run:
- Both routes reserved, prepared and distinct: egress A (route A) and egress B (route B).
- The two endpoints were created through the HTTP API (`POST /api/v1/endpoints`, as the desktop does); they stayed `draft`, and the API's start answered 409. `serve-endpoint` served each from its stored configuration, with no runtime or reservation given, on `127.0.0.1` only.
- Two listeners started at the same moment: the second answered `RESERVATION_BUSY` at start (the authority's non-blocking lock) and was started again.
- Concurrent requests to `https://api.ipify.org` through both endpoints, six rounds: 11 of 12 matched their own reserved address, and the two addresses always differed. The twelfth (round 1, A) was refused because its per-CONNECT check found the shared journal locked by B's (`egress reservation registry unavailable`); the same happened to one of two downloads started together. No CONNECT ever used the other route's address.
- A rate-limited download through B ran 45 s at the expected rate while a wrong password was refused on A.
- Releasing A during a download through A: released in 0.5 s; B still matched its address; a new CONNECT on A was refused (`reservation is not held`).
- A new tunnel generation and hold for profile A (the same address, a new reservation): the running A listener refused it (`endpoint binding changed; restart it with a new approval`); restarted with a new approval, it served the new reservation, matching, while B kept its own.
- After: both listeners stopped on SIGINT, every hold released, both labs deleted, `egresslab-lab-recover` found nothing in either instance, the helpers stopped and both stages revoked. Journal: 22105 to 27138 bytes. The two endpoint definitions stay in the controller state.

Limitations:
- In this run, concurrent CONNECTs on two listeners collided on the journal's exclusive lock and failed; nothing retries.
- After this run, from the Codex review: journal reads (opening the authority, listing, lookups) take the lock shared, so listeners no longer block each other; only a concurrent write (reserve or release) still makes a CONNECT or a start busy. The per-CONNECT check moved after the helper call and the mint, right before the capability is sent, and the journal is read once instead of twice (the hold through the mint; endpoint, binding and trust from the controller's files). A later hold on the same helper keeps the binding, so it is now refused by the mint (`reservation is not held`) rather than as `endpoint binding changed`. Tests: `TestReservationAuthorityReadersShare`, `TestServeEndpointRevalidatesEachConnect` (the endpoint deleted during the helper call: no capability sent; it fails with the check moved before the call) and the later hold in `TestEndpointPlanLifecycle`. Re-run on Lima in the next test (several streams per runtime).
- The checks resolve names on the host (curl's `--socks5`): they prove the data plane, not DNS isolation.
- Windows was not tested in this run; see "Windows and WSL2 run (Step 35)".

Application networking as a whole remained disabled.

### Several streams per runtime on two runtimes (Step 35)

Environment:
- Host OS: macOS 15.3.2 (arm64), Go 1.25.1; commit `36f2e88`. The helper, helperctl, `egresslab-proxy-dial`, the probe worker and `egresslab-lab-recover` were built from it with `-trimpath` and `CGO_ENABLED=0` and installed in both instances (the same SHA-256 in each; helper `7e4de451…`); the controller CLI was built from it on macOS.
- Routes as in the endpoint test above: A on `egresslab` (first config, endpoint on port 1080), B on `egresslab-b` (second config, port 1081), one reservation authority. Both configs were staged through a private `/dev/shm` directory, removed after the import.

Tests: on macOS `go vet` (darwin, linux, windows), `go test -race ./...` and `go build` passed for both modules; the helper's Linux tests ran in `egresslab` (no `-race`: no cgo in the VM), the proxy tests five times in a row. New: `TestProxyStreamsShareWindows` (two streams across several windows; the last one ends them), `TestProxyStreamLimit` (a ninth stream refused before its capability is consumed, then accepted once one ended), `TestProxyStreamFirstRequestsJoin` (two first requests at once, the keeper's windows longer than the lock wait), `TestProxyStreamClosedByRelease` (three streams; the lab ends `sealed`, not faulted), the hanging dial among the refusals (it gives up before the window's deadline), `TestProxyPlaneQueue` and, in the controller, `TestServeEndpointConcurrentClients` (three CONNECTs reach the transport at once). The fake traffic window now fails, as the real gate does, when its run outlives the window or the window is cancelled. Each of the three fixes from the first review (windows on the helper's own context, the dial deadline, the plane recheck while waiting) was checked by reverting it: the matching test failed.

Real run:
- Phase 1 changes, re-run first: both listeners started at the same moment and both served (the earlier run had answered `RESERVATION_BUSY`); six concurrent rounds through both endpoints: 12 of 12 matched their own reserved address, always distinct, no listener error.
- Ten CONNECTs at once through A: 10 of 10 matched, in 4 s (eight served at once, the rest waited for a slot).
- A download through A limited to 150 KB/s for 45 s, while six batches of three new CONNECTs arrived on the same endpoint: 18 of 18 matched, and the download kept its rate (448 KiB per 3 s sample from its start to curl's 45 s limit, 6.98 MB); no new stream interrupted it.
- Releasing A while three downloads ran through it: released in 0.4 s with `generation_retired: true`, and the lab ended `sealed`, not faulted. The three downloads were cut (partial files); curl went on reading what was already buffered on the host (about 3.8 MB per stream in the ssh channel and the sockets) for another 22 s at its rate limit, though the tunnel was gone. B still matched; a new CONNECT on A was refused (`reservation is not held`).
- A new tunnel generation and hold for A on the same helper (the same address and epoch, a new reservation): the running listener refused it with `reservation is not held`, as the tests predicted; restarted with a new approval, it served the new reservation (4 of 4 matched), while B matched 4 of 4, and both together stayed distinct.
- Helper logs: 8 healthy checks on A and 11 on B, no fault, no dial error.
- After: both listeners stopped on SIGINT, every hold released, both labs deleted, `egresslab-lab-recover` found nothing in either instance, the helpers stopped and both stages revoked. Journal: 27138 to 32173 bytes.

Second review of commit `36f2e88`, fixed after the run above:
- A capability is consumed when the request arrives, not in the window, so a long wait for a window (a monitor check) cannot outlast its 30 s lifetime; nothing retries.
- A stream whose connection to helperctl is gone entirely ends even if the destination neither sends nor reads (the socket's hang-up, polled every 250 ms while the download runs); a half-close alone keeps the download. Before, such a stream kept its slot until the destination closed or 30 minutes passed.
- A cancelled plane admits and dials nothing more; every caller that closes the streams waits until their sockets are closed; a request waiting when a window fails reports that failure, not `AUTHORIZATION_DENIED`; the tests' timing overrides are copied into each keeper.
- New tests: `TestProxyStreamPeerHangup`, `TestProxyDialAfterPlaneEnded`, `TestProxyStreamWindowFailure`; reverting the hang-up watch, the dial check or the keeper's failure precedence made the matching test fail.
- Short run on runtime A with that build (helper `b2ca9d92…`): 10 of 10 concurrent CONNECTs matched in 9 s (the first monitor check ran in the middle of it); a 150 KB/s download kept 448 KiB per 3 s while three batches of three CONNECTs matched (9 of 9); after six downloads were killed mid-transfer, eight concurrent CONNECTs all matched (their slots were free); releasing A with two downloads running took 0.4 s, the generation was retired, the lab ended `sealed`, and a new CONNECT was refused (`reservation is not held`). The helper logged 4 healthy checks, no fault and no dial error.

Third review (of those fixes) and a review of the release path, fixed:
- A release waiting for the lock could lose it to a new CONNECT that started a new plane, whose first window outlasts the 5 s wait. Now new requests are refused with `LAB_BUSY` while a release waits, and the release cancels any plane on every poll. `TestProxyStreamRefusedWhileReleaseWaits` (a request during the wait answers at once, and the release gets the lock) answered after 5 s with the old code.
- A wall-clock rollback observed after a request arrived refuses it before its dial (`Verifier.ClockSafe`, tested in `helperauth`).
- The hang-up is watched from the start of the stream, so a client that leaves while its upload is stuck on a destination that no longer reads frees its slot (`TestProxyStreamHangupDuringUpload`, which fails with the watch started after the upload).
- A request waiting for a failed window waits for the keeper's reason until its own deadline, then answers `STATE_UNCERTAIN` (`TestProxyPlaneFailure`).
- Final run on runtime A with the final build (helper `6fe5b715…`, installed in both instances): 10 of 10 concurrent CONNECTs matched in 5 s (again with a monitor check in the middle). With three CONNECTs at a time arriving in a loop and two downloads running, the release took 0.4 s, retired the generation and left the lab `sealed`. The four rounds started earlier matched (12 of 12); the three requests already at the helper when the release came were refused (`LAB_BUSY`), and every later CONNECT was refused by the controller (`reservation is not held`, 168). The helper logged no fault and no dial error.
- Cleaned up the same way after each run (listener stopped, holds released, lab deleted, nothing for `egresslab-lab-recover`, helpers stopped, stage revoked); journal 35535 bytes. Codex did not review this last round; two earlier passes were cut off by the reviewer's content filter or by a commit during the review and were run again.

Limitations:
- Traffic still pauses at each monitor check (the next part of Step 35).
- A window admits new dials only in its first part (while 6 s of it are left), so a stream that arrives later waits for the next window, up to about 4 s (not measured separately).
- After a release, a client may still read data that was already buffered on the host; nothing new crosses the tunnel.
- The checks resolve names on the host: they prove the data plane, not DNS isolation.

Application networking as a whole remained disabled.

### Windows and WSL2 run (Step 35)

Environment:
- Host OS: Windows 11 Pro (10.0.26300), Go 1.26.2; commit `412aa23` with this run's controller fixes. WSL2 Ubuntu 22.04, Linux 6.6.87, nft 1.0.2.
- The helper, helperctl, `egresslab-proxy-dial`, the probe worker and `egresslab-lab-recover` were built from `412aa23` and installed in `/usr/local/bin` (helper `9b74d7d3…`). The controller CLI and the HTTP controller were built on Windows and reached the helper through `wsl.exe`.
- The reservation authority was the real one in `%APPDATA%\EgressLab` (DPAPI key), with the controller's `state.json` and `runtimes.json` next to it.
- One route: the multi-source helper with the proxy enabled, `profile_156714f52695b619`, and one endpoint on port 1080 created through the HTTP API.

Tests:
- On Windows, `go vet` (windows, linux, darwin) and `go test ./...` passed for both modules with Go 1.26.2 and 1.23.2: 478 controller and 1014 network-agent tests and subtests.
- The shared journal lock tests passed 20 times in a row: `TestReservationAuthorityReadersShare`, `TestReservationAuthorityBusy` and the subprocess lock tests.
- Windows has no C compiler here, so `-race` ran in WSL for both modules.
- New: `TestStateFilesReplaceWhileRead`. Four readers load both state files the way each CONNECT does, while the test creates and deletes endpoints and saves the runtimes. It runs 3 s in `%TEMP%` unpaced and 3 s under the user config directory at about 100 saves a second. It allows no failed save or read, and no read that sees an empty state.
  - Before the retries existed, it failed when the reader's delete sharing or the POSIX rename was reverted. With the retries, it no longer catches either.
  - It creates, and then removes, a temporary directory under `%APPDATA%`.
- New: `TestStateFileReplacedWhileOpen`. A reader holds its handle while a save replaces the file; the save must finish within 1 s, and the reader still reads the old content.
- New: `TestStateFileRetriesWhileHeld`. Another handle holds the file without sharing, as a scanner can; a read and a replace succeed once it closes. A file that really is missing is still reported as missing.
- New: `TestStateFileMissingBriefly`. The name appears 50 ms after a read starts, and the read returns the file; the test raises the missing-file budget so that it does not depend on scheduling.
- Mutation checks, one at a time, each caught by exactly one of the three deterministic tests:
  - the reader without delete sharing, and `os.Rename` instead of the POSIX rename: caught by `TestStateFileReplacedWhileOpen`;
  - no read retry, and no replace retry: caught by `TestStateFileRetriesWhileHeld`;
  - no missing-file retry: caught by `TestStateFileMissingBriefly`.
- The four state-file tests passed 20 times in a row.

Real run (the egress address is compared, never printed):
- `wsl.exe` as a stream transport: random binary data went through unchanged, and closing stdin reached the guest as EOF. Unlike `limactl`, killing `wsl.exe` ended the guest process.
- The helper started with the multi-source probe and the proxy, and committed its epoch witness.
- `probe-egress-multi` succeeded at the first attempt (3.4 s); it was the first probe of the session.
- `reserve-egress` held and prepared the address in 4.2 s. The monitor reported healthy throughout: 98 checks, all for this hold. The helper log had no fault or error line.
- The traffic gate (`ct mark`, `meta skuid`) worked on nft 1.0.2. Through `serve-socks` on `127.0.0.1:1080`, requests to `https://api.ipify.org` returned the reserved address: 6 of 6, then 2 of 2.
- Refused as expected: a wrong password (authentication); `1.1.1.1` and TCP port 53 (reply 2); a domain name (reply 8).
- `serve-endpoint` served the same reservation for the API-created endpoint. The first request took 12 s, later ones about 1.3 s.
- API churn: a CONNECT loop ran through `serve-endpoint` while the HTTP API created and deleted endpoints as fast as it answered.
  - With the `412aa23` builds: 9 saves failed (`Access is denied` on the rename), and 3 CONNECTs were refused because `state.json` was being used by another process.
  - With delete-sharing reads and the POSIX rename: no CONNECT failed, but saves under `%APPDATA%` still failed now and then.
  - With the final build: in 60 s, 14414 saves with none failed, and 21 of 21 CONNECTs matched.
- `-approve release-egress` with the helper up: released in 0.5 s with `generation_retired: true`. The list was empty and the monitor stopped.
- After:
  - The endpoint was deleted through the API. `state.json` was identical to before the run; `runtimes.json` differed only in the binding's `updated_at`.
  - `disconnect` (`sealed`), then `delete-lab`; `egresslab-lab-recover` found nothing.
  - No namespace, underlay table, probe or proxy process was left, and the helper stopped.
  - Journal: 1772 bytes (one hold and its release).

Found and fixed during the run:
- State files on Windows (the pending check from the Codex review):
  - Go's `os.ReadFile` opens a file without delete sharing, and `os.Rename` (`MoveFileEx`) refuses to replace a file that another process has open. A save during a CONNECT's read therefore failed with `Access is denied`, and a CONNECT during a save failed with a sharing violation.
  - In a standalone reproduction with four readers, about 90% of saves failed; at a realistic rate, a few did. Delete sharing on the read side alone was not enough.
  - Fix: readers now open with delete sharing. Saves rename through `SetFileInformationByHandle(FileRenameInfoEx)` with `POSIX_SEMANTICS`, which replaces the name even while readers hold the old file. Where that is unsupported, saves fall back to `os.Rename`.
- Under `%APPDATA%`, where the real files live, a filesystem filter still refused some renames:
  - When saves with new content came at about 250 to 300 a second, `SetFileInformationByHandle` answered `Access is denied`, sometimes for several seconds.
  - Both files could still be opened for delete. The Restart Manager named no process holding either, except once `System` (PID 4) on the target. The likely filter is Defender, which runs behavior monitoring.
  - It did not happen in `%TEMP%`, with unchanged content, or at about 130 saves a second or fewer.
  - A read during a replace sometimes found no file at all, which `NewStore` and `LoadRuntimeState` would have taken for an empty state.
  - Fix: a save retries such a refusal for up to 5 s. A read retries a sharing violation or a refusal for 250 ms, and a missing file for 25 ms.
- A destination refused by policy was logged as `destination not allowed` followed by `invalid reservation release evidence`. It now has its own error (`ErrProxyDestinationNotAllowed`) and logs one line.

Limitations:
- The retries bound the filter's refusals; they do not remove them. At the unpaced rate, refusals longer than 5 s were observed: two consecutive saves each refused for their whole 3 s retry loop. A refusal that long still fails the save; the API answers an error and keeps the previous definition.
- `-race` has not run on the Windows-only code (no C compiler on that machine).
- The checks resolve names on the host: they prove the data plane, not DNS isolation.
- Native Linux has not run the proxy or the endpoints.

Application networking as a whole remained disabled.

### Monitor overlay and isolated DNS on Windows and WSL2 (Step 35)

Environment:
- Host and runtime:
  - Windows 11 Pro, Go 1.26.2; commit `f66b4d5` with this step's changes.
  - WSL2 Ubuntu 22.04, Linux 6.6.87, nft 1.0.2.
- Helper binaries:
  - The helper, helperctl, the workers and `egresslab-lab-recover` were built from the working tree and installed in `/usr/local/bin`.
  - The `412aa23` builds are backed up in `/root/egresslab-bin-backup-412aa23`.
  - Runs 1 and 2 used helper `2d07fa63…`. Run 3 used helper `db96d0b3…`, which adds the check timing and the overlay's opening budget.
- The controller CLI was built on Windows. Build `87a19874…` was used from the second half of run 2 on; it has the resolver fixes.
- The reservation authority was the real one in `%APPDATA%\EgressLab`.
- One route: `profile_156714f52695b619`, with an endpoint on port 1080 created through the HTTP API.

Kernel check in throwaway namespaces (nft 1.0.2, root, both namespaces created and deleted by the check):
- The lab side was a veth named `wg0`; an echo server ran in a second namespace.
- With the seal and the gate open, a client of UID 998 got its echoes.
- With the gate closed (3.2 to 5.25 s), nothing came back.
- When the overlay and a probe window opened in one transaction, the marked connection resumed at once. It ran until the overlay's element expired 10 s later.
- During the overlay, new connections of UID 998 and of UID 999 timed out.
- The readbacks (open, overlay expired, closed) are now `testdata/nft-lab-monitor-overlay-*.json`.

Tests:
- New in the agent and helper:
  - `TestMonitorOverlayRules`.
  - `TestMonitorOverlayRealCapture`: the real captures.
  - `TestMonitorOverlayRejectsDrift`: wrong UID, a marking output permit, wrong order, a foreign set, a gate permit beside the overlay, and other drift.
  - `TestMonitorOverlayEligible`.
  - `TestMonitoredProbeWindow`: the composite script, the close by handle, ineligible overlays, the opening deadline, an expired probe window, a foreign UID, an unconfirmed close.
  - `TestManagedMultiProbeWithOverlay`: an overlay in every window, none after the streams end, a changed address stopping at the first source.
  - `TestEgressMonitorTrafficOverlay`: offered only for running streams of the monitored reservation, with the keeper's UID and the old health.
  - `TestEgressMonitorDriftClosesStreams` and `TestEgressMonitorDueWhenWindowsEnd`.
  - `TestTunnelBackendOffersMonitorOverlay`.
- Changed: two sticky-IP tests now expect one window fewer and `ErrManagedStickyIPChanged`.
- New in the controller:
  - `TestIsolatedResolver`: answers, aliases, private and reserved addresses, loops, status and size limits, redirects, certificates, invalid names.
  - `TestIsolatedResolverBuiltInRoots`, `TestIsolatedResolverWaitsForStreamExit`, `TestIsolatedResolverStalledHandshake`, `TestIsolatedResolverStreamEndsDuringQuery`.
  - `TestIsolatedResolversKeepTheirRoutes`: two routes resolving at once, each through its own streams. This is the only coverage of two runtimes here.
  - `TestConnectByDomainName` and `TestDomainRefusals`.
- Mutation checks: each of 15 safety mutations, applied one at a time, failed a test. Among them: an overlay that marks, ignoring liveness or health, no sealed check after the strips, a strip taking any set, no opening deadline, no early stop on a changed address, an overlay without streams or for another reservation, the interval-only check timing, a resolver that keeps its stream, follows redirects or accepts private answers, and DNS ports allowed by name.
- On the final code:
  - on Windows, `go vet` (windows, linux, darwin) and `go test ./...` passed with Go 1.26.2 and 1.23.2: 538 controller and 1058 network-agent tests and subtests;
  - `-race` in WSL passed for both modules. It had caught one data race in a new test (a relay left running past its test), which is fixed.

Real run: three holds, each released. Addresses are compared, never printed.
- Run 1 was faulted by my own capture.
  - `tcpdump` ran inside the lab namespace, and the monitor's process inventory refused it ("lab namespace is busy").
  - The tunnel was removed, and the hold released with `generation_retired: true`.
  - No process may run in a lab namespace. The later captures used `sniff.py`, which opens a packet socket in the namespace and moves its process back to the root namespace. A plain `tcpdump` watched ports 53 and 853 in the root namespace.
- Run 2 (helper `2d07fa63…`):
  - Names resolved by the proxy (curl `socks5h`) all came out at the reserved address:
    - `api4.ipify.org` 3 of 3 and `ipv4.icanhazip.com` 3 of 3, then 8 of 8 concurrent, with no `LAB_BUSY`;
    - after the resolver fixes, `api4.ipify.org` 3 of 3, `ifconfig.co` 3 of 3, and 8 of 8 concurrent.
  - The Windows DNS cache held none of these names, before or after.
  - Captures over the whole run:
    - root namespace: 0 packets on ports 53 or 853;
    - lab namespace: 24579 packets, all on `wg0`, with 0 IPv6 and 0 on ports 53 or 853;
    - 511 packets with `8.8.8.8:443`, of which 33 SYNs, one per proxied name lookup.
  - One kept-alive connection, 300 small requests at 3 a second for 4 minutes:
    - all 300 matched; median 0.64 s, p95 1.87 s, maximum 18.0 s; 31 requests took over 1 s;
    - the long ones began about 7 s before each check. The keeper stops opening windows 14 s before the renewal deadline, but the check came only at the routine interval, about 8 s later. TCP's backoff stretched that gap to 8 to 18 s. During the probes themselves, the overlay carried the connection.
  - A 130 s download at 150 KB/s averaged 118 KiB/s, with stalls of 22 s and 5 s. The transport's buffers hide shorter pauses in this measure.
  - Release during three downloads:
    - released in 0.7 s with `generation_retired: true`; the lab ended `sealed`;
    - the downloads drained about 0.8 MB already buffered, then ended (curl 56);
    - a new name lookup was refused (`reservation is not held`).
- Run 3 (helper `db96d0b3…`, with the check due when the windows end):
  - On one connection, 300 requests all matched: median 0.32 s, p95 0.85 s, maximum 2.8 s; 7 took over 1 s.
  - Checks came about every 17 s.
  - A 130 s download at 150 KB/s averaged 151 KiB/s, with no stall of a second or more across eight checks.
- After:
  - The endpoint was deleted, and `state.json` was identical to before.
  - The `runtimes.json` binding names the last lab's namespace and helper epoch, as `connect-tunnel` leaves it.
  - `disconnect` and `delete-lab` ran, and `egresslab-lab-recover` found nothing.
  - The helper stopped, with no namespace or table left.
  - Journal: 1772 to 6815 bytes (three holds, three releases).
  - Helper log: 60 healthy checks; the only fault was run 1's.

Found and fixed during the step:
- From Codex's review:
  - The resolver used the platform TLS verifier, which may fetch certificates over the host's network. It now uses built-in roots.
  - The DNS stream's slot was still busy when the CONNECT followed. The resolver now waits for the runtime process to exit.
  - An overlay left with milliseconds to open could fault the generation. Eligibility now requires a 2 s opening budget.
  - A dial could race the HTTP client's cancellation. The stream is now opened before the client starts.
  - A failed lookup could miss its reply near the deadline, and an empty name got none. Both are fixed.
  - Reserved answers (CGNAT and others) were taken before a public one. They are now skipped.
  - The alias walk stopped one alias short, and let an early address bypass a bad alias. Both are fixed.
  - Two tests could pass vacuously. Both are fixed.
- From the real run: the gate gap before each check. While streams run, the check is now due as soon as no window may open.
- From Codex's second review, after the real run (unit tests and mutation checks only; no real run used these builds):
  - A check slower than about 16 s would have run again at once, and so on back to back. A check that ended past the windows' end now keeps the routine schedule.
  - No check now starts while an authorized release waits for the lock.
  - An answer listing a probe source (such as `1.1.1.1`) before an allowed address failed the CONNECT. The resolver now skips answers the mint would refuse.
  - A name with an alias also passed with a malformed or IPv6 address record, or with the same CNAME twice. It is now refused.
  - The resolver waited for the stream's process even after a failure. It now waits only after an answer, and only while its caller's context lasts. `serve-socks` passes the listener's context, so a client that leaves does not shorten the wait.
  - Codex's third look found that a release could start waiting between the monitor's check of it and the lock. The monitor now checks again once it holds the lock.
  - Three tests were added:
    - `TestDoHRootsVerifyServedChain`, which checks the chain dns.google served on 2026-11-26, recorded in `testdata`;
    - a dial that completes only after cancellation;
    - a failure reply after the original handshake deadline.
  - Each of these eight fixes, reverted one at a time, failed a test.
- A direct check of the final resolver against the real service resolved `example.com` and `www.github.com`, and `one.one.one.one` to `1.0.0.1` (skipping `1.1.1.1`).

Limitations:
- Short pauses remain:
  - between the last window and the overlay (up to about a second and the check's setup);
  - between the two sources' windows;
  - when a probe outlives the overlay's 10 s element.
- The helper releases a DNS stream's slot asynchronously.
- After a check slower than about 16 s, no window opens until the next check, as before Step 35, so new streams wait.
- A release that arrives during a check still waits for it, up to 5 s.
- The resolver is pinned to Google Trust Services' roots R1, R3 and R4; another CA fails closed.
- Google Public DNS sees the queried names, coming from the VPN's address.
- One runtime only on Windows; two runtimes resolving at once were covered by a unit test here, and ran later on two Lima runtimes (see "Release binaries on macOS and two Lima runtimes (Step 36)"). Native Linux has not run it.
- The captures show no traffic on DNS ports and no host lookup of the tested names. They do not exclude every conceivable leak.

Application networking as a whole remained disabled.

### Release build and release binaries on Windows and WSL2 (Step 36)

Release packages are built by `scripts/build-release.sh VERSION`, and officially by the manual GitHub Actions workflow "Release Build" (`.github/workflows/release.yml`, from `main` only). The workflow tests both modules, builds, verifies `SHA256SUMS` and uploads the archives as an artifact; it publishes no GitHub Release.

How the script works:
- It refuses a version that is not `vMAJOR.MINOR.PATCH[-PRERELEASE]`, a checkout with changes or untracked files, an existing `dist/VERSION`, and a missing tool (`git`, `go`, `tar`, `zip`, `sha256sum` or `shasum`, checked before anything is built).
- It builds with `CGO_ENABLED=0`, `-trimpath` and `-buildvcs=true`. The macOS Keychain store uses `/usr/bin/security`, not cgo, so the cross builds keep it.
- Archive hygiene:
  - tar headers carry uid and gid 0 and explicit modes (binaries 0755, the rest 0644), never the builder's user or a checkout's or Windows mount's modes; zip leaves out uid and gid (`-X`);
  - inherited `TAR_OPTIONS`, `ZIPOPT`, `ZIP` and `GZIP` are cleared, and macOS metadata files are suppressed;
  - every archive is checked against its exact member list, directories included, and for tarballs executable binaries and numeric owner 0, before anything is hashed.
- The output directory is reserved atomically, a symbolic link for `dist` is refused, and a failed build removes its partial output.
- The resolver's three trust roots are embedded by name, so an untracked file in their folder cannot end up in the binary.
- Output:
  - six controller archives (`egresslab-controller` and `egresslab-controller-lab` for Windows, macOS and Linux, amd64 and arm64; zip for Windows, tar.gz otherwise);
  - two Linux runtime archives (the agent, helper, helperctl, probe and proxy-dial workers, and `egresslab-lab-recover`);
  - `SHA256SUMS`.
- Every archive also holds `RELEASE-INFO.txt` (version, commit, role, OS, architecture), `LICENSE`, `README.md` and the three guides in `docs/`.
- `dist/` is ignored by git.

Trial build on 2026-11-26:
- Where and with what:
  - in WSL (Go 1.27.4, Info-ZIP 3.0), from a throwaway clone of `94ff972` with this step's files committed in the clone only;
  - the official build uses the Go that `go.mod` names.
- Refusals checked: an invalid version, an untracked file, and a second run into the same output.
- The build:
  - 24 binaries and 8 archives in 102 s; `sha256sum -c` passed, and so did the PowerShell check under "Installing a release" on Windows;
  - every binary has the right format and architecture (PE32+ x86-64 and Aarch64, Mach-O x86_64 and arm64, ELF x86-64 and aarch64);
  - the Unix binaries are executable;
  - the checkout was still clean afterwards.
- No archive holds a private key, a WireGuard config, a state file, a journal, a key file or a path from the build machine.
- The docs named two real VPN egress addresses from the Lima runs. Since this step they are "egress A" and "egress B".

Release binaries on Windows and WSL2 (the controller from `egresslab-controller-windows-amd64.zip`, the runtime from `egresslab-runtime-linux-amd64.tar.gz`):
- Setup:
  - The runtime archive's checksum was verified, and its six binaries were installed in `/usr/local/bin`, with no helper running and no hold.
  - The existing signing key, vault, trust record and reservation authority were kept; nothing was provisioned again.
  - `list-reservations` read the real authority; `runtime-status` reported the release helper reachable and authorized, and `helper-info` showed the trusted runtime ID.
- Lifecycle, with the user's approval for one hold:
  - `create-lab` and `connect-tunnel`; `probe-egress-multi` passed at the first attempt (3.0 s).
  - `reserve-egress` prepared the hold in 3.6 s.
  - An endpoint was created through the release HTTP controller (still `draft`), and the release `serve-endpoint` served it.
- Hostname requests (`socks5h`) all came out at the reserved address:
  - `api4.ipify.org` 3 of 3 and `ifconfig.co` 3 of 3;
  - `api4.ipify.org` 8 of 8 concurrent;
  - the Windows DNS cache held neither name, before or after.
- Kill switch, with a 50 KB/s download running, after the lab's `wg0` was taken down as root:
  - the lab had no route left;
  - three requests during the outage were all refused, and none was answered by any other path;
  - the lab was `faulted` 2 s later, when the keeper's next window found the tunnel changed;
  - the download ended (curl 56) after the data already buffered on the host;
  - a new request was refused, and the hold stayed in the journal.
- After the fault:
  - `release-egress` released the hold in 0.3 s with `generation_retired: true`;
  - the endpoint was deleted, and `state.json` and `runtimes.json` were unchanged;
  - `delete-lab` removed the faulted lab, and `egresslab-lab-recover` found nothing;
  - the helper stopped, leaving no namespace or table.
  - Journal: 6815 to 8497 bytes.

Official artifact (GitHub Actions "Release Build", `727fc84`), checked on 2026-11-26:
- Provenance and content:
  - all 8 checksums verified on Windows;
  - every binary embeds Go 1.23.12, `vcs.revision=727fc84…`, `vcs.modified=false`, `-trimpath` and `CGO_ENABLED=0`;
  - every archive has its exact members; tarballs carry owner `0/0`, binaries 0755 and the rest 0644, and the zips have no uid or gid;
  - no key, config, state file, build-machine path or real egress address.
- Lifecycle with the official Windows controller and Linux runtime (one more hold, with the user's approval):
  - `probe-egress-multi` passed at the first attempt (3.1 s), and `reserve-egress` prepared the hold in 3.5 s.
  - Hostname requests all came out at the reserved address: `api4.ipify.org` 3 of 3, `ifconfig.co` 3 of 3, and 8 of 8 concurrent. The Windows DNS cache held neither name.
  - Kill switch, with `wg0` taken down:
    - three requests during the outage were all refused, and none was answered by another path;
    - the lab was `faulted` 5 s later, and the hold stayed;
    - the download started for this check had received nothing yet: its first window was still pending.
  - `release-egress` released the hold in 0.3 s with `generation_retired: true`. `state.json` and `runtimes.json` were unchanged, `delete-lab` and `egresslab-lab-recover` left nothing, and the helper stopped.
  - Journal: 8497 to 10180 bytes.

Limitations:
- The lifecycle above, with a download cut mid-stream, ran on the first trial build. The script was hardened after Codex's review: archive modes and owners, member checks, the trust roots embedded by name. Its later trial builds, through GNU tar and through BSD tar (libarchive, as on macOS), passed their checks and checksums, and their Windows controller started, but the lifecycle was not repeated.
- macOS with two Lima runtimes ran later, with a local build of the release commit; see the next section. Native Linux has not run end to end.
- A fault found by the keeper's traffic window was not written to the helper log, unlike a monitor fault; the controller saw `LAB_FAULTED`. Since 2026-11-27 it is logged as `Traffic window fault`.
- `recover-egress` (after a guest reboot) was not repeated with release binaries.

### Release binaries on macOS and two Lima runtimes (Step 36)

Environment:
- Host: macOS 15.3.2 (arm64). The tests ran with Go 1.25.1 at `9aa3c37`, whose code is that of `727fc84`; only this guide changed in between.
- Runtimes: `egresslab` and `egresslab-b`, Lima (vz, aarch64), Ubuntu 24.04.5, Linux 6.8, nft 1.0.9.
- Routes:
  - A on `egresslab`: the first config, `profile_98e0aaeb5ef3564c`, endpoint on port 1080;
  - B on `egresslab-b`: the second config, `profile_3b12e9450758a345`, endpoint on port 1081.
- One reservation authority: the Mac's real one, with its Keychain key.

Tests:
- On macOS, `go vet` (darwin, linux, windows), `go build` and `go test -race ./...` passed for both modules: 220 controller and 467 network-agent top-level tests.
- The test binaries of all 12 packages that have tests, cross-built for linux/arm64, passed in `egresslab`, the overlay tests among them. There was no `-race` in the VM, since it has no cgo.

Kernel check of the monitor overlay on nft 1.0.9. The readback fixtures were captured on nft 1.0.2, so the check was repeated in throwaway namespaces, which it created and deleted:
- The lab side was a veth named `wg0`, sealed with `sealLabRules`. The rules were the agent's own: `managedTrafficRules(998)`, then `managedMonitorTrafficRules(998)` with the probe window for `1.1.1.1`.
- With the gate open, UID 998's connection got its echoes and its new connections succeeded. UID 999's never did.
- With the gate closed (4.0 to 8.1 s), the marked connection got nothing.
- The overlay and the probe window opened in one transaction:
  - the marked connection resumed at its next test, under a second later;
  - it ran until the overlay's element expired, 10 s later;
  - new connections of UID 998 and of UID 999 timed out throughout.
- The helper's parser (`verifyMonitorOverlay`, `verifySealedPolicy`) treated the nft 1.0.9 readbacks as it treats the WSL2 captures:
  - the open pair was accepted, with its handles;
  - the expired overlay was refused as active, accepted after the probe, and could be closed by the same handles;
  - the closed ruleset was sealed;
  - another UID, a plain probe window and a gate reading were refused.
- These captures were not added to `testdata`.

Release build on macOS:
- Built from a clean clone of `727fc84` with `scripts/build-release.sh v0.3.0-alpha.1`:
  - `GOTOOLCHAIN=go1.23.12`, the Go of the official build;
  - BSD tar (bsdtar 3.5.3, libarchive) and Info-ZIP 3.0.
- 8 archives and 24 binaries in 45 s; the clone stayed clean.
- `shasum -a 256 -c SHA256SUMS` passed. Every tar entry has owner `0/0` and mode 0755 (binaries) or 0644. The zips carry no uid or gid.
- Every binary embeds Go 1.23.12, `vcs.revision=727fc84…`, `vcs.modified=false`, `-trimpath` and `CGO_ENABLED=0`. Formats are as expected: Mach-O, ELF and PE32+, for both architectures.
- The macOS arm64 binaries are ad-hoc signed by the Go linker (`adhoc,linker-signed`), as Apple Silicon requires. The amd64 ones are unsigned, and none is notarized.
- No archive holds a private key, a WireGuard config, a state file, a build-machine path or an egress address.
- The official artifact was not downloaded (no `gh` on this Mac), so no checksums were compared with it.

Installation:
- Runtime: installed with no hold and both helpers stopped.
  - The arm64 runtime archive was verified with `sha256sum -c --ignore-missing`. It was installed in both instances with the subshell under "Installing a release", with only the archive name changed to arm64; `uname -m` is `aarch64`.
  - The six installed binaries match the archive (root, 0755). The previous builds are kept in `/root/egresslab-bin-backup-412aa23`.
- Controller: the macOS arm64 controller ran from its extracted folder with the existing Keychain key and authority. Nothing was provisioned again. `list-reservations`, `runtime-status` and `helper-info` worked for both runtimes.

The ident.me pin:
- The first probe on each runtime faulted its lab with `source ident_me: … HTTPS_REQUEST_FAILED`. `4.ident.me` had moved:
  - the pinned address no longer answered;
  - DNS gave one other address, the same on the host and in both instances: AS24940 (Hetzner, not Cloudflare). It answered pinned HTTPS with a valid certificate.
- The new address was installed:
  - Both faulted labs were deleted (no hold existed), and the helpers were stopped.
  - The new address was installed in both instances with the subshell under "Multi-source helper (Step 29C.4b)". The old pin is kept in `/root/multi-probe-pin.before-2026-11-27`.
  - With the new pin, every probe of the run passed at the first attempt.
- ident.me itself was unreliable that day:
  - of 30 pinned requests from each instance's own network, 6 and 9 failed (no connection within 5 s, or no answer within 10 s), and several more took 3 s or longer;
  - the same check against `1.1.1.1` answered in 0.1 s.
  - Any such failure during a monitor check faulted the lab, with no retry. Three of the five holds below ended that way. Since then, a source that gives no answer only renews nothing; see "A source without an answer (Step 36)".

Real run: five holds in three rounds, each released. Addresses are compared, never printed.

Round 1, both routes:
- `probe-egress-multi` took 3.3 s and 5.3 s, and `reserve-egress` 5.5 s and 6.0 s. The two addresses differed.
- The two endpoints were already in the controller state from the Step 35 runs. The release `serve-endpoint` served them.
- Names resolved by the proxy (`socks5h`) all matched their own route:
  - `api4.ipify.org` 3 of 3 and `ifconfig.co` 3 of 3 on each route;
  - then 8 concurrent requests on each route at once: 16 of 16 in 4.5 s;
  - an IPv4 CONNECT matched on both routes.
- An idle route's new request waits for the next monitor check when no window can open before it:
  - the first request on each route took 14 to 15 s, and a later one 17 to 18 s;
  - each of these four ended 1 to 2 s after its route's next healthy check;
  - the others took 1.5 to 3.4 s.
- One kept-alive connection on A, 300 small requests at 3 a second:
  - 300 of 300 matched; median 0.29 s, p95 0.76 s, maximum 1.85 s; 3 took over 1 s;
  - six checks ran during the series, 16 to 23 s apart.
- The same series on B:
  - The first attempt was refused with `LAB_BUSY` at its DNS stream. It was the first stream of a new plane, and a check on B ended about when it was refused, so the check likely held the lifecycle lock longer than the 5 s wait.
  - The second attempt matched 121 of 121 until the monitor faulted B (ident.me). The stream was closed, and the 179 later lookups were refused (`AUTHORIZATION_DENIED`).
  - A's series went on matching. A was faulted the same way 56 s later, after its series ended.
- Both faulted holds were released in 0.3 s each, with `generation_retired: true`. The listeners then refused new requests (`reservation is not held`).

Round 2, a kill switch on B while A's kept-alive series ran:
- 25 s into a 50 KB/s download through B, B's `wg0` was taken down as root (`ip -n NAMESPACE link set wg0 down`). The monitor faulted B 10 s later (`cloudflare_trace … HTTPS_REQUEST_FAILED`).
- After the fault, with `wg0` still down, three name requests and one IPv4 request through B were refused (reply 1), and none was answered by another path. The hold stayed. Requests between the cut and the fault were not tested.
- The download went on delivering data buffered on the host before the cut: about 4.3 MB, at its rate limit, for 83 s. Then it ended (curl 18).
- A's series matched 300 of 300: median 0.29 s, p95 0.76 s, maximum 1.53 s; 4 took over 1 s; six checks ran during it.
- `list-labs` answered `LAB_BUSY: lab registry unavailable` while streams ran on that runtime. It answered once they ended. This is fixed after the release (see "Found and fixed after the run" below); `727fc84` predates the fix.
- The release of A planned for this round found A already faulted, by ident.me 2 s before:
  - its three downloads and new requests had started while A was idle, were still waiting for a window, and were refused at the fault.
  - Both holds were released in 0.3 s with `generation_retired: true`. A's lab stayed `faulted`.

Round 3, a release during downloads on A, with a fresh hold:
- Three 150 KB/s downloads were receiving 4 s after `serve-endpoint` started, and a name request matched.
- `release-egress`, 11 s later, took 4.7 s. The monitor's healthy check was logged in the second the release returned: the release waited for that check.
  - It retired the generation, and the lab ended `sealed`, not faulted.
  - A new request was refused (reply 2).
- The downloads drained the data already buffered on the host, 2.5 to 2.9 MB each over about 20 s, then ended.

DNS captures, as on Windows: `sniff.py` with its packet socket in the lab namespace and its process back in the root namespace, and `tcpdump` on ports 53 and 853 in each instance's root namespace.
- Lab namespaces, rounds 1 and 2:
  - 0 IPv6 packets and 0 on ports 53 or 853;
  - one SYN to `8.8.8.8:443` per proxied name lookup: 15 on each route in round 1, 1 each in round 2.
- Root namespaces, over the whole run: 60 packets in each. The queries among them were 28 for the instance's own host name and 2 for `4.ident.me`, made by hand for the pin. None was for a tested name or for `dns.google`.

After:
- Every hold was released. Journal: 35535 to 43897 bytes (five holds, five releases).
- No lab, namespace or EgressLab table was left, and `egresslab-lab-recover` found nothing in either instance. Both helpers stopped, and both stages were revoked.
- `state.json` and `reservation-authority.json` were unchanged. In `runtimes.json`, only the two profiles' bindings changed (`updated_at`, the last lab), as `connect-tunnel` leaves them; the runtimes' trust records were unchanged.

Found and fixed after the run (`list-labs` while streams run):
- Cause: `ListLabs` took the lifecycle lock with `TryLock`, and since the second part of Step 35 the streams' keeper holds that lock through its chained windows almost all the time.
- A first fix read the registry without the lifecycle lock. Codex's review found that it let callers see an operation that had not settled:
  - a lab being created was not listed yet, so `unbind-profile` could remove the binding of a lab about to exist;
  - `disconnect` published `sealed` before verifying it;
  - a probe's temporary `faulted` turned a concurrent precheck into `LAB_FAULTED`.
- The fix: the registry has its own lock, and `ListLabs` reads it either with the lifecycle lock free or while that lock is held by a holder marked settled. Only the streams' traffic windows and the monitor's check are marked settled, since they change a lab only to fault it. Any other operation still makes `ListLabs` answer `LAB_BUSY`, as before.
- Tests:
  - `TestLabRegistrySnapshot` (macOS `-race`): no unsettled state is seen across 50 creates and deletes; busy during another operation; answers during a settled hold, also while that holder faults the lab; unavailable after `Close`.
  - `TestEgressMonitorHealthy` lists during a check.
  - `TestListLabsLifecycle` lists during a settled hold over the socket.
  - `TestProxyStreamsShareWindows` lists from inside each window while two streams cross windows. Codex's second review found that the first version, which polled every 100 ms, could fail on a lock handoff; it now runs 20 times in a row without a failure.
- Mutation checks: each of these failed a test:
  - the old `TryLock`;
  - reading without regard to the settled mark;
  - no mark in the traffic window, or in the monitor;
  - an unlocked registry write (caught as a data race).
- On Lima, route A, with a helper built from the working tree (the release helper was reinstalled afterwards):
  - during `probe-egress-multi`, `list-labs` answered `LAB_BUSY` 10 times and `tunnel_configured` twice, and never `faulted`;
  - during a 150 KB/s download, 50 of 50 calls, a second apart across three monitor checks, answered `tunnel_configured`, with no fault;
  - the release took 0.43 s, and the lab ended `sealed`.
  - Journal: 43897 to 47247 bytes, from two more holds and releases (one of them for the first fix).
- A call that lands just as the keeper takes or gives back the lock, or while a new stream's first request holds it, still answers `LAB_BUSY`.

Limitations:
- The release was built locally, from the release commit with the official Go version. The official GitHub artifact was not run on macOS.
- The host's own DNS traffic was not captured, since packet capture on macOS needs root, which this run did not have. The isolated resolver sends nothing to the host's resolver by design (Step 35), and the instances' captures saw none of the names.
- ident.me's unreliability faulted three of the five holds: in `727fc84`, any source failure during a check faults the generation. Changed after this run; see "A source without an answer (Step 36)".
- An idle route's first request may wait up to a monitor interval for a window. If it arrives during a check longer than 5 s, it is likely refused with `LAB_BUSY` (seen once).
- In `727fc84`, `list-labs` answered `LAB_BUSY` while a runtime had streams (seen on B); fixed after the run.
- A release that arrives during a check waits for it (4.7 s here).
- Gatekeeper with a browser-downloaded (quarantined) archive was not tried.
- Native Linux has not run end to end.

Application networking as a whole remained disabled.

### Release v0.3.0-alpha.2 on macOS and two Lima runtimes (Step 36)

The official artifact of `063fe7f` (the `list-labs` fix above), built by GitHub Actions and downloaded by the user, checked on 2026-11-27.

Artifact:
- The zip holds the 8 archives and `SHA256SUMS`, and `shasum -a 256 -c SHA256SUMS` passed for all 8.
- Every tar entry has owner `0/0` and mode 0755 (binaries) or 0644, and the zips carry no uid or gid.
- All 24 binaries embed Go 1.23.12, `vcs.revision=063fe7f…`, `vcs.modified=false`, `-trimpath` and `CGO_ENABLED=0`.
- The macOS arm64 binaries are ad-hoc signed by the linker.
- No archive holds a key, a build-machine path or an egress address.
- Reproducible: a build on macOS from a clean clone of `063fe7f`, with `GOTOOLCHAIN=go1.23.12` and BSD tar, gave 24 of 24 binaries byte-identical to the official ones. The docs in the archives are those of the commit.
- Those docs lack the "Limitations:" heading of the macOS section and the start of its first item, removed by mistake in `063fe7f`; restored after the release.

Installation: the arm64 runtime went into both instances with the subshell under "Installing a release" (6 of 6 binaries match the archive, helper `67a41d07`). The alpha.2 macOS controller read the existing authority.

Real run: four holds, all ended by ident.me (in `063fe7f` any source failure faults).
- Both routes probed and held. B's first probe faulted its lab (ident.me) and passed on a new lab.
- All four holds were faulted by the monitor's ident.me check, from 9 s to 8.5 min after they were made.
- Name requests: through B, 8 of 8 concurrent ones matched. Through A, 1 of 8 matched; the other 7 got `LAB_BUSY` at their DNS stream, the first streams of a new plane arriving during a long check.
- Not run, because the holds faulted and my test script hung on the listeners: `list-labs` during streams with this binary (the same code ran on Lima in the previous section), a kept-alive series, a kill switch, and a release during downloads.
- The faulted holds were released in 0.24 to 0.34 s with `generation_retired: true`. Journal: 47247 to 53932 bytes.

### A source without an answer (Step 36)

On 2026-11-27, ident.me failed 3 of 20 pinned requests from each instance's own network. In `063fe7f` each monitor check (about every 20 s) faulted the lab on such a failure, so a route lasted one or two minutes. Since this change, only a source that answered wrongly faults; one that gives no answer renews nothing.

The change:
- The worker reports a source that gave no answer as its own line (`HTTPS_NO_ANSWER`), apart from one that answered and was refused (`HTTPS_REQUEST_FAILED`).
  - No answer: the source sent nothing at all, not a byte at any layer, and the attempt timed out or the connection was refused, reset or closed. Any byte that came back makes it an answer, cut off or not, and so does a server that completed TLS and then went silent.
  - A certificate, a host name, a TLS alert, a reply that is not TLS, a status, an encoding or a body is an answer.
- The agent leaves the tunnel in place only when all of these hold:
  - the error is nothing but the no-answer error;
  - the source's window closed as opened;
  - the worker is gone;
  - the tunnel verifies as staged;
  - the clock checks pass.

  It then returns `ErrManagedProbeSourceUnavailable`, with no evidence and no pin. Anything else on top of it faults as before.
- The monitor, on that result:
  - renews nothing, checks that the generation did not change, and checks again 2 s later;
  - opens no traffic window until a check succeeds, while the overlay keeps carrying established streams during the checks;
  - cuts the tunnel when the health expires, as before (60 s after the last source observation).
- `probe-egress-multi` answers `EVIDENCE_UNAVAILABLE` and leaves the lab configured; a new approval probes again.

Tests:
- `TestManagedProbeNoAnswer`, with real HTTPS servers in the test:
  - no answer: a server that never answers, a closed port, and a connection closed before TLS;
  - an answer: an untrusted certificate, another host name, a reply that is not TLS, and HTTP 503.
- `TestManagedMultiProbeNoAnswer`:
  - no answer from either source keeps the tunnel, its firewall and the next attempt;
  - no answer together with a cleanup failure, a drift, a worker left running, a cancellation or an expired window removes the tunnel.
- `TestManagedProbeWorkerError` and `TestProbeFailure`: the worker's line and its mapping.
- `TestAdaptProbeError`: only the agent's source without an answer reaches the helper as one.
- `TestEgressMonitorSourceNoAnswer`:
  - the health is unchanged, and the check waits for the recheck time;
  - no traffic window opens;
  - a later success renews the health;
  - an expired health faults.
- `TestEgressMonitorSourceNoAnswerGenerationChanged`.
- `TestGenerationProbeSourceNoAnswer`: the lab is restored, the capability is used, a new attempt succeeds, and a changed generation faults.
- On macOS, `go vet` (three systems) and `go test -race` passed for both modules, and the Linux tests passed in `egresslab`.
- Mutation checks: each of these 14 failed a test.
  - the soft path still faulting, or skipping the tunnel check or the idle check;
  - any joined cause counted;
  - every error counted as no answer;
  - no recheck spacing, the recheck gate ignored, or the health extended;
  - no generation check in the monitor or in the on-demand probe;
  - the lab not restored after an on-demand probe;
  - the runner's error untyped, the worker's single line, and the adapter passing the error through.
- A list of certificate errors that the first version excluded was removed: no test could tell it apart, since such errors are never timeouts or connection errors.
- Codex's review, both fixed after the Lima run below (unit tests and mutation checks only):
  - A source that sent a status line and then disconnected counted as no answer. Now only an error before the first byte of the response does (`httptrace`); the test adds that interrupted reply.
  - After a check without an answer, a recheck could wait for the routine interval once the last stream closed, while no window could open. Now the recheck is due at its time, streams or not (`TestEgressMonitorRecheckDueWithoutStreams`).
  - Reverting either fix failed its test.
- Codex's second review, both fixed:
  - The first fix looked only at HTTP data, so a short reply that was not TLS, then a close, still counted as no answer. Now the connection itself records whether the source sent any byte. The test adds that reply, and a server that completes TLS and then sends nothing (now an answer too).
  - The path without an answer skipped the attempt's clock check. It now runs it before keeping the tunnel, and a test steps the clock back 1.5 s during a source without an answer.
  - Reverting either fix, or not recording the bytes, failed a test.
- Codex's third review, both fixed:
  - The attempt's context could expire during the clock check and still keep the tunnel. The context is now checked last, and a test cancels it at that reading.
  - A check without an answer whose generation read ended after the health expired only scheduled a recheck. It now checks the health and the deadline again and faults, as a renewal does (`TestEgressMonitorSourceNoAnswerPastExpiry`).
  - Reverting either fix failed its test. Codex did not review this last round.
- These six fixes came after the Lima run below, which used the first classification. 40 pinned requests from each instance's own network then failed 3 times each, every time before TCP connected.
- Also passed with Go 1.23.12, the release workflow's version: `go vet` (three systems) and `go test` for both modules.

On Lima with the final build (helper `768b64ee`, worker `b2c8b317`; the alpha.2 helper and worker reinstalled afterwards):
- `probe-egress-multi` on A with WireGuard's UDP port dropped: after 11 s, the controller printed `EVIDENCE_UNAVAILABLE: no matching fresh verified egress evidence`, and the lab stayed `tunnel_configured`. Once the drop was removed, the same lab probed at the first attempt and was reserved.
- An 8-minute run on both routes, as below (kept-alive series on A, downloads on B, name requests and `list-labs` every 15 s):
  - no fault on either route;
  - checks: 26 healthy and 5 without an answer on A, 27 and 5 on B, each route twice two in a row; all 10 from ident.me;
  - 17 of 17 name requests matched on each route, and `list-labs` always answered `tunnel_configured`;
  - A's kept-alive requests: 1200 of 1200 matched; median 0.29 s, p95 0.77 s; 23 over 1 s.
  - One A request took 16.6 s. It started at the second check in a row without an answer, with 14 s of health left. That is too little for the overlay (it needs 14 s), so the established connection stopped until the next success, 8 s later, and TCP's backoff stretched the pause.
  - B: five of six downloads kept their rate (about 17 MB in 110 s). The sixth got `LAB_BUSY` at its first stream, which arrived during a 10 s check without an answer, longer than the 5 s a first stream waits.
- Holds released in 0.35 and 0.47 s with `generation_retired: true`, and cleaned up as before. Journal: 60620 to 63964 bytes.

On Lima, with this helper (`a0f00fda`) and worker (`c8c9442a`) and the rest of alpha.2 (the alpha.2 helper and worker were reinstalled afterwards).

An 11-minute run on both routes:
- Route A ran 300-request kept-alive series back to back, with name requests and `list-labs` every 15 s.
  - 31 healthy checks and 5 checks without an answer from ident.me, once two in a row (16 s of health left); no fault.
  - 1500 of 1500 requests matched: median 0.28 s, p95 0.77 s, maximum 8.2 s; 29 took over 1 s and one over 5 s. The slow ones coincide with checks without an answer, when no window opens.
  - 27 of 27 name requests matched, and `list-labs` answered `tunnel_configured` 27 times.
- Route B ran 150 KB/s downloads back to back.
  - 3 checks without an answer, two of them in a row, recovering with about 6 s of health left; the two downloads kept their rate (about 17 MB in 110 s each).
  - At 11:03:41 the monitor faulted B: `invalid egress observation: wall clock went backwards during the attempt`. This is the existing clock check, which fails closed on any backward step during an attempt, and is unrelated to this change. The journal of the instance shows no time adjustment.
- Every on-demand probe of the run passed at the first attempt, so the on-demand path without an answer ran only in tests.

Kill switch:
- Idle route A, `wg0` taken down: faulted 3.6 s later. The next check found `tunnel network configuration drifted: addresses` before any source was asked.
- Route B with a download running, `wg0` taken down: faulted 0.8 s later (the keeper's window), and a new request was refused.
- A silent VPN server on A: WireGuard's UDP port dropped in the instance's root namespace, with the tunnel itself intact.
  - Three checks without an answer followed (27, 14 and 1 s of health left).
  - The monitor faulted the lab with `monitor health expired` 58 s after the last success, 52 s after the drop.
  - A request during the silence was refused. The drop was removed afterwards.

After: every hold released in 0.27 to 0.38 s with `generation_retired: true`, no lab or table left, nothing for `egresslab-lab-recover`, helpers stopped, stages revoked, the alpha.2 runtime reinstalled in both instances (6 of 6 binaries match the archive). Journal: 53932 to 60620 bytes.

Limitations:
- A path that answers nothing is now cut when the health expires, up to 60 s after the last success, instead of at the first failed check (about 20 s). Nothing new crosses it meanwhile, since no window opens. Established streams may flow under the overlay until 14 s before the expiry. An address change is still caught by the first source that answers.
- A check without an answer takes 10 to 13 s (the worker's 10 s limit), so about three in a row reach the expiry. Two in a row were seen twice in 11 minutes, once on each route; three in a row ended a route once in the next run (see the next section).
- Long checks still hold the lifecycle lock: a first stream or a release arriving then may get `LAB_BUSY`, and checks without an answer (about 10 s each) make long checks more frequent; one download was refused that way in the final run.
- Near the end of a streak without answers, the overlay stops being eligible (it needs 14 s of health), so established streams can stall; one request took 16.6 s.
- The clock check faulted B once; on Lima it treats any backward step of the wall clock during an attempt as a failure.
- The released binaries (alpha.1, alpha.2) do not have this change; it needs a new release.

### Release v0.3.0-alpha.2 rebuilt from `9daebee` on macOS and two Lima runtimes (Step 36)

The user rebuilt the release from `9daebee` (this section's change) under the same version, v0.3.0-alpha.2. Two different artifacts now carry that name: the first from `063fe7f`, this one from `9daebee`. `RELEASE-INFO.txt` and the binaries' `vcs.revision` tell them apart, and checksums taken from the first no longer match. A new change should get a new version.

Artifact, checked on 2026-11-27:
- `shasum -a 256 -c SHA256SUMS` passed for all 8 archives. Owners and modes are as before, and no archive holds a key, a build-machine path or an egress address.
- All 24 binaries embed Go 1.23.12, `vcs.revision=9daebee…` and `vcs.modified=false`.
- A build on macOS from a clean clone of `9daebee` (Go 1.23.12, BSD tar) gave 24 of 24 binaries byte-identical to the official ones.
- The docs in the archives are those of `9daebee`; the "Limitations:" heading is back.
- The arm64 runtime went into both instances with the subshell under "Installing a release" (6 of 6 binaries match). The macOS controller read the existing authority.

Real run, with the release binaries only:
- `probe-egress-multi` on A with WireGuard's UDP port dropped: `EVIDENCE_UNAVAILABLE` after 11 s, and the lab stayed `tunnel_configured`. Once the drop was removed, the probe and the reservation passed at the first attempt; so did B's.
- A 9-minute run on both routes (kept-alive series on A, downloads on B, name requests and `list-labs` every 15 s):
  - B: 28 healthy checks and 6 without an answer from ident.me (once two in a row); no fault. Name requests 19 of 19 matched, `list-labs` always answered `tunnel_configured`, and five 110 s downloads kept their rate (about 17 MB each).
  - A: 23 healthy checks and 7 without an answer from ident.me. The last three came in a row at 13:28:43, 13:28:57 and 13:29:10, with 32, 17 and 4 s of health left.
  - The recheck after them ran into the health's expiry, and the lab was faulted at 13:29:14. The log reads `source cloudflare_trace: managed egress probe failed` with `context deadline exceeded`: the check's deadline is the health's expiry. This is the expiry cut, about 56 s after the last success.
  - Until then, on A: 1293 of 1294 kept-alive requests matched (median 0.29 s, p95 0.77 s, maximum 8.0 s), and 18 of 18 name requests matched.
- B with a download running, `wg0` taken down: faulted 2.5 s later, and a new request was refused.
- A new hold on A, released while three downloads ran: 0.74 s, `generation_retired: true`; the lab ended `sealed`, and a new request was refused.
- After: holds released, labs deleted, nothing for `egresslab-lab-recover`, helpers stopped, stages revoked. `state.json` and `reservation-authority.json` unchanged. Journal: 63964 to 68982 bytes. Both instances keep this runtime.

Limitations:
- Three checks in a row without an answer still end a route, since each takes 10 to 13 s and the health lasts 60 s. On that day ident.me's failures (all before TCP connected) came in bursts: three in a row once in 9 minutes on one route.
  - A shorter connection timeout for the probe source would fit more rechecks into the health. So would a second source outside Cloudflare.
  - Both are design decisions for later.
- The expiry cut during a recheck is logged as the probe's context deadline, not as `monitor health expired`.

### A shorter connection timeout for probe sources (Step 36)

The rebuilt alpha.2 run above lost a route after three checks in a row without an answer, each taking 10 to 13 s. Since this change, the worker gives a source 4 s to accept the TCP connection; TLS and the response keep their 10 s limit. A check whose source does not connect takes about 5 s, so about six fit into the 60 s health instead of about three.

Tests: `TestManagedProbeConnectTimeout`, which fails with the timeout back at 10 s. On macOS, `go vet` (three systems) and `go test` passed with Go 1.25.1 (`-race`) and Go 1.23.12; the agent's Linux tests passed in `egresslab`. Codex's review found nothing.

On Lima with the helper (`6119e7c2`) and worker (`3655e5c5`) built from the working tree; the rebuilt alpha.2 helper and worker were reinstalled afterwards.
- `probe-egress-multi` on A with WireGuard's UDP port dropped answered `EVIDENCE_UNAVAILABLE` after 4.7 s; the same probe took 11 s with the 10 s timeout. The lab stayed configured, and both routes then probed and reserved at the first attempt.
- A 9-minute run on both routes (kept-alive series on A, downloads on B, name requests and `list-labs` every 15 s):
  - no fault on either route;
  - A: 30 healthy checks and 6 without an answer; B: 29 and 4; all 10 from ident.me.
  - A single check without an answer was followed by a success 5 to 10 s later.
  - Once on A two came in a row, 14 s apart. That source had connected but not answered TLS, which still waits 10 s. The success followed with 16 s of health left.
  - A's kept-alive requests: 1500 of 1500 matched; median 0.28 s, p95 0.76 s, maximum 7.9 s; 31 took over 1 s.
  - 20 of 20 name requests matched on each route; `list-labs` always answered `tunnel_configured`; five 110 s downloads on B kept their rate.
- Holds released in 0.65 and 0.82 s with `generation_retired: true`, and cleaned up as before. Journal: 68982 to 72326 bytes.

Limitations:
- A source that connects and then stays silent still takes up to 10 s per check.
- The released binaries do not have this change; it needs a new release (a new version, such as v0.3.0-alpha.3).

### Release v0.3.0-alpha.3 on macOS and two Lima runtimes (Step 36)

The official artifact of `272917d` (the 4 s connect timeout), built by GitHub Actions and downloaded by the user, checked on 2026-11-27.

Artifact:
- `shasum -a 256 -c SHA256SUMS` passed for all 8 archives, and owners and modes are as before.
- All 24 binaries embed Go 1.23.12, `vcs.revision=272917d…` and `vcs.modified=false`. The macOS arm64 binaries are ad-hoc signed by the linker.
- No archive holds a key, a build-machine path or an egress address, and the docs are those of `272917d`.
- A build on macOS from a clean clone of `272917d` (Go 1.23.12, BSD tar) gave 24 of 24 binaries byte-identical to the official ones.
- The arm64 runtime went into both instances with the subshell under "Installing a release" (6 of 6 binaries match; helper `4f7faaea`, worker `e25ef9a6`). The macOS controller read the existing authority.

Real run, with the release binaries only:
- `probe-egress-multi` on A with WireGuard's UDP port dropped answered `EVIDENCE_UNAVAILABLE` after 4.5 s, and the lab stayed `tunnel_configured`. Both routes then probed and reserved at the first attempt.
- A 10-minute run on both routes (kept-alive series on A, downloads on B, name requests and `list-labs` every 15 s):
  - A: 30 healthy checks and 3 without an answer from ident.me, each followed by a success 5 to 11 s later; no fault.
    - 1500 of 1500 kept-alive requests matched: median 0.29 s, p95 0.75 s, maximum 7.7 s; 18 took over 1 s.
    - 22 of 22 name requests matched, and `list-labs` always answered `tunnel_configured`.
  - B: 25 healthy checks and 4 without an answer, then a fault at 14:30:12.
    - The reason was `source ident_me: managed egress probe failed: HTTPS_REQUEST_FAILED`: something came back through B's tunnel and was refused, so the check faulted, as designed. The worker reports only its fixed line, so what came back is not known.
    - Until then: 19 of 19 name requests matched, and five 110 s downloads kept their rate.
- ident.me at that time, from each instance's own network:
  - with curl, 10 to 13 of 40 pinned requests failed, mostly before TCP connected, twice after TCP without TLS;
  - the release worker, run 40 times on each instance as the probe user, got no answer 11 and 12 times (about 4 s each) and never reported `HTTPS probe failed`.
- A, released while three downloads ran: 0.43 s, `generation_retired: true`; the lab ended `sealed`, and a new request was refused.
- A new hold on B with a download running, `wg0` taken down: faulted 5.1 s later, and a new request was refused.
- After: every hold released, labs deleted, nothing for `egresslab-lab-recover`, helpers stopped, stages revoked. `state.json` unchanged. Journal: 72326 to 77339 bytes. Both instances keep this runtime.

Limitations:
- A source that sends something wrong still faults the lab at once. Once in 10 minutes, on one route, ident.me's reply through the tunnel did. Telling an HTTP status apart from a TLS reply cut short would need more specific worker reasons; it is left as a decision.
- ident.me was worse than earlier that day (about a quarter of requests failed). The no-answer path kept route A up throughout.

### Desktop supervisor and private IPC on macOS (Step 37)

Environment: macOS 15.3.2 (arm64), Go 1.25.1 and 1.23.12, Rust 1.92.0, Node 24, Tauri CLI 2.12.6, `@tauri-apps/api` 2.12.5. Every run used a scratch `EGRESSLAB_DATA_DIR`; the real `state.json` and `runtimes.json` were unchanged afterwards.

Tests:
- Go: `TestDesktopIPC`, `TestDesktopIPCDelete`, `TestDesktopIPCDeniedRoutes`, `TestDesktopIPCEndsOnMalformedRequest`, `TestControllerWriterLock`.
  - Denied routes: start, a lowercase method, a query string, the `/api/v1` prefix, an empty path, PUT and PATCH, a bad or traversing ID, a trailing slash, the wrong kind of ID, and a request line as the method.
  - Malformed requests: not JSON, an unknown field, trailing data, another version, an oversized line.
  - Every reply is checked to be exactly one line.
  - `go vet` passed for three systems, and `go test -race` (Go 1.25.1) and `go test` (Go 1.23.12) passed for the module.
- Rust (`cargo test`, against the real sidecar and a scratch directory):
  - create, list, restart, read back and delete a profile;
  - `start` refused with 403;
  - a second writer refused;
  - an oversized request refused;
  - no controller left after the session ends.
  - `cargo fmt` and `cargo clippy` are clean.
- Frontend: `svelte-check` reports 0 errors (the two accessibility warnings predate this step), and Prettier is clean.
- Mutation checks:
  - opening the allowlist, accepting unknown fields, or not mapping the busy lock failed a Go test;
  - removing the writer lock from `main.go` failed `refuses_a_second_writer`.

`yarn tauri dev` with a scratch data directory:
- The webview's first requests started the controller (`target/debug/egresslab-controller -desktop`) as the app's child. Its copy matches `binaries/` by hash.
- Nothing listened on 8787, and the controller had no socket.
- A second controller on the same directory, in desktop or HTTP mode, exited with "another EgressLab controller is using this data directory".
- With the app terminated (SIGTERM) or killed (SIGKILL), the controller exited 0.5 s later on EOF. No controller, app or Vite process was left.

Not checked here:
- The UI itself (Overview, creating and deleting profiles and endpoints in the window) and a normal quit (Cmd+Q, the `RunEvent::Exit` path). These need someone at the window.
- Windows (see "Windows checks").

Notes:
- Codex's review found five issues. Four are fixed; the fifth is left as a decision.
  - A list over 1 MiB ended the controller without a reply, so the UI could never load. Now such a reply is a `500 IPC_REPLY_TOO_LARGE` error and the session goes on (`TestDesktopIPCOversizedReply`). Pagination is left for later.
  - The sidecar was built for the host even when Tauri targets another architecture. Now it follows `TAURI_ENV_TARGET_TRIPLE`; an x86_64 build from this arm64 Mac produced an x86_64 Mach-O.
  - Quitting during a slow request waited up to 15 s for the session lock. Now shutdown kills the controller through a handle kept outside that lock (`shutdown_does_not_wait_for_a_request`, which fails with the old shutdown).
  - A rejected `invoke` reached the UI as a string, and the page showed a generic message. It is now an `Error` carrying the supervisor's message.
  - Left as a decision: in `yarn tauri dev`, a process that already holds port 5173 would serve the page that gets the desktop IPC. This is a development-mode risk from the guide's configuration; checking that the port is free before `tauri dev` would narrow it.
- Codex's second review repeated the two open points (port 5173 in development mode, pagination). It also found five more, all fixed:
  - A shutdown that began while a controller was starting could miss it and wait for the request's timeout. The new controller is now registered under the lock shutdown takes, and the shutdown flag is checked again there before any work is sent (`shutdown_during_start_sends_nothing`).
  - The 15 s deadline started only when a request got the session. It now starts when the request is made, and a request whose time ran out while it waited is refused without being sent (`expired_requests_are_not_sent`).
  - A universal macOS build stopped in the sidecar hook. Now both architectures are built and combined with `lipo`, and the result holds x86_64 and arm64.
  - The bundle advertised Tauri's default macOS minimum. The sidecar built with Go 1.25 needs macOS 12.0 (its `LC_BUILD_VERSION`), and that is now the bundle's minimum.
  - The Rust tests picked any sidecar in `binaries/`. They now take the one for the target they are built for; `build.rs` exports the triple.
  - Removing the first two fixes failed their tests. Seven Rust tests now pass.
- Codex's third review repeated the two open points. Two more issues are fixed; two minor ones are left for later. Codex did not review this last round.
  - Fixed: a universal build left only the combined sidecar, while Tauri's per-architecture Rust builds each need their own. Now all three are built (arm64, x86_64, universal).
  - Fixed: the time left was measured before a new controller started, so a request could still be sent after its deadline. It is now measured again after the start (`expired_after_start_is_not_sent`, which fails without it).
  - Left for later: with an agent token and a slow agent, `/agents` and `/tunnels` each make the same upstream calls and now run one after the other, so the second can run out of time.
  - Left for later: when another controller holds the data directory, the desktop sees only a pipe error, not the reason the sidecar logged.
  - Eight Rust tests now pass.
- After the fixes, the app was started again with a scratch directory:
  - the controller was the app's child, nothing listened on 8787, and the controller had no socket;
  - it exited 0.5 s after the app ended, and nothing was left;
  - the real files were unchanged.
- `cargo` created `src-tauri/Cargo.lock` and `src-tauri/gen/` (schemas). `gen/` is now ignored; `Cargo.lock` is for the app and is left to commit.

Follow-up on 2026-11-27, for the open points above:
- **Pagination.** `GET` profiles and endpoints take `?limit=N&offset=M` and answer `next_offset` while more follow; the desktop reads pages of 200. Desktop IPC passes this one query form, and only on those two lists. `TestDesktopIPCListPages` covers pages and an offset past the end; `TestListPageRefusals` covers a zero or too-large limit, a negative offset, a missing, repeated or extra parameter, and a non-number.
- **One discovery request.** `GET /discovery` answers agents and tunnels from one snapshot, and the UI's two lists share that one request, so a slow agent is asked once per refresh.
- **Lock reason in the UI.** A controller refused by the writer lock exits with status 3. The supervisor waits up to 0.5 s for the exit status after a failed request and, on 3, answers "Another EgressLab controller is using this data directory. Stop it, then retry." (`reports_a_controller_already_running`, against the real sidecar; nine Rust tests pass).
- **Dev port.** `yarn tauri:dev` first checks that nothing accepts connections on 127.0.0.1:5173 and stops if something does; Vite runs with `--strictPort`. Checked both ways: with a listener on the port it stopped, and on a free port the app started.
- **CSP.** `http://127.0.0.1:8787` is removed; the window allows only Tauri's IPC origins and the dev server.
- Checks:
  - Go: `go test -race` (Go 1.25.1) and `go test` (Go 1.23.12) passed, and `go vet` passed for three systems.
  - Rust: `cargo fmt --check` and `cargo clippy -- -D warnings` are clean.
  - Frontend: Prettier is clean, and `svelte-check` reports 0 errors and the same two warnings.
- Mutation checks, each failed a test:
  - a `next_offset` on the last page;
  - a page one item too long;
  - accepting a repeated `limit` or one over 500;
  - dropping `/discovery` from the allowlist;
  - allowing a page query on any list;
  - another exit status in the supervisor.
- With a controller holding a scratch directory, `yarn tauri:dev` on that directory started four controllers for the first refresh, and each exited with the lock message. The window itself could not be captured from this terminal (no screen-recording permission), so the banner is for someone at the window to confirm. Afterwards no controller, app or Vite process was left.
- Codex's fourth review (of this follow-up; it changed nothing, the tree hash was the same before and after) found four issues. Three are fixed; Codex did not review the fixes.
  - A malformed query (`%zz`, `&`, a malformed extra pair, `;`) was dropped by Go's parser, so it listed everything or passed as a valid page. The raw query is now parsed strictly and refused with `BAD_PAGE` (added to `TestListPageRefusals`; going back to the lenient parser fails it).
  - With more than 200 items, a delete from the window could land between two pages of a refresh, which then kept the deleted item and dropped a valid one. The window's writes and paged reads now take turns. The real `api.ts` was bundled with a fake IPC of 250 profiles, and a delete was sent between pages. With the fix the read was a whole snapshot from before the delete; with the delete's turn removed, it kept `p0` and dropped `p200`.
  - The pipe worker did not know the deadline, so a request delayed in the hand-off could still be written after it expired. The worker now refuses an expired request and closes the pipe (`worker_does_not_send_an_expired_request`; without the check the controller received the request and the test failed 3 of 3 times). Ten Rust tests pass.
  - Left as a decision: development mode still trusts whatever serves port 5173. The preflight narrows this, but a process can take the port while the sidecar builds, and plain `yarn tauri dev` skips the check. A process of the same user can already write the data directory, so the risk is from another local user. A full fix would tie the page to this launch, or load bundled assets in development.
- Also added after the review, since nothing tested the single snapshot: `TestDiscoveryAPIUsesOneSnapshot` counts the agent's calls. `/discovery` makes as many as one `/agents` (4), and a second snapshot in the handler fails it (8). The real `api.ts`, bundled with a fake IPC, sent one `/discovery` for `getAgents()` and `getTunnels()` together, and two without the shared promise.
- After these fixes, `yarn tauri:dev` ran on a fresh scratch directory:
  - the controller was the app's child and kept its PID for 20 s;
  - nothing listened on 8787, and the controller had no socket;
  - after the app got SIGTERM, the controller was gone within 250 ms, and no app, controller or Vite process was left;
  - the real `state.json` and `runtimes.json` matched their hashes from before the run.
- The sidecar answered the UI's exact requests (`/profiles?limit=200&offset=0`, the same for endpoints, and `/discovery`) with 200.
- The two harness checks of `api.ts` were run once by hand; the desktop app has no frontend test suite to keep them in.

### More and longer proxy streams, and desktop follow-ups (2026-11-27)

The helper admitted at most 8 streams per runtime and cut each after 30 minutes. That was too few for a messaging client's parallel connections, and too short for its long-lived ones (WebSockets).

Changes:
- The helper admits 32 streams, admitted and waiting together, out of 40 connections, so 8 stay free for a release and other operations. A stream lives at most 24 hours.
- `serve-socks` and `serve-endpoint` serve 32 clients at once, and up to 32 more wait 10 s for a slot.
- Desktop:
  - `yarn tauri:dev` embeds the built frontend, so no port serves the window; `yarn tauri:dev:hmr` keeps Vite (see `docs/ARCHITECTURE.md`).
  - A timer refresh is skipped while one runs, and an older refresh never overwrites a newer one.
  - In the browser, each request is bounded at 15 s.
- CI has a macOS job for the Rust supervisor: it builds the sidecar, then runs `cargo fmt --check`, `clippy -D warnings` and `cargo test --locked`.

Tests:
- `TestProxyStreamClosedByRelease` now fills all 32 stream slots and sends the release through the helper's socket. With no connections reserved beyond the streams, the release is refused (connection reset).
- The helper IPC tests passed in `egresslab`, and `go test` passed for both modules with `-race` (Go 1.25.1) and with Go 1.23.12.
- The CI job's steps passed in a copy of the tree holding only tracked and unignored files: no `node_modules` and no frontend build, which the debug build does not need. Without the sidecar, `tauri-build` stops at compile time. The job has not run on GitHub yet.
- Desktop changes, each checked by bundling the real module with a fake IPC or `fetch`, and each check failed with its change removed:
  - the refresh after a delete kept its result while a slower timer refresh ended later, and a tick during a refresh was skipped;
  - a stalled browser request was rejected after 15 s; without the bound, it was still waiting after 20 s.
- `yarn tauri:dev`, started with no frontend build at all:
  - Cargo started only after both Vite builds;
  - the window's requests started the controller, and the controller kept its PID;
  - nothing listened on 5173, 1430 or 8787.

Lima's SSH sessions. Every stream runs one `limactl shell` for its whole life, and all of them share one SSH connection. Ubuntu's `sshd` allows 10 sessions on it (`MaxSessions`). Beyond that, `ssh` opens a connection of its own, and `sshd` drops some of those when many start at once (`MaxStartups 10:30:100`).
- With the default, 20 sessions at once all ran, 10 of them on their own connection; with 40 at once, 8 failed.
- After the drop-in below and a new master connection, 40 of 40 ran on the shared connection.

Applied to `egresslab` only; `egresslab-b` keeps the default:

```bash
limactl shell egresslab bash -c 'printf "MaxSessions 64\n" | sudo tee /etc/ssh/sshd_config.d/70-egresslab-sessions.conf > /dev/null && sudo sshd -t && sudo systemctl reload ssh'
ssh -o ControlPath="$HOME/.lima/egresslab/ssh.sock" -O exit lima-egresslab
```

Real run on `egresslab`, with the helper (`945b143f`) and `helperctl` built from the working tree, the rest of alpha.3, and `serve-endpoint` built from the working tree:
- The pin answered 5 of 5. The vault stage must be made while the helper is stopped; the route then probed and reserved at the first attempt, and a name request matched.
- 24 downloads at once, at 20 KB/s for 90 s each, next to a long download:
  - the lab namespace held 23 established connections after 30 s and 22 after 60 s;
  - 22 of 24 downloads ran at full rate, about 1.85 MB each;
  - a name request during the burst matched.
- The other 2 failed before connecting: their name lookups, each of which opens its own DoH stream, could not be dialed within the window (`DESTINATION_UNREACHABLE` after about 7 s). About 48 dials started at once.
- A first burst against proof.ovh.net does not count: that server answered 20 of 24 with HTTP 429, its own limit per address.
- Long downloads at 5 to 10 KB/s:
  - from Cloudflare, one ran past 30 minutes and was reset after 2162 s (36 minutes);
  - from OVH and Hetzner, two ended cleanly after exactly 1611 s at 5 KB/s, and one at 10 KB/s after 1008 s, so neither the time nor the byte count is fixed.
  - The helper logged nothing at any of these moments, and the monitor stayed healthy throughout: 209 checks, no check without an answer, no fault.
  - What ended these connections is unknown: the helper did not log why a stream ends. Since 2026-11-27 it does (see "Logs" under the proxy in `docs/PRIVILEGED-HELPER.md`).
- Cleanup: the hold released in 0.86 s with `generation_retired: true`; the build with the probe classes below then ran on the same route.

Limitations:
- A burst of new connections can outrun the dial budget of one traffic window, since every name lookup is its own DoH stream. Caching or sharing lookups would reduce this; it is left as a decision.
- On Lima, more than about 10 streams need the `MaxSessions` change above. WSL2 starts one `wsl.exe` per stream and has not run more than eight (see "Windows checks").
- The released binaries keep the old limits; this needs a new release.

Codex reviewed this work once; it changed nothing.
- Fixed: `yarn tauri:dev` started Cargo before the frontend build had finished, so it could embed the previous build. The build hook now waits (`wait: true`); with no build at all beforehand, Cargo started only after both Vite builds.
- Fixed: in the browser, a stalled request could hold a refresh, and with it every timer tick, for good. Each request now ends after 15 s.
- Left as a decision: on a Lima guest with the default `MaxSessions`, a burst of more than about 10 connections opens SSH connections of its own, and some can be dropped. The fix above is a guest setting, not code.

### Probe failure classes (2026-11-27)

A source that answered at all used to fault the lab, even when the answer said nothing about the egress address. The alpha.3 run lost a route to `HTTPS_REQUEST_FAILED` from ident.me, and nobody could tell what came back. The worker now reports one of seven classes:
- Three renew nothing and fault nothing, like a source that never answered: the check runs again 2 s later, and the lab faults only if the health expires (see `docs/PRIVILEGED-HELPER.md`):
  - `HTTPS_NO_ANSWER`;
  - `HTTPS_SOURCE_UNAVAILABLE`: 429 or 5xx after a verified TLS handshake;
  - `HTTPS_REPLY_INCOMPLETE`: a verified reply that timed out or was cut.
- The other four still fault at once: `HTTPS_TLS_FAILED`, `HTTPS_UNEXPECTED_STATUS`, `HTTPS_INVALID_RESPONSE` and `HTTPS_REQUEST_FAILED`.
- Monitor lines now name the reason of a check without an answer.
- `probe-egress-multi` and `reserve-egress` answer `EVIDENCE_UNAVAILABLE` for these three classes and leave the lab configured.
- Since 2026-11-28 (below) `HTTPS_TLS_FAILED` is split three ways, so the list now has nine classes.

### A TLS handshake cut short (2026-11-28)

What happened: ten minutes into the 24-hour soak, the monitor faulted the lab with `source cloudflare_trace: managed egress probe failed: HTTPS_TLS_FAILED`. Automatic recovery replaced the route in about 23 s, at the same address, and used one of its five attempts.
- The timing is consistent with a stalled handshake. The healthy check before ran from about 09:49:29 to 09:49:33. With the download running, the next check was due at about 09:49:45 (16 s after the last start), or at 09:49:53 by the routine 20 s, and the fault came at 09:50:05. So the faulting check took 12 to 20 s, while the healthy one before it took about 4 s. `HTTPS_TLS_FAILED` meant that bytes had arrived but the handshake never finished, so the source probably sent its first bytes and then nothing until the 10 s timeout. The worker's single fixed line cannot say more.
- An alert or a certificate failure would have ended within a second.
- ident.me had answered the pin on every check before. Cloudflare runs first, so ident.me was not asked in that attempt.
- With this change the hold would probably have been kept. The proof would be a `pin confirmed` line in a soak run with the new helper.

The worker now tells three cases apart where it reported one:
- **`HTTPS_TLS_INTERRUPTED`:** the first two bytes began a TLS handshake record. Then, before the handshake was verified, the request timed out or the connection was reset or became unreachable, and the handshake itself reported nothing else.
- **`HTTPS_TLS_ALERT`:** the source sent a TLS alert.
- **`HTTPS_TLS_FAILED`:** everything else unverified:
  - a certificate or a host name, even when the deadline is the error that comes back, as long as the handshake reported the refusal first;
  - a reply that is not TLS, or a single byte;
  - a close. Go reports a TLS `close_notify` as a plain close, so a close might be an alert.

On a pinned generation, an `HTTPS_TLS_INTERRUPTED` no longer faults if every other source answers the pin in its own window of the same attempt. The monitor then logs `probe source unavailable ... (HTTPS_TLS_INTERRUPTED, pin confirmed by 1 other); health not renewed` and checks again 2 s later.
- **Still faults:**
  - a first probe with no pin;
  - a second cut;
  - the other source without an answer, with a clock step, or seeing another address;
  - a clock step at the finish;
  - any window, cleanup or tunnel failure.
- **Still faults at once:** alerts, closes and certificate failures. A cut that keeps recurring faults when the health expires, as a source without an answer does.
- **Budget:** one cut costs about 13 s of the 30 s check, so two in a row fit within the 60 s health.
- **Recovery supervisor:** during a check, `ListLabs` still answers at once (the monitor marks the registry settled), and `HelperInfo` takes no lock, so a longer check is not an unreadable poll.

Tests:
- `TestManagedProbeNoAnswer` (27 cases) adds five rows:
  - a handshake prefix followed by silence and by a reset, both `HTTPS_TLS_INTERRUPTED`;
  - a handshake prefix followed by a close, one handshake byte, and a `close_notify` first, all `HTTPS_TLS_FAILED`.
- The alert row now expects `HTTPS_TLS_ALERT`, and the two bytes that are not TLS still give `HTTPS_TLS_FAILED`.
- `TestProbeTLSPrefix` covers the prefix check.
- `TestProbeHandshakeRefusedAtTheDeadline` checks that a refused handshake still decides when the deadline is what `Do` returns.
- `TestManagedMultiProbeInterrupted` (20 cases) covers:
  - the cut on either source, with the pin confirmed, and the pin confirmed followed by a step at the finish (a fault);
  - no pin; the other source without an answer, with a clock step, or seeing another address; both sources cut;
  - a wrong handshake peer; a window not closed; drift; a worker left running; cancellation; an expired window;
  - drift, a worker left running and cancellation also on the last source;
  - a wrapped failure, `HTTPS_TLS_FAILED` and `HTTPS_TLS_ALERT`.
- Mutations: 17 of 19 caught. The two that survived change nothing that matters:
  - letting a second cut through still faults, because the sample count check catches it;
  - counting a close as a cut still gives `HTTPS_TLS_FAILED`. Go reports the close to the handshake as an error that is no timeout or reset, so the refused-handshake check catches it.
- Passed:
  - the Windows tests;
  - `go vet` for Windows, Linux and macOS;
  - on WSL, as the normal user and with test binaries built on Windows: the probe tests above plus the Linux-only `TestManagedProbeFailureReason`, `TestManagedProbeWorkerError`, `TestManagedProbeReasonsRoundTrip` and `TestProbeFailure`;
  - after the soak (go1.27.4 on WSL, as the normal user): `go vet ./...`, `go test ./...` and `go test -race ./...` for the whole module.
- Installed in WSL `/usr/local/bin` after the soak's teardown, built from `c5b661f` (helper `b2147388`, probe `f973d429`). The `56e03a8` binaries are in `/root/egresslab-bin-backup-56e03a8`. The helper started with the soak's flags and answered `ping` and `list-labs`, and nothing was left after it stopped. A third soak run with a real hold started on it at 16:19 the same day.

Codex reviewed it once and found six issues; five were fixed:
- Fixed: a cut plus a clock step at the finish was soft, so a handshake that went stale during the attempt was never checked. It now faults.
- Fixed: Go reports a TLS `close_notify` as a plain close, so an alert record followed by it counted as a cut. Closes no longer count, and only a handshake record (22, 3) is a prefix.
- Fixed: one byte was enough for a prefix. Two are now required.
- Fixed: the request's deadline could hide a certificate refusal. The handshake's own error now decides.
- Fixed in the tests: the reset row now waits for the client hello and checks `SetLinger`.
- Left as before: a runner error that wraps both a hard failure and `ErrManagedProbeSourceUnavailable` or `ErrManagedProbeNoAnswer` would be misread. No worker produces one; this predates the change.

Tests:
- `TestManagedProbeNoAnswer` covers 22 cases against local servers, each with its class and consequence:
  - silence, refusal and a close before TLS;
  - 503 and 429;
  - a reply cut between lines, inside the status line, inside a header line, in the body or in a chunked trailer, and silence after TLS;
  - an untrusted certificate, another host name, a reply that is not TLS, two bytes that are not TLS, and a TLS 1.3 alert after the handshake;
  - 404, an encoded body, an empty body, and a complete malformed status line with or without a close after it.
- A cut is recognized when the connection was closed or reset below TLS while more of the reply was due. A TLS server that closes properly (`close_notify`) in the middle of a line still faults.
- `TestManagedProbeReasonsRoundTrip` maps every worker line back to the same reason and consequence in the helper. A line the helper does not know fails.
- `TestManagedMultiProbeNoAnswer` checks that the reason reaches the error.
- Linux: the agent, worker and helper tests passed in `egresslab-b`; macOS: `go test`, and `go vet` for three systems.
- Mutation checks, each of which failed a test:
  - a byte before a verified handshake counted as no answer;
  - a certificate failure counted as no answer;
  - a 503 or a cut verified reply counted as a failure;
  - a 404 counted as no answer;
  - the reason dropped from the monitor line;
  - an unknown worker line counted as no answer;
  - a close while more was due ignored, or any read counted as a close;
  - a TLS alert after the handshake reported as an invalid response.
- The first run of the certificate mutation was not caught, because the test read the expected consequence from the table it was checking. The soft classes are now listed in the test itself.

Codex's review (it changed nothing) found three gaps, all fixed with the tests above:
- a reply cut inside its status or a header line, which Go reports as a syntax error;
- a chunked reply cut in its trailer;
- a TLS 1.3 alert after the handshake, which was reported as an invalid response.

On Lima, `egresslab` ran this build: the helper `cc5bbfb5`, `helperctl` `5503fbc8` and the probe worker `5be57051`.
- `reserve-egress` probed and reserved at the first attempt.
- 8 minutes with two downloads at 20 KB/s and a name request every 15 s:
  - 23 of 23 name requests matched;
  - both downloads ran the full 480 s, about 9.8 MB each;
  - 24 healthy checks, none without an answer, no fault.
- ident.me answered every check, so no new reason appeared in the log.
- Afterwards:
  - the hold was released with `generation_retired: true` and the lab deleted;
  - the alpha.3 helper (`4f7faaea`), `helperctl` and worker (`e25ef9a6`) were reinstalled and the stage revoked;
  - nothing remained for `egresslab-lab-recover`;
  - `state.json` was unchanged;
  - the journal went from 77339 to 80689 bytes.

Limitations:
- A real 503 or cut reply from ident.me cannot be produced on demand, so the Lima run is a regression check only.
- Whether these classes cover the failures seen so far is unknown until the next one is logged with its reason.
- This needs a new release.

### Tests on Windows and release v0.3.0-alpha.3 on WSL2 (2026-11-27)

Tests of `bb8073f`:
- Windows, Go 1.26.2 and 1.23.2:
  - `gofmt` is clean, and `go vet` passes for all six release targets in both modules;
  - the controller passed: 547 tests and subtests.
- `TestManagedProbeNoAnswer` failed on Windows (fixed below). CI does not test the network agent on Windows.
- WSL, Go 1.27.4: `go test -race` passed for both modules.
- Desktop:
  - in a clean export of the tree (`yarn install --frozen-lockfile`): Prettier passed, and svelte-check reported 0 errors and 2 accessibility warnings;
  - the sidecar built, and `cargo fmt --check` passed;
  - `clippy` and `cargo test` cannot link on this machine (no MSVC `link.exe`); the macOS CI job runs them.
  - In the working tree, svelte-check reported a missing `@tauri-apps/api/core`: that `node_modules` predates the dependency.

Fixed: probe failure classes on Windows.
- Winsock reports its own error codes, and Go's `syscall.Errno.Is` maps none of them to the Unix names. A refused connection, or one aborted before TLS, was therefore classed `HTTPS_REQUEST_FAILED` instead of `HTTPS_NO_ANSWER`.
- The errno lists are now per system:
  - `managed_probe_errno_other.go` keeps exactly the previous values;
  - `managed_probe_errno_windows.go` has `WSAECONNREFUSED`, `WSAEHOSTUNREACH`, `WSAENETUNREACH` and `WSAETIMEDOUT`, which Go does not count as a timeout. A reset is `WSAECONNRESET`, `WSAECONNABORTED` or `ERROR_NETNAME_DELETED`.
- The worker runs only on Linux, so this changes no runtime behavior; the module's tests now pass on Windows as well.
- The "short reply, not TLS" test server wrote two bytes and closed with the client's hello unread. That close sends a reset, and Windows drops unread bytes on a reset, so the client sometimes saw no byte. It now sends FIN, then drains with a deadline.
- The test lists the expected codes for each system itself instead of reading the lists it checks.
- Checks:
  - removing any one of the seven Winsock codes failed the test on Windows;
  - the old test server failed it in 2 of 3 runs, as a race does;
  - the final version passed 20 times in a row on Windows, and the earlier one 10 times under `-race` in WSL. A full `-race` run passed with the final version.
- Codex reviewed it and found four gaps, all fixed: `WSAETIMEDOUT`, `ERROR_NETNAME_DELETED`, the drain without a deadline, and expected values taken from the list under test.
- Not covered on any system, before or after: `receivingConn` marking a reset as a close. Removing that changes no test result, because the reset error itself already counts as a cut.

The artifact (`egresslab-v0.3.0-alpha.3.zip`, the official build of `272917d`), checked again on Windows and in WSL:
- all 8 checksums verified, with exact members, owner `0/0` and modes 0755 and 0644;
- 24 of 24 binaries embed Go 1.23.12, `vcs.revision=272917d…` and `vcs.modified=false`;
- the docs are those of `272917d`, and no archive holds a key, state file, build path or egress address.
- The amd64 runtime went into WSL `/usr/local/bin` (helper `b37d812f`, worker `f32aaefd`). The alpha.1 binaries are in `/root/egresslab-bin-backup-alpha1`.

ident.me's address had changed:
- The helper's pin (from 2026-11-25) was no longer an answer for `4.ident.me`. Pinned HTTPS to it timed out even from the host's own network.
- Four `probe-egress-multi` attempts answered `EVIDENCE_UNAVAILABLE`, and the lab stayed `tunnel_configured`. The first, right after `connect-tunnel`, named Cloudflare as without an answer; the other three named ident.me.
- The pin was replaced as described under "Multi-source helper": the current single answer was verified by pinned HTTPS with certificate checks (3 of 3), staged, checked by `check-multi-probe-pin`, and renamed. The old pin is kept root-only.
- The Lima instances keep their own pins, and those may need the same change.

First hold, with the user's approval:
- `probe-egress-multi` passed at the first attempt (3.7 s); the hold was prepared, and an endpoint was created through the alpha.3 HTTP controller and served by `serve-endpoint`.
- Hostname requests: `api4.ipify.org` 3 of 3, `ifconfig.co` 3 of 3 and 8 of 8 concurrent, all at the reserved address. The Windows DNS cache held neither name.
- 108 s after the hold, after four healthy checks, the monitor faulted the lab: `monitor health expired`, 12 s after the last healthy check.
  - Cause: the WSL VM's clock ran about 4% slow against Windows, and its wall clock was stepped forward every 33 s.
    - The journal logged `Clock change detected` 931 times between the VM's boot the evening before and noon, and 55 more times after 19:00.
    - That the stepper is `systemd-timesyncd` is inferred from the 33 s cadence (its shortest poll interval); its log shows only the first synchronization.
    - The steps measured just after the fault were 1.07 and 1.11 s. Those at 19:27:30 and 19:28:03, during the hold, did not fault, and their size is unknown.
  - The helper refuses to trust health across a wall-clock step of more than 1 s (`evidenceClockStable`). The step at 19:28:37 came a second before the fault. Its refusal is by design, and it failed closed: the streams closed, new requests were refused, and the hold stayed.
- `release-egress` released it in 0.4 s with `generation_retired: true`.
- During the same period, `TestProxyStreamFirstRequestsJoin` failed once under `-race` in WSL; its message was not kept.
  - It then passed 20 times in a row, a full run and three runs of its package. Later it passed 100 of 100 times under `-race` while the clock was again stepping by more than 1 s.
  - Its cause is unknown.

`wsl --shutdown`, with the user's approval:
- The clock still ran 1.5 to 2.3% slow; right after the restart, the steps were 0.73 to 0.76 s every 33 s.
- During the second hold they were 0.79 to 1.00 s (0.999 s at 20:00:53).
- From 20:02, once the hold was over, they were 1.09 to 1.13 s again, so the restart helped for about ten minutes. The cause on the host is unknown.

Second hold, with the user's approval:
- `probe-egress-multi` passed at the first attempt (3.7 s), and `reserve-egress` prepared the hold in 3.6 s.
- Hostname requests: 3 of 3, 3 of 3 and 8 of 8 concurrent, all at the reserved address; the DNS cache held neither name.
  - 9 of these 14 requests took 2.3 to 7.3 s, and 5 took about 13 s. Why those 5 waited was not analyzed.
- Refused as expected: a wrong password, `1.1.1.1`, TCP port 53 and the name `localhost`. A normal request right after them matched.
- 360 requests on one kept-alive connection (3 a second for 2.5 minutes):
  - all matched, with no new connection;
  - median 0.31 s, 95th percentile 0.84 s, maximum 4.7 s;
  - 7 took over 1 s, each at a monitor check.
- The monitor reported 12 healthy checks, 16 to 25 s apart, and no fault until the kill switch.
- Kill switch, with a 50 KB/s download running and the lab's `wg0` taken down as root:
  - the lab had no route left;
  - three requests during the outage were all refused, and none was answered by another path;
  - the lab was `faulted` 5 s later;
  - the download ended (curl 56) after 17 KiB already buffered;
  - a new request was refused, and the hold stayed.
- `release-egress` released it in 0.3 s with `generation_retired: true`.

After:
- the endpoints were deleted through the API, and the labs deleted; `egresslab-lab-recover` found nothing;
- the helper stopped, leaving no namespace, table or process;
- `state.json` is unchanged, and `runtimes.json` differs only in the binding's `updated_at`;
- the journal went from 10180 to 13532 bytes;
- WSL keeps the alpha.3 runtime.

Limitations:
- A WSL VM whose clock runs a few percent slow faults every hold within minutes, once its steps exceed 1 s. On this machine a restart brought them under 1 s only for about ten minutes, and the second hold ran with as little as a millisecond of margin.
  - Before a real run, check `journalctl | grep -c "Clock change detected"`.
  - The helper now tolerates such steps; see the next section.
- Native Linux has still not run end to end.

### Wall-clock steps no longer fault a hold (2026-11-27)

What changed, with the details in `docs/PRIVILEGED-HELPER.md`:
- Between checks: the monitor's health and the verified evidence are timed on the monotonic clock, and bounded by their wall-clock age too (`freshSince`). A step alone no longer ends them, and a wall clock 60 s or more ahead (a paused VM) still does.
- During a check: a step that is the only cause ends the attempt like a source without an answer, with the reason `WALL_CLOCK_STEPPED`. This applies in the worker's attempt, and in the helper around the probe and at the renewal. The check runs again 2 s later and renews nothing meanwhile.
- An on-demand `probe-egress-multi` or `reserve-egress` across a step answers `EVIDENCE_UNAVAILABLE` and leaves the lab configured.
- Still faults, step or not:
  - an invalid observation;
  - a changed pinned address, generation or policy;
  - a failed window cleanup or readback;
  - a busy namespace or a tunnel that no longer verifies.

Tests:
- `TestManagedMultiProbeClockStepped` (agent) covers 11 cases:
  - a step within the 1 s tolerance passes;
  - 1.1 s forward as on WSL, 5 s forward at the finish, 1.5 s back between sources, a swing back, and a 500 ms nudge back each end softly: tunnel, pin and firewall unchanged, and the next attempt runs;
  - a step still removes the tunnel when it comes with a failed cleanup, with drift, with a changed pinned address, with two sources that disagree, or (at the finish) with a handshake from the wrong peer.
- `TestFreshSinceClockSteps`: the monotonic deadline, a reading before the record, 1.1 s ahead (fresh), 10 minutes ahead (not fresh), and a step back past the observation (fresh until the monotonic deadline, never after).
- `TestEgressMonitorClockStepped`:
  - a step around the probe, from its start or from its end to the renewal leaves the health and schedules the recheck, which then renews;
  - with an invalid observation, or one that started 10 s before the check, it faults.
- `TestGenerationProbeClockStepped`:
  - `EVIDENCE_UNAVAILABLE` with the lab configured, then a normal probe;
  - with an observation that started before the capability was issued, or finished in the helper's future, it faults.
- The helper simulates a step through `LabLifecycle.clockStable` (nil in production), because Go offers no way to build a time with a stepped wall clock.
- The earlier clock cases in `TestManagedMultiProbeLifecycle` moved to the new test, and the no-answer test keeps the source's own reason across a step.
- 17 mutations, each caught by a test:
  - in the agent (6): any step made soft even when joined with a failure; no soft path in the loop; a step at the finish faulting; the soft path skipping the tunnel check; no address comparison before the clock; the finish without the handshake peer check;
  - in `freshSince` (3): no wall-clock age bound; a step back ending it; no monotonic deadline;
  - in the monitor (5): a step around the probe or by the renewal faulting; the step checked before the time bounds, or before validity; no check from the probe's end to the renewal;
  - in the on-demand probe (3): no soft step; the step checked before the time bounds; bounds widened beyond the measured step.
- Not caught by a unit test: putting the step check back between checks, which needs a real step.
- Codex reviewed it. Fixed:
  - a step could hide a disagreement between sources, or a malformed handshake from the wrong peer at the finish;
  - the helper made an attempt soft before checking its times, so a step could hide an observation outside the attempt;
  - the monitor did not compare the probe's end with the renewal.
- Codex also flagged a pin set by an attempt that the helper then discards. That is intended: the agent verified that address.
- Paths that still fail on a backward step are listed in `docs/PRIVILEGED-HELPER.md`; they predate this change.
- `go test` passed on Windows (Go 1.26.2), and `go test -race` passed in WSL. `go vet` passed for linux, windows and darwin.

Real run on WSL2, with the user's approval for one hold:
- Setup:
  - the helper (`4446c8d2`) and the probe worker (`f9631f73`) were built from the working tree; the alpha.3 ones are in `/root/egresslab-bin-backup-alpha3`;
  - the rest of the runtime and the Windows controller were alpha.3;
  - `clockstep.py` sampled the VM's clock throughout.
- `probe-egress-multi` passed at the first attempt (3.6 s), and `reserve-egress` prepared the hold in 3.7 s.
- Hostname requests: 3 of 3, 3 of 3 and 8 of 8 concurrent, all at the reserved address. The DNS cache held neither name.
- 16.5 minutes of traffic:
  - 2100 requests on one kept-alive connection (curl reconnected twice), all at the reserved address: median 0.30 s, 95th percentile 0.81 s, maximum 8.8 s (the first request);
  - a 20 KB/s download alongside ended with curl 56 after 323 s (6.2 MB), before any step over 1 s, with nothing in the helper log. As on Lima, what ends such connections is unknown.
- The clock stepped 31 times, from +0.77 to +1.19 s; 15 steps were over 1 s, from 20:53 on.
  - The alpha.3 helper would have faulted the lab at the first of them.
  - The monitor reported 45 healthy checks.
  - Three checks met a step: `source ident_me: probe source unavailable; tunnel unchanged (WALL_CLOCK_STEPPED); health not renewed, 35s left`. Each recheck, 6 s later, was healthy.
- Kill switch, with `wg0` taken down:
  - three requests were refused, and none was answered by another path;
  - the lab was `faulted` 4 s later, and the hold stayed.
- `release-egress` released it in 0.3 s with `generation_retired: true`.
- After:
  - the endpoint and the lab were deleted, `egresslab-lab-recover` found nothing, and the helper stopped;
  - `state.json` is unchanged, and the journal went from 13532 to 15209 bytes;
  - WSL keeps the working-tree helper and worker. To go back to alpha.3, install the two binaries from `/root/egresslab-bin-backup-alpha3` into `/usr/local/bin`.

Limitations:
- The helper compared a capability's `issued_at` with its own clock with no allowance, so a WSL clock behind Windows could refuse a request. Since the next section but one it allows 4 s.
- Steps backwards were not tested on a real helper: at the time, correcting a forward step would have tripped `helperauth`'s rollback check, which then held until a helper restart (see the next sections).
- This needs a new release.

### Stream logs and network agent CI on Windows and macOS (2026-11-27)

- CI: the cross-platform job runs `go vet` and `go test` for the network agent on `windows-latest` and `macos-latest` too, not only on Linux. The Winsock failure above had gone unnoticed for want of it.
- The helper logs why each proxy stream ended and how many bytes it carried, without addresses. It also logs a fault that the keeper's traffic window finds (see "Logs" under the proxy in `docs/PRIVILEGED-HELPER.md`).
- Tests (Linux, under `-race`):
  - `TestProxyStreamEndReason` checks the naming;
  - `TestRelayProxyEndCause`, over real sockets, checks four ends: both sides closed, the destination reset, the client gone, and the context ended from outside. It also checks the byte counts.
- Three mutations each failed it:
  - consequences of our own close recorded as the cause;
  - the hang-up watcher without its cause;
  - the context read after the relay's own cancel.
- Codex reviewed it. Fixed:
  - the hang-up watcher could still write the cause while the relay returned (a data race);
  - a clean close of both sides was named `streams closed`, because the relay's own cancel came first;
  - the reason of a closed plane could be stale or carry a raw backend error, so the stream line no longer quotes it;
  - 32 stream lines could fill the 32-line log queue ahead of the fault line; the queue now holds 128.
- The new fault line prints its error as the monitor's fault line always did.
- Not yet seen on a real helper: the next run's long connections will show their reason.

### Clock rollback and host clock skew in authorization (2026-11-27)

What changed (`helperauth`):
- A rollback no longer disables authorization until a restart. While the wall clock reads earlier than the latest second seen, every capability is refused, and the latest second is never lowered. Once the clock catches up, authorization resumes.
  - Replay stays impossible: nonces are pruned only at recorded times, so a pruned nonce could only look valid again at an earlier time, which is refused.
  - The helper logs one line when authorization pauses, with how far behind the clock is, and one when it resumes. Before, the fault was silent.
  - Before, a rollback left a hold that `release-egress` could no longer release; only `recover-egress` after a guest reboot could.
- `issued_at` may lie up to 4 s ahead of the helper's clock (`MaxIssueSkew`). That is a second under the controller's 5 s allowance for evidence, so the truncation of `issued_at` to the second never lets the helper accept an attempt that the controller refuses.
  - The same allowance applies where the helper and `helperctl` compare an attempt's start with the capability's issue.
  - Expiry has no allowance, so a helper whose clock runs behind can accept a capability for up to 34 s instead of 30.
- A proxy request waiting for a window is refused at admission if its capability has expired meanwhile, or while the clock is behind. The permanent fault used to cover that.

Tests:
- `TestClockRollbackCannotRestoreConsumedNonce` covers four cases:
  - a capability minted at the rolled-back time is refused;
  - so is one a second before the latest time;
  - authorization resumes at the latest second;
  - the consumed capability is never accepted again.
- `TestClockRollbackLogged`: one line on pause, one on resume.
- `TestClockRollbackLiveNonceAndExpiry`: a consumed capability still live after the catch-up stays consumed, and `Unexpired` turns false at `not_after` and while the clock is behind.
- `issued_at` exactly 4 s ahead is accepted, and 5 s is refused, both by the verifier and by the response check.
- 7 mutations each failed a test: the latest time lowered by a rollback, a rollback refusing nothing, no skew, an unbounded skew, the probe start without the skew, no pause line, and `Unexpired` ignoring `not_after`.
- Codex reviewed it. Fixed:
  - a queued proxy request could dial after its capability expired, once the clock had caught up;
  - the log lines were written under the verifier's lock, so a stalled sink could stall authorization; they are now queued without blocking;
  - near the boundary, the helper could accept an attempt that the controller refused (hence 4 s);
  - the docs overstated the 30 s limit.
- `go test -race` passed in WSL, and `go test` and `go vet` (windows, darwin, linux) on Windows.

### Automatic route recovery (2026-11-27)

`serve-endpoint -recover` replaces a faulted route without a new start.
- **Approval.** `-approve -recover` approves, for this process only and only for the endpoint's profile, up to `-recover-attempts` automatic attempts (default 3, at most 20). They count for the whole process, unless `-recover-window` (1 h to 168 h, since 2026-11-28) counts only those of the last window. With `-recover-ip same` (the default) a new route must come back at the faulted hold's address; `any` accepts another one. Without `-recover`, nothing changes: a later hold needs a new, approved start.
- **One supervisor per profile** (since 2026-11-28). A `-recover` process holds `recover-<profile>.lock` in the reservation authority's folder (where the holds are, whatever `EGRESSLAB_DATA_DIR` says), and a second one for the same profile refuses to start. Endpoints of the profile without `-recover` still serve, and still need a new start after a fault.
- **What triggers it.** A supervisor polls the helper every 5 s. Only a `faulted` state of the served lab, read from the helper epoch, runtime and key that prepared the hold, starts a recovery. Anything else stops the endpoint and touches nothing:
  - a lab that is missing, in another namespace, or `sealed`;
  - another helper epoch;
  - three unreadable polls in a row. Since Step 44A a `LAB_BUSY` answer to the lab list is not unreadable: the route stays served, and only 150 s of busy readings in a row, with no successful reading between them, stop the endpoint. A busy reading neither counts towards the three nor resets their count.
- **During a recovery** every new connection is refused (the kill switch); the helper already closed the streams. A client keeps the route it found when it connected, for its DNS and its CONNECT, so no request mixes two routes.
- **Steps:**
  1. Release the faulted hold. It must confirm `generation_retired`. A busy journal, an unconfirmed release or an unconfirmed revocation is asked again up to 6 times, 1 to 16 s apart. `release-egress` documents that remedy, and the helper reports a fault before it has finished removing the tunnel.
  2. Delete the faulted lab. Since Step 44A it is deleted like a failed attempt's lab: only while no hold for the profile exists, read again before each try.
  3. For each attempt:
     - check that the endpoint, its runtime and the helper epoch are still those approved;
     - create a lab, connect the tunnel and probe it (four tries while a source gives no answer);
     - apply the address policy before any hold;
     - reserve (again while the journal is busy), re-read the endpoint's plan and serve the new hold.
  - A failed attempt's lab is deleted at once, unless a hold for the profile appeared meanwhile. Attempts back off from 30 s to 5 min.
  - Since Step 44A, a `LAB_BUSY` answer to these steps is asked again every 250 ms, for up to 45 s from the first, within the same attempt and without spending one. These steps are the deletes, the create, the connect, the probe and the reserve; the deletes also wait out a busy journal. Past 45 s, the recovery stops and leaves what exists.
- **Stops, leaving what exists:**
  - a failed or unretired release;
  - `STATE_UNCERTAIN` and the other unconfirmed or authority codes;
  - a helper that changed;
  - `LAB_LIMIT`;
  - the attempt budget. A fault with no attempt left releases nothing.
- **Under `same`**, the reserve's own probe cannot commit another address: the first probe pins the generation's address, and the agent faults a tunnel that reports another (sticky IP). A hold with another address would still be released at once.
- **Restarting the endpoint** with a hold and a faulted lab resumes the recovery. Without a hold, a crash between release and reserve, it refuses to start, as before.
- **Limits:**
  - each recovery adds a hold and a helper retirement record, so the journal (4096 reservations) and the helper's records (1024 per epoch) bound how often a profile can recover;
  - until 2026-11-28, `createLab` wrote `runtimes.json` back whole, so an `untrust-runtime` run at that very moment could be undone. Fixed since: see "Concurrency fixes after the external review".

Tests (fake runtime, real authority):
- recovery at the same address, the new hold minted, and the faulted lab deleted;
- refusal during the release and after it;
- the same-address policy making no hold and leaving no lab;
- another address accepted under `any`;
- a failed release, and anything but a fault, stopping;
- an uncertain probe stopping at once;
- release retries for the documented codes only;
- the budget leaving the next fault alone;
- a helper restart and a deleted endpoint stopping before a new lab;
- a lab with a hold left in place;
- flag validation.
- 11 mutations, each failed a test:
  - recovering a non-faulted lab;
  - reserving despite another address;
  - going on after a failed release;
  - no attempt cap;
  - admitting connections during a recovery;
  - retrying uncertain outcomes;
  - no release retry, or retrying any refusal;
  - releasing with no attempt left;
  - no preflight;
  - deleting a lab with a hold.
- `go test -race` passed in WSL.
- Codex reviewed it. Fixed:
  - the helper epoch was not carried into a recovery;
  - a leftover lab was deleted after the backoff, with no check for a hold;
  - a revocation the helper had not confirmed yet stopped the recovery;
  - the budget was checked after destructive steps, and `LAB_LIMIT` was retried;
  - Ctrl+C did not reach the supervisor, and could hide its last error;
  - a DNS lookup and its CONNECT could use two routes;
  - `-recover=false` was accepted on other commands;
  - two tests were too weak.
- Codex also flagged two points left as they are:
  - a hold committed at another address: the sticky pin prevents it;
  - the `untrust-runtime` race: noted above (fixed on 2026-11-28, below).

### Concurrency fixes after the external review (2026-11-28)

An external review of `c5b661f` found these in the controller. Each was checked against the code before it was fixed. Nothing changed in the network agent.
- **`runtimes.json` lost updates.**
  - Before: `createLab` and `existingLab` read the file, called the helper (seconds), then wrote back what they had read.
  - So an `untrust-runtime` meanwhile could be undone. Worse, two `serve-endpoint` processes recovering on two runtimes that share one data folder (one host outage faults both) could each drop the binding the other had just written. The loser's listener then refused every CONNECT ("endpoint binding changed"), or its recovery stopped.
  - Now every write goes through `control.UpdateRuntimeState`. It takes an exclusive OS lock on `runtimes.lock` (the state file is replaced by a rename, so it cannot carry the lock), reads the file again and applies only its own change.
  - Trust and binding are checked again inside the lock: an untrust, unbind or rebind meanwhile wins.
  - `delete-lab` clears only a record that names the deleted lab (namespaces are random).
  - `verify-lab` writes only if the record is still the one it checked before the helper call, and otherwise asks to be run again. `disconnect` then writes nothing.
  - No write holds the lock across a helper call. A lock held more than 10 s is reported as `runtimes.json is locked by another process`.
  - `Save` is no longer exported, so the compiler finds any writer that skips the lock.
- **The helper epoch during a recovery.** Before, the preflight checked the epoch, but `createLab` and the steps after it read `HelperInfo` again and signed for whatever epoch answered. A helper restarted in between got a lab and a hold, and only then did the recovery stop, leaving that hold to release by hand. Now the recovery's session carries the faulted hold's epoch, and `currentRuntime`, which every signed step goes through, refuses any other. The capability carries the epoch read there, and the helper refuses any epoch but its own, so the race is closed rather than narrowed.
- **One supervisor per profile.** Several endpoints may share a profile. Two `-recover` processes on it would both see the fault: one releases, and the other stops with its listener. Now `-recover` holds `recover-<profile>.lock` next to the holds, and a second one refuses to start. It waits up to 2 s first, because Windows may release a closed handle's lock a moment late. This costs something: one endpoint per profile recovers, and the others (without `-recover`) still need a new start after a fault. Serving several endpoints from one supervisor is left for later.
- **Half-closed streams.** After the client finished, a destination that sent nothing kept its helper slot until it closed (2 to 12 min in the first soak). The relay now ends it after 60 s of silence. DoH lookups were not the cause: they close their stream after each query.
  - The timer rearms itself on every byte, so a destination that keeps sending is never cut, and nothing applies while both sides are open.
  - It measures monotonic time, so a clock step does not move it.
  - It is armed before the FIN is forwarded, because that write can block behind a full upload pipe.
- **Recovery budget.** The budget is intended, so the default is unchanged. `-recover-window` (1 h to 168 h) can count only the attempts of the last window, so an unattended endpoint is not stopped by faults spread over weeks.
- Also fixed: when `createLab` created a lab but could not save its record, the attempt reported no namespace, so its lab was never dropped.

Tests:
- `TestUpdateRuntimeStateSerializesWriters` (16 writers, each with its own handle, all bindings kept) and `TestUpdateRuntimeStateRefusals` (a failing change writes nothing; a held lock is reported).
- `TestCreateLabKeepsAnUntrustMeanwhile` and `TestLabRecordsKeepOtherWritersChanges`, which write during the helper call of `create-lab` and `delete-lab`.
- `TestServeEndpointRecoveryRefusesAHelperRestartedAfterThePreflight`: no lab is made on the new epoch.
- `TestLockProfileRecovery` and `TestServeEndpointOneSupervisorPerProfile`.
- `TestSilentDestinationAfterClientFin`, `TestSendingDestinationAfterClientFin` (12 bytes over 1.2 s with a 1 s bound) and `TestSilentDestinationBothSidesOpen`.
- `TestRecoveryBudget` and the new flag cases.
- 10 mutations, each failed a test:
  - no epoch check; the committed `main.go` (unlocked writes); no OS lock; no profile lock;
  - the idle timer never armed; the timer ignoring traffic; the timer armed after the FIN;
  - the window ignored;
  - `delete-lab` clearing any record; `verify-lab` ignoring a change.
- `TestLateLabCommandsKeepANewerRecord` (a newer lab's record written during `delete-lab` and `verify-lab`) and `TestSilentDestinationAfterBlockedFin` came with the Codex round below.
- Passed on Windows: `go test ./...`, `go vet` for Windows, Linux and macOS, and the new tests 5 times in a row. The race detector needs WSL and waits until the running soak has ended.

Codex reviewed it and found eleven issues; nine were fixed:
- Fixed: a late `verify-lab` could overwrite a newer lab's record, and a late `delete-lab` could clear one written by a newer helper epoch.
- Fixed: the profile lock sat in the data folder, so two data folders could supervise one hold. It now sits next to the holds.
- Fixed: Windows may release a closed handle's lock late, so the profile lock now waits up to 2 s.
- Fixed: a FIN blocked behind a full upload pipe kept the idle timer from starting.
- Fixed: the timer used wall-clock time, and it could rearm itself once after the relay ended.
- Fixed: `-recover-window=0s` slipped past the range check.
- Fixed in the tests: one test raced with its cleanup over the bound, and the destination fixture held sockets for a minute.
- Left as they are:
  - **An `unbind-profile` run while a `create-lab` is in flight can be undone.** The unbind finds no lab yet. The create's lab then gets its record back, which describes what exists. If the profile was meanwhile bound to another runtime, the create reports that its record was not saved, and the lab waits for the helper's shutdown or `egresslab-lab-recover`.
  - **A `runtimes.json` that stays unreadable or untrusted after a recovery's `create-lab` leaves that lab.** The recovery stops and leaves what exists, as it does for every uncertain state.
- Not covered by a test:
  - the clock fix and the late rearm, which have no fake clock to drive them;
  - the profile lock's place next to the holds (the tests use one folder for both), its 2 s wait, and the namespace an attempt hands back after a record failure.
- What the evidence covers:
  - only the Windows lock path has run; on Linux and macOS the lock code has only compiled under `go vet`;
  - the bound is proven at the relay, but that closing the stream frees the helper's slot follows from the helper's design and has not been measured;
  - the third soak run (from 16:19) uses the `c5b661f` controller, so it exercises none of these fixes. Those binaries also ignore the new lock files, so the new CLI stays away from the real data folder until that run ends.

### Endpoint credentials, HTTP CONNECT and a DNS cache (2026-11-28)

Three changes for serving several applications through one endpoint, each reviewed by Codex separately. All are in the controller; the network agent did not change. `docs/PRIVILEGED-HELPER.md` has the details.
- **Stable credentials.** `serve-endpoint` keeps an endpoint's username and password across starts, so an application is configured once.
  - They are derived from a signature of the controller key over the endpoint ID and a random rotation nonce. Only the nonce is on disk, in `endpoint-credentials/`.
  - `endpoint-credentials ENDPOINT_ID` prints them; `rotate-endpoint-credentials ENDPOINT_ID` replaces them, from the next start of each listener.
  - `serve-socks` still draws new ones at every start.
  - The start line keeps its fields and adds `protocol`. The pair it prints now stays valid across restarts, so it is as sensitive as the password.
- **HTTP CONNECT.** `serve-endpoint` serves `http-connect` endpoints, which the store already accepted, with Basic proxy authentication.
  - It reads the head strictly, not with net/http's lenient reader, and accepts only `CONNECT host:port`.
  - From there it is the SOCKS5 path: the same port refusals, resolver, per-CONNECT authorization and relay, which is now one function shared by both front ends.
- **DNS cache.** Each route keeps its DoH answers for their TTL (at most 5 minutes, 1024 names).
  - Concurrent lookups of a name share one query and one stream slot, and a name already kept opens no stream at all.
  - Failures are never kept. An answer is dropped when the helper could not reach its address.
- **Fixed on the way:** an automatic recovery accepted a route whose stored port had changed, although the listener stays on its port. It now stops when the port or the protocol differs. A change it finds only after the new hold is prepared leaves that hold for `release-egress`.

Codex reviewed each step, and the fixes of one went into the next review; the fixes of the last round had a review of their own:
- **Credentials, 6 findings, all fixed.**
  - A refused signature (a locked Keychain) could still change the credentials: the nonce is now written only after the signature.
  - A deletion during a credentials command could leave a nonce for the deleted endpoint: the endpoint is checked, and the nonce removed, under the same lock.
  - The nonce's folder was not synced.
  - `serve-endpoint` read the credentials before its slow start, so a rotation meanwhile was missed: they are read once the port is bound.
  - Two doc claims were too strong: that a captured pair dies with the process, and what counts as a damaged nonce.
- **HTTP CONNECT, 9 findings, all fixed.**
  - A recovery could serve an endpoint edited to the other protocol (see above).
  - net/http's reader ignored `Transfer-Encoding` on HTTP/1.0 and accepted a field name followed by a space, so it was replaced by a strict reader.
  - The authority check let a path with a port reach the resolver, and accepted a bracketed IPv4 address.
  - A failed folder sync after a rotation read as a plain failure, and a new folder was never synced with its parent.
  - The doc said a rotation alone retires a captured pair.
  - One test read the fake runtime's state without synchronization, and one test was missing at the 16 KiB head limit.
- **DNS cache, 9 findings, 7 fixed.**
  - The TTL counted from the end of the stream's exit wait: it now counts from the answer.
  - An `A` record holding an IPv6 or a private address was kept as an answer: only public IPv4 addresses are kept now.
  - Any `RUNTIME_UNAVAILABLE`, even a runtime that failed before the helper answered, dropped answers: only the helper's own refusal does, now marked by `labruntime.ErrHelperRefusedStream`.
  - A query that panicked kept its name in flight, and a canceled caller could still start a query.
  - The strict reader accepted two `Host` fields or none, and control characters in field values.
  - A nonce write after a failed parent sync skipped that sync.
  - The second recovery check had no test.
  - Left as they are:
    - a late failed dial can drop a newer answer holding the same address, which costs one query;
    - after the 3 s exit wait a domain CONNECT can still meet `LAB_BUSY` when 31 other streams run (the doc said seven, from the old cap).
- **The fixes of the DNS round, 5 findings, 4 fixed.**
  - A lookup whose context ended while it waited for the lock could still start a query, and a waiting one could take a result that arrived with its end.
  - `Host: example.com:abc` passed the character check; a malformed request now gets 400 before its credentials are checked.
  - The doc overstated expiry: an answer that expires during the exit wait still serves its own lookups.
  - The panic test had no waiting lookup, and the curl test read `.curlrc` (now `-q`).
  - Left: helperctl answers for a helper it cannot reach with the same `RUNTIME_UNAVAILABLE` frame as the helper's own refusal, so such an outage drops the answers its failing clients used. Telling them apart needs a helperctl frame change, which waits for a runtime update. It costs one query per name.

Tests:
- `TestEndpointCredentialsStableAndRotatable`, `TestEndpointCredentialsRefusals`, `TestEndpointCredentialsConcurrentFirstLoads` (16 loaders) and `TestDeleteEndpointForgetsItsCredentials`.
- `TestServeEndpointKeepsItsCredentials`, including a rotation while the listener starts, and `TestEndpointCredentialsArguments`.
- `TestHTTPConnectRelaysEarlyData`, `TestHTTPConnectByDomainName`, `TestHTTPConnectAcceptsHTTP10`, `TestHTTPConnectEarlyDataAtTheHeadLimit` and `TestHTTPConnectSilentDestinationAfterClientFin`.
- `TestHTTPConnectRefusals`: 38 cases.
- `TestServeHTTPConnectEndpoint`, the protocol and port cases of `TestServeEndpointRecoveryNeedsTheSameHelperAndEndpoint`, and `TestServeEndpointRecoveryRereadsTheEndpoint`.
- The cache tests in `resolver_cache_test.go`: TTL and expiry, failures never kept, policy at lookup, one shared query, an abandoned query, a panicked query, TTL from the answer, `ForgetUnreachable`, bounds and the shortest TTL on the way.
- `TestHTTPConnectWithCurl` runs the real curl (HTTP/1.1 with a name and an address, HTTP/1.0, and without credentials for the 407) against `ServeHTTPConnect`, with a local page as every destination; it is skipped without curl.
- The transport test pins that the helper's `RUNTIME_UNAVAILABLE` refusal keeps its code and the refusal marker, which is what the cache acts on.
- Passed on Windows: `go test ./...` and `go vet` for Windows, Linux and macOS.
- 25 mutations, each failed a test (the 10 of the concurrency fixes above still fail theirs too):
  - credentials: read before the bind; the nonce written before the signature; a deleted endpoint not checked; the nonce kept on deletion;
  - HTTP CONNECT: early data dropped; authorization ignored; ports not refused; the guard and the recovery ignoring the protocol or port; the recovered route not compared; `Transfer-Encoding` on HTTP/1.0; lenient field names; brackets, `Host` and field values unchecked;
  - DNS cache: answers never expiring; failures kept; no shared query; an abandoned query not retried; an unreachable address kept; no bound; the alias TTL ignored; the TTL counted from the keep; unusable addresses kept; any runtime failure counting as the helper's refusal.

What the evidence covers:
- Unit and fake-runtime tests, and curl against the HTTP CONNECT front end alone. No browser has used an `http-connect` endpoint, and no real runtime has served one: the soak run holds the runtime, and the new CLI stays away from the real data folder until it ends.
- Not covered by a test:
  - the predicate in `socks.go` that joins the refusal marker with `RUNTIME_UNAVAILABLE` (the marker and the wrapper are tested on their own);
  - the folder syncs, which do nothing on Windows;
  - the credentials lock on Linux and macOS, which has only compiled.
- The race detector waits for WSL after the soak run.

### Tunnel registry foundation (Step 39.1, 2026-11-29)

The first step towards several tunnels in one runtime, from the external review of 2026-11-29. Only the network agent's managed tunnel backend changed. The helper's lifecycle keeps one tunnel slot, so nothing reachable over IPC behaves differently. `docs/PRIVILEGED-HELPER.md` ("Tunnel registry") has the details.
- **Registry.** `ManagedTunnelBackend` tracks its tunnels by lab namespace, at most one each, instead of a single `active` tunnel. Every operation (connect, verify, probes, traffic window, disconnect, cleanup) looks its tunnel up by namespace.
- **Marks and tables.** A tunnel records its fwmark and underlay table before the first kernel change, and keeps them until its link and table are confirmed gone. A connect redraws the link name, up to 8 times, until the mark differs from every tracked tunnel's. The underlay install refuses a mark or table recorded for another namespace.
- **Preflight.** `ConnectStage` uses the backend's own preflight, which accepts a tracked tunnel's table, confirmed and in a present, owned namespace. Every other table still blocks. Under the lock, just before its first kernel change, the connect then checks that each other tunnel's install was confirmed and that its table reads back exactly its policy.
- **Changed on purpose:**
  - `CleanupStage` returns nil for an owned namespace where nothing is tracked, instead of refusing because the one tracked tunnel is elsewhere. A namespace no longer owned is still refused.
  - A tunnel's stuck root link still blocks every new connect.
- **Unchanged:**
  - the create-lab gate, still the sealed backend's;
  - the lifecycle's single slot and its evidence, candidate, lease, monitor and proxy plane;
  - `manager.mu`, which still serializes every tunnel operation.

The review's other points:
- **Checked against the code:**
  - the singletons it names in the network agent are real;
  - the half-close timers: after the client's finish, 60 s without data from the destination end the relay; after the destination's finish, 30 s without data from the client do;
  - the recovery window is opt-in (`-recover-window`);
  - the latest binary has no soak run yet: the running soak uses `c5b661f`.
- **unbind-profile during create-lab.** Traced in the code, and later reproduced with the fake runtime (see "Profile binding lock" below); narrow:
  - `create-lab` binds the profile, then asks the helper.
  - An `unbind-profile` whose `ListLabs` lands before that helper call removes the binding.
  - The second update of `create-lab` only requires that the profile is bound to no other runtime, so it binds it again with the new lab.
  - The record then matches the helper, but the unbind was silently undone.
  - If a `create-lab` on another runtime bound the profile within that window, the first lab stays unrecorded while the profile is bound elsewhere.
  - A lock per profile around both commands closes it; done the same day, separately from this step.
- **CI** for commit `1bf2b81` was not checked: `gh` is not authenticated here.

Codex reviewed three rounds, each on the fixes of the one before:
- **First round, 4 findings, all fixed.**
  - (Medium) The preflight scans before the connect takes the lock. Another tunnel's install that committed but reported failure after the scan left a table the scan missed, and the connect went ahead. The connect now reads back every other tunnel's table under the lock; an unconfirmed install has no recorded policy, so it fails that readback.
  - A table replaced under a tracked tunnel's name kept the exemption, which judges by name. The same readback catches it.
  - The test fake built the nft listing itself, so a wrong endpoint or a missing drop rule still verified. It now accepts only the exact script.
  - No test kept a mark after a removed link and a failed table deletion.
- **Second round, 5 findings, 3 fixed.**
  - The readback ran before the endpoint lookup, leaving the lookup's time for a change. It now runs just before the first kernel change.
  - The fake's expected script came from the production generator; it is now written out in the test.
  - The doc said a connect reads nothing of another lab, and overstated what the readbacks guarantee against root.
  - Documented, not changed:
    - a table deletion that commits but reports failure keeps the tunnel tracked, and blocks new tunnels in every lab until a restart;
    - a clean disconnect between the preflight's scan and its ownership check makes that preflight refuse once (not reachable through IPC).
- **Third round, 4 findings, all fixed.**
  - The changed-table test changed the table before the connect, so it also passed with the readback before the lookup. It now changes it during the connect, after the lookup.
  - Three doc points: the refusal after a concurrent disconnect, the ownership `CleanupStage` still requires, and the half-close timers measured as silence.

Tests:
- `managed_tunnel_registry_test.go` runs one backend over two labs, each with its own kernel model. The fake accepts only the exact underlay script for the pinned endpoint and lists what was created.
  - `TestManagedTunnelRegistryHoldsTwoTunnels`: A and B both connect, with distinct marks, tables, link names and generations, and both verify. A second connect in either lab is refused.
  - `TestManagedTunnelRegistryVerifiesEachAlone`: a verify, and a failed verify that faults A, leave B unchanged and verifiable.
  - `TestManagedTunnelRegistryDisconnectsOne`: removing A by `Disconnect` or `CleanupStage` leaves B and its table, and A's lab takes a new tunnel.
  - `TestManagedTunnelRegistryFailedConnectKeepsTheOther`: a rolled-back B and an uncertain B remove nothing of A. A stuck root link blocks the next connect.
  - `TestManagedTunnelRegistryUniqueMarks`: a colliding draw is redrawn, 8 collisions refuse with no kernel change, and a tunnel whose table removal failed keeps its mark until a retried removal succeeds.
  - `TestUnderlayRefusesSharedMarkOrTable`.
  - `TestManagedTunnelRegistryTrafficWindowBindsItsLab`: A's generation and address open no window for B's lab.
  - `TestManagedTunnelRegistryRechecksOtherTables`: an unconfirmed install, and a table replaced under its name, refuse a new connect without faulting the other tunnel.
  - `TestManagedTunnelPreflightKnowsItsTables`: tracked tables pass. These are refused:
    - a table without a tracked tunnel;
    - the table of an untracked namespace;
    - a tracked but unconfirmed table;
    - a table whose namespace is gone.
    `ConnectStage` brings up B beside A end to end.
- The existing tests now read `b.tunnels[vpnTestNS]`. The one that expected `CleanupStage` to refuse for another namespace now expects nothing to be touched there.
- Passed on Windows: `go test ./...` for the network agent; `go vet` for Windows, Linux and macOS (test files included; the code has OS build tags only); `go build` for Linux.
- 23 mutations, each failed a test:
  - preflight: any table, an unconfirmed table, a gone namespace's table, or a table not compared by name counted as ours; `ConnectStage` on the sealed gate;
  - marks: never checked; faulted tunnels not holding theirs; a mark freed before its table is gone; the install allowing a shared mark or table; the tunnel not recording its mark;
  - isolation: one tunnel per backend; a disconnect forgetting every tunnel; a cleanup, verify, single-source or multi-source probe, generation read or traffic window taking another lab's tunnel;
  - the readback before the first kernel change: removed, skipping faulted tunnels, or moved before the endpoint lookup;
  - the underlay script without its drop rule.

What the evidence covers:
- Unit tests with fake kernels on Windows only. No Linux run yet: the soak run holds the WSL runtime, and extra load there can time out its monitor. The Linux-only tests and the race detector wait for the end of the run.
- No two tunnels have run on a real kernel; the helper cannot create them yet.

### Profile binding lock (2026-11-29)

The `unbind-profile`/`create-lab` race from the review above, fixed in the controller lab CLI. `docs/PRIVILEGED-HELPER.md` ("Trusted runtimes and profile bindings") has the details.
- A lock per profile, `binding-<profile>.lock` next to `runtimes.json`, is held across the helper call by:
  - `create-lab`, `unbind-profile` and `verify-lab`, which wait 2 s for another holder, then answer `LAB_BUSY`;
  - `delete-lab`, which waits up to 150 s rather than refuse a cleanup;
  - an automatic recovery, for its whole attempt, from before its preflight. It waits up to 150 s outside its operation's timeout. Its `create-lab` refuses a profile found unbound with `OWNERSHIP_MISMATCH`, which stops the recovery.
- `disconnect` never waits for it.
- Reproduced first: `unbind-profile` during the helper's `CreateLab` succeeded, and the record then bound the profile again.

Codex reviewed two rounds:
- **First round, 6 findings, 3 fixed.**
  - A recovery could bind an unbound profile again: an `unbind-profile` after the attempt's preflight, before its `create-lab`.
  - A manual command holding the lock past 2 s cost a recovery an attempt.
  - A late `verify-lab` record could bring back a deleted lab's binding.
  - Documented, not changed:
    - `untrust-runtime` takes no binding lock;
    - a controller killed after sending `CreateLab` releases the lock while the helper may still create the lab;
    - a data folder writable by other users lets them replace any lock file.
- **Second round, 6 findings, all fixed.**
  - A `delete-lab` between another command's helper answer and its record left the deleted lab's record: `delete-lab` takes the lock now.
  - The recovery waited for the lock after its endpoint check, so an endpoint deleted meanwhile still got a replacement. Its wait also ate the operation's 300 s. The attempt now takes the lock first, outside that timeout, and keeps it.
  - An ended context could still take a free lock, and a wait could overshoot its limit.
  - The recovery wait test passed even if the recovery skipped the lock: it now checks that `CreateLab` comes after the holder lets go. A mutation showed the test really timed the faulted lab's `delete-lab`, which waits too, so the holder now takes the lock between two attempts.
  - The doc overstated which error stops a recovery after an untrust.

Tests:
- `TestCreateLabHoldsTheProfileBinding`: during the helper's `CreateLab`, each of these gets `LAB_BUSY`:
  - `unbind-profile`;
  - `create-lab` on the same runtime;
  - `create-lab` on another runtime;
  - `verify-lab`;
  - `delete-lab`.
  The record and the single `CreateLab` are kept, and the usual order works afterwards.
- `TestBindingHoldersRefuseOthers`: the other way round, `create-lab` during `unbind-profile`'s `ListLabs`, and `unbind-profile` or `delete-lab` during `verify-lab`.
- `TestServeEndpointRecoveryHoldsTheBinding`:
  - an `unbind-profile` during the attempt gets `LAB_BUSY` and the recovery succeeds;
  - one before the attempt stops it at the preflight;
  - a binding removed without the lock during the attempt stops it with `OWNERSHIP_MISMATCH`.
  None binds the profile again.
- `TestServeEndpointRecoveryWaitsForTheBindingLock`: another holder takes the lock for 1 s between two attempts, after the faulted lab's `delete-lab`. The second and last attempt still succeeds, and creates its lab only after the holder let go.
- `TestLockProfileBinding`:
  - one holder per profile, while other profiles stay free;
  - the recovery lock is a separate file;
  - a waiter canceled by its context gives up;
  - a waiter is served when the holder lets go;
  - an ended context gets nothing.
- Passed on Windows: `go test ./...` for the controller; `go vet` for Windows, Linux and macOS. The new tests passed 3 runs in a row.
- 12 mutations, each failed a test:
  - no lock in `create-lab`, `unbind-profile`, `verify-lab` or `delete-lab`, or released before the helper call;
  - one lock file for every profile, or the recovery's file;
  - a recovery that waits only 2 s, binds an unbound profile, takes the lock after its preflight, or holds none;
  - an ended context still taking a free lock.
- Not covered: the lock on Linux and macOS (`flock`) has only compiled here, and the race detector waits for WSL.

### Performance pass: the controller (2026-12-05)

"va phai toi uu hieu nang cho ca project nua ... toi muon test it nhat cover dc nhieu case nhat". The user's choices: the controller and the app now, the helper later and only where measurement shows a gain; a design first for the CONNECT path (`docs/CONNECT-LATENCY.md`). Windows only; no runtime, hold or reservation authority was touched. The one WSL command run was `egresslab-helperctl helper-interface` and `helper-info` (read-only, as the app runs them), timed: 112 to 146 ms per `wsl.exe` process.

- **A CONNECT's controller share:**
  - The hold lookup parsed and verified the whole journal on every CONNECT: 3.4 ms at 16 holds, 24 ms at 256, 364 ms at 4096 (`BenchmarkReservationLookup`). The read path now reuses the parse of identical bytes (same SHA-256), still locking, flushing and reading the journal each time: 1.7, 2.7 and 26 ms. `TestParsedJournalsFollowTheBytes`: each read is kept, an appended hold is seen, a journal damaged or cut after a read is refused, a caller's copy changes nothing kept. Mutations (ignore the digest; return the kept slice; never keep) fail it.
  - `HelperInfo` ran two processes per CONNECT with the installed helperctl, which predates `helper-interface` but prints the level in `helper-info`; it now runs one while the same helper answers with a level, and the full sequence on a level of 0, another helper or a refused `helper-info` (`TestHelperInfoRemembersAnInterimHelperctl`, with process counts; a mutation of any of the three fails it).
  - What is left: about 2 ms (the authority folder's canonical-path and same-file checks, kept) and two `wsl.exe` processes, then the helper's traffic window. The options for those are in `docs/CONNECT-LATENCY.md`, for the user to decide.
  - Not changed: the regular expressions that validate IDs. After the journal change they are under 2% of a CONNECT's controller time.
- **Test time** (`go test ./...`, Windows): the sum of the tests went from 113 s to about 72 s, and the slowest package (the bound on the run) from 32 s to 22 s.
  - `control.ProfileLockWait` (2 s, for a lock Windows releases late) was waited out in full by every test that holds a profile's recovery lock on purpose. It is exported, and `TestMain` in `control`, `desktop`, `labops` and the lab CLI sets 200 ms; `TestServingAfterADeletionFindsItGone` keeps 2 s. desktop went from 32 s to 15 s.
  - socks5's refusal tests waited out the server's 100 ms linger for a client they never closed; the client now closes its side after reading the refusal (`endAfterRefusal`), as a client does. `TestRefusalsSurviveALateRead` still tests the linger. socks5 went from 20 s to 13 s.
  - A flake found by the repeated runs: `TestCredentialsReadIsBounded`'s abandoned key read, released at cleanup, could write in the temp folder while it was removed. The stand-in key store now answers an error once released.
- **Review** (an independent agent; agy once its quota returns): no high or medium finding. Fixed: the journal read dropped a read error that `io.ReadAll` had reported (now `bytes.Buffer.ReadFrom`, as before, into a buffer sized for the file); a refused `helper-info` on the remembered path failed instead of running the full sequence; the shared-lock read was written twice (now `readSharedJournal`); a test helper's comments and an unreachable return; the cache test could not tell a kept parse from none. Left: `ProfileLockWait` stays an exported variable of an internal package rather than a test-only setter; the cache keeps one entry per journal and never drops it.
- **Checks:** `gofmt`; `go vet` on Windows, `GOOS=linux` and `GOOS=darwin`; `go test ./...` on Windows; `control`, `desktop`, `labops` and the lab CLI 8 times in a row on Windows, socks5 6 times, the credentials test 30 times; in WSL `go test -race` of `control`, `desktop`, `labops`, `labruntime`, `socks5` and the lab CLI. Merged coverage on Windows: 85.1% of statements.

### Performance pass: the app (2026-12-05)

"ke ca fe lan be chu ko phai moi be": the app measured as the controller was. Production builds in Edge through Playwright, a frozen fixture (32 series, 1000 events) behind a stubbed IPC at 25 ms per request; function costs from the dev build's profiler. Nothing outside `apps/desktop` changed except the CI step below.

- **Measured costs, fixed:**
  - Every date, time and number built a new Intl formatter (`toLocale*String`, 82 µs for a time). `src/lib/i18n/format.ts` keeps one per locale, options and system time zone (2.2 µs), with the same text, "Invalid Date" included; a zone changed while the app runs is read again within a second. Activity also decides date-or-time from today's date, not from each clock tick. Script time per minute: Activity 2269 → 102 ms, Overview 668 → 154 ms.
  - The live series and the history (thousands of samples) sat behind deep proxies; they are only ever replaced whole, so they are `$state.raw`. Traffic Live 1669 → 410 ms per minute; Hour 160 → 34, Day 205 → 43 (the bytes per endpoint follow the history, not each live read).
  - The polls read nothing while hidden but, shown again, waited out their interval: up to 15 s for the shell's lists and 60 s for a day's history. A read that fell due now runs at once.
  - Moving between Overview and Traffic stopped the live read and read the 350 KB seed again; the stop now waits until the navigation ends.
  - The recovery policies were polled on every screen and read only by Profiles: −4 requests per minute on 11 of 12 screens.
- **Measured and left:** decoding (under 2 ms for the largest reply), identical replies (they already change no DOM), the immediate read on entering a screen, the shell's 6 reads every 15 s (a controller change), the clock tick while hidden.
- **Suggested outside the app, not done:** one shell snapshot or change token in the controller; a smaller live seed; requests that do not wait on one session lock in the Rust supervisor, where a slow `/runtime-targets` (up to 8 s) holds every poll behind it; pushed events and counters.
- **Tests:** `npm test` (vitest, 254 cases in 10 files, mostly tables): every route's reply decoded, and 48 malformed replies refused at the exact path; `request()` error mapping; rates and bytes in a range (restarts, counters going down, first-sample rule); serial refresh; freshness; incidents and event texts; the topology graph; the cached formatters against the calls they replace in en and vi; the polls with the window hidden and shown, and the live counters' subscribers (a swap in one flush, the last screen gone, the faster of two, retime, a stopped handle), on fake timers. CI runs it.
- **Checks:** `npm test`, `npm run check` (0 errors, 717 keys in en and vi), the build, Prettier; `yarn install --frozen-lockfile`; in Edge, the Batch 4 screens' scripts (stale, empty and failing reads, a controller restart: no errors, at most one read in flight, none after leaving a screen) and Profiles, Endpoints, Tunnels and Operations in en and vi, light and dark. After the review's fixes, the screens' scripts again (no errors; 26 of 26 cases) and the timings again: Traffic Live 366, Activity 88, Overview 155 ms per minute.
- **Review** (an independent agent; agy once its quota returns): no serious finding. Fixed: a formatter built before a time zone change kept the old zone; an invalid date threw instead of reading "Invalid Date"; the topology test's baseline came from the code it tested; the live counters' start, stop and release had no test. Each new case fails on a mutation of what it covers. Accepted, as designed: after Traffic on Hour or Day (live reads 5 s apart), Overview's live chart shows those samples until they leave its 180 s window, where the seed had 2 s ones; a gap left while hidden is no longer filled by the seed of the next screen. Profiles shows `—` in its recovery column for the one read after entering, which the shell made before.
- **Not checked:** slow replies (an 8 s `/runtime-targets`, the 15 s timeout) in the harness, and whether WebView2 reports a minimised window as hidden.

### Observability and diagnostics, Batch 4, on Windows (2026-12-04 and 05)

The user's pasted Batch 4 plan, built on Windows and committed by the user as `f78c8a7` (controller and screens) and `df98d91` (the screens' review fixes). What was built is in "Observability and diagnostics, Batch 4" in `docs/ARCHITECTURE.md`. No runtime, VM, hold, reservation authority or real profile was touched; the plan's section 9 (real profiles, recovery, Stop All, restart) waits for the user's OK, with fault injection only on a test runtime.

- **Tests added:**
  - `telemetry`: rates, the collector's spacing (`TestADelayedRoundIsNotFollowedAtOnce`), the ranges' slots, `TestRangeKeepsTheLiveSeriesFirst`, `TestTheLargestRangeFitsTheIPCReply` and `TestAShortListenerKeepsItsBytesInADay`.
  - `desktop`: the seven routes and their refusals; the event ring's bound and `truncated`, the largest after (`MaxUint64`), `TestTheLargestEventReadFitsTheIPCReply`; route and runtime events against the last readable snapshot; a listener's end and a replaced hold; topology before the runtimes are read; no `null` in any reply; and the Batch 3 items (`TestConnectAndImportRefuseASupervisedProfile`, `TestConnectKeepsTheRecoveryLock`, `TestConnectionCheckOverSOCKS5`, `TestCountStreamDirections`).
- **Reviews:** agy reviewed the controller (3 medium, 4 low, all fixed); an independent agent reviewed the screens (13 findings, all fixed), as `docs/NEXT_MILESTONES.md` lists. The first-sample rule of the ranges came from the screens' review.
- **Checks:**
  - On Windows: `gofmt`, `go vet` (Windows, `GOOS=linux`, `GOOS=darwin`) and `go test ./...` for the controller.
  - In WSL: `go test -race` of `desktop` and `telemetry`.
  - `npm run check` (0 errors, 717 keys in en and vi), `npm run build`, Prettier; in Edge through Playwright, the five screens and the diagnostics panel in en and vi, light and dark, with stale, empty and failing reads and a controller restart, against a stubbed IPC.
- **Not run:** the real app with these screens, and section 9.

### Comments thinned across the project (2026-12-04 and 05)

"xoa voi comment di, nhung cai nao that su can thiet thi comment, cua ca project": committed by the user as `c908033` (340 files, 2541 lines out, 1267 in).

- Go, the scripts, the Rust sidecar and the CI files. A comment stays where it says why, a limit, a format or a security reason, or which lock a function's caller holds; about 30 such lock clauses, dropped on a first pass, were put back.
- Go was checked to change nothing but comments: every file's tokens (comments skipped) and build directives match the baseline. The one other change in that commit is the telemetry first-sample fix and its test.
- The app (`apps/desktop/src`) had few comments; two that repeated their code went on 2026-12-05.

### Trust form: only targets whose helper answers (2026-12-04)

On `a2cc39f`, uncommitted. Windows; the WSL helper of run `app-20261204-iface` kept running. No runtime was trusted, and no authority file was touched.

- **Request.** A trust of `egresslab-kernel` failed at "Read the helper identity": that distribution is a test one with no helper. Then: "the thi disable no di".
- **Controller:**
  - `labruntime.Target` has `helper`, which the lister leaves `false`.
  - After a list, `GET /runtime-targets` asks each running target's helper at once (`labruntime.New(...).Transport().HelperInfo`, the read a trust makes first), for at most 3 s. One that has not answered by then reads `false`, and the list still answers.
  - A stopped target is not asked: asking would start it, and nothing starts the helper with it (no systemd unit yet; `docs/PRIVILEGED-HELPER.md` lists it as not done).
- **Frontend:** targets that are stopped or have no helper are disabled in the choice and read `stopped` or `no helper`. The first trustable target is picked, else the first running one. A hint says what to do: `limactl start` for a stopped Lima instance, start the helper for a stopped WSL distribution, or install and start it where none answers. Trust stays disabled on such a target.
- **Behaviour change:** a stopped WSL distribution could be chosen before, since `wsl.exe` starts it; the trust then failed at its first step unless something started the helper. It is now disabled.
- **Tests:** `TestRuntimeTargetsRoute` (now with `helper`), and `TestRuntimeTargetsAskTheRunningHelpers`: running targets asked, a stopped one not, a slow one reads `false` within the wait and the list still answers.
- **Real IPC** (the controller built to the scratchpad, a scratch data directory): `Ubuntu-22.04` read running with a helper; `egresslab-kernel` and `docker-desktop` read stopped, without a helper, in 1.1 s. With `egresslab-kernel` started (a `sleep` in it), it read running, without a helper, in 0.6 s.
- **Cost:** a read of `/runtime-targets` can hold the controller's one request at a time for 8 s, where it was 5 s (5 s for the list, 3 s for the helpers). Here it took 0.6 to 1.1 s. A helper that answers after 3 s reads `no helper` and is disabled until a Refresh; an older helper costs two runs in a row (`helper-interface`, then `helper-info`).
- **agy review:** no bug of high severity. Three low findings, all confirmed and fixed:
  - with no trustable target, the form picked the first target, which could be a stopped one listed before a running one with no helper, and gave the stopped one's hint. It now picks a running target before a stopped one;
  - `helperAnswers` would accept an empty name, and an empty WSL name runs in the default distribution, starting it. The lister never returns one; it now reads `false`;
  - the test's 100 ms wait could pass before its helpers were scheduled. The wait is now 300 ms, and the test waits for the slow helper to return before it checks who was asked, so a late answer reaching the view would show in the race detector.
- **Checks:**
  - On Windows: `gofmt`, `go vet` (Windows, `GOOS=linux`, `GOOS=darwin`), `go test ./...` for the controller, and the target tests 5 times after the review fixes.
  - In WSL: `go test -race` of `desktop` and `labruntime`, 3 runs each, then after the review fixes the target tests 10 times and `desktop` once more.
  - `npm run check` (0 errors, 397 keys), `npm run build`, Prettier, `git diff --check`.
  - The real IPC above ran before the review fixes, which change nothing for a named target.
  - Run before the review fixes only: the full `go test ./...` and the `GOOS=linux` and `GOOS=darwin` vets.
- **In the browser** (Vite on 5199 with Edge through Playwright, the IPC stubbed in the page and forwarded to the scratch controller, `/runtime-targets` replaced in four cases), after the review fixes:
  - this machine: `Ubuntu-22.04 · running` picked, `egresslab-kernel` and `docker-desktop` stopped and disabled, Trust enabled;
  - WSL, a stopped target listed before a running one with no helper: the running one picked, both disabled, the `helperMissing` hint, Trust disabled;
  - WSL, only a stopped one: the stopped-distribution hint, Trust disabled;
  - Lima, a stopped instance before a running one with a helper: the running one picked, Trust enabled;
  - Lima, only a stopped one: `limactl start old-vm`, Trust disabled;
  - no console error. A reply without `helper` (the earlier sidecar under a newer page, as with HMR) reads "Could not list the runtimes", `INVALID_RESPONSE`, `$.items[0].helper: expected boolean`.
- **Not run:** the real app with the change. The running one is the earlier build; `tauri:dev` and a build rebuild the sidecar with the page.

### Review of Batch 3 on Windows (2026-12-04)

On `e70f03f`; the fixes were committed by the user as `a2cc39f`. Windows, and WSL for unit tests only. No runtime, helper, hold, reservation authority or real profile was touched; the WSL helper of run `app-20261204-iface` kept running.

- **Request.** "review di", once the user had committed Batch 3 and its fixes (`e991679`, `7824895`, `d199fe2`, `e70f03f`).
- **Reviewers:**
  - Codex was not run: its config still names the model that failed on 2026-12-01 (not available to a ChatGPT account), and the config is the user's to change.
  - agy (read-only, `--mode plan`) reviewed the whole range.
  - A general-purpose agent reviewed the app, the Rust shell, and the app's schemas against the Go JSON.
  - Another compared the recovery moved into `labops` with the CLI's old code.
  - My own pass covered the desktop controller.
- **The move of the recovery:** `serve-endpoint -recover` behaves as before.
  - Unchanged: the order of steps, what stops it, retries and their timings, the budget, the operation timeouts, cancellation, the log lines and the locks.
  - One harmless difference: `WatchRoute` starts a new ticker for each watch, so the first read after a recovery comes up to one poll (5 s) later.
- **Fixed, controller:**
  - **Deleting an endpoint that another process served.** `Store.DeleteEndpoint` deleted an endpoint, and its nonce, while the CLI's `serve-endpoint` served it. That listener kept its port and refused its CONNECTs, and the port could be given to a new endpoint.
    - It now takes the endpoint's serving lock before the store's own, and refuses with `CONFLICT` (`ErrEndpointServed`) while any process serves the endpoint. This predates Batch 3, which added the lock.
    - A behaviour change: the HTTP API, and the app, answer `409 CONFLICT` for such an endpoint, where they deleted it.
    - A deletion takes the serving lock first, and a listener or a rotation takes it after the credentials lock. So a listener that passed its stored check, then waited for the serving lock a deletion held, would have served the deleted endpoint and written it a nonce. It now checks the stored endpoint again once it holds the serving lock.
    - Cost: while another process serves the endpoint, a deletion waits up to 2 s for the lock before refusing, and the app's delete holds the registry lock during that wait.
    - Tests: `TestServedEndpointIsNotDeleted` and `TestServingAfterADeletionFindsItGone`. Two CLI tests delete an endpoint while it is served. They now remove it from `state.json` by hand (`removeStoredEndpoint`), a case the per-CONNECT check still guards.
  - **Connect and Import config after an endpoint started.** Both checked for a served endpoint of the profile only at admission, and `Submit` admits before it takes the operation slot. An endpoint that started in between let a connect build a lab while that endpoint's recovery rebuilt the route.
    - Both now check again under the gate (`refuseServed`), for the endpoints this controller serves.
    - Still open, and logged: neither takes `recover-<id>.lock`, as Disconnect, Unbind and Delete do. A connect beside a lab CLI `serve-endpoint -recover` of the same profile is not refused. This predates Batch 3.
    - Test: `TestServedEndpointBlocksConnectAndImport`.
  - **Lost listeners.** If `served-endpoints.json` could not be cleared at startup, the endpoints it named were dropped and read `stopped` instead of `LISTENER_LOST`.
    - They are now reported, and the next controller reads them again.
    - Test: `TestLostListenersAreReportedWhenTheRecordStays`.
  - **The hold shown during a second recovery.** `endpoint-status` showed the hold the endpoint started on, which the first recovery had retired.
    - It now shows the hold of the endpoint's last route.
    - Test: `TestRecoveringEndpointShowsItsLastHold`.
  - **Folder sync.** The desktop's own files (`desktop-operations.json`, `served-endpoints.json` and `profile-recovery.json`) were replaced without syncing their folder, unlike `state.json`. On Linux or macOS, a crash could undo the replace.
    - `writeJSONFile` now syncs the folder (`control.SyncStateDir`). Windows has no folder sync.
  - **Cleanups:**
    - The recovery lock's refusal named only `serve-endpoint -recover`; it now names the app too.
    - `ReservationAuthorityAbsent` had taken over `canonicalAuthorityDirectory`'s doc comment.
    - The move left three unused CLI wrappers (`lockBinding`, `newLab`, `proxySetupTimeout`), removed along with an older unused alias (`errRouteRecovering`).
- **Fixed, app:**
  - **Delete during "Start endpoints".** An endpoint's Delete stayed enabled while `start_profile_endpoints` ran on its profile, and a delete then stopped that start at the deleted endpoint.
    - Delete and its confirmation are now disabled while an operation runs on the endpoint or starts its profile.
  - **Credentials during a rotation.** They could be read while a rotation of the endpoint was queued or running, and showed the old ones.
    - The button is now disabled meanwhile.
  - **Overlapping settles.** `settling` was a single flag: a recovery's settle that ended first unlocked mutations while a user operation's settle still waited for fresh routes.
    - It now counts settles.
  - **The Recovery dialog after a failed read.** After a failed policy read, the dialog opened with the defaults and could save them over the stored policy.
    - It now opens only on a policy read from the controller.
    - The page's Refresh now also reads endpoints and policies, and a new profile's policy is read at once.
- **Mutations:** undoing each of the five main controller fixes made its new test fail, the second check of the stored endpoint included.
- **Test names:** `TestUnreadablePoliciesStartNothing` started nothing; it is now `TestUnreadablePoliciesAreUnavailable`. `TestProxyListenerCountsItsClients` wraps the stream itself, so `countStream` in `ListenProxy` is untested (logged).
- **A flaky test.** One `go test -race ./...` run of the controller in WSL failed in `egresslab-controller-lab`, while every package ran at once. The log kept only its last 40 lines, so the failing test's name was lost. On the same tree, the next runs passed: seven of the package and two of the module. After the fixes, the module passed twice more.
- **Checks:**
  - On Windows: `gofmt`, `go vet` (Windows, `GOOS=linux`, `GOOS=darwin`) and `go test ./...` for the controller.
  - In WSL: `go test -race ./...` for the controller, after the fixes.
  - `npm run check` (0 errors, 394 keys), `npm run build`, and Prettier on the changed files.
- **Not run:**
  - the Tauri window with these app changes;
  - `cargo test` (no MSVC linker here); the Rust shell did not change;
  - a real runtime.

### Batch 3 review fixes: stop, drain and recorded recovery (2026-12-04)

On `7824895`; committed by the user as `d199fe2`. The work and checks below touched no runtime, VM, hold, reservation authority or real profile; the user's app was not running when the sidecar was rebuilt. The real run that followed, with the user's OK, is at the end of this entry.

- **Request.** A review the user pasted: P1 Stop All, three P2 items, and P3 kept as logged.
- **P1, Stop All.** `stop_profile_endpoints` stopped the profile's endpoints one by one and returned at the first that outlasted its wait, so the rest stayed served. The registry now asks every listener to stop at once (`signalStop`) and waits for them together under one deadline (`stopAll`). A late listener is `STATE_UNCERTAIN` naming it, which wins over a starting one. A profile ended by its recovery uses the same path. The operation's steps are now `check_profile`, `stop_listener`, `stopped`, once for all.
- **P2, a stop waiting for a recovery's gate.** The operation's worker calls `SignalStop` before it waits for the gate: the endpoints read `stopping`, refuse new clients and end their clients at once. When the profile's last listener leaves, its supervisor is cancelled, so a recovery phase holding the gate ends and frees it. The rest of the stop runs under the gate as before. A stop that leaves other endpoints served does not cancel the recovery. The engine lock is unchanged.
  - Not changed: a cancelled phase cancels its helper call in flight, which may have committed. Before, only a listener ending on its own mid-phase did this; now any stop of the profile's last endpoint during a phase does. Letting the call finish would change `labops.Recovery`, which the lab CLI shares. The user chose to keep it (2026-12-04); the real run below shows what it leaves.
- **P2, drain.** Each route now has `labops.RouteClients` instead of a bare counter. A client joins the route it read, and the join fails once the route is closed. A suspend closes every route of the profile under the registry lock, so the read and the count can no longer straddle it. The drain ends every joined client (its context is cancelled), then waits up to `drainWait`. Every route a recovery publishes comes from `EndpointLive`, with a new `RouteClients`.
- **P2, unrecorded recovery.** `trackedOperation.step` returns an error. The release and each attempt run only once their step is written; a nil store is an error, not a skip. A refused phase ends the recovery as `failed` with `OPERATION_STORE_UNAVAILABLE`, and the profile's endpoints end with that code (it has an `en` and a `vi` message). Production always sets the tracker (`handler.go`); only tests run without one.
- **Found while writing it:** after the shared deadline, `select` picks at random between an ended listener and the deadline, so a stopped endpoint could be named late. `stopAll` checks the listener first.
- **Tests:** `TestStopAllStopsPastASlowEndpoint` (the slow listener has the lower ID, since `servedFor` sorts), `TestAStopEndsARecoveryHoldingTheGate` (through `Manager.Submit`, a recovery holding the gate and waiting on its context), `TestDrainEndsTheFaultedClients`, `TestASuspendedRouteTakesNoClient`, `TestAnEndedRouteEndsItsClients` (labops: a closed route refuses a client, an ended one cancels it), and `TestAnUnrecordedRecoveryPhaseDoesNotRun`. `TestStartAndStopEveryEndpointOfAProfile` now expects the steps once.
  - Revert checks, each fix undone in a scratch copy of the module (not the tree): every test failed. Undoing the `select` fix failed 9 of 20 runs.
- **agy review** (read-only) of the diff: no deadlock, leak, uncounted client, unrecorded phase or change to the lab CLI. One bug, fixed: with the stop signalled before the gate, the listener could leave the registry before `StopEndpoint` ran, so `profileOf` found no profile and the stop did not wait for the supervisor it had cancelled, which still held `recover-<id>.lock`. The registry now remembers the profile of each endpoint whose listener ended; `served` is read first.
  - Second agy pass, on that fix: it holds in every order, `stop_profile_endpoints` included, and the map has no race. It found that clearing the remembered profile in `claim` lost it after a failed start (`unclaim`), so a later stop would skip the supervisor again; `claim` no longer clears it. An endpoint's profile never changes after it is created, so the remembered one cannot be wrong. It also noted that the new test could pass without the fix if the listener was preempted between leaving its profile and leaving the registry; the test's recovery now frees the gate only once the listener has left.
  - `TestAStopWaitsForTheRecoveryItCancelled` (a recovery that still writes its outcome after freeing the gate) failed 20 of 20 runs with the fix undone in the scratch copy, and `TestAFailedStartKeepsTheProfileOfAnEndedListener` failed with `claim` clearing it; both pass 20 of 20 under `-race`.
- **Checks:** `gofmt`, `go vet` (macOS, `GOOS=linux`, `GOOS=windows`), `go test -race ./...` after both agy fixes, the desktop and labops tests 3 times under `-race`, and `build:sidecar`.
- **Real run on Lima (18:06 to 18:12, after the user agreed to keep the behaviour and to run it for real).**
  - **Setup:**
    - the sidecar built from this tree, driven over desktop IPC by a scratch script, on the real data folder (the reservation authority is there); the app was not running;
    - runtime `egresslab`, helper `f2906eee`, not restarted;
    - profile C (`profile_8ac0406712275d35`, CA-28) and its endpoint `proxy_ba8e8a7cdcaf0f93`;
    - C's recovery policy on (same IP, 3 attempts) for each run, then back to off.
  - **Each run:** connect, start, `check_connection`, then one `ip -n <ns> link set wg0 down` (no process in the lab), then a stop at a chosen recovery step. Labs, holds and namespaces were read four times over 45 s, then Disconnect, a read 30 s later and the `egresslab-lab-recover` report. The recovery started 16.4 s and 16.6 s after the fault.
  - **A stop 2.07 s into `attempt`:**
    - The stop was queued 2.0 s while the attempt ended, and finished 2.14 s after it was sent.
    - The recovery reads `interrupted` at `attempt`. The controller log names the call: `probe-egress-multi`, killed (`STATE_UNCERTAIN: PermitMultiProbeV2 result uncertain`).
    - Left: the attempt's new lab, `tunnel_configured`, with no hold; the route read `attention`. Nothing changed for 45 s.
    - Disconnect deleted the lab in 0.63 s.
  - **A stop at the start of `release`:**
    - The stop finished in 0.11 s.
    - The recovery reads `interrupted` at `release` (`release of the faulted hold: context canceled`; the log shows no killed helper call).
    - Left: the faulted hold and its lab (`faulted`). Nothing changed for 45 s.
    - Disconnect released the hold, with its generation retired, and deleted the lab in 0.82 s.
  - **After each run:** no lab, hold or namespace, also 30 s later; nothing for `egresslab-lab-recover`; the policy back to off.
  - **A first try stopped before the fault.** Right after `connect_profile` succeeds, the operation slot stays busy for about 0.25 s (`OPERATION_ACTIVE`), and the script did not wait. Its hold and lab were removed at once with Disconnect, and nothing was left. The script now waits for the slot.
  - **Not seen:** a stop during the release call itself, or during the reserve. Those are the cases whose outcome is unknown.
  - **Real data changed:**
    - `profile-recovery.json` was created (C: off, same IP, 3, the default);
    - the journal grew from 172711 to 177728 bytes (three holds, three releases);
    - `desktop-operations.json` gained the runs' operations.
  - The helper keeps running, with no hold.

### Proxy integration Batch 3 in the desktop app (2026-12-04)

On `d0ddc36`; committed by the user as `e991679`, before the Rust changes below. macOS only. No runtime, VM, hold, reservation authority or real profile was touched, and the user's app was not running.

- **Request.** The user's pasted Batch 3 plan; "Gộp toàn bộ phần còn lại của Proxy Integration vào một đợt". What was built is in "Proxy integration, Batch 3" in `docs/ARCHITECTURE.md`.
- **Tests added:**
  - `labops`: `TestDeleteProfile*`, `TestProfileDeleterForTheHTTPAPI` and `TestReservationAuthorityAbsent` (`profile_test.go`), `TestRecoveryPolicy`, `TestRecoveryBudget` (moved from the CLI), and `TestProxyListenerCountsItsClients`.
  - The CLI: `TestDeleteProfileWaitsForTheRouteToBeGone`, `TestCreateLabReadsTheProfileUnderTheBindingLock`, and a rotation refused while served.
  - `control`: `TestServedEndpointCredentialsHoldTheRotation`, `TestAPIDeleteProfileNeedsItsGuard`, `TestDesktopIPCRefusesProfileDelete`, and the new allowed and refused IPC routes.
  - `desktop`:
    - profile delete, rotation (`OnlyWhileStopped`, `WithoutAKeyChangesNothing`), route publication and its copy, one hold per profile;
    - the supervisor: replacing every route, stopping the profile with each code, keeping its budget, and ending with the last stop;
    - drain, `lockGate`, tracked recoveries across a restart, lost listeners, an unreadable served record;
    - the policy routes and unreadable policies;
    - start and stop of every endpoint, listener operations kept in memory, the connection check and its refusals, and metrics in the view.
  - Mutations: reading the profile before the binding lock in `newLab` fails the race test, and a rotation without the serving lock fails the CLI and `control` tests.
- **Checks:**
  - `gofmt`, `go vet`, and `go test -race ./...` for the controller, twice.
  - `yarn run check` (0 errors, 393 keys), Prettier, `yarn build` and `build:sidecar`.
  - CI's soak tests now run as `python3 -I -B`, and the line in "Review list of 2026-12-04" says so.
- **Over desktop IPC with the built sidecar.**
  - Set-up: a scratch `EGRESSLAB_DATA_DIR`, and a scratch `HOME`, so the reservation root is not the real one (the lock it made was found there, and nothing new in the real directory).
  - Results:
    - Policy GET and PUT, including a partial body and 21 attempts refused with `400`.
    - `DELETE /profiles/{id}` refused (`IPC_OPERATION_DENIED`).
    - `delete_profile` refused with an endpoint (`PROFILE_HAS_ENDPOINTS`), then succeeded, and the policy went with it.
    - `check_connection` on a stopped endpoint: `ENDPOINT_NOT_SERVED`.
    - `start_profile_endpoints` unbound: `PROFILE_NOT_BOUND`.
    - After a `served-endpoints.json` naming an endpoint, the next controller showed it `faulted` with `LISTENER_LOST` and cleared the record.
  - **Found and fixed:** a rotation with no key in that data directory read `uncertain` (`INTERNAL`). The key is now read before the mutating step: `KEYS_UNAVAILABLE`, `failed`. The scratch directory has its own Keychain item, so the real key was not read.
- **In the browser** (Vite on 5199, and a stub that forwards to that sidecar over IPC and adds a ready route, a served and a recovering endpoint with metrics, a running recovery and a check result):
  - Profiles: the recovering banner, "2/2 đang chạy", the policy line, Stop endpoints, Disconnect disabled, and Delete disabled for the profile with endpoints.
  - The Recovery dialog was locked for the served profile. For the other profile it saved a policy through the real controller.
  - Delete with its confirmation ran the real operation; a toast confirmed it, and the operations page names the deleted profile by its ID.
  - Endpoints: the Traffic column, Check enabled only on the ready row, the exit IP note, the `Đang khôi phục` badge.
  - The credentials dialog showed the protocol, the proxy URL masked and then shown (its password percent-encoded), and Rotate disabled while served.
  - **Found and fixed:** the Recovery dialog threw `locked is not defined`, because a `{@const}` in the dialog's body is not seen by its footer snippet, and `svelte-check` did not report it. It is now a `$derived`.
- **agy review** (read-only, `--mode plan`): 17 findings, each checked in the code.
  - **Fixed, backend:**
    - A recovery with no endpoint left (the last one stopped between the reading and the suspend) passed a nil endpoint to `Recovery.Run`, a panic that would end the controller. The supervisor now returns on an empty or cancelled recovery, after the drain too, and `lockGate` reads the context before the gate.
    - The byte counter wrapped the runtime stream and hid `Done()` and `ReadEndedByFin()` from the relay, so a stream the runtime ended no longer ended its client at once. `countStream` keeps them; `TestCountedStreamKeepsItsEnd` pins `*labruntime.ProxyStream` to that interface.
    - Ending a profile (route lost, recovery stopped or exhausted) did not hold the operation gate, so an endpoint midway through its start was refused its stop and then served on with no supervisor. The profile's clients are now refused at once and its stop waits for the gate.
    - An ended listener freed its claim before it left its profile's routes and the served record, so a quick restart could lose both. It now frees its claim last.
    - A stop read the supervisor only when its endpoint was the last one, so it did not wait for a supervisor that another endpoint's concurrent end left to it. It now waits whenever the profile ended.
    - A tracked recovery ended without a reconcile, and the observer skipped a read under 5 s old: recovered endpoints read `degraded` and every button waited up to 30 s. Its end now makes the next round read the routes.
  - `TestSupervisorRecoversNothingOnceItsEndpointsLeft`, `TestARouteLostWaitsForTheStartUnderway` and `TestAStopWaitsForTheSupervisorItsEndpointEnds` each failed with its fix undone. `TestAnEndedListenerLeavesBeforeItsClaim` failed only with a delay injected, as noted below. `TestRefreshRoutesReadsAfterATrackedOperation` was added for the last fix.
  - **Fixed, app:** Connect disabled while an endpoint of the profile is served; Delete enabled only once the bindings and endpoints are read and no lab or hold is seen (an unread route, as with no authority, is left to the controller); the exit IP note only until the endpoint starts again or its profile recovers; Rotate follows the endpoint's state while the dialog is open; the profile counts as recovering from its endpoints' state, before the operation exists; the Recovery dialog saves a disabled policy whatever the attempts field holds.
  - **Fixed, docs and copy:** `rotate-endpoint-credentials` (not `endpoint-credentials -rotate`), what a recovery locks, and "new clients are refused" in the banner and the state's comment.
  - **Kept:** a rotation stays in memory, because a controller from before it refuses `endpoint_id` in the history. Logged as open.
  - **Applied later, with the user's OK ("sua di"):** `manages_profiles_and_refuses_activation` in `src-tauri/src/controller.rs` expected `DELETE /profiles/{id}` to return `204`. The IPC now refuses it, so the test expects `403 IPC_OPERATION_DENIED`.
  - `TestAStopOfTheLastEndpointEndsAnEndWaitingForTheGate`: a stop holding the gate, against a supervisor waiting for it in its end, returns (5 runs under `-race`).
  - Checks after the fixes: `gofmt`, `go vet` (macOS and `GOOS=linux`), `go test -race ./...`, `yarn run check` (0 errors, 394 keys), Prettier, `yarn build` and `build:sidecar`.
  - **Second agy pass, on the backend fix delta only.** It found no deadlock between the gate, the registry lock and the supervisor, and three bugs, all fixed:
    - The byte counter also hid `Exited()`, which the resolver waits on before a CONNECT takes the DNS stream's slot. `countStream` keeps it, and the test pins it.
    - A stop found no supervisor to wait for when the endpoint's own end had already left the profile, before freeing its claim. The registry now knows every running supervisor until its goroutine ends, and a stop waits for those of its profile whose last endpoint left. `stop_profile_endpoints` waits for them after its loop too.
    - Ending a profile gave up the operation gate before the recovery lock, so the next operation could find the profile supervised. Once every listener stopped, the lock is given up under the gate. A listener cleaning up after its own end now reads `stopping`, and is not briefly `ready` or `degraded`.
  - Tests: `TestAStopWaitsForASupervisorWhoseProfileAlreadyLeft`, and `TestAnEndedProfileIsUnlockedBeforeTheGateIsFree`, which records whether the gate was held at the lock's close. `lockGate` with an ended context and a free gate is also tested.
    - The first two passed with their fixes undone: the supervisor had not reached its watch, and the window was shorter than the poll. They now wait for the watch, and record the gate at the close. Each then failed with its fix undone, as did the earlier stop test.
    - `TestAnEndedListenerLeavesBeforeItsClaim` failed with its fix undone only with a 20 ms delay injected. Without one, the window is too short to hit, so it guards the order only loosely.
  - Checks: `gofmt`, `go vet` (macOS and `GOOS=linux`), `go test -race ./...`, and `build:sidecar`.
  - **In the browser after the fixes.** Same set-up as above: Vite on 5199, and a stub whose replies change with a mode file. Scratch profiles Beta (one endpoint) and Gamma (none) were added, and the stub adds a trusted runtime.
    - Beta's endpoint served with its route disconnected: Connect and Import disabled. Gamma: both enabled.
    - Gamma's Delete: enabled with the routes read, and with the routes unread (`INTERNAL`, as with no authority). Disabled while `endpoint-status` reads `STATE_UNAVAILABLE`.
    - Alpha with an endpoint recovering and no `recover_profile` operation: the banner reads "chờ các client đang mở kết thúc". Start endpoints and the stopped endpoint's Start are disabled.
    - The exit IP note: shown for a check after the endpoint's start, not for one before it.
    - Rotate in an open credentials dialog went from disabled to enabled when the endpoint stopped, and back when it served again.
    - Recovery dialog: with recovery on and attempts empty, Save was disabled. Turning recovery off enabled Save, and the real controller saved `enabled: false, max_attempts: 3`.
    - No console errors. The tab was closed, and the stub and Vite were stopped by PID.
- **Hardcoded values removed.** The user asked: "'check_connection'  da co sao con hard codecheck tat ca nhung cho dang hardcode di".
  - App: every value the controller sends or accepts now comes from one named object, with its list and type derived from it. That covers operation kinds and statuses, endpoint, route and observed states, runtime providers, proxy protocols and their URL schemes, the lab state, lifecycle states, route conditions, the operations filter, controller error codes, HTTP methods, name lengths, ID lengths, the default recovery policy and the startup refresh window. The unused `RuntimeStatus`, `TunnelStatus` and `EndpointStatus` types in `types/runtime.ts` were deleted.
  - Go: the protocols, `ValidProxyProtocol`, the listen host, the draft status, the port range and the name lengths are constants in `control`. The store, the listener's bind, the lab CLI and the connection check use them. The two poll intervals in `recovery.go` are named.
  - `endpoint-status` now carries `listen_host`, so the Endpoints view and the proxy URL no longer assume `127.0.0.1`. The tests' pinned key lists include it.
  - Kept as literals: component props (tone, variant, size), i18n keys, operation step names, test fixtures, the loopback checks of the controller's own HTTP address, and the legacy local agent's statuses (`agent_client.go`, behind `/agents`, which no UI calls).
  - **agy review of the pass** (read-only): every app constant matches what the controller sends, character for character, and no comparison, `Record` key or filter changed its value. Four Go spots were still literal, all fixed: the stored-name message (`2-64`, now from the bounds), the profile status `unconfigured` (now `control.ProfileUnconfigured`, in the store, its validation and the four signers), the listen host in `LookupEndpoint`'s message, and the observed runtime statuses (now constants in `desktop/runtime.go`, used by `RefreshRoutes`).
  - **A second sweep, from the definitions rather than guessed words:** every value of every Go constant block was searched across the controller, and every app constant value in all three quote styles. It found the HTTP API's error codes still inline (`BAD_JSON` three times, `RUNTIME_STATE_UNAVAILABLE` in three files, and eleven more), now one block in `control/api.go` (17 lines). In the app only CSS class names and ARIA attributes matched. Numbers in the app's scripts are component sizes, SVG geometry, HTTP statuses and named constants; the copy button's 1.5 s and the byte unit step were named. The proxy bind through `net.ParseIP` is covered by the lab CLI tests that dial the listener (`TestServeEndpointConcurrentClients`, `TestServeHTTPConnectEndpoint`).
  - **Rust, changed after the user's OK** ("sua di"; prepared and checked on a scratch copy while `tauri dev` ran, applied once the user had stopped it: "toi da tat, lm tiep di"):
    - `controller.rs`: the sidecar name, the `-desktop` flag, the IPC version, the reply status range, the main window's label (shared with the import command), the 500 ms and 20 ms exit-status timings, and four error messages that were repeated, one of them three times.
    - `wireguard_import.rs`: the operation's method, path and kind, the ID prefixes and lengths, and the picker's filter. The tests use the same ID constants; the wire values they pin (`"import_wireguard"`, `IPC_OPERATION_DENIED`) stay literal.
    - Checks: `cargo fmt --check`, `cargo clippy --locked --all-targets -- -D warnings` and `cargo test --locked` (15 passed), the tests with a scratch `HOME`, which stayed empty.
    - agy review (read-only) of these Rust changes and the Go error-code block: no constant differs from the literal it replaced; the new status check accepts the same replies; no inline duplicate is left in those files. It confirmed that the IPC answers a profile delete with `403 IPC_OPERATION_DENIED` (`TestDesktopIPCRefusesProfileDelete`), as the updated Rust test expects.
  - **Not applied:** agy noted that the app's decoder refuses an `endpoint-status` without `listen_host`, from an older controller. The app only talks to the sidecar built with it, as every other Batch 3 field assumes, so the field stays required.
  - Checks: `gofmt`, `go vet` (macOS, `GOOS=linux`, `GOOS=windows`), `go test -race ./...` after the agy fixes, `yarn run check` (0 errors, 394 keys), Prettier, `yarn build` and `build:sidecar`.
  - In the browser (same stub, the sidecar rebuilt after `listen_host`, before agy's fixes and the second sweep): the Listen column read `127.0.0.1:<port>` for served and stopped endpoints, and the HTTP CONNECT endpoint's proxy URL read `http://stub-user:…@127.0.0.1:41091`. No console errors; the tab was closed and the stub and Vite stopped.
- **Not run:** a real runtime, a real fault or recovery, a real endpoint, the connection check against the internet, and the Tauri window.

### Proxy endpoint manager in the desktop app (2026-12-04)

On `8be6dcc`, uncommitted. macOS only; no runtime, VM, hold, authority or real profile was touched, and the app the user had open was left running.

- **Request.** "lam 2 cai con lai": the two items the user's progress table marked not started, the WireGuard import and the proxy endpoint manager. This entry covers the endpoint manager; the import follows.
- **The serve path moved into `labops`.** `LookupEndpoint`, `ReadEndpointRoute`, `ReadEndpointPlan`, `RequirePreparingHelper`, `RequirePreparedLease`, `EndpointLive` and `ListenProxy` (from `serveProxy`). Each body was compared with the old one after normalizing names; the differences are the receiver, exported names, and `ListenProxy` returning a listener instead of serving and printing. The CLI's tests pass (19.6 s).
  - Mutations of the moved code: the dial guard, the lease's authority ID, the preparing helper's epoch and the live guard each failed a CLI test.
  - Three survived that were already untested before the move, logged in `docs/NEXT_MILESTONES.md`: the hold's helper epoch in `ReadEndpointPlan`, empty credentials in `ListenProxy`, and the trust re-read on each CONNECT.
- **Desktop controller:** the endpoint registry, `start_endpoint` and `stop_endpoint`, `GET /endpoint-status`, `GET /endpoints/{id}/credentials` (no-store) and the guarded `DELETE /endpoints/{id}`; Disconnect and Unbind refuse a served endpoint's profile.
  - Tests: `TestEndpointServesUntilStopped` (seven route readings), `TestEndpointStartRefusals`, `TestEndpointFaultIsShownUntilTheNextStart`, `TestEndpointStopThatOutlastsItsWaitIsUncertain`, `TestServedEndpointBlocksDisconnectAndUnbind`, `TestAdmitEndpointOperations`, `TestDeletedWhileServedStaysListed`, `TestEndpointRoutes` (status keys pinned; the password is never in the status) and `TestDesktopEndpointReadsAllowed` in `control`.
  - 17 mutations of the registry, the admission and the routes; all failed a test. "A fault only when the listener ends on its own" and "a start clears the fault" first survived and got cases of their own.
  - **History.** An old controller decodes `desktop-operations.json` with `DisallowUnknownFields`, so one `endpoint_id` in it would stop every operation there. Endpoint operations are now kept in memory only. `TestEndpointOperationsAreNeverWritten` runs a start, a connect and a stop with writes failing; both mutations (always writing, not filtering) failed it.
- **Frontend:** the `/endpoints` page, its state, schemas and services, the endpoint operations in the operations state, the profiles page's refusal note, and 56 keys in each language.
- **Checks:** `go build`, `go vet` (macOS and Linux), `gofmt`, `go test ./...` for the controller and `go test -race` for `desktop`, `labops` and `control`, Prettier, `yarn run check` (0 errors, 292 keys) and `yarn build` passed.
- **In the browser** (Vite on 5199, the IPC stub serving the endpoint routes, two endpoints: one on a ready profile, one on a disconnected one):
  - Start on the ready one ran `check_endpoint`, then `listening`, and the row read Ready with its start time; Start on the other was disabled with "Its profile's route must be ready."
  - With the routes 120 s old the served row read Listening; read again, Ready.
  - Credentials opened a `dialog` with the listen address, the username and a masked password; the eye button (`aria-pressed`) showed it, and closing the dialog removed it from the page.
  - The profile with the served endpoint offered Disconnect disabled, with "Proxy endpoint Browser socks is served from this profile. Stop it first."; the operations page named the endpoint.
  - Stop, a fault (Faulted with its message), a failed start (the row notes "Start endpoint failed at Bind the local port: …" and a toast), Delete with its confirmation, and New endpoint: disabled until valid, the port conflict shown in the dialog, then the new row.
  - A failed read cleared the table; `STATE_UNAVAILABLE` showed its banner and the unread state, no longer an empty list. Unreadable credentials showed `KEYS_UNAVAILABLE` in the dialog.
  - The page read correctly in Vietnamese.
- **Found and fixed during the run:** a failed or unfinished endpoint operation showed only a toast, now also in the row; an unreadable store showed "No proxy endpoint yet", now the unread state.
- **agy review** (read-only, `--mode plan`, on the diff against `8be6dcc`; it changed no file). Seven findings, each checked in the code; all held:
  1. The start ran the preparing-helper read and the busy-lease wait under one 45 s context, so a busy lease was cut short and failed uncoded. Each read now has its own bound, as in the CLI.
  2. A delete could pass its check while a start was between reading the endpoint and claiming it. The check and the deletion now hold the registry's lock (`whileIdle`); the app also disables Delete while an operation on that endpoint is queued or runs.
  3. An unreadable store answered no items and no `observed_at`: the endpoint settle waited its full 150 s with every button disabled, and served listeners vanished from the page. It now carries the snapshot's `observed_at` and lists the endpoints starting or served.
  4. An endpoint deleted after its claim showed no name, port or start time, `degraded` even while starting, and `listening` once the routes were stale. The registry keeps what it claimed, the state follows `starting`/served, and an item with its own error code keeps its state on the page; its credentials button is hidden.
  5. In-memory endpoint operations counted toward the 100 kept, so a busy session pushed written operations out of `desktop-operations.json` at the next write. Each kind is now trimmed on its own count.
  6. The startup reads did not wait for the endpoint view; now they do.
  7. `TestEndpointRoutes` pinned the status keys only for a stopped endpoint; it now pins them for a served one and an unreadable store too.
  - Also from the advisor: the credentials read could wait 10 s on the credentials lock, or longer on the key store, past the supervisor's 15 s, which restarts the controller and drops every listener. It is now bounded at 5 s (`503 KEYS_UNAVAILABLE`).
  - Tests: `TestDeletedWhileServedStaysListed` (now three readings), `TestDeleteKeepsStartsOut`, `TestCredentialsReadIsBounded`, `TestEndpointOperationsKeepTheWrittenHistory`, and the served and unreadable cases in `TestEndpointRoutes`. Nine mutations of the fixes (unlocked delete, missing degraded, store code ignored, no `observed_at`, no claimed metadata, total trim, unbounded credentials, unguarded delete, unread code dropped) each failed a test. The context fix has no test (see the gap in `docs/NEXT_MILESTONES.md`).
  - Checks again: `go vet` (macOS, Linux, Windows), `go test ./...`, `go test -race` for `desktop`, `labops` and `control`, Prettier, `yarn run check` and `yarn build` passed. The frontend fixes were not checked in the browser again.
- **Not run:** a real runtime, a real endpoint, and the Tauri window.

### WireGuard import in the desktop app (2026-12-04)

On `8be6dcc` with the endpoint manager, uncommitted. macOS and the `egresslab` Lima VM (tests in a temp dir only); no runtime was reinstalled, and no helper, hold, authority or real profile was touched.

- **Request.** The other half of "lam 2 cai con lai". The user chose a new signed helper operation and a native picker in Rust.
- **Helper (interface 2):** `StageWireGuardConfigV1`, with the config in the request frame and its SHA-256 in the signed intent. The helper takes the profile's guard, refuses while the profile has a lab or the runtime is closing, then consumes the capability and stages. A refused config answers `CONFIG_INVALID` and keeps the previous stage. `helperctl stage-config PROFILE_ID` reads `{capability, config}` on stdin.
  - An older helper answers "invalid request frame" without naming the operation, and an older helperctl its usage; both are read as `OPERATION_DISABLED`.
- **Controller:** `MintStageConfig` (the CreateLab policy plus the config's size and digest; a golden vector pins the signed bytes), `labops.Session.StageConfig` (binding lock, trusted runtime, interface 2, no lab), and the desktop's `import_wireguard` operation with its steps `validate` and `stage_config`. The config is passed in memory to the operation's run and cleared after; it is never in `desktop-operations.json`, a log or an error.
- **Desktop:** the Rust command `import_wireguard_config` opens the native picker, reads at most 16 KiB of a regular file, and sends the operation itself, so the file never reaches the webview. **Import config** on a disconnected profile asks first; a cancelled picker does nothing.
- **Checks:**
  - In the VM, `go test -race` for `helperipc`, `helperauth`, `agent`, `egresslab-helperctl` and `egresslab-helper` passed.
  - On macOS: `go test ./...` for the network agent and the controller; `go vet` for macOS, Linux and Windows; `gofmt`.
  - Rust: 15 tests (with the largest import passing the supervisor's 32 KiB limit) and `cargo clippy` clean.
  - Prettier, `yarn run check` (0 errors, 302 keys) and `yarn build` passed.
- **In the browser** (Vite on 5199, a stand-in for the Rust command): a staged import shows the new stage on the profile; a cancelled picker sends nothing; a file over 16 KiB and `CONFIG_INVALID` each show their message, and the controller still reads as reachable after a file error.
- **agy review** (read-only, `--mode plan`, on the import's diff against `8be6dcc`; it changed no file). Six findings, each checked in the code; all held:
  1. Copies of the config stayed in memory: the controller's IPC scanner kept the line in a buffer reused for the process's life (and a regrowing buffer left older copies), and decode errors and the helper's early returns skipped the clear. Now the scanner buffer is allocated at full size, the line and request body are cleared once answered (`TestDesktopIPCClearsEachLine`), the decoded config is cleared on a decode error, and the helper clears the request's config on every return. The Rust supervisor's encoded request and the Go decoders' own copies are not cleared; logged in `docs/NEXT_MILESTONES.md`.
  2. `validate` checked neither that the profile still exists nor the helper key, so an untrusted interface-1 helper read `HELPER_INCOMPATIBLE`, and a profile deleted while queued became `uncertain`/`INTERNAL` in `stage_config`. It now checks both, in Connect's order; three new cases in `TestImportConfigRefusalsBeforeStaging`.
  3. The stage, lifecycle and probe intent checks accepted a `config_sha256`, so an unsigned `StageInfo`, `VerifyLab`, `DeleteLab` or `Disconnect` carrying one was served. They now refuse it, and the foreign-field test has a config digest row.
  4. The picker's file was opened before its type was checked: a FIFO named `.conf` would hang the open and keep every mutation locked. The type is now checked first; the Rust test makes a FIFO.
  5. `TestImportConfigIsNeverWritten` looked for the base64 of the cleared (zeroed) config. It now encodes the secret; a mutation writing the base64 into the step name failed the new test and passed the old one.
  6. **Import config** stayed enabled beside a served endpoint (admission refused it only after the file was read). It is now disabled, like Disconnect and Unbind.
  - Mutations: removing each new `validate` check, each of the three digest checks and the IPC line clear failed a test.
  - Checks again: in the VM `go test -race` for the same five packages; on macOS `go test ./...` and `go vet` (macOS, Linux, Windows) for both modules, `go test -race` for `control`, `desktop` and `labops`, `gofmt`; the sidecar rebuilt, then 15 Rust tests and `cargo clippy -D warnings`; Prettier, `yarn run check` and `yarn build`. The screen change was not checked in the browser again.
- **Installed in Lima `egresslab`** (13:12, at the user's request: "xoa 1 key di de toi import thu xem dc ko", then "Cài lại egresslab"):
  - Before: no hold in the Mac's journal, and no lab or lab namespace in the instance. Profile C (`profile_8ac0406712275d35`) and D (`profile_25e63e05bc074f5d`) each had a stage there; `egresslab-b` had none.
  - The helper of run `app-6283cdc-fix-20261204` was stopped and the lock released; `vault-revoke profile_25e63e05bc074f5d` removed D's stage (the user has its `.conf`, to import it from the app).
  - The runtime was built from this tree into `build/runtime/wgimport-20261204` (helper `f2906eee`, helperctl `d217fe0f`) and installed with `wsl-root.sh install`; the `799aad78` set is kept in `/root/egresslab-bin-backup-799aad78`.
  - A helper runs under the runner lock `app-wgimport-20261204`, with 2 tunnel slots, logging to `/root/egresslab-app-wgimport-20261204.log` (script copy in `/tmp/tmp.augiQ0Milf`). `helper-interface` reads 2; `stage-info` reads C's old stage and `STAGE_NOT_FOUND` for D.
  - `egresslab-b` was not reinstalled: still `799aad78` (interface 1) under `app-6283cdc-fix-20261204`. At the user's request ("go cai ko dung di") it was then untrusted with `egresslab-controller-lab -approve untrust-runtime` (no binding, hold or lab on it); its helper still runs in the VM.
- **The user's run** (the Mac app started at 13:11 from this tree, on the real data directory and Lima `egresslab`; read back from `desktop-operations.json`):
  - 13:14: Connect of profile D failed at `read_stage` with `STAGE_NOT_FOUND`, as expected after the revoke.
  - 13:20:55: `import_wireguard` of D succeeded at `stage_config`; 13:21:01: Connect of D reached `route_ready`; 13:21:21: Disconnect succeeded.
  - 13:20:30: a trust of `lima` `egresslab1`, an instance that does not exist, failed at `read_helper` with `RUNTIME_UNAVAILABLE`.
- WSL still needs reinstalling with this build, which the user does.

### Untrust in the desktop app (2026-12-04)

On `5891418`, uncommitted. macOS only; nothing ran on a runtime, and the app the user had open was left running.

- **Request.** "go cai ko dung di, va cai nay chua co xoa va tao tren giao dien dung k", then "va lam di". `egresslab-b` was first untrusted from the CLI (see the import entry); trusting already had a form, untrusting had none.
- **Controller:** `untrust_runtime` (runtime ID only). Admission and the `check_runtime` step refuse an untrusted runtime and a bound one (`RUNTIME_IN_USE`); `check_runtime` also refuses while the journal holds anything the runtime owns. The mutating `untrust_runtime` step calls `labops.UntrustUnusedRuntime`, which checks the bindings again under the runtime state's lock. No call reaches the runtime. The CLI's `untrust-runtime` is unchanged and still drops the bindings.
- **Frontend:** an Actions column with **Untrust** on each runtime no profile is bound to (a bound one shows its count), a confirmation dialog, a banner for a refused request and for the last untrust that failed or did not finish, and the settle waits for a fresh runtime status as after a trust. `EGRESS_RESERVATION_HELD` now reads "An egress IP is still held. Disconnect the profile that holds it first." in both languages.
- **Tests:** `TestUntrustUnusedRuntime` (labops), `TestUntrustAnUnusedRuntime`, `TestUntrustRefusals`, `TestUntrustRefusedAtTheWriteFails`, `TestUntrustAdmission`, `TestUntrustRunsTheEngine`, and the request shapes.
  - 11 mutations; each failed a test after one was added: removing `RUNTIME_IN_USE` from the definite codes survived until `TestUntrustRefusedAtTheWriteFails`.
- **Checks:** `gofmt`, `go vet` (macOS, Linux, Windows), `go test ./...` for the controller, `go test -race` for `desktop`, `labops` and `control`; Prettier, `yarn run check` (0 errors, 315 keys), `yarn build`, and the sidecar rebuilt. `cargo test` was not run: no Rust changed, and its build would have replaced the sidecar under the app the user had open.
- **In the browser** (Vite on 5199, an IPC stub with one bound and one free runtime): the bound one showed "Bound profiles: 1"; Untrust on the free one asked first, sent `{"kind": "untrust_runtime", "runtime_id": …}` only, and the row went once it succeeded. A failed untrust showed "Untrust of lima · egresslab-b failed at Check that nothing uses it" with the hold message; a `409 RUNTIME_IN_USE` showed its banner. The page read correctly in Vietnamese, with no console error.
- **Not run:** an untrust from the real app (the user's app predates it and must be started again), and the Tauri window.
- **agy review** (read-only, `--mode plan`): six findings, five confirmed in the code and fixed:
  - `Untrust` built a runtime provider it never used, so a WSL runtime on a Mac (or a `native` one off Linux) failed `RUNTIME_UNAVAILABLE` and could not be removed. It now passes no provider; `TestUntrustAnUnusedRuntime` makes `newRuntime` fail.
  - A hold found by untrust can only be one no bound profile owns, which the app cannot release, so "Disconnect the profile" was a dead end. Untrust now refuses with its own `RUNTIME_RESERVATION_HELD`, whose text names the lab CLI's `list-reservations`, `release-egress` and `recover-egress`.
  - The refusal banner hid the warning of an unfinished untrust; they are now shown separately.
  - A step `untrusted` after the mutating step meant a failed record write after the untrust turned it `failed`. The mutating step is now the last, as for a trust.
  - Tests: the fake records the runtime it untrusts, the manager test uses an ID the fake does not invent, and the request shapes refuse a stage or a target alone.
  - Logged, not fixed: a narrow race with a concurrent lab CLI `reserve-egress` (see `docs/NEXT_MILESTONES.md`).

### Review list of 2026-12-04

On `5891418`, uncommitted, with the untrust and trust form changes. macOS only; nothing ran in a runtime. A list pasted by the user; each item was checked in the code first.

- **`TestServeReclaimsStalledHandshake` as root** (`network-agent/internal/helperipc`): confirmed. `Serve` refuses UID 0 and every other `serveTest` caller but `TestPeerRejection` (which never allows the caller's UID) calls `requireUnprivileged`; it now does too. A WSL distribution made with `wsl --import` runs as root by default. Not run as root here; `go vet` for Linux passed.
- **SOCKS5 address sent as a name** (`ATYP=3`, `socks5/server.go`): confirmed. `93.184.216.34` passed `validHostname` and went to DoH, which has no answer for it, so the client got a failure; HTTP CONNECT parses the address first. A name that parses as an address is now dialed as one, after the port checks and through the same dial policy as `ATYP=1`; an IPv6 one, `::ffff:` form included, gets "address type not supported" as `ATYP=4` does. `TestConnectByIPv4Literal` and four rows of `TestDomainRefusals`; both failed with the fix disabled. Also written into "Isolated DNS for domain names" in `docs/PRIVILEGED-HELPER.md`, `docs/ARCHITECTURE.md` and the `ServeConnWithResolver` comment.
- **README quickstart, step 7 (now 4)**: half confirmed. The desktop app at `5891418` does create endpoints (the Proxy endpoints page, `POST /endpoints`), but `scripts/build-release.sh` ships no desktop app. The step now gives the two HTTP calls, which were run as written against a controller on a scratch data directory (a `201` profile, then a `201` draft endpoint).
- **CI**: confirmed and added. The 182 soak tests (`python3 -I -B -m unittest discover`, Python 3.12 as on Ubuntu 24.04; all pass here on 3.14 and on the system 3.9, stdlib only), the controlled-origin `gofmt`, `go vet` and `go test` (built from its files, as it has no module), `yarn build` in the desktop job, and the Rust supervisor job on `windows-latest` as well as macOS. The workflow files parse; the Windows job was not run.
- **`release.yml`**: its default was `v0.3.0-alpha.4`; the version now has no default, so a run always names the one it builds.
- **Keychain**: confirmed on a scratch keychain (created in the scratchpad, an item added with `security add-generic-password`, then deleted; the search list was unchanged): the item's `decrypt` access trusts only `/usr/bin/security`, with `don't-require-password`, and another process read it back with `find-generic-password -w` at once, with no dialog. Written into "Controller and runtimes" in `docs/PRIVILEGED-HELPER.md`. The real key was not read.
- **Checks:** `gofmt`, `go vet` and `go test` for the changed packages (the full suites with the rest of this batch), and `git diff --check`.
- **agy review:** three findings, all confirmed and fixed:
  - on `windows-latest` the Rust job's steps ran in PowerShell, which splits `rustfmt,clippy` into two arguments and checks only a script's last exit code, so the failed install passed; the job now runs its steps in bash;
  - the quickstart staged the WireGuard config for `PROFILE_ID` (step 4) before the profile existed (step 7), and the API picks the ID; profile and endpoint are now step 4, before the config;
  - `010.0.0.1` and `93.184.216.34.` are not addresses to `netip.ParseAddr` and still went to DoH (for HTTP CONNECT too), since `validHostname` took an all-digit top-level label. No top-level domain is all digits, so such a name is now refused before any query (three rows of `TestIsolatedResolver`, which fail without the rule).

### Trust form: detected runtime and its targets (2026-12-04)

On `5891418`, uncommitted, with the untrust above. macOS only; only `limactl list` ran, against the Mac's two Lima instances, and no runtime was trusted.

- **Request.** After "INVALID_REQUEST · HTTP 400" on a trust: "tu nhan dien xem he thong dang dung wls hay lima ma mac dinh chon cho no. thu 2 Trust a runtime lam sao m nguoi dung co the biet dang co cai j tren may ma Trust a runtime".
- **Cause of the 400.** The form defaulted to `wsl` on the Mac; `labruntime.New("wsl")` fails off Windows, so admission refused the request as invalid. A name outside the controller's rule did the same.
- **Controller:** `labruntime.ListTargets` (`limactl list --format '{{.Name}} {{.Status}}'`; `wsl.exe --list --quiet` and `--list --running --quiet`, UTF-8 or UTF-16LE with or without a BOM) and `GET /api/v1/runtime-targets` in the desktop controller, bounded to 5 s, added to the IPC allowlist.
- **Frontend:** the trust form shows the detected provider and a choice of its targets not yet trusted, running or stopped. A stopped Lima instance shows `limactl start NAME` and cannot be trusted. A typed name only when the list cannot be read. Nothing installed, everything trusted and an unsupported platform each say so.
- **Tests:** `TestParseLimaList`, `TestParseWSLNames`, `TestWSLTargets`, `TestListTargetsOfOtherKinds`, `TestRuntimeTargetsRoute`, `TestRuntimeTargetsView` (with a list that outlives its wait), `TestDesktopRoutesAllowed`. 11 mutations, each failed a test; the one dropping the 5 s bound hung the test until Go's 10 min timeout, so that case now gives up after 1 s and fails.
- **Real IPC** (the controller built to the scratchpad, a scratch data directory): `GET /runtime-targets` answered `lima` with `egresslab` and `egresslab-b`, both running; `POST` was denied; with `limactl` off the `PATH` it answered `RUNTIME_TARGETS_UNAVAILABLE` with no items.
- **Checks:** `gofmt`, `go vet` (macOS, Linux, Windows), `go test ./...`, `go test -race` for `desktop`, `labops`, `control` and `labruntime`; Prettier, `yarn run check` (0 errors, 328 keys), `yarn build`, the sidecar rebuilt. No `cargo test`: no Rust changed.
- **In the browser** (Vite on 5199, an IPC stub with `egresslab` trusted): the form read "lima, detected on this machine" with `egresslab-b · running` and `lab-stopped · stopped`; choosing the stopped one showed the start command and disabled Trust; Trust sent `{"kind": "trust_runtime", "provider": "lima", "target": "egresslab-b"}`, after which only the stopped one remained. A WSL reply, a failed list (typed name, with the rule enforced), no targets, every target trusted, `native`, and a failed request each showed their own state, in Vietnamese, with no console error.
- **Not run:** `wsl.exe` (no Windows here), and the real app, which must be started again.
- **Then:** the list read is bounded hard, as the credentials read is: the reply goes out at 5 s even if the list ignores its context, and `limactl` and `wsl.exe` get a 1 s `WaitDelay`; the test's list now ignores the context and the view must answer within 0.5 s. A WSL runtime trusted as `ubuntu` no longer offers a listed `Ubuntu`, which the controller would refuse as already trusted. The stopped-instance hint ends with "then refresh", since the list is not polled. `operations.step.untrusted` is kept for untrusts the earlier build recorded.
- **agy review** of the trust form: five findings, all confirmed. Two were already fixed above (the hard bound with `WaitDelay`; a test list that ignores its context). The rest:
  - any non-zero exit of `wsl.exe --list --quiet` read as "no distributions", hiding a WSL that is not set up and parsing its message; now that is a failure, and the form takes a typed name. Only the running list's non-zero exit means none running (`wslList`, `TestWSLList`, six cases);
  - each Refresh started another read, each up to 5 s on the controller's one request at a time; reads are now never two at once, and the first waits for the page's first reads;
  - names now match in any case for Lima too, since the Mac's disk ignores case;
  - `TestRuntimeTargetsRoute` now waits for its manager.
- In the browser again: the WSL case, the hint, and an untrust refusal shown together with the last failed untrust (`RUNTIME_RESERVATION_HELD` and its new text).

### Review of `ab5f0cb`: one route read, one owner, unbind (2026-12-04)

On `ab5f0cb`, with the fixes uncommitted. macOS only; no runtime, VM, hold or authority was touched, and the app the user had open was left running.

- **Request.** A review pasted by the user: two P1 findings (the observer kept the holds of the last reconcile; Ready did not check one owner), two P2 findings (three separate reads that kept stale data; no way to clear a stale binding from the app), and a "not now" list, logged in `docs/NEXT_MILESTONES.md`.
- **Controller:**
  - `Refresh` reconciles in full: journal, runtime state, labs and leases. `TestRefreshReadsTheJournalAgain` adds a hold and then removes it between two rounds.
  - Ready needs the trusted helper (`RequireSigningRuntime`), the same helper epoch in the binding, the hold and the helper that answered, the same namespace in all three, the hold's key equal to the runtime's pinned key, and a lease for the journal's authority ID. `TestReadyNeedsOneOwner` has 14 cases, each reading `attention` with one part changed.
  - `GET /routes` replaced `/managed-tunnels`, `/reservations` and `/lease-status`; the IPC allowlist changed with it, and the three old paths are denied.
  - `unbind_profile`: the recovery lock and listener checks, the trusted helper, no hold for the profile, then `labops.UnbindProfile`. Tests: `TestUnbindOnlyWhatHoldsNothing`, `TestUnbindRefusals`, `TestUnbindRunsTheEngine` and the admission cases.
- **Mutations:** 15 against the new checks. 13 failed a test at once. "Hold namespace" survived and got a case of its own. "Reached runtime" survived because `RequireSigningRuntime` already compares the runtime ID, so that check was removed. "Unbind signing" had died only from an unused variable and was run again so that it compiled; a test then caught it.
- **Frontend:** one `getRoutes()` read; the view is cleared after a failed read; the routes count as read only while the view has an `observed_at`, no error code and is at most 90 s old, with a 5 s clock. The Unbind button and its confirm dialog appear on a bound profile that reads `disconnected`. A bound profile connects only through its binding's runtime.
- **Checks:** `go vet` (macOS, Linux, Windows), `gofmt`, `go test ./...` for the controller, Prettier, `yarn run check` (0 errors, 236 keys), `yarn build` and `git diff --check` passed.
- **In the browser** (Vite on 5199, the IPC stub serving `/routes`, three profiles: one ready, one bound and disconnected, one unbound):
  - Read: Ready with the reserved address, lease and monitor; Connect and Unbind on the bound one, with no runtime choice; Connect and a runtime choice on the unbound one.
  - With `observed_at` 85 s old the card still read Ready; 11 s of clock ticks later, with no new request, every card read Unknown with neutral guarantees and the out-of-date banner.
  - A 503 read: every card Unknown and the error banner. `RESERVATION_BUSY` in the view: every card Unknown and the busy banner. VPN tunnels showed no route and no hold in all three cases, and the full view again once read.
  - Unbind asked first, then sent `{"kind": "unbind_profile", "profile_id": …}` and nothing else.
  - The console had no errors.
- **`yarn build` replaced the frontend build** that `yarn tauri:dev` embeds, and the app's sidecar (09:14) still serves the old reads. The app has to be started again.
- **Not run:** a real runtime, an unbind of a real profile (it changes `runtimes.json`, so it needs the user's go-ahead), and the Tauri window.

### Review of `6283cdc`: helper interface, route refresh and operation follow-up (2026-12-04)

On `6283cdc`, with the fixes uncommitted. macOS only; no runtime, VM, hold or authority was touched.

- **Request.** The user asked for a review and then for every finding to be fixed. Nine findings were checked against the code before fixing.
- **Old controllers could not read a new helper.** Controllers before the interface level (alpha.5 included) decode `helperctl`'s output with `DisallowUnknownFields`, so the new `interface` key failed `helper-info` and the runtime read unreachable to them, cleanup with an old lab CLI included. Between `f0ce61f` (alpha.5) and `6283cdc`, `interface` is the only field added to an existing helper reply.
  - `helperctl helper-info` prints the old shape again. The new `helperctl helper-interface` prints the same reply with the level. The helper's own IPC reply is unchanged.
  - The controller asks `helper-interface`, and reads `helper-info` only when `helperctl` answers with its usage (`INVALID_REQUEST`). Such a helper reports no level (0). One built between `b05085b` and this change reports its level there, so the runtime now installed in WSL still reads level 1.
  - Tests: `TestHelperInfoKeepsItsOldShape`, `TestHelperInterfaceCommandReachesHelper` and a `helper-interface` argument case in helperctl; `TestHelperInfoReadsTheInterfaceLevel` in `labruntime`, covering a current helper in one call, an old one (0), an interim one (1), a non-usage error that does not fall back, and `safeArg`.
- **The reconcile ignored the level.** `readHelper` now stops at `HelperInfo` for a helper below `control.LabHelperInterface`: no `ListLabs` or `LeaseInfo`, and every route reads `unknown` with `HELPER_INCOMPATIBLE`. The connect's check and this one share `requireHelperInterface`. Test: `TestReconcileStopsAtAnOldHelper`.
- **The fresh-read skip** (`RefreshRoutes`) skipped after a failed reconcile, skipped the runtimes the round found down, and treated a read ahead of the clock as fresh. It now skips only after a reconcile with no error code at all, when every runtime is online and the read's age is in `[0, 5 s)`. Test: `TestRefreshRoutesReadsAgainAfterAProblem`, with six cases.
- **`CodeHelperOutdated`** is now `CodeHelperIncompatible`, and it is in `definite`.
- Both new Go tests failed with `snapshot.go` from `6283cdc`.
- **Frontend:**
  - Settle ends early only on a failed read of the kind the operation waits on: the tunnels for a connect or disconnect, the runtime status for a trust.
  - Follow backs off (1.5, 3, 6, 12 s), and hands over to the 15 s poll when the wait would pass 15 s, when the controller cannot be reached, or when the operation is not found. A successful read clears the error.
  - Startup polling stops only when both reads carry `observed_at`, bounded by its 30 s.
  - A list of operations whose read started before a submit is not applied. In the desktop app this race could not happen, since the supervisor answers one request at a time; it could under `yarn dev`.
- **Checks:**
  - `go vet` and `go test ./...` passed for the controller and the network agent on macOS, plus `GOOS=linux go vet` for the network agent. The helperctl change is not Linux-only; the helper's Linux-only tests were not run, since the helper did not change.
  - Prettier, `yarn run check` (0 errors, 225 keys), `yarn build` and `git diff --check` passed.
  - **In the browser** (Vite on 5199, `/profiles`), with a stub of the Tauri IPC and the operations module loaded from the dev server:
    - Startup: with no `observed_at`, the tunnels were read 4 times in 6 s after the first reads had failed. Once `observed_at` was set, only once in 7 s.
    - A list read started before a submit, answered after it without the new operation: the operation stayed in the list, and the buttons stayed locked.
    - A connect ended while the runtime status failed twice and the tunnels were stale: it stayed settling and locked. Once the tunnels were fresh it unlocked.
    - Follow: one `OPERATION_STORE_UNAVAILABLE` set the error, and the next read cleared it. With the controller down, the operation was read once in 9 s. After it came back, the 15 s poll announced the end once, and the buttons unlocked 5.5 s later.
    - The console had no errors.
- **Installed in both Lima instances** (09:11, at the user's request, so the Mac app runs the new helper and no longer the alpha.5 one):
  - Before: no hold in the Mac's journal, and no helper, socket, runner lock, lab namespace or table in either instance.
  - The runtime was built from this tree into `build/runtime/6283cdc-fix` (helper `799aad78`, helperctl `5ff384e0`) and installed with `wsl-root.sh install`. The alpha.5 set (helper `e99abec9`) is kept in `/root/egresslab-bin-backup-e99abec9` in each.
  - A helper was started in each under the runner lock `app-6283cdc-fix-20261204`, with 2 tunnel slots, logging to `/root/egresslab-app-6283cdc-fix-20261204.log`. To stop it: `wsl-root.sh stop-helper` and then `unlock` with that run ID.
  - `helperctl helper-interface` reads `interface` 1, and `helper-info` has no `interface`. The alpha.5 lab CLI read `helper-info` (the trusted runtime IDs), `runtime-status` and `list-labs` (no lab) from both with no error.
  - The app the user had open runs a sidecar built at 08:55 from `6283cdc` itself, before these fixes. That sidecar reads the level from `helper-info`, so it reads both runtimes as incompatible until the app is started again (`yarn tauri:dev` rebuilds the sidecar).
- **The user started the app again** at 09:14, and its sidecar was rebuilt from this tree. From the app, a connect on `egresslab` reached a healthy egress monitor at 09:14:57. The first two probes answered `EVIDENCE_UNAVAILABLE` (`cloudflare_trace`), as first probes after a connect often do. By 09:16 there was no hold in the Mac's journal and no lab or lab namespace in either instance. The operations page read 4 completed and none failed. Both helpers kept running.
- **Review by Antigravity** (`agy` in plan mode, at the user's request), of the whole change. It found nothing in the Go part and three points in the frontend, each checked in the code and fixed:
  - A failed operations poll still followed the operation it last listed, so the backoff's handover restarted a follow at 1.5 s on every failed poll. A failed poll now returns before following.
  - The submit was counted before its request, so a list read that started while the request was in flight was applied over the new operation. It is now counted when its reply is applied, and a failed submit counts nothing.
  - Startup polling did not read the operations again, so a failed first read stayed until the 15 s poll. It now reads them again while their last read failed, and waits for them too.
  - **In the browser** (Vite on 5199, the IPC stub installed after the first reads had failed over HTTP), with each fix and then with the three undone:
    - the operations error cleared 1.25 s after the controller came back, against 14.6 s without the fix; once everything was read, the shell made no request in 4 s;
    - a list read started 100 ms into a submit, answered 600 ms after it without the new operation, left it listed and the buttons locked; without the fix it was dropped and the buttons unlocked;
    - three failed polls while the controller was down made no read of the operation (one each without the fix), and the first successful poll followed it again.
  - Prettier, `yarn run check` (0 errors, 225 keys) and `yarn build` passed, and the console had no errors.
- **Not run:** the WSL runtime.

### Desktop Batch 2: shared engine, operations and the app screens (2026-12-03)

Batch 2 of the desktop rebuild, from the user's pasted plan (sections 2 to 11), on `79a9aa4` with the uncommitted work. The design is in `docs/ARCHITECTURE.md`, under "Shared engine and desktop operations". Nothing here touched a real runtime, hold or the reservation authority.

- **`79a9aa4` holds a mutant.** That commit was taken while a mutation run had `operations.go` changed: `Submit` checks `if false {` where it should check `if m.active {`, so HEAD admits a second operation while one runs. The working tree has the right line.
- **Section 10 first.** `vault-stage` now reads, parses and checks compatibility before it encrypts and saves (`WireGuardConfigVault.StageManagedFile`). `TestVaultInitStageRevoke` stages a config with `AllowedIPs = 10.0.0.0/8`: it is refused, naming `0.0.0.0/0` and not the key, the import stays, and the earlier stage is kept. The mutant that calls `StageFile` instead fails it.
- **Smoke run of the `-desktop` binary**, driven over its stdin IPC with a temporary data directory and `APPDATA` pointed at an empty temporary folder (so the reservation root is not the real authority):
  - before the startup reconcile, `/managed-tunnels`, `/reservations` and `/lease-status` answered `{"items": []}`; after it, they also carried `observed_at` and an error code for the missing authority;
  - `PATCH /profiles/{id}` renamed, a taken name got `409 CONFLICT`, an unknown field `400`, and an invalid ID `IPC_OPERATION_DENIED`;
  - `/snapshot` got `IPC_OPERATION_DENIED`;
  - operations were refused as expected (`INVALID_REQUEST`, `PROFILE_NOT_BOUND`, `RUNTIME_UNTRUSTED`), each in under 50 ms;
  - nothing was created in the temporary `APPDATA`, and the data directory held only `state.json` and the writer lock.
- **Screens in a browser.** `vite dev` against a stub API with made-up data (documentation IPs only), in headless Edge through Playwright, at 1440 px (the window's default) and 960 px (its minimum). Two connected profiles, one ready and one with an unhealthy monitor, a profile not bound, and an operation of each finished status; the same with a connect running; every read empty and without `observed_at`; and the first case in Vietnamese.
  - All four screens rendered with no console error. With empty reads, every profile reads `unknown` and offers no action. With a connect running, the page shows it, the disconnect buttons are disabled (create and rename stay), the sidebar counts it, and its route's lifecycle marks the current step.
  - Not seen: the create, rename and disconnect dialogs.
  - Fixed: the profile card's guarantees row kept an empty fourth cell for its three items (and an empty half cell below 1100 px), and the operations table pushed its last column out at 1440 px; error messages now wrap.
- **First open of the Tauri app on Windows, by the user** (2026-12-03, 23:39), on the real data directory. No helper was running in WSL (the distribution had restarted 22 minutes before), so:
  - the runtime read `unreachable` with no helper epoch, both staged profiles read `unknown` with `RUNTIME_UNAVAILABLE` and offered no action, and no IP was reserved;
  - a trust from the app failed at reading the helper identity with `RUNTIME_UNAVAILABLE`.
  - Fixed: the VPN tunnels page marked an `unknown` route's first step failed. Only an `attention` route marks a step failed now; an unread one shows every unreached step pending.
- **Real connects from the Tauri app on Windows and WSL** (2026-12-03 23:57 to 12-04 07:50), with the user's go-ahead; the Mac uses other WireGuard keys. The app's controller ran on the real data directory and the real reservation authority.
  - Before: `wsl-root.sh precheck` clean, leftovers all zero, no clock step over 50 ms in 40 s. The helper was started from a copy of `scripts/soak/wsl-root.sh` under its own runner lock, with 2 tunnel slots. Its runtime ID and key matched the trusted runtime.
  - **The first connect of CA-FREE-29 failed at `confirm_lease` with `INVALID_REQUEST`**, after `CreateLab`, `ConnectTunnel`, the egress check and the reserve had succeeded. The installed runtime (helper `acc76219`, from `fc90a9f`) predated `lease-info` (`898f6bb`): its `helperctl` answered with its usage, which the controller reads as `INVALID_REQUEST`. The lab and the hold stayed, and the app offered no disconnect: every read of the lease failed, so the route read `unknown`.
  - Cleanup with the lab CLI (built from this tree): `release-egress` reported `released` with the generation retired, then `delete-lab` reported `deleted`. After: no hold, no lab, leftovers all zero.
  - The helper was stopped and its lock released; the runtime built from this tree (helper `2745b33a`) was installed with `wsl-root.sh install`, the old set kept in `/root/egresslab-bin-backup-acc76219`; a new helper was started under a new lock.
  - Then, from the app: a disconnect of CA-FREE-29 (nothing left to do, `succeeded`), a connect of CA-FREE-29 and a connect of JP-FREE-20, each `succeeded` at `route_ready` in 10 to 14 s. The lab CLI then listed 2 holds whose addresses differ (compared by hash, never printed) and 2 labs in `tunnel_configured`.
  - On 12-04 at 07:44 both were disconnected from the app, each `succeeded` at `disconnected` in about 1 s. The lab CLI then listed no hold and no lab, and leftovers were all zero.
  - Then the helper was stopped and its lock released. The runtime built from this tree with the interface level (`b05085b-dirty`, helper `aab5c96d`) was installed, with the previous set kept in `/root/egresslab-bin-backup-2745b33a`, and a new helper was started under a new lock. `helper-info` from the lab CLI built with it reads `interface` 1.
  - At 07:59 the user restarted the app, whose sidecar was rebuilt from this tree. Captures of its window showed the runtime `online` with the new helper's epoch, checked at 08:01, and both profiles `disconnected` with Connect offered.
  - With no tunnel up, `go vet` and `go test -race -count=1 ./...` passed in WSL for the network agent (including the helper's `HelperInfo` tests that check the level) and for the controller.
  - **Fixed so it cannot recur:** `HelperInfo` now reports an interface level (`helperipc.HelperInterface`, 1 adds `LeaseInfo`). The app needs `control.LabHelperInterface`: below it the runtime reads `incompatible`, its routes are not called, and a connect refuses with `HELPER_INCOMPATIBLE` before anything is created. A helper that reports no level, as every helper built before this does, counts as 0. `helperctl` prints the helper's own `HelperInfo`, so the level reaches the controller as is. Tests run on Windows: `TestHelperStatus`, the `helper older than the app` case of `TestConnectRefusalsBeforeAnyChange`, the incompatible runtime in `TestRefreshRoutesKeepsTheReconcile`, the level in `TestCommandTransport`, and a negative level refused on both sides. The helper's `HelperInfo` tests that check the level are Linux-only; they ran in WSL after the disconnects. Five mutants of the gate each failed a test.
- **Second review** (pasted by the user), checked against the code and fixed:
  - Connect could send a runtime the profile's binding still named after it was untrusted, and stayed enabled with no trusted runtime. It now offers only trusted runtimes.
  - One failed read of a running operation stopped the app from following it; if it then ended before the next poll, no toast, settle or refresh came. It is now read again until it ends or is not found, and any read that sees a watched operation end announces it.
  - When the 15 s poll saw an operation end first, the buttons were enabled until the follow loop's next read. The poll now starts the settle itself.
  - A failed read of the routes kept the settle waiting, with every button disabled, for 150 s. A failed read ends it.
  - After a trust, the runtime status was read before the observer's round, and the new runtime read `unknown` for up to 15 s. The settle now waits for a runtime status observed after a trust ended.
  - At startup the first reads came before the first reconcile and observer round, and stayed `unknown` for 15 s. The shell reads again every 1.5 s until both carry `observed_at`.
  - The round a reconcile kicked read every helper again at once. It now skips that within 5 s of a read (`TestRefreshRoutesSkipsAFreshRead`; two mutants failed it).
  - After a failed read of the routes, profiles kept their last state and actions. They now read `unknown`.
  - A failed first read of the profiles showed the error and "No profile yet" together.
  - A failed disconnect hid the stage of the profile's last connect.
  - A wrapped error in the operations table touched its cell's borders.
  - The `Not run` list below still said the Tauri window had not been opened on Windows.
- **Review.** A separate general-purpose agent reviewed the change, since Codex was unavailable. It found no way to admit two operations, no read that waits on one, and no secret in the reads. Checked here and fixed:
  - The app saw an operation end before the controller's reconcile, and showed the old state. It now waits for tunnels observed after the operation ended.
  - A profile with no route item read as disconnected before the first reconcile. It now reads unknown until the tunnels are read cleanly.
  - A journal that could not be read at startup left every route unknown until the next operation. The observer's refresh now reads it again while it fails.
  - The refresh called a runtime the same round had just found unreachable. It now skips it.
  - A hold's generation was shown for a lab whose lease it no longer held. It is now shown only while the lease is held.
  - The disconnect confirmation was not disabled during an operation.
  - A rename of an unknown ID to a taken name answered `409` before `404`.
  - `/dev/components` highlighted Runtimes in the sidebar.
  - The profile rename was on the base API, so the HTTP API served it and its CORS allowed `PATCH`. It now lives in a desktop-only handler (`DesktopProfileHandler`), and `TestHTTPAPIHasNoDesktopOperations` checks the HTTP API refuses it.
- **Tests:**
  - **Go, Windows:** gofmt, `go vet` for linux, darwin and windows on amd64 and arm64, and `go test ./...` in the controller; `go vet` for linux, darwin and windows in the network agent.
  - **Go, WSL:** `go vet` and `go test -race ./...` in both modules, after the review fixes too.
  - **New Go tests:**
    - startup reconcile with one operation at a time (`TestStartupReconcileKeepsOneOperationAtATime`), and nothing admitted before it after an interruption (`TestStartupAfterAnInterruptionAdmitsNothingUntilReconciled`);
    - the observer kicked only once the gate is free (`TestObserverKickedWithTheGateFree`);
    - the route refresh runs after the runtimes under the gate, skips down runtimes, keeps the journal's holds, and reads the journal again while it fails (`TestRefreshRoutesKeepsTheReconcile`, `TestRefreshReadsOnlyTheHelpers`, `TestRefreshRetriesAnUnreadableJournal`);
    - the three reads' exact keys and `{"items": []}` before the first reconcile (`TestReadRoutesShowOnlyMetadata`);
    - rename over the IPC (`TestDesktopIPCRename`), and the new denied forms in `TestDesktopIPCDeniedRoutes`.
  - Tests that block an engine now release it on failure, so a failed assertion no longer hangs `go test`.
  - **Mutations:** every mutant of the batch was run again against the final tree, on a scratch copy of the module: 47 compilable mutants in the controller, each failed a test, and the vault one in the network agent. Four early forms that no longer compiled were dropped for their compiling versions; four that no longer matched the code, and one that no longer compiled, were rewritten for it. They cover admission, recording, outcomes, the connect and disconnect steps, the observer gate and kick, the startup reconcile, the refresh, the read views, the rename and the allowlist. Three survived at first, and tests were added for each:
    - a lease of another hold counted as prepared;
    - the observer never refreshing routes;
    - a hold's generation shown for a lab in another namespace, when the helper reports that hold's lease there (the test had used another hold's lease, so the namespace check was never reached).
  - **Desktop:** `yarn run check` (svelte-check 0 errors and 0 warnings; 223 i18n keys in both languages), `yarn build` and the format check.
- **Not run:**
  - the Tauri app on macOS;
  - `cargo test` in `src-tauri` (no MSVC linker here); the Rust supervisor did not change.

### Review of the new code on Windows (2026-12-03, `40ec337..829df47`)

The 13 commits after `40ec337`: the lease check, the start gates, the `/runtime-config` IPC, `serve-socks`, the runner lock and the desktop rebuild. They were reviewed by a separate general-purpose agent, since Codex was unavailable. Each finding was checked here, then fixed:

- **`LeaseInfo` could report a lease that every CONNECT refuses.**
  - It checked that the tunnel held a prepared lease, but not the rest of a stream's admission: the candidate generation and its contradiction.
  - It now runs the same read-only owner check (`preparedOwnerLocked`) and the contradiction flag, and answers `STATE_UNCERTAIN` otherwise. It does not call `refusePreparedOwnerLocked`, which changes state.
  - `lease_info_test.go` adds a lease of another generation and a contradicted generation. A read must also leave authorization allowed.
- **The runner lock vanished when WSL went idle.** `/run` is tmpfs, and WSL stops an idle distribution within minutes: the reviewer found an uptime of 6.9 s on its next call. So a lock kept after a failed cleanup went before anyone checked. The final review had called this "not confirmed"; on Windows it is.
  - The lock is now `/var/lib/egresslab/runner.lock`, and its `helper.pid` holds `PID STARTTIME BOOT_ID`.
  - `start-helper` refuses when the boot ID cannot be read.
  - `stop-helper` refuses a pidfile with no boot ID. For a pidfile from another boot it signals nothing: it refuses while any helper runs, and otherwise removes the pidfile ("already stopped (started before a restart)").
  - `unlock` refuses a pidfile with no boot ID, and takes a live PID and start time from another boot for gone.
- **`windows-wsl.ps1` acted on state that was not its own.**
  - A refused `precheck` (a helper already running, for one) ran the teardown, which releases and deletes by profile. `precheck` now runs before the `try`, as the lock does, and a refusal gives the lock back and touches nothing. `macos-lima.sh` now does the same, before its teardown trap.
  - It stopped the helper whatever was left, so its `unlock` always went through. It now stops the helper only when the profile has no hold left, as `macos-lima.sh` does. Otherwise it logs "helper left running: N holds remain", and `unlock` refuses, which keeps the lock.
  - Its teardown still goes by profile.
- **`Get-LastRecovery` in `dual-wsl-run.ps1` threw when `serve-X.err` was missing.** In Windows PowerShell 5.1, `Select-String -Path` throws for a missing file whatever `-ErrorAction` says. A run failed closed, but `check-dual-wsl-run.ps1` stopped after 23 of its 47 checks. It now tests the path first and uses `-LiteralPath`.
- **The soak's end missed a Windows sleep.** On Windows, Python's monotonic clock counts through sleep, so a host that slept moves both clocks and the drift check sees nothing. The end now also needs a lateness under one interval, as each round does ("The end came N s late").
- **`test_linux`** failed on Windows for an account without the symlink privilege. It now skips.
- **Desktop:**
  - The focus ring was only a `box-shadow`, which forced-colours mode drops. `:focus-visible` now adds a 2 px transparent outline, which that mode draws in a system colour.
  - In `NavItem`, the `.active` inset shadow replaced the focus ring. `.item:focus-visible` now comes after it.
  - `brand-icons.mjs` ran the Tauri CLI's `.cmd`, which Node 20.12 and later will not start without a shell. It now runs `tauri.js` with `process.execPath`.
  - `Object.hasOwn` needs Safari 15.4 (macOS 12.3), and Vite adds no polyfill. At the user's choice the bundle's `minimumSystemVersion` is now 15.0, up from 12.0, so `decode.ts` and the i18n module keep `Object.hasOwn`.

**Left open:**
- The i18n check does not see keys passed through `label=` props. None is missing today.
- Desktop hardening:
  - pagination when `next_offset` does not advance;
  - the timestamp format is not checked;
  - ID uniqueness is not checked;
  - `health.status` is not read.
- `windows-wsl.ps1` has no journal check at the start, unlike `dual-wsl-run.ps1`. Its lock now stays while a hold remains, so the next run is refused until a person unlocks it.

**Tests (Windows and WSL):**
- **Go:** `go vet` and `go test` in both modules on Windows; `go test -race` and `go vet` in both modules in WSL.
- **Soak:** 182 Python tests on Windows (10 skipped there) and in WSL; `check-dual-wsl-run.ps1` 47 of 47; `check-wsl-root.sh` as root in WSL, 65 of 65.
- **`windows-wsl.ps1`**, run with a stub `wsl-root.sh` and a fake `egresslab-controller-lab`:
  - a refused `precheck` calls only `lock`, `precheck` and `unlock`, where the old script ran its whole teardown;
  - a refused lock calls only `lock`;
  - a hold left keeps the helper running;
  - no hold of the profile (another profile's one does not count) stops it;
  - an unreadable listing keeps it running.
- **A real cycle in WSL, with no lab and no hold** (twice):
  - `lock` and `precheck`, then `start-helper` with the installed helper.
  - The pidfile had three fields; its boot ID and start time matched, and its PID was `/usr/local/bin/egresslab-helper`.
  - `unlock` refused while the helper ran. Then `stop-helper`, `unlock`, and `precheck` and `leftovers` clean.
  - `/var/lib/egresslab` was 755 and owned by root, as the vault's directory check needs. `lock` now creates it with that mode on a runtime that lacks it.
- **Desktop:** `yarn run check` (0 errors, 46 keys in both languages), the build and the format check.
- **Mutations, each caught:** 3 in `LeaseInfo`, 1 in the soak's end and 5 in the boot-bound lock.
- **Not run:**
  - `macos-lima.sh`, since there is no macOS here (`bash -n` only);
  - a real soak with the new scripts;
  - a macOS bundle with the new minimum;
  - `cargo test` in `src-tauri`, since this Windows has no MSVC linker (no Visual Studio Build Tools).

### Desktop health probe: fewer probes (2026-12-03)

On `7d0788b`, with the earlier uncommitted work. Frontend only (`src/lib/health/index.svelte.ts`).

- **Request.** The user asked whether the 10 s health polling had any effect, then asked for the two frontend-only reductions offered.
- **What polling costs.** `/health` answers from memory, with no disk read and no log line, in a few hundred bytes; the supervisor runs requests one at a time. Three side effects of the supervisor were noted:
  - each request starts the sidecar again if it stopped;
  - when another controller holds the data directory, each request starts a sidecar that exits at once with status 3;
  - a request that runs out of its 15 s, which counts the wait behind earlier requests, makes the supervisor kill the controller.
- **Changes:**
  - A tick sends no probe while the status is green and another request reached the controller since the last tick.
  - No probe is sent while `document.hidden`, and becoming visible asks at once.
- **Checks:**
  - Prettier, `yarn run check` (0 errors, 46 keys), `yarn build` and `git diff --check` passed.
  - **In the browser**, with the Tauri IPC stub (`document.hidden` overridden for the hidden case):
    - Busy (Refresh every 3 s for 27 s): no health probes, and 22 other requests.
    - Runtimes page idle for 21 s: no probes, because its own 15 s refresh reached the controller.
    - Gallery idle for 22 s (no other requests): 2 probes.
    - Hidden with the controller down for 21 s: no probes. The Runtimes refresh still ran and turned the status red.
    - Shown again: one probe at once, green.
    - The console had no errors.
- **Not run:** a real minimized Tauri window. Whether WKWebView sets `document.hidden` there was not checked; if it does not, probes go on as before.

### Desktop review fixes: health, modal, reply checks (2026-12-03)

On `7d0788b`, with the theme, logo and semantic-HTML work (all uncommitted). Frontend only; the Rust supervisor was not changed, and nothing was run in Lima.

- **Request.** The user pasted a review with three P2 findings, one P3 and a note on the gallery. The P2s are fixed. The P3 (menu placement at the window edge) and the gallery note are logged in `docs/NEXT_MILESTONES.md`, as the review itself deferred them.
- **Controller status** (`src/lib/health/index.svelte.ts`, `src/lib/api/connection.ts`, `layouts/AppShell.svelte`):
  - Before, health was read once at start, so the top bar could stay green after the controller died, or red after it recovered.
  - Now health is shared state, asked every 10 s (`apiConfig.healthIntervalMs`). It also follows every request: a transport failure turns it red at once, and a reply while it is red asks for health at once.
  - The supervisor emits no events, so the IPC state comes from request outcomes. The Runtimes view's 15 s refresh moved to `apiConfig.refreshIntervalMs`.
- **Modal** (`overlays/Modal.svelte`, `overlays/layers.ts`, `feedback/Toaster.svelte`):
  - The modal is still opened with `show()`, so the toasts stay above it and are still announced.
  - While it is open, `inertOutside` sets `inert` on every sibling along the path to `body`, except the toasts' region (`staysActive`). On close it restores only what it set, before focus goes back.
- **Reply checks** (`src/lib/api/decode.ts`, `schemas/`, `request.ts`, `pagination.ts`, `errors.ts`):
  - `request` and `listAll` now require a decoder, and the `as T` cast is gone.
  - The three replies the frontend uses (health, runtime config and a profile page) are decoded field by field, matching the Go structs.
  - A mismatch is `INVALID_RESPONSE`, with the field path in `detail`. It has a new i18n key, so there are 46.
  - `errorFromResponse` now reads the error body without a cast.
- **Checks:**
  - Prettier, `yarn run check` (0 errors and 0 warnings, i18n 46 keys), `yarn build` and `git diff --check` passed.
  - **Health and reply checks** were tested in the browser (Vite on 5199) with a stub of the Tauri IPC (`window.__TAURI_INTERNALS__.invoke`, `window.isTauri`) and made-up data:
    - Controller down: the status read "DESKTOP_CONTROLLER_UNAVAILABLE". Over 11 s, health was asked twice, so there was no tight loop.
    - Controller back, then Refresh clicked: the status turned green within 0.6 s, without waiting for the interval. The Runtimes table showed two rows, and the dates were `<time datetime>` (this was not run in the previous section).
    - Down again, then Refresh: red at once. Back up with no click: green within one interval.
    - A bad `trusted_at`: the Runtimes banner read "INVALID_RESPONSE · HTTP 200" with "$.runtimes[0].trusted_at: expected timestamp", and the page kept working. An unknown extra field was ignored. A bad `uptime_seconds` in health turned the status red with `INVALID_RESPONSE`.
  - **Modal** (the gallery):
    - With the modal open, the sidebar and the top bar were inert, and focusing a sidebar link left focus where it was. "Open modal" was inert, while the modal, its backdrop and the toast's dismiss button were not; that button could take focus.
    - After Escape, no `[inert]` was left and focus was back on "Open modal".
    - With the drawer and the modal open, the drawer was inert under the modal. Escape closed the modal, then the drawer, and no `[inert]` was left.
    - The console had no errors.
- **Not run:** the Tauri window (WebKit) and a real controller that dies and restarts under the app.

### Desktop components on semantic HTML (2026-12-03)

On `7d0788b`, with the theme button and the new logo (both uncommitted). Frontend only; nothing was run in Lima.

- **Request.** The user asked that the components use the proper semantic HTML elements.
- **Changes** (all in `apps/desktop/src/lib/components/` unless noted):
  - `overlays/Modal`, `Drawer` and `Popover` are `<dialog>` opened with `show()`. `showModal()` was not used, because the top layer would cover the toasts and make their live region inert. The Popover anchor is now a `div`, since a `dialog` cannot sit in a `span`.
  - `dialog.show()` moves focus into the dialog, which the old `div` drawer did not. `Drawer` now returns focus to its opener on close, as `Modal` and `Popover` already did.
  - `feedback/ProgressBar` is `<progress>`, `overlays/MenuSeparator` is `<hr>`, `data/CodeBlock` is `<pre><code>`, and `inputs/SearchInput` is wrapped in `<search>`.
  - `inputs/Switch` is a checkbox with `role="switch"`. `inputs/SegmentedControl` and `inputs/OptionCard` use native radios. The new `inputs/Fieldset` gives a group its `legend`.
  - `data/MetricTiles`, `data/MetricTile` and `patterns/Guarantees` are `dl`/`dt`/`dd`.
  - `navigation/Sidebar` is `aside`/`header`/`nav`/`footer`; `NavGroup` is a `ul` and `NavItem` an `li`. `AppShell` puts its one nav item in a `NavGroup`.
  - `data/Card` is labelled by its title, `feedback/Toaster` is an `ol`, and a `feedback/Banner` title is `strong`.
  - `features/runtimes/RuntimesView` wraps dates in `<time datetime>`, and `layouts/AppShell` shows the controller status as `<p role="status">`.
  - The gallery's protocol cards are now a `Fieldset` with `bind:group`, with one sample text added.
  - `Menu` (`role="menu"`) and `Tabs` (`tablist`) keep their ARIA roles, since HTML has no element for them.
  - Already semantic and left as they were: `Breadcrumbs` (`nav` > `ol`), `Lifecycle` and `RoutePath` (`ol`), `ChartLegend` (`ul`), `Kbd` (`kbd`), `Checkbox` (label and input), `Chip`, `SortButton` and `HealthButton` (`button`), `Select` (`select`), `KeyValueList` (`dl`), `Table` (`table`), and `main` in `AppShell`.
- **Checks:**
  - Prettier, `yarn run check` (0 errors and 0 warnings, i18n 45 keys), `yarn build` and `git diff --check` passed.
  - **In the browser** (Vite on 5199, the gallery):
    - Progress: the 62 % bar and the indeterminate bar are both `<progress>`, 4 px high. In screenshots, dark and light, the first filled about 62 % and the second showed one moving segment.
    - Switch: clicking toggled it and back; the locked kill-switch stayed on.
    - Radios: a click picked HTTP CONNECT; ArrowLeft moved the protocol back to SOCKS5 and the range from 24 hours to 1 hour, with the focus ring shown.
    - Modal: an open `dialog`, `aria-modal`, named by its title, focus on Cancel, centred. Escape closed it and focus returned to "Open modal". A toast shown over it stayed on top.
    - Drawer: a fixed `dialog`, 540 px wide and full height. Opening it from a focused "Open drawer" put focus on Close; Escape, and separately the Close button, returned focus to "Open drawer". With the drawer and the modal open, the first Escape closed the modal and the second the drawer.
    - Popover: opened under its trigger with focus inside; Escape closed it and focus went back to the trigger.
    - Menu: the `hr` separator was 1 px; Escape closed it.
    - Sidebar: `aside > header`, one `li` in the nav.
    - The console, tracked from a reload through the dialog, switch and theme checks, had no errors or warnings. The saved theme was removed afterwards.
- **Not run:** the Tauri window (WebKit). This pass relies on `<dialog>`, `<search>`, `:has()` and the `::-webkit-progress-*` styles there. Also not run: the Runtimes table dates with live data, because the HTTP controller allows only port 5173.

### Desktop theme button and new logo (2026-12-03)

On `7d0788b`. Frontend and icon files only; nothing was run in Lima.

- **Requests.** The user asked for a light/dark button in the top bar, then for a new logo, self-made and in use, different from the current one.
- **Theme changes:**
  - `src/lib/theme/index.svelte.ts` and `navigation/ThemeToggle.svelte`, next to `LanguageSwitcher`.
  - Two i18n keys, so 45 in all.
  - The gallery's own Dark/Light switch was removed, so the theme has one control.
- **Logo changes:**
  - The master is `src/lib/assets/brand/egresslab-logo.svg`, drawn with `components/brand/Logo.svelte` in the sidebar.
  - The monochrome `egresslab-logo` icon was redrawn.
  - `svgParts` is now shared by `Icon` and `Logo`.
  - `scripts/brand-icons.mjs` was added as `yarn brand:icons`, and run.
  - It overwrote `static/favicon.svg` and `src-tauri/icons/icon.png`, `icon.ico` and `icon.icns`; the old ones are in git from `3727e7f`. `icon.png` stays 1024×1024, and `icon.ico` now holds 6 sizes instead of 7.
- **Checks:**
  - Prettier, `yarn run check` (0 errors and 0 warnings, i18n 45 keys) and `yarn build` passed. No `data:image` appears in the build.
  - **Theme, in the browser:**
    - The button read "Switch to light theme". Clicking it set `data-theme="light"`, `color-scheme: light` and the light background, and saved `egresslab.theme`.
    - After a reload the theme was still light. Clicking it again restored dark with focus kept on the button. In Vietnamese the label read "Chuyển sang giao diện sáng".
    - The saved theme and locale were removed afterwards.
  - **Logo:**
    - A preview rendered by `tauri icon` read clearly at 1024 and 32 px.
    - In the browser the sidebar showed the new logo at 28 px, `aria-hidden`. `/favicon.svg` served the new mark, and the gallery showed it at 64, 32 and 16 px. The console had no errors.
- **Not run:** the Tauri window and a bundle, so the Dock and Finder icons were not seen.

### Desktop foundations in the gallery and the language switcher (2026-12-03)

On `5dd18a8`. Frontend only; nothing was run in Lima.

- **Requests.** The user asked to add Color and Spacing to the gallery, then for a language-picker component.
- **Changes:**
  - The gallery gained Color, with a Dark/Light switch, and Spacing & shape sections; see "Components" in `docs/ARCHITECTURE.md`. Their values are read from `tokens.css`, not copied.
  - `navigation/LanguageSwitcher.svelte` replaced the top bar's `Select`.
  - `MenuItem` gained `checked`, which makes it a `menuitemradio`. `Menu` now moves over every `menuitem*` role.
- **Checks:**
  - Prettier, `yarn run check` (0 errors and 0 warnings) and `yarn build` passed.
  - **Color, in the browser:**
    - It listed 33 tokens in four groups. The contrast of `--color-text-muted` on the surface was 4.8:1 in dark, as the design states, and 5.3:1 in light. Every text and status color was at least 4.5:1 in both themes.
    - The light switch set `data-theme="light"`. Leaving the gallery for `/` removed it.
  - **Spacing, in the browser:** the bars were 24 to 192 px (six times each step). The radii rendered at 5, 7, 10, 12 and 999 px, and the layout values matched `tokens.css`. The first layout was cramped, so it became two columns.
  - **Language switcher, in the browser:**
    - The trigger showed "English" with the title "Language". The menu offered English (checked) and Tiếng Việt, each with its `lang`.
    - The arrow keys moved focus, and choosing Tiếng Việt set `<html lang="vi">`, translated the page, closed the menu and returned focus to the trigger. The trigger then read "Tiếng Việt", and the check moved. Escape closed the menu.
    - English was restored and the saved locale removed afterwards. The console had no errors.

### Desktop typography component (2026-12-03)

On `5dd18a8`. Frontend only; nothing was run in Lima.

- **Why.** The user asked where Typography was. The type tokens and `.text-*` classes existed, but there was no component and no gallery section.
- **Changes:**
  - `src/lib/components/typography/Text.svelte` and `text.ts`; see "Components" in `docs/ARCHITECTURE.md`.
  - `.text-default` was added to `base.css`, so the `default` role can be set explicitly.
  - The gallery has a Typography section first: the type scale with live specs, the tones, truncation and a Vietnamese sample.
  - Existing components still use the `.text-*` classes directly; they were not moved to `Text`.
- **Checks:**
  - Prettier, `yarn run check` (0 errors and 0 warnings) and `yarn build` passed.
  - In the browser, the specs read from the page matched the design's table: 26/32 at 600, 18/26 at 600, 15/22 at 600, 14/22, 13/20, 12/16 at 500, 11.5/16, 11/16 at 600 with +7%, 30/36 at 600 tabular, and mono 12.5/20.
  - The font shown was Inter Variable in English and Be Vietnam Pro after switching to Vietnamese. The saved locale was removed afterwards.
  - The page had one `h1`, because the samples render as `div`. Truncation cut the long sample. The console had no errors.

### Desktop API layer split (2026-12-03)

On `5dd18a8`. Frontend only; nothing was run in Lima. The layout is under "Frontend layout" in `docs/ARCHITECTURE.md`.

- **Why.** The user asked that sending, handling and calling not be mixed in one file, and that no path such as `/profiles` be written inline.
- **Changes:**
  - `client.ts`, `runtime.ts`, `profiles.ts` and `errors.ts` in `src/lib/api/` were deleted.
  - New: `config.ts`, `endpoints.ts`, `errors.ts`, `request.ts`, `queue.ts`, `pagination.ts`, `transport/` and `services/`. The reply types moved to `src/lib/types/`.
  - Behaviour is unchanged: the same paths, methods, timeout, page size, error codes and request order.
- **Checks:**
  - Prettier, `yarn run check` (0 errors and 0 warnings) and `yarn build` passed. A search found no path literal outside `endpoints.ts` and `config.ts`.
  - In the browser over HTTP, with the controller on scratch data, the app called `/api/v1/health`, `/api/v1/runtime-config` and `/api/v1/profiles?limit=200&offset=0`. Health showed in the top bar. `/runtime-config` answered 404, as designed for the HTTP API.
  - With a stubbed `invoke`, the desktop transport sent `controller_request` with `/runtime-config` and `/profiles?limit=200&offset=0`, and the Runtimes table rendered.
  - The same three paths, piped to the Tauri sidecar build in `-desktop` mode on a fresh scratch data directory, each answered 200.
- **Finding:** `services/controller/bin/egresslab-controller`, built at 14:32, predates `/runtime-config` and answers it with 403. The sidecar in `src-tauri/target`, built at 16:16, answers 200. Rebuild `bin/` before using it for IPC checks.

### Desktop components and icons from the design system (2026-12-03)

On `5dd18a8`. Frontend only: no Go, Rust or runtime change, so nothing was run in Lima. The design is under "Components" in `docs/ARCHITECTURE.md`.

- **Source.** The component section and the icon set of `design/DesignSystem.html`. The user asked for the components and then for every icon as well.
- **Changes:**
  - `src/lib/assets/icons/` with the 66 icons, one SVG file each, under descriptive names. `src/lib/components/icons/index.ts` imports them, and `Icon.svelte` beside it draws them.
  - The first version kept the path data in `src/lib/icons/icons.ts`. The user asked for SVG files, then for them to sit in a proper place rather than with the code, so `icons.ts` and the `src/lib/icons/` folder were deleted.
  - 56 components in nine groups under `src/lib/components/`, plus `tone.ts`. The old `components/ErrorBanner.svelte` was deleted and rebuilt as `feedback/ErrorBanner.svelte`.
  - `src/lib/styles/motion.css` for the shared keyframes.
  - The app shell and the Runtimes view were rebuilt on the components.
  - Nine i18n keys for the components' own words, so 43 keys in all.
  - A gallery at `src/routes/dev/components/`, served by `yarn dev` only.
- **Checks:**
  - Prettier, `yarn run check` (svelte-check 0 errors and 0 warnings, i18n 43 keys), `yarn build` and `git diff --check` passed.
  - The design's icon list has 67 names; `tunnel` and `shieldOk` are the same drawing, so 66 remain.
  - No `url()` or `src` loads a `data:` or remote URL, so the Tauri CSP blocks nothing.
  - After the move to SVG files, a misspelled icon name failed svelte-check with "Did you mean", then was reverted. In the browser every gallery icon had its path in the SVG namespace, the console had no errors, and a screenshot matched the earlier icons.
  - The production build still contains the gallery's code, though its route answers 404.
  - The outer focus ring was clipped on tabs and metric tiles, so they got `--focus-ring-inset`. This was checked by reading the CSS, not in the browser.
- **Browser check,** with `yarn dev`, the HTTP controller on scratch data and a stubbed `invoke`:
  - The gallery rendered every group and icon. The console showed only Vite's own messages.
  - Menu: the arrow keys moved focus, and Escape closed it with focus back on the trigger.
  - Modal: `aria-modal="true"`, focus started on Cancel, Tab stayed inside, and Escape closed it with focus back on the opener.
  - With a drawer and a modal open, the first Escape closed only the modal and the second the drawer.
  - Popover, tooltip and toasts worked; the toasts closed by themselves.
  - Tabs first showed a vertical scrollbar. After the fix, the strip has no vertical overflow.
  - The user saw the lifecycle line through the done steps' circles, whose tint is translucent. The line now runs only in the gap between circles, 6 px from each. Measured in the browser and confirmed by a screenshot.
  - In Vietnamese with `data-theme="light"`, the components used the light set and Be Vietnam Pro.
  - The Runtimes view rendered its tables through the new components; without the stub it showed the error banner.
  - The saved locale key was removed afterwards.
- **Not run:** the Tauri window.

### Desktop style base from the design system (2026-12-03)

On `3ed90cb`. Frontend only: no Go, Rust or runtime change, so nothing was run in Lima. The design is under "Styles" in `docs/ARCHITECTURE.md`.

- **Source.** The values came from the stylesheet embedded in `design/DesignSystem.html`:
  - the `.e-root` and `.e-light` blocks;
  - the type rules;
  - the page's lists of spacing, radius and layout values.
- **Names.** At the user's request every token and class got a descriptive name, for example `--bg` → `--color-background`, `--elev` → `--color-surface-raised`, `--crit-line` → `--color-critical-border` and `.e-m` → `.text-muted`.
- **Fonts.** The user asked for one easy-to-read font for English and one for Vietnamese.
  - English uses Inter Variable; Vietnamese uses Be Vietnam Pro, through `:root:lang(vi)`. Both come from npm (`@fontsource-variable/inter` 5.3.0 and `@fontsource/be-vietnam-pro` 5.3.0, SIL OFL).
  - The design's Geist and JetBrains Mono were not used. Code uses the system monospace font.
- **Changes:**
  - `src/lib/styles/fonts.css`, `tokens.css` and `base.css` were added, and `src/app.css` was deleted.
  - The error banner, the app shell and the Runtimes view use the new names.
  - Every `var(--…)` used in `src` is defined in `tokens.css`; this was checked with a script.
- **Checks:**
  - Prettier, `yarn run check` (0 errors and 0 warnings, i18n 34 keys) and `yarn build` passed.
  - The build contains the woff2 subsets of both fonts, about 0.5 MB.
- **Browser check,** with `yarn dev`, the HTTP controller on scratch data and a stubbed `invoke`:
  - In English, `h1` and body text rendered in Inter Variable. Only Inter's Latin and Vietnamese subsets loaded.
  - After switching to Tiếng Việt, `<html lang="vi">` and the same text rendered in Be Vietnam Pro at 400, 600 and 700. Vietnamese diacritics drew correctly.
  - Switching back to English restored Inter. The saved locale key was removed afterwards.
  - Earlier, before the rename, `data-theme="light"` switched to the light set; the light values did not change.
  - Tables and buttons used the browser's defaults, as expected before the components exist.
- **Not run:** the Tauri window.

### Desktop i18n: English and Vietnamese (2026-12-03)

On `5cfa3a4`. Frontend only: no Go, Rust or runtime change, so nothing was run in Lima. The design is under "Text and languages" in `docs/ARCHITECTURE.md`.

- **Changes:**
  - `src/lib/i18n/index.svelte.ts` with `messages/en.ts` and `messages/vi.ts`, 34 keys each.
  - All text in the header, the Runtimes view and the error banner goes through `t()`.
  - The client's own errors no longer carry English text. Their code picks the translation, and a supervisor rejection is kept in `detail`.
  - `scripts/check-i18n.mjs` was added to `yarn run check`.
- **Checks:** prettier, `yarn run check` (svelte-check 0 errors and 0 warnings, then the i18n script) and `yarn build` passed.
- **Deliberate failures, each caught, then reverted:**
  - text next to an expression in markup;
  - a literal `aria-label`;
  - a placeholder dropped from `vi`;
  - a key missing from `vi`, which svelte-check also reported;
  - an empty translation.
- **Browser check,** with `yarn dev` and the HTTP controller on scratch data:
  - Choosing Tiếng Việt changed the title, button, table headers, note and dates. It set `<html lang="vi">` and saved `egresslab.locale`.
  - After a reload the page was still in Vietnamese. Switching back to English restored the English text.
  - The HTTP API's 404 for `/runtime-config` showed as `UNKNOWN_ERROR · HTTP 404` in both languages, as designed.
  - The saved key was removed afterwards.
- **Not run:** the Tauri window.

### Desktop Batch 1: runtime configuration over the private IPC (2026-12-03)

Batch 1 of the desktop rebuild, from the user's pasted plan, on `5e3a6e0`. The design is in `docs/ARCHITECTURE.md`, under "Desktop app on the network engine". Nothing here touches a runtime.

- **The old UI.** The user had the old screens deleted, not edited, earlier the same day. So the plan's "move the existing components" had nothing to move, and the frontend was written new.
- **Controller.**
  - `GET /runtime-config` is served only in `-desktop` mode, through `DesktopRuntimeHandler`, and the IPC allowlist admits it for GET only.
  - The built controller answered it over a stdin pipe, refused a POST with `IPC_OPERATION_DENIED`, and still answered `/health`. HTTP mode answered 404.
  - The fixture `runtimes.json` was in a scratch data folder.
- **Frontend.**
  - `src/lib/api/client.ts` throws `ApiError` with the backend's code. A rejection from the supervisor becomes `DESKTOP_CONTROLLER_UNAVAILABLE`.
  - The Runtimes view shows the saved runtimes and bindings and labels them as configuration.
  - Prettier, svelte-check (0 errors, 0 warnings) and `yarn build` passed.
- **Render check in a browser,** with `yarn dev` and the HTTP controller on scratch data:
  - The header showed the controller's version and mode.
  - `/runtime-config` showed `UNKNOWN_ERROR` (404), as designed.
  - With a stubbed Tauri `invoke`, both tables rendered. Profile names were looked up, and an unknown profile showed its ID.
  - A string rejection showed `DESKTOP_CONTROLLER_UNAVAILABLE` and cleared the tables. The console had no errors.
- **Tests:**
  - **New:** `TestDesktopRuntimeConfig`, `TestDesktopRuntimeConfigUnreadable` and `TestHTTPAPIHasNoRuntimeConfig`. Five more forms of `/runtime-config` were added to `TestDesktopIPCDeniedRoutes`.
  - **macOS:** gofmt, `go vet` for darwin, linux and windows, and `go test -race ./...` passed in the controller module. The network agent did not change.
  - **Lima:** `go test -race ./...` passed in the controller module.
- **Mutation testing:** each of 8 compilable mutants failed a test:
  - the route left out of the allowlist;
  - POST admitted;
  - a query admitted;
  - a read error answered with 200;
  - the error text in the reply;
  - the bindings dropped;
  - the route on the HTTP API;
  - the base handler not reached.
  - A ninth, with empty slices, did not compile.
- **Sidecar:** `src-tauri/binaries/egresslab-controller-aarch64-apple-darwin` was rebuilt with `yarn build:sidecar`. With it, `cargo test --locked` passed the supervisor's 11 tests, which drive the `-desktop` branch of `main.go`.
- **The `main.go` wiring** has no unit test or mutant. The pipe run above and the supervisor tests cover it.
- **Not run:** the Tauri window.

### Release v0.3.0-alpha.5 on macOS and two Lima runtimes (2026-12-03)

The official artifact of `f0ce61f`, the commit with the fixes after the final review below. The user downloaded it as `egresslab-v0.3.0-alpha.5.zip`.

Artifact:
- `shasum -a 256 -c SHA256SUMS` passed for all 8 archives.
- All 24 binaries embed Go 1.26.11, `vcs.revision=f0ce61f…`, `vcs.modified=false`, `-trimpath` and `CGO_ENABLED=0`.
- The macOS controller answered `0.3.0-alpha.5` in `/api/v1/health` and in its start line, run on a scratch data folder.
- Reproducible: a build on macOS from a clean clone of `f0ce61f` (`scripts/build-release.sh v0.3.0-alpha.5`) gave 24 of 24 binaries byte-identical to the official ones. All 72 files in the 8 archives are identical, including `RELEASE-INFO.txt`, `README.md`, `LICENSE` and the docs.
- The archives themselves differ: the file times are the build time, and the official tar archives record the owner as `0/0` (GNU tar) where the macOS build records `root/root`. So only their contents can be compared, not their checksums.
- `govulncheck` v1.10.0 `-mode=binary` found no vulnerability in the helper, the dial worker, the agent, both macOS controllers and the Windows `egresslab-controller.exe`.
- Not checked: the build provenance (`gh attestation verify`); `gh` is not installed here.

Installation, with no hold, no helper, no runner lock and no namespace in either instance:
- **macOS:** `services/controller/bin/egresslab-controller-lab` and `egresslab-controller` are now the darwin-arm64 release binaries. The old local builds were kept aside. The binaries keep the download's `com.apple.quarantine` attribute and run from a shell without a prompt.
- **Lima:** the arm64 runtime was copied into each instance and installed with `sudo install -o root -g root -m 0755`. On each, 6 of 6 binaries match the release (helper `e99abec9`, helperctl `a600f837`).
  - `egresslab` had the `898f6bb-fix` build (helper `d6f375f0`).
  - `egresslab-b` had the official alpha.4 (helper `e2fdd7d9`).
- The Mac's key, authority and journal, the pin and the epoch ledgers were not touched, and nothing was provisioned again.

A real run in `egresslab` with the release binaries only (14:33 to 14:45), the same steps as the run below:
- **Setup:**
  - `wsl-root.sh` took the lock and started the helper.
  - P3 (CA-FREE-28) and P4 (JP-FREE-34) were prepared. CA's first probe met a source without an answer (`EVIDENCE_UNAVAILABLE`), and the retry passed.
  - Both endpoints started, on ports 1082 and 1083.
- **A second listener under traffic:**
  - A download through endpoint A ran at 400 KB/s for 150 s, reaching 61.5 MB.
  - During it, `serve-socks` on A's hold started 5 times out of 5, after 3.3 to 6.0 s each.
- **The soak:** 0.1 h passed 3 of 3 rounds, with 6 of 6 requests matched and the slowest at 6.4 s. `elapsed_seconds` was 360.29. The holds, generations, helper epoch and credentials did not change.
- **Resources:**
  - the helper used 11.9 to 12.5 MB, at most 11 descriptors and 10 threads;
  - endpoint A used 14.9 MB at the first sample, right after the download, then 6.5 to 6.9 MB;
  - endpoint B used 5.2 to 6.6 MB.
  - These match the run at `898f6bb-fix`.
- **Teardown:**
  - both holds were released with `generation_retired: true`;
  - `lease-info` answered `prepared: false`, and both labs were deleted;
  - `stop-helper`, `unlock` and `precheck` were clean, leaving 0 holds, 0 namespaces and no listener on the Mac.
- **Not run:**
  - `egresslab-b`, which was only installed;
  - the Windows and WSL archives, which the user runs on Windows;
  - a release during downloads;
  - the provenance check.

### Fixes after the final review (2026-12-03, on `898f6bb`)

An independent review of `40ec337..898f6bb` found five points, listed in `NEXT_MILESTONES.md`. The user asked for them to be fixed. The sections below describe the new behaviour where it belongs.

- **The lease check while the profile carries traffic.**
  - `LeaseInfo` now waits up to 3 s for the profile's guard, polling every 20 ms, as a new stream does. A running proxy plane lets the guard go for 250 ms between windows of up to 6 s.
  - Before, a second listener on a hold that was streaming could miss every gap for 45 s and refuse with `LAB_BUSY`.
- **The order of the `serve-socks` start.** It now checks the trust record, then the helper identity, before it reads the lease, as `serve-endpoint` does. `requirePreparingHelper` takes the hold's owner and key digest, so both commands share it.
- **`start-helper` before its `exec`:**
  - the user lookups run before the pidfile is written;
  - `unlock` refuses any live process with the recorded PID and start time;
  - `stop-helper` waits up to 5 s for that process to become the helper, or refuses.
- **Several helpers in a sample.**
  - `sample` counts them, with no resources, and `soak-sample` reports `multiple`. The soak stops with "2 helpers running".
  - `macos-lima.sh` and `windows-wsl.ps1` log an unreadable sample and write six empty fields.
- **A kept lock on WSL** may be cleared with `/run`. This is documented, with no code change: the next run is still refused while runtime state or a hold remains. Confirmed later on Windows, where WSL stops an idle distribution within minutes; the lock then moved to disk ("Review of the new code on Windows").
- **Tests:**
  - **macOS:** gofmt, `go vet` for darwin, linux and windows, and `go test -race ./...` in both modules all passed. So did the 182 Python tests on Python 3.14; Python 3.9 is no longer installed here.
  - **Lima:** `go test -race ./...` passed in both modules. `check-wsl-root.sh`, run as root, passed every case, including the new ones:
    - two helpers;
    - a PID before its `exec`;
    - a PID that becomes the helper while `stop-helper` waits;
    - another program with the wrong start time.
  - New Go tests: `TestReadLeaseInfoWaitsForTheGuard` and `TestServeSocksChecksTheHelperBeforeTheLease`.
- **Mutation testing:** each of 9 mutants failed a test.
  - 5 Go mutants:
    - a lease read that does not wait;
    - a wait that ends as unavailable;
    - `serve-socks` without the trust check;
    - `serve-socks` without the helper identity check;
    - an identity check that ignores the epoch.
  - 4 `wsl-root.sh` mutants:
    - `unlock` checks only a helper;
    - `stop-helper` does not wait;
    - `stop-helper` takes bash for gone;
    - `sample` reads several PIDs as one.
- **A real run in Lima (13:49 to 14:00):**
  - **Install:** the runtime was built into `build/runtime/898f6bb-fix` (helper `d6f375f0`) and installed with no hold. The new `wsl-root.sh` handled `lock`, `start-helper`, `stop-helper` and `unlock`.
  - **Setup:** P3 and P4 were prepared, and both endpoints started.
  - **A second listener under traffic:**
    - A download through endpoint A ran at 400 KB/s for 150 s, reaching 61.5 MB.
    - During it, `serve-socks` on A's hold started 5 times out of 5, after 0.7 to 6.5 s each.
  - **The soak:** 0.1 h passed 3 of 3 rounds, with 6 of 6 requests matched. `elapsed_seconds` was 360.28.
  - **Teardown:** both generations were retired, `lease-info` answered `prepared: false`, and both labs were deleted. `stop-helper`, `unlock` and `precheck` were clean, leaving 0 holds and 0 namespaces.
- **Not run:** the PowerShell change in `windows-wsl.ps1`.

### Review fixes in the controller (2026-12-03)

The second review of the services, at `40ec337`. Five findings are fixed. The user decided to leave two as they are (see `NEXT_MILESTONES.md`). Nothing in `apps/` changed.

- **`serve-socks` and a deleted profile.**
  - `serve-socks` now reads the hold's profile at start and again for every CONNECT, after the mint and before the capability is sent, as `serve-endpoint` reads its endpoint.
  - With the profile deleted, the next CONNECT gets SOCKS `0x02` and nothing reaches the helper. A restart refuses with "profile not found".
  - Test: `TestServeSocksRefusesADeletedProfile`.
- **A release whose record was appended.**
  - `release-egress` returns the appended record even if its deadline ends right after the append.
  - Before, it answered `STATE_UNCERTAIN`: the hold was released, but the recovery stopped and left the lab.
  - Test: `TestReservationReleaseDeadlineAfterAppend`, with a context whose deadline ends after the append.
- **The reply after a slow dial.**
  - The SOCKS5 and HTTP CONNECT reply now gets a fresh `handshakeTimeout` after the dial.
  - Before, a dial slower than the client's 60 s opened the stream, then failed to send the success reply. The transport waits up to 70 s for the helper.
  - Test: `TestReplyAfterASlowDial`, for both protocols, with a 300 ms timeout and a 500 ms dial.
- **The DNS cache and an unreachable address.**
  - `ForgetUnreachable` drops only the address the helper reports as unreachable (`RUNTIME_UNAVAILABLE` from the helper), not the whole answer.
  - The next lookup takes the next address the mint allows; there is no retry inside a CONNECT.
  - With no allowed address left, the answer goes.
  - Test: `TestForgetOneAddress`.
- **The lease check before the port is bound (`LeaseInfo`).**
  - **The problem:** a hold whose helper-side preparation failed after the durable commit still started `serve-endpoint` and `serve-socks`. The port opened, and every CONNECT was refused.
  - **The new helper call:**
    - `LeaseInfo`, a read-only IPC call (`egresslab-helperctl lease-info PROFILE_ID NAMESPACE`). It sends no capability, and its intent names only the profile and namespace.
    - It answers whether the lab's tunnel holds a prepared lease, for which authority and reservation, and whether the monitor's health is fresh.
    - The answer carries no nonces and no times.
    - It reads under the profile's metadata guard and changes nothing. A sealed lab answers `prepared: false`.
    - Like a new stream, it waits up to 3 s for the profile's guard; a running proxy plane lets the guard go between traffic windows. If the guard is still held after that, it answers `LAB_BUSY`.
  - **When `serve-endpoint` and `serve-socks` start,** after the trust record and the helper identity check, and before the bind:

    | Helper answer | Start |
    |---|---|
    | Prepared, for the same profile, namespace, reservation and authority | Starts. Health is reported, not required. |
    | Not prepared, or another reservation or authority | `EGRESS_PREPARATION_UNCONFIRMED`: release the hold and reserve again |
    | `LAB_BUSY` | Asked again for up to 45 s |
    | `LAB_FAULTED` | Starts only `serve-endpoint -recover`, whose supervisor replaces the route; otherwise refused |
    | A runtime from an earlier build (`INVALID_REQUEST` from its helperctl, `OPERATION_DISABLED` from its helper) | `OPERATION_DISABLED`: "install the runtime from this build" |
    | Any other refusal | Passed through unchanged |

  - If only the receipt was lost and the helper did prepare the lease, the endpoint starts.
  - **Every runtime must be reinstalled from this build;** until then both commands refuse. This applies to the user's WSL too.
  - **Tests:**
    - `lease_info_test.go` covers the read and its refusals, and checks that a read changes nothing.
    - `lease_info_linux_test.go` covers the IPC dispatch.
    - `TestLeaseInfoTransport` covers both kinds of earlier runtime.
    - `lease_check_test.go` covers every row of the table, for `serve-endpoint` and `serve-socks`.
    - The fake runtime answers `LeaseInfo` from its own last preparation.
- **Tests run:**
  - **macOS:** gofmt, `go vet` for darwin, linux and windows, and `go test -race ./...`, in both modules. The Linux-only tests compiled.
  - **Lima VM:** `go test -race ./...` in both modules.
- **A real run in Lima (11:15 to 11:25):**
  - **Install:** the runtime was built into `build/runtime/40ec337-lease` (helper `4857087d`) and installed with no hold and no helper running. The way back is `build/runtime/40ec337`.
  - **Setup:** under the runner lock, a helper with two slots. P3 and P4 were prepared.
  - **`lease-info` before the endpoints:** for both profiles it answered `prepared` and `healthy`, with the reservation and authority that `reserve-egress` returned.
  - **The endpoints:** both passed the start check and bound 1082 and 1083, with nothing on stderr.
  - **The soak:** 0.1 h passed 3 of 3 rounds, with 6 of 6 requests matched. `elapsed_seconds` was 360.271.
  - **Teardown:**
    - both releases retired their generation;
    - `lease-info` then answered `prepared: false` for both labs;
    - both labs were deleted;
    - `stop-helper`, `unlock` and `precheck` were clean, with 0 holds and 0 namespaces left.
  - **Not run here:** the refusal of a hold whose preparation failed, which only the tests cover.
- **A 1 h soak at the commit `898f6bb` (11:39 to 12:41):**
  - **Install:** the runtime was rebuilt from the commit into `build/runtime/898f6bb` (helper `a9e712fd`) and installed with no hold. The `40ec337-lease` build differed only in its VCS stamp. The controller bins were rebuilt too.
  - **Start:** P3 and P4 were prepared, and both endpoints passed the lease check.
  - **The soak:**
    - It passed 30 of 30 rounds, with 60 of 60 requests matched.
    - `elapsed_seconds` was 3600.295, with rounds at most 0.39 s late and 0.014 s of wall-clock drift.
    - The helper, both holds and both endpoints kept their identity.
  - **Resources over 61 samples:**
    - The helper used 12.0 to 12.5 MB, with 8 to 11 descriptors.
    - Each endpoint used 5.0 to 7.3 MB, 7 descriptors and 8 to 13 threads.
    - Namespaces and underlay tables stayed at 2.
  - **Teardown:** both generations were retired, `lease-info` then answered `prepared: false`, and both labs were deleted. The helper stopped, the lock was released, and 0 holds were left.
- **Mutation testing:**
  - For each of the first four fixes, its test fails with the fix removed.
  - For `LeaseInfo`, 78 of 79 compiling mutants failed a test: 72 on macOS, and 6 in the VM. Five of those are in the Linux dispatch; the sixth only a Linux test reaches.
  - The survivor is equivalent: it drops a check in `decodeFailure` that the "lease" key check already covers.

### Cleanup safety and the soak's full duration (Step 46D.6F, 2026-12-03)

The user's review of the 46D.6E–48 batch (at `40ec337`) found four problems. All four are fixed in `scripts/soak`, with no Go change.

- **The soak ended before its duration (P1, `dual-tunnel-soak.py`).**
  - Round n starts at (n − 1) × interval, so with 720 rounds of 120 s the last round started at 23:58:00, and the run ended right after it, after one more sample.
  - Now, after the last round, the run waits out the whole `--hours`. The wait uses the same loop as between rounds, so samples continue and `OUT/STOP` still ends the run.
  - At the end it checks once more:
    - the wall clock against the monotonic schedule;
    - the authority, both holds, their ownership and the endpoints' credentials;
    - then a last sample, unless one was just taken.
  - The summary adds `duration_seconds`, `elapsed_seconds` and `wall_elapsed_seconds`. A pass needs `elapsed_seconds` of at least `duration_seconds`.
  - The macOS run below shows the old ending: `40ec337`'s script ran 30 rounds of 120 s from 09:09:02 and ended at 10:07:06, after 58.1 of the 60 minutes.
- **The orchestrator exited 0 after a failure (P1, `dual-wsl-run.ps1`).**
  - The `catch` recorded the error, and the script then ended normally.
  - `summary.json` now has three verdicts, from `Get-Verdict`:
    - `execution_pass`: no error stopped the run, and every requested phase ran.
    - `workload_pass`: every phase exited 0. Incomplete downloads still let the run go on, but they fail this verdict.
    - `cleanup_pass`, which needs all of:
      - no cleanup failure;
      - nothing uncertain;
      - a readable holds listing with none of the run's holds left;
      - `leftovers` exiting 0 with every count at zero.
  - Cleanup failures are now recorded where they used to be only logged: a lab not deleted (anything but `ok` or `LAB_NOT_FOUND` after the tries), an endpoint not deleted, and `stop-helper` failing.
  - `pass` needs all three verdicts. After the `finally`, the script exits 1 without it. A refused start still throws, so it exits 1 too, with `cleanup_pass` null.
- **The run's ownership had races (P2, `wsl-root.sh`, `dual-wsl-run.ps1`).**
  - **Runner lock.** `wsl-root.sh lock RUN_ID` makes `/run/egresslab-runner.lock`, a directory with `mkdir`, so creation is atomic, and writes the run ID into it. (Since moved to `/var/lib/egresslab/runner.lock`, with the boot ID in the pidfile; see "Review of the new code on Windows".)
    - A second run is refused, and the refusal names the holder.
    - Only `unlock RUN_ID` removes the lock, and only once the helper that run started has stopped.
    - `start-helper RUN_ID …` and `stop-helper RUN_ID` act only for the run that holds the lock.
    - The helper's pidfile now lives inside the lock (`helper.pid`), written with `noclobber`, and only once per run.
    - **Between the pidfile and the `exec`, the PID is still bash.** The user lookups now run before the pidfile is written.
      - `unlock` refuses any live process with the recorded PID and start time.
      - `stop-helper` waits up to 5 s for that process to become the helper, then stops it. If it still has not become the helper, `stop-helper` refuses and keeps the pidfile.
    - `precheck RUN_ID` refuses while another run holds the lock. `precheck` without an ID, and `install` and `stage`, refuse while any run holds it.
    - `/run` is cleared at each boot of the runtime.
  - **`dual-wsl-run.ps1`:**
    - It first takes a host lock: an exclusive handle on `%APPDATA%\EgressLab\dual-wsl-run.lock`, which closes when the process ends, however it ends.
    - It then takes the runner lock under `dual-STAMP-PID`, then runs `precheck`, then reads the journal.
    - A refused lock means no cleanup and no unlock.
    - A refusal after the lock gives the lock back, since nothing was created.
    - The lock is released only after a clean teardown. Otherwise it stays, and `events.log` names the ID to unlock with once a person has checked the runtime.
    - **On WSL, a kept lock may go before anyone checks** (true until the lock moved to disk). The lock lives in `/run`, which a shutdown of the distribution clears (`wsl --shutdown`, or WSL stopping an idle distribution). The next run is still refused:
      - by `precheck`, while a lab namespace, an underlay table, the socket or `import.conf` remains;
      - by its empty-journal check, while any hold remains.
      - The start does not check state that only the controller keeps, such as an endpoint that was not deleted.
  - **A recovered hold is adopted only on the run's own evidence.** The earlier conditions stay: the profile's one hold, of the same helper epoch, with a lab namespace. Added: its ID must be the last one this run's own endpoint for the profile reported in `serve-X.err`, from the `serve-endpoint: recovery: route replaced: reservation ID, …` line. Any other hold of the profile is uncertain.
  - **Updated for the new signatures:** `windows-wsl.ps1` and `macos-lima.sh`. They take the lock before anything else, so a refused lock touches nothing. They unlock at the end, which is refused while their helper still runs. Their teardown is otherwise unchanged. (Later both also run `precheck` before any teardown can start, and `windows-wsl.ps1` keeps its helper while a hold remains; see "Review of the new code on Windows".)
- **Samples and cleanup evidence (P2):**
  - **Fail closed.** `leftovers`, `sample`, `soak-sample` and `inventory` now fail with `unreadable: …` and exit 1 when `ip` or `nft` fails, and `pgrep` errors count as failures too: exit 2 or more, never 1, which means no process. Before, a failed `ip netns list` or `nft list tables` was counted as 0.
  - **`soak-sample`** has 8 fields: `sample`'s six, the underlay tables, then the helper's identity. `sample` keeps its six fields, which `windows-wsl.ps1` writes as a CSV row.
    - With more than one helper running, `sample`'s first field is their number and the resource fields are 0. `soak-sample` then reports the identity `multiple`, and the soak stops with "2 helpers running".
    - `macos-lima.sh` and `windows-wsl.ps1` log an unreadable `sample` in `events.log` and write six empty fields.
  - **The soak** stops on a change in the table count, as it does for namespaces.
  - **`--endpoint-pid A --endpoint-pid B`** (with `--root-script`) also samples both serving endpoints on the host every minute: resident memory, descriptors, threads and start time.
    - On macOS through `ps` and `lsof`, as `resource-benchmark.py` does.
    - On Windows through `Get-Process`; the descriptors are handles there.
    - On Linux through `/proc`.
    - It checks that each process is `egresslab-controller-lab`. A process that ended or restarted stops the run.
    - `dual-wsl-run.ps1` passes its two `serve-endpoint` PIDs.

**macOS and Lima run (2026-12-03).**
- **Setup:**
  - Keys from a second Proton Free account: CA-FREE-28 staged in P3 and JP-FREE-34 in P4. They replace CA-29 and JP-20, which the Windows runs use.
  - The VM runs a `40ec337` build (helper `d6c70922`).
  - The dual smoke matched 20 of 20 on each.
- **The old soak (`40ec337`'s script, 1 h, every 120 s):**
  - It passed: 30 of 30 rounds, 60 of 60 requests matched, and the helper and both holds were unchanged. It took 60 samples, with rounds at most 0.99 s late and 0.02 s of wall-clock drift.
  - It ran from 09:09:02 to 10:07:06, only 58.1 minutes: the early end that P1 describes.
  - The teardown was clean.
- **`check-wsl-root.sh` as root in Lima:** every case passed.
- **20 mutations of `wsl-root.sh`:** 19 each failed a case. The last is equivalent: without the pidfile check, `noclobber` refuses a second `start-helper` with the same message.
  - **Fixed in the check script on its first pass:**
    - Under `set -u`, `check` stopped at the first failure without reporting it.
    - The case for `stage` under the lock accepted any refusal.
    - The case for a pidfile without a start time was refused for another reason. A case with the live helper's PID was added.
    - The fake helper now fails `vault-stage` at once, instead of hanging.
- **A short run through the lock (10:30 to 10:39):**
  - `lock`, then refusals for:
    - another run's `lock`;
    - `precheck` without an ID, and with another run's ID;
    - `unlock` by another run;
    - a second `start-helper`;
    - `unlock` while the helper runs;
    - `stage` under the lock.
  - `start-helper` with two slots and the dial trace. The pidfile in the lock named the helper's PID.
  - P3, then P4, prepared at two distinct addresses.
  - **The new soak:** 0.1 h, with both endpoints sampled.
    - It passed 3 of 3 rounds, with 6 requests matched.
    - `elapsed_seconds` was 360.342, against a `duration_seconds` of 360.
    - It took 7 samples. Both endpoints kept their identity, and the underlay tables stayed at 2.
    - On macOS each endpoint used 5.0 to 6.6 MB, 7 descriptors and 9 to 13 threads.
  - **The teardown:**
    - both releases retired their generation, and both labs were deleted;
    - `stop-helper` answered `stopped` and `unlock` answered `unlocked`;
    - `leftovers` counted zero everywhere.
- **Not run:** the PowerShell changes, since this Mac has no PowerShell.

### Traffic window, cleanup ownership and the dual-tunnel soak (Steps 46D.6E to 47, 2026-12-03)

One batch, as the user's spec asked: the early monitor check for waiting requests, cleanup that touches only what a run created, and a long two-tunnel soak.

- **Early check for waiting requests (46D.6E).** `monitorDueLocked` now asks `needsTrafficWindow()`: not closing, the context alive and not idle, so a stream, a dial in flight or a request waiting for its window. It used to ask `streaming()`, so a new stream's first window waited for the routine check. The overlay (`monitorOverlayLocked`) still needs an established stream. The test covers an active stream, only a queued request, only a dial in flight (all early), an idle plane and a closing one (neither), and streams of another generation.
- **Cleanup ownership (46D.6F), `dual-wsl-run.ps1`:**
  - **Refusal before anything exists.** The run stops, with no cleanup, unless `wsl-root.sh precheck` is clean and the reservation journal holds no hold at all ("Precheck refused; no cleanup attempted", "Cannot verify existing reservations", "Dedicated benchmark requires an empty journal").
  - **Owned by ID.** The teardown releases the reservation IDs `reserve-egress` returned and deletes the namespaces `create-lab` returned, nothing found by profile.
  - **Uncertain, never deleted:** a create or reserve that failed but whose lab or hold shows in the listing afterwards; a listing that failed; a release that did not succeed (unconfirmed, still busy, any error but not found), whose lab then stays too.
  - **The helper:** `stop-helper` stops only the process `start-helper` started (below).
  - `-CountSyn` is gone: no packet socket in a lab. `syn-count.py` and `wsl-root.sh syncount-*` stay for research.
  - The summary adds `owned_holds`, `owned_labs` and `uncertain`. `holds_after` counts the owned IDs still listed; `holds_after_all` every hold.
- **`wsl-root.sh`:**
  - **`precheck` fails closed:** a helper, its socket or `import.conf`; an `ip netns list` or `nft list tables` that fails; a lab namespace or underlay table. It prints `precheck clean` otherwise.
  - **`start-helper`** refuses while any helper runs and writes `PID STARTTIME` to `/run/egresslab-runner-helper.pid` before its `exec`, which keeps both. (Now `PID STARTTIME BOOT_ID` in the runner lock's `helper.pid`; see "Review of the new code on Windows".)
  - **`stop-helper`** signals only that PID, and only while it is alive, not a zombie, has the same start time (field 22 of `/proc/PID/stat`) and runs `/usr/local/bin/egresslab-helper`. A helper it did not start, a pidfile without a start time, or a PID now another program is refused, never signalled.
  - **`soak-sample`:** `sample`'s six fields and the helper's `PID:STARTTIME`.
- **The load's own verdict.** `dual-tunnel-load.py`'s summary adds `planned_requests`, `completed_requests` and `validation_pass`, written true only after every final check. `verify-controlled-origin.py`'s workload passes only with `validation_pass` true and both counts matching the rows, so runs from before this step now fail it (the D1–D5 verdicts above were taken before the change).
- **`scripts/soak/dual-tunnel-soak.py` (47):**
  - **Each round:** one request through each endpoint at the same time, each at its own reserved address; then the authority, both holds, the helper and labs owning them, and both endpoints' credentials, exactly as first read.
  - **Stops at once on:**
    - a wrong address or transport, or a changed snapshot;
    - more failed requests than `--max-failed` (default 0), or one profile failing two rounds in a row;
    - a round a whole interval late, or a wall clock a whole interval off the monotonic schedule (a host that slept: macOS and Linux stop the monotonic clock then);
    - with `--root-script`, a sample every 60 s whose helper is gone, has another or unreadable identity, or whose lab count changed;
    - `OUT/STOP`.
  - **Never** restarts, recovers or releases anything.
  - **Output:** OUT must be new or empty. `requests.csv`, `samples.csv` and `summary.json`, written on every exit once OUT exists. A pass needs every round and a match for each profile. No address or credential is written.
  - `--hours 24 --interval 120` is 720 rounds and 1,440 requests. Runtimes: `--wsl-distro`, `--lima-instance` or `--native`.
- **Soak and recovery from `dual-wsl-run.ps1`:**
  - phase `soak` runs it with `-SoakHours`, `-SoakInterval` and `-SoakMaxFailed`, and the runtime's `wsl-root.sh` for samples;
  - phase `recovery` runs `dual-tunnel-recovery.py --approve-fault` and needs `-Recover`, which starts both endpoints with `-recover -recover-ip same -recover-attempts 3`.
  - **Adoption.** A recovered hold has a new reservation ID and namespace. After the recovery phase, and in the teardown once the endpoints have stopped, a profile's hold is adopted only when its owned ID is gone and it is the profile's one hold, with the helper epoch this run reserved with and a lab namespace. Anything else is uncertain, and so is a lab of another namespace with no hold (a recovery stopped between its new lab and its reserve).
- **Checks in the repository** (not unit tests: one needs root, the other Windows PowerShell):
  - `scripts/soak/check-wsl-root.sh`, as root with no helper running: the commands above against a copy whose helper is a fake program, 18 cases.
  - `scripts/soak/check-dual-wsl-run.ps1`: the refusal, owned teardown and adoption functions taken from the script, with stubbed runtime and controller calls, 25 cases.
- **Review** (a separate general-purpose agent; Codex could not run, its configuration names a model a ChatGPT account cannot use). Fixed after it:
  - a soak that failed before its rounds could leave an earlier run's passing summary in a reused OUT;
  - `--max-failed` let one profile fail every round;
  - a host that slept on macOS or Linux went unseen;
  - `none` was accepted as the helper's identity;
  - a lab left by a recovery stopped mid-way was not reported;
  - a pidfile without a start time could signal another program;
  - 4.1 h of 120 s gave 122 rounds;
  - and, from before: a release that did not succeed still had its lab deleted.
- **Tests:**
  - `go test` and `go vet` in both modules on Windows; `go test -race ./...` in both modules in WSL; 172 soak tests on Windows and Linux; both checks above; `git diff --check`.
  - **The new cases the spec lists:** queued-only monitor; a precheck failure that cleans up nothing; a changed helper identity; a workload cut midway or failing a final check; a soak that loses its address or its hold; a wrong transport; a changed journal.
  - **The 46D.7 suites, already in the tree:**
    - admission at 1, 2, 4 and 8 slots, and 32 streams: `TestProxyCapacityFairShares`, `TestProxyCapacityConcurrentAdmission`, `TestScalableProxyFairnessAndRelease`;
    - fairness 24:8, 20:4:4:4 and 18:2:2:2:2:2:2:2: `TestProxyCapacityFairShares`, which fills one profile's reserved share and the whole burst pool;
    - monitor fault isolation: `TestConcurrentMonitorFaultIsolation`, `TestScalableMonitorCapacityAndFaultIsolation`, `TestScalableProxyMonitorFault`;
    - global containment: `TestLifecycleContainment*`, `TestMultiProxyGlobalBlock`;
    - churn: `TestScalableProxyChurn`;
    - egress uniqueness: `TestCandidateConcurrentCollision`, `TestPreparationCollisions`;
    - generation retirement: `TestReleaseFlowBusyAfterRetirement`, `TestProfileRegistryRetirementRequiresInvalidation`;
    - signed capability: `TestCapabilitySignatureTimeAndIdentity`, `TestCapabilitySingleUseAndBinding`;
    - close, delay and hold: the origin verifier's mode tests.
  - **Mutations: 50 of 51 caught:**
    - 4 in the Go change, 4 in the load, 3 in the verifier, 19 in the soak, 9 in `wsl-root.sh` and 12 in `dual-wsl-run.ps1`.
    - The one left is equivalent: without the zombie check, `stop-helper` still refuses a zombie, since its `/proc/PID/exe` cannot be read.
- **Not changed:** `windows-wsl.ps1`, the single-hold soak, still tears down by profile.
- **Build:** runtime and controller from `fc90a9f` plus this batch (helper `acc76219`), installed with `wsl-root.sh install` over the Step 46D.6D.1 set (`9ab1a71a`, backed up).

#### The final benchmark (46D.7, 2026-12-03 01:00 to 01:17)

- **Setup:** the build above, two holds as the user's batch spec asks, the Mac's helper stopped, a fresh origin session on the VPS, dial and close traces, two slots. Nothing was tuned: capacity 32, the same timeouts and isolation.
- **Results,** verified against the origin's log:

  | Phase | Downloads | Isolation | Workload | Lifecycle |
  |---|---|---|---|---|
  | T4 12:12, 256 KiB at 32 KiB/s, 3 rounds | 72 of 72 | pass | pass | pass |
  | T6 24:8, the same | 87 of 96 | pass | fail | pass |
  | 8:8 churn (D2), 64 KiB, 40 rounds | 640 of 640 | pass | pass | pass |
  | 16:16 churn (T5), 64 KiB, 20 rounds | 626 of 640 | pass | fail | pass |

- **Every lost download was a dial whose connect timed out at 3 s:** T6 lost 9, all A's (24 clients on one tunnel; B's 8 lost none), and the 16:16 churn 14 (A 8, B 6). No `LAB_BUSY`, no refusal, no gap in the trace, no mismatch or direct connection.
- **Connects that lost their first SYN:** T4 17 of 72; 8:8 134 of 640, and none lost a second; 16:16 270 of 640, with 101 losing two and 14 three. The pattern of D1–D5 again: it follows the connections in flight per tunnel.
- **The traffic window (46D.6E) in real runs.** The dial trace's `window_wait` (queued to the next window, downloads that completed), against the same phases a few hours earlier with the helper before the change (Steps 46D.6C, 46D.6D and 46D.6D.1):

  | Phase | Before: p90, max (s) | After: p90, max (s) |
  |---|---|---|
  | T4 12:12 | 6.7, 7.6 | 2.5, 2.6 |
  | T6 24:8 | 0.35, 7.9 | 3.1, 3.6 |
  | 8:8 churn | 7.0, 9.1–10.4 | 3.1, 3.9 |
  | 16:16 churn | 6.6–8.3, 8.9–9.6 | 3.1, 3.8 |

  The longest wait fell from 7.6–10.4 s to under 3.9 s in every phase, and the churns' p90 by more than half. T6's p90 rose; in its earlier run most dials did not wait at all. The connects and their losses did not change, as expected: those are the SYNs.
- **`validation_pass` in real runs:** true for T4 and the 8:8 churn; for T6 and the 16:16 churn the verifier's workload says "the load did not pass its own final checks".
- **The first 16:16 attempt stopped before its downloads.** The load's egress check through A to `ifconfig.co` got no good answer: the connection closed after 16 s with about 2.8 KB received, a TLS handshake's worth, after the same check through `api4.ipify.org` had matched. A's dials took about 270 ms and its monitor stayed healthy, so the address echo service was slow, not the tunnel. The check refuses to start a load without both sources matching, as designed. The run tore down and the phase ran again in a new run, with new holds.
- **Teardown, both runs:**
  - by owned ID: both holds released with their generation retired, both labs deleted at the first try, the endpoints deleted, the helper stopped by its PID and start time;
  - `uncertain` empty; 0 holds of any kind; no namespace, table, process or socket left; the authority unchanged;
  - the journal 55,423 → 58,771 → 62,121 bytes.
- **Helper logs:** no fault, soft renewal or `pin_confirmed`; 838 and 655 stream ends, all closed by both sides.
- **So:** 12:12 and the 8:8 churn pass strictly. 24:8 and the 16:16 churn do not, for lost SYNs alone, and the 8:8 pass does not stand in for the 16:16 one.

#### The one-hour soak and the recovery check (47, 2026-12-03 01:17 to 02:18)

- **Setup:** `dual-wsl-run.ps1 -Phases soak,recovery -Recover -SoakHours 1`, the same build, two new holds as the batch spec asks, two slots, no origin or trace (the soak asks the public address sources).
- **Soak: pass.**
  - 30 of 30 rounds and 60 of 60 requests matched, 30 per profile, `api4.ipify.org` and `ifconfig.co` in turn; none failed, no mismatch or other transport.
  - The authority, both holds, the generations, the helper epoch and both endpoints' credentials stayed as first read.
  - The latest round started 0.27 s after its time, and the wall clock stayed within 0.013 s of the schedule.
  - Request times: A p50 2.5 s, p95 7.5 s, at most 13.3 s (`ifconfig.co`); B p50 1.8 s, at most 4.2 s.
  - **60 samples, every minute:** the helper alive with one identity throughout, 2 lab namespaces, resident memory 12.2–13.4 MiB, 9–16 descriptors, 14–16 threads, no proxy worker left between rounds.
- **Recovery: pass** (`dual-tunnel-recovery.py --approve-fault`, `wg0` taken down in A's namespace):
  - A's hold faulted and was released at 2.2 s; its new hold was committed at 12.5 s, and A served its address again at 21.8 s, at the first of 3 attempts;
  - same profile and address, new reservation, namespace and generation, same helper epoch and runtime; A's old namespace gone;
  - A's 4 requests during the recovery were refused (`LAB_FAULTED`, then "the route is being recovered"); none left another way;
  - B: 9 of 9 matched, its hold unchanged.
- **Adoption:** the run took A's new hold as its own ("adopted after its recovery: new reservation and namespace"), so the teardown released it by its new ID.
- **Teardown:** both holds released with their generations retired, both labs deleted at the first try, the endpoints deleted, the helper stopped by its PID and start time. `uncertain` empty, 0 holds of any kind, no namespace, table, process or socket left, the authority unchanged, the journal 62,121 → 67,145 bytes.
- **Helper log:** 321 healthy checks, no soft renewal, `pin_confirmed` or clock step, and one fault: the injected one ("managed tunnel network configuration drifted"). 110 stream ends, all closed by both sides.
- **The 24-hour soak** (`-SoakHours 24 -SoakMaxFailed 3`, 720 rounds) started 2026-12-03 08:03 with the user's OK; the allowance of 3 failed requests is the user's choice, for the address sources' own failures. **It ended after 10 h 39 min, at round 320, not on a fault of the runtime:**
  - 320 of 320 rounds and 640 of 640 requests matched, none failed. The latest round started 0.63 s after its time, and the wall clock stayed within 0.008 s.
  - 639 samples: one helper identity throughout, 2 lab namespaces, resident memory 12.0–13.7 MiB, 13–18 threads, 9–17 descriptors.
  - **What ended it:** at 18:42 a `git pull` replaced `wsl-root.sh`, `dual-wsl-run.ps1` and `dual-tunnel-soak.py` under the running run, and the run calls `wsl-root.sh` afresh each time. The new `soak-sample` prints one more field (the underlay tables), so the running soak refused its next sample at 18:43:12 ("Unexpected resource sample") and stopped, as it does for any sample it cannot read.
  - **Teardown:** both holds were released with their generations retired and both labs deleted. The new `stop-helper` needs a run ID and the runner lock, so it refused the running orchestrator's call and the helper stayed up (`helper stop: 2`, `socket=1`). It was then stopped with the `40ec337` script that had started it, which checks its PID, start time and executable. After that: no helper, namespace, table, socket or lock, precheck clean, the authority unchanged, the journal 67,145 → 70,495 bytes.
  - **Helper log:** 3,349 healthy checks; no fault, soft renewal, `pin_confirmed` or clock step; 974 stream ends, 973 closed by both sides and 1 client gone.
  - The user had asked to stop the soak there (the stop file came 29 s after it had already ended) and chose to record this result instead of a full run. The recovery check did not run.
  - **So:** no 24-hour pass. Never update the checkout under a running orchestration; a long run should use a copy of the scripts.

### Connection rate and SYN loss on Windows and WSL2 (Step 46D.6D, 2026-12-02)

Where the churn's SYNs are lost, and whether the connection rate or the concurrency makes it. No timeout, capacity or fail-closed rule changed.

#### SYNs counted at both ends (first approach, kept for reference)

- **The tools** (in the repository, not used from Step 46D.6D.1 on):
  - `scripts/soak/syn-count.py lab OUT PORT LABEL=NAMESPACE...` and `origin OUT PORT TOKEN_FILE`: each connection's SYNs and SYN-ACKs from a packet socket with a classic BPF filter. In lab mode it opens one socket per namespace through `setns` and returns to its own namespace at once. In origin mode it labels each source with its peer tag, never its address.
  - `wsl-root.sh syncount-start|syncount-stop|syncount-show`, and `dual-wsl-run.ps1 -CountSyn`, which stops the count before any lab is released.
  - `scripts/soak/syn-account.py RUN_DIRECTORY LAB_SYN ORIGIN_SYN`: lost on the way up and down, per phase and profile.
- **Stopped by the user's spec for Step 46D.6D:** no raw packet socket in a managed namespace at this stage. A socket or process held outside the lab's lifecycle can interfere with the namespace checks and the retirement. The lab-side count of the run below was therefore stopped 133 s into its first phase. Nothing else in that run was changed.
- **In those 133 s** (only connections the lab saw start at least 4 s before the count stopped):

  | | A (CA) | B (JP) |
  |---|---|---|
  | lab: connections, SYNs out, SYN-ACKs in | 142, 220, 139 | 143, 204, 141 |
  | origin: connections, SYNs in, SYN-ACKs out | 139, 139, 139 | 141, 141, 141 |
  | SYNs lost on the way up | 81 of 220 (37%) | 63 of 204 (31%) |
  | SYN-ACKs lost on the way down | 0 of 139 | 0 of 139 |
  | lab SYNs per connection (1 / 2 / 3) | 88 / 30 / 24 | 98 / 29 / 16 |

  - The origin got exactly one SYN for each connection that reached it, and every answer reached the lab. The losses are SYNs between the lab's namespace and the origin: the lab's WireGuard device and UDP, the guest's and Windows' network, the VPN servers, and the paths around them.
  - The 3 connections of A and 2 of B that got no answer never reached the origin at all.
  - The origin's count over all three phases (stopped after the run) shows the same: at most 3 SYNs more than connections per phase and profile.

#### The run: fast churn, rate-limited churn, 8:8 (`run46d6d`, 2026-12-02 23:20–23:36)

Same runtime as Step 46D.6C (`cf0faf0` with the review's fixes, helper `d1fc6b7d`), same origin, two slots, dial and close trace.

| Phase | Downloads | Failed dials | `LAB_BUSY` | Connects: under 900 ms / one SYN again / two / timeout |
|---|---|---|---|---|
| T5 16:16, unlimited, 20 rounds | 626 of 640 | 9 | 5 | 400 / 152 / 97 / 9 |
| T5 16:16, 32 KiB/s each | 630 of 640 | 10 | 0 | 410 / 149 / 94 / 10 |
| T5 8:8, unlimited, 20 rounds | **320 of 320** | 0 | 0 | 251 / 83 / 0 / 0 |

- **Verified at the origin** (`verify-controlled-origin.py`, with the new shape check): isolation and lifecycle passed in all three, with every downloaded row at its own profile's address. Workload passed only for 8:8.
- **The rate limit changed nothing.** At 32 KiB/s, the slow and failed connects were the same as unlimited. So the downloads' own traffic is not what loses the SYNs.
- **Half the concurrency removed the runs of losses.** At 8:8, 25% of connects still lost their first SYN, but none lost the second. At 16:16, 39% lost the first, and 41% of those lost the second too.
- **The 5 `LAB_BUSY`** (23:22:24–23:23:04) all came while one stream was held 65 s. It ended "client gone" at 23:23:06, the half-close bound of Step 46D.6A. They are not dial failures, and the comparisons keep them apart.
- **Teardown:** both releases retired their generation; labs and endpoints were deleted at the first try. 0 holds, no leftovers, the authority unchanged, the journal 48,723 → 52,073 bytes. Helper log: healthy 82, soft 0, `pin_confirmed` 0, no fault; 1,636 stream ends, 1,635 closed by both sides.

#### Connection rate matrix (Step 46D.6D.1)

- **Download dials apart from name lookups:**
  - the dial trace has `dest_port`: the intent's port, set once the capability was checked for it, so `0` for a request refused before;
  - `dial-trace-summary.py --destination-port PORT` keeps one port's requests, and adds `all_lines` and `destination_port` to its JSON. The `seq` gaps are counted over every line first.
  - In the churn above, the 665 traced dials for 640 downloads include the clients' name lookups and egress checks on 443; the controlled origin is on 11451.
- **`inflight`** counts the helper's traced dials in progress when a dial starts, itself included, over every port. It is the number of dial workers running, not of SYNs waiting for an answer; the summary now says so.
- **The verifier checks the workload's shape** (`workload_shape_fault`):
  - the rows must be exactly the planned ones: each round of the summary's per-round list, A's clients 1..`layout[0]` and B's the rest, each once;
  - `planned_bytes` must equal clients × rounds × bytes;
  - otherwise workload fails with "Invalid workload shape", "Missing, duplicate or unexpected workload row" or "Invalid planned byte count", along with any short downloads.
  - Before, a CSV missing a whole round still passed.
- **`dual-wsl-run.ps1`:**
  - phases D1–D5, 640 downloads of 64 KiB each in mode close, and a `gap` per phase (1 s by default) passed to the load script:

    | Phase | Layout | Rate per client | Gap | Rounds |
    |---|---|---|---|---|
    | D1-fast-16x16 | 16:16 | unlimited | 1 s | 20 |
    | D2-fast-8x8 | 8:8 | unlimited | 1 s | 40 |
    | D3-limited-16x16 | 16:16 | 32 KiB/s | 1 s | 20 |
    | D4-gap-16x16 | 16:16 | unlimited | 5 s | 20 |
    | D5-fast-16x16 | 16:16 | unlimited | 1 s | 20 |

  - with `-TraceDial`, `PHASE-dial.txt` and `PHASE-dial.json`, with `-Origin` only the origin's port; a failed summary ends the run, before more holds are spent on a runtime without `dest_port`;
  - the benchmark token is read once and removed from the environment, and set again only while the load script starts. It is removed from the caller's PowerShell session too, so a second run from the same session must set it again.
- **Review** (a separate agent): nothing significant. Fixed after it:
  - a traced capacity refusal's port is now tested, so the assignment cannot move below the capacity unnoticed;
  - a failed dial summary ends the run only after the phase's own wait and checks: a phase that stopped the run says so first, and a hold phase still waits for the origin's holds;
  - paths reach `wslpath` and the summary through `wsl.exe -e`, never a shell, and `-OutDir`'s WSL form is taken before any hold;
  - an origin on 443, where the dial summary cannot tell it from name lookups, is logged as a warning;
  - `-CountSyn` stops only a count it started, and `syncount-start` kills a count that never became ready.
- **Tests:**
  - **dialtrace:** the exact line with `dest_port`, 23 fields; `dest_port=0` for a request refused before;
  - **helperipc:** the port of an accepted and of a failed dial, of a capacity refusal, and `0` for a bad signature or an invalid request;
  - **summary:** the filter, the gaps over every line, a trace without `dest_port`, a port with no line, and bad ports;
  - **verifier:** a missing round, an extra round, a duplicate client, a missing profile, a client of the other profile, a bad layout or rounds, and the planned bytes; the shape check also passes on the three real runs above.
  - 147 soak tests on Linux; `go test -race` for `dialtrace`, `helperipc` and `agent`; `go vet ./...`; `git diff --check`.
  - **Mutations:** 19 of 19 caught. The duplicate-client case was first also missing a client, so a check that ignored duplicates survived; it now differs only by the duplicate.
  - `dual-wsl-run.ps1`'s own dial block, run on a real helper log: every port without `-Origin`; a log without `dest_port` stops the run; with ports, 223 of 334 lines kept and no gap.

#### The matrix, run (2026-12-02 23:57 to 2026-12-03 00:27)

- **Setup:** the Step 46D.6D.1 build (helper `9ab1a71a`), two holds with the user's OK, the Mac's helper stopped, the VPS origin, dial and close traces, two slots. No packet socket anywhere.
- **Results:** 640 downloads of 64 KiB in each phase, verified against the origin's log. "Slow" connects took 900 ms or more: one SYN or more sent again.

  | Phase | Layout, rate, gap | Downloaded | Connect timeouts (A, B) | Slow connects |
  |---|---|---|---|---|
  | D1-fast-16x16 | 16:16, unlimited, 1 s | 629 | 11 (8, 3) | 275 (43%) |
  | D2-fast-8x8 | 8:8, unlimited, 1 s | **640** | 0 | 103 (16%), none lost twice |
  | D3-limited-16x16 | 16:16, 32 KiB/s, 1 s | 626 | 14 (10, 4) | 258 (40%) |
  | D4-gap-16x16 | 16:16, unlimited, 5 s | 623 | 17 (12, 5) | 262 (41%) |
  | D5-fast-16x16 | 16:16, unlimited, 1 s | 627 | 13 (7, 6) | 212 (33%) |

- **Every lost download was a connect timeout** (`RUNTIME_UNAVAILABLE`, `connect_result=timeout` at 3.0 s). No `LAB_BUSY`, no refusal, no gap in the trace.
- **The verifier:** isolation and lifecycle passed in all five. Workload passed only for D2; in the others the rows not downloaded are exactly the connect timeouts (`not-reached`).
- **What it shows:**
  - every 16:16 phase loses 11 to 17 of 640 (1.7 to 2.7%): unlimited, at 32 KiB/s, or with 5 s between rounds;
  - 8:8 loses none, and no connect there lost a second SYN;
  - D5 repeats D1 at the end with no trend (13 against 11), so the VPN did not drift during the run.
  - So neither the downloads' bytes nor the rate of new connections matters; the number of connections in flight per tunnel does. That fits a per-client limit at the free VPN servers, which is not proven. Nothing was tuned.
  - **A strict 16:16 pass is still not met.** The 8:8 pass does not replace it.
- **Helper log:** healthy 152, soft 0, `pin_confirmed` 0, no fault; 3,271 stream ends, 3,270 closed by both sides, one `download connection reset`.
- **Teardown:** both releases retired their generation; labs and endpoints were deleted at the first try, and the helper stopped. 0 holds, no namespace, table, process or socket left; the authority unchanged; the journal 52,073 → 55,423 bytes.

### Controlled origin run and dial trace on Windows and WSL2 (Steps 46D.6B.2 and 46D.6C, 2026-12-02)

Step 46D.6B's T1–T3 against an origin of our own, every load phase checked at the destination, and Step 46D.6C's dial trace on the same run. No timeout, capacity or fail-closed rule changed.

#### The dial trace (Step 46D.6C)

- **Why:** the earlier runs lost dials as `RUNTIME_UNAVAILABLE`, which the helper's log names `DESTINATION_UNREACHABLE`: the worker's own connect failing, not the helper's 4 s. That reason covers every connect failure but a refusal, and says nothing about where the time went.
- **`egresslab-helper -trace-proxy-dial`** (needs `-enable-proxy`; `ServerOptions.ProxyDialTrace`, refused without proxy streams): one `proxy dial trace:` line per stream request when it is answered. Its stages and fields are listed under "Dial trace" in `docs/PRIVILEGED-HELPER.md`.
- **The worker's part:** with `EGRESSLAB_DIAL_TRACE=1`, added to its environment only when traced, `egresslab-proxy-dial` prints `dialtrace start NS` first and `dialtrace connect A B RESULT` right after its connect. The agent takes them off stderr before the fixed failure mapping:
  - only well-formed lines in that order, with stamps inside the helper's own spawn-to-exit span, are kept;
  - anything else stays in the rest, where it maps to no known failure, so `WORKER_TIMEOUT` and the other codes are as before.
- **One clock:** the helper and the worker read `CLOCK_MONOTONIC` with the raw syscall. Neither `ip netns exec` nor setpriv creates a time namespace, so the stamps compare.
- **Off, nothing changes:**
  - the same argv, environment and timeouts: agent 4 s, worker 3 s, dial budget 6 s with a 2 s reserve, window hold 6 s, first window 45 s;
  - the same capacity, codes and fail-closed answers.
  - **On:** only the log lines, and one environment entry for the worker. The log holds no address. It shows the profile only after the request's shape is validated, results as lab codes, and connect results from a fixed set.
- **The detached log** (128 lines, dropped when full) carries the lines: a gap in `seq` is a dropped line. They share it with the fault and stream-end lines that `logcounts` counts; this run dropped none.
- **`scripts/soak/dial-trace-summary.py [--lines FROM:TO] [--json OUT] HELPER_LOG`:**
  - per result, n, p50, p90, p99 and max of each stage;
  - connect times in buckets (<100, 100–900, 900–1500 "one SYN again", 1500–2900, ≥2900 "the worker's 3 s limit"), by connect result, by dials in flight and by profile;
  - the gaps in `seq`.
- **Orchestration:**
  - `wsl-root.sh start-helper LOG UID GID SLOTS trace`;
  - `dual-wsl-run.ps1 -TraceDial` writes `PHASE-dial.txt` for each phase, from that phase's log lines.
- **Tests:**
  - **dialtrace:** the worker lines (order, ranges, malformed, signed and zero stamps, missing, partial, dropped), the connect results with a real expired dial, the context, `Reached`, the exact line with its 22 fields, and a worker that never started.
  - **agent:** a fake worker through `TestMain`:
    - the command is unchanged without the trace;
    - failure reasons are unchanged with trace lines;
    - a traced success returns the socket with ordered stamps;
    - refused, privilege-failing and silent workers give the same errors traced and untraced.
  - **helperipc:**
    - one line per request, for `ok` and `RUNTIME_UNAVAILABLE`;
    - a forged signature (`AUTHORIZATION_DENIED`, `reached=arrived`);
    - an invalid request logged without its profile;
    - `traceAnswered` logs once;
    - no line without the flag;
    - the refusal without proxy streams.
  - **worker:** no line untraced; the start and connect lines traced; no connect line when the privilege check fails. The connect is now its own function, `connect`, so it can be tested without the worker's privileges.
  - **helper flags:** `-trace-proxy-dial` refused without `-enable-proxy`.
  - **Results:**
    - Windows: `go vet` (also `GOOS=linux`) and `go test ./...` for network-agent; 133 soak tests, 9 skipped.
    - WSL: `-race` for dialtrace, helperipc, agent and `cmd/...`.
    - One `WALL_CLOCK_STEPPED` flake, in `TestManagedMultiProbeNoAnswer`, with 24 guest clock steps in 15 minutes; 3 of 3 reruns passed.
- **Mutations: 21 of 22 caught:**
  - **Caught:**
    - the worker-line range, order, result and stamp checks;
    - the timeout name;
    - `-` for an unstarted worker;
    - the worker's environment only when traced, its lines taken off, `Exited` stamped;
    - one line per request, none without the flag, no unvalidated profile, `Taken` and `Queued` stamped;
    - both refusals of the flag without proxy streams;
    - both worker lines only when traced.
  - **First survivors, then covered:** a `+` stamp, which `ParseInt` accepts; the once-only guard; the unvalidated profile; the worker's connect line.
  - **Survives:** a request whose client leaves between its dial and its answer, logged as `abandoned`. That is a narrow race no test triggers on demand.
- **Review** (a separate agent): no correctness or security bug in the helper, agent, worker or verifier. Seven low findings, all fixed:
  - `inventory` counted helpers with `pgrep -x`, which never matches the 16-character name (the kernel keeps 15). It said `helpers 0` while one ran, in this run too. Now `pidof`.
  - One failed endpoint delete skipped the other. Each now has its own try.
  - A teardown listing that failed was silent. `list-reservations` and `list-labs` are now retried 15 times, as in `read_holds`, and a failure is logged. `holds_after` counts only the run's two profiles, or says `unknown`; `holds_after_all` counts every hold.
  - `install` went on after a failed copy. It now stops; a backup appears only complete (a failed one stays in `BACKUP.partial`); and a failed install says the runtime is mixed.
  - `stage` left `import.conf` if interrupted. A trap now removes it.
  - `worker_lines=ok` for a worker whose `cmd.Start` failed. It is now `-`.
  - `origin_cacert_sha256` hashed the text, not the file's bytes.
  - **Checked after the fixes:**
    - **wsl-root.sh, as root:** `inventory` counted a fake `egresslab-helper` process (it had said 0), and `install` with no arguments refused.
    - **dual-wsl-run.ps1, on Windows,** with its own functions and delete block taken from the script:
      - a read-only `list-reservations` gave 0 holds;
      - a listing that kept failing was logged after 15 tries and gave `unknown`;
      - with no API listening, both endpoint deletes were tried and logged.

#### The run (Step 46D.6B.2)

- **Origin:**
  - the user's temporary NAT VPS: an Ubuntu 24.04 container with 512 MB, TCP 11451 forwarded one to one, and the NAT keeps the source address;
  - `egresslab-controlled-origin` on 11451 as a transient systemd unit, with a throwaway CA and leaf made on the VPS, whose keys stay there;
  - curl trusts only that CA (`--origin-cacert`). Schannel needs `--ssl-revoke-best-effort`, since the CA has no CRL;
  - the token in a 0600 file on each side, never printed.
- **Build:** runtime and controller from `6f5a3f0` with this step's changes (helper `cf39cf3e`), installed with `wsl-root.sh install` over `708436e` (backed up). It was built before the review's fixes: `worker_lines=-` for an unstarted worker, the worker's `connect` function, and the patched `install`, `stage`, `inventory` and teardown have unit tests and a check below, but no real run yet. WSL still has this build.
- **Run:** `dual-wsl-run.ps1`, with the user's OK for two holds and the Mac's helper stopped:
  - A CA-FREE-29, B JP-FREE-20;
  - 2 tunnel slots, `-TraceDial -TraceClose`;
  - every phase `--controlled`.

  | Phase (A:B) | Rows | isolation | workload | lifecycle | A TLS ready p50/p95 (s) | B TLS ready p50/p95 (s) | Peak established |
  |---|---|---|---|---|---|---|---|
  | T1 close 4:4 | 8 | PASS | PASS | PASS: closed at most 0.003 s after the body | 12.08 / 12.08 | 1.95 / 1.95 | 4 |
  | T2 delay 4:4 | 8 | PASS | PASS | PASS: closed 2.001 s after the body | 1.56 / 1.57 | 1.49 / 1.49 | 8 |
  | T3 hold 4:4 | 8 | PASS | PASS | PASS: closed 76.1 s after the body, at most 76.3 s | 1.68 / 1.72 | 1.94 / 1.96 | 8 |
  | ramp 4:4 | 8 | PASS | PASS | PASS | 3.14 / 3.15 | 2.98 / 3.10 | 8 |
  | ramp 8:8 | 16 | PASS | PASS | PASS | 1.90 / 1.91 | 1.65 / 3.21 | 16 |
  | T4 12:12, 3 rounds | 72 | PASS | PASS | PASS | 2.18 / 3.24 | 2.11 / 11.26 | 24 |
  | T6 24:8, 3 rounds | 96 | PASS | PASS | PASS | 3.59 / 5.94 | 2.19 / 10.96 | 32 |
  | T5 churn 16:16, 20 rounds | 640 | PASS | **FAIL: 626, 14 not reached** | PASS | 6.05 / 12.95 | 2.94 / 5.89 | 27 |

- **Every row that downloaded was verified at its own profile's address:** 842 of 856, with no cross-route, unknown-egress or duplicate row.
- **T6 passed 96 of 96 here.** Against Cloudflare, A had lost 18 of 72.
- **The churn lost 14 dials** (A 9, B 5); against Cloudflare it lost 8. See below.
- **Close behaviour,** from the close trace on both endpoints, joined to each download by its `local_port`:
  - **T3:** on each side, the 4 held downloads ended with `download-idle-timeout` exactly 60.0 s after `client-fin`, with no `target-fin-frame`. This is Step 46D.6A's 60 s half-close bound, now reproduced on purpose. The phase's other 4 streams on each side ended with `target-fin-frame` within about 0.3 s.
  - **T2:** the 4 downloads on each side got `target-fin-frame` 0.94–1.48 s after `client-fin` (the origin closes 2 s after the body). The origin inferred `client-close-notify` for all 8 rows (a diagnostic).
- **Teardown:**
  - both releases with `generation_retired: true`, labs and endpoints deleted at the first try;
  - 0 holds, no leftovers, the authority unchanged, the journal 45,374 → 48,723 bytes.
  - **Helper log:** healthy 93, soft 8, clock 8, `pin_confirmed` 0; no monitor or window fault and no authorization pause. 941 stream ends: 933 closed by both sides, 8 client gone.

#### Where the dial time goes

955 trace lines, none dropped: 290 before the churn, all `ok`, and 665 in it, 14 failed.

| Stage (ms) | before the churn: p50 / p90 / p99 / max | churn, ok: p50 / p90 / p99 / max |
|---|---|---|
| admit | 0.4 / 0.5 / 248 / 2247 | 0.4 / 1.1 / 2195 / 2361 |
| window_wait | 92 / 5340 / 8592 / 11289 | 144 / 8148 / 9006 / 9119 |
| spawn (verify: about 0) | 0.5 / 1.6 / 8.0 / 9.8 | 0.8 / 4.4 / 10.9 / 17.2 |
| exec | 6.3 / 30 / 64 / 103 | 7.1 / 37 / 63 / 87 |
| init | 0.2 / 0.3 / 0.8 / 5.9 | 0.2 / 0.3 / 1.0 / 9.2 |
| connect | 255 / 1083 / 1295 / 2307 | 254 / 2126 / 2326 / 2329 |
| handoff, exit, ack | each p99 under 37 | each p99 under 38 |

- **The dialer is quick.** From the binary check to the worker's connect it takes p99 about 0.1 s at 32 streams. The largest part is `exec` (`ip netns exec`, setpriv and the worker's start): p99 64 ms, max 103 ms.
- **The traffic window makes the wait.** A request waits for the keeper's next window: p90 5–8 s, up to 11.3 s. That accounts for the TLS-ready p95 of 11–13 s, as Step 34's windows predict. It is not changed here.
- **Every lost dial was the worker's connect at its 3 s limit:**
  - 14 of 14 `connect_result=timeout`, at 3002 ms;
  - the helper logged `managed proxy dial failed: DESTINATION_UNREACHABLE` and answered `RUNTIME_UNAVAILABLE`, as before;
  - none was refused or unreachable, none hit the helper's 4 s, and none was `LAB_BUSY`.
- **Lost SYNs.** The guest's kernel is 6.6 with `tcp_syn_linear_timeouts=4`, the same in a new network namespace. So a lost SYN is sent again 1 s, 2 s and 3 s after the first, not 1 s and then 3 s. The worker's 3 s allow two retries, and its timeout means three SYNs lost in a row. Each slow group sits at 1 s or 2 s plus the tunnel's round trip: A (about 270 ms) at 1.27 s and 2.3 s, B (about 78 ms) at 1.08 s and 2.1 s. Nothing fell between 1.5 and 1.9 s.

  | Connect time | All 955 connects | T5, A (CA) | T5, B (JP) |
  |---|---|---|---|
  | under 900 ms | 659 | 178 (p50 276 ms) | 221 (p50 78 ms) |
  | 900–1900 ms (one SYN again) | 184 | 87 | 70 |
  | 1900–2900 ms (two SYNs again) | 98 | 60 | 35 |
  | 3 s, timeout (three lost) | 14 | 9 | 5 |

  - **The loss rises with the load:**
    - ramp 8:8: 1 of 24 connects slow;
    - T4: 11 of 80;
    - T6: 18 of 110;
    - the churn: 266 of 665.
  - **Both tunnels lose heavily, A more:** in the churn, 156 of A's 334 connects (47%) and 110 of B's 331 (33%) were slow or failed.
  - **With more dials in flight, it gets worse (in the churn only):**
    - connects that started with 1–8 dials in flight: p50 252 ms (n 367);
    - with 9–16: p50 1082 ms (n 257);
    - with 17–32: p50 1093 ms (n 41).
    - So more than half of those lost their first SYN.
    - T6, at up to 32 in flight but rate-limited, showed no such rise.
  - **Losses come in runs, not one by one:** of the churn's first SYNs, 40% were lost; of those, 41% lost the second too, and 13% of those the third.
- **Where the SYNs are lost:**
  - **Origin's counters** (its own network namespace, booted before the run): 4 SYN-ACK retransmits in the whole run (`TcpExtTCPSynRetrans`), no listen overflow or drop, no SYN cookie. So the lost packets are SYNs that never reached the origin, not answers lost on the way back.
  - **The same churn with no tunnel**, 20 rounds of 32 TCP connects with a 3 s limit (`churn-probe.py` in the session's scratch directory):
    - from Windows: 640 of 640, all under 900 ms;
    - from the WSL guest's own namespace: 640 of 640, 6 at 900–1500 ms.
    - The origin's SYN-ACK retransmits stayed at 4.
  - **Ruled out:** the VPS's NAT, the origin, and the guest's own path out keep up with this connection rate, from one source address.
  - **Not ruled out:**
    - the lab's own path: its firewall, veth and WireGuard device. Its ruleset has no rate limit, but no drop counters were read before the teardown;
    - WireGuard's UDP on the way out;
    - the two free VPN servers, for example a limit on new connections per client, which would fit the dependence on the connection rate;
    - filtering at the VPS's provider for the VPN servers' addresses;
    - congestion from the downloads themselves, since the direct probe sent none alongside.
- **Next, without changing the policy** (each needs two new holds):
  - **Count SYNs on both sides:** on the lab's WireGuard device, from a packet socket opened in the namespace by a process that returns to the root namespace (never a process left in it), against the origin's received SYNs. That tells the lab's path from what lies beyond it.
  - the churn rate-limited, to tell the downloads' traffic from the connection rate;
  - fewer connections per round, which the in-flight dependence favours;
  - another VPN plan.
  - A strict 640 of 640 cannot be expected while three SYNs in a row can be lost within the worker's 3 s.

### Controlled destination validation (Step 46D.6B, 2026-12-02): built; capacity phases run against Cloudflare; T1–T3 run in Step 46D.6B.2

The real run needs a public origin of the user's own; everything else is built and tested. The aim is to reproduce Step 46D.6A's 60 s half-close on purpose, with an origin that holds after its response, and to check each download's egress at the destination, not only before and after the load.

- **`scripts/soak/controlled-origin/main.go`:** a TLS origin, standard library only.
  - `GET /{close|hold|delay}/{65536|262144}` over HTTP/1.1, with exactly one `X-EgressLab-Benchmark-Token` (64 hex) and one `X-EgressLab-Benchmark-ID` (32 hex). Anything else is closed without an answer and charged nothing.
  - After the body:
    - `close` closes at once;
    - `delay` reads the client's end and closes 2 s after the body;
    - `hold` reads the client's end (10 s at most), then stays silent 75 s.
  - **Why `delay` reads first:** an unread TLS close_notify would turn its close into a reset.
  - **How the client's end is named**, by counting the raw bytes under TLS (both read as `io.EOF` through `tls.Conn`). This is inference, not proof (see the verifier below):
    - `client-close-notify`: a TLS close_notify;
    - `client-fin`: a bare FIN;
    - `client-end-timeout`;
    - `client-read-error`;
    - `client-extra-data`.
  - **Connection pools:**
    - **64 pending:** connections still in their handshake or request, each with a 10 s deadline.
    - **64 served:** requests at once, taken only after the token is checked. Unauthenticated connections cannot take a served request's place.
    - **What is logged:**
      - a connection dropped because the pending pool is full: `refused-pending`, with its peer tag;
      - an authenticated request refused for capacity or budget: `refused-capacity` or `refused-budget`, with its ID and tag.
  - **Budget:** 256 MiB of bodies per start, charged only after every check passed and never given back. One shared payload per size.
  - **Robustness:**
    - an `Accept` error other than a closed listener is retried, so it does not end the holds in progress;
    - stdout should go to a file, since a broken pipe would stop the origin.
  - **Events:** one JSON line per event on stdout, with the request ID, the mode and `peer_tag`, an HMAC-SHA256 of the peer's address under the token. The address itself is never written.
  - **Build and test**, alone and outside any module, which CI does not cover; Go 1.21 to build, 1.25 for the tests:
    - `go build -o /tmp/egresslab-controlled-origin scripts/soak/controlled-origin/main.go`;
    - `go test scripts/soak/controlled-origin/main.go scripts/soak/controlled-origin/main_test.go`.
- **`dual-tunnel-load.py`:**
  - **Runtime:** `--wsl-distro` beside `--lima-instance`; only one of them, Lima `egresslab` by default, and an empty name is refused.
  - **`--controlled`:**
    - **Token:** taken from `EGRESSLAB_BENCH_TOKEN`, which is removed from the process's environment at start, so no child inherits it. curl gets it in the config on stdin, never in its arguments; neither the token nor `SSLKEYLOGFILE` reaches curl's environment.
    - **Origin:** `EGRESSLAB_BENCH_ORIGIN` must be `https://host[:port]` only.
    - **URL:** must be `{origin}/{mode}/{--bytes}`, with `--bytes` 65536 or 262144, all checked before anything is created.
    - curl is forced to `--http1.1`.
    - **Rows and summary:** each row gets its own `request_id`. The summary gets `controlled_mode` and `expected_peer_tags`, each profile's reserved address tagged as the origin tags it.
    - **Kept out of the outputs:** the CSV, the summary and the output hold neither the token, the URL nor an address.
  - **Not stored with the results:** the token. Anyone holding it could reverse a peer tag by trying addresses.
- **`verify-controlled-origin.py RUN_DIRECTORY ORIGIN_LOG`:** the guide's version was cut off; this one classifies each row.
  - **The classes:**
    - `verified`: accepted once, with its own profile's tag;
    - `cross-route`: the other profile's tag;
    - `unknown-egress`: neither tag;
    - `duplicate`: accepted more than once;
    - `wrong-mode`: its own tag under another mode;
    - `origin-refused`: refused after the token check, which voids the run;
    - `missing-evidence`: never logged, although the row downloaded, has an HTTP status or finished its TLS handshake;
    - `not-reached`: failed with no status and no handshake, a dial failure for one, which is not an egress fault.
  - **Three verdicts** (after the review of 2026-12-02; the earlier version passed with 1 row verified and 639 not reached):
    - `isolation_pass`: no row in a fault class, and a verified row for each profile;
    - `workload_pass`: every row downloaded in full with verified egress;
    - `lifecycle_pass`: every verified row has the origin's accept, then close-start and close-return. Every completed row also has its mode's whole sequence and timing on the origin's clock:
      - `close`: the close within 1 s of `body-sent`;
      - `delay`: a client end, then the close 2 s after `body-sent` (−0.1 s, +1 s);
      - `hold`: a client end within 11 s, `hold-start`, 75 s to `hold-end` (−0.1 s, +1 s), then the close.
      - At least one completed row is needed. A verified row with no `close-start` yet is reported as `open`: verify a hold run only after its holds have ended.
    - The step is complete only when all three pass.
  - **Exit code:** follows `--require` (all three by default). A capacity run, where dial failures are expected, can use `--require isolation,lifecycle`; its PASS line then names the failing verdict and says the step is not complete.
  - **Log handling:**
    - origin requests of other runs in the same log are only counted;
    - so are `refused-pending` connections carrying one of the run's tags, reported as a warning;
    - a cut last line is skipped, and a bad line before it fails;
    - a BOM is accepted.
  - **Timestamps:** Go's 9-digit form is parsed by hand, since Python 3.9 and 3.10 cannot read it with `fromisoformat`. Ubuntu 22.04 (the WSL distribution) has 3.10, and macOS's own `python3` 3.9.
  - **Output:** `origin-verification.json`, with the verdicts, every lifecycle fault, the origin-side time from body to close by mode (on the origin's clock only), and `client_end_inferred_at_origin`.
  - **Client end, a diagnostic only:** `client-close-notify` versus `client-fin` is inferred from whether raw bytes arrived during the origin's last read. TLS may already have read a close_notify along with the request, and another record may come before a bare FIN. It never proves how the client closed.
- **Tests:**
  - **Go (origin):**
    - every refusal before the token check, including an oversized request and the request deadline;
    - the capacity and budget refusals, logged and uncharged;
    - the pending place and the served slot each given back once;
    - each mode's event order, with the delay and the hold;
    - over TLS: a close_notify and a bare FIN told apart, and a delayed close after a close_notify that ends cleanly, not with a reset;
    - the client-end timeout;
    - the budget, also under 8192 concurrent reservations;
    - the peer-tag vector.
  - **Not covered by a test:** the pools' wiring in `main()`, which are covered only by reading.
  - **Python:**
    - the route and origin checks;
    - the token: only on stdin, gone from the environment, absent from every output;
    - per-row request IDs, the expected tags, and the WSL and Lima options;
    - every verifier class, nanosecond timestamps, the cut, corrupt and BOM logs, and the warnings.
  - **Shared vector:** both languages check the same peer-tag vector, so their HMACs agree.
  - **Results:**
    - Windows: 121 soak tests, 9 skipped; the origin's Go tests.
    - WSL (Python 3.10.12): 121 soak tests, and the origin's tests under `-race` ×5.
- **Mutations: 37 of 37 caught:** 12 in the load script, 10 in the verifier, 14 in the origin, plus one more in the load script whose pattern needed a fix before it ran. (A first set of 24, before the review, was also all caught.)
- **Review** (a separate agent; Codex's configured model is not available to the account). Found by running:
  - **The `delay` reset:** `delay` ended with a reset after the client's close_notify (confirmed on Windows loopback), so T2 would have tested the reset path.
  - **Bare FIN:** it was logged as the same event as a close_notify. The earlier claim that both Windows curls send close_notify rested on that event.
  - **Python below 3.11:** dropped the close timings without an error.
  - **`not-reached`:** hid the origin's own refusals, and a run with no verified row passed.
  - **Unauthenticated slots:** connections could take every slot.
  - **`log.Fatal`:** any `Accept` error stopped the origin.
  - **Nits:** the classes' order, an empty runtime name, an origin with a path, a BOM, `SSLKEYLOGFILE`, and one payload per request.
  - All are fixed above.
  - It found no path that classes a wrong-egress download as verified, and no token leak.
- **Checked locally on Windows,** with a throwaway self-signed certificate passed to curl with `--cacert` (the scripts never do that):
  - the config on stdin with CRLF line ends, as Python writes it on Windows, carries both headers;
  - a wrong token gets no answer (curl exit 52);
  - each mode's events come in order.
  - **Close_notify, measured from the raw bytes:** both Windows curls send a TLS close_notify, Git's (OpenSSL) and System32's (Schannel 8.22), in `hold` and in `delay`.
  - **Which curl runs:** the script takes whichever is first on `PATH`, Git's when started from Git Bash and System32's from PowerShell.
- **Before the real run:**
  - **Origin:** the hostname or public IPv4 and port, a valid certificate, who deploys and runs it, and how the token reaches both sides unprinted. No reverse proxy or CDN in front, since the origin must see the egress address.
  - **Ports:** any TCP port but 0, 53 and 853 may be dialed (`ValidLabProxyDestination` and the helper's `ValidProxyDestination`), so 8443 works.
  - **Approval:** a new OK for two holds, with the Mac's helper stopped, since the same keys serve both.
  - **Build:** the runtime and controller rebuilt from one commit with Step 46D.6A's renamed trace events, and reinstalled.
  - **Endpoints:** serve with `EGRESSLAB_TRACE_CLOSE=1` and keep their stderr. T2 and T3 are judged from the trace and the origin log, since curl ends at the end of the body in every mode:
    - in `hold`, expect `download-idle-timeout` about 60 s after `client-fin`, and no `target-fin-frame`;
    - in `delay`, `target-fin-frame` about 2 s after the body, with `client-close-notify` at the origin.
    - helperctl turns any end of its helper socket into a FIN frame, so `target-fin-frame` alone does not prove a clean close; the origin's events do.
  - **Three clocks** (origin, Windows, guest): correlate by `request_id` and `local_port`, never by subtracting across clocks.
  - **Windows concurrency:** WSL2 runs one `wsl.exe` per stream and has not run more than eight before. On Windows, T4–T6 test that path as much as the destination: ramp up (4:4, 8:8) first, or run them on the Mac, and say which.
  - **Draining:** provision once for the whole matrix, and wait at least 90 s after the hold test: up to 10 s of end read plus 75 s of hold, and the origin's served slots until then.

#### Capacity phases against a public server, on Windows and WSL2 (2026-12-02)

With no origin of our own yet, the user chose to run the capacity part first against Cloudflare's speed test, as in the macOS runs. It used the same parameters, so the two can be compared. There was no `--controlled` mode, so no egress check per request and no close test.

- **Setup:**
  - runtime and controller from `708436e` (helper `058adbff`), installed with the `91a958b` set backed up;
  - the helper at `-experimental-tunnel-slots 2`;
  - profiles A (CA-FREE-29) and B (JP-FREE-20), as in the dual-tunnel run;
  - fresh endpoints on 1080 and 1081, serving with `EGRESSLAB_TRACE_CLOSE=1` and without `-recover`;
  - `dual-tunnel-load.py --wsl-distro Ubuntu-22.04`, with Windows' own curl (Schannel).
- **Layouts:** 262144 bytes at 32 KiB/s each, a 1 s gap and 65 s between phases. The churn: 65536 bytes, unlimited, 20 rounds, 1 s gap.

  | Layout (A:B) | Rounds | OK | A TLS ready p50/p95 (s) | B TLS ready p50/p95 (s) | A total p50/p95 (s) | B total p50/p95 (s) | Peak established | Mbps per round |
  |---|---|---|---|---|---|---|---|---|
  | 4:4 | 1 | 8/8 | 11.96 / 11.97 | 1.23 / 1.28 | 20.23 / 20.30 | 9.32 / 9.35 | 4 | 0.83 |
  | 8:8 | 1 | 16/16 | 1.57 / 1.72 | 1.10 / 2.23 | 9.96 / 10.01 | 9.19 / 10.27 | 16 | 3.25 |
  | 12:12 (T4) | 3 | 72/72 | 2.95 / 6.80 | 1.57 / 9.06 | 11.22 / 15.06 | 9.65 / 17.13 | 24 | 4.35, 2.92, 3.27 |
  | 24:8 (T6) | 3 | **78/96** | 10.95 / 13.68 | 1.87 / 10.79 | 19.21 / 22.29 | 9.94 / 18.86 | 32 | 4.93, 2.23, 2.01 |
  | churn 16:16 (T5) | 20 | **632/640** | 3.94 / 13.49 | 2.58 / 10.55 | 5.09 / 14.85 | 2.95 / 10.95 | 31 | — |

- **WSL2 concurrency:** 16 and then 32 streams at once worked. That is past the eight seen before, and each stream has its own `wsl.exe`.
- **24:8 failed as on macOS (85 of 96 there):**
  - all 18 failures were A's, 9 in round 2 and 9 in round 3; round 1 had all 32;
  - each was curl exit 97, with no HTTP status and no TLS handshake, after 13–14 s;
  - endpoint A logged `RUNTIME_UNAVAILABLE: helper refused the proxy stream` 18 times, the helper's dial not finishing in time.
  - **Platform:** the same pattern on Lima and on WSL2, with different machines and runtimes, points away from the runtime platform. What remains is the dialer, the VPN's path, or a limit at the destination per address.
- **The churn reached 632 of 640:**
  - 8 failures, 5 of A's and 3 of B's, spread over 6 rounds;
  - every one was the same dial failure (curl 97, `RUNTIME_UNAVAILABLE`);
  - none was `LAB_BUSY`, and no stream was held 60 s in this run.
  - On macOS, 638 lost 2 to `LAB_BUSY` behind held streams; here the losses are dials.
- **Half-close holds still happen with Cloudflare:** the trace shows `download-idle-timeout` 9 times across the layout phases, 6 on A and 3 on B, each without a `target-fin-frame`, as in Step 46D.6A.
- **Two provisions:**
  - The first run stopped after 24:8. This was the orchestrator's fault, not the product's: Windows PowerShell wrapped the script's `FAIL` line, which goes to stderr, so a check of the last two lines missed "did not complete" and took it for a stop.
  - The churn then ran alone on a second provision.
  - Both teardowns were clean:
    - releases with `generation_retired: true`, labs deleted on the first attempt;
    - 0 holds, no leftovers;
    - the authority unchanged, and the journal 38,676 → 42,026 → 45,374 bytes.
  - The helper logged no fault.
- **Against the guide's decision table:**
  - **close at 640 of 640:** not reached (632), and the losses are dials, not held streams.
  - **24:8 still loses dials:** yes, so the dialer, the VPN and the network timing come next.
  - **T1–T3, and the per-request egress check:** still need the controlled origin.

### Tests on Windows and WSL2 at `91a958b` (2026-12-02)

The automated suites on the Windows host and its WSL2 guest at the merge of Step 46D.6A, then the first real dual-tunnel run on Windows (Step 45B.2's procedure), with the user's approval.

- **Windows, automated:**
  - Go: `go test ./...` and `go vet` for both modules passed (also `GOOS=linux` vet for the controller).
  - Python soak tests: 7 of 96 failed at first, all in `test_resource_benchmark.py`:
    - six `CollectorTest` cases build a fake `/proc` with `os.symlink`, which Windows refuses without a privilege (WinError 1314), or patch `os.geteuid`, which Windows lacks;
    - `test_writes_samples_and_summary` checked the run directory's POSIX mode 0700, which Windows does not have.
  - **Fixed in the tests only.** `CollectorTest` is skipped where `os.name` is not POSIX: its collector runs in the Linux guest. The mode is checked on POSIX only. Now 96 run, 9 skipped on Windows; 96 run, none skipped, in WSL.
- **WSL2 (`-race`, as `awwh9`):**
  - The controller passed.
  - network-agent failed once: `TestMultiProxyGlobalStreamLimit` refused a stream with `AUTHORIZATION_DENIED`.
    - The guest's journal has a clock change at 19:15:24.005, the second of the refusal.
    - Clock steps recorded during the real run below went both ways, 3 back (−1.2 to −1.3 s) and 8 forward (+1.3 to +1.9 s) in 4 minutes. A step back pauses the helper's verifier ("helper clock behind the latest time seen"), and that refuses every capability, a stream's included.
  - **Fixed in the tests:**
    - `helperauth.NewVerifierWithClock` (the helper still uses `NewVerifier`);
    - `helperipc`'s four test verifiers now read wall time off the monotonic clock (`testVerifier`), as the agent's concurrent probe fixture already did;
    - with it, `-race` passed: `helperauth` and `helperipc` ×3, and `TestMultiProxyGlobalStreamLimit` with the identity and authorization tests ×30;
    - `TestNewVerifierWithClock` checks that the given clock decides, and that a nil clock is refused.
  - Test mints still read the real clock, so a forward step of more than `MaxIssueSkew` (4 s) between a mint and its check could still refuse.
- **Real dual-tunnel run** (`dual-run.ps1` in the session's scratch directory; output in `%LOCALAPPDATA%\EgressLab\soak\dual-20261202-1953-91a958b`):
  - **Install:** the runtime at `91a958b` (helper `721fba4b`) was installed in WSL with the helper stopped. The earlier set (helper `8874ad82`) is kept in `/root/egresslab-bin-backup-8874ad82`.
  - **Configs:** the user's two keys, `wg-CA-FREE-29.conf` and `wg-JP-FREE-20.conf`, each piped straight into `import.conf` and staged, both `vpn_lab_compatible: true`. The user confirmed the Mac's helper was stopped first, since the same keys had served the Lima runs.
    - Profile A, `profile_156714f52695b619` (CA-FREE-29), was staged again: its earlier key had been deleted.
    - Profile B, `profile_0a460f619242a0dd` ("WireGuard JP-FREE-20"), was created through the controller API, with two endpoints on 1080 and 1081.
  - **Helper:** started with `-experimental-tunnel-slots 2`, and logged "maximum 2 tunnels".
  - **Provisioning:** A, then B: create, connect, probe, reserve. Each first probe answered `EVIDENCE_UNAVAILABLE`, and the second, about 8 s later, passed. No `LAB_BUSY`, uncertainty or collision.
  - **During the run:** two lab namespaces, two `egresslab` tables, and both labs `tunnel_configured`.
  - **Smoke** (`dual-wsl-smoke.ps1 -Rounds 20`, endpoints without `-recover`): `PASS: dual-tunnel public IP validation`.
    - A matched 20 of 20 and B 20 of 20, the requests overlapped, and both holds stayed unchanged.
    - Median 2.4 s (A) and 1.2 s (B); at most 10.9 s and 7.5 s; 9 and 6 requests over 5 s.
    - The helper log has 17 monitor lines, and no fault or busy line.
  - **Teardown:**
    - both releases answered `generation_retired: true`;
    - both labs were deleted on the first attempt;
    - both endpoints were deleted, and the helper was stopped;
    - 0 holds; no namespace, table, `import.conf` or `/dev/shm` entry; precheck clean.
    - The authority was unchanged, and the journal grew from 35,326 to 38,676 bytes.
    - Profile B and both stages remain.
  - **Fixed from the run:** `dual-wsl-smoke.ps1` wrote `Receive-Job`'s `PSComputerName`, `RunspaceId` and `PSShowComputerName` into every CSV row; it now selects its own columns.
  - It was the first execution of `dual-wsl-smoke.ps1`. Its parse had been checked first, against no hold ("Expected exactly one reservation… found 0").

### Stream close diagnostics (Step 46D.6A, 2026-12-02)

**Result:**
- **Confirmed for the 2 traced streams:** the endpoint's half-close bound held them after their download. Step 46D.4's 7 fit the same timing (64–69 s) but were not traced.
  - curl closed its side. The endpoint forwarded the FIN at once. The destination then sent nothing for 60 s, so `downloadIdleAfterFin` closed the stream.
  - During that minute the stream kept its helper capacity, and the 32-stream churn got `LAB_BUSY`.
- **Not determined:** why the destination stayed silent. The forwarded FIN returning (`target-closewrite-return`) is local to the endpoint; it does not show that the FIN reached the destination.
- **Not changed:** the timeout, `LAB_BUSY` retries and the capacity, as the user decided.

**Code:**
- **Close trace** (`services/controller/internal/socks5/server.go`), off unless `EGRESSLAB_TRACE_CLOSE=1`:
  - each relay writes `close_trace pid=… port=… at=… elapsed=… event=…` to the endpoint's stderr;
  - `port` is the client's own port;
  - there is no address, credential or traffic;
  - with the variable unset (or any value but `1`), nothing is written.
  - **Events:**
    - `relay-start` and `relay-return`;
    - `client-fin`, then `download-idle-timer-armed`, `target-closewrite-start` and `target-closewrite-return` (or `-error`);
    - `target-fin-frame` (the helper's FIN frame), `target-read-eof` and `client-closewrite-return`; until the review below these two were one event, `destination-fin`;
    - `download-idle-timeout`, `target-close-start` and `target-close-return`;
    - added beyond the guide: `target-done` (named `runtime-stream-ended` until the review below).
  - Events after `relay-return` are side effects of the close. So is a `target-read-eof` right after `target-close-start`, which is the closed stream's end of file, not the destination's FIN.
- **Changed after the review of this step (2026-12-02), all confirmed in the code:**
  - **`destination-fin` → `target-read-eof`.** `ProxyStream.Read` returns `io.EOF` for the helper's FIN frame, but also for a closed or broken pipe (this side's own `Close` included), a cut data frame and a bad frame.
    - `ProxyStream.ReadEndedByFin` now tells the FIN frame apart.
    - The relay writes `target-fin-frame` just before `target-read-eof` when it was one.
  - **`runtime-stream-ended` → `target-done`.** `ProxyStream.Close` closes `Done()` itself, so the event also follows this side's own close (an idle timeout, say). It is not proof that the helper ended the stream or returned its capacity.
  - **Lock:** `download-idle-timer-armed` is written after `idleMu` is released, so a blocked stderr cannot hold the timer's cleanup.
  - **Trace writes are still synchronous.** Keep tracing for diagnosis, not routine use.
  - **Tests:**
    - `TestCloseTraceFinFrame`, and the renamed events in the other trace tests;
    - `ReadEndedByFin` true after the FIN frame and false after END in the transport tests.
  - **Mutations: 5 of 5 caught** (the FIN-frame trace removed or inverted, the flag never set or always true, the old event name). The lock move has no test, since only timing would show it.
  - `close_trace_test.go` checks each path's order: a silent destination, a destination that finishes, a blocked FIN, and an end in the runtime. It also checks that nothing is written when tracing is off, and that the pid and port are right with no address in the output.
- **`dual-tunnel-load.py`:**
  - **New per-row fields:** `local_port` (matches the trace's `port`), `http_version`, and `started_utc`/`ended_utc` (matched against the trace's `at`). Neither the port nor the version changes a row's result.
  - **Size limit:** curl gets `--max-filesize` with the expected size.
  - **Budget:** the planned total (rounds × clients × bytes) must fit `--budget-mib` (default 64; the churn plans 40 MiB). It is checked before anything is created.
  - **`--connection-close`** (diagnostic only): `--http1.1` and `Connection: close`, recorded in the summary.
  - The earlier guide had neither the size limit nor the budget, so their design is ours.
- **Checks:**
  - **Go:** gofmt, vet for macOS, Linux and Windows, and `go test -race ./...` on macOS passed. The socks5 tests also passed with `-race -count=3` in Lima.
  - **Python:** 96 soak tests passed.
  - **Mutation:** 29 mutations of the new code (16 Python, 13 Go) each failed a test; the earlier 38 still do.

**Real run (macOS with Lima, P3 and P4, helper `2404f88`, endpoints with tracing):**
- **Churn:** 16:16, 64 KiB from `speed.cloudflare.com`, unlimited, 20 rounds, 1 s gap, as in Step 46D.4.
- **Smoke:** one round 1:1. Both rows' `local_port` matched a relay in the trace.

| Run | OK | Held 60 s | `LAB_BUSY` | Dial failed |
|---|---|---|---|---|
| Default, first try (rounds 1–16) | 509 of 512 | 0 | 0 | 3 |
| Default | 638 of 640 | 2 | 2 | 0 |
| `Connection: close` | 637 of 640 | 0 | 0 | 3 |

- **The first try was cut short:** the Mac went into idle sleep at 18:06:20 for 16.5 minutes and froze the VM. On waking, the monitor's health had expired, so the helper faulted both labs. Round 17 got `AUTHORIZATION_DENIED` and the script stopped on "Lab ownership mismatch".
  - Its 16 rounds before the sleep are kept above.
  - The labs were torn down and prepared again. The next runs kept the Mac awake with `caffeinate -s -i`.
  - A long real run must keep the Mac awake.
- **Default mode, the two held streams:** both on A, from rounds 3 and 13. Each had all its bytes when curl ended. The trace then shows:
  - `client-fin` at curl's end;
  - `target-closewrite-return` 28 µs later;
  - 60.0 s with nothing from the destination;
  - `download-idle-timeout`, and the stream closed.
  - The helper logged both as "client gone" after 1m4s and 1m5s, the same as the 64–69 s seen in Step 46D.4.
  - The two `LAB_BUSY` came in rounds 6 and 14, each while one of these streams was held.
- **Every other relay in default mode:** the destination's FIN came a median 0.16–0.2 s after the client's, and at most 0.35 s.
- **`Connection: close`:** the destination finished first in 624 of 645 relays, so it no longer waited on the client's FIN. No stream was held and none was refused.
  - That zero alone does not separate the modes: the first default try had none in 509 either.
  - Every run used HTTP/1.1, so the header was the only difference between the modes.
- **Dial failures (`DESTINATION_UNREACHABLE` at the 4 s dial timeout):** 3 in the first default try, none in the second, 3 with `Connection: close`; unrelated to held streams.
  - No run reached 640: the second default run lost its 2 to `LAB_BUSY`, the close run its 3 to dials.
- **Teardown:** both releases retired their generations, both labs were deleted on the first attempt, 0 holds, and the helper was stopped. No namespace, `egresslab` table, `/dev/shm` entry or `import.conf` was left; the stages remain.
- **Not done yet:** the guide's 12:12 and 16:16 against a download server of the user's own, then 24:8 again. That needs a URL from the user.

### Resource and performance validation (Steps 46D.2–46D.5, 2026-12-02): not passed

The four steps were implemented together, with no production change and no extra VPN.

**Not passed:**
- The churn got 626 of 640, short of the strict 640.
- Layout 24:8 lost 11 of 96: their dials did not finish in time. A limit at the destination per address is a hypothesis, not shown.

Everything else passed: layouts up to 16:16, the fake 4- and 8-tunnel churn, and the phase comparison.

- **`scripts/soak/dual-tunnel-load.py` (46D.2, 46D.3):** concurrent HTTPS downloads through two prepared tunnels' endpoints.
  - **Flags:**
    - `--layout A:B`: clients per round. Each profile takes 1–24 and both together at most 32, the helper's two-slot shares, so 25:1 and 16:17 are refused.
    - `--bytes`, `--rate-kib` (0 = unlimited), `--rounds`, `--gap`, `--timeout`.
  - **Each client** is one curl process with its own HTTPS connection, and gets the proxy credentials on stdin. Its result is `ok`, `incomplete` (200 but the wrong size), `unexpected-transport` (not the endpoint's own listener) or `failed`.
  - **Timings:**
    - `connect_s` is only the TCP connection to the local listener.
    - `tls_ready_s` also covers SOCKS, the helper's admission and dial, and TLS.
    - Also recorded: TTFB and total.
  - **Per round:** the peak in flight, the peak established (from TLS ready to the end), and the aggregate throughput.
  - **Checks:**
    - before and after: the egress of both profiles against the address echo services, a few requests only;
    - after every round and at the end: the reservations and ownership;
    - at the end: the credentials.
  - **Output:** `requests.csv` and `summary.json`, with no credentials, URL or address. The summary is written even when a round fails.
- **`resource-snapshot-linux.py`** adds the boot ID.
- **`resource-benchmark.py`:**
  - it requires exactly one helper, with the same boot, PID and start time, and namespaces and underlay tables equal to the number of endpoints, in every sample;
  - `--stop-file` ends the sampling;
  - the summary adds `actual_duration`, `stopped_by` and `session_identity`.
- **`scripts/soak/compare-resource-phases.py` (46D.4):**
  - **Fails** unless the idle, active and drain phases came from the same session, or if a proxy worker is in the drain's last six samples.
  - **Investigate:** descriptors or threads above the idle tail are listed for investigation, not failed. Memory is reported but not judged.
- **Go (46D.5):**
  - `proxy_capacity_bench_test.go`: `BenchmarkProxyCapacityScalable` for 1/2/4/8 slots;
  - `multi_tunnel_bench_linux_test.go`: `TestScalableProxyChurn`. For 4 and 8 fake tunnels, it runs 10 rounds of 32 streams with 64 KiB echoed each, while the egress monitor runs. After every round, the capacity must be 0, every plane drained, and authorization still allowed.
- **Checks:**
  - **Python:** the guide's `python3 -m unittest discover -s scripts/soak -p 'test_*.py'`, 92 tests, passed on macOS.
    - Covered: `parse_layout` (25:1 and 16:17 refused), `parse_download` (wrong transport, missing bytes), `percentile`, a helper restarted between two samples, and a changed identity between the three phases.
    - 38 mutations of the new and changed scripts, each failed a test; Step 46D.1's 33 still do.
  - **Go on macOS:** gofmt and vet for Linux, macOS and Windows; `go test -race ./...` passed.
  - **Go in Lima:**
    - `TestScalableProxyChurn` with `-race -count=10` passed;
    - `-count=5 -v`: 320 streams per configuration in about 0.35 s. Opening 32 took a median of 5–6 ms (at most 30 ms), echoing about 2 ms, and draining about 22 ms;
    - `BenchmarkProxyCapacityScalable`: 168–189 ns/op (one run 249) and 64 B/op (2 allocations) for every slot count, 0% refused. With 2 CPUs and 8× parallelism there are only 16 goroutines, which never exceed a share; on the Mac (8 CPUs) 2–35% were refused.
    - **CPU profiles of the churn** (`-count=5`, then `-count=10`):
      - Ed25519 verification: 31% and 23% of the samples. In the second profile, `Check` took 13.5% and the consumption 14.1%, each including its other checks.
      - The intent's regexp validation: 13–16%.
      - The relay (`io.Copy`): 8–11%.
      - The profiles share out the whole test, including the fixture's own signing (about 7%), so they give no time per verification.
- **Real run (macOS with Lima):**
  - **Setup:**
    - build `2404f88`, with the helper at `-experimental-tunnel-slots 2`;
    - P3 (CA-FREE-29) and P4 (JP-FREE-20), both endpoints without `-recover`.
  - **Download URL:** `https://speed.cloudflare.com/__down?bytes=262144` and `?bytes=65536`. This was the user's choice: Cloudflare's public speed test, not a server of their own.
  - **Preflight:** one 1:1 round, which passed. So one stream per tunnel went through before the idle phase; the untouched idle baseline is Step 46D.1's.
  - **Phases, in one session:**
    - idle 300 s;
    - active 960 s, ended by the stop file;
    - drain 300 s.
    - The helper and both endpoints were never restarted, the topology never changed, and the helper logged no fault.

    | Layout (A:B) | OK | A TLS ready p50/p95 (s) | B TLS ready p50/p95 (s) | A total p50/p95 (s) | B total p50/p95 (s) | Peak established | Mbps per round |
    |---|---|---|---|---|---|---|---|
    | 1:1 | 6/6 | 2.42 / 10.23 | 0.50 / 1.12 | 7.75 / 12.00 | 7.77 / 7.77 | 2 | 0.54, 0.35, 0.54 |
    | 4:4 | 24/24 | 1.28 / 9.54 | 0.68 / 0.76 | 7.72 / 12.01 | 7.64 / 7.80 | 8 | 2.15, 1.39, 2.09 |
    | 8:8 | 48/48 | 8.32 / 11.03 | 0.88 / 8.76 | 9.73 / 12.53 | 7.73 / 9.27 | 8 | 2.62, 3.59, 2.93 |
    | 12:12 | 72/72 | 3.02 / 13.17 | 1.11 / 4.87 | 7.70 / 14.68 | 7.64 / 7.76 | 24 | 3.23, 6.25, 6.43 |
    | 16:16 | 96/96 | 2.10 / 2.76 | 8.80 / 10.32 | 7.63 / 7.91 | 9.33 / 10.81 | 32 | 6.11, 8.25, 5.84 |
    | 24:8 | 85/96 | 4.66 / 10.12 | 1.42 / 2.26 | 7.66 / 11.60 | 7.66 / 7.84 | 32 | 6.79, 8.32, 3.50 |
    | churn 16:16 | 626/640 | 3.79 / 11.55 | 2.39 / 10.18 | 5.36 / 14.48 | 2.78 / 10.55 | 20 | 0.79–2.88 |

  - **Layouts:** 256 KiB each at 32 KiB/s, 3 rounds. **Churn:** 64 KiB unlimited, 20 rounds, 1 s apart.
  - **Egress and transport:** before and after every run, both profiles' egress matched. No download used another listener, and the reservations and ownership were unchanged after every round.
  - **24:8 failed:** 11 of A's 72 downloads failed, 6 and then 5 of 24 in two rounds. The helper's dial got `DESTINATION_UNREACHABLE` at the worker's 4 s timeout; the endpoint answered `RUNTIME_UNAVAILABLE`. This matches 2026-11-30's finding. `DESTINATION_UNREACHABLE` shows only that the dial did not finish within its time. A limit at Cloudflare on about 24 connections at once from one address is a hypothesis, not shown.
    - The guide runs the churn only if every layout passes. The user decided to run it anyway.
  - **Churn: 626 of 640, so no strict pass.**
    - 12 streams were refused with `LAB_BUSY` at admission (8 on A, 4 on B).
    - 2 failed their dial (`DESTINATION_UNREACHABLE`).
    - **Streams left open:** 7 of the completed streams did not end when their download did. They had all their bytes, and the helper ended them 64–69 s later as "client gone".
      - Every round with a refusal (2, 4, 11–14, 20) was while such streams were still open.
      - Each round asks for the full 32, so one stream left over can make a new one too many.
      - Why their close took about a minute is not determined; see NEXT_MILESTONES.
  - **Helper's log against the clients:**
    - **Layouts:** 331 streams of at least 256 KiB ended, the same as the 331 downloads that succeeded.
    - **Churn:** 619 streams ended "closed by both sides" with at least 64 KiB, plus the 7 above, for 626, the same as the downloads that succeeded.
  - **Resources (from `compare-resource-phases.py`, which passed):**

    | Component | Idle tail | Active peak | Drain tail |
    |---|---|---|---|
    | Helper | 11.7 MiB, 8 fds, 9 threads | 13.0 MiB, 200 fds, 11 threads | 12.2 MiB, 8 fds, 11 threads |
    | Endpoint A | 7.9 MiB, 7 fds, 13 threads | 23.2 MiB, 79 fds, 36 threads | 12.4 MiB, 7 fds, 36 threads |
    | Endpoint B | 7.7 MiB, 7 fds, 13 threads | 21.7 MiB, 83 fds, 29 threads | 7.2 MiB, 7 fds, 29 threads |

    - CPU while active: helper mean 1.9% (maximum 6.1%), endpoints about 1.1–1.3% (maximum 6.4%).
    - Proxy workers: up to 16 at once while active, none in the drain. Each stream also had its own `egresslab-helperctl` in the runtime (558 seen).
    - **Investigate:** the threads stayed at their peak. Go keeps the OS threads it has created; watch whether the count grows across repeated runs.
  - **Limits of the numbers:**
    - a 10 s sample misses most churn rounds;
    - 8:8 peaked at 8 established, so its 16 streams were never all established at once;
    - the Mac side covers only the two endpoint processes, not the per-stream `limactl` and ssh processes;
    - "no proxy worker at the end of the drain" holds trivially, because the worker exits once it has dialed. The helper's descriptors returning to 8 is the drain's real measure.
  - **Teardown:**
    - endpoints stopped;
    - both releases returned `generation_retired: true`;
    - both labs deleted on the first attempt;
    - 0 holds, then the helper was stopped.
    - No namespace, `egresslab` table, `/dev/shm` entry or `import.conf` was left. P3's and P4's stages remain in the vault.
- **Acceptance:**

  | Criterion | Result |
  |---|---|
  | Two reservations unchanged | yes, after every round |
  | Every requested layout measured | all 6 measured; 5 passed, **24:8 failed** (85 of 96) |
  | No address mismatch | yes |
  | No wrong listener | yes |
  | Churn 640 of 640 (strict) | **no, 626** |
  | No proxy worker at the end of the drain | yes (trivially, see above) |
  | Fake 4 and 8 tunnels: 320 streams, capacity back to 0 | yes, 10 runs with `-race` and 5 without |
  | Runtime restarts | 0 |
  | CPU and memory baseline under load | recorded |
  | Descriptor leak | none: back to idle; threads to watch |

### Resource benchmarking harness (Step 46D.1, 2026-12-02)

Two scripts measure resource use apart from creating and managing tunnels. They add no dependency, open no VPN connection and change no capacity. Latency and throughput are Step 46D.2.

- **`scripts/soak/resource-snapshot-linux.py`** prints one JSON snapshot, run as root inside the runtime (`sudo python3 -I -`).
  - **Processes:** each one whose `/proc/<pid>/exe` is one of EgressLab's binaries (helper, helperctl, proxy-dial, probe, agent), also when the binary was replaced (` (deleted)`). For each:
    - CPU time and start time from `stat`, read after the last `)`, because the name may contain any character;
    - resident memory, threads, and the count of open descriptors.
  - **Counts:** `egresslab-lab-*` entries in `/run/netns`, and `inet egresslab_ul_*` tables in the root namespace's `nft list tables`.
  - **Clock:** the runtime's monotonic clock.
  - **What it does not read:** command lines, environment or keys. It enters no namespace, prints no name or address, and refuses to run unless root. A process that ends while being read is skipped; a permission error is not.
- **`scripts/soak/resource-benchmark.py`** (macOS with Lima) samples one phase (`--phase idle|active|drain`). The guide fixed the flags and their bounds:
  - one or two `--endpoint-pid` (no duplicates);
  - `--interval` 5–60 s, default 10;
  - `--duration` 30–3600 s, default 300;
  - `--out`, a directory that must not exist yet.
- **What each sample reads:**
  - **Every `serve-endpoint` process on the Mac:** `ps` for resident memory, CPU time, start time and executable name; `ps -M` for threads; `lsof -F f` for numeric descriptors. No arguments are read.
  - **The runtime:** the collector, piped through `limactl shell … sudo -n python3 -I -`.
- **CPU:** the change in CPU time between two samples of the same process (PID and start time) over the time between them, on the clock of the side that read it. 100% is one core.
  - It leaves out the kernel's WireGuard work, any worker seen in only one sample, and every process on the Mac other than the given endpoints.
  - At a 10 s interval, one clock tick is 0.1%, which is the smallest step it can show.
- **Output:**
  - `processes.csv`, one row per process and sample;
  - `resources.csv`, with helpers, proxy and probe workers, namespaces and underlay tables;
  - `summary.json`, with first, last, minimum and maximum of memory, descriptors and threads per component, mean and maximum CPU, the range of each count, and for workers the samples they were seen in and one process's longest run.
- **Failures:** an endpoint PID that is gone, was replaced, or is not `egresslab-controller-lab`, or a failed runtime snapshot, stops the run. The CSVs are written as it goes.
- **Thresholds:** none yet; they wait for a baseline.
- **Checks:**
  - `scripts/soak/test_resource_benchmark.py`, 24 tests, passed on macOS;
  - 33 mutations, each failed a test;
  - the other soak tests still pass.
  - In the VM, the collector compiled and ran under Python 3.12. It refuses to run without root (exit 2).
- **Against independent reads, with two tunnels up:** the helper's PID, threads (8), descriptors (8) and memory (to within 4 KiB), 2 namespaces and 2 underlay tables all matched `pgrep`, `/proc`, `ip netns list` and `nft list tables`.
- **Real idle run (macOS with Lima, two tunnels):**
  - **Setup:**
    - build `2404f88`;
    - helper started with `-experimental-tunnel-slots 2`;
    - P3 (CA-FREE-29, new key) and P4 (JP-FREE-20), with both endpoints and no `-recover`;
    - started after at least 5 healthy monitor checks.
  - **Measurement:** 300 s, every 10 s (31 samples), under `caffeinate -i`. No request went through either proxy, and nothing else ran against the runtime.
  - **Results:**

    | Resource | Result | Expected |
    |---|---|---|
    | Helper | 1 process in every sample | 1 |
    | Namespaces, underlay tables | 2 and 2 in every sample | 2 and 2 |
    | Proxy workers | none in any sample | none persisting while idle |
    | Probe workers | in 4 of 31 samples (5 processes, up to 2 at once), never in two samples in a row; 6–10 MiB, 6 descriptors and 4 threads each | only during monitor checks |
    | Helper memory | 11.5–11.9 MiB, 11.7 MiB at the start and 11.6 MiB at the end | no steady rise |
    | Helper descriptors | 8, and 11–14 while probe workers ran | no steady rise |
    | Helper threads | 8, then 9 from minute 3 on | — |
    | Helper CPU | mean 0.42%, maximum 1.1% | low, short rises at monitor checks |
    | Endpoints (each) | 7 descriptors and 9 threads throughout; CPU mean ≤ 0.01%, maximum 0.1% | — |
    | Endpoint memory | 5.0 MiB at the start and 5.1 MiB at the end, but both jumped together to about 9.2 MiB for some samples | no steady rise |

  - The endpoints' memory moved in step in both processes. The cause is not determined: macOS's accounting, or the same timers in two processes started in the same second.
  - Each of the 4 samples with a probe worker was within 2 s of a healthy monitor check in the helper's log. There were 27 checks during the run.
  - The helper logged 36 healthy monitor checks over the whole session, and no fault.
  - **Teardown:**
    - endpoints stopped;
    - both releases returned `generation_retired: true`;
    - both labs deleted on the first attempt;
    - 0 holds, then the helper was stopped.
    - Nothing was left in the runtime: no namespace, `egresslab` table, `/dev/shm` entry or `import.conf`.
    - P3's and P4's stages remain in the vault.
  - **Not run:** active and drain. The guide wants all three phases from one helper and controller session, so Step 46D.2 starts again with its own idle phase.

### Real four-tunnel run (Step 46C.4B, 2026-12-02): not passed

Four tunnels came up and were reserved at four different addresses, but two of them stopped carrying traffic within two minutes, before the smoke test could start. The smoke test was never run.

- **Setup:**
  - build `2404f88` (helper `96e4e930`), installed in `egresslab` with no hold and the helper stopped;
  - `/etc/egresslab/helper-auth.pub` matched the controller key and was left as it was.
  - **Profiles and configs:**
    - P1 = `profile_98e0aaeb5ef3564c` (CA-FREE-29, endpoint on 1080);
    - P2 = `profile_3b12e9450758a345` (JP-FREE-25, 1081);
    - P3 = `profile_8ac0406712275d35` (MX-FREE-17, endpoint `proxy_ba8e8a7cdcaf0f93` on 1082);
    - P4 = `profile_25e63e05bc074f5d` (NL-FREE-126, endpoint `proxy_832bac8b52f9ade3` on 1083).
    - P3 and P4 and their endpoints were created through the controller API, with the user's approval.
    - The four configs are Proton VPN Free, each with its own client key, peer and endpoint (compared by hash only).
  - Staging used the guide's `stage_config`, piping each config straight into `import.conf` with no copy elsewhere in the VM. The helper ran with `-experimental-tunnel-slots 4` and logged "maximum 4 tunnels".
- **Provisioning, one profile at a time:** create, connect, probe, reserve. Every profile's first probe answered `EVIDENCE_UNAVAILABLE` (`cloudflare_trace`, `HTTPS_NO_ANSWER`); the second passed. Then:
  - 4 labs `tunnel_configured`;
  - 4 holds at 4 different addresses, one runtime and helper epoch, 4 namespaces and 4 generations;
  - 4 namespaces and 4 underlay tables.
- **The faults:**
  - P3 connected at 15:23:37 and P4 at 15:23:55.
  - P1 was last healthy at 15:23:36, and failed its next check at 15:23:58 (`ident_me`, then `cloudflare_trace`, no answer). That window contains both connects. Its health ran out and the lab was faulted at 15:24:33.
  - P2 was last healthy at 15:23:54, and failed its next check at 15:24:16. That window starts with P4's connect. It was faulted at 15:24:53 ("monitor health expired").
  - P3 and P4 stayed healthy until the teardown, and no fault crossed to them.
  - Each faulted lab lost its underlay table and kept its namespace; its hold stayed until it was released.
  - The VM was idle: load 0.03 on 2 CPUs, 1.6 GB of RAM free.
- **The one agreed retry:**
  - Both faulted holds were released (`generation_retired: true`).
  - The first `delete-lab` of each answered `LAB_BUSY` ("another profile's monitor check must run first"); a second command about 20 s later deleted both at once.
  - P1 and P2 were created and connected again. Neither got evidence: four probes each over about a minute, all with no answer from `cloudflare_trace`.
  - P3 and P4 stayed healthy throughout.
- **Root namespace, with all four connected:** four underlay tables, each with its own fwmark and accepting only its own peer's address on UDP 51820. There were no extra rules or routes, and no shared state between the tunnels was visible.
- **Cause: not determined.** What the evidence shows is narrower: CA-29 and JP-25 went silent from about when the third and fourth tunnels came up, and could not connect again while MX-17 and NL-126 were up. In the retry, P1 and P2 were the newest and still failed, so this is not simply "a new connection pushes out the oldest". Two explanations were open:
  - the provider's limit on simultaneous connections (the user confirmed that all four configs come from one Proton Free account; what that plan allows is not known);
  - something about those two configs, keys or servers.
  - Two tunnels ran together in Step 45B.2, with CA-29 and JP-25.
- **The check that tells them apart (same day, with the user's approval):** CA-29 alone, with the helper at its default single slot. It started about 7 minutes after the four-tunnel helper had stopped (15:28:58).
  - Create and connect worked (`tunnel_configured`). That state only means the interface was configured; whether a handshake took place was not observed.
  - Seven probes from 15:36:30 to 15:37:47 all answered `EVIDENCE_UNAVAILABLE`, each with no answer from `cloudflare_trace`.
  - The lab was deleted (no hold had been made), and the helper was stopped.
  - **Result:**
    - Other tunnels running in this runtime are not what keeps CA-29 silent.
    - A fault in the config itself is unlikely: the same stage was healthy in this run until 15:23:36, and it passed Steps 45B.2 and 45C.1 earlier that day.
    - What remains is something that changed around 15:23:36–15:23:58: the server, the provider no longer accepting that key, or the provider still counting connections. The account limit stays possible as the trigger of such a block.
    - These cannot be told apart from here. JP-25 was not tried alone.
- **Teardown:** P3's and P4's holds were released (`generation_retired: true`), then all four labs were deleted, each on its first attempt. With `list-reservations` empty, the helper was stopped with SIGTERM.
  - Left behind:
    - no namespace or `egresslab` table;
    - no runtime process, `/dev/shm` entry, `import.conf` or controller process.
  - After the CA-29 check, with the helper stopped, all four stages were revoked; `wg-vault.json` has no entries.
  - Afterwards, at the user's request:
    - all four configs were deleted from the Mac, so the next run needs new keys;
    - P1 and P2 and their endpoints were deleted through the controller API.
    - P3 and P4 remain. So do the runtime bindings of P1 and P2: `unbind-profile` needs a running helper.
- **Two new keys, same day (16:00):** the user downloaded new configs: CA-FREE-29 (the same server, with a new key) and JP-FREE-20 (a different server from JP-25).
  - **Profiles reused:** CA went into P3 and JP into P4, with endpoints 1082 and 1083. The profile names still say MX and NL.
  - **Staging:** both staged with `vpn_lab_compatible: true`. The CA config also carries an IPv6 address and DNS server, and it staged and ran without changes.
  - **Helper:** started with `-experimental-tunnel-slots 2` ("maximum 2 tunnels").
  - **CA alone first:**
    - its first probe answered `EVIDENCE_UNAVAILABLE` and the second passed, then it reserved;
    - it was healthy at every monitor check for 2 minutes.
  - **Then JP:** it reserved the same way, at a different address. Both stayed healthy for 3 minutes after JP's connect.
  - **Smoke test:** `dual-tunnel-smoke.py --rounds 20`, with both endpoints and no `-recover`, passed.
    - Each tunnel matched 20 of 20, the requests overlapped, and the reservations stayed unchanged.
    - Latency: CA had a median of 2.5 s and a maximum of 12.3 s, with 8 requests over 5 s. JP had a median of 1.0 s and a maximum of 6.3 s.
  - The helper logged 43 healthy monitor checks and no fault.
  - **Teardown:** both releases returned `generation_retired: true`, both labs were deleted on the first attempt, there were 0 holds, and the helper was stopped. No namespace, `egresslab` table, `/dev/shm` entry or `import.conf` was left. **The two new stages remain in the vault.**
  - **What this shows:** the same CA-29 server works with a new key, so the old CA-29 key was no longer accepted. Why it stopped being accepted, and when, the evidence cannot say. The provider's limit on simultaneous connections remains a likely trigger.
- **Current limit (the user's decision, 2026-12-02):** with the Proton VPN Free account now in use, only two tunnels are run at the same time.
  - Two have worked every time: Steps 45B.2 and 45C.1, and the new keys above.
  - With four, two of the keys stopped being accepted.
  - Real runs therefore stay at two tunnels. Steps 46C.4B and 46C.4C wait for configs that allow four or eight connections, from a paid plan or from several accounts.
- **Next:** four configs that can run at the same time, as above. Then repeat the step.

### Scalable smoke harness (Step 46C.4A, 2026-12-02)

One and two tunnels have run for real; four and eight only with fake tunnels. `scripts/soak/multi-tunnel-smoke.py` is the harness for the real runs (Step 46C.4B with four, then Step 46C.4C with eight once four passes). Nothing was run against real tunnels in this step.

- **Reuse:** through `runpy`, `dual-tunnel-recovery.py`'s `read_holds`, `Runtime.verify_owner`, `Runtime.controller_options` and `require`, and `dual-tunnel-smoke.py`'s controller call, hold lookup, credential check, curl request and classification.
- **Arguments:** `--slots 4|8`, one `--target PROFILE_ID ENDPOINT_ID` per tunnel, and the runtime (`--lima-instance`, `--wsl-distro` or `--native`). Also `--rounds` (2–100, default 20), `--gap` (0–60 s between rounds, default 5), `--timeout` (1–120 s per request, default 60) and `--out`. The target count must equal the slots, and profiles and endpoints must be distinct.
- **Before the rounds:**
  - `check_ownership`, for N holds: one runtime and helper epoch, and every profile, reservation, namespace, generation and address different. It returns the expected addresses.
  - `verify_owner`: the runtime's helper and labs own every hold.
  - Every endpoint has a listener of its own and the expected credential shape.
- **Rounds:** all N requests of a round wait at one `threading.Barrier` and start together; rounds alternate between the address sources. After each round:
  - a mismatch or an unexpected transport stops the run;
  - `verify_snapshot`: the authority and every hold exactly as first read, and the ownership verified again, so a tunnel that recovered into another generation fails.
- **At the end:** `check_results` requires every round complete with one request per tunnel, every request a match, and at least one round with all N in flight at once (`common_overlap`, measured at the client, not packets in the kernel). The credentials must be unchanged, and the snapshot is checked once more. The CSV is written in `finally`; it holds neither addresses nor credentials, only the labels `T1`…`T8`, which the start of the output maps to profiles and endpoints.
- **The guide's code was cut off** after the first lines of `common_overlap`, `main` and the test file; the rest follows the two existing scripts. Additions: `--source` (as in both existing scripts), `check_results` and `write_report` as functions that can be tested, and the overlap required in one round rather than every round.
- **Tests:**
  - `scripts/soak/test_multi_tunnel_smoke.py`, 23 tests (30 with `test_dual_tunnel_recovery.py`):
    - valid ownership for 4 and 8, and each invalid case refused: another runtime or epoch, a shared profile, namespace, generation, address or reservation;
    - `common_overlap`: all in flight, one ended before the last started, touching, none;
    - `verify_snapshot`, with `read_holds` and `Runtime` patched: unchanged, another authority, a hold recovered into another generation, namespace or epoch, a replaced reservation, a released hold;
    - `check_results`: all matched, any failure, mismatch or unexpected transport, a missing request, a request counted twice, no round in flight at once;
    - `probe`: the classification, the sources alternating, and waiting for the whole round; the CSV holds no address or credential;
    - the arguments: a wrong target count, duplicate targets, slots other than 4 or 8.
  - **Offline**, for `main` (a fake controller, eight loopback SOCKS5 proxies and eight echo servers, 5 rounds; kept outside the repo). Each case checks the exit code, the final message and where the run stopped:
    - 4 and 8 tunnels pass;
    - a proxy that comes out at another profile's address fails as an isolation violation, in round 1;
    - a hold whose generation changes after round 3 fails right after it;
    - a shared address, a wrong helper epoch and two endpoints on one listener fail before any request;
    - an endpoint that does not answer fails as not all matched;
    - credentials that change during the run fail at the end.
    - No CSV held an address or a credential.
- **Mutations:**
  - **15 of 15 caught by the unit tests:** each ownership, overlap, snapshot, result and argument check removed or weakened, the sources shifted, and no barrier.
  - **5 of 6 in `main`, caught by the offline cases:** a shared listener allowed, the credentials not compared at the end, no snapshot after each round, a violation that does not stop the run, and no ownership check before the rounds.
  - **Survived:** no snapshot at the very end. The one after the last round makes the same checks a moment earlier, so the two differ only if a hold changes in between.
- **Runs (macOS):** `python3 -m unittest discover -s scripts/soak -p 'test_*.py' -v` (30 tests), `git diff --check`, and no trailing whitespace in the two new files. Passed.
- **For Step 46C.4B** (four tunnels, macOS with Lima):
  ```sh
  python3 scripts/soak/multi-tunnel-smoke.py --controller services/controller/bin/egresslab-controller-lab \
    --slots 4 --lima-instance egresslab \
    --target <P1> <E1> --target <P2> <E2> --target <P3> <E3> --target <P4> <E4> \
    --rounds 20 --gap 5 --timeout 60
  ```
  Pass: 4 distinct addresses, 80 requests, all matched; no mismatch, unexpected transport or reservation change. A VPN that drops or an address source that does not answer fails the run too: this is a strict smoke test, not an SLA.

### Stalled handshake reclamation (Step 46C.3B, 2026-12-02)

Until now, 40 connections that never finished their request held every pending slot until their 5 s deadline, and a release meanwhile was closed unanswered although the reserve was free. The limits stay 40, 32 and 8.

- **`pendingReadPool`** (`pending_reads_linux.go`) tracks every connection that holds a pending slot. When the pool is full, `admit` picks the oldest one that is still reading and at least 500 ms old, marks it evicted under the pool's mutex, closes it, and waits up to 100 ms for its handler to give the slot back. It never releases that slot itself.
- **`handle`** takes the pending read in place of its release function. Right after `ReadFrame`, `complete` marks the request as read under the same mutex; if an eviction came first, the handler returns without answering, even with the frame read in full. The 46C.3A prelude, the slot handover and `closeThen` are unchanged.
- **`ServeWith`**: the peer's UID is checked in the accept loop, before `admit`, so a peer of another UID never holds a slot or reclaims one. Deviation: the check and the admission are one method, `admitPeer`, rather than inline, because a test cannot connect as another UID while every test socket carries the user's own, and `ServeWith`'s slots are private.
- **Old tests:** the four direct calls to `handle` (`connection_slots_linux_test.go`, `server_shutdown_linux_test.go`) take their slot through a pool, after `unixPair`. No assertion changed.
- **Tests** (`pending_reads_linux_test.go`). The guide's three, with every wait bounded:
  - `TestPendingAdmissionReclaimsStalledRead`: an aged connection, its handler reading, is reclaimed; its client sees it closed, and a new request on the reclaimed slot answers;
  - `TestPendingAdmissionProtectsRequests`: a young read, and an aged one already complete, are not reclaimed;
  - `TestPendingReclaimWaitsForHandlerRelease`: with no handler, the reclaim gives up after 100 ms with the slot still taken; the socket is closed and the request may no longer run.
- **Added**, each for an invariant the guide's tests leave open:
  - `TestPendingReclaimNeverDispatchesEvicted`: a request written in full, then evicted before `handle` reads it, is neither handled (the scan is never called) nor answered;
  - `TestPendingAdmissionChecksPeerFirst`: another UID takes no free slot and reclaims no stalled one; the allowed UID reclaims it;
  - `TestPendingAdmissionEvictsOldest`: of two aged reads, the older is reclaimed;
  - `TestPendingAdmissionAfterShutdown`: after the cancel, nothing is admitted or reclaimed;
  - `TestServeReclaimsStalledHandshake`, through `Serve`: 40 silent connections, 700 ms later a ping answers, and exactly one of the 40 is closed. The 40 are read at once: read one by one under a shared deadline, every read after the first would time out without looking at its socket.
  - The new tests also check that no pending read stays tracked.
- **Mutations: 11 of 14 caught** (in `egresslab`, `TestPending|TestServe|TestConnectionSlots|TestShutdown`, 3 runs each):
  - `complete` ignoring an eviction, or `handle` ignoring `complete`;
  - a completed read reclaimable, or no age check;
  - the slot released by force;
  - no peer check in `admitPeer`;
  - the youngest stalled read reclaimed instead of the oldest;
  - a connection admitted after the cancel;
  - `release` leaving the read tracked, or never signalling its handler's exit;
  - no reclamation at all.
- **Survived, and not covered by a test:**
  - the accept loop calling `admit` instead of `admitPeer`: `handle` still refuses the peer, and telling the two apart needs a connection from another UID through `ServeWith`, which a normal user cannot make;
  - the eviction marked after the close: differs only if the handler finishes its read in the moment between the two;
  - the 100 ms wait ignoring the cancel: a shutdown then waits up to 100 ms longer, and admits nothing either way.
- **Runs:**
  - macOS:
    - `go vet` for macOS, Linux and Windows;
    - `go test -race ./...`;
    - `gofmt` and `git diff --check`.
  - `egresslab`, as a normal user:
    - `go vet ./...`;
    - `TestPendingAdmission|TestPendingReclaim|TestServeReclaimsStalledHandshake` 100 runs under `-race`;
    - `TestPending|TestServe|TestConnectionSlots|TestShutdown|TestScalableProxy` 10 runs under `-race`;
    - `go test -race ./...`.
  - All passed.

Before this step a listener failure left `ServeWith` waiting on its running streams, whose context it never cancelled, and a connection that had sent nothing kept its pending slot until the 5 s deadline, shutdown or not. No capacity changed: 40 pending, 32 general and 8 reserved slots.

- **`ServeWith`** (`server_linux.go`) derives its own context and cancels it before it waits for its workers, however the loop ends. Planes are created from that context and streams from their plane, so every stream closes.
- **`handle`**: until the request is read, a `context.AfterFunc` closes the connection on shutdown, and a failed read then gets no `INVALID_REQUEST` answer. Once the request is read the hook is stopped; if it already ran, or the server is stopping, the handler returns. Admission, the signature checks and the slot handover are unchanged.
- **Tests** (`server_shutdown_linux_test.go`):
  - `TestPendingReadCanceledOnShutdown`, an idle peer and a partial frame (two of the four header bytes): `handle` is still reading after 100 ms with its pending slot taken; after the cancel it returns within 1 s, every pool is empty and the client sees the connection closed with no answer.
  - `TestShutdownKeepsAdmittedRequest` (not in the guide): a recovery scan, already started when the server stops, still answers on its connection, and every slot is given back. It catches the hook left armed after the read.
  - `TestServeListenerFailureCancelsStreams`: one profile, a stream echoing through `ServeWith`; the listener is closed. `ServeWith` returns `net.ErrClosed` within 2 s, the caller's context is not cancelled, the stream and its plane are closed, and its capacity is zero. The guide's abstract socket name became a socket in a temporary directory, as `serveWith` does, so that two runs cannot collide.
- **Mutations: 5 of 6 caught** (in `egresslab`, the shutdown tests with `TestServe` and `TestConnectionSlots`, 3 runs each); the sixth survives (see below):
  - the workers waited for before the cancel, the workers given the caller's context, or not waited for at all (`TestServeListenerFailureCancelsStreams`);
  - no hook on the pending read (`TestPendingReadCanceledOnShutdown`);
  - the hook left armed after the read (`TestShutdownKeepsAdmittedRequest`).
- **Equivalent, not counted:** the hook's result ignored, keeping only `ctx.Err()` (the stop fails only once the context has ended), and no check of the context before the read (a failed read then gets no answer, and a completed one returns at the check after it).
- **Not covered by a test:** the `INVALID_REQUEST` answer written during shutdown. The hook closes the connection as soon as the context ends, so it differs only if the read fails for another reason in the moment before the hook runs.
- **Behaviour at shutdown:** a request read just as the shutdown begins gets no answer. A state-changing request not yet started is refused as `RUNTIME_UNAVAILABLE`; one already running finishes. A listener failure now cancels recovery scans and policy reads in progress, as a normal shutdown already did.
- **Runs:**
  - macOS:
    - `go vet` for macOS, Linux and Windows;
    - `go test -race ./...`;
    - `gofmt` and `git diff --check`.
  - `egresslab`, as a normal user:
    - `go vet ./...`;
    - the three new tests 50 runs under `-race`;
    - `TestServe|TestPending|TestConnectionSlots|TestScalableProxy|TestShutdown` 10 runs under `-race`;
    - `go test -race ./...`.
  - All passed.

Four and eight profiles relay real TCP through one IPC server, each to a local echo server of its own. The tunnels stay fake; nothing reaches the Internet. No production code changed.

- **`newScalableProxyFixture`** (`multi_tunnel_proxy_linux_test.go`): `newScalableAdmittedProfiles` with fresh monitor health. Each profile has its own namespace and destination (93.184.216.34, port 8443 upwards, never dialed) routed to its own echo server. The dialer refuses any other pair as a cross-profile dial.
  - `openBatch` opens streams at once and fails only after every attempt has answered, so nothing is left open.
  - `requireCapacity` and `requireRefused` check the capacity per profile and a refusal's code.
- **`TestScalableProxyFairnessAndRelease`** (4 and 8):
  - the first profile opens its share and the whole burst pool (20 with four tunnels, 18 with eight), and one more answers `LAB_BUSY` without its capability consumed;
  - every other profile opens its reserved share (4 or 2) beside it: 32 streams, each echoing through its own profile's plane;
  - with every slot taken, another stream answers `LAB_BUSY`, and an unsigned one `AUTHORIZATION_DENIED`, with the capacity unchanged;
  - the first profile is released through the IPC server while every general connection is taken. Its streams close, its capacity drops to zero and its generation alone is retired. Every other plane and stream carries on;
  - the capability refused earlier then opens a stream, and once every stream is closed the capacity drains to zero.
- **`TestScalableProxyMonitorFault`** (4 and 8): one stream per profile. Between the victim's traffic windows its monitor check fails. Its stream closes, its plane ends, and only its generation is retired; every other stream still echoes, and the helper is not blocked. Each case takes about 6 s, waiting for the keeper's 6 s hold to end.
- **Mutations: 7 of 7 caught** (production code, in `egresslab`):
  - shares computed as for two tunnels;
  - the burst pool unchecked;
  - every stream charged to one profile;
  - a release dropping every profile's authorization;
  - control requests only from the general pool;
  - a stream's capacity never given back;
  - a monitor fault closing every plane.
- **Runs:**
  - macOS:
    - `go vet` for macOS, Linux and Windows;
    - `go test -race ./...`;
    - `gofmt` and `git diff --check`.
  - `egresslab`, as a normal user:
    - `go vet ./...`;
    - `^TestScalableProxy` 10 runs under `-race`;
    - `TestScalable|TestMultiProxy|TestConnectionSlots|TestServe` 5 runs under `-race`;
    - `go test -race ./...`.
  - All passed.

### Concurrent monitor and fault isolation with fake tunnels (Step 46C.2B, 2026-12-02)

The egress monitor's scheduler already ran one check per profile, up to the slot limit; its concurrency tests used two profiles. These tests run four and eight. No production code changed.

- **`newScalableMonitorFixture`** (`multi_tunnel_monitor_test.go`): `newScalableAdmittedProfiles` behind `blockingMonitorBackend`, every lease's check due.
- **`TestScalableMonitorCapacityAndFaultIsolation`**, for 4 and 8 tunnels with no fault, half faulted and all faulted. A fault is a failed probe (even profiles) or a changed egress address (odd ones).
  - Every check starts at once, each profile once. Two more dispatches start nothing, and an extra state beyond the slot limit is refused.
  - Each profile reports once. The faulted ones report `errLabFaulted`; each was cleaned up once and its generation retired, with its lease dropped. The healthy ones renewed (a later `checkedAt`), were never cleaned up, and kept their generations and unretired records.
  - Each tunnel was probed once, and the faults caused no global block.
- **`TestScalableSlowMonitorIsolation`** (4 and 8): the first profile's probe hangs.
  - Through three rounds, every other profile renews each time, and the hanging check is never started twice.
  - Once released, it fails, and only that profile is faulted, cleaned up and retired. The others were each probed three times, kept their tunnels, leases and records, and open a traffic window.
- **Mutations: 7 of 7 caught** (production code):
  - the scheduler without its slot limit, or capped at two;
  - a profile checked twice at once. Only the slow-monitor test catches this one: in the capacity test the slot limit already refuses the duplicate;
  - a finished check left active;
  - a dispatch that waits for each check;
  - a monitor fault that also blocks the helper;
  - a monitor fault that leaves the tunnel.
- **Runs:**
  - macOS:
    - `TestScalableMonitor|TestScalableSlowMonitor` 100 runs under `-race`;
    - `go test -race ./...`;
    - `go vet` for macOS, Linux and Windows;
    - `gofmt` and `git diff --check`.
  - `egresslab`, as a normal user:
    - `go vet ./...`;
    - `TestScalable|TestConcurrentMonitor` 30 runs under `-race`;
    - `go test -race ./...`.
  - All passed.

### Multi-tunnel lifecycle and isolation with fake tunnels (Step 46C.2A, 2026-12-02)

Four and eight profiles at once, on the existing fake backends; no WireGuard and no network.

- **`newScalableAdmittedProfiles(t, slots)`** (`multi_tunnel_scalability_test.go`): `slots` profiles, each with its own lab, namespace, fake tunnel, generation, reservation and egress IPv4 (8.8.4.10 upwards, data only). Each is connected, probed, reserved and prepared. It reuses the fixtures of `newTwoAdmittedProfiles`.
- **`TestScalableLifecycleAdmission`** (1, 2, 4 and 8 slots):
  - every profile's state is published, holds its lease, and has an unretired record;
  - one more `CreateLab` answers `errTunnelSlotBusy`, reaches no backend, and consumes no capability.
- **`TestScalableConcurrentWindowsAndRelease`** (4 and 8):
  - every profile holds a traffic window at the same time;
  - the first ends its window and is released (`GenerationRetired`) while the others' windows stay open;
  - the released tunnel was cleaned up once and its generation retired; every other tunnel kept its generation, lease and unretired record, was never cleaned up, and opens a new window.
- **`TestScalableGlobalBlock`** (4 and 8): every plane is cancelled and closed, and no record is retired. The concurrent case, a block beside another profile's cleanup, stays in `TestInvalidationUnpublishesOnlyAClosedPlane`.
- **Mutations: 6 of 6 caught** (production code; this step adds tests only):
  - `CreateLab`'s slot check off by one;
  - `CreateLab` without its slot check. Only the single-slot case catches it: with more slots, the topology admission's precheck (`precheckTopologyBuild`) refuses the same request first;
  - traffic windows taken exclusively, so that they cannot overlap;
  - a cleanup dropping every profile's authorization;
  - a block closing the first plane only;
  - a release that also blocks the helper.
- **Runs:**
  - macOS:
    - `^TestScalable` 100 runs under `-race`;
    - `go test -race ./...`;
    - `go vet` for macOS, Linux and Windows;
    - `gofmt` and `git diff --check`.
  - `egresslab`, as a normal user:
    - `go vet ./...`;
    - `TestScalable|TestMultiProfile` 30 runs under `-race`;
    - `go test -race ./...`.
  - All passed.

### Review: plane close order and connection slot handover (2026-12-02)

A review rated two findings P1 and P2. Both are fixed.

- **P1: a global block could return before a plane was closed.** `invalidateAuthorizationLocked` took the plane out of its state (`Swap(nil)`) before it closed it. A block that reached the state in between found no plane and returned while the plane and its stream were still open. This was the cause of the `TestMultiProxyGlobalBlock` failures (see `docs/NEXT_MILESTONES.md`). No egress leak was seen.
  - The plane is now closed first and unpublished after (`CompareAndSwap`), as its keeper does. A block that still finds it waits for the close in progress; one that does not finds it closed.
  - No new plane can be published between the two: the caller holds the profile's guard, or the exclusive lock, and a plane is created only under that guard.
  - `TestInvalidationUnpublishesOnlyAClosedPlane` (macOS), with the plane's mutex held so that every close stops at its first step:
    - while a cleanup closes the plane, it stays published;
    - a block meanwhile does not return, and once the mutex is released it returns with the plane cancelled;
    - after the cleanup the plane is closed and unpublished, and the lease dropped.
  - The old order fails it ("the plane was unpublished before it was closed"), and so does a cleanup that never unpublishes.
  - The earlier experiment, a 20 ms pause in the cleanup, now between the load and the close: 0 of 40 `TestMultiProxyGlobalBlock` runs failed, against at least 12 of 40 with the old order.
- **P2: a handler could run without any connection slot.** The pending slot was given back right after the request was read, before the general or reserved slot was taken. A stream's signature check, and every refusal written then, ran outside every pool, so 40 + 32 + 8 was no hard limit.
  - `handle` now keeps the pending slot until it holds the general slot (a stream, after `Check`) or a reserved one (a control request), and keeps it to the end otherwise. Every slot is given back only after the connection is closed. A connection therefore holds a slot from the accept until it is closed, and at most 80 are handled at once.
  - `TestServeAnswersBusyWhenFull` now fills the client's socket first, so that the `LAB_BUSY` answer waits. Meanwhile the pending slot must stay taken, for a control request and for a signed stream.
  - `TestServeHandsPendingOverToTheReserve`: an admitted control request, its answer waiting the same way, has given its pending slot back and holds a reserved one.
  - A real client cannot make a refusal wait: the server writes nothing else on that connection, and the refusal is far smaller than the socket's buffer. The tests hold the answer by filling the socket from the server's side.
  - Mutations, 6 of 7 caught (in `egresslab`); the seventh, a reserved slot given back before the close, survives (see below):
    - the pending slot given back after the read, as before;
    - a stream keeping its pending slot;
    - the pending slot never given back;
    - a stream, or a control request, giving its pending slot back before it holds the next one;
    - an admitted control request keeping its pending slot.
- **Not covered by a test:**
  - that a slot is given back only after the close: the two are a few instructions apart;
  - that no new plane is published between the close and the unpublish. This rests on the guard code: a plane is created only under the profile's guard, which the cleanup holds, or under the shared lock, which the exclusive one excludes.
- **Runs:**
  - macOS:
    - `go test -race ./...`;
    - `go vet` for macOS, Linux and Windows;
    - `gofmt` and `git diff --check`.
  - `egresslab`, as a normal user:
    - `go vet ./...`;
    - the new and changed tests, with the containment and drain tests, 20 runs under `-race`;
    - `TestMultiProxyGlobalBlock` alone 100 runs under `-race` on the final tree, and 200 before the slot release moved after the close;
    - `TestMultiProxy|TestProxy|TestServe` 5 runs under `-race`;
    - `go test -race ./...`.
  - All passed.

### Configurable tunnel slots (Step 46C.1, 2026-12-02)

The helper can now start with 1, 2, 4 or 8 managed tunnel slots. Only the startup configuration and its limits change; four and eight slots are not yet claimed to work in a real runtime (Steps 46C.2 to 46C.4).

- **`generation_probe.go`:**
  - `ValidConfiguredTunnelSlots` accepts 1, 2, 4 and 8, never more than `maxManagedLabs`;
  - `NewGenerationProbeLifecycleWithSlots` refuses any other value, and sets the limit before the lifecycle is used;
  - it replaces `NewExperimentalDualTunnelLifecycle`. `NewGenerationProbeLifecycle` is unchanged and keeps one slot.
- **`egresslab-helper`:**
  - `-experimental-tunnel-slots N`, default 1;
  - `-experimental-dual-tunnel` still works and means 2; the two flags together are refused, even with the same value (`resolveTunnelSlots`, with `flag.Visit` telling an explicit 1 from the default);
  - `validateExperimentalTunnelSlots`, first in `run()`: an invalid value is refused before anything is read or created, and more than one slot needs the whole setup, as before;
  - with `-enable-multi-probe`, the lifecycle gets the slot count; more than one logs `EXPERIMENTAL: multi-tunnel runtime enabled; maximum N tunnels`, which replaces the dual-tunnel line. No script read the old line.
  - The usage and the file's header comment name the new flag. The header no longer says that proxy operations are not implemented.
- **Stream shares** (from Step 46B) per slot count: 32 for 1; 8, 4 and 2 reserved for 2, 4 and 8, each with the shared 16.
- **Tests:**
  - `tunnel_scalability_test.go` (macOS):
    - `TestConfiguredTunnelLifecycle`: the lifecycle for 1, 2, 4 and 8 slots; -1, 0, 3, 5 and 9 refused; the old constructor keeps 1;
    - `TestTunnelRegistryConfiguredCapacity`: for each count, the registry fills, refuses one more, retires one, admits a new profile with a new state, leaves the others, and never changes an earlier published snapshot.
  - `TestExperimentalDualTunnelLifecycle` (in `topology_health_test.go`) is removed with its constructor.
  - `tunnel_slots_linux_test.go`: `TestResolveTunnelSlots`, `TestMultiTunnelRequiresFullSetup` and `TestInvalidTunnelSlotsRefusedEarly`, as in the guide.
  - `probe_flags_linux_test.go`: `run()` takes 1 or 2 instead of false or true. `TestExperimentalDualTunnelFlagRefused` becomes `TestExperimentalTunnelSlotsRefused`.
- **Mutations: 16 of 16 caught.**
  - Lifecycle and registry (macOS):
    - 3 slots accepted;
    - 8 slots refused;
    - the count not applied;
    - the constructor not validating;
    - the registry's claim limit off by one;
    - a published snapshot changed in place;
    - a retirement not published;
    - the limit capped at two;
    - a retired state reused.
  - Flags (in `egresslab`):
    - both flags accepted;
    - the old flag giving one slot;
    - `resolveTunnelSlots` or `run()` skipping the range;
    - two slots without the full setup;
    - no proxy required;
    - no key required.
- **Not covered:** `main()` itself (the flag parsing and `flag.Visit`), and the lifecycle `run()` builds, which needs root, the kernel and the vault. No helper was started with the new flag.
- **Runs:**
  - macOS:
    - `TestConfiguredTunnel|TestTunnelRegistryConfigured|TestProxyCapacity` 100 runs under `-race`;
    - `go test -race ./...`;
    - `go vet` for macOS, Linux and Windows;
    - `gofmt` and `git diff --check`.
  - `egresslab`, as a normal user:
    - `go vet ./...`;
    - the `egresslab-helper` tests 30 runs under `-race`;
    - `TestConfiguredTunnel|TestTunnelRegistryConfigured|TestMultiProfile|TestProxyCapacity` 30 runs under `-race`;
    - `go test -race ./...`.
  - All passed.

### Review of Step 46B (2026-12-02)

A review of Step 46B raised two P2 items and one P3. The first stays by design, now with tests; the second is fixed; the third is measured only.

- **P2-1: a removed profile's streams hold their slots until their handlers return.** Capacity is counted per handler. After a release, a fault or a monitor finding, a successor can meet `LAB_BUSY` until the old streams' handlers have returned. Every removal path closes the plane's streams first, and each handler then gives its slot back, so the wait is short. The counters are never released by force, which could let more than 32 streams relay at once.
  - `TestMultiProxyCapacityDrains` (Linux), once for a release and once for a monitor fault:
    - A holds 24 streams and B 8;
    - B is released, or its monitor faults it;
    - B's streams close, and the capacity drains to A's 24 and B's 0;
    - a new profile then takes its 8 reserved slots, and a ninth is refused.
- **P2-2: the control plane had no connection of its own.** The server's 40 connections were one pool. 32 streams and 8 idle connections left nothing for a release, and a full pool closed a connection without an answer. Now (`connection_slots.go`):
  - 40 pending slots, held only while the peer is checked and the request read (at most 5 s);
  - 32 general slots; a stream takes one in `serveProxyStream` only after `Verifier.Check`, so an unsigned request answers `AUTHORIZATION_DENIED` whatever the load;
  - 8 slots reserved for control requests (a release, a revocation, a recovery, any other operation). A control request takes a general slot only once they are full; a stream never takes one;
  - a request that was read but finds no slot answers `LAB_BUSY`, with its operation echoed, nothing done and no capability consumed. Only a full pending pool still closes a connection without an answer.
  - Not solved: 40 connections from the allowed UID that send nothing still fill the pending pool, each for up to 5 s.
- **P3: a stream's signature is verified twice** (`Check`, then the consumption). Not changed: one Ed25519 verification takes about 43 µs on the Mac. To measure under load in Step 46D.
- **Tests:**
  - `connection_slots_test.go` (macOS):
    - streams never take the reserve;
    - control takes the reserve first, then the general pool;
    - a release runs once;
    - the pending pool is separate.
  - `TestServeAnswersBusyWhenFull` (Linux, `handle` on a socket pair):
    - general and reserve full: a control request answers `LAB_BUSY` with its operation;
    - general full, reserve free: a signed stream answers `LAB_BUSY`, its capability unconsumed and nothing dialed;
    - in both, the pending slot is given back and no other slot is taken.
  - `TestMultiProxyControlReserve` (Linux): 32 streams and 8 idle connections; a 33rd stream answers `LAB_BUSY`, and `helper-info` is still answered.
  - `TestMultiProxyGlobalBlock` now describes the plane that survived the block (see the open finding in `docs/NEXT_MILESTONES.md`).
- **Mutations: 11 of 11 caught.**
  - Pools (macOS):
    - control takes the general pool first;
    - streams fall back to the reserve;
    - a release runs every time;
    - control never overflows into the general pool;
    - pending slots come from the general pool.
  - Handler (in `egresslab`):
    - the pending slot kept through the request;
    - a busy control request closed without an answer;
    - streams taking the reserve;
    - control only from the general pool;
    - the connection slot taken before the signature check;
    - a stream's slot never given back.
- **Runs:**
  - macOS:
    - `go test -race ./...`;
    - `go vet` for macOS, Linux and Windows;
    - `gofmt` and `git diff --check`.
  - `egresslab`, as a normal user:
    - `go vet ./...`;
    - the new tests 20 runs under `-race`;
    - `TestMultiProxy|TestProxy|TestServe` 5 runs under `-race`;
    - `go test -race ./...`.
  - All passed.
  - An earlier run, before the final tree, failed twice: `TestMultiProxyGlobalBlock` once (its cause is now found, see above), and `TestManagedMultiProbeNoAnswer` once with `WALL_CLOCK_STEPPED`, the VM's clock.

### Per-profile fairness (Step 46B, 2026-12-02)

The helper keeps 32 streams in all. They are not split evenly: one profile may serve more applications than another. Each profile keeps a reserved share, and the rest is a burst pool they share.

| Tunnel slots | Reserved each | Shared pool | Most for one profile |
|---|---|---|---|
| 1 | 32 | 0 | 32 |
| 2 | 8 | 16 | 24 |
| 4 | 4 | 16 | 20 |
| 8 | 2 | 16 | 18 |

Only one and two slots exist today (`-experimental-dual-tunnel`); four and eight only illustrate the policy.

- **`proxyCapacityShares(tunnelSlots)`:**
  - one slot gives everything;
  - more slots give each profile `32 / (2 × slots)` reserved, and the remaining 16 shared;
  - fewer than 1 or more than `maxManagedLabs` slots is refused.
- **`tryAcquire(profileID, tunnelSlots)`:**
  - The total stays at most 32.
  - Below its reserved share, a profile takes nothing from the pool.
  - At or above its share, it takes a slot only while the pool's use is below the pool. The pool's use is summed from the counts per profile under the same mutex, with no second counter that could drift from them.
  - So one profile reaches its share plus the pool (24 with two slots). Every other profile still finds its reserved share free.
- **`serveProxyStream`:**
  - After the shape check, `Verifier.Check` runs every signature and replay check without consuming. A request that fails it answers `AUTHORIZATION_DENIED` and is never charged to a share.
  - Then a slot is taken with the lifecycle's tunnel slot limit, and the capability is consumed, checked again.
- **Tests:**
  - `proxy_capacity_fairness_test.go` (the guide's, on macOS):
    - shares for 1, 2, 4 and 8 slots;
    - a shared pool used up, where a profile is refused while reserved slots remain free for another;
    - invalid slot limits.
  - Added: `TestProxyCapacityShares`, the exact values of the table. With one slot the guide's test passes even without the single-slot case, because the total stops it at 32.
  - The existing capacity tests now pass the slot count; the concurrent admission uses two slots.
  - `TestMultiProxyProfileShare` (Linux, through the IPC server):
    - A opens 24 streams, and the 25th answers `LAB_BUSY`;
    - B still opens its 8;
    - an unsigned request for B answers `AUTHORIZATION_DENIED` and takes no slot;
    - once one of A's streams closes, the capability refused earlier opens a stream;
    - B is unaffected throughout.
  - `TestMultiProxyGlobalStreamLimit`'s 16/16 and 15/17 hold under the new policy.
- **Mutations: 9 of 9 caught.**
  - Policy (on macOS):
    - no pool limit;
    - the pool checked only above the share;
    - the pool counting whole shares;
    - the share not halved;
    - no single-slot case;
    - the slot range unchecked;
    - the pool limit off by one.
  - Handler (in `egresslab`):
    - no signature check before the slot: the unsigned request then answers `LAB_BUSY`;
    - shares computed as for one tunnel.
- **Runs:**
  - macOS:
    - `TestProxyCapacity` 100 runs under `-race`;
    - `go test -race ./...`;
    - `go vet` for macOS, Linux and Windows;
    - `git diff --check`.
  - `egresslab`, as a normal user:
    - `go vet ./...`;
    - `TestMultiProxyProfileShare|TestMultiProxyGlobalStreamLimit` 30 runs under `-race`;
    - `TestMultiProxy|TestProxyStream|TestProxyCapacity` 10 runs under `-race`;
    - `go test -race ./...`.
  - All passed.

### Stream capacity accounting (Step 46A, 2026-12-02)

The helper's 32 proxy streams (queued, dialing and relaying together) were one atomic counter. They are now counted by profile too, which is the base for Step 46B's fairness. The limit stays 32 for the helper; there is no quota per profile yet.

- **`proxyStreamCapacity`** (`proxy_capacity.go`):
  - The total and a count per profile, under one mutex. `LabLifecycle.proxyCount` (an `atomic.Int32`) becomes `proxySlots`.
  - `tryAcquire(profileID)` refuses an invalid profile ID and a full helper.
  - Its release runs once: a handler that releases twice never frees a later handler's slot. A profile's entry is removed at zero.
  - `snapshot` returns a copy.
- **The slot's lifetime** is the IPC handler's, from admission until `serveProxyStream` returns. A recovered profile's old streams therefore keep its slots until they end.
- **Order in `serveProxyStream`:**
  - `validateProxyRequest` (split out of `consumeProxyRequest`) checks the request's shape first, without a slot.
  - Then the slot is taken. A full helper answers `LAB_BUSY`, and the capability stays unconsumed.
  - Then the capability is consumed.
  - Every return after that releases the slot (`defer`).
- **Tests:**
  - `proxy_capacity_test.go` (runs on macOS too):
    - 128 concurrent requests for two profiles admit exactly 32, with matching counts per profile, and leave nothing after release;
    - a stale release does not free a replacement's slot;
    - a snapshot is a copy;
    - invalid profile IDs take nothing.
  - Linux IPC tests:
    - `TestMultiProxyIndependentPlanes`: A 2 and B 2 with four streams; A 0 and B 2 after A's release.
    - `TestMultiProxyGlobalStreamLimit`: A 16 and B 16 when full; A 15 and B 17 once B takes A's freed slot, with the capability the full helper refused.
    - `TestProxyStreamAbandonedRequest`: one slot while the request waits, none once it ends.
    - `TestProxyStreamRefusals`: no slot left after each refusal.
- **Mutations: 9 of 9 caught.**
  - Capacity manager (on macOS):
    - no global limit;
    - the profile not counted;
    - a release not run once;
    - a zero entry kept;
    - a snapshot sharing the map;
    - invalid profiles accepted.
  - Handler (in `egresslab`):
    - the slot never released;
    - the capability consumed before the slot was taken: the reused capability then fails;
    - every slot charged to one fixed profile.
- **Runs:**
  - macOS:
    - `TestProxyCapacity` 100 runs under `-race`;
    - `go test -race ./...`;
    - `go vet` for macOS, Linux and Windows;
    - `git diff --check`.
  - `egresslab`, as a normal user:
    - `go vet ./...` and `go test -race ./...`;
    - `TestProxyCapacity|TestMultiProxy|TestProxyStream` 10 runs under `-race`, twice. The second time all passed. The first time, `TestMultiProxyGlobalBlock` (Step 43) failed once, with "a plane survived the block".
- **That failure** (logged in `docs/NEXT_MILESTONES.md`):
  - Alone, the test passed 200 of 200 runs on the Step 46A tree, and 200 of 200 on `fa0d3e4` without it, interleaved.
  - No path found unpublishes a plane without cancelling it first, so the cause is unknown.
  - The assertion now names the plane, and says whether it was still published and streaming.

### Independent fault and recovery (Step 45C, 2026-12-02)

Profile A's tunnel is faulted on purpose; A must recover on its own while B keeps its reservation, generation and address. The setup is Step 45B.2's: one runtime, one helper with `-experimental-dual-tunnel`, two profiles with configs that give two different addresses, two holds and two SOCKS5 endpoints. On Windows the reservation authority is that machine's own: a journal is never copied between machines.

- **Both endpoints run with recovery** (`-approve -recover -recover-ip same -recover-attempts 3 serve-endpoint <ID>`). B runs with recovery too, so that a supervisor which takes A's fault for its own would show.
- **`scripts/soak/dual-tunnel-recovery.py`** reuses `dual-tunnel-smoke.py`'s functions through `runpy`.
  - **Runtime commands:** run as root through `wsl.exe -d <distro> -u root --` (`--wsl-distro`), `limactl shell --workdir / <instance> sudo` (`--lima-instance`) or a prefix of one's own (`--root-command`, for example `sudo` on Linux). Only `ip netns list` and one `ip -n <ns> link set wg0 down` are run. The namespace must match `egresslab-lab-` and 16 hex digits.
  - **Before the fault:**
    - both holds, with the Step 45B.2 ownership checks;
    - both endpoints' credentials;
    - both namespaces present in the runtime;
    - one matching request through each endpoint.
  - Without `--approve-fault` it stops there and injects nothing.
  - **The fault:** wg0 goes down in A's namespace, once. Both endpoints are then requested all along, one request at a time each (`--interval`, default 3 s).
  - **While A recovers:**
    - the holds are read every 2 s, and a busy journal is asked again;
    - B's hold must stay identical at every read: ID, address, namespace, generation, helper epoch and runtime;
    - B must not go more than `--max-b-gap` seconds (default 90) without a matching request;
    - no request may ever be a mismatch or an unexpected transport.
    - A's faulted hold disappears, and a new one must appear and be served within `--deadline` seconds (default 300) of the fault.
  - **After:**
    - each endpoint has `--settle` (default 3) matching requests;
    - A: same profile, runtime, helper epoch (the helper was not restarted) and address; new reservation, namespace and generation;
    - B: unchanged;
    - both endpoints' credentials are unchanged;
    - A's old namespace is gone, and A's new one and B's are present.
  - It never releases, deletes or restarts anything. The CSV holds neither the addresses nor the credentials.
  - **Tested offline** with a fake controller, a fake runtime and loopback SOCKS5 and echo servers:
    - a normal recovery passes;
    - B's hold changing fails;
    - A coming back at another address fails;
    - A never coming back fails at the deadline;
    - without `--approve-fault`, nothing is injected.
- **Run it:**
  - On Windows:
    ```powershell
    python .\scripts\soak\dual-tunnel-recovery.py --controller .\services\controller\bin\egresslab-controller-lab.exe `
      --profile-a <A> --profile-b <B> --endpoint-a <EA> --endpoint-b <EB> `
      --wsl-distro Ubuntu-22.04 --approve-fault --deadline 300 --max-b-gap 90
    ```
  - On macOS:
    ```sh
    python3 scripts/soak/dual-tunnel-recovery.py --controller services/controller/bin/egresslab-controller-lab \
      --profile-a <A> --profile-b <B> --endpoint-a <EA> --endpoint-b <EB> \
      --lima-instance egresslab --approve-fault --deadline 300 --max-b-gap 90
    ```
  - Then `dual-tunnel-smoke.py --rounds 20`.
  - Teardown is Step 45B.2's: stop both endpoints, release both holds and check `generation_retired: true`, then delete the labs and stop the helper.
- **Step 45C.1 changes to the script:**
  - **Identity before the fault:**
    - `Runtime.verify_owner` reads the runtime's `helper-info` and `list-labs` through the controller, with the same runtime's flags.
    - The helper must have authorization configured, and its runtime ID, helper ID and key fingerprint must be each hold's. Each profile's one lab must be the hold's namespace, in `tunnel_configured`.
    - It runs in the checks-only mode too, and again right before the fault. By then the authority and both holds must be exactly as first read.
    - A `--root-command` other than `sudo` or `sudo -n` (native) still reads, but never injects a fault.
  - **Gaps on the monotonic clock:**
    - Each request records its phase when it starts, and its monotonic start and end.
    - `maximum_match_gap` is the longest stretch without a match since the fault, including one that already ended between two reads, and the one still running.
    - B's limit is checked in every loop and once more at the end.
  - **B at every read:**
    - `check_reservations` requires the same authority and B's hold exactly as before at every read, in all three loops.
    - Once A's new hold is seen, it must not change either.
  - **The report:** the CSV is written in `finally`, so a failed run keeps its data, and the fault itself is inside the `try`.
  - **Tests:**
    - `scripts/soak/test_dual_tunnel_recovery.py` (`python3 -m unittest discover -s scripts/soak -p 'test_*.py'`) has 7 tests:
      - a past gap not hidden by later matches;
      - the current gap;
      - no match at all;
      - matches outside the window;
      - unordered rows;
      - the runtime targets, and no target for an arbitrary root command.
    - The offline harness, now with a fake `limactl` on `PATH` and a fake controller answering `helper-info` and `list-labs`, covers:
      - a recovery that passes;
      - checks only;
      - a wrong helper epoch, refused before anything is injected;
      - B's hold changing;
      - A at another address;
      - B unreachable for longer than the limit, which fails with its CSV written;
      - an arbitrary root command, refused before the fault.
- **Results on macOS and Lima (2026-12-02):** the same build as Step 45B.2 (`services/` unchanged since `7e7ec02`, helper `b0302a95`), with both configs staged again. One helper ran with `-experimental-dual-tunnel`, and both endpoints with `-recover -recover-ip same -recover-attempts 3`.
  - **Checks only:** passed, the helper and labs owning both holds included.
  - **With `--approve-fault`:**
    - wg0 went down in A's namespace at t+0.1 s;
    - A's faulted hold was released at 4.3 s, its new hold committed at 10.5 s, and A served its address again at 15.8 s.
    - A's own traffic window found the fault ("network configuration drifted: addresses"), not the monitor.
  - **A:**
    - A's supervisor logged one attempt of three: "route replaced … same address true".
    - New reservation, namespace and generation; same profile, address, runtime and helper epoch.
    - 3 matches and 4 failures while it recovered; the longest stretch without a match was 15.3 s.
  - **B:**
    - B's supervisor logged no recovery at all, and its hold stayed identical at every read.
    - 6 of 6 matched; the longest stretch without a match was 10.1 s (limit 90 s).
  - **Both:** credentials unchanged. A's old namespace was gone, and A's new namespace and B's were present. No mismatch and no direct connection.
  - **Helper log:** one `Traffic window fault`; no monitor fault, uncertainty, containment or `LAB_BUSY`.
  - **Smoke afterwards** (20 rounds): A matched 20 of 20 and B 20 of 20; the requests overlapped and the holds were unchanged. Median 1.7 s (A) and 1.4 s (B).
  - **Teardown:**
    - both endpoints stopped;
    - A's new hold and B's hold released, both `generation_retired: true`, leaving no hold;
    - both labs deleted and the helper stopped;
    - after it: 0 namespaces, 0 tables, 0 probe and proxy processes, no socket;
    - both stages revoked.
- **Acceptance criteria on macOS: 10 of 10 met.**
  - both worked before the fault;
  - the fault touched A's namespace only;
  - A recovered without a helper restart;
  - A got a new reservation and generation, and kept its address;
  - B's whole reservation was unchanged, and B did not recover;
  - no mismatch or direct connection;
  - both endpoints worked after the recovery;
  - the teardown left nothing.
  - Windows: not run yet.

### Real dual-tunnel runtime (Step 45B.2, 2026-12-02)

This is the first real run of the multi-profile path: two profiles, two VPN configs and two holds, in one WSL2 runtime with one helper started with `-experimental-dual-tunnel`. It is not run through two copies of `windows-wsl.ps1`, since each of them starts and stops its own helper.

- **Procedure** (the guide's):
  - Build every binary from one commit.
  - Install it only once the old holds are released and the old helper has stopped. The signing key, the vault and the reservation authority are kept.
  - Stage profile B's config while no helper runs.
  - Start the helper with the flag; it logs `EXPERIMENTAL: dual-tunnel runtime enabled; maximum 2 tunnels` (since Step 46C.1, `EXPERIMENTAL: multi-tunnel runtime enabled; maximum 2 tunnels`).
  - Create, connect, probe and reserve A, then B beside it.
  - Check the two holds: same runtime and helper epoch, different namespaces, generations and addresses, one authority.
  - Serve the two saved SOCKS5 endpoints (1080 and 1081) without `-recover`, then run the smoke script.
  - Read `ip netns list`, `nft list tables` and `list-labs`, never inside a live namespace. Expect two namespaces, two underlay tables and two `tunnel_configured` labs.
  - Teardown: stop the endpoints, then release both holds; both receipts must say `generation_retired: true`. Only then delete both labs, and stop the helper last.
  - On `LAB_BUSY`, read the state and repeat only what did not happen. Preparation unconfirmed, `STATE_UNCERTAIN` and `EGRESS_IP_COLLISION` are not retried or bypassed.
- **`scripts/soak/dual-wsl-smoke.ps1`** tests both endpoints at once, and starts, stops and reserves nothing.
  - **Before:**
    - exactly one hold per profile;
    - the same runtime and helper epoch, different namespaces, generations and addresses;
    - two different listeners on 127.0.0.1, with hex credentials.
  - **Requests:**
    - Two jobs send their rounds 5 s apart, alternating `api4.ipify.org` and `ifconfig.co/ip`.
    - curl's config, credentials included, goes in on stdin (`-q --config -`), never on the command line, and `noproxy = ""` overrides `NO_PROXY`.
    - The connection must be to the endpoint's own listener (`remote_ip` 127.0.0.1 and its port), and the body must be the profile's reserved address.
    - A mismatch or an unexpected transport stops the run at once.
  - **After:**
    - every request matched;
    - at least one request of A overlapped one of B;
    - both holds are unchanged (ID, address, generation, helper epoch).
    - The results go to a CSV in `%TEMP%` (`-OutFile`).
  - **Changed from the guide:**
    - the command output is joined before `ConvertFrom-Json`, as `windows-wsl.ps1` does for Windows PowerShell 5.1;
    - the hold helper's parameter is not named `$profile`, which is an automatic variable;
    - the CSV is written to `%TEMP%` rather than into the repository.
  - **Checked here:** curl's behaviour on macOS through a local SOCKS5 server with username/password authentication:
    - the config is read from stdin with `-q`;
    - `remote_ip`/`remote_port` are the proxy's;
    - the body and the write-out line come apart as the script parses them.
  - **Not executed:** PowerShell is not installed here.
- **Results on Windows (2026-12-02, at `91a958b`):** passed. See "Tests on Windows and WSL2 at `91a958b`".
  - A matched 20 of 20 and B 20 of 20, and the requests overlapped.
  - Median 2.4 s (A) and 1.2 s (B), at most 10.9 s and 7.5 s.
- **`scripts/soak/dual-tunnel-smoke.py`** has the same checks, using only the Python standard library and the system's curl, so one script serves macOS, Linux and Windows.
  - Arguments: `--controller`, `--profile-a/-b`, `--endpoint-a/-b`, `--rounds`.
  - Added for testing: `--gap`, `--timeout`, `--source` and `--out`.
  - Proxy variables are removed from curl's environment.
  - A mismatch or an unexpected transport stops both workers.
  - The CSV holds neither the addresses nor the credentials, and nothing prints them.
  - **Tested offline** with a fake controller, two loopback SOCKS5 servers and two echo servers:
    - correct routing passes;
    - a proxy returning the other profile's address fails on the first mismatch and stops the other worker;
    - a connection to anything but the endpoint's own listener is `unexpected-transport`.

#### macOS and Lima run (2026-12-02)

The controller ran natively on macOS. The helper ran in `egresslab` with `-experimental-dual-tunnel`, built from `7e7ec02` (`GOARCH=arm64`, helper `b0302a95`). The reservation authority was the Mac's own.

- **Before the run:**
  - no hold, and no helper or leftovers in either VM;
  - profile B (`profile_3b12e9450758a345`, config JP-FREE-25) was still bound to `egresslab-b`. That VM's alpha.4 helper was started for a moment with the lab lifecycle only, `unbind-profile` ran there, and the helper was stopped again;
  - the build was installed while no helper ran and no hold existed;
  - both configs were staged through `/dev/shm`. The configs were A = `profile_98e0aaeb5ef3564c` (CA-FREE-29, endpoint `proxy_39727e2729b61981` on 1080) and B (endpoint `proxy_c4d944d38730fbf5` on 1081).
- **Tunnels:**
  - The helper logged `EXPERIMENTAL: dual-tunnel runtime enabled; maximum 2 tunnels`.
  - A then B: create, connect, probe, reserve. Each first probe right after the connect answered `EVIDENCE_UNAVAILABLE` (`cloudflare_trace`: `HTTPS_NO_ANSWER`), and the next one, 5 s later, passed.
  - No `LAB_BUSY`, uncertainty or collision.
  - Both holds were prepared, with the same runtime, helper epoch and authority, and different namespaces, generations and addresses.
- **Smoke** (`dual-tunnel-smoke.py --rounds 20`, both endpoints without `-recover`):
  - A matched 20 of 20 and B 20 of 20, with no mismatch, unexpected transport or failure;
  - the requests overlapped;
  - both holds were unchanged;
  - median 1.8 s (A) and 1.5 s (B), at most 11.2 s, over 2 min 48 s;
  - the helper log has 19 healthy monitor checks and no fault, uncertainty, `LAB_BUSY` or containment.
- **Kernel during the run:** two namespaces, two `egresslab_ul_` tables, and two labs `tunnel_configured`. This was read from outside the namespaces only.
- **Teardown:**
  - both endpoints were stopped;
  - both releases came back with `generation_retired: true`, leaving no hold;
  - both labs were deleted and the helper stopped;
  - after it: 0 namespaces, 0 tables, 0 probe and proxy processes, no socket;
  - both stages were revoked, as they were before the run.
- **Left as it is:**
  - `egresslab` keeps the `7e7ec02` build, and `egresslab-b` alpha.4;
  - profile B is now bound to `egresslab`, as its lab was made there.

**Acceptance criteria: 10 of 10 met.**
  - same runtime and helper epoch;
  - separate namespaces and generations;
  - two different public addresses;
  - 20 of 20 for each of A and B;
  - requests that overlapped;
  - no connection outside the SOCKS5 listeners, checked on every request;
  - reservations unchanged;
  - both generations retired;
  - no kernel resources left.

### Health-aware admission and an experimental dual-tunnel runtime (Step 45B.1, 2026-12-02)

This step opens the two-tunnel limit outside the test fixtures, behind a flag. It first fixes the problem Step 44B left open: a waiting topology operation could hold another profile's monitor check off until that profile's health expired.

- **Monitor beside a waiting operation:**
  - New `tryMonitorReader` (`topology_admission.go`) and mode `profileOperationMonitor` (`profile_operation.go`).
  - Another profile's check (`monitorProfilePreparedOnce`) takes the read lock beside a waiting ticket, never beside an admitted one. It still takes its profile's guard and checks its health as before.
  - The waiting operation's own profile's check does not enter: it has nothing to protect, and would hold the guard the operation needs. This narrows the spec's rule after the review below; the ticket now records its profile.
  - Every other shared operation, the lease mode's candidate, preparation and release included, is still refused during the wait.
- **Health before a topology change** (`topology_health.go`, `checkTopologyHealthLocked`):
  - **When:** once a topology operation is admitted with more than one slot, after the lost-ownership check and before anything else.
  - **What:** it answers `LAB_BUSY` ("another profile's monitor check must run first") while another profile's prepared lease has health no longer fresh, a check due (`monitorDueLocked`), or less than 35 s left (the check's 30 s budget and a 5 s margin).
  - **Not affected:**
    - the caller's own profile;
    - a helper-wide block, so teardown stays possible;
    - the health TTL (60 s), which does not change.
  - **Side effects:** nothing is consumed or changed, and the ticket is released. A divergent registry requests containment.
- **Runtime:**
  - `NewExperimentalDualTunnelLifecycle` (`generation_probe.go`) sets two slots before the lifecycle is published.
  - The helper flag `-experimental-dual-tunnel` selects it.
  - `validateExperimentalDualTunnel`, at the very start of `run()`, refuses the flag without the key, lifecycle, vault, tunnel, `-enable-multi-probe` (not `-enable-probe`) and `-enable-proxy`.
  - The startup log says `EXPERIMENTAL: dual-tunnel runtime enabled; maximum 2 tunnels`.
  - The default constructors keep one slot, and no launcher or service passes the flag.
- **Tests:**
  - `topology_health_test.go`, the spec's two tests:
    - a monitor renews A's health while B's teardown waits, and the teardown then completes without touching A;
    - a teardown beside A's due check is refused without a change, then goes ahead after A's renewal.
  - Added in the same file:
    - **Capability:** a create refused for A's health keeps its capability, and succeeds after the renewal.
    - **Each refusal on its own, at a chosen moment:**
      - 36 s and 35 s left pass, 34 s is refused;
      - not fresh (before its check), due, and expired are refused;
      - a second before due passes;
      - the own profile passes.
    - **Own profile:** A's own teardown goes ahead with A's check due.
    - **Block:** a teardown under a helper-wide block goes ahead with A's health expired.
    - **Admitted writer:** with A made due once the writer is admitted, the monitor does not run beside it (a gated delete), and its probe is not called.
    - **Admission unit:** `tryMonitorReader` refuses a running ticket even with the coordinator released, and refuses the waiting ticket's own profile.
    - **Own monitor:** A's check waits while A's teardown waits, and B's check runs.
    - **Connect capability:** a connect refused for A's health keeps its capability.
    - **Recheck:** due at its recheck, long before the routine check.
    - **One slot:** a sealed lab's teardown beside a due lease, no health read.
    - **Divergent registry:** containment requested.
    - **Constructors:** one slot by default, two in the experimental one.
  - `TestTopologyOperationWaitsForReader` (44B) now also admits the monitor mode beside a waiting writer.
  - `TestExperimentalDualTunnelFlagRefused` (Linux) goes through `run()`:
    - each missing prerequisite (no key, lifecycle, vault, tunnel, V2 probe or proxy, or the single probe instead) is refused with the validation's own message;
    - the full setup passes it.
  - No existing test changed its result: the full helperipc suite passed on Windows and in WSL right after the health check was wired.
- **Mutations: 20 of 20 caught.**
  - **Admission:** the running check dropped; the own-profile refusal dropped; the monitor treated as an ordinary reader; the monitor mode using `tryReader`; the monitor check back in the lease mode.
  - **Lifecycle:** the health hook removed, or applied with one slot.
  - **Health check:**
    - each of the three conditions removed, or `monitorDueLocked` replaced by the routine `due`;
    - the margin dropped; `<` as `<=`;
    - the own-profile skip, the block exemption or the nil-lease skip removed;
    - containment not requested.
  - **Runtime:** the constructor without its two slots; the flag validation without its proxy or key condition (Linux).
- **Runs (WSL, as `awwh9`, as specified):**
  - `-race`: `TestTopologyHealth|TestExperimentalDualTunnel` ×100; `TestTopology|TestConcurrentMonitor|TestMultiProfile|TestMultiProxy` ×20; `./cmd/egresslab-helper`; `./...`.
  - `go vet ./...`.
  - Windows: `go test ./...`, and `go vet` for Windows and Linux.
- **Build:**
  - `go build -trimpath ./cmd/egresslab-helper` gives `4b605d8a`, and its `-h` lists `-experimental-dual-tunnel`.
  - It was not installed. WSL still runs helper `8874ad82`, and no helper was started with the flag.
- **Review** (a separate agent; Codex's configured model is not available to the account):
  - No bug that blocks the change, no deadlock, and no break of Step 44B's rules. The health check comes before anything is consumed or changed, and its reads are ordered by the exclusive lock.
  - Fixed from it:
    - the own profile's check competing with its waiting teardown;
    - the admitted-writer test, which could not fail;
    - the missing recheck and connect cases;
    - stale comments, the `LAB_BUSY` message ("every managed tunnel slot is held"), and the one-tunnel statements in `PRIVILEGED-HELPER.md`.
  - Left as they are:
    - the startup log line comes before later checks that can still refuse the start;
    - the lifecycle switch's experimental case has no test, since it needs a real start.
- **Now reachable with the flag, as specified and unchanged:**
  - Other profiles' running streams pause while a topology operation waits.
  - A release during a wait drops its streams, gives up after 5 s with `LAB_BUSY`, and keeps its hold.
  - The health check is at admission only.
  - A foreign check that keeps answering softly holds topology operations off while it lasts. Each retry still takes a ticket and waits before it is refused.
  - Older items written for one slot: the cleanup gap under a late containment, the window's lookup by reservation, and policy reads blocked by another profile's faulted lab (in `NEXT_MILESTONES.md`).
- **Not done:**
  - No run of two real tunnels; that is Step 45B.
  - The soak scripts still manage one helper per tunnel.

### Real-kernel concurrent isolation (Step 45A, 2026-12-02)

`TestManagedTunnelRegistryRealKernel` now ends with two more parts (`managed_concurrent_real_linux_test.go`), on the same two synthetic tunnels. There is no VPN provider, no Internet and no application traffic.

- **`testRealConcurrentWindows`:**
  - Synthetic sticky addresses are set on both tunnels.
  - A wrong generation and a wrong address are refused first (`ErrManagedTunnelUncertain`); no gate opens and A still verifies.
  - Then both real nftables gates open at once, each through `WithTrafficWindow` with its own UID. Each window reads its namespace's ruleset: its own UID's gate verifies, and the other UID's does not.
  - With both open:
    - a second window for A answers `ErrTrafficGateBusy`;
    - the manager's write lock cannot be taken.
  - A's window ends, and A is cleaned up while B's gate stays open. B's gate verifies again just before it closes.
  - At the end: A is untracked and sealed, B is the same tunnel with the same generation, and it verifies.
- **`testRealConcurrentCleanup`:**
  - A and B are cleaned up at the same time.
  - A wrapper on `manager.run` holds each real `ip -n <lab> link del dev wg0` until both have arrived. Every command still runs on the kernel.
  - Afterwards both are untracked and sealed, and no underlay table is left.
- **Where it ran:** a new WSL distribution, `egresslab-kernel` (Ubuntu 22.04, root only, with `nftables` 1.0.2 and `wireguard-tools`). It has no vault, key, profile or helper.
  - **It isolates less than it seems.** `readlink /proc/self/ns/net` gives the same `net:[4026531840]` in `egresslab-kernel` and `Ubuntu-22.04`, and the kernel is the same. WSL2 distributions share one kernel and one root network namespace; only mounts, PIDs and UTS differ.
  - So the test's underlay tables and WireGuard links are visible from `Ubuntu-22.04` too. Its helper was stopped (after the soak below) and its precheck was clean before and after.
  - The test binary was built with `-race` in `Ubuntu-22.04` as `awwh9` (`go test -race -c`), then copied to `/root` in `egresslab-kernel`.
- **Results:** 1, then 10, then 50 runs, all passed, each run in 3.2–3.5 s.

  | Measure (50 runs) | min | median | max |
  |---|---|---|---|
  | both gates open | 96 ms | 112 ms | 140 ms |
  | A's cleanup beside B's window | 162 ms | 189 ms | 223 ms |
  | B's window, open to close | 500 ms | 566 ms | 635 ms |
  | concurrent retirement after both link deletes arrived | 229 ms | 287 ms | 340 ms |

  A gate lives 10 s, and a window's work must end 1 s before that, so B's window keeps more than 8 s of margin.
- **Kernel inventory:** before the runs and after all 61 runs, in both distributions:
  - `ip netns list`: none in either;
  - `nft list tables`: none;
  - `ip -details link show type wireguard`: none;
  - no helper process.
- **Acceptance (10 items), each checked by an assertion of the test:**
  - two WireGuard tunnels in one Linux VM (one WSL2 kernel);
  - a distinct fwmark, underlay table and generation;
  - two gates open at once;
  - a wrong generation or address opens nothing;
  - no second window in one namespace;
  - A's cleanup finishes while B's gate is open;
  - B's gate and configuration unchanged;
  - both cleanups reach the link deletion;
  - both namespaces sealed again;
  - no kernel resource left.
- **Review** (a separate agent; Codex's configured model is not available to the account):
  - No bug found.
  - **Kept as specified:** three assertions follow from earlier ones:
    - the other UID's gate refused;
    - both namespaces seen;
    - B's generation unchanged.
  - **A known gap:** a real `ip link del` cancelled after the kernel removed the link leaves the tunnel tracked with its link "not found". The test's own cleanup then stops, leaving the namespace and the underlay table for `egresslab-lab-recover`. The cancel could come from a 5 s cleanup context, or a `t.Fatal` during a cleanup. It did not happen in 61 runs.
  - Fixed: the outer test's header no longer says that no traffic is authorized.
- **Not done:**
  - No mutation testing against the real kernel. A broken cleanup run as root could leave tables, and those may not be force-deleted.
  - Not run on Lima.
  - The distribution `egresslab-kernel` is still installed.

### Untouched connect refusals: `UNDERLAY_UNAVAILABLE` (2026-12-01)

The tunnel MTU fix (`e1933a3`) left one regression open. A connect whose route lookup failed answered `STATE_UNCERTAIN` and faulted the lab, and the controller's recovery stopped there for good. A failed endpoint resolution was handled the same way. Both come before any kernel change.

- **Agent:** `connectConfigLocked` wraps those two failures, and only them, in `ErrManagedUnderlayUnavailable`:
  - endpoint resolution (`ErrEndpointResolution`);
  - the derived MTU (`ErrManagedUnderlayMTU`).
- **Helper:**
  - The runtime's adapter (`adaptConnectError`, newly split out so it can be tested) maps that mark to `helperipc.ErrUnderlayUnavailable`. An unmarked endpoint or MTU error is not mapped.
  - `connectTunnelLocked` treats it like `ErrStageNotFound`: the attempt is retired and the lab goes back to `sealed`.
  - It answers the new code `UNDERLAY_UNAVAILABLE`. A failed retirement still answers `STATE_UNCERTAIN`.
  - The capability is consumed, as it is for a stale stage.
- **Controller:** `labruntime` knows the code, so it is no longer read as `INTERNAL`. `recoveryTerminal` leaves it out, so the recovery drops the attempt's lab, waits its backoff and makes the next attempt.
- **Mixed versions:** the fix needs the helper, `egresslab-helperctl` and the controller updated together.
  - An older controller reads the unknown code as `INTERNAL`. Its connect step (`tunnel.go`) turns `INTERNAL` into `STATE_UNCERTAIN`, which is terminal, so it stops as before; the lab is in fact sealed.
  - An older `egresslab-helperctl` beside a new helper does the same: it prints `INTERNAL`.
  - An older helper still answers `STATE_UNCERTAIN`.
- **Labels:**
  - Lasting conditions are also labelled "try again": an underlay MTU under 656, or a DNS answer in a refused range. The recovery then spends its attempts on them, each with a new lab that it deletes.
  - The operation's 80 s ending during the lookup reads as `UNDERLAY_UNAVAILABLE` too.
  - Both are still true refusals before any change.
- **Tests:**
  - Agent: a failed lookup and a failed MTU derivation carry the mark. A link-add failure after the lookup does not (`TestManagedTunnelLaterFailureIsNotUnderlay`).
  - Helper:
    - `TestAdaptConnectError` (Linux): the mark maps, and plain endpoint, MTU or uncertain errors do not;
    - `TestUnavailableUnderlayLeavesLabSealed`: the code, a sealed lab, a free slot, no block, then a connect that succeeds;
    - the IPC test reads the code through the client.
  - Controller:
    - `TestServeEndpointRecoveryRetriesAnUnavailableUnderlay`: the first attempt's connect is refused; its lab is deleted and the second attempt reserves;
    - `TestDecodeFailure` keeps the code.
- **Mutations: 10 of 10 caught.**
  - Agent: the resolution or the MTU error left unmarked; a link-add failure after the lookup marked.
  - Adapter (Linux): the mark not mapped; a plain resolution error mapped.
  - Helper: the lifecycle branch gone; `labCode` without the code; the client's `knownCodes` without it (`TestTunnelIPCCodes`).
  - Controller: `helperCodes` without it; the code made terminal.
- **Runs:**
  - Windows: `go test ./...` for both modules, and `go vet` for Windows, Linux and macOS.
  - WSL: `-race ./...` for both modules.
  - No real run: the binaries installed in WSL do not contain this change.

### Topology admission and teardown priority (Step 44B, 2026-12-01)

With several tunnel slots, create, connect, disconnect and delete took `LabLifecycle.mu` with `TryLock`. They answered `LAB_BUSY` whenever any profile held it shared, so overlapping checks, probes and windows could keep them out indefinitely (an open item from Step 42). The controller side is Step 44A.

- **Admission** (`topology_admission.go`):
  - At most one topology ticket exists, waiting or admitted. While it exists, `tryReader` and `tryWriter` refuse.
  - A teardown replaces a waiting build. Nothing replaces an admitted writer or a waiting teardown. Every other request gets `LAB_BUSY` at once, so there is no queue.
  - Tickets are never reused, so an old waiter's `end` cannot remove its replacement.
- **Wait** (`lockTopologyOperation`, `topology_operation.go`):
  - Before the wait:
    - shutdown, lost ownership, a teardown's capability, missing lab or other namespace, and a build's creation block;
    - a build's capability, checked with `Check` (it is consumed after admission, as before);
    - a build's refusals that the lock would not change (`precheckTopologyBuild`): every slot held, a lab that exists; for a connect, no lab, another namespace, a tunnel already there, or no slot to claim. Each is checked again under the lock. Two things are not read before the wait:
      - a faulted state, which a probe shows for a moment;
      - the lab count, which can include another profile's create that later rolls back. `LAB_LIMIT` is terminal for the controller.
  - The ticket polls every 20 ms for the profile's guard and then the exclusive lock. A build waits up to 20 s, a teardown up to 35 s.
  - On every pass, these end the wait at once: the operation's context, the server's context, shutdown, lost ownership, a creation block (builds only), and a lost ticket.
  - A build that had to wait gives up with `LAB_BUSY` once less than 10 s of its capability is left (`topologyCapabilityReserve`, for the preflight and the consumption). The time is measured on the monotonic clock from the request's arrival. A build admitted on its first try is never refused for this.
  - The wait spends the operation's 80 s, and the response deadline is unchanged.
- **Callers:**
  - `execute` wraps `executeWithAdmission(admissionCtx, ctx, …)`. The server passes its own context for admission and `labCtx` for the operation.
  - The shared paths take `tryReader`: profile operations, `snapshot`, `readMultiProbePolicy` and `resolveTrafficWindowState`. The exclusive branch of the profile lock takes `tryWriter`.
  - The containment's finalization, the monitor's divergence check and `Close` keep taking `LabLifecycle.mu` directly.
- **One slot:** unchanged, and no ticket is taken. Nothing outside tests raises `maxSlots`, so this step has no path a real run on WSL or Lima could exercise yet; none was made.
- **Where it differs from the spec:**
  - Shutdown and lost ownership are checked before the authorization and ownership checks, as `execute` did. A delete for a missing lab under quarantine still answers `STATE_UNCERTAIN`, not `LAB_NOT_FOUND`.
  - The waits are package variables, so a test can shorten them.
  - **A capability running out during the wait answers `LAB_BUSY`, not `AUTHORIZATION_DENIED`.** The spec polled `Unexpired` and refused with `AUTHORIZATION_DENIED`. The controller's recovery treats that code as terminal (`recoveryTerminal`), and retries `LAB_BUSY` with a new capability. Before this step, the same contention gave an immediate `LAB_BUSY`. Two further reasons:
    - `MaxTTL` is 30 s against a 20 s wait, so a build admitted late could still expire in its preflight.
    - `Unexpired` is also false while the wall clock reads behind, which the Lima VM does every 30 s.
  - **Builds are pre-checked like teardowns.** Without it, a build that was sure to be refused (every slot held, for one) held off every other profile for up to 20 s before answering. The controller retries `LAB_BUSY` every 250 ms for 45 s, so that would repeat.
- **Tests** (`topology_admission_test.go`, `topology_operation_test.go`, `topology_operation_linux_test.go`):
  - Admission:
    - readers drain;
    - teardown priority, no queue, and a running build kept;
    - an old waiter leaves the new ticket.
  - Lifecycle:
    - the spec's test, plus every shared mode and `ListLabs` refused while a writer waits;
    - a teardown replaces a waiting build, whose capability survives;
    - no preemption of a running teardown or a running build;
    - cancellation, by the server and by the operation, frees the ticket and the guard;
    - the bounded wait;
    - a waiting build whose capability runs low answers `LAB_BUSY`, reaches nothing and keeps its capability, which a free lock then admits;
    - a connect waits for its own profile's guard with `l.mu` free, and keeps its capability when a teardown replaces it;
    - with every slot held, a create, a second connect and a connect of a sealed lab are refused at once;
    - containment, and a creation block for a build, end a wait; the last reader then finalizes;
    - shutdown while a writer waits;
    - one slot refuses at once;
    - another profile's lab and tunnel are left alone;
    - the policy read and the window routing are refused while a ticket waits;
    - the safety operations still go through;
    - refusals come before any wait, the builds' ones included (lab exists, no lab, another namespace).
  - Server (Linux): the server's shutdown ends a wait while `labCtx` lives on.
- **Existing tests:** none slowed. The slowest helperipc tests take as long as at HEAD (6.0–6.3 s, the 6 s window hold).
- **Mutations: 38 of 38 caught.**
  - Admission: each of the three supersede conditions, `end` without its check, `tryReader` and `tryWriter` without the ticket, `tryAdmit` without the ticket check, and `running` never set.
  - Wait:
    - no lost-ownership check, no creation-block check;
    - shutdown read as busy, no ticket check;
    - the ticket or the guard not given back;
    - the release not ending its ticket;
    - `VerifyAndConsume` in place of `Check`;
    - the teardown's capability, lab and ownership checks gone, the build's `Check` gone, the early lost-ownership check gone;
    - the capability reserve gone, checked before the first try, or computed without the reserve;
    - the build pre-check gone, or its slot, exists, lab and ownership, or claim check gone.
  - Callers:
    - the topology path with one slot;
    - the server passing `labCtx` twice;
    - `snapshot`, the shared profile lock, the exclusive profile lock, the policy read or the window routing back on `l.mu`;
    - the finalization or the divergence check behind the ticket.
  - The early creation-block check survived until the pre-check came after it. Without it, a blocked create for a profile with a lab answered `LAB_EXISTS` instead of `STATE_UNCERTAIN`; that case is now tested.
  - The first run found four survivors: a running build preempted, `tryWriter`'s ticket check, `running` never set, and the exclusive profile lock. Three more came from the checks before the wait. Tests were added for each.
  - The review's fixes then replaced the expiry poll, so that mutation is gone, and added eight.
- **Runs:**
  - Windows: `go test ./...`, `go vet` for Windows, Linux and macOS, gofmt and `git diff --check`.
  - WSL as `awwh9`: `-race` on `TestTopology` ×100, the coordination, profile-operation, concurrent-monitor, multi-profile and containment tests (32) ×20, `-race ./...`, and `go vet ./...`.
- **Review:**
  - Codex did not run. It is logged in, but the model in its config is not available to a ChatGPT account.
  - A separate agent reviewed instead. It found no bug against the stated rules: no deadlock, no leaked ticket or guard, no capability consumed on a refused path, no unbounded wait, no wrongful preemption.
  - Fixed from it:
    - a capability running out in the wait, and a wall clock reading behind, gave the terminal `AUTHORIZATION_DENIED`;
    - builds sure to be refused waited first;
    - a test assertion that could not fail;
    - the expiry test never checked that a ticket was taken;
    - the guard path and connects were untested.
  - Recorded, not changed:
    - another profile's tunnel can fault after a long wait, even one that never runs;
    - other profiles' streams pause;
    - a release during a wait drops its streams and keeps its hold.
  - Left as they are:
    - the single-slot path now also refuses once the server's context has ended (the spec's check), which `Close` would have followed anyway;
    - a disconnect of a lab with no tunnel gets teardown priority.
- **Open** (in `NEXT_MILESTONES.md`):
  - another profile's monitor health during a long wait;
  - every shared operation answering busy during the wait, other profiles' streams paused, and releases past 5 s;
  - the budget left after a wait.

### Real run on Windows and WSL2 at `99a1868`, and the tunnel MTU from the underlay (2026-12-01)

The first real run on WSL2 since the modules moved to `go 1.26` (`f300ec1`). The alpha.4 runs on Lima had passed; the Windows and WSL archives had never run.

- **Tests first, all passed:**
  - Windows (toolchain Go 1.26.11): `go test ./...` and `go vet ./...` for both modules, and vet for Linux and macOS.
  - WSL, as a normal user (Go 1.27.4):
    - vet and `go test -race ./...` for both modules;
    - `TestRecovery|TestServeEndpoint` 10 runs under `-race`;
    - `TestMultiProxy|TestConcurrentMonitor|TestMultiProfile|TestMultiLease|TestProxyStream` 5 runs.
- **Runtime:** `99a1868` built on Windows (`-trimpath`, `CGO_ENABLED=0`) into `/usr/local/bin`, with the controller from the same commit. The `c5b661f` set is in `/root/egresslab-bin-backup-c5b661f`.
- **HEAD could not verify egress here.**
  - Two soak starts stopped at `probe-egress-multi`, before any hold. All 8 probes failed with `cloudflare_trace` `HTTPS_NO_ANSWER`. The first start never retried, because of the script bug below.
  - A/B on the same machine, minutes apart, without a hold:

    | Runtime | Probe |
    |---|---|
    | `c5b661f` | verified at once |
    | HEAD's helper, `c5b661f`'s worker | verified |
    | HEAD's worker built with `godebug tlsmlkem=0` | verified |
    | HEAD as built | failed again |

  - Why the worker: under `go 1.23` the binaries carried `DefaultGODEBUG=…tlsmlkem=0…`. Under `go 1.26`, Go's TLS offers X25519MLKEM768 by default, and the ClientHello grows to about 1.5 KB.
  - What was measured:
    - The VM's `eth0` has MTU 1360, and `wg0` had 1420. A full-size inner packet is 1480 bytes once encrypted, so the root namespace must fragment it.
    - A capture on `wg0` showed:
      - SYN MSS 1380, and Cloudflare's 1460;
      - the ClientHello's first 1368-byte segment, a 1420-byte packet, sent five times and never acknowledged;
      - its 115-byte tail SACKed.
    - The capture used a packet socket opened in the lab; the process went back to its own namespace.
    - Small packets passed, so the old ClientHello had worked. At 1280, everything passed (below).
  - The likely mechanism is lost fragments of the encrypted packet on the host's path. It is not proven.
    - A second capture, with the unfixed helper, recorded ICMP on `wg0` too. A packet socket sees packets before nftables. No "fragmentation needed" came back, so a smaller hop past the VPN server that signals back is not what happened.
    - The lab firewall accepts established TCP only, and would drop such ICMP anyway. Logged in `docs/NEXT_MILESTONES.md`.
    - At that moment the VPN server sent 1260-byte echo requests to the tunnel address, which the lab drops.
    - The only fragment test, fragmented pings from the VM to 1.1.1.1, were all lost. Cloudflare may drop those itself, so the test proves nothing.
  - The controller's DNS over HTTPS also sends a Go 1.26 ClientHello through the tunnel, to 8.8.8.8. In the soak with the patched worker, 9 of the 10 failed requests were isolated DNS failures: TLS handshake timeouts and streams closed under them. Four came at the start and five after the recovery.
  - Not explained: a 3 KB request header, and a Go client's ML-KEM hello, both went through the proxy to `api4.ipify.org` and `ifconfig.co` before the fix.
    - Those hosts advertise MSS 1400 (Cloudflare 1460, Google 1412), so the advertised MSS does not explain it.
    - Perhaps the relay writes in pieces small enough for `TCP_NODELAY` segments. A capture of a proxied flow, which needs a hold, would tell.
- **The fix** (`managed_tunnel_mtu.go`): a config without an MTU gets one derived as wg-quick does, in `connectConfigLocked`.
  - When: after the endpoint is pinned and the link name and fwmark are drawn, before the tunnel is tracked and before any kernel change.
  - The lookup is `ip -4 -json route get <endpoint> mark <mark> ipproto udp dport <port> uid 0` in the root namespace, routed as WireGuard's own socket.
  - The value is the device's MTU (`ip -json link show dev <dev>`), or the route's own `mtu` metric if lower, less 80. It is capped at the former default of 1420.
  - Refused with `ErrManagedUnderlayMTU`, before anything is created or reserved:
    - an unreadable or failed lookup;
    - a metric in an unknown form;
    - a device that answers under another name;
    - a result under 576.
  - A config's own MTU is kept, and no lookup is made. The planned MTU is then set and verified as before.
  - Here `wg0` gets 1280 and MSS 1240. HEAD's unmodified worker verified at the first probe, with the ClientHello acknowledged at once.
- **Tests** (`managed_tunnel_mtu_test.go`). The fake kernel answers the root lookups in the shape iproute2 5.15 printed in WSL.
  - Derived values: 1500 → 1420, 1360 → 1280, 9000 → 1420, another device, a route MTU below and above its device's, a learnt path MTU (`expires`), another metric only, and 656 → 576. Each case checks the lookup's exact arguments, and that the tunnel verifies.
  - A hostname is looked up at its pinned address.
  - A config's MTU skips the lookup.
  - Twelve refusals, each with no mutation, no table and nothing tracked.
  - Invalid input to the lookup is refused.
  - Two tunnels each look up with their own mark (registry fixture).
- **Review.** Codex could not run: its login token had expired. A separate agent reviewed instead.
  - Taken:
    - the lookup did not route as WireGuard's socket (`ipproto udp dport <port> uid 0` added);
    - a route MTU above its device's (now capped at the device's);
    - six test gaps.
    - It also confirmed against iproute2 5.15 and 6.8: the `metrics` shape is `[{"mtu":N}]`, and a locked MTU prints as a plain number.
  - Logged in `docs/NEXT_MILESTONES.md`:
    - a failed lookup ends a recovery, like a failed endpoint resolution;
    - the MTU is read once, and from the first hop only;
    - a learnt path MTU counts.
- **Mutations, 19: all caught.** Run on Windows, where the agent tests run.
  - No derivation, or a config MTU replaced.
  - No cap, or an overhead of 60.
  - No floor, or a floor off by one.
  - The route MTU ignored, or not capped by its device's.
  - A metric error ignored, or its object form accepted.
  - The lookup without the mark, without `uid 0`, with another port or with another address.
  - Always `eth0`, or a device's name not compared.
  - Several routes accepted.
  - The derivation's error ignored.
  - No input guard.
- **Real soaks.** Each ran 30 min, with `wg0` down at 10 min and 3 recovery attempts.

  | Run | Runtime | Requests | Recovery |
  |---|---|---|---|
  | `run-20261201-1924-99a1868-nomlkem` | HEAD, worker with `tlsmlkem=0` | 106 of 116 matched, 0 mismatched, 10 curl 97 (one at the fault, nine DNS) | about 5 s, attempt 1 of 3, same address |
  | `run-20261201-2003-mtufix` | HEAD with the first fixed helper, unmodified worker and controller | 115 of 116 matched, the one failure at the fault; no DNS failure | about 15 s, attempt 1 of 3, same address |
  | `run-20261201-2334-mtufix-8874ad82` | HEAD with the final fixed helper `8874ad82` | 115 of 116 matched, the one failure (curl 97) 6 s after the fault | about 20 s, attempt 1 of 3, same address |

  - In the second run:
    - the latency median was 2.9 s and p95 7.0 s, against 3.1 s and 8.9 s;
    - the monitor counted 81 healthy checks, no soft check and no fault;
    - the clock stepped 54 times, never by more than 1 s.
  - Both released their holds with `generation_retired: true`.
  - The journal grew from 25,268 to 28,622 to 31,974 bytes. `state.json` and the authority were unchanged; `runtimes.json` changed only its binding's `updated_at`.
  - Nothing was left over.
  - The download cut by the fault kept draining for about 6 minutes, then ended with curl 56: the slow-client finding again.
  - The final helper (`8874ad82`, with the review changes) verified at the first probe without a hold.
  - Its own soak (`run-20261201-2334-mtufix-8874ad82`, 2026-12-01 23:34 to 00:04):
    - **Clock:** the WSL clock stepped +1.0 to +1.1 s every 33 s throughout, 54 steps. The checks still held: 81 healthy, 4 soft (a source without an answer), 4 clock refusals, and only the injected `monitor_fault`.
    - **Latency:** median 2.9 s, p95 9.9 s.
    - **Recovery:** in one attempt. The faulted hold was released, and the new hold got the same address.
    - **Teardown:** the hold was released with its generation retired. The journal grew from 31,974 to 35,326 bytes; `state.json` and the authority were unchanged. No hold, namespace, table or process was left, and the precheck was clean.
    - **Soak script:** the new `: CODE:` regex was not exercised. The probe answered at the first try, so no coded error was logged.
- **Soak script** (`windows-wsl.ps1`):
  - The error code came from `-match '([A-Z_]{6,})'`, which ignores case. Every failure read "controller", so the probe's retry on `EVIDENCE_UNAVAILABLE` never ran.
  - It now takes `: CODE:` with `-cmatch`. An uncoded error such as `RTNETLINK answers` is logged as `error`.
- **Installed now:** HEAD's runtime with the fixed helper `8874ad82` and HEAD's worker `ec201d0a`.

### Contention-aware recovery in the controller (Step 44A, 2026-12-01)

With several tunnels, another profile's operation holds the helper's lifecycle lock now and then, and a recovery got `LAB_BUSY`. Before this step, that busy answer stopped a recovery at once, and three busy lab lists in a row stopped a healthy endpoint. Step 44B handles the helper side (topology admission and teardown priority).

- **`retryRecoveryContention`** (`recover_contention.go`):
  - It runs an operation again only on an explicit busy answer: `LAB_BUSY`, and a busy journal (`RESERVATION_BUSY`) where the caller allows it.
  - The retries are 250 ms apart, for up to 45 s from the first busy answer (`recoveryBusyWait`, `recoveryBusyGap`).
  - A stop (`recoveryStop`), every terminal code, and any other answer return at once. The terminal codes include `STATE_UNCERTAIN` and `LEASE_PREPARATION_UNCONFIRMED`; the other answers include `RUNTIME_UNAVAILABLE`.
  - Past the deadline, or once the context has ended, it returns a stop, and the recovery leaves what exists. Nothing is cleaned up because a lock was busy.
  - It is used only where a busy answer never follows a completed change: the helper answers busy before it acts. The controller's own busy answers are the binding lock and connect's "lab already has a tunnel", and both also come before any change. A retry mints a new capability only for an operation that did not happen.
  - `stageInfo` is not wrapped: the helper reads the stage from the vault without the lifecycle lock, so it never answers busy for contention.
- **Where it applies** (`recover.go`):
  - `recoveryAttempt` wraps `newLab`, `connectTunnel`, the initial `probeEgressMulti` and `reserveEgress`. Busy retries happen inside one attempt and spend none. The existing retries for an unanswered source and a busy journal stay around them.
  - `dropLeftover` now reads the holds again before every delete try. It waits out `LAB_BUSY` and a busy journal, and stops if a hold for the profile appears. `recoverEndpoint` uses it for the faulted lab too, after the confirmed release; before, it called `delete-lab` once.
- **Busy route readings** (`routeState`, `superviseEndpoint`):
  - A `LAB_BUSY` answer to the lab list is `errRecoverySnapshotBusy`. It counts neither as unreadable nor as a fault, and the route stays served.
  - 150 s of busy readings in a row (`recoveryReadBusyLimit`) stop the endpoint; a successful reading starts the count again.
  - The controller extends no lease or health. The helper still checks the binding, the generation, the monitor's health and the gate for every stream.
- **Tests:**
  - `recover_contention_test.go`:
    - a busy answer is retried, for the lab and, where allowed, the journal;
    - no retry for `STATE_UNCERTAIN`, `RUNTIME_UNAVAILABLE`, `AUTHORIZATION_DENIED`, `OWNERSHIP_MISMATCH`, `LAB_NOT_FOUND`, `LEASE_PREPARATION_UNCONFIRMED`, a busy journal where it is not allowed, or a stop whose cause was busy;
    - the deadline;
    - a context ended before the first try, and during a wait.
  - `TestServeEndpointSurvivesBusySnapshots`: five busy readings in a row leave a healthy route and its hold alone.
  - `TestServeEndpointStopsOnLongBusySnapshots`: busy past the limit stops the endpoint, with more busy readings than `recoveryUnreadable`, and releases nothing.
  - `TestServeEndpointBusyLimitRestartsAfterARead`: busy stretches separated by a successful reading never add up to the limit, although together they outlast it.
  - `TestServeEndpointRecoveryWaitsOutContention`: a recovery with one attempt completes although every step answers busy first, the deletes and the create twice.
  - `TestRecoveryLeftoverHoldBetweenRetries`: a hold reserved for the profile during a busy delete keeps the lab, and nothing is deleted.
  - `TestRecoveryLeftoverWaitsForTheJournal` (Linux and macOS): with the journal locked by another holder for 200 ms, the delete waits and then deletes the lab.
  - `TestServeEndpointRecoveryNeverRetriesAPreparation`: the helper answers the preparation, which comes after the durable commit, with `LAB_BUSY`. The endpoint stops with `LEASE_PREPARATION_UNCONFIRMED` after exactly one preparation, and leaves the new hold and its lab. This checks, end to end, that a busy answer after a commit is never retried.
  - Fake runtime: `listErr` for `ListLabs`, and `deleteBusy` for `DeleteLab`.
- **Mutations, 18: all caught.**
  - Route readings:
    - a busy list not told apart, or its branch removed;
    - the busy stretch not reset after a reading;
    - the limit not enforced.
  - In `retryRecoveryContention`:
    - busy not retried;
    - a busy journal never retried, or always retried;
    - a stop retried;
    - no deadline;
    - no context check before a try, or none during the wait.
  - In the recovery:
    - the holds read only once;
    - the faulted lab deleted without the retry;
    - the create, connect, probe or reserve not retried;
    - the delete not waiting for the journal.
  - `TestRecoveryContentionCancelledWhileBusy` first passed with the wait ignoring the context, because the 100 ms deadline capped the wait. It now waits an hour, and must return within 2 s.
- **Fixed in the tests on the way:**
  - `TestServeEndpointRecoveryWaitsOutContention` failed 2 runs in 30 in the VM, under load: the 100 ms test deadline ended before two creates or two reserves under `-race`. It now allows 10 s; the deadline itself has its own test.
  - It also counted the candidate calls exactly. A busy journal at the reserve's commit (the test reads the journal) runs the whole reserve again, so the count varies: 3 in 3 runs out of 100 on macOS. It is now a minimum.
- **VM failures, as far as they are known:**
  - `TestServeEndpointRecoveryBudgetLeavesTheNextFault` failed now and then; nothing answers busy in that test.
    - With `the original trusted runtime is required`, a wall-clock check: interleaved 150-run batches gave the same rate on `e7ef5d0`.
    - Once in 25 runs of the full set, with `INVALID_EGRESS_CANDIDATE` at the reserve. That was on this tree only, and not compared with `e7ef5d0`. But the same error also came from the harness's own `reserve-egress` during a test's setup, before any Step 44A code ran. The fake runtime stamps its observations with `time.Now().UTC()`, which drops the monotonic reading, so the admission compares wall clocks.
  - In the last 30 runs of the new tests, two failed, both in paths this step does not change:
    - `TestServeEndpointStopsOnLongBusySnapshots`, in that setup `reserve-egress`;
    - `TestServeEndpointRecoveryNeverRetriesAPreparation`, in the release's trust-time check.
  - `TestServeEndpointRecoveryWaitsOutContention` failed with "no new hold":
    - twice in its first 30 runs;
    - once more in a 5-run set after the 10 s deadline. Its cause was not captured.
    - The 100 ms deadline is a likely cause of the first two, but was not observed: the logged rerun passed 40 runs out of 40.
    - Since then it has passed 80 runs alone and 25 in the full set, and it now fails with the endpoint's own error if the endpoint ends first, so the next occurrence explains itself.
- **Runs:**
  - macOS (Go 1.26.11):
    - the new tests 100 runs under `-race`;
    - `TestRecovery|TestServeEndpoint` 20 runs under `-race`;
    - `go test -race ./...`;
    - `go vet` for macOS, Linux and Windows;
    - `git diff --check`.
  - Linux, in `egresslab`:
    - `go vet ./...` and `go test -race ./...`;
    - the new tests 30 runs (twice), then `TestServeEndpointRecoveryWaitsOutContention` 80 more alone;
    - `TestRecovery|TestServeEndpoint` 25 runs under `-race`, with the one `INVALID_EGRESS_CANDIDATE` failure above.

### Multi-proxy plane (Step 43, 2026-12-01)

The proxy plane already belonged to one profile. This step runs two planes at once through the real IPC server, and closes two gaps: a dial that returns late, and an owner the registry no longer confirms at admission. The limit stays 32 streams per helper, not per profile.

- **Late dial** (`dialProxyStream`):
  - It is refused before the dial if the dial deadline has already passed.
  - After the dial, a result is refused with `LAB_BUSY` once the window, the request or the plane has ended, or when a socket comes back after the dial deadline. A socket refused this way is closed, and no stream is registered.
  - A dialer returning neither a socket nor an error answers `RUNTIME_UNAVAILABLE`.
  - One change from the guide: a dial that failed only by its own deadline still answers `RUNTIME_UNAVAILABLE`, as before. Taken literally, the guide would turn it into `LAB_BUSY`. The controller drops an address from its DNS cache only on `RUNTIME_UNAVAILABLE` (`ForgetUnreachable`), so a destination that never answers would have stayed cached.
  - What does change: a dial cancelled by a release, a fault or a block, or abandoned by its client, now answers `LAB_BUSY`. Before, it answered `RUNTIME_UNAVAILABLE`, and the controller forgot an address that was reachable.
- **Owner refusal at admission** (`authorizeProxyRequestLocked`): an error from `preparedOwnerLocked` now goes through `refusePreparedOwnerLocked`, as in a window.
  - A registry divergence requests containment.
  - A lease mismatch blocks the helper and drops that profile's authorization.
  - The other refusals (lab state, contradicted generation, invalid lease) are still `STATE_UNCERTAIN` alone.
- **Fixture** (`multi_proxy_linux_test.go`), `newMultiProxyFixture`:
  - two admitted profiles behind a real `ServeWith` server;
  - one echo server per profile, and a dialer that refuses any other namespace or destination pair;
  - fake windows of 12 s, so that with the production budgets (6 s dial budget, 2 s reserve) the keeper admits through its whole 6 s hold. With the guide's 8 s, it admitted only in the first 2 s of each hold;
  - the health of both leases set as just renewed. No monitor runs, and a window opens only in the first 16 s of a 60 s health: more than 14 s must be left before its renewal point, 30 s before it expires.
- **Tests, by acceptance criterion:**
  - Two planes over IPC; several streams of one profile on one plane; no wrong namespace (the dialer refuses it): `TestMultiProxyIndependentPlanes`. Four streams, two per profile.
  - Releasing A closes every stream of A, leaving B alone: the same test. A is released through the server; A's sockets are closed, not timed out. B's echo, its plane pointer and its context are unchanged. Only A's record is retired.
  - A's monitor fault leaves B's plane: `TestMultiProxyMonitorFault`. The check takes A's guard between two of A's windows, as the monitor does. A's plane and sockets are closed and A's record retired. B echoes on, with its plane and an unretired record.
  - A global block closes every plane: `TestMultiProxyGlobalBlock`. Both planes and every socket end, no new stream is admitted, and ownership is not lost. A generation is retired only by a confirmed cleanup; see the finding below.
  - The 32 streams, admitted and waiting together, are one limit for the helper, and a freed slot serves another profile: `TestMultiProxyGlobalStreamLimit`.
    - 16 streams per profile fill the 32 slots, and the 33rd answers `LAB_BUSY`.
    - Once one of A's streams closes, B takes its slot with the very capability that was refused, which shows it was not consumed.
  - A late dial is refused and closed: `TestProxyDialRefusesLateSocket`. It checks the window, the request, the plane and the dial deadline, each with a socket and with a failure, plus a dialer with no result and a deadline already passed.
  - A registry divergence at admission is contained:
    - `TestMultiProxyRegistryDivergence`: at the start of a new window of A, A's lab is recorded with another namespace than its tunnel, and A's next stream is answered `STATE_UNCERTAIN`.
      - A first version replaced A's entry in the tunnel map instead. It failed about once in 30 runs: B's keeper could reopen a window within those milliseconds, and the window check contained first. Only A's lab disagrees now.
      - On the old admission code it fails 5 runs out of 5, with "the divergence was not contained". At once, ownership is lost and both planes are closed. Every socket ends; once the keepers let go, the containment is finalized, both leases are dropped, and nothing is cleaned up or retired.
    - `TestProxyAdmissionRefusesOwner` calls the admission as the keeper does, for a divergence of the tunnel map and for a lease mismatch. The mismatch drops A's lease and keeps B's, and retires nothing.
- **Mutations, 10: all caught.** Run in `egresslab`, since the code is Linux-only.
  - The owner refusal not escalated: caught by both admission tests, including the IPC divergence test.
  - In the late-dial check:
    - no check at all;
    - the window, the request or the plane left out;
    - a socket after its deadline admitted;
    - a failed dial at its deadline made busy, also caught by the existing `TestProxyStreamRefusals/dial_hangs`;
    - a late socket left open.
  - An empty dial accepted.
  - No check before the dial.
- **Runs:**
  - Linux, in `egresslab`, as a normal user (UID 501), so the IPC tests run (Go 1.26.11):
    - `go vet ./...` and `go test -race ./...`;
    - the new tests (`TestMultiProxy|TestProxyDialRefusesLateSocket|TestProxyAdmissionRefusesOwner`) 30 runs under `-race`;
    - `TestProxyStream|TestProfileProxy|TestConcurrentMonitor|TestMultiProfile` 10 runs under `-race`.
  - macOS:
    - `go test -race ./...`;
    - `go vet` for macOS, Linux and Windows;
    - `git diff --check`.
- **Logged, not fixed** (`docs/NEXT_MILESTONES.md`):
  - a global block faults every tunnel that has a live window, and retires its generation once the cleanup is confirmed;
  - stream admission is one more source of the helper-wide block on a lease mismatch.

### Concurrent egress monitoring (Step 42, 2026-12-01)

Before this step, the monitor checked the profiles one after another and stopped at the first error. A probe may take 30 s and the health lasts 60 s, so one slow tunnel could leave another's health to expire. Now each profile's check runs on its own goroutine.

- **`egressMonitorScheduler`** (`egress_monitor_scheduler.go`):
  - `dispatch` starts a check for every registered attempt not already being checked, and never waits for a running one. A registry divergence is contained as before.
  - `start` refuses:
    - a profile that already has a check;
    - a check beyond the tunnel slot limit;
    - any check once the context has ended.
  - A check runs `monitorProfilePreparedOnce` unchanged: under its profile's guard, it skips a busy profile and leaves a newer attempt alone.
  - The check leaves the active set before it reports. `wait` returns once every started check has ended.
  - The scheduler's mutex is a leaf: never held across a probe or together with `LabLifecycle.mu`. Nothing queues: a profile still being checked is skipped until a later tick.
- **`RunEgressMonitor`** now calls `runEgressMonitor(ctx, ticks)`, which takes the tick channel, so tests drive it by hand.
  - It dispatches on every tick, and logs each profile's fault with its profile ID.
  - On a cancelled context, a closed tick channel or a closed helper, it cancels its checks and returns only after every one has ended.
  - `main_linux.go` is unchanged: it cancels the monitor and waits for it before `labs.Close()`.
- **`monitorPreparedOnce`** keeps the synchronous form for the tests: one dispatch, then the wait, every error joined. The helper's monitor does not use it.
- **No renewal once the context ended.**
  - The renewal's commit and the recheck's commit both refuse a context that has ended, inside `commitAuthorization`.
  - `monitorUnansweredLocked` takes the context; all three of its callers pass it.
  - The sticky IP, generation, deadline and fault cleanup checks are unchanged.
- **Tests** (`concurrent_monitor_test.go`). `blockingMonitorBackend` holds the probes of chosen namespaces until released. It can ignore a cancellation, and it reports the generation reads that follow a probe.
  - The guide's:
    - `TestConcurrentMonitorIndependentTicks`: B renews three times while A's first check is still in its probe. A then faults, alone: its record is retired, B's is not.
    - `TestConcurrentMonitorFaultIsolation`: A's fault does not stop B's renewal. The test adds a case where both fail at once, and both are cleaned up.
  - Added, by acceptance criterion:
    - `TestConcurrentMonitorBusyProfile`: B's guard held, A renews and B is skipped untouched; once released, B is checked at the next dispatch.
    - `TestConcurrentMonitorStaleWorker`: a check for an earlier attempt of A probes nothing and changes nothing.
    - `TestConcurrentMonitorContainment`: containment begins while A is in its probe. B is then skipped, A's returning probe renews nothing, the finalization runs after A's worker lets go, and later dispatches probe nothing.
    - `TestConcurrentMonitorShutdownWaits`, with manual ticks, for a cancelled context and for closed ticks. A's probe ignores the cancellation; `runEgressMonitor` is still running 100 ms later, and returns only after A's check ended. A cancelled probe faults its tunnel, as before, and that cleanup is done by the time it returns.
    - `TestConcurrentMonitorCapacity`: with both slots' checks held, neither a third check nor a second dispatch starts anything.
    - `TestConcurrentMonitorNoRenewalAfterCancel`: the context ends during the generation read after a clean probe. Neither the renewal nor the recheck is committed, and nothing is faulted.
  - Existing tests are unchanged. Two profiles now share the existing per-profile guards and fakes under `-race`.
- **Mutations, 13: 12 caught, 1 left.**
  - Caught:
    - no per-profile dedupe;
    - no capacity cap;
    - a synchronous check;
    - a check that never leaves the active set;
    - the run loop not waiting, or not cancelling;
    - closed ticks ignored;
    - `monitorPreparedOnce` not waiting, or dropping a fault;
    - a divergence not contained;
    - either commit ignoring an ended context.
  - Left, equivalent: `start` ignoring an ended context. The check it starts returns at once, before taking the guard, since `monitorProfilePreparedOnce` checks the context first.
- **Runs:**
  - macOS (Go 1.26.11):
    - `TestConcurrentMonitor` 100 runs under `-race`;
    - the guide's set (`TestEgressMonitor|TestProfileMonitor|TestSharedMonitor|TestMultiProfile|TestLifecycleContainment`) 20 runs under `-race`;
    - `go test -race ./...`;
    - `go vet` for macOS, Linux and Windows;
    - `git diff --check`.
  - Linux, in `egresslab` (Go 1.26.11):
    - `go vet ./...` and `go test -race ./...`;
    - `TestConcurrentMonitor` 50 runs under `-race`;
    - the guide's set with `TestProxyStream`, 10 runs under `-race`.
- **Logged, not fixed** (`docs/NEXT_MILESTONES.md`):
  - exclusive operations meet more busy moments once checks overlap;
  - a shutdown faults every check in flight;
  - two monitor cleanups at once, tested with fakes only.

### Multi-lease management (Step 41, 2026-12-01)

The controller's reservation authority already held many profiles across many runtimes. This step adds the ownership rules for several leases in one runtime and one helper epoch, and tests them against the durable authority.

| Invariant | Scope |
|---|---|
| unique public IPv4 | the whole reservation authority |
| one reservation per profile | the whole reservation authority |
| unique namespace | one runtime |
| unique tunnel generation | one helper epoch |
| release | only the confirmed reservation and generation |

- **`checkOwnerConflictLocked`** (`egress_reservation.go`):
  - It refuses, with `ErrReservationOwnerHeld`, an owner whose runtime already has a hold with the same namespace, or whose helper epoch already has a hold with the same tunnel generation.
  - A namespace stays refused across helper epochs of one runtime while the older hold is unretired.
  - The same generation in another helper epoch, and the same namespace in another runtime, are admitted.
  - `reserve()` runs it right after the profile check, so an owner conflict is reported before an address collision.
  - `restoreJournalHold` runs it too, so a journal holding such a pair is `ErrReservationJournalCorrupt`. Replay is therefore stricter than before this step; namespaces are random and generations unique per epoch, so a journal written by a real helper should not hold such a pair.
  - The four indexes are unchanged. The check is a linear scan, bounded by the 1,024-hold limit.
- **Test fixtures:**
  - `testLeaseAdmission` takes the profile, runtime, helper epoch, namespace and generation numbers separately; `testReservationAdmission` now calls it.
  - `releaseFlowTransport.receiptEdit` changes the receipt the fake helper returns.
  - `contendDurableReservations` and `authorityRaceWinner` were taken out of the existing race tests to be shared.
  - A child mode, `authority-reserve-same-runtime`, races two profiles of runtime 1.
- **Tests, by acceptance criterion:**
  - Two profiles of one runtime prepare two addresses: `TestMultiLeasePreparationAndRelease`. Both leases share the runtime and the helper epoch.
  - Two profiles of one runtime race for one address, and one wins:
    - `TestMultiLeaseSameRuntimeRace`: eight goroutines on one durable journal;
    - `TestMultiLeasePreparationFailureKeepsHolds`: a sequential collision stops before preparation, after two signatures.
  - Two controller processes on one authority never reserve one address twice: `TestMultiLeaseReserveProcesses`.
  - A duplicate namespace or generation is refused: `TestMultiLeaseSameRuntime` at `reserve()`, and `TestMultiLeaseJournalOwnership` at replay. Both include the later-helper-epoch variant and the admitted out-of-scope cases. The journal test also restores an unchanged pair, so the refusal comes from the new check.
  - A failed preparation keeps the durable hold: in `TestMultiLeasePreparationFailureKeepsHolds`, B's refused preparation leaves both holds, unchanged after replay.
  - Releasing A leaves B unchanged: `TestMultiLeasePreparationAndRelease`. Before and after the release, B is the same record, also after replay.
  - A receipt with the wrong reservation or generation releases nothing. Every case returns `ErrLeaseRevocationUnconfirmed` and keeps both holds:
    - a lost response;
    - B's reservation ID;
    - B's generation;
    - B's whole revocation;
    - a generation not retired.
  - Replay restores every unretired hold:
    - a reopened authority lists A and B before the release, then only B;
    - after profile 1 reconnects in the same namespace with a new generation and A's old address, it lists B and the new hold.
- **Mutations, 12 in the new code: 11 caught, 1 left.**
  - Caught:
    - the check missing from `reserve()` or from replay;
    - the runtime scope inverted or removed;
    - the namespace check removed, or limited to one helper epoch;
    - the generation check made helper-wide, epoch-only or `||`;
    - replay skipping a conflicting hold silently;
    - `reserve()` reporting the conflict as an address collision.
  - Left, equivalent: the check moved after the address check. Only which refusal is reported changes; both refuse, and neither changes an index.
  - Two mutations of existing receipt validation, as a check of the new tests:
    - Without the retired flag check, `generation not retired` fails.
    - Without the intent comparison in `matchesReservation`, only the replay-validation tests fail. The new release cases are still refused, by the receipt-to-capability match.
- **Runs:**
  - macOS (Go 1.26.11):
    - `TestMultiLease` 100 runs under `-race`;
    - `TestReservation|TestPreparedLease|TestReleaseFlow` 10 runs under `-race`;
    - `go test -race ./...`;
    - `go vet` for macOS, Linux and Windows;
    - `git diff --check`.
  - Linux, in `egresslab` (Go 1.26.11):
    - `go vet ./...` and `go test -race ./...`;
    - `TestMultiLease` 50 runs under `-race`;
    - the guide's set 5 runs under `-race`.
  - The Mac's real authority journal (110,808 bytes of holds and releases since Step 31D.3e) replays without error under the new check: `list-reservations` from this build, read only, shows no holds.

### Multi-tunnel admission and safety (Step 40.3C, 2026-12-01)

This step tests two truly independent tunnels in the helper, each with its own generation, lease and traffic window, before the production limit is raised. The production limit is still one (`maxSlots` zero).

| Invariant | Requirement |
|---|---|
| profile ownership | one tunnel attempt per profile |
| namespace | never shared |
| egress IPv4 | never shared between unretired prepared leases |
| reservation | never shared between two leases |
| cleanup | A never removes B's tunnel |
| helper-wide block | stops running traffic too |
| uncertain retirement | the address is not released |

- **Admission.**
  - `canCreateLabLocked` admits a new lab while a tunnel slot is free: with two slots, B's lab can be created after A is connected. `maxManagedLabs` still caps the labs.
  - `createLocked` refuses a namespace the backend returns that another lab already has: it requests containment, and removes nothing, since the namespace may be another profile's.
- **One address and one reservation per prepared lease** (`bindCandidateRetirement`):
  - A preparation is refused while another unretired, prepared record holds the same reservation or the same egress IPv4.
  - The check and the binding happen under one `retirementMu` hold, so two profiles never prepare one address at once.
  - The address stays held from the accepted preparation until a confirmed retirement: through a failed preparation, and through an unconfirmed cleanup.
  - A revocation is never refused for a collision, so a refused candidate can still be released.
  - This adds to, and never replaces, the controller's global reservation authority.
- **Helper-wide block.**
  - `blockNewCreation` and `containProfiles` also cancel every registered traffic window, outside the lock.
  - `blockNewAuthorizationLocked` does that and closes every plane. It drops no other profile's lease and proves no retirement.
  - It replaces the plain block in production: a failed or invalid namespace creation, and a lease that is not its attempt's.
  - On Linux, `holdProxyWindowLocked` stops accepting, and returns, as soon as its window is cancelled.
  - The monitor's overlay is alive only while authorization still holds.
  - The block is for helper-wide incidents only: one profile's VPN failure still stays that profile's.
- **Independent fake tunnels** (`multi_profile_backend_test.go`):
  - `multiProfileTestBackend` routes each namespace to a fake tunnel of its own (generation, address, kernel state, counters).
  - `fakeTrafficWindowBackend` takes the expected address (default 8.8.4.4).
  - `prepareIsolationLease` reads the pin and generation from the backend.
  - `newTwoAdmittedProfiles` connects and prepares A, then creates, connects and prepares B beside it (8.8.4.4 and 8.8.8.8, two generations).
- **Tests:**
  - The guide's:
    - `TestMultiProfileConcurrentWindowsAndRelease`: both prepared leases hold windows at the same moment; A's window ends and A is released while B's is still open. Only A's fake tunnel is cleaned up. B keeps its generation, its registration, its lease and its unretired record.
    - `TestConcurrentPreparationIPCollision`: one of two concurrent preparations of one address wins.
    - `TestGlobalBlockCancelsAllWindows`.
  - The variants it asks for (`TestPreparationCollisions`):
    - one reservation with two addresses;
    - an address held after an accepted preparation and while no retirement is confirmed;
    - a refused candidate still revocable;
    - the address free again after a confirmed retirement.
  - Added:
    - `TestMultiProfileGlobalBlockClosesPlanes`: both profiles' planes close, no record is retired, no lease is dropped;
    - `TestHelperBlocksClosePlanes`: a failed create and a mismatched lease each close another profile's plane;
    - `TestProfileContainmentCancelsWindows`, `TestCreateRefusesDuplicateNamespace`, `TestMonitorOverlayEndsOnGlobalBlock`;
    - Linux: `TestProxyStreamEndsOnGlobalBlock`, where the keeper ends within 300 ms of the block, not at its hold. It passed 50 runs; without the window's case in the hold, it took about 1 s each time.
- **Mutations, 15: 13 caught, 2 left.**
  - Caught:
    - creation only without tunnels;
    - a duplicate namespace accepted;
    - a reservation or an address prepared twice;
    - retired records still holding their address;
    - collisions refusing revocations;
    - the block or a profile containment leaving windows running;
    - the block leaving planes open;
    - the failed create, or the mismatch, blocking without closing planes;
    - the overlay ignoring the block;
    - Linux: the hold ignoring its window.
  - Left, both equivalent:
    - the record's own nonce not skipped in the collision loop: its own record is not prepared yet, so it is skipped anyway;
    - Linux: the accept loop going on in a cancelled window. The `select` right after it returns anyway, and a dial in that window uses the cancelled context.
- **Runs:**
  - macOS (Go 1.26.11):
    - the new tests 100 runs under `-race`;
    - the guide's set (`TestProfile|TestCrossProfile|TestRetirementStore|TestSharedTrafficWindow|TestLifecycleContainment|TestRevoke`) 20 runs under `-race`;
    - `go test -race ./...`;
    - `go vet` for macOS, Linux and Windows;
    - `git diff --check`.
  - Linux, in `egresslab` (Go 1.26.11):
    - `go vet ./...` and `go test -race ./...`;
    - the new tests 50 runs under `-race`;
    - the guide's set with the proxy stream tests, 10 runs under `-race`;
    - the two Linux-only mutants.

### Multi-tunnel create and connect preflight (Step 40.3B, 2026-12-01)

The managed preflight recognized an existing tunnel's underlay table mostly by its name and the records in memory. The recovery scan and the ownership check also took the manager's lock twice. The preflight now verifies the whole managed inventory against the kernel, under one hold of the lock. The policy is conservative: no new lab or tunnel while any earlier attempt's resources are unverified. A refusal never faults, disconnects or cleans up a healthy tunnel.

| Existing resources | Admission |
|---|---|
| tunnel A, owned, kernel state verified | allowed |
| A's underlay table changed | refused |
| A's namespace gone | refused |
| a WireGuard link left in the root namespace | refused |
| an underlay table with no owner | refused |
| a faulted tunnel, or a cleanup not finished | refused |

- **One lock hold.**
  - `LabRecovery.Scan` takes the lock and calls `scanLocked`, which holds the old body unchanged.
  - `SealedLabBackend.preflight` holds the lock through `scanPreflightLocked` (context, kernel check, scanner bound to the same manager, scan) and `checkPreflightItemsLocked` (the old leftover check).
  - The plain sealed `Preflight` still attributes nothing to a managed tunnel.
- **Managed preflight** (`managed_tunnel_preflight.go`): the sealed scan and check, with `ownsUnderlayLocked` as the first attribution, then `verifyManagedInventoryLocked`:
  - no namespace or table appears twice in the scan;
  - every owned namespace is present, and one without a tunnel is loopback-only;
  - the tunnel and underlay records match one to one;
  - each tunnel is unfaulted, its link not removed, its namespace owned and present, its table present;
  - its table name, mark (unique, from the link name), generation (unique) and alias are as derived, and the underlay record matches;
  - its kernel configuration verifies, with the existing check;
  - no managed link is left in the root namespace.
  - It opens no traffic, probes nothing and cleans nothing. A drifted firewall found there is marked as drifted, as by any verification.
- **Connect.** `ConnectStage` holds the lock from the managed preflight through the connect (`connectConfigLocked`), so no cleanup comes between the scan and the first kernel change. The last re-read of the other tunnels' tables before that change stays. `connectConfig` is kept for the low-level tests, without the preflight.
- **Helper.**
  - With the managed tunnel enabled, the lifecycle's lab backend is `managedLabBackend`, so `CreateLab` runs the managed preflight. The create-lab gate (no lab while a tunnel exists) and the admission limit are unchanged.
  - In production the managed preflight therefore still runs with no tunnel. It adds two checks over the sealed one: every owned sealed lab must be loopback-only, and no managed link may be in the root namespace.
  - The wiring in `main_linux.go` has no test of its own.
- **Tests** (`managed_tunnel_preflight_test.go`):
  - The guide's:
    - `TestManagedPreflightRejectsUncertainInventory`: a missing namespace, table or policy; a foreign table; a duplicate table; a wrong fwmark; a faulted tunnel; a root link. Nothing is changed in the kernel or the records.
    - `TestManagedPreflightBesideHealthyTunnels`.
  - Added:
    - three more refusals: a device in a sealed lab, a shared generation, a stray managed link in the root namespace;
    - `TestManagedPreflightRequiresItsOwnScanner`;
    - `TestManagedConnectStageChecksInventory`: through the public `ConnectStage`, B's connect beside a faulted A changes nothing in B's kernel, and beside a healthy A succeeds.
  - Changed, as intended:
    - `TestManagedTunnelRegistryRechecksOtherTables/a changed table`: the preflight now refuses the changed table;
    - `TestManagedTunnelRegistryUniqueMarks/held after a failed table removal`: an unfinished cleanup is refused by the preflight. The mark reservation, the rollback and the last re-read before the connect's first change are still tested through the low-level connect.
  - The real-kernel test runs the managed preflight before each lab is created, and creates B only after A is connected and verified.
- **Mutations, 19: 11 caught, 8 left.**
  - Caught:
    - a scanner of another manager;
    - owned namespaces not skipped, or attribution ignored;
    - no managed inventory check;
    - a duplicate table, devices in a sealed lab, a faulted tunnel, or a shared generation accepted;
    - the kernel not read back;
    - root links ignored;
    - the connect without the preflight.
  - Left, each caught earlier by another layer:
    - a missing owned namespace (its marker is a leftover);
    - records that disagree, an unowned tunnel, a tunnel whose table is not in the scan, an unchecked table identity or mark, an underlay record that differs: the attribution refuses the table, or the kernel read-back fails;
    - an unchecked alias, since the link is located by its alias.
- **Runs:**
  - macOS (Go 1.26.11):
    - the new and changed tests 100 runs under `-race`;
    - `go test -race ./...`;
    - `go vet` for macOS, Linux and Windows;
    - `git diff --check`.
  - Linux, in `egresslab` (Go 1.26.11):
    - `go vet ./...` and `go test -race ./...`;
    - the preflight, connect and registry tests 30 runs under `-race`.
  - **Real kernel**, in a new disposable `egresslab-kernel` instance (from `egresslab`'s `lima.yaml`, with `wireguard-tools`):
    - `TestManagedTunnelRegistryRealKernel` passed 6 of 6, in 0.56 s each. B was created and connected while A had its WireGuard link and underlay policy, and the preflight accepted A from the real kernel.
    - Nothing was left afterwards (no namespace, `egresslab` table or `wg` link; 3 `ip` rules), and the instance was deleted.

### Multi-profile registry and request routing (Step 40.3A, 2026-12-01)

Three parts of the helper still assumed one tunnel: the registry's validation (one attempt at most), the proxy fast path (`snapshot.single()`), and the trusted traffic window (the one tunnel in the registry). They now work for up to 8 tunnels. The production admission stays at one (`maxSlots` zero) until the sealed backend's preflight and the isolation checks are ready.
- **Registry** (`profile_tunnel_registry.go`):
  - `maxSlots` is fixed at initialization; `slotLimit()` makes zero mean one.
  - `validateTunnelMembership` requires one attempt per profile, a namespace of its own for each, no more than the limit, and a limit between 1 and `maxManagedLabs` (8).
  - `validateRegistryLocked` also requires the map and its published copy to agree. `profileTunnelSnapshot.validate` checks a published copy alone, for the fast path.
- **Admission per lab:**
  - `canClaimLabRegistryLocked` refuses an attempt for a profile that has one, a namespace another profile holds (uncertain), and a full registry (busy). `claimLocked` and the connect's earlier check (`canClaimLabLocked`) use it, so refusals still come before the capability is consumed.
  - `canCreateLabLocked` keeps creation closed while any tunnel exists: the sealed backend's preflight would still see its underlay table.
- **Proxy fast path.** The request is routed by its own profile: its state, its namespace, then the plane's full binding, never the first tunnel found. A malformed copy still goes to the locked path, which contains. `single()` and `publishedSingle()` are now test-only.
- **Trusted traffic window:**
  - The exported `WithPreparedTrafficWindow`, which names only a reservation, is routed through the retirement store (`preparedReservationSnapshot`): the one unretired, prepared record bound to the reservation. Two such records are ambiguous and refused. A record authorizes nothing.
  - Under the profile's guard, the record must still be the same, and must describe exactly the lease (candidate, authority, reservation, preparation nonce).
  - The keeper's windows still go by their exact state and plane.
- **Tests:**
  - `multi_profile_registry_test.go` (the guide's):
    - admission with two slots: a second attempt of one profile, a shared namespace, capacity and its reuse after a retirement, an older snapshot unchanged;
    - the default limit of one;
    - reservation routing, an unknown reservation, and an ambiguous one.
  - Linux: `TestMultiProfileProxyRouting`, where two profiles' requests reach their own planes through the fast path and a foreign binding is refused.
  - Fixtures: `newProfileIsolationFixtureWithLimit`, and `newTwoPreparedProfiles` for membership and routing only. The fake backend has one generation for every tunnel, so after B connects, A's generation no longer matches, and the fixture cannot carry two tunnels' traffic.
  - Added:
    - `TestMultiProfileRegistryRejectsInvalidMembership`: over the limit, a limit of zero or over the cap, a shared namespace, a wrong owner, no namespace, a nil state, and an empty published copy;
    - `TestPreparedWindowRechecksItsRecord`, on one profile: a record that no longer describes its lease opens no window.
- **Mutations, 18: 14 caught, 4 left.**
  - Caught:
    - a default limit of two;
    - the membership ignoring the limit, the cap, the owner or a shared namespace;
    - the claim allowing a second attempt, a taken namespace, or a full registry;
    - creation beside a tunnel;
    - an ambiguous reservation chosen;
    - the lookup picking the first tunnel;
    - the window skipping the record or the lease match;
    - Linux: the fast path trusting a malformed copy.
  - Left:
    - the connect checking capacity only: a profile with a tunnel has a configured lab, which the connect refuses first, and real labs never share a namespace. `claimLocked` checks per lab again.
    - a retired record routed: its lease is gone, so the window is refused anyway;
    - the record compared again: the lease match covers it, and nothing can change it between the lookup and the check;
    - Linux: the fast path ignoring the namespace. The plane's binding compares the whole intent, the namespace included, so the request is refused there anyway.
- **Runs:**
  - macOS (Go 1.26.11):
    - the new tests 100 runs under `-race`;
    - the guide's set (`TestProfile|TestCrossProfile|TestPreparedTrafficWindow|TestLifecycleContainment`) 20 runs under `-race`;
    - `go test -race ./...`;
    - `go vet` for macOS, Linux and Windows;
    - `git diff --check`.
    - No singleton lookup is left in production code. The guide's `git grep` misses untracked files, so plain `grep` was used.
  - Linux, in `egresslab` (Go 1.26.11):
    - `go vet ./...` and `go test -race ./...`;
    - the new tests 50 runs under `-race`;
    - the guide's set with the proxy stream tests, 10 runs under `-race`;
    - the two Linux-only mutants.

### Shared probes and configured verification (Step 40.2.7C.3, 2026-12-01)

The last ordinary operations leave the exclusive lifecycle lock. Every operation now takes the shared lock with its profile's guard, except create, connect, disconnect and delete through `execute`, and the global ones (`Close`, the containment's finalization).

| Operation | Lock |
|---|---|
| metadata (probe policy, probe target) | shared |
| verify (sealed or configured), both probes, candidate, preparation, release, monitor, traffic window, plane creation | shared + the profile's guard |
| create, connect, disconnect, delete | exclusive + the profile's guard |
| shutdown, containment finalization | exclusive |

- **Lock modes.** `tryLockProfileOperationMode` no longer looks at the lab to choose: every mode except the exclusive one is shared. A configured tunnel's verification is shared too, since containment from a shared holder is now phase one only. `tryLockProfileOperation` has no production caller left; the tests still use it.
- **A probe's transient state.** A probe marks its lab faulted while it runs, and restores it only on success, or on a source without an answer with the tunnel confirmed intact. Under the shared lock, the controller could see that transient state and start a recovery. So:
  - `labRegistry.beginProbe` marks the profile as probing and its lab faulted in one critical section;
  - `endProbe` (deferred) clears the mark on every return;
  - while any probe runs, `snapshot` answers busy, so `ListLabs` and the policy read never see it.
  - The IPC protocol is unchanged.
- **Both probes:**
  - The capability is consumed, the previous evidence dropped (multi-source) and the probe begun, all in one commit under `safety.mu`.
  - After the backend's probe, a shutdown, block or containment ends the operation: nothing is published or cleaned up, and the lab stays faulted.
  - The restore after a source without an answer, and the final publication of the lab and the evidence, are commits.
  - Clock validation, the sticky address, the evidence's lifetime and the generation binding are unchanged.
- **Verification** (`verificationError`):
  - A shutdown, lost ownership or a contained profile stops a verification before and after the backend's check, so a containment met during the check neither faults nor cleans up.
  - A creation block alone does not stop it: a verification is diagnostic, not an authorization, and a sealed lab must stay verifiable after a confirmed release.
- **Policy read.** It reads the labs through `snapshotWithSafety`, so a running probe or a pending containment answers busy rather than uncertain. A final safety check follows. It stays metadata, never an authorization.
- **Acceptance criteria of the guide**, each with its test (`shared_probe_operations_test.go`):

| Criterion | Test |
|---|---|
| single-source probe beside a foreign reader | `TestSharedSingleSourceProbeBesideReader` |
| multi-source V1 and V2 beside a foreign reader | `TestSharedMultiProbeV1BesideReader`, `TestSharedGenerationProbeBesideReader` |
| a real failure cleans up and faults the right profile only | `TestSharedProbeOutcomes/failure` (the other lab stays sealed) |
| no answer: lab restored, no evidence | `TestSharedProbeOutcomes/no answer` |
| containment in the unanswered generation read: no restore | `TestSharedProbeOutcomes/containment in the unanswered read` |
| containment before consumption: capability not consumed | `TestSharedProbeOutcomes/containment before consume` |
| shutdown during a probe: nothing published | `TestSharedProbeOutcomes/shutdown`, `TestSharedSingleSourceProbeInterrupted` |
| verification meets a containment: no new cleanup | `TestSharedVerifyRefusesContainment` (configured and sealed, with the finalization held off) |
| the probe transition is cleared on every return | `requireNoProbe` in each probe test |
| exclusive create, connect and delete exclude shared operations | a create during the probe in `TestSharedGenerationProbeBesideReader`; delete, disconnect, connect and create beside verifications in `TestProfileCoordinationTwoSealedVerifications` |

  - Also: `TestSharedProbeRefusesLateContainment` and `TestSharedConfiguredVerifyBesideReader` (the guide's), and `TestSharedVerifyIgnoresBlock`.
  - `TestProfileCoordinationMetadataBesideVerify` now expects the configured verification to pass beside a reader.
  - The single-source fake got a hook that runs inside the probe.
- **Mutations, 21: 15 caught, 6 left.**
  - Caught:
    - either probe or the verification exclusive;
    - the probe not marked, its lab not faulted, either probe not ending its mark, the snapshot ignoring probes;
    - the multi-source consumption, or the unanswered restore, outside a commit;
    - the verification ignoring lost ownership, stopped by a block, or with no check after the backend (configured or sealed);
    - the policy reading the labs one by one.
  - Left:
    - each probe's check after the backend, and its final commit, which cover each other: no step between them can begin a containment (two pairs);
    - the single-source consumption outside a commit, which only a race could reach;
    - the policy's final safety check, since its first check covers a block and a containment implies one.
  - The first round left 9 alive. Three of them led to holding the finalization off in `TestSharedVerifyRefusesContainment`.
- **Runs:**
  - macOS (Go 1.26.11):
    - the new tests 100 runs under `-race`;
    - the guide's set (`TestSignedProbe|TestSignedMultiProbe|TestGenerationProbe|TestProfileCoordination|TestSharedLease|TestLifecycleContainment`) 20 runs under `-race`;
    - `go test -race ./...`;
    - `go vet` for macOS, Linux and Windows;
    - `git diff --check`.
  - Linux, in `egresslab` (Go 1.26.11):
    - `go vet ./...`, and `go test -race ./...` (agent, helperauth and labcli; helperipc below);
    - the new tests 50 runs under `-race`.
    - The first full run failed twice, in `TestEgressMonitorFaults/cleanup failed` and `TestGenerationProbeClockStepped`, and a later run once in `TestLifecycleContainmentRefusesRetirementCommit`. Each time the error was `helper clock behind the latest time seen`.
    - **Cause: the instance's wall clock.** It steps back by about 0.1 s every 30 s or so (measured: three backward steps in 90 s; `systemd-resolved` logs about 25 clock changes per 15 minutes). The verifier records the latest second it has seen and pauses authorization, by design, while the clock reads an earlier one. So a step back across a second boundary refuses any capability verified at that moment.
    - **Not this step.** The two failing tests passed 40 runs each on this step's code and on `b8f670f`. Then the whole helperipc package passed 4 rounds of 3 runs each, interleaved between this step's code and `b8f670f`, with no failure on either.
    - These tests use the real clock; injecting one into their verifier would make them independent of the instance. Logged in `docs/NEXT_MILESTONES.md`.

### Review of Step 40.2.7C.1 (`92de7ee`), by a separate agent (2026-12-01)

A second agent reviewed the commit independently. I then checked each point in the code. Nothing was changed: the findings are logged in `docs/NEXT_MILESTONES.md`.
- No data race, deadlock or containment hole was found that can happen in production. The race tests passed again on a clean export.
- Lock order, as the agent checked it:
  - the guard, then `l.mu`, then `safety.mu`, then the labs, the registry, the retirement store and the release barriers, then the plane;
  - no recursive read lock;
  - contexts are cancelled and planes closed outside `safety.mu`;
  - finalization runs only under the exclusive lock.
- Two small regressions, each confirmed by the agent with a scratch test against `db53937` and `92de7ee`, and by me in the code:
  - **Policy read during a window's fault cleanup.** `MultiProbePolicy` answers `STATE_UNCERTAIN` instead of `LAB_BUSY` while a shared window's fault cleanup runs (up to 40 s of `CleanupStage`): it finds a registered tunnel on a faulted lab. Before, the exclusive window made it busy. Since Step 40.2.7C.2 the monitor, candidate and preparation fault paths are shared too, so the same applies there.
  - **Shutdown during a window.** The wire code is `AUTHORIZATION_DENIED`, not unavailable. `labCode` ranks the refused run's `errLabAuthorization` above `errLabUnavailable`. The test checks only `errors.Is`.
- **A theoretical gap.** Between `clearTunnelLocked`'s last containment check and `CleanupStage`, another shared holder could begin a containment, and a kernel cleanup would then run under quarantine. The retirement commit still refuses the proof. With one tunnel slot, no production holder can request containment at that moment. Closing it fully would mean holding `safety.mu` across kernel work.
- **Test gaps:**
  - `TestCleanupStopsAtContainment` exercises the check through an exclusive delete, while the case it exists for is a shared window's fault cleanup;
  - the "blocked" case of `TestSharedTrafficWindowInterrupted` does not check the fault and cleanup that follow.
- **The window's lookup by reservation** matches membership only, as the guide specifies. A wrong reservation takes that profile's guard and read lock before it is refused, so a concurrent operation of that profile may get `LAB_BUSY`. Only the exported `WithPreparedTrafficWindow` uses it, which has no production caller.

### Shared monitor and lease operations (Step 40.2.7C.2, 2026-12-01)

The monitor, candidate reservation, lease preparation and release now take the shared lock with their profile's guard (a new lease mode), beside other profiles' operations. Create, connect, delete, a configured tunnel's verification and the two probes stay exclusive. None of these operations may publish a candidate, a prepared lease or a monitor renewal once the helper's ownership is lost.

| Operation | Before | Now |
|---|---|---|
| traffic window, plane creation | shared | shared |
| monitor | exclusive | shared + guard |
| candidate, preparation, release | exclusive | shared + guard |
| create, connect, delete, configured verify, probes | exclusive | exclusive |

- **Commits under `safety.mu`** (`authorization_commit.go`):
  - `commitAuthorization` runs a commit under `safety.mu`'s read lock, only while neither shutdown, a block nor lost ownership applies. A containment, which takes the write lock, never crosses it. A backend check that succeeded is not enough.
  - The commit does only bounded memory work. It never calls a backend, never takes `l.mu`, and never reads `safety` again (a nested read lock could wait behind a pending writer).
  - The safety lock comes first, then the lab registry, the tunnel registry and the retirement store.
- **Candidate:**
  - The capability is consumed inside a commit.
  - After the kernel check, a containment or a block ends the operation.
  - The retirement record and the candidate are published together in the last commit. `registerCandidateRetirement` still checks the capacity under `retirementMu`, which is all the guard there is now that the coordinator is shared.
- **Preparation:** the same. The binding made when the capability is consumed stays, even when the preparation then fails, so that recovery finds the reservation. The evidence's deadline is not extended.
- **Monitor:**
  - Each profile's check is shared with its guard; `ListLabs` no longer needs the settled mark during a check.
  - It does nothing with ownership lost, and does not probe once a containment or block began.
  - A safety change during the probe ends it, renewing and faulting nothing.
  - The renewal, and the rescheduling of an unanswered check, are commits.
  - Its registry divergence check takes the read lock and requests phase one only.
- **Release:**
  - `lockPreemptingProxyStreams` takes the lease mode, so another profile's operation no longer holds a release back. Its own barrier, the cancellation of its own plane, the timeout and the capability check are unchanged.
  - The revocation consumes its capability and binds the record under `safety.mu`'s read lock. Shutdown refuses it. Lost ownership or a contained profile refuses a new retirement, before the capability is consumed, but not a receipt already confirmed. A block does not stop a valid release.
- **Lock contract.** A state's mutable fields are guarded by the exclusive coordinator, or by the shared one with the owning profile's guard; `proxyPlane` by atomic publication and its own synchronization. The `…Locked` helpers say "exclusive or shared with the profile's guard"; `connectTunnelLocked` stays exclusive.
- **Remaining exclusive acquisitions** (`tryLockProfileOperation`): the two probes (`executeMultiProbe` and the single-source probe), besides create, connect, disconnect and delete through `execute`. `containPreparedOwnershipLocked` has no production caller left; the tests still use it.
- **Tests** (`shared_lease_operations_test.go`):
  - The guide's:
    - `TestSharedLeaseOperationsBesideReader`: candidate, preparation, monitor and release beside another profile's reader;
    - `TestSharedLeaseCommitRefusesContainment`: a containment before the kernel check publishes no candidate, and leaves a preparation's binding for recovery;
    - `TestSharedMonitorRefusesLateRenewal`;
    - the revocation regression it asks for, `TestSharedRevocationRefusesLateContainment`: a containment during the generation read refuses the release before its capability is consumed.
  - Added:
    - `TestSharedLeaseConsumptionRefusesContainment`: the candidate's and the preparation's capability is not consumed, and no binding is made;
    - `TestSharedCandidateRefusesBlock`;
    - `TestSharedMonitorDivergenceBesideReader`;
    - `TestSharedMonitorStopsBeforeProbe`;
    - `TestSharedMonitorUnansweredRefusesContainment`;
    - `TestSharedLeaseRefusesLateCommit`: a containment after the last check, just before the commit, for the candidate, the preparation and the monitor;
    - `TestSharedForgedReleaseBesideReader`.
  - `containingGenerationBackend` can skip generation reads.
- **Mutations, 23: 17 caught, 6 left.**
  - Caught:
    - the lease mode exclusive;
    - the commit ignoring safety, or ignoring a block;
    - consuming the candidate's or preparation's capability, or publishing the candidate, the lease or the renewal, outside a commit;
    - the monitor exclusive, probing under containment, or rescheduling outside a commit;
    - the divergence check exclusive, or finalizing under readers;
    - the release ignoring lost ownership, or refusing confirmed receipts;
    - both release lock paths exclusive.
  - Left:
    - the commit ignoring lost ownership, since a containment sets the block too;
    - the checks right after the kernel check and after the probe, since the final commit refuses as well;
    - the monitor's first check of lost ownership, since the block check after it faults nothing under quarantine;
    - the revocation's shutdown check, since the operation already checked it on entry (a race only).
  - The first round left 10 alive. Four of them led to the late-commit and forged-release tests.
- **Runs:**
  - macOS (Go 1.26.11):
    - the new tests 100 runs under `-race`;
    - the guide's set (`TestCandidate|TestPreparedLease|TestRevok|TestProfileMonitor|TestEgressMonitor|TestRetirementStore|TestLifecycleContainment`) 20 runs under `-race`;
    - `go test -race ./...`;
    - `go vet` for macOS, Linux and Windows;
    - `git diff --check`.
  - Linux, in `egresslab` (Go 1.26.11):
    - `go vet ./...` and `go test -race ./...`;
    - the new tests 50 runs under `-race`;
    - the guide's set with the proxy, plane and shared window tests, 10 runs under `-race`.

### Shared traffic windows and proxy admission (Step 40.2.7C.1, 2026-12-01)

**The controller's CI failure first.** CI failed on `db53937` at `TestServeEndpointRecoversAFault` (`incorrect recovery`): the recovery had succeeded, but with two `RevokeEgressLeaseV1` calls where the test required one.
- The recovery asks again, by design, when a release finds the journal busy (`releaseAgain`), and the test reads the journal every 50 ms while it waits for the new hold.
- The test now accepts 1 to `recoveryReleases` releases, each for the faulted reservation and each with a capability nonce of its own. Its other checks are unchanged.
- No sign of a production fault.
- The test passed 100 runs under `-race` on macOS, and the controller passed `go test -race ./...` and `go vet`.

**Traffic windows and plane creation are now shared operations.** They take the profile's guard and the lifecycle lock's read side, in a new data-plane mode, so windows of different profiles overlap in the helper. The monitor and lease changes stay exclusive.
- **Mode.** `profileOperationDataPlane` is shared like the metadata mode. Every shared mode checks for a pending containment again after taking the read lock, since one may have begun after the first check.
- **Each window registers its context** (`traffic_safety.go`). A window can run without a plane, through the trusted `WithPreparedTrafficWindow`, so closing planes is not enough.
  - The registration and the safety transitions share `safety.mu`: a window either registers before a shutdown or containment, which then cancels its context, or is refused.
  - The contexts are cancelled outside the lock.
  - Inside the backend's window, the caller's function runs only while authorization still holds.
- **After the backend returns** (its gate closed, or tried to):
  - with ownership lost, the window answers uncertain and starts no tunnel cleanup;
  - after a shutdown, it faults nothing. Its error wraps `errLabUnavailable`, but the code the client receives is `AUTHORIZATION_DENIED`, because the refused run's authorization error ranks first in `labCode` (see the review below);
  - too late or busy is still busy;
  - any other failure still faults and cleans up the tunnel.
  - The kernel timeout, the gate's closing and the generation check are unchanged.
- **Containment from shared callers is phase 1 only.** The registry check of a window, the owner check behind it (`refusePreparedOwnerLocked`), plane creation, and `failTunnelOwnershipLocked` now only request a containment. The last holder of the lock finalizes it. `containPreparedOwnershipLocked` stays for exclusive callers (the monitor). `Close` unlocks through `unlockExclusiveCoordinator`, so an ownership failure found during shutdown cleanup is finalized too.
- **The window's lookup by reservation** takes the read lock and resolves membership only: the helper holds one tunnel at most, and the reservation is checked again under that profile's guard. Several tunnels will need a reservation index.
- **The window no longer marks the lab registry settled**, since windows may now run at once. The monitor, which is still exclusive, still does.
- **A late containment:**
  - `faultMonitoredTunnelLocked` does nothing to the kernel with ownership lost;
  - `clearTunnelLocked` checks containment again just before `CleanupStage`, since another profile's shared operation may have begun one since its first check.
- **`ListLabs`** reads the labs under `safety.mu` (`snapshotWithSafety`), so a containment that began after its first check still answers busy. Lock order: safety, then the lab registry.
- **What a shared window writes.** Only its own profile's state, under that profile's guard: its lab's state, its own attempt's authorization, its candidate generation's contradiction, and through a cleanup its registry membership and retirement records, each of which has its own lock. Other shared operations read only membership, immutable fields and atomic planes.
- **Tests:**
  - The guide's three (`shared_traffic_window_test.go`):
    - `TestSharedTrafficWindowBesideReader`: a window under another profile's reader, and `ListLabs` from inside it;
    - `TestSharedTrafficWindowContainment`: a containment cancels the open window, then finalizes with no cleanup and no proof;
    - `TestTrafficSafetyRegistration`.
  - Added:
    - a released registration leaves nothing behind;
    - `TestSharedTrafficWindowInterrupted`: a containment, a block or a shutdown inside an open window keeps the caller's function from running. Neither the containment nor the shutdown cleans up, and the shutdown faults nothing.
    - `TestSharedContainmentWaitsForReaders`: a divergent registry (through the lookup, or in a keeper's window), a missing lab, and a window failure whose cleanup finds the registry untrusted. Each answers uncertain with no cleanup and leaves the finalization to the last reader.
    - `TestCloseFinalizesOwnershipFailure`;
    - `TestCleanupStopsAtContainment`: a containment begun during a delete's generation read stops it before `CleanupStage`;
    - `TestSnapshotRefusesPendingContainment`;
    - Linux:
      - `TestProxyStreamBesideForeignReader`: a new plane, its windows and a stream echo work while another profile holds a reader;
      - `TestProfileProxyDivergenceBesideReader`: plane creation with a divergent registry, beside a reader, only contains.
- **Mutations, 22: 19 caught, 3 left.**
  - Caught:
    - the registration ignoring safety, or keeping a released window;
    - shutdown or containment keeping the windows;
    - the data-plane mode, the window, the lookup or plane creation (Linux) taken exclusively;
    - an unregistered window;
    - an unguarded run;
    - a window faulting after shutdown;
    - finalizing from a shared caller (the window's registry check, the lookup, the refused owner, the ownership failure, plane creation on Linux);
    - `Close` not finalizing;
    - `ListLabs` ignoring a pending containment;
    - the cleanup ignoring a late containment.
  - Left:
    - the pending check after the read lock, which matters only inside a race window;
    - the window's own check of lost ownership, and `faultMonitoredTunnelLocked`'s. Each is equivalent while the other remains, and `cleanupStateLocked` stops a contained cleanup as well.
  - The first round left 8 alive on macOS and one on Linux. Six of them led to the added tests.
- **Runs:**
  - macOS (Go 1.26.11):
    - the new tests 100 runs under `-race`;
    - the guide's set (`TestProfile|TestLifecycleContainment|TestTrafficWindow|TestProxyStream|TestEgressMonitor`) 10 runs under `-race`;
    - `go test -race ./...`;
    - `go vet` for macOS, Linux and Windows, and for the controller;
    - `git diff --check`.
  - Linux, in `egresslab` (Go 1.26.11):
    - `go vet ./...` and `go test -race ./...`;
    - the new tests 50 runs and the probe tests 30 runs under `-race`;
    - the guide's set 10 runs under `-race`;
    - the two Linux-only mutants, both caught.
- **A flaky test of Step 40.2.6B, fixed.**
  - One Linux run failed `TestManagedConcurrentProbes` with `WALL_CLOCK_STEPPED`.
  - The `egresslab` instance's wall clock is stepped often: `systemd-resolved` logged "Clock change detected" dozens to hundreds of times an hour, apparently from Lima's guest agent keeping time.
  - The probe was right to refuse that evidence. The test used the real clock, so it now uses a wall time derived from the monotonic clock (`newConcurrentProbeFixture`), which no step moves.
  - The concurrent probe, cleanup and root-link tests that share the fixture then passed 30 runs under `-race` in the instance.

### Concurrent-safe global containment (Step 40.2.7B, 2026-12-01)

Containment cleared every profile's authorization at once. That is safe only while every caller holds the exclusive lifecycle lock: once traffic windows take the shared lock, one profile would drop a prepared lease another one is reading. Containment now has two phases.
- **Phase 1, immediate** (`requestOwnershipContainmentLocked`, under the shared or the exclusive lock):
  - it blocks every new authorization and marks the helper's ownership lost;
  - it closes every plane, through the plane's own synchronization, for the attempts in the map and in its published copy alike (`knownStatesLocked`);
  - it changes no profile's lease state.
- **Phase 2, exclusive** (`finalizeOwnershipContainmentLocked`): every evidence, candidate and prepared lease is dropped and every lab faulted. Resources and reservations stay for recovery.
- **Who finalizes:**
  - No goroutine of its own runs it. Every release of the coordinator tries (`tryFinalizeOwnershipContainment`, `TryLock` only, never while holding `l.mu` or a guard), so the last holder to let go finalizes.
  - The exclusive release finalizes before it unlocks. `unlockSharedCoordinator` and `unlockExclusiveCoordinator` serve the places that take `l.mu` directly: the snapshot, the policy read, the traffic window's lookup, and the monitor's divergence check.
  - `Close` finalizes what is left.
  - While a containment is pending, no operation starts and `ListLabs` answers busy, so no lab is reported healthy.
- **Quarantine.** `ownershipLost` is sticky until the helper restarts.
  - Every lifecycle operation answers `STATE_UNCERTAIN`, and `isContained` is true for every profile.
  - `Close` returns an error and cleans up nothing.
  - A release still returns the receipt of a retirement confirmed before the containment, but creates no new proof (it is refused before its capability is consumed).
  - A lease mismatch is still only that: creation is blocked and the attempt loses its authorization, but its release stays open.
- **An ownership failure now quarantines the whole helper** (`failTunnelOwnershipLocked`), not only the profile that found it: a registry that cannot be trusted cannot say which profile is safe to clean up.
- **Proxy admission** (`submitAuthorizedProxyRequest`, `proxy_safety.go`):
  - Queueing a request on a plane, and publishing a new plane, happen under `safety.mu`'s read lock. A containment, which takes its write lock, either sees the published plane and closes it, or the request is refused. The fast path, the reuse of a plane and a new plane all go through it.
  - `proxyReleases.submit` has no other caller in production, and `joinProxyPlaneLocked` no longer stores the plane itself.
  - Lock order: safety, then the release barriers, then the plane. `safety.mu` is never held across a socket, a dial or kernel work.
  - Changed behaviour: a request on an existing plane is now refused while creation is blocked (after a lease mismatch, for instance), as a new plane already was.
- **Retirement commit** (`retireConfirmedTunnelLocked`): after a confirmed cleanup, the registry's retirement and the generation's proof happen under `safety.mu`'s read lock, so a containment and a new proof never cross. With ownership lost or the profile contained, nothing is committed, and the cleanup ends as an ownership failure. Lock order: safety, then the registry or the retirement store.
- **Tests** (`lifecycle_containment_test.go`):
  - The guide's two:
    - `TestLifecycleContainmentDrainsReaders`:
      - phase 1 under two readers closes the plane and keeps the lease;
      - nothing new starts, `ListLabs` and the policy read are refused, and the remaining reader holds the finalization off;
      - the last release finalizes;
      - afterwards no lifecycle operation, no shutdown cleanup and no retirement proof.
    - `TestLifecycleContainmentRefusesPublication`.
  - The regressions it asks for:
    - `TestLifecycleContainmentRefusesRetirementCommit` (trusted, ownership lost, profile contained);
    - `TestLifecycleContainmentConcurrentRequests`: two requests at once, finalized once, never reopened;
    - `TestLifecycleContainmentDivergentRegistry`: the monitor's divergence check closes the planes, and drops the leases, of both the map's attempt and the published one.
  - Added:
    - `TestLifecycleContainmentRevocation`: no new proof, the capability not consumed, and a confirmed receipt kept;
    - `TestProxyAdmissionFollowsSafety`: closed, blocked, ownership lost;
    - `TestTunnelOwnershipFailureQuarantinesHelper`: an inconsistent registry at one profile's delete faults and refuses the other profile too, and removes nothing.
  - The existing lease-mismatch tests pass unchanged.
- **Mutations, 25: 22 caught, 3 equivalent.**
  - Caught:
    - containment not blocking, re-entrant, or ignored by `isContained`;
    - phase 1 leaving planes open;
    - the finalization keeping authorization, labs or its pending mark;
    - a waiting `tryFinalize`;
    - finalizing under a read lock;
    - the shared release not finalizing;
    - operations or snapshots while pending, or after lost ownership;
    - a contained revocation going ahead;
    - admission ignoring safety, or the block, or never publishing;
    - the commit ignoring lost ownership, the profile's containment, or the proof;
    - containment without finalization;
    - an ownership failure containing one profile.
  - Equivalent: the exclusive release's finalize, since the `tryFinalize` right after it does the same; and `Close`'s early return and its finalize, since `cleanupStateLocked` refuses every contained lab already, so nothing is removed either way.
  - Checked by reading and grep, not by a test: that `safety.mu` is held across the submit and the commit (a race window), and that the three proxy call sites use the new function.
  - The first round left 5 alive. Two of them (finalizing under a read lock, the single-profile ownership failure) led to the pending policy read and the quarantine test above.
- **Runs:**
  - macOS (Go 1.26.11):
    - the new tests 100 runs under `-race`;
    - the guide's set (`TestProfileCoordination|TestLifecycleSafety|TestProfileCleanup|TestProfileMonitor|TestProfileTraffic|TestRevok|TestRetirementStore|TestProxyReleaseBarrier`) 20 runs under `-race`;
    - `go test -race ./...`;
    - `go vet` for macOS, Linux and Windows;
    - `git diff --check`.
  - Linux, in `egresslab` (Go 1.26.11):
    - `go vet ./...` and `go test -race ./...`;
    - the new tests 50 runs under `-race`;
    - the guide's set with `TestProfileProxy|TestProxyStream|TestCrossProfile` 10 runs under `-race`. These include the Linux-only proxy admission, where the new submit path runs.

### Shared and exclusive lifecycle coordination (Step 40.2.7A, 2026-12-01)

`LabLifecycle.mu` is a read-write coordination lock instead of a mutex. It is not removed: shutdown and containment change the state of several profiles at once. Shared operations of different profiles can now overlap in the helper itself. Everything else stays exclusive, including whatever could start global containment, until containment is migrated.

| Operation | Lock |
|---|---|
| Read the multi-source probe policy | shared, no profile guard (helper-wide) |
| Read the multi-source probe target | shared + the profile's guard |
| Verify a lab that has no configured tunnel (sealed, or not found) | shared + the profile's guard |
| Verify a configured tunnel | exclusive + the profile's guard: a failure faults, cleans up and may contain |
| Create, connect, disconnect, delete | exclusive + the profile's guard |
| Candidate, prepare, release, monitor, traffic window | exclusive for now |
| Shutdown, global containment | exclusive |

- **`tryLockProfileOperationMode`:**
  - It takes the profile's guard, then `l.mu`, never the other way round.
  - A verification reads the lab's state under the read lock. For a configured tunnel it gives the read lock back and then tries the exclusive lock, keeping only the guard in between: a read lock is never upgraded. `execute` reads the lab again after either lock.
  - An unknown mode is refused, and its guard is given back.
  - `tryLockProfileOperation` is the exclusive mode, so every other caller is unchanged.
- **What a shared operation writes:**
  - a sealed lab's verification moves the lab to faulted (`labRegistry` has its own lock);
  - the target read may mark its own profile's attempt `candidateGenerationContradicted`, under that profile's guard. Every other reader of that flag holds the exclusive lock (proxy admission, the traffic window, the monitor, releases).
  - Everything else they touch is read-only or has its own lock: the tunnel registry, the safety state, the verifier's identity.
- **`ListLabs`:** while only shared operations run, the snapshot is taken under the read lock: shared operations leave only settled states. While an exclusive holder runs, the snapshot is answered only when the holder has marked the registry settled (a monitor or traffic window), as before. `labRegistry.settled` stays a boolean, since its holders are still exclusive.
- **`Close`** is unchanged: it marks shutdown before taking the exclusive lock, which then waits for every shared operation.
- **Tests** (`profile_coordination_test.go`):
  - The guide's three:
    - `TestProfileCoordinationTwoSealedVerifications`: two sealed verifications overlap, another operation of the same profile is busy, the exclusive lock stays unavailable, and `ListLabs` answers. Afterwards no guard or lock is left.
    - `TestProfileCoordinationMetadataBesideVerify`: during B's sealed verification, A's target and the policy are read, while A's configured verification is busy.
    - `TestProfileCoordinationShutdownDrainsReaders`: shutdown is published at once, then waits for both readers before it deletes the lab.
  - Added:
    - beside the two verifications, a delete, a disconnect, a connect and a create are busy, and a verification of an unknown profile answers not found;
    - `TestProfileOperationModeRefusesUnknown`.
  - The verification fixture wraps only `Verify`, so the old fake's counters stay single-threaded.
- **Mutations, 16, all caught:**
  - the metadata mode exclusive;
  - a configured verification shared;
  - a missing lab's verification exclusive;
  - the read lock kept into the exclusive attempt;
  - shared without the guard;
  - an unknown mode granted;
  - the target read without the guard, or exclusive;
  - the policy read exclusive or unlocked;
  - the snapshot exclusive, or demanding settled states under readers;
  - verification exclusive;
  - delete and disconnect, create, or connect run in the verification mode.
  - The first round of 14 left one alive (delete and disconnect shared); the busy checks above came from it.
- **Runs:**
  - macOS (Go 1.26.11):
    - the new tests 100 runs under `-race`;
    - the guide's set (`TestProfileOperation|TestLifecycleSafety|TestReadMultiProbe|TestListLabs|TestCrossProfile`) 20 runs under `-race`;
    - `go test -race ./...`;
    - `go vet` for macOS, Linux and Windows;
    - `git diff --check`.
  - Linux, in `egresslab` (Go 1.26.11):
    - `go vet ./...` and `go test -race ./...`;
    - the new tests 50 runs under `-race`;
    - `TestProfileOperation|TestLifecycleSafety|TestReadMultiProbe|TestListLabs|TestCrossProfile|TestProfile|TestProxyStream|TestEgressMonitor|TestTrafficWindow` 10 runs under `-race`, with the Linux-only proxy files.

### Independent backend verification (Step 40.2.6D, 2026-12-01)

Three methods took the manager's write lock although they change no topology, so profile A could wait on `CurrentTunnelGeneration` just before its traffic window while profile B probed. They now hold their namespace's guard with the read lock, like probes, windows and cleanups. The helper's lifecycle mutex still serializes them above.

| Method | Before | Now |
|---|---|---|
| `ManagedTunnelBackend.CurrentTunnelGeneration` | write lock | guard + read lock, waiting with no deadline as before |
| `ManagedTunnelBackend.VerifyConfigured` | write lock | guard + read lock, until `ctx` ends |
| `SealedLabBackend.Verify` | write lock | guard + read lock, until `ctx` ends |

- **`CurrentTunnelGeneration`:**
  - It keeps its synchronous API and answers no new busy error. A retirement accepts a failed generation read of a faulted tunnel, so a busy error could be mistaken for a tunnel that is gone.
  - It now reads `faulted` under the guard, where probes and cleanups write it, instead of under the write lock.
- **`VerifyConfigured`:** a failed kernel check still faults the tunnel. A context that ends while waiting for the guard checks nothing and faults nothing.
- **`SealedLabBackend.Verify`:** only reads: the link list, the sealed policy (drift goes through its own lock) and the IPv6 switches.
- **Remaining write locks** (`git grep`):
  - helper paths that change topology or act globally:
    - the managed connect;
    - create, seal (its `requireOnlyLoopback` included) and delete;
    - the recovery scan, preflight, orphan namespace deletion and stale marker removal;
  - paths of the standalone lab tools (`egresslab-vpn-lab`, `-wireguard-lab`, `-veth-lab`, `-firewall-lab`), which the helper does not use. Their firewall `Verify` and `VerifyUnderlay` only read, but still take the write lock.
- **Tests** (`managed_independent_verify_test.go`):
  - `TestManagedVerificationBesideTraffic`: A's generation read, `VerifyConfigured`, and `Verify` (after A's cleanup) each finish within 3 s while B's traffic window stays open. B's gate stays open, B stays healthy, and so does A where it keeps its tunnel.
  - `TestManagedVerificationOwnGuard`: with A's guard held, `VerifyConfigured` and the sealed `Verify` end at their deadline, without faulting A. Once the guard is free, verification passes.
  - `TestManagedVerificationFaultIsolation`: a wrong fwmark on A faults A only and gives back A's guard. B stays healthy, and A's cleanup succeeds.
  - `TestManagedGenerationWaitsForOwnGuard`: the generation read waits for A's guard, then reports a fault set meanwhile as uncertain.
  - Added: `TestCurrentTunnelGenerationRefusals` gained an unowned namespace.
- **Mutations, 12, all caught.**
  - Generation read: the write lock; the read lock without the guard; a busy error instead of waiting; no ownership or fault check.
  - `VerifyConfigured`: the write lock; no guard; faulting on a guard wait; the guard kept; a failed check not faulting.
  - Sealed `Verify`: the write lock; no guard.
  - The ownership check of the generation read survived the first round, a gap older than this step; the unowned case above came from it.
- **Runs:**
  - macOS (Go 1.26.11):
    - the new tests 100 runs under `-race`;
    - the guide's set (`TestManagedConcurrent|TestManagedCleanup|TestCurrentTunnelGeneration|TestManagedSticky|TestSealed`) 20 runs under `-race`;
    - `go test -race ./...`;
    - `go vet` for macOS, Linux and Windows;
    - `git diff --check`.
  - Linux, in `egresslab` (Go 1.26.11):
    - `go vet ./...` and `go test -race ./...`;
    - the new tests with the generation, cleanup and concurrent ones, 30 runs under `-race`;
    - `TestManagedTunnel|TestManagedSticky|TestSealed|TestEgressMonitor|TestProxyStream|TestProfile|TestTunnel|TestVerify` 5 runs under `-race`, in the agent and `helperipc`.
- Not covered:
  - no real-kernel run: these methods run the same checks as before, only under another lock;
  - helperipc faults a lab on any error from `Verify` or `VerifyConfigured`, including a context that ended while waiting for the guard. That cannot happen while the profile guard serializes a profile's operations. It is in the open findings.

### Independent backend cleanup (Step 40.2.6C, 2026-11-30)

After Step 40.2.6B a failed probe gave back its guard and then waited for the write lock, so it waited for every other namespace's probe and traffic window; `Disconnect` and `CleanupStage` took the write lock too. Now a tunnel's ordinary cleanup runs under its namespace's guard and the read lock. Only a link found in the root namespace still takes the write lock. The helper's lifecycle mutex still serializes cleanups above it.
- **Two new locks in `NetNSLabManager`.** Neither nests with the other; both are taken after the namespace guard.
  - `managedRecordsMu` covers membership in `tunnels` and `vpn.underlay` for code under the read lock:
    - `trackedTunnel` and `trackedUnderlay` read through it;
    - `retireManagedRecords` deletes both records in one critical section. It does so only for the tracked attempt with its own underlay record, faulted, and with its link confirmed removed.
    - Under the write lock the maps are still used directly.
  - `rootPolicyMu` covers root nftables readbacks (`verifyUnderlayTableLocked`) and underlay table deletions. It is never held across a probe or a traffic callback. The install keeps the write lock.
- **Cleanup** (`removeManagedTunnel`, behind `Disconnect` and `CleanupStage`):
  - It waits for the namespace's guard within the 40 s cleanup timeout. A guard still busy after that is reported as uncertain.
  - It marks the tunnel faulted, then calls `disconnectManagedLocked`. That checks that the tunnel is tracked and faulted, that the namespace is owned, and that the underlay record matches the tunnel's table and mark. It then removes and confirms the link, deletes the table under `rootPolicyMu`, and retires both records.
  - The order is unchanged: the link is confirmed gone before the table is deleted, and a failure keeps both records and the mark for a retry.
  - A link in the root namespace is left by a connect that failed between creating and moving the link, and whose rollback failed too. For it, the guard is given back and the tunnel stays faulted. `cleanupRootAttempt` then polls `TryLock` until the context ends and removes exactly that attempt.
  - A connect's rollback keeps the write lock and `disconnectLocked`.
- **A failed probe** keeps its guard from its start to the end of its cleanup, so no gap remains between the fault and the cleanup. A link found in the root namespace is left for `CleanupStage` and reported as uncertain.
- **Recovery** takes the write lock before it lists namespaces, markers and tables, so its inventory never overlaps a managed cleanup.
- **Lookups under the read lock** use `trackedTunnel` (the traffic window, both probes and the sticky consensus) and `trackedUnderlay` (the underlay verification).
- **Tests** (`managed_independent_cleanup_test.go`):
  - The guide's `TestManagedCleanupBesideTraffic`: A's `Disconnect`, `CleanupStage`, failed multi-source or single-source probe, and failed table removal (then retried) each finish within 3 s while B's traffic window stays open. B's gate stays open and B stays healthy. A hook checks that A's link is deleted with A's guard held.
  - `TestManagedRootLinkCleanup`:
    - B's link is stuck in the root namespace after a failed move whose rollback failed;
    - `CleanupStage` waits for A's open window, and a window on B is refused meanwhile;
    - once A's window closes, the link and table are removed;
    - a stale root cleanup leaves a replacement alone, faulted or not.
  - `TestManagedProbeLeavesRootLinkToCleanup`: a link moved to the root namespace during a probe. The failed probe reports it uncertain without removing it, and `CleanupStage` then removes it.
  - `TestManagedDisconnectRefusesOtherAttempts`:
    - a stale attempt whose link name, alias, table and mark equal its replacement's, with its removal confirmed or not;
    - a tunnel not marked faulted;
    - an underlay record that differs.
  - `TestManagedRecordsBesideCleanup`: three readers of B's records and root table run alongside A's cleanup with no other synchronization. Without either lock this fails under `-race`.
  - `TestRetireManagedRecordsRefuses` and `TestRecoveryScanWaitsForManagedCleanup`.
  - Changed:
    - the fake kernel's `runIP` takes `kernelMu`, since the root inventory reads every kernel model, and can call a test hook;
    - `managedTestKernel` gained `failMove`;
    - `TestManagedProbeCleanupRejectsReplacement` holds the guard around each call.
- **Mutations, 34: 28 caught, 1 equivalent, 5 left to a grep.**
  - Cleanup:
    - the cleanup taking the write lock;
    - not marking the fault;
    - an untracked tunnel always or never an error;
    - `CleanupStage` without its ownership check.
  - Root links:
    - no root fallback, or the fallback keeping the guard;
    - the root cleanup without its ownership check, or calling a removed tunnel uncertain;
    - a root link removed under the read lock;
    - a failed probe removing one.
  - Disconnect: without its tracked, fault or underlay-record check.
  - Locks (as data races):
    - a table removal or readback without `rootPolicyMu`;
    - either record read, or the retirement, without `managedRecordsMu`.
  - Retirement: without its record, link or fault check, or keeping either record.
  - Probes: a failed multi-source or single-source probe releasing its guard before its cleanup; the cleanup ignoring ownership.
  - Recovery: listing before the lock.
  - Equivalent: `verifyUnderlayLocked` accepting a missing record. `verifyUnderlayTableLocked`, called just before under the same guard, already refuses one.
  - Not caught: a direct map read put back at one of the five call sites (the traffic window, both probes, the sticky consensus, the underlay verification). The fake kernel's mutex orders goroutines between commands, so the race detector cannot see those reads. A grep of the final code finds every remaining direct read of `tunnels` or `underlay` under the write lock, or inside the record helpers.
  - The first round (25, one of them invalid) left 6 alive, and the tests added above came from them. `TestManagedRecordsBesideCleanup` reads without the fake's mutex.
  - The final count comes from one run on the final code.
- **Runs:**
  - macOS (Go 1.26.11):
    - the new tests 100 runs under `-race`;
    - the guide's regression set with the probe and sticky tests, 20 runs under `-race`;
    - `go test -race ./...`;
    - `go vet` for macOS, Linux and Windows;
    - `git diff --check`.
  - Linux, in `egresslab` (Go 1.26.11):
    - `go vet ./...` and `go test -race ./...`;
    - the new and concurrent tests 30 runs under `-race`;
    - `TestManagedTunnel|TestManagedMultiProbe|TestManagedEgressProbe|TestManagedSticky|TestEgressMonitor|TestProxyStream|TestProfile|TestLabRecovery|TestTunnel` 5 runs under `-race`, in the agent and `helperipc`, the Linux-only files included.
  - **Real kernel.**
    - It ran in a new disposable instance, `egresslab-kernel`, made from `egresslab`'s `lima.yaml` with `wireguard-tools` added: no key, pin, vault or helper.
    - `TestManagedTunnelRegistryRealKernel` (a linux/arm64 test binary built on macOS) passed 6 of 6, in 0.45 s each. Its `Disconnect` and `CleanupStage` now take the guard path.
    - Afterwards no namespace, `egresslab` table or `wg` link was left, with 3 `ip` rules, and the instance was deleted.
- Not covered: two cleanups on a real kernel at the same moment.
- Left as a decision for the step that relaxes the lifecycle mutex: a cleanup that only timed out waiting for its guard has touched nothing, yet answers `ErrManagedTunnelUncertain`, as the guide specifies. It cannot happen while the lifecycle mutex serializes everything.

### Release v0.3.0-alpha.4 on macOS and two Lima runtimes (2026-11-30)

The official artifact of `f300ec1` (the review fixes, Go 1.26.11), built by GitHub Actions and downloaded by the user.

Artifact:
- `shasum -a 256 -c SHA256SUMS` passed for all 8 archives.
- All 24 binaries embed Go 1.26.11, `vcs.revision=f300ec1…`, `vcs.modified=false`, `-trimpath` and `CGO_ENABLED=0`. The macOS arm64 binaries are ad-hoc signed by the linker.
- The macOS controller answered `0.3.0-alpha.4` in `/health` and in its start line, the version that `build-release.sh` now sets.
- Reproducible: a build on macOS from a clean clone of `f300ec1` (`GOTOOLCHAIN=go1.26.11`, BSD tar) gave 24 of 24 binaries byte-identical to the official ones. `RELEASE-INFO.txt`, `README.md`, `LICENSE` and the docs are identical too.
- `govulncheck -mode=binary` found no vulnerability in the helper, the worker, the macOS `egresslab-controller-lab` and the Windows `egresslab-controller.exe`.
- Not checked: the build provenance (`gh attestation verify`); `gh` is not installed here.

Installation:
- The arm64 runtime went into both instances with the subshell under "Installing a release", after `sha256sum -c --ignore-missing` (6 of 6 binaries match; helper `e2fdd7d9`). Both helpers were stopped and no hold was left.
- The subshell's `rm -rf runtime-release` was left out in `egresslab`, in a fresh `mktemp -d` folder, where it has nothing to remove.
- Route B's config was staged in `egresslab-b` through `/dev/shm`, and the copy was shredded. Route A's stage from the soak was still in place.
- The macOS controller read the existing authority. Nothing was provisioned again.

Real run, release binaries only: two 15-minute soaks at the same time (`scripts/soak/macos-lima.sh -h 0.25 -f 7`), route A (`egresslab`, endpoint `Route A SOCKS`) and route B (`egresslab-b`, `Route B SOCKS`). The script ran against `egresslab-b` for the first time. The Mac was left idle.
- Both probed and held at the first attempt. B's first probe met a source without an answer (`EVIDENCE_UNAVAILABLE`, tunnel unchanged), and the script's retry succeeded.
- Requests: 60 per route. A: 59 matched, median 6.3 s, p95 13.5 s, max 17.0 s. B: 59 matched, median 1.6 s, p95 9.1 s, max 9.5 s. No mismatch.
- `wg0` down at 7 minutes on each:
  - the next traffic window found the drift (`addresses`) and faulted the lab;
  - one request per route failed at that moment (curl 97);
  - each recovery replaced its route on the first attempt of 3, at the same address, and the next requests matched.
- Monitor: 43 healthy checks on A and 39 on B. No monitor fault.
- Resources: helper RSS 11.7 to 12.1 MB, at most 24 descriptors and 9 threads, on each route.
- Teardown:
  - each released its hold in under 1 s with `generation_retired: true` and deleted its lab;
  - A's script left its helper running, since B still held its route at that moment (the script counts all holds). I stopped it once `list-reservations` was empty.
  - `egresslab-lab-recover` found nothing on either instance; no helper or namespace was left.
  - Journal: 104,120 to 110,808 bytes.
- **The slow-client finding again** (see "One-hour soak on macOS with Lima").
  - Each 2 KB/s download had received about 3.8 MB from its helper in its first 7 minutes: 3,767,720 bytes on A and 3,829,666 on B.
  - Both kept running for the 8 minutes from the fault to the teardown, which ended them.
- Afterwards both stages were revoked and both instances keep alpha.4. The pin, the epoch ledgers, and the Mac's key, authority and journal were not touched.
- Not run:
  - a release during downloads;
  - the Windows and WSL archives;
  - the provenance check.

### Concurrent probes in the backend (Step 40.2.6B, 2026-11-30)

The single-source and multi-source probes held the manager's write lock for the whole attempt, so one namespace's probe stopped every other namespace's probes and traffic windows. Now a probe holds what a traffic window holds: the manager's read lock and its namespace's window guard. The helper's lifecycle mutex still serializes probes above it, so nothing overlaps at runtime yet.
- **Locks:**
  - `lockProbeNamespace` tries `tryLockTrafficNamespace` every 20 ms until it gets the guard or its context ends. A probe waits; a traffic window still answers busy at once. A guard taken after the context ended is given back.
  - A probe and a traffic window of one namespace exclude each other. Those of two namespaces overlap.
  - `MultiProbePolicyPin` takes only the read lock.
- **A failed probe.**
  - It marks its tunnel faulted while it still holds the guard, so no later window or probe of that namespace uses it.
  - It then gives back the guard and the read lock, and `cleanupFailedProbe` takes the write lock: a read lock is never upgraded.
  - The cleanup removes exactly that attempt: the same tunnel, generation and fault. A tunnel already gone is fine. A replacement, or a tunnel not marked faulted, is left alone and reported as uncertain.
  - A source without an answer still leaves the tunnel as it was.
- **What a probe writes.** Traced: its own locals, the tunnel's `expectedIPv4` (the sticky address) and `faulted`, and the drift map through its lock.
  - `expectedIPv4` and `faulted` are written under the namespace's guard with the read lock, or under the write lock.
  - `linkRemoved` and the tunnel registry change only under the write lock.
  - `CurrentTunnelGeneration` keeps the write lock, since it reads `faulted`.
- **Callers.** On any probe error, a context that ended while waiting for the guard included, the lifecycle clears the tunnel and faults the lab, as before. Before this step the probe waited for the write lock with no deadline.
- **Tests** (`managed_concurrent_probe_test.go`, `namespace_traffic_lock_test.go`):
  - `TestManagedConcurrentProbes`: two multi-source probes with both probe windows open at the same moment, and a traffic window of A refused as busy meanwhile. Cases: both healthy, A failing, both failing. A failed tunnel is removed; the other keeps its new sticky address; no window stays open.
  - `TestManagedProbeBesideTrafficWindow`: A's probe, multi-source and single-source, stays open while B's traffic window opens and closes. Each namespace has its own firewall model: a probe kernel for A, a gate kernel for B.
  - `TestManagedProbeCleanupRejectsReplacement`: a tunnel already removed, no attempt, a healthy tunnel, and a replacement, healthy or faulted.
  - `TestNamespaceProbeLockCancellation`: a busy guard until the deadline, an ended context with a free guard, another namespace meanwhile, and no guard leaked.
- **Mutations, 16, all caught:**
  - either probe keeping the write lock;
  - either probe not marking the fault, not cleaning up, or dropping the cleanup's uncertainty;
  - the cleanup without its identity check or its fault check, accepting no attempt, or calling a removed tunnel uncertain;
  - the probe lock ignoring the guard, not waiting, ignoring cancellation while it waits, or keeping a guard taken with an ended context.
  - The first round, of 17, left four alive. The context check before each try duplicated the one after it, and is removed. The tests gained no attempt and an ended context with a free guard.
- **Runs:**
  - macOS (Go 1.26.11): the new tests 100 runs under `-race`; the guide's regression set (`TestManagedMultiProbe|TestManagedEgressProbe|TestManagedSticky|TestManagedConcurrentTraffic`) 20 runs under `-race`; `go test -race ./...`; `go vet` for macOS, Linux and Windows; `git diff --check`. All on the final code.
  - Linux, in `egresslab` (Go 1.26.11, which the toolchain line downloaded): `go vet ./...` and `go test -race ./...`; the new tests with the concurrent traffic tests 30 runs under `-race`; `TestManagedMultiProbe|TestManagedEgressProbe|TestManagedSticky|TestEgressMonitor|TestProxyStream|TestProfile` 5 runs under `-race`, in the agent and `helperipc`, the Linux-only proxy files included.
- Not covered: no two probes have run on a real kernel, and the helper does not overlap them yet.

### Concurrent traffic windows in the backend (Step 40.2.6A, 2026-11-30)

`ManagedTunnelBackend.WithTrafficWindow` held the manager's mutex from the first verification to the last, so two tunnels' windows could only take turns. Now two namespaces' windows can be open at once in the backend. The helper's lifecycle mutex still serializes them above it, so nothing overlaps at runtime yet.
- **Locks:**
  - `NetNSLabManager.mu` is an `RWMutex`. Topology changes (create, connect, disconnect, recovery) keep the write lock.
  - A window takes the read lock with `TryRLock`, so a topology writer that holds or waits for the lock goes first. A window also takes its namespace in `windows` (under `windowMu`), so one namespace never has two windows. The release is idempotent.
  - `ErrTrafficGateBusy`: nothing was checked or written, and the tunnel is not at fault. The helper maps it to `helperipc.ErrTrafficWindowBusy`, which the lifecycle answers with `LAB_BUSY`, as it does for a window refused as too late. A process found in the namespace (`ErrNetNSBusy`) still faults, as before.
- **What a window writes.** The whole window path was traced: the verification, the sealed-policy and firewall readbacks, the IPv6 check, the underlay, the peer and network checks, the gate, and the idle check.
  - Its only write to shared state is the drift map. Its other writes are to local variables.
  - The drift map now has its own `driftMu`, used only through `markDrifted`, `isDrifted` and `clearDrift` (`firewall_drift_state.go`); Go maps take no concurrent writers.
  - The other maps (`owned`, `underlay`, `tunnels`, `sealed`, `baseline`, `applied`) are only read in a window and written under the write lock.
- **Tests:**
  - the guide's four:
    - two namespaces' locks at once, a second lock on one refused, and a topology writer waiting for both;
    - a held writer refusing a window without leaking it;
    - a stale release leaving the replacement alone;
    - `TestManagedConcurrentTrafficWindows`: two windows with both gates open at the same moment, a second window on A refused as busy, the write lock unavailable meanwhile, and after both close, one gate each, no drift and both tunnels healthy;
  - added:
    - `TestManagedConcurrentTrafficWindowsDrift`: both closes fail at the same time, and both namespaces are marked drifted. Without the drift lock, this fails under `-race`.
    - "backend busy" in the lifecycle's refusal table: `LAB_BUSY`, with the lease, the lab and the health untouched.
- **Mutations, 8, all caught:**
  - the window taking the write lock, or the old blocking lock;
  - no exclusivity per namespace; a release that is not idempotent, or keeps its namespace;
  - the drift write without its lock (a data race);
  - busy reported as uncertain, or not mapped to `LAB_BUSY`.
  - The helper's mapping of busy (`runtime_linux.go`) has no test, like its mapping of too late.
- **Runs (macOS, Go 1.26.11):** the lock and concurrent tests 100 runs under `-race`; the guide's regression set (`TestManagedTunnel|TestManagedTrafficGate|TestManagedMultiProbe|TestSealed`) 10 runs under `-race`; `go test -race ./...`; `go vet` for Windows, Linux and macOS. These backend tests use fake kernels, and they run on macOS too.

### Open items and an external review (2026-11-30)

**Release v0.3.0-alpha.4, built locally only.**
- Built from a clean clone of `4f28e7a` with `GOTOOLCHAIN=go1.23.12` and `scripts/build-release.sh v0.3.0-alpha.4`.
- `shasum -a 256 -c SHA256SUMS` passed for all 8 archives. The binaries embed Go 1.23.12, `vcs.revision=4f28e7a…` and `vcs.modified=false`; the helper is `3aaac8d2`.
- It is a test build, not the release: only the "Release Build" workflow makes one.
- Since Go 1.23 carries the vulnerabilities below, the official alpha.4 should come from a commit with the Go upgrade. This local build stays unpublished, so no two artifacts share the name.

**Real-kernel test of two tunnels.**
- `TestManagedTunnelRegistryRealKernel` (`EGRESSLAB_TEST_REAL_KERNEL=1`, as root) ran in a disposable Lima instance, `egresslab-kernel`. It was made from `egresslab`'s `lima.yaml` with only `wireguard-tools` and `nftables`: no key, pin, vault or helper, and never trusted.
- It passed 6 runs of 6, in 0.44 s each. The run covered two real WireGuard tunnels with distinct marks, tables, links and generations; a colliding mark refused; a reconnect; a fault of A leaving B verifiable; and independent cleanup.
- After the runs, no namespace, table or `wg` link was left, and `ip rule` was back to its 3 default rules. The instance was then deleted.

**Bursts of new connections (the finding of 2026-11-30).** Measured from outside the lab namespace, on alpha.4:
- 24 at once spread over 6 hosts: 24 of 24, four times, whether started mid-window or during a monitor check.
- 24 at once to `speed.cloudflare.com` alone: 17 and then 16 of 24 mid-window, with dial failures (`DESTINATION_UNREACHABLE` at the worker's 3 s connect timeout); 24 of 24 once during a check.
- The same 24 to `speed.cloudflare.com` directly from the host's own address, with the same 3 s connect limit: 24 of 24 twice, each connected within 70 ms.
- So the tunnel takes 24 SYNs at once, and the losses depend on one destination and the VPN's address. That is most likely a per-address connection limit at that destination, not EgressLab. Nothing was changed.
- Side finding: once, all 24 failed with `isolated DNS resolution failed: invalid DNS response`, because the DNS cache shares one query among concurrent lookups of a name. The parser cannot say which DoH `Status` came back. Direct queries to `dns.google` answered `Status 0` 30 times of 30.
- **Never run a process inside a live lab namespace to measure it**, not even `ss`: a traffic window refuses to open (`ErrNetNSBusy`) while one runs, and that faults the lab.

**Slow readers reset by the destination (the finding of 2026-11-30).** The same URLs at 5 KB/s, directly from the host and through the proxy:

| Server | Direct | Through the proxy |
|---|---|---|
| Hetzner | closed by the server after 330 s, 1.7 MB (curl 18) | reset after 16 min 22 s, 8.3 MB read by the helper |
| OVH | ran its full 40 min, 12.3 MB, no reset | reset after 13 min 57 s, 7.6 MB read by the helper |

- Hetzner ends slow downloads itself.
- OVH does not reset a steady slow reader, but did reset the proxied one. The helper reads several MB ahead of the client, and the destination then sees its window stay nearly closed for minutes.
- Bounding the bytes in flight per stream would address it. That is a change of the relay's flow control, left as a decision.

**Fixes from an external review.** Each claim was checked against the code first.
- **Go 1.26.11.**
  - `govulncheck` (v1.10.0) found 37 standard-library vulnerabilities with a call path in the controller and 35 in the network agent, with Go 1.23.12, the toolchain of CI and releases. Go 1.26.0 still had 28; Go 1.26.11 has none.
  - Both `go.mod` files now say `go 1.26` and `toolchain go1.26.11`, so an older local Go downloads that toolchain.
  - Both modules pass `go vet`, `go test` and `go test -race` with it.
  - The macOS minimum stays 12.0, which Go 1.25 already needed.
- **`TestServeEndpointRecoveryAnyAddress`.**
  - The test stopped the endpoint as soon as the new hold was in the journal. The lease is prepared after that commit, so a stop could land in the preparation (`EGRESS_PREPARATION_UNCONFIRMED`).
  - It now waits until a CONNECT goes through the replaced route, as `TestServeEndpointRecoversAFault` does.
  - The failure was not reproduced on this Mac: 14 runs of the package under `-race`, 6 with `GOMAXPROCS=2`. The fixed test passed 10 runs under `-race`.
- **CI** has a `race` job: `go test -race ./...` for both modules on Linux.
- **Release provenance.** The release workflow attests every archive with `actions/attest-build-provenance` (`gh attestation verify ARCHIVE -R OWNER/REPO`). It needs `id-token` and `attestations` write permission. A private repository needs GitHub Enterprise Cloud for attestations.
- **Version.**
  - `control.Version` is a variable, set by `build-release.sh` with `-ldflags -X` to the release version, and `0.3.0-dev` otherwise. A build with the flag answered `0.3.0-alpha.4` in `/health` and in its start line.
  - The desktop app is `0.3.0` in `package.json`, `tauri.conf.json` and `Cargo.toml` (and `Cargo.lock`). That is numeric, since Windows MSI packaging is believed to refuse a non-numeric pre-release (not checked here).
- **CSP.** The production `connect-src` allows only `ipc:` and `http://ipc.localhost`. `yarn tauri:dev:hmr` merges `tauri.hmr.conf.json`, which adds the Vite dev server on 5173. This closes the dev-port item left from Step 37 for production builds.
- **Dead code.**
  - `staticcheck` found three unused functions in the controller, all thin wrappers: `readReservationJournal`, `reserveDurableEgress` and `parseDNSAnswer`. They are removed, and `staticcheck` is now clean on macOS, Linux and Windows.
  - The network agent is clean for Linux, its target. On macOS, `staticcheck` reports the code that only Linux files use.
- **Accessibility.** The two modals are `<div role="dialog">` instead of `<section>`, so svelte-check reports 0 errors and 0 warnings. Their style uses the `.modal` class only.
- **Docs.** `ARCHITECTURE.md` describes the proxy data plane that exists since Steps 34 and 35. `NEXT_MILESTONES.md` marks the frontend checks done; the native bundle is still open. `README.md` has a short quickstart for macOS with Lima.
- Not changed:
  - the SvelteKit audit findings, which concern the server side, while the app is built with `adapter-static`;
  - the file layout of the large packages, which the user chose to keep.
- **Runs with Go 1.26.11:**
  - macOS: `gofmt`, `go vet` (native, Windows, Linux), `go test` and `go test -race` for both modules; Prettier and svelte-check; the sidecar, `cargo fmt --check`, clippy with `-D warnings` and the 10 Rust tests.

**One-hour soak on macOS with Lima (`scripts/soak/macos-lima.sh`, 2026-11-30 14:19 to 15:20).**
- Setup:
  - runtime `egresslab`, with the local alpha.4 test build above (`4f28e7a`, Go 1.23.12, helper `3aaac8d2`);
  - automatic recovery with 3 attempts, and `wg0` taken down after 30 minutes;
  - one request at a time, rotating hosts, and one download from OVH at 2 KB/s.
- Requests: 240. 238 matched the route's address, none mismatched, and 2 failed. Latency of the matched ones: median 2.6 s, p95 8.9 s, max 13.2 s.
  - 14:49:59, right after the injected fault: `LAB_FAULTED` (curl 97). The window found the drift (`addresses`). The recovery replaced the route on its first attempt of 3, at the same address, and the next request matched.
  - 15:20:30: a request that had hung for 46 s (curl 16), ended by the second fault below.
- **A second fault, at the end, not injected.**
  - From 15:19:56 the Cloudflare source gave no answer five times in a row (`HTTPS_NO_ANSWER`, tunnel unchanged, health not renewed), and no stream ended through the tunnel either.
  - At 15:20:30 the health ran out, the last probe failed at its deadline, and the monitor faulted the lab. The recovery released the faulted hold. The teardown, 1 s later, stopped it (`stage-info` killed).
  - The cause of the silence is unknown: the VPN's path, or load on the Mac. The race and mutation tests of Step 40.2.6B were running there (under `nice`). The same kind of load from 15:15 to 15:19 had cost no check.
- Resources:
  - helper RSS 10.8 MB at the start, 11.3 MB at the end, at most 11.5 MB; 7 to 25 descriptors; 8 or 9 threads;
  - the lab's working set 6.3 to 15 MB;
  - journal 100,770 to 104,120 bytes;
  - 158 healthy checks.
- Teardown: the lab was deleted and the helper stopped with no hold. No namespace, table, probe or proxy process, or socket was left.
- **Finding: a slow client learns of a fault only after the buffered data.**
  - The download had 6,848,512 bytes when it ended at 15:15:36 with curl 56, after 3,340 s.
  - The helper had closed its stream at the injected fault, 14:49:59, after sending 6,882,707 bytes.
  - So about 3.2 MB were buffered between the helper and curl at the fault. curl kept receiving them for another 25.6 minutes, and the last 34 KB never arrived.
  - The next download is consistent with that: the helper sent 3.7 MB in its 4 min 52 s, to a client reading 2 KB/s.
  - The relay ends a client "at once" only when its reader reaches the end of the stream, and that end comes after everything buffered before it.
  - All of that data was read through the tunnel before the fault. This is the read-ahead of the OVH finding above.
  - Options, left as a decision:
    - the endpoint closes a faulted route's clients as soon as its recovery sees the fault;
    - per-stream bytes in flight are bounded, which would also address the OVH resets.

### Traffic windows, plane creation and releases under profile guards (Step 40.2.5, 2026-11-30)

Every operation that changes one profile's tunnel state now takes its profile's guard, then `LabLifecycle.mu`. The global lock stays; shutdown, shared containment and the Linux backend still need it.
- **Traffic window.**
  - The keeper's window takes the guard of its plane's profile.
  - The exported `WithPreparedTrafficWindow`, which names only a reservation, first resolves the attempt holding it under a `TryLock` of `l.mu` (`resolveTrafficWindowState`), releases it, and then takes the guards.
  - After the locks, the window checks the shutdown again, validates the registry, and requires the profile's registered attempt to be exactly the one it resolved or holds. A replacement meanwhile is refused, never used.
  - Health, the release barrier, the generation and the kernel gate are unchanged.
- **Releases.** `lockPreemptingProxyStreams` takes the profile's guard and `l.mu`, for checked and unchecked capabilities alike. The guard is not kept through the 5 s wait: when `l.mu` is busy, `tryLockProfileOperation` gives the guard back. `revokeEgressLease` already used the returned unlock.
- **Plane creation.** The locked path of `joinProxyPlane`, malformed snapshots included, takes the guard. Joining a running plane does not: its keeper holds the guard through each window.
- **Locks after this step:**
  - create, connect, verify, disconnect, delete, probes, candidate, lease preparation, release, monitor, traffic window and plane creation: the profile's guard, then `l.mu`;
  - the proxy fast path: neither;
  - shutdown, `ListLabs`, the policy read, shared containment and the exported window's reservation lookup: `l.mu` only.
- **Tests** (`profile_traffic_lock_test.go`, and `TestProfileProxyJoinGuard` on Linux):
  - the guide's five:
    - a busy profile opens no window by either entry point, and another profile's guard does not hold one back;
    - each window holds its own guard, not another's, and not the registry lock;
    - a window fault releases the guard and the lock;
    - a release waits for the guard, preempts its own plane, leaks no barrier, and keeps its capability;
    - on Linux, a new plane does not start past the guard, while a running one still takes requests;
  - added: a release whose capability does not check also waits for the guard.
- **Mutations, 11:**
  - caught (10):
    - each window, release or plane path on `l.mu` alone, the unchecked release included;
    - another key for either window's guard;
    - no pointer recheck;
    - no revalidation;
    - the exported window's lookup without containment;
    - the fast path behind the guard.
  - not covered (1): removing the check of shutdown and context after the locks. Both locks are taken with `TryLock`, so no test can make `Close` begin between the first check and the locks without a hook. It stays as a defense.
- **Runs:**
  - macOS: `TestProfileTrafficLock` 100 runs under `-race`; `go test -race` for `helperipc`; the window, monitor, revocation, barrier, cross-profile and safety tests 10 runs under `-race`; `go test ./...`; `go vet` for Windows, Linux and macOS;
  - Lima: `go vet`, `go test ./...`, `TestProfileTrafficLock` and `TestProfileProxyJoinGuard` 100 runs each under `-race`, the guide's Linux set (`TestProxyStream|TestProfileTraffic|TestProfileMonitor|TestProfileRevocation|TestProxyReleaseBarrier`) 5 runs under `-race`, and `-race` for `helperipc`.

### Monitor under profile guards (Step 40.2.4, 2026-11-30)

The monitor no longer takes `LabLifecycle.mu` before it walks the registry.
- **The new order:**
  1. it reads the membership with the registry's read lock, and releases it;
  2. for each attempt, it takes that profile's operation guard;
  3. it takes `LabLifecycle.mu`;
  4. it runs the unchanged `monitorProfilePreparedLocked`: registry and pointer checks, the lease binding, the release barrier, generation and address, health, fault and cleanup.
  - The probe still runs under `LabLifecycle.mu`, and the healthy line is logged off every lock.
- **Busy profiles.** A profile whose guard or lifecycle lock is busy is skipped and renews nothing. Another profile's guard does not hold the check back.
- **Divergence.** A diverged registry is shared, not one profile's. The monitor takes `LabLifecycle.mu` without waiting, validates again, and contains only if the divergence is still there. With the lock busy, it leaves the divergence for the next tick.
- `monitorPreparedLocked` is gone. `tunnelProfile` and `namespace` are immutable after registration, so the monitor reads them without `LabLifecycle.mu`; production code sets them only in `claimLocked`.
- **Tests** (`profile_monitor_lock_test.go`):
  - the guide's five:
    - a busy profile is not checked, and another profile's guard does not stop the check;
    - during the probe the monitor holds its own guard, not another profile's, and not the registry lock;
    - a stale attempt changes nothing;
    - a busy lifecycle lock leaks no guard. The health was made due here, so that a bypass would show.
    - a fault releases the guard and the lock;
  - added: the divergence path. A consistent registry is not contained. A diverged one is left alone while the lifecycle lock is held, and contained once it is free.
- **Mutations, 9:**
  - caught (8): the lifecycle lock without the guard; a guard never released; another profile's guard; no `settle` for `ListLabs`; the divergence contained without a recheck, waited for, or ignored; the registry held through the pass;
  - equivalent: walking `knownStatesLocked` instead of the validated list. The per-attempt check validates the registry again and contains.
- **Runs:**
  - macOS: `TestProfileMonitorLock` 100 runs under `-race`; `go test -race` for `helperipc`; the guide's regression set (`TestEgressMonitor|TestProfileMonitor|TestCrossProfile|TestProxyReleaseBarrier`) 20 runs under `-race`; `go test ./...`; `go vet` for Windows, Linux and macOS;
  - Lima: `go vet`, `go test ./...`, `TestProfileMonitorLock` 100 runs and the regression set 20 runs under `-race`, the proxy and stream tests 3 runs under `-race`, and `-race` for the whole module.

### Release barriers per reservation (Step 40.2.3, 2026-11-30)

`proxyHalt`, a helper-wide counter of releases waiting to preempt the streams, became `proxyReleaseBarriers`, keyed by the exact release binding. That binding is the revocation intent: profile, namespace, generation, authority and reservation. A release of one reservation no longer holds back another one's streams, keeper or monitor, not even another generation of the same profile. `LabLifecycle.mu` still serializes operations, and the 32-stream limit stays helper-wide.
- **The barrier:**
  - `begin` counts, so several releases of one reservation may wait at once, and returns an end that does nothing when called again;
  - `submit` queues a request only while no barrier stands for the plane's binding, under the barrier's read lock, so no request enters a queue after a barrier began.
- **`lockPreemptingProxyStreams`** now returns its unlock, or nil.
  - An unchecked capability only tries the lock, and raises no barrier.
  - A checked release raises its barrier until the unlock. While it waits, it cancels only a plane published for its own profile and namespace with exactly its binding, and it stops when the helper closes.
  - `revokeEgressLease` answers `RUNTIME_UNAVAILABLE` if the helper closed while it waited, and `LAB_BUSY` otherwise.
  - Preemption is not retirement proof.
- **Where the barrier is checked:**
  - the proxy fast path, through `submit` and with the request's own binding before it competes for the lock;
  - the locked join, which checks before reusing or creating a plane, and submits through the barrier;
  - the authorization before each dial, for a request queued before the barrier began;
  - the traffic window, which answers `LAB_BUSY` without faulting;
  - the monitor, which yields only to its own reservation's release and renews nothing meanwhile.
  - The global checks in `monitorPreparedOnce` are gone.
- `publishedPlane()` is removed. `git grep` finds no `proxyHalt` and no `publishedPlane()`.
- **Updated tests:**
  - the revocation tests use the returned unlock and check the barrier of each binding;
  - `TestProfileRevocationDropsTheBarrierForAnotherPlane` became `TestProfileRevocationBarrierIgnoresAnotherPlane`: the barrier stays on its own binding when another reservation's plane appears, and both are gone after the release gives up;
  - the proxy tests raise a barrier for another reservation, or for their own;
  - the monitor yields to its own release and not to another reservation's.
- **New tests** (`proxy_release_barrier_test.go`):
  - the guide's six: the binding's five fields; the count; 32 goroutines beside an anchor; queue admission; the traffic window for its own and another generation; an unchecked release;
  - added:
    - a release waiting when the helper closes answers `RUNTIME_UNAVAILABLE` within a second, without cleanup or barrier left;
    - on Linux, with its own release waiting, a live plane takes no request through the fast path, a request queued before is not authorized to dial, and the locked join starts no plane.
- **Mutations, 19, all caught or shown equivalent:**
  - caught on macOS:
    - a barrier by profile only; an end that is not idempotent, or keeps a zero count; a submit ignoring the barrier;
    - a checked release without a barrier, cancelling any plane of its profile, keeping its barrier on failure or after the unlock, or ignoring shutdown;
    - an unchecked release raising a barrier;
    - a closed helper answered `LAB_BUSY`;
    - the window ignoring the barrier, or faulting on it;
    - the monitor not yielding, or yielding to any release;
  - caught on Linux: the fast path's plain submit, or without its barrier check; the dial authorization without its check;
  - equivalent: the locked join without its barrier check, since its submit refuses through the barrier anyway; removing both is caught.
  - Two mutants did not compile at first and were rerun in a form that builds.
- **Runs:**
  - macOS: `TestProxyReleaseBarrier` 100 runs under `-race`; `go test -race` for `helperipc`; the revocation, monitor, profile, cross-profile and safety tests 10 runs under `-race`; `go test ./...`; `go vet` for Windows, Linux and macOS;
  - Lima:
    - `go vet` and `go test ./...`;
    - `TestProxyReleaseBarrier` 100 runs under `-race`;
    - the guide's Linux set (`TestProxyStreamClosedByRelease|TestProxyStreamRefusedWhileReleaseWaits|TestProfileRevocation|TestEgressMonitorYields`) 20 runs under `-race`;
    - the profile proxy, stream and safety tests 5 runs under `-race`;
    - `-race` for the whole module;
    - the added tests 50 runs under `-race`.
- Codex could not review it: the configured model is refused for this account.

### Shared shutdown and containment (Step 40.2.2C, 2026-11-30)

The helper-wide safety state left `LabLifecycle.mu`. `blockCreation`, `contained` and `closed` became `lifecycleSafety`, with a read-write lock of its own.
- **The three states:**
  - closed: no new operation;
  - creation blocked: no new resource or authorization, while a valid cleanup or release still runs;
  - profile contained: its ownership cannot be proven, so its namespace is never cleaned up.
- **Lifetime.** Every transition is one-way for the helper's lifetime, and production has no reset. Containing profiles also blocks creation, even with no profile named. The lock is never held across other work.
- **Shutdown.** `Close` marks the helper closed before it waits for `LabLifecycle.mu`, so new authorization stops while an accepted operation finishes. Then it invalidates every authorization and cleans up what it owns, as before. `snapshot` (`ListLabs`) answers `RUNTIME_UNAVAILABLE` once the helper is closed, on both its locked and busy paths. The lab registry's own `closed` stays as it was.
- **Proxy.**
  - The fast path takes no lifecycle lock, so it now checks `allowsAuthorization` (neither closed nor blocked) in each round, and refuses before the queue.
  - The locked join and the authorization before each dial keep their checks.
  - A request that passed just before shutdown can still enter a queue, so this is not yet a full shutdown barrier for several profiles.
- **Revocation.** A closed helper refuses it before the preemption, so no stream is cancelled for a release that cannot run; the check after the lock stays. A creation block never refuses a release.
- **Unchanged:** the order of checks and every error code. A lease mismatch only blocks creation and keeps the attempt's cleanup open. Inconsistent ownership contains every lab's profile.
- The old fields have no direct access left in production code. The tests go through setters that exist only in test files.
- **Tests** (`lifecycle_safety_test.go`, and two in `profile_proxy_linux_test.go`):
  - the guide's eight:
    - the transitions and the containment scope;
    - 32 goroutines containing and closing;
    - shutdown published while an operation holds the lock: no authorization, `ListLabs` unavailable, no cleanup until the operation ends, then everything deleted and new operations refused;
    - containment keeping its attempt and refusing the delete, with no retirement proof;
    - a release allowed while creation is blocked;
    - the policy read refused once closed;
    - the proxy fast path refusing a closed or blocked helper before the queue;
  - added:
    - shutdown alone not blocking creation, and containment of no profile still blocking it;
    - a closed helper refusing a release before the preemption, with the plane left running while another operation holds the lock;
    - the locked join and the dial authorization refusing a closed or blocked helper (Linux).
- **Mutations, 15, all caught or shown equivalent:**
  - caught on macOS:
    - `Close` closing after the lock;
    - containment without the block or without its profiles;
    - authorization ignoring the block or the shutdown;
    - the prepared-ownership containment naming no profile;
    - an ownership failure that only blocks;
    - a lease mismatch that contains;
    - the revocation without its early check, or refusing while creation is blocked;
    - a cleanup ignoring containment;
  - caught on Linux: the fast path, the locked join and the dial authorization without their checks. The last two survived the guide's tests; the added Linux test catches them.
  - Equivalent: removing the first `closed` check of `snapshot`. The busy path checks again; removing both checks is caught.
- **Runs:**
  - macOS: `TestLifecycleSafety` 100 runs under `-race`; `go test -race` for `helperipc`; the guide's regression set (`TestProfile|TestCrossProfile|TestRetirementStore|TestLabLifecycle`) 20 runs under `-race`; `go test ./...`; `go vet` for Windows, Linux and macOS;
  - Lima: `go vet`, `go test ./...`, `TestLifecycleSafety` 100 runs under `-race`, the regression set 20 runs under `-race`, `-race` for `helperipc` and for the whole module.
- Codex could not review it: the configured model is refused for this account.

### Tunnel registry under its own lock (Step 40.2.2B, 2026-11-30)

The registry's membership has its own lock now. The states' fields (evidence, candidate, lease, generation) still need `LabLifecycle.mu`, which still serializes every operation.
- **`profileTunnelRegistry.mu`** (an `RWMutex`):
  - the read lock covers lookups and validation, and the write lock claims, retirements and publication;
  - the proxy fast path still reads the published copy without any lock;
  - it is never held across a kernel or network operation, nor together with `retirementMu`.
- **Two layers.** The `…RegistryLocked` methods (`validateRegistryLocked`, `requireRegistryLocked`, `canClaimRegistryLocked`) need the lock held. `validateLocked`, `requireLocked`, `canClaimLocked`, `getLocked` and `cleanupStateLocked` take it themselves, and so do `claimLocked` and `retireLocked` with the write lock. So a claim or retirement validates without taking the lock twice.
- **Iteration.**
  - `validatedStatesLocked` returns the registered attempts in a list of their own, after validation, so no caller walks the map. The monitor, the traffic window's reservation lookup and the multi-probe policy read use it. The registry lock is released before the monitor probes or a window opens.
  - `knownStatesLocked` returns every attempt the map or the published copy names, even when they disagree. Only containment and shutdown use it (`invalidateAllAuthorizationLocked`), and the lock is released before any plane closes.
- `git grep 'tunnelStates.byProfile'` finds nothing in production code. Tests that change the map on purpose go through `setForTest` and `dropForTest`, under the write lock; one that also publishes takes the lock itself.
- **Tests** (`profile_registry_lock_test.go`):
  - the guide's five: two claims racing without `LabLifecycle.mu`, one admitted; 8 readers while a writer claims and retires 1000 times; containment seeing both sides of a divergence; the returned list detached from the map; no registry lock inside a traffic window;
  - added:
    - the readers also call every locked lookup (`getLocked`, `requireLocked`, `cleanupStateLocked`, `canClaimLocked`, `knownStatesLocked`);
    - no registry lock while the monitor probes.
- **Mutations, 15, all caught:**
  - the lock removed from the claim, the retirement, the list, `getLocked`, `requireLocked`, `cleanupStateLocked`, `canClaimLocked` or `knownStatesLocked`, and a read lock for the claim: each a data race under `-race`;
  - the list without validation; `knownStatesLocked` without the map or the copy; containment over the validated list only;
  - the registry lock held through the monitor's probes or through a window.
  - `getLocked`, `requireLocked` and `cleanupStateLocked` without their lock survived the guide's tests; the readers' extra lookups catch them.
- **Runs:**
  - macOS: `TestProfileRegistryLock` 100 runs under `-race`; the guide's regression set (`TestCrossProfile|TestRetirementStore|TestProfileOperation|TestProfileSnapshot`) 20 runs under `-race`; `go test -race` for `helperipc`; `go test ./...`; `go vet` for Windows, Linux and macOS;
  - Lima: `go vet`, `go test ./...`, the same two `-race` runs (with `TestProfileProxy` in the regression set), and `-race` for the whole module.
- Comments were cut to the invariants: lock order, the locks never held across kernel or network work, the compare-and-swap, and containment-only use. This applies to the files of Steps 40.2.1 to 40.2.2B.
- Codex could not review it: the configured model is refused for this account.

### Candidate retirement records under their own lock (Step 40.2.2A, 2026-11-30)

The first of the shared states moved out from under `LabLifecycle.mu`: the candidate retirement records, on which a release's proof rests. `LabLifecycle.mu` still serializes every operation, so nothing changes at runtime; the new lock is what will keep the records consistent once it does not.
- **`retirementMu`** (an `RWMutex`) guards `candidateRetirements`.
  - Only `candidate_retirement_store.go` touches the map; `git grep` finds no other production access.
  - It is never held across a kernel or network operation. It is taken after `LabLifecycle.mu`, never before it, and the store's methods never take `LabLifecycle.mu`.
- **The store:**
  - `registerCandidateRetirement` checks the nonce and the capacity again and inserts, in one step under the write lock; `canRegisterCandidateRetirement` is the read-only check that comes before the capability is consumed.
  - `candidateRetirementSnapshot` returns a copy, so a reader cannot change a stored record.
  - `bindCandidateRetirement` works like a compare-and-swap. It binds only if the stored record still equals the copy its caller checked, and refuses a changed one rather than overwrite it. It also refuses a binding to another reservation. For a lease preparation it also needs an unretired record not prepared yet, and records the preparation nonce.
  - `candidateRetirementConfirmed` reads the stored record now: retired, for this candidate, bound to this authority and reservation.
  - `markCandidateGenerationRetiredLocked` moved here and takes the write lock. It is still called only after a confirmed cleanup.
- **Callers:**
  - The candidate reservation checks through `canRegisterCandidateRetirement` and records through `registerCandidateRetirement`.
  - The lease preparation checks a copy. After the capability is consumed, it drops the candidate first and then binds; a refused bind returns `STATE_UNCERTAIN`, with the candidate already gone for good.
  - The revocation checks a copy and binds after the capability is consumed. Its cleanup runs with `retirementMu` free, since the cleanup marks the generation retired, and the receipt rests on `candidateRetirementConfirmed`, not on the copy taken before the cleanup.
- **Tests** (`candidate_retirement_store_test.go`):
  - the guide's four: a copy cannot change the record; 32 goroutines registering one nonce, one accepted; 32 goroutines for the last free slot, one accepted and the rest `LAB_LIMIT`; a stale copy refused, and a proof that names neither another reservation nor lets a retired candidate be prepared;
  - added: a current copy cannot move the binding to another reservation; confirmation is false before the cleanup and for another candidate; a preparation checked before a revocation bound the same reservation is refused and records nothing, and a candidate is not prepared twice.
- **Mutations, 19, all caught:**
  - in the store: a shared copy; registration without the admission, the nonce check or the capacity; a bind without the comparison, the binding check, the retirement check or the single preparation, or not recording the nonce; a confirmation without the retirement, the reservation or the candidate; marking any generation or any lab;
  - in the callers: the revocation deciding on its copy, or not binding; the preparation not binding; the candidate check skipping the store, or nothing recorded.
  - The binding check survived the guide's tests: the callers check the binding first, and the comparison keeps it unchanged. The added test pins it in the store itself.
- **Runs:**
  - macOS: `TestRetirementStore` 100 runs under `-race`, `go test -race` for `helperipc`, `go test ./...`, and `go vet` for Windows, Linux and macOS;
  - Lima: `go vet`, `go test ./...`, `TestRetirementStore` 100 runs under `-race`, the profile lock, cross-profile, revocation and candidate tests 20 runs under `-race`, and `-race` for the whole module.
- Codex could not review it: the configured model is refused for this account.

### Profile operation locks (Step 40.2.1, 2026-11-30)

The first step towards locks per profile. The lifecycle mutex stays, so the current invariants hold; nothing runs concurrently yet.
- **`profileOperationLocks`** (`profile_operation_locks.go`): one guard per profile, whether or not the profile has a tunnel attempt yet.
  - `tryAcquire` never waits: a second operation of the same profile is refused.
  - Each acquisition is its own token. `release` removes only that token, so a released guard cannot release a later one, and no entry is kept once an operation ends.
  - Its mutex guards only the map, and is never held across a network or kernel operation.
- **`tryLockProfileOperation`** (`profile_operation.go`): the profile's guard, then `LabLifecycle.mu`, both without waiting. If the mutex is busy, the guard is released at once. The release unlocks the mutex, then the guard. A function that holds `l.mu` never takes a guard.
- **Converted:** `execute` (create, connect, verify, disconnect, delete), `reserveEgressCandidate`, `prepareEgressLease`, `readMultiProbeTarget`, `executeMultiProbe` and `executeProbe`. Each validated its intent, the profile ID included, before the lock, so no guard is taken for an empty profile. A refusal still comes before the capability is consumed.
- **Not converted:**
  - the revocation, which has its own preemption;
  - the monitor and the traffic window, which the keeper holds through its windows;
  - proxy admission, which has a fast path without the lifecycle lock;
  - `Close`, `snapshot` and the multi-probe policy read.
  Their only lock is still `l.mu`, which every guard holder also takes, so they are still serialized with every operation.
- **Tests** (`profile_operation_locks_test.go`):
  - the guide's six: independent profiles, an empty profile refused, a stale guard, 8 goroutines on one profile, a busy lifecycle mutex leaking no guard (and no mutex), and a busy profile refusing a connect and a candidate without consuming either capability or touching the evidence;
  - added: `TestProfileOperationGuardsEveryEntryPoint`. With the profile's guard held, the lease preparation, the multi-source probe, the target read and the single-source probe each answer `LAB_BUSY` and reach no backend. With another profile's guard still held, each then succeeds with the same capability.
- **Mutations, 13, all caught:**
  - the map check, the empty profile, the token comparison, a release that keeps the entry;
  - a busy mutex keeping the guard; the mutex skipped; a release that keeps the guard;
  - each of the six entry points back on the mutex alone. Without the added test, four of these would have survived.
- **Runs:**
  - macOS: the step's tests 100 runs, and with `TestCrossProfile` 100 under `-race`; `go test ./...`; `go vet` for Windows, Linux and macOS;
  - Lima, with the toolchain below: `go vet`, `go test ./...`, the guide's `-race` run (100 runs), `go test -race` for `helperipc`, and `-race` for the whole module.
- Codex could not review it: the configured model is refused for this account.

### The race detector in Lima, and `b5a5d91` on two runtimes (2026-11-30)

**Toolchain.** `egresslab` has a Go toolchain and a C compiler now, so the network agent's tests run there from source, under `-race`:
- `gcc` and `libc6-dev` from Ubuntu (gcc 13.3);
- Go 1.25.1 for linux/arm64, checked against the SHA-256 that go.dev publishes, unpacked into `~/.local/sdk/go` for the normal user. Nothing is on the system `PATH`, and the helper does not use it.
- Copy a tree in (`git archive` of a commit, or a tar of the working tree) and run:

```bash
PATH=$HOME/.local/sdk/go/bin:$PATH CGO_ENABLED=1 go test -race ./...
```

`egresslab-b` has neither.

At `b5a5d91` (Steps 40.1.4B and 40.1.5), all passed:
- `go vet` and `go test ./...`, and `go test -race ./...` for the whole module;
- `TestCrossProfile` 100 runs, the registry, snapshot, monitor, window and proxy tests of Steps 40.1.4A and B 10 runs, and the guide's subset (`TestProfile|TestProxyStream|TestEgressMonitor`) 3 runs, all under `-race`;
- `TestProfileSnapshotConcurrentReaders` on 1 and 2 CPUs, 10 runs each, under `-race`.

**Real run** with the runtime and controller built from `b5a5d91` (helper `ce6f35cb`). The helper code is that of `2c40519`, Step 40.1.4B, and had not run on a real helper before.
- Setup:
  - both instances got the runtime in place of alpha.3, and the pin answered 5 of 5 on each;
  - each route probed and reserved at the first attempt, with different addresses;
  - both SOCKS5 endpoints were served with `-recover -recover-attempts 3`.
- Name requests matched on both routes, every 15 s on B.
- 16 downloads at once on A: all 16 connected, with no dial failure. Hetzner answered 14 of them with HTTP 429, its own limit, so this shows admission, not throughput. A name request during the burst matched.
- Both routes faulted at once (`wg0` down at 10:13:26):
  - each helper's traffic window faulted its lab within a second (`network configuration drifted: addresses`);
  - both routes were replaced at the same address by 10:13:42, using 1 of 3 attempts each;
  - `runtimes.json` kept both bindings with their new namespaces.
- Helper logs:
  - A: 11 healthy checks; B: 18;
  - none without an answer, no clock step, no authorization pause, and no dial failure;
  - the only faults were the injected ones.
- Teardown:
  - both holds released with `generation_retired: true`, and the labs deleted;
  - the helpers stopped, alpha.3 reinstalled in both instances, and the stages revoked;
  - nothing was left in either instance;
  - the journal went from 89055 to 95745 bytes.

### Cross-profile isolation (Step 40.1.5, 2026-11-30)

Tests only; no production code changed. They run the whole lifecycle while the tunnel passes from profile A to profile B, before the locking changes. `profile_isolation_test.go`:
- `TestCrossProfileIsolationLifecycle`, on one helper:
  - With A's lease and plane up, B's connect is refused because the slot is held, and nothing of A changes.
  - A failed cleanup of A keeps A registered and published, drops its plane and lease, and proves no retirement. B is still refused, with the same capability.
  - The confirmed cleanup retires A's generation and unpublishes A. B's capability, refused twice, then connects.
  - B's probe, candidate and lease form a new attempt, on generation B.
  - A's late probe, reservation and preparation, minted again, are refused. A's old keeper opens no window, and A's old monitor check does nothing.
  - A's late revocation answers `generation_retired` for A's generation. Deleting A's lab leaves B's tunnel, lease, health and plane alone, and B's retirement record open.
  - B's keeper then opens one window, for B's namespace and generation; a fake records both. B's monitor renews.
- `TestCrossProfileConcurrentAdmission`: two profiles connect at once.
  - One is admitted, and one tunnel reaches the backend.
  - After the winner disconnects, the loser's capability connects.
  - Over 300 runs each, the loser always got `LAB_BUSY` from the lifecycle's lock, never the slot refusal: the winner holds the lock through its connect.
  - Without `-race`, B won 300 of 300 (299 on one CPU). Under `-race`, A won 145 and B 155. So mainly `-race` covers both orders.
- Runs:
  - macOS: both tests 100 runs, and 100 under `-race`; `go test -race` for `helperipc`; `go test ./...` and `go vet ./...`;
  - Lima: both tests 100 runs, and the whole `helperipc` package.
- Mutations, each run against these two tests:
  - 5 caught: no claim limit; the capability consumed before the slot check; a failed cleanup retiring the attempt, proving its retirement, or keeping its authorization.
  - Not caught, by design (each checked): the pointer comparisons of the keeper's window and of the monitor. A's profile is gone from the registry, so its lookup alone refuses it. `TestProfileTrafficWindowRejectsStaleState` and `TestProfileMonitorRejectsRetiredAttempt` cover an older attempt of the same profile.
- All eight acceptance criteria hold. The race detector ran on macOS only, without the Linux-only proxy files.

### No idle state, lookups by profile (Step 40.1.4B, 2026-11-30)

The last step before locks per profile. It removes what still assumed one tunnel, except the limit itself.
- **No idle state.** The registry no longer keeps a state for "no tunnel". An empty registry holds no state, and `invalidateAllAuthorizationLocked` goes over the map and the published copy only.
  - `singleStateLocked` and `idleCleanLocked` are gone.
  - `validateLocked` checks the published copy against the map, then each registered attempt: a profile key, a state under that key, and a namespace.
  - It also refuses more than one attempt. The limit of one tunnel stays, and `canClaimLocked` still refuses a second claim with `LAB_BUSY`.
- **Lookups by profile.**
  - `requireLocked` takes the lab's own profile entry and requires the lab's namespace.
  - `cleanupStateLocked` returns the profile's attempt in its own namespace. With no attempt, a configured lab is uncertain, and a namespace that another profile's attempt holds is never cleaned up.
- **Retirement.** `retireLocked` refuses an attempt that still has evidence, a candidate, a lease or a plane. The cleanup drops them first, as before. The candidate generation stays on the state for the retirement proof.
- **Monitor.** One pass goes over every registered attempt with a lease, one after the other, and logs one healthy line each. The first failure ends the pass.
  - The registry is validated before the loop, so a diverged copy is contained even when no attempt has a lease.
  - A check holding an older attempt finds the profile's entry by key and compares pointers, so an attempt with the same profile and namespace is left alone.
- **Traffic window.**
  - The keeper's window takes its own attempt by profile and pointer.
  - The exported `WithPreparedTrafficWindow`, which names only a reservation, finds the attempt holding it and refuses a reservation that two attempts hold.
- **Proxy admission** checks the registry, then takes the request's profile entry; it no longer compares it with the one active state.
- **Multi-probe policy read.** It goes over every registered attempt: a faulted or unknown lab refuses it, as before.
- Unchanged: `publishedSingle()` and `publishedPlane()`, which the release's preemption watches, wait for the locks per profile.

Tests:
- `profile_registry_ownership_test.go`:
  - a retirement with evidence, a candidate or a lease is refused and changes nothing; once they are dropped it succeeds and keeps the candidate generation;
  - a monitor check holding an older attempt of the same profile and namespace probes nothing and renews nothing, and the registered attempt is then checked;
  - a disconnect leaves an empty registry and an attempt without authorization;
  - a second registered attempt, even published, is uncertain for every lookup and is not retired;
  - a monitor pass with a diverged copy and no lease contains;
  - both window entry points contain a diverged copy before opening anything, and so do the window and proxy admission (Linux) for an attempt with no lease left.
- `TestRetirementStateGuards`: the subtest that wrote a generation into the idle state now registers an attempt without publishing it; the connect is uncertain, and the capability stays unused.
- The test helper `current()` returns a detached empty state when nothing is published.
- `git grep` finds no `singleStateLocked`, `idleCleanLocked` or `tunnelStates.idle`.
- 17 mutations, all caught in the end:
  - each of the three authorization checks of a retirement;
  - the monitor's pointer comparison and its validation, and the keeper window's pointer comparison;
  - `requireLocked` ignoring the namespace;
  - the cleanup ignoring another profile's namespace, a configured lab, or its own attempt in another namespace;
  - the limit of one, the member checks, the published copy check and the claim limit;
  - the policy read ignoring a faulted lab;
  - the validation removed from the traffic window or from proxy admission.
- How the coverage grew:
  - The limit and the monitor's validation survived the guide's three tests; the next three tests were added for them.
  - The validation in the window and in proxy admission survived too. `preparedOwnerLocked` validates the registry again and contains a divergence, except for an attempt with no lease left, which was only refused. `TestProfileTrafficWindowContainsDivergenceWithoutLease` and, on Linux, `TestProfileProxyDivergenceWithoutLeaseContains` pin the containment there.
  - Three mutants did not compile at first (an unused variable). They were rerun in a form that builds, and each failed a test.
- Runs:
  - macOS: `go test ./...`, `go test -race` for `helperipc` and `agent`, the step's tests 20 runs in a row, and `go vet` for Windows, Linux and macOS;
  - Lima (`egresslab`, as a normal user): all 240 `helperipc` tests, the guide's subset (`TestProfile|TestProxyStream|TestEgressMonitor`) 3 runs, and the step's tests 20 runs;
  - the race detector needed cgo, which the instance lacked, so `-race` ran on macOS only, without the Linux-only proxy files. It ran on Linux later the same day; see "The race detector in Lima, and `b5a5d91` on two runtimes".
- Codex could not review it: on 2026-11-30 the configured model was refused for this account.
- The user committed it as `2c40519`. The two tests for an attempt with no lease came afterwards and are not in that commit.

### Tests on macOS and two Lima runtimes at `f677ce6` (2026-11-30)

Everything from the clock-step change to the published registry snapshot ran on macOS and Lima here, on `f677ce6` (Apple Silicon, Go 1.25.1). Until then it had run on Windows and WSL only.

Automated tests:
- macOS, both modules: gofmt, `go vet` (native, and for Windows, Linux and macOS on amd64 and arm64), `go test ./...` and `go test -race ./...` pass.
- The lock code, which had only compiled on macOS, ran through `flock`:
  - in `internal/control`, the runtime state, profile and credentials lock tests (8 tests) passed 20 runs in a row under `-race`;
  - in the lab CLI, the binding and recovery lock tests (8 tests) passed 10 runs in a row under `-race`.
- `TestHTTPConnectWithCurl` ran with the system curl.
- Lima (`egresslab`, as a normal user): every network agent package's Linux test binary passes:
  - `agent` (307 tests) and `helperipc` (230 tests, 434 with subtests), whose profile, snapshot, registry, proxy stream, traffic window and clock-step tests also passed 3 runs in a row;
  - the helper, `helperctl`, the probe worker, `helperauth` and `labcli`;
  - `TestManagedTunnelRegistryRealKernel` skips without its opt-in.
- Desktop, unchanged since 2026-11-27: Prettier, svelte-check (0 errors, the 2 existing a11y warnings), the sidecar, `cargo fmt --check`, clippy with `-D warnings`, and the 10 Rust tests pass.

Real run:
- Setup:
  - both instances got the runtime built from `f677ce6` in place of alpha.3 (helper `d49cb6e6`);
  - the macOS controller from `f677ce6` used the real data folder;
  - the pin answered 5 of 5 from each instance, and both guest clocks were within 0.14 s of the host's.
- Runtime A:
  - probed and reserved at the first attempt;
  - `serve-endpoint -recover -recover-attempts 3` served the SOCKS5 endpoint;
  - a temporary `http-connect` endpoint for the same profile, created through the API, was served without `-recover` and deleted afterwards.
- Name requests: through `socks5h` and through HTTP CONNECT, every request to api4.ipify.org and ifconfig.me left from the reserved address. Wrong or missing proxy credentials got 407.
- **Bursts.** 24 downloads at once (20 KB/s for 90 s) from speed.cloudflare.com, twice:
  - 18 and then 16 ran at full rate;
  - 6 and then 8 failed with `DESTINATION_UNREACHABLE`, each time all in the same second, 3 s after the traffic window that followed a monitor check had opened. 3 s is the dial worker's connect timeout.
  - The controller logged each one as `RUNTIME_UNAVAILABLE: helper refused the proxy stream`.
  - On 2026-11-27, before the DNS cache, 2 of 24 had failed, at their DoH lookups. Now the 24 CONNECT dials share one lookup and all start together when the window opens. Some of them do not connect within 3 s. Whether that comes from packets lost in the tunnel or from starting 24 workers at once on 2 vCPUs was not established.
  - A name request during the burst matched.
- **Recovery on A.**
  - `wg0` was taken down at 09:18:13, and the monitor faulted the lab at 09:18:17.
  - 3 requests were refused meanwhile.
  - The route was replaced at the same address, using 1 attempt of 3, and requests matched again from 09:18:32.
  - The three 5 KB/s downloads ended at the fault (`streams closed`). By then the helper had sent about 4.6 MB down each stream, against about 1.4 MB read, and curl went on reading the buffered data afterwards.
- The HTTP CONNECT endpoint without `-recover` answered 403 after that fault (`reservation is not held`), as documented. Its log has `proxy client: isolated DNS resolution failed: destination not allowed`, then `reservation is not held`.
- Runtime B reserved too, with a different address, and both routes matched.
- **Both routes faulted at once.**
  - `wg0` was taken down on A and B at 09:26:23.
  - B's traffic window faulted B at 09:26:24 (`network configuration drifted: addresses`); A's monitor faulted A at 09:26:28.
  - B was replaced at 09:26:33 and A at 09:26:41, both at the same address. A had then used 2 of its 3 attempts for the process.
  - `runtimes.json` kept both bindings, each with its new namespace. This is the case the runtime state lock was made for, and it is the first time it has run on macOS.
- **Long downloads.** Three 5 KB/s downloads ran from 09:30 with no fault, two on A and one on B. Cloudflare answered 429 by then and was left out.
  - Each one ended on the destination's side. The helper logged `download: connection reset` after 12 min for OVH (7.0 MB), after 14 min 45 s for Hetzner on A (8.1 MB), and after 16 min 35 s for Hetzner on B (8.5 MB).
  - By then curl had read about half of that. It read the buffered rest for several more minutes, then got the reset (curl 56).
  - So the closes left unexplained on 2026-11-27 (1008 to 2162 s) were most likely the same. The helper and the path behind it buffer several MB ahead of a slow reader, and the destination probably gives up on a connection whose window stays nearly closed. The helper ended none of them.
- Monitor: A had 116 healthy checks and B had 84. None went without an answer, and there was no clock step and no authorization pause. The only faults were the injected ones. Name requests every 30 s during the long downloads: 39 of 39 matched on both routes.
- Teardown:
  - both listeners stopped on SIGINT;
  - both holds released in 0.3 s with `generation_retired: true`, and both labs deleted;
  - the temporary endpoint deleted, with its credentials nonce;
  - the helpers stopped, alpha.3 reinstalled in both instances (6 of 6 binaries match), and the stages revoked;
  - `egresslab-lab-recover` found nothing, and no namespace, table, `wg` link or `/dev/shm` folder was left;
  - the journal went from 80689 to 89055 bytes; `state.json` and `runtimes.json` are back to their earlier content.
  - The controller of `f677ce6` left its lock files and `endpoint-credentials/` in the data folder. The latter holds the nonces of the two SOCKS5 endpoints. An alpha.3 controller ignores both.
- Not run:
  - `TestManagedTunnelRegistryRealKernel`: it needs a disposable VM without a helper, and neither instance is one;
  - a soak run;
  - the desktop window checks.

### Published registry snapshot (Step 40.1.4A, 2026-11-29)

- **The registry's lock-free side.**
  - `active`, a pointer to the one state, became `published`: an immutable copy of the registry's map, made by `claimLocked` and `retireLocked` after each change. The copy holds the same state pointers; the states are never copied, and a published map is never changed.
  - Under the lock, `singleStateLocked` first checks the copy against the map, pointer for pointer: an empty map is published as nil, never as an empty copy. `requireLocked`, `cleanupStateLocked`, `canClaimLocked` and `retireLocked` all go through it. Nothing republishes to hide a difference: it is `STATE_UNCERTAIN`, and where the caller contains, it contains.
  - Containment covers the map's states, the published ones (a state missing from the map included), and the idle one.
- **Lock-free readers.**
  - The proxy fast path reads one snapshot. Another profile's tunnel refuses the request at once, even with no plane; before, it waited for the lock and gave `LAB_BUSY` while a keeper held it. The fast path still comes before the release barrier.
  - A malformed snapshot (empty, several entries, a nil state, a state under another profile's key) is `STATE_UNCERTAIN` for any profile. With the lock free and the barrier down, the request takes the lock and the locked path contains the divergence, as a missing `active` pointer used to reach that containment. With the barrier up, the locked path answers `LAB_BUSY` before it checks.
  - The release's preemption watches `publishedPlane()`, the plane of the one published state.
- **No production use of `current()`.** It now lives in a test file, so production code cannot call it. The multi-probe policy read, its last caller, uses `singleStateLocked()`; an inconsistent registry now refuses it with `STATE_UNCERTAIN`, without containing, as it is only a read.
- Still one tunnel at most: this changes how states are published and looked up, not admission.
- **Codex: 4 risks, all with an inconsistent registry, and 4 test gaps.**
  - Fixed:
    - an empty copy beside an empty map passed the check, so a claim could overwrite it;
    - a copy of `{A: nil}` gave `STATE_UNCERTAIN` to A's requests but an authorization refusal to B's;
    - a malformed copy refused without ever reaching the containment.
  - Left: with a malformed copy of several entries, the release's preemption sees no plane, so it may wait out its 5 s and give `LAB_BUSY`. It releases nothing wrongly, and the monitor's next check of the lease, or the next traffic window, contains the divergence (both call `singleStateLocked` and contain on its error). Preemption by profile belongs to the step that allows several tunnels.
  - Test gaps fixed:
    - the concurrent test could end before any reader saw a state, and never published a plane;
    - the snapshot refusals ran with the barrier down;
    - the rewritten registry tests checked `publishedSingle() == nil`, which an empty or malformed copy also passes; they now check for no publication, or the key and pointer;
    - the containment subtest did not check that no cleanup ran.
- **Tests:**
  - `profile_tunnel_snapshot_test.go`:
    - membership across claim, retirement and a new claim, with a snapshot already read left as it was, and the published map a copy of the registry's;
    - divergence refused: in either direction, another state published under the profile, or an empty copy, which a refused claim leaves in place;
    - only the lab's exact attempt accepted: an older attempt or one with a plane is not retired, a lab colliding in profile or namespace is neither required nor cleaned up, and a state naming another profile than its key is uncertain;
    - readers without the lock while a writer claims, publishes and withdraws a plane, and retires, at least 1000 times and until a reader has seen a state.
  - `TestProfileProxySnapshotLookup` (Linux): with the lock held and the barrier up, another profile's request is refused at once, and four malformed snapshots are uncertain for both profiles. `TestProfileProxyMalformedSnapshotContains`: with the lock free, a malformed snapshot is contained.
  - The policy read with an inconsistent registry, and the containment of a registered state that was not published: its plane and lease cleared, no cleanup, the attempt kept.
  - The older tests read `publishedSingle()` or `lookupPublished()` instead of `active`; the two that broke the registry on purpose now drop the publication. Two tests that change a state's profile now find it by key, since `publishedSingle()` no longer returns a state under another profile's key.
  - In WSL: `go test ./...`, `go test -race ./internal/helperipc`, the snapshot tests 10 runs under `-race`, and the proxy, cleanup and stream tests 3 runs. On Windows: `go test ./...`, the snapshot and registry tests 20 runs, and `go vet ./...` for Linux, Windows and macOS. Windows has no race detector here.
  - The concurrent test on 1 and 2 CPUs: 50 runs each on Windows and in WSL, and 10 each under `-race` in WSL, since it fails after 10 s if no reader sees a state.
- **Mutations, 28 caught** (run in WSL, the full `helperipc` package each, `-race` for the first). 5 survived the first run, all in the rewritten locked lookups: a cleanup ignoring a profile or namespace collision, or taking its own state in another namespace; a retirement of an older attempt, or of one with a plane; a state under another profile's key. `TestProfileRegistryRefusesWrongState` was added for them. The 28:
  - the 7 on the locked lookups: those 5, a cleanup forgetting a configured lab, and `requireLocked` ignoring the namespace;
  - publishing the registry's map itself;
  - a claim or a retirement that does not republish;
  - the check skipped, or without the pointer comparison, the lost-publication case, the length comparison or the empty-copy case;
  - a dirty idle state accepted;
  - containment skipping the snapshot, or the map;
  - in the fast path: another profile falling through, a malformed snapshot trusted, or refused without the containment;
  - `single()` beside two entries, or under another key;
  - preemption seeing no plane;
  - the policy read ignoring the registry;
  - and last step's fast-path mutations again: the reservation alone, the UID ignored, the barrier first.

### Linux tests and the race detector after the soak (2026-11-29)

Run in WSL as a normal user, once the third soak run had ended and torn down, on the tree of Step 40.1.3D:
- network-agent: `go test ./...` and `go test -race ./...` pass. That includes the Linux-only tests that had only compiled since the tunnel registry (Step 39.1), among them the release tests `TestProxyStreamRefusedWhileReleaseWaits` and `TestProxyStreamClosedByRelease`.
- controller: `go test ./...` passes. `-race` found a race in a test, `TestServeEndpointRecoveryHoldsTheBinding`. A fake runtime's hook ran `unbind-profile` through the harness from the supervisor's goroutine, while the test goroutine used the same harness; both wrote its output buffer. The hook now uses `runAside`, with its own output and runtime lookup, and the package passes `-race` 3 runs in a row.
- So the lock tests of the binding and credentials locks (`TestLockProfileBinding`, `TestLockProfileRecovery`, `TestEndpointCredentialsConcurrentFirstLoads`, the binding race tests) now ran on Linux, through `flock`. On macOS that code had still only compiled; it ran there on 2026-11-30 (see "Tests on macOS and two Lima runtimes at `f677ce6`").
- Not run: the opt-in real-kernel test of two tunnels (`EGRESSLAB_TEST_REAL_KERNEL=1`, as root).

### Profile-aware proxy admission (Step 40.1.3D, 2026-11-29)

- **Admission by binding.**
  - A stream request must name exactly the prepared lease's binding: profile, namespace, generation, reservation, authority, runtime, egress address and nonces. `matchesProxyBinding` rebuilds that binding from the plane's revocation intent; `NewRevokeEgressLeaseIntent` changes only the operation.
  - The lock-free fast path refuses another binding, or another UID, before any queue, instead of falling through to the locked path. It reads only the published plane's immutable fields.
  - The locked path finds the state by the request's profile, refuses another binding before it touches a plane, and refuses (`STATE_UNCERTAIN`) a plane in the state that does not serve its lease. Before, it closed a plane of another reservation and started a new one.
  - A plane in a state always serves that state's lease: a new lease comes with a new state, or after its plane was swapped out.
- **The keeper's chain.** `authorizeProxyRequestLocked(state, plane, req, k)`, `holdProxyWindowLocked` and `runProxyPlane` carry the keeper's own state and plane. A dial is authorized only for the state's current, uncancelled plane, of the keeper's UID, matching both the request and the lease, with the capability's intent equal to the request's.
- `proxy_stream_linux.go` no longer calls `current()`. Two uses are left: the release's preemption, and the multi-probe policy.
- **Codex, 1 finding and 3 test gaps, all fixed.**
  - The plan checked the release barrier before the fast path. A release of another reservation raises it for a moment when it first finds no plane, so a valid stream of the newly published plane got `LAB_BUSY`, its capability already consumed. The fast path comes first again, as before this step.
  - The tests ran the fast path with the lock free, never with the barrier up, and never offered a valid request to a closing plane or to one not serving the lease.
- **Tests** (`profile_proxy_linux_test.go`, Linux, no root):
  - with the lock held, as a keeper holds it, requests for another profile, namespace, generation, reservation, authority, egress address or UID are refused before the queue and leave the plane alone, while the right binding joins, even with the release barrier up;
  - the locked path refuses another binding with and without a plane, and another UID, replaces a closing plane, and refuses a plane that does not serve the lease;
  - a stale plane authorizes no dial, and the current one does.
  - In WSL: the new tests passed 20 runs in a row, the proxy stream and gate tests 3, and `helperipc` `-race`. On Windows: `go test ./...`, and `go vet` for Linux, Windows and macOS.
- **Mutations, 8 caught** (run in WSL):
  - a fast path checking only the reservation;
  - the barrier checked before the fast path, the Codex finding;
  - no barrier before the lock;
  - no binding check on the locked path;
  - a plane not serving the lease replaced;
  - a stale plane authorizing a dial;
  - the UID ignored on either path. The fast-path UID mutation survived the first run, and the UID cases were added for it.

### Profile-aware monitor and traffic gate (Step 40.1.3C, 2026-11-29)

- **Monitor.**
  - The monitor reaches the registered attempt through `singleStateLocked`, a stand-in until it walks the registry, and checks that attempt's lease through `preparedOwnerLocked`. The lease must be the state's own, on the state's lab, profile, namespace and candidate generation.
  - The overlay and the "due while streams run" rule now take only a plane that `matchesPreparedLease`: same profile, reservation and full revocation intent, generation included. Before, the reservation and profile were enough.
  - The contradiction flag is read from the state.
- **Traffic gate.**
  - The keeper opens windows through `withProfileTrafficWindow`, bound to its own state and plane. A keeper of an older attempt, a plane that is no longer the state's or no longer matches the lease, a cancelled plane, or another UID is refused with `errLabAuthorization`. Nothing is faulted, so a late keeper cannot hurt a newer attempt.
  - `WithPreparedTrafficWindow` stays for the tests.
- **Two kinds of inconsistency.**
  - An inconsistent registry, which no longer tells which lab owns the kernel resources, runs `containPreparedOwnershipLocked`:
    - `blockCreation`;
    - every state's authorization dropped;
    - every lab contained and faulted, with no cleanup and no retirement proof.
  - A lease that is not its attempt's (another profile, namespace or generation) under a consistent registry drops that state's authorization and sets `blockCreation`. The attempt's release and cleanup stay open, so the address can still be freed.
  - Before, both only set `blockCreation` and dropped the authorization. A failed VPN check still cleans up its own tunnel, as before.
- Unchanged: the verification deadlines, the firewall, reservations, the lock and the one-tunnel gate. The only `current()` left is in the proxy and policy paths.
- **Tests.**
  - The overlay test binds its planes to the lease and refuses a plane of another generation or profile.
  - `profile_traffic_window_test.go`: these are refused without faulting the current attempt:
    - an older attempt's keeper;
    - an old plane, while the current one still opens;
    - a plane of another generation.
  - The current plane is also refused for another UID, or once cancelled.
  - Contained without probe, cleanup or retirement proof, and not deletable afterwards: the monitor and the gate on an inconsistent registry.
  - A lease mismatched in namespace or generation loses its authorization without containment, and its release then retires the generation.
  - A streaming plane of another generation does not bring the check forward.
  - 318 helperipc tests pass, the new ones 20 runs in a row and the monitor and gate tests 10; `go test ./...`, and `go vet` for Linux, Windows and macOS.
- 13 mutations, 12 failed a test. The one left is the gate's explicit ownership check, which is equivalent in a one-lab fixture: without it the generation read refuses the wrong owner, and the cleanup's own containment gives the same result for that lab. It differs only in whether other labs are contained too, and the fixture cannot add a lab while a tunnel exists.
- **Codex, 1 finding and 2 test gaps, all fixed.**
  - Containing every lab on a lease mismatch alone stranded labs of other profiles, and blocked the attempt's own release, which needs its cleanup to retire the generation. So the address stayed held. A lease mismatch under a consistent registry now drops only that attempt's authorization.
  - The wrong-generation overlay case was already due by the interval, so it did not test the early-check rule. A streaming case of another generation now does.
  - The gate tests lacked a cancelled current plane and another UID.
  - Not covered here: the keeper's own exit after a refusal, with a replacement plane published, which only runs on Linux.
- Not run: the keeper itself, which only builds on Linux, and the race detector.

### Profile-aware cleanup and revocation (Step 40.1.3B, 2026-11-29)

- **Cleanup by state.** `cleanupStateLocked(lab)` tells a lab without a tunnel from broken ownership. These are refused as inconsistent:
  - a broken one-tunnel invariant;
  - a configured lab without a state;
  - an active state naming the lab without its own entry.

  `clearTunnelLocked`, `disconnectTunnelLocked` and `verifyTunnelLocked` now fail closed on those through `failTunnelOwnershipLocked`:
  - `blockCreation` until a restart;
  - every state's authorization dropped;
  - the lab faulted;
  - `STATE_UNCERTAIN`;
  - no namespace cleaned up.

  Before, `clearTunnelLocked` returned nil when it found no state, and a delete went ahead. A contained lab stays contained: retries and shutdown leave its namespace for recovery.
- **Authorization per state.** `invalidateAuthorizationLocked` drops one state's plane, evidence, candidate and lease, and keeps its candidate generation. `invalidateEvidenceLocked` and `closeProxyStreamsLocked` are gone.
  - The monitor and the traffic window, which already set `blockCreation` on inconsistent ownership, drop all authorization; so does `Close`.
  - The state is retired before its generation is marked retired, so the proof never comes before the state is gone.
- **Preemption bound to its reservation.**
  - A plane records the revocation intent of its prepared lease before it is published.
  - A release cancels the plane, and holds new streams back, only for that reservation (or when no plane runs).
  - A release of another reservation never cancels it. Unlike the plan, which answered `LAB_BUSY` at once, it waits for a gap between the keeper's windows (6 s each, 250 ms apart) until its 5 s deadline, without holding new streams back.
- **Codex, 4 findings, all fixed.**
  - Two candidates can share a generation. The older one's release, taking the lock in a gap, retired the generation under the other's prepared lease and closed its streams. The plan's immediate `LAB_BUSY` only made that rarer, since a retry could land in a gap too. Such a release now gets `LAB_BUSY` while another reservation's lease is prepared. That lease's own release retires the generation, and with it the older candidate, whose release then succeeds without kernel work.
  - A release that found no plane raised the barrier even when another reservation's plane was published right after. The barrier now follows the plane each round.
  - A verify passed beside an orphan registry entry. `requireLocked` now also requires exactly one entry while there is one tunnel.
  - The containment tests had no live plane or lease to drop.
- **Codex, second round, 3 findings, 1 fixed.**
  - A retried delete, or shutdown, found the contained lab faulted and took it for one without a tunnel, so its namespace was deleted. Containment is now sticky: a contained profile's lab is never cleaned up again until a restart.
  - Documented, not changed:
    - A stream opener that passed the halt check just before a release raised it can publish a plane whose window setup outlasts the release's 5 s wait. The release then gets `LAB_BUSY` and can retry. The race predates this step.
    - An older candidate's release stays `LAB_BUSY` as long as the other candidate's prepared lease is neither released nor torn down, for example when its preparation reply was lost. Releasing that lease, or a disconnect or delete of the lab, retires the generation and frees it.
- **Tests.**
  - `profile_cleanup_test.go`:
    - a missing registry entry refuses the delete and is contained;
    - deleting another lab leaves the tunnel;
    - a disconnect clears the retired state's authorization and keeps the proof;
    - three releases of other reservations neither cancel nor halt, and the plane's own release cancels it;
    - another reservation's release takes the lock in a gap without holding new streams back;
    - a verify without a registry entry, or beside an orphan one, is contained;
    - two more inconsistent registries refuse a delete;
    - the containment closes a detached state's plane and drops its lease;
    - an older candidate's release waits for the prepared lease's own release;
    - a release lets go of its barrier once another reservation's plane appears.
  - 307 helperipc tests pass, the new ones 20 runs in a row; `go test ./...`, and `go vet` for Linux, Windows and macOS.
  - The Linux-only release tests (`TestProxyStreamRefusedWhileReleaseWaits`, `TestProxyStreamClosedByRelease`) only compiled here.
- 15 mutations, each failed a test:
  - containment: an inconsistency cleaned up silently, no containment, containment keeping the authorization, or not sticky;
  - preemption: any plane cancelled; another release holding streams back, keeping the barrier, or giving up at once;
  - cleanup: a configured lab without a state allowed; the invariant skipped; orphan entries allowed; a verify without the owner check; a retirement keeping the authorization; an invalidation keeping the plane;
  - an older candidate released under another's lease.

### Profile-aware authorization lookup (Step 40.1.3A, 2026-11-29)

- **What changed.**
  - `requireLocked(lab)` returns the registry's state for exactly that lab: same profile, same namespace, and the active one while there is one tunnel.
  - These now use it instead of the active state:
    - the generation-bound probe;
    - the target read;
    - the single-source probe;
    - the candidate and its retirement record;
    - the prepared lease;
    - the generation read (`currentGenerationLocked(lab)`).
  - `clearTunnelLocked` checks the state's profile before any cleanup.
  - The revocation requires that lab's state too, before it consumes the capability.
  - The prepared-lease `LAB_BUSY` checks of the candidate and of the probe moved from before the lab lookup to after it, still before the capability is consumed. Only another profile, or a lab no longer configured, now gets an earlier refusal instead of `LAB_BUSY`.
- **Unchanged:** the monitor, proxy, retirement and lifecycle paths still read the active state; those are later steps.
- **Checked:** every caller of the generation read already checked, before it, that its lab holds the tunnel, so the new refusal changes no case that worked. That includes the revocation path.
- **Tests.**
  - `profile_authorization_test.go`: a state whose namespace no longer matches its lab is refused, with no capability consumed, by:
    - the target read;
    - the generation-bound probe;
    - the candidate;
    - the lease;
    - the single-source probe.
  - These are refused too:
    - a wrong owner's generation read, which also records no contradiction;
    - the cleanup of a wrong owner;
    - a candidate record for another namespace;
    - a revocation on a faulted lab with a wrong owner, which keeps its capability.
  - The active state alone, without its registry entry, authorizes nothing.
  - 291 helperipc tests pass, the new ones 20 runs in a row; `go test ./...`, and `go vet` for Linux, Windows and macOS.
- 11 mutations, 9 failed a test. The two left (the target read and the lease reading the active state) are equivalent while there is one tunnel: the generation read right after them refuses a wrong owner too. They will matter once several states exist.
- **Codex, 2 findings, both fixed.**
  - A revocation tolerates a faulted lab's generation read error, so it also let through the read's new ownership refusal. The capability was then consumed, and the cleanup refused. It needed an inconsistent registry. The revocation now calls `requireLocked` itself.
  - Tests did not retry the probe's capability after its refusal, and did not cover a lookup by the active pointer alone.

### Tunnel state registry (Step 40.1.2, 2026-11-29)

- **Registry.** `LabLifecycle.slot` became `tunnelStates`, a `profileTunnelRegistry`: states by profile, plus an atomic pointer to the active one; still at most one.
  - Every former `l.slot.X` reads `l.tunnelStates.current().X`. `current()` returns the active state, or an idle one while none is registered. Step 40.1.3 replaces this bridge with lookups by profile.
- **A new state for each attempt.**
  - `connectTunnelLocked` checks the registry before it consumes the capability, and claims a new state before any kernel change.
  - A stage the vault refused retires that state at once.
  - `clearTunnelLocked` retires the state only after `CleanupStage` succeeded, and keeps it on a failed cleanup.
  - A new attempt therefore inherits no evidence, candidate, lease or stream, as before, but now because its state is new.
- **The proxy keeper** gets the state its plane was stored in, and clears only that state's plane. Its `CompareAndSwap` already left a later plane alone; now it cannot even look at a later state.
- **Checked before the rewrite:** every write of a non-empty value into the slot is guarded, under the lock, by a check that the profile holds the tunnel, so nothing lands in the idle state. Only one test writes it there on purpose, as before: a candidate generation left over, which still refuses a connect.
- **Tests.** `profile_tunnel_registry_test.go`:
  - a new state per attempt, and B never reuses A's;
  - the one-tunnel limit;
  - a refused stage that leaves nothing behind and the lab sealed;
  - a failed cleanup that keeps its state until a retry succeeds.

  The 280 existing helperipc tests are unchanged and pass, 283 with the new ones. The registry tests passed 20 runs in a row, and the package 3 runs. `go test ./...` passes; `go build` and `go vet` pass for Linux, and `go vet` for Windows and macOS.
- 9 mutations, each failed a test:
  - an attempt not registered, or claimed but not made active;
  - a refused stage keeping its state;
  - a state retired before the cleanup;
  - a dirty idle state allowed;
  - a second attempt allowed;
  - a retired state left active;
  - a new attempt reusing the idle state;
  - an invalidation keeping the prepared lease.
- **Codex: no production finding; 2 test gaps, both fixed.**
  - The registry test did not check that B became active.
  - Three older tests (prepared lease, candidate, evidence) checked `current()` after a disconnect. That is the idle state by then, so they passed whatever the retired state still held. They now check the state captured before.
- Not run: the Linux-only tests (the keeper itself) and the race detector, until the soak run ends.

### Tunnel state in one struct (Step 40.1.1, 2026-11-29)

A refactor with no change in behaviour, the first step towards one lifecycle state per profile.
- **Moved.** Seven fields of `helperipc.LabLifecycle` now form `profileTunnelState` (`profile_tunnel_state.go`), held once as `LabLifecycle.slot`:
  - the tunnel's owner;
  - its evidence, candidate and prepared lease;
  - the candidate generation, and whether it was contradicted;
  - the proxy plane.
  Its non-atomic fields stay guarded by `LabLifecycle.mu`.
- **Left helper-wide, on purpose:**
  - the lock;
  - the lab registry;
  - `blockCreation`;
  - the shared backends;
  - `candidateRetirements`, whose proof must outlive a tunnel's cleanup to free its reservation;
  - `proxyCount`, the helper's stream limit, which stays helper-wide for good;
  - `proxyHalt`, the preemption by a release, until locking is per profile.
- **Proof that only names changed.** Every reference was rewritten once with `gofmt -r "x.F -> x.slot.F"`, after checking that all seven names are used only on `LabLifecycle` and in no composite literal. Replacing `.slot.` with `.` in each of the 25 other changed files gives back the file at `6e5dbd1` exactly; in `lifecycle.go` only the struct changed.
- **Unchanged:** the IPC protocol, reservations, locking, network access and the one-tunnel limit.
- **Evidence on Windows:**
  - the same 280 passing helperipc tests before and after, and `-count=3`;
  - `go test ./...` for the network agent;
  - `go build` and `go vet` for Linux, with the Linux-only files, and `go vet` for Windows and macOS;
  - `git diff --check`.
- **Codex, 2 findings, both fixed, both in comments.**
  - `proxyPlane` is not only written under the lock: the stream keeper clears it on exit with `CompareAndSwap`. The comment carried over from `LabLifecycle` said otherwise.
  - The comment suggested `proxyCount` would become per profile. It must stay helper-wide: each stream holds one of the server's 40 connections (`maxConnections`, 32 streams plus 8), and the rest must stay free for a release.

### Refusals lost to a reset on Windows (2026-11-29)

CI on Windows failed `TestDomainRefusals/empty_domain` for commit `def7aad`: `wsarecv: An existing connection was forcibly closed by the remote host`, got `[0 0]`, want `[5 1]`.
- **Cause.** The SOCKS5 server answered an empty domain and closed the socket with the request's two port bytes still unread. A socket closed with unread input sends RST, and Windows then drops the reply the client has not read yet. The commit did not cause it; any refusal with input left unread could do the same.
- **Reproduced.** `TestRefusalsSurviveALateRead` sends each request in one write together with its unparsed rest, and reads only after the server finished. Before the fix, all five cases failed 25 times out of 25 on Windows:
  - an empty domain;
  - a refused port with early data;
  - an IPv6 address type;
  - an unsupported command;
  - an HTTP CONNECT 407 with 8 KiB of early data, beyond what the head reader buffers.
- **Fix:**
  - An empty domain is refused once its port has been read, as the external review proposed.
  - Every refused connection, SOCKS5 or HTTP CONNECT, now gets its answer and a FIN. What the client still sends is read and dropped until it closes, for at most 1 s and 64 KiB, before the socket is closed.
- **Codex, 6 findings, 2 fixed:**
  - The context callback was unregistered before the drain, so a stop could wait out the 1 s.
  - The test relied on sleeps and read only two reply bytes. It now reads the whole reply and a clean end.
  - Documented, not changed:
    - a drain keeps the client's serving slot for up to 1 s, far less than the 60 s handshake timeout already allows;
    - past 64 KiB or 1 s a reset is still possible;
    - a request cut short before its port now gets no answer, like any other truncated request;
    - the tests shorten the linger to 100 ms.
- **Evidence on Windows:**
  - `go test ./...` for the controller passes; `go vet` passes for Windows, Linux and macOS.
  - `TestDomainRefusals` and the new test passed 100 runs in a row, and the socks5 package 3 runs.
  - 4 mutations each failed a test: either front end closing at once, no drain, and the old empty-domain path.

### Soak runs (scripts/soak)

`scripts/soak/windows-wsl.ps1` runs one soak on Windows with a WSL runtime, and `scripts/soak/wsl-root.sh` is its root side. Start the orchestrator detached, so that it outlives the shell:

```powershell
Start-Process powershell -WindowStyle Hidden -ArgumentList '-NoProfile','-ExecutionPolicy','Bypass','-File','scripts\soak\windows-wsl.ps1',
  '-ControllerDir','<folder with both controller binaries>','-ProfileId','<profile ID>','-OutDir','<results folder>','-Hours','1','-FaultAfterMinutes','30'
```

The orchestrator:
- keeps the machine awake while it runs (`SetThreadExecutionState`);
- starts the helper and builds a route with one approved hold;
- creates an endpoint and serves it with `-recover -recover-ip same`;
- sends one hostname request every 15 s, keeps one 2 KB/s download running, and optionally takes `wg0` down once;
- writes one sample a minute to `samples.csv`:
  - the helper's RSS, fds and threads;
  - the controller's memory, handles and threads;
  - `wsl.exe` processes and the journal size;
  - recoveries and request results;
  - the helper log counts: healthy checks, soft checks (and among them the pins confirmed after a cut handshake), clock steps, faults, authorization pauses and stream ends by reason;
- writes `requests.csv`, `downloads.csv`, `clocksteps.log` and `events.log` as it goes;
- at the end tears down: endpoint, hold, lab and helper, then writes `summary.json`. The helper is stopped only once the profile has no hold left; otherwise it keeps running, and so does the runner lock, for a person to check.

On macOS with Lima, `scripts/soak/macos-lima.sh` does the same and uses `wsl-root.sh` as its root side. The profile's config must already be staged in the instance's vault. Start it detached:

```bash
nohup scripts/soak/macos-lima.sh -c CONTROLLER_DIR -p PROFILE_ID -o RESULTS_DIR [-i egresslab] [-h HOURS] [-f FAULT_MINUTE] \
  [-a ATTEMPTS] [-e ENDPOINT_ID | -P PORT] > /dev/null 2>&1 &
```

It keeps the Mac awake with `caffeinate`. It serves the given endpoint, or creates one on PORT (1090 by default) and deletes it at the end. It stops the helper only when no hold remains. Its samples keep the Windows column names, so that `summarize.py` reads both: `lab_ws_mb`, `lab_handles` and `lab_threads` are the `serve-endpoint` process's RSS, file descriptors and threads, and `wsl_processes` counts `limactl` processes.

Addresses are compared, never written, and the SOCKS credentials are deleted at the end. A file named `stop` in the results folder ends a run early, with the same teardown. `scripts/soak/summarize.py RUN_DIR` prints the run's figures. Its helper log counts come from the last minute sample, so they miss up to a minute before the teardown. For the whole log, run `wsl-root.sh logcounts <helper log> 0` as root.

First run, on 2026-11-28 with the user's approval:
- Setup:
  - 1 hour on Windows and WSL2, with the runtime built from `56e03a8` (helper `e2bfe8a4`) and the controller from the recovery change before it was committed in `c5b661f`;
  - `-recover-attempts 3`, and `wg0` taken down at minute 30;
  - the earlier binaries are in `/root/egresslab-bin-backup-pre-soak`.
- Recovery:
  - `wg0` went down at 09:09:18, and the keeper's window faulted the lab (`Traffic window fault`, the new line);
  - the route was replaced before 09:09:42, at the same address, using 1 attempt of 3;
  - one request was refused meanwhile (curl 97), and the next one went through the new hold.
- Requests: 228 of 231 at the reserved address, none elsewhere.
  - Median 5.0 s, 95th percentile 11.1 s, maximum 17.6 s.
  - Failures: the one during the outage, one TLS error (curl 35) and one reset (curl 56).
- The clock stepped 106 times, by +1.23 to +1.85 s, every one over the old 1 s limit. There were 12 soft clock-step rechecks, 165 healthy checks and no monitor fault.
- Stream ends: 457 closed by both sides, 5 streams closed by the fault, 1 download reset.
- Resources: the helper's RSS stayed at 12.7 to 14.0 MB, with 15 threads. The controller grew from 209 to 329 handles and from 14 to 25 threads; the second run below leveled off.
- Teardown:
  - release with `generation_retired: true`, the lab deleted, the endpoint deleted, the helper stopped;
  - nothing was left;
  - the journal went from 15209 to 18561 bytes.

Findings:
- **Latency.** A new connection waits for the keeper's next traffic window (about 6 s), and a hostname request opens two in a row (the DoH lookup, then the CONNECT). That gives medians of about 5 s and a tail near 15 s. It is the traffic gate's design, and it matters for a messaging client's first connections.
- **A fault ends a stream as a FIN.** When the helper closes a stream after a fault, `helperctl` forwards it as the destination's FIN, so the client gets a clean half-close after any data still buffered. The rate-limited download read its buffered data for six more minutes before it ended. An application that reads as data arrives sees it at once.
- **Half-closed streams linger.** After a client closes, its stream lives until the destination closes too: 2 to 12 minutes here, each holding one of the 32 slots. Since 2026-11-28 the relay ends such a stream after a minute with nothing from the destination.

Second run, planned for 24 hours, on 2026-11-28 with the user's approval:
- Setup: the same binaries, `-recover-attempts 5`, no injected fault.
- Length: 09:39 to 13:00, about 3 h 20 min. The user asked to end it at 13:00, so `serve-endpoint` was stopped then, and the orchestrator's own teardown ran.
- One natural fault, at 09:50: `cloudflare_trace` `HTTPS_TLS_FAILED`, probably a stalled handshake (see "A TLS handshake cut short").
  - New connections were refused from 09:50:03 to 09:50:28, and the route was replaced at the same address, using 1 attempt of 5.
  - No other fault in the next 3 h 10 min.
- Requests: 769 of 773 at the reserved address, none elsewhere.
  - Median 5.3 s, 95th percentile 11.7 s, maximum 19.8 s.
  - Failures: three during the outage (curl 97), and one cut by the teardown at 13:00 (curl 56).
- The whole helper log, counted after the run: 517 healthy checks, 59 soft clock-step rechecks, 1 monitor fault, no traffic window fault, no authorization pause. The clock stepped 352 times, by +0.69 to +2.18 s.
- Stream ends: 1545 closed by both sides, 6 download resets, 1 download timeout, and 1 client gone plus 1 upload reset at the teardown. After the fault, the 2 KB/s download ended with curl 56 five more times: four after about 40 minutes and 4.9 MB each, and one after 23 minutes.
- Resources:
  - the helper: RSS 12.1 to 13.7 MB, 14 to 16 threads, 13 to 33 fds;
  - the controller's handles rose in steps: 213 to about 280 in the first 11 minutes, about 280 until minute 72, about 310 from minute 100, and 306 to 314 for the last 100 minutes. Threads went from 15 to 23, and the working set stayed at 17 to 21 MB.
  - Steps that level off look like pools filling, not a leak, but 3 hours cannot rule out slow growth.
- Teardown:
  - release with `generation_retired: true`, the lab deleted, the endpoint deleted, the helper stopped;
  - nothing was left;
  - the journal went from 18561 to 21914 bytes.

Since this run, the helper log counts include `pin_confirmed`: soft checks where the other source confirmed the pin after an `HTTPS_TLS_INTERRUPTED` cut. A run with the new runtime is the way to see one.

Third run, 24 hours, on 2026-11-28 with the user's approval:
- Setup: the runtime and the controller both built from `c5b661f`, `-recover-attempts 5`, no injected fault. It ran 2026-11-28 16:19 to 2026-11-29 16:19 and ended on its own (`completed`).
- One natural fault, at 06:34:
  - `cloudflare_trace` gave no answer (`HTTPS_NO_ANSWER`, tunnel unchanged) for about 34 s from 06:33:26, then the health expired and the monitor faulted the lab.
  - Attempt 1 found no fresh evidence; attempt 2 replaced the route at the same address about 06:35:17, using 2 attempts of 5.
  - New connections were refused for those 77 s; none left from another address.
- Requests: 5557 of 5564 at the reserved address, none elsewhere.
  - Median 4.7 s, 95th percentile 9.8 s, maximum 17.7 s.
  - The 7 failures were all curl 97: 6 during the fault, and 1 at 23:29, where the helper's dial got `DESTINATION_UNREACHABLE`.
  - The controller logged that dial failure as `RUNTIME_UNAVAILABLE: helper refused the proxy stream`, the code the DNS cache drops an answer on (see "Endpoint credentials, HTTP CONNECT and a DNS cache").
- Helper log: 4015 healthy checks, 98 soft checks, 1 monitor fault, no traffic window fault, no authorization pause, `pin_confirmed` 0.
  - Of the soft checks, 92 were clock steps, all before 23:45. 5 were `cloudflare_trace` without an answer, from 06:33:26 up to the fault. 1 was an incomplete reply from `ident_me` (`HTTPS_REPLY_INCOMPLETE`) at 14:59 on 2026-11-29, renewed before the health ran out.
  - No TLS handshake was cut, so the pin confirmation never ran.
- The clock stepped 1217 times (+0.40 to +3.73 s, 726 over 1 s). From 23:45 no step cost a soft check.
- Stream ends: 11139 closed by both sides, 35 download resets, 4 download timeouts, 3 clients gone, 1 closed by the fault.
  - The 2 KB/s download ended with curl 56 about every 40 minutes. The helper logged `download: connection reset` about 32 minutes into each, from the destination's side. curl ended some 6 minutes later, once the buffered data (about 800 KB at 2 KB/s) had drained.
- Resources:
  - the helper: RSS 11.7 to 13.3 MB, 13 to 17 threads, 9 to 27 fds;
  - the controller: 213 to 321 handles, at about 300 to 316 for the last 20 hours; 14 to 23 threads; working set 17 to 55 MB;
  - no growth over the day.
- A heavy test load on the host (mutation runs and reviews, 09:35 to 10:05 on 2026-11-29) brought no fault.
- Teardown:
  - release with `generation_retired: true`, the lab deleted, the endpoint deleted, the helper stopped;
  - nothing was left;
  - the journal went from 21914 to 25268 bytes.
- The authority's `state.json` was unchanged, and `runtimes.json` kept its one runtime and one binding, without a lab record after the delete.

## Security Notes

- Never commit `.env` files containing secrets.
- Never include Bearer Tokens in documentation or logs.
- Run the Agent as your normal user. It refuses to start as root or with networking capabilities.
- Persisting WireGuard configs is opt-in: the helper's managed vault (`vault-init`/`vault-stage`, root-only paths under `/etc/egresslab/vault` and `/var/lib/egresslab/vault`), or the lab CLI `egresslab-wg-vault-lab -store ... -key ...` with your own paths, never the managed ones. Configs are encrypted with AES-256-GCM, and the key file must be `0600` and live in a different directory than the data file. This protects backups and copies, not a root user on the VM.
- Do not expose the Agent's HTTP API publicly.
- Authenticated communication between the macOS Controller and the Linux VM must be secured before privileged networking operations are introduced.

## Multi-source HTTPS endpoint provisioning

The ident.me destination (Step 29C.2) is provisioned through trusted configuration, outside the lab namespace. Check a candidate address over HTTPS with explicit address pinning and normal certificate verification, and look up who announces it:

```bash
dig +short A 4.ident.me
whois -h whois.cymru.com " -v <candidate IPv4>"      # must not be Cloudflare (AS13335)
curl -q --noproxy '*' --ipv4 --proto '=https' --connect-timeout 5 --max-time 10 \
  --resolve "4.ident.me:443:<candidate IPv4>" -H 'Accept-Encoding: identity' -fsS https://4.ident.me/
```

Ubuntu 22.04 (the WSL2 distribution) has no `whois` by default; Team Cymru serves the same data over DNS: `dig +short TXT <reversed IPv4>.origin.asn.cymru.com`, whose first field is the ASN.

If DNS returns several addresses, do not take the first one blindly. The provider does not promise a stable address: on 2026-11-27, `4.ident.me` had moved, the old pin no longer answered, and every multi-source probe faulted its lab until the pin was provisioned again (see "Release binaries on macOS and two Lima runtimes (Step 36)"). DNS at probe time, automatic replacement of the address and skipping certificate verification (`curl -k`) are not allowed. A host-side check reveals the host's own public IP to the provider; it is not a managed observation and never activates an egress lease. The helper reads the approved pin from `/etc/egresslab/multi-probe-pin` at startup (Step 29C.4b, see "Multi-source helper").

## Windows checks

Pending (Step 37): run `yarn tauri:dev` (the embedded frontend, no dev port) on Windows with a scratch `EGRESSLAB_DATA_DIR`, and check four things:
- the sidecar starts without a console window and answers;
- a second controller is refused through `LockFileEx`, and with a controller already holding the directory, the window shows "Another EgressLab controller is using this data directory";
- nothing listens on 8787, 5173 or 1430;
- no controller is left after the app exits normally and after the app process is killed.

Pending (more and longer streams): with a route up through WSL2, open more than eight streams at once through `serve-endpoint`, each with its own `wsl.exe`, and keep one open for more than 30 minutes.

Both checks that were pending for Windows ran on 2026-11-26; see "Windows and WSL2 run (Step 35)".

1. Shared journal read lock (Step 35): passed. The lock tests ran 20 times in a row, and `go test` passed for both modules with Go 1.26.2 and 1.23.2. `-race` needs cgo, which is missing on that Windows machine, so it ran in WSL.
2. Controller state files during `serve-endpoint` (Step 35, from the Codex review): saves did fail, and so did some CONNECTs. This is fixed in the store's read and save paths, which every lab command and the API share: delete sharing, a POSIX rename, and bounded retries.

## Next Milestone

The network engine MVP is complete: release v0.3.0-alpha.1 (Step 36), packaged and checked with its release binaries on Windows through WSL2, and on macOS with two Lima runtimes (a local build of the release commit); v0.3.0-alpha.2 adds the `list-labs` fix. A source without an answer no longer faults a lab since then, which needs a new release. Further work belongs to the next product phase (VPN rotation, UDP, IPv6, automatic VM management, desktop activation, Universal Messenger integration), not to the engine MVP. It builds on the monitor traffic overlay and the isolated DNS resolver for domain names verified on Windows through WSL2 and on two Lima runtimes (Step 35), the proxy plane and an API-created endpoint verified on Windows through WSL2, with the fix for the Windows state files (Step 35), several streams per runtime verified on two Lima runtimes (Step 35), the endpoint-to-runtime integration verified on two Lima runtimes (Step 35), the SOCKS5 proxy runtime verified on Lima through the real tunnel (Step 34), the kernel-timed traffic gate verified in throwaway namespaces on Lima (Step 33), the continuous egress monitoring of prepared generations verified on Lima (Step 32), the reboot-bound reservation recovery verified on Lima through a real helper crash and guest reboot (Step 31E.3), the persistent helper epoch witness (Step 31E.3a), the cross-process authority races and the concurrent reservations and releases on two Lima runtimes (Step 31E.2), the collision refused across two Lima runtimes (Step 31E.1), the reservation lifecycle verified on Lima against the real tunnel (Step 31D.3e), the controller's release command (Step 31D.3d.2), the durable release journal (Step 31D.3d.1), the helper's generation-bound revocation (Step 31D.3c), the controller's lease preparation (Step 31D.3b), the helper's prepared lease (Step 31D.3a), the provisioned reservation authority and its CLI commands (Step 31D.2), the signed reservation orchestration (Step 31D.1), the controller's durable reservation authority (Step 31C), its in-process registry (Step 31B), the helper's local egress candidate (Step 31A), the generation-scoped pin (Step 30A), the signed generation binding (Step 30B.1) and the V2 cutover (Step 30B.2). Open: the first signed attempt of a session sometimes fails because a probe worker exits with an error the helper does not record (Steps 29B.1, 29B.2b, 29C.4c, 30A and 30B.2 on Lima, and the single-source probe on WSL2; in the last four it was the first probe of the session, and a fresh lab then succeeded; in Step 31E.1 it was the first probe right after `connect-tunnel` on runtime B's second config, and in Step 31E.2 the first probe of both new helpers, about a second after `connect-tunnel`; each time a fresh lab then succeeded, in Step 31E.2 probed 10 s after connecting; in Step 31E.3 both reservations, 10 s after `connect-tunnel`, succeeded at the first attempt); since Step 32 a failed worker names a coded reason in the helper's error, but no failure has recurred since, so the cause is still unknown. (On 2026-11-27 the first probes on Lima failed with `ident_me … HTTPS_REQUEST_FAILED` because `4.ident.me` had moved; that is a different, known cause.) WSL2 ran the single-source and multi-source paths on 2026-11-25 and the proxy plane, then the monitor overlay and the isolated DNS resolver, on 2026-11-26 (the first probe of every session succeeded); native Linux has not. See `docs/PRIVILEGED-HELPER.md`.