# Transport extensions and obfuscation: design and Batch K plan

Status: K.A recorded, K.B implemented, K.C run, K.D implemented, K.E, K.F, K.G and K.H started, K.I started (2026-12-11). The order is J, K, then L (desktop application), M (refactoring) and N (release).
- K.A decisions are proposed by the owner and checked against the source at `4468bfc` and the upstream pages cited.
- K.B adds the network agent's internal `transport` package (see "Transport core (K.B)"). Its first caller is K.E's admission gate.
- K.D adds the process supervisor, identity, executable and environment checks and the lifecycle coordinator to that package (see "Runtime lifecycle and security (K.D)"). Nothing calls them yet.
- K.E adds the per-hop route plan and gates both direct connect paths with it (see "Multi-hop transport integration (K.E)"). Every relay plan is refused.
- K.F adds a managed health check and a route's resource demand (see "Monitoring, recovery and capacity (K.F)"). Nothing calls them yet.
- K.G adds the controller's per-hop transport plan and a regression that every direct signer refuses another transport (see "Controller, configuration, IPC and vault (K.G)"). The plan is unwired and nothing is stored.
- K.H shows each hop's transport in the desktop app; only `direct` can be chosen (see "Desktop transport integration (K.H)"). No request, field or decoder key changes.
- K.I runs the direct regression and fixes the token leak to the controller's children (see "Final acceptance (K.I)"). Batch K is not complete: the app still runs direct WireGuard only.
- K.C adds a pinned wstunnel manifest, a checksum verifier and the adapter's metadata, and tested the upstream binary on loopback (see "Obfuscation candidate (K.C)"). 11.1.0 does not meet the conditions (see "Disposition at 11.1.0"). The fork's `11.1.0-egresslab.1` is published and pinned since 2026-12-11, with its arm64 runtime run still open; the adapter stays disabled until K.D.
- wstunnel is the first candidate, under conditions (see "wstunnel decision"). The pin and checksums name the fork release `11.1.0-egresslab.1` (upstream 11.1.0 until 2026-12-11). Its binary ran only in a disposable guest, on loopback (K.C), and no benchmark exists. ProtonVPN compatibility is unconfirmed.
- No transport reaches a real runtime before the direct engine's open J1, J2, J4 and J5 acceptance passes. None of that acceptance counts as passed in the meantime.
- Status words as in `docs/ROUTE-TOPOLOGY.md`. The multi-hop backend is not rewritten.

## Scope

- A transport changes how one hop's WireGuard packets reach its server, for networks where plain WireGuard UDP is blocked or degraded. It never changes the topology, the lab, the proxy plane or what a client sees.
- WireGuard stays the encryption and authentication; a transport only carries its packets.
- Obfuscation is a transport adapter managed by the helper, not a separate VPN engine. It does not change the egress IP, add a hop, replace WireGuard's encryption, make traffic undetectable or work with every server. Traffic classification and network compatibility are measured only on networks the owner controls.
- Out of scope: custom cryptography or protocols, automatic transport switching or downgrade, transports for application traffic, three or more hops.

## Topology and transport

- A route is its topology (`single_hop`, `double_hop`) plus one transport per hop. Today `RouteDefinition.transport` is one route-level string, `direct` only (`docs/ARCHITECTURE.md`, "Data model").
- Changing a hop's transport is a new route generation, never an in-place switch.
- An unsupported transport is stored and refused before any helper call, as `double_hop` was before its backend.

## Requirements and threat model (K.A.02)

Fixed requirements: WireGuard encryption kept; single hop and double-hop entry; no direct fallback; no automatic transport switch; generation-bound ownership; verified cleanup; reservation authority unchanged; no kernel WireGuard change (preferred); no slowdown of `direct`; Linux amd64 and arm64.

The J4 invariants hold for every transport:
1. No direct fallback: when the transport dies, the hop's WireGuard packets have no path. The underlay lets the hop's mark reach only the transport, and the transport's own packets reach only its server.
2. No automatic downgrade; a runtime that cannot build the configured transport refuses it.
3. No process in a lab or hop namespace (`docs/ROUTE-TOPOLOGY.md`, "Transport (later)").
4. A transport process belongs to the helper, which starts, identifies (PID and start time), verifies and stops it. Its ownership is bound to the route generation.
5. Settings come from the vault. Secrets never reach logs, IPC replies or the controller's state.
6. The endpoint policy gets a reviewed exception for the transport's local address, and for nothing else.
7. Readiness, health, cleanup and ownership are proven by inventory: the process, its sockets, the underlay rules and a handshake through it.
8. A transport never releases a reservation. Unique egress IP, the kill switch, the multi-source probe and reservations are unchanged: the exit hop's public IPv4 is still verified through the whole route.

| Problem group | Meaning |
|---|---|
| Compatibility | The hop works where UDP is blocked, throttled or limited to some ports |
| Obfuscation | An existing implementation changes how the traffic looks |
| Security | Relay server authentication, secrets, isolation, fail-closed |

Threats: the local network observes and blocks; the relay server sees WireGuard ciphertext, the client's address and timing, and can drop; an unverified TLS peer can do the same; other processes in the VM namespace can reach the relay's local port; the external binary is a supply-chain input. Obfuscation replaces no EgressLab security mechanism.

## Extension points (K.A.01)

Paths under `services/`. All proposed locations exist.

| Concern | Location | Today |
|---|---|---|
| Route config | `controller/internal/control/route.go` (`RouteDefinition`, `validate`, `SingleHop`); `route_signer.go` (`DirectDoubleHop`) | One `transport` string, `direct` only. The decoder refuses unknown keys; the app's `apps/desktop/src/lib/api/schemas/profile.ts` mirrors it |
| Single hop | `agent/managed_tunnel_backend.go` `ConnectStage`; body in `managed_tunnel_connect.go` | See the connect contract below |
| Double hop | `agent/managed_route_connect.go` `ConnectRouteStage`; removal in `managed_route_cleanup.go` | See the connect contract below |
| IPC caller | `helperipc/tunnel_lifecycle.go` `connectTunnelLocked` | Consumes the capability, then connects. Any failure but an untouched one leaves the lab faulted until `DeleteLab` |
| Authorization | `helperauth/capability.go` `Intent`; controller `control/*_signer.go` | Fields appended, omitted when empty. A stage is bound by its config's SHA-256 |
| Underlay | `agent/netns_vpn_underlay.go` | The tunnel's mark may reach one IPv4 endpoint and UDP port, else drop. The mark comes from the link name; `markTrackedLocked` knows tunnel marks only |
| Endpoint policy | `agent/managed_tunnel_endpoint.go`; `managed_route_exit.go` `exitEndpoint` | Loopback refused. Exit: public IPv4, port not 53 or 853 |
| MTU, peer | `agent/managed_tunnel_mtu.go`; `managed_tunnel_peer.go` `verifyPeerLocked` | MTU derived from the route to the endpoint. Peer endpoint pinned, no roaming |
| Vault | `agent/wg_config_{import,inventory,store,vault}.go` | WireGuard configs only, lent under the vault's read lock |
| Monitoring | `helperipc/egress_monitor*.go`, `route_monitor.go`; `agent/managed_route_monitor.go` | Health per generation |
| Recovery | `controller/internal/labops/route_rebuild.go`, `route_recovery.go` | Whole-route rebuild under a new generation |
| Processes | `agent/netns_markers.go` (`processStartTime`); `agent/managed_probe_runner_linux.go` (`verifyProbeBinary`, `setpriv`); `procstatus` | Short-lived workers only. `procstatus` checks a process's privileges from its status text |
| Traffic gate | `agent/managed_traffic_gate.go` | Pins by `meta skuid`: a precedent for a relay identity |
| Interface | `helperipc/info.go` | Levels 3 to 6 in use; 7 is the next free level |

Connect contract. `ConnectStage` and `ConnectRouteStage`:
- borrow the vault stage, or both route stages, under the vault's read lock;
- inside it, take `lockTopology(ctx)` (the write lock; new namespace guards are held off; the wait ends with `ctx`);
- run `preflightLocked` (recovery scan, every tracked object verified), check `ctx`, then connect.

Cleanup contract: a tunnel or route is tracked before its first kernel change. A failure rolls back under a fresh 40 s context, each object proven gone by a fresh inventory. An unproven removal returns `ErrManagedTunnelUncertain` and leaves it tracked and faulted for `CleanupStage`. A transport plugs into this path and its contract: tracked with its hop before it starts, removed by the same rollback. No parallel lifecycle. Where it starts relative to the topology lock is open: that lock holds off every lab while a relay would dial out.

Code a local relay collides with, to be settled in K.B to K.E:
- `validateManagedEndpoint` refuses loopback; WireGuard's endpoint would be the relay's local address (invariant 6).
- MTU derives from the route to WireGuard's endpoint, which would be `lo`. It must come from the relay server's path minus the transport's overhead.
- `draftRouteLocked` refuses an entry and exit on one server by comparing endpoints; with a relay it must compare the real servers.
- `verifyPeerLocked` would pin the local address; the real server is pinned in the relay's settings.
- The relay's own packets need their own pin. wstunnel's `--socket-so-mark` needs root or capabilities; a dedicated UID matched by `meta skuid` needs none. K.D's identity check requires every capability set empty, which rules the mark out: the pin is the dedicated UID, built in K.E.
- The relay server's address is resolved once and pinned like an endpoint. TLS verification against a pinned address needs SNI handling (`--tls-sni-override`); unverified, K.C.
- The relay's local UDP port accepts any sender in the VM namespace; it must admit only the tunnel's mark.
- "Transport" already names controller IPC interfaces (`LeasePreparationTransport`, `RouteReservationTransport`) and the app's `api/transport/`. The new package lives in the network agent.

Unchanged: reservation journal V2, unique egress IP, WireGuard cryptography, the proxy plane, SOCKS5, HTTP CONNECT, retirement verification.

## Candidates (K.A.03)

Criteria: compatibility with WireGuard and its servers; maintained open source with a known protocol, license, dependencies and vulnerability history; WireGuard datagrams carried intact; failure leaves no direct path; state the helper can read without entering a namespace.

| Candidate | License | Fit | Verdict |
|---|---|---|---|
| wstunnel (Rust) | BSD-3-Clause | UDP over WebSocket or HTTP/2 with TLS. Static binary, userspace, a subprocess. Needs a wstunnel server as relay | First candidate, conditional |
| udp2raw | MIT | Raw sockets: root or `CAP_NET_RAW`; adds iptables rules for stability; its own cipher (default AES-128-CBC, MD5) | Not chosen: widens the privilege review |
| AmneziaWG | Kernel module GPLv2; `amneziawg-go` MIT | WireGuard fork. Both ends need matching parameters; WireGuard-compatible only with masking off | Not chosen: replaces kernel WireGuard and reopens kernel, WSL, Lima and retirement acceptance |
| Shadowsocks | Not evaluated | UDP relay needs its own evaluation | Not evaluated |
| Proton Stealth, WireGuard TCP | Not checked | Listed per Proton app; no third-party config documented | Not usable: not enough evidence |
| Custom transport | — | — | Excluded |

Upstream claims, checked 2026-12-11 (pages read, nothing downloaded):

| Claim | Verdict | Source |
|---|---|---|
| wstunnel is BSD-3-Clause, Rust | Confirmed | [LICENSE](https://github.com/erebe/wstunnel/blob/main/LICENSE), [README](https://github.com/erebe/wstunnel) |
| UDP forwarding, e.g. `-L 'udp://51820:localhost:51820?timeout_sec=0'` to a `wss://` server | Confirmed | [README](https://github.com/erebe/wstunnel) |
| Client certificate verification off by default (`--tls-verify-certificate`) | Confirmed | [README](https://github.com/erebe/wstunnel) |
| Embedded certificate self-signed, so the same in every copy, fingerprintable | Confirmed: embedded and self-signed; the sameness follows from embedding | [README](https://github.com/erebe/wstunnel) |
| UDP idle timeout: default 30 s, `timeout_sec`, 0 disables | Confirmed | [README](https://github.com/erebe/wstunnel) |
| Linux amd64 and arm64 binaries | Confirmed: v11.1.0 lists both, with `checksums.txt` and an attestation | [Releases](https://github.com/erebe/wstunnel/releases) |
| Security policy | Confirmed: latest release only, report by email, no audit, partly template text | [SECURITY.md](https://github.com/erebe/wstunnel/blob/main/SECURITY.md) |
| udp2raw is MIT, needs raw sockets | Confirmed: root or `CAP_NET_RAW` | [udp2raw](https://github.com/wangyu-/udp2raw) |
| AmneziaWG kernel module GPLv2, needs kernel compatibility | Confirmed: kernel headers or DKMS | [kernel module](https://github.com/amnezia-vpn/amneziawg-linux-kernel-module) |
| AmneziaWG needs a kernel module | Corrected: a userspace `amneziawg-go` (MIT) exists; it still replaces WireGuard | [amneziawg-go](https://github.com/amnezia-vpn/amneziawg-go), [docs](https://docs.amnezia.org/documentation/amnezia-wg) |
| Proton apps have Stealth and WireGuard TCP | Confirmed: Stealth on Linux only with the beta Proton Protocols; WireGuard TCP not on Linux | [Proton protocols](https://protonvpn.com/support/how-to-change-vpn-protocols) |
| Proton's config docs confirm standard WireGuard only | Confirmed: the page cites the open-source spec and is silent on Stealth and TCP | [Proton configs](https://protonvpn.com/support/wireguard-configurations) |
| Shadowsocks UDP fit | Unverified | — |

## wstunnel decision

- Adapter ID `wstunnel`, WebSocket over TLS, for controlled test environments first.
- An external executable: no embedded Rust source, no FFI or CGO, no Rust runtime in the controller. The Go core and kernel WireGuard are unchanged.
- Runs in the VM runtime (placement A). Its server is an authorized compatible relay. The default transport stays `direct`.

Conditions before acceptance:

| Condition | Why |
|---|---|
| Certificate verification always on | Upstream default is off |
| Never the embedded certificate; the relay's own, pinned or CA-verified | The embedded one is shared and fingerprintable |
| Only relays named in the signed settings | No arbitrary relay |
| The relay server restricted to the pinned WireGuard endpoint (`--restrict-to`) | The relay forwards nowhere else |
| `timeout_sec` set explicitly and tested against keepalive | The 30 s default closes idle UDP |
| Supervised, bounded lifecycle; stop proven by inventory | Invariants 4 and 7 |
| A pinned release, its checksum and attestation verified, the binary checked like `verifyProbeBinary` | Supply chain |
| A dependency audit of the pinned release | A security policy is not an independent audit |
| A refused tunnel stops or backs off in the candidate itself; a supervisor bound does not count. One attempt per datagram from a refused peer meets it, since the sender then sets the rate (owner, 2026-12-11) | K.C: 11.1.0 retries without backoff, not fixed on upstream `main` |
| No path-prefix secret; mTLS (`--tls-certificate`, server `--tls-client-ca-certs`) evaluated further in its place | K.C: the relay logs the path prefix; mTLS passed and refused as expected |
| An environment built from nothing: `SSL_CERT_FILE` holds only the relay's CA, `SSL_CERT_DIR` unset; `SSLKEYLOGFILE` and `HTTP_PROXY` never inherited | K.C: they set trust, key logging and the proxy |

UDP carried over TCP suffers head-of-line blocking under loss; its cost is measured in K.I.

## Architecture

Layout in `services/network-agent/internal/transport/`, as implemented in K.B: `config.go`, `adapter.go`, `direct.go`, `registry.go`, `instance.go` and their tests; K.C adds `wstunnel/` (metadata and validation only); K.D adds `lifecycle.go`, `environment.go`, `process.go` and, for Linux, `child_linux.go`, `command_linux.go`, `executable_linux.go` and `process_linux.go`; K.E adds `route.go`; K.F adds `health.go` and `resources.go`. Each adapter's lifecycle arrives with the batch that builds it. It sits beside the existing `helperauth/`, `helperipc/` and `procstatus/`. `transport` owns the transport lifecycle; `agent` keeps topology, kernel resources and the route generation.

Responsibilities: the controller holds the desired route config; helper IPC the signed authorization; the network agent the actual route lifecycle; the registry adapter discovery; an adapter backend operations; the supervisor the process lifecycle; the route monitor combined health; the reservation authority the unique egress IP.

- An adapter never changes a reservation or publishes a proxy route.
- A transport is retired only after verified cleanup; otherwise it is faulted or quarantined with its route.
- A transport has its own state but no generation apart from its WireGuard hop's.
- Ready = transport verified, WireGuard verified, ownership verified and egress verified. The existing reservation and lease admission still gate application traffic after that.
- Config separates the transport kind (`direct`, `relay`) from the adapter (`direct`, `wstunnel`). Obfuscation is an adapter property, never a protocol name in persisted state.
- The schema is proposed in K.G (state version 3) but not written. It locks when the reader, the writer, the installer and the desktop decoder ship together. K.B builds internal types only, with no early state migration.

An adapter follows its hop's lifecycle:

| Step | Contract |
|---|---|
| Validate | Settings checked; an unsupported transport refused |
| Prepare | Local address picked; config written from the vault |
| Start | Run supervised, its resources named by the route generation |
| Verify | Process identity, a listening socket it owns, the underlay pinned to it, a WireGuard handshake through it |
| Health | Read with the hop; a failure faults the route like a hop fault |
| Stop | Process, sockets and rules proven gone by fresh inventories; otherwise the route stays quarantined |
| Inspect | Inventory for recovery and orphans, read without entering a namespace |

`direct` is the default adapter. It keeps today's behaviour and starts no subprocess. Wire, vault and profile format changes go through the helper's own review.

## Transport core (K.B)

Implemented on 2026-12-11 on `27888ad`, in the network agent only, with unit tests. No call site uses it before K.E.

| Step | Implemented |
|---|---|
| K.B.01 Model | `Kind` (`direct`, `relay`), `AdapterID` (`direct`, `wstunnel`), `HopRole` (`single`, `entry`, `exit`; the last two are the stage roles' constants) |
| K.B.02 Contract | `Adapter`: descriptor, capabilities, validation. `ManagedInstance`: `Prepare`, `Start`, `Verify`, `Health`, `Stop`, `Inspect`, for an adapter with resources of its own |
| K.B.03 `direct` | Implements `Adapter` only: no subprocess, goroutine, socket, firewall rule or health check of its own. WireGuard checks stay in `ManagedTunnelBackend` |
| K.B.04 Ownership | `Owner`: profile, the route's lab namespace (never a hop namespace), the route generation from `newManagedTunnelGeneration`, the hop role. A `Binding` matches only that owner |
| K.B.05 Registry | Compiled in and immutable; no executable path or plugin comes from configuration. It holds `direct` only |
| K.B.06 Tests | `internal/transport/transport_test.go` |

| Configuration | Result |
|---|---|
| `direct` + `direct` | Supported, every role |
| `relay` + `wstunnel` | `ErrUnsupportedAdapter`: its adapter exists since K.C but is not registered |
| `relay` + an unknown adapter | `ErrUnsupportedAdapter` |
| `direct` + `wstunnel`, `relay` + `direct`, `relay` without an adapter, an unknown kind, the zero config | `ErrInvalidConfig` |
| An unknown or empty role | `ErrUnsupportedRole` |

- No fallback: a refused transport returns no adapter, and nothing turns into `direct`. The zero `Config` is invalid, not `direct`. K.G adds the controller-side mapping (`RouteDefinition.TransportPlan()`), which turns a legacy direct route into a direct hop explicitly; it is unwired.
- `Config` holds the kind and the adapter only. It carries no secret and is not a stored format.
- A `Binding` is metadata to compare, not proof of kernel ownership. Namespace identity, process ownership, the signed authorization and retirement evidence stay with the engine. A new generation needs a new binding.
- An `Observation` covers the adapter's own resources. It proves neither WireGuard's nor the route's retirement.
- No method of either interface reserves an address, releases a hold or publishes a route.
- Unchanged: `RouteDefinition`, profile state V1/V2, vault V1/V2, helper interfaces 3 to 6, the capability golden vectors, journal V2, `go.mod` and `go.sum`. K.G reserves interface 7 for managed transport and does not advertise it.
- Checked on macOS with Go 1.26.11:
  - `gofmt`; `go vet` for six targets; the package's tests, also with `-race` 50 times;
  - both modules' `go test` and the network agent's `-race`;
  - nine mutations of the package's checks, each failing a test.

## Obfuscation candidate (K.C)

Run on 2026-12-11 on `cc0b4b1`. The binary ran only in a disposable Lima guest, which was deleted afterwards, on a matching checksum; the attestation was verified later that day. Evidence and harness (`tools/kc_harness.py`, `tools/kc_storm.py`): `~/egresslab-kc-20261211` on the owner's Mac. wstunnel stays disabled. Whether the candidate is accepted is the owner's decision; four findings below stand against it as it is.

| Step | Status |
|---|---|
| K.C.01 Pin and verify | Pinned in `third_party/wstunnel/release.json`; both archives checksummed. `cargo audit` ran on the lockfile, and its matches were placed in the release build's dependency graph. The release and both archives' attestations verified |
| K.C.02 Configuration | `transport/wstunnel.Adapter`: metadata and validation, not registered |
| K.C.03 Client and server compatibility | 15 of 15 cases as expected, on loopback |
| K.C.04 Readiness contract | Recorded below |
| K.C.05 MTU and resources | Loopback baseline measured; WireGuard MTU not (K.E). MTU, tunnel slots and stream limits unchanged |
| K.C.06 Acceptance | Not met at 11.1.0; see "Disposition at 11.1.0". The fork's `11.1.0-egresslab.1` is pinned, its arm64 runtime run open |

**The pin (K.C.01)**
- wstunnel 11.1.0, published 2026-10-19:
  - its signed tag (`v11.1.0`, GitHub-verified) points to `d1bc22c48a26f29d87d2c8de1d09a018e602b7fa`;
  - BSD-3-Clause;
  - Linux amd64 and arm64.
- Both SHA-256 values equal GitHub's asset digests and the release's `checksums.txt`.
- `scripts/verify-transport-artifact.py MANIFEST ARCHIVE PLATFORM` accepted both downloads on the Mac and the arm64 one again in the guest, and refused one under the other's platform. It:
  - opens without following links;
  - requires a regular file within a size cap;
  - checks the manifest's exact shape and the archive's name and digest;
  - since the K.D follow-up, also the digest of the executable inside the archive;
  - never extracts to disk.

  It is a check for a download the owner holds, not an installer.
- The arm64 archive holds `LICENSE`, `README.md` and `wstunnel`: a static aarch64 ELF that reports `wstunnel-cli 11.1.0`. Its SHA-256 is `a2e4e02bf63a7608ae82625b1a0a16dc00d562e0a0326c26f22b26e84a857459`.
- Attestation: one per archive, a GitHub release attestation (in-toto `release/v0.2`) naming the repository, the tag and the archive's digest.
  - It is signed by GitHub's own release signer (`https://dotcom.releases.github.com`), not a workflow. It is therefore not build provenance and says nothing of the commit that built the binary.
  - Verified with `gh` 2.106.1 once the owner had logged in:
    - `gh release verify v11.1.0` resolved the tag to its object `8aa88f41e753…` and verified the release;
    - `gh release verify-asset` computed both archives' digests and confirmed each is in the release.
  - `gh attestation verify --bundle` cannot check this kind, because it expects a workflow identity.
- Dependencies: `cargo audit` 0.23.0 ran on the pinned `Cargo.lock` (474 crates), with the RustSec database at `b6bd079` (2026-12-10). The OSV lookup agrees.
  - Matched: 10 vulnerabilities, 6 unmaintained crates, 1 unsound and 5 yanked versions.
  - `cargo tree` placed each one in the release build's dependency graph (`--features jemalloc`, both musl targets), with the same result on arm64 and amd64.
    - This shows the crate is compiled in, not that its vulnerable code is reached.
    - The binary carries no dependency data (no `cargo auditable` section), so this audits the lockfile.
    - In the build:
      - vulnerabilities: `rustls-webpki` RUSTSEC-2026-0382 (distrusted intermediates; fixed in 0.103.16), `tokio` RUSTSEC-2026-0384, `url` RUSTSEC-2026-0592, `serde_json` RUSTSEC-2026-0649, -0650 and -0659;
      - unmaintained: `rustls-pemfile`, `unsafe-libyaml`;
      - yanked: `serde`, `serde_core`, `serde_derive`, `pin-project-lite`, `tokio`;
    - not in the build: `rsa` (Marvin), `crypto-bigint`, `curve25519-dalek`, `webpki-root-certs`, `rustix`, and the other four unmaintained crates.
  - Each fixed version exists, and is newer than the pin.
  - The lockfile still names the workspace crates 11.0.0 while their manifests say 11.1.0, and the release builds without `--locked`. Resolving afterwards changed only those two entries.

**Results on Lima (K.C.03)**

The disposable guest had Ubuntu 24.04, `6.8.0-147-generic` aarch64, 4 KiB pages, 2 vCPUs, no host mount and no port forwarding; nothing was listening on the Mac. Everything ran on loopback, as the guest's normal user, in an environment built from nothing. The CAs, certificates and secrets were made in the guest for the run. Each case differs from the control by one setting. Every client ran with `timeout_sec=0`. A refusal means no echo within 8 s, with a passing control before and after.

| Case | Expected | Result | What showed it |
|---|---|---|---|
| Control (trusted CA in `SSL_CERT_FILE`, path secret, allowed destination), first and last | Pass | Pass, echo in 0.06 s | — |
| Certificate from another CA | Refused | Refused | Server: `UnknownCA`; client: nothing |
| The same without `--tls-verify-certificate` | Pass (the default) | Pass | — |
| Expired certificate | Refused | Refused | Server: `CertificateExpired`; client: nothing |
| Certificate for another name | Refused | Refused | Server: `BadCertificate`; client: nothing |
| No `SSL_CERT_FILE` (the CA only in that file) | Refused | Refused | Server: `UnknownCA`; client: nothing |
| No path secret; a wrong one | Refused | Refused | Both: about 3,800 rejected upgrades a second |
| Destination outside `--restrict-to`, with a live echo there | Refused | Refused, 0 datagrams at the echo | Both, as above |
| mTLS: a client certificate from the allowed CA | Pass | Pass | — |
| mTLS: no certificate; one from another CA | Refused | Refused | Server: no certificate / `UnknownIssuer`; client: about 3,000 failures a second |
| Relay port closed | Refused in time | Refused | Client: INFO reconnects at 0.4, 0.8, 1.6 and 3.2 s; no warning in 12 s |
| Relay accepts TCP and never answers | Refused in time | Refused | Client: `Timed out after 10s doing the TLS handshake` |

**Findings**
1. **Retry storm.** When the upgrade is refused (secret, destination or mTLS), the client reconnects without backoff. This was seen with `timeout_sec=0`; the default was not tried.
   - One datagram kept it going for the whole 30 s measured, at 3,000 to 3,900 attempts a second.
   - That cost about 54% of a CPU on the client and 42% on the relay.
   - Each side wrote about 86 MB of log, roughly 10 GB an hour.
   - A failed TCP connect does back off.
2. **The relay logs the client's secret.** Every accepted tunnel logs `Tunnel accepted due to matched restriction: Allow path prefix <secret>` at INFO, so with path-prefix authentication the relay's log holds the credential. mTLS logs no secret.
3. **The client is silent when it rejects the server's certificate.** Each such refusal showed only as a tunnel that never opened, as #562 reports, and a closed relay port left only INFO lines. Refusals by the relay (mTLS, secret, destination) and a silent relay were logged. So neither readiness nor a fault can rest on the client's log.
4. **The environment controls trust and secrets.**
   - The client trusts the system store through `rustls-native-certs` 0.8.5. Its source loads only `SSL_CERT_FILE` and `SSL_CERT_DIR` when either is set, instead of the store; the run showed the file suffices, not that public roots then fail. The client has no flag to pin a CA or a certificate.
   - Both sides honour `SSLKEYLOGFILE`: with it set, each wrote every TLS secret, application traffic included (90 and 107 lines).
   - With `HTTP_PROXY` and the path secret also read from the environment, the supervisor must build it from nothing. Secrets passed that way stayed off both command lines.
5. On SIGTERM both exit within 8 ms (status: the signal) and their ports are free; no handler runs.

**Measurements (K.C.05), loopback baseline, not a network path**
- Start: the relay listened 5 to 20 ms after exec, the client 0 to 5 ms. The first echo, after the TLS and WebSocket handshakes, took 59 to 84 ms.
- Integrity:
  - 20 datagrams each of 1, 64, 512, 1,024, 1,280, 1,400, 1,472, 1,500, 2,048, 4,096, 8,192, 16,384, 32,768, 65,000 and 65,507 bytes came back intact;
  - so did 2,000 random sizes of 1 to 1,500 bytes, none lost.
  - The relay adds no datagram limit below UDP's own.
- Latency: through the tunnel p50, p95 and p99 were 0.033, 0.043 and 0.059 ms; direct to the same echo 0.009, 0.011 and 0.020 ms.
- Idle, one process each:
  - client: 6.9 MiB RSS, 3 threads, 11 descriptors;
  - relay: 8.8 MiB, 5 threads, 14 descriptors.
- After one tunnel: 9.2 and 10.6 MiB.
- An unpaced burst of 5,000 datagrams of 1,400 bytes in 11 ms:
  - 426 came back; where the rest were lost was not established;
  - peak RSS was 11.0 and 12.4 MiB; whether a queue builds under sustained load was not established;
  - descriptors went from 12 to 29 and from 16 to 50, and stayed there 3 s later (`timeout_sec=0`).
- Not measured: WireGuard's effective MTU and handshake through the relay, keepalive against `timeout_sec`, throughput, a real path, the amd64 binary, 64 KiB pages.

**Upstream facts for K.D and K.E** (README, source and issues at the pin)
- The client checks the server's certificate only with `--tls-verify-certificate`; EgressLab always sets it, with the relay's CA alone in `SSL_CERT_FILE`.
- #562 (the silent client) is confirmed above. Its fix, #565, was merged on 2026-11-24, after 11.1.0.
- #568 is open: the 11.1.0 arm64 binary aborts before parsing arguments on 64 KiB-page kernels, because its jemalloc was built for 4 KiB pages. Check the page size before starting.
- The server authorizes with:
  - `--restrict-to` (destinations);
  - `--restrict-http-upgrade-path-prefix` or `--restrict-config`;
  - mTLS (`--tls-client-ca-certs`).
- A UDP tunnel closes after 30 s idle unless `timeout_sec` is set.

**Disposition at 11.1.0**

11.1.0 does not meet the conditions under "wstunnel decision". The owner set the priorities on 2026-12-11 (K.D guide):
- P1: the six vulnerabilities in the build, the retry storm, the path-prefix credential in the relay's log;
- P2: the client silent on some certificate failures, the environment controlling trust and TLS key logging;
- compatibility: the arm64 binary on 64 KiB-page kernels (#568).

11.1.0 is not accepted for production. No vulnerability is waived and no supervisor masks the retry storm: the candidate is updated or patched and accepted again before the adapter is enabled. Four of the five items are in upstream's binary, so no change here removes them. The fifth, the environment, is a supervisor requirement.

| Item | Upstream `main` at `5824834` (2026-12-09, unreleased) | EgressLab |
|---|---|---|
| 6 vulnerabilities in the build (K.C.01) | Fixed. `cargo audit` on its `Cargo.lock` with the same database finds no vulnerability and 3 unmaintained crates (`proc-macro-error2`, `astral-tokio-tar`, `chrono`). Yanked versions were not checked (offline) | Re-pin at the next release or an accepted fork candidate, then rerun K.C.01 and the matrix |
| Silent client (finding 3) | Fixed by `503aae4` (#565) | As above. Readiness never rests on the client's log |
| Secret in the relay's log (finding 2) | Not fixed: `restrictions/mod.rs` still names the restriction `Allow path prefix {path_prefix}`, and `server.rs`, identical, logs that name at INFO | No path-prefix secret; mTLS evaluated further in its place |
| Environment (finding 4) | Unchanged | K.D: `environment.go` builds the environment from nothing |
| Retry storm (finding 1) | Not fixed: `client.rs` and `protocols/udp/server.rs` are identical to 11.1.0 | Blocking. The supervisor must not mask it: the candidate is updated or patched, then accepted again. Report drafted, not filed |

- No commit is pinned: a commit has no release archive, checksum or attestation. Building from source would reverse K.A's pinned-release decision. The fork evaluation keeps it: a candidate is pinned as a release of the fork, with its own archives, checksums and provenance, never as a local build.
- The owner's options (K.E guide, 2026-12-11): 11.1.0 as it is, refused; waiting for an upstream release with the fixes, preferred; a patched fork with its own audit, to evaluate if upstream does not fix it. Meanwhile the transport-independent work continues and the managed adapter stays disabled.
- The owner's decision (2026-12-11): wait for an upstream release. Replaced later that day by a fork evaluation; see "Fork evaluation (K.C, from 2026-12-11)".
  - Under that decision no fork was pursued. The manifest still pins 11.1.0, and the adapter stays out of the registry.
  - What is awaited is a release cut from a `main` that has:
    - the dependency fixes and the silent-client fix (already there);
    - a fix for the retry storm. That fix is on no upstream branch and has not been reported upstream.
- Re-acceptance of that release, with no new step:
  - re-pin, verify, and rerun K.C.01's audit and the 15-case matrix;
  - run the three storm cases. A case passes when the failed handshakes do not exceed the datagrams sent (1, 10 and 6), and the later windows are silent;
  - count handshakes per cause for an mTLS refusal, a missing secret and a dead relay as well.

  The cases measure behaviour, so an upstream backoff passes too. The matrix and storm scripts are `kc_harness.py` and `kcp_storm.py` in `third_party/wstunnel/evaluation/`.
- The retry storm, from the source and the kept log:
  - The client's UDP listener finds a datagram's sender with `peek_sender`, which does not consume the datagram.
  - When that sender's tunnel is refused, its stream is dropped unread and the sender forgotten. The next peek finds the same datagram, and a new tunnel starts at once.
  - The kept logs hold as many `New UDP connection` lines as failed handshakes, all from one source port (57 and 57 without a secret; 58 and 56 for a refused destination).
  - So one datagram keeps it going. Upstream attributed a similar loop to new data arriving (#452).
  - Read from the code, this path does not depend on `timeout_sec`; the default was not tested.
- mTLS removes the logged secret but not the storm: the mTLS refusals looped too.
- A patch was evaluated on 2026-12-11, at the owner's request. It is not pinned, not accepted and not reported upstream. The patch, the report draft and the scripts are in `third_party/wstunnel/evaluation/`; the binaries and logs stay on the build machine.
  - The fix: on `5824834`, a UDP stream dropped before its first read discards the head datagram if that datagram is from its own peer. One datagram then gives one tunnel attempt, not a backoff. The patch with its tests is `udp-unread-drop.patch`, sha256 `cbfd0b55a1afa29652a5bc5a6417a4347961c07484dada74d1989469fc2c23b2`, rustfmt-ordered; the build used the same change with one `use` line placed differently.
  - Rust tests: two new tests fail without the fix and pass with it; the module's 6 tests pass.
  - The build: arm64 musl with jemalloc, built natively in a deleted guest rather than with upstream's `cross`, so it is not release-equivalent. `Cargo.lock` is unchanged and audits as above.

  | Case | Unpatched `5824834` | Patched |
  |---|---|---|
  | One refused datagram | 59,039 handshakes in 30 s, client CPU about 63 % | 1 handshake |
  | Burst of 10 | 33,479 handshakes in 15 s | 10 |
  | One datagram every 5 s | 55,345 handshakes in 30 s | 6, one per datagram |
  | K.C matrix | 15 of 15 | 15 of 15 |

  - The counts cover one cause, a destination the relay refuses. On the other causes K.C saw loop (mTLS refusals, a missing secret, dead relays), the only evidence is the matrix logs: 116 MB unpatched against 556 kB patched. Per-case counts were not kept.
  - Only Linux arm64 was built and tested.
  - The logged secret is unchanged by the patch.
  - The owner ruled that one attempt per datagram meets "stops or backs off". 11.1.0 and unpatched `main` still fail it, and the patched build is not a candidate.

**Fork evaluation (K.C, from 2026-12-11)**

The owner's K.C fork guide changed the disposition from waiting for upstream to evaluating a fork. The direct engine's gates stay as they are. Since 2026-12-11 the manifest pins the fork's `11.1.0-egresslab.1` (final candidate gates, below); the adapter stays out of the registry and production stays direct-only until K.D meets its entry requirements.

- Fork: `VanChung369/wstunnel`, forked from `erebe/wstunnel` with its default branch only. The Rust source is not embedded in EgressLab.
- Branches:

  | Branch | Purpose |
  |---|---|
  | `main` | `f02c7e62e53c4fd29b48274325e79f3d7036d09e`: the retry-storm patch (PR #1, merged as `77927c4`) and the credential-logging fix with the fork CI (PR #2). Upstream changes arrive by merge |
  | `egresslab/candidate-1` | `858686cf5dffda054241772f1de3f36f1e3c4029`, the baseline plus `udp-unread-drop.patch`; merged as PR #1, branch deleted |
  | `egresslab/credential-logging` | Merged as PR #2 |
  | `egresslab/stable` | Source approved: reviewed, CI green. A release builds a draft from its head; accepting the draft's archives is a separate step, and only that changes the manifest. Not created |

- Baseline: `5824834c0227e7f911206e7614799eb61b8f0ebf`, not 11.1.0.
  - It is on upstream `main`, nine commits after `v11.1.0`, and upstream `main` has not moved since.
  - GitHub reports its signature as verified.
  - Tree `ae9781fd6ad690a136ae3387989bd652e028495f`.
  - `Cargo.lock` sha256 `1be76c49…04f4`, the same as in the earlier evaluation.
  - `udp-unread-drop.patch` still applies cleanly.
  - The earlier archive's hash was not reproduced; the command that made it was not recorded. The commit pins the content.
- Baseline checks, before any change: run in the disposable guest `egresslab-kcf` (Lima VZ, Ubuntu 24.04 arm64, 4 CPUs, 6 GiB, no mounts), with rustc and cargo 1.100.1 (upstream's `RUST_VERSION`) and cargo-audit 0.23.0.

  | Check | Result |
  |---|---|
  | `cargo metadata --locked --no-deps` | Pass. Two members, `wstunnel` and `wstunnel-cli`, both 11.1.0, edition 2024 |
  | `cargo fmt --all -- --check` | Pass |
  | `cargo audit` (advisory-db `9af89d8`, 2026-12-11), 512 dependencies | 0 vulnerabilities |
  | `cargo test --workspace --locked` | 59 pass, 1 fails: `test_proxy_connection` starts a mitmproxy container through testcontainers and needs Docker, which this project does not use. Host target only (`aarch64-unknown-linux-gnu`, default features); amd64 and musl are gates 07 and 08 |

- Audit warnings, traced with `cargo tree --target all`:

  | Crate | Kind | Reached by |
  |---|---|---|
  | `proc-macro-error2` 2.0.1 | Unmaintained (RUSTSEC-2026-0173) | Listed by `--target all` as a proc-macro under `web-transport-quinn` (through `hax-lib-macros`), but absent from both release targets' graphs (see the per-target audit below) |
  | `astral-tokio-tar` 0.6.4 | Unmaintained (RUSTSEC-2026-0440) | Tests only: `testcontainers` |
  | `chrono` 0.4.45 | Unmaintained (RUSTSEC-2026-0543) | No build of the workspace |
  | `ecdsa` 0.17.0 | Yanked | Absent with default features; with all features, `jsonwebtoken` → `p256`, `p384`. From `Cargo.toml`, that is the `ring` feature's `jsonwebtoken/rust_crypto`, not run separately. EgressLab's two targets build the default `aws-lc-rs` with `jemalloc`, as upstream's x86_64 and aarch64 musl releases do |

- Provenance: upstream's releases carry only GitHub's release attestation, which is not build provenance (see K.C.01 above). `release.yaml` at the baseline has no attestation or `id-token` step. Provenance (gate 10) therefore needs the fork's own pipeline.
- Fork Actions, read through the API on 2026-12-11: the repository allows Actions (`enabled`, all actions), no workflow is registered yet and no run exists. The inherited `release.yaml` runs on pushes to `main` and `draft` and on every tag, so the fork's workflows are reviewed before any tag is pushed.
- Candidate commit `858686c`, checked in the same guest before the push, with a separate target directory:

  | Check | Result |
  |---|---|
  | `cargo fmt --all -- --check` | Pass |
  | Upstream's CI lint, `cargo clippy --all --all-features --locked -- -D warnings` | Pass. Default features pass too |
  | `cargo clippy --all-targets` | 6 errors (`single_range_in_vec_init`), all in test code in `tunnel/server/utils.rs`, the same on the baseline. Upstream's CI does not lint tests |
  | UDP server tests | 6 of 6, the three new ones included |
  | `cargo test --workspace --locked` | 62 pass, 1 fails: the same Docker test. Host target only |

  - The committed diff is byte-identical to the tested one.
  - Only the branch was pushed: the fork has no tags and no Actions run.
  - The commit uses the owner's personal identity, the one on EgressLab's commits.
  - The fix is now public on the fork. The upstream report is still not posted.
- Evidence: `~/egresslab-kcf-20261211` on the owner's Mac. The clone is `~/Downloads/code/wstunnel`; its push URL is the `github-personal` SSH alias, and pushing to `upstream` is disabled.

**Fork gates on `77927c4` (2026-12-11, K.C completion guide)**

Run in `egresslab-kcf` with three arm64 musl binaries built natively with jemalloc, the same way as the earlier evaluation:

| Binary | Source | sha256 |
|---|---|---|
| base | upstream `5824834`, unpatched; the earlier evaluation's control | `268a642c…2472` |
| control | `77927c4` | `9230cfdc…222c` |
| candidate | `77927c4` plus the credential fix below, not committed | `d7386bda…aec5` |

The control's hash equals the earlier evaluation's patched binary, built in another guest. That source differed only in where one import sits, so the native build reproduced bit for bit.

These binaries were built without `JEMALLOC_SYS_WITH_LG_PAGE`, which the release build sets (12 on x86_64, 14 on arm64). Acceptance therefore reruns on the release artifacts.

Retry storm (gate 03):
- Matrix, `kc_harness.py`: 15 of 15 as expected on all three binaries, with no leftover process.
- Storm, `kcp_storm.py`, handshakes per case:

  | Case | base | control | candidate |
  |---|---|---|---|
  | One datagram, 30 s | 60,039 | 1 | 1 |
  | Burst of 10, 15 s | 22,715 | 10 | 10 |
  | One datagram every 5 s, 30 s | 56,457 | 6, one per window | 6, one per window |

- Per cause, from the matrix's client logs: new tunnel attempts in an 8 s probe that sends 16 datagrams.

  | Cause | base | control | candidate |
  |---|---|---|---|
  | Missing path prefix | 6,005 | 16 | 16 |
  | Wrong path prefix | 13,037 | 16 | 16 |
  | Refused destination | 6,802 | 16 | 16 |
  | mTLS, no client certificate | 12,824 | 16 | 16 |
  | mTLS, wrong CA | 6,244 | 16 | 16 |
  | TLS failures and dead relays (6 cases) | 1 | 1 | 1 |

  These count tunnels. For the last six, the one tunnel's TCP or TLS connection is retried with doubling gaps (0.4 to 3.2 s): 5 attempts in 8 s, 3 for the silent relay's 10 s timeouts (amd64 release archive, K.C final gates).

- Concurrent peers and cleanup, `kcp_concurrent.py`. One client has two listeners:
  - one to the allowed destination, with five peers that keep their sockets;
  - one to a refused destination, fed 50 one-datagram peers in each of three rounds while the five peers echo.

  On control and candidate, every allowed echo returned, and the 150 refused datagrams gave 150 failed handshakes. The refused echo port received nothing, and the client's descriptors were 16 before the refused rounds and 16 after.
- The Rust tests for the patch are above: 6 of 6.

Credential leakage (gate 04), fixed on the local branch `egresslab/credential-logging`, not committed; the diff is `credential-logging.diff` in the evidence folder:
- Restriction name: `Allow configured path prefix`, without the prefix. The matching is unchanged, and `test_restriction_rule_with_path_prefix` asserts the new name.
- Server rejection logs in `server.rs`, `handler_websocket.rs` and `handler_webtransport.rs` no longer print the URI, the session path, the requested prefix or the restricted one.
  - Every accept and reject event is still logged with its reason.
  - A bad tunnel JWT logs only the outer error, `error while decoding jwt for tunnel info`: the inner error can quote a claim value the client sent.
- `extract_tunnel_info` no longer puts the `Sec-WebSocket-Protocol` header into its error. Decoding, validation and refusal are unchanged.
- `MatchConfig`'s `Debug` prints `<redacted>` for path-prefix and authorization regexes, which the server's debug dump of its rules printed.
- Client debug logs print the method, version and header names of the upgrade request, not the path or header values:
  - websocket;
  - HTTP/2;
  - WebTransport.
- The WebTransport lines (client and server) were changed by inspection only; no scan case uses WebTransport.
- The HTTP proxy `CONNECT` debug log no longer prints `Proxy-Authorization`. Its decode errors no longer print the user or password.
- CLI parse errors for `-H` and `--http-upgrade-credentials` no longer echo the value. Clap's own message for an invalid argument may still echo it; that is unchanged.
- Five new unit tests cover the name, the rules dump, the JWT error, the request summary and the header parser.
- Checks on the candidate tree, Rust 1.100.1:
  - `cargo fmt --check`: pass.
  - Upstream's clippy (`--all --all-features -D warnings`): pass.
  - `cargo test --workspace --locked`: 67 pass; `test_proxy_connection` was not run (Docker).
- Leak scan, `kc_leak.py`, at WARN, INFO, DEBUG and TRACE. TRACE includes the dependencies' logs.
  - Server cases: valid and wrong path prefix; missing path prefix; valid, wrong and missing basic credentials with a custom header; a non-upgrade request, a bad path and an undecodable JWT sent raw.
  - Client case: an HTTP proxy with credentials.
  - The scan looks for every secret in plain and base64 form, and for JWT-shaped strings.

  | Level | control | candidate |
  |---|---|---|
  | WARN | LEAK: path prefix and raw JWT header | PASS, 165 lines |
  | INFO | LEAK: as WARN, plus the restriction name | PASS, 413 lines |
  | DEBUG | LEAK: as WARN, plus basic credentials, the custom header, proxy credentials and 34 JWTs | PASS, 1,819 lines |
  | TRACE | LEAK: as DEBUG | PASS, 8,704 lines |

  - On both binaries every case gave the expected result.
  - Every expected event was logged: accepted tunnels at INFO, DEBUG and TRACE, and rejections at every level.
  - A level is INCONCLUSIVE if it has no log line at all or misses an expected event.
- `kc_harness.py`'s `secret_in_logs`, at INFO: 21 on base and control, 0 on the candidate.

TLS (gate 05, partly): the matrix's TLS cases behave the same on the candidate.
- Refused: an untrusted CA, an expired certificate, a wrong name, no trust anchor, mTLS without a certificate or with the wrong CA.
- Accepted: the valid chain, and an untrusted CA when verification is off, which is the client's default.

Dependency audit (gate 02):
- `cargo audit` on the candidate tree (advisory-db `9af89d8`): 0 vulnerabilities, with the same three unmaintained crates and one yanked version as the baseline.
- `cargo tree --locked -p wstunnel-cli -e normal,build --features jemalloc` per release target:

  | Target | Packages | Flagged crates in the graph |
  |---|---|---|
  | `x86_64-unknown-linux-musl` | 277 | None |
  | `aarch64-unknown-linux-musl` | 275 | None |

  - `proc-macro-error2` matched but was not reachable.
  - `astral-tokio-tar`, `chrono` and `ecdsa` are not in either graph.
  - The two arm64 build directories hold no artifact of any of the four.
- `Cargo.lock` was not updated.

Fork CI (gate 10); written here, merged with PR #2 and run since, see the next part. The diff is `fork-ci.diff`:
- `ci.yaml` runs on pushes and pull requests to `main` and `egresslab/**`, with `contents: read` only:
  - lint: `fmt`, taplo, upstream's clippy;
  - tests on x86_64 and arm64 runners, with both crypto providers. GitHub's Ubuntu runners include Docker, so `test_proxy_connection` is expected to run there; not verified;
  - native musl builds of both targets.
- `release.yaml` runs only on `egresslab-v*` tags.
  - A tag push runs the workflow file at the tagged commit. Pushing upstream's `v*` tags to the fork would therefore run upstream's old workflow from those commits. The only protection is never pushing them: no `git push --tags`; no ruleset covers `v*`.
  - A guard job requires the fork repository and a tagged commit on `egresslab/stable`.
  - A read-only build job packs archives named like the manifest's, with fixed file order, mtime and owners, meant to be reproducible; not verified.
  - The release job alone gets `contents: write`, `id-token: write` and `attestations: write`, in the `release` environment. It writes `checksums.txt`, attests build provenance and creates a draft release.
- Every action is pinned to a commit SHA, resolved through the GitHub API on 2026-12-11. Tool versions are pinned too: taplo 0.10.0 and cargo-nextest 0.9.152.
- The arm64 build is native on `ubuntu-24.04-arm` instead of upstream's `cross` image, which is referenced by tag. The build arguments are unchanged, `JEMALLOC_SYS_WITH_LG_PAGE` included; 64 KiB pages remain gate 08.
- `auto-close.yaml`, upstream's issue bot, is removed.
- Not done then: no linter (actionlint) and no run. Settled later (below): the fork's workflows, the `release` environment and the tag and version scheme.

**Fork CI and release hardening at `f02c7e6` (2026-12-11)**

- CI run 48786162704 on `f02c7e6`, read on 2026-12-11: 5 of 5 jobs; rustc 1.100.1.
  - Tests on x86_64 and arm64, each with `aws-lc-rs` and `ring`: 68 of 68 in all four, 272 in all; `test_proxy_connection` passed in all four (Docker on the runners).
- CI artifacts, raw binaries kept one day, `wstunnel-cli 11.1.0`. The downloaded copies match the hashes printed in the build jobs:

  | Target | sha256 |
  |---|---|
  | `x86_64-unknown-linux-musl` | `5e001e7f677448385be0d65b38fc19b85dea06058d51c768dff308bfd80cbf9c` |
  | `aarch64-unknown-linux-musl` | `f95dd14c06fcaa1531afe42f1fee1b75c2d09bf3444d88d9b1ca5f99a804e65e` |

  - These are not release archives. `release.yaml` builds with the same flags and packs the binary into the manifest's `tar.gz`; the release archives hold exactly these binaries (first release run, below).
- Release hardening, merged as PR #3 (`f655967`):
  - Rust pinned to 1.100.1 in `ci.yaml` and `release.yaml`.
  - The guard releases only the head of `egresslab/stable`, and refuses while that branch is missing. The release job checks that head again before it creates the draft, since a re-run of failed jobs reuses the guard.
  - Version `X.Y.Z-egresslab.N`, with `X.Y.Z` equal to `wstunnel-cli`'s version, checked before it names the archives.
  - The guard steps and the recheck run against a scratch repository: refused with the branch missing, on an ancestor and after the branch moved; refused for `11.1.0`, `-egresslab.0`, another crate version, `-rc.1`, a slash, a space or a `v` prefix. Both YAML files parse and `git diff --check` is clean. actionlint is not installed here; no run.
- `verify-transport-artifact.py` accepts `X.Y.Z` and `X.Y.Z-egresslab.N`. An archive must be named `NAME_<version>_<platform>.tar.gz`, so `11.1.0` no longer matches inside an `11.1.0-egresslab.1` name. 14 tests (2 skipped on Windows); each loosened check fails at least one of them. `release.json` is unchanged.
- Repository settings, applied through the API on 2026-12-11 at the owner's request and read back:
  - ruleset `egresslab branches` on `main` and `egresslab/stable`: no deletion, no force push, the five CI checks required; no bypass. Checks match by job name only, so a commit whose own `ci.yaml` has jobs of those names satisfies them, and no pull request or review is required;
  - ruleset `egresslab release tags` on `egresslab-v*`: creation, update and deletion restricted, bypass for repository admins only;
  - environment `release`: the owner as required reviewer, self-review allowed, deployments from `egresslab-v*` tags only; admins can bypass it. With the owner as the only collaborator and reviewer, the approval is a deliberate step, not an independent check;
  - workflow token read-only by default; all actions allowed, SHA pinning not enforced by the repository;
  - the fork is public.
  - An admin can still push a tag from any commit, and a workflow there that drops the guard and the environment skips both. An attestation cannot show that a tag was on the stable head: a re-tagged commit with a gutted `release.yaml` still matches the workflow and the tag. The gate is the reviewed commit, pinned by digest:

    ```
    gh attestation verify ARCHIVE -R VanChung369/wstunnel \
      --signer-workflow VanChung369/wstunnel/.github/workflows/release.yaml \
      --source-ref refs/tags/TAG --source-digest REVIEWED_COMMIT --deny-self-hosted-runners
    ```

    `verify-transport-artifact.py` checks the hash only, so this runs by hand before a pin.
- WebTransport: EgressLab uses WebSocket over TLS. WebTransport is not accepted, and the WebSocket and HTTP/2 scans say nothing about it.
- CI run 48796517172 on `f655967`: 5 of 5 jobs, 68 of 68 tests in all four, and both binaries bit-identical to `f02c7e6`'s (`5e001e7f…`, `f95dd14c…`). The Rust source did not change, so the regressions below hold for `f655967`.
- Release levels: source approved (on `egresslab/stable`) allows a draft release; artifact accepted (the draft's archives pass the gates) allows the manifest. A draft is not production acceptance.

**First release run (2026-12-11)**

- `egresslab/stable` and the tag `egresslab-v11.1.0-egresslab.1` created at `f655967` at the owner's request; Release run 48798219117.
- Guard and both builds passed. Archives, with plain members only (`LICENSE`, `README.md`, `wstunnel`; owner 0, the commit's mtime):

  | Archive | sha256 | Binary inside |
  |---|---|---|
  | `wstunnel_11.1.0-egresslab.1_linux_amd64.tar.gz` | `ea995d59862645782cd7cf2c02e686220076130f0825ea2516fa89805d72bd32` | `5e001e7f…`, the CI binary |
  | `wstunnel_11.1.0-egresslab.1_linux_arm64.tar.gz` | `42a109f7b023e4da8203f34c36330727145eb07ef3a96c893989917f489219d8` | `f95dd14c…`, the CI binary |

- `verify-transport-artifact.py` accepts both against a draft manifest kept outside the repository; `release.json` is unchanged.
- Attempts 1 to 3 failed at `Attest build provenance`: creating the transparency-log entry returned 502. Requests from this machine to `rekor.sigstore.dev` also got 502 until 21:19 (UTC+7), copied afterwards from the session into `release\rekor-probe.txt`. Attempt 4, after Rekor recovered and with the owner's approval, passed the stable recheck and created the draft release `egresslab-v11.1.0-egresslab.1`: the two archives and `checksums.txt`, all matching the build hashes.
- `gh attestation verify` passes for both archives with the signer workflow `release.yaml`, the source ref `refs/tags/egresslab-v11.1.0-egresslab.1`, the source digest `f655967` and no self-hosted runners; one attestation names both archives, and a check against `refs/heads/main` fails. The verifier accepts the downloaded draft assets too.
- Published on 2026-12-11 at the owner's request, before the arm64 runtime run: the tag checked first, `target_commitish` set to `f655967`, and notes naming the platforms and the digest-pinned verify command. The public assets, downloaded without authentication, match `checksums.txt` and pass that verify command.
- Second independent review (the release step): no high finding. Recorded, not changed, since this candidate takes no more workflow changes:
  - `release.yaml` attests before the stable recheck, so a refused release would still leave a valid attestation; the digest pin above is what holds;
  - the draft's `target_commitish` is `main`. It is inert while the tag exists, so before publishing check that the tag still points to `f655967`;
  - the tag is lightweight, immutable releases are off, and `checksums.txt` has no attestation (the archives do).

**Regressions on the amd64 CI binary (2026-12-11)**

- Binary: the `x86_64-unknown-linux-musl` CI artifact above, `5e001e7f…cbf9c`.
- Run in `egresslab-kernel` (WSL 6.6, Ubuntu 22.04, Python 3.10, OpenSSL 3.0.2), in private network and mount namespaces as uid 1000, with `relay.test` and `other.test` in a hosts file bound in that mount namespace. Not a disposable guest; no process was left.
- The first pass inherited an ignored SIGTERM from `unshare --fork`, so every stop was a SIGKILL. The rerun restored the default and every stop was by SIGTERM; the results below are the rerun's, and the first pass gave the same outcomes.

| Script | Result |
|---|---|
| `kc_harness.py` | 15 of 15 as expected; no secret in the logs |
| `kc_leak.py` | PASS at WARN, INFO, DEBUG and TRACE (207, 526, 3,019 and 12,138 lines); no expected event missing |
| `kcp_storm.py` | 1, 10 and 6 handshakes; client descriptors 10 throughout, RSS at most 12.4 MiB, CPU at most 1% |
| `kcp_concurrent.py` | Every allowed echo returned; 150 refused datagrams, 150 failed handshakes, nothing at the refused port; descriptors 16 before and after, 13 threads, RSS 11.9 to 13.1 MiB |

- TLS stays open: with verification on, the client refuses an untrusted CA, an expired certificate, a wrong name and no trust anchor; with it off, the default, an untrusted CA passes. The mTLS refusals are the server's. Upstream's client verifies nothing by default, so EgressLab's adapter must turn verification on, and that has no test yet.
- The release archives hold this binary, so these results hold for them. arm64, 64 KiB pages and the audit: final candidate gates, below.

**Independent review (gate 11, 2026-12-11)** of `5824834..f02c7e6`, the local workflow edits and the verifier, by a separate agent. No high finding.
- Medium, introduced: a tag push runs the workflow file of the tagged commit, so anyone who can push a tag can release with a workflow that drops the guard. The tag ruleset, the protected branches and the `release` environment above narrow it to admins; the digest-pinned attestation check covers the rest.
- Low, introduced: the guard ran once (fixed above); a release does not check CI itself, which the required checks on `egresslab/stable` partly cover (job names only, above); the UDP fix now also drops the first datagram when a tunnel fails for a reason other than a refusal.
- Low, pre-existing upstream:
  - clap prints the raw value of an invalid argument. Reproduced on the CI binary: `-H` without a colon, and a malformed `-L` with `login` and `password`, print the marker to stderr (exit 2). EgressLab starts the child with no stdio, so it does not reach EgressLab's logs.
  - A path prefix that cannot form a request is quoted in an ERROR (`websocket.rs`, `http2.rs`); not reproduced with a prefix containing a space.
  - An invalid regex in the restrictions file is logged with its pattern; the JWT's routing claims sit in a span; WebTransport logs the Host header at DEBUG.
- Checked clean: action pins match their tags; no `${{ }}` inside `run`; annotated tags; the release job holds the only write token, without checkout or cache; the verifier has no bypass (a deeply nested manifest ends in `RecursionError` instead of `REFUSED`, still exit 1).
- Open then: 64 KiB pages, arm64 runtime, provenance, the audit and acceptance; see the final candidate gates.

**Final candidate gates (2026-12-11)**, for `11.1.0-egresslab.1` at `f655967`:

| ID | Gate | Status |
|---|---|---|
| F01 | arm64 runtime | Pending, later on the owner's Mac: `evaluation/kc_release.sh` runs the five scripts on the draft's arm64 archive in a disposable Lima guest |
| F02 | 64 KiB pages (gate 08) | BLOCKED_ENVIRONMENT, expected to fail (below); outside the release's scope |
| F03 | Dependency audit | Done |
| F04 | TLS enforcement | Open, a K.D entry requirement |
| F05 | Candidate approval | The owner's. Published and pinned at the owner's request with F01 open |

- F03: `D:\project\wstunnel` at `f655967`, clean. `cargo audit` (0.23.0, 1,641 advisories): 0 vulnerabilities, 4 warnings: `astral-tokio-tar`, `chrono` and `proc-macro-error2` unmaintained, `ecdsa 0.17.0` yanked. None of the four is in `cargo tree --locked -p wstunnel-cli -e normal,build --features jemalloc` for either musl target, proc macros included. They come through `testcontainers` (a dev dependency), the `ring` feature (the release uses `aws-lc-rs`) and `rind` (under `web-transport-quinn`), which pulls `libcrux-aes` only on targets other than x86_64 and aarch64. No `cargo update`.
- `kc_causes.py` on the amd64 matrix: each refused case sends 16 datagrams in 8 s. Refusals at the handshake (missing or wrong secret, refused destination, both mTLS failures) make 16 attempts each, one per datagram; TLS failures and dead relays keep one tunnel and retry its connection with doubling gaps (above). With it, all five scripts have amd64 results.
- `kc_release.sh`, tried on the draft's amd64 archive in `egresslab-kernel` (Ubuntu 22.04; sudo simulated with `SUDO_UID=1000`): both hashes checked, then matrix 15 of 15 with no secret; storm 1, 10 and 6 handshakes, descriptors 10, RSS at most 12.4 MiB; concurrent 150 of 150 refused, every allowed echo back, descriptors 16 before and after; leak PASS at all four levels; the same causes. Every recorded stop (matrix, storm, concurrent) was by SIGTERM and nothing was left over. `kc_verdict.py` passes these results and fails each of ten deliberately broken copies; a second full run with the verdict step ended VERDICT PASS (38 stops, all SIGTERM) and exit 0. After a third review the verdict also requires no corrupted or lost datagram in the matrix and at most 8 connections per TLS failure or dead relay (5 and 3 seen), and the script sets `umask 022` and creates the results directory only after the hash checks; each new check fails on a broken copy. This is the release archive itself, not only the CI binary.
- F02: the release builds aarch64 with `JEMALLOC_SYS_WITH_LG_PAGE=14`, a 16 KiB allocator page. jemalloc's `pages_boot` (`pages.c` in `tikv-jemalloc-sys 0.8.0`) refuses a system page larger than that ("Unsupported system page size"), so a 64 KiB kernel is expected to fail; untested. Apple Silicon has no 64 KiB translation granule ([KVM default change](https://patchwork.kernel.org/project/kvm/patch/20240502073917.1343986-2-oliver.upton@linux.dev/)), so the owner's Mac cannot run such a kernel except under slow full emulation. The owner kept `11.1.0-egresslab.1` over a rebuild with `lg_page` 16: on arm64 it supports 4 KiB and 16 KiB pages only; amd64 is unchanged. 64 KiB is out of scope, not passed, and 16 KiB is in scope by the allocator page but untested: Lima's Ubuntu kernel uses 4 KiB pages.
- Pin: `release.json` names `VanChung369/wstunnel` `11.1.0-egresslab.1` at `f655967` with both archives. The verifier accepts each published archive for its platform and refuses one for the other; its 14 tests pass (2 skipped on Windows).
- F04: the adapter has only `Descriptor` and `Validate`. Before K.D runs wstunnel, the adapter must turn verification on with an approved trust store and refuse: an expired certificate, a wrong name, an untrusted CA, missing credentials, a configuration that turns verification off, and any trust change outside the approved configuration. The matrix shows the binary refuses the first three once verification is on; the rest is adapter work.

Fork acceptance, 0 of 9:
- [ ] Fork created and baseline verified (created and checked; acceptance is the owner's)
- [ ] Dependency audit meets the requirements
- [ ] Retry-storm patch reviewed
- [ ] Credential leakage handled
- [ ] TLS security regression passes
- [ ] Linux amd64 and arm64 pass
- [ ] Release provenance verified
- [ ] Independent review complete
- [ ] Candidate accepted

**The adapter (K.C.02)**
- Single and entry hops, no exit; it owns resources.
- It is not a `ManagedInstance` yet and `NewRegistry()` does not hold it.
- `Config` gains no executable path, raw arguments or switch that turns certificate verification off.

**Readiness (K.C.04)**

Transport ready, then the WireGuard hop ready, then a verified route, then reservation and lease admission, then application traffic.
- None of these is transport readiness: a binary present, a process running, a local socket open, a TLS handshake. Above, the client listened at once even with no relay or a refused one.
- Datagrams passing through are not enough.
- A WireGuard handshake verified through the transport is part of readiness.
- An adapter never sets `network_ready`.
- Evidence comes from the backend and the runtime, never from booleans a client sends over IPC or from the client's log.
- K.D builds the process checks; K.E adds socket and firewall evidence and joins them with WireGuard's.

| Acceptance group | Status |
|---|---|
| Artifact integrity, amd64 and arm64 | Done |
| Release attestation, both | Verified (`gh release verify`, `gh release verify-asset`) |
| Dependency audit at the pin | Done: 6 vulnerabilities in the build at 11.1.0, none on upstream `main` (unreleased); re-pin at the next release or an accepted fork candidate |
| Retry storm, logged secret, silent client, environment | Not met at 11.1.0; see "Disposition at 11.1.0" |
| Configuration validation | Unit tests |
| TLS authentication, positive and negative | Done, 15 of 15 (Lima arm64, loopback) |
| Datagram integrity | Done (loopback) |
| Bounded start and stop | Start and SIGTERM within 20 ms. A closed relay port: the client retries with backoff and logs no warning in 12 s. A silent relay: a warning after the 10 s handshake timeout |
| Resource baseline | Done (loopback) |
| Direct regression | Unit suites pass; no behaviour changed |
| Production registry | wstunnel disabled (`TestCandidateIsNotEnabled`) |

**Code checks**
- On macOS with Go 1.26.11:
  - `gofmt`; `go vet` for six targets;
  - the transport tests, also with `-race` 50 times; the network agent's tests and `-race`.
- Python:
  - the verifier's tests passed on Python 3.14 and 3.9;
  - two of the four existing installer suites passed. `test_install_runtime.py` and `test_uninstall_runtime.py` need Linux `/proc` and fail on macOS at `cc0b4b1` too; CI runs them on Ubuntu.
- Mutations:
  - 6 of 6 on the adapter fail a test;
  - 10 of 12 on the verifier fail a test. The other two are backstops: the link check that `O_NOFOLLOW` already covers on POSIX, and the manifest's re-check after reading.
- Release archives are unchanged: `build-release.sh` copies named files only.

## Runtime lifecycle and security (K.D)

Implemented on 2026-12-11 on `40c3c67`, from the owner's K.D guide, in `internal/transport` and `internal/procstatus` only. No call site uses it before K.E. `NewRegistry()`, `third_party/wstunnel/release.json`, the helper interfaces, the installer and every stored format are unchanged, and wstunnel did not run: the mechanism does not depend on its version. The follow-up guide of the same day changed `release.json` and the command constructor (the bullets that name it).

| Step | Implemented | Status |
|---|---|---|
| K.D.01 Supervisor | `child_linux.go` and `lifecycle.go`, below | Tests pass |
| K.D.02 Identity | `procstatus.CheckWorkerIdentity`; the drop through `setpriv`; `awaitProcess` | Verified as root in a disposable guest |
| K.D.03 Fail-closed | The coordinator's rollback | Mechanism only; the route's checks wait for K.E |
| K.D.04 Executable and secrets | `executable_linux.go`, `environment.go`, `command_linux.go` | Tests pass; credential storage is a K.G contract, with no format until the transport settings are settled |
| K.D.05 Recovery | `ProcessRecord` and its classification; since the follow-up, `processStore` on disk | Store tested, not wired before K.E |
| K.D.06 Faults and regression | The matrix below | Pass, except the rows K.E wires |

The follow-up guide of the same day renumbers the steps:

| Follow-up step | Implemented | Status |
|---|---|---|
| K.D.01 Executable and artifact | `executable_sha256` in `release.json` and the verifier; `verifyArtifact` with the page size | Pass; arm64 untested |
| K.D.02 Dedicated identity | Unchanged `setpriv` drop | The real wstunnel ran as 61001; the installer's user is K.E |
| K.D.03 TLS | `wstunnel.Adapter.ClientLaunch`, `verifyTrust` | Real binary: every refusal and three controls pass |
| K.D.04 Credentials and environment | `newChildCommand` builds the environment; the secret only in the environment | Pass |
| K.D.05 Ownership and recovery | `processStore` and its `start` | Pass (unit); not wired |
| K.D.06 Security regression | The WSL set below | Pass |

**Supervisor (K.D.01)**
- `startChild` takes a command built by internal code only. It refuses:
  - a relative path;
  - no explicit environment;
  - stdin, stdout or stderr set (so they go to `/dev/null`, never to a log);
  - extra descriptors;
  - a command already started;
  - a command from `exec.CommandContext`, because its `Cancel` is set: a transport's life is never tied to a Connect request.
- It records the boot ID, PID and start time before the single `Wait`, while the unreaped child still holds its PID. Errors are sentinels, never the cause's text.
- `stop` sends SIGTERM, waits 2 s, sends SIGKILL, then waits for the reap. The child stays unreaped until the single `Wait`, so its PID cannot be reused while it is signalled. A reaped child proves only that the direct child is gone, not its sockets or rules.
- `PrepareAndStart` and `Retire` are as given. A failed step retires with a 40 s context of its own and reports `ErrTransportRetirementUnconfirmed` when absence is not proven. Since K.E, a `Prepare` refused with `ErrSlotOccupied` changed nothing and is not retired: it reports retirement unconfirmed at once. Neither grants traffic, falls back to `direct`, or touches a reservation.

**Identity (K.D.02)**
- `CheckWorkerIdentity` requires the dedicated pair in all four UIDs and GIDs and no supplementary group. Through `CheckDroppedWorker` it also requires no capability in any set, the bounding set included, and `no_new_privs`.
- The drop uses `setpriv` with the probe runner's flags, because `SysProcAttr` can set neither `no_new_privs` nor the bounding set.
- The child's PID is `setpriv` first, as root. So `awaitProcess` waits, within 2 s, until `/proc/<pid>/exe` is the verified file (device and inode), and only then checks the status; a refusal then is final.

**Executable and secrets (K.D.04)**
- The executable check applies `verifyProbeBinary`'s chain: an absolute, clean path; no symlink; every component owned by root up to `/`; nothing group- or world-writable; no setuid or setgid.
- On the opened descriptor it then requires:
  - the same file that was checked, within a size cap;
  - a SHA-256 equal to the approved digest, which is a parameter;
  - a 64-bit ELF for this architecture;
  - no `security.capability`.

  A second `lstat` must still match.
- The archive's checksum (K.C), this executable check and the dependency audit remain three separate layers.
- The environment is built from nothing: `HOME=/nonexistent`, `LANG=C`, `LC_ALL=C`, plus an adapter's fixed allowlist. The allowlist can never name `SSLKEYLOGFILE`, `SSL_CERT_DIR`, a proxy variable, `LD_*`, `RUST_*` or a base variable, and values hold no NUL or newline.
- Since the K.D follow-up (2026-12-11), `newChildCommand` builds the environment itself and returns a `childCommand`, the only type `startChild` takes. That binds code outside the package; inside it, only tests build one by hand, to run the test binary without `setpriv`. An environment refusal carries `ErrChildEnvironment`, so tests check the reason. Also forbidden: glibc's secure-mode list, because `setpriv` starts as root outside secure mode, plus `MALLOC_*` and `WSTUNNEL_HTTP_PROXY*`.
- `release.json` pins each platform's `executable_sha256` beside the archive's. `verify-transport-artifact.py` hashes the archive, then reads the same bytes as tar: every member must be a plain regular file (no sparse or contiguous type) with a simple, unique name, and the one named like the archive's prefix must match. Both published archives pass.
- `wstunnel.Adapter.Artifact(arch)` holds the executable digest, which a test keeps equal to `release.json`, and the largest page its jemalloc build runs on (4 KiB amd64; 16 KiB arm64, untested), which only `release.go` records. `verifyArtifact` refuses another page with `ErrPageSizeUnsupported` before opening the file, then runs `verifyPinned`. Not wired before K.E.
- The command line carries no credential: arguments come from adapter code, never from IPC.

**Recovery (K.D.05)**
- `ProcessRecord` holds the owner (profile, lab, generation, role), the boot ID, PID, start time and the executable's identity. It holds no credential and is not a reservation record.
- `classifyProcess`:
  - Present while that process, or its zombie, exists;
  - Absent when the boot differs, the PID is gone, or it names a process with another start time (a reused PID is never taken as ours);
  - Unknown, meaning quarantine, for an invalid record or an unreadable `/proc`.
- Reads go through one `/proc/<pid>` descriptor, and the start time is read again at the end. That such a descriptor fails once its process is gone, even if the PID is reused, is the kernel's behaviour; no test holds one across a child's death.
- Since the K.D review (2026-12-11), only proof gives Absent: another boot, no such PID, or another start time, read once or again on the same descriptor. Any other read error is Unknown.
  - Presence (`processPresent`) reads only `stat`. An unreadable executable or `status`, for example an exiting process's dangling `exe` link, still counts as Present.
  - Verify and Health check identity through `verifyProcess`, which refuses when a file cannot be read.
  - `/proc/<pid>` missing is proof only when `kill(pid, 0)` also finds no process; `hidepid` or another PID namespace's `/proc` gives Unknown.
  - A fake `/proc` tree tests every case: present, unreaped zombie, hidden executable, missing or unreadable `status`, reused PID, another boot, no PID, a PID `/proc` hides, invalid or unreadable `stat`, unreadable boot ID, and the second read (unchanged, unreadable, invalid, another start, gone).
  - A real child checks the kernel side: its zombie is Present, and a descriptor held across the reap then fails as gone.
- No runtime code creates the store's folder: provisioning does, and `initProcessStore` is test-only. Since the K.E review the store holds its folder open from `openProcessStore`, and every access checks that the path still names it (see "Managed runtime review").

  | Owner's case | Result |
  |---|---|
  | Process status unreadable | `stat`: Unknown. `status`: Present by presence, refused by `verifyProcess` |
  | Store never created | `openProcessStore` returns `ErrStoreNotInitialized`, an error rather than an `inspect` state. `inspect` on such a folder is Unknown |
  | Valid store, no record | Absent |
  | Store removed, renamed, replaced or turned into a symlink after opening; wrong owner, mode or type | Unknown. Nothing at runtime recreates the folder: only provisioning of an unused runtime creates it |
  | Corrupt record | Unknown |

| Group | Cases | Status |
|---|---|---|
| Startup | Valid start, failed exec, canceled context, each refused command | Pass |
| Process lifecycle | Normal exit, SIGTERM, SIGKILL after the grace, the stop deadline, a canceled stop | Pass |
| Ownership | Wrong profile, lab, generation or role; a reused PID (another start time); another boot | Pass |
| Privilege | No drop (root), another UID, another GID, a supplementary group, the bounding set kept, `no_new_privs` unset; every capability set in status text | Pass, real ones as root in the guest |
| Executable | Wrong or malformed digest, symlink, symlinked parent, writable file, parent or top, setuid, setgid, not executable, another owner, oversized, another architecture, 32-bit, a script, a file capability | Pass, the capability as root |
| Secrets | Inherited environment, forbidden variables, output never captured, causes never in error text | Pass |
| Rollback | Prepare, Start, Verify, Inspect (error, absent, unknown, another owner) | Pass (fakes) |
| Cleanup | Resources kept, stop failed, Inspect failed, unknown state, owner mismatch | Pass (fakes). A socket left behind: K.E |
| Crash | The child exits on its own | Pass. Helper crash and runtime reboot: K.E (another boot only marks the process absent) |
| Isolation | No `direct` fallback when the transport dies | Not wired: K.E |
| Regression | `direct` single and double hop | No engine code changed; the network agent's suites pass |

**Runtime security acceptance (follow-up)**

| Check | Enforced by | Evidence |
|---|---|---|
| Archive checksum | verifier `sha256` | Both published archives pass |
| Executable checksum | verifier `executable_sha256`, from the archive's own bytes; `verifyArtifact` on the installed file | Both pass; mutants killed |
| Architecture | the verifier's platform; `compatibleELF` | Pass |
| System page size | `verifyArtifact`: up to 4 KiB on amd64, 16 KiB on arm64 | amd64 at 4 KiB; arm64 untested (F01) |
| File ownership | `trustedChain`, for the executable and the trust file | Pass |
| File capabilities | `fileCapabilitiesPresent` | Pass, as root |
| Process UID and GID | `setpriv`, then `awaitProcess` | Real wstunnel as 61001 |
| Inherited environment | `childEnvironment` inside `newChildCommand` | Pass |
| TLS verification | `ClientLaunch`: always `wss` and `--tls-verify-certificate`; no field turns it off | Real binary, below |
| Credential exposure | the secret only in the environment, never in argv or the record | Pass |
| Unknown ownership | `processStore.inspect`: pending, unreadable or another owner's record is Unknown | Pass (unit) |
| Cleanup not verified | `clear` refuses unless the process is proven gone; nothing here releases a reservation | Pass (unit); release is K.E |

**TLS (follow-up K.D.03)**
- `wstunnel.Adapter.ClientLaunch(Client)` builds `client --tls-verify-certificate -L udp://LISTEN:TARGET?timeout_sec=0 wss://RELAY:PORT`, with the allowlist `SSL_CERT_FILE` and `WSTUNNEL_HTTP_UPGRADE_PATH_PREFIX`.
  - The relay is a lowercase DNS name or an IP: no user, path or port.
  - Tunnel ends are IPv4, because wstunnel's bracketed IPv6 form is untested.
  - The secret is 32 to 128 URL-safe characters.
  - A test pins `Client`'s fields, so adding one needs a reason it cannot weaken TLS.
- `SSL_CERT_FILE` replaces the system roots (rustls-native-certs 0.8.5), and wstunnel reloads the file hourly. `verifyTrust` checks it like an executable and pins its digest at start. After start, only root ownership protects it.
- `TestWSTunnelTLSReal` (log 13):
  - Setup: the pinned amd64 binary, the adapter's own argv and environment, `setpriv` to 61001, a local CA, a private network and mount namespace in `egresslab-kernel`.
  - A proxy in front of the server counts connections and the ones the server answered. So each refusal comes from a live child, after a server that was still running answered it.

  | Case | Result |
  |---|---|
  | Valid chain | Echo |
  | Wrong hostname, expired certificate, untrusted CA | No echo; 5 connections each, all answered |
  | Missing authentication (another path prefix) | No echo; 20 connections, all answered |
  | Controls: the verify flag removed, for each of the three certificates | Echo, so the flag is what refuses each |
  | Trust file changed after pinning, or owned by 61001 | Refused before start |

  `/usr/local/bin` was unchanged and nothing was left behind.

**Recovery on disk (follow-up K.D.05)**
- `processStore`'s folder must be owner-only; the helper opens `RelayStoreDir` (see "Relay account, store and restart"). It keeps one file per lab and role, `<lab>.<role>.json`, version 1:
  - owner: profile, lab, generation, role;
  - the executable's device and inode;
  - boot ID, PID and start time.
  
  It holds no credential.
- `reserve` publishes a pending record before start, by hard link, so it never replaces anything.
- `commit` replaces only this owner's pending record, then reads it back.
- `start` runs reserve, `startChild` and commit. It removes the pending record only after `startChild`'s own error, which leaves no process, or after a failed commit once the child is reaped. Otherwise the record stays pending and the lab reads Unknown.
- The folder is `/var/lib/egresslab/transport`, made by provisioning (see "Relay account, store and restart").
- `clear` removes a record only when its process is proven gone.
- `inspect`:
  - no record: Absent;
  - pending, unreadable or another owner's record: Unknown, so the lab is quarantined;
  - otherwise `classifyProcess`, which uses boot ID, PID and start time, never the PID alone.
- A process proven gone does not prove its sockets or rules are gone. `clear`'s caller checks those first.
- The file helpers repeat the agent's private-file rules: one for M to merge.

**Follow-up checks**
- In `egresslab-kernel` (WSL 6.6, Go 1.26.11) as root, on the final tree (log 14), all pass:
  - `go mod verify`, `go vet`, `go test` and `-race`;
  - `-race -count=50` on `transport`;
  - the verifier's 17 tests, none skipped.
- The root tests ran there, beside the paused RC helper, not in a separate guest.
- As uid 61010, without root or groups as in CI (log 16): the race-built test binaries and the verifier's tests pass, and the root and real-binary tests skip.
- On Windows: `go vet` passes for the six CI targets, and the verifier's tests pass with 2 skipped.
- Mutants (logs 07, 12, 15): 36 applied, 32 fail a test. A mutant that only broke the build was rewritten and not counted. The four survivors are backstops:
  - in `verifyTrust`: `O_NOFOLLOW`, since the chain refuses a link first, and the `lstat` repeated after reading;
  - in the store: the trailing-JSON check, which strictjson's `json.Valid` already covers, and the readback.
- Two test bugs were found by surviving mutants and fixed: a slice aliased by `append`, which broke later cases' JSON, and a zero-size contiguous member.

Deviations from the guide:
- Every limit is a named constant. Since the follow-up, short comments mark the rules that are not obvious.
- Follow-up: `newChildCommand` returns a `childCommand`, not an `*exec.Cmd`, so code outside the package cannot pass `startChild` a hand-built command. It keeps the guide's six parameters.
- `startChild` also refuses a command from `exec.CommandContext`: the guide's lifetime rule, enforced.
- The child records its identity before `Wait`. Its grace starts at `childStopGrace`; tests shorten it.
- `CheckWorkerIdentity` wraps `ErrPrivileged` with a reason, like the rest of the package, and checks the IDs in a fixed order.
- The lifecycle tests add cancel before and during Start, the Inspect cases after Verify, retirement refusals, a nil instance and cause hiding to the guide's three.
- `transport` does not import `agent`, which would make a cycle once K.E wires it. So it parses `/proc/<pid>/stat` itself, beside `agent`'s `parseProcStatStart`: one for M to merge.

Checks:
- macOS with Go 1.26.11:
  - `gofmt`; `go vet` for the six CI targets;
  - the two packages' tests, also with `-race` 50 times;
  - the network agent's `go test` and `-race`.
- Disposable guest `egresslab-kd` with Go 1.26.11, deleted afterwards:
  - Ubuntu 24.04, `6.8.0-147-generic` aarch64, 4 KiB pages;
  - no host mount, no port forwarding.
- In the guest:
  - as the normal user:
    - `gofmt` and `go vet ./...`;
    - the two packages with `-v`, where the three root tests show as skipped, and with `-race` 50 times;
  - as root:
    - the compiled test binary with `-test.v`, where the three root tests run and pass;
    - its race build 50 times;
  - the network agent's `go test` and `-race` pass with umask 022.
- With the guest's default umask 002, three `agent` tests of `findExecutable` fail on their own group-writable temporary directories. This comes from the environment, on unchanged code: they pass under 022 and fail under 002.
- Mutations: 14 of 15 fail a test, three of them run as root. The survivor is a backstop, a parent that is not a directory: on Linux that is a symlink, always mode 0777, so the writable check refuses it first.

Open for K.E:
- done on 2026-12-12: a dedicated system user created by the installer and passed to the helper, distinct from the probe's;
- the namespace the child runs in, and the relay's underlay pinned by `meta skuid`;
- the lab's lock around `processStore`. Done on 2026-12-12: the store on disk, and a helper start that retires what a crash left, keeps a slot it cannot prove empty held, and never signals by a stored PID alone;
- socket and firewall evidence in Verify and Inspect;
- fail-closed and no-fallback checks on the route;
- a `ManagedInstance` for wstunnel, once a candidate is accepted.

## Multi-hop transport integration (K.E)

Started on 2026-12-11 on `336d9fb`, from the owner's K.E guide: the transport-independent part only. The managed wstunnel adapter stays disabled until a candidate meets the conditions (see "Disposition at 11.1.0"), so K.E is not closed and no step is added.

| Step | Implemented | Status |
|---|---|---|
| K.E.01 Per-hop model | `route.go`: `RoutePlan` holds a topology (`single_hop`, `double_hop`) and the entry and exit `Config`. `Validate` resolves each hop under its role; `RequireDirect` is the gate for the direct-only backend | Implemented |
| K.E.02 Single hop | `ConnectStage` keeps its signature and passes `DirectSingleHopPlan()` to an unexported `connectStageWithPlan`, which checks the gate before the namespace, the vault or the kernel | Admission only |
| K.E.03 Double-hop entry | `ConnectRouteStage` likewise, with `DirectDoubleHopPlan()` | Admission only |
| K.E.04 Combined verification | Recorded below; the retirement condition is `RetireRoute` | Retirement contract implemented; combined verification pending |
| K.E.05 MTU and resources | Recorded below; no code | Pending |
| K.E.06 Mixed-topology regression | The direct paths' tests and the refusals below | Direct regression passes; live mixed tests pending |

- `RequireDirect` exists because a registered adapter is not one the backend can run. Should wstunnel be registered before its integration, `Validate` would pass and the direct backend would still refuse it, rather than build a relay route as a direct one.
- The registry the backend uses is `NewRegistry()`, `direct` only. Nothing else changed:
  - `connectKernelLocked`, `planManagedVPNTunnel`;
  - endpoint validation, firewall rules, the direct MTU (`managedUnderlayOverhead` 80, `managedMinimumMTU` 576);
  - helper IPC signatures, the controller's stored configuration (K.G).

| Entry | Exit | Result |
|---|---|---|
| direct | — | Supported |
| direct | direct | Supported |
| wstunnel | — | Refused (`ErrUnsupportedAdapter`) |
| wstunnel | direct | Refused |
| direct | wstunnel | Refused |
| wstunnel | wstunnel | Refused |

A direct plan under the other topology is refused with `ErrInvalidRoutePlan`.

**Combined verification (K.E.04)**

`verifyRouteLocked` remains the direct double-hop contract: the entry tunnel, the exit path, then the exit tunnel. A managed transport adds evidence, never booleans a function is handed:
- transport ownership (profile, lab, generation, role);
- process identity (the instance and its executable);
- a resource inventory with nothing unknown;
- each WireGuard hop verified;
- the route's entry and exit as configured;
- egress from several sources;
- a valid reservation hold;
- a lease still authorized.

Transport retirement is a condition of `retireRouteLocked` (see "Final managed runtime review"). Without its evidence, the route stays faulted and the reservation held. Wiring a relay's instance into a route waits for a managed adapter.

**MTU and resources (K.E.05)**
- The direct MTU is derived from the real path and unchanged.
- A relay's WireGuard MTU is never taken from a loopback device or from K.C's loopback echo.

| Route | WireGuard slots | Managed processes |
|---|---|---|
| Single-hop direct | 1 | 0 |
| Double-hop direct | 2 | 0 |
| Single-hop relay | 1 | 1 |
| Double-hop relay | 2 | 1 |

The relay rows are the expected resource model, not an accepted capacity policy. K.F replaces the managed-process column with relay hops, which are not processes. The limit on transport instances waits for benchmarks of a working candidate; no subprocess counts as a tunnel slot before then.

| Item | After K.E's code |
|---|---|
| Per-hop model | Implemented |
| Single-hop admission | Implemented |
| Double-hop admission | Implemented |
| Direct regression | Passes |
| Managed adapter integration | Blocked: no accepted candidate |
| Transport resource inventory | Record plus tag scan; the helper's start pass uses them, no route yet (see "Managed process") |
| Persistent ownership marker | Process record store and slot tag; the same |
| Route retirement contract | Implemented, tested with fakes |
| Combined live verification | Pending |
| Relay MTU | Pending |
| Mixed-topology live tests | Pending |

Deviations from the guide:
- No comments in new code.
- `ConnectStage` keeps its existing lock comment.
- The tests reuse `transport_test.go`'s `fakeAdapter` instead of a second fake.
- Added tests:
  - a direct plan under the other topology;
  - a direct plan reaching the existing namespace check;
  - both relays;
  - a registered relay that declares the exit hop;
  - a nil registry.

Checks: no live run (the guide needs none).
- macOS with Go 1.26.11:
  - `gofmt`; `go vet` for the six CI targets;
  - the transport tests, also with `-race` 50 times;
  - the agent package;
  - the network agent's `go test` and `-race`.
- The Linux-only agent tests first run in CI.
- Mutations: 10 of 10 fail a test:
  - either gate removed, or moved after the vault call;
  - `RequireDirect` replaced by `Validate` at either call;
  - the topology swapped at either call;
  - either `IsDirect` check removed;
  - a single-hop plan with an exit accepted.
- While no relay is registered, the agent tests cannot reach the gate's `IsDirect` checks; the transport tests cover them with a registered fake.

**Managed process (2026-12-12)**

From the owner's K.D review guide, which numbers K.E differently:

| Guide step | Earlier step | Status |
|---|---|---|
| K.E.01 Route plan and admission | K.E.01 to K.E.03 | Done |
| K.E.02 Runtime ownership | none | `managed_linux.go`; relay account and store provisioned |
| K.E.03 Managed lifecycle | none | `PrepareAndStart` and `Retire` over the instance; no route calls them yet |
| K.E.04 Resource verification | K.E.04 | The record plus a scan of the relay account |
| K.E.05 Crash recovery and cleanup | none | Adoption, `recoverSlot` and the helper's start pass |
| K.E.06 Integration regression | K.E.06 | WSL with fake processes; live mixed routes pending |

- `managedProcess` is the `ManagedInstance` of one relay process, over an opened store. It never creates the store.
  - Without its own child handle, only an adopted instance (after a helper restart) signals anything. With a child handle, a record naming another process, or a pending one, stops nothing. An unreadable record still lets the child be stopped.
  - Signals go through `pidfd_send_signal` on the `/proc/<pid>` descriptor, so a reused PID is never hit.
  - `Prepare` refuses an occupied slot with `ErrSlotOccupied`. `PrepareAndStart` then returns it with retirement unconfirmed, without retiring, so the holder is untouched and the reservation stays held.
- Every child carries `EGRESSLAB_TRANSPORT_SLOT=<lab>.<role>.<generation>.<profile>`, and its descendants inherit it.
  - The scan reads `status` and `environ` of the relay account's processes, by any of their uids or gids. A process it cannot read, or one without a valid tag, fails the scan before anything is signalled. A zombie with one thread holds nothing and is skipped. `/proc` hides a zombie's environment, so a zombie leader whose other threads still run fails the scan. That state, and an empty environment inside `execve` or exit, is read again for up to 50 ms first.
  - `Inspect` is the record's state, only ever made worse by the scan.
  - `Stop` ends every process with the exact tag, then the recorded one, then removes the record. A pending record goes only once its writer is proven gone, and the scan runs after that check.
- `recoverSlot`, in one pass, ends processes tagged for an owner whose record is lost, then the record's owner under that owner, then requires Absent. A pending record whose writer runs stops it first, with `ErrRecordLive`.
- Wired since the relay decisions: the installer's account and store, and the helper's start pass. Not wired: registry and agent.

| Case | Result |
|---|---|
| Crash before reserve | No record, no tag: Absent |
| Crash after reserve, before start | Pending: Unknown. Once its writer is gone, an adopting stop finds no tag and removes the record |
| Crash after start, before commit | Pending, with a tagged orphan: Unknown. Once its writer is gone, an adopting stop ends the orphan and removes the record |
| Pending record, writer still running | Unknown and kept, however old; nothing in the slot is signalled |
| Process of the relay account without a valid tag | Unknown for every slot; nothing is signalled |
| Crash after commit | Present. The next helper start retires it; a start over it before then is refused untouched |
| Unreaped zombie | Present; the stop stays unconfirmed until the reap |
| Record lost, orphan alive | Present by its tag. A fresh start is refused; an adopting stop ends it |
| Child gone, grandchild holding a socket | Present by its tag until a stop ends it |
| Cannot start | Absent, no record |
| Store removed during start | Child stopped; Unknown; retirement unconfirmed |
| Stop past its deadline | Present, record kept. A second stop converges, with or without the handle |
| Another generation | The newer start is refused and the older child untouched; `recoverSlot` retires it, then the newer starts |
| Another generation, record lost | Unknown by tag; `recoverSlot` works from the tag |
| Corrupt record | Unknown; start refused; retirement unconfirmed |
| Two starts of one owner | One wins; the loser touches nothing |
| Controller restart | Nothing at this layer |

- The reservation stays held: proven at `Retire`, which is unconfirmed whenever the slot is not Absent, and `retireRouteLocked` requires it for every relay hop.
- Limits, accepted for now:
  - one scan is not atomic. `Stop` repeats it until a pass finds nothing;
  - a process exiting releases its environment just before its files;
  - `pidfd_send_signal` is syscall 424, from the amd64 and generic tables. Another architecture gets ENOSYS, and the stop stays unconfirmed;
  - Go's `Pdeathsig` follows the forking thread. A start from a goroutine locked to a thread that then exits kills a child not yet dropped: the start fails, the proof holds.
- Tests:
  - each test has its own owner, so the tagged children of runs side by side stay apart. The `RetireAll` tests end every tagged process of their uid, so they skip when one already runs. As root, the untagged processes some tests start as the dedicated test IDs make a concurrent root run's strict scans read Unknown: root runs go one at a time;
  - a test that runs the test binary as the child uses its own account, which other processes share, so its scan sets `shared` and skips untagged processes. The strict rule is tested on a fake `/proc`, and as root with the dedicated test IDs;
  - a test skips when a process of its uid cannot be read, as under a non-dumpable session process. The scan then needs a uid used only by relays;
  - race-built children run with `GORACE=atexit_sleep_ms=0`, or each normal exit costs a second.

Checks, WSL `egresslab-kernel` (kernel 6.6, Go 1.26.11), on copies of the working tree:
- probes: `pidfd_send_signal` (424 in both header tables) works on a `/proc/<pid>` descriptor; the tag survives `setpriv` and reaches a forked grandchild; a zombie's `environ` is root's and empty, with `Threads` 1, and 2 for a leader that exited while a thread runs;
- as root: `go mod verify`, `go vet ./...`, `go test -count=1 ./...`, `go test -race -count=1 ./...`, `go test -race -count=50 ./internal/transport/...` (374 s) all pass;
- as uid 61010: the transport tests pass; root-only and real-binary tests skip;
- the real wstunnel TLS run through the instance: the 8 cases and the changed trust file as before, no process left, `/usr/local/bin` unchanged;
- mutations: K.E 15 of 17 fail a test. The two survivors are `stopRecorded`'s waits, behind the tag scan and `clear`'s own check. The K.D fixes: 8 of 10; the first start-time comparison is equivalent to the second read, and the folder re-check has no test;
- Windows: `go vet` for the six CI targets; the transport tests.
- After a second review: `Stop` stops the child even when the record cannot be read; with a child it leaves any pending record or one naming another process. The child command gains `Pdeathsig`, and `PrepareAndStart` returns `ErrSlotOccupied` too. On that tree the non-root run, and as root `go mod verify`, `go vet`, `go test` and `-race -count=1`, pass. The `-race -count=50` run, the real TLS run and the mutations were rerun on the final tree; see the relay checks below.

**Relay account, store and restart (2026-12-12)**

The owner left four choices to this step:
- Account: `prepare-provisioning` creates `egresslab-relay` with the other workers, under the same rules. The helper takes it as `-relay-uid` and `-relay-gid`, distinct from the agent, probe and proxy IDs. A used runtime keeps its review path.
- Store: `prepare-provisioning` creates `/var/lib/egresslab/transport` (root, 0700) and keeps a safe one that exists. It refuses an unsafe one before any account is made, and recovery status does too. The helper only opens it; a missing or unsafe store refuses a start with the relay flags.
  - On disk, not tmpfs: a `/run` folder would need making at every boot, and a restart could not tell that from one removed.
  - A record of an earlier boot or helper is Absent by proof (boot ID, PID, start time). Under WSL the boot ID is the VM's, shared by distros and kept across `wsl --terminate`; PID and start time still decide.
  - Uninstall keeps it with the other data.
- Restart: retire. A relay outlives its helper without its route's configuration, generation, health stream or child handle.
  - Once the helper holds its socket, so no other helper runs, `RetireAll` retires every slot found by record file or by tag, before any request. It runs under the signal context, so a stop during the pass still removes the socket; requests wait meanwhile.
  - A slot it cannot prove empty stays held and is logged, and `Prepare` refuses it until a later start: a corrupt record, an unreadable process, a pending record whose writer runs, a process of the account without a valid tag. A file that is not a record is reported and kept; a write's temporary file is removed, only if regular and only while the path, checked before and after the listing, still names the held folder.
  - Only `load` takes an owner that names just the slot; `inspect`, `clear` and `abandon` refuse one.
- Tag: kept. It stores nothing, so it is no registry, and only it finds a relay whose record is pending or lost, or a descendant.

Without the relay flags the helper is unchanged, as in `wsl-root.sh` and the documented commands, except for a warning when the store holds anything. Still open: the registry adapter and the agent's connect paths. The installer's check for running relays came with the review below.

Checks, WSL `egresslab-kernel`, on copies of the working tree, after two independent reviews whose findings were fixed:
- as root: `go mod verify`, `go vet ./...`, `go test -count=1 ./...`, `go test -race -count=1 ./...` and `go test -race -count=50 ./internal/transport/...` (505 s) pass;
- as uid 61010: the transport and helper tests and the installer, uninstall, maintenance and release-verifier tests pass; root-only and real-binary tests skip;
- the real wstunnel TLS run: the 8 cases and the changed trust file pass, no process left, `/usr/local/bin` unchanged;
- mutations: relay 21 of 22, K.E 17 of 19, store 12 of 14, K.D fixes 8 of 10. The relay survivor weakens `recoverSlot`'s final emptiness check, which no test reaches on its own: a backstop. The others are the backstops listed above. A K.E survivor showed `stored.pending() ||` in `Stop` redundant, since a pending record names no process: removed;
- Windows: `go vet` for the six CI targets; the transport tests;
- not tested here: `run`'s order (store, socket, signal context, pass) and a real helper started with `-relay-uid`. The live acceptance in "Managed runtime review" covers both.

**Managed runtime review (2026-12-12)**

From the owner's review of `c1d3b05`:
- Pending record: the 5 s wait is gone; age proves nothing. A record names its writer (boot ID, PID, start time; record version 2), and a pending one is removed only once that writer is proven gone, after which the scan runs. No version-1 record exists outside tests: no helper had started a relay.
  - Why the order holds: every child the writer started dies with it while still root: Go sets `Pdeathsig` in the child after `fork` and rechecks its parent, and the signal survives the `execve` into `setpriv`, which the launcher accepts only without a set-ID bit or file capability. After that the kernel clears it only when the effective or filesystem uid or gid changes, or permitted capabilities grow, and each of those leaves an ID the scan matches in one of the four `Uid` or `Gid` fields. util-linux 2.37.2 `setpriv` changes the uid first (strace: `capset`, `setresuid`, `setresgid`, `setgroups`).
- Relay account: the scan is strict. A process with any of the account's uids or gids and no valid tag fails it, so every slot is Unknown and nothing is signalled. `OpenRelayStore` takes the GID too.
- Store: it holds its folder from open (`O_DIRECTORY|O_NOFOLLOW`). Every access checks that the path still names that folder, before and after, so a folder removed, renamed, replaced or turned into a symlink is Unknown, and a write or removal into one fails.
- Installer: both process checks, so every maintenance path, refuse while any process has the relay account's uid or gid in `status`; without the account the check does nothing.

| Case | State |
|---|---|
| Own tag | Present |
| Another generation of the slot | Unknown |
| Account process, no tag or an invalid one | Unknown, every slot |
| Process inventory unreadable | Unknown |
| Store deleted, renamed, replaced or a symlink | Unknown |
| Store valid and empty, nothing of the account running | Absent |

Review findings, fixed: a zombie leader whose threads are exiting is read again before it fails the scan; tests for the writer check before the scan (a live writer's tagged child is not signalled; a crashed writer's record is kept while an untagged process runs); the installer reads `status` as ASCII, since a name cut at 15 bytes may end inside a character.

Limits:
- the folder check is by path around each access, so a root process renaming the folder away and back between the two checks is not seen. Doing all record I/O through an `os.Root` would close it; deferred to M, which merges these file rules with the agent's;
- a folder swapped while no store is open cannot be told apart; the account scan still finds every relay process;
- the strict rule needs an account only relays use. The non-root tests run children as their own uid and set `shared`; the strict rule is tested on a fake `/proc` and as root.

Live helper acceptance, WSL `egresslab-kernel` (kernel 6.6, util-linux 2.37.2):
- Guest: a chroot with its own `/etc` (no EgressLab accounts, new machine ID), `/var`, `/run` and `/tmp`, in private mount, PID and network namespaces. `/usr` is read-only, with `/usr/local/bin` replaced. The running lab's helper, its root-namespace table and other distros were untouched (checked before and after).
- Releases `v0.3.0-keaf.1` and `.2` were built from the working tree. The relay stand-in is the transport test binary, started through `setpriv` as `egresslab-relay`, and nothing else ran as that account.
- All 80 checks passed.

| Row | Result |
|---|---|
| 01 Fresh provisioning | `egresslab-relay` (nologin, own group) and an empty root 0700 store |
| 02 Second provisioning | Store, record (inode, digest) and accounts unchanged |
| 03 Relay IDs | Root, the agent's UID or GID, a UID or GID alone, a UID past 32 bits: refused, no socket |
| 04 Store missing, 0755, a symlink, another owner | Helper refused; a missing store is not recreated |
| 05 Two helpers at once | One listens and retires the orphan; the other's whole log is the socket's "already exists" line, and the socket comes before the pass |
| 06 Restart | A relay left between two starts is retired. A killed helper's socket refuses a start until `recover-stale-socket --approve` |
| 07 Crash before commit | Crashed writers' records removed and the uncommitted relay retired; a year-old record of a live writer held until that writer died |
| 08 Crash after commit | The recorded relay retired, record removed |
| 09 Unknown ownership | An untagged process, one with an invalid tag, and one with only the relay GID: every slot held, none signalled; retired once they were stopped by hand |
| 10 Relay ignoring SIGTERM | SIGKILL after the 2 s grace (start 2.2 s); the 40 s pass bound has unit tests only |
| 11 Maintenance with a relay running | Upgrade and provisioning refused with its PID, nothing changed; once stopped, only the reservation gate refused |
| 12 Direct regression | `ping` and `helper-info` as the agent against a helper started with the relay flags; no live tunnel in the guest |

Checks on the final tree, after an independent review whose findings were fixed or listed above:
- as root: `go mod verify`, `go vet ./...`, `go test -count=1 ./...`, `go test -race -count=1 ./...` and `go test -race -count=50 ./internal/transport/...` (452 s) pass;
- `python3 -m unittest discover -s scripts -p 'test_*.py'` from the repository root, as uid 61010: 168 tests pass;
- as uid 61010: the transport and helper tests pass; root-only and real-binary tests skip;
- the real wstunnel TLS run: the 8 cases and the changed trust file pass, no process left, `/usr/local/bin` unchanged;
- mutations: review 19 of 19, K.E 16 of 18, store 12 of 14, K.D fixes 9 of 10, relay 17 of 18. The survivors are the backstops listed above; the folder re-check now has a test;
- Windows: `go vet` for the six CI targets; the transport tests.

**Final managed runtime review (2026-12-12)**

From the owner's review of `5702363`:
- `recoverSlot` loads the record first. A pending record whose writer runs returns `ErrRecordLive` before the scan, so nothing in the slot is signalled, of any generation. Found by source review, not reproduced: before, a tagged child of another generation was ended first.
- Route retirement: `retireRouteLocked` requires `transport.RetireRoute(ctx, plan, wireGuard, transports)`. The route keeps the plan it was admitted under and the transport of each relay hop.

| WireGuard | Managed transport | Result |
|---|---|---|
| Absent | Absent | The route is retired |
| Absent | Present or Unknown | Route kept, reservation held |
| Present or Unknown | Any | Route kept; no transport is stopped |

- A transport is Absent only by `Retire`: `Stop`, then `Inspect` Absent under its owner. A stopped process proves nothing by itself.
- Unknown also covers: a relay hop without its transport, an extra transport, one under another role, bound to another owner or to a config other than its hop's, one of another lab or generation than the route, an invalid plan, a done context.
- A direct route has no transport, so WireGuard alone decides, as before. Only direct plans are admitted, so no route holds a transport yet; the contract is tested with fake instances.
- A refused `CleanupStage` leaves the lab faulted without a retirement proof, so the controller keeps the hold.
- `Stop` runs under the topology write lock, one hop after the other, bounded by the 40 s cleanup context. Accepted until a relay is wired.
- The route keeps the profile the vault checked its stages under (`ConnectRouteStage`, `useRouteStages`), and `ownsTransports` requires each transport's profile, lab and generation to be the route's. Up to `6694e92` the route kept no profile.

From the owner's review of `497bc2f`:
- `RetireRoute` checks every relay hop before any `Stop`: an instance, the hop's role, the binding's config equal to the plan's for that hop (kind and adapter), the owner equal to the first hop's but for the role, then `RequireOwner` (profile, lab, generation, role). One mismatch stops nothing: `ErrTransportRetirementUnconfirmed`, joined with `ErrOwnershipMismatch` for another config or owner.
- So the two hops of a route share one profile, the route's.
- Test fixtures bind relay configs through test registries with fake adapters. For that, `NewRegistry` takes extra adapters, and none replaces direct. Production passes none, a test pins the agent's registry to direct, and the wstunnel adapter stays unregistered.

K.F preparation, checked without new code:
- Health states are existing errors: Healthy nil, Unhealthy `ErrTransportUnhealthy`, Unavailable `ErrTransportUnavailable`, Unknown `ErrTransportInventoryUnknown`, ownership mismatch `ErrOwnershipMismatch`. Nothing outside tests calls `CheckManagedHealth`, so Healthy grants no traffic.
- `ResourceDemand` is unchanged; no capacity limit.

Regression, WSL `egresslab-kernel`, on the code of `497bc2f`, each row as root, as uid 61010 and with `-race`; no run failed:

| Row | Tests | Passed |
|---|---|---|
| 01 Live writer protection | Live writer's slot, the restart pass over it, the writer check, crash before commit | 5 |
| 02 Concurrent lifecycle | Concurrent starts, occupied slot; route cleanup and connect waits | 2 + 4 |
| 03 Ownership mismatch | Wrong owner, health binding, another owner's record, stale handle, `RetireRoute` refusals; another route's transport | 5 + 1 |
| 04 Generation mismatch | Another generation, with its record lost; slot scan | 3 |
| 05 Managed process failure | Cannot start, rollback, failed start | 5 |
| 06 Inventory unavailable | Strict scan, unreadable records, swapped or missing store, untagged process | 8; 7 and a root-only skip as uid 61010 |
| 07 Cleanup unconfirmed | Cleanup timeout, unconfirmed cleanup, absence required, unreaped zombie | 5 |
| 08 Reservation retention | `RetireRoute` states, refusals, both relays, direct; a route kept until its transport is gone, without one, with another route's, before WireGuard | 4 + 5 |
| 09 Health cancellation | Health, done context, canceled lifecycle | 4 |
| 10 Resource accounting | `ResourceDemand` | 2 |
| 11 Direct single hop | Plan gate, direct transport; agent single-hop tests | 4 + 31, one skip (real-kernel flag) |
| 12 Direct double hop | Plan gate; agent route tests | 2 + 59 |

Rows 11 and 12 on the real kernel, in a private guest (chroot with its own mount, PID and network namespaces) inside `egresslab-kernel`, over local WireGuard peers; no provider traffic:
- On the build, `TestManagedTunnelRegistryRealKernel` (two single-hop tunnels), `TestManagedRouteRealKernel` (double hop) and both namespace tests pass. Nothing is left in the guest's namespaces, links, rules or tables.
- timesyncd was running in the distro again, fighting the VM's chronyd: a step of +1.4 to +2.2 s every ~34 s. `TestManagedRouteRealKernel` alternated with main: on the final code main failed 0 of 20 runs and the build 2 of 20; before the review fixes, 0 of 4 and 2 of 4, plus one failure in a run alone. Every failure is the agent refusing evidence across a step (`WALL_CLOCK_STEPPED`). Where the sampler ran, it logged a step at that moment, at offsets both binaries also passed through. One failure came before any route was retired, and the change touches no clock or probe code. Still, 0 of 24 against 4 of 24 is borderline (one-sided Fisher p ≈ 0.05), so it was left open.
- Rerun with a quiet clock (timesyncd stopped for the run, then started again; no step logged in its 20 minutes): `5702363` failed 0 of 20 and `6694e92` 0 of 20, nothing left behind. The verification is unchanged. So the earlier failures follow the clock steps, not the change.
- The guest root is bind-mounted on itself and gets a read-only cgroup2: `ip netns exec` and `ss` need them.

Checks on the final tree:
- as root: `go mod verify`, `go vet ./...`, `go test -count=1 ./...`, `go test -race -count=1 ./...` and `go test -race -count=50 ./internal/transport/...` (360 s) pass;
- as uid 61010: the transport, helper, installer, uninstall, maintenance and release-verifier tests pass; the owner's `unittest` command, 168 tests;
- mutations: this round 16 of 17. The survivor takes the route's WireGuard as Absent: a backstop, since the removal reaches retirement only after proving both links gone. K.E 16 of 18, relay 17 of 18, review 19 of 19; the survivors are the backstops listed above;
- Windows: `gofmt`, `go vet` for the six CI targets, the agent, transport and helper IPC tests.

## Monitoring, recovery and capacity (K.F)

Started on 2026-12-11 on `6b14bf2`, from the owner's K.F guide.
- The existing route monitor, controller recovery and proxy stream capacity are reused, not duplicated: no transport monitor goroutine, recovery manager, capacity manager, semaphore or limit.
- The reservation journal, the monitor, controller recovery and stream capacity are unchanged.
- K.F is not closed.

| Step | Implemented | Status |
|---|---|---|
| K.F.01 Health model | `health.go`: `CheckManagedHealth` | Implemented, unwired |
| K.F.02 Monitor contract | Recorded below; no code | Pending a managed instance |
| K.F.03 Failure classification | `failure.go`: `ClassifyFailure`; no IPC codes (K.G) | Implemented, unwired |
| K.F.04 Full-route recovery | Recorded below; no controller change | Pending K.G's signed transport configuration |
| K.F.05 Resource accounting | `resources.go`: `RoutePlan.ResourceDemand` | Implemented, unwired |
| K.F.06 Regression | Unit tests, mutations, the 12 rows below | Unit level; the acceptance matrix is pending |

**Health (K.F.01)**

`CheckManagedHealth` checks the resources of one instance against the binding the caller expects.
- It holds no state, grants no traffic authorization and never restarts anything. Health is re-checked against the right generation each time, never stored as a flag.
- The caller holds the route's existing lifecycle guard.
- An adapter's own error never comes back, since it may carry a credential or configuration.

| Observation | Result |
|---|---|
| The expected binding has an invalid owner, is direct, or has an invalid relay config | `ErrInvalidConfig` |
| No instance | `ErrTransportUnavailable` |
| The instance's binding differs (generation, role, adapter) | `ErrOwnershipMismatch`; Health and Inspect are not called |
| Health fails | `ErrTransportUnhealthy`; Inspect is not called |
| Inventory unreadable or state unknown | `ErrTransportInventoryUnknown` |
| Resources absent | `ErrTransportUnavailable` |
| The observed owner or the binding changes during inspection | `ErrOwnershipMismatch` |
| Context canceled or expired at any point | The context's error, never a transport failure |
| Present, with the expected owner and binding | `nil`, for the transport part only |

**Monitor contract (K.F.02)**

The existing monitors stay the only ones:
- `agent/managed_route_monitor.go`. Its `ProbeMonitoredRouteExit` checks that both hops are tracked and complete, that the route generation matches on the route and both hops, and that neither hop is unusable. It then observes the exit's sticky IPv4.
- `helperipc/route_monitor.go` and `egress_monitor*.go`.

Transport health is one more check inside them. It replaces neither WireGuard nor egress verification.

| Route | Added check |
|---|---|
| Direct single-hop, direct double-hop | None |
| Managed single-hop | Transport health |
| Managed double-hop | Entry transport health |

The integration point waits for a managed instance and its inventory. No `transportHealthy` field stands in for a verification that has not happened.

**Failure classification (K.F.03)**

`failure.go`: `ClassifyFailure` gives an error its class, and `Action` the handling. Nothing calls it yet; public IPC codes are K.G's.

| Error | Class | Handling |
|---|---|---|
| `ErrTransportPrepare`, `ErrTransportStart` | Startup failure | Roll back |
| `ErrTransportVerify` | Verification failure | Roll back |
| `ErrTransportUnavailable` | Unavailable | Fault the route |
| `ErrTransportUnhealthy` | Unhealthy | Fault the route |
| `ErrTransportInventoryUnknown` | Unknown | Quarantine |
| `ErrOwnershipMismatch` | Ownership conflict | Quarantine |
| `ErrSlotOccupied` | Resource conflict | Refuse |
| `ErrTransportRetirementUnconfirmed` | Uncertain retirement | Keep the reservation |
| `ErrUnsupportedAdapter`, `ErrUnsupportedRole`, `ErrInvalidConfig`, `ErrInvalidRoutePlan` | Configuration | Refuse |
| `context.Canceled` | Cancellation | None: not a transport failure |
| `context.DeadlineExceeded` | Deadline | None: resources are not concluded gone |
| Anything else, `ErrInvalidOwner` included | Unknown | Quarantine |

- Through wrapping and `errors.Join`, every part counts and the most cautious class wins: keeping the reservation, then ownership, unknown, unavailable, unhealthy, resource conflict, verification, startup, configuration, deadline, cancellation. A cancellation joined with an unconfirmed retirement keeps the reservation.
- An occupied slot ranks above startup, so it is never rolled back, which would end its holder. `PrepareAndStart` and `RetireRoute` join their conflicts and mismatches with an unconfirmed retirement, so what they return keeps the reservation.
- A part it does not know, or a wrapper of nothing, makes the whole error Unknown. An error that reports a sentinel through its own `Is`, as `net`'s timeouts do, counts as that sentinel, and what it wraps still counts.
- A class without a handling is quarantined.
- Only errors of the lifecycle functions are classified. The Linux process store's own errors (`ErrRecordLive`, `ErrChildStopUnconfirmed`) reach it only inside `ErrTransportRetirementUnconfirmed`; alone they are Unknown.

**Full-route recovery (K.F.04)**

`controller/internal/labops/route_rebuild.go` already does what recovery needs; no transport recovery manager is added. Read from the source, its checks are:
- the approved stages are still valid, compatible and the same;
- the previous reservation, runtime, helper epoch and binding are unchanged;
- the lab is the faulted double-hop route;
- it releases the previous hold. Unless the release reports that hold's generation retired, it stops with `ErrRouteRebuildRetirementUnconfirmed`, and the stop says the hold was released;
- it checks that the profile holds nothing else and deletes the old lab;
- it reserves again under the same-IP policy.

With managed transport, a recovery keeps the route as approved:

| Attribute | Requirement |
|---|---|
| Profile, topology, adapter, hop role, authorized configuration | Unchanged |
| Stage identity | Verified again |
| Generation | New |
| Egress IP | The current same-IP policy |
| Reservation | The current authority contract |

K.G binds the sensitive transport settings and their digest into the authorization; an equal `AdapterID` alone does not show an unchanged configuration. The controller is unchanged in K.F: there is no stored transport configuration or signed contract yet.

Forbidden:
- a failed transport switching to direct;
- a restart without route verification;
- unknown resources releasing the reservation;
- a replacement route published before the old generation is retired.

The recovery conditions hold where they are enforced today; no recovery manager is added:

| Condition | Held by |
|---|---|
| An old generation is never overwritten | A connect makes a new generation (`newManagedTunnelGeneration`), and probes and the monitor refuse another (`ErrManagedTunnelGenerationMismatch`). A newer generation can neither start over an older process nor retire it; only `recoverSlot` does (`TestManagedProcessOtherGeneration`) |
| No release while retirement is unconfirmed | `retireRouteLocked` with `RetireRoute` (`TestRouteRetirement*`); a refused `CleanupStage` faults the lab without a retirement proof |
| No restart while ownership is unknown | Nothing outside tests calls `PrepareAndStart`, so nothing restarts a transport. Unknown inventory and ownership conflicts are classified Quarantine; the strict scan holds every slot for an untagged process (`TestRelayStoreHoldsEverySlotForAnUntaggedProcess`) |
| No change to the authorized configuration | `RetireRoute` requires each binding's config to be the plan's; the controller's rebuild stops when an approved stage changed (`checkRebuildStage`) |
| No traffic from process health alone | Nothing outside tests calls `CheckManagedHealth` |

**Resources (K.F.05)**

`ResourceDemand` is a plan's logical requirement, not acquired capacity or measured use. Relay hops are not processes: an implementation may own more than one subprocess.

| Route | WireGuard slots | Relay hops |
|---|---|---|
| Single-hop direct | 1 | 0 |
| Double-hop direct | 2 | 0 |
| Single-hop relay | 1 | 1 |
| Double-hop, entry relay | 2 | 1 |

The relay rows are tested only with a test registry. The tests also check the arithmetic for an exit relay (2 and 1) and two relays (2 and 2); neither route is supported.

Proxy streams (`helperipc/proxy_capacity.go`, 32 in all) are unchanged; checked against `proxyCapacityShares`:

| Tunnel slots | Reserved per profile | Shared burst | Max per profile |
|---|---|---|---|
| 1 | 32 | 0 | 32 |
| 2 | 8 | 16 | 24 |
| 4 | 4 | 16 | 20 |
| 8 | 2 | 16 | 18 |

| Resource | Accounting |
|---|---|
| WireGuard tunnel slots, lab and hop namespaces, proxy streams | Existing |
| Transport instances, managed processes | New, pending |
| File descriptors, memory, CPU | Measured |

The limit on transport instances comes from benchmarks once a candidate runs safely. No limit is chosen and no semaphore is added without a production caller.

**Acceptance matrix (pending a managed instance)**

| Test | Required result |
|---|---|
| Health concurrent with Stop | A retired instance is not used |
| Health concurrent with recovery | No observation of an old generation is applied |
| Health context timeout | No healthy state published |
| Process dies after a health check | The route's authorization is still checked |
| Recovery changing the transport, or its configuration | Refused |
| Retirement unconfirmed | The reservation is kept |
| Concurrent resource admission | Capacity not exceeded |
| Cleanup fails | Capacity not released early |
| Recovery while old streams remain | Current stream accounting preserved |
| Direct regression | Unchanged behaviour |

`go test -race` alone does not pass these. They need deterministic interleavings that force each operation onto the lifecycle boundary in question. Only the direct regression runs now.

Deviations from the guide:
- No comments in new code.
- `lifecycleFake` gains a health error, hooks inside Health and Inspect and a Health count, in place of a wrapping `healthFake`.
- `testManagedRegistry` is shared with K.E's route tests, plus an exit-capable test registry.
- Two existing test files changed (`lifecycle_test.go`, `route_test.go`); the guide names four new files only.
- The guide's tests are folded into tables:
  - `TestManagedHealthWrongBinding` is now `TestManagedHealthRefusesExpectedBinding`;
  - `TestManagedHealthCanceled` is now `TestManagedHealthContextDone`;
  - the two refusal tests are now `TestResourceDemandRefusals`.
- Added tests:
  - cancellation before the call and during Health, failing Health and Inspect;
  - a binding changed during Inspect;
  - the expected-binding refusals: invalid owner, direct, a relay without an adapter or named direct, another adapter or role;
  - no instance;
  - call ordering: no Inspect after a failed Health, no Health for a wrong binding;
  - an empty plan and a missing registry.

Checks, on macOS with Go 1.26.11 and no guest, since nothing runs a transport:
- `gofmt`; `go vet` for the six CI targets;
- the transport tests with `-v`: 124 subtests and tests pass on macOS, where the Linux-only files are not built;
- `-race` 50 times;
- `helperipc` and `agent`;
- the network agent's `go test` and `-race`;
- the controller's `go vet` and `go test`, with a scratch `EGRESSLAB_DATA_DIR`.

Mutations: 20 of 20 fail a test.
- In `health.go`, each removed check or guard, each raw error returned, and absent or unknown accepted.
- In `resources.go`, the validation and each count.

**Binding checks and classification (2026-12-12)**

From the owner's review of `497bc2f`: binding checks in `RetireRoute` (see "Final managed runtime review") and K.F.03. No framework, manager or goroutine added.

Regression, WSL `egresslab-kernel`, on the final tree, each row as root, as uid 61010 and with `-race`; no run failed:

| Row | Tests | Passed |
|---|---|---|
| 01 Binding configuration mismatch | Retirement bound to direct, hop by hop; health against a direct binding | 3 |
| 02 Adapter mismatch | Bound to another adapter, a plan of another adapter, health, registry; direct kept in `NewRegistry`; the agent's registry direct only | 5 + 1 |
| 03 Profile mismatch | Another profile claimed, bound, or in the binding only; lifecycle | 3 |
| 04 Generation mismatch | The same for generation and lab; lifecycle, health, another generation's process; another route's transport | 6 + 1 |
| 05 Invalid binding stops nothing | Every invalid hop, entry or exit, with no `Stop` on either; no transport stopped before WireGuard | 2 + 2 |
| 06 Cancellation with failed retirement | Precedence, lifecycle and health outputs (canceled before and during the call), canceled start and context, canceled retirement | 5 |
| 07 Health failure classification | Classes, real health outputs, health, done context | 4 |
| 08 Unknown inventory | Classes, health, slot scan, unreadable records, swapped store, untagged process | 6 |
| 09 Resource conflict | Classes, precedence, occupied slot, concurrent starts, resource demand | 6 |
| 10 Reservation retention | Actions; `RetireRoute` states, refusals, both relays, direct; unconfirmed cleanup, live writer; agent route retirement, vanished link | 7 + 5 |
| 11 Direct single hop | Plan gate, direct transport; agent single-hop tests | 4 + 31, one skip (real-kernel flag) |
| 12 Direct double hop | Plan gate; agent route tests | 2 + 59 |

Counts are top-level tests, transport + agent.

Rows 11 and 12 on the real kernel, in the private guest: `TestManagedTunnelRegistryRealKernel`, `TestManagedRouteRealKernel` and both namespace tests pass, with nothing left behind. One run, with timesyncd still stepping the clock; see the quiet-clock A/B above.

Checks on the final tree:
- as root: `go mod verify`, `go vet ./...`, `go test -count=1 ./...`, `go test -race -count=1 ./...` and `go test -race -count=50 ./internal/transport/...` (379 s) pass;
- as uid 61010, on the tree before the last health classification rows (test-only): the transport, helper, installer, uninstall, maintenance and release-verifier tests pass; the owner's `unittest` command, 168 tests. The real-kernel run above is on that tree too;
- mutations: binding and classification 24 of 24, among them the config, owner, role, cross-hop and order checks, the fail-closed default and an agent fixture bound to direct. Route retirement 15 of 16; the survivor is the WireGuard backstop above;
- Windows: `gofmt`, `go vet` for the six CI targets, the agent, transport and helper IPC tests;
- an independent review, three passes. Fixed: two Mediums (a class without a handling concluded nothing; an error's own class hid what it wraps) and Lows (hops of different profiles, `ErrInvalidRoutePlan` unmapped, test gaps). Left:
  - `ErrSlotOccupied` and `ErrOwnershipMismatch` never come alone from `PrepareAndStart` or `RetireRoute`, so those errors keep the reservation;
  - the Linux process store's errors are documented, not mapped;
  - a duplicate adapter ID given to `NewRegistry` replaces the earlier one.

## Controller, configuration, IPC and vault (K.G)

Started on 2026-12-11 on `751af36`, from the owner's K.G guide.
- How a transport is represented is kept apart from permission to run it: the managed backend is not finished.
- K.G.01 adds a controller model and tests. Nothing else in the controller, helper, IPC, vault, installer or desktop changes. K.G is not closed.

| Step | Implemented | Status |
|---|---|---|
| K.G.01 Per-hop route model | `control/transport_plan.go`: `HopTransport`, `TransportPlan`, `RouteDefinition.TransportPlan()` | Implemented, unwired: no JSON tags, in no stored or API struct; `SingleHop()` and `DirectDoubleHop()` unchanged |
| K.G.02 State compatibility and migration | Recorded below; invariant tests; null refused; no writer | Invariants tested; version 3 needs the desktop decoder |
| K.G.03 Transport vault | Recorded below; the direct path's checks mapped to tests | Contract only |
| K.G.04 Signed authorization | Signers unchanged; route golden vectors and signer refusals added | Direct checks tested; runtime identity unsigned; managed contract pending |
| K.G.05 Interface and capabilities | Recorded below | Interface 7 reserved, not advertised |
| K.G.06 Lifecycle and diagnostics | Recorded below; no codes registered | Pending a production operation |

**Per-hop model (K.G.01)**

| Mode | Entry | Exit |
|---|---|---|
| Single-hop direct | direct | — |
| Single-hop relay | wstunnel | — |
| Double-hop direct | direct | direct |
| Double-hop relay | wstunnel | direct |

- `TransportPlan` is the controller's counterpart of the agent's `transport.RoutePlan`.
- `Validate` accepts the four modes above. `RequireDirect` refuses a relay with `ErrTransportNotEnabled`.
- `RouteDefinition.TransportPlan()` maps the zero route and the two direct routes explicitly. It refuses a stored `wstunnel` transport with `ErrValidation` and an empty plan.
- A provider's multi-hop server is allowed with a direct entry only. The owner chose this to keep the first version's compatibility testing small; WireGuard does not require it.
- No secret belongs in `RouteDefinition`.

**State compatibility (K.G.02)**

| Version | Contents |
|---|---|
| 1 | Legacy single-hop |
| 2 | Route topology and preferred runtime (`stateVersion` writes 2 only when a profile needs it) |
| 3, proposed | Per-hop transport: `"hops": {"entry": {"kind", "adapter"}, "exit": {...}}` beside `topology`, never beside `transport` |

| Case | Handling |
|---|---|
| Version 1 or 2 loaded | Read as today. A legacy route without a transport means direct |
| Version 3 | Strict per-hop validation. Refused when a hop is missing, an adapter is unknown or the exit is a relay |
| Version 3 opened by a controller before it | Refused. `store.go` already reports `unsupported state version` for anything but 1 and 2 |
| Renaming a profile | Transport unchanged |
| A failed migration | Stored state unchanged |

- No version-3 writer is enabled, and direct profiles are not migrated just because the model exists.
- The desktop's `profile.ts` decoder refuses every route key but `topology`, `transport` and `provider_multi_hop`, so a version-3 snapshot would break the current app.
- The reader, the writer, installer compatibility and the decoder ship together.

Invariants tested before the format changes (`state_invariants_test.go`), from the owner's review of `6694e92`:

| Invariant | Test |
|---|---|
| Versions 1 and 2 still read; a load writes nothing, and a change writes the version its content needs, never a newer one | `TestStoredVersionsReadWithoutUpgrade`, `TestStateCompatibilitySeparatesStoredAndEffectiveVersions` |
| A direct profile's rename or runtime update changes that field alone; the route stays direct | `TestDirectProfileKeptByRenameAndUpdate` |
| A null, an unknown field or a repeated key is refused at the top level and in a profile, an endpoint and a route; so are per-hop `hops` and version 3 | `TestStateRefusesNullUnknownAndRepeatedFields` |
| A failed save that would take version 1 to 2 leaves the file and the store as they were | `TestFailedVersionChangeKeepsTheState` |
| The stored fields are exactly the listed ones, so none holds a credential or key | `TestStateHoldsNoSecret` |

- The reader now refuses a null anywhere, and checks the document's validity itself (`rejectNull`, `TestRejectNullRefusesInvalidJSON`). Before, a null in `tunnel_id`, `preferred_runtime_id`, `no_authentication` or either list read as absent; a null elsewhere was already refused.
- No writer since the first controller wrote a null: lists start empty and those fields are `omitempty`. The owner's `state.json` has none.

**Transport vault (K.G.03)**

No separate vault service: the WireGuard vault's rules carry over. Secrets stay with the privileged helper, bound to an identity, and never return in IPC metadata.

| Data | Storage |
|---|---|
| Topology, transport kind, adapter ID | Profile state |
| Transport stage ID | Runtime metadata |
| Sensitive transport settings, client private key | Vault |
| Configuration digest | Signed authorization |
| Process identity | Runtime ownership record |
| Egress reservation | Reservation journal V2 |

- A transport stage is bound to its profile, hop role, adapter and stage identity, and the helper checks them again on every read. A stage of profile A never serves profile B or another adapter.
- Today's WireGuard stages already bind the profile and the stage in their associated data (`egresslab/wg-vault/v1`, `wg_config_store.go`).
- Vault v1 and v2 (`docs/ARCHITECTURE.md`) are unchanged. A version 3 is designed once the real transport settings are settled.
- No generic settings map and no raw arguments.

**Signed authorization (K.G.04)**

- Signers: `lab_signer.go`, `route_signer.go`, `tunnel_signer.go`, `stage_config_signer.go` and the probe signers. The helper verifies in `helperauth/capability.go`.
- The guide notes that `LabIntent` and `helperauth.Intent` are the same signed JSON contract, with field order part of the signature; the two were not compared here.
- `ConnectTunnel` and `ConnectRouteV1` do not take a transport.
- Regression `TestDirectSignersRefuseOtherTransports`, with the signer count checked in the test body:
  - covers the ten signers that take a profile: create lab, stage config, connect tunnel, the three route signers, and the probe, multi-probe, V2 and route probes;
  - with the helper reporting `LabRouteTrafficInterface + 1`, each refuses a `wstunnel` route under both topologies, and the signer is not called;
  - the same calls with a direct route of the matching topology succeed.
- `SingleHop()` and `DirectDoubleHop()` both need `direct`; the regression fails if either stops checking it. The other gates that branch on them were read and refuse a route that is not direct:
  - `control`:
    - the reservation flow (`validAt` before the `else` branch);
    - the candidate receipt's route branch (`validateDoubleHopProbeTarget`);
    - preparation, rebuild admission and prepared lease;
  - `labops`:
    - `RequireSingleHop`, `RequireMonitoredConnectProfile`, `RequireEndpointProfile`;
    - `requireRequestedTopology`, `reserve`;
  - `desktop`: `requireImportTopology`.
- `endpoint.go`'s `DoubleHop` field and the profile topology lists only report.
- The hold-bound mint paths (candidate receipt, prepared lease, release, proxy stream) act on an existing hold and are outside the regression.
- A stored route other than `direct` is already refused on create and on load.

Security contract on the direct path, read from the code after the owner's review of `6694e92`. The existing vault and signers are reused, and no contract changed.

| Check | Enforced by | Tests |
|---|---|---|
| Profile ownership, exact | The helper compares the whole signed intent with the request's (`capability.go`); the vault keys stages by profile and role; the signers compare the binding and stages with the profile | `TestCapabilitySingleUseAndBinding`, `TestUseVPNStageBinding`, `TestMintConnectTunnel`, `TestMintConnectRoute` |
| Stage identity, exact | The signed stage IDs; the vault's stage pair and role (`useRouteStages`) | `TestRouteCapabilitiesBindStagesAndRole`, `TestPersistentVaultBindsRouteStageRoles`, `TestMintConnectRoute` |
| Runtime identity, exact | The helper: lease operations only. The controller: the binding's runtime against the helper's reported one before connect and the probes | `TestPreparedLeaseRefusalPreservesCandidate`, `TestRevokeLeaseRejectsWrongBinding`, `TestMintConnectRoute` |
| Helper epoch, exact | The signed helper ID, new at every start (`epoch.go`); the signers compare the binding's epoch | `TestHelperEpochInvalidatesOldCapabilities`, `TestStageConfigRefusesACapabilityFromBeforeARestart`, `TestMintConnectRoute` |
| Configuration integrity | The helper hashes the staged bytes against the signed digest; the vault seals with AES-GCM and the stage's associated data | `TestStageConfigLifecycle`, `TestSealedStoreRejectsWrongKeyAndTampering`, `TestMintRouteStageConfig` |
| Signature | Ed25519 over the domain-separated claims | `TestCapabilitySignatureTimeAndIdentity`, the golden vectors |
| Replay | A single-use nonce per epoch, kept until its expiry; at most 4096 live, past which new capabilities are refused | `TestCapabilitySingleUseAndBinding`, `TestVerifierConcurrentReplay`, `TestClockRollbackCannotRestoreConsumedNonce` |
| Expired authorization | At most 30 s of life, checked when consumed | `TestCapabilitySignatureTimeAndIdentity`, `TestStageConfigRefusesAnExpiredCapability` |
| No credential in IPC metadata | Config text only in a staging request's body; stage and helper info carry digests and summaries | `TestStageConfigIPC`, `TestWGVaultSafeMetadataAndLogging`, `TestMintStageConfig` |

Added this round, without changing a contract:
- golden vectors for `ConnectRouteV1`, `StageRouteWireGuardConfigV1` and `ReserveRouteEgressCandidateV1`, on both sides (`TestRouteSigningMessageGolden`, `TestLabSignerGolden`), the signatures cross-checked with OpenSSL 3. Before, nothing pinned the route fields across the two modules;
- `MintConnectRoute` refusals: a binding of another profile, runtime or helper epoch, a stage of another profile, an incompatible stage, one stage twice; the signer is not called;
- `MintRouteStageConfig` binds the config's digest and the hop role, and refuses another role, no config, an oversized one, a legacy helper and a single-hop profile.

Gaps for the managed contract:
- Runtime identity is not signed for staging, create lab, connect, route connect, the probes or reserve: the helper refuses a runtime field there. The controller compares the helper's reported runtime, which is unauthenticated (`helperipc/info.go`). A managed connect must sign it.
- Replay protection lives in memory: a restart's new epoch refuses older capabilities, and a nonce is forgotten after its expiry.
- The vault keeps the parsed config, not the signed digest: a connect binds the stage ID, not the configuration. The managed contract signs the approved configuration's digest at connect.
- The helper checks the vault's stage pair after consuming the capability, so a wrong pair costs the capability; nothing is built.

Planned contract:
- Existing stage, direct connect, probe, reservation and lease operations stay as they are.
- A managed staging operation authenticates the transport settings.
- A managed route connect authenticates the whole route: route, adapter, hop role, stage identity and the approved configuration's digest. The helper checks these, not only the controller.
- No temporary managed signer reports success before the backend is accepted.

**Interface and capabilities (K.G.05)**

| Level | Helper (`helperipc/info.go`) | Controller (`control`) | Capability |
|---|---|---|---|
| 3 | `HelperInterface` | `LabRouteInterface` | Direct double-hop construction |
| 4 | `RouteProbeInterface` | `LabRouteProbeInterface` | Combined route probe |
| 5 | `RouteMonitorInterface` | `LabRouteMonitorInterface` | Monitored route lease |
| 6 | `RouteTrafficInterface` | `LabRouteTrafficInterface` | Application traffic |
| 7 | — | — | Reserved for managed transport, not advertised |

- Level 7 is used only once the controller, helper, helperctl, installer and managed backend all support it.
- An interface level alone never shows a transport is available. A managed connect needs all of:
  - a compatible interface;
  - an approved adapter;
  - a verified executable;
  - runtime support for the adapter;
  - a valid configuration;
  - existing runtime trust;
  - a signed authorization.
- A candidate's `Descriptor()` never advertises it as supported.

**Lifecycle and diagnostics (K.G.06)**

The existing operations carry the transport; no second lifecycle is added.
- Import validates transport settings.
- Create lab checks the desired route.
- Connect checks runtime capability.
- Egress verification is not skipped.
- Reserve keeps the authority.
- Start endpoint needs a verified lease.
- Stop keeps its semantics.
- Disconnect verifies retirement.
- Recover keeps the approved transport.
- Delete profile checks bindings, holds and stages.

Planned codes, none in the tree yet: `TRANSPORT_UNSUPPORTED`, `TRANSPORT_CONFIG_INVALID`, `TRANSPORT_NOT_READY`, `TRANSPORT_UNHEALTHY`, `TRANSPORT_OWNERSHIP_MISMATCH`, `TRANSPORT_RETIREMENT_UNCONFIRMED`. Each is registered only when a production operation returns it; the existing route refusal codes stay.
- When a production operation returns one, it is mapped from the network agent's `ClassifyFailure` (K.F.03); no second classification is added.
- Checked again after `6694e92`: a fully provisioned helper advertises level 6 (`TestRouteApplicationTrafficInterface`), and the direct signers refuse a `wstunnel` route from a helper reporting 7.

**Acceptance matrix**

| Group | Status |
|---|---|
| Legacy compatibility | Met: `TestLegacyTransportPlan` and the existing store tests |
| Per-hop model | Met: plan validation tests |
| Unsupported transport, no fallback | Met: `TestUnsupportedStoredTransport` and the signer regression |
| Persisted state unchanged | Met: no writer, no stored field |
| Migration: old-reader refusal, failed-write recovery | Version 1 to 2: `TestFailedVersionChangeKeepsTheState`. Version 3 pending; today's reader refuses it |
| Vault ownership | Direct: mapped and tested. Managed: pending |
| Existing golden vectors unchanged | Met: no signer changed and the golden tests pass; route vectors added on both sides |
| Helper discovery | Met: nothing advertised |
| Controller recovery keeps adapter and configuration | Pending |
| Desktop decoder | Pending version 3 |
| No secrets in logs or state | State: `TestStateHoldsNoSecret`. Transport secrets: none exist yet |

Deferred to K.G by earlier batches and still open:
- the stored schema (K.B);
- credential storage (K.D);
- the stored configuration and IPC signatures (K.E);
- public error codes and the signed transport configuration for recovery (K.F).

Deviations from the guide:
- No comments in new code.
- `TransportAdapterDirect` is the existing `TransportDirect`, so the literal has one source.
- Tests are tables using the adapter constant, plus:
  - invalid kinds, adapters and topologies;
  - `RequireDirect` returning `ErrValidation` for every invalid plan;
  - the stored `wstunnel` route checked for `ErrValidation` and an empty plan;
  - `MatchesLabTopology` refusing it.
- The signer regression the guide asks for in K.G.04 is added in the same test file.

Mutations: 15 of 18 fail a test. Three more fail the signer regression on its own: a signature made before the policy check in `MintCreateLab`, and `SingleHop()` or `DirectDoubleHop()` ignoring the transport. Three changes cannot be reached today, so the guide's code is kept:
- dropping `Exit.validate()`, because the exit's `IsDirect` check after it covers it;
- dropping `RequireDirect`'s exit check, because `Validate` already refuses a relay exit;
- skipping `RequireDirect` in `RouteDefinition.TransportPlan()`, because `validate` refuses every transport but `direct` first.

Checks, on macOS with Go 1.26.11 and a scratch `EGRESSLAB_DATA_DIR`. The real authority files' times are unchanged.
- Controller:
  - `gofmt`; `go vet` for macOS, Linux and Windows;
  - `go test -v ./internal/control`: 675 tests and subtests pass;
  - the five K.G tests with `-race` 50 times;
  - `go test` and `-race`.
- Network agent: `go vet` and `go test`.

## Desktop transport integration (K.H)

Started on 2026-12-11 on `2317fe0`, from the owner's K.H guide.
- The app shows what the engine can do: `direct` on every hop, and `wstunnel` listed but not selectable.
- The API, the decoder and every request body are unchanged; no runtime capability is fetched. K.H is not closed: managed transport is not enabled.

| Step | Implemented | Status |
|---|---|---|
| K.H.01 Transport selector | `ProfileEditorModal.svelte`, between Runtime and WireGuard configs: one Transport field for a single hop; for a double hop, a Transport group with Entry hop and Exit hop | Done; `wstunnel` is a disabled option, the exit hop is fixed to `direct` |
| K.H.02 Configuration import | Unchanged WireGuard pipeline | No transport picker or credential form until the vault exists |
| K.H.03 Runtime capability | No code: `RuntimeObservation` gains no field | The editor says managed transport is not enabled in this release |
| K.H.04 Network Topology | `TopologyView.svelte`: a Transport row for the entry-hop and tunnel nodes | Fixed `direct` until the topology snapshot carries transport |
| K.H.05 Status and diagnostics | Transport rows in the Routing tabs of `ProfilesView.svelte` and `TunnelsView.svelte` | Read from the decoded route; a dash when the profile is unknown; no new error code or health state |
| K.H.06 Frontend regression | `profile.test.ts` | Done |

**Two lists in `types/profile.ts`**

| Constant | Meaning |
|---|---|
| `routeTransports` | What the API accepts and the decoder admits: `direct` only |
| `transportChoices` | What the editor lists: `direct` available, `wstunnel` unavailable |

- `routeTransport.direct` is the one definition of the wire value. The decoder, `supportsMonitoredConnect`, the editor's draft route and the proxy wizard use it instead of the literal.
- `transportOf(route)` reads an omitted route as `direct`.
- `routeSupported` now refuses a route that is not `direct`, then accepts a single hop and checks a double hop as before. It is defence in depth behind the strict decoder and the controller; valid routes keep their result.

**Checks**

On macOS:
- `yarn install --frozen-lockfile` (already up to date);
- `yarn format:check`;
- `yarn run check`: svelte-check 0 errors, and the i18n check (1053 keys);
- `yarn test`: 555 tests;
- `yarn build`.

Mutations, against the whole frontend suite:
- Five fail a test:
  - the old one-line `routeSupported`;
  - dropping its transport check;
  - dropping its topology check;
  - marking `wstunnel` available;
  - adding `wstunnel` to `routeTransports`.
- `transportOf` ignoring the route survives, because `direct` is the only value a route can hold today.

Browser pass. Setup:
- the controller built from this tree, run with `-desktop`, a scratch `EGRESSLAB_DATA_DIR` and a scratch `HOME`;
- a loopback HTTP-to-IPC bridge that logged request bodies;
- Vite on 5199, in Chrome.

The real data files' times are unchanged.

| Acceptance row | Result |
|---|---|
| Create single-hop, create double-hop | Met through the editor's route change, which sends the same `draftRoute()` as create. The body was `{"topology":"double_hop","transport":"direct"}`. Creating itself needs a trusted runtime and an imported config, so it was not run in the browser |
| Edit legacy profile | Met: a profile without a route shows Direct in the editor and in its Routing tab |
| Provider multi-hop | Met: the route change sent `{"topology":"single_hop","transport":"direct","provider_multi_hop":true}`; `routeSupported` keeps its result (unit-tested) |
| Mouse chooses wstunnel | Met: clicking the disabled option changes nothing |
| Keyboard chooses wstunnel | Met: ArrowDown, End and typing `w` skip it, and Enter keeps Direct. Typing `d` jumps to Direct, so the typeahead works |
| Locked profile | By code reading: the selector takes `editorRouteLocked`; a bound runtime was not available |
| Config import | Met: the pipeline is untouched; the "trust a runtime" note shows |
| Runtime unavailable | Met: the existing connect and import restrictions are unchanged |
| Topology freshness | By code reading: the row adds no health or state; no lab existed to show a node |
| Unknown route schema | Met: the existing `schemas.test.ts` refuses an unknown transport and a `hops` key; the scratch controller refused `wstunnel` with `VALIDATION_ERROR` |
| API serialization | Met: a rename sent only `{"name": ...}`; the two route changes above carry no new field |
| English and Vietnamese | Met: both checked in the editor and the Routing tab |
| Dark and light theme | Met: Vietnamese in dark, English in light; no layout break |
| Native WebView | Pending: the owner runs `yarn tauri:dev` on scratch data |

No console errors. Not exercised in the browser: the Tunnels and Topology rows, which need a lab, and a locked profile.

Deviations from the guide:
- The Topology row joins the existing key-value list instead of a second list after it.
- When the profile is unknown, the Tunnels row shows a dash, as the topology row beside it does, not "Unknown".
- `routeTransports` is built from the named constant; its value and type are unchanged.
- Two files beyond the guide's eight use the constant instead of the literal: `api/schemas/profile.ts` and `CreateProxyWizard.svelte`.
- The 31 topology literals (`single_hop`, `double_hop`) are left as they are.
- Extra tests:
  - `transportOf`;
  - unsupported routes: `wstunnel` on each route kind, a route without a transport, and an unknown topology. Each is checked against all four support helpers.
- A single hop shows one Transport field, with the "not enabled" note as its hint, instead of a group whose legend repeated the field's label (owner, 2026-12-11). A double hop keeps the group, and both selects point to the note. Checked again in the browser in both layouts; switching layouts sent no request.

## Final acceptance (K.I)

Started on 2026-12-11 on `bfe004c`, from the owner's K.I guide.
- Batch K is not complete: the app runs direct WireGuard only.
- The groundwork for a managed transport exists, but no obfuscated route runs from the desktop to a runtime.
- No new batch and no new abstraction.

Batch status, as the owner assessed it:

| Batch | Status |
|---|---|
| K.A Architecture | Design recorded |
| K.B Transport core | Implemented |
| K.C Obfuscation | Blocked upstream |
| K.D Runtime security | Core implemented, integration pending |
| K.E Multi-hop | Admission and managed process implemented; relay account, store and restart pass provisioned; route wiring pending |
| K.F Monitoring and recovery | Core implemented, unwired |
| K.G Controller, IPC and vault | Model implemented, managed operations pending |
| K.H Desktop | Direct-only UI implemented |
| K.I Acceptance | Started |

**K.I.01 Direct regression**

Run on the clean `bfe004c` checkout on macOS, with a scratch `EGRESSLAB_DATA_DIR` and the Keychain test left off. The real authority files' times did not change.
Logs, the run script and the live-check script are in `~/egresslab-ki-20261211` on the owner's Mac.

Versions:
- Go 1.26.11 (the modules' toolchain);
- Node 24.19.0, Yarn 1.22.22;
- rustc 1.92.0.

| Step | Result |
|---|---|
| Both Go modules: `go mod verify`, vet, tests, `-race` | Pass |
| `internal/transport/...` with `-v` | 124 passes |
| `internal/transport/...` with `-race -count=50` | Pass |
| `scripts` Python tests | 157 of 160. Three errors: the fake helper in `test_install_runtime.py` reads `/proc/self/fd`, which macOS lacks. They pass on CI's Linux job; a portability defect of the tests, not fixed |
| `scripts/soak` Python tests | 208 pass |
| Desktop: install, format, check, 555 tests, build, sidecar | Pass |
| `src-tauri`: `cargo fmt --check`, clippy, `cargo test` | Pass, 43 tests |

- A Mac run covers only the portable code; the Linux and Windows tests ran on CI.
- CI run `48745297988` at `bfe004c`: 12 of 12 jobs, including Go on Linux, Windows and macOS, both race jobs, the desktop, the Rust supervisor on macOS and Windows, and the soak scripts.

**The token leak to child processes (J4.F)**

The finding: the controller's `limactl` and `ssh` children inherited `EGRESSLAB_AGENT_TOKEN`. `wsl.exe` and a native `helperctl` started the same way.

Fixed in code:
- `internal/secretenv` names the controller's two secrets once: `EGRESSLAB_AGENT_TOKEN` and `EGRESSLAB_CONTROL_TOKEN`.
  - `Inherited()` returns the environment without them. Names compare case-insensitively, since Windows names do.
  - `main.go` and the token errors in `agent_client.go` use these names.
- Every child the controller starts now has an explicit environment:

| Child | Environment |
|---|---|
| `limactl` (`shell` and `list`); `ssh` is its child | Inherited, without the secrets |
| `wsl.exe` (helperctl and the distribution list) | Inherited, without the secrets; the list adds `WSL_UTF8=1` |
| Native Linux `helperctl` | Fixed: `PATH=/usr/sbin:/usr/bin:/sbin:/bin`, `LANG=C`, `LC_ALL=C`. helperctl's own build reads no variable it needs |
| `security` (Keychain) | Inherited, without the secrets |
| The lab tool's maintenance command | Inherited, without the secrets |

- Fail closed: `helperctl` and `proxy-stream` refuse a command without an explicit environment, or with one that holds either token (`secretenv.SafeForChild`, added after K.I), so a new launcher cannot bring the old behaviour back.
- An allowlist per executable would be tighter. It waits until a real helper call passes through it on each platform, since `wsl.exe` cannot be run here.

Regression tests:
- the filter, by name and case;
- a real child process that reports its environment;
- the Lima commands and the Lima launcher;
- the refusal of an inherited environment, for both `run` and `proxy-stream`;
- `security`;
- the maintenance child;
- WSL (Windows only) and native helperctl (Linux only). Here they were only compiled by `go vet`; CI at `73908a1` then passed both.

Mutations: 11 of 11 fail a test, among them dropping the environment at each macOS site, a filter that removes nothing, an exact-case compare and dropping either refusal. CI at `73908a1` ran the WSL and native tests.

After the fix:
- controller tests and `-race` pass (10 packages);
- the sidecar rebuilds, and `cargo test` passes 43 tests.

Live check on the Mac:
- `/runtime-targets` over desktop IPC makes the controller run the real `limactl list`, here with fake tokens, 200 calls per binary.
- The old binary's `limactl` held both tokens in the one sample where `ps -E` could read its environment.
- The fixed binary showed none, but `ps -E` read no sample. That is not proof.
- The live recheck during a helper call on a disposable guest passed later: [J4 closing checks](DEV-LINUX-VM.md#2026-12-11-j4-closing-checks-and-j1-diagnostics-at-73908a1).

**Batch J acceptance still open** (the guide's list; each item matches [NEXT_MILESTONES](NEXT_MILESTONES.md)):
- Lima 6.8 idle and loaded (8/10 each; 10/10 each on a fresh guest in the later rerun);
- WSL 6.6 idle; WSL 5.15 (environment blocked);
- the native Windows final candidate and native macOS;
- the controlled-origin benchmark;
- the 24-hour single- and double-hop soaks;
- real 4 and 8 tunnels (configs missing);
- the J4 locked Keychain (since run on a scratch keychain; the owner decides);
- an independent review.

All need a real runtime and the owner's OK. None ran in K.I.01.

**K.I.02 Obfuscation function**

- Upstream's latest release is still v11.1.0, published 2026-10-19. It was checked on GitHub on 2026-12-11 and matched `third_party/wstunnel/release.json` until the fork pin later that day. The project waited for upstream without a fork until the owner chose a fork evaluation later the same day ("Fork evaluation (K.C, from 2026-12-11)").
- A new candidate must pass:
  - release provenance;
  - checksums for amd64 and arm64;
  - a dependency audit with nothing unresolved;
  - no retry storm;
  - positive and negative TLS verification;
  - no credentials in logs;
  - the architecture;
  - resource limits.
- Then the two existing harnesses run again in a disposable Linux guest, as `evaluation/README.md` says, and the manifest is updated.
- The retry-storm report in `evaluation/upstream-issue-udp-retry-loop.md` is not posted. The owner said not to on 2026-12-11; the K.I guide recommends posting it. That is open for the owner.

**K.I.03 Integration**

The implementation still missing from K.C to K.H:

| Batch | Work |
|---|---|
| K.C | An accepted upstream candidate |
| K.D | A real `ManagedInstance`, dedicated runtime identity, persistent ownership inventory |
| K.E | Lifecycle in single- and double-hop, resource verification, cleanup |
| K.F | Health monitor, generation-safe recovery, capacity enforcement |
| K.G | Profile schema V3, vault, signed operations, interface compatibility |
| K.H | Import settings, dynamic capabilities, actual transport diagnostics |

Order: accepted candidate → `ManagedInstance` and verified resources → single hop → double hop → monitoring, recovery and capacity → controller, vault and signed IPC → desktop → end-to-end acceptance.

| Route | Functional | Isolation | Recovery | Retirement |
|---|---|---|---|---|
| Single-hop direct | Regression | Regression | Regression | Regression |
| Double-hop direct | Regression | Regression | Regression | Regression |
| Single-hop managed | Pending | Pending | Pending | Pending |
| Double-hop managed | Pending | Pending | Pending | Pending |

- Each route is verified from configuration through runtime resources, WireGuard state, egress evidence and reservation to application traffic.
- A mock adapter, a loopback echo or a running transport process is no evidence for a whole route.

**K.I.05 Crash, security, recovery and soak**

| Fault | Required outcome | Status |
|---|---|---|
| Transport process crash | Route faulted | Pending |
| Relay unavailable | No direct fallback | Pending |
| TLS authentication failure | No traffic granted | Pending |
| Helper crash | Reservation not released by itself | Pending |
| Controller crash | Ownership contract kept | Pending |
| Runtime reboot | Recovery from current evidence | Pending |
| PID reused | No wrong process claimed | Pending |
| Ownership marker corrupted | Quarantine | Pending |
| Unexpected resource inventory | Retirement unconfirmed | Pending |
| Firewall policy drift | Fail closed | Pending |
| Old generation observation | Refused | Pending |
| Recovery configuration changed | Refused | Pending |
| Cleanup timeout | Resources stay accounted | Pending |
| Concurrent admission | Capacity not exceeded | Pending |
| Egress IP changed | Sticky-IP policy applied | Pending |
| Reservation collision | Strict uniqueness | Pending |
| Secret leakage | Nothing outside the trust boundary | Pending; the child-process leak is fixed in code |
| Long-run resource growth | Measured and assessed | Pending |

- Soaks: 24 hours each for single- and double-hop, direct and managed. All pending.
- Environment limits:
  - two ProtonVPN WireGuard configs;
  - a real mixed topology needs at least three;
  - real 4 and 8 tunnels need more;
  - a managed test needs a compatible server the owner controls or may use, and ProtonVPN compatibility is not confirmed.
- Simulated tunnels never replace live acceptance.

**K.I.06 Review, CI and closing**

The independent review follows configuration and lifecycle end to end. Its areas:
- supply chain;
- privilege separation;
- configuration;
- authorization and replay;
- ownership;
- lifecycle;
- network safety;
- recovery;
- concurrency;
- secrets;
- desktop;
- Windows, macOS and Linux compatibility.

Closing checklist, 0 of 12 (the owner's proposal; it does not replace the 54 steps):
- [ ] Upstream candidate accepted
- [ ] Direct engine regression and Batch J acceptance pass
- [ ] Managed runtime lifecycle complete
- [ ] Single-hop managed works
- [ ] Double-hop managed works
- [ ] Health monitor and recovery integrated
- [ ] Capacity verified
- [ ] Vault and signed IPC complete
- [ ] Desktop import and capability discovery work
- [ ] Native WebView acceptance passes
- [ ] Performance, fault and soak acceptance pass
- [ ] Independent review and all CI pass

## Placement

| Option | Where it runs | Cost |
|---|---|---|
| A. Relay in the VM namespace | A process beside the entry socket; WireGuard's endpoint is the relay's local address | Two pins (WireGuard to the relay, the relay to its server); the VM namespace holds other processes |
| B. Transport namespace | A new sealed namespace that may hold one process | A new namespace kind with a process; needs its own review |
| C. Kernel transport | A WireGuard variant in the kernel, no process | Changes the kernel trust base and module set; needs its own review |

K.A chooses A, on the entry hop. It keeps lab and hop namespaces process-free. On a double hop the exit's socket lives in the hop namespace, where no relay may run, so the first version builds no exit transport.

## Supported modes and environments

| Mode | Entry | Exit |
|---|---|---|
| Single hop | `direct` or `wstunnel` | — |
| Double hop | `direct` | `direct` |
| Double hop | `wstunnel` | `direct` |

- Targets for the new transport: Windows with WSL2, macOS with Lima, native Linux.
- Development and tests use local controlled peers and a relay on a VM or local test network; K.B needs no VPS. Public egress acceptance needs a suitable server.
- Unchanged: journal V2, strict IP uniqueness, WireGuard cryptography, SOCKS5 and HTTP CONNECT, traffic-window safety, `direct` semantics, the retirement contract, at most two hops, no automatic fallback, no custom cryptography.

## Provider compatibility

- The two ProtonVPN Free WireGuard configs cover direct single and double hop.
- Proton lists Stealth and WireGuard TCP per app. Its config page describes standard WireGuard and is silent on both. A `.conf` is not assumed to work behind a relay.
- ProtonVPN behind a wstunnel relay is unverified. Development uses servers the owner controls; the provider is checked after.

## Monitoring, recovery and capacity

- Route health needs WireGuard, the transport, ownership and egress verification together.
- A dead transport faults the route. Recovery rebuilds the whole route under a new generation with the configured transport, if the runtime still supports it. It never reconnects a hop without its transport and never switches to `direct`.
- MTU: measured per transport, not taken as a constant to subtract. wstunnel carries datagrams over a byte stream, with segmentation, buffering and head-of-line blocking. K.C.05 measures; the limits wait for benchmarks of a working candidate (K.F).
- Capacity: a transport process counts against the helper's limits with its hop. A double hop with a transport uses more than two tunnels' worth. Proxy stream limits stay until a benchmark shows a need.

## Controller, IPC and vault

Illustrative only, not a stored format:

```json
{ "topology": "double_hop", "hops": { "entry": { "kind": "relay", "adapter": "wstunnel" }, "exit": { "kind": "direct", "adapter": "direct" } } }
```

- Secret transport settings live in the vault, never in profile state. The signed authorization binds them, as a stage's config SHA-256 is bound today.
- Helper interfaces 3 to 6 keep serving direct routes; K.G reserves 7 for managed transport, not advertised. Storage versions change only when needed.
- An older runtime that lacks a transport refuses it clearly and never downgrades.

## Batch K

Nine batches, 54 steps: the proposed fixed scope.

| Batch | Steps 01–06 |
|---|---|
| K.A Research and architecture | the engine's extension points; requirements and threat model; maintained open-source transports; protocol and server compatibility, license, dependencies; placement, process isolation and trust boundary; the first implementation and the architecture |
| K.B Transport core | model and capability registry; adapter interface; `direct` adapter; instance and generation ownership; validation and refusal of an unsupported transport; core tests and backward compatibility |
| K.C Obfuscation | the chosen implementation; its settings; client and server compatibility; readiness and handshake verification; MTU, overhead and resource accounting; tests on controlled networks |
| K.D Runtime lifecycle and security | process supervisor; dedicated identity and privilege separation; network isolation and fail-closed policy; secret storage and executable verification; crash recovery, orphan inventory and retirement; fault injection at every lifecycle boundary |
| K.E Multi-hop | per-hop transport model; single hop; double-hop entry; end-to-end route verification; MTU propagation and resource limits; mixed-topology regression |
| K.F Monitoring, recovery and capacity | health model; the route monitor; failure classes; whole-route recovery; capacity with the transport's cost; concurrency and recovery regression |
| K.G Controller, configuration, IPC and vault | per-hop transport in `RouteDefinition`; profile state version and migration; settings in the vault; signed authorization of the settings; helper interface compatibility and capability discovery; connect, disconnect, recover and diagnostics |
| K.H Desktop | transport selector in the profile editor; settings import; runtime capability and compatibility; transport in Network Topology; status, health and errors; desktop tests |
| K.I Acceptance | direct regression; obfuscation function; single- and double-hop integration; performance and resources; crash, security, recovery and soak; independent review, CI and closing |

- K.H builds only what a transport needs in the app: each hop's transport in the profile editor, and a transport this runtime cannot build shown as unsupported. The rest of the app is L.
- Testing runs in three layers:
  - with fakes: the adapter lifecycle, a rollback at each step and cleanup after a crash;
  - on a disposable runtime: transport death leaves no path (counters on the underlay rules), MTU, cleanup after a helper crash and the probe through the route;
  - for acceptance: a soak with transport restarts and the existing regression suites.

## Benchmarks (K.I.04)

`direct` and the transport are compared on the same server, workload and network where possible.

Metrics:
- connect latency and handshake time;
- CONNECT latency p50, p95 and p99;
- throughput, CPU, RSS, file descriptors and effective MTU;
- recovery time and long-run stability.

No target is set before the baseline exists.

| Workload | Purpose |
|---|---|
| One client | Baseline latency |
| Concurrent clients | Capacity |
| Churn | Lifecycle stability |
| Large transfer | Throughput |
| Slow reader | Buffering |
| Idle connection | Resource retention |
| Repeated connect and disconnect | Cleanup |
| Mixed topology | Fairness and isolation |
| 24-hour soak | Long-run stability |

- The tools are the existing ones in `scripts/soak` (`controlled-origin`, `dual-tunnel-load.py`, `dual-tunnel-soak.py`, `multi-tunnel-smoke.py`, `verify-controlled-origin.py`).
- The current proxy stream limits stay. A limit on managed instances is set only from measurements.
- K.C's loopback runs say nothing about performance on a real network.
- Status (2026-12-11): the `direct` baseline is not measured yet (it needs a real runtime and the owner's OK); every managed column is pending.

## Decisions

Proposed by the owner, checked in K.A (2026-12-11):

| Step | Status |
|---|---|
| K.A.01 Extension points | Reviewed; paths confirmed, collisions listed |
| K.A.02 Requirements and threat model | Fixed |
| K.A.03 Open-source transports | Evaluated |
| K.A.04 Compatibility, license, dependencies | Licenses checked; 11.1.0 pinned and audited in K.C.01, conditions not met; live relay server pending |
| K.A.05 Placement, isolation, trust boundary | Placement A chosen; process isolation built in K.D, wired in K.E |
| K.A.06 First implementation and architecture | wstunnel chosen conditionally; entry hop first, one implementation, at most two hops |

Open:
- which network conditions matter (UDP blocked, throttled, some ports only);
- the exit-transport evaluation;
- the next wstunnel release: re-pin, then rerun K.C.01 and the matrix;
- the retry storm (blocking: the candidate is updated or patched, then accepted again; not fixed upstream; report drafted, not filed);
- the relay server for public acceptance, and ProtonVPN compatibility behind it;
- the relay's start point in the connect and its own pin by its dedicated UID (K.E, on K.D's identity check);
- benchmarks against `direct` (K.I).
