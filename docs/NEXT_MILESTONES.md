# Implementation milestones

Open work first, then what is done. Run details and evidence are in `docs/DEV-LINUX-VM.md`, designs in `docs/ARCHITECTURE.md` and `docs/PRIVILEGED-HELPER.md`; quoted titles are their sections.

## Next

- **J3.C, fresh provisioning and authenticated pairing (started 2026-12-09).** Steps J3.C.01 to J3.C.10: preflight, worker accounts, filesystem permissions, vault initialization, controller signing key, pairing, helper activation, capability verification, interrupted provisioning and regression tests. Installation, provisioning and runtime stay three separate states. Nothing the helper or controller already does is rebuilt.
  - J3.C.01 (committed as e3dfe22): `install-runtime.py provision-status --agent-user USER` reports the worker accounts and the vault on an `activation_pending` runtime (since the follow-ups, also `activated`), and changes nothing. It takes no lock, as a lock file would be created, and refuses any other installation state. It reports `authenticated: false` and `activation_allowed: false` until the later steps.
  - The vault states are `uninitialized`, `key_present` (whether it opens is for the helper), `recovery_required` (data without its key) and `pending_import`. A key must be a 32-byte, owner-only, single-link regular file, and both vault directories must be 0700 and not symlinks.
  - A worker (`egresslab-probe`, `egresslab-proxy`) is `missing`, or `present` with its UID and GID. It is refused if its IDs are root or shared with the agent or the other worker, if it has a login shell, or if it has supplementary groups. An existing account is never changed. An unknown agent user is a refusal, not an error.
  - J3.C.02 to J3.C.06 (committed as 1fb2aae): `prepare-provisioning` creates missing workers with `useradd` and the vault directories on a fresh runtime, and `pair` writes `helper-auth.pub` after checking the key's fingerprint. Both need `--approve` and `--runtime-id`, hold the maintenance lock, and refuse a runtime with any vault data, pending import or epoch ledger. The vault key stays the helper's `vault-init`, and the controller key the controller's `init-key`. A worker needs its own group with no other member, and no other local account may share its IDs.
  - 55 installer tests, the 23 checklist cases among them. Mutation checks caught 18 of 19 removed checks; the 19th, the first process check, is covered by `inspect`.
  - Live on a new Lima guest, `egresslab-j3c` (2026-12-09): install, status, prepare (twice), `vault-init`, the scratch controller key and pair (configured, unchanged, another key refused), each refusal changing nothing. [J3.C validation](DEV-LINUX-VM.md#j3c01-to-j3c06-validation-2026-12-09)
  - J3.C.07 and J3.C.08 (committed as 5bed144, with the follow-ups below).
    - The helper's `-expected-runtime-id` and `-expected-public-key-sha256` turn on managed activation. The helper then refuses to start without the installation receipt and the full setup, or when the key fingerprint or runtime ID differs. Its kernel preflight must also pass within 30 s. All of this happens before the vault, the epoch witness and the socket.
    - The controller's `verify-runtime-readiness RUNTIME_ID 3|6` checks the reported identity, interface, policy and empty inventory, then a second `HelperInfo`, and writes nothing. `-approve trust-ready-runtime` trusts the identity that check returned, in the existing runtime store.
    - Readiness is unsigned metadata, never `authenticated`.
    - Tests: the network-agent suite ran with and without `-race` on the `egresslab` guest (arm64), and the controller suite with and without `-race` on macOS. Mutation checks caught all 16 helper mutants and 16 of 18 controller mutants. The 2 left are equivalent.
    - Live on `egresslab-j3c` (deleted afterwards) with a release built from one scratch commit: 12 refused starts, each changing nothing; a legacy start; readiness, trust, SIGTERM and a restart with the same identity. [J3.C.07–08 validation](DEV-LINUX-VM.md#j3c07-and-j3c08-validation-2026-12-09)
  - Follow-ups from J3.C.07 and J3.C.08 (in 5bed144):
    - `install-runtime.py set-multi-probe-pin --runtime-id ID --address IPV4 --approve` installs the verified ident.me pin on a fresh runtime. The helper's `check-multi-probe-pin` checks the staged file before it is moved into place, and another address is refused, never replaced.
    - `inspect` reports `activated` for a stopped runtime with a helper epoch ledger. Provisioning refuses it, and `provision-status` reads it. `provision-status` reports `multi_probe_pin`.
    - A managed start runs the managed tunnel's preflight, which also refuses an EgressLab WireGuard link left in the root namespace.
    - Tests: 64 installer tests, and 12 of 14 installer mutants caught (the 2 left are equivalent). Live on a new guest, `egresslab-j3c2`: [J3.C gap fixes validation](DEV-LINUX-VM.md#j3c-gap-fixes-validation-2026-12-09).
  - Still open by design: after a crash with leftovers, a managed start fails until `egresslab-lab-recover` has run. The L2 supervisor must run it, or report, before restarting the helper. Since J4.B.03–04 it can read `egresslab-lab-recover -json`, and an idle crash's socket has `recover-stale-socket`.
  - J3.C.09 and J3.C.10, done (committed as 4be3833).
    - `install-runtime.py provision-recovery-status --agent-user USER --runtime-id ID --fingerprint SHA256` names the next provisioning step from the committed files only. It takes no lock and writes nothing. `host_authority_checked` is always `false`, and a used runtime (`activated`, `active`) only ever gets `review_used_runtime`. Anomalies are refused for review, never reset.
    - `prepare-provisioning` checks every missing worker's group before it creates any account. `set-multi-probe-pin` removes, under the maintenance lock, a stage a killed run left, and refuses anything else under a stage name.
    - `ProvisioningCheckV1` binds nothing and is accepted only through `AuthorizeCheck`. `egresslab-helperctl authorize-provisioning` sends it with its own fixed intent. The controller's `verify-runtime-authorization RUNTIME_ID 3|6` adds the signed check to readiness and writes nothing.
    - `trust-ready-runtime` now requires that check, then reads the labs and `HelperInfo` again. It refuses an older helper rather than fall back. No helper interface level was added: support shows only when the check is accepted.
    - The rest of `provision_recovery_status` past the guide's `interrupted` branch is our own design, and so is the action list.
    - Tests: 76 installer tests and 29 of 29 mutants caught across installer, helper and controller. The network-agent suite passed with and without `-race` on the `egresslab` guest, the helper test binaries on `egresslab-j3c3`, and the controller suite with and without `-race` on macOS. Live on a new guest, `egresslab-j3c3`: [J3.C.09–10 validation](DEV-LINUX-VM.md#j3c09-and-j3c10-validation-2026-12-09).
  - Fresh WSL provisioning and activation through the CLI: done in the [J3.E WSL record](DEV-LINUX-VM.md#j3e-wsl-record-2026-12-10). Open: the desktop using the authorization gate. `authenticated` and `activation_allowed` stay `false` until then. A failing secure storage on the controller (J3.C.05) was exercised only with fakes. A helper older than J3.C.10 behind `trust-ready-runtime` was tested only with fakes. A `.egresslab-*` temporary file that a killed `pair` leaves in `/etc/egresslab` is never read; `uninstall` removes it (J3.D.06).

- **J3.D, upgrade, migration and rollback (started 2026-12-09).** Steps J3.D.01 to J3.D.07: state compatibility, vault compatibility, the compatibility matrix, upgrade safety, downgrade and rollback safety, runtime uninstall, full migration regression. Formats change lazily; no migration engine. Design: "Upgrade and rollback compatibility" in `docs/ARCHITECTURE.md`.
  - J3.D.01 to J3.D.03, committed (d09c2a9).
    - The controller's state decoding moved to `decodeState`, unchanged, and `inspect-state-compatibility` reports the stored and effective versions through it. It is local and writes nothing.
    - The helper's `vault-check` opens and decrypts the vault offline and writes no key, data or stage. It refuses a pending import and reports a running helper with `-enable-vault` as the vault in use.
    - Cross-version, with the store and vault code of older revisions (not release binaries): state from 4eea57c and 6d128ed and a vault from de4f144 read by the current code with every ID kept. Version 2 data is refused by the older readers, each file unchanged. [J3.D.01–03 validation](DEV-LINUX-VM.md#j3d01-to-j3d03-validation-2026-12-09)
  - Acceptance: 18 of 24 checklist items covered by tests in the tree, and 3 (older controller, older helper, older readers refusing version 2) by the one-off runs above. Open: the controller signing key, the reservation journal, and runtime trust and bindings across a real upgrade.
  - J3.D.04 and J3.D.05, committed (cea8924).
    - The installer runs the candidate helper's `staged-vault-check` under its own locks before `transaction.json` and again before a resumed transaction replaces binaries; never on rollback. A refusal before the transaction keeps the old release; one at resume leaves it interrupted for a rollback. The vault is unchanged either way.
    - The commit is the transaction's removal; a staging cleanup failure after it is reported as `cleanup_pending`, never rolled back.
    - Acceptance: 25 of 26 offline checklist items by tests, Go with real descriptors and kernel locks, Python with a fake candidate that checks the inherited locks. "No socket" is checked only as open descriptors at the end. The reservation journal is host-side; the installer only reads its snapshot.
    - Live, offline only, on a disposable distro: release builds of d09c2a9 and of this tree. A version 2 vault with legacy, Entry and Exit stages survived the upgrade byte for byte; a candidate without the command and a downgrade were refused. Entry and Exit were written by d09c2a9's vault code, not a running helper. [J3.D.04–05 validation](DEV-LINUX-VM.md#j3d04-and-j3d05-validation-2026-12-09)
  - The vault reader now refuses repeated JSON keys (review of J3.D.02), as the helper does for `ip` and `nft` JSON.
  - With no previous receipt (first install or an unmanaged release), a rollback still runs the candidate's preflight scanner; it was so before J3.D.
  - J3.D.06 (committed as df54b2a): `install-runtime.py uninstall --approve --reservations -` removes the runtime binaries, the receipt, staging and leftover `.egresslab-*` files, and keeps all user data. `/var/lib/egresslab/uninstall.pending`, written first and removed last, makes it resumable and stops the helper and the agent from starting meanwhile. Procedure: [Runtime uninstall](DEV-LINUX-VM.md#runtime-uninstall)
    - Acceptance (J3.D.07 checklist): 30 of 35 items by tests, Python on a temporary root and Go for both startup guards; 40 mutations each made a test fail. Open: the host signing key and journal (the installer only reads the snapshot), and the candidate controller's secure key, trust and bindings and signed authorization after a restart. [J3.D.06–07 validation](DEV-LINUX-VM.md#j3d06-and-j3d07-validation-2026-12-10)
  - J3.D.08 (committed as 6916010):
    - `scripts/soak/wsl-root.sh` refuses `install`, `start-helper` and `stage` over the uninstall marker, a dangling link included.
    - The agent refuses to start when it cannot look for the marker, not only when it is present.
    - `install` sets `/var/lib/egresslab` to 0755 before its transaction, or before it returns for the release already installed, so the agent can look; the vault and `maintenance/` stay 0700. A runtime whose helper made that directory 0700 without the installer keeps its agent refused until its next managed install; since the J3.E WSL record that includes the release already installed.
    - Every staging cleanup, on install, commit and rollback, runs the uninstall's staging check: only root-owned `txn-*` directories and no mount. Anything else is kept and refused.
    - Tests: 119 Python tests, and `check-wsl-root.sh` 97 of 97. Mutations: 10 of 10 caught.
  - The live J3.D.07 run is J3.E's Lima record below.

- **J3.E, final installation acceptance (started 2026-12-10).** Steps J3.E.01 to J3.E.10. No new subsystem: release verification, fresh install, provisioning and signed authorization, a real cross-version upgrade, interrupted install, rollback and uninstall, reinstall over kept data, the full regression and CI. Details: [J3.D.08 and J3.E validation on Lima](DEV-LINUX-VM.md#j3d08-and-j3e-validation-on-lima-2026-12-10).
  - **Lima record (2026-12-10).**
    - Revisions:
      - baseline d09c2a9;
      - candidate a9acc7c, a scratch commit of df54b2a plus the J3.D.08 fixes. Its code trees are `services` 794c6e0 and `scripts` e64f710, and a commit of the same code has the same trees.
    - Releases: `v0.3.0-j3e.1` (baseline), `v0.3.0-j3e.2` and `v0.3.0-j3e.3` (both from the candidate commit).
    - Host: macOS, Darwin 24.3.0, arm64.
    - Runtime provider: Lima (vz), Ubuntu 24.04.
    - Guests: `egresslab-j3e-lima` (baseline install, upgrade, faults) and `egresslab-j3e-lima2` (fresh candidate install), each with its own scratch controller context. Kernel 6.8.0-147-generic, arm64.
    - Release SHA-256: verified for all three releases and all 12 host and guest pairs. A wrong version, a wrong commit and a flipped byte were refused.
    - Results:
      - Fresh install: PASS, live, for both the baseline and the candidate, each with its own installer on a new guest.
      - Provisioning: PASS, live, for both. On the candidate guest, another controller key was refused and the same key reported `unchanged`.
      - Signed authorization: PASS, live. It was checked at first start, after a restart, after the upgrade, after the resume and after the reinstall, and on the candidate guest at first start and after a restart.
      - Cross-version upgrade: PASS, live. The runtime ID, controller key, vault key and data, stage IDs, trust and bindings, and journal were all unchanged. Each start had a new helper epoch, and the receipt named the candidate.
      - Interrupted installation: PASS, live. Kills after the transaction and after the helper; a resume.
      - Rollback: PASS, live. Twice, once with a broken candidate that `resume` refused.
      - Safe uninstall: PASS, live. Refused with the helper running and with a runtime process.
      - Interrupted uninstall: PASS, live. Kills after the marker, after one binary, after the scanner and after the receipt, each resumed.
      - Reinstallation: PASS, live. The vault was not initialized again, and the stage IDs were kept. `pair` was refused because the runtime was already activated, not by comparing keys; the key comparison was shown on the fresh candidate guest.
      - Data preservation: PASS, live. Byte for byte across nine uninstalls and nine reinstalls.
      - Regression suite: PASS, except the network-agent `-race` suite on Linux, which was not run. Both Go modules on macOS, with and without `-race`. The network-agent test binaries ran on the guest without `-race`. The Python suite ran as the user, root and uid 65534.
      - CI: df54b2a passed. The candidate has no CI run until it is committed.
    - Checklist (fault recovery): 18 of 21 PASS, live. Three are qualified:
      - a held reservation and another authority on resume were refused only with hand-made snapshots on the guest side, so they are not a host-side PASS;
      - "no re-pair with another key" on the reinstalled runtime was refused by its activated state; the key itself was refused live on the fresh candidate guest.
    - Remaining limitations:
      - Entry and Exit were throwaway configs, and no tunnel connected.
      - Closed afterwards (2026-12-10): a hold in a real journal behind `with-runtime-maintenance` (J4.A cohort A); the network-agent `-race` suite on Linux (12 packages passed); the temporaries a killed `install` leaves (fixed, below).
  - **WSL record (2026-12-10, J3.E.03).** Baseline `v0.3.0-j3ew.1` (d09c2a9), candidate `.2` and `.3` (284a060). Windows 11 host, WSL2 6.6.87.2, two new distros (`egresslab-j3e-wsl`, `egresslab-j3e-wsl2`) from copies of `egresslab-kernel`, each with its own scratch `APPDATA`. Throwaway Entry and Exit configs, no tunnel; the Ubuntu-22.04 helper stayed up and idle. Details: [J3.E WSL record](DEV-LINUX-VM.md#j3e-wsl-record-2026-12-10).
    - PASS, live: release verification (host and guest), fresh installs of `.1` and `.3`, provisioning (another key refused, the same key `unchanged`), signed authorization at each recorded start, the cross-version upgrade with the captured data and stage IDs unchanged, three interrupted upgrades (two rolled back, one of them after a refused resume; one resumed), safe uninstall, four interrupted uninstalls each resumed, and six uninstalls and six reinstalls with the captured guest data unchanged.
    - Findings, both fixed afterwards in the tree (uncommitted): the Windows CLI crashed in the Go runtime during `with-runtime-maintenance` (it gave the child its own stderr, most likely still on Go's I/O completion port; reproduced 8 of 8, none in 20 runs after the fix); a managed install of the release already installed did not repair a 0700 `/var/lib/egresslab` (now it does, live).
  - **J3 closure (owner decision, 2026-12-10).** J3's implementation scope and the Lima acceptance are done; cross-platform acceptance is not.
    - Fresh WSL installation: done (WSL record above).
    - Network-agent race tests on Linux: run (above).
    - A real journal hold behind `with-runtime-maintenance`: tested in J4.A.
    - Desktop authorization integration: moved to L.
    - Temporaries after an interrupted install: done (committed as 3742567). Every install, resume and rollback removes them, after the same safety checks as uninstall. An unsafe one now refuses every install, and after a commit leaves `cleanup_pending`. Tests: 4 new, 4 mutations caught; live on Lima, `rollback` and `resume` each removed the temporary a killed install left.

- **J4, crash safety and security hardening (started 2026-12-10).** No mechanism that exists is rewritten. Batches:
  - J4.A: helper crash, controller crash, orphan reservations.
  - J4.B: runtime lifecycle races and ownership.
  - J4.C: profile, endpoint and credential lifecycle. J4.C.01–02 committed by the owner as c5c275d; J4.C.03–07 committed by the owner as e0112e2, below.
  - J4.D: journal integrity and persistence. Committed by the owner as d5737c7; the macOS suite passed on 2026-12-11 ([macOS and Lima run](DEV-LINUX-VM.md#2026-12-11-lima-68-cohorts-and-j4-owner-checks-on-macos-at-6f4cb08)). Below.
  - J4.E: IPC, capability and traffic-window safety. Committed by the owner as 284a060, below; its CI passed every Linux and Windows job (the macOS jobs were cancelled before a step ran; at 6f4cb08 all 12 passed). At 284a060 both Go modules and the desktop checks passed on Windows locally, and both Go modules with `-race` and the Python suite on linux/amd64 ([J3.E WSL record](DEV-LINUX-VM.md#j3e-wsl-record-2026-12-10)).
  - J4.F: secret management and privilege boundaries. Committed by the owner as 55b5f77. Live checks on Lima on 2026-12-11 ([macOS and Lima run](DEV-LINUX-VM.md#2026-12-11-lima-68-cohorts-and-j4-owner-checks-on-macos-at-6f4cb08)): permissions, privileges and restart passed; the secret scan found the agent token in the environment of the controller's `limactl` and `ssh`, fixed in code on 2026-12-11 in K.I.01: every controller child gets an explicit environment without the controller's tokens; the live scan then passed for `limactl`, `ssh`, native `helperctl` and the maintenance child (`wsl.exe` not run, `security` inconclusive) ([J4 closing checks](DEV-LINUX-VM.md#2026-12-11-j4-closing-checks-and-j1-diagnostics-at-73908a1)). Then the locked Keychain passed its ten phases on a scratch-`HOME` keychain, not a disposable macOS account; whether that closes it is the owner's call ([J4 closing checks](DEV-LINUX-VM.md#2026-12-11-j4-closing-checks-and-j1-diagnostics-at-73908a1)). Below.
  - J4.G: an independent security review and the final regression. Committed by the owner as bca243c; 9 of 12 closing items since the owner checks of 2026-12-11, the rest are in the network engine's closing acceptance. Below. Carried from J4.B:
    - The maintenance receipt is read from the stdout of a command the operator chose. That is not cryptographic attestation: `maintenance.go` does not check which executable produced it. Documented in J4.G as a boundary: only the installer from the release's commit over the runtime's own transport.
    - Controllers and installers older than J4.B.05 do not know the fence. The release compatibility gate is documented and tested in J4.G; an older controller run outside the procedure is still not stopped.
  - Risks to address first:
    - P0: helper crash while streaming (J4.01) and recovery after a kernel reboot with a real hold (J4.02). Both are now live on Lima.
    - P1: a controller crash while serving (J4.03), now live on Lima.
    - P1: the race between `untrust-runtime` and `reserve-egress` (J4.04), fixed in J4.B.01–02.
    - P1: stale socket and kernel resources after a helper crash (J4.05), done in J4.B.03–04. A crash with a tunnel still needs a kernel restart.
    - P1: the host maintenance lock lost when the controller is killed (J4.06), done in J4.B.05 (committed as 160d5bd).
  - Crash recovery contract: a gone helper process, socket or name, an empty `ListLabs` or a silent VPN never proves a generation retired. Only the retirement proof or the reboot recovery proof does, and no TTL removes an orphan hold.
  - J4.A.01 (committed as 3742567; its CI run on Linux, Windows and macOS passed): `cmd/egresslab-controller-lab/maintenance_test.go` runs `with-runtime-maintenance` through the CLI with a real journal hold. The child, the test binary itself, must not run, and the hold must stay unchanged. After a normal release, the child runs and gets this runtime and authority.
    - The pasted test compared the whole authority, but the snapshot carries only its ID and key hash. The test compares those two fields.
    - The helper transport is fake.
  - **J4.A Lima record (2026-12-10).** Release `v0.3.0-j4a.1` from 6916010 on the new guest `egresslab-j4a`, with a scratch controller context, one CA-28 tunnel and public origins. Details: [J4.A crash safety on Lima](DEV-LINUX-VM.md#j4a-crash-safety-on-lima-2026-12-10).
    - Helper crash:
      - Established stream closed: PASS, live. curl ended within 0.25 s of the kill on an unthrottled stream. A throttled client still reads what was buffered before the kill.
      - New stream refused: PASS, live (SOCKS failure).
      - No direct-network fallback: PASS, live, against public origins only and without a packet capture. No request got an answer.
      - Durable hold kept: PASS, live.
      - Host maintenance refuses a real hold: PASS, live. The child did not run, and the journal was unchanged.
      - Recovery inventory confirmed: PASS, live. An orphan namespace, the underlay table and a stale socket were left. The scanner reports them and changes nothing.
    - Orphan reservation:
      - Same-boot restart does not release the hold: PASS, live (`INVALID_EGRESS_RELEASE`, `EGRESS_REVOCATION_UNCONFIRMED`).
      - Original epoch witness kept: PASS, live (ledger, and the signed intent's `original_helper_id`).
      - New kernel boot verified: PASS, live (four reboots, each with a new boot ID).
      - Signed `recover-egress`: PASS, live, four times.
      - Recovery journal commit valid: PASS, live. The journal grew and reads back, and the hold is gone.
      - Repeated recovery refused: PASS, live (`EGRESS_RESERVATION_NOT_FOUND`).
    - Controller crash (desktop sidecar):
      - Old listener gone: PASS, live.
      - Existing stream ended: PASS, live.
      - Hold unchanged: PASS, live.
      - `LISTENER_LOST` after reconcile: PASS, live.
      - No automatic release: PASS, live.
      - No automatic endpoint start: PASS, live.
    - 18 of 18 live. Qualified: no controlled origin, so A04 and A09 rest on public sites, and no packet capture for A09.
    - Findings:
      - A SIGKILLed helper leaves its namespace, underlay table and `helper.sock`. A graceful SIGTERM removes all three, even with a hold. This is the J4.05 evidence.
      - After a helper or controller crash, a slow client keeps receiving what was buffered in the relay chain. A client throttled to 50 kB/s was still receiving at the end of the 60 s watched. That no new upstream byte arrives is inferred from the unthrottled run (end within 0.25 s) and from the helper's log, which closed the stream 1 s after a controller kill.
      - The desktop keeps listener operations (`start_endpoint` and the like) in memory only, so a restarted sidecar lists none. That is by design, and nothing restarts from them.
    - Open: the same cohorts on WSL; a controlled origin.
  - **J4.B, runtime lifecycle and ownership (started 2026-12-10).** Steps:
    - J4.B.01: untrust against reserve;
    - J4.B.02: trust and binding revalidation at commit;
    - J4.B.03: stale socket recovery;
    - J4.B.04: orphan kernel resources;
    - J4.B.05: host maintenance interruption;
    - J4.B.06: lifecycle concurrency regression.
  - **J4.B.01–02, committed by the owner as 90ed973 (CI passed on Linux, Windows and macOS).** Reproduced first at 3742567 by two CLI tests: a `reserve-egress` committed its hold after an `untrust-runtime` that landed after the candidate, and `untrust-runtime` removed a runtime that held an address.
    - Commit guard:
      - `ReservationContext.RuntimeStateDir` is the controller's data folder, set by the three production call sites (reservations, monitored route preparation, route rebuild).
      - The shared commit, `reserveDurableEgressJournalForRuntime`, takes `runtimes.lock` inside the journal's exclusive lock, waiting at most 2 s.
      - It compares the runtime (provider, target, ID, key, trust time) and the binding (runtime, namespace, helper epoch, update time). Times are compared with `Equal`.
      - On any change it refuses: `RUNTIME_UNTRUSTED`, or `OWNERSHIP_MISMATCH` for a changed binding. Nothing is appended and nothing is prepared.
      - A workflow without an absolute folder is refused before any runtime call.
      - `reserveDurableEgressJournal` without the guard is left for storage tests only; no production path reaches it.
    - Untrust:
      - `UntrustRuntime` (CLI) and `UntrustUnusedRuntime` (desktop) change `runtimes.json` inside `WithRuntimeMaintenance`, i.e. under the journal's shared lock.
      - They refuse a held runtime with `RUNTIME_RESERVATION_HELD`. The desktop's existing code is now that one constant, and a definite refusal.
      - They also refuse a damaged journal, another controller key and a missing authority root.
      - With no authority ever initialized, they still untrust, checking again under `runtimes.lock` that it is absent.
      - The existing codes and messages are kept: `INVALID_REQUEST` for the CLI, `RUNTIME_UNTRUSTED` for the desktop, `RUNTIME_IN_USE`.
    - Error mapping: `ErrRuntimeStateBusy` gives `LAB_BUSY`.
    - The desktop controller now makes `EGRESSLAB_DATA_DIR` absolute, as the lab CLI already did.
    - Checklist, 24 of 24, in unit and process tests (fake transports; no runtime was used):
      - Runtime ownership, 8 of 8, with an unchanged control that commits: untrusted, key changed, target changed, untrusted and trusted again, binding removed, namespace changed, helper epoch changed, binding rewritten.
      - Reservation transaction, 7 of 7:
        - reserve first refuses the untrust, and untrust first refuses the reserve (CLI, control, and real processes);
        - no append on a mismatch (journal bytes compared);
        - no lease prepared;
        - a candidate that expires, or a context canceled, while the commit waits for `runtimes.lock` is refused;
        - a damaged journal is refused by both the commit and the untrust.
      - Lifecycle, 9 of 9:
        - single-hop (CLI and control), Double-hop, monitored route preparation, and route rebuild with and without preparation;
        - CLI untrust and desktop untrust of a held runtime refused, the latter also for a hold no binding owns;
        - no deadlock across 8 processes, and both orders seen;
        - neither lock held during a helper call (checked at the probe; the untrust lands after the candidate);
        - hold and journal bytes kept.
    - Also checked:
      - `runtimes.lock` is held up to the append.
      - A lock never released gives `LAB_BUSY`.
      - 11 mutations were all caught: the guard skipped, each comparison removed, the lock released before the check, a workflow without a folder, the untrust's journal check skipped, the error mapping, and the desktop's definite refusal.
    - Suites on macOS:
      - controller `go vet` for linux, windows and darwin;
      - `go test` and `go test -race` for the whole module;
      - the new concurrency tests at `-count=50`, with and without `-race`.
      - The lock tests ran on macOS; CI for 90ed973 then passed on Linux and Windows.
    - Limits:
      - The guard protects trust and binding within one controller data folder, and the holds of the shared per-user authority. Untrusting in one data folder revokes nothing in another.
      - The journal lock never waits. When a reserve and an untrust meet, the second may get `RESERVATION_BUSY` and must be retried.
      - A served CONNECT that meets a commit already failed during the commit's journal I/O. The commit now also waits for `runtimes.lock`. That wait is normally file I/O only, but a stuck `runtimes.json` writer can stretch the window to 2 s for every profile's CONNECTs.
      - A `verify-lab` of the same profile during a reservation rewrites the binding's time and so refuses that reservation (`OWNERSHIP_MISMATCH`). This is the guide's choice: refuse rather than compare fewer fields. A CLI test pins it.
      - A runtime destroyed while it holds an address could no longer be untrusted, nor its target trusted under a new runtime ID. Added on the owner's request (2026-12-10): `-approve abandon-runtime RUNTIME_ID`.
        - It runs under the same locks as untrust. It removes the runtime and its bindings, keeps the journal byte for byte, and prints the unbound profiles and the kept holds.
        - The target can then be trusted under a new ID.
        - The same runtime trusted again can still `release-egress` its holds; this is tested.
        - It refuses an unreadable journal, works on a runtime without holds, and checks no liveness.
        - Still open, and the owner's decision: it does not release anything. The IP stays held, and the profile can neither reserve nor be deleted. Releasing without a retirement or reboot proof would break the J4.A crash contract.
        - Older controllers would read a new journal record type as corruption, so nothing is written to the journal or to `runtimes.json` to mark the abandonment.
        - The desktop's `RUNTIME_RESERVATION_HELD` text now names the command. There is no desktop button.
      - `CreateLab`, `VerifyLab`, route recovery and host maintenance when the parent is killed: covered in J4.B.05–06 (below).
  - **J4.B.03–04, committed by the owner as a4aeb53 (CI passed).**
    - Socket recovery:
      - `sudo egresslab-helper recover-stale-socket --approve` holds the maintenance lock exclusively. Every helper holds it shared while it runs, so a running helper refuses it and no helper starts during it.
      - It verifies the installation as a managed start does: the receipt, the digests, the installed helper running it, and no interrupted install or uninstall.
      - It removes `/run/egresslab/helper.sock` only when the socket is safe (root-owned directories; a root-owned socket, mode `0660`, one link), no lab resource remains, a connection is refused (`ECONNREFUSED` only), and it is still the same inode.
      - The guide compared inodes with `os.SameFile` alone. On the guest's ext4, a socket deleted and created again got the same inode number, and the test caught it. The inode is now held open with `O_PATH`, so its number cannot be reused.
      - `syscall` lacks `O_PATH` on linux/amd64. Its value is one named constant, checked against `syscall.O_PATH` by an arm64 test.
      - The startup refusal names the command and keeps a manual route for a socket the command calls unsafe.
    - Kernel resources:
      - `egresslab-lab-recover -json` prints the inventory for a program: `inventory_empty`, `items`, `recovery_required`, and `activation_allowed` and `reservation_release_allowed`, which are always `false`.
      - It is read-only, refused with `-delete` (exit 2), prints nothing when the scan fails, and still honours `-require-empty`.
    - **CLI contract change:** `-delete` now exits 1 while any resource remains, even one kept on purpose (a WireGuard namespace, an underlay table, or the active lab of a running helper). It first removes what it safely can and rolls nothing back. The installer only uses `-require-empty`, so it is not affected.
    - The deletion rules are unchanged. A test was added for `egresslab_xd_*` tables, which the recovery tests had not named.
    - Checklist, 26 of 26:
      - Socket recovery, 12 of 12:
        - unit tests with real Unix sockets and real locks in a temporary root: symlink, regular file, owner, mode, links, directory, changed inode (deleted and recreated, or renamed over), cancellation, lab resources or a failed scan, receipt and installation checks;
        - permission error, full backlog and timeout are dial errors the tests inject;
        - stale, listening, absent and locked also live.
      - Kernel recovery, 8 of 8:
        - unit tests for JSON (empty, leftovers, failed or expired scan, `-delete` refused) and incomplete cleanup;
        - the existing recovery tests for unknown and WireGuard namespaces and underlay tables;
        - JSON, `-delete` and the WireGuard namespace also live.
      - Live, 6 of 6, on `egresslab-j4b` with CA-28: [J4.B.03–04 run](DEV-LINUX-VM.md#j4b0304-stale-socket-and-orphan-resources-on-lima-2026-12-10).
      - Live on WSL, no tunnel: socket recovery, the idle crash, and a crash with a lab but no tunnel through `-delete` (exit 0), socket recovery and a restart: [J4 checks on WSL](DEV-LINUX-VM.md#j4-checks-on-wsl-2026-12-10).
    - Suites:
      - network-agent `go vet` for linux (amd64 and arm64), darwin and windows;
      - `go test` on macOS;
      - in the guest: `go test` and `-race` for the whole module, on the tree before `O_PATH` became a constant;
      - the two changed `cmd` packages again on the final tree, with `-race` at `-count=50`.
      - Mutations: 14 of 14 helper and 8 of 8 lab-recover, all caught.
    - Limits:
      - The command trusts the maintenance lock. A helper that does not take it is not excluded: a legacy build, a root process outside EgressLab, or another mount namespace sharing the path.
      - A development build has no installation receipt and keeps the manual route.
      - A crash with a tunnel still needs a kernel restart. Neither the scanner nor socket recovery removes a WireGuard namespace or an underlay table, and the managed preflight refuses them first.
      - Tested on one arm64 Lima guest. On WSL (amd64), without a tunnel: [J4 checks on WSL](DEV-LINUX-VM.md#j4-checks-on-wsl-2026-12-10). A crash with a tunnel on WSL was not run.
  - **J4.B.05–06, done (committed by the owner as 160d5bd; its CI run passed).** The J4.C review accepted it: 25 of 25, 41 of 42 mutations, 6 of 6 live. Kept as decided: no TTL, no force-clear, no journal format change, no reuse of a sealed ID, no global lock. J4.B is closed; its two limits for J4.G are listed above. The host maintenance lock was lost with a killed controller (J4.06). It is now a durable fence that only the guest's own receipt clears.
    - Host fence:
      - `with-runtime-maintenance` publishes `runtime-maintenance.json` in the reservation authority's directory before the guest command starts. It holds a ticket: the maintenance ID, the runtime ID, the authority ID and the controller key's fingerprint.
      - Begin is refused while the runtime holds an address, or while any fence exists (one per authority). The fence has no TTL, and nothing clears it on its own.
      - It is read only under the journal lock, and strictly: size, no link, no unknown field, canonical bytes, this authority. A corrupt fence fails closed with `RUNTIME_MAINTENANCE_INVALID`.
      - While it exists, these are refused for that runtime with `RUNTIME_MAINTENANCE_PENDING`: every reserve commit (single-hop, double-hop, route rebuild), `untrust-runtime` and `abandon-runtime`. Other runtimes reserve as before.
      - Both codes are definite in the desktop, with English and Vietnamese text, and terminal for recovery.
      - The fence is cleared only under the exclusive journal lock, after a re-read, and only for the guest's receipt of exactly that ticket in state `sealed`.
        - The receipt is read from the guest command's stdout: one JSON value, at most 1 MiB, no unknown field.
        - A failed or silent command, or a forged, unsealed or extra output, keeps the fence. No receipt file is accepted.
      - `maintenance-status` reads the fence. `-approve resume-runtime-maintenance RUNTIME_ID COMMAND...` sends the pending ticket again. With no fence, or a fence for another runtime, it answers `RUNTIME_MAINTENANCE_NOT_PENDING`.
    - Guest, in `install-runtime.py`:
      - A ticket is required with the reservation snapshot. It must be well-formed, for this runtime, consistent with the snapshot's authority, and for the paired controller key.
      - It is checked under the maintenance lock, with the runtime processes, before any change.
      - The open ticket is pinned in `maintenance/pending.json`. A different unsealed ticket is refused, for review by hand.
      - Finishing seals `maintenance/completed/<id>.json`. That record is created once, never replaced and never deleted (4096 at most), and a sealed ticket is refused for any new command.
      - `seal-maintenance --reservations -` returns a sealed ticket's receipt without a lock and runs nothing. Otherwise it seals the pinned ticket on a stable runtime, and refuses an interrupted install or uninstall.
    - J4.B.06 races (no global lock was added):
      - `CreateLab` against untrust, rebind and `unbind_profile`, and `VerifyLab` against unbind, untrust and rebind: five labops tests. All passed without a code change, and mutants that drop the rechecks or the binding lock were caught.
      - Reserve against maintenance: the commit checks the fence under the journal lock, and Begin checks the holds under the same lock. In 40 concurrent rounds, both never won.
      - Recovery against maintenance: the route-rebuild admission honours the fence, and both fence codes stop a recovery (a test added after the live run).
      - Resume against rollback: the guest maintenance lock and the pinned ticket (Python tests).
      - Finalize against a delayed installer: the sealed record refuses the late command (Python tests, and live).
    - Checklist, 25 of 25 in scope:
      - Host fence, 6 of 6:
        - a hold refuses Begin;
        - the fence survives SIGKILL (subprocess test, and live);
        - it survives a restart (a new authority handle and a new process; simulated, not a host reboot);
        - concurrent Begins have one winner;
        - 13 corrupt cases fail closed;
        - another authority, key, version or runtime is refused.
      - Guest protection, 7 of 7: the helper start is refused during an install; a sealed ticket is not reusable; a delayed installer is refused; a guest crash keeps the fence; an interrupted install resumes or rolls back; an interrupted uninstall resumes; a receipt with the wrong identity is refused. All in Python or CLI tests, and live.
      - Reservation safety, 6 of 6, in unit and CLI tests: the reserve is refused; another runtime reserves; all three admission paths honour the fence; untrust and abandon are refused; the journal keeps its bytes; the holds are kept. Live only untrust, abandon and the journal hash, since no tunnel was used.
      - Live fault recovery, 6 of 6, on `egresslab-j4b-maintenance`: [J4.B.05–06 run](DEV-LINUX-VM.md#j4b0506-maintenance-fence-on-lima-2026-12-10).
      - On Windows and linux/amd64: the fence was created, resumed, sealed and cleared by the Windows CLI about 20 times in the [J3.E WSL record](DEV-LINUX-VM.md#j3e-wsl-record-2026-12-10), kills and refusals included.
    - Suites:
      - controller `go vet` for darwin, linux and windows, and `go test` on macOS;
      - `go test` and `-race` for the whole module in the guest;
      - the installer suites, 125 of 125, in the guest; one test added afterwards ran on macOS only.
      - CI's installer step now also runs `test_maintenance_runtime.py`. The CI checks were run locally: gofmt (one test file fixed), the acceptance hook build, and `go vet` for all six targets.
      - Mutations, 41 of 42 caught:
        - Go: 18 of 19, and 4 of 4 for the code mapping. The survivor, removing the fence size limit, is equivalent: an oversized fence also fails the canonical-bytes check.
        - Python: 19 of 19 on the final installer. One of them, `seal-maintenance` skipping the snapshot check, needed a new test.
    - Limits:
      - Compatibility boundary: a controller older than J4.B.05 does not read the fence, and an older installer ignores the ticket. Every controller and installer that uses the authority must be upgraded together, and older controllers must no longer be used. The journal format is unchanged, so nothing makes an old reader fail closed.
      - A lost guest leaves its fence until it is restored. The owner chose this on 2026-12-10, so there is no force-clear. Restore the guest from a disk backup that keeps `/etc/machine-id`, then resume against it (tested live with a `limactl clone`). Without a backup, the fence stays, and blocks every maintenance of the authority as well as untrust and abandon of that runtime.
      - On WSL (linux/amd64), the Windows controller opened and cleared 21 fences in the [J3.E WSL record](DEV-LINUX-VM.md#j3e-wsl-record-2026-12-10), with kills, resumes and seals, but no hold or reserve.
  - **J4.C.01–02, done (committed by the owner as c5c275d).** Profile deletion, stage residue and a metadata-only vault inventory.
    - J4.C.01, the deletion contract: deleting a profile, revoking its staged configs and releasing its address are three separate actions. None performs another, and there is no distributed delete transaction.
      - Delete is refused while the profile has an endpoint, a binding, an address hold or a recovery supervisor (unchanged).
      - The vault's legacy, Entry and Exit stages may remain after a delete. Reservation and helper epoch history are kept.
      - Nothing here is a secure erase.
      - Table: `docs/PRIVILEGED-HELPER.md`, "Data deletion contract".
    - J4.C.02, the inventory and the checked revocation:
      - `WireGuardStageReference{profile_id, role, stage_id}` and `Inventory()`, with the role `legacy`, `entry` or `exit`, sorted by profile then role. A closed vault is an error.
      - `sudo egresslab-helper vault-inventory`, offline, prints `{"stages":[...],"network_ready":false}`. It writes no key or vault data; only lock files may be created.
      - A corrupt vault, a missing key or another key is an error with nothing printed, never an empty list. The inventory never calls a stage an orphan.
      - `RevokeChecked(profileID, expected)` compares and saves under one vault lock, sharing `revokeLocked` with `Revoke`.
        - It refuses with `ErrWGStageChanged` when an entry, exit or legacy stage changed, or a stage is new or gone. It refuses a closed vault, and an empty or malformed set before locking.
        - A failed save keeps the stages and reports the error.
      - On the command line: `vault-revoke PROFILE_ID ROLE=STAGE_ID ...`. A malformed argument is a usage error, never the unchecked form.
      - Checked revocation stays offline: no helper IPC. Vault admin does not use `with-runtime-maintenance`. The installer protocol is unchanged.
    - Checklist, 19 of 19:
      - Inventory, 7 of 7: empty gives `[]` (and no data file); legacy named; entry and exit named; stable order across profiles; identifiers only (exactly three keys, no config text); a closed vault errors; a corrupt vault, missing key or another key errors with nothing printed.
      - Revocation, 6 of 6:
        - all of the named profile's stages go;
        - other profiles keep theirs;
        - a changed, partial or extra set is refused, including a restage racing the revoke (50 rounds), and no lock is released between the check and the revoke;
        - a failed save does not report success;
        - a reopen confirms;
        - a running helper blocks the offline commands.
      - Profile lifecycle, 6 of 6:
        - delete is refused with an endpoint (`TestDeleteProfileStoreRefusals`, and live);
        - with a binding or the recovery supervisor (`TestDeleteProfileRefusals`);
        - with a hold (`TestDeleteProfileWaitsForTheRouteToBeGone`);
        - the stage residue is listed after a delete (live);
        - no journal or epoch history change (live).
    - Live on `egresslab-j4c`: [J4.C.01–02 run](DEV-LINUX-VM.md#j4c0102-profile-deletion-and-stage-residue-on-lima-2026-12-10).
      - Three profiles and five test stages, through the sidecar.
      - Two profiles deleted, and the residue listed.
      - Stale sets refused with the vault file unchanged.
      - Checked revokes, then a reopen showed the control's two stage IDs unchanged.
      - The key, journal and ledger were unchanged, and the managed helper restarted.
    - Live on WSL: deleting a bound profile refused (`PROFILE_BOUND`), the vault refusals while the helper listens, and the offline inventory and a refused revoke: [J4 checks on WSL](DEV-LINUX-VM.md#j4-checks-on-wsl-2026-12-10).
    - Suites:
      - network-agent `go vet` for darwin, linux and windows, and `go test` on macOS;
      - `go test` and `-race` for the module in the guest;
      - the vault tests 20 times with `-race`.
      - Mutations, 19 of 19 caught, including the check and the revoke split into two lock sections. The 50-round race did not catch that one; a deterministic test now does (a reader queued behind the revoke must not run between them).
    - Limits:
      - The unchecked `vault-revoke PROFILE_ID` is still there. Retiring it is the owner's decision ("Waiting on the owner").
      - A stage whose profile is missing from one data folder may belong to another controller context. The operator checks before revoking.
      - The binding refusal ran live on WSL; the hold and supervisor refusals are tested in unit and CLI tests only.
      - On WSL (linux/amd64) only the refusals and the inventory ran; no revoke or delete succeeded there.

  - **J4.C.03–07, done (committed by the owner as e0112e2).** Stop, disconnect and release; endpoint races; credential rotation and cleanup; the full lifecycle acceptance.
    - J4.C.03: each lifecycle operation acts only on its own resource (table in `docs/ARCHITECTURE.md`, "Stop, disconnect and release").
      - A reservation takes the profile's binding lock before it reads anything and keeps it through the commit. Recovery, which holds that lock already, commits without taking it again.
      - `DeleteLabWithoutHold` reads the journal and deletes the lab under the same lock, refusing with `EGRESS_RESERVATION_HELD`. Desktop Disconnect and recovery's leftover cleanup use it; the lab CLI's `delete-lab` stays the administrator's raw delete.
    - J4.C.04: cross-process tests (a child test process holds or races for the endpoint's serving lock) for Start, Rotate, Delete and Update Port, a stop past its wait, and a killed listener. Each endpoint has its own lock: serving one does not delay another.
    - J4.C.05: an unsynced credential write maps to `STATE_UNCERTAIN` ("read them again") in a rotation and in a credentials read. Nothing rotates again on its own; the crypto is unchanged.
    - J4.C.06: `removeEndpointCredentialsRecord` removes a deleted endpoint's record under the credentials lock and syncs its folder. Its wrapper logs a failure (endpoint ID and kind, no path) and the delete stands. No automatic collection.
      - The desktop made a new controller key whenever none existed (older than J4.C). It now makes one only while no stored endpoint has a credential record, and otherwise refuses with `KEYS_UNAVAILABLE` (`TestACredentialsReadMakesNoReplacementKey`). A record left by a deleted endpoint does not count.
    - Checklist, 28 of 28 (the three J4.C.01–02 items as above):
      - Lifecycle, 6 of 6:
        - Stop Endpoint keeps the reservation (`TestListenEndpointServesItsHold`; live step 7);
        - Stop Profile releases nothing (`TestStartAndStopEveryEndpointOfAProfile`);
        - Disconnect releases before it deletes (`TestDisconnectReleasesThenDeletes`, `TestMonitoredRouteDisconnect`);
        - a failed retirement keeps the hold (`TestDisconnectNeverDeletesWithoutAConfirmedRelease`);
        - reserve and cleanup do not race (`TestReserveWaitsForTheBindingLock`, `TestLabCleanupWaitsForAReservation`, `TestReserveKeepsTheBindingUntilItCommits`, `TestRecoveryLeftoverHoldBetweenRetries`);
        - Unbind never releases (`TestUnbindRefusals`, `TestUnbindOnlyWhatHoldsNothing`).
      - Endpoint, 6 of 6: Start vs Delete, Start vs Rotate, Delete vs Rotate, Delete vs Update Port (`TestEndpoint*AcrossProcesses`, `TestServingAfterADeletionFindsItGone`, `TestRotationAfterADeletionFindsItGone`); a stop past its wait keeps the serving lock (`TestEndpointDeleteWaitsOutAStopThatOutlastedItsWait`, `TestEndpointServedByAnotherProcessIsKept`); a killed listener's lock is released by the OS (`TestEndpointDeletedOnceAKilledListenerIsGone`). Also `TestAServedEndpointDoesNotDelayAnother`.
      - Credentials, 8 of 8:
        - rotation only while stopped (`TestRotateCredentialsOnlyWhileStopped`; live 3 and 5);
        - the old credentials refused and the new accepted at the listener (`TestRotationRetiresTheOldCredentialsAtTheListener`; live 5);
        - they survive a restart, read by a new process, generated or custom (`TestRotatedCredentialsSurviveARestart`);
        - a signing failure keeps the record (`TestEndpointCredentialsRefusals`);
        - a failure before the replacement keeps it, and one after it is uncertain, generated or custom (`TestCredentialRotationDurability`, `TestFirstCredentialReadWhoseSyncFailed`, `TestUnsyncedCredentialsAreUncertain`);
        - a rotation without authentication is refused (`TestDesktopCreatesLoopbackEndpointWithoutAuthentication`).
      - Persistence, 5 of 5:
        - a deleted endpoint gets no record again (`TestDeleteEndpointForgetsItsCredentials`, `TestRotationAfterADeletionFindsItGone`);
        - an unsynced deletion keeps the credentials (`TestStoreKeepsTheNonceOfAnUnsyncedEndpointDeletion`);
        - a corrupt record fails closed (`TestADamagedRecordIsNeverReplacedByUse`);
        - a failed cleanup restores no endpoint (`TestARecordLeftByACrashRestoresNothing`, `TestDeletionLogsAnIncompleteCleanup`);
        - the credentials folder is synced after a removal (`TestCredentialRecordRemoval`).
    - Live on `egresslab-j4c`, one real tunnel (CA-28) and two SOCKS5 endpoints on one profile: [J4.C.03–07 run](DEV-LINUX-VM.md#j4c0307-full-lifecycle-on-lima-2026-12-10). All 12 steps passed on the second attempt; the first was stopped by a wrong check in the script, and its bail-out left no hold.
    - Suites: controller and network-agent `go vet`, `go test` and `go test -race` in the guest; the controller's on macOS too, with `go vet` for darwin, linux and windows. The cross-process and lock-order tests passed 20 times with `-race` on both. Mutants: 6 of 6 (J4.C.03), 15 of 15 (J4.C.04–06), 2 of 2 (the key guard).
    - Limits:
      - The cross-process tests passed on Windows locally at 284a060; Windows CI was not checked.
      - Revoking a stage is not a secure erase: the CA-28 config's ciphertext may remain on the guest's disk until the guest is deleted.
      - `endpoint-serving/` keeps an empty lock file per endpoint ever served, by design.

  - **J4.E, done (committed by the owner as 284a060).** IPC, capability and traffic-window safety. J4.D came separately afterwards (d5737c7), so no combined J4.D/E acceptance was run.
    - J4.E.01: one key scanner, `network-agent/internal/strictjson` (replaces `agent/json_unique_keys.go`; it scans keys only and copies no value, checked against the old walker on 20,000 random documents and 1.2 M fuzz inputs). It now also checks every helper IPC frame and helperctl's stdin. The controller's `RejectRepeatedKeys` now also checks helper replies, proxy-stream acks, agent replies, DoH answers and the maintenance receipt. `WriteFrame` reports a short write. No error carries the raw request, response or config.
    - J4.E.02: `StageWireGuardConfigV1` consumes its capability inside `commitAuthorization`. Consumes elsewhere were not moved (CreateLab, ConnectTunnel, the recovered generation, the proxy stream, the `AuthorizeCheck` dry run).
    - J4.E.03–04: regressions only, plus one fix. `adaptTrafficWindowError` (`cmd/egresslab-helper`) never reports an unconfirmed gate close as busy or too late, even when joined with one of them.
    - J4.E.05: `ConnectStage` and `ConnectRouteStage` wait for the topology lock within their context (`lockTopology`).
    - J4.E.06: desktop IPC and operation outcomes.
      - Changes run one at a time in the order read. One read while another had not ended is queued; if the session ends before its turn, it never starts and gets no reply. The supervisor fails its waiters when it closes stdin. A change ends its turn before its reply, so one sent after the last reply runs even at EOF.
      - The reader stops at EOF while waiting for a slot. A FIFO stdin is made non-blocking on Unix, so the reader can be stopped and joined.
      - `verify_egress` is mutating. A lost step record after a mutating step is `uncertain`/`STATE_UNCERTAIN` for every kind.
      - Departures from the guide: its unconditional context check after the mutation lock would drop a change read just before EOF (it broke `TestDesktopIPCAnswersWhatRunsAtEOF`), so only queued changes are dropped. `TestDesktopIPCRequestsTogether` now keeps its pipe open until every reply is in. Two older tests expected `failed` for a lost record after a mutating step and now expect `uncertain`: `TestUnrecordedStepStopsBeforeItRuns`, and `TestDoubleHopRecoveryCheckpointFailure`, whose new hold exists.
    - Checklist, 30 of 30:
      - IPC, 5 of 5:
        - repeated and case-folded keys (`strictjson` `TestRejectRepeatedKeys`, its differential and fuzz tests; `TestFrameRejectsBadInput`; the server's "repeated operation" and "operation in two cases"; helperctl `TestReadCapability`, `TestReadStageInput`, `TestProxyStreamModeRefusesBadCapability`; controller `TestAmbiguousHelperResponseIsNeverSuccess`, `TestProxyStreamTransport`, `TestAgentClientFailureModes`, `TestAgentDiscoveryRefusesRepeatedKeys`, `TestIsolatedResolver`, the maintenance receipt tests);
        - nested repeated keys (the same tests' nested cases);
        - oversized and malformed frames (`TestFrameRejectsBadInput`);
        - short write (`TestWriteFrameReportsAShortWrite`);
        - an invalid reply never becomes success (`TestAmbiguousResponseIsNeverSuccess`, `TestAmbiguousHelperResponseIsNeverSuccess`).
      - Authorization, 5 of 5:
        - expired and replayed capabilities (`TestStageConfigRefusesAnExpiredCapability`, `TestStageConfigCommitSeesTheSafetyState`, `TestVerifierConcurrentReplay`);
        - wrong intent, role and epoch (`TestStageConfigBindsTheRole`, `TestStageConfigRefusesACapabilityFromBeforeARestart`, `TestStageConfigRefusals`);
        - clock rollback (`TestClockRollbackCannotRestoreConsumedNonce`, `TestClockRollbackLiveNonceAndExpiry`);
        - nonce capacity (`TestVerifierCapacityAndExpiryPruning`);
        - stage authorization commit (`TestStageConfigCommitSeesTheSafetyState`; live import).
      - Generation, 4 of 4:
        - Single-hop contradiction (`TestGenerationChangeBeforeTheCandidateReservation`, `...TheLeasePreparation`, `...TheTrafficWindow`);
        - Double-hop contradiction (`TestRouteProbeGenerationInvalidatesEvidence`, `TestRouteGenerationChangeBeforeTheTrafficWindow`: no window, the lab faulted, one cleanup, `STATE_UNCERTAIN`);
        - a contradiction outlives backend errors and cleanup (`TestContradictionOutlivesBackendErrors`);
        - no false retirement proof (`requireNoRetirementProof` in every test after a lease preparation, Single-hop and Double-hop; before it, no retirement record exists).
      - Traffic window, 5 of 5:
        - expired health and a queued capability (`TestPreparedTrafficWindowRefusals` "renewal too close", `TestRouteProxyStreamHealthExpired`, `TestQueuedProxyRequestExpires`);
        - the 10 s element, the 9 s worker deadline and the 14 s minimum health (`TestManagedTrafficGateWindow` "timings of the element and the worker", `TestPreparedTrafficWindowRefusals`);
        - client cancellation (`TestManagedTrafficGateWindow` "a caller cancelled in the window still closes it": the gate is closed with its own context, no drift; `TestGlobalBlockCancelsAllWindows`, `TestProfileContainmentCancelsWindows`);
        - kernel gate timeout after a crash (`TestTrafficGateExpiresAfterItsOpenerIsKilledRealKernel`: gone 9.08 s after the kill, real kernel);
        - a failed cleanup fails closed (`TestPreparedTrafficWindowFaults`, `TestAdaptTrafficWindowError`);
        - profile isolation (`TestMultiProfileConcurrentWindowsAndRelease`, `TestManagedTunnelRegistryRealKernel`).
      - Locking, 3 of 3:
        - a context-bounded topology wait (`TestConnectStageGivesUpTheTopologyWaitWithItsContext`, `TestConnectRouteStageGivesUpTheTopologyWaitWithItsContext`);
        - no change after a cancelled admission (the same tests: no `ip` command, tables unchanged; `TestDesktopIPCDropsAChangeQueuedAtTheEnd`);
        - no new deadlock or starvation (`TestCancelledCleanupReopensGuards`; 20 `-race` rounds of the window, gate and lock tests in the guest). The lock order is unchanged: cleanup already took the same wait.
      - Desktop IPC, 4 of 4:
        - reader shutdown (`TestDesktopReaderLeavesAFullQueueWhenTheSessionEnds`, `TestDesktopIPCStopsAReaderItCanInterrupt`, `TestDesktopInputStopsAnInheritedPipe`);
        - queued change cancellation (`TestDesktopIPCDropsAChangeQueuedAtTheEnd`, `TestADesktopChangeIsQueuedOnlyBehindOneNotEnded`, `TestDesktopIPCAnswersAChangeSentAfterTheLastReplyAtEOF`, `TestDesktopIPCRunsChangesInTheOrderRead`);
        - a probe fault is `uncertain` (`TestAProbeFailureAfterTheTunnelIsClassifiedByItsCode`);
        - a lost step record is `uncertain` (`TestALostRecordAfterAMutatingStepIsUncertain`, `TestALostRecoveryRecordAfterAMutatingStepIsUncertain`).
      - Final suites, 4 of 4:
        - macOS and Linux suites, and the race detector: passed on the final tree, package by package in the guest (two wall-clock tests failed once there, see the run);
        - live kernel fault acceptance: [J4.E run](DEV-LINUX-VM.md#j4e-ipc-capability-and-traffic-window-safety-on-lima-2026-12-10);
        - Windows CI: passed at 284a060 (controller, network-agent and the Rust supervisor).
    - Mutants: 33 of 33 on macOS and 3 of 3 Linux-only, each against the tests named for it.
    - Limits:
      - The live crash run shows the stream cut and the fail-closed endpoint. The relay dies with the helper, so it does not show the gate's expiry: the real-kernel test does.
      - The public `Preflight` still waits for the topology lock without a context. Deferred to M, refactoring (P3, J4.G).
      - `GenerationRetired == false` in labops (`route_rebuild.go:233`, `recovery.go:334`) has no direct test. Tested in J4.G, below.
      - The desktop IPC reader is joined only on Unix FIFOs.
      - After a helper crash, the endpoint read `listening` with no error code 31 s later. New requests still failed closed.

  - **J4.F, committed by the owner as 55b5f77; live acceptance open.** Secret management and privilege boundaries. Cryptography, vault, IPC and the privilege split are unchanged. Trust boundary: [ARCHITECTURE.md](ARCHITECTURE.md#trust-boundary-j4f-j4g).
    - J4.F.01, secrets in logs and errors:
      - A failed desktop operation, submitted or recovery, logs only its ID, kind, status, step and code (`desktop/operation_log.go`).
      - A helper call that sent input (a config, a capability) drops helperctl's stderr from its error. Keychain read errors drop `security`'s stderr. The endpoint-create JSON error is a fixed message: the decoder quoted the request, a password included.
      - Read and left as they are: helperctl's input refusals, the helper's staging log and refusals (fixed messages, line numbers only), desktop diagnostics, operation and event records.
    - J4.F.02, the controller key:
      - The desktop makes a missing key only while there is no credential record of a current authenticated endpoint, no trusted runtime, and no authority marker, journal or maintenance fence (since J4.D) at the default root (`desktop/endpoint_key.go`). Otherwise it answers `KEYS_UNAVAILABLE`. `init-key` makes a new key explicitly; it does not restore what the old one made. A request that finds the key made meanwhile reads it.
      - File and DPAPI keys are hard-linked to their name only after a temporary file is synced, then read back (`keystore/publish.go`). An existing or damaged key is never replaced. A filesystem without hard links (FAT32, exFAT) cannot make a key.
      - The Keychain backend is unchanged.
    - J4.F.03: the Unix key opens with `O_NOFOLLOW|O_NONBLOCK` and is checked through its handle. A Windows key directory (not its parents) that is a reparse point is refused by its attribute. The real data directory's attributes show a plain directory; the real key was not opened. No Windows ACL check: DPAPI binds the key to the account.
    - J4.F.04: `egresslab-proxy-dial` and `egresslab-probe` use the agent's worker check, moved to the small package `internal/procstatus`. Proxy-dial's own parser ignored the saved and filesystem IDs, and accepted a saved UID 0 in the new test. Linking all of `internal/agent` instead grew proxy-dial from 2.8 to 3.8 MB and each start, one per CONNECT, by 0.3–0.8 ms (log 15); with `procstatus` it is 4 KB larger than before and starts within noise (log 17).
    - J4.F.05:
      - `limactl` is looked up only at `/opt/homebrew/bin` and `/usr/local/bin`, never on `PATH`. The resolved file must be a regular executable owned by root or the user, writable by neither group nor others. Its directories must have the same owners and must not be world-writable unless sticky. A group-writable directory is allowed (Intel Homebrew), so a member of that group can swap the file between the check and the exec. Off Unix, Lima is unavailable.
      - A guest system tool is checked entry by entry along its path, links and `..` resolved as the kernel does: root-owned, nothing writable by group or others (sticky excepted). One refused is an error, not a reason to look further. The path is returned as found. On egresslab-kernel, `ip`, `nft`, `wg`, `nsenter`, `setpriv`, `cat`, `ss` and `sysctl` are all present and pass, as root and as uid 65534 (`TestSystemToolsHereAreTrusted`, logs 14 and 20).
      - Every system tool the helper runs gets only `PATH`, `LANG=C` and `LC_ALL=C` (`systemCommand`). The VPN lab's probe also keeps `SSL_CERT_FILE` and `SSL_CERT_DIR`. The probe and dial workers keep their own fixed lists. Test stubs that read values from the environment now carry them in their text.
    - J4.F.06, audits (2026-12-10):
      - Go: `go mod verify` and govulncheck 1.10.0 (DB 2026-12-04), both modules, windows, linux and darwin. No dependency besides the standard library; no vulnerability at go1.26.11.
      - Rust: cargo-audit 0.23.0 (DB 2026-12-10, 482 lock entries). `serde_json` 1.0.154 had RUSTSEC-2026-0649, -0650 and -0659; bumped to 1.0.157, the only lockfile change, and the audit then finds no vulnerability. fmt, clippy `-D warnings` and the 43 Rust tests pass against a rebuilt sidecar (log 19). Warnings: `chrono` and `proc-macro-error` unmaintained, `glib` 0.18.5 unsound (Linux, through Tauri), five yanked versions.
      - Frontend: yarn 1.22.22 `audit`. No advisory in the 5 runtime packages. Dev: 5 in `@sveltejs/kit` 2.70.4 and `cookie` 0.6.0 (1 high, 1 moderate, 3 low), all in server features the static build lacks (form actions, remote functions, prerendered headers, cookies); not upgraded.
    - J4.F.07, acceptance, 28 of 33 (two closed in J4.G):
      - Secrets, 5 of 5: a private key in an error and a submitted config (`TestFailedOperationsLogNoErrorText`), a capability (`TestCommandTransportFailures` "echo-crash"), a password (`TestDesktopCreatesEndpointsWithRandomAndCustomCredentials`), a token an agent echoes (`TestAgentDiscoveryDoesNotReflectToken`, J4.G).
      - Key safety, 5 of 6: missing, damaged, concurrent, interrupted (leftover temporaries and links), never overwritten (`publish_test.go`, `TestACredentialsReadMakesNoReplacementKey`, `TestACredentialsReadAfterAConcurrentKey`). Open: a locked Keychain. No kill mid-write is injected.
      - Filesystem, 5 of 5: links and junctions, ownership, permissions, oversized files, a FIFO swapped in after the check (`TestFileKeyStoreRefusesAFIFOSwappedIn`, J4.G, Linux).
      - Privilege, 5 of 5, for the managed probe and proxy-dial workers: root and capability sets and `no_new_privs` (`TestCheckDroppedWorker`), supplementary groups (the probe runner tests), saved and filesystem IDs (`TestDialRefusesASavedOrFilesystemRootID`).
      - Executables, 4 of 4: `TestResolveLimactl*`, `TestFindExecutable*`, the real tools on egresslab-kernel. Homebrew's layout was not run.
      - Trust and dependencies, 4 of 4: the Go, Rust and frontend audits run (findings above), and the trust boundary written.
      - Live, 0 of 4: no Lima host here, and a tunnel on WSL is not approved.
    - Suites: both Go modules, vet on three OSes and tests on Windows; on linux/amd64 vet, tests and `-race`, the new checks also as uid 65534 with no groups. The real-kernel tests stay gated off there (egresslab-kernel shares its kernel with Ubuntu-22.04), so the fixed environment has unit evidence only, and the two rewritten real-kernel stubs have not run. `limactl` lookup is vetted for darwin, not run on a Mac. `labops`, unchanged here, failed twice on Linux (a candidate refusal and a timing bound, with clock steps meanwhile), then passed two plain runs and one with `-race`. Logs: `C:\EgressLabAcceptance\j4f-20261210`.
    - Mutants: 13 of 13, the Linux-only two in logs 03 and 09. The real `%APPDATA%\EgressLab` holds the same 48 files and hashes as before.
    - Codex, three passes. Fixed: the endpoint JSON error, the concurrent key read, the reparse attribute, the link walk and `..`, a group-writable `limactl`, the VPN lab's environment and roots, and an existing test the new lookup broke. Left:
      - A token in an operator's own `--probe-url` can reach the VPN lab's stderr.
      - A helper's free-form failure text reaches the error; the stock helper's are fixed.
      - An agent could reflect its own token into a discovery error. Fixed in J4.G.
      - A key published before a failed directory sync or read-back stays, and the error is returned.
      - A new data directory's parents are not synced (as before).
      - Per call site, nothing tests that a tool runs through `systemCommand`.
      - Recovery and endpoint-lifecycle logs keep the engine's error text: labops' fixed messages, and helper stderr only from calls given no input. As codes alone they would read `INTERNAL` for a wrong recovered address.
    - For the owner to test:
      - Live acceptance, the 4 open items, on a disposable Lima guest or a WSL distro made for it. Isolate the host: a scratch `EGRESSLAB_DATA_DIR` and user config root (`APPDATA` on Windows, `XDG_CONFIG_HOME` on Linux, a disposable account on macOS), so the real authority is never used. Install this tree's helper and workers there first. Then:
        1. Provision and start the helper, trust the runtime, initialize the scratch authority, and set a disposable `EGRESSLAB_AGENT_TOKEN`.
        2. Import a config of an authorized test peer; its private key is the scan marker. Never print it.
        3. Run one tunnel and start an endpoint. While both are up, run a probe, an authenticated CONNECT and agent discovery.
        4. Stop the endpoint, rotate its credentials, and record the endpoint and its new credentials. Disconnect and restart the controller.
      - What to check:
        - Guest permissions: in `services/network-agent`, `go test -count=1 -run '^TestSystemToolsHereAreTrusted$' ./internal/agent` passes with all 8 tools present in `/usr/sbin`, `/usr/bin`, `/sbin` or `/bin`. The helper starts.
        - Worker privileges: the probe and the CONNECT succeed, with no `WORKER_PRIVILEGE_CHECK_FAILED`. Each worker runs only if its own check passes.
        - Secret scan: the private key, the endpoint password and the agent token appear nowhere in the controller log, the helper journal and staging log, diagnostics or operation history. None appears in the arguments or environments of processes not meant to hold them, such as the helper's and workers' children.
        - Restart: the same key loads, its fingerprint matching the authority marker. The endpoint and its rotated credentials are as recorded.
      - Real-kernel tests, as root, in a disposable Linux VM with no other lab on its kernel (not a WSL distro beside Ubuntu-22.04), with `ip`, `nft`, `wg`, `nsenter`, `setpriv` and `ss` installed. In `services/network-agent`: `EGRESSLAB_TEST_REAL_KERNEL=1 go test -count=1 ./internal/agent`. Both rewritten stubs, in `TestNetNSRollbackAfterAttachRealKernel` and `TestNetNSRetirementRealKernel`, run through `systemCommand`.
      - On a Mac with Homebrew: in `services/controller`, `go test -count=1 -run Limactl ./internal/labruntime`. Then a known Lima instance appears in the desktop's runtime list.
    - Run on 2026-12-11 on Lima and the Mac ([macOS and Lima run](DEV-LINUX-VM.md#2026-12-11-lima-68-cohorts-and-j4-owner-checks-on-macos-at-6f4cb08)):
      - passed: the real-kernel tests (492, both stubs), guest permissions, worker privileges, restart, and the `limactl` tests with the runtime list;
      - the secret scan found nothing in logs, replies, data, the guest's files and journal, or the guest's processes. The agent token is in the environment of the controller's `limactl` and `ssh` on the Mac: `labruntime` passes them its whole environment (and `wsl.exe` and a native `helperctl` the same way). Not fixed then; fixed in code on 2026-12-11 in K.I.01: every controller child gets an explicit environment without the controller's tokens; live recheck pending;
      - three `TestFindExecutable*` tests fail under a umask of `0002` (Ubuntu's default in `limactl shell`): their temporary directories are group-writable;
      - open then: the locked Keychain; later the locked Keychain passed its ten phases on a scratch-`HOME` keychain, not a disposable macOS account; whether that closes it is the owner's call ([J4 closing checks](DEV-LINUX-VM.md#2026-12-11-j4-closing-checks-and-j1-diagnostics-at-73908a1)).
      - Locked storage, in a disposable macOS account: open **Credentials** for an authenticated test endpoint, lock the login Keychain, and open it again. Expect `KEYS_UNAVAILABLE` and no `security` output.

  - **J4.D, committed by the owner as d5737c7; macOS suite open.** Journal integrity and persistence. Journal V2, the locks and the recovery architecture are unchanged; no compaction. Contract: [ARCHITECTURE.md](ARCHITECTURE.md#journal-recovery-contract-j4d); evidence: [VERIFICATION.md](VERIFICATION.md#journal-integrity-and-persistence-j4d-2026-12-10-windows-and-wsl).
    - J4.D.01: every cut inside a hold or release frame is corrupt, with no partial registry. A cut on a frame boundary is a valid prefix (`reservation_journal_torn_test.go`).
    - J4.D.02: `appendJournalFrame` takes a small `journalAppender`, so tests inject short writes and failed syncs. A short write, with or without an error, is uncertain and leaves exactly the bytes written; a full frame whose sync fails is uncertain and in force. These tests call the append, not the whole transaction (`reservation_journal_fault_test.go`).
    - J4.D.03: child processes released by a stdin barrier. One hold per profile, distinct owners all hold, readers never see part of a frame, three initializers make one authority, a committed hold or release outlives a killed controller (`reservation_contention_process_test.go`). The unlock wait takes the marker and journal locks exclusive and, on Windows, unlocks them before closing.
    - J4.D.04: replay keeps released IDs and owners, a frame reusing either is corrupt, and a new owner of a released address is granted (`reservation_history_test.go`).
    - J4.D.05:
      - A maintenance fence counts as authority state: with the marker and journal gone, the authority is not absent, `init-reservations` refuses, the desktop makes no key, and profile deletion, untrust and abandon refuse.
      - `readMaintenanceFence` flushes the fence and syncs the authority directory after validating it. If either fails, resume, status, a reservation and finish refuse (`runtime_maintenance_durability_test.go`).
      - The installer flushes the completed-records, maintenance and state directories before it returns a sealed receipt, before a seal unpins its ticket, and before it replaces a sealed ticket's pin. The pin and the state directory go beyond the guide.
    - J4.D.06: no operation repairs a torn journal or changes its bytes. Each failed guest run and resume, which runs the guest again, leaves the host journal unchanged, with a fake guest. Contract written.
    - J4.D.07, acceptance, 31 of 31: D.01–D.06 26 of 26, new tests with the existing ones listed in VERIFICATION; the Linux suite with `-race`, Windows native locking, crash and mutation tests; the macOS suite (2026-12-11, [macOS and Lima run](DEV-LINUX-VM.md#2026-12-11-lima-68-cohorts-and-j4-owner-checks-on-macos-at-6f4cb08)).
    - Suites: vet on three OSes; tests on Windows; on linux/amd64 (egresslab-kernel) vet, tests and `-race`. The guide's `-count=20` regression and one over the new tests, on both. The 132 installer tests on Python 3.10.
    - Mutants: 12 of 12 Go (log 03), 5 of 5 installer (log 04), in `C:\EgressLabAcceptance\j4d-20261210\logs`. The real `%APPDATA%\EgressLab` holds the same 48 files and hashes as before.
    - Codex, two passes. Fixed: a sealed pin replaced before its record was flushed; the `maintenance/` name; the unlock probe's shared locks; tests that could pass without their claim (a release appending nothing or one byte, any error accepted, finish missing, a short write cut back, a retired owner under a new ID, the fence-only callers, a resume that skips the guest); two doc sentences. Left:
      - While a fence is pending, its sync adds a failure point to every reservation, other runtimes' too; the guide requires it.
      - The fence's own `file.Sync()` has no fault test, and the sync injection counts calls.
      - The reader and writer barrier does not force an overlap.
      - The kill test reopens the authority, which flushes the journal: a missing writer-side flush needs a power loss to show.
      - No real installer rollback ran against a host journal.
      - Windows has no directory flush.
    - For the owner to test, on a Mac, in `services/controller`: `go vet ./...`, `go test -count=1 ./...`, `go test -race -count=1 ./...`, and `go test -count=20 ./internal/control -run 'TestReservation|TestJournal|TestMaintenance|TestConcurrentMaintenance|TestReserveAndMaintenance'`. The dangling-fence case runs there too.

  - **J4.G, committed by the owner as bca243c; 9 of 12 closing items (2026-12-11).** Independent review and final regression. The guide's review found no new P0; no new mechanism. Limits: the trust boundary in [ARCHITECTURE.md](ARCHITECTURE.md#trust-boundary-j4f-j4g); evidence: [VERIFICATION.md](VERIFICATION.md#security-review-and-final-regression-j4g-2026-12-10-windows-and-wsl).
    - Release compatibility gate (docs; the tests already existed), in "Maintenance fence and receipt" in [DEV-LINUX-VM.md](DEV-LINUX-VM.md#maintenance-fence-and-receipt): one verified release for the controller, sidecar, installer and helper; no going back past the fence; no journal rollback; no clone with the same machine ID running beside its runtime. The three upgrade directions were already tested: an older controller's snapshot without a ticket (`TicketTests`), an installer that returns no sealed receipt (`TestMaintenanceFenceNeedsTheGuestReceipt`), an older candidate (`test_downgrade_refused`). An older controller run outside the procedure is not stopped.
    - Maintenance receipt: matched to its ticket, not signed. `install-runtime.py` comes from the release's commit; `SHA256SUMS` does not cover it. Documented; no protocol change.
    - Token reflection: an agent's error code is reported only if the agent sends it (an allowlist from its `writeError` calls), else `HTTP <status>`. A discovered field equal to the token is dropped too, beyond the guide's error code (`TestAgentDiscoveryDoesNotReflectToken`).
    - Retirement: single-hop recovery stops on a release without a retired generation, an uncertain outcome, and a receipt not retired, of another generation or reservation, or lost: no attempt, lab, hold or route (`TestRecoveryStopsWithoutAConfirmedRetirement`). The route rebuild stops the same way, and on a durable release left unconfirmed after the retirement (`TestRouteRebuildControlledAttempt`). Its own check (`route_rebuild.go:233`) cannot be reached, since the authority refuses those receipts before it writes. No implementation changed.
    - FIFO: a FIFO swapped in between the key's check and its open is refused without blocking (`TestFileKeyStoreRefusesAFIFOSwappedIn`, Linux), through a test hook in `keystore/file_unix.go`.
    - P3, deferred: the clipboard's check-then-clear to L, and `Preflight`'s lock wait without a context to M.
    - Closing items, 9 of 12: the J4.F token and FIFO regressions, the release compatibility gate, the retirement regression; on 2026-12-11 the J4.D macOS suite, CI on the last commit (6f4cb08, 12 of 12), and three live J4.F checks (permissions, privileges, restart; [macOS and Lima run](DEV-LINUX-VM.md#2026-12-11-lima-68-cohorts-and-j4-owner-checks-on-macos-at-6f4cb08)). Open: the J4.F secret scan (the agent token reached the controller's `limactl` and `ssh`; fixed in code on 2026-12-11 in K.I.01: every controller child gets an explicit environment without the controller's tokens; the live scan then passed for `limactl`, `ssh`, native `helperctl` and the maintenance child (`wsl.exe` not run, `security` inconclusive) ([J4 closing checks](DEV-LINUX-VM.md#2026-12-11-j4-closing-checks-and-j1-diagnostics-at-73908a1))), the locked Keychain (the locked Keychain passed its ten phases on a scratch-`HOME` keychain, not a disposable macOS account; whether that closes it is the owner's call ([J4 closing checks](DEV-LINUX-VM.md#2026-12-11-j4-closing-checks-and-j1-diagnostics-at-73908a1))), an independent review.
    - Final regression: on Windows, both Go modules (`go mod verify`, vet on three OSes, tests) and the desktop (format, check, 546 tests, build, sidecar, `cargo fmt`, clippy, 43 Rust tests); on linux/amd64 (egresslab-kernel), both modules with `-race` and 147 Python tests. The WSL clock stepped 36–44 times an hour: `TestServeEndpointBusyLimitRestartsAfterARead` (an expired admission, 1 of 50; 50 of 50 on Windows) and an agent probe test under `-race` (`WALL_CLOCK_STEPPED`) each failed once and passed on rerun. Neither touches the J4.G changes. Logs in `C:\EgressLabAcceptance\j4g-20261210\logs`.
    - Mutants: 4 of 5 Go (log 07): the error code, any field, another case, recovery's own check. The rebuild's check survives, as expected. Dropping `O_NONBLOCK` blocks the FIFO test on Linux (log 03).
    - Review: Codex was out of credits, so an independent agent reviewed instead. Fixed: the token in another case, a recovery row that passed without its check, the helper rows now pin their refusal, the FIFO's refusal reason, a missing build tag. Left:
      - A token split across fields, or a 40-character piece of it as a check key: only a hostile agent, which holds the token anyway.
      - The rebuild's own check is reachable only if the authority stops validating receipts.

- **Network engine closing acceptance: J1, J2, J5 (started 2026-12-10), 0 of 20.** Acceptance, evidence and fixes for reproduced defects only; no new function and no J4 implementation work. Procedures: [J1](DEV-LINUX-VM.md#j1-windows-and-wsl-compatibility-acceptance), [J2 and the stable soak](DEV-LINUX-VM.md#j2-performance-capacity-churn-and-soak), [J5 faults](DEV-LINUX-VM.md#j5-final-fault-and-isolation-acceptance).
  - Release candidate: bca243c. Its own CI run passed every Linux and Windows job; its macOS jobs were cancelled before a runner took them. HEAD has since moved to 6f4cb08, which changes docs only (no other file differs), and its CI passed 12 of 12 (2026-12-11). A clean clone in `C:\EgressLabAcceptance\rc-bca243c\src` built the runtime, the controllers and the sidecar with Go 1.26.11, all `vcs.modified=false`; hashes in its `logs\03-rc-hashes.txt`. Long runs use that clone's scripts.
  - At the RC on WSL 6.6.87.2 (egresslab-kernel, 12 CPUs): both Go modules passed `go mod verify`, vet, tests and `-race`. The cohort binaries (race `agent.test`, probe) are built once in `/root/egresslab-acceptance/rc-bca243c/build`.
  - J4, open: the agent token in the environment of the controller's children (J4.F secret scan; fixed in code on 2026-12-11 in K.I.01: every controller child gets an explicit environment without the controller's tokens; the live scan then passed for `limactl`, `ssh`, native `helperctl` and the maintenance child (`wsl.exe` not run, `security` inconclusive) ([J4 closing checks](DEV-LINUX-VM.md#2026-12-11-j4-closing-checks-and-j1-diagnostics-at-73908a1))); the locked Keychain (the locked Keychain passed its ten phases on a scratch-`HOME` keychain, not a disposable macOS account; whether that closes it is the owner's call ([J4 closing checks](DEV-LINUX-VM.md#2026-12-11-j4-closing-checks-and-j1-diagnostics-at-73908a1))); an independent review. The macOS journal suite, final CI and the other J4.F live checks passed on 2026-12-11.
  - J1:
    - Lima 6.8 rerun on 2026-12-11 at `73908a1` plus the J1 step trace, on the fresh guest `egresslab-kj`: idle 10/10 and loaded 10/10, both passed, no clock change ([J4 closing checks and J1 diagnostics](DEV-LINUX-VM.md#2026-12-11-j4-closing-checks-and-j1-diagnostics-at-73908a1)). The owner decides whether this closes the item.
    - Lima 6.8 at 6f4cb08 (the RC's code), 2026-12-11: idle 8/10 and loaded 8/10, both failed, after the guest clock setup and with no clock step during them ([macOS and Lima run](DEV-LINUX-VM.md#2026-12-11-lima-68-cohorts-and-j4-owner-checks-on-macos-at-6f4cb08)). All four failures are in the mixed-traffic subtest: a route-selection readback, the namespace process inventory twice, an `ip` `sysctl` past its 5 s. A control with c5bd831's binaries in the same guest failed that subtest twice in idle (two other readbacks) and passed loaded: the guest is the first suspect, and 16/20 against 18/20 does not show a regression. The item stays open.
    - WSL 6.6: loaded and idle passed 10/10 at the RC (2026-12-11, [results](DEV-LINUX-VM.md#2026-12-11-wsl-66-cohorts-at-bca243c)), but the clock stepped during idle; the item closes with an idle rerun under a still clock.
    - WSL 5.15: `BLOCKED_ENVIRONMENT`. WSL 2.6.3 ships 6.6 only, and a kernel swap needs `wsl --shutdown`. WSL 6.6 does not stand in for it.
    - Native Windows walkthrough: checks 1–20 passed at the RC, cleanup after the soaks (2026-12-11, [results](DEV-LINUX-VM.md#2026-12-11-native-windows-walkthrough-at-bca243c)). Native macOS: the owner. Installer bundles and signing stay in N.
  - J2, all four items blocked here: the controlled origin is the owner's VPS, no `EGRESSLAB_BENCH_*` is set in this environment, and whether the origin still runs is unknown.
  - J5:
    - Single-hop and Double-hop 24-hour soaks, one after the other with the two configs: the first Single-hop run failed at round 96 of 720: one ifconfig.co request through the CA tunnel timed out at 30 s while its egress monitor stayed healthy, and the procedure allows no failure. Rerun pending.
    - Final isolation and fault regression: 8 of 13 passed and 1 partial at the RC ([results](DEV-LINUX-VM.md#2026-12-11-j5-at-bca243c)); egress IP change by fixtures only; helper crash waits for the owner; kernel reboot `BLOCKED_ENVIRONMENT`; final cleanup after the soaks.
    - Live mixed topology, 4 and 8 tunnels: `BLOCKED_ENVIRONMENT`, with three, four and eight configs needed and two available.
    - Final cleanup and evidence: open.

- **J2 performance acceptance.** Use the single-profile Double-hop load and soak modes
  for two authorized VPN configs on an interface-6 runtime. Controlled-origin capacity,
  strict churn and the 24-hour runs remain acceptance gates. [J2 procedure](DEV-LINUX-VM.md#j2-performance-capacity-churn-and-soak)
- **Order after J (2026-12-10):** K transport extensions and obfuscation, L desktop application, M refactoring, N release (packaging, signing, provenance).
- **Batch K, transport extensions and obfuscation (planned 2026-12-10).** K.A to K.I, 54 steps, the proposed fixed scope; K.A comes first. Plan, adapter contract and decisions: [TRANSPORT-EXTENSIONS.md](TRANSPORT-EXTENSIONS.md#batch-k). It takes over steps O01 to O06 below.
  - First version: the entry hop, one implementation, at most two hops. Four routes: single and double hop, each direct or with a transport on its first hop.
  - K.A recorded (2026-12-11; research and docs only). The extension points were checked against 4468bfc, and the upstream claims against their sources. wstunnel is the first adapter, conditionally, on the entry hop in the VM runtime (placement A). Nothing is implemented, run or accepted.
    - A local relay collides with the endpoint policy (loopback refused), MTU derivation, the entry and exit server check and peer pinning; K.B to K.E settle these.
    - Open: the release tag and dependency audit, the relay server, ProtonVPN behind a relay, which network conditions matter, the exit transport, the relay's own pin (UID or mark), benchmarks.
  - K.B implemented (2026-12-11): the network agent's internal `transport` package. It holds the model, the `Adapter` and `ManagedInstance` contracts, `direct`, owner and generation binding, and refusal of an unsupported transport. The registry offers `direct` only; wstunnel is named, not supported. Nothing calls the package, and no format, IPC, helper interface or runtime changed. Unit, race and mutation checks pass. It settles none of the relay collisions above. [Transport core](TRANSPORT-EXTENSIONS.md#transport-core-kb).
  - K.C run (2026-12-11).
    - Done:
      - wstunnel 11.1.0 pinned and checksummed, its release attestation verified for both archives;
      - the adapter's metadata and validation, not registered;
      - the readiness contract;
      - `cargo audit` on the lockfile and the release build's graph: 6 vulnerabilities in the build, each fixed in a newer version;
      - on a disposable Lima guest, on loopback: 15 of 15 TLS and authorization cases as expected, datagrams intact up to 65,507 bytes, and a resource baseline.
    - Findings against acceptance:
      - a refused tunnel retries without backoff (about 3,500 a second, half a CPU each side, 86 MB of log in 30 s, with `timeout_sec=0`);
      - the relay logs the path secret;
      - the client is silent when it rejects the relay's certificate;
      - trust and key logging follow `SSL_CERT_FILE` and `SSLKEYLOGFILE`.
    - Disposition: 11.1.0 does not meet the conditions.
      - The dependencies and the silent client are fixed on upstream `main` (`5824834`, unreleased): re-pin at the next release, or at an accepted fork candidate since the fork evaluation, and rerun K.C.01 and the matrix.
      - The secret in the log: no path-prefix secret; mTLS evaluated further in its place.
      - The environment: a K.D requirement.
      - The retry storm is not fixed upstream and blocks: no supervisor masks it; the candidate is updated or patched, then accepted again. An upstream report is drafted, not filed.
    - Open:
      - the next wstunnel release;
      - WireGuard through the relay (K.E).

      Acceptance is the owner's call. [Obfuscation candidate](TRANSPORT-EXTENSIONS.md#obfuscation-candidate-kc).
  - K.D implemented (2026-12-11), from the owner's guide, in `transport` and `procstatus` only. Nothing calls it, and wstunnel did not run.
    - Done:
      - the supervisor: refuses a request-bound or output-capturing command, records boot ID, PID and start time, stops with SIGTERM then SIGKILL;
      - the lifecycle coordinator with confirmed rollback;
      - `CheckWorkerIdentity` and the `setpriv` drop, verified for real as root in a disposable guest, with six real refusals;
      - the executable check (chain, digest, ELF architecture, no file capability);
      - the environment built from nothing;
      - process records classified present, absent or unknown, never taking a reused PID as ours.
    - Follow-up guide (same day):
      - the constructor builds the child environment itself;
      - `release.json` and the verifier pin the executable inside each archive;
      - page-size check;
      - the wstunnel client's fixed TLS argv;
      - a pinned trust file;
      - an on-disk process record store, not wired.
      
      The pinned wstunnel ran for real as uid 61001 in a private namespace: a valid chain passes; a wrong hostname, an expired certificate, an untrusted CA, missing authentication and a changed trust file are refused.
    - Open for K.E: the dedicated system user and helper flag, the namespace and underlay pin, wiring the record store and helper-crash recovery, socket and firewall evidence, no-fallback checks on the route.

      [Runtime lifecycle and security](TRANSPORT-EXTENSIONS.md#runtime-lifecycle-and-security-kd).
  - K.E started (2026-12-11), the transport-independent part only, from the owner's guide.
    - Done: the per-hop `RoutePlan`; `ConnectStage` and `ConnectRouteStage` gated by `RequireDirect`, so every relay plan is refused before the vault or the kernel; direct regression.
    - Recorded: the combined verification evidence, the relay MTU rule and the expected resource model.
    - Blocked or pending: the managed adapter (no accepted candidate), resource inventory, the ownership marker, combined live verification, relay MTU, mixed-topology live tests. K.E is not closed.
  - K.D review and K.E managed process (2026-12-12), from the owner's review guide: `transport`, the helper's start and the installer; no route uses it yet.
    - K.D fixes: only proof gives Absent (process presence apart from executable checks, `hidepid` probed with `kill(2)`); no runtime code creates the store's folder, and a missing, removed, foreign or open folder is Unknown.
    - K.E: `managedProcess` as the `ManagedInstance` of one relay process. It covers adoption after a helper restart, a stop through `pidfd_send_signal` on the `/proc` descriptor, and a slot tag in the child's environment, scanned as the witness for lost or pending records and for descendants. `recoverSlot` handles another generation. The real wstunnel TLS run now goes through it.
    - The four choices left to this step: the installer creates `egresslab-relay` and the on-disk store `/var/lib/egresslab/transport`; the helper only opens the store and, with `-relay-uid`, retires every relay an earlier helper left once it holds its socket; the tag stays.
    - Review of `c1d3b05`: a pending record goes only once its writer is proven gone (no settle wait); a relay-account process without a valid tag holds every slot and is never signalled; the store holds its folder from open; the installer refuses maintenance while a relay runs. The real helper passed a 12-row live acceptance in a private guest.
    - Review of `5702363`: `recoverSlot` leaves a live writer's slot untouched; `retireRouteLocked` requires `transport.RetireRoute` (WireGuard and every relay hop's transport Absent, under the route's lab and generation), tested with fakes; the 12 regression rows pass on WSL as root, as uid 61010 and with `-race`.
    - Open: the registry adapter and the agent's connect paths, so no route holds a relay transport yet; live mixed routes. Then K.F. ARM64, macOS and Lima wait for a Mac.

      [Multi-hop transport integration](TRANSPORT-EXTENSIONS.md#multi-hop-transport-integration-ke).
  - wstunnel retry storm (2026-12-11):
    - A local patch to upstream `main` gives one attempt per datagram. The owner ruled that this meets "stops or backs off".
    - The owner chose to wait for an upstream release; no fork. Later that day the owner switched to a fork evaluation (K.C fork guide):
      - fork `VanChung369/wstunnel` created;
      - branch `egresslab/candidate-1` = upstream `5824834` plus `udp-unread-drop.patch`, pushed to the fork as `858686c` at the owner's request (fmt, upstream's clippy and 62 of 63 tests pass; the patch review, gate 03, is still open);
      - baseline checks in a disposable guest: fmt and metadata pass, `cargo audit` finds 0 vulnerabilities, and 59 of 60 tests pass on the arm64 gnu host target (the one left needs Docker);
      - the fork's `main` holds the patch (`77927c4`);
      - gate work on `77927c4` (K.C completion guide), in the same guest:
        - retry storm: matrix 15 of 15; storm 1, 10 and 6 handshakes against 60,039, 22,715 and 56,457 unpatched; one attempt per datagram for each handshake refusal, one tunnel with backed-off connection retries for TLS failures and dead relays; concurrent peers unaffected and no descriptor growth;
        - credential logging fixed on a local branch, not committed: no secret at WARN, INFO, DEBUG or TRACE, where `77927c4` leaks at every level; 67 tests pass, the Docker test not run;
        - dependency graphs of both musl release targets hold none of the four flagged crates; `cargo audit` 0 vulnerabilities;
        - fork CI split into read-only CI and a tag-gated release with pinned actions and build provenance;
      - PR #2 merged the credential fix and the fork CI (`f02c7e6`). Its CI passed 5 of 5 jobs with Rust 1.100.1, 272 of 272 tests across both architectures and crypto providers, the Docker test included; amd64 and arm64 musl binaries recorded;
      - release hardening merged as PR #3 (`f655967`, CI 5 of 5, binaries bit-identical to `f02c7e6`'s): Rust 1.100.1 pinned, release only at the head of `egresslab/stable`, version `X.Y.Z-egresslab.N`; the manifest verifier accepts that version and requires exact archive names;
      - amd64 CI binary: matrix 15 of 15, leak scan PASS at all four levels, storm 1, 10 and 6 handshakes, concurrent peers unaffected with no descriptor growth; TLS stays open, since upstream's client verifies nothing by default;
      - independent review: no high finding; the medium one, a tag push releasing with its own workflow, needs the owner's tag ruleset, branch protection and `release` reviewers; the release job now rechecks the stable head;
      - repository settings applied at the owner's request: rulesets on `main`, `egresslab/stable` (five checks, no force push or deletion, no bypass) and `egresslab-v*` tags (admins only), and a `release` environment with the owner as reviewer;
      - first release run at `f655967`: guard and builds pass, both archives hold the CI binaries and pass the verifier against a draft manifest; after three attempts lost to a Sigstore Rekor outage (502), attempt 4 created the draft release, and both archives' provenance verifies against `release.yaml`, the tag and `f655967`;
      - second independent review: no high finding; doc overstatements fixed (the attestation check must pin the reviewed commit's digest), and the environment's admin bypass, job-name check matching and attest-before-recheck recorded;
      - final candidate gates: audit done (0 vulnerabilities; the four warned crates are not in either release graph); `kc_causes.py` completes the amd64 set; arm64 runtime pending on the owner's arm64 guest with `kc_release.sh`; 64 KiB pages BLOCKED_ENVIRONMENT and expected to fail with the 16 KiB jemalloc page; TLS enforcement a K.D entry requirement; `kc_release.sh` now ends with `kc_verdict.py` and exits 1 unless every check passes;
      - the owner kept `11.1.0-egresslab.1` without a rebuild for 64 KiB pages: arm64 support is 4 KiB and 16 KiB pages (16 KiB untested), amd64 unchanged;
      - open: the arm64 runtime run on the owner's Mac, then the owner's acceptance;
      - `11.1.0-egresslab.1` published and `release.json` pinned to it at the owner's request; the arm64 runtime run (F01) follows on the owner's Mac;
      - fork acceptance 0 of 9 (acceptance is the owner's); production direct-only.
    - The adapter stays disabled until K.D meets its entry requirements, TLS enforcement first.
    - Upstream has not been told of the storm yet.

      [Disposition at 11.1.0](TRANSPORT-EXTENSIONS.md#obfuscation-candidate-kc).
  - K.F started (2026-12-11), from the owner's guide.
    - Done: `CheckManagedHealth` and `RoutePlan.ResourceDemand`, both unwired, with unit tests and mutations.
    - Recorded: the monitor contract, the failure classification, the full-route recovery contract and the capacity model.
    - Pending a managed instance: the acceptance matrix, which needs deterministic interleavings.
    - No change to the monitor, recovery, capacity or journal. K.F is not closed.

      [Monitoring, recovery and capacity](TRANSPORT-EXTENSIONS.md#monitoring-recovery-and-capacity-kf).
  - K.G started (2026-12-11), from the owner's guide.
    - Done: the controller's `TransportPlan` (unwired), and a regression that the ten direct signers refuse a `wstunnel` route even with a higher helper interface.
    - Recorded: the version-3 schema without a writer, since the desktop decoder refuses new route keys; the vault data classes; the managed authorization contract; interface 7 reserved; the planned codes.
    - No change to state, the vault, signers, the helper, IPC or the desktop. K.G is not closed.

      [Controller, configuration, IPC and vault](TRANSPORT-EXTENSIONS.md#controller-configuration-ipc-and-vault-kg).
  - K.H started (2026-12-11), from the owner's guide.
    - Done: a Transport group in the profile editor, with `wstunnel` shown but not selectable and the exit hop fixed to `direct`; Transport rows in the Profiles and Tunnels Routing tabs and the Topology inspector; and `routeSupported` refusing a route that is not `direct`.
    - The API, decoder and request bodies are unchanged; no capability request.
    - Pending: the native WebView pass, and the locked-profile, Tunnels and Topology rows on a live lab.
    - K.H is not closed.

      [Desktop transport integration](TRANSPORT-EXTENSIONS.md#desktop-transport-integration-kh).
  - K.I started (2026-12-11), from the owner's guide.
    - The direct regression passed on the clean `bfe004c` on macOS, except three Linux-only Python tests; CI 12 of 12.
    - The J4.F token leak to the controller's children is fixed in code. After it, from the owner's next guide: the child guard also refuses an explicit environment holding a token, the Python tests pass on macOS (160), and the live scan passed; the locked Keychain ran on a scratch keychain; J1 diagnostics were added. [J4 closing checks](DEV-LINUX-VM.md#2026-12-11-j4-closing-checks-and-j1-diagnostics-at-73908a1).
    - wstunnel is still 11.1.0: no candidate, so K.I.02 to K.I.05 stay pending.
    - The closing checklist is 0 of 12. Batch K is not complete.

      [Final acceptance](TRANSPORT-EXTENSIONS.md#final-acceptance-ki).
  - Settled first: whether the provider's servers accept the transport. The ProtonVPN Free `.conf` files are not assumed to; tests can use servers the owner controls.
  - No transport on a real runtime before the direct engine's open J1, J2, J4 and J5 acceptance passes.
- **Multi-hop and obfuscation (planned 2026-12-06).** Steps F01 to F06, M01 to M08, O01 to O06 (now Batch K), I01 to I05. Status words as in `docs/ROUTE-TOPOLOGY.md`.
  - Done: the F01 gap table, the F02 design (the owner's go-ahead 2026-12-06), the kernel checks it rests on.
  - F03 stores a profile's `route` in state version 2. `connect_profile` and its stream guards still refuse double-hop profiles. The explicit controller lab CLI can configure the route without enabling desktop traffic. Desktop connects them with `connect_monitored_route`, and a helper started with the opt-in route flags (interface 6) lets it serve them ([J1 run](DEV-LINUX-VM.md#2026-12-09-native-windows-j1-and-wsl-66-cohorts-at-8fd8b93)).
  - Helper: the route backend, traffic window and namespace retirement with a held descriptor passed on isolated WSL 6.6. Both local peers completed a handshake and the hop permit recorded exit packets. Public egress and installation are open. [Run evidence](DEV-LINUX-VM.md#isolated-two-hop-backend-run-on-wsl-66-2026-12-06).
  - Batch E adds helper interface 3, role-bound staged configs, signed route connect and [weighted capacity](ROUTE-TOPOLOGY.md#capacity-p15). Batch G's explicit lab CLI can stage both roles and configure a route. The normal controller connect, reservation, monitor and recovery flow and desktop activation are open; with the opt-in helper route flags they ran through Desktop in the [J1 run](DEV-LINUX-VM.md#2026-12-09-native-windows-j1-and-wsl-66-cohorts-at-8fd8b93).
  - Batch F F01 validates the configured double-hop probe target independently of authorization. The entry observation, double-hop reservation and prepared lease admission, monitoring, and two-hop recovery remain open. [Evidence contract](ROUTE-TOPOLOGY.md#batch-f-f01-route-evidence-foundation).
  - Batch F F02 completes the backend and controlled test scope for the entry window, restricted worker and combined attempt behind a single lab guard. Public egress evidence, HTTPS latency and production entry runner enablement remain open. [Entry observation contract](ROUTE-TOPOLOGY.md#batch-f-f02-entry-observation-contract), [worker and kernel tests](DEV-LINUX-VM.md#f028-to-f0210-restricted-entry-worker-and-combined-evidence).
  - Lima mixed-traffic performance follow-up: F02.7 first failed when the IP command reading MTU was killed. The rerun passed with the same binary and timeouts. The first F02.8–F02.10 mixed run also failed a WireGuard public-key readback. Keep both cases in mixed-load acceptance. [Lifecycle run](DEV-LINUX-VM.md#f027-entry-probe-window-kernel-test), [worker run](DEV-LINUX-VM.md#f028-to-f0210-restricted-entry-worker-and-combined-evidence).
  - Batch F F03 adds legacy probe and candidate topology guards and a separate signed route probe policy. F03.7 carries that policy over Unix IPC. F03.8 and F04 add opt-in discovery and double-hop admission to the existing authority. Production entry-worker enablement, live public egress, lease preparation, monitoring and full-route rebuild remain open. [Route probe IPC](ROUTE-TOPOLOGY.md#f037-route-probe-ipc), [shared reservation admission](ROUTE-TOPOLOGY.md#f04-shared-reservation-admission).
  - Batch F F05 adds opt-in helper monitoring for a prepared double-hop candidate in controlled tests. Live monitor timing and traffic activation remain open. [Double-hop monitoring](ROUTE-TOPOLOGY.md#f05-double-hop-monitoring).
  - Batch F F06 adds a controlled Double-hop rebuild through confirmed retirement and a fresh reservation. Production recovery wiring, application activation and live public egress acceptance remain open. [Double-hop recovery](ROUTE-TOPOLOGY.md#f06-double-hop-recovery).
  - G1 adds explicit helper startup provisioning and monitored Double-hop lease preparation at interface 5. Live public egress acceptance requires two authorized VPN configurations. [Opt-in Double-hop validation](ROUTE-TOPOLOGY.md#g1-opt-in-double-hop-validation).
  - Batch H now shows separate entry and exit imports and draws both observed hops. The Windows desktop walkthrough verified the reported topology and disconnect on a disposable helper. [Walkthrough](DEV-LINUX-VM.md#windows-desktop-two-hop-walkthrough-2026-12-06).
  - [D1's pinned namespace creation and inventories](ROUTE-TOPOLOGY.md#d1-helper-review) and the shared ownership lock ran on Lima 6.8. The root trust boundary and production listen-port retirement evidence remain open. [The macOS/Lima run](DEV-LINUX-VM.md#multi-hop-on-macos-and-lima-2026-12-07) adds mixed-topology load measurements. D4 still needs WSL 5.15 and production load. Batch J needs two simultaneous VPN configs and the F01 runs. Batch K follows multi-hop acceptance. See [transport design](TRANSPORT-EXTENSIONS.md).
  - D2.1 collects entry and exit UDP socket placement for a live generation. [Design](ROUTE-TOPOLOGY.md#d21-wireguard-socket-placement-evidence), [kernel procedure and results](DEV-LINUX-VM.md#d21-wireguard-socket-placement-test).
  - D2.2 adds same-boot persistence of the observation to the lab's ownership marker. The writer runs in the opt-in kernel test. [Design](ROUTE-TOPOLOGY.md#d22-persistent-socket-observation), [kernel procedure and results](DEV-LINUX-VM.md#d22-persistent-socket-observation-test).
  - D2.3 adds test-only UDP socket cookie observations before and after link cleanup with namespace descriptors held. [Design](ROUTE-TOPOLOGY.md#d23-socket-identity-and-retirement-observation), [kernel procedure and results](DEV-LINUX-VM.md#d23-socket-cookie-retirement-observation-test).
  - D2.4 adds regressions for quarantine after link loss and namespace replacement, stale markers, and reservation authority. It also covers same-port UDP socket replacement on the kernel. [Design](ROUTE-TOPOLOGY.md#d24-quarantine-after-unexpected-resource-loss), [test procedure and results](DEV-LINUX-VM.md#d24-unexpected-route-resource-loss).
  - D2.1–D2.4 complete the diagnostic test scope. The MVP retains the current release and reboot-bound recovery rules, with production acceptance and the remaining kernel checks open. [D2 MVP retirement contract](ROUTE-TOPOLOGY.md#d2-mvp-retirement-contract).
- **Performance pass (started 2026-12-05, in progress).** Controller and app, frontend and backend, with tests covering as many cases as possible; the helper later, where measurement shows a gain. Each phase is reviewed by an independent agent, then by agy once its quota returns (about 2026-12-08 10:40).
  - Next: consolidate the controller's tests without losing coverage (85.1% merged on Windows); then the package split and lint, with the wire, journal, state and IPC formats frozen.
  - Desktop performance (roadmap step 3, 2026-12-05): an `endpoint.deleted` event, recorded only after the store deletes; polls, health probes, live counters and the clock pause while the window is minimised (`src/lib/state/visibility.ts`: Tauri's `isMinimized` on each resize or focus change; any failure counts as shown), checked in the real app. Reviewed by an independent agent: no defect on the main paths; its test gaps and two fail-closed corners are fixed and mutation-checked ("Desktop performance on Windows" in `docs/DEV-LINUX-VM.md`).
  - Shell snapshot (the owner's go-ahead, 2026-12-05): the shell's 15 s poll is one `GET /shell-snapshot` in place of six reads; the one IPC route added. Each part is its route's own reply; the startup loop and the reads after an operation stay separate. Reviewed by an independent agent: no defect; its test gaps (part names pinned, tickets while the snapshot is in flight, one missing part, a non-JSON part left out) are fixed and mutation-checked.
  - Controller IPC and Rust supervisor (roadmap step 4, 2026-12-05): IPC version 2 pairs each reply with its request by ID. The controller runs GETs side by side and every other method one at a time; the supervisor keeps at most 8 requests in flight and still discards a controller that leaves a sent request unanswered for 15 s. In the real app a `/health` sent during `/runtime-targets` took about 5 ms, 344 to 434 ms before ("Concurrent desktop IPC on Windows" in `docs/DEV-LINUX-VM.md`). Reviewed by an independent agent; fixed and mutation-checked: a failed controller is now stopped before its slot frees (a request meanwhile could start a second one, refused with status 3, or reach the dying one; shutdown could miss it); the credentials read, which writes a nonce, runs with the changes; an operation's end now rereads the list at once, so a poll sent before it cannot show it running again. A lost wakeup in the slot wait is fixed too, by reasoning, with no test. Concurrent changes run in no set order, as before (the old supervisor lock was not first-come-first-served).
  - Waiting on the owner: the options in `docs/CONNECT-LATENCY.md` (reuse `HelperInfo` between CONNECTs; one helperctl for many streams; shorter traffic-window waits, after measuring their parts).
- **Batch 4, Observability & Diagnostics: accepted (2026-12-05).** Steps 1 to 4 and the contract and test closure are done (`a5de139`). Every section 9 item has real-run evidence. The run used `215885a` plus the tree, the same code as `a5de139` (sidecar `eb2f808c`, helper `aab5c96d`). It ran without faults on `Ubuntu-22.04` with the two real profiles, and with faults on the separate `egresslab-test` runtime with test profiles. Details: "Batch 4 section 9 run on Windows" in `docs/DEV-LINUX-VM.md`.
  - Stop All with a listener that overruns its stop wait ran on `egresslab-test` with an acceptance build: `-tags acceptancelinger` and `EGRESSLAB_ACCEPTANCE_LINGER=<endpoint_id>=<duration>` hold one listener after its clients end. Normal builds contain no hook (`linger_off.go`). `build-sidecar.mjs` refuses a tagged sidecar unless `EGRESSLAB_ACCEPTANCE_BUILD=1`, `build-release.sh` always, and CI vets and tests the tagged file. Reviewed by an independent agent: placement faithful, no defect.
  - Done: `TopologyNode.error_code` (the app no longer looks endpoint codes up for it); the delete conflict named in the app.
  - Kept: the event's `error_code` (not in the plan).
  - Done: `TestListenProxyCountsStreams` runs `ListenProxy` itself (SOCKS5 and HTTP CONNECT, three concurrent streams, FIN on both sides) with an in-memory echo stream in place of helperctl; its counters must match every byte once. `labruntime.ProxyStreamTransport` now returns a `Stream` interface for that. Three counting mutants are caught.
  - Done: `TestListenEndpointServesItsHold` and `TestListenEndpointRefusals` run the engine's own `listenEndpoint` against a fake runtime, with a hold made by `labops.ReserveEgress` in a temporary authority. They cover SOCKS5 traffic with the stored credentials, a refused wrong password, metrics, the stop (port and serving lock freed, hold kept), a restart's new listener ID, and seven refusals that leave nothing claimed, bound or released. A ready state there comes from a hand-built snapshot.
  - Done: `recovery_runtime_test.go` runs recovery through the real `listenEndpoint`, policy store, supervisor and `labops.Recovery`, on two endpoints sharing one hold, against a fake runtime that keeps lab state: suspend (new clients refused, the check refused), drain, release before the new lab, a new hold with the same IP, publication on both endpoints; exhaustion after a failed attempt; a fault with no attempt left (no runtime call); the profile's stop during an attempt that holds the gate.
  - Done: names through the real listener (`listen_hostname_test.go`). A test-only seam, `labops.Deps.DoHRoots` (passed to `socks5.NewCachingResolverWithRoots`), lets a fake `dns.google` present a test CA's certificate; production keeps the built-in roots, and nothing skips verification. Covered:
    - CONNECT and the connection check by name, both streams signed for the hold;
    - refusals: an untrusted certificate (refused in the handshake), private, reserved and probe addresses, a failed DNS stream, a refused query; no other stream, and a stand-in host resolver is never used;
    - a client with its DNS answer when the lab faults, reaching its CONNECT after the recovery: nothing signed for the new hold; the cache starts empty on the new route;
    - a route the endpoint may no longer use (hold released, its helper restarted, the endpoint's binding changed): no stream for a cached or a new name;
    - metrics equal to the bytes carried, DNS included.
    Mutation-checked: a dial that re-reads the route, a missing invalid-hold arm or route guard, `InsecureSkipVerify`, a host-resolver fallback.
    In the section 9 run, names went through the real listener on both runtimes (traffic by name only; the cases above were not run live).
  - The plan's sections 1 and 2 were not recovered (their paste began at section 3); the owner stopped the search. The acceptance baseline in their place: the Batch 4 sections of `docs/ARCHITECTURE.md`, this file, `docs/DEV-LINUX-VM.md` and the owner's decisions of 2026-12-05. Sections 1 and 2 are not marked passed.
  - Integration tests that need a reservation may skip on WSL, only when the failure is the reservation's own clock-step refusal (`skipIfClockStepped`). Runs report passed, failed and skipped apart; a skipped test is rerun before acceptance. The 1 s threshold stays. The step refusal itself has no test with a controlled clock: the time API cannot build a wall clock apart from the monotonic one, and making `stableReservationClock` testable would touch the reservation authority (needs its own review).
  - Review of the closure (independent agent): six findings, all fixed. A stale route kept its `error_code` in Topology's details. Tests were added for a per-route lease budget (two busy routes), refusals with recovery on (recovery lock released), and counts that tell the directions apart. The clock-step skip now needs a reservation refusal in the failure. The stop note was narrowed to what the fake shows. The mutants each finding named are caught now.
- **Batch 3, Proxy Integration: acceptance open.** The plan's section 9 lists ten runs; the list is not in the repo, so none is marked passed. The Batch 4 section 9 run exercised the main paths: SOCKS5 and HTTP CONNECT by name, a refused wrong password, recovery and stops during recovery (on the test runtime), Stop All (no slow listener), restart. No rotation ran. Closing Batch 3 is the owner's call.
- **Batch 2, sections 7 to 11: acceptance open.** Everything passed except a real run of the Tauri app on macOS, which this Windows machine cannot do.
- **Network Engine release checklist** (proposed in Step 48; 9 of 12 done). Open:
  - final performance validation: 24:8 and the 16:16 churn are not strict passes (see "Connection churn" below);
  - a 24-hour continuous soak: the run of 2026-12-03 (`--max-failed 3`) matched 640 of 640 over 10 h 39 min with no fault, then ended when a `git pull` changed its scripts under it, and was not repeated;
  - release build and provenance.
- **Runs still to do:**
  - build provenance of v0.3.0-alpha.5 (`gh attestation verify`), as for alpha.4;
  - a release during downloads with the alpha.5 binaries;
  - the Windows and WSL archives of v0.3.0-alpha.5 (the macOS and Lima ones passed: "Release v0.3.0-alpha.5 on macOS and two Lima runtimes");
  - the PowerShell soak changes (`dual-wsl-run.ps1`, `check-dual-wsl-run.ps1`, `windows-wsl.ps1`) of Step 46D.6F and of the alpha.5 review fixes; run `check-dual-wsl-run.ps1` on Windows first;
  - the new Windows Rust CI job (runs on the next push);
  - four and eight real tunnels in one runtime (Steps 46C.4B and 46C.4C, `scripts/soak/multi-tunnel-smoke.py`); eight waits until four meets the criteria. Blocked on VPN configs (see below).
- **Roadmap leftovers:**
  - 0.1 — Control plane vertical slice: a native Tauri bundle. The Rust supervisor already builds and passes `cargo fmt`, clippy and its tests in CI.
  - 0.2 — Linux agent foundation (not marked done): authenticated controller-agent pairing; VPN interface and routing discovery; namespace and veth lifecycle; agent health and diagnostics; loopback-only listeners by default.
  - 0.3 — Verified route and proxy runtime: delivered as v0.3.0-alpha.1; native Linux end-to-end validation and safe desktop activation remain open.
  - 0.4 — Desktop integration: app and window lifecycle and the system tray; the diagnostic workflow and runtime metrics (Batch 4 covers part); accessibility and keyboard shortcuts; showing a WireGuard stage before the first connect.
  - 0.5 — UX coverage: expand VPN Tunnels, Network Topology, IP Intelligence, Traffic Monitor, Activity & Logs, from the v1.1.1 design prototype and real workflow testing.

## Waiting on the owner

**Decisions:**

- **Before a multi-hop runtime ships.** Close or decide first the open items on ownership and reservation: untrust against `reserve-egress`, a WireGuard stage left after a profile's deletion (now removed offline with `vault-inventory` and a checked `vault-revoke`, J4.C.02), helper crash recovery and its leftovers, recovery cancellation, run live once (Stop during `release` in the [J1 run](DEV-LINUX-VM.md#2026-12-09-native-windows-j1-and-wsl-66-cohorts-at-8fd8b93)). CONNECT latency from window contention and slow-client read-ahead stay open too; a second hop adds verification time, never less verification.
- **Shipping the app.** The release archives carry no desktop app, so a release user creates profiles and endpoints over the HTTP API (README quickstart, step 4). Shipping the app means Tauri bundles per platform and their signing.
- **Legacy HTTP routes.** `GET /api/v1/overview`, `/tunnels`, `/agents` and `/discovery` are called by no UI but still served, also through the desktop allowlist: keep or remove. That API still refuses activation (`POST /api/v1/endpoints/{id}/start` answers 409 `ROUTE_NOT_VERIFIED`), and its `/tunnels` lists only discovered interfaces.
- **Sidecar watch.** A dead controller restarts only when the UI sends a request; the supervisor's reader sees the exit at once but reports nothing. Once tunnels or endpoints live in the controller, the supervisor should watch the sidecar and report its exit as an event. Needs the go-ahead, since it changes the Rust supervisor.
- **Config copies left in memory** (freed, not cleared, until reused): the copies made by Go's JSON decoders, `io.ReadAll`, `os/exec`'s stdin and the helper's frame reader; and, for a request line over about 16 KiB (a config over about 12 KiB), the part the controller's line scanner read before moving the line to the front of its buffer.
- **Disconnect:** whether it should stop the app's listeners (it now refuses with `ENDPOINT_ACTIVE`) and how to detect an ad-hoc `serve-socks`; whether it should offer `recover-egress` after a helper restart (an Unbind operation now clears a stale binding).
- **The observer's 30 s interval** keeps a WSL distribution awake while the app is open.
- **UI scope:** which whole-screen parts to build, and when (topology canvas, lanes map, crosshair chart, the incident, recovery and connection-test flows, command palette, wizard, log rows, settings rows); the tones for `RuntimeStatus`, `TunnelStatus` and `EndpointStatus`; whether the component gallery (`src/routes/dev/`) is eventually deleted (it stays for UI work for now).
- **Network-engine findings:** each item under "Open findings: network engine" needs a decision before any change.
- **Unchecked `vault-revoke PROFILE_ID`** (J4.C.02): it removes every stage of a profile without naming them. The checked form `vault-revoke PROFILE_ID ROLE=STAGE_ID ...` was added beside it. Keep it, or retire it so that only the checked form remains.

**Go-aheads for real runs:**

- closing Batch 3 (above);
- unbinding a real profile from the app (it changes `runtimes.json`); `unbind_profile` has not run against a real runtime.

**Runtimes and infrastructure:**

- WSL and Lima `egresslab-b` (helper `799aad78`, interface 1) refuse a WireGuard import with `HELPER_INCOMPATIBLE` until reinstalled from a current build; connects work on interface 1. Lima `egresslab` runs helper `f2906eee` (interface 2).
- The WSL runtime (`b05085b-dirty`, helper `aab5c96d`) prints `interface` in `helper-info`, so an alpha.5 controller or lab CLI cannot read it. A controller from this tree reads either shape; reinstalling the runtime from this tree restores the old shape.
- The temporary VPS that runs the controlled origin (with a temporary SSH key from that session) is to be cancelled by the owner after the tests.
- Real runs stay at two tunnels at a time with the free VPN account in use (decision, 2026-12-02): with four, keys stopped being accepted, likely the account's connection limit. Four and eight wait for configs that allow them (a paid plan or several accounts); fake tunnels do not count.

**Standing decisions that leave a limit:**

- Stream limits and half-close bounds: 32 streams, 8 reserved, 16 burst at two slots; 30 s and 60 s after a FIN. Clients over them get `LAB_BUSY`.
- From the held-stream finding (2026-12-02): the 60 s half-close bound is not shortened for now, `LAB_BUSY` is not retried, and the capacity is not raised to 64.
- A stop during a recovery phase cancels the helper call in flight (2026-12-04; see "Recovery supervisor" below).
- The lab-side SYN count needs a packet socket inside the lab's namespace, which is stopped for now: `syn-count.py` stays in the repository for research, and the runs no longer use it.

## Findings: review of `e70f03f..db9ae5b` (2026-12-09)

An external review list, agy on the controller's `desktop` and `labops` packages and on `services/network-agent`, and four independent agents, every point checked against the code at `db9ae5b`. Severity is ours, from the code. The review's tests and Lima run: "Review, tests and a real run of `e70f03f..db9ae5b`" in `docs/DEV-LINUX-VM.md`; the fixes, their tests and the live run on a disposable guest: "Fix run of 2026-12-09" there.

**Fixed (uncommitted, 2026-12-09)**, each with a test that failed before the fix where the code allows one:

- Controller, Double-hop:
  - Monitored connect is bounded per helper call, a little above helperctl's own limits (`labops/helper_bounds.go`): reads (current runtime, labs, target, both stage reads) 45 s, create, connect, candidate and prepare 150 s, the probe 215 s. Once the binding is held the whole connect ends within 10 min (the worst case was about 33 min). The CLI passes no bound.
  - A route probe that faults the route is retried: with no hold, the lab is deleted as Disconnect does and the route built again, up to 3 attempts 5 s apart. Live on Lima (Entry CA-28, Exit JP-34): 10 of 10 connects succeeded; the first absorbed two probe faults.
  - `DefaultLongBindingWait` is 215 s, longer than the route probe's 200 s.
  - Its create and connect retry `LAB_BUSY` like Single-hop (`labops.WhileLabBusy`).
  - A stopped supervisor is cleared (`signalStop`, `unsupervised`). `endProfile` releases its recovery lock while the gate is held.
  - A start with recovery on takes the recovery lock before the binding wait.
  - `RequireEndpointTraffic` has its own busy budget and returns the last `LAB_BUSY`; a read retried after `LAB_BUSY` ends with that budget, not 30 s later, and answers that `LAB_BUSY` only when the budget, not its own 30 s, cut it.
  - The rebuild gives each phase its own 300 s, and an attempt, its binding wait included, ends within 10 min (`RouteAttemptLimit`; the gate was held up to about 37.5 min).
  - A lookup error reads as its `ReservationError` code.
- Controller, both topologies:
  - Single-hop recovery refuses after an unfinished drain (`undrained`).
  - Shutdown ends the supervisors and waits for the operations (`endSupervisors`, `Manager.await`) within its budget, also while an operation record is being written.
  - SOCKS5 keeps its handshake deadline until the request is read.
  - `Accept` errors are retried from 5 ms up to 1 s.
  - The control token must be 64 hex characters.
  - CORS for the Vite origins applies only to the unstamped development build.
  - `RejectRepeatedKeys` covers desktop IPC lines, checked before decoding (envelope keys end the session; a repeated key in a body answers 400 for that request only), the operation store, the served record and the recovery policy. It no longer copies values.
  - The Content-Type check is exact (`control.JSONContentType`).
  - The binding wait watches its context.
  - Single-hop recovery records each attempt.
- Network engine:
  - The agent and helperctl privilege check reads every `Uid:`/`Gid:` field and `CapPrm`/`CapEff`/`CapAmb`.
  - helperctl's route probe waits 200 s.
  - `vault-init` syncs the directory.
  - A Single-hop underlay delete trusts the table inventory, not the delete's report.
  - The Entry probe gets the hop namespace as `--namespace-fd 3`; the worker checks it is a network namespace (fstatfs and `NS_GET_NSTYPE`) and closes it before any request. The first version compared `readlink`, which names a bind-mounted handle by its path, so every Entry probe was refused; the real-kernel cohorts caught it.
  - The helper and `egresslab-probe` must ship together.
  - A probe ending at the final commit cleans up.
  - Agent-level probes refuse a route's tunnel (`errRouteTunnel`), and `SealedLabBackend.Delete` refuses a lab with a tracked tunnel.
  - An Exit source without an answer faults the route, as the Entry does.
  - Root commands get a 1 s `WaitDelay`.
  - Private files open with `O_NONBLOCK`.
  - The revocation log goes through `logDetached`.
  - `ip -j` stderr is read apart.
  - The agent's HTTP server sets every timeout.
  - The stale "only called by tests" comments are gone.
- Desktop app:
  - The top bar polls its own reads on every screen and says "Status unknown" until one succeeds.
  - A finished recovery no longer settles the screen, and one poll follows each operation.
  - The import preview refuses what the helper's parser refuses. The file is opened once, non-blocking, and checked through its handle. Buffers are `Zeroizing`, and a page load clears the pending config; a picker or clipboard read begun before the load keeps nothing.
  - The command palette is a native `dialog` with a combobox. Overlays trap and return focus, and the background is `inert`. Topology's Escape yields to an open layer, and modals describe their step.
  - Names are measured in runes.
  - A secret is copied by the app process (`copy_secret`), which clears it after 30 s if unchanged, and at exit; a webview reload no longer drops the expiry. The write and its tracking share a lock, so the secret held is the one last written, and a refused write keeps the earlier one. A clipboard another program holds is tried again 5 times 1 s apart, then left for the exit, which stops the controller first and waits at most 1 s for the clipboard. The board written through lives until the expiry, as an X11 clipboard with no manager loses its text with its last owner. Under the vite dev server, with no app process, the webview writes a secret with no expiry. A refused copy says so. A shown password hides after 30 s.
  - The CSP adds `base-uri`, `form-action` and `frame-ancestors 'none'`, and a navigation guard keeps the window on the app.
  - `import_wireguard_config` and the OpenVPN parser and its keys are deleted.
  - Settings shows ⌘K on macOS, a draft profile's skipped checks no longer fail its Verification step, and `AreaChart` guards a narrow width.
- Scripts, CI and docs:
  - CI runs the installer and verifier tests, the controlled origin with `-race`, and Rust pinned to 1.92.0.
  - `release.yml` runs Python with `-I -B`.
  - The installer runs `verify-release.py` only when it and its directory are root-owned and not group- or world-writable.
  - The installer caps the machine ID at 64 bytes and the snapshot at 64 KiB. `inspect` reports `modified`, `active` or `activation_pending` (and, since the J3.C follow-ups, `activated`). Staging is cleaned only after the refusal checks. The tool check covers 8 tools.
  - `verify-release.py` reads ZIPs itself: stored and deflated members only, bounded inflate, CRC, offsets and overlaps checked, and the local header must match the central one. Members flagged encrypted, patched or strongly encrypted are refused, as Python's reader refuses them.
  - `wsl-root.sh install` refuses a receipt-managed runtime and takes `maintenance.lock`. Its arguments are validated.
  - `windows-wsl.ps1` calls `wsl.exe -e`, runs `curl -q`, and keeps its credentials directory private. `macos-lima.sh` clears `NO_PROXY`.
  - The `.env.example` files name both tokens, and nine scripts are executable.
  - The docs drift is corrected.

**Decided by the user (2026-12-09).** The binding wait, the rebuild gate, the monitored connect's bounds and its retry are fixed above. The slow monitor admission window was assessed and left unchanged:
- A topology operation of another profile needs 35 s of the monitored health left, and the health runs 60 s from the check's start, so a check that succeeds after more than 25 s leaves no window until the next check (reproduced in `~/egresslab-fix-20261209/slow_monitor_repro_test.go`).
- Only checks in a row that each succeed after 25 to 30 s keep the window shut. A check past 30 s fails, and the fault clears the lease, which then blocks nothing. One slow check costs at most about 30 s of `LAB_BUSY`, inside the controller's 45 s retry.
- On the Lima guest the monitor's checks took 2.2 s at the median and 4.7 s at most (18 checks).

**Codex reviews of the tree (2026-12-09).**
- First pass: four findings were real and are fixed above, with tests: the shutdown wait on the record lock, the pending import after a reload, the clipboard expiry after a reload, and the ZIP flags. One was refuted: the Windows soak summary reads `$serveErr`, which is still `OutDir/endpoint-err.log`.
- Second pass, read-only: four P2 findings were real and are fixed above: a route read retried past its busy budget, a secret written before its expiry was registered, an unreachable clipboard read as a changed one, and an exit clear that could block the controller's shutdown. The P3 is open below. No Codex pass reviewed these last fixes.

**Still open:**

- Controller:
  - Operation outcomes: fixed in J4.E.06. A lost step record after a mutating step is `uncertain`/`STATE_UNCERTAIN` for every kind (the monitored-connect special case is gone), so a lost record before `confirm_retirement` or `confirm_lease` is `uncertain`; `verify_egress` is mutating. Still open: `LockBinding` reports a cancelled or expired wait as `LAB_BUSY` (message only).
  - The desktop IPC reader is joined only when its input takes read deadlines (a FIFO stdin on Unix, J4.E.06); on Windows it is still left to the process's exit.
  - `limactl` lookup: fixed in J4.F.05; it comes only from `/opt/homebrew/bin` or `/usr/local/bin`.
  - Endpoint client refusals (bad credentials, refused destination, unsupported command) are logged as `client: INTERNAL` (`desktop/endpoints.go:221`, new, nit).
  - JSON read from other processes (DoH answers, helper replies, proxy-stream acks, agent replies, the maintenance receipt) is checked for repeated keys since J4.E.01.
  - Operation logs: fixed in J4.F.01; a failed operation logs its ID, kind, status, step and code.
- Network engine:
  - A Double-hop cleanup's wait for the write lock holds every profile off (low, read from the code). Each route cleanup goes through `lockTopology`, which raises `cleanups`, and `tryLockTrafficNamespace` then refuses every new guard; another profile's route probe holds the read lock for up to 60 s plus a 20 s window close. The cleanup gives up after 40 s (`ErrManagedTunnelUncertain`, retried). Meanwhile a third profile's traffic windows get `ErrTrafficGateBusy` and its monitor read can wait past its health, which then tears it down. The hold-off itself is by design (`ROUTE-TOPOLOGY.md`).
  - A route cleanup whose exit `link add` failed retires the route without having seen the link (fail-closed: the link was never configured and a failed connect has no candidate generation).
  - Revoke shows a lab `sealed` before its verification, and a safety stop during it leaves that state (connect is refused under the block).
  - The generation-contradiction paths are tested since J4.E.03 (`helperipc/generation_contradiction_test.go`); labops' `GenerationRetired == false` branches since J4.G: `recovery.go` directly, `route_rebuild.go`'s through the receipts the authority refuses first.
  - Staging consumes its capability inside `commitAuthorization` since J4.E.02.
  - `ConnectStage` and `ConnectRouteStage` wait for the manager lock within their context since J4.E.05. They still resolve the endpoint (up to 5 s) while holding it, and the public `Preflight` still waits without a context (deferred to M, refactoring; P3, J4.G).
  - `VPNEgressLab` (`agent/netns_vpn_egress_lab.go`, used by the `egresslab-vpn-lab` CLI only) deletes the underlay table when `wg0` is renamed.
  - `runIP` (`agent/netns_identity_linux.go:297`) runs with `requireQuiet=false`, so a link inventory accepts output that `ip` also wrote a diagnostic for.
  - The privilege self-check, `logDetached` (`helperipc/egress_monitor.go:32`, `helperauth/epoch.go:26`) and the reserved-range list are duplicated.
  - Marker v3 has a writer used only by tests.
  - The `ip -j` readers do not call `requireUniqueKeys` (checklist 2.2; nft, marker and loopback paths do).
- Desktop app: the native secret copy and its expiry, the pending import's reload guard and the focus fixes passed unit tests only. They were not exercised in a live webview.
- The clipboard expiry compares, then clears, in two calls: a copy made between them is cleared too (Codex P3). A guard needs the platform's change counter (`NSPasteboard.changeCount`, `GetClipboardSequenceNumber`), which arboard does not expose. Deferred to L, the desktop application (P3, J4.G).

**Already recorded or refuted.**
- Recorded:
  - the lost-record rule and `publish_routes` (`ARCHITECTURE.md:254-259, 433`);
  - the cumulative limits, the per-CONNECT work and the gallery route;
  - settling after every kind, and the startup loop while hidden;
  - the i18n check's `label=` props, the `LeaseInfo` patch and archive checksums;
  - route operations behind the vault and multi-probe flags (interface 3 by design; a route stays inert without route validation);
  - the review's own list of known limits;
  - from agy on the helper: the unread-index cleanup wedge (`ROUTE-TOPOLOGY.md`), the Single-hop rollback when the link was never created ("A failed connect blocks the other profiles" below), and the socket evidence matched by port (test-only).
- Refuted:
  - the netlink timeout rounded to zero (`NsecToTimeval` rounds up);
  - the Keychain command buffer (it never moves after the hex is written);
  - the ignored port parse in `socks.go` (validated first);
  - the chart spread (bounded inputs);
  - telemetry while hidden (it sends nothing);
  - the dev port on `[::1]`;
  - a lost record in `delete_profile` (one mutating step).

## Open findings: desktop app and controller

**Runtime maintenance (J3.E WSL record, 2026-12-10):**

- The Go runtime on Windows reads the OVERLAPPED address of every completion on a handle it registered. Go 1.26 keeps an overlapped stdout or stderr there (a Git Bash pipe, for one), so another process doing overlapped I/O on the same pipe can crash a controller. `with-runtime-maintenance` gave its child the CLI's own stderr and most likely crashed that way; since the fix no child the Go controller starts gets one of the process's own files (`TestMaintenanceChildGetsOnlyPipes`). The desktop app still passes its own stderr to the sidecar; that path was not checked. Not reported upstream.

**Endpoints and listeners:**

- A listener dies with the controller (the app's exit, or a request the supervisor gives up on); after a restart it reads `LISTENER_LOST` and nothing restarts it. With no recovery policy (off by default), a served endpoint never recovers its route; a reconnect needs a stop and a start.
- Bytes are counted on the tunnel side, on every stream the listener opened, DNS included, with no WireGuard overhead: not the client's TCP bytes, so the screens never call them the interface's or the VPN's total.
- No ASN, geolocation or reputation lookup, which would send the exit address to third parties.
- A stop during a recovery attempt leaves the attempt's lab and binding, with no hold (the faulted hold was released first): `Recovery.Run` skips the cleanup once its context ends. Kept by decision (also `e70f03f`, on Lima): Stop never disconnects. `TestStopProfileEndsARecoveryMidAttempt` covers both outcomes of the cut-off call (lab sealed; tunnel finished without a lease). After the stop nothing else is called; a real reconcile reads `attention`; Connect is refused (`LAB_EXISTS`); Disconnect deletes only the lab (no hold to release), then the route reads `disconnected` and Connect works. Seen on WSL (2026-12-05, `egresslab-test`): a stop 3.5 s into the attempt cut off its probe and left the lab `tunnel_configured`; the route read `unknown LAB_BUSY` for about 2 s, then `attention`; Connect was refused with `LAB_EXISTS`; Disconnect, then Connect, worked. A stop that cut off the attempt's first helper call left no lab.
- A client's error is logged as `endpoint <id> client: <code>` from `labruntime.ErrorCode`, so a wrong password, a client refused while its route recovers and other errors without a code read `INTERNAL` (`endpoints.go:194`, seen in the section 9 run). The client gets the right reply; only the log line is wrong.
- A profile start while one of its endpoints is still ending (after a late stop) starts only the stopped ones and reads `succeeded`; the late one then reads `stopped` and needs another start (seen 2026-12-05, acceptance build). `StartProfileEndpoints` takes `stoppedEndpoints` only.
- A connection check holds the controller's one operation slot for up to 30 s (recovery phases still run). It asks a third party (`api4.ipify.org`, in `apiConfig`) through the VPN exit. The proxy refuses a target when its resolved IPv4 matches a pinned probe destination.
- A rotation, like every operation with an endpoint ID, is kept in memory only (an older controller refuses `endpoint_id` in `desktop-operations.json`), so a controller killed during one leaves no `interrupted` record.

**Recovery supervisor:**

- With a policy enabled, a start accepts a faulted lab (as `serve-endpoint -recover` does) and the supervisor's first reading recovers it. With the policy off, a start refuses one.
- A stop of a profile's last endpoint during a recovery phase cancels the helper call in flight (release, lab creation or deletion, tunnel connection, probe or reserve); kept by the owner's decision (2026-12-04). A killed `helperctl` may have committed, so the release or reserve outcome is unknown and a lab may be left until the routes are read again and the profile is disconnected; the recovery reads `interrupted`. The alternative (finish the call, then drop the attempt's lab) makes the stop wait up to 300 s and changes `labops.Recovery`, shared with the lab CLI. Seen on Lima, where Disconnect cleaned up; a stop during the release call itself or the reserve was not hit.
- `recover-<id>.lock` outlives the profile until the supervisor's goroutine ends, when a listener outlasts its stop wait or the last listener ends on its own; an operation then gets `PROFILE_SUPERVISED`, and a retry passes.
- The stop signal comes before the worker writes the operation as running; if that write fails, the operation reads `failed` (`OPERATION_STORE_UNAVAILABLE`) although its listeners stopped, and nothing waited for the supervisor.
- The recovery is cancelled only once the profile's last listener has left, so a listener slow to end its clients delays it.
- A profile being ended (route lost, say) reads `recovering` until its stop gets the operation gate.
- With two labs on one helper, a recovery took about 46 s, against 18 s with one (±2 s; 2026-12-05, `egresslab-test`). The helper's monitor checks the labs in turn, and detection took 10 s. DeleteLab was refused once with `LAB_BUSY` (the other profile's monitor check first) and retried. The attempt took about 21 to 25 s, against 9 s alone; the helper log does not say why. The other profile's traffic was not affected.
- Right after a recovery published (seen once, 2026-12-05), its endpoints read `degraded` for about 2 s, until the next routes read; likely because the routes still named the old hold.
- A `Preflight` refusal inside a recovery attempt is recorded as `uncertain` (`INTERNAL`), because the attempt's step is already mutating; the release before it did change the runtime.

**Observer and routes:**

- A journal busy at the moment of a round leaves that round's routes `unknown` for 30 s (nothing retries). A long operation lets the view go stale until the reconcile after it.
- The observer skips a round whose gate is held, a recovery phase's included, so a refresh asked for after a tracked operation waits for the next round, up to 30 s.
- During traffic the routes read could answer `LAB_BUSY` (seen 2026-12-05): the installed helper's `LeaseInfo` waits 3 s for the profile's guard, a traffic window holds it up to about 10 s. The read now retries for up to 10 s per route (on exhaustion the route still reads `unknown`); a helper that waits 12 s itself is kept out of the tree for step 5 (`docs/patches/helper-leaseinfo-wait.patch`, from `215885a`), never installed. Window length is derived from the code, not measured: step 5's trace work measures it. A profile's own monitor check plus a window can still outlast both.
- Connect and disconnect retry `LAB_BUSY` for 45 s, so a connect with every tunnel slot taken is refused only after 45 s; the helper's answer does not say which cause it is.

**Profiles, runtimes and import:**

- Deleting a profile leaves its WireGuard stages (legacy, Entry, Exit) in the helper's vault on each runtime that has one, and no helper IPC operation deletes one. Since J4.C.02 an operator lists them with `vault-inventory` and removes them with a checked `vault-revoke`, with the helper stopped. A later profile never reuses the ID.
- The lab CLI's `untrust-runtime` drops the runtime's bindings and touches only `runtimes.json`; since J4.B.01–02 it refuses a runtime that the journal holds an address for. Open streams go on until their next lookup.
- Untrust against `reserve-egress`: fixed in J4.B.01–02 (below).
- A refused WireGuard config says only `CONFIG_INVALID`; `vault-stage` on the same file in the runtime prints why. Import config is disabled on a helper older than interface 2. An import interrupted by a controller restart is lost, and the file must be picked again.
- Deferred by reviews, not scheduled: a runtime installer (provisioning), controller key initialization (first-run setup), helper crash recovery (runtime lifecycle), detecting an ad-hoc `serve-socks`.

**Frontend:**

- `Menu` places itself once, under its trigger; it does not flip or shift at the window edge, or follow a resize. Fix when real context menus are built.
- The `/dev/components` gallery route still ships in the production build (it answers 404 there); leave it out of the bundle.
- A window hidden some other way than minimised (covered, on another desktop) still polls on Windows: only `document.hidden` and Tauri's `isMinimized` are read.
- After more than 90 s minimised, the clock is set on restore before the routes are read again, so the stale notice and the Start buttons that need a ready route can flash for one read (new on Windows, where nothing paused before).
- A deleted endpoint is named by its ID in Activity (its name is gone); the event's profile is not shown in its place.
- Deleting an endpoint is not an operation; since 2026-12-05 it is the event `endpoint.deleted`, recorded only after the store deletes it.
- The theme does not follow the OS setting.
- From the Windows review of `40ec337..829df47`: the i18n check misses `label=` props; desktop pagination when `next_offset` does not advance; timestamp format and ID uniqueness are not checked; `health.status` is not read; no journal check at the start of `windows-wsl.ps1`.

**Watch:** one `go test -race` run of the controller in WSL failed in `egresslab-controller-lab` (2026-12-04), and the log kept too little to name the test. Every run since passed.

## Open findings: network engine

Each needs a decision before any change. Details are in `docs/DEV-LINUX-VM.md` under the step named.

**Streams and the data plane:**

- **Slow clients and read-ahead.** The helper reads about 3 to 3.8 MB ahead of a 2 KB/s client, so after a fault the client keeps receiving pre-fault data (25.6 minutes in the one-hour soak) and its last 34 KB never arrive; the relay ends a client only at the stream's end. The same read-ahead is why OVH resets slow proxied readers. Options: close a faulted route's clients as soon as the recovery sees the fault; bound the bytes in flight per stream (addresses both). See "One-hour soak on macOS with Lima" and "Slow readers reset by the destination".
- **Bursts to one destination.** 24 connections at once to `speed.cloudflare.com` through one VPN address lose 5 to 8 at the connect timeout; 16 per address, 6 hosts or direct connections all pass. A per-address limit there is a hypothesis. Options: a dial retry, or a per-host cap on concurrent dials.
- **Connection churn: no strict 640 of 640.** Cloudflare: 626, 638, 637, lost mostly to `LAB_BUSY` while held streams kept capacity (next item), the rest to dial failures. Controlled origin: 16:16 got 626, 24:8 87 of 96 (8:8's 640 does not stand in); every loss there is a connect timeout from SYNs lost on the way out, more often with more connections in flight per tunnel (first SYN lost by 39% at 16, 25% at 8). Ruled out: the dialer, the origin, its NAT, the guest's own path. Still open: the lab's own path (no counters read), WireGuard's UDP, a per-client limit at the free VPN servers (fits, not proven), provider filtering, congestion. Next, each needing two new holds: count SYNs on the lab's WireGuard device against the origin's, a rate-limited churn, fewer connections per round, or another VPN plan. A strict pass is not expected while three SYNs in a row can be lost within the worker's 3 s. Steps 46D.6C to 46D.7.
- **Streams held after their download.** The destination sends nothing after the client's FIN, so `downloadIdleAfterFin` (60 s) closes the stream, which keeps its helper capacity meanwhile; the churn's `LAB_BUSY` refusals came only then, and `Connection: close` avoids it. Still open: why the destination stays silent (the FIN's return is local to the endpoint). Step 46D.6A.
- **DNS errors.** The DNS cache shares one query among concurrent lookups, so one invalid DoH answer fails every waiter, and the error does not name the DoH `Status`. Option: log it.
- **helperctl's FIN.** Any end of the helper's socket becomes a FIN, so the client waits out `uploadIdleAfterFin` (30 s), and a destination reset or a fault reaches it as a clean end. Partly recorded.
- **Gaps between traffic windows** delete the gate's rules, so established flows lose packets both ways until the next window (250 ms plus two tunnel checks and several nft runs); TCP retransmits. The docs say the gate closes only while the monitor probes.
- **A slow successful check starves new streams.** A window opens only in the first 16 s of a check's 60 s health. Checks of 16 s or more in a row leave no window while the lab reads `tunnel_configured`; new CONNECTs then get `LAB_BUSY` at 45 s, or `AUTHORIZATION_DENIED` once their 30 s capability has passed. The 16 s limit is recorded; the endless case and the client's view are not.
- **Capability 30 s against a 45 s window wait.** A request taken after its capability expired gets `AUTHORIZATION_DENIED` and is never dialed, so the wait's last 15 s can only end in a refusal. A code comment and `PRIVILEGED-HELPER.md` say the wait cannot outlast it.
- **Traffic-window wait.** Since Step 46D.6E's early check: p90 2.5 to 3.1 s, at most 3.9 s (it reached 11.3 s before); the dial itself takes about 0.1 to 0.3 s. Further cuts are among the `docs/CONNECT-LATENCY.md` options.
- **Per-CONNECT work.** The trust file, `helper-info`, a full journal replay (with its flush), two signing-key reads and the stream's own process: 7 process launches on macOS with Lima (two `limactl`, two Keychain `security`, two `helperctl`, one dial worker; the Keychain ones not recorded), 5 on WSL, 3 native; a DNS miss doubles them. The replay takes 13 ms for 100 reservations, 75 ms for 1,000, 244 ms for 4,096 (the live journal holds 87). A CONNECT fails at once as busy while a reserve or release holds the lock.
- **A stream's signature is verified twice** (`Check`, then the consumption), about 43 µs each on the Mac. Step 46D.5's CPU profiles: Ed25519 23–31%, `validateIntent`'s regexp 13–16%, `io.Copy` 8–11%.
- **Several listeners of one profile.** Only the one with `-recover` follows a recovery; the others keep their port and refuse every CONNECT (SOCKS `0x02`, HTTP 403) until restarted. The docs note the restart, not what clients see.
- **Endpoint delete and password rotation reach only new listeners.** A running `serve-endpoint` reads its credentials once. A delete is checked on every CONNECT, but the listener keeps its port, its authentication and its open streams for up to 24 h, and a new endpoint can be given the deleted one's port. Rotation being local is documented; the deleted listener is not.
- **Health is not part of the start check.** A listener can be bound while the helper refuses each CONNECT for stale health (`proxy_stream_linux.go`, `monitor.fresh`). Health is visible only through `helperctl lease-info`, at start.

**Addresses, holds and the journal:**

- **Two profiles can share an address for a while.** The duplicate check runs only at reserve; later the stored sticky pin authorizes streams. If a provider's NAT moves one tunnel onto the other's address, the monitor faults it at its next check (every 20 s), and new streams stop by the end of the 60 s health. No per-stream check; the docs cover an address change, not two profiles on one address.
- **A hold whose helper stopped needs a reboot.** Retirement proofs live only in the helper's memory: `release-egress` needs the original epoch, `recover-egress` a new epoch and boot ID. Meanwhile the profile cannot reserve and its endpoint will not start. Releasing every hold before stopping the helper is practice only (the scripts follow it); there is no forced release.
- **A torn journal frame blocks every profile.** A short tail or a bad digest makes the whole journal corrupt, by design, and every CONNECT replays it (`MintProxyStream`, one authority per OS user): new streams, reserve, release, recover, listing and `serve-endpoint` stop for every profile, while open streams go on. A write error after a short write leaves the partial bytes. No repair, by design ([contract](ARCHITECTURE.md#journal-recovery-contract-j4d)); J4.D tests every cut and short write. The effect on every profile is not recorded.
- **Cumulative limits.** At most 1,024 retirement records per helper process, never deleted; a restart clears them but spends one of 4,096 epoch witnesses, never evicted. The controller allows 4,096 reservations in its history, with no compaction, and a second `init-reservations` is refused. A full history still allows a release (tested again in J4.D).
- **Release edge cases.** A release whose journal handle fails to close after the append is still `STATE_UNCERTAIN`. An operator's release during the recovery's own release ends it with `EGRESS_RESERVATION_NOT_FOUND`: replay keeps released IDs (J4.D), but a release answers one as it does an unknown ID.
- **Recovery cleanup against a manual reserve.** Only a failed attempt's lab is at risk: `reserve-egress` takes no binding lock, and `dropLeftover` reads the holds before it locks and deletes. Not recorded.
- **Probe sources.** Both must answer (recorded), and new streams stall from the first unanswered check, about 20 s in. The ident.me pin is read only at start, so a new pin means a new epoch, whose holds need a reboot; the docs do not link the two. A clock step back pauses the helper's capability checks, not the controller's signing.

**Lifecycle, faults and recovery:**

- **A failed connect blocks the other profiles.** The rollback cannot finish when the nft apply failed or the link was never created, so the tunnel stays faulted for good. Another profile's `create-lab` then gets `RECOVERY_REQUIRED`, and its `connect-tunnel` into a sealed lab gets `STATE_UNCERTAIN` and faults that lab too: `adaptConnectError` does not count `ErrRecoveryRequired` as touching nothing. The `PRIVILEGED-HELPER.md` text on this predates Step 40.3B.
- **Leftovers after a helper crash.** A stale socket refuses the start. `lab-recover -delete` keeps a namespace that still holds WireGuard and never removes underlay tables, so the preflight refuses every new lab. `PRIVILEGED-HELPER.md` has no step for an orphan `wg0` beyond a kernel restart.
- **A lost controller key.** No rotation (recorded). The key-replacement steps in `PRIVILEGED-HELPER.md` do not warn that the authority and every hold become unusable.
- **A crash while creating a key file.** The controller's key: fixed in J4.F.02 (published by hard link). The helper's vault key is still written into its final path, so a crash in between leaves a file that every later create refuses. This hits a first run.
- **Directory syncs.** `Store.saveLocked` (`state.json`) replaces the file and then syncs its directory. An error after replacement returns `STATE_UNSYNCED`. The visible file and in-memory store retain the new state, with crash durability unconfirmed. Windows skips directory fsync. The vault's directory-sync failure is tracked separately.
- **A cleanup or verification that only timed out on its namespace guard.** The cleanup answers `ErrManagedTunnelUncertain` although it touched nothing (Step 40.2.6C, as specified); the verification checks nothing (Step 40.2.6D), but helperipc faults the lab on any error from `Verify` or `VerifyConfigured` and clears a tunnel. Neither can happen while the profile guard serializes a profile's operations; decide when that changes.
- **Proxy admission while creation is blocked** (Step 40.2.7B, as specified). A request on an existing plane is refused while creation is blocked, for example after another profile's lease mismatch; stream admission is one more source of that block (Step 43). Releases are unaffected. Decide whether one profile's mismatch should stop the other profiles' new streams.
- **A global block faults every tunnel with a live window** (Step 43). The block drops no lease itself, but the windows it cancels return an error and `withPreparedTrafficWindow` faults their tunnels; each is cleaned up and its generation retired. Decide whether a window cancelled by the block should end without a fault.
- **From the review of Step 40.2.7C.1:**
  - `MultiProbePolicy` answers `STATE_UNCERTAIN` rather than `LAB_BUSY` while a shared operation's fault cleanup runs (a window, the monitor, a candidate or a preparation). Options: mark the cleanup as in progress; read a tunnel on a faulted lab as busy while its profile's guard is held.
  - A window ended by shutdown reaches the client as `AUTHORIZATION_DENIED`. Option: return `errLabUnavailable` alone after a shutdown.
  - A kernel cleanup can begin under a containment requested just after its last check (the proof is still refused): with several slots, another profile's monitor can request containment between `clearTunnelLocked`'s check and its `CleanupStage`. It still needs a registry divergence.
  - The window's lookup by reservation takes a profile's guard for a wrong reservation; it needs the reservation index planned for several tunnels.
- **Concurrent monitor checks (Step 42).** The helper's shutdown cancels the monitor, and every probe it ends faults its tunnel and cleans it up before `labs.Close()`, now possibly several at once. Two profiles' monitor faults can clean up at the same moment; the backend's two cleanups at once ran on a real kernel in Step 45A, not through the monitor.
- **Recovery contention (Step 44A).** Every contention wait of an attempt shares the attempt's 300 s operation timeout; when it runs out, the stop reads `context deadline exceeded`, like a shutdown.
- **Topology admission** (Step 44B; with `-experimental-dual-tunnel` or `-experimental-tunnel-slots` 2, 4 or 8, one slot being the default):
  - The health check is at admission only: an operation admitted with 35 s of another profile's health left may run up to 80 s plus a connect's rollback, so a long topology operation on one tunnel can fault another.
  - A foreign check that keeps answering softly (rechecked every 2 s) holds topology operations off for 35 s or more; the controller retries `LAB_BUSY` for 45 s, each retry waiting for the probe's read lock, and the healthy profile's new windows are refused meanwhile. Back-to-back topology operations give the checks no guaranteed turn.
  - Everything shared answers `LAB_BUSY` during the wait (new windows and streams, releases, probes, candidates, preparations, the probe policy, `ListLabs`), and other profiles' running streams pause. A release waits only 5 s, cancelling its own streams on each try, so its streams can be gone and its hold kept. A new stream waits 45 s for its first window.
  - The controller retries `LAB_BUSY` for 45 s in its recovery and in the desktop's connect and disconnect, not in the lab CLI's manual commands, so an operator repeats the command (seen on `delete-lab` in Step 46C.4B).
  - Budget: a teardown that waited 35 s has 45 s of its 80 s left for a cleanup of up to 40 s plus the namespace delete. The 10 s capability reserve was chosen, not measured; the managed preflight with several tunnels is not timed on a real kernel.
  - Checks before the wait read without the lock, so they can answer `LAB_EXISTS`, `LAB_NOT_FOUND` or `OWNERSHIP_MISMATCH` instead of `LAB_BUSY` beside another operation of the same profile; the controller runs one profile's steps in order, so it should not meet this.
  - `MultiProbePolicy` answers `STATE_UNCERTAIN` for every profile while any tracked tunnel sits on a faulted lab, so a failed cleanup on one profile blocks the other's policy reads. Not checked further.
- **The pending pool** (Step 46B review). Silent connections from the allowed UID can fill it, each for up to 5 s; since Step 46C.3B a new connection reclaims the oldest one silent for 500 ms. Still open: a process of that UID reconnecting within 500 ms still holds the pool, and under a full pool any client of that UID can reclaim another's handshake slower than 500 ms (not expected from the Go clients). A guarantee needs a separate trust boundary or IPC endpoint for control requests. A full pool now answers a control request with `LAB_BUSY`, which only the controller's recovery retries (45 s).
- **A removed profile's slots drain with its handlers** (by design): a successor may answer `LAB_BUSY` until the old streams' handlers return.
- **A firewall read-back that timed out is reported as drift** (Step 46C.4B, on an idle VM); the wording hides that nothing was compared.

**Tunnel MTU** (2026-12-01):

- **Read once, from the first hop only.** A later underlay change (a host VPN, a Wi-Fi switch, a WSL restart) is not followed; verification compares `wg0` with the planned MTU only. A 1500 device in front of a smaller path that drops fragments still loses full-size packets.
- **No path MTU discovery inside the lab.** The lab firewall accepts established TCP only, so ICMP "fragmentation needed" from a smaller hop past the VPN server would be dropped. Options: accept that ICMP on `wg0` for marked connections (`ct state related`), or clamp the MSS.
- **A learnt path MTU counts.** `ip route get` reports an unexpired PMTU exception for the endpoint as the route's MTU, as wg-quick reads it. A forged ICMP could lower it to the kernel's 552, which the 576 floor then refuses for up to 10 minutes.
- **Unexplained:** before the MTU fix, a 3 KB request header and a Go ML-KEM hello went through the proxy to `api4.ipify.org` and `ifconfig.co`, while the probe's own hello never did. A capture of a proxied flow needs a hold.

**Flaky or unexplained in tests and runs:**

- **Real clocks in tests.** Lima `egresslab`'s clock steps back about 0.1 s every 30 s, and WSL's stepped both ways on 2026-12-02. The verifier pauses authorization while the clock reads an earlier second than it has seen (by design), so real-clock tests fail now and then with `helper clock behind the latest time seen` (`TestEgressMonitorFaults`, `TestGenerationProbeClockStepped`, `TestLifecycleContainmentRefusesRetirementCommit`). Fixed only in `helperipc`'s tests (a monotonic verifier clock); other packages and every test mint still read the real clock. In the controller, `TestServeEndpointRecoveryBudgetLeavesTheNextFault` fails now and then with `the original trusted runtime is required` (the runtime is trusted milliseconds before the release), and once failed with `INVALID_EGRESS_CANDIDATE` (the fake runtime stamps observations with `time.Now().UTC()`, no monotonic reading). Option: a monotonic-based clock in the fixtures.
- **`TestServeEndpointRecoveryWaitsOutContention`** once failed with "no new hold" after the 10 s fix (Step 44A). Not explained.
- **Tunnel silence.** At the end of the one-hour soak the tunnel answered nothing for about 45 s and the monitor faulted the lab, correctly. Cause unknown (the VPN's path, or test load on the Mac). Watch for it.
- **Threads and memory.** Threads do not return after load (helper 9 → 11; endpoints 13 → 36 and 13 → 29) while descriptors do; Go keeps its OS threads, so watch the count across runs. In Step 46D.1 both endpoints' resident memory jumped by 5 to 9 MiB while idle; cause not determined.
- **Drain measure.** `egresslab-proxy-dial` exits once it has dialed, so an empty worker list after the drain says little; the helper's descriptors are the measure. Each stream has its own `egresslab-helperctl` in the runtime (558 seen at once).

**Scripts, tools and the development API:**

- `macos-lima.sh` counts every hold before it stops its helper, so of two parallel runs the first to finish leaves its helper running; stop it by hand once `list-reservations` is empty.
- A long real run on a Mac needs it kept awake (`caffeinate -s -i`); an idle sleep expired the monitor's health and faulted both labs (Step 46D.6A).
- The next run's checks (`precheck`, the empty journal) do not see an endpoint that only the controller keeps. A host-side marker would close that gap; it needs testing on Windows.
- `Get-Verdict` counts only the run's own holds, not `holds_after_all` (a run starts with an empty journal, so any other hold came from someone else).
- `controller()` in `dual-tunnel-smoke.py` names its first argument when it fails (`-runtime` for a call with runtime flags).
- `Runtime.verify_owner` asks once, while `read_holds` asks again when the journal is busy; it never failed in Step 46D.
- `egresslab-vpn-lab` reports the post-fault probe outcome. Use an outer-interface capture with an active workload for acceptance evidence of no direct fallback.
- `egresslab-wg-vault-lab` (never to be pointed at the managed vault) counts end of input as Enter and revokes the stage. Not recorded.
- The development HTTP API listens on loopback and requires `EGRESSLAB_CONTROL_TOKEN` as a bearer token. The `-desktop` mode serves private IPC.

## Test gaps

- The desktop recovery tests read a ready state from a hand-built snapshot, not a reconcile; their fake runtime always confirms a release, so the release-again path runs only in the CLI's recovery tests.
- Three mutants of the CLI's serve path survive its tests (they predate the move to `labops`): the hold's helper epoch compared with the binding's in `ReadEndpointPlan`, the refusal of empty credentials in `ListenProxy`, and the runtime trust re-read on each CONNECT.
- No test opens the native WireGuard file picker; the J1 run filled it on Windows through Win32 messages.
- `needsTrafficWindow` without `p.ctx.Err() == nil` survives: no test covers a cancelled plane without `closing` (`plane.cancel()` in the revocation path and the parent's cancel do not set it).
- From the review of Step 40.2.7C.1: the late-containment check exercised through a shared window's fault cleanup, and what follows a block inside a window.
- No test injects a directory sync failure into the state store.
- Two monitor cleanups at once run with fakes only.
- The components were checked in Chrome only, not in WebKit.

## Done

Details are in `docs/DEV-LINUX-VM.md` unless another doc is named.

**Roadmap and network engine:**

- 0.1 — Control plane vertical slice, except the native bundle: app shell, Tauri 2 wrapper, Go loopback API, JSON persistence, validation, fail-closed status, Go tests, frontend checks in CI.
- 0.3 goals, as v0.3.0-alpha.1, the Network Engine MVP (Step 36): WireGuard import without keys in the UI, firewall kill switch, egress IP verification and uniqueness, SOCKS5 only on verified routes, leak and collision scenarios.
- Controller as a sidecar (Step 37): Rust supervisor, private stdin/stdout IPC, writer lock. `docs/ARCHITECTURE.md`.
- Tunnel MTU (2026-12-01): a failed route lookup or endpoint resolution answers `UNDERLAY_UNAVAILABLE`, and the recovery moves on.
- Topology admission (Steps 44B, 45B.1): bounded waits, teardown before build, monitor checks beside a waiting operation.
- `TestMultiProxyGlobalBlock` flake fixed (2026-12-02): `invalidateAuthorizationLocked` closes the plane before unpublishing it.
- Controlled origin and soak tooling (Step 46D.6B, 2026-12-02), scripts in `scripts/soak/`; dial losses traced and SYNs counted (46D.6C to 46D.6D.1).
- The 46D.6E–48 batch (2026-12-03, Windows and WSL; checks on macOS and Lima afterwards): early monitor check, cleanup owned by ID, `dual-tunnel-soak.py`; 12:12 and the 8:8 churn passed strictly; one-hour soak and recovery check passed. "Traffic window, cleanup ownership and the dual-tunnel soak".
- Release checklist items: IP uniqueness and sticky IP; isolation and fail-closed; kill switch and fault isolation; SOCKS5 runtime and capacity fairness; fake four- and eight-tunnel validation; real dual-tunnel validation; controlled origin validation; traffic window optimization (longest wait 7.6–10.4 s → under 3.9 s); cleanup ownership safety.
- Cleanup safety (Step 46D.6F, 2026-12-03). "Cleanup safety and the soak's full duration".
- Review findings checked against the code (2026-12-03): eight external points and a third review of 29; the open ones are above.
- Second review of the services (2026-12-03): five fixes, "Review fixes in the controller". The two points left as they were by the owner's decision were superseded on 2026-12-04: config staging no longer needs the helper stopped on interface-2 helpers (signed stage operation), and `delete_profile` checks bindings and holds.
- Independent review of `40ec337..898f6bb` (2026-12-03): five points fixed in `f0ce61f` (v0.3.0-alpha.5), including the on-disk runner lock.
- Review of `40ec337..829df47` on Windows (2026-12-03). "Review of the new code on Windows".
- 16b (Batch 2): `vault-stage` checks a file before it replaces the stage.

**Desktop app** (`docs/ARCHITECTURE.md` section names in quotes):

- New UI on the network engine (2026-12-03): old screens deleted; Rust supervisor, IPC, Tauri configs, scripts, icons and lockfiles kept.
- Batch 1 (2026-12-03). "Desktop app on the network engine".
- i18n (2026-12-03): English and Vietnamese, enforced by `yarn run check`; a new screen adds its keys to `messages/en.ts` and `messages/vi.ts`. "Text and languages".
- Styles (`5dd18a8`), components and icons, semantic HTML, review fixes (2026-12-03). "Styles", "Components", "Elements", "Frontend layout".
- Batch 2, sections 2 to 6 (2026-12-03). "Shared engine and desktop operations".
- Batch 2, sections 7 to 11 (2026-12-03/04); first real connects and disconnects from the Tauri app on Windows and WSL, 2026-12-04. "App screens".
- Reviews of `6283cdc` and `ab5f0cb` (`8be6dcc`), 2026-12-04.
- Proxy endpoint manager (2026-12-04). "Proxy endpoint manager".
- WireGuard import (2026-12-04), run from the Mac app on Lima `egresslab`. "WireGuard import"; `docs/PRIVILEGED-HELPER.md`, "Managed WireGuard vault".
- Untrust (2026-12-04). "Untrust".
- Review list of 2026-12-04 and the trust form (`5cd3ed6`), in `docs/DEV-LINUX-VM.md`.
- Batch 3, Proxy Integration (2026-12-04; `e991679`, `7824895`, `d199fe2`, `a2cc39f`). "Proxy integration, Batch 3".
- Batch 4, steps 1 to 4 (2026-12-04/05; `f78c8a7`, `df98d91`): Connect and Import config take `recover-<id>.lock`; telemetry and seven observability routes; five screens. agy reviewed the controller (7 findings), an independent agent the screens (13), all fixed. Test closure `a5de139`; accepted 2026-12-05 ("Batch 4 section 9 run on Windows" in `docs/DEV-LINUX-VM.md`).
- Performance pass so far (2026-12-05): faster CONNECT journal lookup, one-process `HelperInfo`, controller tests a third faster; app script time per minute 2269 → 102 ms (Activity), 1669 → 410 ms (Traffic Live), 668 → 154 ms (Overview); vitest (254 cases) in CI.
- The app in real use on Windows (2026-12-05, uncommitted fixes): every screen and control exercised on both real profiles; the `LAB_BUSY` connect, Import gating, form conflicts, wide tables, startup and post-operation states fixed, re-run in the app. Details and what is left: `docs/DEV-LINUX-VM.md`, "The app in real use on Windows (2026-12-05)".
