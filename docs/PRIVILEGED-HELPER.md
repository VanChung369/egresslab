# Privileged helper and authorization protocol

Status: the helper (`egresslab-helper`, root in the Linux runtime) runs sealed lab namespaces, one
managed WireGuard tunnel per lab, single- and multi-source egress probes, egress candidates,
generation-bound prepared leases, revocation, reboot-bound recovery, continuous egress monitoring,
a kernel-timed traffic gate and signed proxy streams. `egresslab-controller-lab` signs every
operation that opens something. Windows (WSL2), Linux and macOS (Lima, Keychain) are verified end
to end; the multi-source probe and the proxy plane have run on WSL2 and Lima, not on native Linux
(see "Verification status"). `network_ready` stays false: no active lease exists. Statements
marked *design* are targets, not implemented.

## Implemented

Each item is detailed in its section; the flag that enables each operation is in "What is enforced
today".

- IPC on a Unix socket with a peer-UID check before anything is read, strict length-prefixed JSON,
  and a root check by the client (see "Transport").
- Read-only `Ping`, `RecoverScan` (the existing `LabRecovery.Scan`), `HelperInfo`, and the
  `AuthorizeCheck` dry-run.
- Ed25519 capabilities (`internal/helperauth`) bound to one operation, profile, namespace, target and
  helper epoch: at most 30 s, 128-bit random nonces, single use per epoch, refused after a restart or
  while the clock is behind the latest second seen (see "Authorization"). Root-owned public-key
  loading and offline key replacement.
- Sealed lab lifecycle with recovery gate and kernel check; `ListLabs` (see "Sealed lab lifecycle").
- Managed WireGuard vault, `StageInfo`, signed `StageWireGuardConfigV1`.
- Signed `ConnectTunnel` and `Disconnect` on the managed tunnel backend, 1 to 8 tunnel slots.
- Single-source `PermitProbe`, or the multi-source mode: `PermitMultiProbeV2`, `MultiProbePolicy`,
  `MultiProbeTarget`, egress candidates, prepared leases, revocation, reboot-bound recovery, the
  egress monitor and epoch witnesses.
- `OpenProxyStreamV1` proxy streams behind a kernel-timed traffic gate, with an optional dial trace.
- `egresslab-helperctl` for every operation; `AuthorizeCheck` only as `authorize-provisioning`. It reads capabilities (and
  `stage-config`'s config) from stdin only, never argv, and refuses to run as root.
- Controller side (see "Controller and runtimes"): an Ed25519 signer for every signed operation,
  checked against the golden vectors the helper also pins (the `PermitMultiProbeV1` signer stays for
  compatibility tests); per-platform key storage; runtime providers; trusted runtimes and persistent
  profile bindings; `egresslab-controller-lab`, which needs `-approve` for every mutation (including
  `connect-tunnel`, `disconnect`, `init-reservations`, `reserve-egress`, `release-egress`,
  `recover-egress`, `serve-socks`, `serve-endpoint`; `list-reservations` is read-only).
- Unit tests for signatures, expiry, binding, concurrency, replay, epochs, clock rollback, the
  signing-message golden vectors, `HelperInfo` validation and the key loader.
- An error code on every refusal (see "Error codes").

## Not implemented

- Automatic trust provisioning. The operator copies the controller's public key to the helper's key
  file; the controller then refuses to sign unless the helper reports that key's fingerprint.
- A privileged Desktop API. The controller's HTTP API has no signing endpoints.
- Linux Secret Service key storage, and the remote runtime (SSH or mTLS).
- Runtime `Start`/`Stop` (they return "not implemented"), and a runtime management UI.
- Journal compaction, controller key rotation and authority migration; live key rotation and
  automatic key distribution.
- Release of a hold whose generation the backend contradicted, whose helper restarted without a
  guest reboot, or whose original epoch has no witness (a hold made before Step 31E.3a). A crashed
  helper's hold is recovered only after a reboot (Step 31E.3). There is no forced release.
- A kill-switch independent of the controller; refusing to delete a profile that still has runtime
  resources.
- Active egress-IP leases (durable reservations exist); storing probe observations.
- DNS for applications inside the lab (a session resolver with filesystem and resolver IPC
  isolation belongs to the worker runtime), DNS refresh or endpoint failover for a running tunnel,
  and IPv6 endpoints. The HTTP controller knows nothing of labs or tunnels.
- A controller approval workflow for individual operations, and a desktop confirmation flow.
- `RecoverClean` through IPC.
- Persistent lab ownership inside the helper. The controller keeps profile-to-runtime bindings;
  other processes that manage lab namespaces are not coordinated, only refused by the recovery gate.
- Per-operation kernel and policy authorization.
- Production privilege hardening and a systemd unit. The helper runs as root under `sudo`.
- A persistent audit log.
- Production route readiness: `network_ready` stays false.
- The agent does not call the helper.

## Safety boundary

- `AuthorizeCheck` never runs `ip`, `wg`, `nft` or any other network mutation. A successful dry-run
  consumes its nonce; it does not authorize a later operation with the same capability.
- An operation whose flag is off answers `OPERATION_DISABLED` (`operation not enabled`) even with a
  valid capability, and the capability stays unused.
- A sealed lab is a namespace with a verified default-deny firewall and only `lo`: not a connected
  VPN and not a verified egress IP. A `tunnel_configured` lab adds a configured WireGuard link and
  nothing more: no checked handshake, no egress IP, no permitted traffic.
- Every IPC response sets `network_ready=false`, and the client rejects one that does not.
- `HelperInfo` returns only public metadata and is not authenticated to the client. The controller
  compares the fingerprint with its own public key and never starts trusting a key because the
  helper reports it.
- The controller signs nothing for a profile that lost its unique-IP or kill-switch policy, or for a
  helper reporting another key than the one pinned at `trust-runtime`. It never retries a
  `CreateLab` or `ConnectTunnel`; after an error, `ListLabs` shows what exists.
- A valid signature does not prove IP uniqueness, firewall integrity or route readiness; those are
  verified when the operation runs.

## What is enforced today

- The network agent's HTTP API is read-only: every route is `GET`, every other method gets 405
  (`TestAgentHTTPRoutesAreReadOnly`).
- Source files that serve HTTP must not reference lab machinery: namespace manager, firewall, VPN
  lab, vault, lease registry, recovery, or `wg`/`nft` runners
  (`TestHTTPCodeDoesNotReachPrivilegedLabCode`).
- The agent refuses to start as root or with `CAP_NET_ADMIN`, `CAP_NET_RAW` or `CAP_SYS_ADMIN`
  (`RequireUnprivilegedAgent`, `TestCheckAgentPrivileges`).
- The controller answers `POST /api/v1/endpoints/{id}/start` with `409 ROUTE_NOT_VERIFIED`, and
  treats the agent as healthy only when it reports `mode=read-only` and `network_ready=false`.
- Privileged changes run from the `egresslab-*-lab` CLIs, started by an operator with `sudo` on the
  VM, or from the helper's flag-gated operations below.
- The helper socket accepts only the configured agent UID and answers, by flag:

| Flags | Operations |
|---|---|
| none | `Ping`, `RecoverScan`, `HelperInfo` |
| `-auth-public-key-file` | `AuthorizeCheck` |
| `-enable-lab-lifecycle` (needs the key) | `ListLabs`, `CreateLab`, `VerifyLab`, `DeleteLab`, `LeaseInfo` |
| `-enable-vault` (needs the lifecycle) | `StageInfo`, `StageWireGuardConfigV1` |
| `-enable-tunnel` (needs the vault and a runtime ID) | `ConnectTunnel`, `Disconnect` |
| `-enable-probe` (needs the tunnel, `-probe-uid`, `-probe-gid`) | `PermitProbe` |
| `-enable-multi-probe` (same needs, plus the pin file) | `MultiProbePolicy`, `MultiProbeTarget`, `PermitMultiProbeV2`, `ReserveEgressCandidateV1`, `PrepareEgressLeaseV1`, `RevokeEgressLeaseV1`, `RecoverRetiredGenerationV1`; with the vault and the tunnel, the role-bound `RouteStageInfoV1`, `StageRouteWireGuardConfigV1` and `ConnectRouteV1` (interface 3) |
| `-enable-proxy` | `OpenProxyStreamV1` |
| `-experimental-route-validation` (needs two or more tunnel slots and the authorized lifecycle, vault, tunnel, multi-probe and proxy, without the single probe) | `RouteProbeTarget`, `PermitRouteProbeV1`, `ReserveRouteEgressCandidateV1` (interface 4); Double-hop lease preparation and the route monitor (interface 5) |
| `-experimental-route-traffic` (needs the route validation and the proxy) | `OpenProxyStreamV1` for a prepared Double-hop lease (interface 6) |
| `-expected-runtime-id` with `-expected-public-key-sha256` (needs the key, lifecycle, vault, tunnel, multi-probe and proxy) | No new operation. The start is refused without the installation receipt, on another runtime ID or key fingerprint, or when the managed tunnel's preflight (kernel, leftovers, a root-namespace WireGuard link) fails within 30 s, all before the socket exists |

  Covered by `TestPeerRejection`, `TestPeerIdentityAndReadOnlyOperations`,
  `TestMutationWithValidCapabilityIsRefused`, `TestLabLifecycleIPCRefusals`, `TestListLabsRefusals`,
  `TestStageInfoIPC`, `TestSignedTunnelIPC`, `TestTunnelOperationsDisabledWithoutBackend`,
  `TestSignedProbeIPC`, `TestProbeDisabledOverIPC`, `TestMultiProbePolicyIPC`,
  `TestGenerationProbeIPC`, `TestGenerationProbeDisabledOverIPC`, `TestCandidateReservationIPC`,
  `TestCandidateReservationDisabledWithoutGenerations`, `TestPreparedLeaseIPC`,
  `TestPreparedLeaseIPCDisabledWithoutGenerations`, `TestRevokedLeaseIPC`,
  `TestRevocationDisabledWithoutGenerationsOverIPC`, `TestLeaseInfoIPC`,
  `TestLeaseInfoIPCDisabledWithoutLifecycle`.

Changing any of these needs the helper design below first.

## Process split

| Process | Privileges | Talks to | Never does |
|---|---|---|---|
| Desktop (Tauri) | user | controller (loopback HTTP) | network changes |
| Controller | user | desktop, agent; helper through `egresslab-helperctl` in the runtime | network changes; holds the signing key |
| Agent | user, no capabilities | controller (loopback HTTP + bearer token), helper (Unix socket) | network changes; reading secrets |
| Helper | root under `sudo` | the configured agent UID (Unix socket) | HTTP; running arbitrary commands |

A reduced-capability helper must retain cross-UID access to `/proc/<pid>/task/<tid>/ns/net`
through `CAP_SYS_PTRACE` in the relevant user namespace or an equivalent mechanism. Namespace
deletion refuses to proceed when it cannot inspect a live thread. `CAP_NET_ADMIN` alone cannot
provide this procfs access.

## Transport

- *Design:* socket mode `0660`, group `egresslab`.
- Lab bootstrap (today): `sudo egresslab-helper -uid <agent UID> -gid <agent GID>`. The socket and
  `/run/egresslab` (`0750`) belong to `root:<agent's primary group>`. The marker directory
  `/run/egresslab/netns` stays `root:root 0700`.
- The helper never unlinks an existing socket path, and refuses to start while one exists.
  `SIGINT`, `SIGTERM` and `SIGHUP` remove the socket on exit; a `SIGKILL` leaves it.
- **`sudo egresslab-helper recover-stale-socket --approve`** removes a socket a killed helper left.
  - It needs root, a verified installation and the maintenance lock held exclusively.
    - The installation check is the managed start's: the receipt, every installed digest, the installed helper running it, and no interrupted install or uninstall.
    - Every helper holds the maintenance lock shared while it runs. So a running helper makes this command refuse, and no helper can start while it runs.
  - It removes `/run/egresslab/helper.sock` only if all of these hold:
    - the socket's directories are root-owned and not writable by group or others;
    - the path is a socket, not a symlink or a file: root-owned, mode `0660`, one link;
    - no lab resource remains (the `egresslab-lab-recover` scan is empty);
    - a connection is refused (`ECONNREFUSED`); a timeout or a permission error proves nothing;
    - it is still the inode first inspected. An `O_PATH` handle holds that inode open, so a replacement cannot reuse its number.
  - A missing socket is not an error. It changes nothing else: not the epoch ledger, the vault or the journal.
  - It refuses a socket a helper never gave its mode, for example one killed between `listen` and `chmod`. Check that `pidof egresslab-helper` prints nothing, then remove it by hand. A development build without an installation receipt uses that manual route as well.
  - It relies on the maintenance lock. A helper that does not take it is not excluded: a legacy build, a root process outside EgressLab, or another mount namespace sharing the path. Check by hand first in those cases.
  - A removed socket does not let a runtime skip its managed start preflight.
- Socket path `/run/egresslab/helper.sock`. On every connection the helper reads `SO_PEERCRED` before
  anything else and accepts only the configured agent UID; any other UID, root included, is closed
  without a reply.
- One request per connection, length-prefixed JSON of at most 64 KiB. Unknown fields (nested ones
  included) and trailing content are rejected.
- The client checks that the production socket is served by root (`SO_PEERCRED`) before it sends
  anything (`RUNTIME_UNAVAILABLE` otherwise).

## Typed operations only

The helper exposes a fixed set of operations, never a command line. Signed intents:

| Operation | Intent | Notes |
|---|---|---|
| `CreateLab` | `profile_id`, `namespace: ""` | creates and seals |
| `ConnectTunnel` | `profile_id`, `namespace`, `stage_id` | |
| `PermitProbe` | `profile_id`, `namespace`, `probe_ipv4` | fixed to `1.1.1.1` |
| `PermitMultiProbeV1` | `profile_id`, `namespace`, `probe_ipv4` | the ident.me pin; disabled in production |
| `PermitMultiProbeV2` | V1's fields + `tunnel_generation` | V1 bound to one tunnel |
| `ReserveEgressCandidateV1` | V2's fields + `evidence_nonce` | consumes one verified V2 attempt |
| `PrepareEgressLeaseV1` | the candidate's fields + `reservation_nonce`, `runtime_id`, `authority_id`, `reservation_id`, `egress_ipv4` | binds the candidate to a durable reservation |
| `RevokeEgressLeaseV1` | the preparation's fields | retires that candidate's generation |
| `RecoverRetiredGenerationV1` | the preparation's fields + `original_helper_id` | reboot-bound recovery |
| `OpenProxyStreamV1` | the preparation's fields + `destination_ipv4`, `destination_port` | one proxy stream |
| `StageWireGuardConfigV1` | `profile_id`, `namespace: ""`, `config_sha256` | the config travels beside it |
| `ProvisioningCheckV1` | nothing (`profile_id: ""`, `namespace: ""`, every other field empty) | only through `AuthorizeCheck`; no operation runs it |

`AuthorizeCheck` is a dry-run: it verifies a capability and consumes its nonce, without running
anything. `egresslab-helperctl authorize-provisioning` sends it with the fixed `ProvisioningCheckV1`
intent, whatever the capability names.

Unsigned: `Ping`, `HelperInfo`, `RecoverScan`, `ListLabs`, `VerifyLab`,
`Disconnect`, `DeleteLab`, `StageInfo{profile_id}`, `MultiProbePolicy`, `MultiProbeTarget{profile_id,
namespace}`, `LeaseInfo{profile_id, namespace}`. `RecoverClean` is typed but not reachable over IPC.

- `LeaseInfo` (read-only) says whether the tunnel holds a prepared lease, for which authority and
  reservation, and whether its health is fresh; no nonces or times. A prepared lease that a
  stream's admission would refuse (another generation, a contradicted one) answers
  `STATE_UNCERTAIN`.
- `HelperInfo` returns the helper ID, the key fingerprint, the runtime ID and `interface`, the level
  of operations a controller may call (`HelperInterface`; 1 adds `LeaseInfo`, 2 adds
  `StageWireGuardConfigV1`, 3 the role-bound stages and `ConnectRouteV1`; the route flags raise it to
  4 for the combined route probe and candidate, 5 for Double-hop lease preparation and monitoring,
  6 for Double-hop proxy traffic). A helper older than the field reports none; the desktop app reads a
  helper below the level it needs as `incompatible` and connects nothing through it.
  `egresslab-helperctl helper-info` prints the reply without `interface` (controllers built before
  the level decode strictly and fail on an unknown key); `helper-interface` prints it with the
  level. A controller asks `helper-interface` first and reads `helper-info` only when helperctl
  answers with its usage (`INVALID_REQUEST`).
- Every argument is validated: `egresslab-lab-<16 hex>`, `profile_<16 hex>`, `wgstage_<32 hex>`,
  IPv4 literals. Keys never travel over the socket; `ConnectTunnel` names a stage, and the helper
  reads it from the sealed vault itself.

## Authorization

`CreateLab`, every operation that opens traffic and every egress operation in the table above need a
capability minted by the controller. Format, version 1 (field order as in `helperauth.Intent`):

```text
capability = {"claims": claims, "signature": "<base64url, no padding>"}
claims = {"version":1,
          "intent":{"operation":...,
                    "profile_id":"profile_<16 hex>",
                    "namespace":"egresslab-lab-<16 hex>",     ("" for CreateLab, StageWireGuardConfigV1; never omitted)
                    "stage_id":"wgstage_<32 hex>",            (ConnectTunnel)
                    "probe_ipv4":"<dotted IPv4>",             (PermitProbe, multi-probe and every egress operation)
                    "tunnel_generation":"tunnelgen_<32 hex>", (PermitMultiProbeV2 and every egress operation)
                    "evidence_nonce":"<32 hex>",              (ReserveEgressCandidateV1 and later)
                    "reservation_nonce", "runtime_id", "authority_id", "reservation_id",
                    "egress_ipv4",                            (Prepare, Revoke, Recover, OpenProxyStreamV1)
                    "original_helper_id",                     (RecoverRetiredGenerationV1)
                    "destination_ipv4", "destination_port",   (OpenProxyStreamV1)
                    "config_sha256"},                         (StageWireGuardConfigV1)
          "helper_id":"helper_<32 hex>", "nonce":"<32 hex>",
          "issued_at":<unix s>, "not_after":<unix s, at most issued_at + 30>}

message   = "egresslab/helper-capability/v1" || 0x00 || compact JSON of claims, in the field order above
signature = base64url(Ed25519-sign(controller_key, message)), no padding
```

- Every field after `namespace` is omitted when empty, so each newer field leaves the bytes of every
  earlier intent unchanged. `tunnel_generation`, `evidence_nonce` and `config_sha256` are refused on
  operations that do not use them, in the helper's own validators too. A `CreateLab` intent keeps
  `"namespace":""`; dropping the empty field breaks the signature.
- `TestSigningMessageGolden`, `TestCreateLabSigningMessageGolden` and one golden vector per other
  signed operation (`helperauth`, mirrored in the controller) fix the exact messages and signatures
  for a fixed seed. OpenSSL 3 (`openssl pkeyutl -sign -rawin`) produces the same signatures, so a
  non-Go controller can implement the format.
- The helper holds only the public key: a file of 64 hex characters at an absolute path. The file
  and every directory up to `/` must be root-owned, not writable by group or others, and not
  symlinks (so not under `/tmp`). It is provisioned out of band.
- `helper_id` is the helper epoch: 128 random bits generated at every start and logged. It cannot be
  configured or reused, so a restart invalidates every capability minted for the previous process,
  consumed or not.
- The request carries the intent separately. The helper accepts the capability only when the signed
  intent equals it exactly and `helper_id` is its own epoch, which the controller reads with
  `HelperInfo` right before minting.
- `public_key_sha256` in `HelperInfo` is the lowercase hex SHA-256 of the raw 32-byte Ed25519 public
  key, not of the hex text in the key file.
- Nonces are 128-bit random. The replay cache is process-local, consumes nonces atomically, holds at
  most 4096 live nonces, and keeps each until `not_after`, for the current epoch. Checks that fail
  before the replay check leave the nonce unused.
- The answer to any failed check is only `authorization denied`; which check failed is not
  disclosed.
- Validity, to the second: `issued_at - 4 s <= now < not_after`. The controller mints with the
  host's clock and a VM's clock can run behind it (`MaxIssueSkew`), so a helper whose clock runs
  behind accepts a capability for up to 34 s. The 4 s stay a second under the
  controller's 5 s allowance for evidence, so truncation to the second never lets the helper accept
  an attempt that the controller then refuses. Expiry has no allowance.
- Clock rollback: while the wall clock reads an earlier second than the latest one recorded at a
  signature-valid check, every capability is refused; the latest second is never lowered. Nonces are
  pruned only at recorded times, so a pruned nonce could only look valid again at an earlier time,
  which is refused. The helper logs `Authorization paused: the wall clock went back Ns behind ...`
  once and `Authorization resumed` when it catches up, without blocking (a stalled log sink drops
  lines). The guard sees only times it observed: an unused capability can still look valid again if
  the clock steps back with no check in between.
- *Design:* the controller mints only after the desktop user confirms the action. Today the lab CLI
  requires `-approve` and checks the profile's invariants (unique IP, kill-switch).
- Operations that only read or remove (`VerifyLab`, `Disconnect`, `DeleteLab`) need only the peer
  UID check and refuse an attached capability, so cleanup works while the controller is down.

### Key replacement

Offline and operator-managed:

1. Stop the helper.
2. Provision the new public key file (root-owned, as above).
3. Start the helper. It gets a new epoch, and `HelperInfo` reports the new fingerprint.
4. The controller signs nothing for a fingerprint other than the one pinned at `trust-runtime`
   (`RUNTIME_UNTRUSTED`). After replacing the controller key, run `-approve trust-runtime` again: it
   pins the new fingerprint, only if the helper reports the controller's own key, and keeps the
   profile bindings.

The controller must never trust a key only because the helper reports a new fingerprint. Live
rotation, automatic distribution and production private-key management are not implemented. The
reservation authority is tied to the controller key (see "Provisioned reservation authority").

## Sealed lab lifecycle

| `-auth-public-key-file` | `-enable-lab-lifecycle` | Helper mode |
|---|---|---|
| no | no | read-only |
| yes | no | read-only + `AuthorizeCheck` dry-run |
| no | yes | refuses to start |
| yes | yes | signed sealed lab lifecycle (`-enable-vault`, `-enable-tunnel` build on it) |

`CreateLab` creates a namespace with a generated name and an ownership marker, checks that only `lo`
exists, installs the sealed firewall, reads it back against the session baseline and the intended
policy, then disables IPv6. The capability is consumed just before the kernel work; refusals for a
duplicate profile, a full helper (8 labs) or a busy helper leave it unused.

- **Seal fails:** the namespace is deleted. If that fails too, the lab stays tracked as faulted and
  creation is blocked for the rest of the process.
- **Create fails:** creation is blocked as well (kernel state may be uncertain); later creates get
  `STATE_UNCERTAIN`. Check `egresslab-lab-recover`, then restart the helper (which loses the egress
  retirement records).
- **`VerifyLab`** re-reads topology, firewall (baseline and intended policy) and IPv6 switches. Any
  difference faults the lab. It never repairs; only `DeleteLab` clears a faulted lab.
- **`DeleteLab`** refuses a namespace holding any device besides `lo` or any process, and leaves it
  for inspection. A namespace removed outside the helper is released.
- **Normal shutdown** (`SIGINT`, `SIGTERM`, `SIGHUP`) waits for a running operation, then deletes every
  lab it safely can. After a `SIGKILL` or crash, labs and markers remain; `egresslab-lab-recover`
  reports them as orphans and `-delete` removes those holding only `lo` (and a lab veth) whose recorded
  identity still matches. `-delete` exits nonzero while anything remains, even what it keeps on
  purpose, after removing what it safely can. `-json` prints the same read-only inventory for a
  program: `inventory_empty`, `items`, `recovery_required`, and `activation_allowed` and
  `reservation_release_allowed`, which are always `false` because a scan proves neither. With a tunnel up, the namespace, its underlay
  table and perhaps the link remain. Keep orphan underlay tables until the kernel restarts.
  A scan only shows the objects it can enumerate. An open file descriptor or a kernel socket can
  still hold a network namespace after its name disappears. On WSL, use `wsl --shutdown` only when
  every running WSL distribution and helper can be stopped. Recovery also lists the hop namespaces
  (`egresslab-hop-*`) and exit drop tables
  (`egresslab_xd_*`) of double-hop routes (`docs/ROUTE-TOPOLOGY.md`): an orphan hop namespace is
  removed only with `lo` alone and once its lab is gone; an exit drop table never.
- Ownership lives in memory only. If a `CreateLab` response is lost, `ListLabs` shows the namespace
  and `DeleteLab` removes it.
- `ListLabs` is the helper's profile-to-namespace registry (bookkeeping; `VerifyLab` checks the
  kernel). It answers `LAB_BUSY` while another lifecycle operation runs or a topology operation waits
  for the lock (that lab may not be settled), but still answers while the lock is held only by traffic
  windows or the monitor's check, which change a lab only to fault it.

**IPv6 isolation (Step 28A).** Besides the firewall's IPv6 drop, each interface gets `disable_ipv6=1`
(removes its IPv6 addresses and routes, refuses new ones). `conf/all` says nothing about existing
interfaces, so each switch is set and read on its own, inside the lab (`ip netns exec <lab>
/usr/sbin/sysctl`, from the fixed system directories):

| When | Written | Read back (each exactly `1`) |
|---|---|---|
| `CreateLab`, after the seal matches | `default`, `lo` | `default`, `lo` |
| `ConnectTunnel`, before resolving the endpoint | nothing | `default`, `lo` |
| `ConnectTunnel`, once the link is `wg0` in the lab (down, no peer) | `wg0` | `default`, `lo`, `wg0` |
| Before the peer, after the connect, every `VerifyLab` with a tunnel | nothing | `default`, `lo`, `wg0` |
| `VerifyLab` without a tunnel | nothing | `default`, `lo` |

- Any failed write or readback, or a value other than `1`, refuses: a seal fails (namespace deleted), a
  connect rolls back before any peer exists, a `VerifyLab` faults the lab and removes its tunnel.
  Drift is never repaired; `DeleteLab` does not depend on this check.
- Only lab namespaces are touched. Linux 6.8 already gives a moved link `disable_ipv6=1` from
  `default`; the explicit write does not rely on it. A kernel booted with `ipv6.disable=1` has no
  switches, so sealing should fail there (not tested).

**DNS deny policy (Step 28B).** Every drop precedes the loopback accepts; every later permit follows
all of them:

| Chain | Rules, in order (policy `drop`) |
|---|---|
| `input` | `meta nfproto ipv6 drop`, `iifname "lo" accept` |
| `output` | `meta nfproto ipv6 drop`, `udp dport 53 drop`, `tcp dport 53 drop`, `tcp dport 853 drop`, `udp dport 853 drop`, `oifname "lo" accept` |
| `forward` | none |

- With the loopback accept first, a query to a resolver on `127.0.0.1` would pass once loopback is up
  (reproduced on Linux 6.8).
- `sealed_policy.go` pins the exact rules and order: a missing drop, a loopback accept moved forward,
  an extra rule or an accept policy is `FIREWALL_DRIFT` (the older seal, `testdata/nft-lab-sealed.json`,
  is refused too).
- The drops match standard ports only. DoH (443) and DNS on other ports stay closed by the drop policy,
  so any permit for 443 must name its destination.
- No DNS rule is added in the VM namespace, where bootstrap DNS (see "Endpoint resolution") and the
  underlay must work.
- The diagnostic probe client (`FetchEgressTrace`, used by `egresslab-vpn-lab`) dials through
  `pinnedProbeDial`: only the pinned IPv4, TCP 443, `tcp4`; anything else is refused before a dial,
  and no hostname reaches a resolver. No proxy from the environment, no redirects, no kept connections,
  TLS verification unchanged (traced with `strace`: no `resolv.conf`, `nsswitch.conf` or `/etc/hosts`
  opened).
- No `/etc/netns/<lab>/resolv.conf` is written: it would not stop an NSS backend from handing a lookup
  to a resolver daemon over IPC. Filesystem, process and socket isolation belong to the future worker
  launcher, as does a session resolver, which will run in the VPN namespace only once the tunnel is
  verified and never fall back to the bootstrap resolver.

**Probe window (Step 29A).** The legacy VPN lab's `PermitEgressProbe` adds permanent accepts that a
crash leaves behind. The managed tunnel opens a window whose lifetime the kernel enforces, in one
transaction (`withManagedProbeWindowLocked`, internal, not exposed over IPC; rules from
`managedProbeRulesFor(destination)`):

```text
add set inet egresslab_lab egresslab_probe4 { type ipv4_addr; flags timeout; size 1; }
add element inet egresslab_lab egresslab_probe4 { <destination> timeout 30s }
add rule inet egresslab_lab output oifname "wg0" ip daddr @egresslab_probe4 tcp dport 443 accept
add rule inet egresslab_lab input iifname "wg0" ip saddr @egresslab_probe4 tcp sport 443 ct state established accept
```

- Both permits match through the set, so neither direction matches once the element expires, even with
  the helper gone. There is no general `ct state established` rule. The permits come after every sealed
  rule, so the IPv6 and DNS drops still win.
- Before opening, the seal must match baseline and intended policy. After opening and when the probe
  returns, the readback must be exactly the seal plus the set (one element, that destination, timeout
  30, time left) and the two permits, each last in its chain; anything else refuses. A window holding
  another address is not closed by a request for another destination.
- The probe callback has its own 12 s deadline; the kernel's 30 s bounds the permission.
- Closing always runs, with its own context, even after a failed probe: it deletes the two permits by
  the verified handles and the set in one transaction, then requires the sealed policy. An expired set
  (no element listed) is accepted for cleanup only. An unconfirmed close marks the namespace drifted
  (`ErrProbeCleanup`); the caller faults the tunnel and discards any result.
- The window is never recorded as a session script or in the baseline, so `Reconcile` cannot bring it
  back.
- The JSON is pinned to real captures (nft 1.0.9: `testdata/nft-lab-probe-window.json`,
  `nft-lab-probe-expired.json`; membership printed with `"=="`, no `elem` once expired). Another
  rendering is refused.

**Diagnostic probe (Step 29B.1).** `ManagedTunnelBackend.ProbeConfigured` (backend built with
`NewManagedProbeTunnelBackend`; `NewManagedTunnelBackend` has no probe) makes one observation of the
tunnel's public IPv4, under the namespace manager's lock:

1. The tunnel verifies (`VerifyConfigured`) and `ip netns pids` lists no process in the lab.
2. The window opens; the worker runs inside it with a 12 s deadline.
3. The window closes. The lab must again hold no process, the tunnel must verify, and `wg show wg0
   latest-handshakes` must report exactly the staged peer with a handshake at most 180 s old, not zero
   and not in the future.
4. Only then is `{ipv4, observed_at, handshake_at, source: "cloudflare_trace", network_ready: false}`
   returned; the address passes the public-IPv4 policy every candidate passes.

- No handshake is required before the probe. The 180 s bound is a freshness policy, not proof that the
  handshake served this request.
- Once started, any failure (a foreign process, drift, an HTTPS error, a private address, a missing or
  stale handshake, an unconfirmed close) discards the result, faults the tunnel and removes it; an
  unprovable removal keeps the tunnel tracked as uncertain. A refusal before the attempt changes
  nothing. An observation is not a lease and opens nothing.
- The worker is a separate executable, `/usr/local/bin/egresslab-probe`, so no HTTP client runs in the
  root helper. It must be a root-owned regular executable without setuid or setgid, in directories only
  root can write. It runs as the dedicated user `egresslab-probe` (never the agent's UID) via `ip netns
  exec <lab> setpriv --reuid=<uid> --regid=<gid> --clear-groups --inh-caps=-all --ambient-caps=-all
  --bounding-set=-all --no-new-privs -- /usr/local/bin/egresslab-probe`, with a fixed minimal
  environment (no proxy, TLS, HOME or loader variables).
- In this mode the worker takes no arguments (multi-source passes `--source SOURCE_ID IPV4`), refuses to
  run as root, with supplementary groups, any capability or without no_new_privs, and fetches only
  `https://1.1.1.1/cdn-cgi/trace` through the pinned dialer with TLS verification. Output is capped at
  4 KiB; stderr is discarded.
- **Open item: the first probe of a session often fails** (Lima and WSL2, single- and multi-source):
  the worker fails about a second in, the lab faults, the cleanup works, later probes succeed. The
  cause is unknown because the worker collapses its errors and the runner discards stderr. A transient
  failure costs a full reconnect.

**Signed probe (Step 29B.2a).** `PermitProbe{profile_id, namespace, probe_ipv4}` runs one whole probe;
the controller cannot ask the helper to keep the firewall open. It needs `-enable-probe` (on top of
`-enable-tunnel`) with `-probe-uid` and `-probe-gid`, a non-root identity that is neither the agent's
UID nor its GID. In order, before the nonce is consumed:

1. A valid profile and namespace, no stage, and `probe_ipv4` exactly `1.1.1.1` (helperauth accepts any
   unicast IPv4; the helper only its fixed destination), else `INVALID_REQUEST`.
2. The lifecycle lock is free (`LAB_BUSY`), the helper is not shutting down and creation is not blocked
   (`STATE_UNCERTAIN`).
3. The profile owns a lab (`LAB_NOT_FOUND`) in exactly that namespace (`OWNERSHIP_MISMATCH`), which is
   `tunnel_configured` (`LAB_FAULTED`) and holds a tunnel slot.
4. The capability verifies for that intent, epoch, lifetime and unused nonce (`AUTHORIZATION_DENIED`).

- While it runs the lab is recorded as faulted, so ownership is never lost (not published: `ListLabs`
  answers busy). On success it is `tunnel_configured` again, and the response carries `probe:
  {profile_id, namespace, ipv4, observed_at, handshake_at, source: "cloudflare_trace"}` with
  `network_ready: false`.
- Any failure, an observation failing the helper's checks, or an expired context leaves the lab
  `LAB_FAULTED` after the tunnel is cleaned up. An unconfirmed cleanup answers `STATE_UNCERTAIN` and
  keeps the slot; an unconfirmed rollback outranks every other code, for every operation. Nothing is
  retried.
- The client accepts a `probe` object only on a successful `PermitProbe` for the profile and namespace
  it asked about, with a public IPv4, the fixed source and a handshake at most 180 s before the
  observation.
- Budgets: 80 s operation context, cleanups with their own deadlines; the server allows 185 s for the
  answer, the client 190 s, `egresslab-helperctl probe-egress PROFILE_ID NAMESPACE < capability.json`
  200 s. helperctl takes no destination, URL or port.

**Recovery gate.** Before consuming a capability, `CreateLab` scans with the helper's own namespace
manager. Any lab resource this helper does not own refuses creation with `RECOVERY_REQUIRED`: a crashed
session's orphans, another live process's labs, unmarked namespaces, stale markers, underlay tables.
The gate never cleans; the helper logs leftovers at startup. Way out: `egresslab-lab-recover -delete`
for orphans and stale markers, stopping the other process, or removing the rest by hand, except underlay tables, which stay until a kernel restart. `ListLabs`,
`VerifyLab` and `DeleteLab` stay available. With the managed tunnel enabled, `CreateLab` uses the
managed backend's preflight (see "Tunnel registry").

**Kernel check.** With a tunnel module loaded and `net.core.fb_tunnels_only_for_init_net` at its
default 0, the kernel adds fallback devices (`tunl0`, `gre0`, `gretap0`, `erspan0`, `sit0`, `ip6tnl0`,
`ip6gre0`, ...) to every new namespace (`1` keeps them in the initial namespace, `2` creates none). The
helper refuses `-enable-lab-lifecycle` with `KERNEL_INCOMPATIBLE` and re-checks before each
`CreateLab`. It never sets the sysctl or loads or unloads modules; the lo-only rule stays strict. The
incompatible path is unit-tested only.

### Error codes

Every refusal carries a `code`. Clients act on it; the message is for people. On failure,
`egresslab-helperctl` exits 1 and still prints the response, with its code, on stdout.

| Code | Meaning |
|---|---|
| `AUTHORIZATION_DENIED` | capability refused; the failed check is not disclosed |
| `OPERATION_DISABLED` | not enabled on this helper (no key; no lifecycle, vault, tunnel, probe, multi-probe or proxy flag) |
| `RUNTIME_UNAVAILABLE` | helper unreachable, shutting down, or not served by root |
| `INVALID_REQUEST` | malformed frame, version, fields or arguments; a frame with a repeated key (also one repeated in another ASCII case, at any depth) or a non-ASCII key is malformed (J4.E) |
| `LAB_BUSY` | another lab operation runs, or every managed tunnel slot is held (until `Disconnect` or `DeleteLab`; not worth retrying). With several slots, create, connect, disconnect and delete answer it only after a bounded wait |
| `LAB_NOT_FOUND` / `LAB_EXISTS` / `LAB_LIMIT` | no lab for the profile / one already / 8 reached (also: 1024 retirement records reached) |
| `OWNERSHIP_MISMATCH` | the profile's lab is another namespace |
| `FIREWALL_DRIFT` / `LAB_FAULTED` | the lab no longer matches (firewall / topology, or already faulted); delete it |
| `RECOVERY_REQUIRED` | leftover lab resources block creation |
| `KERNEL_INCOMPATIBLE` | new namespaces would get extra devices |
| `STATE_UNCERTAIN` | a create, connect or cleanup may have left kernel state behind; delete the lab, or check recovery before restarting the helper, which loses the egress retirement records (a revocation's answer says to keep it running) |
| `STAGE_NOT_FOUND` | the vault holds no such stage for the profile (`StageInfo`, `ConnectTunnel`); the lab is untouched |
| `UNDERLAY_UNAVAILABLE` | `ConnectTunnel` only: the endpoint did not resolve to an acceptable address, or the route lookup for the derived MTU failed; nothing changed, the lab stays sealed; retry with a new capability |
| `EVIDENCE_UNAVAILABLE` | no fresh, unconsumed V2 evidence matches (none, expired or consumed); also a multi-source probe whose source gave no answer, with the lab left configured: approve a new attempt |
| `CONFIG_INVALID` | `StageWireGuardConfigV1` only: the config does not parse or the managed tunnel cannot use it; nothing saved, the current stage stays. No reason is given; `vault-stage` on the same file prints it |
| `INTERNAL` | anything else; details in the helper log |

The controller adds `RUNTIME_UNTRUSTED`, and reports a `CreateLab` or `ConnectTunnel` that failed
without a definite refusal as `STATE_UNCERTAIN`.

## Controller and runtimes

The desktop and controller run on Windows, macOS and Linux; the network runtime is always Linux. Every
runtime provider runs `/usr/local/bin/egresslab-helperctl` inside the runtime as the normal user, so
the private key never enters Linux and only the signed capability crosses, on stdin.

| Host | Runtime (`-runtime`) | Signing-key storage | Tested |
|---|---|---|---|
| Windows | `wsl` (`wsl.exe --exec`) | DPAPI, current user (`controller-signing.dpapi`) | end to end |
| Linux | `native` (direct exec) | file, mode 0600 (`controller-signing.key`) | end to end |
| macOS | `lima` (`limactl shell`) | login Keychain (`security`) | end to end (macOS 15.3.2, Lima 2.3.0) |
| any | `remote` | — | not implemented |

`-runtime auto` picks by host OS. The key sits in the controller data directory (`EGRESSLAB_DATA_DIR`,
default `<user config dir>/EgressLab`), next to `state.json`. The controller signs only for a profile in
`state.json` and fetches the helper epoch right before each signature.

- **DPAPI** protects the key against other Windows accounts and disk copies, not against programs of
  the same user. **The Linux file key** is protected by Unix permissions only.
- **Creation:** the file and DPAPI keys are written to a temporary file, synced, then hard-linked to
  their name (never over an existing one) and read back: the name never shows a partial key. Windows
  has no directory sync, and new parent directories are not synced. A damaged key is refused and never
  replaced. A data directory on a filesystem without hard links (FAT32, exFAT) cannot make a key.
- **A lost key:** the desktop makes a key only while there is no credential record of a current
  authenticated endpoint, no trusted runtime, and no authority marker, journal or maintenance fence at
  the default root. Otherwise it answers `KEYS_UNAVAILABLE`. `init-key` makes a new key explicitly; it does not restore
  what the old one made. A second data directory of the same account shares the default root, so it
  needs `init-key` first, and that authority still refuses its key.
- **Loading:** the Unix key file is opened without following a link at its name or blocking, and
  checked through its handle. A Windows key directory (not its parents) that is a reparse point (link,
  junction, placeholder) is refused. Its ACL is not checked: DPAPI already binds the key to the account.
- **The macOS key** is a generic password in the login Keychain (service
  `dev.egresslab.controller-signing`, one account per data directory), written through `security -i` on
  stdin, never argv. A locked throwaway Keychain refuses reads and a new key at once, never as no key ([J4 closing checks](DEV-LINUX-VM.md#2026-12-11-j4-closing-checks-and-j1-diagnostics-at-73908a1)); a locked login Keychain with its dialog is untested. `/usr/bin/security` creates the item, so its
  access list trusts that tool alone with no password asked: any process of the same user can run
  `security find-generic-password -s dev.egresslab.controller-signing -w` and read the key with no
  dialog. While unlocked this equals a mode 0600 file, except that it is encrypted at rest (checked on a
  scratch keychain, not the real key). It is not hardware-backed.
- **Lima:** `limactl shell` forwards stdin; the command line reaches the guest through ssh, so the
  transport passes only plain tokens. `limactl` is looked up only at `/opt/homebrew/bin` and
  `/usr/local/bin`, never on `PATH`. The resolved file must be owned by root or the user and writable by
  neither group nor others; its directories must have the same owners and not be world-writable unless
  sticky. They may be group-writable (Intel Homebrew), which lets a member of that group swap the file.
- **Clocks:** the Windows controller mints with the Windows clock and the helper checks with the WSL
  clock; a WSL clock up to 4 s behind is allowed (`MaxIssueSkew`).

### Tunnels from the controller

`stage-info PROFILE_ID`, `-approve connect-tunnel PROFILE_ID NAMESPACE STAGE_ID`, `-approve disconnect
PROFILE_ID NAMESPACE`; `verify-lab` and `list-labs` show `tunnel_configured`. Before signing a
`ConnectTunnel`, in order:

1. a trusted runtime whose helper reports the pinned runtime ID and key fingerprint (also for
   `CreateLab` and `stage-info`);
2. the profile's binding to that runtime, naming this namespace and the current epoch;
3. the named stage is the vault's current stage for the profile (`STAGE_NOT_FOUND`) and compatible
   (`INVALID_REQUEST`, so the helper never faults the lab on it);
4. a fresh `VerifyLab` answers `sealed` (`LAB_BUSY` if the lab already has a tunnel).

The capability binds profile, namespace, stage and epoch for 30 s. A `ConnectTunnel` without a definite
answer is `STATE_UNCERTAIN`; neither it nor `LAB_BUSY` is retried. `disconnect`, `verify-lab` and
`delete-lab` need no signing key, so a broken key store cannot strand a tunnel. `runtimes.json` keeps
ownership only; tunnel state is read from the helper, and `RoutingProfile.Status` stays
`unconfigured`.

### Probes from the controller

`-approve probe-egress PROFILE_ID NAMESPACE` (no URL or destination). Before signing, in order: the
profile in `state.json`, still `unconfigured`, with its unique-IP and kill-switch policies; a trusted
runtime with the pinned ID and fingerprint; the binding to that runtime, namespace and current epoch
(`OWNERSHIP_MISMATCH`, also after a helper restart); `ListLabs` showing the lab there as
`tunnel_configured` (`LAB_NOT_FOUND`, `OWNERSHIP_MISMATCH` or `LAB_FAULTED`).

- The capability binds profile, namespace, epoch and `probe_ipv4` `1.1.1.1` for 30 s.
- The answer must be a successful `PermitProbe` with exactly one `probe` object and no lab metadata,
  for that profile and namespace, a public IPv4 (the agent's candidate policy), the fixed source and a
  handshake at most 180 s before the observation. The observation must be at most 90 s old on arrival,
  not before the capability was issued, with timestamps within 5 s of the host clock; the capability
  only had to be valid when the helper accepted it.
- A lost or unreadable answer, or a rejected observation, is `STATE_UNCERTAIN` (inspect `list-labs`); a
  helper refusal keeps its code. Nothing is retried, the binding is unchanged, and the observation is
  printed with `network_ready: false`, never stored or turned into a lease.
- After a failed probe: `delete-lab`, `create-lab`, `connect-tunnel`, a new probe; no helper restart.

### Trusted runtimes and profile bindings

The helper reports a **runtime ID**: `runtime_` plus 128 bits of HMAC-SHA256 keyed with
`/etc/machine-id`, so the raw machine ID is never disclosed. It names the Linux installation: stable
across helper restarts, different between installations holding the same key, shared by images cloned
from one installation, the same for one installation reached two ways (WSL and native). No machine ID
means no runtime ID and no trust.

The lab CLI keeps `runtimes.json` next to `state.json`:

- **`trust-runtime`** (`-approve`) pins the reported runtime ID and the key fingerprint to the provider
  and target. It requires a named WSL distribution (the default can change) and a helper holding this
  controller's key. Lab commands refuse an untrusted target, or one now answering with another ID
  (`RUNTIME_UNTRUSTED`); signing commands (`create-lab`, `connect-tunnel`, `stage-info`) also refuse a
  helper reporting another key. Trusting again after a key replacement pins the new key and keeps the
  bindings.
- **`verify-runtime-authorization RUNTIME_ID MIN_INTERFACE`** runs the readiness check below. It then
  sends one controller-signed `ProvisioningCheckV1` capability through `egresslab-helperctl
  authorize-provisioning` (stdin, no retry) and reads `HelperInfo` again. The intent binds nothing, and
  the helper accepts it only through `AuthorizeCheck`, never as an operation. The command writes nothing
  and adds `capability_verified`. It is not mutual authentication: the helper signs nothing back.
- **`verify-runtime-readiness RUNTIME_ID MIN_INTERFACE`** (3 or 6) writes nothing. It requires an
  authorized helper reporting that runtime ID, this controller's fingerprint and at least that interface,
  a matching `PermitMultiProbeV2` or `PermitRouteProbeV1` policy, no labs, and the same `HelperInfo` on a
  second read. **`trust-ready-runtime`** (`-approve`) runs the authorization check, reads the labs and
  `HelperInfo` again, and pins the identity it returned, as `trust-runtime` does. It refuses a helper
  without the signed check and never falls back to readiness. None of them reports the helper as
  authenticated.
- **A profile is bound to one runtime for good**, from its first `create-lab`. The binding is saved
  before the kernel changes, so an uncertain result can only be a lab on that runtime.
- **The lab record** (namespace, epoch) is valid only while that helper process runs. A record from an
  earlier epoch is stale (a normal stop deleted the lab; the recovery gate covers a crash), so a
  restart never strands a profile.
- **`verify-lab`, `disconnect` and `delete-lab`** never depend on the controller's record: without a
  current one (or any binding, e.g. after `untrust-runtime`) the helper's registry decides, and
  `verify-lab` writes the record back.
- **`unbind-profile`** releases a profile once its runtime owns no lab for it. **`untrust-runtime`**
  removes a runtime that is gone, with its bindings; labs inside it are not touched. It refuses while
  the reservation journal holds an address for the runtime (`RUNTIME_RESERVATION_HELD`), or while
  that journal cannot be read. **`abandon-runtime`** does the same for a runtime that is gone for good
  while it still holds addresses. Both refuse a runtime under a pending maintenance fence
  (`RUNTIME_MAINTENANCE_PENDING`) until `resume-runtime-maintenance` clears it. The journal is not touched: the addresses stay held, and their
  profiles can neither reserve again nor be deleted. Trusting the same runtime again lets
  `release-egress` or `recover-egress` release them.

Locking:

- Every write of `runtimes.json` re-reads the file under an exclusive OS lock on `runtimes.lock` and
  applies only its own change, so concurrent lab CLI and `serve-endpoint` processes do not undo each
  other (an `untrust-runtime` or rebind meanwhile wins over a record written after it). No write holds
  this lock across a helper call. The HTTP controller does not read `runtimes.json`.
- A reservation commit takes `runtimes.lock` inside the journal's exclusive lock. It commits only if
  the runtime and the profile's binding are still exactly what the reservation read. An untrust or
  abandon takes the journal's shared lock first. So a hold is never committed for a runtime that is
  no longer trusted, and only `abandon-runtime`, by an explicit choice, leaves holds behind on an
  untrusted runtime. The lock order is the journal, then `runtimes.lock`; nothing takes the journal
  while holding `runtimes.lock`.
- A per-profile lock, `binding-<profile>.lock`, is held from before a command reads the binding to
  after it writes it, across the helper call, by `create-lab`, `unbind-profile`, `verify-lab`,
  `delete-lab` and an automatic recovery (its whole attempt). It prevents an `unbind-profile` between
  `create-lab`'s binding and its helper call from leaving a lab on two runtimes, and a `verify-lab` or
  `delete-lab` from leaving the record of a deleted lab.
  - `create-lab`, `unbind-profile` and `verify-lab` wait up to 2 s, then get `LAB_BUSY`.
  - `delete-lab` waits up to 150 s, so a cleanup is not refused for a command in progress.
  - An automatic recovery waits up to 150 s, outside its timeout, before its preflight, which then reads
    the endpoint and binding under the lock: an `unbind-profile` before it stops the recovery, one
    during the attempt gets `LAB_BUSY`. `create-lab` inside the attempt refuses a profile found unbound
    (`OWNERSHIP_MISMATCH`; after an `untrust-runtime` and a new trust, which take no binding lock); an
    `untrust-runtime` alone stops it with `RUNTIME_UNTRUSTED`.
  - `disconnect` and other profiles never wait.
- Not covered: `untrust-runtime` takes no binding lock (a lab created on that runtime meanwhile stays
  unrecorded; if the runtime is trusted again before `create-lab` records it, the record is written as
  usual). A controller killed after sending `CreateLab` releases the lock while the helper may still
  create the lab (run `list-labs`). An older controller ignores the lock (a profile it unbinds and
  rebinds to the same runtime during a recovery attempt is not noticed). A data folder that other local
  users can write lets them replace any lock file here.

## Managed WireGuard vault

The helper holds a profile's encrypted WireGuard configs inside the Linux runtime: a single-hop
(legacy) stage, and the Entry and Exit stages of a double-hop route:

| Path | Content |
|---|---|
| `/etc/egresslab/vault/wg-vault.key` | AES-256 key, root `0600` |
| `/var/lib/egresslab/vault/wg-vault.json` | configs encrypted with AES-256-GCM, bound to profile and stage IDs |
| `/var/lib/egresslab/vault/vault.lock` | exclusive `flock` |
| `/var/lib/egresslab/vault/helper-epochs.json` | helper epoch witnesses (Step 31E.3a), root `0600` |
| `/var/lib/egresslab/vault/import.conf` | plaintext import slot, consumed by a successful `vault-stage` |

- Both directories must be root-owned `0700`, and no directory above them may be writable by anyone
  but root or be a symlink. Vault files must be root-owned, regular, `0600`, with one link. The paths
  are fixed; no client can make the helper open a path.
- Offline commands `egresslab-helper vault-init`, `vault-stage PROFILE_ID` and `vault-revoke
  PROFILE_ID` run as root and are never reachable through the socket. `vault-init` never replaces a
  key. `vault-stage` reads `import.conf`, parses it and checks that the managed tunnel can use it,
  and only then encrypts and saves it; it prints only stage metadata and removes the plaintext on
  success (kept on failure). An incompatible config is refused before anything is saved, so the
  current stage stays. Staging again gives a new stage ID and replaces the old stage.
- `egresslab-helper vault-check` (J3.D.02), also offline and as root, opens the vault as the helper
  does and decrypts every stage. It writes no key, data or stage. Like the other vault commands, it
  takes the maintenance lock (shared) and `vault.lock`, creating either if missing; a helper without
  `-enable-vault` does not hold `vault.lock`. It refuses a pending import and prints
  `{"compatible":true,"vault_opened":true,"network_ready":false}`. A wrong key, tampered or
  malformed data and an unknown version fail as `managed vault compatibility check failed`. A
  vault with no stage has nothing to decrypt, so any 32-byte key passes.
- `egresslab-helper staged-vault-check MAINTENANCE_FD VAULT_FD` (J3.D.04) is for the installer only.
  A candidate helper runs it from `/var/lib/egresslab/maintenance/staging/txn-*/candidate/` to show it
  opens the existing vault before any binary is replaced. It runs under the installer's own locks,
  passed as descriptors, so it skips the installation guard. Each descriptor must be the lock file at
  its fixed path, root-owned `0600`, and hold its exclusive lock: a fresh open must not even share
  the lock, and the descriptor must be able to lock it. The check never unlocks: the descriptor shares
  the installer's lock, which survives its exit. It refuses a pending import, a missing or wrong key,
  corrupt data and an unknown version, writes nothing, and prints the same report as `vault-check`.
  As there, a vault with no stage passes with any 32-byte key.
- `egresslab-helper vault-inventory` (J4.C.02), offline and as root, takes the same locks as
  `vault-check`.
  - It prints identifiers only, sorted by profile and then role:
    `{"stages":[{"profile_id":…,"role":…,"stage_id":…}],"network_ready":false}`. The role is
    `legacy`, `entry` or `exit`.
  - It never prints a key, endpoint, address, DNS server or any other part of a config. It writes no
    key, data or stage, and does not create the data file.
  - While a helper holds the vault it is refused ("vault is in use").
  - A missing or wrong key, or corrupt data, is an error with nothing printed, never an empty list.
  - A stage whose profile one controller data folder lacks is not an orphan by that alone: another
    controller context may own the profile.
- `vault-revoke PROFILE_ID ROLE=STAGE_ID ...` (J4.C.02) is the checked revocation. Copy the
  profile's stages from `vault-inventory`.
  - It removes them only if the profile's stages are exactly that set: every role, with that stage
    ID, and no other. The comparison and the saved file happen under one vault lock.
  - Any other set is refused with "staged WireGuard configurations changed; read the inventory
    again", and nothing changes. That covers a restaged or missing stage, and a stage not named.
  - A malformed argument is a usage error. It never falls back to the unchecked form.
  - Without stage arguments, `vault-revoke PROFILE_ID` still removes every stage of the profile,
    unchecked.
  - Revocation persists before the stages leave memory; a failed save reports an error and keeps them.

### Stop, disconnect and release (J4.C.03)

The helper's part of each controller operation:

| Operation | Helper calls |
|---|---|
| Stop Endpoint, Stop Profile Endpoints | none: the listener is the controller's, and the lab, tunnel and lease stay |
| Release Egress | `RevokeEgressLease`; the controller releases the hold only with the helper's proof that the tunnel generation is retired |
| Desktop Disconnect | as Release, then `DeleteLab` only once the journal holds no address for the profile, read under the profile's binding lock |
| Unbind | none that changes a lab; refused while a lab or hold remains |
| Recovery leftover cleanup | `DeleteLab` under the same binding-lock check as Disconnect |
| `egresslab-controller-lab delete-lab` | `DeleteLab`, unchecked: the administrator's raw delete, which never releases a hold |

### Data deletion contract (J4.C.01)

Deleting a profile, revoking its staged configs and releasing its address are three separate
actions. None of them performs another.

| Resource | When a profile is deleted |
|---|---|
| Controller profile | deleted |
| Runtime binding | must be removed first (`PROFILE_BOUND`) |
| Endpoints | must be deleted first (`PROFILE_HAS_ENDPOINTS`) |
| Active reservation | must be released first (`EGRESS_RESERVATION_HELD`) |
| Recovery policy | removed best-effort, as before (a failure is only logged) |
| Vault legacy, Entry and Exit stages | may remain; remove them with `vault-inventory` and a checked `vault-revoke` |
| Reservation history | kept |
| Helper epoch history | kept |

Neither deleting a profile nor revoking its stages is a secure erase. A save writes a new data file
and renames it over the old one, so the old file's blocks are not overwritten. Copies of the vault in
backups or filesystem snapshots also remain. Vault commands are not runtime maintenance: never run
them through `with-runtime-maintenance`, which waits for a sealed installer receipt.
- A helper with `-enable-vault` (requires `-enable-lab-lifecycle` and a public key) holds the vault
  lock for its lifetime, so offline commands refuse with "vault is in use". The kernel releases the
  lock when the helper exits, crash included; never delete `vault.lock` to get around it.
- **`StageWireGuardConfigV1`** (interface 2; `egresslab-helperctl stage-config PROFILE_ID`), the
  desktop app's import, writes the vault while the helper runs:
  - The request carries the config (at most 16 KiB) beside a capability whose intent names the
    profile and the config's SHA-256 (`config_sha256`, signed last; `"namespace":""`). helperctl
    reads both from stdin as `{"capability":…,"config":"<base64>"}`, never from argv, and prints only
    stage metadata.
  - The helper checks the shape and that the bytes hash to the signed digest, takes the profile's
    guard (`LAB_BUSY`) and refuses a profile that owns a lab (`LAB_EXISTS`). Only then is the
    capability consumed, so a refusal leaves it usable once the lab is gone. Since J4.E the consume
    runs inside the lifecycle's authorization commit: a shutdown, a creation block or a lost
    ownership seen there refuses the request with the nonce unused.
  - It parses and checks the config as `vault-stage` does and saves it as a new stage. A refused
    config answers `CONFIG_INVALID` with a fixed message: no reason, line or value crosses the socket
    or reaches the helper log. Other failures are logged as `config staging` and answer `INTERNAL`.
  - The config field is refused on every other operation, and so is the digest in any other intent,
    signed or not. A helper before interface 2 answers an invalid frame, which the client reads as
    `OPERATION_DISABLED`.
  - The controller holds the config in memory only: never in operation history, logs, errors or
    argv. The desktop webview never sees it; the Rust shell picks and reads the file (see
    `docs/ARCHITECTURE.md`).
- `StageInfo` (`egresslab-helperctl stage-info PROFILE_ID`) returns the profile ID, stage ID and
  `vpn_lab_compatible`, nothing else: no endpoint, key or config crosses the socket. For the helper
  the field means compatible with the managed tunnel (the import summary's `managed_vpn_compatible`,
  which accepts DNS names). It is a static check; `StageInfo` never resolves anything.
- A config is lent only for the exact profile and current stage ID, under the vault's read lock, and
  only if compatible. A replaced or revoked stage cannot be selected. Only `ConnectTunnel` uses a
  stage.
- Nothing stops the legacy `egresslab-wg-vault-lab` from opening these paths without the lock: never
  point it at the managed vault. The vault protects configs at rest, not against root in the runtime.

## Signed tunnel lifecycle

`-enable-tunnel` (requires `-enable-vault`, hence the lifecycle and a key, plus a runtime ID) adds:

| Operation | Authorization | Result |
|---|---|---|
| `ConnectTunnel{profile_id, namespace, stage_id}` | a capability for exactly that profile, namespace and stage | `tunnel_configured` |
| `Disconnect{profile_id, namespace}` | agent UID and lab ownership | `sealed`, or `faulted` after a failed attempt; the namespace stays |

`VerifyLab` on a connected lab re-checks the tunnel (link, firewall, underlay, peer, network), and
`DeleteLab` removes the tunnel before the namespace. helperctl: `connect-tunnel PROFILE_ID NAMESPACE
STAGE_ID < capability.json`, `disconnect PROFILE_ID NAMESPACE`.

- `tunnel_configured` means a configured WireGuard link, nothing more; `network_ready` stays false.
- One tunnel, or one unfinished attempt, per slot. While every slot is held, `CreateLab` and every
  `ConnectTunnel` get `LAB_BUSY` until `Disconnect` or `DeleteLab`.
- Slots: `-experimental-tunnel-slots N` (Step 46C.1) sets 1 (default), 2, 4 or 8, fixed at startup;
  any other value is refused. More than one is refused unless the helper also has the key, the lab
  lifecycle, the vault, the tunnel, `-enable-multi-probe` (not `-enable-probe`) and `-enable-proxy`;
  `run()` checks this first. The startup log says `EXPERIMENTAL: multi-tunnel runtime enabled;
  maximum N tunnels`. `-experimental-dual-tunnel` still means 2; given with
  `-experimental-tunnel-slots`, even with the same value, the start is refused. No launcher or
  service passes either. Two real tunnels ran (Step 45B.2); four and eight only in unit tests with
  fake tunnels (admission, concurrent windows, a release beside the others, a global block,
  concurrent monitor checks with faults and a hanging probe, 32 streams through the IPC server).
- Busy, faulted and uncertain-state refusals come before the capability is consumed; it is consumed
  just before the kernel work.
- A stage the vault does not hold (replaced, revoked, another profile's) gets `STAGE_NOT_FOUND`
  before anything runs; the lab stays sealed. Read `stage-info` and sign again.
- An endpoint or route the backend finds unavailable gets `UNDERLAY_UNAVAILABLE` and the lab stays
  sealed: a hostname that does not resolve to an acceptable address, or a route lookup for the
  derived MTU that fails or gives under 576. Both come before any kernel change; the agent marks them
  (`ErrManagedUnderlayUnavailable`) and the helper maps only that mark. The capability is consumed;
  the controller's recovery treats it as a failed, not terminal, attempt. An older helperctl or
  controller reads the code as `INTERNAL`, which the connect step turns into the terminal
  `STATE_UNCERTAIN`: update helper, helperctl and controller together.
- Any other failed connect leaves the lab `faulted` and the slot held, even after a clean rollback
  (`STATE_UNCERTAIN`). That includes a stage with `vpn_lab_compatible=false` (an IPv6 endpoint, a
  reserved domain), so check `stage-info` before signing. `Disconnect` then releases the tunnel and
  answers `faulted`; only `DeleteLab` clears the lab.
- A failed `VerifyLab` faults the lab and removes the tunnel at once.
- When removing a tunnel fails (`Disconnect`, `DeleteLab`, a failed verify, shutdown), the lab, its
  namespace and the slot stay: nothing is deleted around a tunnel whose removal is unproven.
- Normal shutdown deletes every lab like `DeleteLab`, tunnel first. After a crash with a tunnel up,
  the namespace, its underlay table and perhaps the link remain; the table stays until a kernel
  restart (see "Sealed lab lifecycle").
- An operation gets 80 s plus up to 40 s for a tunnel rollback; the helper answers within 125 s and
  the client waits 130 s.

## Managed tunnel backend

`agent.ManagedTunnelBackend` brings a staged config up as `wg0` in a sealed lab, sharing the sealed
backend's namespace manager and firewall. It tracks tunnels by lab namespace, at most one each (see
"Tunnel registry"); the helper connects at most its slot limit. The helper calls it only from the
signed tunnel lifecycle (`ConnectStage`, `VerifyConfigured`, `CleanupStage`). It checks no
capability itself, so it must never be wired to the HTTP agent.

`ConnectStage(profile, namespace, stage)` proceeds only when each check passes, in order:

1. The vault lends the config for the exact profile and current stage.
2. The backend's `Preflight` passes: the recovery gate and kernel check, except that the underlay
   tables of its tracked tunnels are not leftovers (see "Tunnel registry").
3. The config is a full IPv4 tunnel, and the endpoint a unicast IPv4 literal or a DNS name outside
   local and reserved domains (static check).
4. No tunnel is tracked in this namespace and the lab holds only `lo`.
5. The lab firewall matches both the session baseline and the intended sealed policy (the rules in
   `sealed_policy.go`, not the state read back after sealing); a mismatch marks the lab drifted. An
   nft that prints the same rules differently is refused, and so is a table with any flags (a
   `dormant` table lists its rules but enforces none). The IPv6 switches for `default` and `lo` read
   `1`.
6. No `egwg*` link and no managed alias exists in the VM namespace, not even a tracked tunnel's stuck
   link.
7. A DNS name is resolved once and one IPv4 address pinned (see "Endpoint resolution"); a failed or
   refused lookup stops here (`UNDERLAY_UNAVAILABLE`, lab sealed). A random link name is drawn whose
   derived fwmark must be free. Without an MTU in the config, the MTU is derived as wg-quick does:
   `ip -4 -json route get <endpoint> mark <fwmark> ipproto udp dport <port> uid 0` (as WireGuard's
   own socket routes), then the route device's MTU, or the route's `mtu` metric if lower, less 80, at
   most 1420. An unreadable lookup or a result under 576 stops here (`ErrManagedUnderlayMTU`, also
   `UNDERLAY_UNAVAILABLE`). The value is read once, from the first hop only, and the lab firewall
   drops ICMP "fragmentation needed", so path MTU discovery cannot lower it later. (With 1420 over a
   smaller underlay, full-size packets must be fragmented once encrypted; on WSL2 at MTU 1360 every
   such packet was lost.)
8. The expected peer state comes from the vault config alone: the interface public key (`wg pubkey`,
   private key on stdin), the peer key, the pinned endpoint and port, the keepalive. A key that
   cannot be derived, or equals the peer's, stops here. So does the expected network state: the
   planned IPv4 addresses (distinct unicast prefixes) and the MTU.
9. Every other tracked tunnel's underlay install was confirmed and its table still reads back exactly
   its policy. Then the root underlay table is installed, and the link is created with the alias
   `egresslab-managed:<namespace>:<link>`, moved into the lab and renamed `wg0`. Name, alias and kind
   (`wireguard`) are read back, and IPv6 is disabled on it and read back while it is still down.
10. After the fwmark and private key are set, before any peer exists, the firewall, IPv6 switches,
    underlay table and fwmark are read back again, and the kernel must report the expected interface
    public key and no peer.
11. The peer, addresses, MTU (the derived one set explicitly) and default route are configured. The
    link, firewall, IPv6 switches and underlay are checked once more, then the peer and the network.

Guarantees:

- The lab firewall stays loopback-only. WireGuard may send handshakes to the configured endpoint (the
  underlay table allows nothing else with the tunnel's mark); no probe or proxy traffic is permitted
  by a connect. "Configured" means none of: handshake done, egress IP checked, `network_ready`.
- The link is looked up by name, alias and kind in both the VM and the lab namespace. A foreign
  device in the lab, a link with the name but not the alias (or the reverse), or a second match stops
  any automatic removal.
- A failed connect is rolled back: link first, confirmed gone by a fresh inventory, then the underlay
  table. If removal cannot be proven (the link vanished on its own, a deletion failed, the underlay
  install failed), the table is kept and the tunnel stays tracked as faulted. A new tunnel in that
  namespace is refused until `Disconnect` succeeds or the helper restarts and recovery is done by
  hand. In other namespaces a new tunnel is refused while the stuck link is in the VM namespace
  (step 6) or the table's install was never confirmed (step 9).
- `VerifyConfigured` re-reads link, firewall, IPv6 switches, underlay, peer and network; a failure
  faults the tunnel, and a later correct readback does not clear the fault.

### Tunnel registry

The backend keeps its tunnels in a map keyed by lab namespace (Step 39.1).

- One tunnel per namespace. Every operation looks its tunnel up by namespace, so a verify, probe,
  traffic window, disconnect or failed connect in one lab faults and removes nothing of another. A
  connect does read the other tunnels' tables (step 9) and refuses when one does not read back.
- A tunnel records its fwmark and underlay table before the first kernel change and stays tracked,
  faulted or not, until its link and table are confirmed gone. Only then is the mark free.
- A connect draws up to 8 random link names; the mark must differ from every tracked tunnel's,
  faulted ones included (a tunnel whose link is gone but whose table removal failed still holds its
  mark), else `ErrTunnelMarkUnavailable` before any kernel change. Two tunnels sharing a mark would
  each be dropped by the other's table, so the underlay install also refuses a mark or table already
  recorded for another namespace.
- `Preflight` does not count a table as a leftover only when it is in state `underlay_kept` (its
  namespace present), equals a tracked tunnel's table, that tunnel's install was confirmed with the
  same mark, and the namespace is still owned. Every other table blocks.
- The preflight scans before the connect takes `manager.mu` and judges tables by name, so under the
  lock, just before its first kernel change, the connect checks the other tracked tunnels again
  (step 9). A failed install that ended after the scan, or a table replaced under a known name, stops
  it with `ErrRecoveryRequired`; the other tunnel is not faulted for it (its next verification finds
  the changed table).
- These checks see moments and are no defence against root: a firewall reload after the check, or a
  table added after the scan, is not seen at connect time.
- A tunnel that disconnects cleanly between the preflight's scan and its ownership check leaves an
  unclaimed scanned table, so that preflight refuses once. Connect and disconnect are exclusive
  lifecycle operations, so this cannot happen through IPC.
- The managed preflight (`CreateLab` with the managed tunnel enabled, and every `ConnectStage`)
  verifies the whole managed inventory against the kernel under one hold of the manager's lock and
  admits nothing new beside an unverified attempt; it never changes a healthy tunnel. Without the
  managed tunnel, `CreateLab` uses the sealed backend's gate, which counts every table.
- `CleanupStage` returns nil for an owned namespace where nothing is tracked, whatever other
  namespaces hold; a namespace no longer owned is refused. The lifecycle calls it only for a lab that
  holds a tunnel slot.

### Lifecycle state and locks

- **Per-profile state.** Each connect attempt gets a new `profileTunnelState` (owner, evidence,
  candidate, lease with its monitor, candidate generation, proxy plane) in a registry by profile,
  retired only once its tunnel is confirmed gone and its authorization dropped. Up to 8 attempts:
  one per profile, a namespace each; admission is limited by the slot count. A lab is created while a
  slot is free.
- Probes, candidate, lease, cleanup, verify and disconnect use the requesting lab's own state.
  Inconsistent ownership is contained with `blockCreation`, never acted on.
- The monitor and the traffic gate check the registered attempt's own lease and plane; an older
  keeper opens no window. A stream request must name the plane's whole binding and UID, is admitted
  into its own state, and a keeper authorizes dials only for its own state and plane. A stream
  admission that the registry no longer confirms is handled like a window's: a divergence requests
  containment, a lease mismatch blocks the helper.
- A release holds back only its own reservation binding: its plane, queue, dials, traffic windows and
  monitor check. An unretired prepared lease holds its egress IPv4 and reservation (a revocation is
  never refused for that).
- Lock-free paths read an immutable copy of the registry map, published on each claim and retirement
  and checked against the map under the lock.
- **Lock order:** the profile guard (taken without waiting), then the topology admission mutex, then
  `LabLifecycle.mu`, with `TryLock` only. The containment's finalization, the monitor's divergence
  check and `Close` take `LabLifecycle.mu` directly.
- **`LabLifecycle.mu`** is a read-write coordination lock. Shared (with the profile guard): probe
  target read, verification, probes, traffic windows and plane creation, monitor checks, candidate
  reservation, lease preparation and release; the probe policy read takes no guard. Exclusive:
  create, connect, disconnect, delete, shutdown and the containment's finalization.
- Shared operations consume their capability and publish their candidate, lease or renewal under
  `safety.mu`'s read lock, so nothing is authorized once ownership is lost.
- Candidate retirement records have their own lock, taken after `LabLifecycle.mu` and never across a
  kernel operation; readers get copies, and a binding is refused if its record changed since it was
  checked. Registry membership has its own read-write lock, never held across a kernel operation;
  callers get their own list. Attempt fields still need `LabLifecycle.mu`.
- **Safety state** (shutdown, creation block, containment) is one-way for the helper's lifetime.
  `Close` marks the helper closed before waiting for the lifecycle lock, and the proxy fast path
  checks it.
- **Containment** has two phases: an immediate one (block authorization, mark ownership lost, close
  every plane), which may run under the shared lock, and an exclusive finalization (drop leases,
  fault labs) run by the last holder to release the lock. Shared callers only request containment. A
  plane is unpublished only once closed, so a block returns only once every plane is closed. Lost
  ownership quarantines the whole helper until a restart: no operation, no shutdown cleanup, no new
  retirement proof. Each traffic window registers its context, which shutdown or containment
  cancels. A helper-wide block also cancels every traffic window and closes every plane, without
  dropping leases or proving retirements.
- **Backend locks.** `manager.mu` is read-write. Traffic windows (one per namespace, so two
  namespaces' windows overlap), probes (waiting for the namespace guard until their deadline),
  tunnel cleanup (`Disconnect`, `CleanupStage`, a failed probe), verification (`VerifyConfigured`,
  the sealed `Verify`) and the generation read hold the read lock and a namespace guard. Topology
  changes and global operations (connect, create, seal, delete, recovery, preflight), and a cleanup
  whose link is left in the root namespace, take the write lock. A connect (`ConnectStage`,
  `ConnectRouteStage`) and a cleanup wait for it within their context (J4.E.05): new guards are held
  off meanwhile, and a connect whose context ends first answers uncertain having changed nothing.
- **Traffic window errors.** Busy (another window of the namespace) and too late (not enough health
  left) are reported before the firewall is touched, as `LAB_BUSY` with no fault. A gate whose close
  was not confirmed is never reported as busy or too late, even when joined with one of them: it
  faults the lab (`cmd/egresslab-helper`, `adaptTrafficWindowError`). Killed with its gate open, a
  helper leaves the permits, and the kernel expires the gate within its 10 s timeout. Tunnel and underlay records, root
  nftables readbacks and table deletions have their own locks.
- **Monitor scheduling.** Each profile's check runs on its own goroutine, at most one per profile and
  at most the slot limit at once, under its profile's guard then the shared lifecycle lock; a slow
  probe never delays another profile's check. The scheduler's mutex is a leaf, never held across a
  probe or with `LabLifecycle.mu`; the monitor returns only after every check it started has ended.
- **Topology admission** (with more than one slot; `topology_operation.go`, `topology_admission.go`).
  Create, connect, disconnect and delete no longer refuse at once while shared operations run:
  - One at a time holds a ticket and waits for running shared operations: a build (create, connect)
    up to 20 s, a teardown (disconnect, delete) up to 35 s. Nothing running is cancelled. Meanwhile no
    new shared operation is admitted except another profile's monitor check, and every other topology
    request answers `LAB_BUSY` at once.
  - A teardown replaces a waiting build, which answers `LAB_BUSY`. Nothing replaces an admitted
    writer; there is no queue.
  - Before the wait, a build's capability is checked without being consumed (consumed after
    admission), a teardown checks its lab's ownership, and a build its sure refusals (every slot held,
    a lab that exists; for a connect, no lab, another namespace, a tunnel or no slot). Each is
    checked again under the lock.
  - A build that had to wait gives up with `LAB_BUSY` while 10 s of its capability is left (monotonic
    clock from arrival), so preflight and consumption still fit. It is not `AUTHORIZATION_DENIED`,
    which the controller's recovery treats as terminal; the controller asks again with a new
    capability. A build admitted on its first try is never refused for this.
  - Containment, a creation block (for builds), shutdown and the server's cancellation end the wait.
  - The wait spends the operation's own 80 s; a teardown that waited 35 s has 45 s left for its
    cleanup. The response deadline is unchanged.
  - Another profile's monitor check may enter beside a waiting topology operation
    (`tryMonitorReader`), never beside an admitted one; the operation's own profile's check does not.
  - An admitted topology operation first checks the other profiles' health
    (`checkTopologyHealthLocked`) and answers `LAB_BUSY` ("another profile's monitor check must run
    first") while another profile's prepared lease has stale health, a check due, or less than 35 s
    left (the check's 30 s budget plus 5 s). Its own profile and anything under a helper-wide block
    are skipped; no capability is consumed. The check is at admission only: an admitted operation is
    not re-checked while it runs.
  - With one slot (the default) no ticket is ever taken.

### Peer verification

Each property is read on its own with `wg show wg0 <property>`, never `showconf` or `dump` (which
print the private and preshared keys), and compared exactly with the expected state; nothing is
learned from the kernel, and no value read is put in an error.

| Property | Must be |
|---|---|
| `public-key` | the key derived from the vault's private key |
| `peers` | exactly one: the staged peer key |
| `endpoints` | the pinned IPv4 address (staged, or resolved at connect) and UDP port |
| `allowed-ips` | exactly `0.0.0.0/0` |
| `persistent-keepalive` | the staged value, or `off` when 0 |
| `fwmark` | the tunnel's mark |

- WireGuard follows a peer that answers from another address (roaming); EgressLab does not. The
  underlay table keeps packets to the pinned endpoint, and a verification finding another endpoint
  faults the tunnel (at the next `VerifyLab`, or the connect fails). Moving endpoints will need a
  controlled transition.
- Each check sees one moment: a change that reverts before it is not seen.
- The preshared key is never read back, so it is not verified; a wrong one only breaks the
  handshake. Formats are pinned by a real capture (`testdata/wg-show-peer.json`).

### Network verification

A `default dev wg0` route alone proves little (Linux picks a table through policy rules by source,
fwmark, UID or interface), so addresses, rules, every table and the kernel's route choice are read
back together with `ip -4 -json` in the lab. The expected state comes from the vault config alone.

| Readback | Must be |
|---|---|
| `addr show` | only `wg0` has IPv4 addresses: exactly the planned ones (prefix length, scope `global`, no expiry), the planned MTU, flags `UP`, `POINTOPOINT`, `NOARP`; `lo` has no address |
| `rule show` | exactly `0 local`, `32766 main`, `32767 default` |
| `route show table all` | every route on `wg0`. Main: one `default` (scope `link`, no gateway) and the connected route of each planned prefix shorter than /32. Local: each planned address's `local` route and the derived broadcast routes. No other table |
| `route get 1.1.1.1` | `wg0`, with a planned address as source |

- Any unknown attribute (gateway, metric, fwmark, nexthop, encapsulation, ...) fails, as does an
  unreadable or empty readback. `UP` is administrative only and `route get` sends no packet: neither
  proves a handshake or traffic. IPv4 only, one moment.
- Both compatibility flags of the import summary require distinct unicast IPv4 prefixes, so the
  controller refuses such a stage before signing.
- Readbacks are decoded strictly (real captures from iproute2 6.1, Linux 6.8, in
  `managed_tunnel_network_test.go`; also decoded end to end on WSL2 with iproute2 5.15), so an
  iproute2 that prints differently would fault every tunnel. The controller reports only `LAB_FAULTED`; the helper log
  names the readback that drifted.

### Endpoint resolution

The managed tunnel accepts `Endpoint = name:port`. The name is resolved once, during
`ConnectTunnel`, and pinned; DNS is never consulted again for that tunnel. This bootstrap DNS runs in
the VM namespace with the runtime's resolver (`/etc/hosts`, then `/etc/resolv.conf`; none
hardcoded) and opens nothing in the lab, where 53 and 853 stay dropped.

| Case | Behaviour |
|---|---|
| IPv4 literal | any unicast IPv4 address, staged by root |
| DNS name | needs a dot and an alphabetic top-level label; `.local`, `.localhost`, `.internal`, `.home.arpa`, `.invalid`, `.test`, `.example`, `.onion` refused without a lookup |
| Lookup | A records only, absolute name (no search domain), 5 s timeout, at most 16 answers |
| Any answer private, loopback, link-local, multicast, shared (100.64/10), documentation, benchmarking, reserved, or not IPv4 | the whole response is refused |
| Several acceptable answers | the numerically lowest is pinned |
| Lookup fails or is refused | the connect stops before any kernel change (`UNDERLAY_UNAVAILABLE`) |
| The name later resolves elsewhere | nothing changes; `VerifyLab` compares with the pinned address |
| The server roams | the underlay table and the peer check still hold the pinned address |

The pinned address is the one the underlay table allows, `wg set ... endpoint` gets and the peer
check expects. To follow a new DNS answer, disconnect and sign a new `ConnectTunnel`; there is no
refresh or failover. The legacy `egresslab-vpn-lab` still needs an IPv4 literal
(`vpn_lab_compatible` in the import summary).

### Known gaps

- Real multi-tunnel runs: two tunnels only (Step 45B.2); four and eight slots only with fakes.
- Back-to-back topology operations give the monitor checks no guaranteed turn (see "Continuous
  egress monitoring").
- A failed underlay install leaves the tunnel uncertain even when nft refused the script before
  changing anything: the lab cannot be deleted, `CreateLab` stays `LAB_BUSY` for the rest of the
  process, and shutdown leaves the namespace for recovery and perhaps the table, kept until a kernel restart.
- If `ip link del` removes the link but reports an error (a timeout), or the inventory after it
  fails, later `Disconnect` calls find no link and stay uncertain; the table is kept until a kernel
  restart.
- If `nft delete table` removes the table but reports an error, every retry fails on the missing
  table. The tunnel stays tracked with its mark and, since the table no longer reads back, the step-9
  check refuses new tunnels in every lab until the helper restarts.
- Without a prepared lease nothing monitors the tunnel; drift is found only by `VerifyLab` (or a
  probe), as of that moment. With one, the egress monitor re-verifies it about every 20 s.

## Invariants the helper keeps

- Before any opening operation, the firewall is read back (`LabFirewall.Verify`); drift blocks the
  operation until an explicit reconcile.
- The underlay policy is installed before the tunnel link exists and removed only after the link is
  gone (`VPNEgressLab.Disconnect`); the managed backend also requires that it deleted the link itself
  and that a fresh inventory confirms it.
- No two tunnels of one helper share a fwmark or an underlay table. A table passes the managed
  preflight only while its tunnel is tracked and its install confirmed.
- Sticky IP: a generation observed on another address is cut off; the durable hold stays (see
  "Sticky IP"). *Design:* the same for an active lease.
- `network_ready` stays `false` until a real egress check passes for the exact profile.
- *Design:* every request and result is appended to an audit log (`0600`) that never contains
  secrets. Not implemented.

## Not covered yet

- Remote (non-loopback) controllers; they need mutual authentication between controller and agent.
- Live rotation of the controller signing key (only offline replacement exists), and rotation of the
  vault key.

## Multi-source public IP verification

One source rests on one operator, so the production probe requires several independent sources that
must all agree.

### Strict consensus policy (Step 29C.1)

`verifyManagedProbeConsensus` (`managed_probe_consensus.go`) judges one attempt's observations
against a source policy. The policy is trusted local configuration, never supplied by a caller: 2 to
8 sources, each with its own source ID and operator name (`^[a-z][a-z0-9_]{0,31}$`) and its own
public IPv4 destination. A distinct operator name is a declaration, not proof of independence; no
code checks who runs a source, which is reviewed by hand when a destination is provisioned.

Evidence is accepted only when every required source returned exactly one observation, each a valid
public IPv4 observed inside the attempt's interval (at most 80 s), and all the same address.
Refused when:

- a required observation is missing, or there are more observations than sources;
- an observation names an unknown source, or a source twice;
- the addresses disagree;
- an address is invalid, IPv6 (IPv4-mapped included), private, shared, loopback, documentation or
  otherwise reserved;
- an observation falls outside the interval, or the interval is invalid.

No majority vote (two of three is refused), no fallback to fewer sources. A refusal returns no
evidence. Accepted evidence carries the earliest observation time, so its freshness is its oldest
part's. It activates nothing, allocates no lease, authorizes no traffic and promises nothing about
the address afterwards. A provider with destination-dependent NAT is always refused.

### Pinned HTTPS sources and timed firewall (Step 29C.2)

The two mandatory sources (`managed_probe_sources.go`):

| Source | Operator | URL | TCP destination | Response | TLS name |
|---|---|---|---|---|---|
| `cloudflare_trace` | Cloudflare | `https://1.1.1.1/cdn-cgi/trace` | `1.1.1.1` | trace key-value | IP SAN |
| `ident_me` | ident.me | `https://4.ident.me/` | a provisioned IPv4 pin | one plain-text IPv4 | `4.ident.me` |

- HTTPS identity and TCP destination are separate. `pinnedProbeHostDial` accepts exactly the
  source's authority (`host:443`) and dials its numeric pin through `pinnedProbeDial`, so no hostname
  reaches a resolver; TLS still verifies the certificate for that host against the system trust store
  (SNI and `Host` unchanged).
- The ident.me pin comes from trusted provisioning outside the lab, never from an IPC request, an
  environment variable or a DNS lookup at probe time. The provider promises no stable address: a
  changed address makes the probe fail, and nothing switches to another address.
- The transport takes no proxy from the environment, follows no redirect, reuses no connection, sends
  `Accept-Encoding: identity` and refuses any other content encoding in any `Content-Encoding` field,
  caps headers at 16 KiB and the body at 4096 bytes, and requires HTTP 200.
- Bodies are parsed per source: one `ip=` field for the trace; for ident.me exactly one IPv4 address
  with at most one trailing line ending. Every address then passes the public IPv4 policy.
- Each source gets its own window for its own destination (see "Probe window"), closed and verified
  before the next opens; a window that cannot be closed stops the attempt.
- Host check on 2026-11-25 (an observation, not a constant): `4.ident.me` resolved to one address
  announced by Hetzner (AS24940), not Cloudflare (AS13335). Two networks; this does not prove the
  operators independent.

### Managed multi-source probe lifecycle (Step 29C.3)

`ProbeConfiguredMulti` (`managed_multi_probe.go`) observes the tunnel's address from every mandatory
source, one after another, through the same tunnel, under one 80 s deadline. The namespace manager
lock is held for the whole attempt, so no backend operation changes the tunnel between observations;
it does not stop another privileged process, so the kernel is checked throughout:

| Gate | When |
|---|---|
| Backend configuration, source policy, tunnel ownership | before the attempt |
| Full tunnel verification (link, sealed firewall, IPv6, underlay, peer, network) | before the first window and after every window |
| Empty namespace process inventory | before and after every window |
| Kernel route lookup for the source's destination (`wg0`, planned source address) | before every window |
| Window readback (exact destination, time left) | after opening and when the worker returns |
| Window close and sealed policy readback | after every source, own context |
| Recent handshake with the expected peer, judged at the finish time | after the last source |
| Strict consensus against the whole mandatory policy | before any evidence is returned |

- No retry per source: the second source gets only the time the first left.
- The worker gets only a built-in source ID and its numeric pin (`egresslab-probe --source
  cloudflare_trace 1.1.1.1` or `--source ident_me <pin>`); host name, path and format come from
  code, and it accepts no URL, host, port, proxy or TLS setting. Same `ip netns exec … setpriv` drop
  as the single-source probe, output capped at 4 KiB. The parent parses and validates every body
  itself.
- A refusal before the attempt changes nothing. After it starts, any failure discards every
  observation, faults the tunnel and removes it; an unconfirmed removal keeps the faulted tunnel
  tracked (`ErrManagedTunnelUncertain`).

**A source without a usable answer** (Step 36) says nothing about the egress address and does not
fault. The worker reports each case as its own line:

| Line | Counts as no answer? |
|---|---|
| `HTTPS_NO_ANSWER` | yes: nothing at all came back (no byte at any layer); timeout, refused, reset or closed |
| `HTTPS_SOURCE_UNAVAILABLE` | yes: after a verified TLS handshake (certificate and host name), 429 or 5xx |
| `HTTPS_REPLY_INCOMPLETE` | yes: after a verified handshake, the reply timed out, was reset or cut short (headers or body) |
| `HTTPS_TLS_INTERRUPTED` | no, except as below: the first two bytes began a TLS handshake record (type 22, version 3), then before verification the request timed out or was reset or became unreachable, and the handshake reported only that |
| `HTTPS_TLS_ALERT` | no: a TLS alert Go reports as one, before or after the handshake |
| `HTTPS_TLS_FAILED` | no: any other byte before a verified handshake: a certificate or host-name refusal (even when the deadline error comes back, if the handshake reported the refusal first), a non-TLS or one-byte reply, a close (Go reports `close_notify` as a plain close, so it cannot be told from an alert) |
| `HTTPS_UNEXPECTED_STATUS` | no: any other status |
| `HTTPS_INVALID_RESPONSE` | no: an encoding, an empty or oversized body, a malformed reply |
| `HTTPS_REQUEST_FAILED` | no: anything else |

- A worker line the helper does not know fails. Older workers fail closed: one from before 2026-11-27
  reports only `HTTPS_NO_ANSWER` and `HTTPS_REQUEST_FAILED`; one from before 2026-11-28 reports alerts
  and cut handshakes as `HTTPS_TLS_FAILED`. An older helper fails on the newer lines
  (`WORKER_EXECUTION_FAILED`).
- **Result.** If the source's window closed as opened with nothing else joined to the error, the
  worker is gone, the tunnel verifies as staged, the clock checks pass and the context is live, the
  attempt returns `ErrManagedProbeSourceUnavailable`: no evidence, no pin, tunnel and firewall
  unchanged. Anything on top of it (a cleanup, readback, context, busy namespace or tunnel check)
  faults as before.
- **A handshake cut short.** On a generation that already has its pin, one `HTTPS_TLS_INTERRUPTED` is
  outweighed when every other mandatory source answers exactly the pin, each in its own window of the
  same attempt. The cut source's window must have closed as opened with nothing joined, the
  namespace must be idle and the tunnel verified before the next window, and the finish handshake
  check must pass. The attempt then returns `ErrManagedProbeSourceUnavailable` with `pin confirmed`:
  no evidence, nothing renewed, so a recurring cut still faults when the monitor's health expires.
  - Anything less faults: no pin yet, the worker's failure wrapped in anything, a second cut, the other
    source without an answer or with a clock step or another address, a clock step at the finish (the
    handshake's age cannot be judged), a cleanup, readback, cancellation or tunnel check, or a wrong
    handshake.
  - Certificates, host names, non-TLS replies, closes and alerts still fault at once: they do not come
    from a path that merely dropped packets.
  - Why: a 24-hour soak lost a hold to one `cloudflare_trace` `HTTPS_TLS_FAILED` whose timing fits a
    handshake stalled until the 10 s timeout; ident.me, asked second, was never asked in that attempt.
  - Budget: one cut costs about 13 s of the monitor's 30 s check. Two in a row fit within the 60 s
    health; a third usually does not, and the lab faults.
- **Clocks.** All timestamps are wall-clock UTC, each checked against monotonic time: if the wall clock
  moved more than 1 s from it since the attempt started or since the previous reading, or a reading is
  earlier than the previous one, the timestamps prove nothing.
- **A clock step** alone ends the attempt like a source without an answer:
  `ErrManagedProbeSourceUnavailable` with `WALL_CLOCK_STEPPED`, no evidence, no pin, tunnel verified as
  staged. Only when the source's window closed as opened with nothing else joined, or when the step
  shows at the finish after the last window closed and the tunnel verified.
  - A step cannot hide: each source's address is compared with the pin and with the first source
    before the clock is read; at the finish the handshake's peer and format are still checked (only
    its age needs the clock); a failed cleanup, readback or tunnel check on top of a step still faults.
  - An attempt the agent completed can still pin its verified address when the helper then discards
    it over the helper's own clock check; the pin stands, as for any address two sources agreed on.
  - Why: a WSL2 VM whose clock ran 4% slow was stepped forward about 1.1 s every 33 s, so a 4 s
    attempt met a step about one time in nine.

A successful attempt returns the agreed IPv4, start and finish times, the earliest source observation
time, the handshake time, per-source evidence (source, destination, address, time) and
`network_ready=false`. It authorizes no lease and no traffic.

The backend is built only by `NewManagedMultiProbeTunnelBackend`, which takes the pin from trusted
provisioning and leaves the single-source runner disabled, so a failed multi-source attempt cannot
fall back to one source.

### Signed multi-source helper IPC (Step 29C.4a)

`PermitMultiProbeV1{profile_id, namespace, probe_ipv4}` authorizes one attempt against the fixed V1
policy (the Cloudflare trace, then ident.me at its pin, unanimous). Production now uses V2 (see
"Sticky IP"); V1 remains in tests, and its rules carry over to V2:

- The operation name is the policy version. `probe_ipv4` binds the one variable, the pin: a canonical
  public IPv4 other than `1.1.1.1` (helperauth keeps its own copy of the agent's public IPv4 policy; a
  test checks they agree at every reserved-range edge). Changing sources, endpoints or semantics needs
  a new operation name. A `PermitProbe` capability cannot authorize this operation, or the reverse.
- The helper reads the pin from its backend (`MultiProbePolicyPin`) and builds the expected intent;
  the request and capability never choose a destination. A capability for another pin is
  `INVALID_REQUEST` without consuming its nonce.
- In order: a matching intent, an enabled backend, no other running operation, the profile's own lab
  and namespace, a configured tunnel it owns, a readable policy; then the capability is verified for
  this epoch and its nonce consumed. A refusal before that leaves lab and capability untouched.
- While the attempt runs the lab is held as faulted. The helper re-checks the evidence independently
  of the agent: exactly the two sources in order with their destinations (`1.1.1.1`, then the signed
  pin), one public IPv4 they all report, observation times in order inside at most 80 s, starting
  after the capability was issued and after the helper accepted it (1 s tolerance) and not ending
  after the helper's own check, `observed_at` equal to the earliest source, and a handshake at most
  180 whole seconds old at `finished_at`.
- Any failure after the nonce is consumed discards the evidence, keeps the lab faulted and removes
  the tunnel; an unconfirmed removal answers `STATE_UNCERTAIN` and keeps ownership. On success the
  lab returns to `tunnel_configured`, firewall sealed. The capability only has to be valid at
  acceptance; the attempt may finish after it expires.
- A lifecycle built with `NewMultiProbeLifecycle` refuses `PermitProbe` (`OPERATION_DISABLED`), even
  if a single-source backend were also set.
- The response carries a `multi_probe` object only on a successful attempt; it is diagnostic
  evidence only.
- The client (`ProbeEgressMulti`) applies the same evidence checks against its own request and
  capability, requires the attempt to lie between writing the request and reading the answer (1 s
  tolerance at the start only: helper and client share the VM's clock), and refuses a failure that
  carries evidence, unsolicited evidence, a `probe` object or `network_ready=true`.
- The server echoes an operation name of a letter plus up to 31 letters or digits. An older helper
  refuses the operation without naming it; the client maps exactly that bare refusal to
  `OPERATION_DISABLED` and treats any other unnamed answer as invalid.
- Response budget: 185 s on the helper side, 190 s on the client.

### Trusted multi-source provisioning (Step 29C.4b)

`-enable-multi-probe` needs `-enable-tunnel` and a dedicated `-probe-uid`/`-probe-gid`. It enables
`PermitMultiProbeV2`, `MultiProbePolicy` and `MultiProbeTarget`. Every UID and GID, the agent's and
the worker's, must be a non-root 32-bit ID other than `(uid_t)-1`, checked before the worker's are
compared with the agent's, so a truncated value cannot alias them.

| Flags | `PermitProbe` | multi-source |
|---|---|---|
| neither | disabled | disabled |
| `-enable-probe` | enabled | disabled |
| `-enable-multi-probe` | disabled | enabled |
| both | start refused | start refused |

The pin comes from `/etc/egresslab/multi-probe-pin` only, never a flag, environment variable, IPC
request or DNS lookup:

- One canonical public IPv4 other than `1.1.1.1`, optionally one LF, nothing else (no CR, spaces,
  second line, port, URL or `KEY=` prefix), at most 64 bytes.
- A regular file owned by root, not writable by group or others (0600 recommended), in real,
  root-owned directories nobody else can write, up to `/`. Symlinks (file or parent), FIFOs,
  directories, empty or oversized files and invalid addresses are refused. Opened with `O_NOFOLLOW`
  and `O_NONBLOCK`, and it must be the file that was checked (`os.SameFile`). The path must be
  absolute and canonical (no `..`, `//` or trailing `/`); it is not cleaned. This trusts root and the
  root-owned directories; it does not defend against a malicious root process.
- Read after the flags and before the key, socket, vault or kernel backend. A missing, unsafe or
  invalid pin refuses the start (`multi-source probe configuration: …`), changes nothing, and never
  falls back to another mode.
- Fixed for the helper's lifetime. Changing it needs trusted provisioning and a restart, which starts
  a new epoch, so every capability for the old process is refused. The start log names policy and pin.
- The mode needs the `--source` worker; an older `egresslab-probe` passes the binary checks but fails
  the first attempt, so an upgrade reinstalls it (`docs/DEV-LINUX-VM.md`). `sudo egresslab-helper
  check-multi-probe-pin PATH` applies the same rules to a staged file and prints the pin, so a
  rotation can be checked first.

`MultiProbePolicy` is read-only: no intent or capability (`INVALID_REQUEST` if given), no lab, window,
worker or nonce. It answers `{policy, ident_ipv4, helper_id, runtime_id, public_key_sha256}`, so the
controller can compare them with what it trusts before signing. It does not wait behind a running
operation (`LAB_BUSY`; shutdown is reported first, as `RUNTIME_UNAVAILABLE`). Without the mode:
`OPERATION_DISABLED`; while shutting down or without a readable policy: `RUNTIME_UNAVAILABLE`; with
uncertain kernel state (including an unconfirmed tunnel removal still tracked): `STATE_UNCERTAIN`.
The client checks every field and refuses the metadata on other operations or failures. Reading it is
not authorization. The fields are not added to `HelperInfo`, which older controllers decode strictly.

`egresslab-helperctl multi-probe-policy` prints it; `probe-egress-multi PROFILE_ID NAMESPACE <
capability.json` runs one signed attempt (200 s client budget). No destination, URL, host, port or TLS
argument; any extra argument is a usage error; the capability comes from stdin and is checked against
the intent before the helper is contacted.

### Controller multi-source integration (Step 29C.4c)

`egresslab-controller-lab -approve probe-egress-multi PROFILE_ID NAMESPACE` signs one multi-source
attempt (V2 only since Step 30B.2; see "Generation-bound controller integration"). Before signing it
requires, like `probe-egress`, a strict, unconfigured profile, a trusted runtime with the pinned
fingerprint, the current epoch, the binding to that runtime and namespace, and a configured tunnel
(`ListLabs`). It reads the policy right before signing and accepts it only for that helper generation:
the expected policy name, a valid pin, and the runtime ID, epoch and fingerprint of both `HelperInfo`
and the trust record (`RUNTIME_UNTRUSTED` otherwise, also for an unknown version or invalid pin).
`egresslab-controller-lab multi-probe-policy` prints the policy read-only.

- The capability travels on stdin only; the launcher gets no destination. A capability already
  expired on the controller's clock is not sent.
- The controller re-checks the evidence independently of helper and agent: the two sources in order
  with their destinations, the ident.me destination equal to the signed pin (not one the response
  chose), one public IPv4, times in order inside at most 80 s, `observed_at` equal to the first
  source, a handshake at most 180 whole seconds old at `finished_at`. It binds the evidence to the
  request: started after the capability was issued and the request sent, finished before the answer
  arrived, `observed_at` at most 90 s and the handshake at most 185 s old at receipt, all with 5 s of
  host/runtime skew.
- Strict JSON refuses unknown fields; a failure document carrying any metadata field, even `null`, is
  a runtime failure, not a coded refusal.
- Nothing is retried; nothing falls back to `PermitProbe`. A lost connection, an internal error or
  refused evidence answers `STATE_UNCERTAIN`: the helper may or may not have consumed the nonce or
  rolled back, so `list-labs` and `recover-scan` come before any new operation (refused evidence can
  leave the tunnel configured and sealed).
- The observation is printed with `network_ready: false` and stored nowhere. Agreement of two
  sources says nothing about the address later, about NAT for other destinations, or about
  uniqueness across sessions.

## Sticky IP

### Generation-scoped sticky IP (Step 30A)

- Every managed tunnel gets a new generation before its first kernel change: `tunnelgen_` and 32 hex
  (128 random bits). A generation is one tunnel lifetime, not a profile, namespace or process: a
  reconnect with the same profile, namespace and config starts a new one. It is an identifier, not a
  secret or an authorization.
- The generation's expected public IPv4 (the pin) starts unset and lives on the tracked tunnel, under
  the namespace manager lock, in memory only: never on disk, from IPC, the controller, a single-source
  observation or an earlier tunnel.
- Only a complete `ProbeConfiguredMulti` sets it, at the very end, once every source answered, every
  window is closed and verified, the tunnel and a recent handshake are verified, strict consensus
  holds and the deadline has not passed, with the lock held throughout. The first such consensus pins
  the address; every later one must match. A live generation's pin cannot be overridden, replaced or
  forgotten.
- Consensus and the pin are separate checks: two sources agreeing on a new address pass consensus and
  fail the pin (`ErrManagedStickyIPChanged`). A violation returns no evidence, faults the tunnel and
  removes it; an unconfirmed removal keeps the faulted generation tracked with its pin, refusing
  further probes. A failed attempt never sets or changes the pin. A confirmed removal clears the
  active tunnel, so the next connect starts a new, unpinned generation.
- The single-source `ProbeConfigured` refuses to run on a multi-source backend (even with a runner set
  by mistake), so its evidence cannot bypass the pin.
- The pin detects a change only when a verification runs; EgressLab cannot make a provider keep an
  address. It is not a lease, a reservation or proof of stability, and says nothing about other
  profiles. The generation, not the pin, is in the signed protocol. A provider changing its address
  was tested with a synthetic runner only.

### Signed tunnel generation binding (Step 30B.1)

A V1 capability names profile, namespace, pin and epoch but not the tunnel: an unused one minted for a
tunnel that was then reconnected would be accepted for the new tunnel within its 30 s, and replay
protection does not help. `PermitMultiProbeV2` also signs the tunnel generation and records trusted
evidence. V1 keeps its meaning and bytes.

- `tunnel_generation` is mandatory for V2 and refused on every other non-egress operation (read-only,
  lifecycle, stage and single-source validators included).
- `MultiProbeTarget{profile_id, namespace}` is read-only: an intent naming the lab, never a capability
  (`INVALID_REQUEST` otherwise). It answers one snapshot: `{profile_id, namespace, tunnel_generation,
  policy: PermitMultiProbeV2, ident_ipv4, helper_id, runtime_id, public_key_sha256}`. It reports
  helper state, not a verified kernel, authorizes and consumes nothing, and does not wait behind a
  running operation. A sealed lab: `INVALID_REQUEST`; a faulted one: `LAB_FAULTED`; a generation the
  backend cannot vouch for or any uncertain state: `STATE_UNCERTAIN`.
- For V2 the helper builds the expected intent from the backend's current generation and the trusted
  pin. Another generation is `AUTHORIZATION_DENIED` before the nonce is consumed; another pin
  `INVALID_REQUEST`. The agent checks the generation again under the namespace manager lock
  (`ProbeConfiguredMultiForGeneration`) and refuses a mismatch before anything starts. The lifecycle
  lock is always taken before the manager lock.
- The evidence names the generation the agent probed (never the one the request named) and the
  capability's nonce (`attempt_nonce`); V1 evidence carries neither. The client checks both against
  its request.

**Trusted evidence record.** A successful V2 attempt records, in helper memory only, the signed
intent, the epoch, the nonce, the agreed address and the oldest observation time. It is never built
from client input and is neither a reservation nor a lease.

- It expires at the earlier of 60 s after the helper accepted the capability and 60 s after the oldest
  observation, on the monotonic clock. A reading earlier than the record, or a wall-clock age of 60 s
  or more (a wall clock far ahead, as after a paused VM), makes it unusable. A wall-clock step alone
  neither ends nor extends it, though it moves the wall-clock age by its size.
- A step during the attempt yields no evidence, like a source without an answer
  (`EVIDENCE_UNAVAILABLE`, lab left configured); an invalid observation, or times outside the attempt
  and the capability's issue by more than the measured step, still fault.
- A V2 attempt's context ends 60 s after acceptance (cleanups keep their own deadlines), since nothing
  recorded later could be used.
- Refusals before the nonce is consumed and reads leave it. An accepted attempt drops it at once, a failed
  one leaves none, and a sticky violation, `Disconnect`, `DeleteLab` of that lab, a failed `VerifyLab`,
  a reconnect and shutdown drop it. Expiry does not touch the pin.

A lifecycle built with `NewGenerationProbeLifecycle` enables V2 only: `PermitMultiProbeV1` and
`PermitProbe` answer `OPERATION_DISABLED`, and `MultiProbePolicy` advertises `PermitMultiProbeV2`. A
plain multi-source lifecycle keeps V1 and refuses V2 and `MultiProbeTarget`.

### Generation-bound controller integration (Step 30B.2)

- The controller discovers `MultiProbeTarget` right before signing every attempt and never reuses it
  (the binding outlives the tunnel, so the generation is not stored). The target must name the
  binding's profile and namespace, the trusted runtime, the current epoch, the pinned fingerprint and
  policy `PermitMultiProbeV2` (`RUNTIME_UNTRUSTED` otherwise).
- It signs `{PermitMultiProbeV2, profile, namespace, probe_ipv4: the advertised pin,
  tunnel_generation}`. The capability travels on stdin; the launcher gets `multi-probe-target
  PROFILE_ID NAMESPACE` and `probe-egress-multi PROFILE_ID NAMESPACE`, and no generation, nonce or
  destination. `egresslab-controller-lab multi-probe-target PROFILE_ID NAMESPACE` prints the target
  read-only (no `-approve`).
- Evidence checks: everything of Step 29C.4c, plus the signed generation and `attempt_nonce`. That is
  a request-response binding, not a signature over the evidence; the helper stays the trusted runtime
  that checks the kernel. The evidence must be younger than 60 s at receipt, by the controller's clock
  against `observed_at`, with no skew allowance; the helper's monotonic deadline stays authoritative.
  V2 fields answering a V1 request (or missing on a V2 one), or a target or evidence on any other
  operation or in a failure document, are refused.
- Production builds `NewGenerationProbeLifecycle`; helperctl sends V2 only and refuses a V1
  capability before contacting the helper. No version negotiation, retry or fallback: an older
  controller and a newer helper (or the reverse) refuse each other, so upgrade helper, helperctl and
  controller together.
- A reconnect between discovery and submission makes the capability name the old generation, and the
  helper refuses it (`AUTHORIZATION_DENIED`) before consuming the nonce; the controller does not
  re-discover and re-sign by itself. A passing controller-side check does not mean the helper's
  evidence record is still usable.

## Egress candidates

The states stay separate; none of them is an `active` flag:

| State | Meaning |
|---|---|
| Observation | an address seen by one probe |
| Verified evidence | a V2 attempt the helper checked (Step 30B.1), for 60 s at most |
| Local candidate | that evidence, consumed once, bound to its tunnel generation (Step 31A) |
| Global reservation | an address held exclusively by the shared authority (Steps 31B, 31C) |
| Prepared lease | a reservation bound by the helper to its tunnel generation (Step 31D.3a); not active |
| Retired generation | a candidate's generation whose removal the helper confirmed (Step 31D.3c), for its epoch only |
| Monitoring health | a prepared generation's address verified again by the helper (Step 32), for 60 s at most; renews no evidence or authorization |
| Traffic window | a kernel-timed gate for the proxy user of the prepared generation (Step 33), 10 s at most, on fresh monitoring health |
| Proxy stream | one signed IPv4 TCP stream through those windows (Step 34); it ends with the prepared lease |
| Active lease | the right to use the address as a whole (not implemented): DNS and the desktop's control |
| Network ready | application traffic allowed |

`EgressCandidateRegistry` and the lease registry of the earlier lab CLIs are not that authority: they
take observations from their caller, keep no epoch or generation, and lock one process only. Two
runtimes, each with its own helper, can see the same exit address.

### Trusted egress candidate reservation (Step 31A)

`ReserveEgressCandidateV1{profile_id, namespace, probe_ipv4, tunnel_generation, evidence_nonce}`
consumes the helper's verified evidence of one `PermitMultiProbeV2` attempt. `probe_ipv4` is that
attempt's pin and `evidence_nonce` its capability nonce; no field names an address, which comes only
from the helper's evidence.

- Only the generation-bound (V2) lifecycle answers it; other modes answer `OPERATION_DISABLED`. A
  helper older than the operation rejects the frame itself (its strict decoder does not know
  `evidence_nonce`); the client reports an invalid response, which the controller transport treats
  as uncertain, and an older helperctl answers `INVALID_REQUEST`. Recognizing older helpers is still
  open.
- Before accepting the capability, under the lifecycle lock, the helper requires a configured tunnel
  (`INVALID_REQUEST` for a sealed lab, `LAB_FAULTED` for a faulted one), fresh evidence
  (`EVIDENCE_UNAVAILABLE`: none, expired or consumed), a request equal to the one intent that
  evidence backs, the V2 policy with the evidence's epoch and pin, the evidence's generation as the
  current one, and a reservation nonce other than the evidence's (`AUTHORIZATION_DENIED` otherwise,
  also for a bad or expired signature). These refusals leave the evidence untouched.
- Accepting consumes the evidence under the same lock: two requests for one attempt, even with
  different nonces, yield at most one candidate (the other gets `LAB_BUSY` or
  `EVIDENCE_UNAVAILABLE`). Nothing restores it. The helper then verifies the tunnel again and checks
  the generation; any failure faults the lab, removes the tunnel and returns no candidate.
- The receipt names profile, namespace, generation, V2 policy, helper identity, evidence and
  reservation nonces, the address, `observed_at` and `expires_at`, with `network_ready: false`; the
  client checks it against its request and refuses it once expired.
- The candidate keeps the evidence's deadline (consumed 20 s after recording, 40 s are left).
  `expires_at` is wall-clock metadata; the helper's monotonic deadline governs, and the verification
  runs under it (a deadline passing during it faults the lab).
- One candidate per tunnel state; a new authorized attempt, `Disconnect`, `DeleteLab`, a reconnect, a
  failed verification or cleanup, and shutdown drop it.
- A candidate is not a global reservation, an active lease or permission to send traffic: two
  helpers can produce candidates for the same address, and the shared authority decides durable
  ownership.

### Shared atomic reservation registry (Step 31B)

The controller's registry (`internal/control/egress_reservation.go`, see `docs/ARCHITECTURE.md`)
admits a candidate only when the helper's receipt agrees with the trusted runtime, the original
signed V2 probe and the signed reservation request. The receipt must come from the trusted runtime
transport, never from user input: checking the controller's own signatures proves this controller
issued the capabilities, not that the helper ran them (the receipt carries no helper signature).

- Under one mutex it holds one public IPv4 for one tunnel owner (profile, runtime, helper epoch,
  namespace, tunnel generation), so no two profiles or runtimes using the same registry hold the same
  address. A profile holds at most one reservation; a reconnect or a move to another runtime does not
  get a second.
- Expiry never releases a hold. A reservation is not a lease: before any activation the helper must
  confirm its candidate and local deadline again.

### Durable reservations and process coordination (Step 31C)

- The authority is an append-only journal in the per-user authority directory, under an exclusive OS
  file lock for every write (`LockFileEx` on Windows, `flock` on Linux and macOS); reads take it
  shared.
- Every reservation reloads and validates the whole journal under the lock before checking
  uniqueness, then appends one checksummed record and flushes it, so two controller processes cannot
  hold the same address and a later process still sees it held. A process exit releases the lock,
  not the ownership.
- Records read back are recovered holds: without the writing process's monotonic clock they keep
  their address but never authorize an activation; expired holds keep their address too.
- An incomplete or invalid journal blocks every reservation and inspection. Nothing truncates it or
  replaces it with an empty one; a missing journal is refused, never created implicitly.
- The helper's candidate and its monotonic deadline stay authoritative for any activation.

### Signed candidate transport (Step 31D.1)

- `egresslab-helperctl reserve-egress-candidate PROFILE_ID NAMESPACE` takes the capability on stdin
  and nothing else (no address, generation, nonce or expiry in argv), and refuses a capability for
  another profile or namespace before contacting the helper.
- The controller sends it once, maps `EVIDENCE_UNAVAILABLE`, and accepts a receipt only when it is
  well formed and names the signed profile, namespace, generation, pin, epoch and both nonces. A lost
  response, a runtime failure or a mismatched receipt is `STATE_UNCERTAIN`: the helper may have
  consumed the evidence.
- Workflow (`docs/ARCHITECTURE.md`): check the journal, discover the generation, sign one
  `PermitMultiProbeV2`, validate the observation, sign one `ReserveEgressCandidateV1` for exactly
  that attempt, validate the receipt against the original probe; the durable registry then
  arbitrates. A failed global reservation restores no evidence and authorizes nothing; freshness and
  generation identity are checked again before any lease preparation.

### Provisioned reservation authority (Step 31D.2)

- The workflow runs only against an explicitly provisioned authority (`-approve init-reservations`),
  whose marker and journal must agree with the controller's current signing key (the journal header
  carries the marker's SHA-256). Configuration overrides such as `EGRESSLAB_DATA_DIR` do not select
  another authority. A second `init-reservations` answers `RESERVATION_AUTHORITY_EXISTS`.
- `-approve reserve-egress PROFILE_ID NAMESPACE` checks the trusted runtime, the binding and the
  configured lab (a profile bound elsewhere, or a sealed lab, is refused before signing), signs and
  submits one `PermitMultiProbeV2` and one `ReserveEgressCandidateV1`, commits the address durably,
  then prepares the lease (Step 31D.3b).
- A hold persists. It is never released on expiry, controller exit or tunnel teardown; only
  `release-egress` or `recover-egress` releases it. The helper's candidate may expire or be dropped
  after the commit, and no CLI receipt authorizes application networking.

### Signed lease preparation (Step 31D.3a)

`PrepareEgressLeaseV1` consumes the local candidate and binds it to a controller-signed durable
reservation.

- The intent binds profile, runtime, namespace, generation, authority ID, reservation ID, the pin
  (`probe_ipv4`), the verified address (`egress_ipv4`), and the evidence and candidate nonces; the
  capability adds the epoch and its own nonce. The helper rebuilds every network field from its
  candidate, so only the authority and reservation IDs come from the controller, which cannot change
  the address.
- The helper does not read or attest the journal: the controller must sign the preparation only after
  its durable uniqueness transaction committed.
- Under the lifecycle lock: the configured tunnel, its current generation and policy, a fresh
  candidate, and a request equal to the intent it backs. These refusals leave the candidate
  (`AUTHORIZATION_DENIED`, `EVIDENCE_UNAVAILABLE`).
- Acceptance consumes the candidate for good; the helper verifies the tunnel again (sealed firewall
  included) and the generation, faulting the lab and removing the tunnel on any failure.
- The prepared lease keeps the original monotonic evidence deadline; preparation adds no time and
  nothing refreshes it (monitoring health is separate).
- One prepared lease occupies the tunnel slot: a second preparation, a new diagnostic probe and a new
  candidate answer `LAB_BUSY`, even after the lease expired, until a disconnect, `DeleteLab`, a failed
  verification, a reconnect or shutdown drops it. Dropping it proves no kernel cleanup and never
  releases durable ownership.
- The receipt carries `network_ready: false`.

### Controller preparation integration (Step 31D.3b)

- `egresslab-helperctl prepare-egress-lease PROFILE_ID NAMESPACE`, capability on stdin; argv names no
  authority, reservation or address.
- `reserve-egress` runs verification, candidate, durable reservation and preparation in one approved
  operation, signing three capabilities. The preparation is signed only for the live hold this
  operation just committed, after confirming its record in the journal; a reservation read back from
  the journal never authorizes one.
- At least 5 s of eligibility must be left when the controller signs and sends, so the helper never
  starts its verification with the deadline about to pass; the deadline is never extended.
- The receipt must match the capability and the durable hold, evidence timestamps and key
  fingerprint included. A lost, rejected or late preparation answers
  `EGRESS_PREPARATION_UNCONFIRMED`: the hold stays, nothing is retried or released, and the helper may
  or may not hold a prepared lease.

### Generation-bound revocation (Step 31D.3c)

Dropping the candidate or prepared lease proves no cleanup (`invalidateEvidenceLocked` runs before
the kernel cleanup, whatever its outcome), so the helper keeps a **retirement record** for every
candidate receipt it returns:

- Created under the lifecycle lock before the receipt, kept apart from candidate and lease freshness:
  the original candidate (profile, namespace, generation, runtime, epoch, key fingerprint, address,
  nonces), the authority and reservation bound by the first accepted preparation or revocation (never
  changed afterwards), the preparation nonce, and whether the generation is retired. No capability or
  key.
- At most 1024 records per epoch; at the limit a new candidate is refused (`LAB_LIMIT`, before its
  evidence is consumed). Nothing is evicted or expired, since an old record may back a durable hold.
  A restart loses them all, and a missing record never implies retirement.
- A record is retired only when the backend's `CleanupStage` succeeded for the slot that tracked its
  generation; the backend clears its tunnel only after the link is confirmed gone and the underlay
  table deleted. A failed cleanup proves nothing and keeps the slot.
- If the backend names another generation than the slot tracks, at any read, the contradiction is
  remembered until the slot is released (a faulted tunnel that later names no generation cannot turn
  it into proof), and no new candidate or preparation is accepted on that generation. The cleanup
  still runs but proves nothing: the lab is faulted and the answer is `STATE_UNCERTAIN`, also for
  `DeleteLab` (a second `DeleteLab` removes the namespace).
- A connect is refused while the slot still tracks a candidate-bearing generation.

`RevokeEgressLeaseV1` carries the same fields as `PrepareEgressLeaseV1` under its own operation, so
no preparation capability can revoke.

- The helper rebuilds every network field from the record and needs no fresh evidence: an expired or
  never-prepared candidate, or one whose preparation failed or lost its response, can be revoked.
- Unless the record is already retired, the slot must track exactly that generation, in a configured
  or faulted lab; an unreadable generation on a configured tunnel, or a backend naming another one, is
  `STATE_UNCERTAIN` before the capability is consumed. Then the capability is consumed and the tunnel
  disconnected (`Disconnect`'s cleanup, ignoring `blockCreation`, which only stops new resources).
- The receipt follows the confirmed retirement alone: a sealed lab that fails its check after the
  cleanup, or runs out of time there, is faulted but still gets its receipt; the cause is logged off
  the lifecycle lock and the response path.
- An already retired record is confirmed without touching the slot, so a late revocation of
  generation A never disconnects a newer generation B.
- The receipt (`revoked_lease`) names the signed intent, the epoch, the key fingerprint and the
  revocation nonce, with `generation_retired: true` and no deadline. A replayed capability is refused;
  a fresh one confirms the same retirement without another cleanup, which recovers a lost receipt.
- A revocation answering `STATE_UNCERTAIN` says to keep the helper running: a restart loses the
  records, while the same epoch can still confirm the retirement with a new signed revocation once
  `list-labs` and `recover-scan` show the cause.
- helperctl: `revoke-egress-lease PROFILE_ID NAMESPACE`, capability on stdin only. There is no
  unsigned revocation by reservation ID; `disconnect` is an emergency cleanup that releases nothing
  durable.
- The receipt proves the retirement of one managed generation within the backend's cleanup contract,
  not that the runtime carries no other traffic.

### Durable release admission (Step 31D.3d.1)

The authority appends a release of one hold (`docs/ARCHITECTURE.md`, "Durable release journal") only
with a retirement receipt for exactly that hold:

- It must answer a `RevokeEgressLeaseV1` capability this controller signed (checked against the
  pinned public key) and submitted while valid; name the hold's authority, reservation, profile,
  namespace, runtime, generation, address and nonces; and come from the hold's own epoch, trusted
  runtime and controller key. Its chronology is checked against the hold and the controller's clock.
- The intent is rebuilt from the hold, so a recovered or long-expired hold can be released;
  revocation needs no fresh evidence, and the cleanup may outlast the capability's 30 s.
- The controller's signatures authorize its requests, not the helper's receipt, so only a response
  from the trusted runtime transport supplies retirement evidence, never an imported receipt.
- A timeout, an expired or missing prepared lease or a lost receipt never authorizes a release. A
  hold of an earlier epoch is released only by the reboot-bound recovery.
- The journal keeps every reservation ID and owner after release.

### Controller revocation transport (Step 31D.3d.2)

- `egresslab-controller-lab -approve release-egress RESERVATION_ID` takes only the ID; profile,
  namespace, runtime, epoch, generation, address and nonces come from the durable hold, so the wrong
  tunnel cannot be named.
- The controller requires the provider's runtime to be the hold's trusted runtime, and `HelperInfo`
  to report the hold's own epoch and key; only then does it sign one `RevokeEgressLeaseV1` (helperctl
  `revoke-egress-lease PROFILE_ID NAMESPACE`, stdin). Another epoch cannot attest the original
  generation's retirement and is refused before signing; after a guest reboot, `recover-egress`
  handles that hold.
- No fresh evidence, profile, binding or lab is needed: the helper kept its retirement record.
- The receipt must match the reservation, authority, generation, epoch, runtime and revocation nonce
  sent; it is checked before opening the journal and again under its lock. A lost, uncertain or
  mismatched receipt keeps the hold (`EGRESS_REVOCATION_UNCONFIRMED`, advising to keep the helper
  running, plus the helper's own advice when it sent one); a newly approved `release-egress` signs a
  fresh capability and the helper confirms the recorded retirement without another cleanup.
- After a confirmed retirement, a busy journal or a hold released by another process meanwhile keeps
  the hold (`EGRESS_RELEASE_UNCONFIRMED`); a failed write is `STATE_UNCERTAIN` (inspect
  `list-reservations`). A release written but not reported is `STATE_UNCERTAIN` too, also when the
  reader closed stdout (the CLI ignores `SIGPIPE`, so the write fails instead of killing the
  process), and is never rolled back.
- Nothing is retried, forced or replaced by an unsigned `disconnect`.

### Persistent helper epoch witnesses (Step 31E.3a)

A crashed helper's new epoch cannot attest the old generation's retirement, and a namespace,
WireGuard interface or socket can outlive the process. The recovery uses a real reboot of the Linux
guest as the boundary that ends the old generation, which needs a trusted record of each epoch's
boot.

| Identity | Changes when |
|---|---|
| Runtime ID | the Linux installation changes |
| Helper epoch | the helper process restarts |
| Boot ID | the kernel reboots (`/proc/sys/kernel/random/boot_id`) |
| Tunnel generation | the managed tunnel reconnects |

- A helper with `-enable-multi-probe` registers its epoch before creating the IPC listener, while
  holding the vault lock. Each witness binds the epoch to the runtime ID, the boot ID and the
  controller key fingerprint. The boot ID comes only from the kernel.
- The ledger `helper-epochs.json` lives in the root-owned `0700` vault directory under the vault lock,
  not under the volatile `/run`. It must be root-owned, regular, `0600`, one link; it is read only in
  its canonical encoding with a SHA-256 over the entries, so unknown or duplicate fields, duplicate
  epochs, invalid IDs, truncation, another version, an oversized file or a value changed into another
  well-formed one are refused. The checksum detects corruption, not root.
- Updates keep every entry and replace the file atomically (private temp file written and synced,
  renamed, directory synced). An epoch is never registered twice; an entry never changes.
- At most 4096 epochs, none evicted (an old epoch may own a durable hold); at the limit a
  multi-probe helper refuses to start, so capacity and a recovery-only start must be handled before
  long-term use.
- A corrupt or unsafe ledger, or any write failure, refuses the start (no socket). A missing ledger is
  created for the new epoch, which proves nothing about earlier ones; an epoch without a witness can
  never use the recovery.
- An unsafe socket directory or a leftover `helper.sock` refuses the start before the epoch is
  recorded, so refused starts do not use up the ledger. A start failing later, while creating the
  socket, keeps its witness, which authorizes nothing.
- A witness is not a retirement receipt. Recovery assumes a trusted guest, never cloned, rolled back
  to a snapshot or restored onto an old kernel; it is not hardware-backed attestation.

### Reboot-bound reservation recovery (Step 31E.3)

`egresslab-controller-lab -approve recover-egress RESERVATION_ID` releases an orphaned reservation
only after the trusted runtime confirms a kernel reboot. It is a separate, explicitly approved
command, never a fallback when `release-egress` fails:

| Command | Requires |
|---|---|
| `release-egress` | the hold's original helper epoch, with its retirement record |
| `recover-egress` | a later epoch of the same runtime and key, witnesses of both epochs, and a guest reboot in between |

- The controller rebuilds the hold's revocation intent and signs it as `RecoverRetiredGenerationV1`
  with `original_helper_id` (the hold's epoch); the capability's `helper_id` names the recovering
  epoch. It refuses before signing while the runtime still reports the original epoch.
- The helper verifies and consumes the capability, then reads its ledger and boot ID: both epochs
  must have witnesses with the same runtime ID and key fingerprint, the current epoch must be the
  latest witness and run on the current boot, and the two boot IDs must differ. It touches no network
  resource. The receipt is a `RevokedLeaseInfo` naming the recovery intent and both boot IDs, via the
  same helperctl command; the signed operation tells the two apart.
- The release transaction validates it: a revocation only from the original epoch, a recovery only
  from another, naming exactly that hold and epoch with two distinct boot IDs; then lock, reload,
  compare the exact hold, append and sync one release record. Journal replay applies the same check.
- Same-boot restarts, missing witnesses, wrong identities, a corrupt ledger and uncertain persistence
  fail closed with the hold kept (`EGRESS_REVOCATION_UNCONFIRMED`; check `list-reservations`). Nothing
  is retried. A timeout or an empty recovery scan releases nothing.
- Older journals stay readable. A controller built before this step reports a journal holding a
  recovery release as `RESERVATION_JOURNAL_CORRUPT` (refuses everything, changes nothing): upgrade
  every controller that shares the authority before the first recovery. There is no downgrade
  afterwards.
- VM cloning, snapshot rollback and untrusted root administration are outside the guarantee. Holds
  made before Step 31E.3a, whose helper is gone, stay unreleasable.

### Continuous egress monitoring (Step 32)

A provider can change the public address while the tunnel stays up, so a helper with
`-enable-multi-probe` runs a monitor that re-verifies each prepared lease's exact generation:

| Setting | Value |
|---|---|
| Interval | 20 s, earlier when health would expire within one probe budget, or while streams need a window (see "Monitor traffic overlay") |
| Probe budget | 30 s, never past the current health deadline |
| Tick | 1 s (a due check only; no probe) |
| Policy | the mandatory V2 policy, unanimous |

- The monitor mints no capability and creates no evidence, candidate or authorization. It reuses the
  generation-bound probe and the signed attempt's observation checks (`validMultiProbeObservation`),
  and checks the generation before and after the probe.
- A success renews only the generation's monitoring health, at most 60 s after its oldest source
  observation. Evidence and the prepared receipt keep their own deadline and are never renewed.
- A changed address, disagreeing sources, a probe failure, a changed generation or policy, or expired
  health faults the lab, drops its local authorization and cleans up the tunnel. A confirmed cleanup
  retires the generation, so `release-egress` then releases the hold; a failed cleanup or a
  contradicted generation retires nothing. The durable hold always stays; nothing reserves a new
  address.
- **A source without an answer**, with the tunnel verified unchanged, renews nothing and faults
  nothing:
  - the health keeps its expiry, and the check runs again 2 s later;
  - no traffic window opens until a check succeeds, so new streams wait;
  - established streams flow through the monitor's overlay during checks, until 14 s before expiry;
  - if no check succeeds before the health expires (at most 60 s after the last observation), the
    tunnel faults, also when a check without an answer itself ends past it;
  - the worker gives a source 4 s to accept the TCP connection (TLS and response keep 10 s), so a
    check whose source does not connect takes about 5 s and about six fit into the health.
  A path that answers nothing is cut when health expires rather than at the first failed check,
  though nothing new crosses it meanwhile; an address change is still caught by the first source that
  answers. This is a bounded re-check, not a retry: nothing renews without two agreeing sources.
- **A wall-clock step** during the check is handled the same way, whether the worker or the helper
  (around the probe, up to the renewal) sees it. An invalid observation, times outside the check by
  more than the measured step, or a changed address or generation still fault. Between checks, health
  is timed on the monotonic clock and bounded by its wall-clock age, so a wall clock 60 s or more ahead
  still ends it.
- **Paths that still fail on a backward step:** a WireGuard handshake from before the step can read
  as in the future, which faults the tunnel; a receipt can read as from the client's future, which the
  client refuses; and while the clock reads earlier than the latest second `helperauth` has seen,
  signed operations are refused (they resume once it catches up).
- **Locks.** A busy lifecycle skips the check and renews nothing; health that expired meanwhile
  faults at the next check. With one slot, exclusive lifecycle operations (disconnect included)
  answer `LAB_BUSY` while any monitor probe runs (a few seconds per check), and a release waits up to
  5 s, then answers `LAB_BUSY`; a manual command is not retried, so the operator approves it again
  (an automatic recovery asks again for up to 45 s).
  Teardown has no priority over a running probe. With several slots, topology operations wait for
  the checks instead, and another profile's check may enter beside a waiting one (see "Lifecycle state
  and locks").
  - Health lasts at most 60 s from a check's start; the next check is due 20 s after the last ended,
    leaving about 37 s after a check is due, less its own probe.
  - Other profiles' running streams pause for a topology operation's whole wait and run, since no
    window opens. A release cancels its own streams on each try and gives up after 5 s with
    `LAB_BUSY`, so its streams are gone and its hold stays.
  - Open item: back-to-back topology operations give the checks no guaranteed turn (recorded in
    `NEXT_MILESTONES.md`).
- Log lines go through a bounded queue: a stalled sink drops lines rather than stop the monitor or the
  helper's shutdown, which stops the monitor before closing labs and vault.
- A failed worker names a fixed reason in the helper's error (the `HTTPS_` reasons above,
  `WORKER_PRIVILEGE_CHECK_FAILED`, `WORKER_STATUS_UNAVAILABLE`, `WORKER_INVALID_REQUEST`,
  `WORKER_EXECUTION_FAILED`); raw stderr is never logged. A check without a usable answer logs its
  reason, e.g. `source ident_me: probe source unavailable; tunnel unchanged
  (HTTPS_SOURCE_UNAVAILABLE)`.
- Polling cannot detect a change instantly, and a preparation close to its evidence deadline leaves
  the first check little time, so it may fault.

## Proxy

### Kernel-timed traffic gate (Step 33)

A hung or crashed helper cannot be trusted to close network access, so the expiry lives in the
kernel. The gate reuses the probe window's design with its own set:

| Object | Content |
|---|---|
| `egresslab_app4` | a one-element `ifname` set holding `"wg0"`, `timeout 10s`, expired by the kernel |
| output permit | `meta nfproto ipv4 oifname @egresslab_app4 meta skuid UID meta l4proto tcp ct mark set MARK accept` |
| input permit | `meta nfproto ipv4 iifname @egresslab_app4 meta l4proto tcp ct state established ct mark MARK accept` |

- Both permits match through the set, so neither direction survives the element: no unconditional
  "established" accept exists, and an open connection stops passing data both ways when the element
  expires. The sealed IPv6 and DNS drops (53, 853) still come first; UDP, other UIDs and root stay
  closed by the drop policies.
- The output permit marks the connections it admits (`MARK` is `0x65676c01`; no other lab rule sets a
  mark), and only replies of marked connections come back. A flow admitted earlier, such as a probe's
  connection still in conntrack, gets nothing through an open gate.
- The UID is the dedicated proxy user (`egresslab-proxy`), from trusted local provisioning, never from
  an application or an IPC request.
- One verifier (`verifyTimedWindowPolicy`) checks any timed window: exactly its set and two permits,
  each last in its chain, and the sealed policy for everything else. The gate's permits are compared
  with the canonical form nft 1.0.9 printed (`testdata/nft-lab-traffic-*.json`); another rendering is
  refused.
- `withTrafficGateLocked` opens the gate only while the health it rests on outlasts the whole kernel
  timeout plus a 2 s close budget (otherwise it refuses before writing anything), verifies the active
  gate on a readback, runs the worker with a deadline 1 s before the element can expire, and always
  closes with its own context: only the verified objects are deleted, and the sealed policy is
  required afterwards. An unconfirmed close drifts the namespace. The gate is never recorded in a
  session baseline, so a `Reconcile` cannot bring it back after a crash.
- `ManagedTunnelBackend.WithTrafficWindow` requires the exact namespace, generation and sticky address
  of a configured, unfaulted tunnel, and a verified tunnel and idle namespace before and after the
  window (probe and traffic windows never overlap). `LabLifecycle.WithPreparedTrafficWindow` adds the
  exact prepared reservation and fresh monitoring health, gives way to a due monitor check
  (`LAB_BUSY`), never runs past the monitor's renewal deadline (30 s before health expires), and needs
  more than 14 s of that left. A refusal before anything opened is `LAB_BUSY` and leaves the tunnel;
  any other failed window faults the tunnel, and the durable hold stays.
- Windows chain through the routine check interval. (Bounded to one routine check, a window could
  start only in the first ~6 s of a ~23 s cycle, and a server-push TCP stream stalled for good.)
- Only proxy streams open the gate; no IPC operation exposes the primitive.

### SOCKS5 proxy runtime (Step 34)

`egresslab-controller-lab -approve serve-socks RESERVATION_ID PORT` listens on `127.0.0.1:PORT` only,
with a random username and password shown once at start, and carries SOCKS5 CONNECT for IPv4
destinations and domain names (see "Isolated DNS for domain names"). IPv6, BIND and UDP ASSOCIATE are
refused, as are the probe sources (Cloudflare, the ident.me pin), DNS ports, private and reserved
addresses. It runs in the foreground and changes no global readiness.

- **Authorization per CONNECT.** The controller re-reads the trust record, asks for `HelperInfo` and
  signs one `OpenProxyStreamV1` for the hold's own epoch: the hold's preparation intent plus
  `destination_ipv4` and `destination_port`. The durable hold only proves ownership: the helper also
  requires its prepared lease for that reservation and fresh monitoring health, so a recovered hold
  never opens a stream.
- **Socket handoff.** `egresslab-proxy-dial` runs inside the lab through `setpriv` as the proxy user
  (no groups, capabilities or new privileges), connects, passes the socket to the helper over an
  inherited Unix socket (`SCM_RIGHTS`) and exits. The socket keeps the namespace's routes and firewall
  and its creator's UID, so the gate's `meta skuid` matches, and no process stays in the namespace,
  which the monitor's probe requires. The helper never dials by itself.
  - A failed dial is a SOCKS error with a coded reason in the helper log; it never faults the tunnel.
    Any failed dial is answered `RUNTIME_UNAVAILABLE`; `DESTINATION_UNREACHABLE` in the log covers
    every connect failure but a refusal, timeouts included.
  - A dial whose window, request or plane ended while it ran is refused with `LAB_BUSY` (it says
    nothing about the destination), and so is a socket returned after the dial deadline (closed). A
    dial that failed only by its own deadline is still the destination's `RUNTIME_UNAVAILABLE`.
  - The limit that can fire on a connect is the worker's own 3 s, not the helper's 4 s cap (which also
    covers the worker's start). Linux 6.5 and later (`tcp_syn_linear_timeouts=4`) resends a lost SYN
    1 s, 2 s and 3 s after the first, so 3 s allow two retries (older kernels: one).
- **Dial trace** (Step 46D.6C, `-trace-proxy-dial`, with `-enable-proxy` only; no launcher or
  service passes it). After each stream request's answer the helper logs one `proxy dial trace:` line
  with its stages in milliseconds. It changes no timeout, capacity, code or decision.
  - Stamps are `CLOCK_MONOTONIC`, the clock helper and worker share; the wall clock (which steps in
    WSL) is never used.
  - Spans: `admit`, `window_wait`, `authorize`, `verify`, `spawn`, `exec`, `init`, `connect`,
    `handoff`, `exit`, and `dial`, `ack`, `total` around them. Fields: `connect_result` (`ok`,
    `refused`, `timeout`, `unreachable` or `other`, never the error text), `budget` (the dial
    deadline, capped at 4 s), `window_left`, `inflight` (dial workers running when this one started,
    itself included), `dest_port` (set only once the capability was checked for it, else `0`), `seq`
    (a gap is a line the detached log dropped), the profile (only after the request's shape was
    checked) and `worker_lines` (`ok`, `missing`, `partial`, `dropped`, or `-` when no worker ran).
    No address is logged.
  - Only with the trace does the worker get `EGRESSLAB_DIAL_TRACE=1` and write `dialtrace start` and
    `dialtrace connect` lines to stderr ahead of any fixed failure line. The helper takes only
    well-formed lines in that order, keeps stamps only inside its own spawn-to-exit span, and maps the
    rest of stderr as before, so a malformed trace line maps to no known failure, never to another.
  - `scripts/soak/dial-trace-summary.py` summarizes the lines (`--destination-port` filters one port;
    `seq` gaps are still counted over every line). Measured on WSL2: the worker's start stayed under
    about 0.1 s at 32 streams; the time went to the window wait (up to 11 s) and lost SYNs.
- **Traffic windows.** The prepared reservation's streams share one keeper. It chains windows (6 s
  each, 250 ms apart) while any stream or request remains, giving way to a due monitor check. A
  request's capability is consumed on arrival; inside an open window the keeper binds each queued
  request to the prepared lease, refusing it if its capability has expired since or while the clock
  reads earlier than the latest time the verifier has seen, and dials only while at least 6 s of the
  window are left (later requests wait for the next window). Every dial ends 2 s before the window's
  deadline, so the worker's cleanup never runs the window past it; a late dial may hold the window
  past 6 s, never past its deadline. A stream's own failure never fails the window; the last stream
  to end ends the windows.
- **Stream limits.** At most 32 streams per helper, admitted and waiting together; a 33rd is refused
  with `LAB_BUSY` before its capability is consumed. A client that half-closes keeps its download as
  long as the destination sends (the controller ends it after 60 s of silence). While a download runs,
  a client whose connection to the helper is gone (hang-up) ends its stream even if the destination
  neither sends nor reads. A stream lives at most 24 hours and ends with the prepared lease:
  monitoring faults, disconnects, releases and new tunnels close every stream before anything else.
- **Stream capacity.** One capacity manager counts the 32 slots (total and per profile) under one
  mutex. A slot lives as long as its handler, so a recovered profile's old streams count as its own
  until they close (every release, fault and disconnect closes them first). Shares: with one tunnel
  slot the profile has all 32; with more, each profile keeps a reserved share (8 with two slots, 4 with
  four, 2 with eight) and the rest (16) is a shared burst pool, so one profile reaches at most its
  share plus 16 (24, 20 or 18) and never takes another's reserved share. A request's shape is checked
  first; it must pass every signature and replay check (`Check`, consuming nothing) before it is
  charged to a slot, and the consumption checks again.
- **Connection pools.** A connection holds a slot from accept until it is closed, and each slot is
  given back only after the close: first one of 40 pending slots, while its peer is checked and its
  request read, then a general or reserved slot. At most 80 connections are handled at once.
  - A stream, once proven signed, takes one of 32 general slots. A control request (release,
    revocation, recovery, any other operation) takes one of 8 reserved slots, and a general one only
    when those are full. Streams never take the reserve; connections not yet read never hold it.
  - A request that was read but finds no slot is answered `LAB_BUSY` with nothing done or consumed,
    as is every other refusal written before a slot is held. Only a full pending pool, or a reclaimed
    connection, closes a connection without an answer.
- **Stalled handshakes.** The accept loop checks the peer UID first; another UID is closed and never
  holds a pending slot. When all 40 are taken, a new connection from the allowed UID may reclaim the
  slot of the oldest one still reading its request after 500 ms:
  - that connection is closed with no answer and its request is never handled, even one read in full
    (eviction and the end of the read are decided under one mutex);
  - a connection younger than 500 ms, or whose request is read, is never reclaimed;
  - a slot is never released by force: the accept loop waits up to 100 ms for the handler to give it
    back, else the new connection is closed unanswered;
  - limits stay 40, 32 and 8; at most one more socket waits in the accept loop.
  - This protects against stuck clients, not against a process of the allowed UID, which can hold the
    pool by reconnecting within 500 ms or reclaim another client's slow handshake. Guaranteeing a
    release its place then needs a separate trust boundary or IPC endpoint.
- **Server shutdown.** However the accept loop ends (cancellation or listener failure), `ServeWith`
  cancels the context of every connection before waiting for them; planes and streams derive from it.
  The error is returned once they are closed and their slots given back; the caller's context is left
  alone.
  - A connection whose request is not read yet (an idle peer, a partial frame) is closed at once,
    unanswered, instead of holding its pending slot until the 5 s read deadline.
  - Once read, an admitted control request answers: a state-changing operation not yet started is
    refused as `RUNTIME_UNAVAILABLE` ("helper is shutting down") with nothing done; one already running
    finishes on a context the shutdown does not cancel. A recovery scan or policy read gets the
    cancelled context.
- **Logs.** Each stream logs one line when it ends, with duration and bytes each way, e.g. `proxy
  stream ended after 323s: download: connection reset (up 812 B, down 6524103 B)`.
  - The reason is the first cause only: an upload or download error by kind (`connection reset`,
    `broken pipe`, `timed out`, `unreachable`, `failed`), `client gone`, `lifetime reached`, `streams
    closed` (by a release, fault or monitor finding, each logging its own line), or `closed by both
    sides`.
  - Which socket failed is not named (a splice reports both through one), and no address or
    destination appears.
  - A fault the keeper's traffic window finds is logged as `Traffic window fault: …`.
- **Preemption.** The keeper holds the lifecycle lock through its windows almost continuously.
  - A new stream joins the running keeper without the lock; with no keeper it waits up to 5 s for the
    lock (a monitor check), and a first request that finds another first request's keeper joins it.
  - A release whose capability already checks out (verified, not consumed) cancels the keeper and every
    stream and waits up to 5 s for the lock; meanwhile new requests are refused with `LAB_BUSY` at once
    and a plane started just before is cancelled again, so no new stream takes the lock first. An
    unauthorized request never interrupts streams.
  - Windows open on the helper's own context, so cancelling streams never fails a window or faults the
    tunnel, and nothing is admitted or dialed once they are cancelled. Every caller that closes the
    streams returns only after all their sockets are closed.
  - A request still waiting when a window fails gets that failure's code (`LAB_FAULTED`,
    `STATE_UNCERTAIN`), not an authorization refusal; if the tunnel's cleanup still runs when its wait
    ends, `STATE_UNCERTAIN`.
  - Verify, disconnect and delete answer `LAB_BUSY` while streams run: stop the listener or release
    first. `ListLabs` still answers, during a monitor check too.
- **Transport.** The controller runs `egresslab-helperctl proxy-stream` through the runtime launcher.
  The capability travels in a frame on stdin, the helper's acknowledgement comes back as a frame, then
  both directions are framed (data, FIN, and END from the guest), because neither a killed launcher nor
  a closed stdout crosses `limactl shell`. EOF on stdin closes the stream; a destination FIN does not
  end the upload; a pending request whose client left never dials.
  - Each stream is one launcher session for its life. On Lima, `limactl shell` shares one SSH
    connection and the guest's `sshd` allows 10 sessions on it (`MaxSessions`); beyond that `ssh` opens
    its own connections, and a burst can be refused (`MaxStartups`: 8 of 40 at once failed). Raise
    `MaxSessions` in the guest for more streams (`docs/DEV-LINUX-VM.md`).
- **Client handling.** Up to 32 clients at once; up to 32 more wait up to 10 s for a slot; the rest are
  refused. After the destination finished, an idle client is closed after 30 s. After the client
  finished (close or half-close), a destination silent for 60 s is closed, which frees its helper
  slot. A destination that keeps sending is never cut; nothing applies while both sides are open.
- **Refusals.** A refused request (SOCKS5 or HTTP CONNECT) is answered, then its connection gets a FIN;
  what the client still sends is read and dropped until it closes, for at most 1 s and 64 KiB, and only
  then is the socket closed. (Closing with unread input sent a reset, and on Windows the client lost
  the unread refusal.) An empty domain is refused once its port has been read; a request cut short
  before its port gets no answer, like any truncated request. A client sending more than 64 KiB or
  past 1 s can still get a reset. The drain keeps the client's slot, far less than the 60 s handshake
  timeout allows; stopping the endpoint ends it at once.

Limits: a short pause remains around each monitor check (see "Monitor traffic overlay"); native Linux
has not run the proxy plane. Application networking as a whole stays disabled.

### Endpoint-to-runtime integration (Step 35)

`egresslab-controller-lab -approve serve-endpoint ENDPOINT_ID` serves an endpoint stored by the
desktop or the HTTP API (`state.json`): `socks5` or `http-connect`, on `127.0.0.1` with a port of at
least 1024. It takes no runtime flag.

- It resolves the endpoint's profile, the profile's binding (runtime, namespace, epoch), that
  runtime's trust record and the profile's durable hold, requires them to agree and the runtime's
  helper to be the epoch that prepared the hold, then serves exactly that reservation and generation.
- For every CONNECT, after the helper call, minting looks the pinned hold up once under the journal's
  shared lock: a released hold, or a later hold for the profile on the same helper, is not found
  (`reservation is not held`). Then endpoint, binding and trust record are re-read, and the capability
  is sent only if they still agree (`endpoint binding changed` otherwise: another epoch, namespace,
  runtime or key). Both are refused until a new approved start.
- The HTTP API only stores endpoint definitions; its start still answers 409. On Windows the
  per-CONNECT reads and the API's saves do not collide: readers share delete access, and saves rename
  with POSIX semantics, retrying transient refusals.
- Several streams per runtime share one keeper; `serve-socks` and `serve-endpoint` serve up to 32
  clients at once, each CONNECT with its own capability.

**Credentials.** `serve-endpoint` keeps an endpoint's username and password across starts;
`serve-socks` draws new ones at every start.

- **Derived, never stored.** The controller key signs `egresslab/endpoint-credentials/v1\0`, the
  endpoint ID, `\0` and a random rotation nonce. The username is the first 8 bytes and the password the
  next 16 bytes of the SHA-256 of that (deterministic) Ed25519 signature.
- **On disk** only the nonce, in `endpoint-credentials/ENDPOINT_ID` next to `state.json`, read and
  written under `endpoint-credentials.lock`, only for an endpoint still stored. On Linux and macOS
  every new nonce is synced with its folder, and that folder with the data folder; Windows has no
  folder sync. A sync failing after the replace is reported: the new credentials are in force, but a
  crash could undo them. The nonce is worthless without the key, so at rest the credentials are as
  protected as the key (DPAPI, Keychain or the owner-only file).
- **Printed** by the listener's start line and both commands. The pair stays valid across restarts, so
  a captured start line (the soak's `endpoint-out.json`, a supervisor's log) is as sensitive as the
  password until a rotation and a restart of every listener that started with it.
- **Never a capability.** Capabilities are signed under `egresslab/helper-capability/v1\0`, which the
  helper prepends before verifying, so this signature can never pass as one. It never leaves the
  process.
- **Commands.** `endpoint-credentials ENDPOINT_ID` prints them with protocol and address;
  `rotate-endpoint-credentials ENDPOINT_ID` replaces the nonce. Both are local (no runtime, authority
  or `-approve`). A listener reads the credentials once its port is bound and keeps them until
  restarted.
- **Failures.** A new nonce is written only after its credentials are derived, so a refused signature
  (a locked Keychain) changes nothing. A nonce that is not 32 hex digits is refused until rotated. A
  missing nonce is chosen anew, which changes the credentials, as does an edit that leaves 32 hex
  digits. Deleting the endpoint removes its nonce, best effort; a leftover nonce yields nothing, and an
  endpoint ID is never reused.

**HTTP CONNECT.** An `http-connect` endpoint answers HTTP/1.x `CONNECT host:port` with Basic proxy
authentication (exactly one `Proxy-Authorization`, both parts compared in constant time; otherwise 407
with a `Basic realm="EgressLab"` challenge). The destination then takes the SOCKS5 path: the same port
refusals (0, 53, 853, before resolution), the isolated resolver for a name, the same per-CONNECT
authorization and relay with its half-close bounds. Bytes sent behind the request, before the answer,
reach the destination first.

- **The head** is read strictly, not by net/http's lenient reader: lines end in CRLF or LF, the method
  and field names are tokens, a field name is directly followed by its colon; a folded line, a bare CR
  or a control character in a value (DEL included) is refused. HTTP/1.1 needs exactly one valid `Host`
  (a name or bracketed IPv6, optional decimal port), HTTP/1.0 at most one; it need not repeat the
  authority. A malformed request gets 400 before credentials are checked, then come 407 and 405.
  `Transfer-Encoding` and a `Content-Length` other than 0 are refused whatever the version (HTTP/1.0
  readers ignore `Transfer-Encoding`, and content would be relayed as tunnel data).
- **The authority** is `host:port` with a canonical decimal port; the host is an IPv4 address or a name
  of letters, digits, dots and hyphens.
- Refused, each closing the connection: any other method, so nothing is forwarded in absolute form
  (405, `Allow: CONNECT`); a head over 16 KiB, a version other than 1.0 or 1.1, framing fields, or a
  malformed authority (a bracketed IPv4 or padded port among them) (400); a bracketed IPv6 address or
  a refused port (403). After the request: 403 when the destination policy or resolver refuses, 502
  when resolution or the stream fails.
- The guard compares the stored protocol too, so an endpoint edited to another protocol stops new
  streams. An automatic recovery stops instead of serving a route stored with another protocol or
  port, checked before the new lab and again once the new route is read; a change caught only then
  leaves the new hold, which `release-egress` releases. Error lines name neither host nor credentials.

### Monitor traffic overlay (Step 35)

While the monitor checks a generation whose proxy streams run, each probe window also carries a
traffic overlay in the same nft transaction: the gate's set (`egresslab_app4`, element `wg0`, 10 s
kernel timeout) and input permit, and an output permit that keeps only connections the gate already
marked:

```text
add rule inet egresslab_lab output meta nfproto ipv4 oifname @egresslab_app4 meta skuid UID meta l4proto tcp ct state established ct mark 0x65676c01 accept
```

- **No new connection.** The overlay marks nothing, so no new connection leaves while the monitor
  probes, whatever its UID.
- **Order and readback.** Sealed rules, then the overlay's permits, then the probe's, each window's
  permits last in their chains. The readback takes out the probe window, then the overlay, and
  requires the sealed policy for the rest. Any other set or rule, order or duplicate is refused.
- **Eligibility**, checked again before each source's window: the plane belongs to the monitored
  reservation and profile; it has running streams and its UID comes from the helper's configuration;
  the health the streams were admitted on is fresh and leaves 2 s to open the overlay plus the 10 s
  kernel timeout and the 2 s close budget.
- **Expiry and close.** The overlay element expires on its own after 10 s, which can pause streams
  before a long probe ends; it is never renewed within the window. After the probe, an expired overlay
  element is accepted, an expired probe element is not. Both windows close together, by handle, in one
  transaction; an unconfirmed close drifts the namespace.
- **Check timing.** While streams run, or a request waits for its window or a dial is in flight
  (`needsTrafficWindow`), the check is due as soon as no window may open any more (14 s before the
  renewal deadline), so checks come about every 17 s instead of 24 s. (A gate closed for about 7 s
  before each check turned, through TCP retransmission backoff, into 8 to 18 s stalls.) An idle or closing plane keeps
  the routine schedule; the overlay still needs an established stream. A check that itself ended past
  that point keeps the routine schedule, so slow checks never run back to back; after it, no window
  opens until the next check and new streams wait. No check starts while an authorized release waits
  for the lock; a release arriving during a check waits up to 5 s.
- **A changed address.** A source reporting an address other than the pin ends the attempt at once,
  without asking the second source: the tunnel faults, every stream closes, the durable hold stays.
- Short pauses remain: between the last window and the overlay, between the two sources' windows,
  and when a probe outlives the overlay element (measured: longest request on a kept-alive connection
  2.8 s on WSL2, under 2 s on Lima; see `docs/DEV-LINUX-VM.md`).

### Isolated DNS for domain names (Step 35)

`serve-socks` and `serve-endpoint` accept domain names (SOCKS5 address type 3); nothing asks the
host's resolver. A name that is a dotted IPv4 address is dialed as that address, as address type 1
is; an IPv6 address sent as a name is refused as address type 4 is.

- **Transport.** Each name is resolved by DNS over HTTPS through the signed proxy stream transport:
  one `OpenProxyStreamV1` to `8.8.8.8:443` per query, with the same trust, reservation, binding and
  capability checks, to Google Public DNS's JSON API (`https://dns.google/resolve`, `type=A`,
  `edns_client_subnet=0.0.0.0/0`).
- **TLS.** SNI and certificate name `dns.google`, verified only against built-in roots (GTS Root R1,
  R3 and R4, from Ubuntu's ca-certificates 20260816; dns.google chains to R4 through WE2). The platform
  verifier is never used, since on Windows and macOS it may fetch certificates over the host's own
  network. Any other CA fails closed.
- **Refused.**
  - Names: `.local`, `.localhost`, `.internal`, `.home.arpa`, `.onion`, `.invalid`, `.test`, labels
    outside `a-z0-9-`, and an all-digit last label (an address with a leading zero or a trailing dot).
  - Responses: a redirect, any status but 200, a body over 64 KiB, a DNS status other than 0, a
    truncated answer, a question that does not match.
  - Aliases: more than eight CNAMEs, a loop, or a name with an alias that also has a second CNAME or
    any address record (either family, well formed or not).
  - Only a public IPv4 answer counts, by the controller's own test. Answers the mint would refuse (the
    probe sources) are skipped so a later allowed one is taken. No fallback.
- **Cache.** Per route (a recovery's new route starts empty; `serve-socks` keeps one per run).
  - An answer is kept for the shortest TTL on its way (CNAMEs included), counted from its arrival, at
    most 5 minutes and 1024 names; a full cache drops expired names first. Time is monotonic.
  - Only public IPv4 addresses are kept. Never kept: any failure, an answer without a TTL or without
    such an address. An answer expiring during the stream's exit wait serves the lookups that asked for
    it but is not kept; an expired answer is never served. An answer whose public addresses the policy
    all refuses is kept, and refused again at each lookup.
  - The destination policy applies to kept addresses at every lookup.
  - Concurrent lookups of a name share one query. Lookups run on the listener's context, so a client
    that leaves does not end a shared query; if a query's own context ends, a waiting lookup asks again.
  - When the helper itself answered that it could not reach the address a lookup gave (its refusal
    with `RUNTIME_UNAVAILABLE`), the answer is dropped, so a dead address is not kept for the whole
    TTL; `LAB_BUSY`, other refusals and a runtime failure before an answer keep it. helperctl answers
    for an unreachable helper with the same `RUNTIME_UNAVAILABLE` frame, so a helper that went away also
    drops the answers its failing clients used; telling them apart would need a helperctl frame change.
    A dropped answer costs one query, as does a late failure that drops a newer answer holding the
    same address.
- **The CONNECT.** The resolved address is dialed like any IPv4 destination; the destination policy
  and the signed capability still decide. Ports 53 and 853 are refused before resolution.
- **The query's stream.** A cached name opens none. A query's stream is closed before the CONNECT.
  After an answer, and only while the listener runs, the resolver waits up to 3 s for the runtime
  process to exit (a client leaving does not shorten it). The helper releases the slot on its own,
  without acknowledging it, so with 31 other streams running a domain CONNECT may get `LAB_BUSY`. An
  answer whose addresses the policy all refuses still waits for the exit before refusing.
- **Privacy.** Google sees the queried names, from the VPN's address, without the client subnet.

## Verification status

- **Lima** (Linux 6.8, nft 1.0.9, real tunnel): IPv6 switches with drift faults; DNS ports blocked
  from inside a lab; the probe window in scratch namespaces (only the open destination on 443 passed,
  everything blocked after 30 s, the close left the seal); the probe worker's privilege drop
  (`NoNewPrivs: 1`, empty capability sets) and refusals; invalid helper flag combinations refused
  before the socket exists; hostname endpoint pinning; multi-source V1 and V2 with the sticky pin and a
  new generation per reconnect; the reservation lifecycle (Step 31D.3e), a real two-runtime collision
  refused with `EGRESS_IP_COLLISION` (Step 31E.1), crash and reboot recovery (Step 31E.3); the proxy
  plane on two runtimes.
- **WSL2** (Ubuntu 22.04, Linux 6.6, nft 1.0.2, iproute2 5.15, Windows controller with DPAPI):
  seals, connects and verifies with IPv6 and network readbacks; the tunnel lifecycle with a synthetic
  config (busy refusals, replay, stale stage, failed verify, `SIGTERM` with a tunnel up left
  nothing); signed single-source and V2 multi-source probes; the authority in `%APPDATA%\EgressLab`;
  the proxy plane, overlay and isolated DNS. Negative cases of the window, IPv6 drift and DNS
  blocking ran on Lima only; V1 did not run here.
- **Native Linux:** the native runtime is tested end to end (see "Controller and runtimes"); the
  multi-source probe and the proxy plane have not run there.
- **Fakes or unit tests only:** a failed connect, failed cleanup and crash of the tunnel lifecycle;
  the kernel check's incompatible path; the stale-generation refusal; a provider changing its address;
  four and eight tunnel slots.
- Details of every run are in `docs/DEV-LINUX-VM.md`.
