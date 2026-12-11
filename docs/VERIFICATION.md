# Acceptance verification

**Run date** 2026-12-07, Asia/Saigon

**Revision** `f03b5f090c424bc56b04e8f91551093eb5531b90`

**Release decision** No-go for production use under the requested P0 gate. The public SOCKS5 and packet-capture checks passed on one verified hold. The clean quickstart did not pass on its first execution, and several live fault, recovery and multi-runtime checks remain open.

This report records observations on the specified revision. **PASS** identifies a completed check at the level shown. **FAIL** identifies an observed failure or a requirement the current setup does not meet. **OPEN** identifies a check with insufficient acceptance evidence. Unit tests, isolated kernel tests, and a public VPN run have separate evidentiary value.

## P0 fixes and retest

The following results are from the working tree on 2026-12-07, based on `f03b5f0`. The sections below retain the original observations. The production gate remains open.

| Item | Retest result |
|---|---|
| Race in CI | Both Go modules are configured to run `go test -race -count=1` on Linux, Windows and macOS. `actionlint` passed. Both suites passed locally on Windows amd64 with the portable MinGW compiler and on Linux under WSL2. All four opt-in tests passed with race instrumentation in a disposable kernel namespace. The hosted matrix and native macOS run are open. |
| Quickstart | The [WSL2 guide](DEV-LINUX-VM.md#windows-and-wsl2-quickstart) covers the default user, shared-network detection, setup for a private test underlay, and the commands that need a runtime selector. Its PowerShell checksum example passed with only the two intended archives and the original multi-platform manifest. The documented HTTP setup created a profile and SOCKS5 endpoint in a fresh Windows data directory. A fresh key and authority also initialized. On the already-provisioned audit distro, both live runs completed `create-lab`, `connect-tunnel` and `reserve-egress -retry-evidence` on the first invocation of each command. A controller test verifies that transient evidence failure gets a newly signed probe and that a preparation error after the journal commit retains the hold. A single end-to-end run from a fresh distro with matching published archives is open. |
| Delete after WireGuard peer loss | Reproduced `LAB_FAULTED` on the original binaries and observed six lingering `LAST-ACK` sockets. This WSL kernel has `CONFIG_INET_DIAG_DESTROY` disabled. One-shot probes and aborted proxy streams now reset their TCP sockets at close. A normal relay keeps its gate while waiting up to two seconds for pending bytes and FIN to be acknowledged, then resets the socket if needed. Kernel identity and retirement checks still decide whether deletion succeeded. |
| Retest after peer loss | An established TLS stream closed after 13.564 s and a new SOCKS CONNECT reached the client timeout. The outer capture showed zero TCP packets, zero packets on DNS ports 53/853 and zero kernel capture drops. The helper reported a faulted lab before release. `release-egress` and `delete-lab` completed in 917 ms with `state: deleted`, zero holds and no remaining lab records or named namespaces. |
| Healthy retest | A SOCKS5 hostname request returned the reserved IPv4, which differed from the direct address. The outer capture had 42 WireGuard UDP packets, zero TCP or DNS-port packets and zero drops. Release and deletion finished in 1.291 s with `state: deleted` and empty test inventories. |
| CLI recovery after peer loss | `serve-endpoint -recover -recover-ip same` closed its original TLS stream after about 13.6 s. The harness restored the peer path after observing that the old hold had been released. The same Windows listener PID admitted a new TLS connection backed by a new lab and hold with the same IPv4. Release, deletion and all three inventories confirmed retirement afterward. This run covers the CLI recovery path. Desktop activation and recovery after a helper crash or reboot remain open. |

The other live acceptance items remain listed below. Retest logs are in the local `egresslab-p0-fix` temporary directory.

**Agy review.** The read-only source and report review reached its 150 s print deadline. A separate review using only the code and CI diff reached its 120 s deadline with `DEADLINE_EXCEEDED`. Neither request returned findings. The original independent review remains the available external review evidence.

## Environments and build

| Check | Result | Evidence |
|---|---|---|
| Controller race suite | **PASS**, Linux | Ubuntu 22.04 under WSL2, kernel `6.6.87.2-microsoft-standard-WSL2`, unprivileged Go 1.27.4. `go test -race -count=1 -json ./...` recorded 1,162 passed test and subtest events, zero failures, zero test skips. One package had no test files. |
| Network-agent race suite | **PASS** with four opt-in skips in the base invocation | Same environment. 2,141 passed test and subtest events, zero failures, four test skips. Eight packages had no test files. All four opt-in tests were then exercised separately with race instrumentation below. |
| Opt-in real kernel tests | **PASS**, isolated kernel | New Ubuntu 24.04.5 WSL2 distro `egresslab-verify-f03b5f0`, nftables 1.0.9, private network and mount namespaces. The race binary passed `TestManagedRouteRealKernel` (including mixed windows and socket retirement), `TestManagedTunnelRegistryRealKernel`, `TestNetNSRollbackAfterAttachRealKernel` and `TestNetNSRetirementRealKernel`. The post-test namespace list was empty. The first attempt ran a concurrent `ip netns exec ... nft` observer and recorded two namespace-busy failures. The repeat removed that observer. Two local peers handshook in the route test. |
| Windows native controller race suite | **PASS** with one test skip | The initial run lacked a C compiler. The repeat used a checksum-verified portable [LLVM-MinGW 20261202](https://github.com/mstorsjo/llvm-mingw/releases/tag/20261202) in the test process. 1,158 tests and subtests passed, zero failed. `TestReservationJournalRefusesSymlink` skipped because the Windows user lacks symlink privilege. That test passed in the Linux run. |
| Windows native network-agent race suite | **PASS** with three test skips | Same compiler and flags. 1,826 tests and subtests passed, zero failed. `TestNamespaceDirectoryError` and `TestFindExecutableSkipsUnusableCandidates` exercise Unix semantics. `TestMarkerNamesRefuseADanglingDirectory` also needs symlink privilege. Those tests ran on Linux. |
| Windows sidecar and Rust | **PASS** | `yarn build:sidecar` and `cargo test` on Windows amd64. 26 Rust tests passed, zero failed or ignored. The sidecar process lifecycle tests ran against the built Go executable. |
| Desktop static checks and build | **PASS** | Yarn 1.22.22 `yarn run check` reported zero Svelte errors and warnings and 1,050 keys in English and Vietnamese. The Windows Tauri debug build succeeded. |
| Race coverage in CI | **FAIL**, three-OS requirement | The [race job](../.github/workflows/ci.yml#L63) runs both modules only on `ubuntu-latest`, using `go test -race ./...`. The Windows and macOS [matrix](../.github/workflows/ci.yml#L85) runs `go vet` and `go test -v`. The macOS Keychain test is opt-in. CI also omits `-count=1` in the race job. |

## Clean WSL quickstart

The [README quickstart](../README.md#quickstart-macos-with-lima) is written for macOS/Lima with a short WSL adaptation. I created a fresh Ubuntu 24.04 WSL2 distro. Its initial network namespace matched the existing Ubuntu distro's, where an EgressLab helper was running. The audit helper therefore used a separate mount and network namespace, with a userspace NAT underlay. This setup was outside the published ten steps and has its own evidence. The existing helper and its journal were outside the audit.

The [published Windows controller and Linux amd64 runtime archives](https://github.com/VanChung369/egresslab/releases/tag/v0.3.0-alpha.1) were verified against both `SHA256SUMS` and the GitHub release asset digests. The release is for an older revision. The network run used matching Windows controller and Linux runtime binaries built from the revision above, rather than mixing versions.

| Steps | Result | Observation |
|---|---|---|
| 1–3 | **PASS**, with WSL adaptation | Fresh distro, documented networking packages plus tcpdump, installed the six matching runtime binaries, generated an isolated host signing key and installed its public key, created both service users, verified the probe pin over HTTPS and initialized the empty vault. First boot required a non-root default user for the WSL transport. |
| 4–5 | **PASS** | Authenticated loopback HTTP created the profile and SOCKS5 endpoint. The vault staged the provided WireGuard configuration. Raw keys and credentials were excluded from the report. |
| 6 | **PASS** | The helper started on its Unix socket with signed lifecycle, vault, tunnel, multi-probe and proxy enabled in the private network namespace. |
| 7 | **PASS** | The host trusted the intended runtime and initialized an isolated reservation authority. |
| 8 | **FAIL**, first-run quickstart | The lab sealed and the WireGuard link configured. The explicit multi-source probe returned `EVIDENCE_UNAVAILABLE`; helper logs named `cloudflare_trace` and `HTTPS_NO_ANSWER`. A repeat named `ident_me` and `WALL_CLOCK_STEPPED`. A subsequent `reserve-egress` obtained fresh evidence internally and made one healthy hold. |
| 9 | **PASS**, following the successful reservation | The binding-selected CLI listener accepted SOCKS5 and returned the held public IPv4. A call that supplied `-wsl-distro` to `serve-endpoint` was refused; this operation uses the stored binding. |
| 10 | **FAIL**, teardown command after the peer fault | Without a runtime selector, both cleanup commands returned `RUNTIME_UNTRUSTED`. With `-wsl-distro`, `release-egress` succeeded and the journal showed zero holds. `delete-lab` returned `LAB_FAULTED` after the fault. A successful inventory in the helper's private mount and network namespaces listed zero named namespaces. The normal teardown sequence immediately after a healthy stream remains open. |

## Public egress, failure behavior and uniqueness

| Acceptance item | Level and result | Evidence |
|---|---|---|
| SOCKS5 public IPv4 equals the reserved hold and differs from direct IPv4 | **PASS**, live | Real Windows `curl` through the authenticated `socks5h://` listener to `https://api4.ipify.org/`. Returned IPv4 equaled the journal hold and differed from the direct Windows curl result. |
| Outer interface shows WireGuard UDP and no destination TCP | **PASS**, live sampled flow | A 12 s capture on private `eth0` spanned the successful SOCKS5 flow. 91 UDP packets on the WireGuard port, zero TCP packets, zero kernel capture drops. This result covers the isolated underlay and the measured window. |
| No outer TCP/UDP on DNS ports 53 or 853 during a proxied hostname lookup | **PASS**, live sampled flow | The same SOCKS5 hostname request and capture produced zero packets matching port 53 or 853. The [resolver](../services/controller/internal/socks5/resolver.go#L203) uses the pinned DoH dial path. |
| Namespace firewall has sealed drop policies and timed traffic sets | **PASS**, real kernel; live baseline also checked | Live `ip netns exec ... nft -nn list ruleset` showed three drop-policy chains and four explicit DNS-port drops between traffic windows. No timed set was present at that sampling point. The isolated tests opened the timed sets and verified cleanup. [Step 33](DEV-LINUX-VM.md#kernel-traffic-gate-test-step-33), [policy](../services/network-agent/internal/agent/managed_traffic_gate.go#L36). |
| Helper killed mid-stream and no direct replacement connection | **OPEN**, live | Requires an established stream and a pre-fault-to-post-fault capture. |
| VPN peer blocked, old stream closes, new stream fails, no direct fallback | **PASS**, live sampled fault | A temporary firewall rule blocked WireGuard UDP to the peer in the private underlay after a SOCKS-proxied TLS handshake. The established idle TLS socket closed 13.6 s after the harness requested the block. A new SOCKS CONNECT reached the test client's open timeout. The 78 s capture recorded zero outer TCP packets, zero DNS packets on 53 or 853 and zero kernel drops. The temporary rule was removed. |
| SOCKS5 UDP ASSOCIATE and IPv6 destination refused | **PASS**, live | On the same real listener, UDP ASSOCIATE received reply 7 and an IPv6 destination received reply 8. [Protocol tests](../services/controller/internal/socks5/server_test.go#L276). |
| Public egress change faults the route in the requested interval | **OPEN**, live | No server with two authorized switchable public egress addresses was available. The monitor's 20 s interval and observation budget are observable in code. [Monitor](../services/network-agent/internal/helperipc/egress_monitor.go#L14). |
| Two runtimes try to reserve the same public IPv4 | **PASS**, journal process contention. **OPEN**, live VPN pair. | Actual child processes raced against one authority. The live two-runtime and same-exit proof remains separate. |
| Helper killed during reservation, then retry and reconcile | **PASS**, injected lost receipt tests. **OPEN**, live signal timing. | The [reserve lost receipt test](../services/controller/cmd/egresslab-controller-lab/reservations_test.go#L340) covers uncertainty. The live run needs a clean journal and exact timing evidence. |
| Same-boot restart refuses orphan release and new boot authorizes recovery | **OPEN**, current live run | Requires identity and boot evidence. WSL distro shutdown alone does not establish a new underlying kernel boot. |
| Controller killed while serving and subsequently reports `LISTENER_LOST` | **PASS**, stored-state test. **OPEN**, live stream. | [Lost listener tests](../services/controller/internal/desktop/recovery_test.go#L896) cover the restart record. |
| Recovery drains old clients, reserves same IP and republishes, policy-off stops | **PASS**, controlled runtime fixture; live Double-hop SameIP recovery on the native Windows app. **OPEN**, live Single-hop and live policy-off on Windows. | The [desktop recovery tests](../services/controller/internal/desktop/recovery_runtime_test.go) drive production orchestration with a fake runtime. [J1 run](DEV-LINUX-VM.md#2026-12-09-native-windows-j1-and-wsl-66-cohorts-at-8fd8b93). |
| 33 concurrent streams through one endpoint | **PASS**, helper fixture. **OPEN**, end-to-end load. | Listener code has 32 active slots and a separate pending queue with 10 s wait. The helper's stream-cap test covers refusal and later retry at its own boundary. [Listener](../services/controller/internal/labops/proxy.go#L21), [helper test](../services/network-agent/internal/helperipc/proxy_stream_linux_test.go#L692). |
| `check_connection` reports the reserved address and refuses a probe target | **PASS**, controlled origin tests; live reserved address and IP-literal refusal ([J1 run](DEV-LINUX-VM.md#2026-12-09-native-windows-j1-and-wsl-66-cohorts-at-8fd8b93)). **OPEN**, live refusal after resolution. | The request accepts valid HTTPS URLs. The probe-address guard rejects the pinned destination after resolution. A blanket hostname denial for arbitrary URLs or all resolutions of `ident.me` is outside this implementation. [URL validation](../services/controller/internal/desktop/connection_check.go#L50), [destination policy](../services/controller/internal/control/proxy_stream.go#L15), [connection tests](../services/controller/internal/desktop/connection_check_test.go#L214). |

The exact regex `-run TestReservationAuthorityProcess` matches zero tests in this tree. I ran the actual five process tests with `go test -race -count=1 -run '^TestAuthority(ConcurrentReserveProcesses|ConcurrentReleaseReserve|ConcurrentReleaseProcesses|ReleaseThenReserveProcesses|LockedProcessFailsFast)$' ./internal/control/ -v`. All five passed, including the busy and collision outcomes where applicable. [Process tests](../services/controller/internal/control/reservation_authority_process_test.go#L294).

## Reservation journal

| Check | Result | Evidence |
|---|---|---|
| Flip a byte and truncate a populated frame | **PASS**, actual Windows CLI and populated journal tests | The audit journal contained two frames after the real hold and release. After backup, a byte flip in the first frame and a cut within the second frame each produced `RESERVATION_JOURNAL_CORRUPT` from `list-reservations`. Both reads and initialization exited 1, and both damaged files stayed byte-for-byte unchanged. A copy of the original bytes restored a readable audit journal. The allocation-refusal test also checks that a new hold cannot append to a damaged journal. [Frame validation](../services/controller/internal/control/reservation_journal_test.go#L190), [allocation refusal](../services/controller/internal/control/reservation_journal_test.go#L395). |
| Flip and truncate the header using a fresh authority | **PASS**, actual Windows CLI | Backed up the isolated journal. Both mutations caused `list-reservations` to return `RESERVATION_JOURNAL_CORRUPT`. The CLI refused initialization and the mutated bytes remained unchanged. |
| Journal missing after initialization | **PASS**, actual Windows CLI | Moved the test journal aside inside the scratch directory. `list-reservations` and `init-reservations` returned exit 1. The file was not recreated. The list reported a filesystem missing-file error on Windows. |
| Restore a complete older journal prefix | **KNOWN LIMITATION**, code and threat-model review | An actor able to replace the whole journal with an earlier valid prefix is outside the integrity guarantee. The chain detects corruption within the snapshot it reads. It has no independent monotonic checkpoint for freshness. No rollback was executed. [Journal format](../services/controller/internal/control/reservation_journal.go#L47). |

Exclusivity refers to durable holds within one authority. A provider-side egress change can temporarily make the actual egress of two routes coincide before a monitor observes the change. Journal corruption refuses new operations and can leave established streams alive. These boundaries are stated in [NEXT_MILESTONES](NEXT_MILESTONES.md#open-findings-network-engine).

## IPC and listener lifecycle

| Check | Result | Evidence |
|---|---|---|
| Desktop sidecar has no TCP listener on 8787 | **PASS**, real Windows process | While IPC `GET /health` returned 200, `netstat -ano -p tcp` showed zero listeners on 8787. |
| Second controller with the same data directory | **PASS**, real Windows processes and app windows | The second sidecar exited 3. In a separate two-window Tauri run the first app returned IPC health 200 and the second displayed the correct data-directory conflict message. |
| HTTP dev versus desktop IPC start | **PASS**, real Windows processes | With a valid development token, HTTP start returned 409 `ROUTE_NOT_VERIFIED`. The same route over IPC returned 403 `IPC_OPERATION_DENIED`. Dev HTTP without a token returned 401. |
| Exit and orphan process check | **PASS**, real Windows app, sidecar and Rust supervisor | The GUI's single sidecar PID exited after both test windows closed. Closing the separate test's stdin returned exit 0 and the sidecar PID was gone. |
| Wrong SOCKS password and rotate while served | **PASS**, live and controller tests | The real listener refused the wrong SOCKS5 password. The lab CLI refused rotation while that listener served. Controller tests assert the desktop `ENDPOINT_ACTIVE` code. [Rotation tests](../services/controller/internal/desktop/credentials_test.go#L13). |

Automatic command approval rejected the scripted live desktop session, including a second attempt with graceful closure, with the reason `blocked by policy`. It produced no evidence for desktop activation, live `check_connection`, live desktop rotation, or forced controller restart.

On 2026-12-09 at `8fd8b93`, the native Windows app provided Double-hop evidence for desktop activation, live `check_connection` and the refusal of rotation while serving ([J1 run](DEV-LINUX-VM.md#2026-12-09-native-windows-j1-and-wsl-66-cohorts-at-8fd8b93)). A forced controller restart has evidence only from the Lima fix run, with no stream active at the kill ([fix run](DEV-LINUX-VM.md#fix-run-of-2026-12-09-macos-and-a-disposable-lima-guest)). On 2026-12-10 the J4.A run killed the desktop sidecar with a live stream on Lima: the listener and stream ended, the hold stayed, and the next sidecar reported `LISTENER_LOST` and started nothing ([J4.A](DEV-LINUX-VM.md#j4a-crash-safety-on-lima-2026-12-10)).

## Independent review and documentation issues

An independent reviewer examined the helper's default-drop policy, namespace and peer binding, signature and intent checks, lease revalidation, DoH confinement, and journal enforcement against the source and tests. The review found evidence gaps and documentation mismatches. It did not establish a bypass from the checked code. [Peer UID check](../services/network-agent/internal/helperipc/server_linux.go#L201), [capability checks](../services/network-agent/internal/helperauth/capability.go#L471), [stream admission](../services/network-agent/internal/helperipc/proxy_stream_linux.go#L110).

**Original agy requests.** The first request supplied a source-and-report snapshot without runtime data. The second supplied the updated report alone. Both returned `DEADLINE_EXCEEDED`, after 90 s and 45 s respectively, with zero review findings returned.

| ID | Issue |
|---|---|
| DOC-01 | The clean Windows path needs material from multiple Lima-centered sections. The README's WSL note omits the first boot/default-user requirement. A fresh WSL distro can share the existing network namespace. Give Windows readers an explicit clean-runtime preflight and isolation decision. |
| DOC-02 | The PowerShell checksum example walks the whole manifest. The public release manifest names several OS and architecture artifacts with `./` prefixes. A reader who downloads the Windows controller and Linux runtime needs a documented way to select exactly those entries and verify the original hashes. |
| DOC-03 | Resolved: the roadmap now states that the development HTTP API requires `EGRESSLAB_CONTROL_TOKEN`, as the code and the README do. [Roadmap](NEXT_MILESTONES.md#open-findings-network-engine), [controller](../services/controller/cmd/egresslab-controller/main.go#L32). |
| DOC-04 | The roadmap's state rollback note disagrees with the current `STATE_UNSYNCED` behavior after a successful replace. The new state remains visible if directory durability is unconfirmed. [Store](../services/controller/internal/control/store.go#L148), [save](../services/controller/internal/control/store_save.go#L61). |
| DOC-05 | A diagnostic line claiming no fallback can also follow an HTTP error response. Use the outer-interface capture with proof that the proxied workload was active. [Diagnostic](../services/network-agent/cmd/egresslab-vpn-lab/main.go#L295). |
| DOC-06 | State the pin-based condition for probe-target refusal and the separate listener and helper limits. Name the real process test group in acceptance instructions. |
| DOC-07 | The README's blanket WSL runtime-flag note conflicts with `serve-endpoint`, which rejects the runtime selector and uses the stored binding. Specify which commands take `-wsl-distro`. |
| RUN-01 | After the peer firewall fault, `release-egress` removed the hold and the namespace inventory was empty, but the subsequent `delete-lab` returned `LAB_FAULTED`. Clarify the expected post-fault teardown result and document what a clean retirement looks like. |

## Crash safety (J4.A, 2026-12-10, Lima)

Revision 6916010, release `v0.3.0-j4a.1`, disposable guest `egresslab-j4a`, one real tunnel, public origins. [Run details](DEV-LINUX-VM.md#j4a-crash-safety-on-lima-2026-12-10).

| Check | Result |
|---|---|
| Helper SIGKILL while streaming | **PASS**, live. The unthrottled stream ended within 0.25 s, new SOCKS requests failed with no answer, and the hold and journal were unchanged. |
| Host maintenance with a real hold | **PASS**, live. `with-runtime-maintenance` was refused and its child did not run. |
| Same-boot helper restart | **PASS**, live. `release-egress` and `recover-egress` were refused, and the hold stayed. |
| Recovery after a guest kernel reboot | **PASS**, live, four times. The boot ID changed, recovery was signed with the original epoch witness, the journal committed, and a repeat was refused. |
| Controller (sidecar) SIGKILL while serving | **PASS**, live. The listener and stream ended, the hold stayed, and the next sidecar reported `LISTENER_LOST` and started nothing. |
| Controlled origin | **OPEN**. Public sites only. |

## Maintenance fence (J4.B.05–06, 2026-12-10, Lima)

Committed as 160d5bd, releases `v0.3.0-j4b5.1` to `.5`, disposable guest `egresslab-j4b-maintenance`, scratch authority, no tunnel. [Run details](DEV-LINUX-VM.md#j4b0506-maintenance-fence-on-lima-2026-12-10).

| Check | Result |
|---|---|
| Controller SIGKILL before the ticket, during the guest install and after the seal | **PASS**, live. The fence stayed each time, and a resume sealed it or read the receipt without running the installer again. |
| Installer SIGKILL mid-transaction, then a guest reboot | **PASS**, live. The seal, forged or unsealed receipts, another ticket and the helper start were refused. Rollback sealed after the reboot. |
| Guest crash during an install | **PASS**, live. The fence stayed, and `resume` installed and sealed after the restart. |
| Interrupted uninstall | **PASS**, live. `uninstall` through the resume reached `absent`, and the ledger kept every receipt. |
| Sealed ticket replayed | **PASS**, live. Install, resume and uninstall with a sealed ticket were refused. |
| Lost guest restored from a backup | **PASS**, live. A clone with the same machine ID sealed the lost guest's ticket, and the fence was cleared. |
| Reserve against a fenced runtime | **PASS** in unit and CLI tests. **OPEN** live: no tunnel was used. |
| Host reboot | **OPEN**. Simulated by SIGKILL and a new process. |

## Profile deletion and stage residue (J4.C.01–02, 2026-12-10, Lima)

Working tree on 160d5bd, committed by the owner as c5c275d; release `v0.3.0-j4c.1`, disposable guest `egresslab-j4c`, scratch authority, test configs only. [Run details](DEV-LINUX-VM.md#j4c0102-profile-deletion-and-stage-residue-on-lima-2026-12-10).

| Check | Result |
|---|---|
| Delete refused with an endpoint | **PASS**, live and in tests. With a binding, a hold or the recovery supervisor: **PASS** in unit and CLI tests. |
| Stage residue listed after a delete | **PASS**, live. Legacy, Entry and Exit stages, identifiers only, sorted. |
| Offline commands while the helper runs | **PASS**, live. `vault-inventory` and the checked `vault-revoke` were refused. |
| Stale or partial set | **PASS**, live. Refused, and the vault file was unchanged. |
| Checked revoke and reopen | **PASS**, live. The revoked profiles' stages were gone, and the control's IDs were unchanged. |
| Key, journal, epoch ledger and restart | **PASS**, live. The key and journal were unchanged, the ledger changed only at the restart, and the managed helper started. |
| Corrupt vault or wrong key | **PASS** in tests: an error with nothing printed, never an empty list. |

## Profile, endpoint and credential lifecycle (J4.C.03–07, 2026-12-10, Lima)

Working tree on c5c275d, committed by the owner as e0112e2; release `v0.3.0-j4c.2`, disposable guest `egresslab-j4c`, scratch authority, one real tunnel (CA-28) and two SOCKS5 endpoints on one profile. [Run details](DEV-LINUX-VM.md#j4c0307-full-lifecycle-on-lima-2026-12-10). Checklist and test names: `docs/NEXT_MILESTONES.md`, J4.C.03–07.

| Check | Result |
|---|---|
| Rotate or delete while served | **PASS**, live and in tests: refused, credentials and record unchanged. |
| Stop one endpoint | **PASS**, live: the other kept serving the hold's address. |
| Rotation while stopped | **PASS**, live and in tests: the old credentials refused, the new accepted; a new process reads them. |
| Delete after stop | **PASS**, live: the record removed, the other endpoint unaffected. |
| Stop keeps the hold | **PASS**, live and in tests. |
| Disconnect | **PASS**, live: released with the retirement confirmed, then the lab deleted. In tests: never a delete without a confirmed release, and no race with a reservation (binding lock). |
| Unbind and delete profile | **PASS**, live and in tests: Unbind never releases. |
| Offline inventory and checked revoke | **PASS**, live: a wrong set refused, the CA-28 stages revoked, the other profile's stages kept. |
| Full restart | **PASS**, live: no listener, profile, credential record, hold, lab or binding came back. |
| Endpoint races across processes | **PASS** in tests: Start, Rotate, Delete, Update Port, a stop past its wait, a killed listener. |
| Credential durability | **PASS** in tests: a failure before the replacement keeps the old credentials, one after it is `STATE_UNCERTAIN`; a missing key is never replaced while stored credentials exist. |

## IPC, capability and traffic-window safety (J4.E, 2026-12-10, Lima)

Working tree on e0112e2, committed by the owner as 284a060, release `v0.3.0-j4e.2`, disposable guest `egresslab-j4c`, scratch authority, one real tunnel (CA-28). [Run details](DEV-LINUX-VM.md#j4e-ipc-capability-and-traffic-window-safety-on-lima-2026-12-10). Checklist and test names: `docs/NEXT_MILESTONES.md`, J4.E. J4.D came separately (d5737c7).

| Check | Result |
|---|---|
| Repeated or ambiguous JSON keys | **PASS** in tests: helper frames, helperctl stdin and every reply the controller reads from another process; a repeated key in a reply is never a success. |
| Stage authorization commit | **PASS** in tests and live: an expired, replayed, wrong-role or older-epoch capability is refused; a shutdown, creation block or lost ownership seen at the commit leaves the nonce unused. |
| Generation contradiction | **PASS** in tests, Single-hop and Double-hop: remembered through backend errors and cleanup; no window opens; no retirement proof. |
| Gate after a helper crash | **PASS**, real kernel: the element was gone 9.08 s after the opener's SIGKILL (timeout 10 s). |
| Helper crash while streaming | **PASS**, live: the stream cut 0.25 s after the kill, new requests failed closed, the hold stayed until a reboot-bound recovery released it. |
| Window errors | **PASS** in tests: busy and too late never fault; an unconfirmed close always faults; a caller cancelled in the window still closes the gate. |
| Context-bounded connect wait | **PASS** in tests: a connect gives up with its context having changed nothing. |
| Desktop IPC end of session | **PASS** in tests: changes run in the order read; a queued change never starts after EOF; the reader stops. |
| Operation outcomes | **PASS** in tests: a failed probe after the tunnel and a lost record after a mutating step are `uncertain`. |
| Windows CI | **PASS** at 284a060: controller, network-agent and the Rust supervisor. |

## Journal integrity and persistence (J4.D, 2026-12-10, Windows and WSL)

Working tree on 55b5f77, committed by the owner as d5737c7. Temporary authorities and real child processes only; the real authority was not touched. Contract: [ARCHITECTURE.md](ARCHITECTURE.md#journal-recovery-contract-j4d). 30 of 31.

| Check | Result |
|---|---|
| Integrity | **PASS** in tests: a bad header, length or digest, repeated keys and an unknown record type; every cut inside a hold or release frame is corrupt with no partial registry; the parse cache follows the bytes. |
| Durability | **PASS** in tests: a short write is uncertain and leaves exactly the bytes written; a failed sync is uncertain and the record is in force; a committed hold or release outlives a killed controller; cancellation before the append commits nothing, expiry after the flush keeps the hold. |
| Concurrency | **PASS**, child processes on Windows (`LockFileEx`) and Linux (`flock`): one hold per address and per profile, distinct owners all hold, readers never see part of a frame, one of two releases, a killed writer's lock freed, one of three initializers, reserve and maintenance never both. |
| History | **PASS** in tests: a released ID or owner never returns, in a new hold or a replayed frame; a full history refuses a hold and still allows a release. |
| Authority | **PASS** in tests: a missing marker or journal fails closed; a foreign authority or key is refused; a fence alone counts as provisioned, for initialization, the desktop key, profile deletion, untrust and abandon; a fence is flushed before resume, status, a reservation or finish uses it; a sealed guest receipt is flushed before it is reported or unpins its ticket. |
| Recovery | **PASS** in tests: nothing repairs a torn journal or changes its bytes; each failed guest run and resume leaves the host journal unchanged (fake guest). **KNOWN LIMITATION**: an earlier valid prefix replays cleanly. |
| Suites | **PASS** on Windows and linux/amd64 (`-race` on Linux), the `-count=20` regressions and 132 installer tests; on macOS at 6f4cb08 (2026-12-11, [run](DEV-LINUX-VM.md#2026-12-11-lima-68-cohorts-and-j4-owner-checks-on-macos-at-6f4cb08)). |
| Mutants | **PASS**: 12 of 12 Go and 5 of 5 installer mutants fail their tests. |

## Security review and final regression (J4.G, 2026-12-10, Windows and WSL)

Working tree on d5737c7, committed by the owner as bca243c. No live run and no install; the real authority was not touched. 4 of the 12 items that close J4; 9 after the owner checks of 2026-12-11.

| Check | Result |
|---|---|
| Token reflection | **PASS** in tests: an agent echoing the controller's token, in an error code or a field of a good reply, in either case, never gets it into discovery. |
| Retirement not confirmed | **PASS** in tests: single-hop recovery and the route rebuild stop with the old hold, and make no lab, hold or route. The rebuild's own check cannot be reached: the authority refuses those receipts first. |
| FIFO swapped in after the key's check | **PASS** on Linux: refused as not a regular file, without blocking. |
| Release compatibility gate | **PASS** in tests for the three upgrade directions; documented. An older controller run outside the procedure is not stopped. |
| Final regression | **PASS**: both Go modules on Windows (tests) and linux/amd64 (`-race`), 147 Python tests, the desktop checks. Two clock-sensitive tests failed once each on WSL while its clock stepped, and passed on rerun. |
| Mutants | **PASS**: 4 of 5 Go and the Linux FIFO mutant fail their tests; the fifth is the rebuild check that cannot be reached. |
| Owner checks (2026-12-11, [run](DEV-LINUX-VM.md#2026-12-11-lima-68-cohorts-and-j4-owner-checks-on-macos-at-6f4cb08)) | **PASS**: the J4.D macOS suite; CI at 6f4cb08, 12 of 12; the J4.F real-kernel tests, guest permissions, worker privileges and restart. **FAIL**: the J4.F secret scan, because the agent token is in the environment of the controller's `limactl` and `ssh` on the Mac (nothing in logs, replies, data or the guest); fixed in code on 2026-12-11 in K.I.01: every controller child gets an explicit environment without the controller's tokens; the live scan then passed for `limactl`, `ssh`, native `helperctl` and the maintenance child (`wsl.exe` not run, `security` inconclusive) ([J4 closing checks](DEV-LINUX-VM.md#2026-12-11-j4-closing-checks-and-j1-diagnostics-at-73908a1)). **OPEN**: the locked Keychain (the locked Keychain passed its ten phases on a scratch-`HOME` keychain, not a disposable macOS account; whether that closes it is the owner's call ([J4 closing checks](DEV-LINUX-VM.md#2026-12-11-j4-closing-checks-and-j1-diagnostics-at-73908a1))); an independent review. |

## Outstanding acceptance from the roadmap

- Multi-hop public egress and installation, normal desktop activation for double hop, WSL 5.15 and production listen-port retirement/load evidence, mixed-topology acceptance and transport evaluation remain open. The local two-hop race test does not resolve them.
- Batch 3's original acceptance list is missing from the repo. The Batch 4 reference run does not replace all of it. The native macOS desktop run remains open.
- Strict final 24:8 and 16:16 performance evidence, an uninterrupted 24-hour soak, release provenance, downloads during release, alpha.5 Windows/WSL archives, and four/eight real tunnels remain open.
- The owner's unaided three-error-code trace and seven-step recovery reconstruction require the owner to perform them. No score recorded.

Source of historical acceptance and open items is [NEXT_MILESTONES.md](NEXT_MILESTONES.md). New run logs are in the separate local `egresslab-verification-00f7233d3fce4c55be4008644dd91102` temporary folder. It holds the protocol checks and build logs. The test VPN files remain outside Git.
