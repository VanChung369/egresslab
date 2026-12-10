# Transport extensions and obfuscation: design and Batch K plan

Status: Batch K is planned (2026-12-10). The order is J, K, then L (desktop application), M (refactoring) and N (release).
- K.A comes first. Nothing is implemented and no technology is chosen.
- No transport reaches a real runtime before the direct engine's open J1, J2, J4 and J5 acceptance passes. None of that acceptance counts as passed in the meantime.
- Status words as in `docs/ROUTE-TOPOLOGY.md`. The multi-hop backend is not rewritten.

## Scope

- A transport changes how one hop's WireGuard packets reach its server, for networks where plain WireGuard UDP is blocked or degraded. It never changes the topology, the lab, the proxy plane or what a client sees.
- WireGuard stays the encryption and authentication; a transport only carries its packets.
- Obfuscation is a transport adapter managed by the helper, not a separate VPN engine. It does not change the egress IP, add a hop, replace WireGuard's encryption, make traffic undetectable or work with every server. Traffic classification and network compatibility are measured only on networks the owner controls.
- Out of scope: custom cryptography or protocols, automatic transport switching or downgrade, transports for application traffic, three or more hops.

## Topology and transport

- A route is its topology (`single_hop`, `double_hop`) plus one transport per hop. `RouteDefinition.transport` exists with `direct` only (`docs/ARCHITECTURE.md`, "Data model").
- The first version supports four routes: single hop direct, single hop with a transport, double hop direct, and double hop with a transport on the entry and the exit direct.
- Changing a hop's transport is a new route generation, never an in-place switch.
- An unsupported transport is stored and refused before any helper call, as `double_hop` was before its backend.

## Requirements

The J4 invariants hold for every transport:
1. No direct fallback: when the transport dies, the hop's WireGuard packets have no path. The underlay rules let the hop's mark reach only the transport, and the transport's own packets reach only its server.
2. No automatic transport downgrade; a runtime that cannot build the configured transport refuses it.
3. No process in a lab or hop namespace (`docs/ROUTE-TOPOLOGY.md`, "Transport (later)").
4. A transport process belongs to the helper, which starts, identifies (PID and start time, as markers do), verifies and stops it. Nothing else owns it, and its ownership is bound to the route generation.
5. Settings come from the vault. Secrets never reach logs, IPC replies or the controller's state.
6. The hop's endpoint policy (a unicast IPv4 literal or a public name) gets a reviewed exception for the transport's local address, and for nothing else.
7. Readiness, health, cleanup and ownership are proven by inventory, as for a hop: the process, its sockets, the underlay rules and a handshake through it.
8. A transport never releases a reservation. Unique egress IP, the kill switch, the multi-source probe and reservations are unchanged: the exit hop's public IPv4 is still verified through the whole route.

## Adapter contract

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

- `direct` is the default adapter. It keeps today's behaviour and starts no subprocess.
- Proposed layout:
  - `services/network-agent/internal/transport/` holds `adapter.go`, `registry.go`, `config.go`, `instance.go`, `lifecycle.go`, `health.go` and `direct/`.
  - `internal/agent` keeps the engine.
- Wire, vault and profile format changes for a per-hop transport go through the helper's own review.

## Placement

| Option | Where it runs | Cost |
|---|---|---|
| A. Relay in the VM namespace | A process beside the entry socket; WireGuard's endpoint is the relay's local address | Two marks to pin (WireGuard to the relay, the relay to its server); the VM namespace holds other processes |
| B. Transport namespace | A new sealed namespace that may hold one process | A new namespace kind with a process, and a link to the VM namespace; needs its own review |
| C. Kernel transport | A WireGuard variant in the kernel, no process | Changes the kernel trust base and the module set; needs its own review |

A is preferred, on the entry hop first. It keeps lab and hop namespaces process-free. On a double hop the exit's socket lives in the hop namespace, where no relay may run. K.A evaluates an exit transport, but the first version does not build one: it would change the double hop's placement and trust boundary.

## Provider compatibility

- The two ProtonVPN Free WireGuard configs cover direct single and double hop.
- Proton's own app offers other protocols (Stealth, WireGuard over TCP) apart from the standard configs it gives third-party clients. A `.conf` is not assumed to work over another transport.
- K.A settles server compatibility before an implementation is chosen. Development and acceptance can use peers or servers the owner controls; the provider is checked after.

## Evaluation criteria

- Compatibility with WireGuard and with the servers it must reach.
- Maintained open source with a known protocol, its license and dependencies, and its audit and vulnerability history.
- Carries WireGuard's datagrams intact. Its MTU overhead, latency, throughput, CPU and memory are measured against `direct` on the same servers.
- Failure behaviour: death, restart and a stalled server each leave no direct path.
- Observable state for verification, ownership and cleanup: process, sockets and counters the helper can read without entering a namespace.

## Monitoring, recovery and capacity

- Route health needs WireGuard, the transport, ownership and egress verification together.
- A dead transport faults the route by contract. Recovery rebuilds the whole route under a new generation with the configured transport, if the runtime still supports it. It never reconnects a hop without its transport and never switches to `direct`.
- MTU: the transport's overhead comes off its hop's MTU, and the route's derived MTU includes it.
- Capacity: a transport process counts against the helper's limits with its hop. A double hop with a transport uses more than two tunnels' worth. Proxy stream limits stay until a benchmark shows a need.

## Controller, IPC and vault

Illustrative only, not a stored format:

```json
{ "topology": "double_hop", "transports": { "entry": { "type": "obfuscation" }, "exit": { "type": "direct" } } }
```

- Secret transport settings live in the vault, never in profile state. The signed authorization binds the transport settings.
- Helper interfaces 3 to 6 keep serving direct routes. The interface and storage versions change only when needed.
- An older runtime that lacks a transport refuses it clearly and never downgrades.

## Batch K

Nine batches, 54 steps, fixed scope.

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

- K.H builds only what a transport needs in the app: each hop's protocol and transport in the profile editor, and a transport this runtime cannot build shown as unsupported. The rest of the app is L.
- Testing runs in three layers:
  - with fakes: the adapter lifecycle, a rollback at each step and cleanup after a crash;
  - on a disposable runtime: transport death leaves no path (counters on the underlay rules), MTU, cleanup after a helper crash and the probe through the route;
  - for acceptance: a soak with transport restarts and the existing regression suites.

## Benchmarks (K.I.04)

`direct` and the transport are compared on the same server, workload and network where possible:
- connect latency and handshake time;
- CONNECT latency p50, p95 and p99;
- throughput, CPU, memory and MTU overhead;
- recovery time and long-run stability.

No target is set before the baseline exists.

## Decisions

Decided (2026-12-10):
- placement A;
- the entry hop first;
- one implementation first;
- at most two hops;
- the exit transport is evaluated only.

Open, settled in K.A:
- which network conditions matter (UDP blocked, UDP throttled, specific ports only), which decides the candidates;
- which servers the owner can run for tests;
- the first implementation.
