# Transport extensions: design

Status: *design* only (review batch K, 2026-12-06). Nothing is implemented and no technology is chosen. Status words as in `docs/ROUTE-TOPOLOGY.md`. Work starts after the multi-hop backend is accepted.

## Scope

- A transport changes how one hop's WireGuard packets reach its server, for networks where plain WireGuard UDP is blocked or degraded. It never changes the topology, the lab, the proxy plane or what a client sees.
- WireGuard stays the encryption and authentication; a transport only carries its packets.
- Out of scope: custom cryptography or protocols, claims that traffic cannot be detected or classified, automatic transport switching, transports for application traffic.

## Topology and transport

- A route is its topology (`single_hop`, `double_hop`) plus one transport per hop. `RouteDefinition.transport` exists with `direct` only (`docs/ARCHITECTURE.md`, "Data model").
- Changing a hop's transport is a new route generation, never an in-place switch.
- An unsupported transport is stored and refused before any helper call, as `double_hop` is today.

## Requirements

1. No direct fallback: when the transport dies, the hop's WireGuard packets have no path. The underlay rules permit the hop's mark only towards the transport, and the transport's own packets only towards its server.
2. No process in a lab or hop namespace (`docs/ROUTE-TOPOLOGY.md`, "Transport (later)").
3. A transport process is the helper's: started, identified (PID and start time, as markers do), verified and stopped by it, with no other owner. Its settings come from the vault; secrets never reach logs, IPC replies or the controller's state.
4. The hop's endpoint policy (a unicast IPv4 literal or a public name) gets a reviewed exception for the transport's local address, and for nothing else.
5. Readiness, health, cleanup and ownership are proven by inventory, as for a hop: the process, its sockets, the underlay rules, a handshake through it.
6. Unique egress IP, the kill switch, the multi-source probe and reservations are unchanged: the exit hop's public IPv4 is still verified through the whole route.

## Interface

A transport adapter follows its hop's lifecycle:

- prepare: validate the settings, pick its local address, write its config from the vault;
- start: run it supervised, its resources named by the route generation;
- verify: its process identity, a listening socket owned by it, the underlay pinned to it, a WireGuard handshake through it;
- health: read with the hop; a failure faults the route like a hop fault;
- stop: process, sockets and rules proven gone by fresh inventories; one that is not leaves the route quarantined.

Wire, vault and profile format changes for a per-hop transport go through the helper's own review.

## Placement

| Option | Where it runs | Cost |
|---|---|---|
| A. Relay in the VM namespace | A process beside the entry socket; WireGuard's endpoint is the relay's local address | Two marks to pin (WireGuard to the relay, the relay to its server); the VM namespace holds other processes |
| B. Transport namespace | A new sealed namespace that may hold one process | A new namespace kind with a process, and a link to the VM namespace; needs its own review |
| C. Kernel transport | A WireGuard variant in the kernel, no process | Changes the kernel trust base and the module set; needs its own review |

Recommended for the evaluation: A, on the entry hop only. It keeps lab and hop namespaces process-free. On a double hop the exit's socket lives in the hop namespace, where no relay may run, so the exit hop stays `direct` in a first version.

## Evaluation criteria

- Maintained open source with a known protocol, its license, and its audit and vulnerability history.
- Carries WireGuard's datagrams intact; its MTU overhead, latency and throughput, measured against `direct` on the same servers.
- Failure behaviour: death, restart and a stalled server, each leaving no direct path.
- Observable state for verification: process, sockets and counters the helper can read without entering a namespace.
- Resource use per hop, counted in the helper's capacity.

Candidates are evaluated by these measurable properties only, and none is chosen here.

## Multi-hop

- MTU: the transport's overhead comes off its hop's MTU, and the route's derived MTU includes it.
- Capacity: a transport process counts against the helper's limits with its hop; a double hop with a transport uses more than two tunnels' worth.
- Recovery rebuilds the whole route under a new generation; it never reconnects a hop without its transport.

## Testing

- With fakes: the adapter lifecycle, a rollback at each step, cleanup after a crash.
- On a disposable runtime: transport death leaves no path (counters on the underlay rules), MTU, cleanup after a helper crash, and the probe through the route.
- Acceptance: a soak with transport restarts and the existing regression suites.

## Desktop

The profile editor shows each hop's transport; one this runtime cannot build is shown as unsupported, as a double hop is today.

## Decisions for the owner

1. Placement: A (recommended), B or C.
2. Which network conditions matter (UDP blocked, UDP throttled, specific ports only), which decides the candidates.
3. Whether the exit hop ever needs a transport.
