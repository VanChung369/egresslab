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
  - **A theoretical cleanup gap.** A kernel cleanup can begin under a containment requested just after its last check. The proof is still refused, and with one tunnel slot this cannot happen. Reachable since Step 45B.1 with `-experimental-dual-tunnel`, and since Step 46C.1 with `-experimental-tunnel-slots` above 1: another profile's monitor can request containment between `clearTunnelLocked`'s check and its `CleanupStage`. That still needs a registry divergence.
  - **Two test gaps:** the late-containment check exercised through a shared window's fault cleanup, and what follows a block inside a window.
  - **The window's lookup by reservation** takes a profile's guard for a wrong reservation. It needs the reservation index planned for several tunnels.
- **Real-clock tests in Lima.** The `egresslab` instance's wall clock steps back about 0.1 s every 30 s. Tests that verify capabilities with the real clock then fail now and then with `helper clock behind the latest time seen`: the verifier pauses authorization while the clock reads an earlier second than it has seen, by design. Seen on 2026-12-01 in `TestEgressMonitorFaults`, `TestGenerationProbeClockStepped` and `TestLifecycleContainmentRefusesRetirementCommit`. In the controller (Step 44A), `TestServeEndpointRecoveryBudgetLeavesTheNextFault` fails now and then with `the original trusted runtime is required`. The release requires the runtime's stored trust time not after now, and the test trusts the runtime milliseconds before it releases. Interleaved 150-run batches gave the same rate on `e7ef5d0` and on the Step 44A tree: 2, 2 and 0 failures each. The same test once failed instead with `INVALID_EGRESS_CANDIDATE` at the reserve, in 25 runs of the recovery tests. Option: inject a monotonic-based clock into the test fixtures' verifier, as was done for the agent's concurrent probe fixture.
  - **On WSL2 too (2026-12-02, at `91a958b`).** `TestMultiProxyGlobalStreamLimit` failed once in a full `-race` run: a stream was refused with `AUTHORIZATION_DENIED`.
    - The guest's journal shows a clock change at 19:15:24.005, the second of the refusal, with five more within 20 s right after timesyncd resynchronized.
    - The test passed 30 of 30 runs on its own, and the full package passed when run again.
    - WSL's clock was stepping +1.7 s every 34 s that day, and also back by 1.2–1.3 s (3 of 11 steps in 4 minutes), which pauses the verifier.
    - **Fixed in `helperipc`'s tests** with `helperauth.NewVerifierWithClock` and a verifier clock read off the monotonic clock. The controller's trust-time flake and the Lima ones in other packages are not changed. Test mints still read the real clock.
- **Concurrent monitor checks (Step 42, as specified):**
  - **Exclusive operations meet more busy moments.** Create, connect, disconnect and delete took `LabLifecycle.mu` with `TryLock`, and answered `LAB_BUSY` while any profile's check probed. Decided in Step 44B: with several tunnel slots, they now wait a bounded time and new shared operations are held off, with teardown before build. See "Topology admission" below.
  - **Shutdown faults every check in flight.** The helper's shutdown cancels the monitor; a probe that the cancellation ends faults its tunnel and cleans it up before `labs.Close()`, now possibly several at once. Unchanged from the sequential monitor, where it hit one tunnel.
  - **Two cleanups at once.** Two profiles' monitor faults now clean up at the same moment. The backend's two cleanups at once ran on a real kernel in Step 45A (WSL2), but not through the monitor.
- **Multi-proxy plane (Step 43, as specified):**
  - **A global block faults every tunnel with a live window.** `blockNewAuthorizationLocked` itself drops no lease and proves no retirement (Step 40.3C). But the windows it cancels return an error, and `withPreparedTrafficWindow` faults their tunnels. Each is cleaned up and, the cleanup confirmed, its generation retired at once. Seen with two planes in `TestMultiProxyGlobalBlock`: both labs faulted, both leases dropped, both records retired, each after one confirmed cleanup. The monitor would fault them at its next check anyway, under the block. Decide whether a window cancelled by the block should end without a fault.
  - **Stream admission now blocks the helper on a lease mismatch.** This is one more source of the block in the item "Proxy admission while creation is blocked" above.
- **Recovery contention (Step 44A, as specified):**
  - Every contention wait of an attempt shares the attempt's 300 s operation timeout. When that runs out, the stop reads `context deadline exceeded`, like a shutdown.
  - Two failures in the VM are not fully explained (details in `docs/DEV-LINUX-VM.md`, Step 44A):
    - `TestServeEndpointRecoveryWaitsOutContention` once failed with "no new hold" after the 10 s fix;
    - `TestServeEndpointRecoveryBudgetLeavesTheNextFault` once failed with `INVALID_EGRESS_CANDIDATE`, not compared with the old commit. The same error came once from a test harness's setup `reserve-egress`, outside the Step 44A code. The fake runtime stamps observations with `time.Now().UTC()`, without the monotonic reading, so a VM clock step can fail the admission. Option: stamp from a monotonic-based clock, as in the agent's fixture.
- **Topology admission (Step 44B).** Mostly as specified; the deviations are in `docs/DEV-LINUX-VM.md`. One tunnel slot stays the default; since Step 45B.1, `-experimental-dual-tunnel` gives two, and since Step 46C.1 `-experimental-tunnel-slots` gives 2, 4 or 8, so all of this is reachable in a real runtime with those flags.
  - **Another profile's health.** Addressed in Step 45B.1:
    - a monitor check enters beside a waiting topology operation;
    - an admitted operation answers `LAB_BUSY` while another profile's check is due or its health is short.

    Still open:
    - The check is at admission only. An operation admitted with 35 s of another profile's health left may run long: up to 80 s, plus a connect's rollback.
    - A foreign check that keeps answering softly (a source without an answer, rechecked every 2 s) holds topology operations off while it lasts, perhaps 35 s or more. The controller retries `LAB_BUSY` for 45 s.
      - The health refusal comes only after admission: each retry first takes a ticket and waits for the foreign probe's read lock.
      - Meanwhile the healthy profile's new windows are refused too.
  - **Policy reads across profiles (with the flag).** `MultiProbePolicy` answers `STATE_UNCERTAIN` for every profile while any tracked tunnel sits on a faulted lab. With two tunnels, a failed cleanup on one profile blocks the other's policy reads until it is recovered. The review of Step 45B.1 noted it; not checked further.
  - **Everything shared waits too.** New traffic windows, new streams, releases, probes, candidates, preparations, the probe policy and `ListLabs` answer `LAB_BUSY` during the wait.
    - Other profiles' running streams pause for the whole wait and the operation, since no window opens.
    - A release waits only 5 s for the lock, cancelling its own streams on each try. If a topology operation's wait outlasts that, its streams are gone, its answer is `LAB_BUSY`, and its hold stays.
    - A new stream waits 45 s for its first window, so it outlasts the wait.
    - The controller retries `LAB_BUSY` in its recovery (Step 44A), but not in manual commands.
  - **Budget.** The wait spends the operation's 80 s. A teardown that waited 35 s has 45 s left for a tunnel cleanup of up to 40 s plus the namespace delete.
  - **The 10 s capability reserve was chosen, not measured.** It is meant to cover the managed preflight, which verifies every tunnel. That preflight has not been timed with several tunnels on a real kernel.
  - **Checks before the wait read without the lock.** The teardown's lab and namespace checks (as specified) and the build's checks can see another operation of the same profile still running, for example a lab that a running delete has not removed yet. The old code answered `LAB_BUSY` then; these answer `LAB_EXISTS`, `LAB_NOT_FOUND` or `OWNERSHIP_MISMATCH`. The controller runs one profile's steps in order, so it should not meet this.
- **Tunnel MTU from the underlay (2026-12-01):**
  - **A failed lookup ended a recovery.** Decided on 2026-12-01 and done: a failed route lookup and a failed endpoint resolution now answer `UNDERLAY_UNAVAILABLE`, with the lab sealed, and the controller's recovery moves to its next attempt (see `docs/DEV-LINUX-VM.md`).
  - **Read once, first hop only.** A later underlay change (a host VPN, a Wi-Fi switch, a WSL restart) is not followed: verification compares `wg0` with the planned MTU only. A 1500 device in front of a smaller path that drops fragments still loses full-size packets.
  - **No path MTU discovery inside the lab.** The lab firewall accepts established TCP only, so ICMP "fragmentation needed" from a smaller hop past the VPN server would be dropped, and full-size packets lost. It did not happen in the WSL2 capture, where no such ICMP came back. Options: accept that ICMP on `wg0` for marked connections (`ct state related`), or clamp the MSS.
  - **Unexplained:** before the fix, a 3 KB request header and a Go ML-KEM hello went through the proxy to `api4.ipify.org` and `ifconfig.co`, while the probe's hello to 1.1.1.1 never did. A capture of a proxied flow needs a hold.
  - **A learnt path MTU counts.** `ip route get` reports an unexpired PMTU exception for the endpoint as the route's MTU, as wg-quick reads it too. A forged ICMP "fragmentation needed" could lower it to the kernel's 552, which the 576 floor then refuses for up to 10 minutes.
- **`TestMultiProxyGlobalBlock` failed now and then; fixed on 2026-12-02** (seen since the Step 46A runs): "a plane survived the block". Once in 20 runs of the whole IPC set under `-race` in `egresslab`, and once more in the Step 46B review's runs.
  - Alone, it passed 400 of 400 runs, on the Step 46A tree and on `fa0d3e4` alike.
  - **Cause, found in the Step 46B review (2026-12-02).** The block cancels every traffic window before it closes the planes. While it closes the first plane, the other plane's cancelled window faults its tunnel: the cleanup's `invalidateAuthorizationLocked` takes the plane out of its state (`Swap(nil)`) and only then closes it. If the block reaches that state between the two, it finds no plane, skips it, and returns while the plane and its stream are still open. The cleanup closes them a moment later. The keeper's own exit closes first and unpublishes after.
  - **Confirmed:** with a 20 ms pause added between `Swap(nil)` and `close` (an experiment, reverted), at least 12 of 40 runs failed the same way, for A or for B: "closing=false cancelled=false streams=1 …; published now: none".
  - Nothing that calls the block answers from the planes' state; each returns `LAB_UNCERTAIN`. No new stream is admitted in the gap, since the block is already set.
  - **Fixed** (a later review rated it P1): `invalidateAuthorizationLocked` now closes the plane before it unpublishes it, as the keeper does, so a block either closes the plane itself or waits on the close in progress. No new plane can be published between the two: its caller holds the profile's guard or the exclusive lock. With the same 20 ms pause, now between the load and the close, 0 of 40 runs failed. See `docs/DEV-LINUX-VM.md`.
  - The assertion describes the surviving plane and the one published now.
- **Step 46B review (2026-12-02):**
  - **A removed profile's slots drain with its handlers.** Kept by design: a successor may answer `LAB_BUSY` until the old streams' handlers return. Counters are never released by force.
  - **Silent connections still fill the pending pool, in part.** 40 connections from the allowed UID that send nothing hold every pending slot, each for up to 5 s (the request timeout). Since Step 46C.3A a shutdown closes them at once. Since Step 46C.3B a new connection reclaims the oldest one silent for 500 ms, so stuck clients no longer lock a release out. Still open:
    - a process of the allowed UID that reconnects within 500 ms still holds the pool;
    - under a full pool, any client of that UID can reclaim another's handshake that takes longer than 500 ms. The Go clients write their request right after the dial, so none of theirs is expected to.
    - A guarantee needs a separate trust boundary or IPC endpoint for control requests.
  - **`LAB_BUSY` from a full pool.** A control request now gets it where a full pool used to close the connection. The controller's recovery already retries `LAB_BUSY` for up to 45 s as contention; it now does so for a full pool too. Every other operation reports it as a failure.
  - **A stream's signature is verified twice** (`Check`, then the consumption), about 43 µs each on the Mac.
    - Measured in Step 46D.5's CPU profiles of the fake churn in Lima.
    - **Ed25519:** verification was 23–31% of the CPU samples in two profiles.
    - **The two calls:** in the second profile (6,400 streams), `Check` was 13.5% and the consumption 14.1%, each including its other checks.
    - **Also:**
      - the intent's regexp validation (`validateIntent`): 13–16%;
      - the relay (`io.Copy`): 8–11%.
    - These shares include the test fixture's own signing (about 7%).
    - Not changed.
- **Unexplained tunnel silence.** At the end of the one-hour soak, the tunnel answered nothing for about 45 s and the monitor faulted the lab, correctly. The cause is unknown: the VPN's path, or test load on the Mac at the time. Watch for it again.
- **Soak script.** `macos-lima.sh` counts every hold before it stops its helper, so in two parallel runs the first to finish leaves its helper running. Stop that helper by hand once `list-reservations` is empty.
- **Not checked yet:**
  - **Step 46D.6B, to test later (status on 2026-12-02):**
    - **Done:** the controlled origin, the load script's `--controlled` and `--wsl-distro` modes, and the verifier, built and tested (121 soak tests, the origin's Go tests, 37 of 37 mutations). The capacity phases also ran against Cloudflare on Windows and WSL2: 12:12 passed 72 of 72, 24:8 got 78 of 96 and the churn 632 of 640.
    - **An origin of our own (2026-12-02):** the user's temporary NAT VPS (Ubuntu 24.04 container; ports 11451–11459 forwarded one to one). It runs the origin on 11451 with a throwaway test CA: its keys stay on the VPS, and `dual-tunnel-load.py --origin-cacert` makes curl trust only that CA. Checked directly, with no tunnel: the origin's peer tag matched this machine's public address, so the NAT keeps the source address. The VPS will be cancelled after the tests. See `docs/DEV-LINUX-VM.md`, Step 46D.6B.2.
    - **Run against that origin (Step 46D.6B.2, 2026-12-02; `docs/DEV-LINUX-VM.md`):**
      - T1, T2 and T3 (close, delay and hold), ramp 4:4 and 8:8, T4 12:12 and T6 24:8 passed all three verdicts: isolation, workload and lifecycle.
      - Every row that downloaded was verified at its own profile's address, 842 of 856, with no cross-route or unknown egress.
      - T6 passed 96 of 96, where Cloudflare had lost 18 of A's 72.
      - **The churn reached 626 of 640:** isolation and lifecycle passed, workload failed on 14 dials.
      - **The controlled `hold` reproduced the half-close bound on purpose:** each held download ended with `download-idle-timeout` exactly 60.0 s after `client-fin`, with no `target-fin-frame`. The Cloudflare holds therefore fit a destination that stays silent after the client's FIN; the bound itself works as designed.
    - **The dial losses, traced (Step 46D.6C):**
      - **Every lost dial was the worker's TCP connect at its 3 s limit:** 14 of 14 `timeout`. The helper's 4 s never fired, and no dial was refused, unreachable or `LAB_BUSY`.
      - **The dialer itself takes about 0.1 s at p99,** even at 32 streams; the worker's start through `ip netns exec` and setpriv is most of it.
      - **The wait for a traffic window is the long part:** p90 5–8 s, up to 11.3 s. That explains the 11–13 s TLS-ready p95.
      - **Lost SYNs:** the guest's 6.6 kernel sends a lost SYN again at 1 s, 2 s and 3 s (`tcp_syn_linear_timeouts=4`). Connect times cluster at 1 s and 2 s plus the round trip, and at the 3 s timeout (three lost in a row). In the churn, 266 of 665 connects were slow or failed: 47% of A's and 33% of B's. With 9 or more dials in flight, the median connect was about 1.1 s.
      - **Where they are lost:** the origin retransmitted only 4 SYN-ACKs in the whole run, so the SYNs never reached it. With no tunnel, the same churn from Windows and from the WSL guest got 640 of 640.
      - **So the loss is not the dialer, the origin, its NAT or the guest's own path.** Still open: the lab's own path (firewall, veth, WireGuard device; no rate limit in its ruleset, but no counters read), WireGuard's UDP, the two free VPN servers (a limit on new connections per client would fit), the provider filtering VPN addresses, and congestion from the downloads (the direct probe carried none).
      - **Next, without changing the policy** (each needs two new holds): count SYNs on the lab's WireGuard device against the origin's, the churn rate-limited, fewer connections per round, or another VPN plan.
      - A strict 640 of 640 is not expected while three SYNs in a row can be lost within the worker's 3 s.
    - **SYNs counted, and the connection rate matrix (Steps 46D.6D and 46D.6D.1, 2026-12-02/03; `docs/DEV-LINUX-VM.md`):**
      - **Only SYNs are lost, and only on the way out:** the lab sent them, the origin never saw them, and no SYN-ACK was lost.
      - **It depends on how many connections are in flight per tunnel.** At 16 per tunnel, 39% of connects lost their first SYN and 41% of those the second; at 8, 25% lost the first and none the second.
      - **The matrix, 640 downloads per phase:** every 16:16 phase lost 11 to 17 to connect timeouts, unlimited, at 32 KiB/s or with 5 s between rounds, and a repeat at the end showed no drift. 8:8 lost none. Isolation and lifecycle passed in all five; workload only at 8:8.
      - A per-client limit at the free VPN servers would fit; not proven. Nothing was tuned, and a strict 16:16 pass is still not met.
      - The lab-side SYN count needed a packet socket in the lab's namespace. The user's spec stopped that for now: `syn-count.py` stays in the repository for research, and the runs no longer use it.
    - **The VPS** still runs the origin, with this session's temporary SSH key; the user will cancel it after the tests.
    - **The orchestration scripts are now in the repository** (review of Step 46D.6B, P3): `scripts/soak/dual-wsl-run.ps1` (the two scratch scripts, with every value a parameter), `build-runtime.ps1`, and `wsl-root.sh`, with `dual.sh`'s install, stage and inventory folded in.
  - **The 46D.6E–48 batch (2026-12-03; `docs/DEV-LINUX-VM.md`, "Traffic window, cleanup ownership and the dual-tunnel soak"):**
    - **Done:**
      - the early monitor check for a waiting request or a dial in flight;
      - cleanup owned by ID, after a precheck that fails closed; `stop-helper` bound to its PID and start time;
      - the load's `validation_pass`, required by the verifier;
      - `dual-tunnel-soak.py`, and the soak and recovery phases in `dual-wsl-run.ps1`;
      - tests, `-race`, 50 of 51 mutations (the last equivalent) and a separate review, its findings fixed.
    - **Final benchmark (46D.7):** 12:12 got 72 of 72 and the 8:8 churn 640 of 640, passing all three verdicts. 24:8 got 87 of 96 and the 16:16 churn 626 of 640; every loss was a connect timeout (lost SYNs). Nothing was tuned.
    - **One-hour soak and recovery (01:17 to 02:18):**
      - the soak passed: 30 of 30 rounds, 60 of 60 requests matched, the helper's identity and the holds unchanged throughout;
      - the recovery check passed: A recovered at the same address in 22 s, B kept its hold and matched 9 of 9;
      - the run adopted A's new hold, and its teardown left nothing.
    - **Release checklist (the user's Step 48 proposal, not a milestone the repository had), 9 of 12:**
      - [x] IP uniqueness and sticky IP
      - [x] OS-level isolation and fail-closed
      - [x] Kill switch and fault isolation
      - [x] SOCKS5 runtime and capacity fairness
      - [x] Fake four- and eight-tunnel validation
      - [x] Real dual-tunnel validation
      - [x] Controlled origin validation
      - [x] Traffic window optimization tested: unit tests, and in the real runs the longest window wait fell from 7.6–10.4 s to under 3.9 s
      - [x] Cleanup ownership safety
      - [ ] Final performance validation: 24:8 and the 16:16 churn are not strict passes
      - [ ] 24-hour continuous soak: waits for the user's go
      - [ ] Release build and provenance
    - Real four and eight tunnels still need VPN configs that keep that many connections; fake tunnels do not count. macOS was not run in this batch.
  - **Backlog, from the review of Step 46D.6A:** the test verifiers read a monotonic-based clock, but the test mints still read the wall clock. A large enough VM clock jump between a mint and its check can still fail a test. Not handled yet.
  - a strict pass of the connection churn (640 of 640). Step 46D's run reached 626, and Step 46D.6A's 638 and 637, see below. The refusals came while the half-close bound held streams; the rest are dial failures. Against the controlled origin in Step 46D.7 (2026-12-03), the 16:16 churn got 626, all lost SYNs; the 8:8 churn's 640 does not stand in for it.
    - **Watch:** in Step 46D.1, both endpoints' resident memory jumped together between about 5 and 9 MiB while idle. The cause is not determined.
  - the build provenance of v0.3.0-alpha.4 (`gh attestation verify`);
  - a release during downloads with the alpha.4 binaries;
  - four and eight real tunnels in one runtime (Steps 46C.4B and 46C.4C, with `scripts/soak/multi-tunnel-smoke.py`). One and two have run for real; four and eight only with fake tunnels. Eight waits until four meets the criteria.
    - **The first four-tunnel attempt (2026-12-02) did not pass,** before the smoke test. All four were reserved at different addresses. Then CA-29 and JP-25 (Proton Free) went silent from about when the third and fourth tunnels came up, and could not connect again while MX-17 and NL-126 were up. The cause is not determined. CA-29 brought up alone afterwards (one slot, about 7 minutes after the others stopped) also got no answer. So the other tunnels in the runtime are not what keeps it silent. A new key for the same CA-29 server then worked, together with a new JP-20 key: 20 of 20 each in `dual-tunnel-smoke.py`. So the old CA-29 key was no longer accepted. Why remains open; the account's limit on simultaneous connections is a likely trigger. The four configs come from one Proton Free account. See `docs/DEV-LINUX-VM.md`.
    - **Current limit (the user's decision, 2026-12-02):** with the Proton Free account now in use, real runs stay at two tunnels at the same time. Two have always worked; with four, keys stopped being accepted. Steps 46C.4B and 46C.4C wait for configs that allow four or eight connections, from a paid plan or from several accounts.
- **Found in the Step 46D run (2026-12-02), not fixed:**
  - **A few streams stay open about a minute after their download, and the churn's refusals line up with them.**
    - In the churn, 7 of 626 completed streams did not end when curl had all its bytes. Each had its full 64 KiB (about 70.7 kB down). The helper ended them 64–69 s later as "client gone", not "closed by both sides".
    - **Which rounds they spanned** (the helper logs whole seconds, so ±1 round):
      - 2 from round 1 stayed into round 6;
      - 1 from round 8 or 9 stayed into round 14;
      - 3 from round 18 and 1 from round 19 stayed past the last round.
    - **Refusals:**
      - 12 of 640 streams got `LAB_BUSY` at admission (8 on A, 4 on B): 2 each in rounds 2 and 4, 1 each in rounds 11–14, and 4 in round 20.
      - Each came while such streams were still open. No round without them had a refusal, though not every round with them had one.
      - Every round asks for the full 32, and a stream's capacity is held until its handler returns. So a stream left over from an earlier round can make one of the 32 too many.
      - Whether it does depends on how many of the round's own streams are still held when the last ones arrive. All 32 clients were in flight at once, but at most 20 had TLS ready at the same time.
    - The rate-limited layouts had no such stream.
    - 2 more failed their dial (`DESTINATION_UNREACHABLE`, rounds 16 and 19).
    - **Step 46D.6A traced it.** The endpoint's half-close bound holds these streams:
      - curl closes its side, and the endpoint forwards the FIN at once;
      - the destination then sends nothing, so `downloadIdleAfterFin` (60 s) closes the stream;
      - while it waits, the stream keeps its helper capacity.
      - In a traced default-mode churn, 2 of 638 streams were held exactly 60.0 s this way, and the run's only 2 `LAB_BUSY` came while they were held. The earlier 7 fit the same timing but were not traced.
      - With `Connection: close` (the only difference; all runs used HTTP/1.1), the destination finished first in 624 of 645 relays, and no stream was held or refused.
    - **Still open:** why a destination stays silent after the FIN. The FIN returning (`target-closewrite-return`) is local to the endpoint, so it does not show the FIN reached the destination.
    - **Decided by the user (2026-12-02):**
      - the 60 s bound is not shortened for now;
      - no retry of `LAB_BUSY`;
      - the capacity is not raised to 64;
      - the 24-hour soak waits until this is settled;
      - an independent check against a download server of the user's own is still to run (12:12, 16:16, then 24:8).
  - **Dial failures to `speed.cloudflare.com`:** in Step 46D.6A, 3 in the first default try, none in the second, and 3 with `Connection: close` (`DESTINATION_UNREACHABLE` at the 4 s dial timeout). No run reached 640.
  - **A long real run needs the Mac kept awake.** In Step 46D.6A the Mac idle-slept for 16.5 minutes mid-run. On waking, the monitor's health had expired, both labs faulted, and the proxy streams got `AUTHORIZATION_DENIED`. Keep the Mac awake with `caffeinate -s -i` for the run.
  - **24 connections at once to `speed.cloudflare.com` through one VPN address fail in part.** In layout 24:8, 6 and then 5 of profile A's 24 dials failed with `DESTINATION_UNREACHABLE` at the worker's 4 s timeout. This is the same as 2026-11-30's finding. Up to 16 per address passed. The error shows only that the dials did not finish in time; a limit at Cloudflare per address is a hypothesis, not shown.
  - **A stream can wait 8–13 s before its TLS is ready,** even with only two in flight: in layout 1:1, the 95th percentile was 10.2 s on A. This is likely the traffic window being closed during a monitor check, as in Step 34. **Checked in Step 46D.6C:** the dial trace's `window_wait` (queue to the keeper's next window) reached p90 5–8 s and at most 11.3 s, while the dial itself stayed near 0.3 s. After Step 46D.6E's early check (2026-12-03): p90 2.5–3.1 s, at most 3.9 s.
  - **Threads do not return after the load.** Helper 9 → 11; endpoints 13 → 36 and 13 → 29. Descriptors did return: helper 8 → 200 → 8, endpoints 7 → about 80 → 7. Go keeps the OS threads it has created, so watch whether the count grows across repeated runs.
  - **`egresslab-proxy-dial` exits once it has dialed,** so no proxy worker outlives the dial (up to 16 seen at once under load). "No proxy worker at the end of the drain" therefore says little; the helper's descriptors are the drain's measure. Each stream also has its own `egresslab-helperctl` in the runtime (558 seen while active).
- **Found in the Step 46C.4B run (2026-12-02), not fixed:**
  - **Manual lifecycle commands answer `LAB_BUSY` while other tunnels are monitored.** With more than one tunnel slot, every exclusive lab operation (create, connect, disconnect, delete; `checkTopologyHealthLocked`) is refused with "another profile's monitor check must run first" while another profile's check is due or its health is close to running out. It was seen on `delete-lab`. `egresslab-controller-lab` does not retry, so with several tunnels an operator has to repeat the command; a second command about 20 s later went through at once.
  - **A firewall read-back that timed out is reported as drift.** P1's fault read "managed egress probe failed" and then "lab firewall drifted from the installed ruleset …: nft list in namespace …: context deadline exceeded" on an idle VM. The deadline was presumably the monitor's own, spent on the probe; the drift wording hides that nothing was compared.
- **Soak scripts (found in Step 46C.4A, not fixed):**
  - `controller()` in `dual-tunnel-smoke.py` names its first argument when it fails. For a call with runtime flags, such as `verify_owner`'s `helper-info` and `list-labs`, that reads "Controller operation failed: -runtime".
  - `Runtime.verify_owner` asks once, while `read_holds` asks again when the journal is busy. `multi-tunnel-smoke.py` now runs it after every round. In Step 46D it ran after every round of every layout and of the churn, under up to 32 streams, and never failed.
