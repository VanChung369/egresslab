# Implementation milestones

## 0.1 — Control plane vertical slice (this download)

- [x] SvelteKit desktop-first app shell
- [x] Basic Tauri 2 wrapper source
- [x] Go loopback control API
- [x] JSON persistence for profiles and proxy endpoint definitions
- [x] Validation, port collision detection, profile in-use protection
- [x] Fail-closed status and blocked activation
- [x] Go unit/integration tests
- [x] Check the desktop frontend (CI: Prettier and svelte-check)
- [ ] Build a native Tauri bundle. The Rust supervisor already builds and passes `cargo fmt`, clippy and its tests in CI.

## 0.2 — Linux agent foundation

- Pair local controller with a Linux network agent (authenticated transport)
- Discover supported VPN interfaces and routing capabilities
- Manage lifecycle of network namespace and veth bridge
- Provide agent health and diagnostics
- Do not expose network listeners outside loopback by default

## 0.3 — Verified route and proxy runtime

- Add WireGuard profile import without exposing private keys to UI
- Enforce kill-switch using Linux firewall rules
- Verify public egress IP and check uniqueness across profiles
- Implement SOCKS5 data plane that runs only inside verified isolated routes
- Exercise tunnel loss, DNS/IPv6 leak and IP collision scenarios

Delivered as v0.3.0-alpha.1, the Network Engine MVP (Step 36): see `docs/DEV-LINUX-VM.md`. Native Linux end-to-end validation and safe desktop activation remain open.

## 0.4 — Desktop integration

- [x] Package controller securely as sidecar or IPC service (Step 37: Rust supervisor, private stdin/stdout IPC, writer lock; see `docs/ARCHITECTURE.md`)
- Handle app/window lifecycle and system tray
- Add diagnostic workflow and runtime metrics
- Implement accessibility and keyboard shortcuts

## 0.5 — UX coverage

- Expand VPN Tunnels, Network Topology, IP Intelligence, Traffic Monitor, Activity & Logs
- Improve based on v1.1.1 design prototype and actual workflow testing

## Open findings (logged 2026-11-30, not fixed)

Found in tests and runs on macOS with Lima, recorded as they are. Each needs a decision before any change; the details are in `docs/DEV-LINUX-VM.md`.

- **A slow client learns of a fault late.**
  - The helper reads about 3 to 3.8 MB ahead of a 2 KB/s client.
  - After a fault the client keeps receiving that pre-fault data, for 25.6 minutes in the one-hour soak, and its last 34 KB never arrive.
  - The relay ends a client only when its reader reaches the stream's end, which comes after the buffered data.
  - Options:
    - close a faulted route's clients as soon as the recovery sees the fault;
    - bound the bytes in flight per stream.
  - See "One-hour soak on macOS with Lima" and "Release v0.3.0-alpha.4 on macOS and two Lima runtimes".
- **OVH resets slow proxied readers.** It does not reset them directly. This is the same read-ahead, and bounding the bytes in flight per stream would address both. See "Slow readers reset by the destination".
- **Bursts to one destination.**
  - 24 connections at once to `speed.cloudflare.com` through the VPN lose 7 or 8 at the 3 s connect timeout.
  - Spread over 6 hosts, or made directly, all 24 connect. It looks like a per-address limit at that destination.
  - Options: a dial retry, or a per-host cap on concurrent dials.
- **DNS errors.** The DNS cache shares one query among concurrent lookups, so one invalid DoH answer fails every waiter, and the error does not say which DoH `Status` came back. Option: log the `Status`.
- **A cleanup that only timed out waiting for its namespace guard** answers `ErrManagedTunnelUncertain`, although it touched nothing (Step 40.2.6C, as specified). It cannot happen while the profile guard serializes a profile's operations (since Step 40.2.7A the lifecycle lock lets different profiles overlap, still not one profile's). Decide when that changes.
- **A verification that only timed out waiting for its namespace guard** (Step 40.2.6D) checks nothing and faults nothing in the backend. But helperipc faults the lab on any error from `Verify` or `VerifyConfigured`, and clears a tunnel. This cannot happen while the profile guard serializes a profile's operations. Decide along with the cleanup case above.
- **Proxy admission while creation is blocked** (Step 40.2.7B, as specified). A request on an existing plane is now refused while creation is blocked, for example after another profile's lease mismatch; before, it was admitted on that plane, and only new planes were refused. Releases are unaffected. Decide whether one profile's mismatch should stop the other profiles' new streams.
- **From the review of Step 40.2.7C.1** (details in `docs/DEV-LINUX-VM.md`, "Review of Step 40.2.7C.1"):
  - **Policy read during a fault cleanup.** `MultiProbePolicy` answers `STATE_UNCERTAIN` rather than `LAB_BUSY` while a shared operation's fault cleanup runs: a window, and since Step 40.2.7C.2 also the monitor, a candidate or a preparation. Options:
    - mark the cleanup as in progress;
    - read a tunnel on a faulted lab as busy while its profile's guard is held.
  - **Shutdown code of a window.** A window ended by shutdown reaches the client as `AUTHORIZATION_DENIED`. Option: return `errLabUnavailable` alone after a shutdown.
  - **A theoretical cleanup gap.** A kernel cleanup can begin under a containment requested just after its last check. The proof is still refused, and with one tunnel slot this cannot happen. Revisit with several tunnels.
  - **Two test gaps:** the late-containment check exercised through a shared window's fault cleanup, and what follows a block inside a window.
  - **The window's lookup by reservation** takes a profile's guard for a wrong reservation. It needs the reservation index planned for several tunnels.
- **Real-clock tests in Lima.** The `egresslab` instance's wall clock steps back about 0.1 s every 30 s. Tests that verify capabilities with the real clock then fail now and then with `helper clock behind the latest time seen`: the verifier pauses authorization while the clock reads an earlier second than it has seen, by design. Seen on 2026-12-01 in `TestEgressMonitorFaults`, `TestGenerationProbeClockStepped` and `TestLifecycleContainmentRefusesRetirementCommit`. In the controller (Step 44A), `TestServeEndpointRecoveryBudgetLeavesTheNextFault` fails now and then with `the original trusted runtime is required`. The release requires the runtime's stored trust time not after now, and the test trusts the runtime milliseconds before it releases. Interleaved 150-run batches gave the same rate on `e7ef5d0` and on the Step 44A tree: 2, 2 and 0 failures each. The same test once failed instead with `INVALID_EGRESS_CANDIDATE` at the reserve, in 25 runs of the recovery tests. Option: inject a monotonic-based clock into the test fixtures' verifier, as was done for the agent's concurrent probe fixture.
- **Concurrent monitor checks (Step 42, as specified):**
  - **Exclusive operations meet more busy moments.** Create, connect, disconnect and delete took `LabLifecycle.mu` with `TryLock`, and answered `LAB_BUSY` while any profile's check probed. Decided in Step 44B: with several tunnel slots, they now wait a bounded time and new shared operations are held off, with teardown before build. See "Topology admission" below.
  - **Shutdown faults every check in flight.** The helper's shutdown cancels the monitor; a probe that the cancellation ends faults its tunnel and cleans it up before `labs.Close()`, now possibly several at once. Unchanged from the sequential monitor, where it hit one tunnel.
  - **Two cleanups at once.** Two profiles' monitor faults now clean up at the same moment: tested only with fakes. This joins the item below on a real kernel.
- **Multi-proxy plane (Step 43, as specified):**
  - **A global block faults every tunnel with a live window.** `blockNewAuthorizationLocked` itself drops no lease and proves no retirement (Step 40.3C). But the windows it cancels return an error, and `withPreparedTrafficWindow` faults their tunnels. Each is cleaned up and, the cleanup confirmed, its generation retired at once. Seen with two planes in `TestMultiProxyGlobalBlock`: both labs faulted, both leases dropped, both records retired, each after one confirmed cleanup. The monitor would fault them at its next check anyway, under the block. Decide whether a window cancelled by the block should end without a fault.
  - **Stream admission now blocks the helper on a lease mismatch.** This is one more source of the block in the item "Proxy admission while creation is blocked" above.
- **Recovery contention (Step 44A, as specified):**
  - Every contention wait of an attempt shares the attempt's 300 s operation timeout. When that runs out, the stop reads `context deadline exceeded`, like a shutdown.
  - Two failures in the VM are not fully explained (details in `docs/DEV-LINUX-VM.md`, Step 44A):
    - `TestServeEndpointRecoveryWaitsOutContention` once failed with "no new hold" after the 10 s fix;
    - `TestServeEndpointRecoveryBudgetLeavesTheNextFault` once failed with `INVALID_EGRESS_CANDIDATE`, not compared with the old commit. The same error came once from a test harness's setup `reserve-egress`, outside the Step 44A code. The fake runtime stamps observations with `time.Now().UTC()`, without the monotonic reading, so a VM clock step can fail the admission. Option: stamp from a monotonic-based clock, as in the agent's fixture.
- **Topology admission (Step 44B).** Mostly as specified; the deviations are in `docs/DEV-LINUX-VM.md`. With one tunnel slot, the only setting outside tests, none of this happens yet.
  - **Another profile's health.** While a topology operation waits, every other profile's monitor check is skipped. A check is due about 37 s before its health expires, less its probe.
    - Most waits end within seconds. But a reader can hold the shared lock for over 35 s: a check that probes for up to 30 s and then faults runs its tunnel's cleanup, up to 40 s, under that lock.
    - A teardown that waits its full 35 s behind such a reader uses up the margin even if it then times out and never runs. The check that misses faults its own tunnel, which is another profile's, and so does that profile's first window after the wait.
    - With the controller retrying `LAB_BUSY` every 250 ms, a 20 s build wait can repeat for up to 45 s. Back-to-back topology operations give the checks no guaranteed turn.
    - Found by the independent review; reasoned from the code, not reproduced.
    - Options:
      - let a check whose renewal is close pass a waiting ticket;
      - end the wait early when a profile's health would expire;
      - shorten the teardown wait.
  - **Everything shared waits too.** New traffic windows, new streams, releases, probes, candidates, preparations, the probe policy and `ListLabs` answer `LAB_BUSY` during the wait.
    - Other profiles' running streams pause for the whole wait and the operation, since no window opens.
    - A release waits only 5 s for the lock, cancelling its own streams on each try. If a topology operation's wait outlasts that, its streams are gone, its answer is `LAB_BUSY`, and its hold stays.
    - A new stream waits 45 s for its first window, so it outlasts the wait.
    - The controller retries `LAB_BUSY` in its recovery (Step 44A), but not in manual commands.
  - **Budget.** The wait spends the operation's 80 s. A teardown that waited 35 s has 45 s left for a tunnel cleanup of up to 40 s plus the namespace delete.
  - **The 10 s capability reserve was chosen, not measured.** It is meant to cover the managed preflight, which verifies every tunnel. That preflight has not been timed with several tunnels on a real kernel.
  - **Checks before the wait read without the lock.** The teardown's lab and namespace checks (as specified) and the build's checks can see another operation of the same profile still running, for example a lab that a running delete has not removed yet. The old code answered `LAB_BUSY` then; these answer `LAB_EXISTS`, `LAB_NOT_FOUND` or `OWNERSHIP_MISMATCH`. The controller runs one profile's steps in order, so it should not meet this.
- **Tunnel MTU from the underlay (2026-12-01):**
  - **A failed lookup ends a recovery.** Like a failed endpoint resolution, `ErrManagedUnderlayMTU` comes before any kernel change, yet the helper answers `STATE_UNCERTAIN` and faults the lab, and the controller stops recovering. Before, a literal-IP endpoint connected without a route and the probe's `EVIDENCE_UNAVAILABLE` was retried. Inside a VM the root route rarely disappears. Option: return such pre-kernel refusals as untouched, like `STAGE_NOT_FOUND`, with a code the controller retries.
  - **Read once, first hop only.** A later underlay change (a host VPN, a Wi-Fi switch, a WSL restart) is not followed: verification compares `wg0` with the planned MTU only. A 1500 device in front of a smaller path that drops fragments still loses full-size packets.
  - **No path MTU discovery inside the lab.** The lab firewall accepts established TCP only, so ICMP "fragmentation needed" from a smaller hop past the VPN server would be dropped, and full-size packets lost. It did not happen in the WSL2 capture, where no such ICMP came back. Options: accept that ICMP on `wg0` for marked connections (`ct state related`), or clamp the MSS.
  - **Unexplained:** before the fix, a 3 KB request header and a Go ML-KEM hello went through the proxy to `api4.ipify.org` and `ifconfig.co`, while the probe's hello to 1.1.1.1 never did. A capture of a proxied flow needs a hold.
  - **A learnt path MTU counts.** `ip route get` reports an unexpired PMTU exception for the endpoint as the route's MTU, as wg-quick reads it too. A forged ICMP "fragmentation needed" could lower it to the kernel's 552, which the 576 floor then refuses for up to 10 minutes.
- **Unexplained tunnel silence.** At the end of the one-hour soak, the tunnel answered nothing for about 45 s and the monitor faulted the lab, correctly. The cause is unknown: the VPN's path, or test load on the Mac at the time. Watch for it again.
- **Soak script.** `macos-lima.sh` counts every hold before it stops its helper, so in two parallel runs the first to finish leaves its helper running. Stop that helper by hand once `list-reservations` is empty.
- **Not checked yet:**
  - the build provenance of v0.3.0-alpha.4 (`gh attestation verify`);
  - a release during downloads with the alpha.4 binaries;
  - two managed cleanups on a real kernel at the same moment.
