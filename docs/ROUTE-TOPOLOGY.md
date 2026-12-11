# Route topology: multi-hop design

Direct Double-hop supports Desktop monitored Connect. A provisioned interface 6 runtime also
supports Desktop SOCKS5, HTTP CONNECT and opt-in [full-route recovery](#h4-full-route-recovery).
See [H3](#h3-desktop-endpoints) for start conditions and
[remaining acceptance](#remaining-acceptance) for the deployment gates. Plan steps F, M, O and I
are distinct from the implementation batches D1 through K.

## Scope

- One route per profile, of one or two WireGuard hops. Single-hop supports SOCKS5 and HTTP
  CONNECT for IPv4 TCP traffic. Double-hop supports both Desktop endpoint protocols when its
  runtime has experimental application traffic enabled.
- Topology and transport are separate settings. This document covers topology; a transport other than direct WireGuard is Batch K (`docs/TRANSPORT-EXTENSIONS.md`).
- Out of scope: three or more hops, dynamic hop choice, automatic transport switching, custom cryptography or VPN protocols, UDP and IPv6 application traffic.

## Terms

| Term | Meaning |
|---|---|
| Route | A profile's whole path to its egress: one or two hops plus the lab the proxy dials from. Exactly one per profile. |
| Hop | One WireGuard tunnel of a route. The exit hop's public IPv4 is the route's egress. |
| Lab | The sealed namespace the proxy dials in (`docs/PRIVILEGED-HELPER.md`, "Sealed lab lifecycle"). Its kernel state is unchanged: `lo` and one `wg0`. |
| Hop namespace | *Design:* a sealed namespace holding only `lo` and the entry tunnel, between the VM namespace and the lab. |
| Route generation | The existing tunnel generation (`tunnelgen_…`), extended to cover every hop of the route. |

## Baseline gate (F01)

The plan finishes the current engine's acceptance before the engine changes. What exists, as of `4eea57c`:

| Item | Latest evidence | Counts for `4eea57c` | Open | Needs |
|---|---|---|---|---|
| SOCKS5 and HTTP CONNECT by name, wrong password refused | `215885a` plus tree, sidecar `eb2f808c`, helper `aab5c96d` ("Batch 4 section 9 run on Windows" in `docs/DEV-LINUX-VM.md`) | No: an older build is not evidence for a newer one | rerun on the current build | the owner's OK for a real `reserve-egress` |
| Multi-source verification, sticky IP, distinct exits | same run | No | rerun | same |
| Recovery after a fault, same exit, new hold | same run, on `egresslab-test` | No; that runtime was deleted 2026-12-05 | a new test runtime, then the fault run | the owner's OK for fault injection on it |
| Stop during recovery | same run, on `egresslab-test` | No | same | same |
| Cleanup: nothing left after disconnect (`list-labs`, `recover-scan`) | Batch 4 run, soak runs | No | rerun | real operations OK |
| Kill switch (`wg0` down), DNS and IPv6 captures | kill switch on `727fc84` and the alpha runs; captures on one Windows runtime, never native Linux | No | rerun, captures included | `wg0` down only on a test runtime |
| 24-hour soak | the 2026-12-03 run ended at 10 h 39 min (a `git pull` under it) | — | a full 24 h, no pull during it | the owner's OK and a quiet machine |
| Four and eight real tunnels | fakes only | — | configs | VPN configs from the owner |
| 24:8 and 16:16 churn | not strict passes | — | — | — |
| Batch 3 acceptance | open; the owner's call | — | — | — |
| CI for `4eea57c` | unknown (no GitHub access from here) | — | check | — |

Not run in this step: PASS 0, FAIL 0, SKIP 0. The plan allows design work (F02 to F05) before this gate closes; no helper change reaches a runtime before it does.

## The constraint today

- One namespace, one `wg0`, one generation, one prepared lease, one reservation (`managed_tunnel_backend.go:28`, `:43`; "Tunnel registry" and "Signed lease preparation" in `docs/PRIVILEGED-HELPER.md`). The preflight refuses two tracked tunnels sharing a generation (`managed_tunnel_preflight.go:121`).
- The link is created in the VM namespace, moved into the lab and renamed `wg0` (`managed_tunnel_backend.go:268-279`). WireGuard keeps its UDP socket in the namespace where the link was created, so the encrypted traffic leaves from the VM namespace. There each tunnel has an nft table (`egresslab_ul_*`) whose output chain, policy accept, passes packets with the tunnel's mark only to its endpoint and port and drops every other packet with that mark (`netns_vpn_underlay.go:93-104`). No route or rule is added.
- The lab's firewall, network readback, probe window and traffic gate all assume that single `wg0` (`sealed_policy.go`, "Network verification", "Kernel-timed traffic gate").
- The controller's connect and recovery are a fixed sequence: create lab, stage, connect, probe, reserve, prepare (`labops/recovery.go:436`). Everything after the connect names only the lab and the generation.

Multi-tunnel today runs independent profiles, one tunnel each. It is not multi-hop.

## Proposed layout: a hop namespace

```text
VM namespace      entry socket ── egresslab_ul_* (entry mark → entry endpoint only)
                  egresslab_xd_* for the exit mark: drop everything
                       │
hop namespace     lo, wg0 = entry link; exit socket (created here) ── default via wg0
                       │   firewall: out only the exit mark → exit endpoint:port via wg0
                       │
lab namespace     lo, wg0 = exit link; probe window and traffic gate, unchanged
```

1. Seal the hop namespace like a lab: generated name, marker, `lo` only, default-deny firewall, IPv6 off.
2. Connect the entry hop into it as today: underlay table in the VM namespace, link created there, moved, renamed `wg0`, verified.
3. In the VM namespace, install a table that drops every packet with the exit's mark. If the exit link were ever created in the wrong namespace, its traffic would go nowhere instead of straight to the exit server.
4. In the hop namespace, add the exit's two permits after the sealed rules: out on `wg0` with the exit's mark, to its pinned address and UDP port, with a counter; in on `wg0` from that address and port to the entry tunnel's address. No `ct state` rule. ICMP errors stay dropped by policy, which costs nothing: the MTU is fixed. The permits are kept out of the session baseline, as the probe window and traffic gate are.
5. Create the exit link from the hop namespace straight into the lab (`ip -n <hop> link add <name> netns <lab> type wireguard`), so its socket lives in the hop namespace and routes through the entry tunnel, and no link is ever left in the hop namespace. Rename it `wg0` and configure it as today.

What this keeps:

- The lab's kernel state is unchanged: `lo` and one `wg0`. Its firewall, network readback (`managed_tunnel_network.go:397-425`), probe window, traffic gate and proxy plane need no new rule.
- No veth, no route to the VM namespace from either namespace, no process in either.

What changes in the backend (each is helper code under separate review):

- A route record keyed by the lab holds both hops, one generation and one fault flag. Every reader of the generation (`managed_sticky_ip.go:47`, `MultiProbeTarget`, probes, candidates, preparation, `WithTrafficWindow`) requires both hops verified. An IPC operation naming a hop namespace is refused.
- The exit's underlay is the hop permits plus the VM drop table, not an accept table. The checks that assume an accept table change: the step-9 readback of other tunnels (`managed_tunnel_backend.go:218`), the fwmark readback (`:308`, `:350`; `netns_vpn_underlay.go:343-371`), disconnect and retirement (`managed_tunnel_backend.go:413-416`; `managed_kernel_records.go:29-31`) and the preflight's table ownership (`managed_tunnel_preflight.go:38-53`, `:91-135`).
- Link location (`managed_tunnel_links.go:153-165`) finds the exit in the lab as today; the stuck-link scans (`managed_tunnel_backend.go:170-178`; `managed_tunnel_preflight.go:144-153`) and the hop namespace's "only `lo` and `wg0`" check must refuse any other link there, which the direct creation makes an anomaly rather than a failure mode.
- The entry's firewall check becomes a hop verifier: the sealed policy plus exactly the two permits (`requireSealedPolicyLocked` compares exactly, `sealed_policy.go:14-28`, `:52-64`).
- The exit's MTU derivation and route reads run with `ip -n <hop>` (`managed_tunnel_backend.go:183`, `:192`; `managed_tunnel_mtu.go:52`, `:72`).
- Naming (F04): `egresslab-hop-<16 hex>`, the hex of its lab. Every check that names a lab (probes, traffic gate, proxy dial, IPC, the controller's signer, `SealedLabBackend`'s public methods) refuses it by pattern; creation, sealing, IPv6, markers and recovery accept both (`hop_namespace.go`).

## Invariants with two hops

| Invariant (`docs/PRIVILEGED-HELPER.md`, "Invariants the helper keeps"; `docs/ARCHITECTURE.md`) | How it holds | Entry hop fails | Exit hop fails |
|---|---|---|---|
| Firewall read back before any opening operation | both namespaces' firewalls are read back before a probe, window or stream | drift in the hop namespace faults the route | as today |
| Underlay installed before the link, removed after it | entry: as today. Exit: the VM drop table and the hop permits are installed before the exit link exists; once it is confirmed gone the drop table is removed, and deleting the hop namespace takes the permits | — | — |
| No shared fwmark or underlay table | each hop draws its own mark, checked against every tracked tunnel of the helper | — | — |
| Kill switch, no direct fallback | the hop namespace's only route is the entry tunnel and the lab's only route is the exit tunnel; neither reaches the VM namespace, and the VM namespace drops the exit's mark | the exit's UDP has no route; nothing leaves; the next check faults the route | as today |
| No downgrade to one hop | the helper builds the topology it was signed for, or nothing; a failed hop never leaves the other serving | the route is torn down, never rebuilt without the entry | same |
| Sticky IP | the pin is on the exit's observed address, per route generation | the exit address cannot change without an observation | a changed address faults the route |
| Unique egress IP | the reservation is on the exit address only; another route with a different entry and the same exit is refused | — | — |
| `network_ready` false until a real egress check | unchanged; the probe runs in the lab through both hops | — | — |
| No authorization outlives its generation | one route record and generation: built together, verified together, faulted together, retired together | the route's fault flag drops every authorization | same |
| No release without proven retirement | see "Generation, evidence and reservation" | an unconfirmed cleanup of either hop keeps the hold | same |

When a namespace goes, the kernel closes what it held: deleting the hop namespace closes the exit's sockets and leaves the exit link in the lab with none (seen, below); deleting the lab destroys the exit link rather than returning it to another namespace.

## MTU

- Each hop is given 80 bytes, as wg-quick does (60 with an IPv4 outer header, so this is conservative). On WSL2 (underlay 1360) the entry gets 1280 and the exit 1200; at the 1500 default, 1420 and 1340. The 576 floor holds while the entry is at least 656.
- The entry's MTU is derived as today. The exit's is derived inside the hop namespace once the entry is connected and verified: an exception to "read once, before any kernel change" (`managed_tunnel_mtu.go:25`), still read once.
- For both hops of a route, an explicit MTU above the derived one is refused. Today an explicit MTU is accepted unchecked (`managed_tunnel_backend.go:192`); for an entry that reproduces the WSL2 loss ("Managed tunnel backend", step 7) and raises the exit's derived value.

## Endpoint resolution

- The entry hop's endpoint resolves as today, in the VM namespace.
- The exit's endpoint port may not be 53 or 853: the hop namespace's sealed DNS drops come before the permits, so no handshake would complete. Refused at staging.
- A literal endpoint today may be any unicast IPv4 address Go calls global unicast, private ranges included (`managed_tunnel_endpoint.go:71`); only resolved names must be public. For an exit hop a private literal would route into the entry provider's network: refused.
- *Owner:* the exit endpoint, recommended as a public IPv4 literal only. A name would be resolved by the VM's resolver on the underlay, telling it which exit the route uses. The alternative resolves it once in the VM namespace, as for one hop.

## Generation, evidence and reservation

- The route gets one generation before its first kernel change, held by the route record. A hop is never replaced alone: recovery rebuilds the whole route under a new generation. So the signed protocol's `tunnel_generation` keeps its meaning (one route lifetime), and candidates, prepared leases, revocation, the monitor and the traffic gate keep their bindings.
- Evidence, the candidate and the lease bind the lab and that generation, as today. The reservation authority sees an exit address; no journal field changes.
- Retirement: today a record retires when `CleanupStage` on the lab succeeds, and that returns nil when nothing is tracked (`managed_tunnel_cleanup.go:33-36`). For a route, cleanup succeeds only once both hops' links are confirmed gone, the drop table and the entry's underlay table removed, and the hop namespace deleted. A missing hop record never counts as retired.
- The route cleanup run by `Disconnect`, `RevokeEgressLeaseV1` and the monitor's fault deletes the hop namespace, which disconnects never did before; the lab stays for `DeleteLab`, as today. Order: exit link, drop table, entry link, entry underlay table, hop namespace, each confirmed by a fresh inventory before the next. The permits are not removed on their own: with the exit link gone no socket carries the exit's mark, and the hop namespace's deletion removes its ruleset.

### Batch F F01 route evidence foundation

F01 checks the identity of a configured direct double-hop route. The controller matches the strict
profile, runtime binding, current helper's authorization metadata at interface 3 or later,
configured lab and generation-bound V2 target. The controller unit tests exercise the new target
validator directly. The existing signers and `RequireSingleHop` in the reservation flow continue
to allow single-hop only.
[Target validator](../services/controller/internal/control/route_probe_target.go).

Both observations must be for the same verified route generation. Each public IPv4 must be observed
through the corresponding hop. A WireGuard peer endpoint identifies where the encrypted tunnel
connects. Public egress IPv4 must come from the probe response.

| Evidence | Entry | Exit |
| --- | --- | --- |
| Observed public IPv4 | Required | Required |
| Binding to the route generation | Required | Required |
| Verified topology | Required | Required |
| Verified handshake | Required | Required |
| Multi-source consensus | Governed by the entry policy after review | Required |
| Sticky IP | Excluded from reservation policy | Required |
| Unique IP reservation | No | Required |

F01 established the route evidence contract. Later batches add the Entry worker, lease admission,
monitoring and rebuild. [Per-hop verification](#per-hop-verification),
[monitor and recovery](#monitor-and-recovery).

On 2026-12-07, controller vet, the full regular and race suites, and 50 repetitions of both F01
tests passed on Linux. The signer regression exercised the single-source, multi-source V1 and
generation-bound V2 signers with single-hop and double-hop fixtures.

### Batch F F02 entry observation contract

The exit probe measures public egress through both hops. An entry observation requires a separate
probe in the hop namespace, which normally contains no processes and has dedicated firewall rules.
F02 adds the readback verifier and the evidence model for that observation.

The combined readback must contain the sealed baseline, the exit permits and the timed entry probe
window in that order within the input and output chains. The verifier strips the window and then
the exit permits, checks that the four permit handles are distinct, and compares the remaining
policy with the sealing session's baseline. The exit permit's counter may advance without changing
rule identity. An expired window is recognized for cleanup only. A failed readback or baseline
comparison marks the hop drifted. The ordinary hop verifier continues to expect a sealed policy
with just the exit permits. [Hop policy verifier](../services/network-agent/internal/agent/hop_probe_policy.go).

The evidence combiner expects two independently verified observations from the same route
generation. Each observation must carry at least two sources and a public IPv4 address. Entry must
finish before or when exit begins, the full interval has an 80-second limit, and the two addresses
must differ. The combined evidence carries the entry observation's time as the freshness bound.
The respective probe verifiers remain responsible for source consensus, topology, handshakes and
clock checks. [Evidence model](../services/network-agent/internal/agent/managed_route_entry_evidence.go).

Using the same two fixed sources as the exit is proposed. Worker review still needs to establish
the latency within the shared time budget. Tests compose the existing nftables captures with exit
permits and exercise synthetic evidence. Live entry probing and helper and reservation integration
remain pending.

On 2026-12-07, `go vet`, the full regular and race suites, and 50 repetitions of each of the seven
focused F02 tests passed on Linux.

#### F02.7 Entry probe window lifecycle

The lifecycle verifies the owned hop's identity, closed firewall and empty process inventory before
opening. The Entry worker gets the hop namespace as descriptor 3 (`--namespace-fd 3`); it checks
the descriptor is a network namespace (`fstatfs`, `NS_GET_NSTYPE`) and closes it before any request,
so the hop namespace is never kept alive by the worker. On Linux the nftables check and transaction use a pinned descriptor validated against the
recorded namespace identity and token. The callback runs only after a valid active readback. It
must honor its deadline and wait for any processes it starts.
Afterward the lifecycle checks the active policy and rule handles again. The exit packet counter may
advance.

Cleanup has its own context. It attributes the window, deletes only its two temporary rule handles
and timed set, then confirms the original session baseline, exit permit handles and an empty process
inventory. Final readback determines whether cleanup succeeded even if the nft command reported an
error. An unconfirmed cleanup marks the hop drifted and returns `ErrProbeCleanup`.

The kernel element timeout is 30 seconds, the callback deadline is at most 12 seconds, and the
cleanup budget is 20 seconds. The eventual entry and exit verification chain shares one 80-second
budget. F02.7 completed kernel acceptance with synthetic callbacks. [Test procedure and results](DEV-LINUX-VM.md#f027-entry-probe-window-kernel-test).

#### F02.8 to F02.10 Restricted worker and combined route evidence

The entry runner uses the existing `egresslab-probe` executable with its two fixed HTTPS source
policies, bounded output and restricted environment. It verifies the recorded hop's namespace
descriptor and loopback token, then uses that descriptor to enter the namespace. `setpriv` sets
the non-root UID and GID, clears supplementary groups and capabilities, and sets `no_new_privs`.
The existing Single-hop runner requires a lab name. The Entry runner is internal and uses the
explicit [G1 startup provisioning](#g1-opt-in-double-hop-validation).

The combined attempt takes one lab guard and holds the topology read lock from the first entry
observation through exit validation and the final pin. The 80-second deadline and clock validation
span both hops. Entry uses consensus from both fixed sources and verifies its handshake. The
existing exit probe checks both handshakes and its consensus, and invokes the combined evidence
validator immediately before sticky IP assignment. Entry has no sticky IP. If the generations,
IPs, source consensus or timing fail validation, the attempt returns no combined evidence and
does not set an exit pin. Unconfirmed cleanup keeps the route faulted. F04 and F05 consume the
combined evidence for reservation and lease admission.

The restricted-worker test uses local WireGuard peers and a TCP listener at the source pin inside
the isolated runtime. It observes the real worker's privileges and namespace during the connection,
then cancels it and checks process, descriptor and firewall cleanup. The listener holds the
connection during TLS. F02 uses local peers and synthetic evidence. See [H2](#h2-experimental-application-traffic)
for later public HTTPS tests and [remaining acceptance](#remaining-acceptance) for outstanding
load and timing measurements. [F02 worker and kernel acceptance](DEV-LINUX-VM.md#f028-to-f0210-restricted-entry-worker-and-combined-evidence).

### Batch F F03 route probe authorization foundation

The helper refuses double-hop labs on single-source probe, legacy multi-source probe and
`ReserveEgressCandidateV1` before consuming a capability. Single-hop continues to use
`PermitMultiProbeV2` and the existing candidate authority. Revocation, deletion and retirement
recovery retain their existing scope. The double-hop candidate uses the verified exit address
for the existing global uniqueness contract.

`PermitRouteProbeV1` binds the profile, lab, ident.me pin and generation to the current helper epoch
and one attempt nonce. Its operation name distinguishes the combined policy in the signed intent.
The existing JSON fields, signing domain and Ed25519 implementation carry that intent. Helper
authorization must verify the lab's actual topology before accepting it. The controller signer
requires interface level 4 and the route-specific discovery policy.

The backend retains both complete observations. The helper's diagnostic envelope verifies both
sets of sources, public IPv4s, generations, handshake times, source timestamps, ordering and the
oldest observation time. The response nonce must match the accepted capability. The signature
authenticates the request claims. The evidence comes from the trusted helper and backend.

The capability is valid for up to 30 seconds at acceptance. The backend budget remains 80 seconds.
Like V2, route evidence expires at the earlier of 60 seconds from acceptance and 60 seconds from
the oldest observation. The in-memory route record owns both source slices and has its own
authorization state alongside V2 evidence.

On 2026-12-07, `go vet`, the full regular and race suites, and 50 repetitions of each focused
authorization, helper IPC and controller signer test passed on Linux. The route signing message
and signature match between the helper and controller. The existing golden vectors passed as well.

#### F03.7 Route probe IPC

An explicitly configured `RouteProbeTunnelBackend` enables `PermitRouteProbeV1` over the Unix
socket. The helper validates lab ownership, configured double-hop topology, the fixed probe pin
and the current generation before consuming the signed capability. A refusal at this stage
preserves any existing evidence. After acceptance, the attempt invalidates the previous evidence
and has at most 60 seconds to complete. Before publishing, the helper checks the generation
again and independently validates both observations and their freshness.

Protocol 1 carries the diagnostic result in the optional `route_probe` field. The client checks
the response against the requested operation, generation, nonce and request time window.
Disconnect, containment, shutdown and an observed generation change invalidate the in-memory
evidence. A failed accepted attempt faults the lab and uses the existing cleanup path. Uncertain
cleanup keeps the route quarantined and returns no evidence.

The route probe response is diagnostic and grants no lease or application traffic authorization.

On WSL, `go vet`, the full regular and race suites, and 50 repetitions of each focused route
probe and legacy refusal test passed. The Unix socket tests covered successful publication,
replay, disconnect, and a new helper epoch. The first regular run reported `WALL_CLOCK_STEPPED`
in the existing single-hop test `TestManagedMultiProbeInterrupted`. A sequential rerun passed.
The network agent cross-built for Windows amd64 and macOS amd64 and arm64.
The read-only Agy review of the F03.7 diff timed out after 90 seconds without findings returned.

The preceding foundation commit's CI run completed with nine successful jobs, two cancelled
macOS Go jobs and a failure in the Soak scripts Python step. All 182 Python soak tests passed
locally on WSL and in the Ubuntu 24.04 Lima guest. F03.7 CI passed, including Soak scripts.
The cause of the earlier failure remains undetermined. [CI run #185](https://github.com/VanChung369/egresslab/actions/runs/47823641773) · [CI run #186](https://github.com/VanChung369/egresslab/actions/runs/47827163112)

#### F03.8 Route target discovery

The helper advertises interface 4 when the route probe backend and capability verifier are
configured. `RouteProbeTarget` reports `PermitRouteProbeV1` for a configured double-hop lab.
Interface 3 remains the default. Legacy target discovery can report double-hop topology as V2
diagnostic metadata. The controller requires the route-specific target before it signs a route probe.

#### F04 Shared reservation admission

The double-hop candidate capability `ReserveRouteEgressCandidateV1` binds one verified combined
attempt to its current helper and route generation. The helper verifies the configured tunnel
again, consumes the evidence once, and records the candidate in the existing retirement store.
The controller independently checks both hops, the signed intents, and the candidate receipt.
The candidate uses the exit public IPv4, with freshness bounded by the oldest observation and
the original acceptance deadline.

Both topologies reserve under the same OS lock and durable journal. An address held as an exit
conflicts across profiles, runtimes and topologies that share the authority. The index stores
exit addresses only. The CLI can return a durable double-hop hold when the helper is
provisioned. The default helper refuses prepared leases for double-hop. An expired hold still needs
confirmed generation retirement before the authority releases its address.

| Acceptance | Controlled test coverage |
|---|---|
| Discovery | Unix socket replies advertise interface 3 by default and interface 4 with the route backend. Route target discovery refuses single-hop and mismatched policy. |
| Authorization and freshness | Candidate tests cover cross-policy refusal, wrong nonce and generation, bad signatures, replay, the original deadline and the oldest observation. The receipt names the exit address. |
| Uniqueness | The journal rejects equal exits across topologies and across double-hop routes, and admits distinct exits when entry addresses match. Two controller processes with distinct runtime IDs contend for the same exit IP and persist exactly one hold. |
| Retirement | Helper tests cover uncertain cleanup and retry for the same generation. Controller tests retain the durable hold after an unconfirmed revocation. The route probe restart test checks evidence invalidation across helper epochs. |
| Lease preparation | The helper refuses preparation for a double-hop candidate without an explicitly provisioned route monitor. The controller's prepare workflow refuses double-hop before committing a hold. |

Both Go modules passed vet and the full regular and race suites on WSL. The 34 focused helper
IPC tests and 73 focused controller tests each passed 50 repetitions. Focused route tests
also passed on native Windows. Agy's read-only F04 review timed out after 90 seconds without
returning findings.

F04 ends at a durable hold. Later batches add worker provisioning, monitored Connect, controlled
rebuild and [live HTTPS validation](#h2-experimental-application-traffic).

#### F05 Double-hop monitoring

Admission verifies public egress at both hops. The monitor checks both namespace identities,
WireGuard interfaces, firewalls, handshakes, and the exit peer's path through the entry. Only
the exit makes public IP observations during monitoring. Both sources must agree with the
reserved exit address, and the route must already have that address pinned.

The helper provisions the route monitor separately from the route probe. In a controlled
runtime, provisioning allows a signed preparation for an admitted route. Preparation inherits
the original evidence deadline. Subsequent checks renew only monitoring health while the
previous health is still valid. Interface 5 refuses Double-hop application traffic and proxy
planes. H2 adds a separate opt-in at interface 6.

| Setting | Limit |
|---|---:|
| Routine monitor interval | 20 s |
| Monitor execution budget | 30 s |
| Health lifetime | Up to 60 s |
| Unanswered source recheck | 2 s |
| Scheduler tick | 1 s |
| Maximum handshake age | 180 s |
| Minimum traffic-window health | 14 s |

A source that gives no answer on an intact route schedules another check without renewing
health. A clock step can also prevent renewal. A changed exit or invalid route faults the
attempt. An explicit generation contradiction stays recorded through cleanup and prevents a
retirement proof for that generation. An uncertain cleanup keeps the retirement record and
the durable hold. The authority releases holds through the existing retirement protocol.

The F05 tests use synthetic source responses for route-monitor timing. H2 exercises a public
stream across renewals on Lima. Public mixed-topology load and latency under CPU contention
remain open. [F05 kernel acceptance and cycle timings](DEV-LINUX-VM.md#f05-double-hop-exit-monitor-kernel-test).

The mixed-topology helper test completes a Single-hop check while a Double-hop check is blocked.
It then faults the Double-hop check and confirms the other lease remains healthy. The route
tests cover unanswered sources, health expiry and a clock step at publication, generation
contradiction, cleanup uncertainty, and both application traffic gates. Agy's F05 review
reached its 90-second deadline without findings returned.

#### F06 Double-hop recovery

One controlled recovery attempt holds the profile's binding lock from preflight through
reservation. It requires an approved recovery policy, the original runtime and helper epoch,
the faulted Double-hop lab, and the two approved role-specific stage IDs. Stage rechecks happen
before retirement and again before connect.

The authority first releases the exact old hold using a retirement receipt. The helper retains
the topology of candidate-bearing faulted labs after confirmed cleanup so the controller can
identify them. The topology label carries no retirement authority. A missing or mismatched
old lab, a lost receipt, or ambiguous retirement stops the attempt. After an unconfirmed release,
the controller rereads the journal for reconciliation.

After release and deletion, recovery creates a fresh lab and hop and connects both approved
stages. A single combined probe supplies the evidence for the new reservation. SameIP compares
the verified exit address with the previous hold before the candidate is signed. The journal
transaction revalidates the route identity, the previous hold's exact replayed record and the
new Exit IP under the shared OS lock. A competing hold can therefore win the address between
release and rebuild, including a Single-hop hold.

The result carries the known lab and any confirmed new hold when an attempt stops. An uncertain
commit requires journal reconciliation before deleting the rebuilt lab. Recovery ends at a
durable reservation. G2 exposes this attempt through `rebuild-route-once`. H4 shares the
rebuild with Desktop recovery and adds lease preparation to the automatic attempt.

The disposable WSL and Lima runs verified that a held namespace descriptor blocks confirmed
retirement, then verified fresh namespace ownership and new combined evidence after retirement
and rebuild. [Kernel acceptance](DEV-LINUX-VM.md#f06-double-hop-recovery-kernel-test).

Agy's read-only review timed out after 90 seconds without a result.

#### G1 Opt-in Double-hop validation

The Linux helper provisions the Entry worker, Exit worker and route monitor at startup
when launched with `-experimental-route-validation`. It requires the authorized
lifecycle, WireGuard vault, managed tunnel, generation-bound multi-probe and proxy
setup, with at least two configured tunnel slots. The existing UID and GID separation
rules apply. Worker initialization must succeed before the helper serves IPC.

| Helper interface | Double-hop operations |
| --- | --- |
| 3 | Stage and connect a route. This is the default. |
| 4 | Discover the route target, verify both public egress observations and issue an Exit candidate. |
| 5 | Prepare and monitor the verified Exit lease. |
| 6 | Admit controlled application streams for a healthy, prepared reservation when explicitly provisioned for [H2 traffic](#h2-experimental-application-traffic). |

Run `egresslab-controller-lab -approve -prepare-route reserve-egress PROFILE_ID NAMESPACE`
for an already-configured Double-hop lab. The opt-in requires interface 5 and discovers the route probe
policy before signing. It reserves the Exit address through the shared authority before
preparing the lease from the same live hold. Preparation uses the original evidence
deadline. A missing, invalid or late receipt leaves the committed hold in the journal
for reconciliation. Plain `reserve-egress` on a Double-hop profile still returns a durable hold at
`state: reserved`. The opt-in returns `state: prepared` and `activation_allowed: false` on success.
The prepared route can renew monitor health. Application traffic,
production deployment, and recovery supervisor integration remain outside G1.
[Startup and kernel acceptance](DEV-LINUX-VM.md#g1-opt-in-double-hop-helper-startup).

Agy's read-only G1 review timed out after 90 seconds without a result.

#### G2 Controlled validation workflow

| Command | Effect |
| --- | --- |
| `-approve prepare-monitored-route PROFILE_ID NAMESPACE` | On helper interface 5 or later, verify both hops once, commit the Exit hold and prepare its monitored lease. The report contains the original evidence and elapsed probe, candidate, preparation and total times in milliseconds. |
| `route-monitor-status RESERVATION_ID` | Read the journal and the original helper's lease status without running a probe. `healthy` is the helper's observation at the time of the read. The journal and helper do not form a single transaction. |
| `-approve rebuild-route-once RESERVATION_ID ENTRY_STAGE_ID EXIT_STAGE_ID` | Confirm retirement of a faulted Double-hop route, rebuild with the two specified stages and try to reserve the same Exit IP once for the new generation. |

An unconfirmed preparation retains the hold. If stdout closes after a mutation commits,
`list-reservations` shows the durable result. A successful rebuild stops at `state: reserved`.
The rebuilt hold does not authorize lease preparation or application traffic. The monitor logs
each successfully published Double-hop renewal's duration separately from status read latency.

#### H1 Desktop monitored Connect

Desktop Connect can create, reserve and monitor a direct Double-hop WireGuard route on interface 5
or later. Each helper call has its own bound, a little longer than helperctl's own limit so only a
hung launcher reaches it (`labops/helper_bounds.go`): 45 s for each read (runtime, labs, target, the
two stages), 150 s for create, connect, the candidate and the preparation, 215 s for the combined
probe; create and connect retry `LAB_BUSY` like Single-hop. Once the binding is held (it waits up to
215 s), the whole connect ends within 10 min. The CLI sets no bound. Any probe error after the
capability is accepted faults the lab, a source without an answer among them, common right after a
connect. When the probe faulted the route and the profile has no hold, the controller deletes the
lab as Disconnect does and builds the route again, up to 3 attempts 5 s apart. Any other failure, a
hold, or a cleanup that fails ends the connect; the last faulted lab stays for Disconnect. On interface 5, a healthy, owned lease appears as **Monitored** with IPC state `attention`
and `monitor_only: true`. H3 adds [Desktop endpoints](#h3-desktop-endpoints) on interface 6.
Disconnect uses the retirement and release protocol. [Native macOS acceptance](DEV-LINUX-VM.md#h1-desktop-monitored-double-hop).

#### H2 Experimental application traffic

Provision a disposable Linux helper with `-experimental-route-validation`, `-experimental-route-traffic`,
`-enable-proxy`, the required worker identities and at least two tunnel slots. Interface 6 reports
that the helper has the traffic backend, proxy dialer and a valid non-root proxy UID. Each stream
still requires a signed capability for the exact reservation, route generation and destination.
`egresslab-controller-lab -approve serve-route-socks RESERVATION_ID PORT` serves authenticated
SOCKS5 on loopback for a healthy, prepared Double-hop lease. Desktop activation through this
interface was added in H3.

The helper reads back kernel state for both hops and the Exit peer's path through Entry before
opening each application window. Normal close verifies the sealed policy and reads both hops
back again. Only the lab namespace opens the IPv4 TCP gate on the Exit interface for the
dedicated proxy UID and replies from its conntrack-marked connections. The 10-second nftables
element expires in the kernel even if normal cleanup fails. The Entry namespace carries the
encrypted Exit underlay and has its separate probe rules.

During an Exit check, the monitor overlay can carry existing admitted streams within their
previous health deadline. A new dial must wait for an application window and pass admission when
the window opens. An unanswered source extends no health. Expiry, a changed Exit IP or a generation
contradiction stops stream authorization. Unproven retirement leaves the durable hold in place.

Lima acceptance observed public HTTPS at the reserved Exit IP, DNS over the route, and a
download across two renewals. Separate Entry and Exit faults stopped application traffic.
The Linux IPC regressions exercise active-stream failure with synthetic observations and a fake
gate backend. [H2 procedure and Lima packet-capture evidence](DEV-LINUX-VM.md#2026-12-08-lima-application-evidence).

#### H3 Desktop endpoints

A Double-hop route shows **Ready** once the original trusted interface 6 helper reports the bound
Double-hop lab and a healthy prepared lease for the journal's reservation. Readiness helps the UI
offer Start. The controller checks the lease again before binding a port. The helper checks traffic
admission separately for each stream, including streams used for hostname resolution.

Start and Stop use the existing loopback listener and authentication settings for SOCKS5 and HTTP
CONNECT. Endpoints on one profile share its Exit reservation and tunnel generation. Credentials
can be rotated after their endpoint stops. Check Connection compares the HTTPS response through
the listener with the reserved Exit IP.

A fault blocks new application traffic. Without a recovery policy the listener can show
**Degraded**. Stop remains available. Stop all listeners on the profile before Disconnect,
which requires retirement evidence to release the hold. A controller restart leaves listeners
stopped.

#### H4 Full-route recovery

Recovery is opt-in. The first served endpoint pins the authority, original helper epoch, both
role-specific stages and the profile's policy. Endpoints on the same profile share one supervisor
and one attempt budget. The default policy is disabled, with SameIP enabled and three attempts
when enabled. `rebuild-route-once` uses the same profile recovery lock and remains a manual
reservation-only operation.

Only a fault confirmed by the original trusted interface 6 helper starts recovery. The supervisor
suspends all endpoints and ends the old clients. Before releasing the old hold, it checks the
approved stages, endpoint bindings, policy and completed client drain. It consumes one attempt
before the first runtime mutation. An uncertain retirement preserves the old hold and ends the
attempt.

Each phase of a rebuild (release; list and delete; create; connect; reserve and prepare; after the
preparation) has its own 300 s, and the attempt, its 215 s binding wait included, ends within 10 min
(`RouteAttemptLimit`). An attempt holds the operation gate throughout, so no longer than that, and
releases it before the backoff. An attempt cut at its limit stops like a failed phase: what it made
stays for the snapshot and a disconnect.

After confirmed retirement, the rebuild uses a fresh namespace and generation. One combined
probe verifies both hops. SameIP compares the new Exit IP with the prior Exit IP. A competing
reservation can claim the released address first. The controller prepares the monitored lease
from the live result of the same reservation attempt. Failed or unconfirmed preparation leaves
the new hold available for reconciliation.

The controller revalidates every remaining endpoint and publishes the new generation to all of
them together. The ports and listener identities carry forward. Each replacement gets a new DNS
cache and client set. Old TCP connections end, and new connections enter through the usual
signed helper admission. A failed publication leaves the new hold, and stopping the final
endpoint cancels recovery. The controller records interrupted work on restart.

## Per-hop verification

- Topology: both namespaces own their markers, hold only `lo` and their `wg0`, and match their policies (the hop namespace's with exactly the two permits).
- Each hop: `wg show` checks as today (key, one peer, pinned endpoint, `0.0.0.0/0`, keepalive, fwmark), a handshake at most 180 s old on both, and the network readback in each namespace. Each hop's handshake is judged on its own; the evidence carries the older one.
- No `ip` or `wg` readback shows which namespace holds a WireGuard socket, so the path through the entry is shown by:
  - `ss -uan` listing the exit's listen port in the hop namespace and in neither the VM namespace nor the lab (kernel WireGuard sockets are listed; seen, below);
  - the hop permit's counter advancing across the exit's first handshake;
  - the VM drop table for the exit's mark, so a misplaced socket reaches nothing even between checks.
- The entry-side probe worker uses a dedicated hop window for each fixed HTTPS destination.
  The helper verifies the entry interface, both exit permits and the namespace process inventory.
  An unconfirmed window close faults the route. A double-hop candidate requires two observations
  with distinct public addresses for the same generation. [F02 contract](#batch-f-f02-entry-observation-contract).
- A handshake is never taken as proof of a working route; the egress check through both hops is.

Kernel behaviour, checked 2026-12-06 in `egresslab-kernel` (Linux shared with WSL2's distros; only throwaway namespaces and links inside them, the root namespace empty of test objects before and after): "Kernel checks for multi-hop" in `docs/DEV-LINUX-VM.md`.

- A link created in namespace `h`, moved to `l` and brought up there keeps its sockets in `h`: `ss -uan` lists its port in `h` only.
- `ip -n h link add X netns l type wireguard` creates the link in `l` with its sockets in `h`.
- Its encapsulated packets cross `h`'s output hook with the link's fwmark.
- Deleting `h` first leaves the link in `l`, with no socket.

## Monitor and recovery

Each Double-hop monitor check verifies both namespaces and tunnels before probing through the lab.
See [F05](#f05-double-hop-monitoring) for health renewal and [H2](#h2-experimental-application-traffic)
for its interaction with active streams. The explicit [G2 rebuild](#g2-controlled-validation-workflow)
recreates both hops after proven retirement, requires the same Exit IP and stops at a new durable
reservation.

## Capacity (P1.5)

Implemented in the helper's topology admission and profile registry for batch E.

- **Tunnel slots.** Keep the configured limit of 1, 2, 4 or 8, with a default of 1. A single-hop route
  claims one slot and a double-hop route claims two. The helper derives the cost from the authorized
  topology. The request carries no capacity count. Each profile has one registry entry carrying its
  immutable slot cost. Admission and published snapshot validation both sum those costs. Hitting the
  slot limit returns `LAB_BUSY`.
- **Namespaces.** Count each managed lab under the existing limit of eight, including labs without a
  tunnel. A double-hop connect also reserves one namespace for its hop. Its lab is already counted,
  and subsequent lab creates count the reserved hops. Hitting this limit returns `LAB_LIMIT`.
  With eight tunnel slots, four double-hop routes fit when they have the eight namespaces to themselves.
- **Admission and cleanup.** Check both limits while holding the exclusive lifecycle lock. Claim both
  resources together after authorization and before the route backend creates kernel objects.
  Capacity refusals leave both counts unchanged and the capability unused. Keep the claim through
  setup, rollback and quarantine until route retirement has established that its resources are gone.
  An uncertain cleanup keeps the claim. Cleanup retries release the same claim at most once.
  The lab still counts until its own deletion. The existing recovery gate handles leftovers after a
  helper restart.
- **Streams.** Keep the helper-wide limit of 32 and the existing reserved-share and burst formula in
  `proxyCapacityShares`, based on the configured tunnel slot limit. A profile draws one share
  regardless of its route's hop count. Each admitted stream draws one slot until its handler returns,
  including streams whose route has since been rebuilt. Shares stay fixed as routes come and go.
  The control reserve is unchanged.

Acceptance cases for the wire review include a mixed deployment at the slot limit, the namespace
limit reached with unused tunnel slots, concurrent claims for the last available capacity, rollback
with proven or uncertain cleanup, and a stream that stays charged to its profile during recovery.
At two configured slots, one double-hop route uses both tunnel slots and gets the same 8 reserved
streams plus up to 16 burst streams as a single-hop profile under that configuration.

## Changes by component

| Component | Change | Review |
|---|---|---|
| Helper backend (`agent`) | route record; hop namespace seal and verifier; exit link born in it; VM drop table and hop permits; verification, location and cleanup across three namespaces | separate (privileged helper) |
| Helper lifecycle (`helperipc`) | a signed `ConnectRouteV1 {profile, namespace, entry_stage, exit_stage}`; the helper names the hop namespace; `ListLabs`, `LeaseInfo` and `MultiProbeTarget` report the topology; capacity counts both hops | separate (helper wire) |
| Vault | one stage per hop: `(profile, role)` | separate (vault format) |
| Recovery tooling | `egresslab-lab-recover` and the recovery gate know hop namespaces, their markers and the exit drop tables | separate (helper) |
| Controller | `RoutingProfile.route {topology, transport}` (`control/store.go:29`); a missing field reads as single hop, direct; connect and recovery call the route connect; import per hop | profile format change |
| Desktop | profile editor topology choice; Topology nodes `hop:<profile_id>:entry` and `hop:<profile_id>:exit`, with `tunnel:<profile_id>` kept for one hop (`desktop/topology.go:150`) | normal |
| Scripts | `multi-hop-smoke.py`, recovery and soak runs | normal |

No version negotiation and no fallback: an older helper refuses `ConnectRouteV1`, and helper, helperctl and controller upgrade together, as for Step 30B.2.

## Provider-managed multi-hop

- A provider's multi-hop server is one WireGuard config to EgressLab: a single-hop route. EgressLab verifies its exit only and never reports the hops inside the provider as verified.
- It needs no helper change; at most a label on the profile.

## Transport (later)

Constraints a non-direct transport must meet, recorded now so the topology does not close them off (design: `docs/TRANSPORT-EXTENSIONS.md`):

- A relay process cannot run in a lab or hop namespace, which must hold no process.
- Its death must leave no path: WireGuard's UDP must have no route but the relay's.
- The endpoint policy (a unicast IPv4 literal or a public name) would need a reviewed exception for a local relay address.
- Readiness, health, cleanup and ownership must be verifiable like a hop's.

## Progress

- F03, controller side (2026-12-06; integrated, not installed): `RoutingProfile.route` and state version 2 (`docs/ARCHITECTURE.md`, "Data model"); `double_hop` is stored and refused at create-lab, stage, connect, probe, reserve and an endpoint start (`ROUTE_TOPOLOGY_UNSUPPORTED`, before any helper call), at each new stream's guard, and by every signer that builds a route; teardown never checks it; `provider_multi_hop` connects as a single hop. The app decodes the route. One stage per hop (the vault) waits for the helper work.
- The route record binds the hop namespace, the lab namespace and their shared generation. F04
  and F05 add [reservation](#f04-shared-reservation-admission) and [monitoring](#f05-double-hop-monitoring).
- Helper groundwork for M02 and M04 (2026-12-06; tested with fakes, not integrated):
  - Hop namespace: create and seal, read-back before the entry tunnel, delete (`hop_namespace.go`). Markers and recovery list hop namespaces; recovery deletes an orphan one only with `lo` alone and once its lab is gone.
  - Exit drop table `egresslab_xd_<16 hex>`: install and read-back (`exit_underlay.go`); recovery reports it and never removes it.
  - Hop permits: install and read-back with the output counter (`hop_permits.go`). Their nft listing is written out and not yet confirmed on a kernel.
  - The next helper build's recovery scan, preflight and startup gate see hop namespaces and exit drop tables, with no double-hop route. The soak inventory counts both.

- Route backend, slice C (2026-12-06; tested with fakes, not integrated; `managed_route*.go`):
  - A route record keyed by the lab holds both tunnels, one generation and the permits; its fault is derived from either hop. Both tunnels are tracked before their kernel objects, so a failed rollback stays visible to `CleanupStage`, preflight and `DeleteLab`, which refuses while a route is tracked.
  - Connect order: hop namespace, entry, exit lookup in the hop namespace (through `wg0`, from an entry address, which the input permit then names), drop table read back, permits, the lab's inventory, exit link. Exit endpoint: a public IPv4 literal, port not 53 or 853, not the entry's server. Explicit MTUs above the derived ones are refused.
  - A route tunnel's link is attributed by its ifindex, under its own name, between `link add` and its alias, read with its own timeout so a cancelled request still records it; a link `link add` reported created counts as seen even if the inventory misses it. If that inventory fails, the rollback reads it again under the same write lock; if that fails too, the unaliased link is left and the route stays tracked, as for a single-hop tunnel, which keeps the stricter rule throughout.
  - Removal in the order above, each object proven gone by a fresh inventory. A table is removed only if the route ran its creation and it still holds the route's rules; one it never tried to create is left for the recovery gate. A link that vanished without our delete, a device nothing attributes, a colliding table, or a hop namespace present but not owned leaves the route tracked and faulted.
  - A failed probe faults the route and leaves its removal to `CleanupStage`, which takes the write lock. While a cleanup waits for it no new namespace guard is given, so steady probes and windows in other labs cannot starve it (single-hop root cleanup too). Every exported method refuses a hop namespace name.
  - Every route verification, the exit's pre-peer check included, requires the hop namespace to hold no process. A link proven removed that reappears stops a resumed removal.
  - Tests: a rollback at each kernel change, failing before and after it takes effect; resumed removal, a link back during it; link and table identity; preflight drift and inconsistent records; a route beside a single-hop tunnel; forced interleavings of verification, cleanup and preflight across two labs, run 20 times under `-race`.
- Probes and windows through a route (2026-12-06; tested with fakes):
  - Both hops' latest handshakes are read and judged at the same instant, each on its own; `HandshakeAt` is the older, so the helper's and controller's existing checks judge the weaker hop. Per-hop fields wait for slice D's wire.
  - The route verification run before the first window and after each one checks the hop namespace's processes and firewall; no separate check is added.
  - Tests: the older hop's handshake, a stale, future or foreign one on either hop, a busy or drifted hop before, between and after windows, no-answer with and without a busy hop, a clock step at the finish, the single-source probe, traffic windows, and probes and windows interleaved with cleanups of both labs under `-race`.
- Namespace identity and retirement, D1 (2026-12-06; tested with fakes and on isolated WSL 6.6):
  - Identity: the namespace file's inode and the VM namespace's nsid, read through one handle (netlink in the helper's own namespace), plus a random token set as `lo`'s alias at creation. Recorded in memory and in the marker (version 2). Deletion, adoption, preflight and a single-hop disconnect compare all of it; readbacks compare the handle part.
  - On 2026-12-07, creation moved to a fresh, pinned namespace before publishing its name. The
    marker records the identity before the bind mount. Link and process inventories use a descriptor
    for the recorded namespace. The helper and recovery share a lock for name and marker changes.
    The final unlink still depends on the name. See [the separate D1 review](#d1-helper-review).
  - A namespace unlinked by the helper, or whose name went missing or now holds another namespace, retires: it is forgotten, and its marker removed, only once the kernel answers that no live namespace has its nsid (or another owned one holds it with another inode) and its name is free. A namespace never recorded is never deleted.
  - Route removal checks both names before any inventory. A link missing without our `link del`, or only because the namespace that delete ran in is no longer listed, stays unproven even with that namespace dead (the kernel drops the nsid before device teardown). The route stays quarantined with the root tables it still needs. A single-hop tunnel whose lab lost its name stays quarantined too. [D2 MVP retirement contract](#d2-mvp-retirement-contract).
  - Recovery reports retiring, unproven (no identity: legacy or incomplete markers) and replaced namespaces and never removes them; their tables are kept and a hop waits for its lab. An orphan is deleted only while its marker reads as when it was checked, and its identity is compared again right before the unlink. A later `Clean` settles only the retirements it started, matched by identity. The recovery CLI says to keep orphan underlay tables until a kernel restart. Marker entries of any file type count, and a marker directory that is a dangling link or not a directory is unreadable. The soak precheck refuses any marker entry; `leftovers` counts them.
  - Tests: unlink with the namespace held, a name lost or replaced (inode and nsid reused too), a lookup error, a cancellation after the unlink, nsid reuse, creation refusals (a foreign token too), a failed `link del` before the hop died, recovery retrying its own retirement and leaving others' (a reused name too), malformed netlink replies, a takeover during an orphan's checks; 26 mutations caught, then 19 more after review.
- Route verification evidence, D2a (2026-12-06): a probe's exit handshake must be matched by packets
  on the hop's output permit counter, read after the handshakes. The isolated WSL 6.6 test confirmed
  both handshakes with local peers and the exit packet counter. Production socket placement and
  entry-side public address observation remain open.
- Tests (2026-12-06, after D1, D2a and the review fixes): Go on Windows, network-agent 1815 pass, 0 fail, 3 skip (Linux-only or symlink rights), controller 1142 pass, 0 fail, 1 skip (the symlink test); WSL `-race` network-agent 2125 pass, 0 fail, 1 skip (the real-kernel test), controller 1146 pass, 0 fail, 0 skip, no race, route tests 20 times; frontend 343 pass, `svelte-check` clean.
- Isolated WSL 6.6 (2026-12-06): configured and verified a two-hop route, opened and closed its
  traffic window with a synthetic pin, observed the exit's socket placement by its test listen port,
  and verified cleanup. The low-MTU exit uses IPv6 configuration readback because Linux removes
  the link's IPv6 sysctl below 1280. The peers lived entirely in the isolated kernel test network.
  [Kernel run evidence](DEV-LINUX-VM.md#isolated-two-hop-backend-run-on-wsl-66-2026-12-06).
- E implements helper interface 3. `ConnectRouteV1` signs the profile, lab and the two ordered
  stage IDs. Each route stage signs its role and the config's SHA-256. Vault format 2 authenticates
  the role with the profile and stage IDs. Existing single-hop stages retain their associated data
  and load from either vault format. A route holds two tunnel slots and one extra namespace until
  cleanup is confirmed. The existing proxy capacity remains charged by profile.
  A helper from before interface 3 cannot reopen a vault that contains role-bound stages.
- G adds explicit `create-route-lab`, `route-stage-info`, `route-stage-config` and `connect-route`
  commands to the controller lab CLI. Route staging takes config on stdin. Connect answers
  `tunnel_configured` and leaves public egress and reservation to the later preparation step.
  The helper reports its built topology in lab, probe target and lease metadata. G2 and H1 wire
  monitored preparation into the validation CLI and Desktop Connect.

## Remaining acceptance

| Batch | Scope still open |
|---|---|
| D1 | Review pinned creation, identity-based inventories and the shared lock. Accept the root trust boundary before deployment. |
| D2 | Production acceptance of socket retirement after unexpected resource loss. |
| D3 | Local mixed single-hop and double-hop traffic windows and queued cleanup measured on Lima. Production workload and end-to-end timings remain open. |
| D4 | WSL 5.15 and the remaining kernel acceptance cases under load. Lima 6.8 exercised local peers, socket placement, retirement and route rebuild. |
| E | Review the interface and vault migration, then verify the installed helper and tool pair on a disposable runtime. |
| G3 / J1 | At `c5bd831`, Lima passed 10/10 idle after correcting the disposable guest's clock setup and 10/10 under controlled CPU load. At `8fd8b93`, WSL 6.6 passed 10/10 under load and failed idle at 8/10 on wall-clock steps. At the release candidate `bca243c`, WSL 6.6 passed 10/10 under load and 10/10 idle, with clock steps during idle; Lima at the candidate, an idle rerun under a still clock and WSL 5.15 (blocked here) remain open. [WSL results](DEV-LINUX-VM.md#2026-12-09-native-windows-j1-and-wsl-66-cohorts-at-8fd8b93), [candidate](DEV-LINUX-VM.md#2026-12-11-wsl-66-cohorts-at-bca243c), [J1 kernel matrix](DEV-LINUX-VM.md#2026-12-08-j1-results-at-c5bd831) |
| H / J1 | Single-hop Desktop fault and recovery cases on the acceptance revision. The native Windows Double-hop checklist passed 21/21 at `8fd8b93`, and 20/21 at `bca243c` with the full `yarn tauri build` and budget exhaustion; its cleanup follows the soaks. [Native results](DEV-LINUX-VM.md#2026-12-09-native-windows-j1-and-wsl-66-cohorts-at-8fd8b93), [candidate](DEV-LINUX-VM.md#2026-12-11-native-windows-walkthrough-at-bca243c) |
| J | Public mixed-topology load, production workload measurements and soak. One Double-hop route has [public Lima evidence](DEV-LINUX-VM.md#2026-12-08-lima-application-evidence). |
| K | Transport extensions and obfuscation, K.A to K.I. K.A recorded 2026-12-11: wstunnel chosen conditionally. K.B implemented the same day: the network agent's internal transport core, `direct` only, unit-tested and not called yet. K.C ran the same day: 11.1.0 pinned, audited and tested on loopback in a disposable guest; its adapter declared but not registered; 11.1.0 does not meet the conditions, and its retry storm is not fixed upstream. K.D followed: the supervisor, dedicated identity, executable and environment checks, unwired. K.E started: a per-hop route plan gates both direct connect paths; every relay plan is refused. K.F started: a managed health check and resource demand, unwired. K.G started: a controller per-hop transport plan, unwired; no state version 3 written. K.H started: the desktop shows each hop's transport; only `direct` can be chosen. K.I started: the direct regression passes; no managed route runs yet. The first version adds a transport on the entry hop only; nothing reaches a real runtime before the direct engine's J acceptance. See [transport design](TRANSPORT-EXTENSIONS.md). |

## D1 helper review

The helper creates a child in a fresh network namespace and keeps its stdin open until publication.
The helper pins the namespace, assigns an NSID, writes and reads back the token, records the marker,
then publishes the name with `ip netns attach`. It verifies the published name against the pinned
identity. Link inventories enter the pinned descriptor with `nsenter` from util-linux. Process
inventories compare `/proc` thread namespace inodes with the pinned inode.

An exclusive `flock` on the marker directory coordinates name and marker changes through unlink
among participating helper and recovery processes. A conflicting owner makes the operation return
busy. The final `ip netns delete` still resolves a name after the identity check. An unrelated root
process or an older tool that bypasses the lock can change the mount between those operations. The
helper's guarantee requires exclusive administration of EgressLab namespace mounts and markers.
Uncertain inventory or retirement leaves the affected resources tracked.

## D2.1 WireGuard socket placement evidence

The Linux backend can observe socket placement for a complete, tracked two-hop route while holding
the topology lock. Both tunnels must belong to the same nonempty route generation.

| Evidence | Entry | Exit |
|---|---|---|
| WireGuard interface | `wg0` in the hop namespace | `wg0` in the lab namespace |
| UDP socket location | Helper root network namespace | Hop namespace |
| Listen port | Kernel-assigned, read from the pinned hop namespace | Kernel-assigned, read from the pinned lab namespace |
| Generation | Current route generation | Current route generation |
| Namespace identity | Root device and inode, and the hop device, inode, NSID and loopback token | Hop and lab device, inode, NSID and loopback token |

The collector verifies the route before and after the observation. It pins all three namespaces,
checks the recorded hop and lab identities, and reads both numeric UDP port inventories in all three
namespaces. Each listen port must appear only in its expected socket namespace, with one or two
rows for IPv4 and IPv6. The collector rechecks both listen ports and namespace tokens. A failed or
malformed inventory, a command diagnostic, missing sockets, extra placements, equal listen ports or
a changed identity makes the observation unavailable.

This is a snapshot of a live generation. The inventory matches by port. Reservation release still
requires the existing retirement proof, and uncertain cleanup retains quarantine. D2.1 is exercised
by the opt-in kernel test. [Implementation](../services/network-agent/internal/agent/managed_route_socket_evidence_linux.go), [test procedure and results](DEV-LINUX-VM.md#d21-wireguard-socket-placement-test)

## D2.2 Persistent socket observation

Socket observations use the lab's ownership marker under `/run/egresslab/netns/`. The hop keeps its
own ownership marker, and only the lab marker is rewritten when an observation is saved. Files
in `/run` can outlive a helper process within one kernel boot. The observation records the kernel
boot ID and has no persistence guarantee across a reboot.

| Marker version | Contents |
|---|---|
| 1 | Legacy process ownership |
| 2 | Process ownership and the namespace identity once recorded. New namespaces start at this version. |
| 3 | Process ownership, lab namespace identity and a socket observation for that lab |

The v3 observation pairs the lab and hop names, records both namespace identities and the root
device and inode, and carries two distinct listen ports and a valid generation. Its lab identity
must match the ownership marker. The reader rejects duplicate JSON keys at any depth, including
case-insensitive duplicates, for all three versions.

The writer holds the namespace ownership lock while capturing evidence and updating the marker.
It checks the marker owner by PID and process start time, preserves the creation timestamp and
namespace identity, and uses the private atomic file writer followed by readback. A conflicting
observation for the same generation is refused. A fresh observation for a different generation
can replace a previous one on the same owned lab.

The opt-in kernel test is the sole caller of the persistence path. Lease preparation, retirement
and reservation release keep their existing authorization rules. [Record model](../services/network-agent/internal/agent/managed_route_socket_record.go), [acceptance tests](DEV-LINUX-VM.md#d22-persistent-socket-observation-test).

## D2.3 Socket identity and retirement observation

The Linux kernel test reads `sk:<cookie>` from the extended `ss` UDP inventory. It uses the listen
ports to select the initial entry socket set in root and the exit socket set in hop. The two sets
must contain distinct cookies. After cleanup removes the links, the test searches for the original
cookies in the full root, hop and lab UDP inventories while holding the namespace descriptors.
An original cookie appearing at another port fails the absence check. A different cookie at an
old port leaves the original cookie absent. The local peer on port 51820 serves as the positive
control and must retain its cookies at the same port. [ss(8)](https://man7.org/linux/man-pages/man8/ss.8.html)

The test refuses malformed inventory rows, missing or duplicate cookies, exit failures and command
diagnostics. Its result covers the observed cookie values, pinned namespaces, kernel and `ss` version
in that run. The `ss` UDP code can use a procfs fallback for some failures. A production evidence
design would need to establish the inventory source and completeness explicitly. Cleanup and
reservation authorization continue to use the existing retirement checks. D2.3 keeps cookies in
test memory. [Linux socket diagnostics](https://github.com/torvalds/linux/blob/v6.8/net/core/sock_diag.c), [iproute2 UDP inventory](https://github.com/iproute2/iproute2/blob/v6.1.0/misc/ss.c#L3771), [test procedure and results](DEV-LINUX-VM.md#d23-socket-cookie-retirement-observation-test).

## D2.4 Quarantine after unexpected resource loss

A link missing outside the managed deletion lifecycle leaves both hops faulted and the generation
tracked. Cleanup retries keep both marks reserved and reopen no traffic window. A guard remains for
every link whose retirement is unproven. If the entry link disappears, cleanup can first retire the
still-present exit link and remove its drop table after confirming retirement. Cleanup checks the
identity behind a reused namespace name and leaves the replacement's links and namespace untouched.

A v3 marker provides diagnostic evidence for the observed generation. Cleanup still requires its
managed retirement checks, and a helper with an old marker still requires recovery before activation.
The loopback port reuse test demonstrates that an absent cookie can coexist with a socket on the
same port. Reservation release continues to require the existing authorization checks. [Test procedure and results](DEV-LINUX-VM.md#d24-unexpected-route-resource-loss).

## D2 MVP retirement contract

| Condition | MVP behavior |
| --- | --- |
| Confirmed cleanup | Use the existing reservation release procedure. |
| Uncertain cleanup | Keep the hold, any still-tracked generation and the firewall guards needed for unproven retirement. |
| Helper restart in the same kernel boot | Keep the hold and require recovery evidence. The restart grants no retirement proof. |
| Verified guest reboot | Apply the existing reboot-bound recovery contract. |
| Listen port, socket cookie or v3 marker | Use the observation for diagnostics only. |

D2.1–D2.4 complete the diagnostic test scope. The MVP keeps the existing ownership marker format
and reservation journal. Automatic retirement after unexpected disappearance is outside that scope.
Production acceptance and outstanding kernel validation, including WSL 5.15, remain open.
[Reboot-bound reservation recovery](PRIVILEGED-HELPER.md#reboot-bound-reservation-recovery-step-31e3).

## Kernel and performance checks (slice D)

The WSL 6.6 and [Lima 6.8 runs](DEV-LINUX-VM.md#multi-hop-on-macos-and-lima-2026-12-07) cover part of
D4. See [remaining acceptance](#remaining-acceptance) for the outstanding cohorts and workloads.

- Namespace identity on WSL's 5.15 and 6.x kernels: the nsfs magic and `NS_GET_NSTYPE`, nsid assignment and `EEXIST`, the targeted lookup's `ENOENT` after an unlink with and without a holder, how long death takes, nsid and inode reuse, and `ifalias` in `ip -j link show`.
- M05: the exit socket's placement (`ss -uan`) and the permit counter across the first handshake.
- Route verification within the traffic gate's 2 s close budget.
- `link add ... netns` followed by the alias in the lab, as the backend issues it.
- The hop permits' nft listing.
- The monitor's 30 s budget and the traffic gate's admission headroom with both hops' readbacks, under load.
- Costs, single hop against double hop, p50/p95/p99: topology preflight, route verification, the traffic window's wait and open, cleanup under concurrent load, a full recovery, proxy CONNECT. A slow result is answered with faster checks, never fewer checks or longer traffic windows without a security review.
- Listen-port and cookie observations for a vanished link have diagnostic coverage in D2.1–D2.4.
  Retirement and orphan underlay table handling follow the [D2 MVP retirement contract](#d2-mvp-retirement-contract).
- A failed firewall readback during preflight marks that namespace drifted, as for a single-hop tunnel; the hop namespace has no reconcile, so a transient read error ends the route. A read-only verifier for preflight changes drift semantics and needs its own review.

## Decisions for the owner

The owner's go-ahead (2026-12-06) takes the recommendations of 1 to 3 and puts the format changes of 5 under review. Still open: 4 and 6.

1. Multi-hop kind: EgressLab-managed (this design), provider-managed (a label only), or both. Recommended: both, the label first.
2. Exit endpoint: a public IPv4 literal only (recommended) or a name resolved in the VM namespace.
3. Entry-side observation and the entry-differs-from-exit check (recommended).
4. Test servers and configs: a double-hop route needs two WireGuard configs that may be connected at the same time. The current free configs have connection limits, and one config must not serve two hops or two helpers at once.
5. Profile and vault format changes (a `route` field, one stage per hop): approve for review.
6. The F01 runs: a new test runtime for faults (also for the kernel checks above), real `reserve-egress` runs, the 24-hour soak, and which must pass before any helper change is installed.
