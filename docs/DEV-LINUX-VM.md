# EgressLab — Docker-Free Linux Development Environment

## Overview

How to run the EgressLab Linux Network Agent on macOS in a lightweight Ubuntu VM under Lima. Docker is not required.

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

The Controller manages configuration; the Network Agent discovers (and later manages) Linux networking resources.

## Installing a release

Since v0.3.0-alpha.1, release archives hold prebuilt binaries, so the build steps in this guide are not needed.

**1. Verify the archives you will install** in a private staging directory. Obtain the
expected version and full commit independently of the archives. Verify both the host
controller archive and Linux guest archive against the signed release workflow.

```bash
gh attestation verify "$CONTROLLER_ARCHIVE" -R VanChung369/egresslab \
  --signer-workflow VanChung369/egresslab/.github/workflows/release.yml \
  --source-digest "$RELEASE_COMMIT"
gh attestation verify "$RUNTIME_ARCHIVE" -R VanChung369/egresslab \
  --signer-workflow VanChung369/egresslab/.github/workflows/release.yml \
  --source-digest "$RELEASE_COMMIT"
python3 scripts/verify-release.py "$RELEASE_DIR" \
  --version "$RELEASE_VERSION" --commit "$RELEASE_COMMIT" \
  --host-os darwin --host-arch arm64 --guest-arch arm64 >release-verification.json
```

Select the host OS and both architectures for the machines receiving the binaries. The
verifier checks the original `SHA256SUMS`, strict archive contents, binary platforms
and matching release metadata. Retain the runtime digest from its report for installation.
[GitHub attestation command](https://cli.github.com/manual/gh_attestation_verify)

Windows (PowerShell, x64 example):

```powershell
$archives = @('egresslab-controller-windows-amd64.zip', 'egresslab-runtime-linux-amd64.tar.gz')
$manifest = Get-Content -LiteralPath .\SHA256SUMS -ErrorAction Stop
foreach ($file in $archives) {
    $expected = @(foreach ($line in $manifest) {
        if ($line -cmatch '^([0-9A-Fa-f]{64}) [ *](?:\./)?(.+)$' -and $Matches[2] -ceq $file) {
            $Matches[1]
        }
    })
    if ($expected.Count -ne 1) { throw "Expected one checksum entry for $file" }
    $actual = (Get-FileHash -LiteralPath $file -Algorithm SHA256 -ErrorAction Stop).Hash
    if ($actual -ne $expected[0]) { throw "Checksum mismatch: $file" }
    Write-Host "OK: $file"
}
```

macOS: `shasum -a 256 -c SHA256SUMS`. Linux: `sha256sum -c SHA256SUMS`.

**2. Controller** (host): extract `egresslab-controller-<os>-<arch>` anywhere and run `egresslab-controller-lab` and `egresslab-controller` from there.

**3. Runtime** (Linux guest, WSL2 or Lima). Copy `install-runtime.py` and
`verify-release.py` from the approved source revision to a trusted guest directory:
the installer runs the verifier beside it only when that file and its directory are
owned by root or the invoking user and not group- or world-writable (under `sudo`, root only).
The installer takes the Linux archive matching `uname -m` and verifies its approved
digest immediately before staging. On a new guest, with a unique machine ID and no
previous runtime files or vault, install the candidate as root.

```bash
sudo python3 -I "$INSTALLER" install "$GUEST_ARCHIVE" \
  --sha256 "$RUNTIME_SHA256" --version "$RELEASE_VERSION" --commit "$RELEASE_COMMIT"
```

For an upgrade, use the [maintenance procedure](#runtime-upgrade-and-interruption-recovery)
to release existing reservations, stop the old helper and pin the authority during
installation. Only a package with the maintenance-aware helper can be installed this way.

**4. Provision only what is new.** An existing environment keeps its signing key, vault, trust record and reservation authority; never create them again. A new environment follows the sections below: the helper, `trust-runtime`, the vault stage and `init-reservations`.

**Controllers.** Since Step 37 the HTTP controller and the desktop app's controller take a writer lock on their data directory. Stop a controller from an earlier release (it takes no lock) before starting a new one.

**Versions.** `RELEASE-INFO.txt` names the release version and commit. Since v0.3.0-alpha.4 `egresslab-controller` reports the release version in its startup log and health response; a build without `build-release.sh` reports `0.3.0-dev`. Earlier releases reported 0.1.0 (the control API version).

### Runtime upgrade and interruption recovery

Record the target runtime ID from `helper-info` before shutdown. Stop its endpoints
and confirm reservation release and retirement while its original helper is reachable.
Stop the helper, `egresslab-agent` and any other runtime process, pause their launchers and
finish any offline vault import. Keep the guest out of service during maintenance. Legacy helpers that predate the lock must
remain stopped, including instances started from other executable paths. On WSL,
take other runtimes sharing the same underlay into account before running maintenance.

Run the guest installer synchronously through the approved controller's host-side
maintenance command. Under the exclusive journal lock it checks that the target holds no
reservation and publishes a maintenance fence, `runtime-maintenance.json`, in the
reservation authority directory. Then it sends the snapshot and the fence's ticket to the
guest over stdin, without holding the journal lock while the guest runs. Use a
guest command that propagates its exit status and keeps sudo's input available for
the snapshot. For example, from macOS:

```bash
"$CONTROLLER_CLI" -approve with-runtime-maintenance "$RUNTIME_ID" \
  limactl shell "$INSTANCE" -- sudo -n python3 -I "$INSTALLER" install "$GUEST_ARCHIVE" \
  --sha256 "$RUNTIME_SHA256" --version "$RELEASE_VERSION" --commit "$RELEASE_COMMIT" \
  --reservations -
```

On Windows, use `wsl.exe --distribution DISTRO --exec sudo -n python3 -I` in place
of the Lima command. The installer checks the snapshot runtime against the guest's
machine identity. The host command and its direct stdin handoff provide the fresh
journal check. The snapshot is a local maintenance input.

Before writing `transaction.json`, and again before a resumed transaction replaces any
binary, the installer runs the candidate helper's `staged-vault-check` under its locks.
The candidate must open the existing vault. A refusal before the transaction keeps the
old release; one at resume leaves the transaction interrupted, for a rollback. With no
vault key and no vault data the check is skipped, unless the epoch ledger shows a used
runtime; vault data without its key is refused. A rollback skips the check. If staging cleanup fails after the commit,
the result has `cleanup_pending: true` and the next install retries the cleanup.
Every staging cleanup (before an install, after a commit or a rollback) first checks that
staging holds only root-owned `txn-*` directories and no mount. Anything else is kept and
refused, before the transaction or, after a commit, as `cleanup_pending`; remove it by hand.
The same cleanup removes the `.egresslab-XXXXXXXX` temporaries a killed write left in
`/usr/local/bin`, `/etc/egresslab`, `/var/lib/egresslab` and `maintenance/`. An unsafe one
(a link, another owner or mode, or too large) refuses every install before its transaction,
and after a commit it leaves `cleanup_pending` with staging kept; remove it by hand.
`install` also sets `/var/lib/egresslab` to 0755 before the transaction, or before it returns
for the release already installed, so the agent can look for the uninstall marker. The vault and `maintenance/` stay 0700.

On the host, check the candidate controller CLI against the existing data first:
1. Its `inspect-state-compatibility` and `runtimes` must succeed.
2. Its `public-key` must match the old CLI's.
3. Run the install through its `with-runtime-maintenance`.

Never run `init-key` or `init-reservations` to work around a compatibility failure. The
state versions a rollback needs are in "Upgrade and rollback compatibility" in
`docs/ARCHITECTURE.md`.

The guest installer takes `/var/lib/egresslab/maintenance/maintenance.lock`, checks
the helper process, socket and vault lock, and runs the approved candidate scanner
with `-require-empty`. It saves every candidate and previous binary before writing
`transaction.json`. It publishes the maintenance-aware helper before the other
executables at their regular-file paths under `/usr/local/bin`. The helper and its
offline vault commands hold the opposite side of the lock. The helper refuses an
unfinished transaction or uninstall, a mixed installed binary set or a stale running executable.
The committed receipt at `/etc/egresslab/installation.json` contains only the
version, revision, architecture and executable digests.

Use `sudo python3 -I "$INSTALLER" inspect` to inspect the installation. It reports
`absent`, `unmanaged` (binaries without a receipt), `interrupted` (an open transaction),
`uninstall_interrupted` (see [Runtime uninstall](#runtime-uninstall)),
`modified` (an installed binary no longer matches the receipt), `active` (the helper
runs or its socket exists), `activated` (stopped, and a helper has registered an epoch
here) or `activation_pending` (stopped, never activated). Provisioning runs only at
`activation_pending`; `provision-status` also reads an `activated` runtime. If it reports
`interrupted`, use `resume-runtime-maintenance` and substitute `resume` or
`rollback` for `install`, omitting the archive, version and digest arguments and
keeping `--reservations -`. Resume verifies the staged archive
contents before finishing the switch. Rollback verifies the staged prior binaries,
restores the previous receipt and restores the previous helper last. A fresh
installation can resume or roll back directly on the new guest. Keep the transaction
and its staging directory until it has been reconciled.

The helper and `egresslab-probe` ship and install together: the Entry probe passes the hop
namespace as `--namespace-fd 3`, which an older worker refuses. `scripts/soak/wsl-root.sh install`
is a development shortcut for a guest without a receipt; it refuses a runtime this installer
manages (a receipt or an open transaction) and takes the same maintenance lock.

Installation ends at `activation_pending`. Before provisioning, run
`sudo python3 -I "$INSTALLER" provision-status --agent-user "$(id -un)"`. It reads, and
changes nothing: the installation must be `activation_pending` or `activated`, each worker account is
`missing` or `present` with its IDs (refused if shared, root, a login shell or with
supplementary groups), and the vault is `uninitialized`, `key_present`, `recovery_required`
or `pending_import`. It always reports `activation_allowed: false` for now.

Provision worker accounts and the vault only for a new runtime, with the installer:

```bash
RUNTIME_ID=runtime_...   # from provision-status, checked against the intended guest
sudo python3 -I "$INSTALLER" prepare-provisioning --agent-user "$(id -un)" --runtime-id "$RUNTIME_ID" --approve
sudo /usr/local/bin/egresslab-helper vault-init   # only while the vault is uninitialized
```

`prepare-provisioning` refuses a running helper, another runtime ID, an installation not
`activation_pending`, vault data, a pending import or `helper-epochs.json` (signs of a
runtime already used; a runtime once trusted also needs its host authority checked), and
a lab left behind (`egresslab-lab-recover -require-empty`). It creates a missing
`egresslab-probe`, `egresslab-proxy` or `egresslab-relay` with `useradd --system --user-group
--no-create-home --shell /usr/sbin/nologin`, checks every account in place and changes
none (no `usermod`, `groupmod` or `userdel`): each worker needs its own group with no
other member, and no other local account may share its UID or primary GID. A group already
named for a missing worker is refused for review before any account is created. A run that
fails after one `useradd` keeps that account and continues from it next time. It then
makes `/etc/egresslab/vault`, `/var/lib/egresslab/vault` and the relay store
`/var/lib/egresslab/transport` at 0700. The vault itself stays the helper's: `vault-init`
writes only the key and its lock. The helper never creates the relay store: with
`-relay-uid` and `-relay-gid` (the `egresslab-relay` IDs) it refuses to start without it,
and once it holds its socket it retires every relay an earlier helper left. A slot it
cannot prove empty, such as one with an `egresslab-relay` process that carries no valid
slot tag, stays held and is logged; nothing is signalled. Install, upgrade, provisioning
and uninstall are refused while any process runs with the `egresslab-relay` UID or GID.

On the host, read the controller key and pair. `public-key` fails while no key exists;
run `init-key` once only for a new controller, never because `public-key` failed for
another reason.

```bash
PUBLIC_KEY="$("$CONTROLLER_CLI" public-key)"
FINGERPRINT="$(python3 -I -c 'import hashlib,sys; print(hashlib.sha256(bytes.fromhex(sys.argv[1])).hexdigest())' "$PUBLIC_KEY")"
printf '%s\n' "$PUBLIC_KEY" | limactl shell "$INSTANCE" -- sudo -n python3 -I "$INSTALLER" pair \
  --agent-user "$AGENT_USER" --runtime-id "$RUNTIME_ID" --fingerprint "$FINGERPRINT" --approve
```

`pair` needs both workers and the vault key. It writes `/etc/egresslab/helper-auth.pub`
(root, 0600) as the lowercase hex key and reports `configured`; the same key again is
`unchanged` and leaves the file as it is, and another key is refused, never rotated.
Both commands hold `maintenance.lock`, and `vault.lock` once the vault directory exists.
Neither authenticates the helper: `authenticated` and `activation_allowed` stay `false`
until the helper is started and verified.

Then install the ident.me pin. Choose and verify the address as in
[Multi-source helper](#multi-source-helper-step-29c4b) (resolve `4.ident.me`, check it
with pinned HTTPS), then let the installer write it:

```bash
sudo python3 -I "$INSTALLER" set-multi-probe-pin --runtime-id "$RUNTIME_ID" --address "$PIN" --approve
```

It accepts only a canonical IPv4 address and refuses anything but a fresh runtime. It
writes the file in a root-only staging directory under `/etc/egresslab` and runs
`egresslab-helper check-multi-probe-pin` on it, so the helper's own rules decide (no
`1.1.1.1`, no private address). Only then does it move the file to
`/etc/egresslab/multi-probe-pin` (root, 0600). The same address again is `unchanged`. A
different address is refused, never replaced; to move the pin on a used runtime, follow
the manual procedure with the helper stopped. `provision-status` reports
`multi_probe_pin: missing` or `present`. A stage directory a killed run left
(`.multi-probe-pin.` and 8 characters, root, 0700, holding at most the pin file) is
removed under the maintenance lock on the next run. Anything else under such a name is
refused for review.

If provisioning stopped part way, ask the installer where to continue:

```bash
sudo python3 -I "$INSTALLER" provision-recovery-status --agent-user "$(id -un)" \
  --runtime-id "$RUNTIME_ID" --fingerprint "$FINGERPRINT"
```

It reads only committed files (never a stage), takes no lock and writes nothing. Each
command it names checks everything again. `next_action` is one of:
- `resume_or_rollback`: an installation transaction is open; use J3.B's `resume` or
  `rollback`.
- `prepare-provisioning`: a worker or a vault directory is missing.
- `vault-init`: the vault has no key yet.
- `pair`: no controller key is paired.
- `set-multi-probe-pin`: no pin is committed.
- `start_managed_helper`: provisioning is complete.
- `review_used_runtime`: the installation is `activated` or `active`. A helper has run,
  so nothing is provisioned again, and the host authority must be checked first.

It refuses, for manual review, a pairing with another fingerprint, a group without its
worker, vault data without its key (or data, an import or an epoch ledger on a runtime
never activated), and an installation that is `absent`, `unmanaged` or `modified`. It
reports `pairing` (`missing` or `matches`), and on a fresh runtime also the workers, the
vault and the pin. `host_authority_checked` is always `false`: the guest cannot see the
controller's reservations. Nothing deletes a worker, a key, the vault, the epoch ledger
or the reservation journal to start again.

Then start the helper in the foreground for managed activation.

```bash
sudo /usr/local/bin/egresslab-helper -uid "$(id -u)" -gid "$(id -g)" \
  -auth-public-key-file /etc/egresslab/helper-auth.pub \
  -enable-lab-lifecycle -enable-vault -enable-tunnel \
  -enable-multi-probe -probe-uid "$(id -u egresslab-probe)" -probe-gid "$(id -g egresslab-probe)" \
  -enable-proxy -proxy-uid "$(id -u egresslab-proxy)" -proxy-gid "$(id -g egresslab-proxy)" \
  -experimental-tunnel-slots 2 -experimental-route-validation -experimental-route-traffic \
  -expected-runtime-id "$RUNTIME_ID" -expected-public-key-sha256 "$FINGERPRINT"
```

Give `-expected-runtime-id` and `-expected-public-key-sha256` both or neither. The helper
refuses to start if either is given empty, as from an unset variable. With both, it
refuses to start unless every one of these holds:
- The installation receipt exists, there is no unfinished transaction, and every
  installed digest matches.
- Lifecycle, vault, tunnel, the multi-source probe and the proxy are all enabled.
- The key file holds a controller key with that fingerprint.
- `/etc/machine-id` gives that runtime ID.

These checks run before the vault, the epoch witness and the socket. The managed
tunnel's preflight then has 30 s to pass: the kernel checks, no lab left behind, and no
EgressLab WireGuard link in the root namespace. A refused start leaves no socket, no
epoch entry and both locks free. The preflight refuses any lab left behind, so after a crash run
`egresslab-lab-recover` before a managed restart. Without the two flags the helper
starts as before: the preflight only logs, and `CreateLab` is refused later.

On the host, check readiness and the signed check, then trust:

```bash
"$CONTROLLER_CLI" -runtime lima -lima-instance "$INSTANCE" verify-runtime-readiness "$RUNTIME_ID" 6
"$CONTROLLER_CLI" -runtime lima -lima-instance "$INSTANCE" verify-runtime-authorization "$RUNTIME_ID" 6
"$CONTROLLER_CLI" -runtime lima -lima-instance "$INSTANCE" -approve trust-ready-runtime "$RUNTIME_ID" 6
```

`MIN_INTERFACE` is 3 (route) or 6 (Double-hop traffic). `verify-runtime-readiness`
reads `HelperInfo`, the controller key, the multi-source policy, the lab list and
`HelperInfo` again, and writes nothing. It requires all of the following:
- An authorized, valid identity with this runtime ID and this controller's fingerprint.
- At least the given interface.
- A `PermitMultiProbeV2` or `PermitRouteProbeV1` policy for the same helper epoch.
- No labs.
- No helper restart between the two `HelperInfo` reads.

`verify-runtime-authorization` runs the readiness check, then signs a
`ProvisioningCheckV1` capability with the same key (30 s, a fresh nonce, bound to the
reported helper epoch). It sends it once through `egresslab-helperctl
authorize-provisioning`, on stdin, then reads `HelperInfo` again. The capability binds
nothing and the helper accepts it only through `AuthorizeCheck`: no lab, tunnel or
stream. The result adds `capability_verified: true` and writes nothing. It shows that
the helper accepted this controller's signature for its current epoch. The helper signs
nothing back, so this is still not mutual authentication.

`trust-ready-runtime` runs the authorization check, reads the lab list and `HelperInfo`
again, and only then trusts exactly that identity, in the same runtime store
`trust-runtime` uses. It refuses a helper or helperctl without the signed check (older
than J3.C.10) and never falls back to readiness alone. On WSL, these commands need
`-wsl-distro`. The output has no `authenticated` field. `trust-runtime` and the desktop
flow are unchanged.

State, signing keys, vault contents and reservation history stay in their existing
locations across the binary transaction. Use the existing format readers when
checking a migration. A binary rollback only reconciles a pending installation.

#### Maintenance fence and receipt

The fence has no expiry. Nothing removes it on a timeout, a process check or an
unreachable guest. While it exists:
- No reservation commits for the target runtime (Single-hop, Double-hop and route rebuild
  are all checked at the commit), and `untrust-runtime` and `abandon-runtime` refuse it, with
  `RUNTIME_MAINTENANCE_PENDING`. Other runtimes reserve as usual.
- The authority takes no second maintenance: there is one fence per authority.
- A damaged fence (unreadable, not canonical, or for another authority) refuses every
  reservation of the authority with `RUNTIME_MAINTENANCE_INVALID`. Review it by hand.

The guest installer takes the ticket under its maintenance lock, before it changes anything,
idempotent installs and cleanup included. It refuses a snapshot without a ticket, a ticket for
another runtime or authority, and one whose key is not the paired controller key. It pins the
ticket in `maintenance/pending.json` until the ticket is sealed, so a resume continues only
under that ticket and authority. It also refuses while any runtime process runs, the agent
included. When the operation leaves a stable runtime (`absent`, `activation_pending` or
`activated`, with no transaction and no uninstall marker), it writes the sealed receipt
`maintenance/completed/MAINTENANCE_ID.json` and adds it to its result as `maintenance`. A sealed
ticket never starts anything again. The receipts are never removed, uninstall included; at
4096 of them the installer refuses new maintenance.

The host removes the fence only when the guest command exits 0 and prints exactly one JSON
object whose `maintenance` is the sealed receipt of the pending fence. Output still arriving 5 s
after the command exits is cut off and not read. It reads that fence
again under the exclusive journal lock first. Otherwise the fence stays, and the command
names it:
- `maintenance-status` reads the fence and changes nothing.
- `resume-runtime-maintenance RUNTIME_ID COMMAND...` sends the same ticket to a new guest
  command. Use `seal-maintenance --reservations -` first. It returns the receipt of a sealed
  ticket and runs nothing. On a stable runtime it seals the ticket and installs nothing. If
  the guest is `interrupted`, resume with `resume` or `rollback` instead, and with `uninstall`
  after an interrupted uninstall.

```bash
"$CONTROLLER_CLI" maintenance-status
"$CONTROLLER_CLI" -approve resume-runtime-maintenance "$RUNTIME_ID" \
  limactl shell "$INSTANCE" -- sudo -n python3 -I "$INSTALLER" seal-maintenance --reservations -
```

Release compatibility gate (J4.G). The controller, desktop sidecar, installer and helper of an
authority come from one verified release:
- Verify the archives as above, and copy `install-runtime.py` and `verify-release.py` from that
  release's commit (`RELEASE_COMMIT`); `SHA256SUMS` does not cover them.
- Never go back to a controller, sidecar or installer older than the fence (160d5bd) on an
  authority that has used it. The installer refuses an older or replaced release, and a snapshot
  without a ticket, which an older controller sends. An older controller run outside this
  procedure ignores the fence, and nothing stops it.
- Never roll back the reservation journal (the recovery contract in `docs/ARCHITECTURE.md`).
- Never run a runtime and a clone with the same machine ID at the same time.

The receipt is read from the stdout of the command given to the controller. It is matched to the
ticket, not signed: it shows which ticket was sealed, not which program sealed it. Run only the
installer from the release's commit over the runtime's own transport (`limactl shell`, `wsl.exe --exec`); another
wrapper is an administrator's choice in the lab CLI.

There is no command that removes a fence without the guest's receipt (the owner's decision,
2026-12-10). If the guest is lost while its fence is pending, restore it:
1. Restore the guest from a backup of its disk. The backup must keep `/etc/machine-id`, so the
   runtime ID and the pairing stay the same. Never start the lost copy again: it has the same
   runtime ID, and its pinned ticket is refused for review by hand.
2. Run the resume against the restored guest. Use `seal-maintenance` on a stable runtime, or
   `resume`, `rollback` or `uninstall` if the backup holds an interrupted transaction or
   uninstall.

```bash
"$CONTROLLER_CLI" -approve resume-runtime-maintenance "$RUNTIME_ID" \
  limactl shell "$RESTORED_INSTANCE" -- sudo -n python3 -I "$INSTALLER" seal-maintenance --reservations -
```

Without a backup, the fence stays. It then blocks every later maintenance of the authority, and
untrust and abandon of that runtime.

#### J3.A and J3.B validation

Two local release builds supplied the test artifacts. All eight archives in the
first build passed verification, including a macOS ARM64 controller paired with
a Linux amd64 runtime. The compressed archives were under 24 MiB. The local
artifacts used SHA-256 checks and were outside the hosted attestation workflow.

In isolated mount and network namespaces on the disposable Lima guest, installed
six binaries at their normal paths and initialized a temporary controller authority
and guest vault key. The installer refused an active helper. The empty-runtime
command refused a leftover underlay table and rejected the combined delete and
require-empty flags.

Forced the installer to exit after publishing the replacement helper but before
publishing its companions. Helper startup refused the interrupted transaction.
Rollback restored all six previous hashes even after damaging the staged candidate
helper. A second interrupted upgrade resumed, verified the new set and allowed
the helper to start. The guest vault key and pairing public key matched their
original hashes. The test ended with no helper socket or named lab namespace.

Hosted provenance, fresh WSL deployment, desktop first-run provisioning and full
migration and uninstall acceptance remain open. Fresh WSL deployment and the migration and
uninstall acceptance were done later: see "J3.E WSL record".

#### J3.C.01 to J3.C.06 validation (2026-12-09)

A new Lima guest, `egresslab-j3c` (Ubuntu 24.04, arm64), the `v0.3.0-fix.1209` runtime
archive, and the installer from the working tree in a root-owned `/opt/egresslab-installer`.
The controller CLI was built from the tree and ran under a scratch HOME with a throwaway
keychain. The helper was never started. Logs are in `~/egresslab-j3c-20261209/logs`.

- `install` from `absent` ended at `activation_pending`.
- `provision-status` reported both workers `missing` and the vault `uninitialized`. The two
  trees and the hashes of `/etc/passwd`, `/etc/group`, `/etc/shadow` and `/etc/gshadow` were
  the same before and after.
- `prepare-provisioning` refused a missing `--approve`, another runtime ID and an unknown
  agent user, each changing nothing. It then created `egresslab-probe` (999:988) and
  `egresslab-proxy` (997:987), each in its own group only, with `/usr/sbin/nologin`, and both
  vault directories at 0700. A second run left the account files as they were; it added only
  the empty `vault.lock`.
- `vault-init` wrote only the 32-byte key (0600) and `vault.lock`; a second run refused.
- Controller: `public-key` before `init-key` failed with "signing key not initialized" and
  left the keychain file alone; a second `init-key` refused and kept the key.
- `pair`, run from macOS through `limactl shell`, refused a wrong fingerprint, a truncated key,
  a missing `--approve` and another runtime ID, changing nothing. It then wrote
  `helper-auth.pub` (root, 0600, one link, 65 bytes, the same SHA-256 as the `public-key`
  output) and reported `configured`. A second run reported `unchanged` with the same inode
  and mtime, and another key was refused with the file untouched.
- The runtime ended at `activation_pending`, with no helper socket or process. The real
  keychain list and the real data directory on the Mac were unchanged.

#### J3.C.07 and J3.C.08 validation (2026-12-09)

**Setup**
- The same guest and scratch controller key as above.
- A local release, `v0.3.0-j3c.1209`, built with `build-release.sh` from a scratch clone of
  the tree with one throwaway commit (869fb58). Its runtime and its macOS controller CLI
  come from that one build.
- The upgrade went through the controller's `with-runtime-maintenance` with a scratch
  reservation authority under the scratch HOME. The child `limactl` needs
  `LIMA_HOME=~/.lima` when HOME is replaced. The runtime stayed `activation_pending`.
- The ident.me pin was installed by hand; `set-multi-probe-pin` came later.
- Logs are in `~/egresslab-j3c-20261209/logs/j3c78`.

**Refused starts.** Each case below ended with exit 1. Each left no socket, no
`helper-epochs.json` and both locks free, and the installation read `activation_pending`
again afterwards.
- An invalid runtime ID, a missing fingerprint and an uppercase fingerprint were refused at
  flag parsing.
- A wrong fingerprint, a wrong runtime ID, no key file, no proxy, and no tunnel or probe were
  refused before the vault.
- The receipt moved aside was refused (the installation read `unmanaged` meanwhile).
- An empty `transaction.json` was refused as interrupted.
- `maintenance.lock` held by `flock` was refused as unavailable.
- `vault.lock` held by `flock` was refused as "vault is in use".

**Legacy start.** A read-only start with only `-uid -gid` still listened, reported
`authorization_configured: false` and stopped cleanly.

**Managed start.**
- The socket appeared 0.10 s after launch. That bounds the strict preflight from above,
  well under its 30 s limit on Lima; the preflight was not timed alone.
- `helper-info` reported interface 6, and the policy was `PermitMultiProbeV2`.
- `verify-runtime-readiness` passed at levels 6 and 3. Another runtime ID was refused with
  `RUNTIME_UNTRUSTED`, level 5 with usage, and `trust-ready-runtime` without `-approve` was
  refused. The scratch `runtimes.json` did not exist through all of these.
- `-approve trust-ready-runtime` then wrote the runtime with the reported identity. A second
  run returned the same record.

**Shutdown and restart.**
- SIGTERM stopped the helper in about 50 ms with exit 0, removed the socket and freed both
  locks.
- A restart with the same flags kept the runtime ID and fingerprint, took a new helper epoch
  (the ledger now holds both), passed readiness, and left `runtimes.json` unchanged. A
  second SIGTERM stopped it cleanly.

**After the run.**
- The guest gained only `/etc/egresslab/multi-probe-pin` and `helper-epochs.json`.
- The real keychain list and data files on the Mac were unchanged.
- Not run live: a kernel preflight failure, a modified digest, a secure-storage failure and
  fresh WSL. Unit tests cover `activationPreflight`, the receipt and digest checks, and the
  controller's key errors. A live preflight refusal came later, on the gap-fix build (a root
  tunnel link, below).
- The network-agent suites ran on this guest as the normal user without `-race`, and again
  with and without `-race` on the `egresslab` guest; root-only tests skipped.
- Afterwards the guest, the scratch clone, keychain, authority and data were deleted. Only
  the logs were kept.

#### J3.C gap fixes validation (2026-12-09)

The fixes add `set-multi-probe-pin`, the `activated` installation state, and the managed
tunnel's preflight at a managed start.

**Setup**
- A new Lima guest, `egresslab-j3c2`.
- A local `v0.3.0-j3c.2` release, built from a scratch clone of the tree with one
  throwaway commit (6d09e13).
- A new scratch controller key.
- Logs are in `~/egresslab-j3c2-20261209/logs`.

**Provisioning**
- The fresh install, `prepare-provisioning`, `vault-init` and `pair` passed.
  `provision-status` reported `multi_probe_pin: missing`.

**`set-multi-probe-pin`**
- It refused, leaving no file or staging directory:
  - a missing `--approve`;
  - another runtime ID;
  - `09.9.9.9`;
  - `1.1.1.1` and `10.0.0.1`, which the helper's check refused.
- It then wrote the verified address (root, 0600, one link). A second run reported
  `unchanged`, and another address was refused with the tree unchanged.
- `provision-status` then reported `present`.

**Managed starts** (this build ran only these; the refusal set, legacy start and restart
above ran on 869fb58)
- With a dummy `egwg0000abcd` link in the root namespace, a managed start was refused at
  the preflight ("unexpected root tunnel link"). It left no socket or epoch, and both
  locks were free.
- After the link was removed, the managed start passed: the socket came up in about
  100 ms. Readiness at level 6 and `trust-ready-runtime` passed.

**After SIGTERM**
- The helper exited 0. `inspect` and `provision-status` read `activated`.
- `prepare-provisioning`, `pair` and `set-multi-probe-pin` were refused with "not
  activated".

**Cleanup**
- The guest, the scratch clone, key and data were deleted. The real keychain list and data
  files on the Mac were unchanged.

#### J3.C.09 and J3.C.10 validation (2026-12-09)

**Setup**
- A new Lima guest, `egresslab-j3c3`.
- A local `v0.3.0-j3c.3` release, built from a scratch clone of the tree with one
  throwaway commit (9c20386).
- A new scratch controller key in a scratch keychain.
- Logs are in `~/egresslab-j3c3-20261209/logs`.

**Interrupted provisioning.** The interrupted states were made by hand, with the
installer's own steps or plain account commands in the disposable guest. Each diagnostic
left the tree hash of `/etc/egresslab` and `/var/lib/egresslab` unchanged.
- A group `egresslab-proxy` without its account: the diagnostic and `prepare-provisioning`
  were refused for review, and no account was created.
- Only `egresslab-probe` present: `prepare-provisioning` was named, and the run created
  only the proxy, keeping the probe's IDs.
  - The first pass also had no vault directories and no key. Its diagnostic output was
    lost to a bug in the test script, so the state was rebuilt by removing the proxy
    account in the guest.
- The vault key in place: `pair` was named, and a second `vault-init` was refused with the
  key unchanged.
- After `pair` (as if its response were lost): `set-multi-probe-pin` was named with
  `pairing: matches`. `pair` again reported `unchanged`.
- Another fingerprint was refused: "paired with another controller key".
- A leftover pin stage (`.multi-probe-pin.abcd1234` holding a pin) beside a foreign one
  holding another file:
  - The diagnostic still named `set-multi-probe-pin`.
  - `set-multi-probe-pin` was refused ("Unsafe provisioning stage") with both stages
    kept.
  - Once the foreign stage was removed by hand, it cleared the leftover and configured
    the verified pin.
- Fully provisioned: `start_managed_helper`. While running: `review_used_runtime` with
  `active`. After SIGTERM: `review_used_runtime` with `activated`, `prepare-provisioning`
  refused, and the epoch ledger kept.

**Signed check**
- Managed start: socket after about 100 ms.
- `verify-runtime-readiness 6` passed. `verify-runtime-authorization` at 6 and 3 reported
  `capability_verified: true` with no runtime store written.
- Another runtime ID was refused before any check, and `trust-ready-runtime` without
  `-approve` was refused.
- `-approve trust-ready-runtime` wrote the runtime.
- Unsigned forgeries sent by hand through `authorize-provisioning` were each refused
  `AUTHORIZATION_DENIED`: a random signature, another helper epoch, a `CreateLab` intent,
  and a check intent with a profile ID.
  - All of them carried a random signature, so only the epoch and intent cases failed on
    their own check.
  - An expired forgery was refused too, but at the signature. The unit and Linux tests
    prove expiry and replay.
  - An unknown nested field was refused `INVALID_REQUEST` by helperctl.
- The helper log has no capability text.

**Restart**
- After SIGTERM (exit 0) and a restart, the new helper epoch passed
  `verify-runtime-authorization`.
- `trust-ready-runtime` again left the runtime store byte for byte the same.

**Linux tests**
- The `helperipc`, `helperauth`, `egresslab-helperctl` and `egresslab-helper` test
  binaries passed in the guest, including the two provisioning-check IPC tests.

**Not run live**
- The `vault-init` diagnostic step, vault data without its key, and an interrupted binary
  transaction. These are unit-tested.
- A helper older than J3.C.10 behind `trust-ready-runtime`. The fakes cover the refusal.
- Fresh WSL.

**Cleanup**
- The guest, the scratch clone, keychain, key and data were deleted. The real keychain
  list and data files on the Mac were unchanged.

#### J3.D.01 to J3.D.03 validation (2026-12-09)

**Setup**
- Windows 11, and the WSL distro `egresslab-kernel` for the Linux-only helper code. The
  tree was 2c7397b plus the uncommitted J3.D changes, copied into a scratch clone.
- Cross-version runs used the store and vault packages of older revisions, taken with
  `git archive` into scratch directories, each with a throwaway test file. No release
  binary, helper process, runtime or real vault was involved.
- The test files, scripts and logs are in `C:\EgressLabAcceptance\j3d-20261209`.

**Cross-version**
- Older writers, current reader: state from 4eea57c (version 1) and from 6d128ed
  (version 2, one Double-hop profile) loaded with every profile and endpoint ID, the
  endpoint settings and the route. The inspection reported stored and effective 1, and 2.
  A vault from de4f144 opened with its stage ID.
- Current writer, older readers: the results are the matrix in "Upgrade and rollback
  compatibility" in `docs/ARCHITECTURE.md`, its last row with a version 99 file and a
  file that is not JSON. A version 2 state whose Double-hop profile was deleted is saved
  as version 1 and read by all three; a vault whose route profile was revoked is saved
  as version 1 and read by de4f144.
- Every refused file stayed byte for byte unchanged.

**Suites**
- Windows, the CI steps: for both Go modules `gofmt`, `go vet` on the six CI targets and
  `go test`; the `acceptancelinger` build; svelte-check, vitest, Prettier,
  `cargo fmt --check`, `clippy --locked --all-targets -D warnings` and `cargo test --locked`.
  `-race` does not run here, as no C compiler is installed for cgo.
- `egresslab-kernel`: the network-agent and the controller with `go vet`, and their
  tests with and without `-race`; the 91 Python tests under `scripts`. After the review
  fixes, the network-agent tests again, and the helper package with `-race`.
- Not run here: the desktop clipboard exclusion against a live Windows clipboard history.

**Not done**
- Release binaries of two revisions on a disposable guest: an old helper writing a real
  vault, the new one reading it, and a rollback.
- The controller signing key, the reservation journal, and runtime trust and bindings
  across a real upgrade.
- A live `vault-check` as root on an installed runtime.

**Cleanup**
- The scratch clones in the `egresslab-kernel` home were deleted.

#### J3.D.04 and J3.D.05 validation (2026-12-09)

**Setup**
- Tests: `egresslab-kernel`, from a scratch clone of d09c2a9 plus the uncommitted J3.D.04–05
  changes, the repeated-key fix included.
- Live, offline only: a disposable distro, `egresslab-j3d45`, registered in place from a copy of
  `egresslab-kernel`'s disk, with a new machine ID and the earlier install removed. Release
  builds: d09c2a9 as v0.9.1 and v0.9.2, the J3.D.04–05 tree as v0.9.3, linux/amd64. No helper
  ran, Ubuntu-22.04 was not touched, and the shared root network namespace had no table or
  `egwg` link before or after. WireGuard configs were generated; the reservation snapshot was
  synthetic with no holds.
- The Go tests use real lock files and kernel `flock`, with descriptors on the locking open
  file description; one runs the check in a child process given the locks as extra files.
- The installer tests run a fake candidate that refuses unless, for each descriptor, a fresh
  open of its lock file cannot lock it and the descriptor can.
- Logs and scripts are in `C:\EgressLabAcceptance\j3d-20261209`.

**Results**
- The candidate read vaults at versions 1 and 2 and an empty one. Each refusal in
  "Upgrade and rollback compatibility" kept the old release, the vault key and data
  byte for byte, and left no stage. A timeout changed nothing.
- The check's exit left both locks held exclusively, with their flags. An unlocked or shared
  descriptor was refused without the check taking the lock. The child had no socket open
  when the check returned (open descriptors only, not a trace).
- A refusal at resume kept the transaction interrupted; the rollback after it, with the
  candidate helper overwritten, restored the old release. An upgrade ran the check once.
- 18 mutations of the gate, its placement, the descriptor passing, the lock checks and the
  cleanup handling each made a test fail.
- Live: v0.9.1's helper initialized the vault and staged a legacy stage. d09c2a9's own vault code
  added Entry and Exit stages (a throwaway test, as no helper ran), giving a version 2 vault.
  - The upgrade to v0.9.2, whose helper lacks the command, was refused; v0.9.1 stayed.
  - The upgrade to v0.9.3 passed. The vault key and data were byte for byte unchanged after
    both, with no stage left, and v0.9.3's `vault-check` read the vault.
  - The installed helper refused `staged-vault-check`; a downgrade to v0.9.2 was refused.

**Suites**
- `egresslab-kernel`: network-agent `go vet` and tests with and without `-race`; controller
  `go vet` and tests; the 95 Python tests under `scripts`.
- Windows: network-agent `gofmt`, `go vet` on the six CI targets and `go test`.

**Not done**
- Entry and Exit stages written by a running helper (`StageRouteConfig`).
- The controller key and bindings across the upgrade, and the signed authorization after the
  restart: both need a running helper.
- The host-side procedure with a candidate controller CLI.
- A resume and a rollback on the guest (tests only).

**Cleanup**
- The scratch clone in the `egresslab-kernel` home was deleted. `egresslab-j3d45` was
  unregistered and its disk deleted.

### Runtime uninstall

`install-runtime.py uninstall` removes the runtime and nothing else (J3.D.06):
- Removed: the six binaries in `/usr/local/bin`, the receipt, the `txn-*` directories in
  `maintenance/staging`, and the temporaries a killed write left in `/usr/local/bin`,
  `/etc/egresslab`, `/var/lib/egresslab` or `maintenance/` (`.egresslab-` and 8 characters, as
  `tempfile` names them; other names stay).
- Kept: the vault key, data and stages, the pairing key, the multi-probe pin, the epoch ledger,
  the worker accounts, `/etc/machine-id`, `maintenance.lock` and `maintenance/` (their lock
  works by inode). On the host: the signing key, the reservation authority, the journal and the
  trust record.
- Removing configuration and purging data are separate manual steps; there is no `--purge`.

1. Record the runtime ID, stop its endpoints and confirm reservation release and retirement,
   as for an upgrade.
2. Stop the helper, `egresslab-agent` and any other runtime process, and pause their launchers.
3. Run it through the host maintenance command:

```bash
"$CONTROLLER_CLI" -approve with-runtime-maintenance "$RUNTIME_ID" \
  limactl shell "$INSTANCE" -- sudo -n python3 -I "$INSTALLER" uninstall --approve --reservations -
```

A killed uninstall keeps the fence; run the same `uninstall` through `resume-runtime-maintenance`.

On Windows, use `wsl.exe --distribution DISTRO --exec sudo -n python3 -I` in place of the Lima
command. The result is `{"state": "absent", "uninstalled": true, "data_preserved": true}` with
the architecture and the sealed `maintenance` receipt; on a runtime already absent it adds
`already_absent: true`.

It refuses, with nothing removed:
- Without `--approve`, with a reservation for the runtime, or with a snapshot for another runtime.
- Without a maintenance ticket, or with a ticket already sealed.
- On an `active`, `modified`, `unmanaged` or `interrupted` runtime, or with a helper socket.
- While any process runs a runtime executable, by name, the agent and deleted executables
  included.
- When the installed scanner finds a lab, on an unsafe temporary, on a staging entry other than
  a root-owned `txn-*` directory, or on any mount inside staging (bind mounts included).

Then it writes `/var/lib/egresslab/uninstall.pending` (runtime ID, authority, receipt) and checks
the processes and the helper socket again. It removes the binaries with the scanner last, then
the receipt, staging and temporaries, syncs each directory it changed, and removes the marker
last. A process found after removal began stops it with the marker in place; resume once it is
stopped. On a runtime already absent it still refuses a running runtime process.

While the marker exists:
- `inspect` reports `uninstall_interrupted`; `install`, `resume`, `rollback` and provisioning refuse.
- The helper and the agent refuse to start. The agent also refuses when it cannot look for the
  marker: a `/var/lib/egresslab` that a helper created without the installer is 0700, and the
  agent then refuses until a managed `install` sets it to 0755. Before the fix in the "J3.E WSL
  record", installing the release already installed did not.
- Helpers before J3.D.06 ignore the marker, so a resume checks the processes again and, while
  the scanner remains, scans for labs again.
- `scripts/soak/wsl-root.sh` refuses `install`, `start-helper` and `stage` while the marker,
  or a link in its place, exists.
- Run the same command to resume. It goes on only with the same authority, runtime and
  receipt, and checks each remaining binary against the receipt. It first syncs every directory
  the killed run changed, and checks processes and the socket again just before removing.
- Files the removal order cannot leave (a binary gone out of order, binaries without the
  receipt) are refused for review by hand.
- A marker together with `transaction.json`, or an invalid marker, is refused for review by hand.

A reinstall is a normal `install`. It reuses the vault and the pairing, and with the epoch ledger
kept it ends at `activated`. With no receipt the version guard does not apply; the vault check
does. Run `untrust-runtime` only when the runtime will not come back, and never while a lab
remains. It refuses a runtime that still holds a reservation (`RUNTIME_RESERVATION_HELD`).

For a runtime destroyed while it holds one (for example a deleted WSL distribution or Lima
instance), `-approve abandon-runtime RUNTIME_ID` removes the runtime and its bindings and keeps
the holds. The IP stays reserved, and that profile cannot reserve again or be deleted, so create a
new profile. If the runtime turns out to exist, trust it again and run `release-egress`. Never
delete the reservation authority or the signing key.

#### J3.D.06 and J3.D.07 validation (2026-12-10)

**Setup**
- Tests only. `egresslab-kernel`, from a scratch clone of cea8924 plus the uncommitted J3.D.06
  changes. No runtime was installed, uninstalled or started on any distro.
- The installer tests run on a temporary root with fake `/proc` entries and `mountinfo`, a
  mocked lab scanner, and the fake candidate helper for the reinstall. The agent's
  permission case ran as uid 65534.
- Logs and scripts are in `C:\EgressLabAcceptance\j3d06-20261210`.

**Results**
- J3.D.07 checklist: 30 of 35 items by tests.
  - Safe uninstall, 8 of 8: approval, a reservation, a running helper, a stale socket, a lab,
    a modified binary, an unmanaged runtime (kept), and the marker stopping the helper.
  - Interrupted uninstall, 8 of 8: a crash before the marker, after it, after the helper, after
    the scanner, after the receipt and before the marker's removal, each resumed; a changed
    authority (ID or fingerprint), receipt or marker refused.
  - Data preservation, 8 of 10: vault key and data, pairing key, pin, epoch ledger, account
    files and machine ID kept byte for byte with their inodes, as were both lock files. The vault
    data and account files are stand-ins, not a sealed vault or real accounts. The host signing key and the journal are host-side; the installer only reads the
    snapshot.
  - Migration, 6 of 9, from the J3.D.01–05 runs above.
- Every run fsyncs before it relies on earlier removals and before the marker goes.
- A reinstall after the uninstall reused the vault and the pairing and ended `activated`.
- 40 mutations of the checks, their order, the marker, the syncs and both startup guards each
  made a test fail.
- Two Codex reviews: their findings on durability, staging mounts, temporary names,
  inconsistent resumes, late process and socket checks and `inspect` were fixed. Left: the
  agent clear on `EACCES` (fixed in J3.D.08), approval checked after the maintenance lock is
  created, and matching runtime processes by name.

**Suites**
- `egresslab-kernel`: network-agent `go vet` and tests with and without `-race`; controller
  `go vet` and tests with and without `-race`; the 116 Python tests under `scripts`, as root and
  as uid 65534.
- Windows: network-agent `gofmt`, `go vet` on the six CI targets and `go test`.

**Not done**
- The live J3.D.07 run: a guest with a running helper, Entry and Exit staged through
  `StageRouteConfig`, the host procedure with a candidate controller CLI, the signed
  authorization after a restart, and an uninstall and reinstall on a real guest.

#### J3.D.08 and J3.E validation on Lima (2026-12-10)

**Setup**
- Releases, all from fixed revisions:
  - baseline `v0.3.0-j3e.1`, from d09c2a9;
  - candidate `v0.3.0-j3e.2` and `v0.3.0-j3e.3`, both from one scratch commit (a9acc7c), which
    is df54b2a plus the uncommitted J3.D.08 fixes. Its code trees are `services` 794c6e0 and
    `scripts` e64f710; a commit of the same code has the same trees.
  - The second candidate label exists only so a resume has a newer version to go to.
- Host: macOS (Darwin 24.3.0, arm64).
- Guests: two new Lima guests (Ubuntu 24.04, kernel 6.8.0-147, arm64):
  - `egresslab-j3e-lima`, for the baseline install, the upgrade and the faults;
  - `egresslab-j3e-lima2`, for a fresh install of the candidate.
- Controller: for each guest, its own scratch `HOME`, keychain, data directory and
  reservation authority. Every controller command ran through a wrapper that sets them.
- The profiles were made through the baseline controller's HTTP API on a private port. The
  Entry and Exit configs were throwaway WireGuard configs with random keys; nothing connected.
- Interruptions were SIGKILLs that `strace` delivered on the installer's `rename` or `unlink` of
  one path (`-P`), checked first on a scratch directory: the call never took effect. Children
  were not traced, and the release has no hook.
- Logs are in `~/egresslab-j3e-20261210/logs`.

**J3.E.01, releases**
- `verify-release.py` accepted all three releases for each of the 12 host and guest pairs.
- A wrong version, a wrong commit and a flipped byte were refused.

**J3.E.02 and J3.E.04, fresh install and provisioning**

Baseline, on `egresslab-j3e-lima`:
- The baseline installer installed the baseline: `activation_pending`, with the receipt's
  version, commit, architecture and six binaries; `/var/lib/egresslab` 0755.
- `prepare-provisioning`, `vault-init`, the scratch `init-key`, `pair` and the pin followed.
  `provision-recovery-status` then named `start_managed_helper`.
- The managed helper started in about 50 ms. `verify-runtime-authorization 6` reported
  `capability_verified: true`, this runtime and fingerprint, interface 6 and an empty
  inventory, and `trust-ready-runtime` trusted it.
- After SIGTERM (exit 0) and a restart, a new helper epoch passed the check again.

Candidate (`v0.3.0-j3e.3` with the candidate installer), on `egresslab-j3e-lima2`, which had
no `/var/lib/egresslab` or `/etc/egresslab`:
- `install` ended `activation_pending`, with the receipt's version, commit, architecture and
  six binaries. The receipt was 0644 root, `/var/lib/egresslab` 0755 and `maintenance/` 0700.
- `prepare-provisioning` created both worker accounts. `vault-init` made the vault (0700); a
  second `vault-init` refused and left the key unchanged.
- `pair` took the new scratch controller key. Another key was refused ("Runtime is paired
  with another controller key"), and the same key again reported `unchanged`.
- After the pin, `provision-recovery-status` named `start_managed_helper`.
- The managed helper started, and the agent started as the normal user.
  `verify-runtime-readiness` and `verify-runtime-authorization 6` passed (identity, policy,
  capability, empty inventory). A second `trust-ready-runtime` left `runtimes.json` unchanged.
- After SIGTERM (exit 0) and a restart, a new helper epoch passed the check again, and
  `inspect` reported `activated`.

**J3.E.05, upgrade**
- With the baseline helper running, both profiles were bound by `create-lab` and
  `create-route-lab` and their labs deleted. Entry and Exit were then staged with
  `route-stage-config`.
  - An Exit endpoint in a documentation range was refused: the exit endpoint must be a public
    IPv4 address.
- The candidate CLI read the baseline data: `inspect-state-compatibility` (version 2,
  compatible), `runtimes`, `list-reservations` (none), and the same public key.
- `with-runtime-maintenance` with the candidate installer upgraded to `v0.3.0-j3e.2`.
- These were unchanged byte for byte: `state.json`, `runtimes.json`, the journal, the
  authority, the controller key, the vault key and data, `helper-auth.pub`, the pin, the
  machine ID and the worker accounts. The receipt named the candidate.
- The candidate helper read Entry and Exit with the same stage IDs. A new helper epoch passed
  `verify-runtime-authorization`, and `trust-ready-runtime` left `runtimes.json` unchanged.

**J3.E.06, interrupted upgrade**
- Killed at the helper's rename, after `transaction.json`: `interrupted`, all six binaries
  the baseline's. `rollback` restored the baseline capture exactly.
- Killed at the agent's rename, after the helper: `interrupted` with the candidate helper.
  - With a staged candidate binary corrupted by hand, `resume` was refused ("Staged runtime
    fingerprint mismatch") and changed nothing; `rollback` restored the baseline.
  - The same kill on `v0.3.0-j3e.2` to `.3` was resumed to `.3` with all data unchanged.
- A modified installed binary was refused ("Previous runtime fingerprints do not match its
  receipt"), and so were both downgrades.
- A snapshot with a hold for this runtime was refused by `install` and `uninstall`. The
  snapshot was made by hand, so this shows only the guest side.

**J3.E.07, interrupted uninstall**
- `uninstall` was refused while the helper ran ("Runtime is busy") and while a process ran a
  runtime executable's name.
- Killed at the `unlink` of:
  1. the agent (after the marker);
  2. `egresslab-helperctl` (one binary gone);
  3. the receipt (the scanner gone);
  4. the marker (the receipt gone).
- Each left `uninstall_interrupted`, with exactly the files the removal order allows.
- After the first:
  - the helper refused to start ("runtime uninstall is incomplete; resume uninstall"), with
    no socket, and so did the agent;
  - `install` was refused;
  - a resume was refused under another authority ID or key (hand-made snapshots, guest side)
    and while a runtime-named process ran.
- Each resume under the same authority ended `absent`, with all data unchanged.

**J3.E.08, reinstall**
- From `absent` with the data kept, `install` ended `activated`.
- `vault-init` refused, with the key unchanged.
- `pair` refused both another key and the same key with the same message ("Expected a
  stopped, verified runtime, not activated"): pairing is closed on an activated runtime, so
  the key was not compared here. The key comparison was shown on the fresh guest.
- `provision-recovery-status` named `review_used_runtime`.
- The helper started, Entry and Exit kept their stage IDs, and the signed check passed.
- Nine uninstalls (four of them interrupted) and nine reinstalls left every user file byte for
  byte the same.

**J3.D.08 fixes, live**
- As the normal user, the installed agent started with `/var/lib/egresslab` 0755. It refused
  with the marker, and with the directory set to 0700 by hand ("cannot verify runtime
  maintenance state"). The next managed install set it back to 0755, and the agent started.
- `check-wsl-root.sh`, as root on the guest once the worker accounts existed: 97 of 97, with
  the six new marker cases. On a guest without them, its `start-helper` cases fail first, as
  before.

**Suites**
- macOS: network-agent and controller `go vet` (darwin, linux, windows) and `go test`, both
  with and without `-race`; network-agent `gofmt`.
- Guest: the 12 network-agent test binaries (linux/arm64, without `-race`), each run from its
  package directory; the 119 Python tests under `scripts` as the user (umask 0002), as root
  and as uid 65534.
- Mutations: 10 of 10 caught. Two were in the agent guard, four in the installer (staging
  validation and the state directory) and four in `wsl-root.sh`'s guards.
- CI at df54b2a passed. The candidate has no CI run until it is committed.

**Findings**
- An `.egresslab-*` temporary that a killed `install` leaves in `/usr/local/bin` stays after
  `rollback` and `resume`. Only `uninstall` removes it. Fixed afterwards: see "J4.A crash
  safety on Lima".
- `test_resume_refuses_states_the_order_cannot_produce` failed under umask 0002, also at
  df54b2a. The test now sets the receipt's mode.

**Not done**
- J3.E.03, fresh WSL. Done afterwards: see "J3.E WSL record".
- The network-agent suite with `-race` on Linux: the only guest with a race toolchain is
  `egresslab`, which stayed off. Run afterwards on `egresslab-j3e-lima`: see "J4.A crash
  safety on Lima".
- A hold in the real journal behind `with-runtime-maintenance` (done in J4.A, cohort A), and a
  resume under another authority through the host command (shown on the guest side only).

**Cleanup**
- Both guests, their scratch keychains, keys and data, and the release clones were deleted on
  2026-12-10 at the owner's request. The logs are kept in `~/egresslab-j3e-20261210/logs`.

#### J3.E WSL record (2026-12-10)

**Setup**
- Host: Windows 11, WSL2 kernel 6.6.87.2. Go 1.26.11, the modules' toolchain (the default `go` is
  1.26.2). Releases built in `egresslab-kernel` from
  a bundle of 284a060:
  - baseline `v0.3.0-j3ew.1` from d09c2a9;
  - candidate `v0.3.0-j3ew.2` and `.3`, both from 284a060.
- Guests: two new distros registered in place from copies of `egresslab-kernel`'s disk. The J1
  install, worker accounts and scratch files were removed first, each got a new machine ID, and
  the default user is a normal user with sudo. `systemd-timesyncd` was disabled in both.
  - `egresslab-j3e-wsl`: baseline install, upgrade, faults, uninstall and reinstall.
  - `egresslab-j3e-wsl2`: fresh candidate install, plus the J4 checks below.
- Controller: each guest has its own scratch `APPDATA` (store, DPAPI key and authority). A
  wrapper refuses the real one and pins `-runtime wsl -wsl-distro`. The real
  `%APPDATA%\EgressLab` (48 files) hashed the same before and after.
- Profiles came from the HTTP controller of the release under test, on a private port. Entry
  and Exit were throwaway configs with random keys and public endpoints; no tunnel connected.
- The Ubuntu-22.04 helper kept running, idle, with the same PID. At each check the shared root
  namespace had no nft table, no lab and no link besides `lo` and `eth0`.
- Interruptions: `killat.py` runs the installer under a Python audit hook that SIGKILLs it just
  before the `rename` onto, or the `unlink` of, one path. The hook does not reach child
  processes. On a scratch directory the target stayed as it was and earlier steps went ahead.
  Ubuntu 22.04's `strace` 5.16 `-P` killed on `unlink` but missed `rename`'s target, so the
  Lima method was not used.
- Logs and scripts are in `C:\EgressLabAcceptance\j3e-wsl-20261210`.

**Results** (all live)
- Releases: `verify-release.py` accepted all three releases for the four Windows host and
  guest pairs, on the host and in the guest. The guest refused a wrong version and a wrong
  commit; the host refused a copy with one flipped byte.
- Fresh install and provisioning:
  - Both ended `activation_pending`, with the receipt 0644 root, `/var/lib/egresslab` 0755 and
    `maintenance/` 0700.
  - A second `vault-init` was refused, with the key unchanged.
  - On the candidate guest, another key was refused ("Runtime is paired with another controller
    key") and the same key reported `unchanged`.
  - After the pin, `provision-recovery-status` named `start_managed_helper`.
- Signed authorization: `verify-runtime-readiness` and `verify-runtime-authorization 6` passed.
  It was checked at first start and after a SIGTERM stop and restart on both guests, after the
  upgrade, after the final reinstall, and after both crash recoveries below. A second
  `trust-ready-runtime` left `runtimes.json` unchanged.
- The installed agent started as the normal user and answered `/health` (read-only).
- Upgrade 1 to 2 through the candidate's `with-runtime-maintenance`:
  - The candidate CLI first read the baseline data: state version 2, compatible, the same
    runtimes, bindings and public key, and no reservation.
  - Unchanged: every file of the host scratch store by hash (`state.json`, `runtimes.json`,
    the journal, the authority, the DPAPI key), and the guest's captured data by hash, inode
    and mode (vault key and data, `helper-auth.pub`, the pin, the machine ID, the worker
    accounts).
  - The receipt named the candidate. Its helper read Entry and Exit with the same stage IDs, and
    a new epoch passed the signed check.
- Interrupted upgrade:
  - Killed at the helper's `rename`: `interrupted`, all six binaries the baseline's. `rollback`
    through `resume-runtime-maintenance` restored the baseline capture (binaries, receipt and
    data) and removed the leftover temporary; only the count of completed tickets differed.
  - Killed at the agent's `rename`: `interrupted` with the candidate helper, and the helper
    refused to start. With a staged candidate binary corrupted, `resume` was refused ("Staged
    runtime fingerprint mismatch") and changed nothing; `rollback` restored the baseline.
  - The same kill on 2 to 3 was resumed to 3 with all data unchanged.
  - A modified installed binary was refused ("Previous runtime fingerprints do not match its
    receipt"); after it was restored, `seal-maintenance` cleared the fence. Both downgrades
    were refused.
- Uninstall:
  - Refused while the helper ran ("Runtime is busy") and while a `systemd-run` service ran a
    copy of `sleep` named `egresslab-probe`.
  - Killed at the `unlink` of the agent (after the marker), `egresslab-helperctl`, the receipt
    and the marker. Each left `uninstall_interrupted` with exactly the files the removal order
    allows, and each resume under the same authority ended `absent` with `data_preserved`.
  - After the first kill:
    - the helper and the agent refused to start ("runtime uninstall is incomplete; resume
      uninstall");
    - `install` was refused ("An uninstall is interrupted; resume it first");
    - a resume was refused while a process named `egresslab-helper` ran;
    - hand-made input for another authority ID or key, sent straight to the installer, was
      refused (guest side).
- Reinstall: from `absent` with kept data, `install` ended `activated`. `vault-init` and `pair`
  refused, `provision-recovery-status` named `review_used_runtime`, and the stage IDs, trust and
  bindings were kept.
- Data: six uninstalls (four interrupted) and six reinstalls. Each of the 28 guest captures,
  from the baseline install to the last uninstall, matched in its data lines (hash, inode and
  mode). The epoch ledger also matched across the uninstalls and reinstalls; it changed only
  when a helper started. A capture after the final reinstall and three helper starts differed
  only in the ledger.
- The fence: 20 tickets on `egresslab-j3e-wsl` and one on `egresslab-j3e-wsl2`, each opened by
  the Windows CLI and closed by the guest's sealed receipt, some through `resume` or `seal`.

**Findings, both fixed afterwards in the tree**
- The candidate CLI on Windows crashed once in the Go runtime during `with-runtime-maintenance`
  ("unexpected signal", access violation in `runtime.netpoll`, `pollOperationFromOverlappedEntry`)
  while it waited for its child, in the first upgrade killed at the helper's `rename`. It was
  safe: the fence stayed, the guest was `interrupted`, and `resume` rolled it back.
  - Cause: the CLI gave the child its own stderr. Under `2>&1 | tee` stdout and stderr are one
    overlapped Git Bash pipe (measured), and the crashed run was piped that way. Likely, from the
    Go source and not observed directly: Go 1.26 keeps that pipe on its I/O completion port
    through stdout, so detaching stderr before the child starts does not help. The completions
    of `wsl.exe`'s own writes then reach that port, and Go reads the child's OVERLAPPED address
    in its own memory. The 76 earlier repro runs wrote to a file, which
    is not overlapped, and their children wrote little to stderr.
  - With piped output and a child writing 4 MB to stderr, the `.2` CLI crashed 8 of 8.
  - Fix: the child gets pipes only, and its stderr is copied (`maintenanceProcess`). In one
    loop the fixed CLI never crashed in 20 runs (exit 1, all 4 MB copied, the resume hint
    printed) and the `.2` CLI crashed 5 of 5. A test refuses a child stream that is nil or one
    of the process's own files.
  - The Go runtime still reads such an address: another process doing overlapped I/O on the
    CLI's piped stdout or stderr could still crash it. No child the Go controller starts gets
    one now; the desktop app still passes its own stderr to the sidecar (not checked).
  - Pipes the child leaves open (a descendant may hold them) are closed 5 s after it exits, and
    only the receipt captured until then counts. A test leaves a process holding both pipes:
    without a receipt the fence stays, with one it clears without waiting for that process.
- A managed `install` of the release already installed returned before it set
  `/var/lib/egresslab` to 0755, so with that directory at 0700 the agent stayed refused
  ("cannot verify runtime maintenance state"). That path now sets it too. Live on
  `egresslab-j3e-wsl2`, through the fixed CLI with piped output: refused at 0700; after the
  same-release install, 0755 with `vault` and `maintenance` 0700, the fence cleared, the host
  store unchanged, and the agent started.
- WSL: a process started from a `wsl.exe` session ends with it, even under `setsid nohup`. A
  process meant to outlive the command needs `systemd-run` or a detached `wsl.exe`.

#### J4 checks on WSL (2026-12-10)

On `egresslab-j3e-wsl2` and `egresslab-j3e-wsl` with the candidate, no tunnel.
- J4.B.03–04, socket recovery:
  - While the helper ran, `recover-stale-socket --approve` was refused ("runtime maintenance
    lock unavailable") and `helper-info` still answered.
  - Idle crash: after SIGKILL, the managed start was refused (the socket exists). Recovery
    removed the socket, and a second run found it absent. The next start passed the signed
    check. The ledger holds five entries, one per helper that started, so neither refused start
    added an epoch.
  - Crash with a lab and no tunnel (not run before):
    - the scanner listed the namespace `orphan` with `recovery_required`, and
      `-require-empty` exited 1;
    - the managed start was refused by its preflight, and `recover-stale-socket` by the lab;
    - `-delete` removed the namespace and exited 0, and `-require-empty` then exited 0;
    - the socket was then removed, and the restart passed the signed check with no lab left.
- J4.C binding and vault refusals:
  - Deleting either bound profile through the candidate HTTP API was refused (409
    `PROFILE_BOUND`). Store, journal and authority were unchanged; the first attempt created two
    empty `recover-profile_*.lock` files.
  - While the helper listened, `vault-inventory` and a checked `vault-revoke` were refused ("vault
    is in use"). In a first attempt, about 4 s after a detached start, the inventory still
    succeeded; the revoke right after it was refused.
  - Stopped, the inventory listed Entry and Exit by identifier. A revoke without the Exit was
    refused ("staged configurations changed"), and the vault digest stayed the same.
- J3.D.08: with `/var/lib/egresslab` set to 0700, the agent was refused as on Lima; at 0755 it
  started.

**Suites**
- Windows at 284a060: both Go modules `gofmt`, `go vet` (windows, linux, darwin) and `go test`;
  desktop `yarn run check` (0 errors), `yarn test` (546) and `cargo test` (43).
- `egresslab-kernel` at 284a060 (linux/amd64): network-agent and controller `go vet`, `go test`
  and `go test -race` for each whole module; the 141 Python tests under `scripts`, as root and
  as uid 65534. All passed. The opt-in real-kernel tests were not enabled.
- With both fixes:
  - Windows: controller `gofmt`, `go vet` for three systems, and `go test`.
  - linux/amd64: controller `go vet`, `go test` and `-race`, and the 142 Python tests as root
    and as uid 65534, passed.
  - Mutants: 5 of 5 for the CLI (stderr as `os.Stderr` or nil, stdout passed through, no wait
    bound, a cut-off child treated as failed) and 1 of 1 for the installer.
  - One `-race` run failed `TestConnectMonitoredRouteBoundsEachCallAlone`, and one of three
    `labops` reruns failed `TestRouteRebuildOnce/changed_exit`, both with
    `INVALID_EGRESS_CANDIDATE`. The guest's clock stepped every 33 s (15 steps in 30 minutes),
    which the admission refuses. The first test then passed 20 of 20, and the whole module
    passed `-race`. Neither test skips on a clock step, and neither is in the changed code.

**Not done**
- The J4.A cohorts on WSL: a tunnel there puts `egresslab_ul_*` in the root namespace that the
  Ubuntu-22.04 helper shares, and cohort C's kernel reboot means `wsl --shutdown`.
- A real hold behind `with-runtime-maintenance`, and a reserve against a fenced runtime, on WSL.
- CI for 284a060 was not checked.

**Cleanup**
- Both guests and their disks, the scratch controller contexts, the releases and the built CLIs
  were deleted on 2026-12-10 at the owner's request, and `zip` was removed from
  `egresslab-kernel`. The logs and scripts are kept in `C:\EgressLabAcceptance\j3e-wsl-20261210`;
  the crash logs no longer hold the child's NUL output (`61-crash-output-sizes.txt` lists it).

#### J4.A crash safety on Lima (2026-12-10)

**Setup**
- Release `v0.3.0-j4a.1`, built from a clean clone of 6916010 (`services` 794c6e0, `scripts`
  e64f710). `verify-release.py` accepted all 12 host and guest pairs.
- A new guest, `egresslab-j4a` (Ubuntu 24.04, kernel 6.8.0-147, arm64), installed and
  provisioned with that release's installer.
- A scratch `HOME`, keychain, data directory, controller key and reservation authority.
  Helper scripts, IDs and the pin were kept in `/opt/j4a`, which survives a reboot.
- One profile (single-hop), one SOCKS5 endpoint on port 1095, and the CA-28 config imported
  through the desktop sidecar's `import_wireguard`. One tunnel at a time.
- No controlled origin (it needs the owner's VPS): streams came from
  `proof.ovh.net`, egress checks from `api4.ipify.org`. A check compares the answer with the
  reserved address in the script and prints only matched, MISMATCH or refused.
- Logs are in `~/egresslab-j4a-20261210/logs`.

**J3 follow-ups**
- Temporaries: on `egresslab-j3e-lima`, an install of `v0.3.0-j4a.1` was killed with `strace`
  at the helper's `rename`, leaving `/usr/local/bin/.egresslab-XXXXXXXX`. The fixed installer's
  `rollback` removed it. A second killed install left another, and `resume` removed it too.
- Network-agent `go vet` and `go test -race ./...` on Linux (Go 1.26.11 in
  `egresslab-j3e-lima`): 12 packages passed. The opt-in real-kernel tests were not enabled.

**J4.A.03, controller crash (desktop sidecar)**
- `connect_profile` and `start_endpoint` through desktop IPC; the egress check matched and a
  download was running.
- SIGKILL of the sidecar with its stdin still open (a closed stdin is a clean shutdown):
  - the listener was gone at once;
  - the stream's TCP connection closed at the kill. curl read what was already buffered
    (it was throttled to 50 kB/s), then exited 18 after 16 s; nothing arrived afterwards;
  - in the guest, the helper logged the stream's end ("broken pipe") 1 s after the kill;
  - the hold, the lab and the helper stayed.
- The next sidecar reported the endpoint `faulted` with `LISTENER_LOST` and an event for it.
  The port stayed closed for 10 s, no operation was started, and the hold was unchanged.
  Its operation list had no `start_endpoint`: listener operations are kept in memory only, by
  design.
- `disconnect_profile` then released the hold and deleted the lab.

**Cohort A, helper crash while streaming**
- Connect, `reserve-egress` (prepared lease), `serve-endpoint` without `-recover`, a matched
  egress check and a running download. Then SIGKILL of the helper's PID only.
- First run, client throttled to 50 kB/s: curl kept receiving at that rate for the 60 s
  watched; its end was not observed. With several MB buffered between the origin and a
  throttled client, this shows nothing about the upstream.
- Second run, unthrottled (about 4 MB/s): curl ended (exit 18) within 0.25 s of the kill, with
  no byte afterwards. No `egresslab-*` process was left.
- New requests through the endpoint failed at the SOCKS step (curl exit 97); none got an
  answer, so nothing fell back to the direct network. The endpoint logged
  `helper unreachable`. No packet capture was taken.
- The hold stayed. `with-runtime-maintenance RUNTIME echo "maintenance started"` was refused
  ("runtime still has active egress reservations"); the child did not run, and the hold and
  the journal bytes were unchanged.
- Inventory (installed scanner and root-namespace reads only): the scanner listed the lab
  namespace as `orphan` ("owner pid is gone") and its underlay table as kept; `ip netns`
  showed the namespace and `nft` the `egresslab_ul_*` table; the stale `helper.sock` was left
  in `/run/egresslab`. Nothing was cleaned by hand.

**Cohort B, same-boot restart**
- With a hold, SIGTERM stopped the helper in about 0.2 s (exit 0). It removed its namespace,
  table and socket; the scanner found nothing. The hold stayed.
- The restarted helper (new epoch, same boot) started at once. `release-egress` was refused
  (`INVALID_EGRESS_RELEASE`: "the original helper epoch is required") and `recover-egress`
  too (`EGRESS_REVOCATION_UNCONFIRMED`: "recovery requires the original epoch witness and a
  confirmed guest kernel reboot: AUTHORIZATION_DENIED"). The hold was unchanged.
- The epoch ledger still held the original epoch.

**Cohort C, confirmed kernel reboot**
- A fresh hold with the tunnel up; the guest rebooted with the helper running.
- The boot ID changed; the runtime ID and the controller key did not.
- After the new helper started, `recover-egress` succeeded with `generation_retired: true`:
  - the reservation's epoch differs from the recovering one;
  - the signed intent's `original_helper_id` is the reservation's epoch;
  - the original and current boot IDs differ;
  - the runtime and key are this runtime's.
- The journal grew by the commit (8147 to 9203 bytes) and still reads back. The hold is gone,
  and a second `recover-egress` was refused (`EGRESS_RESERVATION_NOT_FOUND`).
- The holds of cohorts A, A's second run and B were recovered the same way, each after its
  own reboot, with the same results.

**Suites**
- macOS: controller `go vet` (windows, linux, darwin) for the CLI package; `go test -race` for
  it and `internal/control`; the installer tests (108; the 3 Linux-only errors as before).
  `maintenance_test.go` also passed in CI for 3742567 on Linux, Windows and macOS.
- Guest: the Python suite, 123 tests, as the user (umask 0002), root and uid 65534.
- Mutations, 7 of 7 caught: four in the installer cleanup, and three in maintenance (no hold
  check, the child skipped, another runtime in the snapshot).

**Not done**
- A controlled origin, so A04 and A09 rest on public sites, and a packet capture for A09.
- The same cohorts on WSL.

**Cleanup**
- `egresslab-j4a` (with its copy of the CA-28 stage), `egresslab-j3e-lima`, their scratch
  keychains, keys, authorities and the release clone were deleted on 2026-12-10 at the
  owner's request. Logs and the run scripts are kept in `~/egresslab-j4a-20261210`.

#### J4.B.03–04 stale socket and orphan resources on Lima (2026-12-10)

**Setup**
- Release `v0.3.0-j4b.2`, built from one scratch commit of the working tree on 90ed973 in a
  clone (never pushed). `verify-release.py` accepted all 12 host and guest pairs.
- A new guest, `egresslab-j4b` (Ubuntu 24.04, kernel 6.8.0-147, arm64), installed,
  provisioned and paired with that release. Scratch `HOME`, keychain, data directory,
  controller key and reservation authority. One profile, the CA-28 config imported through
  the desktop sidecar, one tunnel.
- Logs and scripts are in `~/egresslab-j4b-20261210`. A snapshot line records the helper PID,
  the socket's inode, the epoch ledger (hash and entries), the scanner's `-json` summary and
  the scratch journal's hash.

**Tests in the guest (Go 1.26.11)**
- Network-agent `go vet`, `go test` and `go test -race` for the whole module: all passed.
  - That run was on the tree before `O_PATH` became the constant `openPathOnly`.
  - The two changed `cmd` packages were then run again on the final tree, with `-race` at `-count=50`.
- The helper and lab-recover packages at `-count=50`, with and without `-race`.
- Mutations: 14 of 14 in socket recovery and the lock, and 8 of 8 in lab-recover (the latter
  on macOS), all caught.

**Socket recovery**
- With helper 1 running:
  - `recover-stale-socket --approve` was refused ("runtime maintenance lock unavailable");
  - the socket's inode was unchanged and `helper-info` still answered;
  - without root, without `--approve` or with an extra argument it was refused too. For the run without root, only the message was captured; the logged `rc=0` is a capture error.
- Idle crash, twice. `SIGKILL` of a helper with no lab left only the socket; the `-json`
  inventory was empty.
  - The managed start was refused ("…helper.sock already exists; if a helper was killed, run
    sudo egresslab-helper recover-stale-socket --approve…"). It added no epoch.
  - `recover-stale-socket --approve` printed "Stale helper socket removed.". Run again, it
    printed "Helper socket already absent.".
  - The next managed start committed a new epoch and passed `verify-runtime-authorization`.
- A root process listening on the path, without the maintenance lock: refused ("helper socket
  is listening"), and the listener kept running. Once it stopped, the socket was removed.
- A socket left with mode `0755`, as by a helper killed before its `chmod`: refused as unsafe.
  It was then removed by hand, which is the documented manual route.
- My first idle-crash restart ran the start script under `sudo`. That gave the helper UID 0, so
  it only printed its usage. The second cycle is the evidence.

**Crash with a tunnel**
- Connect, a probe and `reserve-egress` (prepared lease), then `SIGKILL` of the helper.
- `-json` listed the namespace as `orphan` and its underlay table as `underlay_kept`, with
  `recovery_required` true and both grants false.
- `-require-empty -json` exited 1. `-json -delete` exited 2.
- `recover-stale-socket` was refused ("recovery required: 2 lab resources remain").
- The managed start was refused by its preflight ("leftover lab resources must be recovered
  first"). That preflight runs before the socket check.
- `-delete` removed nothing. It kept the namespace ("WireGuard interface remains: wg0") and
  the table, then exited 1 ("recovery incomplete: 2 managed resources remain").
- With the socket removed by hand, the managed start was still refused by that preflight.
- Through all of this, the journal hash, the hold and the epoch ledger were unchanged.

**Reboot recovery**
- `limactl stop` and `start` gave a new boot ID; the runtime ID and the key were unchanged.
- No socket, namespace or table was left. The hold and the journal were unchanged.
- Helper 4 started and committed a fourth epoch. The ledger still listed the earlier three.
- `recover-egress` succeeded:
  - original epoch and boot differed from the recovering ones;
  - `generation_retired` true; the hold was released;
  - a repeated call was refused with `EGRESS_RESERVATION_NOT_FOUND`.
- `SIGTERM` stopped helper 4 and removed the socket.

**Cleanup**
- On 2026-12-10, at the owner's request, `egresslab-j4b` (with its copy of the CA-28 stage),
  its scratch keychain, key, authority and data, and the release clone were deleted. Logs and
  the run scripts are kept in `~/egresslab-j4b-20261210`.

**Not done**
- WSL and linux/amd64: done afterwards without a tunnel, suites included (see "J4 checks on WSL").
- A helper start racing a running `recover-stale-socket` was tested in the unit tests only.
- A crash with a lab but no tunnel, then `-delete` exiting 0, socket recovery and a restart: done
  afterwards on WSL (see "J4 checks on WSL").

#### J4.B.05–06 maintenance fence on Lima (2026-12-10)

**Setup**
- Releases `v0.3.0-j4b5.1` to `.5`, all built from one scratch commit (`5724645`) of the working
  tree on a4aeb53, in a clone (never pushed). `verify-release.py` accepted all 60 host and guest
  pairs. The installer refuses a downgrade, so each upgrade case used the next release.
- A new guest, `egresslab-j4b-maintenance` (Ubuntu 24.04, kernel 6.8.0-147, arm64), with a scratch
  `HOME`, keychain, data directory, controller key and reservation authority. No tunnel, profile
  or VPN config was used.
- The guest ran the working tree's installer from `/opt/egresslab-installer`. From the
  mid-transaction case on, that was the fixed installer (see "Fix from this run").
- Logs and scripts are in `~/egresslab-j4b5-20261210`. Every step recorded:
  - the fence;
  - the guest state: transaction, uninstall marker, pinned ticket and sealed ledger;
  - the binary digests;
  - the scratch journal's hash.

**Tests in the guest (Go 1.26.11, Python 3.12.3)**
- Controller `go vet`, `go test` and `go test -race` for the whole module: all passed. The labops
  test added after the run passed with `-race` too.
- The installer suites (`test_*runtime.py`): 125 of 125, again with the final installer. One test
  added after the run (a held snapshot refused by `seal-maintenance`) ran on macOS only. On macOS,
  three of the suites' tests need Linux `/proc/self/fd`; they fail the same way on HEAD.

**Install and refusals**
- A fresh install through `with-runtime-maintenance` returned a sealed receipt, the fence was
  cleared, and the journal was unchanged.
- Provisioning then ran: workers, vault and pairing (no pin or managed start). The runtime was
  trusted while a plain helper ran.
- With that helper running, an upgrade was refused by the guest ("Runtime is busy:
  maintenance.lock"), and the fence stayed.
  - `maintenance-status` showed the fence.
  - `untrust-runtime`, `abandon-runtime` and a second maintenance (for another runtime) got
    `RUNTIME_MAINTENANCE_PENDING`.
  - A resume for another runtime got `RUNTIME_MAINTENANCE_NOT_PENDING`.
- The guest refused a ticket carrying another controller's fingerprint ("Maintenance authority is
  not the paired controller").
- Once the helper stopped, a resume with `seal-maintenance` sealed the ticket and cleared the fence.
- An upgrade to the older `.2` (after `.2` was installed) was refused by the guest ("Version
  downgrade or release replacement refused"), after its ticket was pinned. The fence stayed, and a
  resume with `seal-maintenance` sealed it on the unchanged runtime.
- The upgrade from `.1` to `.2` was meant as the mid-transaction kill. Its strace filter named
  `renameat2`, but Python on arm64 calls `renameat`, so nothing was killed. It stands as the normal
  upgrade: sealed and cleared.

**Controller killed**
- Before the ticket reached the guest:
  - the guest command waited 20 s on the host, and the controller's process group was SIGKILLed;
  - a new process still read the fence, and the guest had no pin;
  - a resume with `seal-maintenance` sealed it;
  - the installer, run by hand afterwards with that ticket, was refused ("already sealed"), and
    the binaries were unchanged.
- During the guest install (strace delayed the `renameat` that publishes the agent by 25 s):
  - during the delay, a helper start was refused ("runtime maintenance lock unavailable");
  - the controller's group was SIGKILLed. The guest installer carried on, installed `.3` and
    sealed it. The host fence stayed, and untrust was refused;
  - a resume with `seal-maintenance` returned only the receipt, through the lock-free read. The
    binaries, and the inode and mtime of the receipt, were unchanged.
- After the seal (the guest command slept 40 s after the installer printed its receipt): the
  same for `.4`. The 8 ledger entries were unchanged too.

**Installer killed, guest reboot and guest crash**
- strace SIGKILLed the installer at the `renameat` that publishes the agent, after the helper's.
  The guest was `interrupted` with the ticket pinned, and the fence stayed.
- Each of these was refused, and the fence stayed:
  - `seal-maintenance` ("Installation is still interrupted");
  - a resume whose command printed a receipt for another maintenance ID, or the ticket unsealed
    (`RUNTIME_MAINTENANCE_PENDING`);
  - the guest's `resume` with another ticket ("Another runtime maintenance is pending … review it
    by hand"), or without one;
  - the helper start ("interrupted installation…").
- A guest reboot followed: new boot ID; fence, transaction and pin unchanged; the helper start
  still refused.
  - A resume with `rollback` restored the `.2` binaries and sealed.
  - A later `resume` with that ticket was refused ("already sealed").
- Guest crash (`limactl stop -f`) during an install delayed at the agent:
  - the controller exited with `RUNTIME_MAINTENANCE_PENDING`, and the fence stayed;
  - after a start (new boot ID), the guest was `interrupted` with the pin, and the helper start
    was refused;
  - a resume with `resume` installed `.5` and sealed it.

**Uninstall**
- strace SIGKILLed the uninstall at the `unlinkat` of the agent. The guest was
  `uninstall_interrupted` with the pin, and the fence stayed.
  - The helper start was refused ("runtime uninstall is incomplete").
  - `seal-maintenance` was refused ("Uninstall is still interrupted").
- A resume with `uninstall` reached `absent`, sealed and cleared the fence.
- The ledger kept all 10 receipts. A delayed `uninstall` with that ticket was refused, and
  `seal-maintenance` still returned its receipt.

**Throughout the run**
- The scratch journal's hash never changed, and no hold existed, was made or was released.
- The real data's four files and the real keychain list were unchanged, and the real directory
  has no fence.

**Fix from this run**
- `seal-maintenance` on an interrupted runtime said "The operation finished, but maintenance … is
  not sealed: Installation is still interrupted", although nothing had run.
- The seal-only path is now one installer method, `seal_pending`, used by `main` and the tests.
  It refuses with the plain reason, and the tests match the exact message.
- The earlier seals of a ticket that never reached an installer ran on the old code. On the fixed
  installer, after the uninstall case: a maintenance whose command was `false` kept its fence, and
  a resume with `seal-maintenance` sealed it on the `absent` runtime and cleared the fence (11
  receipts).
- Before the docs, the release commit was compared with the final tree: among the packaged
  sources only `lifecycle_race_test.go` differs. The installer is not in the release; the guest
  ran the tree's copy.

**Restoring a lost guest (after the owner's decision)**
- The runtime `.5` was installed again, the guest stopped, and `limactl clone` copied it to
  `egresslab-j4b-restore` as its backup.
- On the original, strace SIGKILLed an uninstall at the agent's `unlinkat`: it was
  `uninstall_interrupted` with the ticket pinned, and the fence stayed. The original was then
  stopped and treated as lost.
- The clone started with the same `/etc/machine-id` (the same runtime ID) and the same pairing,
  without that ticket. `untrust-runtime` was still refused.
- A resume with `seal-maintenance` against the clone sealed the ticket on its stable runtime
  (`.5`, 13 receipts), and the fence was cleared. The journal was unchanged.

**Not done**
- A host reboot: the controller restart was simulated by SIGKILL and a new process.
- Restoring without a disk backup, from the machine ID alone.
- A reserve against the fenced runtime, and another runtime reserving alongside it, with a real
  tunnel. Both are in the unit and CLI tests only.
- WSL and linux/amd64, and the Windows controller: done afterwards, without a hold or a reserve
  (see "J3.E WSL record").
- An installer or controller older than J4.B.05 against this authority (the compatibility boundary).

**Guests**
- `egresslab-j4b-maintenance` (now the "lost" copy, `uninstall_interrupted`) and its clone
  `egresslab-j4b-restore` are stopped and kept, with the scratch key, authority and data, until
  the owner decides on cleanup.

#### J4.C.01–02 profile deletion and stage residue on Lima (2026-12-10)

**Setup**
- Release `v0.3.0-j4c.1` was built from a scratch commit (`d27efd6`, never pushed) of the working
  tree on 160d5bd. `verify-release.py` accepted all 12 pairs. Of the changed files, only the docs
  and `vault_inventory_linux_test.go` differ from that commit.
- A new guest, `egresslab-j4c` (Ubuntu 24.04, kernel 6.8.0-147, arm64), with a scratch `HOME`,
  keychain, data directory, controller key and reservation authority.
  - Install through `with-runtime-maintenance`: sealed, with the fence cleared.
  - Then provisioning, `vault-init`, pairing and the pin.
  - Then the managed helper was started with the J4.B flags, and the runtime was trusted.
- Logs and scripts are in `~/egresslab-j4c-20261210`. No VPN was used. Each test config was
  generated with random keys and the public endpoint `1.0.0.9:51820`. None was printed or saved
  outside the vault.

**Tests in the guest (Go 1.26.11)**
- network-agent `go vet`, `go test` and `go test -race`: all passed, after two fixes to the new
  linux helper test. Its route stages needed a public exit endpoint, and its expected order was
  wrong; the code's order was right.
- The vault and inventory tests passed 20 times with `-race`.
- After the run, a macOS `-race` loop found that both identifiers-only tests could fail by chance.
  They searched the output for config text that a random hex stage ID may contain (`51820`, `fd00`).
  - They now check each value exactly, and search only for text that cannot occur in an ID.
  - The new tests then passed 100 times with `-race` on macOS. In the guest, the helper package
    passed 20 times, and the vault tests 20 times with `-race`.
- Mutants: 13 of 13 in `internal/agent` (macOS) and 6 of 6 in the helper command (guest) were
  caught. They covered:
  - a wrong, partial or repeated set accepted;
  - stage IDs not compared;
  - the legacy role not named or not parsed;
  - an unsorted inventory;
  - a closed vault read;
  - memory changed before the save;
  - a malformed argument falling back to the unchecked revoke;
  - a `null` stage list;
  - the check and the revoke in two lock sections (the TOCTOU the guide warns about);
  - an inventory without the vault lock;
  - `network_ready` set.

**Profiles and stages, through the desktop sidecar**
- Three profiles: `single` (single-hop), `double` (double-hop) and `control` (double-hop).
- `import_wireguard` staged a legacy stage on `single`, and Entry and Exit stages on `double` and
  `control`.
- `delete_profile` refusals:
  - `single` while it had an endpoint. The script read the wrong reply field, so the code was not
    captured.
  - `control` with an endpoint added for the check (`PROFILE_HAS_ENDPOINTS`, HTTP 409). The
    endpoint was removed after.
- After its endpoint was deleted, `single` was deleted, and `double` was deleted.
- No profile was bound, and no hold existed. The scratch journal's hash was the same before and
  after.

**Vault, with the helper running and then stopped**
- While the managed helper ran, `vault-inventory` and a checked `vault-revoke` were refused
  ("vault is in use").
- After SIGTERM, the inventory listed all five stages, sorted, with identifiers only:
  - `control` entry and exit;
  - `single` legacy;
  - `double` entry and exit.
- Refused, with the vault file's digest unchanged:
  - `double` with `control`'s exit ID, or without its exit (staged configurations changed);
  - `single` with `control`'s entry added (changed);
  - a misspelled role, or an argument to `vault-inventory` (usage).
- `vault-revoke single legacy=…` and `vault-revoke double entry=… exit=…` succeeded. A repeat was
  refused ("not found").
- After reopening, the inventory listed only `control`'s two stages, with the same IDs.
- The vault key's digest was the same throughout.
- The epoch ledger's digest was not recorded during these steps: the script used a wrong path. Its
  mtime (13:29:47) is before the profiles were made (13:41), and it held one entry, so neither the
  deletes nor the vault steps wrote it. The restart appended one entry and kept the earlier one.

**Restart**
- The managed helper started again.
- The controller's `route-stage-info` returned `control`'s two stage IDs.
- `verify-runtime-authorization` passed.
- The journal was still unchanged, with no hold.
- The real data's four files and the real keychain list were unchanged.

**Not done**
- The hold and supervisor refusals live: they are in the unit and CLI tests. A hold needs a
  reserved address. The binding refusal ran live afterwards on WSL.
- WSL and linux/amd64: refusals and the inventory done afterwards; no revoke or delete
  succeeded there (see "J4 checks on WSL").

**Guest**
- `egresslab-j4c` is stopped and kept, with the scratch key, authority and data, until the owner
  decides on cleanup.

#### J4.C.03–07 full lifecycle on Lima (2026-12-10)

**Setup**
- Release `v0.3.0-j4c.2` was built from a scratch commit (`38876ce`, never pushed) of the working
  tree on c5c275d, which the owner then committed as e0112e2. `verify-release.py` accepted all 12
  pairs. The controller binaries come from it.
- The guest `egresslab-j4c` kept its `v0.3.0-j4c.1` runtime: since that release, only two
  network-agent test files and no script changed.
- The scratch `HOME`, keychain, data directory, key and authority of the J4.C.01–02 run were reused.
  The managed helper ran with the J4.B flags.
- One real tunnel: CA-28, staged through `import_wireguard` from the sidecar. The config was never
  printed. Two SOCKS5 endpoints, A and B, on one single-hop profile. Each egress check compared the
  address seen through the endpoint with the hold's; the address was never printed.
- Logs and scripts are in `~/egresslab-j4c-20261210` (`tools/lifecycle.py`, `vault-phase2.sh`,
  `after-restart.py`). Each step stops the run on a wrong result, then stops the endpoints and
  disconnects.

**First attempt, stopped by the script**
- At step 3 the rotation was refused with `ENDPOINT_ACTIVE` before an operation was recorded
  (`refused`), and the script expected a failed operation. That was the script's error.
- Its bail-out stopped both endpoints and disconnected: no hold was left.
- Its endpoints were deleted, then the profile was unbound and deleted. Its CA-28 stage was revoked
  in step 11.

**Steps, second attempt**
1. `connect_profile`: one hold for the profile.
2. Both endpoints started and listened. Each one's egress matched the hold.
3. While served, rotating A was refused (`ENDPOINT_ACTIVE`), and deleting it was refused (HTTP 409,
   `ENDPOINT_ACTIVE`). A's credentials, egress and credential record were unchanged.
4. A stopped: its port closed, and B's egress still matched.
5. A's rotation succeeded and gave other credentials. After A restarted, the old credentials were
   refused (curl exit 97, SOCKS authentication) and the new ones matched.
6. A was stopped again and deleted (HTTP 204). Its credential record was gone, and B's egress still
   matched.
7. B stopped. The profile still had one hold, the same one.
8. `disconnect_profile` succeeded. The hold was gone from the journal and the lab from `list-labs`;
   the guest's namespaces went from 1 to 0. Events: `route.disconnected`, `reservation.removed`.
   The helper does not log a revocation; the operation succeeds only once the helper confirms the
   tunnel generation is retired (`TestDisconnectNeverDeletesWithoutAConfirmedRelease`).
9. B was deleted (HTTP 204), with its record gone, and the profile was unbound.
10. `delete_profile` succeeded. The profile was not listed, and the journal had no hold.
11. With no hold, the helper was stopped. `vault-inventory` listed both CA-28 legacy stages (this
    profile's and the first attempt's) and the control profile's Entry and Exit.
    - A checked revoke naming a wrong stage was refused ("staged WireGuard configurations
      changed").
    - The checked revokes of both CA-28 stages succeeded.
    - The reopened inventory listed only the control profile's two stages.
    - The vault key and the epoch ledger (`/var/lib/egresslab/vault/helper-epochs.json`) were
      unchanged; the managed helper started again.
12. The guest was rebooted, and a new helper and sidecar started. Nothing came back:
    - no profile, endpoint or served endpoint, and no credential record;
    - neither port listened;
    - no hold, lab, binding, namespace or WireGuard link;
    - the lab scanner found no EgressLab resources.

**Observations**
- `endpoint-serving/` keeps an empty lock file for every endpoint ever served. That is by design:
  deleting a lock file that another process holds would split the lock. A lock file holds no
  credential and serves nothing.
- The real data's four files and the real keychain list were unchanged.
- Revoking a stage is not a secure erase. The CA-28 config's ciphertext may remain in the guest's
  free disk blocks until the guest is deleted.

**Tests in the guest**
- Go 1.26.11, the final tree (`38876ce`) in a new folder with a scratch `HOME`.
- controller and network-agent: `go vet`, `go test -count=1` and `go test -race -count=1`, all
  passed.
- The cross-process endpoint tests and the lock-order tests, 20 times each with `-race`: passed.
- On macOS: the controller's `go vet` for darwin, linux and windows, its `go test` with and without
  `-race`, and the same 20-round loops passed.
- Mutants: 6 of 6 for J4.C.03 (CLI, labops and desktop tests); 15 of 15 for J4.C.04–06 (three
  compiled only on a second try), and 2 of 2 for the key guard.

**Guest**
- `egresslab-j4c` is stopped and kept, with the scratch key, authority and data, until the owner
  decides on cleanup.

#### J4.E IPC, capability and traffic-window safety on Lima (2026-12-10)

**Setup**
- Release `v0.3.0-j4e.2` was built from a scratch commit (`092f31b`, never pushed) of the working
  tree on e0112e2. `verify-release.py` accepted all 12 pairs. An earlier build, `v0.3.0-j4e.1`
  (`4f37290`), was not installed: the desktop IPC changed after it.
- Guest `egresslab-j4c`, with the scratch `HOME`, keychain, data directory, key and authority of
  the J4.C runs. Before the upgrade the new CLI's `inspect-state-compatibility` and `runtimes`
  succeeded, its public key matched the old CLI's, and the journal had no hold.
- The upgrade from `v0.3.0-j4c.1` went through `with-runtime-maintenance`: the installation read
  `activated` at `v0.3.0-j4e.2`, the receipt was `sealed`, the fence was cleared and the journal was
  unchanged.
- One real tunnel: CA-28, staged through `import_wireguard`; the config and addresses were never
  printed. Logs and scripts are in `~/egresslab-j4e-20261210` (`tools/crash.py`, `recover.py`,
  `cleanup.py`, `guest-suites*.sh`, `mutate-linux.py`).

**Kernel gate after a crash (real kernel, before the upgrade, no helper or lab in the guest)**
- `TestTrafficGateExpiresAfterItsOpenerIsKilledRealKernel` (new; opt-in like the other real-kernel
  tests). A child process seals a lab, opens its gate for UID 1001 and is SIGKILLed with the gate
  open. Right after the kill the ruleset held the permits with a live element. The element was gone
  9.08 s after the kill (timeout 10 s; it was added about 0.9 s before the kill) and nothing else
  had changed. Recovery's clean-up then removed the orphan lab, and the scanner found nothing.
- `TestManagedTunnelRegistryRealKernel` passed: two gates open together after 48 ms, and A's
  cleanup beside B's open window.
- Never run them with a live lab: their cleanup deletes orphan labs.

**Helper crash while streaming (new runtime)**
1. The CA-28 import succeeded. Staging now consumes its capability inside the authorization commit.
2. `connect_profile` succeeded (last step `route_ready`) with one hold. The endpoint started, and
   its egress matched the hold.
3. An unthrottled download ran at about 0.86 MB/s through the endpoint. Then SIGKILL of the
   helper's PID only: curl ended 0.25 s later (exit 18), with no byte afterwards (0 in 0–1 s,
   1–10 s and 10–30 s). No `egresslab-*` process was left.
4. A new request through the endpoint failed at the SOCKS step (curl exit 97): nothing fell back to
   the direct network. The hold stayed, and `with-runtime-maintenance RUNTIME echo` was refused
   ("runtime still has active egress reservations"). The endpoint still read `listening`, with no
   error code, 31 s after the kill.
5. Read from the root namespace only, the scanner listed the lab namespace as `orphan` and its
   underlay table as kept; the stale socket was left.
6. The guest was rebooted (new boot ID, no namespace). A new helper started with a new epoch.
   `recover-egress` returned `generation_retired: true`, with the epoch and the boot both differing
   from the hold's, and the journal released the hold. A repeated `recover-egress` was refused
   (`EGRESS_RESERVATION_NOT_FOUND`); no lab was left.
7. The endpoint was deleted, and the profile unbound and deleted. With the helper stopped, the
   checked `vault-revoke` removed the CA-28 stage; the J4.C control profile's two test stages stay.

**What the live run shows**
- The download ended because the helper's relay died with it, as in J4.A. It would look the same
  if the gate never expired. The gate's expiry after a crash is the real-kernel test above. Nothing
  ran inside the crashed lab's namespace, so its gate was not read.

**Tests in the guest**
- Go 1.26.11, four copies of the tree with a scratch `HOME`:
  - copy 1, the first J4.E tree: network-agent `go vet`, `go test` and `go test -race` passed, and
    the new Linux tests with `-v`. With `-race`, 20 rounds each passed: the agent's window, gate and
    topology-wait tests, and helperipc's stage, generation, queued-expiry and window tests. The
    controller's `go vet` and `go test` passed; `go test -race` failed one clock-step test (below).
  - copy 2, after a first desktop IPC fix that counted pending changes in the reader: the
    controller's `go test` failed `TestDesktopIPCDropsAChangeQueuedAtTheEnd` ("2 changes ran"). The
    second change could take the lock first, so the first one ran after EOF. That fix was replaced
    by the turn chain. `go test -race` of the whole controller passed on this copy.
  - copy 3, the final controller tree: `control` and `desktop` passed `go vet`, `go test` and
    `go test -race`; the desktop IPC tests passed 50 times, and 20 times with `-race`. No other
    controller package changed after copy 2.
  - copy 4, the final network-agent tree: `go vet`, and `agent` and `helperipc` with and without
    `-race`, passed. The new Double-hop contradiction test was first written with the Single-hop
    test's expectations; it reads the state before the window now, and passed 20 times with
    `-race`.
- Two tests failed once each, in packages J4.E did not change:
  - `TestDeleteProfileWaitsForTheRouteToBeGone`, with `-race`;
  - `TestRouteRebuildControlledAttempt`, without it.
  Both compare a stored `TrustedAt` with the wall clock. The guest's clock was stepped 73 times
  since boot (systemd-resolved logged "Clock change detected" about every 10 s). Rerun 20 and
  10 times in the guest, and on macOS, both passed.
- Mutants: 3 of 3 Linux-only (the window error adapter, the queued proxy capability's expiry, the
  Double-hop contradiction).

**On macOS**
- Both modules: `go vet` for darwin, linux and windows, `go test` and `go test -race` passed, on
  the final tree.
- 33 of 33 mutants were caught (`~/egresslab-j4e-20261210/tools/mutants-mac.json`), on the final
  tree.
- Desktop: `yarn run check` (svelte-check 0 errors, i18n 1049 keys), `yarn run test` (546 tests),
  `cargo fmt --check`, `cargo clippy --all-targets -- -D warnings` and `cargo test` (43) passed. No
  Rust or TypeScript changed.
- The real data's four files and the real keychain list were unchanged.

**Guest**
- `egresslab-j4c` is stopped again, now with `v0.3.0-j4e.2`, the scratch authority and no hold. The
  test trees under `/var/tmp/j4e-tests*` and `/opt/j4e` stay with it.

## Windows and WSL2 quickstart

Use a Windows controller and Linux runtime built from the same release or revision. This guide uses the controller CLI with `-retry-evidence` and a single-hop WireGuard config with `AllowedIPs = 0.0.0.0/0`. Keep the helper running through release and deletion.

1. **Start Ubuntu 24.04 on WSL2.** From PowerShell, use `wsl --install -d Ubuntu-24.04` for a new Store distro and complete its first launch, including creation of the default Linux user. If you import a distro, create a sudo-capable user, set it as the default under `[user]` in `/etc/wsl.conf`, then run `wsl --terminate NAME` for that distro and relaunch it. Set `$Distro = 'Ubuntu-24.04'` to the actual name from `wsl --list --verbose`. Check that VERSION is `2`, `wsl -d $Distro -- id -u` is nonzero and `sudo -v` works in the Linux shell.

   Compare `wsl -d $Distro -- readlink /proc/self/ns/net` with the same command in any running distro that already hosts an EgressLab helper. Matching values mean a shared network namespace. Use a clean WSL host, or run in the private underlay described below to keep a test separate from a running helper. A second distro name alone does not isolate the underlay.

   In WSL, install the runtime tools and check time against Windows before running the signed operations.

   ```bash
   sudo apt-get update
   sudo apt-get install -y ca-certificates curl iproute2 nftables procps wireguard-tools
   date -u
   ```

   Compare with `(Get-Date).ToUniversalTime()` in PowerShell. From a source checkout, run `bash scripts/wsl-preflight.sh` inside WSL for the namespace, WireGuard and nftables checks.

2. **Install matching binaries and initialize the signing key.** Verify the Windows zip and Linux tarball using [Installing a release](#installing-a-release). Extract the Windows zip to a fresh folder and run these PowerShell commands from that folder. Follow step 3 of the release installation instructions in WSL to install the six Linux binaries. Set `$Cli` in the PowerShell window used for the rest of this quickstart.

   ```powershell
   $Cli = (Resolve-Path .\egresslab-controller-lab.exe).Path
   & $Cli init-key
   $PublicKey = & $Cli public-key
   $PublicKey | wsl -d $Distro -- sudo install -D -o root -g root -m 0600 /dev/stdin /etc/egresslab/helper-auth.pub
   ```

3. **Provision the Linux runtime.** On a runtime `install-runtime.py` manages, use `prepare-provisioning`, `vault-init` and `pair` as described under [Installing a release](#installing-a-release) instead of the manual commands here and the manual `helper-auth.pub` copy in step 2. Otherwise, in the WSL shell, create the three dedicated worker users and the relay store, and initialize the empty vault. Use [the Multi-source helper instructions](#multi-source-helper-step-29c4b) to choose and install a verified `4.ident.me` IPv4 pin before starting the helper.

   ```bash
   for user in egresslab-probe egresslab-proxy egresslab-relay; do
     id "$user" >/dev/null 2>&1 || sudo useradd --system --user-group --no-create-home --shell /usr/sbin/nologin "$user"
   done
   sudo install -d -o root -g root -m 0700 /etc/egresslab/vault /var/lib/egresslab/vault /var/lib/egresslab/transport
   sudo /usr/local/bin/egresslab-helper vault-init
   ```

   Resolve candidates with `getent ahostsv4 4.ident.me`. Set `PIN` to a candidate and confirm that `curl -q --noproxy '*' --fail --max-time 10 --resolve "4.ident.me:443:$PIN" https://4.ident.me/` returns a public IPv4. Keep normal TLS verification enabled and use the verified `PIN` in the linked installation commands.

4. **Create the profile and endpoint.** Use the desktop app or start the development HTTP controller on `127.0.0.1:8787`. For the HTTP path, run in PowerShell from the controller directory.

   ```powershell
   $TokenBytes = New-Object byte[] 32
   $Random = [Security.Cryptography.RandomNumberGenerator]::Create()
   $Random.GetBytes($TokenBytes)
   $Random.Dispose()
   $env:EGRESSLAB_CONTROL_TOKEN = [BitConverter]::ToString($TokenBytes).Replace('-', '')
   $Controller = Start-Process -FilePath (Resolve-Path .\egresslab-controller.exe).Path -WindowStyle Hidden -PassThru
   $Headers = @{ Authorization = "Bearer $env:EGRESSLAB_CONTROL_TOKEN" }
   $Api = 'http://127.0.0.1:8787/api/v1'
   $Ready = $false
   foreach ($Attempt in 1..20) {
       if ($Controller.HasExited) { throw 'The development controller exited' }
       try {
           Invoke-RestMethod -Uri "$Api/health" -Headers $Headers -TimeoutSec 1 -ErrorAction Stop | Out-Null
           $Ready = $true
           break
       } catch { Start-Sleep -Milliseconds 250 }
   }
   if (!$Ready) { throw 'The development controller did not become ready' }
   $Profile = Invoke-RestMethod -Method Post -Uri "$Api/profiles" -Headers $Headers -ContentType 'application/json' -Body '{"name":"Main"}'
   $Body = @{ name = 'Main'; protocol = 'socks5'; profile_id = $Profile.id; port = 1080 } | ConvertTo-Json
   $Endpoint = Invoke-RestMethod -Method Post -Uri "$Api/endpoints" -Headers $Headers -ContentType 'application/json' -Body $Body
   $Profile.id
   ```

   If you use the desktop app, set `$Profile` and `$Endpoint` from the corresponding IDs, for example `$Profile = @{ id = 'PROFILE_ID' }`.

5. **Stage the WireGuard config with the helper stopped.** In WSL, install a root-only copy and pass the profile ID from step 4. Record the returned `stage_id` as `$StageID` in PowerShell.

   ```bash
   sudo install -o root -g root -m 0600 /path/to/vpn.conf /var/lib/egresslab/vault/import.conf
   sudo /usr/local/bin/egresslab-helper vault-stage PROFILE_ID
   ```

6. **Start the helper** in a separate WSL terminal. For a private underlay, run the same command inside the private shell described below.

   ```bash
   sudo /usr/local/bin/egresslab-helper -uid "$(id -u)" -gid "$(id -g)" \
     -auth-public-key-file /etc/egresslab/helper-auth.pub \
     -enable-lab-lifecycle -enable-vault -enable-tunnel \
     -enable-multi-probe -probe-uid "$(id -u egresslab-probe)" -probe-gid "$(id -g egresslab-probe)" \
     -enable-proxy -proxy-uid "$(id -u egresslab-proxy)" -proxy-gid "$(id -g egresslab-proxy)"
   ```

7. **Trust the runtime and initialize the authority.** Run `& $Cli -wsl-distro $Distro -approve trust-runtime`, then `& $Cli -approve init-reservations` once per Windows user. For an existing authority, use `& $Cli list-reservations` to inspect it. The authority is shared by that user's runtimes and controller data directories.

8. **Connect and reserve.** Run each command in order and continue only when it succeeds.

   ```powershell
   $Lab = & $Cli -wsl-distro $Distro -approve create-lab $Profile.id | ConvertFrom-Json
   & $Cli -wsl-distro $Distro -approve connect-tunnel $Profile.id $Lab.namespace $StageID
   $Hold = & $Cli -wsl-distro $Distro -approve -retry-evidence reserve-egress $Profile.id $Lab.namespace | ConvertFrom-Json
   $Hold.reservation.ipv4
   ```

   A reservation obtains fresh evidence from both pinned HTTPS sources before committing. `-retry-evidence` allows up to four attempts, five seconds apart, after `EVIDENCE_UNAVAILABLE`. If it persists, check the helper log for the failed source, WireGuard reachability, the current ident.me pin and clock synchronization. `probe-egress-multi` with `-wsl-distro $Distro` runs a standalone diagnostic. After an uncertain reservation result, check `list-reservations` before another attempt.

9. **Serve and verify.** Run `& $Cli -approve serve-endpoint $Endpoint.id` in the foreground. It uses the stored profile binding, so omit `-wsl-distro`. In another terminal, point a client at the printed loopback SOCKS5 endpoint with its credentials and enable proxy-side hostname resolution (`socks5h`). A request to `https://api4.ipify.org/` through the proxy should return `$Hold.reservation.ipv4`.

10. **Retire the route.** Stop the listener with Ctrl+C, then run these commands in PowerShell. After an automatic recovery, look up the current reservation ID and namespace before releasing or deleting. Keep the helper running if either cleanup command reports an error.

   ```powershell
   & $Cli -wsl-distro $Distro -approve release-egress $Hold.reservation.id
   & $Cli -wsl-distro $Distro -approve delete-lab $Profile.id $Lab.namespace
   & $Cli list-reservations
   & $Cli -wsl-distro $Distro list-labs
   ```

   Clean retirement requires a confirmed release, a `deleted` lab response and neither ID in the inventories. With a private underlay, any manual `ip netns list` must run in the helper's mount namespace. An empty list of names alone does not prove kernel retirement. If the helper reports a namespace may still live on, keep the helper running, check its log and retry `delete-lab` after kernel references have drained.

### Private WSL underlay for a disposable test

Use a separate test distro with its own helper socket and vault. Install `slirp4netns`. In one WSL terminal, start a private root shell with `sudo unshare --mount --net --propagation private bash`. In that shell, run the following and leave it open.

```bash
mkdir -p /run/netns
mount -t tmpfs -o mode=0755 tmpfs /run/netns
ip link set lo up
echo "Private shell PID is $$"
```

In a second WSL terminal in the same distro, run `sudo slirp4netns --configure --disable-host-loopback --mtu=1500 PRIVATE_SHELL_PID eth0`. Keep it open. Back in the private shell, check `ip route show default dev eth0`, then start the helper from step 6. Since this shell is root, replace its caller `$(id -u)` and `$(id -g)` with `$(id -u USER)` and `$(id -g USER)` for the distro's default user. For this test use a numeric IPv4 WireGuard endpoint, or bind-mount a private resolver file with `nameserver 10.0.2.3` over `/etc/resolv.conf` in the private shell before starting the helper. The host CLI still reaches the helper through the same distro's filesystem socket. Stop the helper, exit the private shell and stop `slirp4netns` after step 10 succeeds.

## Prerequisites

- macOS (Apple Silicon or Intel), Homebrew, Lima, Ubuntu 24.04 LTS guest
- Go 1.26.11 or later (`go.mod` names the toolchain; an older Go downloads it)

## Install Lima

```bash
brew install lima
limactl --version
```

## Create the Ubuntu VM

```bash
limactl start --name=egresslab --containerd=none --mount-none \
  --cpus=2 --memory=2 --disk=16 template:ubuntu-24.04
limactl shell egresslab                      # enter the VM
uname -s; uname -m; cat /etc/os-release      # inside the VM: verify the OS
```

## Install Linux Networking Tools

Inside the VM:

```bash
sudo apt-get update
sudo apt-get install -y iproute2 wireguard-tools nftables procps curl
ip -Version; wg --version; nft --version
```

## Cross-Compile the Network Agent

On the macOS host, from `services/network-agent` (`arm64` matches the tested VM; use `amd64` for an x86-64 VM):

```bash
go test ./...
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -o /tmp/egresslab-agent-linux ./cmd/egresslab-agent
```

## Transfer the Executable

```bash
# macOS
limactl copy --backend=scp /tmp/egresslab-agent-linux egresslab:/tmp/egresslab-agent-linux
# Inside Ubuntu
install -m 755 /tmp/egresslab-agent-linux "$HOME/egresslab-agent"
```

## Environment Configuration

- The Agent requires `EGRESSLAB_AGENT_TOKEN`: a cryptographically random 32-byte token, 64 hex characters.
- Never commit real tokens, private keys or credentials. Development secrets live in git-ignored `.env` files.
- In a VM, transfer only the Agent secret, securely, and restrict its file to the owning user.

## Run the Agent

Inside Ubuntu, load the Agent environment and run `"$HOME/egresslab-agent"`. It listens on `127.0.0.1:8788` and must not be exposed to an untrusted network.

## Verify the Agent

```bash
curl -sS -H "Authorization: Bearer $EGRESSLAB_AGENT_TOKEN" http://127.0.0.1:8788/health
```

Other read-only endpoints: `GET /system/info`, `/capabilities`, `/network/interfaces`, `/network/links`, `/network/namespaces`.

## Verified Development Environment

- Tested: macOS host, Ubuntu guest under Lima, ARM64, agent built with Go 1.25.1, no container runtime.
- Observed: agent running; Linux ARM64 discovered; iproute2, WireGuard tools, nftables and the network namespace handle detected; `CAP_NET_ADMIN` missing; named namespace discovery working (empty list).

## Current Limitations

The agent's HTTP API is read-only: every route is `GET`, and the controller treats the agent as healthy only when it reports `mode=read-only` and `network_ready=false`. The agent refuses to start as root or with `CAP_NET_ADMIN`, `CAP_NET_RAW` or `CAP_SYS_ADMIN`.

Privileged networking exists only as **lab CLIs** run by hand with `sudo` on the VM, plus the helper's opt-in sealed lab lifecycle. Nothing triggers either over HTTP:

| Command | What it exercises |
|---|---|
| `egresslab-netns-lab` | Create and delete an owned lab namespace |
| `egresslab-veth-lab` | Veth pair between two lab namespaces |
| `egresslab-firewall-lab` | Sealed nftables table (policy drop; IPv6, DNS and DoT/DoQ drops ahead of loopback) with kernel readback |
| `egresslab-wireguard-lab` | WireGuard between two lab namespaces |
| `egresslab-vpn-lab -file vpn.conf` | Real VPN egress through a sealed namespace (details below) |
| `egresslab-wg-inspect`, `egresslab-wg-vault-lab` | Config import summary; in-memory or opt-in encrypted staging (never against the helper's managed vault) |
| `egresslab-lab-recover [-delete \| [-require-empty] [-json]]` | Report (default) leftovers of a crashed session; `-delete` removes only orphan namespaces holding nothing but `lo`/lab veth (never one with WireGuard) and stale markers; an orphan hop namespace (`egresslab-hop-*`) only with `lo` alone, once its lab is gone. Underlay and exit drop tables (`egresslab_ul_*`, `egresslab_xd_*`) are never removed automatically. `-delete` exits nonzero while anything remains. `-json` prints the inventory as JSON and is refused with `-delete` |
| `egresslab-helper -uid <UID> -gid <GID>`, `egresslab-helperctl ping\|recover-scan\|helper-info\|list-labs\|stage-info\|create-lab\|verify-lab\|delete-lab\|connect-tunnel\|disconnect\|probe-egress` | Helper IPC over a Unix socket with `SO_PEERCRED`: read-only `Ping`/`RecoverScan`/`HelperInfo`, optional `AuthorizeCheck` dry-run, sealed labs, managed vault, signed tunnel and probe (below) |

`egresslab-vpn-lab` seals the namespace, installs a VM-side underlay table for the tunnel's fwmark, brings up `wg0`, verifies the underlay policy and firewall by readback, probes the egress IP and pins it as an active lease, then simulates tunnel loss. For acceptance evidence, capture the outer interface from before the fault through the post-fault attempts and record the pre-fault workload and any outer TCP or DNS traffic. An unsuccessful probe alone gives no evidence about the path taken by its packets.

Still not implemented:
- Tunnels and probes through the privileged helper (design: `docs/PRIVILEGED-HELPER.md`). The helper creates, verifies and deletes sealed, loopback-only labs with `-enable-lab-lifecycle`, driven from the host by `egresslab-controller-lab`.
- DNS through the tunnel. DNS (TCP and UDP 53 and 853) and IPv6 are dropped inside lab namespaces ahead of loopback (Step 28B); helper labs also disable IPv6 on every interface (`sysctl`, Step 28A).
- Multi-peer configs, and hostname endpoints in the legacy `egresslab-vpn-lab` (the importer reports `vpn_lab_compatible=false`); the managed tunnel accepts hostnames (`managed_vpn_compatible`, Step 27C.3).
- SOCKS5 runtime activation.

`network_ready` must stay `false` until route verification and network enforcement are implemented. Each entry below from Step 31D.3e to "Release binaries on macOS and two Lima runtimes (Step 36)", except the Step 36 Windows release entry, records that application networking (as a whole) remained disabled.

### Running the lab code on the VM

Unit tests use fake command runners; only a VM run exercises the real kernel paths:

```bash
cd services/network-agent
go test ./...
go build -o ~/.local/bin/egresslab-vpn-lab ./cmd/egresslab-vpn-lab
go build -o ~/.local/bin/egresslab-lab-recover ./cmd/egresslab-lab-recover
sudo ~/.local/bin/egresslab-vpn-lab -file ~/.config/egresslab/private/vpn.conf # IPv4 endpoint, AllowedIPs 0.0.0.0/0
sudo ~/.local/bin/egresslab-lab-recover # should report nothing after a clean exit
```

- On WSL, do not keep these binaries in `/tmp`: WSL empties it at every distro boot and stops an idle distro. Keep `vpn.conf` on the Linux filesystem, not under `/mnt/<drive>` (files there show mode 777, so the config is rejected).
- Firewall readback tests use real `nft -j` captures: `testdata/nft-lab-sealed-v2.json` is the current seal (Step 28B, nft 1.0.9, Lima); `testdata/nft-lab-sealed.json` (earlier seal, now refused) and `testdata/nft-lab-probe-permitted.json` come from nft 1.0.2 (WSL2), which prints the current seal like 1.0.9. To refresh them for another nft version, from a second terminal while a lab is sealed:

```bash
sudo ip netns exec <egresslab-lab-...> nft -j list ruleset
```

### Helper IPC (Steps 22–25)

The helper runs as root in this lab step; the production design keeps only `CAP_NET_ADMIN`. Install root-owned binaries:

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

- Other UIDs get no reply. `egresslab-helperctl` refuses to run as root and refuses a production socket not served by root. Users outside your primary group cannot reach the socket.
- Ctrl+C, `SIGTERM` or closing the terminal removes the socket. After a `SIGKILL` the helper refuses to start while `/run/egresslab/helper.sock` exists.
  - On an installed runtime, run `sudo egresslab-helper recover-stale-socket --approve`. It refuses while a helper runs, while any lab resource remains (run `egresslab-lab-recover` first), and for any socket it cannot prove stale. [Details](PRIVILEGED-HELPER.md)
  - A development build has no installation receipt, so the command refuses it. There, and for a socket the command calls unsafe, check that `pidof egresslab-helper` prints nothing, then remove the socket with `sudo rm`. Do not use `pgrep -x egresslab-helper`: Linux truncates process names to 15 characters, so it never matches.
- Without `-auth-public-key-file` the helper answers `AuthorizeCheck` with `authorization unavailable`. To enable the dry-run:

```bash
sudo /usr/local/bin/egresslab-helper -uid "$(id -u)" -gid "$(id -g)" \
  -auth-public-key-file /etc/egresslab/helper-auth.pub
```

- The key file holds the controller's Ed25519 public key as 64 hex characters. Its absolute path, the file and every directory up to `/` must be root-owned, not group- or other-writable, and not symlinks (so `/tmp` is refused). A refused configuration exits before touching `/run/egresslab`. The helper never loads a private key.
- Every start generates a new random helper ID (epoch), logged with the key's SHA-256 fingerprint and returned by `helper-info`. Capabilities minted for an earlier start are refused, so after a restart the controller must read the new ID first. The old `-helper-id` flag is refused. To replace the key: stop the helper, write the new key file, start again.
- A backward WSL clock step between two checks used to make the helper refuse every capability (`authorization denied`), silently, until a restart. Since 2026-11-27 authorization only pauses until the clock catches up ("Clock rollback and host clock skew in authorization (2026-11-27)").
- `egresslab-helperctl` cannot send `AuthorizeCheck`; the controller mints capabilities; the agent does not forward them yet.
- `-enable-lab-lifecycle` (requires `-auth-public-key-file`) lets the helper create, verify and delete sealed labs, at most 8, one per profile. The flag is refused if the kernel would add fallback tunnel devices to new namespaces; `create-lab` is refused while any lab resource the helper does not own exists (run `egresslab-lab-recover`). `list-labs`, `verify-lab` and `delete-lab` work from helperctl directly; `create-lab` reads a controller-signed capability from stdin. On Ctrl+C the helper deletes its labs; after a `SIGKILL`, `sudo egresslab-lab-recover` reports them as orphans and `-delete` removes those holding only `lo` (and a lab veth) whose recorded identity still matches; one with WireGuard stays, with its underlay table, until a kernel restart.
- Run the `internal/helperipc` socket tests as a non-root user (under root, tests needing a non-root client skip); the key-loader and vault tests in `cmd/egresslab-helper` run under both.

### Controller lab CLI (Step 26)

`egresslab-controller-lab` runs on the host (Windows, macOS or Linux) and signs with the controller key. Provision once:

```bash
egresslab-controller-lab init-key # never replaces an existing key
egresslab-controller-lab public-key # 64 hex characters: copy them to the helper's key file
```

Then start the helper with `-auth-public-key-file <that file> -enable-lab-lifecycle`, trust the runtime once, and run:

```bash
egresslab-controller-lab runtime-status
egresslab-controller-lab -wsl-distro Ubuntu-22.04 -approve trust-runtime # Windows; on macOS/Linux omit -wsl-distro
egresslab-controller-lab -approve create-lab <profile ID from the desktop>
egresslab-controller-lab list-labs
egresslab-controller-lab verify-lab <profile ID> <namespace>
egresslab-controller-lab -approve delete-lab <profile ID> <namespace>
egresslab-controller-lab stage-info <profile ID> # needs -enable-vault
egresslab-controller-lab -approve connect-tunnel <profile ID> <namespace> <stage ID> # needs -enable-tunnel
egresslab-controller-lab -approve disconnect <profile ID> <namespace>
egresslab-controller-lab -approve probe-egress <profile ID> <namespace> # needs -enable-probe
egresslab-controller-lab multi-probe-policy # needs -enable-multi-probe
egresslab-controller-lab multi-probe-target <profile ID> <namespace> # needs -enable-multi-probe
egresslab-controller-lab -approve probe-egress-multi <profile ID> <namespace> # needs -enable-multi-probe
egresslab-controller-lab -approve init-reservations # once per OS user and host
egresslab-controller-lab list-reservations
egresslab-controller-lab inspect-state-compatibility # local, read-only: stored and effective state versions
egresslab-controller-lab -approve reserve-egress <profile ID> <namespace> # holds the address durably
egresslab-controller-lab -approve release-egress <reservation ID> # revokes the generation, then releases
egresslab-controller-lab -approve recover-egress <reservation ID> # only after a helper crash and a guest reboot
egresslab-controller-lab -approve serve-socks <reservation ID> 1080 # SOCKS5 on 127.0.0.1:1080, foreground
egresslab-controller-lab -approve serve-endpoint <endpoint ID> # a stored SOCKS5 endpoint, foreground
egresslab-controller-lab -approve -recover [-recover-ip same|any] [-recover-attempts N] [-recover-window D] serve-endpoint <endpoint ID> # replaces a faulted route; one per profile
```

- `disconnect` and `delete-lab` never release a durable reservation. Only `release-egress` does, through the runtime and helper process that hold it, or `recover-egress` after that helper crashed and the guest rebooted (Step 31E.3). Do not copy an authority between hosts or run `init-reservations` again to work around a mismatch.
- `-runtime auto` uses WSL on Windows (`-wsl-distro`; trust and lab commands need it named), Lima on macOS (`-lima-instance`, default `egresslab`) and the host itself on Linux. A profile stays bound to the runtime it was first used on (`unbind-profile` and `untrust-runtime` release it).
- Every failure carries a code such as `RECOVERY_REQUIRED` or `RUNTIME_UNTRUSTED`. If `create-lab` reports an uncertain result, run `list-labs` before retrying.
- Install `egresslab-helper` and `egresslab-helperctl` in `/usr/local/bin` inside the runtime.
- macOS: the Lima and Keychain paths are verified end to end (macOS 15.3.2, Lima 2.3.0, Ubuntu 24.04 guest, nft 1.0.9). The key lives in the login Keychain; copy the public key (not secret) into the VM:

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

Then add `-enable-vault` to the helper (with `-enable-lab-lifecycle` and the public key) and read the stage with `egresslab-helperctl stage-info <profile ID>`. `vault-stage`, `vault-revoke` and `vault-init` are refused while the helper runs. The original `vpn.conf` is not touched.

`sudo /usr/local/bin/egresslab-helper vault-check`, with the helper stopped, opens and decrypts the vault and writes nothing (J3.D.02).

To remove the stages of a deleted profile (J4.C.02), stop the helper, then:

```bash
sudo /usr/local/bin/egresslab-helper vault-inventory   # {"stages":[{"profile_id","role","stage_id"}...],"network_ready":false}
sudo /usr/local/bin/egresslab-helper vault-revoke <profile ID> legacy=<stage ID>                      # single-hop
sudo /usr/local/bin/egresslab-helper vault-revoke <profile ID> entry=<stage ID> exit=<stage ID>      # double-hop
```

Name every stage the inventory lists for that profile, with its role. If the profile's stages differ in any way, nothing is removed: "staged WireGuard configurations changed; read the inventory again". A profile missing from one controller's data folder may belong to another controller context, so check before revoking. Do not run these through `with-runtime-maintenance`.

### Managed tunnel (Step 27B.2)

- Add `-enable-tunnel` (needs `-enable-vault`). On a sealed lab, `egresslab-helperctl connect-tunnel <profile ID> <namespace> <stage ID> < capability.json` brings the staged config up as `wg0` (`tunnel_configured`: configured only; no handshake or egress checked, no traffic permitted); `egresslab-helperctl disconnect <profile ID> <namespace>` removes it. `egresslab-controller-lab -approve connect-tunnel` signs the capability.
- A hostname endpoint is resolved once by `connect-tunnel` and pinned (Step 27C.3); `stage-info` never resolves.
- `verify-lab` re-checks the IPv6 switches (Step 28A), the peer, the IPv4 addresses, MTU, rules and routes (Step 27C.2); any drift faults the lab and removes the tunnel.
- One tunnel per helper: while it exists, `create-lab` gets `LAB_BUSY`.
- Stop the helper normally (Ctrl+C or `SIGTERM`) so it removes the tunnel before the namespace.
  After a crash, keep the underlay table until the kernel restarts. An empty recovery scan cannot
  establish that the WireGuard socket and all namespace references are gone. On WSL,
  `wsl --shutdown` stops all running distributions and their helpers. See
  [helper crash recovery](PRIVILEGED-HELPER.md#sealed-lab-lifecycle).

### Managed probe worker (Step 29B.1)

The diagnostic probe runs `egresslab-probe` as its own system user through `setpriv` (util-linux, installed on Ubuntu by default). Install it once, root-owned, and create the user:

```bash
# On the macOS host, from services/network-agent
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -o /tmp/egresslab-probe ./cmd/egresslab-probe
limactl copy --backend=scp /tmp/egresslab-probe egresslab:/tmp/egresslab-probe

# Inside the VM
sudo install -o root -g root -m 0755 /tmp/egresslab-probe /usr/local/bin/egresslab-probe
id egresslab-probe >/dev/null 2>&1 || sudo useradd --system --user-group --no-create-home --shell /usr/sbin/nologin egresslab-probe
sudo /usr/local/bin/egresslab-probe   # must print: probe must not run as root
```

- On Windows, build with `GOOS=linux GOARCH=amd64` (or `arm64`, per `uname -m` in the distribution) and install it from its `/mnt/c/...` path the same way.
- Do not reuse the agent's UID: the worker needs neither the helper socket nor the vault.
- To enable the signed probe (Step 29B.2a), add to a helper started with `-enable-tunnel`:

```bash
-enable-probe -probe-uid "$(id -u egresslab-probe)" -probe-gid "$(id -g egresslab-probe)"
```

- The log then reads `signed sealed lab, managed tunnel and diagnostic probe enabled; proxy disabled`. `egresslab-helperctl probe-egress PROFILE_ID NAMESPACE < capability.json` runs one probe of the lab's tunnel; `egresslab-controller-lab -approve probe-egress PROFILE_ID NAMESPACE` signs the capability and prints the observation (Step 29B.2b).

### Managed multi-source worker (Step 29C.3)

- Two modes: with no arguments, the single-source Cloudflare probe of Step 29B.1; with `--source SOURCE_ID IPV4`, one request to a built-in source (`cloudflare_trace` or `ident_me`) pinned to that numeric address. Only the helper uses the second mode, inside that source's own timed firewall window; a manual run produces no managed evidence.
- Before any request it refuses root, supplementary groups, any capability and a missing no_new_privs; it checks its arguments before that:

```bash
egresslab-probe --source unknown 9.9.9.9        # unknown probe source, exit 1
egresslab-probe --url https://example.com/      # invalid probe arguments, exit 1
egresslab-probe --source ident_me 2001:db8::1   # invalid probe destination, exit 1
```

- Build and test it on Linux before installing. End-to-end multi-source testing over the VPN goes through the controller (Step 29C.4c); do not open the lab firewall by hand to try it.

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

- Upgrading from single-source mode also needs the Step 29C.3 worker: an older one passes the helper's ownership checks but refuses `--source`, so the first signed attempt faults the lab. Before starting the helper, `/usr/local/bin/egresslab-probe --source unknown 9.9.9.9` must print `unknown probe source` (an older worker prints `probe accepts no arguments`).
- The file holds one canonical public IPv4 address other than `1.1.1.1` and at most one trailing LF: no `IDENT_PIN=`, URL, host name or port.
- `check-multi-probe-pin` applies the helper's startup rules (ownership, directories, size, address policy) to an absolute canonical path (no `..`, `//` or trailing `/`) and prints the pin. If it refuses, the working pin is untouched and the root-only staging directory `/etc/egresslab/.multi-probe-pin.*` is left to inspect and remove.
- Start the helper with `-enable-multi-probe` instead of `-enable-probe` (never both):

```bash
sudo /usr/local/bin/egresslab-helper -uid "$(id -u)" -gid "$(id -g)" \
  -auth-public-key-file /etc/egresslab/helper-auth.pub \
  -enable-lab-lifecycle -enable-vault -enable-tunnel \
  -enable-multi-probe -probe-uid "$(id -u egresslab-probe)" -probe-gid "$(id -g egresslab-probe)"
```

- A missing or unsafe pin file stops the start before the socket exists.
- `egresslab-helperctl multi-probe-policy` prints the policy version, the pin, and the helper epoch, runtime ID and public-key fingerprint; compare the last three with `helper-info`. The policy is metadata, not authorization.
- `egresslab-helperctl probe-egress-multi PROFILE_ID NAMESPACE < capability.json` takes the signed capability on stdin and no destination argument.
- Do not hand-craft capabilities or open the managed firewall by hand; the controller signs `PermitMultiProbeV2` (`PermitMultiProbeV1` before Step 30B.2). Changing the pin needs the same provisioning and a helper restart (a new epoch).

### Multi-source verification from the controller (Step 29C.4c)

Start the helper with `-enable-multi-probe` and the pin, with the controller's public key in `/etc/egresslab/helper-auth.pub`. From the host:

```bash
egresslab-controller-lab runtime-status
egresslab-controller-lab helper-info
egresslab-controller-lab multi-probe-policy # same helper_id, runtime_id and public_key_sha256 as helper-info
egresslab-controller-lab -approve probe-egress-multi <profile ID> <namespace> # trusted runtime, configured tunnel
```

- The answer holds the agreed public IPv4 address (both sources must agree), start, finish, earliest observation and handshake times and each source's evidence, with `network_ready: false`.
- Afterwards the tunnel stays configured and sealed: `verify-lab` says `tunnel_configured`, and read-only VM checks (`sudo ip netns pids <ns>`, `sudo ip netns exec <ns> wg show wg0 latest-handshakes`, `sudo ip netns exec <ns> nft list ruleset`) show no process and no `egresslab_probe4` set or permit.
- Do not retry an uncertain or faulted attempt automatically, and do not fall back to `probe-egress`: inspect `list-labs`, `recover-scan` and the helper log, then delete a faulted lab. Disconnect and delete the lab after a smoke test. No lease, profile activation or application traffic results.

### Sticky IP smoke test (Step 30A)

- Run two separately approved `-approve probe-egress-multi` on one configured tunnel without disconnecting. The first success pins the generation's expected address in the helper; the second must return it. A different consensus address faults the tunnel even when both sources agree; a failed attempt returns no evidence and never replaces the pin.
- Do not provoke an address change by editing the managed firewall, routes or WireGuard configuration.
- `LAB_FAULTED` is not necessarily a sticky violation (HTTPS, consensus and handshake failures look the same): read the helper log, `list-labs` and `recover-scan`, delete the faulted lab and do not retry on it.
- Keep clocks synchronized. The helper then checked `issued_at` with no allowance, so a VM clock behind the host's refused fresh capabilities (`AUTHORIZATION_DENIED`); the 5 s allowance applies only to evidence the controller checks. Since 2026-11-27 the helper allows 4 s ("Clock rollback and host clock skew in authorization (2026-11-27)"). Fix time synchronization rather than the tolerance.

### Generation-bound multi-source verification (Step 30B.2)

Upgrade `egresslab-helper`, `egresslab-helperctl` and the controller together (and rebuild `egresslab-probe` from the same revision). `-enable-multi-probe` now enables `PermitMultiProbeV2` only (named in the start log); the pin and the controller key stay. Mixed versions refuse each other, with no negotiation or fallback.

```bash
egresslab-controller-lab multi-probe-policy # policy: PermitMultiProbeV2
egresslab-controller-lab multi-probe-target <profile ID> <namespace> # the configured tunnel's generation
egresslab-controller-lab -approve probe-egress-multi <profile ID> <namespace>
```

- `multi-probe-target` is read-only and needs a configured tunnel (a sealed lab answers `INVALID_REQUEST`).
- The result adds `tunnel_generation` and `attempt_nonce`. Two successes without reconnecting report the same generation and address with different nonces. After a confirmed `disconnect` and `connect-tunnel` the generation changes, and the old generation's capabilities or evidence are refused (unit-tested; do not mint one by hand). Generation, pin and nonce never appear in helperctl arguments. Never fall back to a legacy operation.
- The controller refuses evidence 60 s or older at receipt (host clock against the runtime's `observed_at`, no skew allowance), so keep clocks synchronized. The output is diagnostic only.

### Candidate reservation testing (Step 31A)

- `ReserveEgressCandidateV1` is tested with the helper's fake managed tunnel backend, real signatures and real Unix sockets (`reserve-egress` sends it since Step 31D.2).
- Development stays in the Windows repository; the Linux-only tests run against the same mounted repository through `wsl.exe`, as a normal user (never root). From PowerShell, in `services\network-agent`:

```powershell
go test -count=1 -run 'TestCandidate' ./internal/helperauth ./internal/helperipc
go test -count=100 -run '^TestCandidateConcurrentConsumption$' ./internal/helperipc
wsl -d Ubuntu-22.04 -- bash -lc 'cd /mnt/d/project/egresslab/services/network-agent && go test -race -count=100 -run "^TestCandidateConcurrentConsumption$" ./internal/helperipc && go test -race -count=1 ./...'
```

- `-race` needs cgo and a C compiler, which a plain Windows Go install lacks: run it in WSL, with `bash -lc` (`wsl --exec go` does not find a snap-installed Go; `/snap/bin` is set only by a login shell).
- Do not hand-craft reservation capabilities or open application networking.

### Reservation lifecycle smoke test (Step 31D.3e)

- Environment: macOS 15.3.2 arm64, Go 1.25.1, key in the login Keychain, default data directory `~/Library/Application Support/EgressLab` (also the authority root); Lima 2.3.0 (`vz`), Ubuntu 24.04.5 aarch64, nft 1.0.9; commit `70c7a6e`.
- Provisioned with `init-key` and `-approve init-reservations`; the WireGuard config was staged through `/dev/shm` and shredded. The helper (`-enable-multi-probe`) was stopped only once `list-reservations` showed no hold: a hold whose helper stopped could not be released.
- Verified: `reserve-egress` prepared a hold at the first attempt (`activation_allowed: false`, `network_ready: false`); a duplicate got `EGRESS_RESERVATION_HELD` in the preflight, before anything was signed; a new CLI process listed the hold; `release-egress` returned `generation_retired: true` and the lab went back to `sealed` with the underlay table gone; a reconnect got a new generation and the same address could be reserved again; a stale release got `EGRESS_RESERVATION_NOT_FOUND` before any helper call; `egresslab-lab-recover` found nothing.
- Kept: the controller key, authority marker and journal, `state.json`, `runtimes.json`, `/etc/egresslab/helper-auth.pub` (the journal keeps the history; the authority has no key rotation).
- Not run on WSL2 or native Linux; one runtime only.

### Multi-runtime collision smoke test (Step 31E.1)

- Commit `f866a75`; two Lima VMs, `egresslab` (runtime A) and `egresslab-b` (runtime B), each with its own helper, vault and socket; one controller CLI (`-lima-instance`), so one Keychain key and one journal.
- The two Proton VPN Free configs exit through different servers, so the collision used the first config on both runtimes in turn: A reserved and disconnected with its hold kept, then B brought the same config up under another profile. Labs on VM B were created before any tunnel there (`create-lab` is refused while the helper has one), and commands that change `runtimes.json` ran one at a time.
- Verified: B's `reserve-egress` of A's held address got `EGRESS_IP_COLLISION` and left the journal byte-identical; A's hold was released after its tunnel was gone, and B then held that address; two client identities ran together for 3 minutes with two distinct holds.
- First-probe failure: the first `probe-egress-multi` right after `connect-tunnel` failed on `cloudflare_trace` and faulted the lab; a recreated lab worked. Open; the provider's connection limit does not explain it.
- Helpers were stopped only once `list-reservations` was empty; B's trust record and the profile bindings were kept. Not run on WSL2 or native Linux; the collision was one client key used in turn, not two live tunnels sharing an address.

### Concurrent reservation testing (Step 31E.2)

From `services/controller`, exercise the actual process-contention tests with:

```sh
go test -race -count=1 -run '^TestAuthority(ConcurrentReserveProcesses|ConcurrentReleaseReserve|ConcurrentReleaseProcesses|ReleaseThenReserveProcesses|LockedProcessFailsFast)$' ./internal/control/ -v
```

- Commit `9c4672b` (tests only), same Mac and VMs.
- Subprocess races (`TestAuthority*`, 50 runs each on macOS and Lima): concurrent reserves give exactly one hold, release against reserve never two owners, duplicate releases one release record; losers get `busy`. Without `flock` the reserve and duplicate-release races failed 20 of 20; a blocking `flock` failed the fail-fast test (`ErrReservationBusy` at once on a held marker or journal).
- Real: two `reserve-egress` within 1 ms: one prepared, the other got `RESERVATION_BUSY` after 62 ms, before any runtime call or signature; two concurrent `release-egress`: likewise; no `EGRESS_RELEASE_UNCONFIRMED`.
- First-probe failure again: probes about 1 s after `connect-tunnel` faulted both labs; 10 s after connecting they succeeded.
- Limitations:
  - same-address live tunnels not tested (one client key on two live tunnels would take over each other's session); only synthetic admissions cover it;
  - helper restart recovery not tested: a hold whose helper restarted still cannot be released, so helpers were restarted only with no hold;
  - commands started together often lose at once with `RESERVATION_BUSY`; nothing retries. Since Step 35 opening the authority is a shared read, so they meet at the exclusive commit instead.

### Helper epoch witness (Step 31E.3a)

- Commit `1f4e895`; only the helper on `egresslab` replaced. Witness tests passed on Linux (`-count=50`, no `-race`: no cgo) and macOS. Lesson: an all-digit boot ID does not test upper-casing.
- Real (one boot, no hold): the first start logs `Persistent boot-bound helper epoch witness committed` before listening; `helper-epochs.json` is `root root 600`, one link, matching `helper-info` and `/proc/sys/kernel/random/boot_id`, with a valid checksum; a restart appends an entry. Fails closed: a `0644` ledger or a leftover `/run/egresslab/helper.sock` exits 1 with no socket and nothing written; a ledger from a pre-checksum build was refused (`invalid or noncanonical epoch witness ledger`) and removed (no hold depended on it).
- Limitations: no reboot or crash with a hold tested here (Step 31E.3d); a hold made before this step whose helper is gone stays unreleasable.

### Crash and reboot recovery smoke test (Step 31E.3)

- Commit `e958131`, all binaries rebuilt; Lima `egresslab`. Tests on macOS and Linux, including `TestEpochWitnessRecovery` and `TestRecoveredGenerationIPC`; the recovery golden vector matches in both modules; removing the distinct-boot check fails them.
- Real:
  - `kill -KILL` of the hold's helper: socket and hold stay; `egresslab-lab-recover` reports the orphan namespace and underlay table and removes neither;
  - same boot, new epoch: `release-egress` gets `INVALID_EGRESS_RELEASE` (original epoch required) before signing; `recover-egress` gets `EGRESS_REVOCATION_UNCONFIRMED` (helper log `epoch witness: kernel reboot not established`); the new epoch refuses `CreateLab` until leftovers are recovered;
  - after `systemctl reboot` (new boot ID, same runtime ID): `-approve recover-egress` released the hold with a `RecoverRetiredGenerationV1` receipt (original and new helper IDs, both boot IDs, `generation_retired: true`); a second one got `EGRESS_RESERVATION_NOT_FOUND`; a normal lifecycle followed (`RevokeEgressLeaseV1` receipt, no boot IDs);
  - no downgrade: an older controller reports `RESERVATION_JOURNAL_CORRUPT` at the recovery's release frame.
- Limitations: recovery trusts the guest (a cloned VM, a restored snapshot or root in the runtime is outside the guarantee); a helper restarted without a reboot, a hold whose generation the backend contradicted, and a hold made before Step 31E.3a stay unreleasable; only Lima ran it.

### Continuous egress monitoring smoke test (Step 32)

- Commit `195919a`; only the helper replaced. Tests cover renewal without touching the original evidence; a busy lifecycle; a changed address, source disagreement, failed probe, wrong or drifted generation, changed policy and expired health, each faulting the lab and dropping the prepared lease, with the generation retired only after a confirmed cleanup; an old monitor leaving a new generation alone; a stalled log sink.
- Real: `Egress monitor healthy` every 23 to 24 s with the same reservation, generation and address, also after the original evidence expired; a release right after a check worked; no healthy line followed it.
- Limitations: the monitor loop and wiring are covered only by this run, drift only by the fake backend; no probe failed, so the worker reason codes were not observed; while a monitor probe runs, release and disconnect answer `LAB_BUSY` and must be approved again (teardown has no priority).

### Kernel traffic gate test (Step 33)

- Commit `7356812`; Lima, nft 1.0.9; no VPN, hold or managed lab. User `egresslab-proxy` (UID 997) created with `useradd --system --user-group --no-create-home --shell /usr/sbin/nologin`.
- Real kernel run in two throwaway namespaces (client veth named `wg0`, no default route) with the code's `sealLabRules` and `managedTrafficRules(997)`: with the gate open only the proxy UID's TCP passes (other UIDs, root, IPv6, UDP and TCP 53/853 blocked); after the 10 s expiry no new connection and no data on established ones; removal by handles restores the sealed ruleset byte for byte.
- Lesson: the first input permit (any established TCP on `wg0`) admitted flows opened before the gate. Permits now mark admitted connections (`ct mark set`) and accept only marked replies.
- Readbacks: `nft-lab-traffic-active.json`, `nft-lab-traffic-expired.json`, `nft-lab-traffic-closed.json`.
- Limitations: not run through `WithTrafficWindow` on a live managed tunnel (the fake kernel with real captures covers it); no helper crash or hang simulated with a gate open.

### SOCKS5 proxy smoke test (Step 34)

For a 33-stream listener test, keep 32 CONNECTs active at a controlled origin, then submit one more through the same listener. The controller has 32 active slots and queues up to 32 more clients for at most 10 seconds. Release a slot within the queue window and check that the waiting CONNECT can use it. In a separate saturation check, hold all slots until the queued client times out. The helper separately caps admitted and waiting proxy streams per runtime. A helper-only test does not exercise the listener queue.

- Commit `145f06b`; helper with `-enable-proxy -proxy-uid 997 -proxy-gid 987`; `egresslab-proxy-dial` in `/usr/local/bin`.
- Socket handoff (scratch test): no connection with the gate closed, 0.01 s with it open, no process left in the namespace. `meta skuid` still matches the creator after `SCM_RIGHTS`, so another UID's gate or a probe window does not pass the socket.
- Cadence: with 6 s open and 17 s closed, a silent client got no data after the first close. Decision: windows chain to the monitor's renewal deadline, so the gate closes only while the monitor probes.
- `limactl shell` is binary-safe and forwards stdin close as EOF, but a killed `limactl` leaves the guest process running with no EOF, and a guest stdout close does not reach the host: hence framing both ways.
- Real (addresses compared, never printed): `serve-socks` on `127.0.0.1:1080` only; `curl -4 --socks5` always got the reserved address; refused: a wrong password, the probe source `1.1.1.1`, TCP 53 and a private address (reply 2), a domain name (reply 8). A 400 s download ran across 18 checks with one 24 s stall. Killing `serve-socks` ended helperctl at once; a release during a download took 0.5 s, buffered data drained, new CONNECTs got `reservation is not held`.
- Fixed during the run: an authorized request now waits up to 5 s for the lock (the first CONNECT got `LAB_BUSY` during a probe); a client waits up to 10 s for the stream slot, and closing a stream no longer blocks.
- Limitations: one stream per runtime, IPv4 only, no domain names; traffic paused at each monitor check; WSL2 and native Linux not run; the handoff harness is not in the tree; the last fixes came after the review.

### Endpoint integration test on two runtimes (Step 35)

- Commit `3613cdb`; route A on `egresslab` (port 1080), route B on `egresslab-b` (port 1081), one authority.
- Endpoints created through `POST /api/v1/endpoints` stay `draft` (the API's start answers 409); `serve-endpoint` serves each from its stored configuration on `127.0.0.1` only.
- Verified: no CONNECT used the other route's address; releasing A left B working and refused new A CONNECTs; a new hold for A was refused by the running listener until restarted with a new approval.
- Concurrent starts and CONNECTs collided on the journal's exclusive lock (`RESERVATION_BUSY`, `egress reservation registry unavailable`). Fixed after the run: journal reads take the lock shared (only a concurrent reserve or release makes them busy), and the per-CONNECT check runs right before the capability is sent, after the helper call and mint, reading the journal once. A later hold on the same helper is then refused as `reservation is not held`.
- Limitation: names resolved on the host prove the data plane, not DNS isolation.

### Several streams per runtime on two runtimes (Step 35)

- Commit `36f2e88`, all binaries rebuilt; routes as in "Endpoint integration test on two runtimes (Step 35)".
- Real: both listeners started together; 12 of 12 concurrent CONNECTs matched their route; 10 at once on A matched (8 served at once, the rest queued); a 150 KB/s download kept its rate while 18 new CONNECTs matched; a release with three downloads took 0.4 s, retired the generation and left the lab `sealed` (buffered data drained for about 22 s); a new hold on the same helper was refused by the running listener (`reservation is not held`) until restarted.
- Review fixes (lessons):
  - a capability is consumed when the request arrives, so a long wait for a window cannot outlast its 30 s lifetime;
  - a stream whose helperctl connection is gone ends even if the destination is idle (hang-up polled every 250 ms from the stream's start); a half-close keeps the download;
  - a cancelled plane admits and dials nothing, and callers wait until the sockets are closed;
  - a request waiting for a failed window reports that failure (or `STATE_UNCERTAIN` at its deadline), not `AUTHORIZATION_DENIED`;
  - while a release waits for the lock, new requests get `LAB_BUSY` and the release cancels any plane on each poll (a new plane could otherwise starve it);
  - a wall-clock rollback after a request arrived refuses it before its dial (`Verifier.ClockSafe`).
- Codex did not review the last round.
- Limitations: traffic still paused at each check (addressed in "Monitor overlay and isolated DNS on Windows and WSL2 (Step 35)"); a window admits new dials only while 6 s of it are left, so a late stream waits up to about 4 s (not measured); after a release a client may still read data buffered on the host; names resolved on the host.

### Windows and WSL2 run (Step 35)

- Windows 11 Pro, Go 1.26.2, commit `412aa23`; WSL2 Ubuntu 22.04, nft 1.0.2; controller on Windows through `wsl.exe`; the real authority in `%APPDATA%\EgressLab` (DPAPI key); one route.
- Real: `wsl.exe` is a binary-safe transport and, unlike `limactl`, killing it ends the guest process; the traffic gate (`ct mark`, `meta skuid`) works on nft 1.0.2; probe, reserve, 98 healthy checks, `serve-socks` and `serve-endpoint` at the reserved address, refusals and release as on Lima.
- Fixed (Windows state files):
  - `os.ReadFile` opens without delete sharing and `os.Rename` (`MoveFileEx`) cannot replace a file another process has open, so saves and CONNECT reads failed each other (`Access is denied`, sharing violations). Readers now open with delete sharing; saves rename through `SetFileInformationByHandle(FileRenameInfoEx)` with `POSIX_SEMANTICS` (fallback `os.Rename`).
  - Under `%APPDATA%` a filesystem filter (likely Defender) still refused renames at 250 to 300 saves a second, and a read could briefly find no file (read as empty state). Saves now retry up to 5 s; reads retry a sharing violation or refusal for 250 ms and a missing file for 25 ms. Result: 14414 saves in 60 s without a failure.
  - A policy-refused destination has its own error, `ErrProxyDestinationNotAllowed`.
- Limitations: the retries bound the filter's refusals without removing them (a longer refusal fails the save; the API keeps the previous definition); `-race` has not run on the Windows-only code; names resolved on the host; native Linux has not run the proxy or endpoints.

### Monitor overlay and isolated DNS on Windows and WSL2 (Step 35)

- Windows 11 Pro, commit `f66b4d5`; WSL2 Ubuntu 22.04, nft 1.0.2; the `412aa23` runtime backed up in `/root/egresslab-bin-backup-412aa23`; the real authority; one route.
- Kernel check (throwaway namespaces): the overlay and a probe window opened in one transaction resume the marked connection at once until the overlay's element expires 10 s later; new connections of any UID time out meanwhile. Readbacks: `testdata/nft-lab-monitor-overlay-*.json`.
- Tests: overlay rules, captures, drift, eligibility, the monitored probe window, the isolated resolver (aliases, private and reserved answers, loops, limits, redirects, certificates, stream exit, stalled handshake), two routes resolving at once (the only two-runtime coverage here), domain CONNECTs; 15 safety mutations caught; Windows with Go 1.26.2 and 1.23.2; `-race` in WSL.
- Real run (three holds):
  - Run 1 was faulted by a `tcpdump` started inside the lab namespace ("lab namespace is busy"). Rule: no process may run in a lab namespace. Captures use `sniff.py` (packet socket in the namespace, process moved back to the root namespace) and `tcpdump` on ports 53 and 853 in the root namespace.
  - Run 2: proxy-resolved names (curl `socks5h`) all came out at the reserved address; the Windows DNS cache held none of them; nothing on 53/853 in either namespace, no IPv6, and one SYN to the DoH server (dns.google, port 443) per lookup. A kept-alive series peaked at 18 s: the keeper stopped opening windows 14 s before the renewal deadline, but the check came at the routine interval about 8 s later.
  - Run 3, with the check due as soon as no window may open while streams run: 300 of 300 matched (p95 0.85 s, max 2.8 s); a 150 KB/s download had no stall of a second or more.
  - A release during downloads took 0.7 s and left the lab `sealed`.
- Review fixes (lessons):
  - the resolver uses built-in roots, not the platform verifier (which may fetch certificates over the host's network);
  - it waits for the DNS stream's process to exit before the CONNECT, only after an answer and only while its caller's context lasts (`serve-socks` passes the listener's context);
  - an overlay needs a 2 s opening budget to be eligible; the stream opens before the HTTP client starts;
  - reserved answers (CGNAT and others) and answers the mint would refuse (such as a probe source) are skipped; aliases are walked fully; malformed or IPv6 records and repeated CNAMEs are refused;
  - a check that ends past the windows' end keeps the routine schedule; no check starts while an authorized release waits for the lock (rechecked under the lock);
  - `TestDoHRootsVerifyServedChain` checks the chain dns.google served on 2026-11-26.
  - The second-round fixes have unit tests and mutation checks only; no real run used them.
- Limitations:
  - short pauses remain between the last window and the overlay, between the two sources' windows, and when a probe outlives the overlay's 10 s element;
  - the helper releases a DNS stream's slot asynchronously;
  - after a check slower than about 16 s, no window opens until the next check;
  - a release arriving during a check waits for it, up to 5 s;
  - the resolver is pinned to Google Trust Services roots R1, R3 and R4; another CA fails closed;
  - Google Public DNS sees the queried names, from the VPN's address;
  - one runtime on Windows; native Linux has not run it; the captures do not exclude every conceivable leak.

### Release build and release binaries on Windows and WSL2 (Step 36)

- Release packages are built by `scripts/build-release.sh VERSION`, officially by the manual GitHub Actions workflow "Release Build" (`.github/workflows/release.yml`, `main` only), which tests both modules, builds, verifies `SHA256SUMS` and uploads an artifact; it publishes no GitHub Release.
- The script:
  - refuses a version that is not `vMAJOR.MINOR.PATCH[-PRERELEASE]`, a dirty checkout or untracked files, an existing `dist/VERSION`, and a missing tool (`git`, `go`, `tar`, `zip`, `sha256sum` or `shasum`), before building;
  - builds with `CGO_ENABLED=0`, `-trimpath` and `-buildvcs=true` (the macOS Keychain store calls `/usr/bin/security`, so cross builds keep it);
  - writes tar entries with uid/gid 0 and modes 0755 (binaries) or 0644, zips without uid/gid (`-X`); clears `TAR_OPTIONS`, `ZIPOPT`, `ZIP` and `GZIP`; suppresses macOS metadata; checks each archive's exact members before hashing;
  - reserves the output directory atomically, refuses a symlinked `dist`, removes partial output on failure;
  - embeds the resolver's three trust roots by name, so an untracked file in their folder cannot enter the binary.
- Output: six controller archives (`egresslab-controller` and `egresslab-controller-lab` for Windows, macOS and Linux, amd64 and arm64; zip for Windows, tar.gz otherwise), two Linux runtime archives (agent, helper, helperctl, probe, proxy-dial, `egresslab-lab-recover`) and `SHA256SUMS`. Each archive holds `RELEASE-INFO.txt`, `LICENSE`, `README.md` and the three guides. `dist/` is git-ignored.
- No archive holds a key, WireGuard config, state file, journal or build-machine path. Since this step the docs call the real egress addresses "egress A" and "egress B".
- The trial build and the official `727fc84` artifact (Go 1.23.12, `vcs.modified=false`) each ran one approved hold on Windows and WSL2 with the existing key, vault, trust record and authority (nothing re-provisioned): probe and reserve at the first attempt; hostnames at the reserved address, none in the Windows DNS cache; kill switch (lab `wg0` down as root): requests refused, none answered by another path, lab `faulted` 2 to 5 s later, hold kept; release 0.3 s.
- Limitations:
  - the lifecycle ran on the first trial build; the hardened script's later builds (GNU and BSD tar) passed their checks but the lifecycle was not repeated;
  - native Linux has not run end to end;
  - a fault found by the keeper's traffic window was not in the helper log (logged as `Traffic window fault` since 2026-11-27);
  - `recover-egress` was not repeated with release binaries.

### Release binaries on macOS and two Lima runtimes (Step 36)

- macOS 15.3.2 arm64 at `9aa3c37` (code of `727fc84`); both Lima VMs (nft 1.0.9); routes A and B; the Mac's real authority. All tests passed on macOS and as linux/arm64 binaries in `egresslab`.
- The overlay kernel check repeated on nft 1.0.9 behaved as on 1.0.2, and the helper's parser accepted its readbacks (not added to `testdata`).
- A local release build from a clean clone (`v0.3.0-alpha.1`, `GOTOOLCHAIN=go1.23.12`, BSD tar) passed its checks. The macOS arm64 binaries are ad-hoc linker-signed (required on Apple Silicon); amd64 unsigned; none notarized.
- The runtime was installed with no hold and both helpers stopped: the arm64 archive verified with `sha256sum -c --ignore-missing`, then the "Installing a release" subshell (previous builds in `/root/egresslab-bin-backup-412aa23`).
- ident.me pin: `4.ident.me` had moved, so the first probes faulted (`source ident_me: … HTTPS_REQUEST_FAILED`). With no hold, the labs were deleted, the helpers stopped, and the new verified address installed with the "Multi-source helper (Step 29C.4b)" subshell (old pin in `/root/multi-probe-pin.before-2026-11-27`). ident.me also failed up to 9 of 30 pinned requests that day; in `727fc84` any source failure faulted the lab, and three of five holds ended that way (changed in "A source without an answer (Step 36)").
- Real run (five holds): distinct addresses; names matched their own route; 300 of 300 kept-alive requests matched on A; an idle route's first request waited 14 to 18 s for the next check; kill switch on B faulted 10 s after `wg0` went down, later requests got reply 1 with none answered by another path, and the hold stayed (requests between the cut and the fault not tested); a release during downloads waited 4.7 s for a check; no lab-namespace IPv6 or DNS-port traffic and no root-namespace query for a tested name. `state.json` and `reservation-authority.json` were unchanged afterwards.
- Fixed after the run: `list-labs` answered `LAB_BUSY: lab registry unavailable` while streams ran (`TryLock` on the lifecycle lock that the keeper holds almost always). A lock-free read exposed unsettled states (an unlisted lab being created, which `unbind-profile` could then unbind; `sealed` published before verified; a probe's temporary `faulted`). Now the registry has its own lock, read with the lifecycle lock free or held by a holder marked settled (only traffic windows and monitor checks, which change a lab only to fault it). A call at a lock handoff or during a new stream's first request still gets `LAB_BUSY`.
- Limitations: the official artifact was not run on macOS; the host's own DNS traffic was not captured (needs root); an idle route's first request may wait a monitor interval and is likely refused with `LAB_BUSY` during a check over 5 s; a release during a check waits for it; Gatekeeper with a quarantined download not tried; native Linux not run.

### Release v0.3.0-alpha.2 on macOS and two Lima runtimes (Step 36)

- The official artifact of `063fe7f` (the `list-labs` fix), checked on 2026-11-27: checksums, owners and modes, Go 1.23.12, `vcs.modified=false`, no secrets; a clean macOS build reproduced all 24 binaries byte for byte. Its docs lack the "Limitations:" heading of the macOS section (restored after).
- All four holds were faulted by ident.me checks (any source failure faulted in `063fe7f`); 7 of 8 concurrent name requests on A got `LAB_BUSY` at their DNS stream during a long check.
- Not run (holds faulted, test script hung): `list-labs` during streams, a kept-alive series, a kill switch, a release during downloads.

### A source without an answer (Step 36)

- In `063fe7f` any ident.me failure faulted the lab at the next check, so a route lasted a minute or two. Now only a source that answered wrongly faults; one that gives no answer renews nothing.
- The worker reports `HTTPS_NO_ANSWER` (not one byte back at any layer: time-out, refusal, reset or close) apart from `HTTPS_REQUEST_FAILED`. Any byte is an answer, as is a server that completed TLS and went silent; the connection records whether a byte arrived.
- The agent keeps the tunnel only if the error is the no-answer error alone, the window closed as opened, the worker is gone, the tunnel verifies as staged and the clock checks pass, with the attempt's context checked last; it returns `ErrManagedProbeSourceUnavailable` with no evidence and no pin. Anything else faults.
- The monitor renews nothing, checks the generation, rechecks 2 s later (streams or not), opens no traffic window until a success (the overlay keeps carrying established streams), and cuts the tunnel at health expiry (60 s after the last source observation).
- `probe-egress-multi` answers `EVIDENCE_UNAVAILABLE` and leaves the lab configured.
- Tests use real HTTPS servers; 14 mutations caught; each fix from three Codex rounds was verified by reverting it (the last round was not reviewed).
- Lima, first classification (11 minutes): A matched 1500 of 1500 kept-alive requests; B faulted once on `invalid egress observation: wall clock went backwards during the attempt` (the existing clock check). Kill switch: idle A faulted 3.6 s after `wg0` went down (drift caught before any source); B 0.8 s (keeper's window); a silent VPN server (WireGuard's UDP dropped) ended with `monitor health expired` 58 s after the last success, requests refused meanwhile.
- Lima, final build (8 minutes): with WireGuard's UDP dropped, `probe-egress-multi` answered `EVIDENCE_UNAVAILABLE` after 11 s and kept the lab, which later probed and reserved; no fault; 1200 of 1200 matched. One request took 16.6 s (the overlay needs 14 s of health, and only 14 s was left); one first stream got `LAB_BUSY` during a 10 s no-answer check.
- Limitations:
  - a path that answers nothing is cut at health expiry (up to 60 s after the last success), not at the first failed check; nothing new crosses it meanwhile, though established streams may flow under the overlay until 14 s before the expiry; an address change is still caught by the first source that answers;
  - a no-answer check takes 10 to 13 s, so about three in a row reach the expiry (see "A shorter connection timeout for probe sources (Step 36)");
  - long checks hold the lifecycle lock, so a first stream or a release may get `LAB_BUSY`;
  - near the end of a no-answer streak the overlay is not eligible and established streams can stall;
  - any backward clock step during an attempt faulted (changed in "Wall-clock steps no longer fault a hold (2026-11-27)");
  - alpha.1 and alpha.2 lack this change.

### Release v0.3.0-alpha.2 rebuilt from `9daebee` on macOS and two Lima runtimes (Step 36)

- The release was rebuilt from `9daebee` under the same version, so two artifacts carry v0.3.0-alpha.2 (`063fe7f` and `9daebee`), told apart by `RELEASE-INFO.txt` and `vcs.revision`; checksums taken from the first no longer match. A new change should get a new version.
- The artifact checked out (reproducible, "Limitations:" heading back). Real run: `EVIDENCE_UNAVAILABLE` after 11 s with WireGuard's UDP dropped; in 9 minutes B had no fault, and A faulted after three no-answer checks in a row: the recheck hit the health's expiry and was logged as `context deadline exceeded`.
- Limitations: three no-answer checks in a row still end a route; a shorter connect timeout or a second non-Cloudflare source would help (the first was done next); the expiry cut during a recheck is logged as the probe's deadline, not `monitor health expired`.

### A shorter connection timeout for probe sources (Step 36)

- The worker gives a source 4 s to accept TCP; TLS and the response keep 10 s. A non-connecting check takes about 5 s, so about six fit into the 60 s health instead of three.
- `TestManagedProbeConnectTimeout` fails at 10 s. On Lima, `EVIDENCE_UNAVAILABLE` came after 4.7 s instead of 11 s, and a 9-minute run had no fault (1500 of 1500 kept-alive requests).
- Limitation: a source that connects and then stays silent still takes up to 10 s per check. Released in v0.3.0-alpha.3.

### Release v0.3.0-alpha.3 on macOS and two Lima runtimes (Step 36)

- The official artifact of `272917d` (4 s connect timeout), checked on 2026-11-27: checksums, owners, modes, Go 1.23.12, reproducible 24 of 24.
- Real run: `EVIDENCE_UNAVAILABLE` after 4.5 s with WireGuard's UDP dropped; 10 minutes: A no fault (1500 of 1500); B faulted on `source ident_me: managed egress probe failed: HTTPS_REQUEST_FAILED` (something came back and was refused; the worker's fixed line cannot say what). ident.me failed about a quarter of pinned requests then. A release during downloads took 0.43 s; a kill switch faulted 5.1 s after `wg0` went down.
- Limitation: a source that sends something wrong still faults at once (addressed in "Probe failure classes (2026-11-27)").

### Desktop supervisor and private IPC on macOS (Step 37)

- macOS 15.3.2 arm64, Rust 1.92.0, Tauri CLI 2.12.6. Every run used a scratch `EGRESSLAB_DATA_DIR`; the real `state.json` and `runtimes.json` were unchanged.
- Tests: Go desktop IPC (denied routes, malformed requests, one-line replies) and the writer lock; Rust `cargo test` against the real sidecar (CRUD, `start` refused with 403, a second writer and an oversized request refused, no controller left after the session).
- `yarn tauri dev`: the webview's first requests start `egresslab-controller -desktop` as the app's child; nothing listens on 8787 and the controller has no socket; a second controller on the same directory exits with "another EgressLab controller is using this data directory"; when the app ends (SIGTERM or SIGKILL), the controller exits about 0.5 s later on EOF.
- Review fixes (lessons):
  - a list reply over 1 MiB ended the controller without a reply; it is now `500 IPC_REPLY_TOO_LARGE` and the session goes on;
  - the sidecar follows `TAURI_ENV_TARGET_TRIPLE`; a universal macOS build makes arm64, x86_64 and the `lipo`-combined sidecar (each per-architecture Rust build needs its own); Rust tests take their own target's sidecar;
  - shutdown kills the controller through a handle outside the session lock, and a starting controller registers under the shutdown lock;
  - the 15 s request deadline starts when the request is made and is rechecked after a controller start and in the pipe worker, so an expired request is never sent;
  - a rejected `invoke` reaches the UI as an `Error` with the supervisor's message;
  - the bundle's macOS minimum is 12.0 (the Go 1.25 sidecar's `LC_BUILD_VERSION`).
- `cargo` creates `src-tauri/Cargo.lock` (commit it) and `src-tauri/gen/` (ignored).
- Not checked: the UI itself (Overview, CRUD in the window), a normal quit (Cmd+Q, `RunEvent::Exit`), Windows (see "Windows checks").
- Follow-up on 2026-11-27:
  - **Pagination.** `GET` profiles and endpoints take `?limit=N&offset=M` (limit at most 500) and answer `next_offset` while more follow; the desktop reads pages of 200. Desktop IPC passes only this query form, on those two lists; a malformed raw query gets `BAD_PAGE`. Window writes and paged reads take turns, so a refresh never mixes pages from before and after a delete.
  - **One discovery request.** `GET /discovery` answers agents and tunnels from one snapshot, shared by the UI's two lists.
  - **Lock reason.** A controller refused by the writer lock exits with status 3; the supervisor waits up to 0.5 s for it and shows "Another EgressLab controller is using this data directory. Stop it, then retry." The banner was not seen in the window (no screen-recording permission).
  - **Dev port.** `yarn tauri:dev` stopped if something accepted connections on 127.0.0.1:5173; Vite runs with `--strictPort`. Left as a decision: development mode trusts whatever serves that port (a process can take it while the sidecar builds; plain `yarn tauri dev` skips the check; the risk is another local user). `yarn tauri:dev` now embeds the frontend; see "More and longer proxy streams, and desktop follow-ups (2026-11-27)".
  - **CSP.** `http://127.0.0.1:8787` removed; only Tauri's IPC origins and the dev server are allowed.
  - The two `api.ts` harness checks ran once by hand; the desktop has no frontend test suite.

### More and longer proxy streams, and desktop follow-ups (2026-11-27)

- The helper admits 32 streams (admitted plus waiting) out of 40 connections, keeping 8 free for a release and other operations; a stream lives at most 24 hours (was 8 streams and 30 minutes: too few and too short for messaging clients and WebSockets).
- `serve-socks` and `serve-endpoint` serve 32 clients at once; up to 32 more wait 10 s for a slot.
- Desktop: `yarn tauri:dev` embeds the built frontend, so no port serves the window (the build hook waits, `wait: true`, so Cargo never embeds an older build); `yarn tauri:dev:hmr` keeps Vite (see `docs/ARCHITECTURE.md`). A timer refresh is skipped while one runs, an older refresh never overwrites a newer one, and browser requests end after 15 s.
- CI: a macOS job builds the sidecar (`tauri-build` needs it), then runs `cargo fmt --check`, `clippy -D warnings` and `cargo test --locked`; it had not run on GitHub yet.
- `TestProxyStreamClosedByRelease` fills all 32 slots and still releases through the socket.
- Lima SSH sessions: each stream runs one `limactl shell`, all on one SSH connection. Ubuntu's `sshd` allows 10 sessions per connection (`MaxSessions`); beyond that `ssh` opens its own connections and `sshd` drops some under `MaxStartups 10:30:100` (8 of 40 failed). With this drop-in and a new master connection, 40 of 40 ran. Applied to `egresslab` only:

```bash
limactl shell egresslab bash -c 'printf "MaxSessions 64\n" | sudo tee /etc/ssh/sshd_config.d/70-egresslab-sessions.conf > /dev/null && sudo sshd -t && sudo systemctl reload ssh'
ssh -o ControlPath="$HOME/.lima/egresslab/ssh.sock" -O exit lima-egresslab
```

- Real run on `egresslab` (the vault stage must be made while the helper is stopped):
  - of 24 simultaneous downloads, 22 ran at full rate; 2 failed (`DESTINATION_UNREACHABLE`) because their name lookups, each its own DoH stream (about 48 dials at once), could not dial within the window;
  - long 5 to 10 KB/s downloads ended after 17 to 36 minutes with nothing in the helper log while the monitor stayed healthy; cause unknown (the helper now logs why a stream ends).
- Limitations:
  - a burst of new connections can outrun one window's dial budget, since each lookup is its own DoH stream; caching or sharing lookups was left as a decision (see the DNS cache in "Endpoint credentials, HTTP CONNECT and a DNS cache (2026-11-28)");
  - on Lima, more than about 10 streams need the `MaxSessions` guest setting; `egresslab-b` keeps the default;
  - WSL2 starts one `wsl.exe` per stream and has not run more than eight (see "Windows checks");
  - the released binaries keep the old limits.

### Probe failure classes (2026-11-27)

- A source that answered at all used to fault the lab, even when its answer said nothing about the egress address. The worker now reports one of seven classes:
  - renew nothing, fault nothing (recheck 2 s later; fault only at health expiry; see `docs/PRIVILEGED-HELPER.md`): `HTTPS_NO_ANSWER`; `HTTPS_SOURCE_UNAVAILABLE` (429 or 5xx after a verified TLS handshake); `HTTPS_REPLY_INCOMPLETE` (a verified reply timed out, or closed or reset below TLS while more was due; a proper `close_notify` mid-line still faults);
  - fault at once: `HTTPS_TLS_FAILED`, `HTTPS_UNEXPECTED_STATUS`, `HTTPS_INVALID_RESPONSE`, `HTTPS_REQUEST_FAILED`.
- Monitor lines name the reason; `probe-egress-multi` and `reserve-egress` answer `EVIDENCE_UNAVAILABLE` for the soft classes and leave the lab configured.
- Since 2026-11-28 `HTTPS_TLS_FAILED` is split three ways (nine classes): "A TLS handshake cut short (2026-11-28)".
- Tests: `TestManagedProbeNoAnswer` (22 cases against local servers, including replies cut inside the status line, a header or a chunked trailer, and a TLS 1.3 alert after the handshake); `TestManagedProbeReasonsRoundTrip` (an unknown worker line fails). Linux in `egresslab-b`, macOS. Lesson: a test that read the expected consequence from the table under test missed a mutation; the soft classes are now listed in the test.
- Lima regression run (8 minutes): no fault; ident.me answered every check, so no new reason appeared. The alpha.3 runtime was reinstalled afterwards.
- Limitations: a real 503 or cut reply cannot be produced on demand; whether these classes cover the failures seen so far is unknown until the next one is logged; needs a new release.

### A TLS handshake cut short (2026-11-28)

- Incident: ten minutes into the 24-hour soak, `source cloudflare_trace: managed egress probe failed: HTTPS_TLS_FAILED` faulted the lab; automatic recovery replaced the route in about 23 s at the same address, using one of five attempts. The check took 12 to 20 s instead of about 4 s, which fits a source that sent its first bytes and then nothing until the 10 s timeout.
- The worker now splits:
  - `HTTPS_TLS_INTERRUPTED`: the first two bytes began a TLS handshake record (22, 3), then before verification the request timed out or the connection was reset or became unreachable, and the handshake reported nothing else;
  - `HTTPS_TLS_ALERT`: a TLS alert;
  - `HTTPS_TLS_FAILED`: everything else unverified: a certificate or host name refusal (the handshake's own error decides, so the deadline cannot hide it), a non-TLS reply or single byte, a close (Go reports a TLS `close_notify` as a plain close).
- On a pinned generation, `HTTPS_TLS_INTERRUPTED` does not fault if every other source answers the pin in its own window of the same attempt; the monitor logs `probe source unavailable ... (HTTPS_TLS_INTERRUPTED, pin confirmed by 1 other); health not renewed` and rechecks 2 s later.
  - Still faults: a first probe with no pin; a second cut; the other source without an answer, with a clock step or seeing another address; a clock step at the finish; any window, cleanup or tunnel failure. Alerts, closes and certificate failures fault at once; a recurring cut faults at health expiry.
  - One cut costs about 13 s of the 30 s check, so two in a row fit within the 60 s health. During a check `ListLabs` still answers (registry settled) and `HelperInfo` takes no lock, so the recovery supervisor's polls stay readable.
- Tests: 27 no-answer and 20 interrupted-attempt cases; 17 of 19 mutations caught (the two survivors are caught by other checks); `go test -race` in WSL after the soak.
- Left as before: a runner error wrapping both a hard failure and `ErrManagedProbeSourceUnavailable` or `ErrManagedProbeNoAnswer` would be misread (no worker produces one; older than this change).
- Installed in WSL `/usr/local/bin` after the soak's teardown, built from `c5b661f`; the `56e03a8` binaries are in `/root/egresslab-bin-backup-56e03a8`. The third soak run with a real hold started on it at 16:19 that day; proof that such a hold is kept would be a `pin confirmed` line in a soak with this helper.

### Tests on Windows and release v0.3.0-alpha.3 on WSL2 (2026-11-27)

- Tests of `bb8073f`: the controller tests passed on Windows, but `TestManagedProbeNoAnswer` failed there (fixed below; CI did not test the network agent on Windows); `-race` passed in WSL. `clippy` and `cargo test` cannot link on that Windows machine (no MSVC `link.exe`); the macOS CI job runs them.
- Fixed: probe failure classes on Windows. Winsock error codes are not mapped to Unix names by `syscall.Errno.Is`, so refused or aborted connections were classed `HTTPS_REQUEST_FAILED`. Errno lists are now per system: `managed_probe_errno_other.go` (previous values) and `managed_probe_errno_windows.go` (`WSAECONNREFUSED`, `WSAEHOSTUNREACH`, `WSAENETUNREACH`, `WSAETIMEDOUT`; reset = `WSAECONNRESET`, `WSAECONNABORTED`, `ERROR_NETNAME_DELETED`). The worker runs only on Linux, so runtime behavior is unchanged. Lesson: closing with unread input sends a reset, and Windows then drops unread bytes; the test server now sends FIN and drains with a deadline. Not covered on any system: `receivingConn` marking a reset as a close.
- The alpha.3 artifact was re-checked and its amd64 runtime installed in WSL; the alpha.1 binaries are in `/root/egresslab-bin-backup-alpha1`.
- ident.me's address had changed again (the 2026-11-25 pin timed out even from the host): probes answered `EVIDENCE_UNAVAILABLE` and kept the lab. The pin was replaced as in "Multi-source helper (Step 29C.4b)", the old one kept root-only. The Lima instances keep their own pins, which may need the same change.
- First approved hold: `monitor health expired` after 108 s. The WSL VM's clock ran about 4% slow and was stepped forward about 1.1 s every 33 s (`Clock change detected` in the journal; `systemd-timesyncd` inferred from the cadence), and the helper refused to trust health across a step over 1 s (`evidenceClockStable`): by design, failing closed (streams closed, new requests refused, hold kept). `wsl --shutdown` (approved) kept the steps under 1 s for only about ten minutes; the host-side cause is unknown.
- Second approved hold: name requests matched (some took up to 13 s, not analyzed); refusals as expected (wrong password, `1.1.1.1`, TCP 53, `localhost`); 360 kept-alive requests matched; kill switch faulted the lab 5 s after `wg0` went down with the hold kept; release 0.3 s.
- `TestProxyStreamFirstRequestsJoin` failed once under `-race` in WSL (message not kept), then passed 100 of 100 runs; cause unknown.
- Limitations: a WSL VM whose clock runs a few percent slow faulted every hold within minutes once steps exceeded 1 s; before a real run check `journalctl | grep -c "Clock change detected"`. The helper now tolerates such steps ("Wall-clock steps no longer fault a hold (2026-11-27)"). Native Linux has still not run end to end.

### Wall-clock steps no longer fault a hold (2026-11-27)

- Details in `docs/PRIVILEGED-HELPER.md`.
- Between checks, health and verified evidence are timed on the monotonic clock and bounded by their wall-clock age (`freshSince`): a step alone no longer ends them; a wall clock 60 s or more ahead (a paused VM) still does.
- During a check, a step that is the only cause ends the attempt like a source without an answer (`WALL_CLOCK_STEPPED`), in the worker and in the helper around the probe and at the renewal; the check reruns 2 s later and renews nothing. An on-demand `probe-egress-multi` or `reserve-egress` across a step answers `EVIDENCE_UNAVAILABLE` and keeps the lab.
- Still faults, step or not: an invalid observation or one outside the attempt's times; a changed pinned address, generation or policy; disagreeing sources or a wrong handshake peer at the finish; a failed window cleanup or readback; a busy namespace or a tunnel that no longer verifies.
- Tests: the helper simulates a step through `LabLifecycle.clockStable` (nil in production), since Go cannot build a stepped wall-clock time; 17 mutations caught. Not caught by a unit test: the step check put back between checks. A pin set by an attempt that the helper then discards is intended (the agent verified that address). Older paths that still fail on a backward step are listed in `docs/PRIVILEGED-HELPER.md`.
- Real WSL2 run (one approved hold; working-tree helper and worker, alpha.3 ones in `/root/egresslab-bin-backup-alpha3`; `clockstep.py` sampled the clock): 16.5 minutes, 2100 kept-alive requests all at the reserved address; 31 forward steps (15 over 1 s, which would have faulted alpha.3); three checks met a step (`... (WALL_CLOCK_STEPPED); health not renewed, 35s left`) and each recheck was healthy. A 20 KB/s download ended (curl 56) after 323 s with nothing in the helper log; cause unknown, as on Lima. WSL kept the working-tree helper and worker; to go back to alpha.3, install the two binaries from `/root/egresslab-bin-backup-alpha3` into `/usr/local/bin`.
- Limitations: the helper then compared `issued_at` with no allowance (4 s since "Clock rollback and host clock skew in authorization (2026-11-27)"); backward steps were not tested on a real helper (a correction then tripped `helperauth`'s rollback check until restart, changed in the same section); needs a new release.

### Stream logs and network agent CI on Windows and macOS (2026-11-27)

- CI runs `go vet` and `go test` for the network agent on `windows-latest` and `macos-latest` too (the Winsock failure had gone unnoticed for want of it).
- The helper logs why each proxy stream ended and its byte counts, without addresses, plus any fault the keeper's traffic window finds (see "Logs" under the proxy in `docs/PRIVILEGED-HELPER.md`). The log queue holds 128 lines, so stream lines cannot crowd out a fault line.
- Tested on Linux with `-race` over real sockets (both sides closed, destination reset, client gone, context ended from outside). Not yet seen on a real helper.

### Clock rollback and host clock skew in authorization (2026-11-27)

- `helperauth`: while the wall clock reads earlier than the latest second seen, every capability is refused and that second is never lowered; once the clock catches up, authorization resumes. Before, a rollback disabled authorization silently until a restart, and a hold could then be released only by `recover-egress` after a guest reboot.
  - Replay stays impossible: nonces are pruned only at recorded times, so a pruned nonce could only look valid at an earlier time, which is refused.
  - One log line on pause (with how far behind), one on resume, queued without blocking so a stalled sink cannot stall authorization.
- `issued_at` may be up to 4 s ahead of the helper's clock (`MaxIssueSkew`): one second under the controller's 5 s evidence allowance, so second-truncation never lets the helper accept an attempt the controller refuses. The same allowance applies where the helper and `helperctl` compare an attempt's start with the issue time. Expiry has no allowance, so a helper whose clock runs behind can accept a capability for up to 34 s instead of 30.
- A queued proxy request is refused at admission if its capability expired meanwhile, or while the clock is behind.
- Tests: rollback, logging, nonce and expiry cases, 4 s accepted and 5 s refused; 7 mutations caught; WSL `-race`, Windows `go test`.

### Automatic route recovery (2026-11-27)

`serve-endpoint -recover` replaces a faulted route without a new start.
- **Approval.** `-approve -recover` approves, for this process and the endpoint's profile only, up to `-recover-attempts` automatic attempts (default 3, at most 20), counted over the whole process unless `-recover-window` (1 h to 168 h, since 2026-11-28) counts only the last window. `-recover-ip same` (default): the new route must come back at the faulted hold's address; `any` accepts another. Without `-recover`, a later hold needs a new approved start.
- **One supervisor per profile** (since 2026-11-28): a `-recover` process holds `recover-<profile>.lock` in the reservation authority's folder (where the holds are, whatever `EGRESSLAB_DATA_DIR` says); a second one for the profile refuses to start. Endpoints of the profile without `-recover` still serve and still need a new start after a fault.
- **Trigger.** The supervisor polls the helper every 5 s. Only a `faulted` state of the served lab, read from the helper epoch, runtime and key that prepared the hold, starts a recovery. Anything else stops the endpoint and touches nothing: a lab missing, elsewhere or `sealed`; another helper epoch; three unreadable polls in a row. Since Step 44A a `LAB_BUSY` lab list is not unreadable: the route stays served, and only 150 s of consecutive busy readings stop the endpoint; a busy reading neither counts towards the three nor resets their count.
- **During a recovery** every new connection is refused (kill switch); the helper already closed the streams. A client keeps the route it found at connect for both its DNS and its CONNECT.
- **Steps:**
  1. Release the faulted hold; it must confirm `generation_retired`. A busy journal, an unconfirmed release or an unconfirmed revocation is retried up to 6 times, 1 to 16 s apart (the helper reports a fault before it has finished removing the tunnel).
  2. Delete the faulted lab (since Step 44A only while no hold for the profile exists, read again before each try).
  3. Per attempt: check the endpoint, runtime and helper epoch are still those approved; create a lab, connect, probe (four tries while a source gives no answer); apply the address policy before any hold; reserve (retrying a busy journal), re-read the endpoint's plan, serve the new hold.
  - A failed attempt's lab is deleted at once unless a hold for the profile appeared meanwhile. Attempts back off from 30 s to 5 min.
  - Since Step 44A, `LAB_BUSY` from the deletes, create, connect, probe or reserve is retried every 250 ms for up to 45 s within the same attempt, without spending one (the deletes also wait out a busy journal); past 45 s the recovery stops and leaves what exists.
- **Stops, leaving what exists:** a failed or unretired release; `STATE_UNCERTAIN` and the other unconfirmed or authority codes; a changed helper; `LAB_LIMIT`; the attempt budget (a fault with no attempt left releases nothing).
- **Under `same`** the reserve's own probe cannot commit another address (the first probe pins the generation's address; sticky IP faults a tunnel reporting another). A hold with another address would be released at once.
- **Restarting the endpoint** with a hold and a faulted lab resumes the recovery; without a hold (a crash between release and reserve) it refuses to start.
- **Limits:** each recovery adds a hold and a helper retirement record, so the journal (4096 reservations) and the helper's records (1024 per epoch) bound how often a profile can recover.
- Tests: fake runtime, real authority, covering each rule; 11 mutations caught; WSL `-race`. Codex fixes became the rules above (epoch carried, hold checked before deleting a lab, budget checked before destructive steps, no `LAB_LIMIT` retry, one route per client); also Ctrl+C reaches the supervisor and `-recover=false` is refused on other commands.

### Concurrency fixes after the external review (2026-11-28)

External review of `c5b661f`; each finding checked against the code first. Controller only.
- **`runtimes.json` lost updates.** `createLab`/`existingLab` read the file, called the helper, then wrote back what they had read, so a concurrent `untrust-runtime` could be undone and two recovering `serve-endpoint` processes sharing a data folder could drop each other's binding (the loser then refused every CONNECT with "endpoint binding changed"). Now:
  - every write goes through `control.UpdateRuntimeState`: an exclusive OS lock on `runtimes.lock` (the state file is replaced by rename, so it cannot carry the lock), a fresh read, only its own change; trust and binding are rechecked inside the lock, so an untrust, unbind or rebind meanwhile wins;
  - `delete-lab` clears only a record naming the deleted lab (never one from a newer helper epoch); `verify-lab` writes only if the record is unchanged since before its helper call, else asks to be rerun; `disconnect` writes nothing;
  - no write holds the lock across a helper call; a lock held over 10 s reports `runtimes.json is locked by another process`; `Save` is unexported so the compiler finds any writer that skips the lock.
- **Helper epoch in a recovery.** The session carries the faulted hold's epoch and `currentRuntime` (every signed step) refuses any other; the helper refuses any epoch but its own, so a helper restarted mid-recovery gets no lab or hold.
- **One supervisor per profile.** `recover-<profile>.lock` sits next to the holds, so two data folders cannot supervise one hold; a second `-recover` refuses after waiting up to 2 s (Windows may release a closed handle's lock late). One endpoint per profile recovers; serving several from one supervisor is left for later.
- **Half-closed streams.** After the client's FIN a silent destination held its helper slot for 2 to 12 minutes in the first soak. The relay now ends it after 60 s of silence; the timer rearms on every byte, is monotonic, is armed before the FIN is forwarded (that write can block behind a full upload pipe), and does nothing while both sides are open.
- **Recovery budget.** Default unchanged; `-recover-window` (1 h to 168 h, `0s` refused) counts only the last window, so faults spread over weeks do not stop an unattended endpoint.
- Also fixed: a lab whose record could not be saved is now reported by the attempt, so it is dropped.
- Tests: concurrent writers, writers during the helper call, a helper restarted after the preflight, the locks, the idle timer, the budget; 10 mutations caught; Windows only (`-race` waited for WSL after the soak).
- Left as they are: an `unbind-profile` during an in-flight `create-lab` can be undone (fixed in "Profile binding lock (2026-11-29)"); a `runtimes.json` that stays unreadable or untrusted after a recovery's `create-lab` leaves that lab (the recovery stops).
- Not covered: the timer's monotonic clock and late rearm; the profile lock's location, its 2 s wait, and the namespace handed back after a record failure. Only the Windows lock path has run (Linux and macOS only compiled). That closing a stream frees the helper's slot is by design, not measured.
- The third soak run (from 16:19) used the `c5b661f` controller, so it exercised none of these fixes; those binaries ignore the new lock files, so the new CLI stayed away from the real data folder until that run ended.

### Endpoint credentials, HTTP CONNECT and a DNS cache (2026-11-28)

Controller only, for serving several applications through one endpoint; details in `docs/PRIVILEGED-HELPER.md`.
- **Stable credentials.** `serve-endpoint` keeps an endpoint's username and password across starts, derived from a controller-key signature over the endpoint ID and a random rotation nonce; only the nonce is on disk (`endpoint-credentials/`).
  - `endpoint-credentials ENDPOINT_ID` prints them; `rotate-endpoint-credentials ENDPOINT_ID` replaces them from each listener's next start; `serve-socks` still draws new ones per start.
  - The printed pair stays valid across restarts, so it is as sensitive as the password; a rotation alone does not retire a captured pair.
  - The nonce is written only after the signature (a locked Keychain changes nothing); a deletion and its nonce removal share one lock; folders are synced; credentials are read once the port is bound.
- **HTTP CONNECT.** `serve-endpoint` serves `http-connect` endpoints with Basic proxy authentication. A strict head reader (net/http's ignored `Transfer-Encoding` on HTTP/1.0 and accepted a field name followed by a space) accepts only `CONNECT host:port` within 16 KiB, and refuses a path with a port, a bracketed IPv4 address, zero or two `Host` fields, and control characters; a malformed request gets 400 before credentials are checked. Then it is the SOCKS5 path (same port refusals, resolver, per-CONNECT authorization, relay).
- **DNS cache.** Per route, DoH answers are kept for their TTL from the answer (at most 5 minutes, 1024 names). Concurrent lookups of a name share one query and stream slot; a kept name opens no stream. Only public IPv4 answers are kept, failures never; an answer is dropped when the helper itself refused its address (`labruntime.ErrHelperRefusedStream`).
- **Recovery fix:** a recovery accepted a route whose stored port or protocol had changed though the listener keeps its port; it now stops, and a change found after the new hold is prepared leaves that hold for `release-egress`.
- Left as they are:
  - a late failed dial can drop a newer answer with the same address (one extra query);
  - after the 3 s exit wait a domain CONNECT can still meet `LAB_BUSY` when 31 other streams run;
  - helperctl answers an unreachable helper with the same `RUNTIME_UNAVAILABLE` frame as the helper's own refusal, so such an outage drops cached answers (one query per name); telling them apart needs a helperctl frame change, waiting for a runtime update.
- Tests: credentials, 38 HTTP CONNECT refusal cases, a real curl test (skipped without curl), recovery checks, the cache; 25 mutations caught; Windows only (`-race` waited for WSL after the soak).
- Evidence: unit and fake-runtime tests, and curl against the front end alone; no browser has used an `http-connect` endpoint and no real runtime has served one. Not covered: the `socks.go` predicate joining the refusal marker with `RUNTIME_UNAVAILABLE`; folder syncs (no-ops on Windows); the credentials lock on Linux and macOS (compiled only).

### Tunnel registry foundation (Step 39.1, 2026-11-29)

First step towards several tunnels per runtime (external review of 2026-11-29). Only the agent's managed tunnel backend changed; the helper lifecycle keeps one tunnel slot, so nothing reachable over IPC behaves differently. Details: "Tunnel registry" in `docs/PRIVILEGED-HELPER.md`.
- **Registry.** `ManagedTunnelBackend` tracks tunnels by lab namespace (at most one each); every operation looks its tunnel up by namespace.
- **Marks and tables.** A tunnel records its fwmark and underlay table before the first kernel change and keeps them until its link and table are confirmed gone. A connect redraws the link name up to 8 times until its mark is unique; the underlay install refuses a mark or table recorded for another namespace.
- **Preflight.** `ConnectStage` accepts a tracked tunnel's confirmed table in a present, owned namespace; every other table blocks. Under the lock, just before its first kernel change, the connect reads back every other tunnel's table against its recorded policy (an unconfirmed install has none and fails).
- **Changed on purpose:** `CleanupStage` returns nil for an owned namespace with nothing tracked (an unowned one is still refused); a stuck root link still blocks every new connect.
- **Unchanged:** the create-lab gate; the lifecycle's single slot, evidence, candidate, lease, monitor and proxy plane; `manager.mu` serializing every tunnel operation.
- Documented, not changed: a table deletion that commits but reports failure keeps the tunnel tracked and blocks new tunnels in every lab until a restart; a clean disconnect between the preflight's scan and its ownership check makes that preflight refuse once (not reachable through IPC).
- Review points checked: the singletons it names are real; the half-close timers end a relay after 60 s of destination silence following the client's FIN, and 30 s of client silence following the destination's FIN; the recovery window is opt-in; the latest binary had no soak run; the `unbind-profile`/`create-lab` race is real (fixed in "Profile binding lock (2026-11-29)"). CI for `1bf2b81` was not checked (`gh` not authenticated).
- Tests: `managed_tunnel_registry_test.go` runs one backend over two fake kernels that accept only the exact underlay script; 23 mutations caught; Windows only, plus Linux `go build`.
- Not run on Linux yet (the soak held WSL; Linux-only tests and `-race` waited). No two tunnels have run on a real kernel; the helper cannot create them yet.

### Profile binding lock (2026-11-29)

Fixes the `unbind-profile`/`create-lab` race; details in "Trusted runtimes and profile bindings" in `docs/PRIVILEGED-HELPER.md`.
- `binding-<profile>.lock`, next to `runtimes.json`, is held across the helper call by:
  - `create-lab`, `unbind-profile` and `verify-lab` (wait 2 s for another holder, then `LAB_BUSY`);
  - `delete-lab` (waits up to 150 s rather than refuse a cleanup);
  - an automatic recovery, for its whole attempt from before its preflight (waits up to 150 s outside its 300 s operation timeout); its `create-lab` refuses a profile found unbound with `OWNERSHIP_MISMATCH`, which stops the recovery.
- `disconnect` never waits for it.
- Documented, not changed: `untrust-runtime` takes no binding lock; a controller killed after sending `CreateLab` releases the lock while the helper may still create the lab; a data folder writable by other users lets them replace any lock file.
- Reproduced with the fake runtime before the fix. Tests: each holder refuses the others with `LAB_BUSY`; a recovery never re-binds an unbound profile; 12 mutations caught; Windows only. Lesson: a wait test can time the wrong wait and pass with the lock skipped.
- Not covered: the lock on Linux and macOS (`flock`) has only compiled; `-race` waited for WSL.

### Performance pass: the controller (2026-12-05)

- Scope: controller and app now; helper later, only where measurement shows a gain; CONNECT-path design first (`docs/CONNECT-LATENCY.md`). Windows only; no runtime, hold or reservation authority touched. Only WSL command: the read-only `egresslab-helperctl helper-interface` / `helper-info`, 112-146 ms per `wsl.exe` process.
- **CONNECT controller share:**
  - The hold lookup parsed and verified the whole journal per CONNECT (`BenchmarkReservationLookup`: 3.4 / 24 / 364 ms at 16 / 256 / 4096 holds). Reads now reuse the parse of identical bytes (same SHA-256), still locking, flushing and reading each time: 1.7 / 2.7 / 26 ms (`TestParsedJournalsFollowTheBytes`: appended hold seen, damaged or cut journal refused, caller's copy isolated).
  - `HelperInfo` with the interim helperctl ran two processes per CONNECT; now one while the same helper answers with a level, the full sequence on level 0, another helper or a refused `helper-info` (`TestHelperInfoRemembersAnInterimHelperctl`).
  - Left: about 2 ms (authority folder canonical-path and same-file checks, kept), two `wsl.exe` processes, then the helper's traffic window. Options in `docs/CONNECT-LATENCY.md`, awaiting the owner's decision. ID-validating regexes unchanged (under 2%).
- **Test time** (`go test ./...`, Windows): sum 113 to about 72 s; slowest package 32 to 22 s.
  - `control.ProfileLockWait` (2 s, for a lock Windows releases late) is exported; `TestMain` in `control`, `desktop`, `labops` and the lab CLI sets 200 ms; `TestServingAfterADeletionFindsItGone` keeps 2 s.
  - socks5 refusal tests close the client after reading the refusal (`endAfterRefusal`); `TestRefusalsSurviveALateRead` still covers the 100 ms linger.
  - Flake fixed: `TestCredentialsReadIsBounded`'s abandoned key read could write into the temp folder during removal; the stand-in key store now errors once released.
- **Review** (independent agent; agy pending its quota): no high or medium finding; fixed a dropped `io.ReadAll` error (now `bytes.Buffer.ReadFrom`), the remembered path's refused `helper-info`, a duplicated read (`readSharedJournal`). **Left:** `ProfileLockWait` stays an exported variable of an internal package; the cache keeps one entry per journal and never drops it.
- **Checks:** `gofmt`; `go vet` (Windows, `GOOS=linux`, `GOOS=darwin`); `go test ./...`, repeated runs (up to 30x for the flaky test); WSL `go test -race` of `control`, `desktop`, `labops`, `labruntime`, `socks5`, lab CLI. Coverage 85.1%.

### Performance pass: the app (2026-12-05)

- Method: production builds in Edge via Playwright, frozen fixture (32 series, 1000 events), stubbed IPC at 25 ms per request; costs from the dev build's profiler. Only `apps/desktop` and a CI step changed.
- **Fixed (script ms per minute):**
  - A new Intl formatter per call (82 µs). `src/lib/i18n/format.ts` caches per locale, options and system time zone (2.2 µs), same text incl. "Invalid Date"; a zone change is picked up within 1 s. Activity 2269 to 102, Overview 668 to 154.
  - Live series and history are `$state.raw` (only replaced whole): Traffic Live 1669 to 410, Hour 160 to 34, Day 205 to 43.
  - A poll shown again after hiding runs an overdue read at once (it waited up to 15 s, 60 s for a day's history).
  - Overview/Traffic navigation no longer re-reads the 350 KB live seed.
  - Recovery policies polled only by Profiles (-4 requests per minute elsewhere).
- **Measured and left:** decoding (under 2 ms), identical replies, the read on entering a screen, the shell's 6 reads per 15 s (needs a controller change), the clock tick while hidden.
- **Suggested outside the app, not done:** one shell snapshot or change token in the controller; a smaller live seed; Rust supervisor requests not serialized on one session lock (a slow `/runtime-targets`, up to 8 s, holds every poll); pushed events and counters.
- **Tests:** `npm test` (vitest, 254 cases, in CI): every route's reply decoded, 48 malformed replies refused at the exact path, `request()` error mapping, range rates and bytes, freshness, events, topology, cached formatters vs the calls they replace (en, vi), polls and live counters on fake timers.
- **Checks:** `npm run check` (0 errors, 717 keys), build, Prettier, `yarn install --frozen-lockfile`; Edge scripts for every screen (stale, empty, failing reads, controller restart; at most one read in flight); after review fixes 26 of 26 cases, Traffic Live 366, Activity 88, Overview 155 ms per minute.
- **Review** (independent agent; agy pending): fixed stale time zone, invalid-date throw, a self-derived test baseline, untested live-counter lifecycle. Accepted: after Traffic on Hour/Day, Overview's live chart shows 5 s samples until they leave its 180 s window; a gap left while hidden is not refilled; Profiles shows `—` in its recovery column for the first read.
- **Not checked:** slow replies (8 s `/runtime-targets`, 15 s timeout) in the harness.
- WebView2 does not report a minimised Tauri window as `document.hidden`, so polls continue there (next section).

### The app in real use on Windows (2026-12-05)

- Setup: the Tauri app from this tree (`yarn tauri:dev`) driven through UI Automation as an end user exercising every control, against helper aab5c96d (interface 1) in Ubuntu-22.04, the real reservation authority and both real profiles.
- **Worked:** connect/disconnect of both profiles at once on two exit IPs; endpoint start, stop, check, rotate, create, delete (SOCKS5 and HTTP CONNECT); profile create, rename, delete; recovery settings; traffic through both endpoints (small requests, parallel 20-30 MB downloads); wrong and missing passwords refused (SOCKS5 refusal, HTTP 407); every screen and filter, Diagnostics copy (valid JSON, no secret), en/vi, light/dark. Teardown clean (no lab namespace or EgressLab table; helper still running).
- **Found:**
  - Connect gave up at "Create the lab" on `LAB_BUSY` (another profile's monitor check must run first) after a clock step failed that check; it passed 4 s later. Recovery retries `LAB_BUSY` for up to 45 s; the desktop connect does not.
  - During traffic the routes read answered `LAB_BUSY` twice, and Activity logged "Route state unknown" as a warning each time.
  - Polls go on while the window is minimised (WebView2).
  - The endpoints and operations tables are wider than the default window: an endpoint's Start, Stop and Delete are out of view until scrolled, worse in Vietnamese.
  - The main area keeps its scroll position across navigation.
  - Import config is offered against an interface 1 helper and fails only after a file is picked; with no config staged, connect's message names the CLI `vault-stage`.
  - A duplicate name or port gets the generic conflict message; the form does not check the ports it knows.
  - Smaller: the credentials dialog's buttons are all named "Copy"; an out-of-range recovery value disables Save without saying why; a failed connect shows Disconnected briefly before the attention state; "Route disconnected" is logged for each profile at controller start; "1 paths"; Activity's search does not match the profile names its rows show; deleting an endpoint is not an operation or an event; on Hour and Day the tiles' sparklines draw the range next to a "Now" value; "Open incidents" opens Activity unfiltered.
- **Environment:** `systemd-timesyncd` steps the WSL clock by about 1.5 s every 33 s; each step fails the monitor's check across it (health is kept, 34-36 s left) and can fail a connect's egress check.
- **Fixed afterwards (uncommitted):**
  - Connect's create and tunnel steps and disconnect's delete retry `LAB_BUSY` for up to 45 s, as recovery does (a foreign monitor check can run 30 s). Each is an exclusive helper operation behind the foreign-monitor check. Disconnect checks for a new hold before each retried delete. A full tunnel slot never clears, so it is refused after 45 s, not at once. Re-run in the app: a JP connect started just after a clock step failed CA's monitor check got `LAB_BUSY` at create, then succeeded 5 s later.
  - The runtime observation carries `config_import` (helper interface ≥ 2); Import config is disabled with a hint on an older helper. The `STAGE_NOT_FOUND` text points to Import config.
  - The profile and endpoint forms flag a name (trimmed, case ignored) or port another one uses.
  - Endpoint and operation tables keep the actions column in view and wrap long cells; the main area scrolls to the top on navigation; Copy buttons name what they copy; the recovery field says its range; Activity search matches the names shown; Hour/Day sparklines follow the live counters; "Paths: N".
  - Startup shows a loading state, not "routes could not be read", until the first read or 30 s; a shared `Loading` component replaces the screens' skeleton blocks. After an operation a profile shows "Reading the route…" until the routes are read again, not its old state.
  - A profile first seen disconnected logs no route event; the incidents tile scrolls to the Needs attention list.
- **Left open:**
  - Polls while minimised need a Tauri-side visibility signal (done the same day: "Desktop performance on Windows").
  - Deleting an endpoint is still neither an operation nor an event (an event since the same day).
- **Second pass the same day (both real profiles):**
  - Worked: Unbind, then a connect that binds again; New events while paused and Show them; IP, Tunnels, Topology and Traffic with two routes; a 900 px window (endpoint actions stay in view); keyboard (focus ring, Tab kept inside a dialog, Escape closes it and gives focus back, Enter opens); closing the app with both routes up and opening it again (routes read ready on their labs, the served endpoint reads faulted, Start serves it again). Teardown clean.
  - Fixed: a short last row of Overview tiles left a grey block; Tunnels listed the profiles in ID order, not the profiles' order.
  - Seen again: the routes read's `LAB_BUSY` during a 90 MB download: the helper's `LeaseInfo` waits 3 s for the profile's guard, and a traffic window holds it longer (about 10 s by the code's bounds, not measured).
- **Fixed after the second pass (uncommitted):**
  - The routes read retries `LeaseInfo` on `LAB_BUSY` for up to 10 s per route, so the installed helper's 3 s tries span a window; no try starts in the read's last 20 s (`leaseReadTail`), so two busy routes stay inside its 45 s. On exhaustion the route still reads `unknown`. Re-run: 5 minutes of traffic through `xxx` on CA (8 downloads of 40 MB, 80 small requests), no route event; the helper does not log lease reads, so the retries were not counted.
  - Helper change (`LeaseInfo` waits up to 12 s, its answer no longer cut at the 5 s request deadline): committed in `215885a`, then taken out of the tree by decision; kept as `docs/patches/helper-leaseinfo-wait.patch` for step 5, never installed.
  - Every sidebar click reloaded the whole app (a black frame, then "Connecting to the controller…"): the scroll-to-top `afterNavigate` read `from.url.pathname` on the first navigation, whose `from.url` is null, and the throw left SvelteKit's router unstarted. Navigation now stays in the page; module state such as Activity's pause survives it.
  - Activity's pause is kept when the screen is left, until Resume.
  - The main area keeps its scrollbar gutter, so short and long pages have the same width; Operations keeps its column widths across its filters.
  - Byte sizes use decimal units (1000 per step: kB, MB, GB), the Traffic chart's ticks too.
- **Batch 4 test closure (uncommitted):** `listen_endpoint_test.go`, `recovery_runtime_test.go`, `listen_hostname_test.go` and `TestConnectionCheckThroughTheServedListener` (listed in `docs/NEXT_MILESTONES.md`). The helper's `LeaseInfo` change from `215885a` is out of the tree (`docs/patches/helper-leaseinfo-wait.patch`). Second review (seam and hostname tests): no production defect; the test gaps it found are closed and mutation-checked (`docs/NEXT_MILESTONES.md`).
  - Checks (2026-12-05, `215885a` plus the tree): Windows, both modules' tests and vet for 3 OSes; frontend 276 tests, svelte-check (727 keys), prettier, build.
  - WSL `-race`, run once: controller 1099 pass, 1 fail, 0 skip; network-agent 1887 pass, 0 fail, 1 skip (the real-kernel test). The fail was the clock refusal in a lab CLI test, which has no skip; rerun 20x and the package once, all pass. The changed `desktop` tests 10x: 370 pass, no skip.
  - WSL steps its wall clock by about 1.7 s every 30 to 60 s (measured), and the reservation workflow refuses a step over 1 s. One WSL run failed in a way consistent with that (its log was filtered; another run's log shows a 2 s wall-clock jump inside a 0.24 s test). A test whose reservation then fails skips (`skipIfClockStepped`); on Windows they always run.

### Desktop performance on Windows (2026-12-05)

- Build: `a5de139` plus the tree; sidecar sha256 `83c58ddc`, no acceptance hook; helper `aab5c96d`. Driven through the app's IPC over CDP.
- Shell reads, 20 rounds each (IPC round trip, median): runtime-config 5.3 ms, runtime-status 3.9 ms, profiles 4.2 ms, routes 4.2 ms, endpoint-status 4.8 ms, operations 9.5 ms (p90 13.4 ms, 22 kB); all six together 11.0 ms.
- Shell snapshot (sidecar `91843398`), while the window was shown, before its user minimised it: `/shell-snapshot` every 15 s and none of the six reads. 20 interleaved rounds: the snapshot 15.5 ms median (p90 23.0 ms, 24 kB, every part 200), the six together 25.9 ms (p90 42.4 ms); the app was in use meanwhile, so both are above the idle figures. Then minimised by its user: 20 s without a request. Not checked on screen: a store updating from the snapshot (the check ran after the minimise); the fallbacks are unit-tested only. A test endpoint was created and deleted twice on the CA profile, never started; `state.json` byte-identical after.
- Minimised window, before the change: `document.hidden` false; Tauri's `isMinimized` true, and a 0×0 resize sent. The six shell reads went on every 15 s.
- After (`state/visibility.ts`), 22 s minimised on Overview, run on the first build and again after the review fixes: no controller request (shown: `/metrics` every 2 s, dashboard and topology every 5 s, the shell every 15 s). On restore, `/health`, dashboard, topology and the six shell reads ran together within 1 ms of the app's `isMinimized` read (that read came about 0.7 s after the restore was requested, the same lag as on minimise, so mostly the PowerShell call). After the fixes the live counters read `/metrics/history?range=live` once on their next tick; no endpoint was served, so no chart was checked.
- Endpoint delete: a never-started endpoint created on the CA profile, then deleted: 204, then 404 `NOT_FOUND`; one `endpoint.deleted` event (info, endpoint and profile IDs). `state.json` byte-identical to before.

### Kernel checks for multi-hop (2026-12-06)

- For `docs/ROUTE-TOPOLOGY.md`, as root in `egresslab-kernel` (no helper there), while the Ubuntu-22.04 helper ran with no tunnel. Only the namespaces `mhk-h` and `mhk-l` and links inside them, throwaway keys never printed; the shared root namespace had no nft table, no `egwg*` or test link and no test socket before or after.
- A WireGuard link created in `mhk-h`, moved to `mhk-l` and brought up there: its two UDP sockets (IPv4, IPv6) listed by `ss -uan` in `mhk-h` only.
- `ip -n mhk-h link add mhkB netns mhk-l type wireguard`: the link in `mhk-l`, its sockets in `mhk-h`.
- With a peer at `192.0.2.1:51820` and fwmark `0x5199`, the handshake left through `mhk-h`'s output hook carrying the mark (an nft counter on mark, address and port).
- Deleting `mhk-h` first left the link in `mhk-l` with no socket.

### Isolated two-hop backend run on WSL 6.6 (2026-12-06)

- Kernel `6.6.87.2-microsoft-standard-WSL2` in `egresslab-kernel`. The test binary ran as root under
  `unshare --mount --net --pid --fork --mount-proc --propagation private`, with private tmpfs mounts
  for `/run` and `/tmp` and a dummy uplink. The existing helper on `Ubuntu-22.04` kept running.
- `TestManagedRouteRealKernel` configured and verified both hops with the real kernel. It checked the
  nftables readbacks and the route traffic window, found the exit's test UDP listen port in the hop
  namespace only, and finished with a clean recovery inventory. Both local WireGuard peers completed
  a handshake and the hop's output permit counted exit packets. The peer configs and the traffic
  window's pin were synthetic. Public egress and lease behavior remain open.
- The first run failed at a derived exit MTU of 1200. Linux removes the link's IPv6 configuration
  below 1280, including its per-link sysctl. The route verifier now checks the actual MTU and an
  IPv6 interface inventory for this case. It still requires `default.disable_ipv6` and
  `lo.disable_ipv6` and refuses IPv6 configuration on `wg0`. See [Linux 6.6 address configuration](https://github.com/torvalds/linux/blob/v6.6/net/ipv6/addrconf.c).
- `TestNetNSRetirementRealKernel` checked the recorded identity, repeated nsid assignment, and
  unlinking while an open file descriptor still held the namespace. The marker stayed until the
  descriptor closed and the kernel lookup could establish retirement. The two independent tunnels
  and their concurrent traffic windows and cleanup passed `TestManagedTunnelRegistryRealKernel`.
- Across three isolated runs before adding the local peers, configured-route verification took
  88 to 137 ms. Opening and closing its traffic window took 342 to 455 ms, including both
  verification passes. The first run with both local handshakes took 118 ms and 505 ms respectively.
- Route cleanup and concurrent verification with a fake kernel passed 20 repeats under `-race`,
  including interleavings with a single-hop tunnel.
- WSL 5.15, a complete two-hop recovery and performance under load still need real runs.

### Multi-hop on macOS and Lima (2026-12-07)

- On macOS 15.3.2 arm64, both Go modules passed vet, tests, race tests and build. Node 22.14 required
  `--experimental-strip-types` to load the TypeScript dictionaries in the i18n check. The frontend
  passed Prettier, `svelte-check`, 350 tests and the production build. Rustfmt, Clippy, 26 Rust tests
  and the native Tauri build passed. The running app started its private controller with a scratch
  data directory and the controller exited when the app stopped. A Chromium run with mocked native
  IPC verified profile creation through a failed list refresh, the same Stage ID on retry and
  explicit re-import after the controller refused a replaced stage.
- Both Go modules also passed vet, race tests and build as an unprivileged user on Lima arm64.
  The real-kernel test binary ran on Lima `6.8.0-151-generic` with isolated network and mount
  namespaces, private `/run` and `/tmp`, and a dummy uplink. The real-kernel route, single-hop
  registry, namespace retirement and ownership lock tests passed five repeats with an isolated PID
  namespace and one repeat with the VM's full process inventory. The test verified both local peer
  handshakes, the hop packet counter and a clean final inventory.
- The mixed run used 50 concurrent window pairs per repeat, with one single-hop and one double-hop
  route. Window time includes both configuration readbacks and the firewall open and close. The
  workers used synthetic pins and sent no application traffic.

  | Topology | p50 | p95 | p99 |
  |---|---:|---:|---:|
  | Single hop | 92–96 ms | 108–124 ms | 124–185 ms |
  | Double hop | 107–114 ms | 122–140 ms | 150–206 ms |

- Double-hop cleanup queued behind the single-hop window took 146–154 ms. New guards were refused
  while the cleanup waited, and the single-hop route still verified afterward. A local rebuild
  established a new generation and both handshakes in 158–167 ms.
- The test read the WireGuard listen ports and checked socket placement. In normal route cleanup,
  both UDP sockets disappeared while a descriptor kept the hop namespace alive. The route remained
  tracked until the descriptor closed and the kernel confirmed namespace retirement. Production
  evidence for unexpected resource disappearance, public egress through two VPN providers, the
  controller's reservation and recovery flow, and WSL 5.15 remain open.

### D2.1 WireGuard socket placement test

Run in a disposable Linux environment with `iproute2`, `nftables` and `wireguard-tools`. Use a clean
Lima VM or an isolated WSL mount and network namespace for the privileged test. The kernel test uses
local WireGuard peers and a private or disposable underlay.

```bash
cd services/network-agent
gofmt -w internal/agent/managed_route_socket_evidence_linux*.go
go vet ./...
go test -count=1 ./...
go test -race -count=1 ./...
go test ./internal/agent -run 'Test(ParseWireGuardListenPort|CountUDPPortRows|RouteSocketPlacement)$' -count=20
go test -race -c -o /tmp/egresslab-agent.test ./internal/agent
sudo env EGRESSLAB_TEST_REAL_KERNEL=1 /tmp/egresslab-agent.test -test.v -test.count=1 \
  -test.run '^(TestManagedRouteRealKernel|TestManagedTunnelRegistryRealKernel|TestNetNSRollbackAfterAttachRealKernel|TestNetNSRetirementRealKernel)$'
```

The capture subtest runs after both peers handshake and before traffic windows open. It checks the
generation, the namespace identities and the two kernel-assigned ports. It also checks that a
mismatched generation or namespace token returns no observation. The mixed-route test exercises
single-hop windows and double-hop cleanup. The retirement test keeps a hop namespace descriptor
open while the two UDP sockets disappear, then confirms retirement after the descriptor closes.

**WSL2 result (2026-12-07).** All four opt-in kernel tests passed under the race detector on
`6.6.87.2-microsoft-standard-WSL2`. The repeat captured entry port 46875 in the root namespace and
exit port 47670 in the hop namespace. The namespace inventory was empty after both runs. The
[D2.1 scope](ROUTE-TOPOLOGY.md#d21-wireguard-socket-placement-evidence) is limited to observation.

**Lima result (2026-12-07).** All four opt-in kernel tests passed under the race detector in a
disposable Ubuntu 24.04 Lima guest with kernel `6.8.0-147-generic`. Lima 2.3.0 used QEMU/KVM inside
the dedicated WSL test distro. The capture observed entry port 53656 in the root namespace and
exit port 46430 in the hop namespace. The namespace inventory was empty after the run. The initial
two-vCPU run passed capture and retirement but exceeded the existing mixed-traffic window budget.
The four-vCPU rerun passed the full suite with the same test binary and budgets. [Lima release](https://github.com/lima-vm/lima/releases/tag/v2.3.0)

The full network-agent `go vet`, regular and race suites passed on WSL2, along with 20 runs of the
focused tests. An earlier full race run hit `WALL_CLOCK_STEPPED` in `TestManagedStickyIPLifecycle`.
The full rerun passed. Logs are in the local `egresslab-d2-1` temporary directory.

#### D2.1 acceptance checklist

**Result — 10/10 for the socket observation scope.**

- [x] Capture accepts valid nonzero listen ports.
- [x] Evidence carries the tracked route generation and rejects a mismatched hop generation.
- [x] Root, hop and lab identities are recorded and a mismatched token is refused.
- [x] The entry UDP socket is observed in the root namespace only.
- [x] The exit UDP socket is observed in the hop namespace only.
- [x] Inventory errors, diagnostics and malformed rows are refused.
- [x] Equal listen ports are refused.
- [x] Existing quarantine and retirement checks pass.
- [x] The single-hop kernel regression passes.
- [x] Both Lima and WSL kernel runs pass.

### D2.2 Persistent socket observation test

Run the regular checks from `services/network-agent`. Use the disposable WSL or Lima environment
and the same opt-in kernel test command as in [D2.1](#d21-wireguard-socket-placement-test).

```bash
cd services/network-agent
gofmt -w internal/agent/managed_route_socket_record*.go
gofmt -w internal/agent/netns_markers.go internal/agent/managed_route_real_linux_test.go
go vet ./...
go test -count=1 ./...
go test -race -count=1 ./...
go test ./internal/agent -run '^TestRouteSocket(Record|Marker)' -count=20 -v
```

The kernel subtest persists the observation after the D2.1 capture. A fresh marker reader opens the
lab file and checks the generation, current boot ID, namespace identities and original ownership
metadata. The hop marker stays at v2. The regular tests exercise all three marker versions,
duplicate keys, readback through a separate reader configured with a different owner identity,
changes within one generation, and updates for a new generation. The opt-in kernel test exercises
the write path. [D2.2 design](ROUTE-TOPOLOGY.md#d22-persistent-socket-observation).

**Kernel results (2026-12-07).** All four opt-in tests passed with race instrumentation on isolated
WSL2 `6.6.87.2-microsoft-standard-WSL2` and the disposable Ubuntu 24.04 Lima guest
`6.8.0-147-generic`. Both runs reloaded the saved v3 observation and kept the original lab ownership
and v2 hop marker. The mixed-route single-hop and retirement tests passed, and both namespace
inventories were empty after cleanup.

The full network-agent `go vet`, regular and race suites passed on WSL2. The focused record and
marker suite passed 20 runs on WSL2 and passed on native Windows. The Lima guest was stopped after
verification. Logs are in the local `egresslab-d2-2` temporary directory.

#### D2.2 acceptance checklist

**Result — 11/11 for the test-only persistence scope.**

- [x] Read v1 markers.
- [x] Read v2 markers, including those awaiting an identity.
- [x] Save and read back a v3 lab marker.
- [x] Refuse duplicate JSON keys, including nested and case-insensitive duplicates.
- [x] Refuse an invalid generation.
- [x] Refuse a mismatched namespace identity.
- [x] Preserve lab ownership metadata and the hop's marker.
- [x] Refuse changes to an observation within one generation.
- [x] Read back the saved observation on a real kernel.
- [x] Preserve the existing retirement and reservation authorization paths.
- [x] Pass the single-hop kernel regression.

### D2.3 Socket cookie retirement observation test

Run the regular checks from `services/network-agent`. Use the disposable WSL and Lima environments
and the same opt-in kernel command as in [D2.1](#d21-wireguard-socket-placement-test).

```bash
cd services/network-agent
gofmt -w internal/agent/managed_route_socket_cookie_linux_test.go internal/agent/managed_route_real_linux_test.go
go vet ./...
go test -count=1 ./...
go test -race -count=1 ./...
go test ./internal/agent -run '^Test(UDPCookieInventory|CookiesAtPort|ObservedSocketRetirement)$' -count=20 -v
```

The retirement test obtains `ss -H -O -u -a -n -e` inventories through the pinned namespace
descriptors. It captures the entry and exit cookie sets before cleanup, then checks that neither
set appears anywhere in the root, hop or lab UDP lists while the descriptors are still held.
The unrelated local WireGuard peer keeps its original cookies at port 51820. The port-based
assertions and the final namespace retirement check still run. Unit tests exercise simulated port
reuse and a surviving cookie whose reported port changed. [D2.3 design](ROUTE-TOPOLOGY.md#d23-socket-identity-and-retirement-observation).

On 2026-12-07, all four opt-in kernel tests passed with the race detector on both isolated systems.

| Environment | Kernel | `ss` version | Entry / exit / control cookies before cleanup | After cleanup |
| --- | --- | --- | --- | --- |
| WSL 2 disposable distro | `6.6.87.2-microsoft-standard-WSL2` | iproute2 5.15.0 | 2 / 2 / 2 | Original route cookies absent, both control cookies present |
| Lima QEMU/KVM Ubuntu guest | `6.8.0-147-generic` | iproute2 6.1.0 | 2 / 2 / 2 | Original route cookies absent, both control cookies present |

Both runs finished with an empty list of named test namespaces. A separate loopback UDP check in an
isolated namespace on each system compared `ss` with `SO_COOKIE` before and after binding a new
socket to the same port. `ss` agreed with `SO_COOKIE` for each socket, and the two cookies differed.

`go vet`, the full regular suite and all 20 repetitions of the focused cookie tests passed on Linux.
The full race suite passed on retry after `TestManagedMultiProbeWithOverlay` reported
`WALL_CLOCK_STEPPED` in the first run.

#### D2.3 acceptance

- [x] Both kernels returned valid socket cookies.
- [x] Entry and exit had distinct cookie sets.
- [x] Inventory errors and incomplete rows were rejected in tests.
- [x] Duplicate and invalid cookies were rejected in tests.
- [x] A unit test detected an original cookie at a different port.
- [x] The unrelated control peer retained its original cookies.
- [x] The root, hop and lab namespace descriptors stayed open during the absence checks.
- [x] The changes were confined to tests and documentation, preserving production cleanup.
- [x] Reservation authorization continues to use the existing retirement checks.
- [x] The real-kernel suite passed on WSL and Lima.

### D2.4 Unexpected route resource loss

Run the route quarantine and reservation regressions from `services/network-agent`.

```bash
cd services/network-agent
gofmt -w internal/agent/managed_route_quarantine_test.go internal/agent/managed_route_socket_cookie_linux_test.go
go vet ./...
go test -count=1 ./...
go test -race -count=1 ./...
go test ./internal/agent -run '^TestRoute(UnexpectedLinkDisappearance|ObservationDoesNotAuthorizeRetirement|ReplacementNamespaceStaysUntouched)$' -count=50 -v
go test ./internal/helperipc -run '^Test(RevokeLeaseCleanupFailure|ContradictionSurvivesCleanupRetry|RevocationUncertainKeepsRecoveryPath|RecoveredGenerationIPC)$' -count=20 -v
```

The route fixture removes entry, exit or both links outside helper cleanup. Across three attempts,
both hops stay faulted, the route and generation stay tracked, both marks stay allocated, and the
guards still needed for unproven retirement keep their original rules. A traffic window opens before
the injected failure. Subsequent attempts run no callback and open no window. A separate case
replaces the lab or hop namespace and verifies that cleanup never inspects links in the replacement,
even after the original namespace dies. The marker test confirms that a matching v3 socket
observation leaves the drop guard and quarantine intact. A simulated helper restart with the old
marker still requires recovery and refuses traffic for the old generation.

Use the same disposable WSL and Lima setup as in [D2.1](#d21-wireguard-socket-placement-test). To
run the opt-in port reuse test by itself, use the following in the isolated guest with loopback up.

```bash
go test -race -c -o /tmp/egresslab-agent-d24.test ./internal/agent
sudo env EGRESSLAB_TEST_REAL_KERNEL=1 /tmp/egresslab-agent-d24.test \
  -test.run '^TestUDPCookiePortReuseRealKernel$' -test.v
```

The test closes a loopback UDP socket, binds another socket to the same port and requires the old
cookie to be absent from the full UDP inventory. The quarantine cases exercise the existing route
fixture, and the reservation cases exercise the existing helper IPC tests. [D2.4 design](ROUTE-TOPOLOGY.md#d24-quarantine-after-unexpected-resource-loss).

On 2026-12-07, all three focused route tests passed 50 repetitions each, and all four reservation
regressions passed 20 repetitions each. The opt-in port reuse test passed with the race detector on
WSL 2 (`6.6.87.2-microsoft-standard-WSL2`, iproute2 5.15.0) and Lima QEMU/KVM (`6.8.0-147-generic`,
iproute2 6.1.0). Both kernels reported a different cookie for the replacement socket on the same
port. The four existing opt-in kernel tests also passed on both systems, and both runs left the
list of named test namespaces empty. `go vet`, the full regular suite and the full race suite
passed on Linux.

#### D2.4 acceptance

- [x] Entry link disappearance quarantines the route.
- [x] Exit link disappearance quarantines the route.
- [x] The route stays tracked when both links disappear.
- [x] Cleanup retries preserve the quarantined generation.
- [x] Marks stay allocated while the generation is quarantined.
- [x] Firewall guards keep their rules where retirement remains unproven.
- [x] The quarantined generation cannot open another traffic window.
- [x] The v3 marker grants no retirement authority.
- [x] The port reuse test passed on WSL and Lima kernels.
- [x] Reservation regressions passed.
- [x] The full Go race suite passed.

### F02.7 Entry probe window kernel test

Run the focused and full suites from `services/network-agent`.

```bash
go vet ./...
go test -count=1 ./...
go test -race -count=1 ./...
go test ./internal/agent -run '^TestHopProbe(Window|Policy)' -count=50 -v
```

Use the disposable [D2.1 kernel setup](#d21-wireguard-socket-placement-test) on WSL and Lima. The
test verifies a two-hop route with local WireGuard peers, runs the entry window around a synthetic
callback, and verifies the route again. It compares the exit permit handles, session baseline and
generation before and after. The callback makes no public HTTPS request and launches no worker.

```bash
go test -race -c -o /tmp/egresslab-agent-f027.test ./internal/agent
sudo env EGRESSLAB_TEST_REAL_KERNEL=1 /tmp/egresslab-agent-f027.test \
  -test.run '^TestManagedRouteRealKernel$' -test.v
```

The focused tests inject transaction errors, rule changes, namespace replacement, a process left
running, expiration and cancellation on either side of the callback. [Lifecycle contract](ROUTE-TOPOLOGY.md#f027-entry-probe-window-lifecycle).

On 2026-12-07, Linux vet, both full Go suites and 50 repetitions of each of the nine focused tests
passed. Vet also passed for the Windows amd64 agent package. The full `TestManagedRouteRealKernel`
passed under the race detector on both disposable systems. Both left the named namespace inventory
empty.

| Environment | Kernel | nftables | Entry window from verification through confirmed cleanup |
| --- | --- | --- | --- |
| WSL 2 disposable distro | `6.6.87.2-microsoft-standard-WSL2` | 1.0.2 | 354 ms |
| Lima QEMU/KVM Ubuntu guest | `6.8.0-147-generic` | 1.0.9 | 266 ms |

The first Lima run passed the entry window subtest. Its separate mixed-traffic subtest failed
when the MTU read command was killed. The full test passed on retry with the same binary and
timeouts after the WSL kernel run finished.

#### F02.7 acceptance

- [x] Opening requires a verified closed hop policy.
- [x] The namespace identity is checked before mutation and around readback.
- [x] The temporary window has a kernel element timeout.
- [x] The callback runs only after a successful active readback.
- [x] The exit permit policy and handles survive the window.
- [x] Cleanup uses an independent context.
- [x] Readback handles command errors before and after a transaction takes effect.
- [x] Unconfirmed cleanup marks the hop drifted and fails the observation.
- [x] The lifecycle refuses a process left in the hop namespace.
- [x] The session baseline and applied rule records are preserved.
- [x] The WSL real-kernel test passed.
- [x] The Lima real-kernel test passed.
- [x] The full Go race suite passed.

### F02.8 to F02.10 Restricted entry worker and combined evidence

Run the focused and full checks from `services/network-agent`.

```bash
go vet ./...
go test -count=1 ./...
go test -race -count=1 ./...
go test ./internal/agent -run '^TestCombinedRouteProbe$' -count=50 -v
```

The combined fixture checks egress agreement, hop ordering, the shared clock and deadline, and the
lab guard across the handoff and through final validation. Disagreement, cancellation, cleanup
uncertainty, a lingering process and a stale generation all return empty evidence without an exit
pin. Confirmed cleanup closes the windows. If the close cannot be confirmed, the test checks that
the timed window is quarantined and the attempt fails.

For kernel acceptance, use the disposable [D2.1 setup](#d21-wireguard-socket-placement-test) with
private mount and network namespaces. Build the test binary and the existing worker from the same
checkout. Inside the disposable mount namespace, mount a private tmpfs on `/usr/local/bin` and
place the root-owned worker executable there.

```bash
go build -o /tmp/egresslab-probe ./cmd/egresslab-probe
go test -race -c -o /tmp/egresslab-agent-f028.test ./internal/agent
sudo mount -t tmpfs -o mode=0755 tmpfs /usr/local/bin
sudo install -o root -g root -m 0755 /tmp/egresslab-probe /usr/local/bin/egresslab-probe
sudo env EGRESSLAB_TEST_REAL_KERNEL=1 EGRESSLAB_TEST_REAL_ENTRY_WORKER=1 \
  /tmp/egresslab-agent-f028.test -test.v \
  -test.run '^(TestManagedRouteRealKernel|TestManagedTunnelRegistryRealKernel|TestNetNSRollbackAfterAttachRealKernel|TestNetNSRetirementRealKernel|TestUDPCookiePortReuseRealKernel)$'
```

The real worker connects to TCP 443 through the entry WireGuard peer. The destination is assigned to
loopback in the isolated runtime. The test confirms the worker's executable, namespace, non-root
UID and GID, empty supplementary groups, zero capabilities and `no_new_privs`. It cancels the worker
while the local connection remains open, confirms that the process and namespace descriptor are gone,
then verifies the route and closed firewall again. No public HTTPS response is produced. [Combined evidence design](ROUTE-TOPOLOGY.md#f028-to-f0210-restricted-worker-and-combined-route-evidence).

On 2026-12-07, Linux `go vet`, the full regular and race suites, and 50 repetitions of
`TestCombinedRouteProbe` passed.

| Isolated environment | Full opt-in regression under `-race` | Restricted worker |
| --- | --- | --- |
| WSL 2 `6.6.87.2-microsoft-standard-WSL2` | All five tests passed | Connected through entry and was reaped on cancellation |
| Lima QEMU/KVM `6.8.0-147-generic` | All five tests passed on retry | Connected through entry and was reaped on cancellation in both runs |

The successful runs left no named test namespaces. The first Lima run failed to read the WireGuard
public key during mixed traffic. The full suite passed with the same binary and deadlines after the
Linux Go suites finished. The rerun's 50 double-hop mixed-traffic windows had p95 of 1.78 s and p99
of 1.87 s. Track the readback failure alongside the F02.7 MTU read failure.

#### Combined evidence acceptance

- [x] The existing single-hop runner retains its lab-only policy and privilege settings.
- [x] The entry worker uses a pinned, verified namespace descriptor.
- [x] The worker runs as a non-root UID and GID with no capabilities.
- [x] One lab guard covers the whole attempt.
- [x] Entry and exit evidence belongs to one route generation.
- [x] Both hops share an 80-second verification budget.
- [x] Clock validation spans both hop observations and final validation.
- [x] Both entry sources must agree.
- [x] Entry and exit must have distinct public IPv4 addresses.
- [x] The entry IP remains unpinned.
- [x] Failed combined evidence leaves the exit IP unpinned.
- [x] Confirmed attempts close all probe windows. Unconfirmed cleanup rejects evidence and faults the route.
- [x] Worker cancellation reaps the process and releases the namespace descriptor.
- [x] Both full Go suites passed.
- [x] The real worker and full opt-in kernel regression passed on WSL and Lima.

### F05 Double-hop exit monitor kernel test

Build the agent test binary and probe worker for the same checkout. Run the [F02.8 disposable
kernel procedure](#f028-to-f0210-restricted-entry-worker-and-combined-evidence), including its
private mount and network namespaces. The `route exit monitor overlay` subtest of
`TestManagedRouteRealKernel` uses the connected local WireGuard peers and a pinned fixture exit
address. It checks the live nftables overlay and probe window for each source, the hop policy
while the window is open, and the closed route policy after both windows.

| Isolated environment | Opt-in kernel tests under `-race` | Exit monitor and overlay cycle |
| --- | --- | ---: |
| WSL 2 `6.6.87.2-microsoft-standard-WSL2` | All five passed | 596 ms |
| Lima QEMU/KVM `6.8.0-147-generic` | All five passed | 635 ms |

The cycle times measure real kernel checks and firewall transactions with synthetic source
responses. Both runs left the named namespace inventory empty. Public HTTPS sample timing and
monitor benchmarks with mixed topology, live streams and CPU contention remain open.
[Monitor design](ROUTE-TOPOLOGY.md#f05-double-hop-monitoring).

Vet, the full regular and race suites, and 50 repetitions of the focused helper IPC tests
passed on WSL. The first WSL agent repetition run reported `WALL_CLOCK_STEPPED` twice in
`TestRouteProbeRefusesAHopHandshake/exit_ahead`. The Lima agent run also saw clock steps in the
synthetic route tests. Those fixtures now use one controlled clock for handshakes and observations.
All 50 focused agent repetitions then passed on WSL. The explicit clock-step test still injects
a step, and the opt-in kernel test uses the system clock.

### F06 Double-hop recovery kernel test

Run the five opt-in kernel tests with a race-instrumented agent test binary and worker built
from the same checkout. Use the [F02.8 disposable kernel procedure](#f028-to-f0210-restricted-entry-worker-and-combined-evidence)
with private mount and network namespaces. The `route recovery with a fresh lab` subtest of
`TestManagedRouteRealKernel` keeps a descriptor for the old hop open to test uncertain
retirement, closes it, then confirms retirement and removes the old lab. It verifies the
new lab and hop markers, namespace identities, and route generation. Local WireGuard peers
provide real handshakes and the test uses synthetic two-source egress responses. The old
generation is refused by the rebuilt route's probe, monitor, and traffic gates.

| Isolated environment | Opt-in kernel tests under `-race` | Recovery subtest |
| --- | --- | ---: |
| WSL 2 `6.6.87.2-microsoft-standard-WSL2` | All five passed | 8.35 s |
| Lima QEMU/KVM `6.8.0-147-generic` | All five passed | 9.64 s |

Both runs left the named namespace inventory empty. On WSL, both Go modules passed `go vet`,
the full regular suite, and the full race suite. The focused controller recovery,
reservation and release tests, the agent route and monitor tests, and the helper's
faulted-route retirement test each passed 50 repetitions. Public HTTPS recovery acceptance
remains open.
[Recovery design](ROUTE-TOPOLOGY.md#f06-double-hop-recovery).

### G1 Opt-in Double-hop helper startup

Use the [F02.8 disposable kernel procedure](#f028-to-f0210-restricted-entry-worker-and-combined-evidence).
Build `egresslab-helper`, `egresslab-helperctl`, `egresslab-probe`, and `egresslab-proxy-dial`
from the same checkout. In a private mount and network namespace, give the helper private
mounts for `/etc/egresslab`, `/var/lib/egresslab`, `/run/egresslab`, `/run/netns` and
`/usr/local/bin`. Use a test authorization key, an isolated vault, a test IPv4 pin, and
distinct unprivileged agent, probe and proxy IDs.

With the full generation-bound setup, two configured tunnel slots and the Entry worker
missing, `-experimental-route-validation` must fail before publishing the socket. Install
the worker in the private mount and start the helper first with the flag off, then with
it on. Query `egresslab-helperctl helper-interface` as the agent UID. Each startup must
commit a boot-bound epoch witness. Each shutdown must remove its socket. Run the same
five opt-in kernel regressions as F06 in the isolated environment.

The WSL run passed startup refusal with a missing Entry worker, both interface
reports, and all five race-instrumented kernel tests. Both Go modules passed
`go vet`, the regular suite and the race suite. The focused controller, startup
flag and helper IPC suites also passed 50 repetitions. The IPC suite verified
preparation, lease status, retirement and refusal of Double-hop application traffic.

The two initial Lima runs verified startup at interfaces 3 and 5 and passed the
restricted worker, monitoring overlay, and retirement subtests. The mixed-traffic
subtest failed first on a killed IPv6 read and then on a deadline during nftables
readback. A third run, after the VM had settled and with the same binaries and
timeouts, passed both startup checks and all five race-instrumented kernel tests.
Both WSL and the passing Lima run ended with an empty named namespace inventory.

The live gate requires two authorized VPN configurations. Record two-source consensus
for distinct Entry and Exit public IPv4 addresses, time through preparation, and Exit
monitor duration against its 30-second budget. Check separate Entry and Exit connectivity
failures, retention of the durable hold when cleanup is uncertain, and refusal of
application traffic.
[Provisioning contract](ROUTE-TOPOLOGY.md#g1-opt-in-double-hop-validation).

### G3 Kernel stability acceptance

Use the [F02.8 disposable kernel procedure](#f028-to-f0210-restricted-entry-worker-and-combined-evidence)
with private mount and network namespaces. Run both the idle and controlled CPU load cohorts on
Lima and WSL 6.6, plus a separate compatibility cohort on WSL 5.15. Build the race-instrumented
test binary and Entry worker once per runtime. Reuse the binaries and timeouts for all attempts.
Record kernel and Go versions, CPU count, memory, versions of `ip`, `nft`, and `wg`, the Git
revision and working tree status, and the binary SHA-256 hashes. For the loaded cohort, record
the number of CPU workers and their affinity.

After installing the worker and configuring the private test network, run the following inside
the disposable isolation. Set `BIN` to the absolute path of the race-instrumented agent test
binary. Use a fresh results directory for each cohort on a filesystem that outlives the
private mounts.

```bash
export EGRESSLAB_DISPOSABLE_TEST=1
bash scripts/soak/run-route-kernel-cohort.sh lima68-idle "$BIN" "$RESULTS"
```

The [cohort runner](../scripts/soak/run-route-kernel-cohort.sh) retains every attempted run
and stops collection if an inventory is nonempty or unreadable. Inspect unexpected namespaces
inside the disposable environment. For a loaded cohort, pass the CPU index as the fourth
argument. The results include environment snapshots, binary hashes and verification, load
affinity when applicable, per-run outputs, `acceptance.json` and `cohort.exit`.
Collector command diagnostics are saved in `collector.stderr`.

The analyzer includes failed, skipped or missing tests and race reports in the JSON.
It requires all five kernel tests and the route lifecycle subtests, including the restricted
Entry worker. It reports nearest-rank percentiles in seconds per test and subtest, based on
their passing events even if another test failed in the same run. With ten attempts, p99
describes the observed samples and does not estimate a production percentile. If a deadline
fails, preserve the original run and compare the namespace identity, link inventory, network
and WireGuard readback, nftables, Entry/Exit probe, and cleanup phases before changing any
implementation.

On a Lima VZ guest that steps the clock during `SyncTime`, apply the
[disposable guest clock setup](#lima-acceptance-clock-setup) before running the
kernel cohorts.

#### 2026-12-08 kernel baseline

| Runtime and cohort | Accepted attempts | Configured route verification, p50 / max |
| --- | ---: | ---: |
| Lima `6.8.0-147-generic`, idle | 10/10 | 42 / 53 ms |
| Lima `6.8.0-147-generic`, one CPU worker pinned to CPU 0 | 10/10 | 104 / 206 ms |
| WSL 6.6, idle | 0/10, pending | — |
| WSL 6.6, controlled CPU load | 0/10, pending | — |
| WSL 5.15 compatibility | 0/10, pending | — |

Both Lima cohorts used one race-instrumented build of `7a942cc` on a two-vCPU ARM64 guest and
had empty namespace inventories before and after every attempt. The mixed-traffic subtest
took at most 11.73 s idle and 19.23 s under load. A separate syscall-traced diagnostic reached
the parent test's 60-second deadline during the synthetic Entry `ident_me` check in recovery.
The mixed-traffic subtest alone took 44.55 s during tracing. The diagnostic failure left an
empty inventory and was kept apart from the two acceptance cohorts. In a targeted trace with
the same binary, the recovery subtest passed in 13.83 s with fresh combined evidence.

#### 2026-12-08 public HTTPS validation

In a separate Lima ARM64 guest on `6.8.0-151-generic`, the first VPN ordering failed because
the Cloudflare source did not answer. It committed no reservation. With the same two
authorized configurations in reverse order, Cloudflare and ident.me agreed on each hop,
Entry differed from Exit, and the reservation matched the Exit address. Combined admission
took 7,038 ms, including 52 ms for lease preparation. The receipt was written 52,967 ms before
the lease deadline.

The prepared route stayed healthy for 1,800.021 s, with 220 healthy status reads and 72
successful renewals. The slowest renewal took 4,957 ms. There were no faults or missed
renewals in that interval. SOCKS5 admission was refused for the Double-hop hold.

Separate link-down tests on Entry and Exit faulted the route. The lab's kernel firewall had
default-drop policies and accepted only loopback, and the reservation remained held. A pinned
namespace descriptor blocked retirement and preserved the original hold. After the descriptor
closed, the explicit same-IP rebuild returned a new generation and fresh evidence.

On helper shutdown, the original lease became inaccessible and the durable hold remained.
After the guest rebooted, the new helper refused status for the old lease. Boot-bound recovery
released the old hold, and the final checks found zero reservations, labs, or named namespaces.
All twelve live cases passed for the admitted ordering. The three WSL kernel cohorts are
still pending.

### H1 Desktop monitored Double-hop

Desktop Connect uses `connect_monitored_route` for direct Double-hop. The controller holds
the profile binding lock while it checks both current vault stages, creates the lab,
connects the same stages, and prepares a monitored reservation from one combined probe.
The operation requires helper interface 5. An interrupted operation is reconciled on
restart. Use Disconnect to clear a partial lab or retire a held generation before
starting a new operation.

A healthy, owned Double-hop lease appears as **Monitored** in Profiles and Tunnels. It
still has route state `attention` in IPC, with `monitor_only: true`. The Single-hop
`ready` state continues to control endpoint serving.

On 2026-12-08, a native macOS Tauri app built from H1 connected an initially unbound
profile with two approved VPN configurations in an isolated Lima guest. The bundled
controller completed `route_monitored`. Profiles displayed **Monitored**, and dropping
the Exit link changed the display to **Needs attention** while the hold stayed in the
journal. Desktop Disconnect confirmed retirement, released the reservation, and deleted
the lab. A separate IPC trial stopped at verification when the Entry Cloudflare source
did not answer. The Windows Tauri walkthrough and the three WSL kernel cohorts remain
pending.

### H2 Controlled Double-hop SOCKS5 traffic

Use a disposable runtime with the normal authorized generation-bound setup, at least two
tunnel slots, `-experimental-route-validation`, `-enable-proxy`, and the dedicated probe
and proxy identities. Add `-experimental-route-traffic` to provision interface 6. Confirm
the interface via `helper-info`, then create and connect the route and run
`prepare-monitored-route` as in validation. Pass the resulting reservation to the
foreground listener:

```bash
egresslab-controller-lab -approve serve-route-socks RESERVATION_ID 1080
```

The command binds loopback and prints fresh SOCKS5 credentials. Pass them to the client
through its configuration input and use SOCKS5 hostname resolution to exercise the
isolated resolver. Each stream requires a signed capability for the held generation.
The helper checks the prepared lease, current health, and release barrier before each
dial. The kernel verifies both hops and opens the 10-second application gate in the lab
namespace. Disconnect the client, stop the listener, and confirm release and lab deletion
before stopping the helper.

#### 2026-12-08 Lima application evidence

On Lima `6.8.0-151-generic`, interface 5 refused the listener for a prepared Double-hop
lease. Full provisioning advertised interface 6. The new flag by itself was refused
before the helper published a socket. Two initial interface-5 attempts failed on a
Cloudflare HTTPS source before a reservation was committed.

With interface 6, authenticated SOCKS5 HTTPS returned the reserved Exit IP and anonymous
negotiation was refused. A passive capture of the HTTPS request counted 19 TCP/443
packets in the lab, including 11 to or from the pinned DoH address, with zero TCP/443
packets in Entry or the guest's outer namespace. The first capture attempt used a process
inside Entry and triggered the namespace inventory check, which faulted the route and
retained its hold. For the successful capture, the observer opened packet sockets before
lease preparation and ran outside the managed namespaces.

A public download continued across two successful monitor renewals. Dropping Entry and
Exit in separate trials closed their application gate and refused new streams. Keeping
the old hop namespace descriptor open across the Entry fault blocked release and retained
the reservation. Closing it allowed release and deletion. Final inventory contained
zero holds and zero named namespaces.

Linux IPC regressions exercise a dial attempted during monitoring, release preemption,
24 streams per route with two slots, and concurrent Single-hop and Double-hop fixtures.
Changed Exit IP and lost helper receipt are covered by deterministic failure tests.

The isolated kernel matrix was rerun with a race-instrumented H2 binary on Lima
`6.8.0-147-generic`. The idle and CPU-loaded cohorts each passed 10/10 with all required
subtests present and empty namespace inventories. Public mixed-topology load and the
three WSL cohorts remain pending.

### H3 Desktop Double-hop endpoints

Use the H2 traffic flags on a disposable runtime, connect a direct Double-hop profile from
Desktop, and wait for **Ready**. Create loopback SOCKS5 and HTTP CONNECT endpoints on the
same profile. Leave automatic recovery off to repeat the H3 listener-only test. Use Check Connection on each
listener to compare public HTTPS egress with the shared reservation. Stop the endpoints
before Disconnect. [Readiness and traffic admission](ROUTE-TOPOLOGY.md#h3-desktop-endpoints).

On 2026-12-08, a macOS ARM64 controller used a separate test authority and an isolated Lima
`6.8.0-151-generic` guest. Interface 5 showed **Monitored** and refused Start before binding
a port. One earlier interface 5 attempt stopped at verification when the Cloudflare source
gave no answer. Interface 6 showed **Ready** and served SOCKS5 with generated credentials,
HTTP CONNECT with custom credentials, and an explicitly unauthenticated loopback SOCKS5
endpoint. All three matched the reserved Exit IP through hostname-based public HTTPS.

In H3, enabling automatic recovery blocked Start. Stopping a listener left its peers serving,
Stop All closed their ports, and credential rotation worked after Stop. Restarting the
controller retained the hold and left the listeners stopped. Separate Entry and Exit faults
ended live transfers and refused subsequent checks. In the Entry trial, the listener view
showed **Degraded** after the runtime observer's next round. A held namespace descriptor blocked retirement
until the descriptor closed, at which point Disconnect released the shared hold.

The native macOS Tauri build displayed **Ready** in WKWebView. Listener actions were exercised
through the native controller's Desktop IPC. macOS Accessibility permission for automated
clicks remains pending. See the [native Windows walkthrough](#native-windows-tauri-walkthrough-at-db9ae5b)
for the interface-6 listener test.

### H4 Full-route recovery on macOS and Lima

On 2026-12-08, a macOS ARM64 controller with an isolated test authority served a Double-hop
profile through a disposable `6.8.0-151-generic` Lima guest with interface 6. Two attempts to
connect with the original Entry failed closed when the Cloudflare verification source did
not answer. A fresh profile with the two authorized VPNs' roles swapped passed verification.

The same supervisor recovered after separate Exit and Entry link faults. The active transfers
ended in 3.72 s and 3.90 s respectively. The operations recorded attempts one and two of three.
Each recovery replaced the lab namespace and tunnel generation, kept the reserved Exit IP,
and published one new prepared hold to the existing listener IDs and ports. After both
recoveries, SOCKS5 and HTTP CONNECT matched the reserved Exit IP through public HTTPS.

A separate trial held a namespace descriptor open through a fault. Automatic recovery stopped
at `EGRESS_REVOCATION_UNCONFIRMED` on attempt one, closed the listeners and kept the original
hold. After the descriptor closed, an explicit Disconnect confirmed retirement and released
the hold. Both trials ended with empty reservation and named namespace inventories and no
listener ports. WSL H4 acceptance is pending.
[Recovery contract](ROUTE-TOPOLOGY.md#h4-full-route-recovery).

### J1 Windows and WSL compatibility acceptance

Use the candidate controller, desktop and Linux runtime from the same revision. J1 freezes
network engine, journal, authorization, interface 6, recovery and Desktop IPC changes.
Implementation and UI fixes require a reproduced defect or a failing regression test.
Installer work belongs to J3.

#### Windows and WSL preflight

Record the WSL version, distro and actual kernel on the acceptance host in PowerShell.

```powershell
wsl --version
wsl --status
wsl --list --verbose
$Distro = "egresslab-kernel"
wsl -d $Distro -- uname -r
wsl -d $Distro -- uname -m
wsl -d $Distro -- nproc
wsl -d $Distro -- free -m
wsl -d $Distro -- id
.\scripts\soak\build-runtime.ps1 -OutDir "C:\EgressLabAcceptance\build"
```

Use a real WSL2 5.15 kernel for its compatibility cohort. Two distros on the same WSL2 kernel
count toward one kernel family. Keep the 5.15 cohort pending if only 6.6 is available.
The build script emits Linux amd64 runtime binaries. Check that they match the test distro architecture.

From the repository root as the normal WSL user, run the platform preflight. It verifies
namespaces, WireGuard, nftables readback, lack of a default route in a fresh namespace
and cleanup. Preserve its result with the evidence.

```bash
bash scripts/wsl-preflight.sh
REPO="$(pwd -P)"
BUILD="$HOME/egresslab-acceptance/build"
OUTPUT="$HOME/egresslab-acceptance/results"
mkdir -p "$BUILD" "$OUTPUT"
(
  set -e
  cd "$REPO/services/network-agent"
  export GOENV=off GOWORK=off GOFLAGS= CGO_ENABLED=1
  git rev-parse HEAD
  git status --porcelain
  go version
  go vet ./...
  go test -count=1 ./...
  go test -race -count=1 ./...
  go build -o "$BUILD/egresslab-probe" ./cmd/egresslab-probe
  go test -race -c -o "$BUILD/agent.test" ./internal/agent
  sha256sum "$BUILD/egresslab-probe" "$BUILD/agent.test"
)
```

Save the build settings, revision, tree status and hashes. Finish the Go suites before
starting either timed cohort. Build both binaries once per WSL kernel and reuse them across
the idle and loaded runs. Compare collector hashes to the build hashes.

#### Run the kernel cohorts

Prepare a disposable runtime using the
[D2.1](#d21-wireguard-socket-placement-test) and
[F02.8](#f028-to-f0210-restricted-entry-worker-and-combined-evidence) isolation
procedure. On WSL, create private mount and network namespaces even in the dedicated
test distro. Keep the Go toolchain, build and evidence directories outside the temporary mounts.
From the normal WSL shell, enter the test namespaces.

```bash
GO_BIN="$(dirname "$(realpath "$(command -v go)")")"
sudo unshare --mount --net --propagation private env \
  "PATH=$GO_BIN:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin" \
  "REPO=$REPO" "BUILD=$BUILD" "OUTPUT=$OUTPUT" bash
```

Run the setup below inside that root shell. The test underlay uses a dummy device
and the documentation address range, with no host network device attached.

```bash
set -e
mount -t tmpfs -o mode=0755 tmpfs /run
mkdir /run/netns
mount -t tmpfs -o mode=1777 tmpfs /tmp
mount -t tmpfs -o mode=0755 tmpfs /usr/local/bin
install -o root -g root -m 0755 "$BUILD/egresslab-probe" /usr/local/bin/egresslab-probe
ip link set lo up
ip link add audit-dummy type dummy
ip address add 192.0.2.1/24 dev audit-dummy
ip link set audit-dummy up
ip route add default via 192.0.2.2 dev audit-dummy
cd "$REPO"
export GOENV=off GOWORK=off GOFLAGS= EGRESSLAB_DISPOSABLE_TEST=1
```

On WSL 6.6, run idle first and check the results. For the loaded cohort, use a CPU listed
by `taskset -pc $$` and keep the CPU assignment in the report.

```bash
bash scripts/soak/run-route-kernel-cohort.sh wsl66-idle "$BUILD/agent.test" "$OUTPUT/wsl66-idle"
bash scripts/soak/run-route-kernel-cohort.sh wsl66-loaded "$BUILD/agent.test" "$OUTPUT/wsl66-loaded" 0
```

On WSL 5.15 use the same isolated setup and run the compatibility cohort.

```bash
bash scripts/soak/run-route-kernel-cohort.sh wsl515-idle "$BUILD/agent.test" "$OUTPUT/wsl515-idle"
```

Accept a cohort when `cohort.exit` is zero, `acceptance.json` reports pass for all ten
attempts, and environment and binary metadata match the intended build and runtime.
The collector exit status includes checks outside the analyzer, such as binary hash
verification, metadata collection and survival of the CPU load worker.
Preserve failed evidence. Classify missing kernel capabilities as compatibility blockers,
clock steps as host or guest clock investigations, and readback or handshake failures by
their measured phase and test environment. Keep the hold on uncertain retirement.
Race reports and ownership contradictions stop acceptance. Unexpected direct traffic
blocks release. Keep the existing kernel budgets and firewall verification.

#### Native Windows desktop

From `apps/desktop`, run `yarn run check`, `yarn test`, `yarn build` and
`yarn tauri build` on Windows. Use an isolated test store, authority and WebView2 data
directory, and authorized WireGuard configs. Record these 21 checks on the native app.

| Area | Checks |
| --- | --- |
| Native application | Tauri and WebView2 startup, correct controller build, working Desktop IPC, and sidecar exit with the app. |
| Connect and serve | Entry and Exit import, Monitored with Start refused at interface 5, Ready at interface 6, SOCKS5 and HTTP CONNECT Check Connection matching the reserved IP, and a shared hold across multiple endpoints. |
| Recovery | Old clients close after Entry and Exit faults, SameIP preserves Exit IP, listener IDs and ports stay fixed, the attempt budget updates, and Stop on the last endpoint cancels recovery. |
| Cleanup | Uncertain retirement keeps the hold, confirmed retirement allows release, restart avoids mutation replay, Disconnect completes, and all test listeners and namespaces retire. Release follows tunnel generation retirement, so test it with a descriptor held on the hop namespace, which holds the Exit socket. |

UI fixtures, cross-compiles and earlier Windows walkthroughs provide supporting evidence.
This native checklist requires the matching Windows app and runtime.

#### Lima acceptance clock setup

On Lima 2.3.0, the host agent sends its current time to the guest every ten seconds.
When the difference exceeds 100 ms, the guest agent can set the guest clock to that
timestamp. During the J1 clock diagnosis, those adjustments moved time backward
116–138 ms even though guest NTP was synchronized. EgressLab correctly rejected the
affected evidence. [Lima issue](https://github.com/lima-vm/lima/issues/5543)

Apply this setup only inside a disposable Ubuntu Lima guest, before creating the
test namespaces. Let `systemd-timesyncd` synchronize the guest. Drop
`CAP_SYS_TIME` from the Lima guest agent so that NTP remains responsible for
the guest clock.

```bash
(
  set -e
  systemctl is-active systemd-timesyncd
  test "$(timedatectl show -p NTPSynchronized --value)" = yes
  drop_in=/etc/systemd/system/lima-guestagent.service.d
  sudo install -d -m 0755 "$drop_in"
  printf '[Service]\nCapabilityBoundingSet=~CAP_SYS_TIME\n' |
    sudo install -o root -g root -m 0644 /dev/stdin "$drop_in/50-acceptance-clock.conf"
  sudo systemctl daemon-reload
  sudo systemctl restart lima-guestagent
  systemctl is-active lima-guestagent
  systemctl is-active systemd-timesyncd
  agent_pid="$(systemctl show lima-guestagent -p MainPID --value)"
  sudo awk '$1 == "CapEff:" || $1 == "CapBnd:" { print }' "/proc/$agent_pid/status"
  timedatectl show -p NTPSynchronized
)
```

Verify that bit 25 (`CAP_SYS_TIME`, mask `0x02000000`) is clear in both live
capability masks and that NTP is still
synchronized. Lima may log denied clock adjustments if it sends another
`SyncTime` request above its threshold. Keep the original failed cohort and
record the clock setup and binary hashes with the follow-up run.

#### 2026-12-08 J1 results at `c5bd831`

| Kernel cohort | Passing attempts | Cohort result |
| --- | ---: | --- |
| Lima `6.8.0-147-generic`, idle, initial run | 8/10 | Failed |
| Lima `6.8.0-147-generic`, idle, after guest clock setup | 10/10 | Passed |
| Lima `6.8.0-147-generic`, one worker pinned to CPU 0 | 10/10 | Passed |
| WSL 6.6, idle | 0/10 | Pending |
| WSL 6.6, controlled CPU load | 0/10 | Pending |
| WSL 5.15 compatibility | 0/10 | Pending |

The Lima cohorts used the same binaries built from a clean `c5bd831` checkout with
Go 1.26.11 in a disposable two-vCPU ARM64 guest. The test binary had race instrumentation.
Both binary hashes matched before and after each cohort, and all 30 attempts had empty
namespace inventories before and after. The mixed-traffic subtest took at most 13.74 s
in the initial idle run, 13.24 s in the corrected idle run, and 20.18 s under load.

Idle attempts 008 and 010 rejected synthetic evidence on a wall-clock step. Attempt 008
failed during recovery verification. Attempt 010 failed during Exit monitoring and
recovery verification. Each refusal followed a timestamp where the Lima guest agent
logged synchronization with the host clock. Both failures were retained. A 45-second
diagnostic recorded five backward adjustments of 116–138 ms with the original setup.
After the guest agent lost `CAP_SYS_TIME`, a second 45-second sample recorded zero
steps of 20 ms or more while NTP remained synchronized. A full idle rerun passed all ten
attempts with the original binary hashes and kernel checks. Together with the first
loaded run, the accepted Lima cohorts account for 20/50 required passes at `c5bd831`.

The native Windows checklist had 0/21 recorded checks at `c5bd831`. The matching hosted CI
completed 12/12 jobs, including both Go race suites on Linux, macOS and Windows.
[Hosted CI](https://github.com/VanChung369/egresslab/actions/runs/48012175218)

#### 2026-12-08 Windows and WSL2 live evidence at `db9ae5b`

The Windows x64 controller and Linux amd64 helper came from the same clean checkout.
The run used helper interface 6 in the `egresslab-kernel` test distro on WSL2
`6.6.87.2-microsoft-standard-WSL2`, with a dedicated vault, Windows controller store
and reservation authority. The controller was driven through Desktop IPC.

- **Single-hop and Double-hop traffic.** Authenticated SOCKS5 and HTTP CONNECT each
  returned the reserved Exit IPv4 through Desktop Check Connection and independent
  HTTPS requests to `api4.ipify.org` and `ifconfig.co`. Each pair of listeners
  shared one reservation. Both protocols refused an incorrect password.
- **Double-hop SameIP recovery.** Separate Exit and Entry link faults ended an
  active HTTPS download after 3.137 s and 3.555 s, respectively. Each recovery
  created a new lab namespace and tunnel generation, retained the Exit IPv4,
  listener IDs and ports, and restored successful Check Connection on both proxies.
- **Double-hop underlay.** Both VPN orderings stopped at Entry verification with
  `cloudflare_trace: HTTPS_NO_ANSWER` under the private `slirp4netns` underlay.
  The original ordering passed on WSL's default underlay with a private mount
  namespace for test lab names. The failed attempts left zero holds and labs.
- **Kernel and cleanup.** All five opt-in real-kernel tests passed once under
  `-race`, including both local WireGuard peer handshakes and retirement checks.
  The live runs ended with zero holds, labs, named namespaces and test listeners.
  The WSL 6.6 idle and loaded ten-attempt cohorts and WSL 5.15 remain pending.

##### Native Windows Tauri walkthrough at `db9ae5b`

The Windows x64 debug app ran in WebView2 with a separate WebView2 data directory,
controller store and reservation authority. The walkthrough used the app's rendered
controls. The test profile and endpoint definitions were seeded in the test store,
and the Entry and Exit configs were staged with the lab CLI.

- **Connect and serve.** The first Connect showed **Needs attention** after the
  Entry Cloudflare probe returned `HTTPS_NO_ANSWER`. Disconnect cleared the failed
  lab. The next Connect with the same stages on interface 6 showed **Ready**.
  **Start endpoints** brought up both listeners. **Check connection** on SOCKS5
  and HTTP CONNECT displayed the IPv4 recorded in the single shared reservation.
  Independent Windows `curl` requests matched it through both listeners, and both
  refused the wrong password.
- **Stop and reopen.** Stopping HTTP CONNECT from the app left SOCKS5 serving the
  same Exit IPv4. After restarting both listeners, closing the app shut down its
  sidecar and closed both ports. Reopening showed the route **Ready** and both
  endpoints **Stopped**. The reservation remained held through app shutdown.
- **Disconnect.** The app completed Disconnect, both ports stayed closed, and
  the reservation, lab and named namespace inventories were empty.

This run covers the interface-6 native connect, listener and teardown workflow.
The interface-5 refusal, native file picker and recovery fault scenarios in the
app are still open for the full J1 checklist. The Windows Desktop IPC results
above cover the live Entry and Exit fault trials separately.

#### 2026-12-09 native Windows J1 and WSL 6.6 cohorts at `8fd8b93`

The Windows x64 release app ran with its bundled sidecar (`vcs.revision` `8fd8b93`,
unmodified) and a separate WebView2 data directory, controller store and reservation
authority. A WebView2 DevTools port drove it. Rendered controls were clicked, the native
file picker was filled through Win32 messages, and some checks invoked Desktop IPC
(`controller_request`) directly. Helper interfaces 5 and 6 from the same revision ran in
the `egresslab-kernel` test distro on WSL2 `6.6.87.2`. The profile used two authorized
VPNs and SameIP recovery with three attempts.

On Windows, `yarn run check` reported 0 errors, `yarn test` passed 355 tests, and
`yarn build` and `yarn tauri build --no-bundle` succeeded. `cargo test` passed 26 tests.
The controller passed 1365 Go tests with 1 skip, and network-agent passed 2016 with 3
skips. The skips need symlinks or Unix behaviour.

| Area | Result | Evidence |
| --- | ---: | --- |
| Native application | 4/4 | WebView2 started. `go version -m` matched the bundled controller to the revision. IPC worked with nothing listening on 8787, 5173 or 1430. Closing the window ended the app and sidecar in 0.28 s, closed both ports and kept the hold. |
| Connect and serve | 7/7 | Entry and Exit were imported through the native picker. Interface 5 showed **Monitored**: Start was disabled, and IPC returned `OPERATION_DISABLED` without binding a port. Interface 6 showed **Ready**. Check Connection and independent `curl` matched the reserved Exit IPv4 on SOCKS5 and HTTP CONNECT. Both refused a wrong password, and both endpoints shared one hold. |
| Recovery | 5/5 | Faults were injected with `ip -n <lab or hop> link set wg0 down`. An Exit fault with no client open, then an Entry and an Exit fault during HTTPS downloads, recorded attempts 1–3 of 3. The downloads closed 0.24–2.17 s after `recover_profile` was created (Windows clock). Each recovery built a new lab and generation and kept the Exit IPv4, listener IDs and ports. With one endpoint serving, Stop interrupted recovery at `release` within 0.03 s. |
| Cleanup | 5/5 | With a descriptor held on the hop namespace, recovery and Disconnect stopped `uncertain` (`EGRESS_REVOCATION_UNCONFIRMED`) and kept the hold. After the descriptor closed, Disconnect released it. After an app restart, no operation was created or left running. The route read **Ready** with the same reservation and generation, and both endpoints read **Stopped**. Final inventories held no hold, lab, namespace, WireGuard link or nft table. |

P0 checks on the same build:
- Rotation through Desktop IPC while both endpoints served returned 409 `ENDPOINT_ACTIVE`,
  and the Credentials panel disabled Rotate.
- Both protocols refused the probe pin and `1.1.1.1` as IP literals (SOCKS5 reply 2,
  HTTP 403). The controller's [`ValidLabProxyDestination`](../services/controller/internal/control/proxy_stream.go#L15)
  refuses such a destination before it signs a stream intent.
  A hostname that resolved only to the pin from Windows failed Check Connection with
  `CONNECTION_CHECK_FAILED` (SOCKS5 reply 1, HTTP 502). A control hostname resolved and
  connected through the same route. The in-route DNS answer was not captured, so the
  refusal of a pin answer by the [resolver](../services/controller/internal/labops/proxy.go#L334)
  is not shown directly.

Observations:
- A descriptor on the lab namespace, while the lab kept its name, did not withhold release.
  The generation retired, the hold was released, and `DeleteLab` left the lab faulted
  (`may live on`) until the descriptor closed. A lab that has lost its name must be proven
  dead before cleanup, so a held lab descriptor would then withhold release.
  [Revocation](../services/network-agent/internal/helperipc/revoked_lease.go#L331),
  [route cleanup](../services/network-agent/internal/agent/managed_route_cleanup.go#L99)
- When both endpoints were stopped during recovery, the first Stop waited for recovery to
  end. The second returned 409; its code was not recorded. Recovery then failed on a
  wall-clock step.
- Endpoint start and stop operations are not persisted, so the operation list was shorter
  after the restart.
- Of 8 Connects, two stopped at `WALL_CLOCK_STEPPED` and one at
  `cloudflare_trace: HTTPS_NO_ANSWER`. One recovery also stopped at `WALL_CLOCK_STEPPED`.
  Each failed closed without a hold.

In the same distro, preflight passed. With and without `-race`, network-agent passed 2495
tests with 5 opt-in skips and the controller passed 1369, with no race reports.

| Kernel cohort | Passing attempts | Cohort result |
| --- | ---: | --- |
| WSL `6.6.87.2`, idle | 8/10 | Failed |
| WSL `6.6.87.2`, one worker pinned to CPU 0 | 10/10 | Passed |
| WSL 5.15 compatibility | — | Not available on this host |

Both cohorts used one race-instrumented `agent.test` and probe built from a clean `8fd8b93`
checkout with Go 1.26.11 on 12 CPUs. The hashes matched, and every attempt had empty
namespace inventories before and after. The mixed-traffic subtest took at most 27.81 s idle
and 29.13 s under load.

Idle attempts 001 and 008 failed `route recovery with a fresh lab` on
`wall clock stepped during the attempt`. An ftrace of `clock_adjtime` showed three
writers on the shared kernel clock (WSL 2.6.3.0):
- A `chronyd` that no distro or the system distro shows, so it runs in the WSL VM itself.
  About every 8.5 s it set the `adjtimex` tick between 9082 and 10189 (default 10000),
  and the clock ran about 6% slow against `CLOCK_MONOTONIC_RAW`.
- `systemd-timesyncd` in each running distro (`egresslab-kernel` and Ubuntu-22.04). About
  every 34 s it stepped the clock about +2.1 s back to NTP.
- The cycle continued for six minutes after Windows was synced to NTP (1.14 s off to
  3 ms). It ended when `systemd-timesyncd` was stopped in both distros: the clock
  settled on the Hyper-V PTP clock and NTP, and the tick returned to 10000.
- With `timesyncd` running again from 21:22, no step followed up to 21:32. The WSL
  clock was ≤27 ms off NTP at 21:28. An earlier remedy held for only about ten minutes, and Windows `w32time` stops
  after a sync (manual trigger start), so this is not yet a fix.

Keep the failed cohort. Right before an idle rerun, check the Windows offset and that the
journal shows no `Clock change detected`. If steps return, stop `systemd-timesyncd` in
every running distro until the clock settles. Record the tick and the step rate.

Across two revisions, 30 of the 50 required cohort passes are now recorded: 20 on Lima at
`c5bd831` and 10 on WSL under load at `8fd8b93`. `internal/agent` and the probe are
unchanged between them, but J1 does not yet say whether cohorts carry over to a later
candidate.

Deviations from the procedure:
- The app was built without installer bundles and run with a DevTools port.
- The runtime was installed by hand.
- The app runs used WSL's default underlay with a private mount namespace, not
  `slirp4netns`. The kernel cohorts used private network and mount namespaces as specified.
- The distro's default user was set to the helper's client UID for the controller's WSL
  launcher, and restored afterwards.

Not run: the full `yarn tauri build` with installer bundles, Windows `-race` (no C
toolchain), WSL 5.15, recovery budget exhaustion and the Single-hop Desktop fault cases.

#### 2026-12-11 WSL 6.6 cohorts at `bca243c`

The race `agent.test` and probe were built once from a clean `bca243c` clone in
`egresslab-kernel` (WSL2 `6.6.87.2`, 12 CPUs) with Go 1.26.11. Both Go modules passed
`go mod verify`, vet, tests and `-race` there first. The collector ran unmodified in
private network and mount namespaces, with `GOTOOLCHAIN=go1.26.11` pinned so its
recorded `go version` matches the build.

| Kernel cohort | Passing attempts | Cohort result |
| --- | ---: | --- |
| WSL `6.6.87.2`, one worker pinned to CPU 0 | 10/10 | Passed |
| WSL `6.6.87.2`, idle | 10/10 | Rerun due: the clock stepped during the run |
| WSL 5.15 compatibility | — | `BLOCKED_ENVIRONMENT` |

- `cohort.exit` was 0, and every namespace inventory was empty. The collector's hashes matched the build's; its record shows `bca243c` with a clean tree. `TestManagedRouteRealKernel` took at most 32.74 s.
- The clock stepped 14 times during the run. Sampled in the three minutes before it, the steps were +0.83 to +1.17 s, every 33.5 s. Between steps the clock ran 3.55% slow, with ticks 9604–9672.
- The steps began at 23:51, 5 s after `systemd-timesyncd` was stopped in `egresslab-kernel`, and went on after it restarted. What started them is not established.
- Idle, 08:23–08:29: `cohort.exit` 0, inventories empty; `TestManagedRouteRealKernel` at most 34.9 s, median 32.14 s.
- The journal had no step at the gate (08:19), then counted 10 steps to the end of the run.
- To hold the clock: `systemd-timesyncd` stopped in both running distros, and an open `wsl.exe` session so `egresslab-kernel` does not restart it. No step from 08:32:40 on, logged every 10 minutes in `soak\clock.log`.
- Deviations from the procedure:
  - loaded ran before idle;
  - the distro is root-only, so the namespaces were entered as root;
  - `scripts/wsl-preflight.sh` was not run, because it refuses root and needs `sudo`. The cohort's tests exercise the same namespace, WireGuard, nftables readback and cleanup paths.
- Evidence: `C:\EgressLabAcceptance\rc-bca243c\logs` and `results` (copied from the distro).

#### 2026-12-11 Lima 6.8 cohorts and J4 owner checks on macOS at `6f4cb08`

`6f4cb08` has the code of the RC `bca243c` (the two commits after it change docs only). Every run
below used a clean clone of it (push disabled) and the disposable guest `egresslab-j4c` (Lima 2.3.0
VZ, `6.8.0-147-generic`, 2 vCPUs, 2 GiB) with its scratch `HOME`, keychain, data directory and
authority. Logs and scripts: `~/egresslab-mac-20261211`.

| Kernel cohort | Passing attempts | Cohort result |
| --- | ---: | --- |
| Lima `6.8.0-147-generic`, idle, after guest clock setup | 8/10 | Failed |
| Lima `6.8.0-147-generic`, one worker pinned to CPU 0 | 8/10 | Failed |
| Control, `c5bd831` binaries, idle | 8/10 | Failed |
| Control, `c5bd831` binaries, one worker pinned to CPU 0 | 10/10 | Passed |

- Build: the race `agent.test` and the probe, once, in the guest with Go 1.26.11. Before them,
  network-agent `go vet`, `go test` and `go test -race` passed, except three
  `TestFindExecutable*` tests under the shell's umask `0002`. Those three pass at `0022`, and
  `internal/agent` then passed with and without `-race`: their temporary directories inherit
  the umask and are refused as group-writable. A test defect, not the product's.
- Clock: the guest clock setup above was applied (bit 25 clear, NTP synchronized). 45-second
  samples before and after it found no step of 20 ms or more. The journal's three clock changes
  were all before the setup; none during either cohort.
- `cohort.exit` was 1 for both. Binary hashes verified, every namespace inventory empty before
  and after each attempt.
- All four failures are in `TestManagedRouteRealKernel/mixed_traffic_windows_and_cleanup`:
  - idle 3: `managed tunnel network configuration drifted: route selection`;
  - idle 10 and loaded 1: `managed egress probe failed: process inventory unavailable`;
  - loaded 2: `namespace IPv6 isolation not verified: sysctl command failed: ip command failed:
    context deadline exceeded`.
- The test prints only the wrapped error, so what failed below the `route get`, the namespace's
  process walk and the `sysctl` is not recorded. The one inner error shown is a 5 s deadline. A
  passing idle attempt took up to 30.3 s in this subtest (13.24 s at most on 2026-12-08), while
  route verification stayed near 50 ms: the guest stalls now and then.
- Control: the `c5bd831` agent test and probe, built in the same guest and run by the same
  collector (it records HEAD's revision; the binaries' hashes are in its results), failed the
  same subtest twice in idle: `managed tunnel network configuration drifted: addresses` and
  `managed WireGuard peer configuration drifted: cannot read persistent-keepalive`. Its loaded
  cohort passed. No clock step during either.
- So the old code fails here in the same way, and the guest is the first suspect. 16 of 20 at
  HEAD against 18 of 20 for the control does not tell a regression apart. The same subtest
  already failed on Lima on deadlines until the VM settled (G1 above). The evidence is kept and
  nothing was changed.
- Evidence: `logs/j1` in the workspace, and `/var/tmp/j1-results*` in the guest.

**J4 checks on macOS**
- J4.D suite, in `services/controller`: `go vet` for darwin, linux and windows, `go test`,
  `go test -race` and the `-count=20` journal and maintenance run passed. The
  `fence as a dangling link` case ran (`TestAnyAuthorityFileLeftIsProvisioned`).
- J4.F `limactl`: `TestResolveLimactl` and `TestResolveLimactlRefusesUnsafeFiles` passed; the
  `another owner` case skips without root. Homebrew's layout: `/opt/homebrew/bin/limactl` links
  to `../Cellar/lima/2.3.0/bin/limactl`, owned by the user, mode `r-xr-xr-x`. Over desktop IPC,
  `/runtime-targets` listed all five Lima instances with no error code; all stayed stopped.
- Rust supervisor: `cargo test` (43) passed against a sidecar rebuilt from `6f4cb08`. The J4.E
  run's 43 had used a sidecar from 2026-12-09.
- CI: at `284a060` (J4.E) every Linux and Windows job passed; its macOS jobs, and those of
  `bca243c`, were cancelled at 15 minutes with no step run. At `6f4cb08` all 12 jobs passed.

**J4.F live checks on Lima**
1. Release `v0.3.0-j4g.1` was built from the clone; `verify-release.py` accepted all 12 host
   and guest pairs. `install-runtime.py` and `verify-release.py` were copied from that commit. The
   upgrade from `v0.3.0-j4e.2` went through `with-runtime-maintenance`: `activated` at
   `v0.3.0-j4g.1`, the receipt `sealed`, the fence cleared, the journal unchanged.
2. Real-kernel tests first, as root with no helper, lab or hold:
   `EGRESSLAB_TEST_REAL_KERNEL=1` over `internal/agent` passed 492 tests, skipped 2 (the crash
   test's child, a case that needs a non-root user) and failed none. Both rewritten stubs passed;
   a gate expired 9.06 s after its opener was killed. Run the test binary from the package
   directory: elsewhere its fixtures are missing.
3. Guest permissions: all 8 tools in `/usr/sbin` or `/usr/bin`, `TestSystemToolsHereAreTrusted`
   passed, the helper started (interface 6).
4. A disposable 32-byte agent token, kept in a mode-600 file and never in a command line. The
   agent ran in the guest as the user, the token on its stdin, and Lima forwarded its port.
5. CA-28 through `import_wireguard`; `connect_profile` succeeded (`route_ready`, one hold); an
   `http-connect` endpoint started. The authenticated CONNECT left from the hold's address,
   wrong credentials were refused, `check_connection` succeeded, and `/discovery` showed the
   agent `online`, `read-only`.
6. Stop, rotation (new credentials), a record of the endpoint and of the credentials' hash,
   `disconnect_profile` (hold released), then the controller closed and started again.

- Worker privileges: the probes (connect, check) and the CONNECT succeeded, with no
  `WORKER_PRIVILEGE_CHECK_FAILED` and no privilege line in the helper log. No worker was alive at
  the scan, so their process status was not read.
- Restart: the same key loaded, its fingerprint matching the authority marker; the endpoint and
  its rotated credentials were as recorded.
- Secret scan: what it looks for is the private key, a 40-character piece of the config's
  base64, both endpoint passwords and the token, each whole and its first 24 characters. It
  reads them from a mode-600 file and reports counts only. None turned up in:
  - 73 desktop replies (diagnostics, operations, events, discovery and others);
  - the controller's logs;
  - the scratch data and authority directories, and the Lima instance logs;
  - 50 guest files (`/var/log`, `/tmp`, `/run/egresslab`, `/var/lib/egresslab`,
    `/etc/egresslab`, `/home`) and the guest journal.

  In the guest, only `egresslab-agent` holds the token.
- **Finding:** on the Mac, the controller's children `limactl` and `ssh` hold the agent token in
  their environment. `labruntime` starts them with the controller's whole environment; Lima's
  ssh configuration sends none of it on, so it stops there. `wsl.exe` (the environment plus
  `WSL_UTF8`) and a native Linux `helperctl` start the same way. Not fixed.
  - Follow-up: fixed in code on 2026-12-11 in K.I.01: every controller child gets an explicit environment without the controller's tokens. The live scan then passed for `limactl`, `ssh`, native `helperctl` and the maintenance child; `wsl.exe` was not run and `security` was inconclusive ([J4 closing checks](#2026-12-11-j4-closing-checks-and-j1-diagnostics-at-73908a1)).
- Cleanup: endpoint deleted, profile unbound and deleted, agent and helper stopped, the CA-28
  stage revoked with the checked `vault-revoke`. `egresslab-lab-recover` found nothing, with no
  namespace, table or hold left. The token and markers were deleted.

**Deviations**
- A scratch `HOME` and keychain stood in for a disposable macOS account.
- The runtime's trust and the scratch authority were J4.C's, reused rather than set up again.
- The J1 cohorts ran in a guest that also holds an installed runtime (stopped, with no lab).
- During the connect, the helper logged one `EVIDENCE_UNAVAILABLE` from a probe source; the
  connect still succeeded.
- The `wsl.exe` and native `helperctl` part of the token finding comes from the code, not a run.

**Not run on the Mac**
- The locked Keychain: it needs a disposable macOS account (a scratch-`HOME` keychain stood in later; see the [J4 closing checks](#2026-12-11-j4-closing-checks-and-j1-diagnostics-at-73908a1)).
- The native macOS walkthrough: it needs the UI.
- J2: it needs the owner's VPS.

**State**
- `egresslab-j4c` is stopped at `v0.3.0-j4g.1`, with no hold. J4.C's two test stages remain.
- The guest keeps the clock drop-in
  `/etc/systemd/system/lima-guestagent.service.d/50-acceptance-clock.conf`, `/opt/j4g` (the
  runtime archive and the previous installer) and the test trees in `/var/tmp`.
- The real data directory's 23 files and the controller's Keychain item were unchanged.

#### 2026-12-11 J4 closing checks and J1 diagnostics at `73908a1`

From the owner's guide after K.I. The tree is `73908a1` plus the changes recorded here. Logs
and scripts: `~/egresslab-kj-20261211`. Every run used fake tokens, scratch `HOME`s, data
directories and authorities, and the disposable guest `egresslab-kj` (Lima 2.3.0 VZ,
`6.8.0-147-generic`, 2 vCPUs, 2 GiB, created from the cached image). The real data directory's
four authority files kept their times, and the real Keychain search list did not change.

**Environment guard**
- `secretenv.SafeForChild` refuses a nil environment and one holding either token, in any case.
- `helperctl` and `proxy-stream` refuse an unsafe command (`errUnsafeChildEnvironment`) before it
  starts; the test checks that no process was started, for a nil environment and for an explicit
  one holding a token.
- The fake helpers now take `secretenv.Inherited()`, so the package passes with both tokens
  exported.
- Mutations: 7 of 7 fail a test: each call site back to the nil-only check, a call site without
  the check, `SafeForChild` always true, accepting nil, ignoring entries, and the fake helper
  inheriting again.
- Defence in depth: no new leak was reproduced.

**Python tests on macOS**
- The fake helper in `test_install_runtime.py` no longer reads `/proc/self/fd`. It opens each
  expected lock path itself, compares it with the lent descriptor by `fstat` identity, checks
  that a second open cannot share the lock, then takes it through the descriptor.
- `scripts`: 160 of 160 on macOS. Swapping the two descriptors, or not taking the lock in the
  installer, fails 3 tests each. Linux runs it in CI.

**Regression** (macOS, the K.I.01 commands, rerun on the final tree): every step passed. Both Go modules (verify, vet,
tests, `-race`); transport `-v` (124) and `-race -count=50`; `scripts` 160 and `scripts/soak` 208;
the desktop (555 tests, build, sidecar); `cargo fmt`, clippy and 43 Rust tests.

**CI at `73908a1`** (run `48750556788`): 12 of 12. `TestWSLCommandsDropControllerSecrets` passed
on `windows-latest`; the Linux job's `labruntime` package, which holds
`TestNativeHelperctlGetsAFixedEnvironment`, passed (that job does not print test names).

**Live secret scan (J4.F)**

The K.I script, extended: it walks the controller's process tree, reads each process's
environment (`ps -E` on the Mac, `/proc/PID/environ` in the guest), and counts samples, readable
samples and samples holding a fake token's name or value. It stores nothing else. A row with no
readable sample is INCONCLUSIVE. The old binaries are `bfe004c`'s, the new ones this tree's.

| Child | Path | Old: readable, with tokens | New: readable, with tokens | Result |
| --- | --- | ---: | ---: | --- |
| Controller (positive control) | every run | 149–36264, all | 149–35581, all | Tokens seen |
| `limactl list` | `/runtime-targets` over desktop IPC, 100 calls | 109, 109 | 109, 0 | PASS |
| `limactl shell` | lab `helper-info` against `egresslab-kj`, 8 calls | 1027, 1027 | 981, 0 | PASS |
| `ssh` (child of `limactl`) | same | 1009, 1009 | 963, 0 | PASS |
| Native Linux `helperctl` | Linux lab `-runtime native helper-info` in the guest, 6 calls | 36253, 36253 | 35566, 0 | PASS |
| Maintenance child | `with-runtime-maintenance` on a scratch authority, `/bin/sleep 2` | 276, 276 | 275, 0 | PASS |
| `security` | key reads in the same runs | 0 | 0 | INCONCLUSIVE (lives too briefly) |
| `wsl.exe` | | | | Not run (Windows) |

- Short-lived `ssh` was unreadable at first. A stand-in helper socket in the guest (root,
  `systemd-run`, accepts and stays silent) held each `helper-info` call for its 5 s timeout,
  so `ssh` lived long enough. The real `helperctl` (this tree's) was installed in the guest.
- `ps -E` reads a live `limactl` and `ssh`; the first scans lost the race with short children.
- The `limactl list` rows come from a rerun logged directly (`live-scan-limactl-list-rerun.jsonl`:
  old 109 readable, all with tokens; new 109, none). The other rows were copied from the session
  output (`live-scan-results-transcribed.jsonl`). Binary hashes: `scan-binaries.sha256`.
- The J4.F matrix stays incomplete: `wsl.exe` was not run and `security` is inconclusive.

**Locked Keychain (J4)**

`TestKeychainKeyStoreLocked` (opt-in: `EGRESSLAB_TEST_LOCKED_KEYCHAIN` and
`EGRESSLAB_TEST_LOCKED_KEYCHAIN_PASSWORD_FILE`) refuses a login keychain and any keychain that is
not the default. It ran three times against a throwaway keychain, the default of a scratch
`HOME`, not in a disposable macOS account.

| Phase | Result |
| --- | --- |
| 1 Initialize | Pass |
| 2 Public key | Pass |
| 3 Sign | Valid signature |
| 4 Lock | Locked (`show-keychain-info` refused) |
| 5 Public key | Refused at once, `security` exit 152, not `ErrNoKey` |
| 6 Sign | Refused at once, exit 152 |
| 7 Initialize again | Refused, exit 152; no key added |
| 8 Unlock | Unlocked |
| 9 Public key | Same fingerprint as phase 2 |
| 10 Sign | Valid signature |

- A store that reads every failure as no key fails phase 5 (mutation run).
- A missing item reads as `ErrNoKey` (exit 44) even while locked. Later `init-key` on a fresh data
  directory failed with exit 152 and stored nothing; the keychain had most likely locked itself
  after its 300 s idle timeout (inferred, not checked at that moment).
- The test refuses a login keychain, so the dialog and its 15 s timeout stay untested even in a
  disposable account. Procedure: `tools/locked-keychain.sh`.
- No unlock dialog appeared; a locked login Keychain in a GUI session may prompt and time out at
  15 s instead. Whether this substitute closes the item is the owner's call.

**J1 Lima diagnostics**
- No timeout changed. A nil-by-default hook (`stepTracer`, a production change in the engine that
  J1 freezes, for the owner to accept) records each `ip` command (addresses
  masked), the namespace process inventory and a readback mismatch (no value read back) with
  its time, its context deadline and exit status.
- `TestManagedRouteRealKernel/mixed traffic windows and cleanup` installs it. On failure it logs
  the failed or slow (1 s or more) steps, the last 20, and the guest's span, clock step, load
  average, CPU split (idle, iowait, steal) and pressure (PSI).
- The collector writes `run-NNN.vm-before` and `.vm-after` (time, uptime, load, the `cpu` line of
  `/proc/stat`, PSI) around each attempt. The analyzer ignores them.
- Rerun on the fresh guest `egresslab-kj` after the documented clock setup (`CapEff` and `CapBnd`
  `000001fffdffffff`, bit 25 clear; NTP synchronized). Build in the guest at umask `0022` with Go
  1.26.11: network-agent vet, tests and `-race` passed; race `agent.test` and the probe built once.

| Kernel cohort | Passing attempts | Cohort result |
| --- | ---: | --- |
| Lima `6.8.0-147-generic`, idle | 10/10 | Passed |
| Lima `6.8.0-147-generic`, one worker pinned to CPU 0 | 10/10 | Passed |

- `cohort.exit` 0 for both, binary hashes verified, namespace inventories empty before and
  after each attempt, no clock change in the guest journal, NTP still synchronized.
- The mixed-traffic subtest took at most 15.8 s idle and 20.2 s loaded (30.3 s on
  `egresslab-j4c`). No attempt failed, so the step trace printed nothing; the VM records show
  the loaded runs' CPU pressure (PSI `cpu some avg10` about 32 %).
- 20 of 20 on a fresh guest against 16 of 20 on `egresslab-j4c` points again at that guest, but
  does not explain its four failures.
- This is not the candidate's code: since `bca243c` the engine gained K's changes
  (`managed_route_connect.go`, `managed_tunnel_backend.go`, `procstatus`, `transport`), plus the
  hook.
- Forced-failure check: a throwaway build that fails the subtest at its end, run once in the
  same namespaces, printed the last 20 steps (addresses masked, no configuration) and the VM line
  (`clock_step=0s`, PSI); the edit was discarded (`logs/j1-trace-smoke.out`).
- On Linux in the guest, `scripts` passed 160 of 160 and the controller's `labruntime` and
  `secretenv` passed, also with both tokens exported. Windows runs the new guard only in CI after
  a commit.

**Not run**
- Native WebView acceptance (K.H): nothing here drives a Tauri window.
- WSL 6.6 idle, WSL 5.15 and the native Windows walkthrough: no Windows host here.
- J2 and the J5 soaks: the owner's VPS, `EGRESSLAB_BENCH_*` and the two VPN configs on a real
  runtime, with the owner's OK.

**State**
- `egresslab-kj` is stopped. It keeps the clock drop-in, the J1 tree, build and results in
  `/var/tmp`, and apt's Go and gcc; the stand-in socket, `helperctl` and the scan files were
  removed.
- The throwaway keychain was deleted; the scratch authority, with one pending maintenance
  ticket, is in the session's scratch space only.

#### 2026-12-11 native Windows walkthrough at `bca243c`

- Build: `yarn tauri build` with MSI and NSIS from the RC clone; check, 546 vitest tests and `cargo test` passed; the sidecar rebuilt to the same hash.
- Runtime: the RC binaries in `egresslab-kernel`, helper in a private mount namespace. The app used a scratch store, authority and WebView2 data; the real `%APPDATA%` authority hashed before and during the run, 0 differences.
- Profile: Double-hop CA-FREE-29 to JP-FREE-20, imported through the native Open dialog; SOCKS5 and HTTP CONNECT endpoints.
- Checks 1–20 passed: listener IPs, wrong passwords, three SameIP recoveries, attempts, Stop during recovery, uncertain retirement, restart replay, Disconnect. Check 21, cleanup, after the soaks.
- Interface 5 refuses Start before binding: `RUNTIME_UNTRUSTED` with recovery on (its approval expects interface 6), `OPERATION_DISABLED` with recovery off.
- Deviations: CDP port 9333 for automation; runtime installed by hand; default WSL underlay; the distro's default user set to the helper's client UID, restored at the end.
- Evidence: `C:\EgressLabAcceptance\rc-bca243c\evidence` (notes, screenshots) and `logs`.

### J2 Performance, capacity, churn and soak

Record the controller, helper and probe binary hashes, runtime startup flags, available
CPUs and configured tunnel slots with each run. Capacity is provisioned per helper.

| Tunnel slots | Reserved per profile | Shared burst | Maximum per profile | Helper total |
| ---: | ---: | ---: | ---: | ---: |
| 1 | 32 | 0 | 32 | 32 |
| 2 | 8 | 16 | 24 | 32 |
| 4 | 4 | 16 | 20 | 32 |
| 8 | 2 | 16 | 18 | 32 |

For a four-slot helper with two active profiles, use 12:12 or 20:4 for a positive
test. Reserved capacity for inactive profiles is unavailable to the active profiles.
The legacy 16:16 and 24:8 layouts exercise a two-slot helper.

#### Controlled load and stream churn

Use one prepared direct Double-hop route with an authenticated SOCKS5 endpoint on an
interface-6 or newer helper. Use the two-slot configuration for the 24-client tests.
The scripts check the same held reservation, trusted helper epoch and configured
Double-hop lab before, during and after the workload.

| Phase | Clients | Rounds | Requests |
| --- | ---: | ---: | ---: |
| Baseline | 1 | 20 | 20 |
| Small | 4 | 3 | 12 |
| Medium | 8 | 3 | 24 |
| High | 16 | 3 | 48 |
| Profile capacity | 24 | 3 | 72 |
| Churn | 24 | 20 | 480 |

Run each phase separately and use fresh output directories. For the churn run, with
`EGRESSLAB_BENCH_TOKEN` set from the local secret store and the direct HTTPS origin
in `EGRESSLAB_BENCH_ORIGIN`:

```bash
python3 scripts/soak/dual-tunnel-load.py \
  --controller "$CONTROLLER" --lima-instance "$INSTANCE" \
  --target "$PROFILE" "$ENDPOINT" --single-clients 24 \
  --controlled --url "$EGRESSLAB_BENCH_ORIGIN/close/65536" \
  --bytes 65536 --rounds 20 --gap 1 --budget-mib 30 \
  --out "$OUTPUT/double-hop-churn"

python3 scripts/soak/verify-controlled-origin.py "$OUTPUT/double-hop-churn" "$ORIGIN_LOG"
```

For a private test CA, give curl the origin CA with `--origin-cacert`. Keep the
origin's private key and the benchmark token out of the results. The origin must see
the client peer address directly. Count strict passes only when isolation, workload
and lifecycle all pass. Preserve unsuccessful rows and compare each topology
against a run of the same host, build, destination and workload.

Collect separate runs for `close`, `delay` and `hold`. Wait for the 75-second hold
lifecycle to finish before checking its log. A curl success records completion of the
body. Helper stream closure and slot release require their own evidence, including
under a fault or generation change. Keep kernel gate and stream deadlines as provisioned.

Record the phase's helper-log line range and destination port. The dial trace separates
admission and window waits from verification and TCP connect. The client samples
include TLS completion and the full transfer. See the [CONNECT timing breakdown](CONNECT-LATENCY.md#j2-measurement).

Single-hop closing matrix, two profiles on a two-slot helper (layout A:B clients):

| Phase | Layout | Rounds | Required |
| --- | --- | ---: | ---: |
| Baseline churn | 8:8 | 40 | 640/640 |
| Full-capacity churn | 16:16 | 20 | 640/640 |
| Shared burst | 24:8 | 3 | 96/96 |
| Reverse shared burst | 8:24 | 3 | 96/96 |

The reverse burst checks that the shared capacity is symmetric. Record the client rate
(the scripts' default is 32 KiB/s); a capped run is not an unlimited benchmark. When
isolation passes but too few requests succeed, the verdict is `WORKLOAD_FAILED`, not a
pass. Capacity, timeouts, retries, the traffic-window TTL and verification stay as provisioned.

#### Stable soak

Copy the script directory and test binaries to a fixed location for the run. Record
their hashes and verify them again at the end. Run two Single-hop profiles in the
default mode with two `--target` arguments. Use `--single-double-hop` with one
`--target` for the Double-hop soak.

```bash
caffeinate -s -i python3 "$FROZEN_SCRIPTS/dual-tunnel-soak.py" \
  --controller "$CONTROLLER" --lima-instance "$INSTANCE" \
  --single-double-hop --target "$PROFILE" "$ENDPOINT" \
  --hours 24 --interval 120 --timeout 30 --max-failed 0 \
  --root-script "$ROOT_SCRIPT" --sample-every 60 \
  --controller-pid "$DESKTOP_CONTROLLER_PID" --out "$OUTPUT/double-hop-soak"
```

Use `--controller-pid` once when several listeners share the Desktop controller.
Separate listener processes use one `--endpoint-pid` per target. A completed 24-hour
run lasts at least 86,400 seconds, with 720 rounds and 720 Double-hop requests or
1,440 two-profile requests. Check unchanged helper identity, reservation and
generation. Review namespace and underlay table counts, descriptors, worker processes
and RSS trends before and after the workload.

Helper epoch, reservation, tunnel generation and credentials stay the same for the
whole stable soak. On Windows, use `--wsl-distro` in place of `--lima-instance` and no
`caffeinate`. Fault injection runs separately and is never part of a stable soak.

#### J5 final fault and isolation acceptance

Rerun these integration scenarios on the final candidate. The J4.A–G tests cover the rest.

| Scenario | Required |
| --- | --- |
| Concurrent reserve of one IP | One hold granted |
| Egress IP changes | The route loses authorization per the monitoring contract |
| Helper crash | No direct fallback |
| Controller crash | Listeners stop; the hold is kept |
| Kernel reboot | Release only with valid recovery proof |
| Entry fault | Double-hop traffic stops |
| Exit fault | No fallback to the entry |
| Retirement uncertain | Hold kept |
| Journal corruption | New authorization refused |
| Maintenance pending | No reservation for the target runtime |
| Recovery budget exhausted | No retry beyond the budget |
| Release during a download | Generation retirement confirmed |
| Final cleanup | No test resource left |

Test egress collisions with controlled fixtures and authorized test peers; a provider's
NAT is not under test control. Live mixed topology needs three VPN configs, and four or
eight tunnels need four or eight (`scripts/soak/multi-tunnel-smoke.py`). Fake backends
and local peers regress capacity but never replace live VPN acceptance.

#### 2026-12-11 J5 at `bca243c`

Desktop app and lab CLI on the walkthrough's runtime; the journal and maintenance cases used throwaway authorities.

| Scenario | Result |
| --- | --- |
| Concurrent reserve | Partial: two reserves on one profile started together; one hold, the other `EGRESS_RESERVATION_HELD` 0.32 s later. Two profiles on one IP needs a third tunnel slot |
| Egress IP changes | Fixtures only: the drift tests passed three times at the RC |
| Helper crash | Not run: waits for the owner, as its orphaned hold is released only after a new kernel boot (`wsl --shutdown`) |
| Controller crash | Passed: listeners gone at once, hold kept, the new sidecar reported both `LISTENER_LOST` and started nothing |
| Kernel reboot | `BLOCKED_ENVIRONMENT`: `wsl --terminate` keeps the boot ID; a new boot needs `wsl --shutdown` |
| Entry fault | Passed: clients cut 2.44 s after `wg0 down`, then recovered |
| Exit fault | Passed: clients cut 5.13 s after; probes once a second saw only the reserved IP or a failure |
| Retirement uncertain | Passed: hold kept, `EGRESS_REVOCATION_UNCONFIRMED` |
| Journal corruption | Passed: `RESERVATION_JOURNAL_CORRUPT` on list and reserve |
| Maintenance pending | Passed: `create-lab` and `connect-tunnel` allowed, reserve refused with `RUNTIME_MAINTENANCE_PENDING` |
| Recovery budget exhausted | Passed: no fourth recovery, endpoints Faulted, hold kept |
| Release during a download | Passed: Disconnect refused while serving (`ENDPOINT_ACTIVE`); after Stop, Disconnect succeeded (not `uncertain`), 0 holds |
| Final cleanup | After the soaks |

- A copy of an existing authority returns `RESERVATION_AUTHORITY_MISMATCH`; a fresh one is needed for maintenance tests.
- Soak scripts are frozen from the RC clone with hashes, and the same copy sits in the runtime. A three-round wiring run passed before the 24-hour runs.
- Single-hop soak, first run: failed at round 96 of 720 (12:24). One ifconfig.co request through the CA tunnel stalled mid-exchange until curl's 30 s timeout; the tunnel's egress monitor stayed healthy and the JP request in that round matched. All other requests took at most 6.7 s.

#### 2026-12-08 J2 validation at `14a04e5`

The test controller and CLI used an isolated authority and the runtime used the same
network-agent source as `14a04e5`. The initial Linux race batch hit Go's overall
ten-minute test timeout. The completed cases and the subsequent split batches recorded
50 successful runs of each of 23 cases, with 400 additional passing subtests. Individual
case deadlines were preserved. The capacity microbenchmark had five samples per slot
configuration, median 191–205 ns per operation, and no slots left allocated after a run.

The Lima 6.8 kernel route test passed with real local WireGuard peers and race
instrumentation. The mixed Single-hop and Double-hop traffic and cleanup subtest took
11.17 seconds. The inventory was empty before and after.

The loopback controlled-origin fixture exercised real TLS requests and origin logs with
the new one-profile workload shape. All three verdicts passed for close, delay
and hold. The origin recorded 2.001 seconds for delay and 75.002 seconds for hold.
The fixture used a local SOCKS5 relay and simulated route metadata.

The disposable live Lima runtime served two Single-hop VPN profiles for a 180.23-second
smoke. All 12 public egress checks matched, with the same helper epoch, generations and
reservations. At the first and last of seven samples the helper had eight descriptors
and the shared controller had nine. The samples had two lab namespaces, two underlay
tables and zero leftover proxy workers. In the 12 successful helper dial traces,
the window wait reached 3,808.4 ms and TCP connect reached 266.0 ms.

Two live Double-hop attempts swapped the Entry and Exit roles of the two authorized
VPN configs. Both stopped before opening a listener because the Entry Cloudflare
verification source returned `HTTPS_NO_ANSWER`. Disconnect retired both test labs.

| J2 gate | Evidence |
| --- | --- |
| Single-hop capacity and fairness | Race fixtures and microbenchmark passed. Live saturation is open. |
| Single-hop 16:16 churn | Pending a strict controlled-origin run. |
| Single-hop 24:8 | Pending a strict controlled-origin run. |
| Double-hop profile capacity | Blocked at live route verification. |
| Double-hop churn | Blocked at live route verification. |
| Controlled-origin verification | Real TLS and lifecycle verified on loopback. The public route run needs an authorized origin and its logs. |
| CONNECT latency breakdown | Single-hop helper trace captured. Matching Double-hop and per-layer comparison are open. |
| Stream retirement and slot accounting | Release, monitor and capacity race fixtures passed. Live churn accounting is open. |
| Mixed-topology kernel regression | Passed on Lima with local WireGuard peers. |
| Live mixed-topology load | Requires a third authorized VPN configuration. |
| Resource stability | Short two-profile smoke passed. Long-run acceptance is open. |
| 24-hour Single-hop soak | Started with frozen scripts and binaries. Awaiting the full duration. |
| 24-hour Double-hop soak | Blocked at live route verification. |

### Fix run of 2026-12-09 (macOS and a disposable Lima guest)

The fixes listed in `docs/NEXT_MILESTONES.md`, "Findings: review of `e70f03f..db9ae5b`", uncommitted. The live run used a guest made for it, `egresslab-fix` (Ubuntu 24.04 arm64, kernel 6.8.0-147, Go 1.26.11, clock setup applied); `egresslab` and `egresslab-b` stayed stopped.

**Tests:**
- **macOS**, with a scratch HOME and data folder:
  - gofmt, and vet for linux, darwin and windows on both modules;
  - `-race` on both modules: controller 1415 passed including subtests, 1 skipped; network-agent 2035 passed;
  - desktop: 546 vitest tests in 29 files, svelte-check with 0 errors, the build, cargo fmt and clippy, 38 Rust unit tests and 4 window-permission tests;
  - scripts: 15 verifier, 17 installer and 208 soak tests.
- **Linux `-race` on the guest**, final tree: network-agent 2515 passed, 0 failed, 5 opt-in skips; controller 1423 passed.
- **Real-kernel cohorts** (`run-route-kernel-cohort.sh`, lima68-idle and lima68-loaded):
  - The first run failed `restricted_entry_worker` 10 of 10. The worker compared `readlink` of the inherited descriptor, which names a handle opened through `/run/netns` by its path, so it refused every Entry probe.
  - After the fstatfs and `NS_GET_NSTYPE` check, both cohorts passed 10 of 10: `restricted_entry_worker` p50 0.16 s idle and 0.25 s loaded, no namespace left.
- **Release:** `build-release.sh v0.3.0-fix.1209` ran in a scratch clone (`f856b24`, `db9ae5b` plus the tree). It predates the last fix (repeated IPC keys checked before decoding) and the tests added after the live run; the live run used this build.
  - Checksums matched.
  - `verify-release.py` accepted the 7 host and guest pairs and refused a wrong commit.

**Setup:**
- The runtime was installed with `install-runtime.py` from a root-owned directory. `inspect` read `activation_pending`, then `active` once the helper ran.
- The controller ran under a scratch HOME with a throwaway Keychain, a new authority and a scratch data folder. The real Keychain, authority and journal were not touched; the journal is still 182,753 bytes.
- The helper ran with route validation and traffic and two slots, at interface 6. `trust_runtime` over IPC read `online`; the stopped instances were listed `running: false` and not started.
- The driver was the sidecar over desktop IPC. IPs were logged only as salted hashes, and the credentials stayed in memory.

**IPC:**
- A repeated key in a body answered 400 for that request and the session went on: `BAD_JSON` on the control routes, `INVALID_REQUEST` on `/operations` and the recovery PUT.
- A repeated envelope key ended the session, as did a body followed by trailing data.
- `limit=501` answered `BAD_PAGE`; `limit=0` is outside the IPC allowlist (403).

**Single-hop, CA-28:**
- Import took 0.5 s and connect 7.6 to 8.1 s. The route was `ready` with one owner, and `/routes` carried no nonce or key.
- SOCKS5 and HTTP CONNECT exited at the held address, and `check_connection` matched on both endpoints.
- Refusals:
  - bad or missing credentials: SOCKS `0x01`, HTTP 407;
  - `4.ident.me` by name: reply 1; the pin and `1.1.1.1`: reply 2; IPv6: reply 8; UDP ASSOCIATE and BIND: reply 7;
  - an IPv4 address, sent as a name or as an address, connected.
- While served: rotation, endpoint delete and patch, and the recovery PUT answered `ENDPOINT_ACTIVE`; `delete_profile` answered `PROFILE_HAS_ENDPOINTS`.
- Listeners bound `127.0.0.1` only, and nothing listened on 8787.
- **Streams:** with two tunnel slots a profile gets 24 streams (8 reserved, 16 shared).
  - The 25th SOCKS stream and an HTTP CONNECT on the same profile (502) were refused while the 24 stayed open.
  - One freed slot admitted a new stream.
  - During a monitor check, new streams got `LAB_BUSY` for about 5 s.
- **Fault with recovery off** (`ip -n <lab> link set wg0 down`):
  - `degraded` and `attention` after about 19 s;
  - new streams refused (`AUTHORIZATION_DENIED`), the hold kept, nothing recovered within 60 s;
  - stop and disconnect left 0 holds, labs and namespaces.
- **Fault with recovery on** (same IP, 3 attempts):
  - the held stream closed first;
  - the route was replaced at +17 s at the same address in a new namespace, and the old hold was released;
  - events: `route_faulted`, `recover_profile` running twice, succeeded, `route_replaced`.
- **Sidecar SIGKILL while serving:** the new sidecar showed both endpoints `faulted`/`LISTENER_LOST` and opened no listener. Route and hold were intact, and a manual start served again.

**Double-hop, Entry CA-28 and Exit JP-34** (both of the second account's tunnels):
- Refused as expected:
  - `connect_profile`: `ROUTE_TOPOLOGY_UNSUPPORTED`;
  - an import without a role: refused;
  - a connect before staging: `STAGE_NOT_FOUND`.
- `connect_monitored_route` failed twice with `LAB_FAULTED`: first the Entry's `cloudflare_trace` (`HTTPS_NO_ANSWER`), then the Exit's. The third attempt passed in 9.1 s (`route_monitored`). This is the installed helper and probe pair's Entry probe over `--namespace-fd`.
- Traffic exited at the Exit's address.
- Recovery on:
  - an Exit fault was replaced at +19 s;
  - an Entry fault (the hop namespace's `wg0`) at +17 s;
  - a third fault at +13 s, all at the same address;
  - a fourth fault, after 3 of 3 attempts, ended both endpoints (`faulted`, listener closed) and kept the hold for Disconnect.
- Disconnect left 0 holds, labs, namespaces, WireGuard links and nft tables; `ip rule` was back to its 3 rules.

**Crash and reboot:**
- SIGKILL of the helper holding a Single-hop hold:
  - the socket and the hold stayed;
  - `egresslab-lab-recover` reported the orphan namespace and underlay table and changed nothing;
  - the endpoints read `ROUTE_LOST` and the route `unknown`/`RUNTIME_UNAVAILABLE`.
- A new epoch in the same boot (after removing the stale socket):
  - `CreateLab` was refused until recovery;
  - the app's disconnect and `release-egress` answered `INVALID_EGRESS_RELEASE`;
  - `recover-egress` answered `EGRESS_REVOCATION_UNCONFIRMED`;
  - a connect answered `EGRESS_RESERVATION_HELD`.
- After `limactl stop` and `start` (a new boot ID):
  - `recover-egress` released the hold, and a second one answered `EGRESS_RESERVATION_NOT_FOUND`;
  - a disconnect and a full lifecycle (connect 8.1 s, serve, disconnect) ended clean.

**Secrets:**
- What was checked: the two WireGuard private keys, the configs' base64 and the four endpoint passwords.
- Where: the data folder, the authority folder, the sidecar and driver logs, the guest's journal for the day, and `/etc/egresslab`, `/var/lib/egresslab`, `/run/egresslab` and `/tmp`.
- Result: none of them appeared. A positive control found the key in its own file.

**After the user's decisions and the Codex fixes:** a controller built from the tree (`0.3.0-fix.1209b`, darwin-arm64) with the guest's helper unchanged.
- Ten Double-hop connects (Entry CA-28, Exit JP-34), each followed by Disconnect: 10 of 10 succeeded.
  - The first took 27.7 s: the helper logged two faulted probes (15:35:47 and 15:35:58), and the third attempt passed. The others took 8.6 to 9.6 s.
  - Each connect held one address, and each Disconnect left none; at the end the guest had no lab namespace or nft table.
- The new release build was not made; the archives above predate these changes.

**Not run:**
- a 24 h soak;
- Windows and WSL;
- an upgrade with a held journal;
- a live webview (clipboard and focus);
- 32 streams across two profiles;
- nft or conntrack reads inside a lab (no process runs in a live lab namespace).

### Review, tests and a real run of `e70f03f..db9ae5b` (2026-12-09, macOS and Lima)

Findings are in `docs/NEXT_MILESTONES.md`, "Findings: review of `e70f03f..db9ae5b`". Nothing was changed in the tree at that point; the fixes followed the same day ("Fix run of 2026-12-09" above).

- **macOS 15.3.2, the CI steps:**
  - gofmt and `go vet` on all six targets, for both modules;
  - `go test -race -count=1 ./...` for both modules;
  - the acceptance-hook build and the controlled origin with `-race`;
  - Python 3.14: 205 soak tests and 6 + 8 release tests, with `-I -B`;
  - desktop: Prettier, `svelte-check` with the i18n check (1063 keys), 355 Vitest cases, `vite build`, the sidecar;
  - Rust: `cargo fmt`, clippy `-D warnings`, 26 tests.
  - All passed. On macOS the Linux-only tests do not run.
- **Lima `egresslab` (6.8.0-151, 2 vCPUs, Go 1.26.11):** `go test -race -count=1 -json ./...`.
  - Controller: 1369 tests passed (169 s).
  - Network agent: 2495 passed (104 s).
  - The five opt-in real-kernel tests skipped: `TestManagedRouteRealKernel`, `TestUDPCookiePortReuseRealKernel`, `TestManagedTunnelRegistryRealKernel`, `TestNetNSRollbackAfterAttachRealKernel`, `TestNetNSRetirementRealKernel`.
  - The kernel cohorts were not run: `egresslab` is not a disposable guest.
- **Real run, 10:20 to 10:25.**
  - **Setup:**
    - a `db9ae5b` controller (`457feb63`) as a desktop IPC version 2 sidecar, driven by a script on the real data folder, with the app not running;
    - runtime `egresslab` with helper `f2906eee`, interface 2 (unchanged since 2026-12-04);
    - profile C (`profile_8ac0406712275d35`, CA-28) and endpoint `proxy_ba8e8a7cdcaf0f93`;
    - recovery on (same IP, 3 attempts) for each run, then back off;
    - the fault was `ip -n <lab> link set wg0 down`.
  - The `db9ae5b` lab CLI read the journal (177,728 bytes, no hold) before the runs.
  - **Plain pass:**
    - Connect took 15.1 s and Start 1.0 s; Check Connection succeeded.
    - The route faulted about 16 s after the link went down.
    - The recovery released the hold and prepared a new one with the same address on attempt 1 of 3. It took 8.7 s and ended 24.7 s after the fault.
    - The endpoint read `degraded` right after publication and `ready` 15 s later.
    - Check Connection matched the earlier address.
    - Stop and Disconnect left no hold and no lab.
  - **Stop 2 s into the attempt:**
    - The stop took 2.5 s and the recovery read `interrupted` at `attempt` ("helperctl probe-egress-multi failed: signal: killed").
    - The attempt's lab was left with no hold, and the route read `attention` for 30 s.
    - Disconnect deleted the lab, and nothing was left.
    - This matches the kept decision and the 2026-12-04 run.
  - `egresslab-lab-recover` found nothing after either run.
  - The journal grew to 182,753 bytes (three holds, three releases); `state.json` was not written.
- **Not covered:** helper interfaces 3 to 6 and anything Double-hop. That needs `egresslab` reinstalled from this tree and both configs staged by role.

### Windows desktop two-hop walkthrough (2026-12-06)

- Ran the Windows Tauri build with a separate controller store, reservation directory and WebView
  data directory. A temporary interface-3 helper in the `egresslab-kernel` distro used a private
  kernel network namespace and two local WireGuard peers. The regular WSL helper stayed up.
- The desktop showed distinct entry and exit import dialogs when the test helper was online.
  The controller lab CLI staged both synthetic configs and connected the route. The desktop
  Topology view showed entry and exit nodes with the route needing attention. Disconnect succeeded
  from the profile card and the test helper reported an empty lab list afterward. The native picker
  was not part of the WebView walkthrough. File reading and role forwarding ran in the Rust and
  controller tests.
- An unconfigured profile refused Connect and Operations showed the failing stage. Created and renamed
  a profile, checked short and duplicate names, saved recovery with the same-IP option, created SOCKS5
  and HTTP CONNECT drafts, checked invalid and duplicate ports, verified that credentials open with
  the password masked, and cancelled an endpoint deletion. Navigated the overview, runtime, tunnel,
  traffic, IP and activity screens in the same app.
- Updated endpoint creation to prefer a profile the desktop can activate and to explain the limit
  when a double-hop profile is selected. Simplified the missing-config and disconnect messages and
  made the operation history identify the imported hop. The rebuilt app defaulted to the single-hop
  profile, explained the limit when the double-hop profile was selected, and displayed the new
  missing-config guidance. Serving traffic and public egress acceptance remain outside this run.
- Created both route types from **Routing profiles > New profile** in the Windows app. The
  **Route type** field defaults to Single hop and resets after Cancel. Verified the stored topology,
  renamed the double-hop profile, and checked both choices in Vietnamese after reloading.
- The create and edit forms now include the runtime preference, role-specific config imports and
  recovery policy. In the Windows test app, created a double-hop profile with a chosen runtime and
  recovery policy, reopened it, changed it to single hop and cleared the runtime preference.
  Cancelling a subsequent edit kept those saved settings. With a sealed lab owned by the fixture
  helper, the form locked the route and runtime controls, and desktop IPC returned
  `PROFILE_BOUND` for a route change. The two synthetic configs were staged through the lab CLI.

### Concurrent desktop IPC on Windows (2026-12-05)

- Build: `77fa388` plus the tree after the review fixes; sidecar sha256 `eee6f9d3`, no acceptance hook; helper `aab5c96d`. Driven through the app's IPC over CDP, window shown. The first build (`4f797dee`, before the fixes) gave the same figures.
- Head of line, 5 rounds each: `/runtime-targets` (375 to 550 ms with `Ubuntu-22.04` running), then 100 ms later `/health` and `/shell-snapshot` together. Before (sidecar `91843398`): `/health` 344 to 434 ms, the snapshot 350 to 441 ms. After: `/health` 4.6 to 5.3 ms, the snapshot 9.0 to 11.4 ms; `/health` alone 2.6 to 4.0 ms. The webview gets `{status, body}` only.
- Shell snapshot, 10 interleaved rounds: 8.7 ms median, the six reads together 12.0 ms (now side by side). On Endpoints, one `/shell-snapshot` per 15 s.
- Writes: a never-started endpoint created on the CA profile (201, on screen at the next read) and deleted (204, gone at the next poll); `state.json` byte-identical to the backup.
- Closing the window (2026-12-06, `4eea57c`): both processes exited, with the window shown or minimised. With log lines added, `shutdown` stopped the sidecar, once with 8 `/runtime-targets` in flight. To close the app from a script, send `WM_CLOSE` to the window titled `EgressLab`: while it is minimised, `Process.CloseMainWindow()` picks the `Tao Thread Event Target` window, and once that is gone the app never exits.
- Tests: Rust 24 on Windows, macOS not run (CI runs it); the three tests that were Unix-only are now cross-platform; Go Windows 807 pass, 0 fail, 1 skip (symlink); WSL `-race` 804 pass, 0 fail, 0 skip and tagged 265, no race; the overlap test with a running collector 20 times under `-race`, 120 pass; frontend 304. Mutants caught: no Rust in-flight cap, retiring any session, the old retire order, no GET/change split in Go, a credentials read run as a plain GET, no wait at EOF, no Go cap.

### Batch 4 section 9 run on Windows (2026-12-05)

- Build: `215885a` plus the uncommitted tree; sidecar sha256 `eb2f808c068af5df`, the same after the app restart; helper `aab5c96d` (`b05085b-dirty`). Driven through the app's IPC over CDP. Evidence records exits as hashes only.
- **Without faults, `Ubuntu-22.04`, the real profiles:** CA-FREE-29 served `xxx` (SOCKS5) and `acc-http-ca` (HTTP CONNECT) on one hold; JP-FREE-20 served `acc-socks-jp` (SOCKS5).
  - Two distinct exits, each different from the direct address. SOCKS5 (`socks5h`) and HTTP CONNECT by name, with 5 MB downloads. A wrong password was refused, and `check_connection` passed on all three.
  - Stop All left both routes ready with their holds. An app restart read `LISTENER_LOST`, cleared the served record and restarted the counters at zero.
  - Every screen matched the controller's reads. The Operations last-row border and the stale-route `error_code` fix were seen in the app. The helper log had no errors, and the journal matched the routes.
- **With faults, on `egresslab-test`:** its own machine-id, runtime `runtime_9d31457f…` and vault. The test profiles were staged with the same WireGuard configs while the real profiles were disconnected and `Ubuntu-22.04`'s helper was stopped, since the distros share the root netns.
  - Each fault was `ip -n <lab> link set wg0 down`, after a target check: `Ubuntu-22.04` idle, the lab named by `/routes`, and the distro's labs exactly the expected ones. Durations compare the fault time on the WSL clock with events on the Windows clock (about ±2 s).
  - **Under a download:** the helper detected the fault in 3 to 4 s (traffic window: configuration drifted) and ended the download's stream. A client whose stream opened around the fault got no reply and ended at detection; clients after it were refused. The route was replaced in about 18 s on a new hold with the same exit. On the new hold, SOCKS5 clients by name passed, and HTTP CONNECT passed by name, with a wrong password refused and a 2 MB download. The journal had one hold. One client by name had timed out (curl 28) about 9 s before the fault; cause not known.
  - **Stop 3.5 s into the attempt:** the stop cut off the attempt's probe. The endpoints stopped and the recovery read `interrupted`. The attempt's lab stayed (`tunnel_configured`, no hold); the route read `unknown LAB_BUSY` for about 2 s, then `attention`, and the lab was still there after 20 s. Connect was refused twice with `LAB_EXISTS`. Disconnect deleted only that lab, and Connect then worked. A stop that cut off the attempt's first helper call, before CreateLab, left no lab or hold.
  - **App restart:** both endpoints read `LISTENER_LOST`, the record was cleared, and the route stayed.
  - **Recovery of A while B (JP config) served on the same helper:** B's 30 MB download across the fault finished in full, and 42 of 42 clients by name passed. B's hold, lab and generation were unchanged, and its monitor stayed healthy throughout. A recovered in about 46 s (finding in `docs/NEXT_MILESTONES.md`).
  - No reservation clock refusal in any run.
- **Stop All past a slow listener** (`egresslab-test`, test profile A with two endpoints, three runs): the app ran an acceptance build of the sidecar (`-tags acceptancelinger`, sha256 `f1e6a4b7…`). `EGRESSLAB_ACCEPTANCE_LINGER` held one listener for 15 s after its clients ended, with its `done` and serving lock, as a slow client would; only its active-connection count read 0 meanwhile (a real slow client counts). Build it with `GOFLAGS=-tags=acceptancelinger EGRESSLAB_ACCEPTANCE_BUILD=1`.
  - The open client on the slow endpoint was cut at once. Both ports refused new connections at once, and the other endpoint read `stopped`.
  - The stop returned after its 10 s wait: `uncertain`, `STATE_UNCERTAIN`, naming only the slow endpoint. That endpoint read `stopping` until its listener ended, then `stopped`. Disconnect meanwhile was refused (`ENDPOINT_ACTIVE`).
  - A start during the post-operation reconcile got `OPERATION_ACTIVE`. The first start accepted after it (about 1.3 s after the stop returned, while the slow listener still ended) started only the stopped endpoint and read `succeeded` (finding in `docs/NEXT_MILESTONES.md`). A start after the slow listener ended served both.
- **After:** 0 holds, and no lab, table or link in either distro. The test endpoints and profiles are deleted, the test runtime untrusted, and `egresslab-test` unregistered. Helper A runs again (`app-20261205-close`), and the app runs a normal build again (no hook code in its sidecar). App state matches the backup taken before the acceptance, except the real bindings' `updated_at`.
- **Checks after the run** (same tree, code-only hash unchanged): Windows tests, controller 1096 pass, 0 fail, 1 skip, and network-agent 1579 pass, 0 fail, 2 skip (symlinks, Windows path and permission semantics); vet for 3 OSes. WSL `-race`: controller 1100 pass, 0 fail, 0 skip; the changed `desktop` tests 10x, 370 pass; network-agent 1887 pass, 0 fail, 1 skip (the real-kernel test); no race. Frontend: 276 tests, svelte-check (727 keys), Prettier, build.

### Observability and diagnostics, Batch 4, on Windows (2026-12-04 and 05)

- Built on Windows from the Batch 4 plan; committed as `f78c8a7` (controller, screens) and `df98d91` (screens' review fixes). Design: "Observability and diagnostics, Batch 4" in `docs/ARCHITECTURE.md`. Nothing real touched.
- **Tests:** `telemetry` (rates, collector spacing, range slots, the largest range fits the IPC reply, a short listener keeps its bytes in a day); `desktop` (seven routes and refusals, event ring bound and `truncated`, the largest event read fits the IPC reply, events against the last readable snapshot, no `null` in any reply, Batch 3 items such as `TestConnectKeepsTheRecoveryLock`).
- **Reviews:** agy on the controller (3 medium, 4 low), an independent agent on the screens (13), all fixed, listed in `docs/NEXT_MILESTONES.md`.
- **Checks:** Go gofmt, vet (3 OSes), test; WSL `-race` of `desktop`, `telemetry`; `npm run check` (0 errors, 717 keys), build; Edge with a stubbed IPC, en/vi, light/dark, stale, empty and failing reads, controller restart.
- **Real run:** see "Batch 4 section 9 run on Windows" above.

### Comments thinned across the project (2026-12-04 and 05)

- Committed as `c908033` (340 files, -2541/+1267 lines): Go, scripts, Rust sidecar, CI. A comment stays only for why, a limit, a format, a security reason or which lock the caller holds.
- Go verified comment-only (tokens without comments and build directives match the baseline); the one other change in that commit is the telemetry first-sample fix and its test.

### Trust form: only targets whose helper answers (2026-12-04)

- On `a2cc39f`, uncommitted. Windows; helper of run `app-20261204-iface` kept running; nothing trusted.
- Trigger: trusting `egresslab-kernel` (a test distribution with no helper) failed at "Read the helper identity".
- **Controller:** `labruntime.Target.helper`. `GET /runtime-targets` asks each running target's helper at once (`HelperInfo`) for at most 3 s; no answer reads `false`. A stopped target is not asked: asking would start it, and nothing starts the helper with it (no systemd unit yet; `docs/PRIVILEGED-HELPER.md`). `helperAnswers` treats an empty name as `false` (an empty WSL name runs, and starts, the default distribution).
- **Frontend:** stopped or helperless targets disabled with a hint (`limactl start`, start the helper, install it); a running target picked before a stopped one.
- **Behaviour change:** a stopped WSL distribution is no longer choosable.
- **Cost:** `/runtime-targets` can hold the controller's single request slot for 8 s (5 s list + 3 s helpers), was 5 s; measured 0.6-1.1 s. A helper answering after 3 s reads `no helper` until Refresh; an older helper costs two runs.
- **Checks:** Go gofmt, vet, test; WSL `-race` of `desktop`, `labruntime` (target tests 10x after the review fixes); `npm run check`, build; browser with stubbed target lists. Before the review fixes only: the full `go test ./...`, the `GOOS=linux`/`darwin` vets and the real IPC against the live targets (the fixes change nothing for a named target). A reply without `helper` (older sidecar under a newer page, e.g. HMR) reads `INVALID_RESPONSE` `$.items[0].helper: expected boolean`.
- **Not run:** the real app with the change.

### Review of Batch 3 on Windows (2026-12-04)

- On `e70f03f` (Batch 3: `e991679`, `7824895`, `d199fe2`, `e70f03f`); fixes committed as `a2cc39f`. Windows, WSL for unit tests only; nothing real touched.
- Reviewers: agy (read-only, `--mode plan`), two agents (app/Rust/schemas vs Go JSON; recovery moved into `labops` vs the CLI's old code), a separate controller pass. Codex not run: its config names the model that failed on 2026-12-01 (unavailable to a ChatGPT account); the config is the owner's to change.
- `serve-endpoint -recover` behaves as before, except `WatchRoute` starts a new ticker per watch (first read after a recovery up to 5 s later).
- **Fixed, controller:**
  - **Deleting a served endpoint:** the other process's listener kept its port refusing CONNECTs, and the port could be reused. `Store.DeleteEndpoint` now takes the serving lock before the store's and refuses `CONFLICT` (`ErrEndpointServed`). **Behaviour change:** the HTTP API and app answer `409 CONFLICT`. A listener rechecks the stored endpoint once it holds the serving lock (a deletion takes it first, a listener or rotation after the credentials lock). Cost: a deletion waits up to 2 s before refusing, holding the app's registry lock. Two CLI tests now remove the endpoint from `state.json` by hand (`removeStoredEndpoint`).
  - Connect and Import config recheck for a served endpoint under the gate (`refuseServed`), since `Submit` admits before taking the slot.
  - **Still open:** Connect and Import do not take `recover-<id>.lock` (Disconnect, Unbind, Delete do), so a connect beside a lab CLI `serve-endpoint -recover` of the same profile is not refused. Predates Batch 3.
  - An uncleared `served-endpoints.json` at startup reports `LISTENER_LOST` (was `stopped`) and is read again next start.
  - `endpoint-status` during a second recovery shows the last route's hold.
  - `writeJSONFile` syncs the folder (`control.SyncStateDir`) for the desktop's JSON files; on Linux/macOS a crash could undo the replace. Windows has no folder sync.
- **Fixed, app:** Delete disabled during an operation on the endpoint or a start of its profile; credentials disabled during a rotation; `settling` counts settles; the Recovery dialog opens only on a policy read from the controller (it could save defaults over the stored one).
- **Checks:** Windows gofmt, vet (3 OSes), test; WSL `-race ./...` after the fixes; `npm run check`, build; undoing each of the five main controller fixes fails its new test.
- **Logged:** `countStream` in `ListenProxy` is untested. One WSL `go test -race ./...` failed in `egresslab-controller-lab` with the name lost (log kept 40 lines); later runs passed.
- **Not run:** the Tauri window; `cargo test` (no MSVC linker; Rust unchanged); a real runtime.

### Batch 3 review fixes: stop, drain and recorded recovery (2026-12-04)

- On `7824895`; committed as `d199fe2`. Nothing real touched except the approved real run below.
- **Stop All:** `stop_profile_endpoints` returned at the first slow listener, leaving the rest served. Now `signalStop` to all, one deadline (`stopAll`); a late listener is `STATE_UNCERTAIN` naming it. Steps `check_profile`, `stop_listener`, `stopped`, once.
- **Stop vs a recovery's gate:** `SignalStop` runs before waiting for the gate (endpoints read `stopping`, refuse new clients, end clients); when the profile's last listener leaves, its supervisor is cancelled, ending a recovery phase that holds the gate. A stop leaving other endpoints served does not cancel the recovery.
  - **Kept (owner's decision):** a cancelled phase cancels its in-flight helper call, which may have committed. Letting it finish would change `labops.Recovery`, shared with the lab CLI.
- **Drain:** each route has `labops.RouteClients`; joining fails once the route is closed; a suspend closes the profile's routes under the registry lock; the drain cancels joined clients, then waits up to `drainWait`.
- **Unrecorded recovery:** release and each attempt run only once their step is written; a refused phase ends `failed` with `OPERATION_STORE_UNAVAILABLE`.
- Lessons: `select` between an ended listener and a passed deadline picks randomly, so `stopAll` checks the listener first. A stop must wait for the supervisor it cancelled even if the listener already left the registry (it holds `recover-<id>.lock`): the registry remembers each ended listener's profile, and `claim` does not clear it.
- **Checks:** `go vet` (3 OSes), `go test -race ./...`; each fix undone in a scratch copy fails its test.
- **Real run on Lima (18:06 to 18:12):** sidecar over desktop IPC by a script on the real data folder, app not running; runtime `egresslab`, helper `f2906eee`; profile C (`profile_8ac0406712275d35`, CA-28), endpoint `proxy_ba8e8a7cdcaf0f93`; recovery on (same IP, 3 attempts) per run, then off. Fault: `ip -n <ns> link set wg0 down` (no process in the lab); recovery began about 16.5 s later.
  - Stop 2.07 s into `attempt` (done in 2.14 s): `interrupted` at `attempt`, killed `probe-egress-multi` (`STATE_UNCERTAIN: PermitMultiProbeV2 result uncertain`). Left: the attempt's new lab (`tunnel_configured`), no hold, route `attention`. Disconnect deleted it in 0.63 s.
  - Stop at the start of `release` (0.11 s): `interrupted` at `release` (`context canceled`). Left: the faulted hold and its lab. Disconnect released the hold (generation retired) and deleted the lab in 0.82 s.
  - After each: nothing left (also 30 s later), nothing for `egresslab-lab-recover`.
  - Lesson: after `connect_profile` succeeds the slot stays busy about 0.25 s (`OPERATION_ACTIVE`); scripts must wait for it.
  - **Not seen:** a stop during the release call itself or during the reserve (outcome unknown).
  - Real data changed: `profile-recovery.json` created (C: off, same IP, 3); journal 172711 to 177728 bytes; `desktop-operations.json` gained the operations. Helper still running, no hold.

### Proxy integration Batch 3 in the desktop app (2026-12-04)

- On `d0ddc36`; committed as `e991679`. macOS only; nothing real touched. All remaining proxy integration in one batch; design in "Proxy integration, Batch 3" in `docs/ARCHITECTURE.md`.
- **Checks:** Go gofmt, vet, `-race` (2x); `yarn run check`, build, `build:sidecar`; CI's soak tests now run as `python3 -I -B`. Mutations: reading the profile before the binding lock in `newLab`, or a rotation without the serving lock, fail tests.
- **Desktop IPC with the built sidecar** (scratch `EGRESSLAB_DATA_DIR` and `HOME`, so the reservation root is not the real one): `DELETE /profiles/{id}` refused (`IPC_OPERATION_DENIED`); `delete_profile` refused with an endpoint (`PROFILE_HAS_ENDPOINTS`), then succeeded with its policy removed; `check_connection` on a stopped endpoint `ENDPOINT_NOT_SERVED`; `start_profile_endpoints` unbound `PROFILE_NOT_BOUND`; a stale `served-endpoints.json` read `LISTENER_LOST` and was cleared. Fixed: a rotation with no key read `uncertain` (`INTERNAL`); the key is now read first (`KEYS_UNAVAILABLE`, `failed`).
- Fixed in the browser: the Recovery dialog threw `locked is not defined` (a `{@const}` in the body is not visible to the footer snippet, and `svelte-check` did not report it); now `$derived`.
- **agy review (17 findings) and a second pass, fixed:**
  - An empty recovery passed nil to `Recovery.Run`, a panic ending the controller; the supervisor returns on an empty or cancelled recovery.
  - `countStream` hid `Done()`, `ReadEndedByFin()` and `Exited()` from the relay and resolver; kept, pinned by `TestCountedStreamKeepsItsEnd`.
  - Ending a profile did not hold the operation gate, so an endpoint mid-start served on with no supervisor; clients are refused at once and the stop waits for the gate; the recovery lock is given up under the gate.
  - An ended listener frees its claim last; a stop waits for every running supervisor of its profile whose last endpoint left.
  - A tracked recovery's end makes the next round read routes (endpoints read `degraded` and buttons waited up to 30 s).
  - App: Connect disabled while an endpoint of the profile is served; Delete enabled only with bindings and endpoints read and no lab or hold seen; Rotate follows endpoint state; a disabled policy saves whatever the attempts field holds.
  - `TestAnEndedListenerLeavesBeforeItsClaim` fails with its fix undone only with a 20 ms delay injected: it guards the order loosely.
  - **Open (logged):** rotation operations stay in memory, because an older controller refuses `endpoint_id` in the history.
  - The Rust test `manages_profiles_and_refuses_activation` (`src-tauri/src/controller.rs`) expects `403 IPC_OPERATION_DENIED` for `DELETE /profiles/{id}`.
- **Hardcoded values removed:** every wire value the app sends or accepts comes from one named object; Go constants in `control` (protocols, `ValidProxyProtocol`, listen host, port range, name lengths, `control.ProfileUnconfigured`), observed runtime statuses in `desktop/runtime.go`, HTTP API error codes in one block in `control/api.go`; Rust constants in `controller.rs` and `wireguard_import.rs` (`cargo fmt --check`, `cargo clippy --locked --all-targets -- -D warnings`, `cargo test --locked` under a scratch `HOME`). `endpoint-status` carries `listen_host`, so the app no longer assumes `127.0.0.1`; the app's decoder requires it (it only talks to the sidecar built with it). Kept literal: component props, i18n keys, step names, fixtures, loopback checks, the legacy agent's statuses (`agent_client.go`, `/agents`). agy found no constant differing from its literal.
- **Not run:** a real runtime, fault, recovery or endpoint, the connection check against the internet, the Tauri window.

### Proxy endpoint manager in the desktop app (2026-12-04)

- On `8be6dcc`, uncommitted. macOS only; nothing real touched.
- **Serve path moved into `labops`:** `LookupEndpoint`, `ReadEndpointRoute`, `ReadEndpointPlan`, `RequirePreparingHelper`, `RequirePreparedLease`, `EndpointLive`, `ListenProxy` (returns a listener). Bodies compared after normalizing names; CLI tests pass.
  - **Untested (logged in `docs/NEXT_MILESTONES.md`):** the hold's helper epoch in `ReadEndpointPlan`, empty credentials in `ListenProxy`, the trust re-read on each CONNECT.
- **Controller:** endpoint registry, `start_endpoint`, `stop_endpoint`, `GET /endpoint-status`, `GET /endpoints/{id}/credentials` (no-store), guarded `DELETE /endpoints/{id}`; Disconnect and Unbind refuse a served endpoint's profile. The password is never in the status.
- **Invariant:** an older controller decodes `desktop-operations.json` with `DisallowUnknownFields`, so an `endpoint_id` there would break every operation. Endpoint operations are kept in memory only (`TestEndpointOperationsAreNeverWritten`) and trimmed on their own count.
- **agy review (7 findings) fixed:** the preparing-helper read and the busy-lease wait each get their own bound, as in the CLI; delete and start serialize on the registry lock (`whileIdle`); an unreadable store still carries `observed_at` and lists starting or served endpoints (it caused a 150 s settle with every button disabled); a deleted-after-claim endpoint keeps its claimed metadata; startup reads wait for the endpoint view. The credentials read is bounded at 5 s (`503 KEYS_UNAVAILABLE`), below the supervisor's 15 s, which restarts the controller and drops every listener.
  - **Gap:** the per-read bound fix has no test (`docs/NEXT_MILESTONES.md`). Frontend fixes not re-checked in the browser.
- **Checks:** Go vet (3 OSes), test, `-race` for `desktop`, `labops`, `control`; `yarn run check`, build; browser with an IPC stub (start/stop, credentials dialog, refusals, faults, `STATE_UNAVAILABLE`, `KEYS_UNAVAILABLE`, Vietnamese).
- **Not run:** a real runtime or endpoint, the Tauri window.

### WireGuard import in the desktop app (2026-12-04)

- On `8be6dcc` with the endpoint manager, uncommitted. macOS and the `egresslab` Lima VM (tests in a temp dir). Design: a new signed helper operation and a native picker in Rust.
- **Helper (interface 2):** `StageWireGuardConfigV1`, config in the request frame, its SHA-256 in the signed intent. It takes the profile's guard, refuses while the profile has a lab or the runtime is closing, then consumes the capability and stages. A refused config answers `CONFIG_INVALID` and keeps the previous stage. `helperctl stage-config PROFILE_ID` reads `{capability, config}` on stdin. An older helper or helperctl reads as `OPERATION_DISABLED`. Stage, lifecycle and probe intents refuse a `config_sha256`.
- **Controller:** `MintStageConfig` (CreateLab policy plus config size and digest; a golden vector pins the signed bytes), `labops.Session.StageConfig` (binding lock, trusted runtime, interface 2, no lab), desktop `import_wireguard` (`validate` checks the profile and helper key in Connect's order, then `stage_config`). The config stays in memory and is cleared; never in `desktop-operations.json`, a log or an error. The IPC scanner buffer is allocated at full size and each line and request body is cleared once answered; the helper clears the config on every return.
  - **Open (logged):** the Rust supervisor's encoded request and the Go decoders' own copies are not cleared.
- **Desktop:** Rust `import_wireguard_config` opens the native picker, checks the file type first (a FIFO named `.conf` would hang and lock every mutation), reads at most 16 KiB of a regular file and sends the operation itself, so the file never reaches the webview. Import config is disabled beside a served endpoint.
- **Checks:** VM `-race` for `helperipc`, `helperauth`, `agent`, `egresslab-helperctl`, `egresslab-helper`; macOS Go test, vet (3 OSes); Rust 15 tests (the largest import passes the supervisor's 32 KiB limit), `cargo clippy -D warnings`; `yarn run check`, build. All 6 agy findings fixed; the screen change was not re-checked in the browser.
- **Installed in Lima `egresslab`** (13:12, to test import from the app):
  - Before: no hold, lab or namespace. The helper of run `app-6283cdc-fix-20261204` was stopped and its lock released; `vault-revoke profile_25e63e05bc074f5d` removed profile D's stage (C, `profile_8ac0406712275d35`, kept its own).
  - Built into `build/runtime/wgimport-20261204` (helper `f2906eee`, helperctl `d217fe0f`), installed with `wsl-root.sh install`; the `799aad78` set kept in `/root/egresslab-bin-backup-799aad78`. Helper under runner lock `app-wgimport-20261204`, 2 slots, log `/root/egresslab-app-wgimport-20261204.log`; `helper-interface` reads 2.
  - `egresslab-b` not reinstalled (`799aad78`, interface 1, under `app-6283cdc-fix-20261204`); untrusted with `egresslab-controller-lab -approve untrust-runtime` (no binding, hold or lab); its helper still runs.
- **App run:** D's Connect failed at `read_stage` with `STAGE_NOT_FOUND` (expected); `import_wireguard` succeeded; Connect reached `route_ready`; Disconnect succeeded. A trust of a nonexistent Lima instance failed at `read_helper` with `RUNTIME_UNAVAILABLE`.
- **Open:** WSL still needs reinstalling with this build (the owner does it).

### Untrust in the desktop app (2026-12-04)

- On `5891418`, uncommitted. macOS only; no runtime call.
- **Controller:** `untrust_runtime` (runtime ID only). Admission and `check_runtime` refuse an untrusted or bound runtime (`RUNTIME_IN_USE`) and a runtime owning anything in the journal (`RUNTIME_RESERVATION_HELD`, whose text names the lab CLI's `list-reservations`, `release-egress`, `recover-egress`, since no bound profile owns such a hold). The mutating step, last, calls `labops.UntrustUnusedRuntime`, which rechecks bindings under the runtime state's lock; it builds no runtime provider (a WSL runtime on a Mac could otherwise not be removed). The CLI's `untrust-runtime` is unchanged and still drops bindings.
- **Frontend:** Untrust on unbound runtimes, confirmation, refusal and unfinished-untrust banners shown separately. `EGRESS_RESERVATION_HELD` now says to disconnect the profile holding the IP first.
- **Checks:** Go vet (3 OSes), test, `-race`; `yarn run check`, build; browser with an IPC stub. `cargo test` not run (no Rust change; its build would replace the sidecar under the running app).
- **Logged, not fixed:** a narrow race with a concurrent lab CLI `reserve-egress` (`docs/NEXT_MILESTONES.md`).
- **Not run:** an untrust from the real app, the Tauri window.

### Review list of 2026-12-04

- On `5891418`, uncommitted. macOS only; nothing ran in a runtime.
- `TestServeReclaimsStalledHandshake` now calls `requireUnprivileged` (`Serve` refuses UID 0, and a `wsl --import` distribution runs as root by default). Not run as root here.
- **SOCKS5 IPv4 literal sent as a name** (`ATYP=3`): it went to DoH, which has no answer. A name that parses as an address is now dialed as one, after the port checks and through the `ATYP=1` dial policy; an IPv6 one (including `::ffff:` form) gets "address type not supported" as `ATYP=4`. Leading-zero and trailing-dot address forms (not addresses to `netip.ParseAddr`) are refused before any query, since no TLD is all digits. Documented in "Isolated DNS for domain names" (`docs/PRIVILEGED-HELPER.md`) and `docs/ARCHITECTURE.md`.
- README quickstart: `scripts/build-release.sh` ships no desktop app, so the step gives the two HTTP calls (checked against a scratch controller); profile and endpoint come before staging the config.
- **CI:** added the 182 soak tests (`python3 -I -B -m unittest discover`, Python 3.12, stdlib only), the controlled origin's `gofmt`, `go vet`, `go test`, `yarn build`, and the Rust job on `windows-latest`. That job runs its steps in bash: PowerShell split `rustfmt,clippy` and checked only the last exit code. The Windows job was not run.
- `release.yml`: the version has no default (was `v0.3.0-alpha.4`).
- **Keychain:** on a scratch keychain, the item's `decrypt` access trusts only `/usr/bin/security` with `don't-require-password`, so another process can read it with `find-generic-password -w` with no dialog. Documented in "Controller and runtimes" (`docs/PRIVILEGED-HELPER.md`). The real key was not read.

### Trust form: detected runtime and its targets (2026-12-04)

- On `5891418`, uncommitted. macOS only; only `limactl list` ran; nothing trusted.
- Cause of an `INVALID_REQUEST · HTTP 400` on trust: the form defaulted to `wsl` on the Mac, and `labruntime.New("wsl")` fails off Windows.
- **Controller:** `labruntime.ListTargets` (`limactl list --format '{{.Name}} {{.Status}}'`; `wsl.exe --list --quiet` and `--list --running --quiet`, UTF-8 or UTF-16LE, with or without BOM) and `GET /api/v1/runtime-targets` on the IPC allowlist. Hard 5 s bound: the reply goes out even if the list ignores its context; `limactl` and `wsl.exe` get a 1 s `WaitDelay`. A non-zero exit of `wsl.exe --list --quiet` is a failure (the form takes a typed name); only the running list's non-zero exit means none running. Reads never run two at once.
- **Frontend:** the detected provider and its untrusted targets; a stopped Lima instance shows `limactl start NAME` ("then refresh"; the list is not polled) and cannot be trusted; a typed name only when the list cannot be read. Names match in any case (WSL and the Mac's disk ignore case). `operations.step.untrusted` stays for untrusts recorded by the earlier build.
- **Checks:** Go vet (3 OSes), test, `-race`; real IPC (with `limactl` off the `PATH`: `RUNTIME_TARGETS_UNAVAILABLE`); `yarn run check`, build; browser with an IPC stub. Five agy findings fixed.
- **Not run:** `wsl.exe` (no Windows there); the real app.

### Review of `ab5f0cb`: one route read, one owner, unbind (2026-12-04)

- On `ab5f0cb`, fixes uncommitted. macOS only; nothing real touched. The "not now" items are in `docs/NEXT_MILESTONES.md`.
- `Refresh` reconciles in full (journal, runtime state, labs, leases).
- **Ready needs one owner:** the trusted helper (`RequireSigningRuntime`), the same helper epoch and namespace in binding, hold and answering helper, the hold's key equal to the runtime's pinned key, and a lease for the journal's authority ID (`TestReadyNeedsOneOwner`, 14 cases each reading `attention`).
- `GET /routes` replaced `/managed-tunnels`, `/reservations`, `/lease-status` (the old paths are denied on the IPC).
- `unbind_profile`: recovery lock and listener checks, trusted helper, no hold, then `labops.UnbindProfile`.
- **Frontend:** routes count as read only with an `observed_at`, no error code and at most 90 s old; Unbind on a bound `disconnected` profile; a bound profile connects only through its binding's runtime.
- **Checks:** Go vet (3 OSes), test; `yarn run check`, build; browser with an IPC stub.
- `yarn build` replaces the frontend that `yarn tauri:dev` embeds; a running app with an older sidecar must be restarted.
- **Not run:** a real runtime, the Tauri window, an unbind of a real profile (it changes `runtimes.json`; requires the owner's explicit OK).

### Review of `6283cdc`: helper interface, route refresh and operation follow-up (2026-12-04)

- On `6283cdc`, fixes uncommitted. macOS only. Nine findings, all fixed.
- **Old controllers could not read a new helper:** controllers before the interface level (alpha.5 included) decode `helperctl`'s output with `DisallowUnknownFields`, so the new `interface` key made the runtime unreachable to them (cleanup with an old lab CLI included). It is the only field added to an existing helper reply between `f0ce61f` (alpha.5) and `6283cdc`.
  - `helperctl helper-info` prints the old shape again; `helperctl helper-interface` prints it with the level. The helper's IPC reply is unchanged.
  - The controller asks `helper-interface` and falls back to `helper-info` only on helperctl's usage reply (`INVALID_REQUEST`); such a helper is level 0. An interim helperctl (between `b05085b` and this change) reports its level in `helper-info`, so the WSL runtime still reads level 1.
- `readHelper` stops at `HelperInfo` below `control.LabHelperInterface` (routes `unknown`, `HELPER_INCOMPATIBLE`); `CodeHelperOutdated` became `CodeHelperIncompatible` (in `definite`).
- `RefreshRoutes` skips a read only after a reconcile with no error code, every runtime online and the read's age in `[0, 5 s)`.
- **Frontend:** the settle ends early only on a failed read of the kind it waits on; follow backs off 1.5, 3, 6, 12 s, then hands over to the 15 s poll; startup polling stops once both reads carry `observed_at` (at most 30 s) and re-reads failed operations; a list read started before a submit is not applied; a failed poll does not follow. Three of these came from an agy review and were verified against the fix undone.
- **Checks:** macOS Go vet, test (controller, network agent), `GOOS=linux go vet` (helper Linux-only tests not run; helper unchanged); `yarn run check`, build; browser runs.
- **Installed in both Lima instances** (09:11): before, no hold, helper, socket, lock, namespace or table. Built into `build/runtime/6283cdc-fix` (helper `799aad78`, helperctl `5ff384e0`), installed with `wsl-root.sh install`; alpha.5 set (helper `e99abec9`) kept in `/root/egresslab-bin-backup-e99abec9`. Helpers under runner lock `app-6283cdc-fix-20261204`, 2 slots, log `/root/egresslab-app-6283cdc-fix-20261204.log`. **To stop:** `wsl-root.sh stop-helper`, then `unlock` with that run ID. The alpha.5 lab CLI still read both without error.
  - A sidecar built before these fixes reads the level from `helper-info` and sees the runtimes as incompatible until the app is restarted (`yarn tauri:dev` rebuilds the sidecar).
- After the restart (09:14) a connect on `egresslab` reached a healthy monitor (the first two probes answered `EVIDENCE_UNAVAILABLE` from `cloudflare_trace`, common right after a connect); afterwards nothing left, 4 operations completed.
- **Not run:** the WSL runtime.

### Desktop Batch 2: shared engine, operations and the app screens (2026-12-03)

- Plan sections 2 to 11, on `79a9aa4` plus uncommitted work. Design: "Shared engine and desktop operations" in `docs/ARCHITECTURE.md`.
- **`79a9aa4` contains a mutant:** in `operations.go`, `Submit` checks `if false {` instead of `if m.active {`, so that commit admits a second operation while one runs. The working tree is right.
- `vault-stage` now parses and checks compatibility before it encrypts and saves (`WireGuardConfigVault.StageManagedFile`): `AllowedIPs = 10.0.0.0/8` is refused naming `0.0.0.0/0` (not the key), and the earlier stage is kept.
- **`-desktop` smoke run** over stdin IPC (temporary data dir, `APPDATA` pointed at an empty folder so the reservation root is not the real authority): reads answer `{"items": []}` before the startup reconcile, then `observed_at` and an error code; `PATCH /profiles/{id}` renames (taken name `409`), unknown field `400`, invalid ID and `/snapshot` `IPC_OPERATION_DENIED`; operations refused in under 50 ms; nothing created in `APPDATA`.
- **First Tauri open on Windows** (2026-12-03 23:39): no helper was running in WSL, so the runtime read `unreachable`, profiles `unknown` with `RUNTIME_UNAVAILABLE`, nothing reserved. Fixed: only an `attention` route marks a lifecycle step failed.
- **Real connects from the Tauri app, Windows and WSL** (2026-12-03 23:57 to 12-04 07:50, approved; real data dir and authority; the Mac uses other WireGuard keys):
  - Before: `wsl-root.sh precheck` clean, no clock step over 50 ms in 40 s; helper from a copy of `scripts/soak/wsl-root.sh` under its own runner lock, 2 slots.
  - CA-FREE-29's first connect failed at `confirm_lease` with `INVALID_REQUEST` after the lab, tunnel, egress check and reserve had succeeded: the installed helper `acc76219` (from `fc90a9f`) predated `lease-info` (`898f6bb`), and helperctl's usage reply reads as `INVALID_REQUEST`. Lab and hold stayed, and the app offered no disconnect. Cleaned with the lab CLI (`release-egress`, generation retired; `delete-lab`).
  - Installed helper `2745b33a` (old set in `/root/egresslab-bin-backup-acc76219`): connects of CA-FREE-29 and JP-FREE-20 succeeded in 10-14 s (two holds at different addresses, compared by hash); disconnects at 07:44 in about 1 s; nothing left.
  - Then installed `b05085b-dirty` (helper `aab5c96d`, interface 1; previous set in `/root/egresslab-bin-backup-2745b33a`); after an app restart the runtime read `online` and both profiles `disconnected`. WSL `go test -race` of both modules passed.
  - **Fixed so it cannot recur:** `HelperInfo` reports an interface level (`helperipc.HelperInterface`; 1 adds `LeaseInfo`). Below `control.LabHelperInterface` the runtime reads `incompatible`, its routes are not called, and connect refuses `HELPER_INCOMPATIBLE` before creating anything. No level counts as 0; a negative level is refused on both sides.
- **Reviews (an external review, then an agent; Codex unavailable), fixed:** Connect offers only trusted runtimes; a running operation is followed until it ends or is not found; the 15 s poll starts the settle; a failed routes read ends the settle (it had kept every button disabled for 150 s) and makes profiles read `unknown`; after a trust or operation the app waits for state observed after it; the shell reads every 1.5 s at startup until both reads carry `observed_at`; the kicked round skips helpers read within 5 s; the observer re-reads an unreadable journal; a hold's generation is shown only while its lease is held; the profile rename lives in `DesktopProfileHandler`, so the HTTP API (and its CORS) never serves `PATCH`.
- **Checks:** Windows Go vet (linux, darwin, windows; amd64 and arm64), test; WSL vet and `-race` in both modules; all 47 compilable controller mutants caught; `yarn run check`, build; screens in headless Edge at 1440 and 960 px with a stub API (documentation IPs only). Engine-blocking tests release the engine on failure, so a failed assertion no longer hangs `go test`.
- **Not run:** the Tauri app on macOS; `cargo test` in `src-tauri` (no MSVC linker; Rust unchanged); the create, rename and disconnect dialogs.

### Review of the new code on Windows (2026-12-03, `40ec337..829df47`)

The 13 commits after `40ec337`, reviewed by a separate agent (Codex unavailable); each finding checked, then fixed:

- **`LeaseInfo`** runs the same read-only owner check (`preparedOwnerLocked`) and contradiction flag as stream admission, answering `STATE_UNCERTAIN` otherwise. It must not call `refusePreparedOwnerLocked`, which changes state.
- **Runner lock moved to disk:** `/run` is tmpfs and WSL stops an idle distribution within minutes, so a kept lock vanished. Now `/var/lib/egresslab/runner.lock`; `helper.pid` holds `PID STARTTIME BOOT_ID`. `start-helper` refuses without a readable boot ID; `stop-helper` refuses a pidfile without one, and for another boot's pidfile signals nothing (refuses while any helper runs, else removes it); `unlock` refuses a pidfile without a boot ID and treats another boot's PID as gone. `lock` creates `/var/lib/egresslab` as 755 root-owned (the vault's directory check needs it).
- **`windows-wsl.ps1`** runs `precheck` before its `try` (a refusal touches nothing; same in `macos-lima.sh`), and stops the helper only when the profile has no hold left; otherwise "helper left running: N holds remain" and `unlock` refuses, keeping the lock.
- In Windows PowerShell 5.1, `Select-String -Path` throws for a missing file whatever `-ErrorAction` says; `dual-wsl-run.ps1` tests the path and uses `-LiteralPath`.
- On Windows, Python's monotonic clock counts through sleep, so the soak's end also needs lateness under one interval ("The end came N s late").
- `test_linux` skips on Windows without the symlink privilege.
- **Desktop:** `:focus-visible` adds a transparent outline (forced-colours mode drops `box-shadow`); `brand-icons.mjs` runs `tauri.js` via `process.execPath` (Node 20.12+ will not start a `.cmd` without a shell); the bundle's `minimumSystemVersion` is 15.0 (was 12.0) because `Object.hasOwn` needs Safari 15.4 and Vite adds no polyfill.
- **Left open:** the i18n check does not see keys passed through `label=` props; desktop hardening (pagination when `next_offset` does not advance; timestamp format, ID uniqueness and `health.status` unchecked); `windows-wsl.ps1` has no journal check at start, and its lock stays while a hold remains, so the next run is refused until a person unlocks it.
- **Checks:** Go in both modules on Windows and `-race` in WSL; 182 soak tests (10 skipped on Windows); `check-dual-wsl-run.ps1` 47 of 47; `check-wsl-root.sh` as root 65 of 65; `windows-wsl.ps1` against stubs; two real lock/start/stop/unlock cycles in WSL with no lab or hold.
- **Not run:** `macos-lima.sh` (`bash -n` only); a real soak with the new scripts; a macOS bundle with the new minimum; `cargo test` in `src-tauri` (no Visual Studio Build Tools).

### Desktop health probe: fewer probes (2026-12-03)

- On `7d0788b`, frontend only (`src/lib/health/index.svelte.ts`).
- `/health` is cheap, but the supervisor then ran requests one at a time (side by side since 2026-12-05); each request restarts a stopped sidecar; when another controller holds the data directory each request starts a sidecar that exits with status 3; a request over its 15 s (queueing included) makes the supervisor kill the controller.
- Changes: no probe while green if another request reached the controller since the last tick; none while `document.hidden`; becoming visible asks at once. Checked in the browser with an IPC stub.
- **Not run:** a real minimised window; whether WKWebView (macOS) sets `document.hidden` there is unchecked (if not, probes go on). WebView2 on Windows does not (see "The app in real use on Windows").

### Desktop review fixes: health, modal, reply checks (2026-12-03)

- On `7d0788b`, frontend only. The P3 (menu placement at the window edge) and a gallery note are logged in `docs/NEXT_MILESTONES.md`.
- Health is shared state, asked every 10 s (`apiConfig.healthIntervalMs`) and updated by every request outcome (the supervisor emits no events). The Runtimes refresh uses `apiConfig.refreshIntervalMs`.
- The modal opens with `show()` so toasts stay above and announced; `inertOutside` makes everything else inert except the toasts' region (`staysActive`) and restores only what it set.
- `request` and `listAll` require a decoder (no `as T`); replies are decoded field by field against the Go structs; a mismatch is `INVALID_RESPONSE` with the field path in `detail`.
- **Checks:** Prettier, `yarn run check`, `yarn build`, `git diff --check`; browser with an IPC stub (`window.__TAURI_INTERNALS__.invoke`): controller down and back, bad fields, modal inertness and focus return.
- **Not run:** the Tauri window (WebKit); a real controller dying and restarting under the app.

### Desktop components on semantic HTML (2026-12-03)

- On `7d0788b`, frontend only (`apps/desktop/src/lib/components/`).
- `Modal`, `Drawer`, `Popover` are `<dialog>` opened with `show()`, not `showModal()`, whose top layer would cover the toasts and make their live region inert. Native `<progress>`, `<hr>`, `<pre><code>`, `<search>`, radios, `Fieldset`, `dl`, `aside`/`nav` lists, `<time datetime>`, `<p role="status">`; `Switch` is a checkbox with `role="switch"`; `Menu` and `Tabs` keep ARIA roles.
- **Checks:** Prettier, `yarn run check`, `yarn build`; gallery in the browser (progress, switch, radios, dialogs, focus return), no console errors.
- **Not run:** the Tauri window (WebKit), relied on here for `<dialog>`, `<search>`, `:has()` and `::-webkit-progress-*`; Runtimes dates with live data (the HTTP controller allows only port 5173).

### Desktop theme button and new logo (2026-12-03)

- On `7d0788b`. `src/lib/theme/index.svelte.ts` and `navigation/ThemeToggle.svelte` (saved as `egresslab.theme`; the gallery's own switch removed).
- Logo master `src/lib/assets/brand/egresslab-logo.svg` (`components/brand/Logo.svelte`); `scripts/brand-icons.mjs` (`yarn brand:icons`) regenerates `static/favicon.svg` and `src-tauri/icons/icon.png`, `icon.ico`, `icon.icns` (old ones in git from `3727e7f`).
- **Checks:** Prettier, `yarn run check`, `yarn build` (no `data:image`); toggle and logo checked in the browser.
- **Not run:** the Tauri window and a bundle (Dock and Finder icons unseen).

### Desktop foundations in the gallery and the language switcher (2026-12-03)

- On `5dd18a8`. Gallery Color and Spacing sections read from `tokens.css`; `navigation/LanguageSwitcher.svelte`; `MenuItem` `checked` (`menuitemradio`). Checked in the browser: every text and status color at least 4.5:1 in both themes (`--color-text-muted` 4.8:1 dark, 5.3:1 light); switcher keyboard use sets `<html lang="vi">`.

### Desktop typography component (2026-12-03)

- On `5dd18a8`. `src/lib/components/typography/Text.svelte` and `text.ts`; `.text-default` in `base.css`. Existing components still use the `.text-*` classes directly. Specs read in the browser matched the design's table.

### Desktop API layer split (2026-12-03)

- On `5dd18a8`; layout under "Frontend layout" in `docs/ARCHITECTURE.md`. Rule: sending, handling and calling live in separate files; no path written inline (only `endpoints.ts` and `config.ts`). Behaviour unchanged; checked over HTTP, over a stubbed desktop transport and against the `-desktop` sidecar.
- **Lesson:** `services/controller/bin/egresslab-controller` can be older than the sidecar in `src-tauri/target` (an old build answered `/runtime-config` with 403). Rebuild `bin/` before using it for IPC checks.

### Desktop components and icons from the design system (2026-12-03)

- On `5dd18a8`, from `design/DesignSystem.html`; design under "Components" in `docs/ARCHITECTURE.md`.
- 66 icons as SVG files in `src/lib/assets/icons/` (the design's `tunnel` and `shieldOk` are one drawing), drawn by `src/lib/components/icons/Icon.svelte`; 56 components in nine groups; a gallery at `src/routes/dev/components/` (served by `yarn dev` only; the production build still contains its code). No `url()` or `src` loads a `data:` or remote URL, so the Tauri CSP blocks nothing.
- **Checks:** Prettier, `yarn run check`, `yarn build`; gallery keyboard and focus behaviour in the browser. The `--focus-ring-inset` fix for tabs and metric tiles was checked by reading the CSS only.
- **Not run:** the Tauri window.

### Desktop style base from the design system (2026-12-03)

- On `3ed90cb`; design under "Styles" in `docs/ARCHITECTURE.md`. Tokens and classes renamed descriptively (e.g. `--bg` to `--color-background`). `src/lib/styles/fonts.css`, `tokens.css`, `base.css`; every `var(--…)` in `src` is defined in `tokens.css`.
- Fonts: Inter Variable (English) and Be Vietnam Pro (Vietnamese, `:root:lang(vi)`), from npm (`@fontsource-variable/inter`, `@fontsource/be-vietnam-pro` 5.3.0, SIL OFL); code uses the system monospace.
- **Checks:** `yarn run check`, `yarn build`; fonts and diacritics checked per language in the browser.
- **Not run:** the Tauri window.

### Desktop i18n: English and Vietnamese (2026-12-03)

- On `5cfa3a4`; design under "Text and languages" in `docs/ARCHITECTURE.md`. `src/lib/i18n/index.svelte.ts` with `messages/en.ts` and `messages/vi.ts`; all text through `t()`; client errors carry a code that picks the translation. `scripts/check-i18n.mjs` (in `yarn run check`) catches inline text, a literal `aria-label`, a dropped placeholder, a missing key and an empty translation. Locale saved as `egresslab.locale`.
- **Checks:** `yarn run check` (each deliberate failure caught), `yarn build`; switching and reload checked in the browser.
- **Not run:** the Tauri window.

### Desktop Batch 1: runtime configuration over the private IPC (2026-12-03)

- On `5e3a6e0`; design under "Desktop app on the network engine" in `docs/ARCHITECTURE.md`. The frontend was written new (old screens deleted).
- `GET /runtime-config` is served only in `-desktop` mode (`DesktopRuntimeHandler`), GET only on the IPC allowlist; HTTP mode answers 404. A supervisor rejection becomes `DESKTOP_CONTROLLER_UNAVAILABLE`.
- **Checks:** Go vet (3 OSes), `-race` on macOS and Lima; 8 compilable mutants caught; `cargo test --locked` (11 supervisor tests, which drive the `-desktop` branch of `main.go`; that wiring has no unit test of its own) after `yarn build:sidecar` rebuilt `src-tauri/binaries/egresslab-controller-aarch64-apple-darwin`.
- **Not run:** the Tauri window.

### Release v0.3.0-alpha.5 on macOS and two Lima runtimes (2026-12-03)

The official artifact of `f0ce61f`, `egresslab-v0.3.0-alpha.5.zip`.

- `shasum -a 256 -c SHA256SUMS` passed for 8 archives; all 24 binaries embed Go 1.26.11, `vcs.revision=f0ce61f…`, `vcs.modified=false`, `-trimpath`, `CGO_ENABLED=0`.
- **Reproducible:** `scripts/build-release.sh v0.3.0-alpha.5` from a clean clone gave 24 of 24 identical binaries and 72 of 72 identical archive files. Archive checksums differ (file times; GNU tar owner `0/0` vs macOS `root/root`), so compare contents.
- `govulncheck` v1.10.0 `-mode=binary`: no vulnerability in the helper, dial worker, agent, both macOS controllers and `egresslab-controller.exe` (other binaries not scanned).
- **Installed** (no hold, helper, lock or namespace): macOS `services/controller/bin/` controllers (they keep `com.apple.quarantine` and run from a shell without a prompt); Lima arm64 runtime in both instances with `sudo install -o root -g root -m 0755` (helper `e99abec9`, helperctl `a600f837`). Key, authority, journal, pin and epoch ledgers untouched.
- Real run in `egresslab` (14:33 to 14:45): P3 (CA-FREE-28), P4 (JP-FREE-34); a second `serve-socks` started 5 of 5 under a 150 s download; 0.1 h soak 3 of 3; helper 11.9-12.5 MB; teardown clean.
- **Not run:** `egresslab-b` (installed only); the Windows and WSL archives; a release during downloads; provenance (`gh attestation verify`; `gh` not installed).

### Fixes after the final review (2026-12-03, on `898f6bb`)

Five points from an independent review of `40ec337..898f6bb` (in `NEXT_MILESTONES.md`), all fixed.

- `LeaseInfo` waits up to 3 s for the profile's guard, polling every 20 ms (a running proxy plane releases it for 250 ms between windows of up to 6 s); before, a second listener on a streaming hold could get `LAB_BUSY` after 45 s.
- `serve-socks` checks the trust record, then the helper identity, before the lease (shared `requirePreparingHelper`).
- `start-helper` runs user lookups before writing the pidfile; `unlock` refuses any live process with the recorded PID and start time; `stop-helper` waits up to 5 s for it to become the helper, or refuses.
- `sample` counts several helpers, `soak-sample` reports `multiple`, and the soak stops ("2 helpers running").
- A kept lock on WSL may be cleared with `/run` (documented only; later confirmed, and the lock moved to disk, see "Review of the new code on Windows").
- **Checks:** macOS Go `-race`, 182 Python tests; Lima `-race`; `check-wsl-root.sh` as root with new cases; 9 mutants caught; a real Lima run (`build/runtime/898f6bb-fix`, helper `d6f375f0`) with a second `serve-socks` 5 of 5 under traffic.
- **Not run:** the PowerShell change in `windows-wsl.ps1`.

### Review fixes in the controller (2026-12-03)

Second review of the services at `40ec337`: five fixed, two left by owner decision (`NEXT_MILESTONES.md`).

- `serve-socks` reads the hold's profile at start and per CONNECT (after the mint, before the capability is sent); a deleted profile gets SOCKS `0x02` with nothing reaching the helper.
- `release-egress` returns the appended record even if its deadline ends right after the append (it answered `STATE_UNCERTAIN` and the recovery left the lab).
- The SOCKS5 and HTTP CONNECT reply gets a fresh `handshakeTimeout` after the dial (the transport waits up to 70 s for the helper; a dial over the client's 60 s failed the reply).
- `ForgetUnreachable` drops only the address the helper reports unreachable (`RUNTIME_UNAVAILABLE`); the next lookup takes the next allowed address; no retry inside a CONNECT.
- **Lease check before the bind:** a hold whose helper-side preparation failed after the durable commit still opened a port that refused every CONNECT. `LeaseInfo` is a read-only IPC call (`egresslab-helperctl lease-info PROFILE_ID NAMESPACE`): no capability, intent names only profile and namespace; answers whether the lab's tunnel holds a prepared lease, for which authority and reservation, and whether monitor health is fresh; no nonces or times; changes nothing; a sealed lab answers `prepared: false`; waits up to 3 s for the guard, else `LAB_BUSY`. At start, after the trust and helper identity checks:

  | Helper answer | Start |
  |---|---|
  | Prepared, for the same profile, namespace, reservation and authority | Starts. Health is reported, not required. |
  | Not prepared, or another reservation or authority | `EGRESS_PREPARATION_UNCONFIRMED`: release the hold and reserve again |
  | `LAB_BUSY` | Asked again for up to 45 s |
  | `LAB_FAULTED` | Starts only `serve-endpoint -recover`, whose supervisor replaces the route; otherwise refused |
  | A runtime from an earlier build (`INVALID_REQUEST` from its helperctl, `OPERATION_DISABLED` from its helper) | `OPERATION_DISABLED`: "install the runtime from this build" |
  | Any other refusal | Passed through unchanged |

  - If only the receipt was lost and the lease was prepared, the endpoint starts.
  - **Every runtime must be reinstalled from this build;** until then both commands refuse.
  - Tests: `lease_info_test.go`, `lease_info_linux_test.go`, `TestLeaseInfoTransport`, `lease_check_test.go` (every table row); 78 of 79 `LeaseInfo` mutants caught (the survivor is equivalent).
- **Real runs in Lima:** `build/runtime/40ec337-lease` (helper `4857087d`; way back `build/runtime/40ec337`): `lease-info` `prepared` and `healthy`, both endpoints bound, soak passed, `prepared: false` after release. 1 h soak at `898f6bb` (helper `a9e712fd`): 30 of 30 rounds, 60 of 60 requests, rounds at most 0.39 s late, helper 12.0-12.5 MB, endpoints 5.0-7.3 MB; teardown clean. **Not run for real:** refusal of a hold whose preparation failed (tests only).

### Cleanup safety and the soak's full duration (Step 46D.6F, 2026-12-03)

A review of the 46D.6E-48 batch (at `40ec337`) found four problems; all fixed in `scripts/soak`, no Go change.

- **Soak ended early (`dual-tunnel-soak.py`):** round n starts at (n - 1) x interval, so the run ended right after the last round's start (a 1 h run lasted 58.1 min). It now waits out the whole `--hours` (samples continue; `OUT/STOP` still ends it), then rechecks the clock, authority, holds, ownership and credentials. A pass needs `elapsed_seconds` >= `duration_seconds` (summary also has `wall_elapsed_seconds`).
- **Orchestrator exited 0 after a failure (`dual-wsl-run.ps1`):** `summary.json` has `execution_pass` (no error, every phase ran), `workload_pass` (every phase exited 0) and `cleanup_pass` (no cleanup failure, nothing uncertain, a readable holds listing with none of the run's holds, `leftovers` all zero). A lab not deleted (anything but `ok` or `LAB_NOT_FOUND`), an endpoint not deleted or a failing `stop-helper` are recorded failures. Without all three the script exits 1.
- **Run ownership (`wsl-root.sh`, `dual-wsl-run.ps1`):**
  - `wsl-root.sh lock RUN_ID` creates the lock directory atomically (`mkdir`) with the run ID (now `/var/lib/egresslab/runner.lock`; see "Review of the new code on Windows"). A second run is refused naming the holder. Only `unlock RUN_ID` removes it, and only once that run's helper stopped. `start-helper RUN_ID …` / `stop-helper RUN_ID` act only for the holder; `helper.pid` lives in the lock, written with `noclobber`. `precheck RUN_ID` refuses while another run holds the lock; `precheck` without an ID, `install` and `stage` refuse while any run holds it.
  - `dual-wsl-run.ps1` first takes a host lock (exclusive handle on `%APPDATA%\EgressLab\dual-wsl-run.lock`), then the runner lock as `dual-STAMP-PID`, then `precheck`, then reads the journal. A refused lock means no cleanup and no unlock. The lock is released only after a clean teardown; otherwise `events.log` names the ID to unlock once a person has checked the runtime. Even with the lock lost, the next run is refused by `precheck` (namespace, table, socket or `import.conf` left) or the empty-journal check; controller-only state (an undeleted endpoint) is not checked.
  - A recovered hold is adopted only if it is the profile's one hold, same helper epoch, with a lab namespace, and its ID is the last one this run's endpoint reported in `serve-X.err` (`serve-endpoint: recovery: route replaced: reservation ID, …`). Anything else is uncertain.
  - `windows-wsl.ps1` and `macos-lima.sh` take the lock before anything else and unlock at the end (refused while their helper runs).
- **Samples fail closed:** `leftovers`, `sample`, `soak-sample`, `inventory` print `unreadable: …` and exit 1 when `ip` or `nft` fails; a `pgrep` exit of 2 or more is a failure. Before, a failed listing counted as 0. `soak-sample` has 8 fields (`sample`'s six, underlay tables, helper identity); the soak stops on a table-count change. `--endpoint-pid A --endpoint-pid B` (with `--root-script`) samples both endpoints each minute and stops the run if one ended, restarted or is not `egresslab-controller-lab`.
- **macOS and Lima checks:** keys from a second Proton Free account (CA-FREE-28 in P3, JP-FREE-34 in P4; CA-29 and JP-20 belong to the Windows runs). `check-wsl-root.sh` as root passes; 19 of 20 `wsl-root.sh` mutations caught (one equivalent). A 0.1 h soak through the lock passed (`elapsed_seconds` 360.342 of 360); teardown clean.
- **Not run:** the PowerShell changes (no PowerShell on that Mac).

### Traffic window, cleanup ownership and the dual-tunnel soak (Steps 46D.6E to 47, 2026-12-03)

- **Early check for waiting requests (46D.6E):** `monitorDueLocked` asks `needsTrafficWindow()` (not closing, context alive, a stream, a dial in flight or a request waiting) instead of `streaming()`, so a new stream's first window no longer waits for the routine check. `monitorOverlayLocked` still needs an established stream.
- **Cleanup ownership (46D.6F), `dual-wsl-run.ps1`:** stops with no cleanup unless `precheck` is clean and the journal holds no hold. The teardown releases the reservation IDs `reserve-egress` returned and deletes the namespaces `create-lab` returned, never anything found by profile. Uncertain and never deleted: a failed create or reserve whose lab or hold shows afterwards, a failed listing, a release that did not succeed (its lab stays too). `-CountSyn` removed (no packet socket in a lab). Summary: `owned_holds`, `owned_labs`, `uncertain`, `holds_after`, `holds_after_all`.
- **`wsl-root.sh`:** `precheck` fails closed (helper, socket, `import.conf`, failing listings, a lab namespace or underlay table), else `precheck clean`. `start-helper` refuses while any helper runs and records `PID STARTTIME` before its `exec`. `stop-helper` signals only the recorded PID, and only if it is alive, not a zombie, has the same start time (field 22 of `/proc/PID/stat`) and runs `/usr/local/bin/egresslab-helper`; anything else is refused, never signalled.
- **Load verdict:** `dual-tunnel-load.py` writes `validation_pass` only after every final check; `verify-controlled-origin.py` requires it and matching counts, so runs before this step (the D1-D5 verdicts) fail it.
- **`scripts/soak/dual-tunnel-soak.py` (47):** each round sends one request through each endpoint at once and rechecks the authority, both holds, the owning helper and labs, and credentials. Stops at once on a wrong address or transport, a changed snapshot, more failures than `--max-failed` (default 0) or one profile failing two rounds in a row, a round or wall clock a whole interval off schedule (a sleeping host), a bad 60 s sample (with `--root-script`), or `OUT/STOP`. **Never restarts, recovers or releases anything.** OUT must be new or empty; `requests.csv`, `samples.csv`, `summary.json` are written on every exit, with no address or credential. `--hours 24 --interval 120` is 720 rounds. Runtimes: `--wsl-distro`, `--lima-instance`, `--native`.
- **Phases:** `soak` (`-SoakHours`, `-SoakInterval`, `-SoakMaxFailed`) and `recovery` (`dual-tunnel-recovery.py --approve-fault`, needs `-Recover`: endpoints with `-recover -recover-ip same -recover-attempts 3`). A lab of another namespace with no hold (a recovery stopped between its new lab and its reserve) is uncertain.
- **Repository checks:** `scripts/soak/check-wsl-root.sh` (as root, fake helper) and `scripts/soak/check-dual-wsl-run.ps1` (functions with stubbed calls).
- **Review** (separate agent; Codex's configured model is unavailable to a ChatGPT account), fixed: a reused OUT could keep an earlier passing summary; `--max-failed` let one profile fail every round; a sleeping host went unseen; `none` accepted as helper identity; a pidfile without start time could signal another program; a release that did not succeed still had its lab deleted.
- **Checks:** Go in both modules on Windows, `-race` in WSL; 172 soak tests; 50 of 51 mutations caught (the survivor is equivalent).
- **Not changed:** `windows-wsl.ps1` still tears down by profile.
- **Build:** `fc90a9f` plus this batch (helper `acc76219`), installed over the 46D.6D.1 set (`9ab1a71a`, backed up).

#### The final benchmark (46D.7, 2026-12-03 01:00 to 01:17)

- Two holds, the Mac's helper stopped, the VPS origin, dial and close traces, two slots; nothing tuned.

  | Phase | Downloads | Isolation | Workload | Lifecycle |
  |---|---|---|---|---|
  | T4 12:12, 256 KiB at 32 KiB/s, 3 rounds | 72 of 72 | pass | pass | pass |
  | T6 24:8, the same | 87 of 96 | pass | fail | pass |
  | 8:8 churn (D2), 64 KiB, 40 rounds | 640 of 640 | pass | pass | pass |
  | 16:16 churn (T5), 64 KiB, 20 rounds | 626 of 640 | pass | fail | pass |

- Every lost download was a connect timing out at 3 s; no `LAB_BUSY`, refusal, mismatch or direct connection. First-SYN losses follow connections in flight per tunnel.
- The traffic window change cut the longest `window_wait` from 7.6-10.4 s to under 3.9 s in every phase (churn p90 more than halved), but T6's p90 rose from 0.35 to 3.1 s (earlier most of its dials did not wait at all).
- Teardown by owned ID clean; `uncertain` empty; journal 55,423 to 62,121 bytes; no helper fault.
- **Result:** 12:12 and 8:8 churn pass strictly; 24:8 and 16:16 churn fail on lost SYNs alone; the 8:8 pass does not stand in for 16:16.

#### The one-hour soak and the recovery check (47, 2026-12-03 01:17 to 02:18)

- `dual-wsl-run.ps1 -Phases soak,recovery -Recover -SoakHours 1`, two new holds.
- **Soak passed:** 30 of 30 rounds, 60 of 60 requests; identities unchanged; at most 0.27 s late; helper 12.2-13.4 MiB.
- **Recovery passed** (`wg0` down in A's namespace): A's hold released at 2.2 s, new hold at 12.5 s, serving again at 21.8 s on the first attempt; same address, new reservation, namespace and generation; A's 4 requests meanwhile refused (`LAB_FAULTED`, "the route is being recovered"), none left another way; B unaffected. The run adopted and released A's new hold. Teardown clean.
- **24-hour soak** (`-SoakHours 24 -SoakMaxFailed 3`, approved; 3 allowed failures for the address sources) ran 2026-12-03 08:03 for 10 h 39 min (320 of 320 rounds, 640 of 640 requests) and **stopped not on a runtime fault:** a `git pull` at 18:42 replaced `wsl-root.sh`, `dual-wsl-run.ps1` and `dual-tunnel-soak.py` under the run; the new `soak-sample` printed one more field and the soak refused it ("Unexpected resource sample"). The new `stop-helper` (needs a run ID) refused the old orchestrator's call; the helper was stopped with the `40ec337` script that started it. Then nothing left. The owner chose to record this result; the recovery check did not run.
  - **No 24-hour pass. Never update the checkout under a running orchestration; a long run should use a copy of the scripts.**

### Connection rate and SYN loss on Windows and WSL2 (Step 46D.6D, 2026-12-02)

Where the churn's SYNs are lost, and whether rate or concurrency causes it. No timeout, capacity or fail-closed rule changed.

#### SYNs counted at both ends (first approach, kept for reference)

- Tools, unused from 46D.6D.1 on: `scripts/soak/syn-count.py lab OUT PORT LABEL=NAMESPACE...` / `origin OUT PORT TOKEN_FILE` (packet socket with a classic BPF filter; lab mode enters each namespace via `setns` and returns at once; origin mode labels sources by peer tag, never address), `wsl-root.sh syncount-start|syncount-stop|syncount-show`, `scripts/soak/syn-account.py RUN_DIRECTORY LAB_SYN ORIGIN_SYN`.
- **Rule: no raw packet socket in a managed namespace.** A socket or process held outside the lab's lifecycle can interfere with namespace checks and retirement. The lab-side count was stopped 133 s into the run.
- In those 133 s: 37% (A) and 31% (B) of SYNs lost on the way up, no SYN-ACK lost; the origin got exactly one SYN per connection that reached it. Losses lie between the lab's namespace and the origin.

#### The run: fast churn, rate-limited churn, 8:8 (`run46d6d`, 2026-12-02 23:20–23:36)

Runtime `cf0faf0` plus review fixes (helper `d1fc6b7d`), two slots.

| Phase | Downloads | Failed dials | `LAB_BUSY` | Connects: under 900 ms / one SYN again / two / timeout |
|---|---|---|---|---|
| T5 16:16, unlimited, 20 rounds | 626 of 640 | 9 | 5 | 400 / 152 / 97 / 9 |
| T5 16:16, 32 KiB/s each | 630 of 640 | 10 | 0 | 410 / 149 / 94 / 10 |
| T5 8:8, unlimited, 20 rounds | **320 of 320** | 0 | 0 | 251 / 83 / 0 / 0 |

- Isolation and lifecycle passed in all three; workload only for 8:8. The rate limit changed nothing; halving concurrency removed repeated losses. The 5 `LAB_BUSY` came while one stream was held 65 s by the half-close bound. Teardown clean.

#### Connection rate matrix (Step 46D.6D.1)

- The dial trace has `dest_port` (`0` for a request refused before its capability was checked); `dial-trace-summary.py --destination-port PORT` keeps one port (clients' name lookups and egress checks go to 443; the controlled origin is on 11451). `inflight` counts dial workers running, not SYNs waiting.
- The verifier checks the workload's shape (`workload_shape_fault`: exactly the planned rows, each once; `planned_bytes` = clients x rounds x bytes). Before, a CSV missing a whole round passed.
- `dual-wsl-run.ps1` phases D1-D5 (640 downloads of 64 KiB, mode close, per-phase `gap`); with `-TraceDial`, `PHASE-dial.txt` / `PHASE-dial.json` (with `-Origin`, only the origin's port), and a failed summary ends the run before more holds are spent. The benchmark token is read once and removed from the environment, including the caller's PowerShell session (a second run from it must set it again). Paths reach `wslpath` through `wsl.exe -e`, never a shell.

#### The matrix, run (2026-12-02 23:57 to 2026-12-03 00:27)

- 46D.6D.1 build (helper `9ab1a71a`), two holds (approved), the Mac's helper stopped, the VPS origin, no packet socket anywhere. "Slow" = 900 ms or more.

  | Phase | Layout, rate, gap | Downloaded | Connect timeouts (A, B) | Slow connects |
  |---|---|---|---|---|
  | D1-fast-16x16 | 16:16, unlimited, 1 s, 20 rounds | 629 | 11 (8, 3) | 275 (43%) |
  | D2-fast-8x8 | 8:8, unlimited, 1 s, 40 rounds | **640** | 0 | 103 (16%), none lost twice |
  | D3-limited-16x16 | 16:16, 32 KiB/s, 1 s | 626 | 14 (10, 4) | 258 (40%) |
  | D4-gap-16x16 | 16:16, unlimited, 5 s | 623 | 17 (12, 5) | 262 (41%) |
  | D5-fast-16x16 | 16:16, unlimited, 1 s | 627 | 13 (7, 6) | 212 (33%) |

- Every lost download was a connect timeout (`RUNTIME_UNAVAILABLE`, `connect_result=timeout` at 3.0 s); no `LAB_BUSY` or refusal. Isolation and lifecycle passed in all five; workload only for D2.
- **Conclusion:** neither bytes nor connection rate matter; connections in flight per tunnel do. Consistent with a per-client limit at the free VPN servers (not proven). Nothing tuned. **A strict 16:16 pass is still not met; the 8:8 pass does not replace it.**

### Controlled origin run and dial trace on Windows and WSL2 (Steps 46D.6B.2 and 46D.6C, 2026-12-02)

46D.6B's T1-T3 against our own origin, every phase checked at the destination, plus the 46D.6C dial trace. No timeout, capacity or fail-closed rule changed.

#### The dial trace (Step 46D.6C)

- Lost dials showed only as `RUNTIME_UNAVAILABLE` (helper `DESTINATION_UNREACHABLE`), which says nothing about where the time went.
- **`egresslab-helper -trace-proxy-dial`** (needs `-enable-proxy`; `ServerOptions.ProxyDialTrace`): one `proxy dial trace:` line per stream request. Stages and fields: "Dial trace" in `docs/PRIVILEGED-HELPER.md`. With `EGRESSLAB_DIAL_TRACE=1` (set only when traced) the worker prints `dialtrace start NS` and `dialtrace connect A B RESULT`; the agent keeps only well-formed, ordered lines within its spawn-to-exit span, so failure mapping is unchanged.
- Helper and worker read `CLOCK_MONOTONIC` via the raw syscall (no time namespace is created), so stamps compare.
- Off, nothing changes (argv, environment, timeouts: agent 4 s, worker 3 s, dial budget 6 s with 2 s reserve, window hold 6 s, first window 45 s). The log holds no address; the profile appears only after validation. The detached log keeps 128 lines; a `seq` gap is a dropped line.
- `scripts/soak/dial-trace-summary.py [--lines FROM:TO] [--json OUT] HELPER_LOG`: stage percentiles and connect-time buckets (900-1500 ms "one SYN again", >=2900 "the worker's 3 s limit").
- Orchestration: `wsl-root.sh start-helper LOG UID GID SLOTS trace`; `dual-wsl-run.ps1 -TraceDial`.
- **Checks:** Windows Go vet, test, 133 soak tests; WSL `-race`; 21 of 22 mutations caught (survivor: a client leaving between dial and answer, `abandoned`, a race no test triggers on demand). One `WALL_CLOCK_STEPPED` flake (`TestManagedMultiProbeNoAnswer`, 24 guest clock steps in 15 min).
- **Review fixes:** `inventory` used `pgrep -x`, which never matches the 16-character name (the kernel keeps 15) and reported `helpers 0` while one ran; now `pidof`. Each endpoint delete has its own try. Teardown listings retried 15 times and failures logged; `holds_after` says `unknown` when unreadable. `install` stops after a failed copy, a backup appears only complete (a failed one stays in `BACKUP.partial`), a failed install says the runtime is mixed. `stage` removes `import.conf` via a trap. `origin_cacert_sha256` hashes the file's bytes.

#### The run (Step 46D.6B.2)

- **Origin:** a temporary NAT VPS (Ubuntu 24.04, TCP 11451 forwarded, source address preserved); `egresslab-controlled-origin` as a transient systemd unit with a throwaway CA and leaf made on the VPS (keys stay there); curl trusts only that CA (`--origin-cacert`); Schannel needs `--ssl-revoke-best-effort` (no CRL); the token in a 0600 file each side, never printed.
- **Build:** `6f5a3f0` plus this step (helper `cf39cf3e`) over `708436e` (backed up). The review fixes above were built after it: unit-tested, no real run yet.
- `dual-wsl-run.ps1` (approved), A CA-FREE-29, B JP-FREE-20, 2 slots, `-TraceDial -TraceClose`, every phase `--controlled`:

  | Phase (A:B) | Rows | Workload | Lifecycle | TLS ready p95 A / B (s) |
  |---|---|---|---|---|
  | T1 close 4:4 | 8 | PASS | PASS: closed at most 0.003 s after the body | 12.08 / 1.95 |
  | T2 delay 4:4 | 8 | PASS | PASS: closed 2.001 s after the body | 1.57 / 1.49 |
  | T3 hold 4:4 | 8 | PASS | PASS: closed 76.1-76.3 s after the body | 1.72 / 1.96 |
  | ramp 4:4 | 8 | PASS | PASS | 3.15 / 3.10 |
  | ramp 8:8 | 16 | PASS | PASS | 1.91 / 3.21 |
  | T4 12:12, 3 rounds | 72 | PASS | PASS | 3.24 / 11.26 |
  | T6 24:8, 3 rounds | 96 | PASS | PASS | 5.94 / 10.96 |
  | T5 churn 16:16, 20 rounds | 640 | **FAIL: 626, 14 not reached** | PASS | 12.95 / 5.89 |

- Isolation passed everywhere: 842 of 856 rows verified at their own profile's address, no cross-route, unknown-egress or duplicate. T6 passed 96 of 96 (Cloudflare: A lost 18 of 72).
- T3's held downloads ended `download-idle-timeout` exactly 60.0 s after `client-fin` (the 46D.6A half-close bound, reproduced on purpose).
- Teardown clean; helper log: no monitor or window fault, `pin_confirmed` 0.

#### Where the dial time goes

- 955 trace lines, none dropped. Before the churn, p99 per stage: admit 248 ms, `window_wait` 8.6 s, spawn 8 ms, exec 64 ms, connect 1.3 s; churn connect p99 2.3 s.
- **The dialer is quick** (p99 about 0.1 s to the connect; `exec` is the largest part). **The traffic window makes the wait** (p90 5-8 s, up to 11.3 s), which explains the TLS-ready p95 of 11-13 s.
- **Every lost dial was the worker's connect at its 3 s limit** (14 of 14 at 3002 ms); none refused, none `LAB_BUSY`.
- The guest kernel (6.6, `tcp_syn_linear_timeouts=4`) resends a SYN at 1, 2 and 3 s, so a worker timeout means three SYNs lost in a row. Loss rises with load and with dials in flight, more on A (47% slow or failed in the churn) than B (33%), and comes in runs.
- The origin saw 4 SYN-ACK retransmits in the whole run and no drops, so the lost SYNs never reached it. The same churn with no tunnel went 640 of 640 from Windows and the guest.
  - Ruled out: the VPS's NAT, the origin, the guest's own path out.
  - Not ruled out: the lab's path (firewall, veth, WireGuard device; drop counters not read), WireGuard's outbound UDP, the free VPN servers (e.g. a per-client new-connection limit), provider filtering at the VPS, congestion from the downloads.
- **Next, without changing policy** (two new holds each): count SYNs on both sides with a process that returns to the root namespace (never one left in it); a rate-limited churn; fewer connections per round; another VPN plan. A strict 640 of 640 cannot be expected while three SYNs in a row can be lost within 3 s.

### Controlled destination validation (Step 46D.6B, 2026-12-02): built; capacity phases run against Cloudflare; T1–T3 run in Step 46D.6B.2

Aim: reproduce 46D.6A's 60 s half-close on purpose with an origin that holds after its response, and check each download's egress at the destination.

- **`scripts/soak/controlled-origin/main.go`** (TLS, standard library only):
  - `GET /{close|hold|delay}/{65536|262144}` over HTTP/1.1 with exactly one `X-EgressLab-Benchmark-Token` (64 hex) and one `X-EgressLab-Benchmark-ID` (32 hex); anything else is closed unanswered and uncharged.
  - After the body: `close` closes at once; `delay` reads the client's end, then closes 2 s after the body (an unread TLS close_notify would turn the close into a reset); `hold` reads the client's end (10 s max), then stays silent 75 s.
  - Client end (`client-close-notify`, `client-fin`, `client-end-timeout`, …) is inferred from raw bytes, never proof.
  - 64 pending slots (10 s deadline) and 64 served slots taken only after the token check, so unauthenticated connections cannot take served slots. Budget 256 MiB of bodies per start, never given back.
  - Events are JSON lines on stdout with `peer_tag` (HMAC-SHA256 of the peer address under the token); the address is never written. Send stdout to a file (a broken pipe stops the origin).
  - Built and tested outside any module (CI does not cover it): `go build -o /tmp/egresslab-controlled-origin scripts/soak/controlled-origin/main.go`; `go test scripts/soak/controlled-origin/main.go scripts/soak/controlled-origin/main_test.go`. The pools' wiring in `main()` has no test.
- **`dual-tunnel-load.py --controlled`:** token from `EGRESSLAB_BENCH_TOKEN`, removed from the process environment at start; curl gets it via its stdin config, never arguments or environment (nor `SSLKEYLOGFILE`). `EGRESSLAB_BENCH_ORIGIN` must be `https://host[:port]`; the URL `{origin}/{mode}/{--bytes}` is checked before anything is created; curl forced to `--http1.1`. Rows get a `request_id`; the summary has `expected_peer_tags`; no token, URL or address in outputs. **Never store the token with the results:** it lets anyone reverse a peer tag by trying addresses. `--wsl-distro` or `--lima-instance` (one only).
- **`verify-controlled-origin.py RUN_DIRECTORY ORIGIN_LOG`:** classes `verified`, `cross-route`, `unknown-egress`, `duplicate`, `wrong-mode`, `origin-refused` (voids the run), `missing-evidence`, `not-reached` (a dial failure, not an egress fault).
  - Verdicts: `isolation_pass` (no fault-class row, a verified row per profile), `workload_pass` (every row downloaded with verified egress), `lifecycle_pass` (each mode's event sequence and timing on the origin's clock). The step is complete only when all three pass. Exit code follows `--require` (a capacity run may use `--require isolation,lifecycle`). Verify a hold run only after its holds ended (open rows read `open`).
  - Go's 9-digit timestamps are parsed by hand (Python 3.9/3.10 `fromisoformat` cannot; Ubuntu 22.04 has 3.10).
  - Output: `origin-verification.json` (verdicts, lifecycle faults, origin-side body-to-close times).
- **Review fixes:** `delay` ended in a reset after a close_notify; a bare FIN was logged as a close_notify; Python below 3.11 dropped close timings; `not-reached` hid origin refusals and a run with no verified row passed; unauthenticated connections could take every slot; `log.Fatal` on any `Accept` error. No path classes a wrong-egress download as verified; no token leak.
- **Checks:** Windows 121 soak tests (9 skipped) and the origin's Go tests; WSL (Python 3.10.12) the same, origin tests under `-race` x5; 37 of 37 mutations caught; local Windows run with a throwaway certificate: stdin config with CRLF carries both headers, a wrong token gets no answer (curl exit 52), events in order.
- Both Windows curls (Git's OpenSSL, System32's Schannel) send a TLS close_notify; the scripts use whichever curl is first on `PATH`.
- **Requirements for a real run:** no reverse proxy or CDN in front of the origin (it must see the egress address); any TCP port but 0, 53 and 853 may be dialed (`ValidLabProxyDestination`, helper `ValidProxyDestination`); a new approval for two holds with the Mac's helper stopped (same keys); endpoints serve with `EGRESSLAB_TRACE_CLOSE=1`; judge T2/T3 from the trace and origin log, since `target-fin-frame` alone does not prove a clean close (helperctl turns any socket end into a FIN frame); correlate the three clocks by `request_id` and `local_port`, never by subtracting; ramp up before T4-T6 on Windows (one `wsl.exe` per stream); wait at least 90 s after the hold test.

#### Capacity phases against a public server, on Windows and WSL2 (2026-12-02)

Run against Cloudflare's speed test with the macOS parameters; no per-request egress check, no close test.

- Runtime `708436e` (helper `058adbff`), 2 slots, A CA-FREE-29, B JP-FREE-20, endpoints 1080/1081 with `EGRESSLAB_TRACE_CLOSE=1`, `dual-tunnel-load.py --wsl-distro Ubuntu-22.04`, Windows curl (Schannel).

  | Layout (A:B) | Rounds | OK | TLS ready p95 A / B (s) | Peak established |
  |---|---|---|---|---|
  | 4:4 | 1 | 8/8 | 11.97 / 1.28 | 4 |
  | 8:8 | 1 | 16/16 | 1.72 / 2.23 | 16 |
  | 12:12 (T4) | 3 | 72/72 | 6.80 / 9.06 | 24 |
  | 24:8 (T6) | 3 | **78/96** | 13.68 / 10.79 | 32 |
  | churn 16:16 (T5) | 20 | **632/640** | 13.49 / 10.55 | 31 |

- WSL2 handled 32 concurrent streams (one `wsl.exe` each).
- 24:8 failed as on macOS: all 18 failures A's, curl exit 97, `RUNTIME_UNAVAILABLE: helper refused the proxy stream` (dial not finished in time). Same on Lima and WSL2, so not the runtime platform. The churn's 8 losses were dials, none `LAB_BUSY`. Half-close holds still occur with Cloudflare.
- Lesson: Windows PowerShell wraps a script's stderr `FAIL` line, so a check of the last two lines misread a failure as a stop.
- Teardowns clean; no helper fault.

### Tests on Windows and WSL2 at `91a958b` (2026-12-02)

The suites on Windows and WSL2 at the 46D.6A merge, then the first real dual-tunnel run on Windows (approved).

- **Windows:** Go test and vet passed. 7 Python tests failed on Windows-only limits (`os.symlink` needs a privilege, WinError 1314; no `os.geteuid`; no POSIX mode 0700); fixed in the tests: `CollectorTest` skipped off POSIX (its collector runs in the Linux guest), the mode checked on POSIX only.
- **WSL2 `-race`:** `TestMultiProxyGlobalStreamLimit` once got `AUTHORIZATION_DENIED` at a guest clock step. Steps go both ways (about +-1.2 to 1.9 s); a step back pauses the helper's verifier ("helper clock behind the latest time seen") and refuses every capability. Fixed in tests: `helperauth.NewVerifierWithClock` (the helper still uses `NewVerifier`) and `helperipc` test verifiers on the monotonic clock (`testVerifier`).
  - **Left:** test mints still read the real clock, so a forward step over `MaxIssueSkew` (4 s) between mint and check could still refuse.
- **Real dual-tunnel run** (output `%LOCALAPPDATA%\EgressLab\soak\dual-20261202-1953-91a958b`):
  - Runtime `91a958b` (helper `721fba4b`); earlier set kept in `/root/egresslab-bin-backup-8874ad82`.
  - `wg-CA-FREE-29.conf` and `wg-JP-FREE-20.conf` piped straight into `import.conf` and staged (`vpn_lab_compatible: true`), the Mac's helper stopped first (same keys). Profile A `profile_156714f52695b619` (CA-FREE-29); profile B `profile_0a460f619242a0dd` (JP-FREE-20) created via the API with endpoints 1080 and 1081.
  - Helper `-experimental-tunnel-slots 2`; each first probe `EVIDENCE_UNAVAILABLE`, the second passed.
  - `dual-wsl-smoke.ps1 -Rounds 20`: 20 of 20 each, holds unchanged; median 2.4 s / 1.2 s.
  - Teardown clean; profile B and both stages remain.
  - Fixed: `dual-wsl-smoke.ps1` wrote `Receive-Job`'s `PSComputerName`, `RunspaceId`, `PSShowComputerName` into each CSV row; it selects its own columns now.

### Stream close diagnostics (Step 46D.6A, 2026-12-02)

- **Confirmed for the 2 traced streams:** the endpoint's half-close bound held them after their download. curl closed its side, the endpoint forwarded the FIN at once, the destination sent nothing for 60 s, and `downloadIdleAfterFin` closed the stream. Meanwhile it kept its helper capacity, so the 32-stream churn got `LAB_BUSY`.
- **Not determined:** why the destination stayed silent (`target-closewrite-return` is local; it does not show the FIN arrived).
- **Not changed** (owner's decision): the timeout, `LAB_BUSY` retries and capacity.
- **Close trace** (`services/controller/internal/socks5/server.go`), only with `EGRESSLAB_TRACE_CLOSE=1`: `close_trace pid=… port=… at=… elapsed=… event=…` on the endpoint's stderr; `port` is the client's port; no address, credential or traffic. Events include `client-fin`, `target-closewrite-return`, `target-fin-frame`, `target-read-eof`, `download-idle-timeout`, `target-done`.
  - `target-read-eof` is not the destination's FIN: `ProxyStream.Read` returns `io.EOF` also for a closed or broken pipe or a bad frame; `ProxyStream.ReadEndedByFin` identifies the FIN frame, and `target-fin-frame` precedes it then. `target-done` also follows this side's own close, so it does not prove the helper returned capacity. Events after `relay-return` are side effects of the close.
  - `download-idle-timer-armed` is written after `idleMu` is released, so a blocked stderr cannot hold the timer's cleanup (no test; only timing would show it).
  - **Trace writes are synchronous: tracing is for diagnosis, not routine use.**
- **`dual-tunnel-load.py`:** per-row `local_port`, `http_version`, `started_utc`/`ended_utc`; `--max-filesize`; a planned total that must fit `--budget-mib` (default 64); `--connection-close` (diagnostic).
- **Checks:** macOS gofmt, vet (3 OSes), `go test -race ./...`; socks5 `-race -count=3` in Lima; 96 soak tests; 29 new mutations caught, and the 5 for the review changes.
- **Real run** (macOS with Lima, helper `2404f88`; churn 16:16 against `speed.cloudflare.com`): default 638 of 640 (2 held 60 s, 2 `LAB_BUSY` while they were held); `Connection: close` 637 of 640 (none held, but that does not separate the modes: the first default try also had none; 3 dial failures).
  - Lesson: the Mac idle-slept 16.5 min mid-run, froze the VM, the monitor's health expired and the helper faulted both labs. **A long real run must keep the Mac awake** (`caffeinate -s -i`).
  - Open then: 12:12 and 16:16 against our own server, then 24:8 again (run in 46D.6B.2).

### Resource and performance validation (Steps 46D.2–46D.5, 2026-12-02): not passed

Implemented together; no production change, no extra VPN.

**Not passed:** the churn got 626 of 640 (strict is 640); 24:8 lost 11 of 96 (dials not finishing in time; a per-address destination limit is a hypothesis). Layouts up to 16:16, the fake 4- and 8-tunnel churn and the phase comparison passed.

- **`scripts/soak/dual-tunnel-load.py`:** concurrent HTTPS downloads through two endpoints. `--layout A:B` (each 1-24, together at most 32, the helper's two-slot shares), `--bytes`, `--rate-kib`, `--rounds`, `--gap`, `--timeout`. One curl per client, credentials on stdin; results `ok`, `incomplete`, `unexpected-transport`, `failed`; `tls_ready_s` covers SOCKS, helper admission and dial, and TLS. Checks egress before and after, reservations after every round, credentials at the end. `requests.csv`, `summary.json` (no credentials, URL or address), written even when a round fails.
- `resource-benchmark.py` requires one helper with the same boot, PID and start time, and namespaces and tables equal to the endpoint count; `--stop-file` ends sampling.
- **`scripts/soak/compare-resource-phases.py`:** fails unless idle, active and drain come from one session, or if a proxy worker is in the drain's last six samples; descriptors or threads above the idle tail are listed for investigation.
- **Go:** `BenchmarkProxyCapacityScalable` (1/2/4/8 slots, 168-189 ns/op); `TestScalableProxyChurn` (4 and 8 fake tunnels, 10 rounds of 32 streams; capacity back to 0 each round; passed `-race -count=10`). Churn CPU profiles: Ed25519 verification 23-31%, the intent's regexp validation 13-16%, the relay 8-11%.
- **Checks:** `python3 -m unittest discover -s scripts/soak -p 'test_*.py'` (92 tests, macOS), 38 new mutations caught; macOS Go vet (3 OSes), `go test -race ./...`; Lima churn test and benchmark.
- **Real run** (macOS with Lima, build `2404f88`, 2 slots, P3 CA-FREE-29 and P4 JP-FREE-20, Cloudflare's speed test `https://speed.cloudflare.com/__down?bytes=…`; one session: idle 300 s, active 960 s, drain 300 s; no restart or fault):

  | Layout (A:B) | OK | TLS ready p95 A / B (s) | Peak established |
  |---|---|---|---|
  | 1:1 | 6/6 | 10.23 / 1.12 | 2 |
  | 4:4 | 24/24 | 9.54 / 0.76 | 8 |
  | 8:8 | 48/48 | 11.03 / 8.76 | 8 |
  | 12:12 | 72/72 | 13.17 / 4.87 | 24 |
  | 16:16 | 96/96 | 2.76 / 10.32 | 32 |
  | 24:8 | 85/96 | 10.12 / 2.26 | 32 |
  | churn 16:16 | 626/640 | 11.55 / 10.18 | 20 |

  - Egress matched before and after every run; no wrong listener; reservations unchanged.
  - 24:8: 11 of A's failed (`DESTINATION_UNREACHABLE` at the worker's 4 s timeout), as on 2026-11-30. The churn ran anyway (owner's decision), although the procedure runs it only if every layout passes.
  - Churn: 12 `LAB_BUSY` at admission, 2 dial failures; 7 completed streams stayed open 64-69 s after their download (investigated in 46D.6A), and every refusing round had such streams open.
  - Resources (`compare-resource-phases.py` passed):

    | Component | Idle tail | Active peak | Drain tail |
    |---|---|---|---|
    | Helper | 11.7 MiB, 8 fds, 9 threads | 13.0 MiB, 200 fds, 11 threads | 12.2 MiB, 8 fds, 11 threads |
    | Endpoint A | 7.9 MiB, 7 fds, 13 threads | 23.2 MiB, 79 fds, 36 threads | 12.4 MiB, 7 fds, 36 threads |
    | Endpoint B | 7.7 MiB, 7 fds, 13 threads | 21.7 MiB, 83 fds, 29 threads | 7.2 MiB, 7 fds, 29 threads |

    - CPU while active: helper mean 1.9% (max 6.1%), endpoints 1.1-1.3%.
    - **Investigate:** threads stayed at their peak (Go keeps OS threads); watch the count across repeated runs.
  - Limits: a 10 s sample misses most churn rounds; the Mac side covers only the two endpoints; "no proxy worker at the end of the drain" holds trivially, so the helper's descriptors returning to 8 is the real drain measure.
  - Teardown clean; P3's and P4's stages remain.

### Resource benchmarking harness (Step 46D.1, 2026-12-02)

- **`scripts/soak/resource-snapshot-linux.py`:** one JSON snapshot, as root in the runtime (`sudo python3 -I -`): EgressLab processes by `/proc/<pid>/exe` (also ` (deleted)`), CPU and start time from `stat` (parsed after the last `)`), memory, threads, descriptors; counts of `egresslab-lab-*` and `egresslab-hop-*` namespaces and `inet egresslab_ul_*` and `egresslab_xd_*` tables. Reads no command lines, environment or keys; enters no namespace; prints no name or address; refuses to run unless root.
- **`scripts/soak/resource-benchmark.py`** (macOS with Lima): `--phase idle|active|drain`, one or two `--endpoint-pid`, `--interval` 5-60 s, `--duration` 30-3600 s, `--out` (must not exist). Endpoints via `ps`, `ps -M`, `lsof -F f` (no arguments read); the runtime via `limactl shell … sudo -n python3 -I -`. CPU excludes kernel WireGuard work; one tick at 10 s is 0.1%. Stops if an endpoint PID is gone, replaced or not `egresslab-controller-lab`. No thresholds yet (they wait for a baseline).
- **Checks:** `scripts/soak/test_resource_benchmark.py` (24 tests, macOS), 33 mutations caught; the collector ran under Python 3.12 in the VM and matched `pgrep`, `/proc`, `ip netns list` and `nft list tables` with two tunnels up.
- **Real idle run** (build `2404f88`, 2 slots, 300 s at 10 s under `caffeinate -i`, no traffic): one helper, 2 namespaces and 2 tables throughout; no proxy worker; probe workers only at monitor checks; helper 11.5-11.9 MiB, 8 descriptors, CPU mean 0.42%; endpoints 5.0-5.1 MiB with unexplained simultaneous jumps to about 9.2 MiB. Teardown clean.
  - **Not run:** active and drain; all three phases must come from one session (46D.2 starts again).

### Real four-tunnel run (Step 46C.4B, 2026-12-02): not passed

Four tunnels came up at four addresses, but two stopped carrying traffic within two minutes; the smoke test never ran.

- Build `2404f88` (helper `96e4e930`), `-experimental-tunnel-slots 4`; `/etc/egresslab/helper-auth.pub` matched the controller key. P1 `profile_98e0aaeb5ef3564c` (CA-FREE-29, 1080), P2 `profile_3b12e9450758a345` (JP-FREE-25, 1081), P3 `profile_8ac0406712275d35` (MX-FREE-17, `proxy_ba8e8a7cdcaf0f93`, 1082), P4 `profile_25e63e05bc074f5d` (NL-FREE-126, `proxy_832bac8b52f9ade3`, 1083); four Proton VPN Free configs from one account, staged by piping into `import.conf` with no other copy in the VM.
- P1 and P2 failed their monitor checks right when P3 and P4 connected and were faulted ("monitor health expired"); P3 and P4 stayed healthy, no fault crossed. A faulted lab loses its underlay table, keeps its namespace and its hold until released. Each first `delete-lab` answered `LAB_BUSY` ("another profile's monitor check must run first"). Recreated P1 and P2 got no evidence.
- Each underlay table has its own fwmark and accepts only its own peer on UDP 51820; no shared state visible.
- **Cause not determined.** CA-29 alone on one slot afterwards reached `tunnel_configured` (interface configured; handshake not observed) but also got no evidence, so other tunnels were not the cause; something changed at the provider around 15:23:36-15:23:58 (server, key rejected, or connections still counted). JP-25 was not tried alone.
- Teardown clean; all four stages revoked (`wg-vault.json` empty); the four configs deleted from the Mac; P1 and P2 deleted. P3 and P4 remain, and so do P1's and P2's runtime bindings (`unbind-profile` needs a running helper).
- **New keys (16:00):** CA-FREE-29 (same server, new key) in P3 and JP-FREE-20 (new server) in P4, endpoints 1082 and 1083 (profile names still say MX and NL). `dual-tunnel-smoke.py --rounds 20` passed (20 of 20 each). So the old CA-29 key was no longer accepted; the simultaneous-connection limit is a likely trigger. **The two new stages remain in the vault.**
- **Current limit (owner's decision, 2026-12-02): with the Proton VPN Free account, only two tunnels run at the same time.** Steps 46C.4B and 46C.4C wait for configs allowing four or eight connections (a paid plan or several accounts).
- **Next:** four configs that can run at once, then repeat the step.

### Scalable smoke harness (Step 46C.4A, 2026-12-02)

`scripts/soak/multi-tunnel-smoke.py` drives the real four-tunnel run (46C.4B) and, once four passes, eight (46C.4C). Nothing ran against real tunnels in this step.

- Reuses (via `runpy`) `read_holds`, `Runtime.verify_owner`, `Runtime.controller_options` and `require` from `dual-tunnel-recovery.py`, and the controller call, hold lookup, credential check, curl request and classification from `dual-tunnel-smoke.py`.
- Arguments: `--slots 4|8`, one `--target PROFILE_ID ENDPOINT_ID` per tunnel (count = slots, all distinct), the runtime (`--lima-instance`, `--wsl-distro` or `--native`), `--rounds` (2–100, default 20), `--gap` (0–60 s, default 5), `--timeout` (1–120 s, default 60), `--source`, `--out`.
- Before the rounds: `check_ownership` (one runtime and helper epoch; every profile, reservation, namespace, generation and address distinct), `verify_owner`, and each endpoint on its own listener with the expected credential shape.
- Rounds: all N requests start together at a `threading.Barrier`; sources alternate. A mismatch or unexpected transport stops the run. After each round `verify_snapshot` checks the authority and every hold unchanged and re-verifies ownership, so a tunnel that recovered into another generation fails.
- End: `check_results` requires every round complete, one request per tunnel, all matched, and at least one round with all N in flight (`common_overlap`, measured at the client). Credentials unchanged; snapshot checked again. The CSV is written in `finally` and holds only labels `T1`…`T8` (no addresses, no credentials).
- Tests: `scripts/soak/test_multi_tunnel_smoke.py`, 23 tests (30 with `test_dual_tunnel_recovery.py`); offline `main` cases (fake controller, eight loopback SOCKS5 proxies and echo servers, kept outside the repo) for pass, isolation violation, generation change, shared address, wrong epoch, shared listener, silent endpoint and changed credentials.
- Mutations: 15/15 caught by unit tests, 5/6 in `main` by the offline cases. Survived: no snapshot at the very end (the per-round snapshot makes the same check a moment earlier).
- Verified on macOS: `python3 -m unittest discover -s scripts/soak -p 'test_*.py' -v`, `git diff --check`.
- 46C.4B command (macOS with Lima):
  ```sh
  python3 scripts/soak/multi-tunnel-smoke.py --controller services/controller/bin/egresslab-controller-lab \
    --slots 4 --lima-instance egresslab \
    --target <P1> <E1> --target <P2> <E2> --target <P3> <E3> --target <P4> <E4> \
    --rounds 20 --gap 5 --timeout 60
  ```
  Pass: 4 distinct addresses, 80 requests all matched, no mismatch, unexpected transport or reservation change. A dropped VPN or silent address source also fails it: a strict smoke test, not an SLA.

### Stalled handshake reclamation (Step 46C.3B, 2026-12-02)

Before: 40 connections that never sent a request held every pending slot until their 5 s deadline, so a release was closed unanswered although the reserve was free. Limits stay 40 pending, 32 general, 8 reserved.

- `pendingReadPool` (`pending_reads_linux.go`): when full, `admit` picks the oldest connection still reading and at least 500 ms old, marks it evicted under the pool mutex, closes it, and waits up to 100 ms for its handler to return the slot. It never releases the slot itself.
- `handle`: right after `ReadFrame`, `complete` marks the request read under the same mutex; if eviction came first the handler returns without answering. The 46C.3A prelude, slot handover and `closeThen` are unchanged.
- `ServeWith` checks the peer UID in the accept loop before admission (`admitPeer`), so another UID never holds or reclaims a slot. It is one method because tests cannot connect as another UID.
- Tests: `pending_reads_linux_test.go` (reclaim, protection of young and completed reads, 100 ms give-up, evicted request never dispatched, peer checked first, oldest evicted, nothing after shutdown, `TestServeReclaimsStalledHandshake` with 40 silent connections).
- Mutations: 11/14 caught. Survived and not covered: the accept loop calling `admit` instead of `admitPeer` (`handle` still refuses the peer; telling them apart needs another UID); eviction marked after the close (differs only in a tiny window); the 100 ms wait ignoring the cancel (shutdown up to 100 ms slower).
- Verified: macOS `go vet` (macOS, Linux, Windows), `go test -race ./...`, `gofmt`; Lima `egresslab` as a normal user: `go vet`, the new tests 100x and related tests 10x under `-race`, `go test -race ./...`.

**Server shutdown (Step 46C.3A).** Before: a listener failure left `ServeWith` waiting on streams whose context it never cancelled, and a silent connection kept its pending slot until the 5 s deadline even during shutdown. Capacity unchanged.

- `ServeWith` (`server_linux.go`) derives its own context and cancels it before waiting for workers, however the loop ends; planes and streams derive from it, so every stream closes.
- `handle`: until the request is read, a `context.AfterFunc` closes the connection on shutdown (no `INVALID_REQUEST` answer then); after the read the hook is stopped, and if it already ran or the server is stopping the handler returns.
- Tests (`server_shutdown_linux_test.go`): `TestPendingReadCanceledOnShutdown`, `TestShutdownKeepsAdmittedRequest` (catches the hook left armed), `TestServeListenerFailureCancelsStreams` (socket in a temp dir so runs cannot collide).
- Mutations: 5/6 caught. Not covered: the `INVALID_REQUEST` answer written during shutdown (differs only if the read fails for another reason just before the hook runs).
- Shutdown behaviour: a request read as shutdown begins gets no answer; a state-changing request not yet started is refused `RUNTIME_UNAVAILABLE`; a running one finishes. A listener failure now cancels recovery scans and policy reads, as a normal shutdown does.
- Verified: same macOS and Lima set as 46C.3B (new tests 50x under `-race`).

**Multi-tunnel proxy with fake tunnels (Step 46C.2C).** Four and eight profiles relay real TCP through one IPC server to local echo servers; tunnels fake, no Internet, no production change.

- `newScalableProxyFixture` (`multi_tunnel_proxy_linux_test.go`): each profile gets its own namespace and a fixed test destination (never dialed) routed to its own echo server; any other pair is refused as a cross-profile dial. `openBatch`, `requireCapacity`, `requireRefused` helpers.
- `TestScalableProxyFairnessAndRelease` (4, 8): the first profile takes its share plus the whole burst pool (20 with four, 18 with eight); one more is `LAB_BUSY` without consuming the capability; others open their reserved share (4 or 2) for 32 streams; a further stream is `LAB_BUSY`, an unsigned one `AUTHORIZATION_DENIED`. Releasing the first profile with every general slot taken closes only its streams and retires only its generation; capacity drains to zero.
- `TestScalableProxyMonitorFault` (4, 8): a monitor fault closes only the victim's stream and plane and retires only its generation; others still echo, helper not blocked (~6 s per case).
- Mutations: 7/7 caught.
- Verified: macOS vet (3 OSes) and `go test -race ./...`; Lima `egresslab`: `^TestScalableProxy` 10x under `-race`, `go test -race ./...`.

### Concurrent monitor and fault isolation with fake tunnels (Step 46C.2B, 2026-12-02)

Tests only: the monitor scheduler's per-profile checks with four and eight profiles.

- `newScalableMonitorFixture` (`multi_tunnel_monitor_test.go`) behind `blockingMonitorBackend`.
- `TestScalableMonitorCapacityAndFaultIsolation` (4, 8; none, half, all faulted; faults are a failed probe or a changed egress address): every check starts once at once; extra dispatches start nothing; faulted profiles report `errLabFaulted`, are cleaned up once and retired; healthy ones renew and keep their records; no global block.
- `TestScalableSlowMonitorIsolation` (4, 8): one hanging probe never blocks the others' renewals, is never started twice, and when it fails only that profile is faulted.
- Mutations: 7/7 caught.
- Verified: macOS 100x under `-race` plus full suite and vet; Lima `egresslab` 30x and full `-race` suite.

### Multi-tunnel lifecycle and isolation with fake tunnels (Step 46C.2A, 2026-12-02)

Tests only: four and eight profiles on fake backends, no WireGuard or network.

- `newScalableAdmittedProfiles(t, slots)` (`multi_tunnel_scalability_test.go`): per profile its own lab, namespace, fake tunnel, generation, reservation and test egress IPv4 (data only).
- `TestScalableLifecycleAdmission` (1, 2, 4, 8): all published with leases; one more `CreateLab` answers `errTunnelSlotBusy`, reaches no backend, consumes no capability.
- `TestScalableConcurrentWindowsAndRelease`: all hold windows at once; releasing one retires only its generation.
- `TestScalableGlobalBlock`: every plane cancelled and closed, no record retired.
- Mutations: 6/6 caught (the missing slot check only by the single-slot case, since `precheckTopologyBuild` refuses first with more slots).
- Verified: macOS `^TestScalable` 100x under `-race`, full suite, vet; Lima 30x and full `-race` suite.

### Review: plane close order and connection slot handover (2026-12-02)

- P1 fixed: a global block could return before a plane closed, because `invalidateAuthorizationLocked` unpublished the plane (`Swap(nil)`) before closing it.
  - This caused the `TestMultiProxyGlobalBlock` failures; no egress leak was seen.
  - Now the plane is closed first and unpublished after (`CompareAndSwap`). No new plane can be published in between: the caller holds the profile guard or the exclusive lock.
  - Test: `TestInvalidationUnpublishesOnlyAClosedPlane`. With a 20 ms pause injected, 0/40 failures against at least 12/40 before.
- P2 fixed: the pending slot was returned right after the read, before the general or reserved slot was taken, so 40 + 32 + 8 was not a hard limit. `handle` now keeps the pending slot until it holds the next slot, and returns every slot only after the connection is closed: at most 80 connections handled at once. Tests: `TestServeAnswersBusyWhenFull`, `TestServeHandsPendingOverToTheReserve` (they hold the answer by filling the socket from the server side).
- Mutations: 6/7 caught. Not covered: a slot returned only after the close (a few instructions apart); no plane published between close and unpublish (rests on the guard code).
- Verified: macOS full `-race` suite and vet; Lima `egresslab`: `TestMultiProxyGlobalBlock` 100x on the final tree, related tests 20x and 5x, full `-race` suite.

### Configurable tunnel slots (Step 46C.1, 2026-12-02)

The helper starts with 1, 2, 4 or 8 managed tunnel slots. Only startup configuration and limits changed; four and eight were not claimed to work in a real runtime (46C.2–46C.4).

- `generation_probe.go`: `ValidConfiguredTunnelSlots` (1, 2, 4, 8, never above `maxManagedLabs`); `NewGenerationProbeLifecycleWithSlots` replaces `NewExperimentalDualTunnelLifecycle`; `NewGenerationProbeLifecycle` keeps one slot.
- `egresslab-helper`: `-experimental-tunnel-slots N` (default 1).
  - `-experimental-dual-tunnel` still means 2; both flags together are refused even with the same value (`resolveTunnelSlots`, `flag.Visit` tells an explicit 1 from the default).
  - `validateExperimentalTunnelSlots` runs first in `run()`, before anything is read or created; more than one slot needs the full setup.
  - With `-enable-multi-probe` and more than one slot the helper logs `EXPERIMENTAL: multi-tunnel runtime enabled; maximum N tunnels` (replaces the dual-tunnel line; no script read it).
- Stream shares (46B): 32 for 1 slot; 8, 4, 2 reserved for 2, 4, 8, plus the shared 16.
- Tests: `tunnel_scalability_test.go`, `tunnel_slots_linux_test.go`, `probe_flags_linux_test.go` (`TestExperimentalTunnelSlotsRefused`); `TestExperimentalDualTunnelLifecycle` removed with its constructor. Mutations 16/16 caught.
- Not covered: `main()` (flag parsing, `flag.Visit`) and the lifecycle `run()` builds (needs root, kernel, vault). No helper was started with the new flag.
- Verified: macOS 100x targeted under `-race`, full suite, vet (3 OSes); Lima `egresslab` helper tests 30x and full `-race` suite.

### Review of Step 46B (2026-12-02)

- P2-1, kept by design: a removed profile's streams hold their slots until their handlers return, so a successor can briefly see `LAB_BUSY`. Every removal path closes the streams first. Counters are never released by force, which could let more than 32 streams relay. Test: `TestMultiProxyCapacityDrains` (release and monitor fault).
- P2-2 fixed: the 40 connections were one pool, so 32 streams plus 8 idle connections left nothing for a release. Now (`connection_slots.go`):
  - 40 pending slots (peer check and request read, at most 5 s)
  - 32 general (a stream takes one only after `Verifier.Check`, so an unsigned request gets `AUTHORIZATION_DENIED` under any load)
  - 8 reserved for control requests (control overflows into general only when the reserve is full; streams never take the reserve).
  - A read request with no slot gets `LAB_BUSY`, operation echoed, nothing done or consumed. Only a full pending pool closes without an answer.
- Open: 40 silent connections from the allowed UID can still fill the pending pool, each for up to 5 s (partly addressed in 46C.3A/46C.3B).
- P3 not changed: a stream signature is verified twice (`Check`, then consumption); one Ed25519 verification is about 43 µs on the Mac. To be measured under load in 46D.
- Tests: `connection_slots_test.go`, `TestServeAnswersBusyWhenFull`, `TestMultiProxyControlReserve` (33rd stream `LAB_BUSY`, `helper-info` still answered). Mutations 11/11 caught.
- Verified: macOS full `-race` suite and vet; Lima new tests 20x and full `-race` suite. An earlier run failed `TestMultiProxyGlobalBlock` once (cause later found: plane close order) and `TestManagedMultiProbeNoAnswer` once with `WALL_CLOCK_STEPPED` (VM clock).

### Per-profile fairness (Step 46B, 2026-12-02)

The helper keeps 32 streams in all; each profile has a reserved share and the rest is a shared burst pool.

| Tunnel slots | Reserved each | Shared pool | Most for one profile |
|---|---|---|---|
| 1 | 32 | 0 | 32 |
| 2 | 8 | 16 | 24 |
| 4 | 4 | 16 | 20 |
| 8 | 2 | 16 | 18 |

- `proxyCapacityShares(tunnelSlots)`: one slot gets everything; otherwise `32 / (2 × slots)` reserved each plus 16 shared; fewer than 1 or more than `maxManagedLabs` refused.
- `tryAcquire(profileID, tunnelSlots)`: total at most 32; below its share a profile takes nothing from the pool; at or above, only while pool use is below the pool. Pool use is summed from per-profile counts under the same mutex (no second counter to drift).
- `serveProxyStream`: after the shape check, `Verifier.Check` runs all signature and replay checks without consuming; a failure gets `AUTHORIZATION_DENIED` and is never charged. Then a slot is taken and the capability consumed (checked again).
- Tests: `proxy_capacity_fairness_test.go`, `TestProxyCapacityShares` (exact table values), `TestMultiProxyProfileShare` (A 24 streams, 25th `LAB_BUSY`, B still opens 8). Mutations 9/9 caught.
- Verified: macOS `TestProxyCapacity` 100x under `-race`, full suite, vet; Lima targeted 30x and 10x, full `-race` suite.

### Stream capacity accounting (Step 46A, 2026-12-02)

The 32-stream limit (queued, dialing and relaying) is now also counted per profile; no per-profile quota yet (that is 46B).

- `proxyStreamCapacity` (`proxy_capacity.go`): total plus per-profile counts under one mutex (`LabLifecycle.proxyCount` becomes `proxySlots`). `tryAcquire(profileID)` refuses an invalid profile and a full helper; release runs once, so a double release never frees a later handler's slot; entries are removed at zero; `snapshot` returns a copy.
- A slot lives for the IPC handler (admission until `serveProxyStream` returns), so a recovered profile's old streams keep their slots until they end.
- Order in `serveProxyStream`: `validateProxyRequest` (shape, no slot), then the slot (full helper: `LAB_BUSY`, capability unconsumed), then consumption; every later return releases the slot.
- Tests: `proxy_capacity_test.go` (128 concurrent requests admit exactly 32), `TestMultiProxyIndependentPlanes`, `TestMultiProxyGlobalStreamLimit`, `TestProxyStreamAbandonedRequest`, `TestProxyStreamRefusals`. Mutations 9/9 caught.
- Verified: macOS and Lima full `-race` suites. One `TestMultiProxyGlobalBlock` failure ("a plane survived the block") was logged in `docs/NEXT_MILESTONES.md`; later traced to the plane close order (fixed in "Review: plane close order and connection slot handover").

### Independent fault and recovery (Step 45C, 2026-12-02)

Profile A's tunnel is faulted on purpose; A must recover alone while B keeps its reservation, generation and address. Setup as in 45B.2 (one runtime, one helper with `-experimental-dual-tunnel`, two profiles with configs giving different addresses, two holds, two SOCKS5 endpoints). On Windows the reservation authority is that machine's own: never copy a journal between machines.

- Both endpoints run with recovery (`-approve -recover -recover-ip same -recover-attempts 3 serve-endpoint <ID>`), so a B supervisor that mistook A's fault for its own would show.
- `scripts/soak/dual-tunnel-recovery.py` (reuses `dual-tunnel-smoke.py` via `runpy`):
  - Root commands via `wsl.exe -d <distro> -u root --` (`--wsl-distro`), `limactl shell --workdir / <instance> sudo` (`--lima-instance`) or `--root-command` (e.g. `sudo`). It runs only `ip netns list` and one `ip -n <ns> link set wg0 down`; the namespace must match `egresslab-lab-` plus 16 hex digits.
  - Before the fault: both holds with 45B.2 ownership checks, credentials, namespaces present, one matching request each. Without `--approve-fault` it stops there.
  - The fault: wg0 down in A's namespace once; both endpoints requested continuously (`--interval`, default 3 s). Holds read every 2 s; B's hold must stay identical (ID, address, namespace, generation, helper epoch, runtime); B may not go more than `--max-b-gap` s (default 90) without a match; never a mismatch or unexpected transport; A's new hold must be served within `--deadline` s (default 300).
  - After: `--settle` matches each (default 3); A keeps profile, runtime, helper epoch and address with a new reservation, namespace and generation; B unchanged; credentials unchanged; A's old namespace gone.
  - It never releases, deletes or restarts anything. The CSV holds no addresses or credentials.
- 45C.1 changes:
  - `Runtime.verify_owner` checks via `helper-info` and `list-labs` that the helper (authorization configured, runtime ID, helper ID, key fingerprint) and labs (`tunnel_configured`) own each hold; also in checks-only mode and right before the fault, when authority and holds must be exactly as first read.
  - A `--root-command` other than `sudo` or `sudo -n` reads but never injects.
  - Gaps use the monotonic clock (`maximum_match_gap` counts past and current gaps); B's limit is checked every loop and at the end.
  - `check_reservations` requires B unchanged at every read, and A's new hold unchanged once seen.
  - CSV written in `finally`; the fault is inside the `try`.
- Tests: `scripts/soak/test_dual_tunnel_recovery.py` (7 tests; `python3 -m unittest discover -s scripts/soak -p 'test_*.py'`) and an offline harness with fake `limactl`, fake controller and loopback SOCKS5/echo servers.
- Run:
  ```powershell
  python .\scripts\soak\dual-tunnel-recovery.py --controller .\services\controller\bin\egresslab-controller-lab.exe `
    --profile-a <A> --profile-b <B> --endpoint-a <EA> --endpoint-b <EB> `
    --wsl-distro Ubuntu-22.04 --approve-fault --deadline 300 --max-b-gap 90
  ```
  ```sh
  python3 scripts/soak/dual-tunnel-recovery.py --controller services/controller/bin/egresslab-controller-lab \
    --profile-a <A> --profile-b <B> --endpoint-a <EA> --endpoint-b <EB> \
    --lima-instance egresslab --approve-fault --deadline 300 --max-b-gap 90
  ```
  Then `dual-tunnel-smoke.py --rounds 20`. Teardown as in 45B.2.
- Result on macOS and Lima (2026-12-02, `services/` as of `7e7ec02`, helper `b0302a95`), 10/10 acceptance criteria met:
  - A's hold released at 4.3 s, new hold at 10.5 s, address served again at 15.8 s; found by A's own traffic window ("network configuration drifted: addresses"), recovered in 1 of 3 attempts.
  - B logged no recovery, hold identical, 6/6 matched, longest gap 10.1 s (limit 90 s).
  - No mismatch or direct connection; one `Traffic window fault`, no containment or `LAB_BUSY`; smoke afterwards 20/20 each.
  - Teardown left no namespace, table, probe/proxy process or socket; both stages revoked.
- Windows: not run at this step; the script later ran on Windows and WSL2 in Step 47 (see "Traffic window, cleanup ownership and the dual-tunnel soak").

### Real dual-tunnel runtime (Step 45B.2, 2026-12-02)

First real run of the multi-profile path: two profiles, two VPN configs, two holds, one runtime, one helper with `-experimental-dual-tunnel`. Not run through two copies of `windows-wsl.ps1`, since each starts and stops its own helper.

- Procedure:
  - Build every binary from one commit; install only after old holds are released and the old helper stopped (signing key, vault and reservation authority are kept).
  - Stage profile B's config while no helper runs.
  - Start the helper with the flag (logs `EXPERIMENTAL: dual-tunnel runtime enabled; maximum 2 tunnels`; since 46C.1 `EXPERIMENTAL: multi-tunnel runtime enabled; maximum 2 tunnels`).
  - Create, connect, probe and reserve A, then B. Check both holds: same runtime and helper epoch, one authority, different namespaces, generations and addresses.
  - Serve both SOCKS5 endpoints (1080, 1081) without `-recover`, then run the smoke script.
  - Read `ip netns list`, `nft list tables`, `list-labs` from outside, never inside a live namespace. Expect two namespaces, two underlay tables, two `tunnel_configured` labs.
  - Teardown: stop endpoints, release both holds (both receipts `generation_retired: true`), then delete both labs, stop the helper last.
  - On `LAB_BUSY`, read the state and repeat only what did not happen. Never retry or bypass unconfirmed preparation, `STATE_UNCERTAIN` or `EGRESS_IP_COLLISION`.
- `scripts/soak/dual-wsl-smoke.ps1` tests both endpoints at once and starts, stops or reserves nothing:
  - Before: exactly one hold per profile, ownership as above, two different listeners on 127.0.0.1 with hex credentials.
  - Requests: two jobs, rounds 5 s apart, alternating `api4.ipify.org` and `ifconfig.co/ip`. curl's config (credentials included) goes in on stdin (`-q --config -`), never on the command line; `noproxy = ""` overrides `NO_PROXY`. The connection must be to the endpoint's own listener and the body the profile's reserved address; a mismatch or unexpected transport stops the run.
  - After: all matched, at least one A/B overlap, holds unchanged. CSV in `%TEMP%` (`-OutFile`).
  - PowerShell 5.1 details: command output joined before `ConvertFrom-Json`; no parameter named `$profile` (automatic variable).
- Windows result (2026-12-02, `91a958b`): 20/20 each, overlapped; median 2.4 s (A) and 1.2 s (B).
- `scripts/soak/dual-tunnel-smoke.py`: same checks with only the Python standard library and system curl, for macOS, Linux and Windows. Arguments `--controller`, `--profile-a/-b`, `--endpoint-a/-b`, `--rounds`, plus `--gap`, `--timeout`, `--source`, `--out`. Proxy variables removed from curl's environment; a mismatch stops both workers; the CSV and output never contain addresses or credentials. Tested offline with a fake controller and loopback SOCKS5/echo servers.

#### macOS and Lima run (2026-12-02)

Controller native on macOS; helper in `egresslab` with `-experimental-dual-tunnel`, built from `7e7ec02` (`GOARCH=arm64`, helper `b0302a95`); the Mac's own reservation authority.

- Before: profile B was still bound to `egresslab-b`; its alpha.4 helper was started briefly with the lab lifecycle only to run `unbind-profile`. Build installed with no helper and no hold; both configs staged through `/dev/shm`.
- Each first probe right after connect answered `EVIDENCE_UNAVAILABLE` (`cloudflare_trace`: `HTTPS_NO_ANSWER`); the next, 5 s later, passed. No `LAB_BUSY`, uncertainty or collision.
- Smoke (`dual-tunnel-smoke.py --rounds 20`): 20/20 each, overlapped, holds unchanged; median 1.8 s (A) and 1.5 s (B), max 11.2 s; 19 healthy monitor checks, no fault or containment.
- Teardown: both `generation_retired: true`; 0 namespaces, tables, probe/proxy processes and sockets; stages revoked.
- Left: `egresslab` keeps the `7e7ec02` build, `egresslab-b` alpha.4; profile B is now bound to `egresslab`.
- Acceptance 10/10: same runtime and epoch, separate namespaces and generations, two public addresses, 20/20 each, overlap, no connection outside the SOCKS5 listeners, reservations unchanged, both generations retired, no kernel leftovers.

### Health-aware admission and an experimental dual-tunnel runtime (Step 45B.1, 2026-12-02)

Opens the two-tunnel limit outside test fixtures, behind a flag, after fixing the 44B gap where a waiting topology operation could hold another profile's monitor check off until its health expired.

- Monitor beside a waiting operation: `tryMonitorReader` (`topology_admission.go`) and mode `profileOperationMonitor` (`profile_operation.go`). Another profile's `monitorProfilePreparedOnce` takes the read lock beside a waiting ticket, never an admitted one. The waiting operation's own profile's check does not enter (it would hold the guard the operation needs); the ticket records its profile. Every other shared operation is still refused during the wait.
- `checkTopologyHealthLocked` (`topology_health.go`): once a topology operation is admitted with more than one slot, after the lost-ownership check, it answers `LAB_BUSY` ("another profile's monitor check must run first") while another profile's prepared lease has stale health, a check due (`monitorDueLocked`), or less than 35 s left (30 s check budget plus 5 s margin).
  - Not applied to the caller's own profile or under a helper-wide block (teardown stays possible).
  - Health TTL stays 60 s. Nothing consumed; ticket released; a divergent registry requests containment.
- Runtime: `NewExperimentalDualTunnelLifecycle` sets two slots (later replaced in 46C.1). `-experimental-dual-tunnel`; `validateExperimentalDualTunnel` at the start of `run()` requires key, lifecycle, vault, tunnel, `-enable-multi-probe` (not `-enable-probe`) and `-enable-proxy`. Default constructors keep one slot; no launcher or service passes the flag.
- Tests: `topology_health_test.go` (boundaries 36/35 s pass, 34 s refused; capability kept on refusal; own profile, block, admitted writer, recheck, one slot, divergent registry), `TestTopologyOperationWaitsForReader`, `TestExperimentalDualTunnelFlagRefused`. Mutations 20/20 caught.
- Verified: WSL as a normal user, `-race` targeted 100x and 20x, `./cmd/egresslab-helper`, `./...`, vet; Windows `go test ./...` and vet. Build `4b605d8a` not installed (WSL still ran helper `8874ad82`); no helper started with the flag.
- Review fixes: the own profile's check competing with its waiting teardown; an admitted-writer test that could not fail; missing recheck and connect cases; the `LAB_BUSY` message ("every managed tunnel slot is held"); one-tunnel statements in `PRIVILEGED-HELPER.md`.
- Left as is: the startup log line precedes later checks that can still refuse the start; the lifecycle switch's experimental case has no test (needs a real start).
- Now reachable with the flag, unchanged: other profiles' streams pause while a topology operation waits; a release during a wait drops its streams, gives up after 5 s with `LAB_BUSY` and keeps its hold; the health check is at admission only; a foreign check that keeps answering softly holds topology operations off; older one-slot items (cleanup gap under late containment, window lookup by reservation, policy reads blocked by another profile's faulted lab) are in `NEXT_MILESTONES.md`.
- Not done at this step: no run of two real tunnels (that is 45B.2); the soak scripts still manage one helper per tunnel.

### Real-kernel concurrent isolation (Step 45A, 2026-12-02)

`TestManagedTunnelRegistryRealKernel` gains two parts (`managed_concurrent_real_linux_test.go`) on two synthetic tunnels; no VPN, Internet or application traffic.

- `testRealConcurrentWindows`: wrong generation or address refused (`ErrManagedTunnelUncertain`), no gate opens. Both nftables gates open at once through `WithTrafficWindow`, each UID's gate verifying only in its own namespace; a second window for A gets `ErrTrafficGateBusy`; the manager's write lock cannot be taken. A is cleaned up while B's gate stays open and verifies.
- `testRealConcurrentCleanup`: A and B cleaned up at once (a wrapper holds each real `ip -n <lab> link del dev wg0` until both arrive); both untracked and sealed, no underlay table left.
- Ran in a separate WSL distribution `egresslab-kernel` (Ubuntu 22.04, root only, `nftables` 1.0.2, `wireguard-tools`; no vault, key, profile or helper). It isolates less than it seems: WSL2 distributions share one kernel and one root network namespace (same `net:[4026531840]`), so tables and links are visible from `Ubuntu-22.04` too; its helper was stopped and its precheck clean before and after. Test binary built with `go test -race -c` in `Ubuntu-22.04`, copied to `/root`.
- Results: 61 runs passed (3.2–3.5 s each). Medians over 50 runs: both gates open 112 ms; A's cleanup beside B's window 189 ms; B's window 566 ms; concurrent retirement 287 ms. A gate lives 10 s and a window must end 1 s before, so B keeps more than 8 s margin. Inventory before and after: no namespaces, tables, WireGuard links or helper.
- Known gap: a real `ip link del` cancelled after the kernel removed the link leaves the tunnel tracked with its link "not found"; the test cleanup then leaves the namespace and table for `egresslab-lab-recover`. Not seen in 61 runs.
- Not done: no mutation testing against the real kernel (a broken cleanup as root could leave tables, which may not be force-deleted); not run on Lima; `egresslab-kernel` is still installed.

### Untouched connect refusals: `UNDERLAY_UNAVAILABLE` (2026-12-01)

Regression from the MTU fix (`e1933a3`): a connect whose route lookup or endpoint resolution failed (both before any kernel change) answered `STATE_UNCERTAIN`, faulted the lab, and stopped controller recovery for good.

- Agent: `connectConfigLocked` wraps only `ErrEndpointResolution` and `ErrManagedUnderlayMTU` in `ErrManagedUnderlayUnavailable`.
- Helper: `adaptConnectError` maps the mark to `helperipc.ErrUnderlayUnavailable` (unmarked errors are not mapped); `connectTunnelLocked` treats it like `ErrStageNotFound` (attempt retired, lab back to `sealed`) and answers `UNDERLAY_UNAVAILABLE`; a failed retirement still answers `STATE_UNCERTAIN`. The capability is consumed.
- Controller: `labruntime` knows the code; `recoveryTerminal` excludes it, so recovery deletes the attempt's lab, backs off and retries.
- Mixed versions: helper, `egresslab-helperctl` and controller must be updated together. An older controller reads the code as `INTERNAL`, which its connect step turns into terminal `STATE_UNCERTAIN` (the lab is in fact sealed); an older `egresslab-helperctl` prints `INTERNAL`; an older helper still answers `STATE_UNCERTAIN`.
- Limitation: lasting conditions are also labelled retryable (underlay MTU under 656, a DNS answer in a refused range), so recovery spends its attempts on them; the operation's 80 s timeout during the lookup also reads as `UNDERLAY_UNAVAILABLE`. Both are still refusals before any change.
- Tests: `TestManagedTunnelLaterFailureIsNotUnderlay`, `TestAdaptConnectError`, `TestUnavailableUnderlayLeavesLabSealed`, `TestServeEndpointRecoveryRetriesAnUnavailableUnderlay`, `TestDecodeFailure`, `TestTunnelIPCCodes`. Mutations 10/10 caught.
- Verified: Windows `go test ./...` (both modules) and vet (3 OSes); WSL `-race ./...`. No real run: the installed WSL binaries did not contain the change.

### Topology admission and teardown priority (Step 44B, 2026-12-01)

With several slots, create, connect, disconnect and delete used `TryLock` on `LabLifecycle.mu` and got `LAB_BUSY` whenever any profile held it shared, so overlapping checks, probes and windows could keep them out indefinitely (open item from Step 42). Controller side: Step 44A.

- Admission (`topology_admission.go`): at most one topology ticket, waiting or admitted; while it exists `tryReader` and `tryWriter` refuse. A teardown replaces a waiting build; nothing replaces an admitted writer or a waiting teardown; everything else gets `LAB_BUSY` at once (no queue). Tickets are never reused, so an old waiter's `end` cannot remove its replacement.
- Wait (`lockTopologyOperation`, `topology_operation.go`):
  - Checked before the wait: shutdown, lost ownership, a teardown's capability, missing lab or other namespace, a build's creation block, a build's capability (`Check`; consumed after admission), and refusals the lock would not change (`precheckTopologyBuild`: every slot held, lab exists; for connect no lab, other namespace, tunnel present, no slot). Each is checked again under the lock. Not read before the wait: a faulted state (a probe shows one briefly) and the lab count (may include another profile's create that rolls back; `LAB_LIMIT` is terminal for the controller).
  - The ticket polls every 20 ms for the profile guard, then the exclusive lock. Builds wait up to 20 s, teardowns up to 35 s. Context, server context, shutdown, lost ownership, a creation block (builds) and a lost ticket end the wait at once.
  - A build that had to wait gives up with `LAB_BUSY` once less than 10 s of its capability is left (`topologyCapabilityReserve`), measured on the monotonic clock from arrival. The wait spends the operation's 80 s.
- Callers: `execute` wraps `executeWithAdmission(admissionCtx, ctx, …)` (server context for admission, `labCtx` for the operation). Shared paths (`snapshot`, `readMultiProbePolicy`, `resolveTrafficWindowState`, profile operations) take `tryReader`; the exclusive profile lock takes `tryWriter`. Containment finalization, the monitor's divergence check and `Close` still take `LabLifecycle.mu` directly.
- One slot: unchanged, no ticket. Nothing outside tests raised `maxSlots`, so no real run was possible at this step.
- Deviations from the spec and why:
  - A capability running out during the wait answers `LAB_BUSY`, not `AUTHORIZATION_DENIED`: the controller treats the latter as terminal and retries `LAB_BUSY`; `MaxTTL` 30 s against a 20 s wait; `Unexpired` is false while the wall clock reads behind (Lima does this every 30 s).
  - Builds are pre-checked like teardowns, otherwise a doomed build held every other profile off for 20 s, repeated by the controller's 250 ms / 45 s retries.
  - Shutdown and lost ownership are checked before authorization (a delete of a missing lab under quarantine still answers `STATE_UNCERTAIN`). Waits are package variables so tests can shorten them.
- Tests: `topology_admission_test.go`, `topology_operation_test.go`, `topology_operation_linux_test.go`. Mutations 38/38 caught (the first run found four survivors and the pre-checks three more; tests added for each).
- Verified: Windows `go test ./...`, vet (3 OSes), gofmt; WSL normal user `-race` `TestTopology` 100x, related 32 tests 20x, `-race ./...`, vet.
- Review (separate agent): no deadlock, leaked ticket or guard, consumed capability on a refused path, unbounded wait or wrongful preemption. Recorded, not changed: another profile's tunnel can fault after a long wait; other profiles' streams pause; a release during a wait drops its streams and keeps its hold. Left: the single-slot path also refuses once the server context ended; a disconnect of a lab with no tunnel gets teardown priority.
- Open (in `NEXT_MILESTONES.md`): another profile's monitor health during a long wait (fixed in 45B.1); shared operations busy during the wait, paused streams, releases past 5 s; the budget left after a wait.

### Real run on Windows and WSL2 at `99a1868`, and the tunnel MTU from the underlay (2026-12-01)

First real WSL2 run since the modules moved to `go 1.26` (`f300ec1`).

- Tests passed first: Windows (Go 1.26.11) test and vet for both modules; WSL normal user (Go 1.27.4) vet, `-race ./...`, targeted repeats.
- Runtime: `99a1868` built on Windows (`-trimpath`, `CGO_ENABLED=0`) into `/usr/local/bin`; the `c5b661f` set backed up in `/root/egresslab-bin-backup-c5b661f`.
- Defect: HEAD could not verify egress (all 8 probes `cloudflare_trace` `HTTPS_NO_ANSWER`).
  - A/B showed the worker was the cause: `go 1.23` binaries carried `DefaultGODEBUG=…tlsmlkem=0…`; under `go 1.26` TLS offers X25519MLKEM768 and the ClientHello grows to about 1.5 KB.
  - The VM's `eth0` has MTU 1360 and `wg0` had 1420, so a full inner packet (1480 bytes encrypted) must be fragmented. A capture showed the first 1368-byte segment retransmitted five times, never acknowledged.
  - Likely lost fragments on the host path (not proven); no "fragmentation needed" came back. The lab firewall accepts established TCP only and would drop such ICMP anyway (in `NEXT_MILESTONES.md`).
  - The controller's DNS over HTTPS (to Google Public DNS) through the tunnel failed the same way.
- Not explained: a 3 KB request header and a Go ML-KEM hello through the proxy worked before the fix (maybe the relay writes in small pieces; a capture of a proxied flow, which needs a hold, would tell).
- Fix (`managed_tunnel_mtu.go`): a config without an MTU gets one derived as wg-quick does, in `connectConfigLocked`, after endpoint pinning and link/fwmark selection, before tracking or any kernel change.
  - Lookup: `ip -4 -json route get <endpoint> mark <mark> ipproto udp dport <port> uid 0` in the root namespace (routed as WireGuard's own socket).
  - Value: the device MTU (`ip -json link show dev <dev>`) or the route's lower `mtu` metric, minus 80, capped at 1420.
  - Refused with `ErrManagedUnderlayMTU` before anything is created: failed lookup, unknown metric form, device answering under another name, result under 576.
  - A config's own MTU is kept without lookup. In WSL `wg0` gets 1280 (MSS 1240).
- Tests: `managed_tunnel_mtu_test.go` (fake kernel answers in iproute2 5.15 shape; 1500→1420, 1360→1280, 9000→1420, 656→576, twelve refusals). Mutations 19/19 caught (on Windows). Review confirmed iproute2 5.15 and 6.8 print `metrics` as `[{"mtu":N}]`.
- Logged in `NEXT_MILESTONES.md`: a failed lookup ends a recovery (later fixed by `UNDERLAY_UNAVAILABLE`); the MTU is read once and from the first hop only; a learnt path MTU counts.
- Real soaks (30 min each, `wg0` down at 10 min, 3 recovery attempts):

  | Run | Runtime | Requests | Recovery |
  |---|---|---|---|
  | `run-20261201-1924-99a1868-nomlkem` | HEAD, worker with `tlsmlkem=0` | 106/116 matched, 10 curl 97 (1 at fault, 9 DNS) | ~5 s, same address |
  | `run-20261201-2003-mtufix` | first fixed helper | 115/116, failure at the fault | ~15 s, same address |
  | `run-20261201-2334-mtufix-8874ad82` | final helper `8874ad82` | 115/116, one curl 97 6 s after the fault | ~20 s, same address |

  All recovered in attempt 1 of 3, released with `generation_retired: true`, left nothing. Final run: WSL clock stepped +1.0–1.1 s every 33 s (54 steps), 81 healthy checks, 4 soft, 4 clock refusals; median 2.9 s, p95 9.9 s. A download cut by the fault drained for about 6 min, then curl 56 (the slow-client finding).
- Soak script fix (`windows-wsl.ps1`): the error code regex `-match '([A-Z_]{6,})'` ignored case, so every failure read "controller" and the `EVIDENCE_UNAVAILABLE` retry never ran. It now takes `: CODE:` with `-cmatch`; uncoded errors log as `error`. Not yet exercised in a real failure.
- Installed after this: HEAD runtime with helper `8874ad82` and worker `ec201d0a`.

### Contention-aware recovery in the controller (Step 44A, 2026-12-01)

Before: a `LAB_BUSY` from another profile's operation stopped a recovery at once, and three busy lab lists in a row stopped a healthy endpoint. Helper side: 44B.

- `retryRecoveryContention` (`recover_contention.go`): retries only on `LAB_BUSY` and, where allowed, `RESERVATION_BUSY`; every 250 ms for up to 45 s (`recoveryBusyWait`, `recoveryBusyGap`). A stop (`recoveryStop`), terminal codes (`STATE_UNCERTAIN`, `LEASE_PREPARATION_UNCONFIRMED`, …) and other answers (`RUNTIME_UNAVAILABLE`) return at once. Past the deadline it returns a stop and leaves what exists; nothing is cleaned up because a lock was busy.
- Invariant: used only where a busy answer never follows a completed change (the helper answers busy before acting), so a retry mints a new capability only for an operation that did not happen. `stageInfo` is not wrapped (it never answers busy).
- `recoveryAttempt` (`recover.go`) wraps `newLab`, `connectTunnel`, the first `probeEgressMulti` and `reserveEgress`; busy retries spend no attempt. `dropLeftover` re-reads holds before every delete try, waits out busy answers, and stops if a hold for the profile appears; `recoverEndpoint` uses it for the faulted lab after the confirmed release.
- Route readings: a busy lab list is `errRecoverySnapshotBusy`, neither unreadable nor a fault; 150 s of consecutive busy readings (`recoveryReadBusyLimit`) stop the endpoint; a successful reading resets the count. The controller extends no lease or health; the helper still checks every stream.
- Tests: `recover_contention_test.go`, `TestServeEndpointSurvivesBusySnapshots`, `TestServeEndpointStopsOnLongBusySnapshots`, `TestServeEndpointBusyLimitRestartsAfterARead`, `TestServeEndpointRecoveryWaitsOutContention`, `TestRecoveryLeftoverHoldBetweenRetries`, `TestRecoveryLeftoverWaitsForTheJournal`, `TestServeEndpointRecoveryNeverRetriesAPreparation` (a busy answer after the durable commit is never retried; the endpoint stops with `LEASE_PREPARATION_UNCONFIRMED`). Mutations 18/18 caught.
- Lesson: `TestRecoveryContentionCancelledWhileBusy` first passed with the wait ignoring the context because a 100 ms deadline capped it; it now waits an hour and must return within 2 s.
- Test fixes: a 100 ms test deadline too short under `-race` in the VM (now 10 s); candidate call count now a minimum (a busy journal at commit reruns the reserve).
- Known VM flakes, not caused by this step: `TestServeEndpointRecoveryBudgetLeavesTheNextFault` (`the original trusted runtime is required`, same rate on `e7ef5d0`; once `INVALID_EGRESS_CANDIDATE`). The fake runtime stamps observations with `time.Now().UTC()`, which drops the monotonic reading, so admission compares wall clocks. `TestServeEndpointRecoveryWaitsOutContention` failed "no new hold" three times, cause not captured; it now fails with the endpoint's own error so the next occurrence explains itself.
- Verified: macOS (Go 1.26.11) new tests 100x under `-race`, full suite, vet; Lima `egresslab` full `-race` suite and repeats.

### Multi-proxy plane (Step 43, 2026-12-01)

Two planes run at once through the real IPC server; two gaps closed. The limit stays 32 streams per helper.

- Late dial (`dialProxyStream`): refused before dialing if the dial deadline passed. After the dial, a result is refused with `LAB_BUSY` once the window, request or plane has ended, or when a socket arrives after the deadline; such a socket is closed and no stream registered. A dialer returning neither socket nor error answers `RUNTIME_UNAVAILABLE`.
- A dial that failed only by its own deadline still answers `RUNTIME_UNAVAILABLE`: the controller drops an address from its DNS cache only on that code (`ForgetUnreachable`), so a never-answering destination would otherwise stay cached. A dial cancelled by release, fault, block or client abandonment now answers `LAB_BUSY` (before, the controller forgot a reachable address).
- Owner refusal at admission (`authorizeProxyRequestLocked`): `preparedOwnerLocked` errors go through `refusePreparedOwnerLocked`, as in a window. Divergence requests containment; a lease mismatch blocks the helper and drops that profile's authorization; other refusals stay `STATE_UNCERTAIN`.
- Fixture `newMultiProxyFixture` (`multi_proxy_linux_test.go`): fake windows of 12 s so that with production budgets (6 s dial budget, 2 s reserve) the keeper admits through its whole 6 s hold; health set as just renewed (a window opens only in the first 16 s of a 60 s health).
- Tests: `TestMultiProxyIndependentPlanes`, `TestMultiProxyMonitorFault`, `TestMultiProxyGlobalBlock`, `TestMultiProxyGlobalStreamLimit` (16+16 fill 32, 33rd `LAB_BUSY`; the refused capability later works, proving it was not consumed), `TestProxyDialRefusesLateSocket`, `TestMultiProxyRegistryDivergence`, `TestProxyAdmissionRefusesOwner`. Mutations 10/10 caught (in `egresslab`, Linux-only code).
- Verified: Lima `egresslab` as a normal user (Go 1.26.11) full `-race` suite and repeats; macOS full suite and vet.
- Logged, not fixed (`NEXT_MILESTONES.md`): a global block faults every tunnel with a live window and retires its generation once cleanup is confirmed; stream admission is one more source of the helper-wide block on a lease mismatch.

### Concurrent egress monitoring (Step 42, 2026-12-01)

Before: profiles were checked one after another and the monitor stopped at the first error; with 30 s probes and 60 s health, one slow tunnel could let another's health expire. Now each profile's check has its own goroutine.

- `egressMonitorScheduler` (`egress_monitor_scheduler.go`): `dispatch` starts a check for every registered attempt not already checked and never waits. `start` refuses a profile already checked, a check beyond the slot limit, and anything after the context ends. A check runs `monitorProfilePreparedOnce` unchanged. The scheduler mutex is a leaf (never held across a probe or with `LabLifecycle.mu`); nothing queues.
- `RunEgressMonitor` calls `runEgressMonitor(ctx, ticks)`; on cancel, closed ticks or a closed helper it cancels its checks and returns only after all ended. `main_linux.go` still waits for it before `labs.Close()`. `monitorPreparedOnce` stays synchronous for tests only.
- No renewal once the context ended: both commits refuse in `commitAuthorization`; `monitorUnansweredLocked` takes the context.
- Tests: `concurrent_monitor_test.go` with `blockingMonitorBackend` (independent ticks, fault isolation, busy profile, stale worker, containment, shutdown waits, capacity, no renewal after cancel). Mutations 12/13 caught; the survivor (`start` ignoring an ended context) is equivalent.
- Verified: macOS (Go 1.26.11) 100x under `-race`, full suite, vet; Lima 50x and full `-race` suite.
- Logged, not fixed: exclusive operations meet more busy moments once checks overlap; a shutdown faults every check in flight; two concurrent monitor cleanups tested with fakes only.

### Multi-lease management (Step 41, 2026-12-01)

Ownership rules for several leases in one runtime and helper epoch, tested against the durable authority.

| Invariant | Scope |
|---|---|
| unique public IPv4 | the whole reservation authority |
| one reservation per profile | the whole reservation authority |
| unique namespace | one runtime |
| unique tunnel generation | one helper epoch |
| release | only the confirmed reservation and generation |

- `checkOwnerConflictLocked` (`egress_reservation.go`) refuses with `ErrReservationOwnerHeld` an owner whose runtime already has a hold with the same namespace (across helper epochs while the older hold is unretired), or whose helper epoch has a hold with the same generation.
  - Runs in `reserve()` right after the profile check (owner conflict reported before address collision) and in `restoreJournalHold` (such a journal is `ErrReservationJournalCorrupt`; stricter replay, which a real helper's journal should not trip).
  - Linear scan bounded by the 1,024-hold limit.
- Tests: `TestMultiLeasePreparationAndRelease`, `TestMultiLeaseSameRuntimeRace`, `TestMultiLeasePreparationFailureKeepsHolds`, `TestMultiLeaseReserveProcesses` (two controller processes never reserve one address twice), `TestMultiLeaseSameRuntime`, `TestMultiLeaseJournalOwnership`. A receipt with the wrong reservation or generation releases nothing (`ErrLeaseRevocationUnconfirmed`, both holds kept). Mutations 11/12 caught; the survivor (check after the address check) only changes which refusal is reported.
- Verified: macOS 100x under `-race`, full suite, vet; Lima 50x and full suite. The Mac's real authority journal (110,808 bytes since 31D.3e) replays without error under the new check (read only).

### Multi-tunnel admission and safety (Step 40.3C, 2026-12-01)

Two independent tunnels tested in the helper before raising the production limit (still one, `maxSlots` zero).

| Invariant | Requirement |
|---|---|
| profile ownership | one tunnel attempt per profile |
| namespace | never shared |
| egress IPv4 | never shared between unretired prepared leases |
| reservation | never shared between two leases |
| cleanup | A never removes B's tunnel |
| helper-wide block | stops running traffic too |
| uncertain retirement | the address is not released |

- Admission: `canCreateLabLocked` admits a new lab while a slot is free (`maxManagedLabs` still caps labs). `createLocked` refuses a namespace another lab has: requests containment and removes nothing, since it may be another profile's.
- `bindCandidateRetirement`: a preparation is refused while another unretired prepared record holds the same reservation or IPv4; check and binding under one `retirementMu` hold. The address stays held from accepted preparation until a confirmed retirement (also through failed preparation and unconfirmed cleanup). A revocation is never refused for a collision. This adds to, never replaces, the controller's global authority.
- Helper-wide block: `blockNewCreation` and `containProfiles` also cancel every traffic window (outside the lock);
  - `blockNewAuthorizationLocked` also closes every plane, drops no other lease and proves no retirement; used for a failed/invalid namespace creation and a lease not its attempt's.
  - `holdProxyWindowLocked` returns as soon as its window is cancelled; the monitor's overlay is alive only while authorization still holds.
  - The block is for helper-wide incidents only; one profile's VPN failure stays that profile's.
- Fakes: `multiProfileTestBackend` (per-namespace fake tunnels), `newTwoAdmittedProfiles`.
- Tests: `TestMultiProfileConcurrentWindowsAndRelease`, `TestConcurrentPreparationIPCollision`, `TestGlobalBlockCancelsAllWindows`, `TestPreparationCollisions`, `TestMultiProfileGlobalBlockClosesPlanes`, `TestHelperBlocksClosePlanes`, `TestProxyStreamEndsOnGlobalBlock` (keeper ends within 300 ms of the block). Mutations 13/15 caught; two equivalent survivors.
- Verified: macOS 100x under `-race`, full suite, vet; Lima 50x, full suite, the two Linux-only mutants.

### Multi-tunnel create and connect preflight (Step 40.3B, 2026-12-01)

The preflight now verifies the whole managed inventory against the kernel under one hold of the manager lock. Policy: no new lab or tunnel while any earlier attempt's resources are unverified; a refusal never faults, disconnects or cleans up a healthy tunnel.

| Existing resources | Admission |
|---|---|
| tunnel A, owned, kernel state verified | allowed |
| A's underlay table changed | refused |
| A's namespace gone | refused |
| a WireGuard link left in the root namespace | refused |
| an underlay table with no owner | refused |
| a faulted tunnel, or a cleanup not finished | refused |

- One lock hold: `LabRecovery.Scan` calls `scanLocked`; `SealedLabBackend.preflight` holds the lock through `scanPreflightLocked` and `checkPreflightItemsLocked`.
- `managed_tunnel_preflight.go`: `ownsUnderlayLocked` attribution, then `verifyManagedInventoryLocked` (no duplicate namespace or table; owned namespaces present, tunnel-less ones loopback-only; tunnel and underlay records one to one; each tunnel unfaulted with link, namespace and table present; table name, mark, generation and alias as derived; kernel configuration verifies; no managed link in the root namespace). It opens no traffic, probes and cleans nothing.
- `ConnectStage` holds the lock from the preflight through `connectConfigLocked`, so no cleanup intervenes before the first kernel change.
- Helper: with the managed tunnel enabled the lab backend is `managedLabBackend`, so `CreateLab` runs the managed preflight (adds: owned sealed labs loopback-only, no managed root link). The `main_linux.go` wiring has no test of its own.
- Tests: `managed_tunnel_preflight_test.go`, `TestManagedConnectStageChecksInventory`. Mutations 11/19 caught; the 8 survivors are each caught earlier by attribution or kernel read-back.
- Verified: macOS 100x under `-race`, full suite, vet; Lima 30x and full suite; real kernel in a disposable `egresslab-kernel` Lima instance: `TestManagedTunnelRegistryRealKernel` 6/6, nothing left, instance deleted.

### Multi-profile registry and request routing (Step 40.3A, 2026-12-01)

Registry validation, the proxy fast path and the trusted traffic window now work for up to 8 tunnels; production admission stays at one (`maxSlots` zero).

- Registry (`profile_tunnel_registry.go`): `maxSlots` fixed at init, `slotLimit()` maps zero to one. `validateTunnelMembership`: one attempt per profile, own namespace each, within the limit (1 to `maxManagedLabs` = 8). `validateRegistryLocked` also requires the map and its published copy to agree.
- `canClaimLabRegistryLocked` refuses a second attempt, a namespace held by another profile (uncertain) and a full registry (busy), before the capability is consumed. `canCreateLabLocked` kept creation closed while any tunnel existed (later opened in 40.3C).
- Proxy fast path routes by the request's own profile (state, namespace, full plane binding), never the first tunnel found; a malformed copy goes to the locked path, which contains. `single()` and `publishedSingle()` are test-only.
- `WithPreparedTrafficWindow` resolves the one unretired prepared record bound to the reservation (`preparedReservationSnapshot`); two are ambiguous and refused; under the profile guard the record must still describe exactly the lease. A record authorizes nothing.
- Tests: `multi_profile_registry_test.go`, `TestMultiProfileProxyRouting`, `TestMultiProfileRegistryRejectsInvalidMembership`, `TestPreparedWindowRechecksItsRecord`. Mutations 14/18 caught; survivors covered by other checks.
- Verified: macOS 100x under `-race`, full suite, vet; plain `grep` (not `git grep`, which misses untracked files) shows no singleton lookup in production code; Lima 50x and full suite.

### Shared probes and configured verification (Step 40.2.7C.3, 2026-12-01)

Every operation now takes the shared lock with its profile's guard, except create, connect, disconnect and delete (`execute`) and the global ones.

| Operation | Lock |
|---|---|
| metadata (probe policy, probe target) | shared |
| verify (sealed or configured), both probes, candidate, preparation, release, monitor, traffic window, plane creation | shared + the profile's guard |
| create, connect, disconnect, delete | exclusive + the profile's guard |
| shutdown, containment finalization | exclusive |

- `tryLockProfileOperationMode`: every mode except exclusive is shared. `tryLockProfileOperation` has no production caller.
- A probe marks its lab faulted while it runs. To stop the controller seeing that transient state and starting a recovery: `labRegistry.beginProbe` marks probing and faulted in one critical section, `endProbe` clears it on every return, and `snapshot` answers busy while any probe runs. IPC protocol unchanged.
- Both probes: capability consumption, evidence drop and probe start are one commit under `safety.mu`; after the backend probe a shutdown, block or containment ends the operation with nothing published and the lab faulted.
- Verification (`verificationError`): shutdown, lost ownership or containment stop it before and after the backend check. A creation block alone does not: verification is diagnostic, and a sealed lab must stay verifiable after a confirmed release.
- Policy read uses `snapshotWithSafety` (busy, not uncertain, during a probe or pending containment); metadata, never an authorization.
- Tests: `shared_probe_operations_test.go` (one test per acceptance criterion, `requireNoProbe` in each). Mutations 15/21 caught; survivors are mutually covering checks or race-only.
- Verified: macOS 100x under `-race`, full suite, vet; Lima 50x and full suite.
- Flakes found: `helper clock behind the latest time seen` in Lima. The instance's wall clock steps back about 0.1 s every ~30 s; the verifier pauses authorization while the clock reads earlier than the latest second seen, by design. Not this step (same on `b8f670f`). These tests use the real clock; injecting one is logged in `NEXT_MILESTONES.md`.

### Review of Step 40.2.7C.1 (`92de7ee`), by a separate agent (2026-12-01)

No change made; findings logged in `NEXT_MILESTONES.md`.

- No production data race, deadlock or containment hole. Lock order: guard, `l.mu`, `safety.mu`, then labs, registry, retirement store and release barriers, then the plane; no recursive read lock; contexts cancelled and planes closed outside `safety.mu`; finalization only under the exclusive lock.
- Regressions (confirmed against `db53937` and `92de7ee`): `MultiProbePolicy` answers `STATE_UNCERTAIN` instead of `LAB_BUSY` during a shared window's fault cleanup (up to 40 s of `CleanupStage`), also for monitor, candidate and preparation fault paths since 40.2.7C.2; a shutdown during a window returns `AUTHORIZATION_DENIED` on the wire, because `labCode` ranks `errLabAuthorization` above `errLabUnavailable`.
- Theoretical gap: between `clearTunnelLocked`'s last containment check and `CleanupStage`, another shared holder could begin a containment and a kernel cleanup would run under quarantine. The retirement commit still refuses the proof; with one slot no production holder can do this. Closing it fully would mean holding `safety.mu` across kernel work.
- Test gaps: `TestCleanupStopsAtContainment` uses an exclusive delete instead of a shared window's fault cleanup; the "blocked" case of `TestSharedTrafficWindowInterrupted` does not check the following fault and cleanup.
- The window's lookup by reservation matches membership only; a wrong reservation takes that profile's guard before refusal (possible `LAB_BUSY` for it). Only `WithPreparedTrafficWindow`, with no production caller, uses it.

### Shared monitor and lease operations (Step 40.2.7C.2, 2026-12-01)

Monitor, candidate, preparation and release take the shared lock with their guard (lease mode). Invariant: none may publish a candidate, prepared lease or renewal once ownership is lost.

| Operation | Before | Now |
|---|---|---|
| traffic window, plane creation | shared | shared |
| monitor | exclusive | shared + guard |
| candidate, preparation, release | exclusive | shared + guard |
| create, connect, delete, configured verify, probes | exclusive | exclusive |

- `commitAuthorization` (`authorization_commit.go`) runs a commit under `safety.mu`'s read lock only while no shutdown, block or lost ownership applies; a containment (write lock) never crosses it. The commit does bounded memory work only: no backend call, no `l.mu`, no second read of `safety` (a nested read lock could wait behind a writer). Order: safety, lab registry, tunnel registry, retirement store.
- Candidate and preparation: capability consumed in a commit; containment or block after the kernel check ends the operation; record and candidate published in the last commit. A preparation's binding stays after failure so recovery finds the reservation; the evidence's deadline is not extended. `registerCandidateRetirement` checks capacity under `retirementMu`.
- Monitor: does nothing with ownership lost, does not probe once containment or a block began, a safety change during the probe ends it; renewal and rescheduling are commits; divergence check takes the read lock and requests phase one only.
- Release: `lockPreemptingProxyStreams` takes the lease mode. The revocation consumes and binds under `safety.mu`'s read lock; shutdown refuses it; lost ownership or containment refuses a new retirement before consumption but not an already confirmed receipt; a block does not stop a valid release.
- Lock contract: state fields are guarded by the exclusive coordinator, or the shared one plus the owning profile's guard; `proxyPlane` by atomic publication.
- Tests: `shared_lease_operations_test.go`. Mutations 17/23 caught; survivors covered by the final commit or race-only.
- Verified: macOS 100x under `-race`, full suite, vet; Lima 50x and full suite.

### Shared traffic windows and proxy admission (Step 40.2.7C.1, 2026-12-01)

- Controller CI failure on `db53937` (`TestServeEndpointRecoversAFault`, two `RevokeEgressLeaseV1` calls): the recovery asks again by design when a release finds the journal busy (`releaseAgain`), and the test read the journal every 50 ms. The test now accepts 1 to `recoveryReleases` releases, each with its own nonce. No production fault.
- Traffic windows and plane creation are shared (`profileOperationDataPlane`). Every shared mode re-checks for pending containment after taking the read lock.
- Each window registers its context (`traffic_safety.go`) under `safety.mu`, so it either registers before a shutdown or containment (which cancels it) or is refused; contexts are cancelled outside the lock. The caller's function runs only while authorization holds.
- After the backend returns: lost ownership answers uncertain with no cleanup; after shutdown nothing is faulted (wire code `AUTHORIZATION_DENIED`, see the 40.2.7C.1 review); too late or busy stays busy; any other failure faults and cleans up.
- Containment from shared callers is phase 1 only (window registry check, `refusePreparedOwnerLocked`, plane creation, `failTunnelOwnershipLocked`); the last lock holder finalizes. `Close` unlocks through `unlockExclusiveCoordinator`.
- `clearTunnelLocked` re-checks containment just before `CleanupStage`; `faultMonitoredTunnelLocked` touches no kernel state with ownership lost. `ListLabs` reads under `safety.mu` (`snapshotWithSafety`).
- A shared window writes only its own profile's state, under its guard.
- Tests: `shared_traffic_window_test.go` and added interruption, containment, close and cleanup tests; Linux `TestProxyStreamBesideForeignReader`, `TestProfileProxyDivergenceBesideReader`. Mutations 19/22 caught.
- Verified: macOS 100x under `-race`, full suite, vet (also controller); Lima 50x, full suite, Linux-only mutants caught.
- Lesson: `TestManagedConcurrentProbes` failed with `WALL_CLOCK_STEPPED` because Lima's guest agent steps the clock often; the test now uses a wall time derived from the monotonic clock (`newConcurrentProbeFixture`).

### Concurrent-safe global containment (Step 40.2.7B, 2026-12-01)

Clearing every profile's authorization at once is safe only under the exclusive lock; once windows take the shared lock, one profile could drop a lease another is reading. Containment now has two phases.

- Phase 1, immediate (`requestOwnershipContainmentLocked`, shared or exclusive): block new authorization, mark ownership lost, close every plane for attempts in the map and its published copy (`knownStatesLocked`); change no lease state.
- Phase 2, exclusive (`finalizeOwnershipContainmentLocked`): drop all evidence, candidates and prepared leases, fault every lab. Resources and reservations stay for recovery.
- Finalization: every coordinator release tries `tryFinalizeOwnershipContainment` (`TryLock` only, never holding `l.mu` or a guard), so the last holder finalizes; `unlockSharedCoordinator` / `unlockExclusiveCoordinator` serve direct `l.mu` users; `Close` finalizes what is left. While pending, no operation starts and `ListLabs` answers busy.
- Quarantine: `ownershipLost` is sticky until helper restart. Every lifecycle operation answers `STATE_UNCERTAIN`; `Close` returns an error and cleans nothing; a release returns only a receipt confirmed before containment (no new proof, capability not consumed). A lease mismatch still only blocks creation and drops that attempt's authorization; its release stays open.
- An ownership failure (`failTunnelOwnershipLocked`) now quarantines the whole helper: an untrusted registry cannot say which profile is safe to clean up.
- Proxy admission (`submitAuthorizedProxyRequest`, `proxy_safety.go`): queueing on a plane and publishing a plane happen under `safety.mu`'s read lock, so a containment either closes the published plane or the request is refused. Lock order: safety, release barriers, plane; `safety.mu` never held across a socket, dial or kernel work. A request on an existing plane is now refused while creation is blocked.
- Retirement commit (`retireConfirmedTunnelLocked`): registry retirement and generation proof under `safety.mu`'s read lock; with ownership lost or the profile contained nothing is committed and cleanup ends as an ownership failure.
- Tests: `lifecycle_containment_test.go`, `TestProxyAdmissionFollowsSafety`, `TestTunnelOwnershipFailureQuarantinesHelper`. Mutations 22/25 caught (3 equivalent). Checked by reading only: `safety.mu` held across submit and commit; the three proxy call sites use the new function.
- Verified: macOS 100x under `-race`, full suite, vet; Lima 50x, full suite, including the Linux-only proxy admission.

### Shared and exclusive lifecycle coordination (Step 40.2.7A, 2026-12-01)

`LabLifecycle.mu` became a read-write lock (kept because shutdown and containment change several profiles at once).

| Operation | Lock |
|---|---|
| Read the multi-source probe policy | shared, no profile guard (helper-wide) |
| Read the multi-source probe target | shared + the profile's guard |
| Verify a lab that has no configured tunnel (sealed, or not found) | shared + the profile's guard |
| Verify a configured tunnel | exclusive + the profile's guard: a failure faults, cleans up and may contain |
| Create, connect, disconnect, delete | exclusive + the profile's guard |
| Candidate, prepare, release, monitor, traffic window | exclusive (later shared in 40.2.7C) |
| Shutdown, global containment | exclusive |

- `tryLockProfileOperationMode`: guard first, then `l.mu`, never the reverse. A read lock is never upgraded (a configured verification gives it back, keeps the guard, then tries the exclusive lock); `execute` re-reads the lab after either lock; unknown modes are refused.
- Shared writes: a sealed verification may fault the lab (`labRegistry` has its own lock); the target read may set its own attempt's `candidateGenerationContradicted` under its guard.
- `ListLabs` snapshots under the read lock while only shared operations run. `Close` marks shutdown before taking the exclusive lock, which waits for every shared operation.
- Tests: `profile_coordination_test.go`, `TestProfileOperationModeRefusesUnknown`. Mutations 16/16 caught.
- Verified: macOS 100x under `-race`, full suite, vet; Lima 50x and full suite.

### Independent backend verification (Step 40.2.6D, 2026-12-01)

Three methods that change no topology no longer take the manager's write lock.

| Method | Before | Now |
|---|---|---|
| `ManagedTunnelBackend.CurrentTunnelGeneration` | write lock | guard + read lock, waiting with no deadline as before |
| `ManagedTunnelBackend.VerifyConfigured` | write lock | guard + read lock, until `ctx` ends |
| `SealedLabBackend.Verify` | write lock | guard + read lock, until `ctx` ends |

- `CurrentTunnelGeneration` returns no new busy error: a retirement accepts a failed generation read of a faulted tunnel, so busy could be mistaken for a tunnel that is gone. It reads `faulted` under the guard.
- `VerifyConfigured`: a failed kernel check still faults; a context ending while waiting for the guard checks and faults nothing.
- Remaining write locks: managed connect; create, seal (`requireOnlyLoopback`), delete; recovery scan, preflight, orphan namespace deletion, stale marker removal; the standalone lab tools (`egresslab-vpn-lab`, `-wireguard-lab`, `-veth-lab`, `-firewall-lab`), not used by the helper.
- Tests: `managed_independent_verify_test.go`; `TestCurrentTunnelGenerationRefusals` gained an unowned namespace (an older gap found by mutation). Mutations 12/12 caught.
- Verified: macOS 100x under `-race`, full suite, vet; Lima 30x and full suite.
- Not covered: no real-kernel run (same checks, other lock). helperipc faults a lab on any `Verify`/`VerifyConfigured` error, including a guard-wait timeout; impossible while the profile guard serializes a profile's operations (in the open findings).

### Independent backend cleanup (Step 40.2.6C, 2026-11-30)

A tunnel's ordinary cleanup now runs under its namespace guard and the read lock; only a link found in the root namespace still takes the write lock.

- New locks in `NetNSLabManager`, both taken after the namespace guard and never nested: `managedRecordsMu` (membership in `tunnels` and `vpn.underlay` under the read lock; `trackedTunnel`, `trackedUnderlay`; `retireManagedRecords` deletes both records only for the tracked, faulted attempt with its link confirmed removed) and `rootPolicyMu` (root nftables readbacks and underlay table deletions; never held across a probe or traffic callback).
- `removeManagedTunnel` (behind `Disconnect` and `CleanupStage`): waits for the guard within the 40 s cleanup timeout (still busy: uncertain), marks the tunnel faulted, then `disconnectManagedLocked` checks tracked, faulted, owned namespace and matching underlay record, removes and confirms the link, deletes the table under `rootPolicyMu`, retires both records. The link is confirmed gone before the table is deleted; a failure keeps both records and the mark for a retry.
- A link left in the root namespace (failed move plus failed rollback): the guard is given back, the tunnel stays faulted, and `cleanupRootAttempt` polls `TryLock` until the context ends and removes exactly that attempt.
- A failed probe keeps its guard through its cleanup (no gap between fault and cleanup); a root link is left for `CleanupStage` and reported uncertain. Recovery takes the write lock before listing.
- Tests: `managed_independent_cleanup_test.go` (`TestManagedCleanupBesideTraffic`, `TestManagedRootLinkCleanup`, `TestManagedDisconnectRefusesOtherAttempts`, `TestManagedRecordsBesideCleanup`, …). Mutations 28/34 caught, 1 equivalent. Not caught: a direct map read restored at one of five call sites (the fake kernel's mutex hides it from the race detector); a grep of the final code confirmed every remaining direct read is under the write lock or inside the record helpers.
- Verified: macOS 100x under `-race`, full suite, vet; Lima 30x and full suite; real kernel in a disposable `egresslab-kernel` Lima instance (`TestManagedTunnelRegistryRealKernel` 6/6, nothing left, instance deleted).
- Not covered: two cleanups on a real kernel at the same moment.
- Open decision for the step that relaxes the lifecycle mutex: a cleanup that only timed out waiting for its guard touched nothing yet answers `ErrManagedTunnelUncertain`.

### Release v0.3.0-alpha.4 on macOS and two Lima runtimes (2026-11-30)

Official GitHub Actions artifact of `f300ec1` (Go 1.26.11).

- Artifact: `shasum -a 256 -c SHA256SUMS` passed (8 archives); all 24 binaries embed Go 1.26.11, `vcs.revision=f300ec1…`, `vcs.modified=false`, `-trimpath`, `CGO_ENABLED=0`; macOS arm64 binaries ad-hoc signed by the linker; controller reports `0.3.0-alpha.4`. A clean-clone build on macOS (`GOTOOLCHAIN=go1.26.11`, BSD tar) was 24/24 byte-identical. `govulncheck -mode=binary` clean for helper, worker and controllers.
- Not checked: build provenance (`gh attestation verify`; `gh` not installed).
- Installed into both instances with the "Installing a release" subshell after `sha256sum -c --ignore-missing` (helper `e2fdd7d9`). Route B's config staged through `/dev/shm`, copy shredded. The controller reused the existing authority.
- Real run: two concurrent 15-min soaks (`scripts/soak/macos-lima.sh -h 0.25 -f 7`) on `egresslab` and `egresslab-b`. 59/60 matched per route, no mismatch; `wg0` down at 7 min was found by the next traffic window (`addresses`), one curl 97 per route, recovery on attempt 1 of 3 at the same address. Helper RSS 11.7–12.1 MB, at most 24 descriptors and 9 threads. Teardown released with `generation_retired: true`; journal 104,120 to 110,808 bytes.
- Script limitation: `macos-lima.sh` counts all holds, so route A's script left its helper running while B still held; it was stopped manually once `list-reservations` was empty.
- Slow-client finding again: each 2 KB/s download received about 3.8 MB in 7 minutes and kept running until teardown.
- Not run: a release during downloads; the Windows and WSL archives; the provenance check.

### Concurrent probes in the backend (Step 40.2.6B, 2026-11-30)

Probes now hold the manager's read lock and their namespace's window guard instead of the write lock. The helper's lifecycle mutex still serializes them above.

- `lockProbeNamespace` tries `tryLockTrafficNamespace` every 20 ms until the guard or the context ends (a window still answers busy at once); a guard taken after the context ended is given back. `MultiProbePolicyPin` takes only the read lock.
- A failed probe marks its tunnel faulted while holding the guard, releases the guard and read lock, then `cleanupFailedProbe` takes the write lock (never upgrade a read lock) and removes exactly that attempt; a replacement or an unfaulted tunnel is left and reported uncertain. A source without an answer leaves the tunnel as it was. (Changed in 40.2.6C: the probe keeps its guard through cleanup.)
- `expectedIPv4` and `faulted` are written under guard plus read lock, or the write lock; `linkRemoved` and the registry only under the write lock.
- Tests: `managed_concurrent_probe_test.go`, `namespace_traffic_lock_test.go`. Mutations 16/16 caught.
- Verified: macOS 100x under `-race`, full suite, vet; Lima 30x and full suite.
- Not covered: no two probes on a real kernel; the helper did not overlap them yet.

### Concurrent traffic windows in the backend (Step 40.2.6A, 2026-11-30)

- `NetNSLabManager.mu` is an `RWMutex`; topology changes keep the write lock. A window takes the read lock with `TryRLock` (a waiting writer goes first) and claims its namespace in `windows` under `windowMu`, so one namespace never has two windows; release is idempotent.
- `ErrTrafficGateBusy`: nothing checked or written, tunnel not at fault; the helper maps it to `helperipc.ErrTrafficWindowBusy`, answered `LAB_BUSY`. A process found in the namespace (`ErrNetNSBusy`) still faults.
- The window's only shared write is the drift map, now behind `driftMu` (`firewall_drift_state.go`: `markDrifted`, `isDrifted`, `clearDrift`).
- Tests: lock tests, `TestManagedConcurrentTrafficWindows`, `TestManagedConcurrentTrafficWindowsDrift` (fails under `-race` without the drift lock). Mutations 8/8 caught. The busy mapping in `runtime_linux.go` has no test.
- Verified on macOS only (Go 1.26.11; fake kernels): 100x under `-race`, full suite, vet.

### Open items and an external review (2026-11-30)

**Release v0.3.0-alpha.4, built locally only.** From a clean clone of `4f28e7a` (`GOTOOLCHAIN=go1.23.12`, `scripts/build-release.sh v0.3.0-alpha.4`; helper `3aaac8d2`); checksums passed. A test build only: only the "Release Build" workflow makes a release. Because Go 1.23 carries the vulnerabilities below, the official alpha.4 comes from a commit with the Go upgrade; this local build stays unpublished so no two artifacts share the name.

**Real-kernel test of two tunnels.** `TestManagedTunnelRegistryRealKernel` (`EGRESSLAB_TEST_REAL_KERNEL=1`, as root) in a disposable, never-trusted Lima instance `egresslab-kernel` (from `egresslab`'s `lima.yaml` plus `wireguard-tools` and `nftables`; no key, pin, vault or helper): 6/6 passed (distinct marks, tables, links and generations; colliding mark refused; reconnect; A's fault leaves B verifiable; independent cleanup). Nothing left, `ip rule` back to 3 defaults, instance deleted.

**Bursts of new connections.** Measured from outside the lab namespace on alpha.4:
- 24 at once over 6 hosts: 24/24 four times. 24 at once to `speed.cloudflare.com` alone: 17 and 16/24 mid-window (`DESTINATION_UNREACHABLE` at the worker's 3 s connect timeout). The same directly from the host: 24/24 within 70 ms. So the tunnel takes 24 SYNs; the losses are most likely a per-address limit at that destination. Nothing changed.
- Side finding: once all 24 failed with `isolated DNS resolution failed: invalid DNS response`, because the DNS cache shares one query among concurrent lookups of a name; the parser cannot say which DoH `Status` came back.
- **Never run a process inside a live lab namespace to measure it, not even `ss`:** a traffic window refuses to open (`ErrNetNSBusy`) while one runs, and that faults the lab.

**Slow readers reset by the destination.** At 5 KB/s:

| Server | Direct | Through the proxy |
|---|---|---|
| Hetzner | closed by the server after 330 s, 1.7 MB (curl 18) | reset after 16 min 22 s, 8.3 MB read by the helper |
| OVH | full 40 min, 12.3 MB, no reset | reset after 13 min 57 s, 7.6 MB read by the helper |

- The helper reads several MB ahead of the client, so the destination sees its window nearly closed for minutes. Bounding bytes in flight per stream (relay flow control) would address it; left as a decision.

**Fixes from an external review** (each claim checked against the code first):
- Go 1.26.11: `govulncheck` v1.10.0 found 37 standard-library vulnerabilities with a call path in the controller and 35 in the agent on Go 1.23.12; 28 on Go 1.26.0; none on 1.26.11. Both `go.mod` files: `go 1.26`, `toolchain go1.26.11`. macOS minimum stays 12.0.
- `TestServeEndpointRecoveryAnyAddress` stopped the endpoint once the new hold was journaled, which could land in the preparation (`EGRESS_PREPARATION_UNCONFIRMED`); it now waits for a CONNECT through the replaced route. Not reproduced locally.
- CI has a `race` job (`go test -race ./...`, both modules, Linux).
- Release provenance: the release workflow attests every archive with `actions/attest-build-provenance` (verify: `gh attestation verify ARCHIVE -R OWNER/REPO`); needs `id-token` and `attestations` write; a private repository needs GitHub Enterprise Cloud.
- Version: `control.Version` set by `build-release.sh` via `-ldflags -X`, else `0.3.0-dev`. The desktop app is numeric `0.3.0` in `package.json`, `tauri.conf.json`, `Cargo.toml`/`Cargo.lock`, since Windows MSI packaging is believed to refuse a non-numeric pre-release (not checked).
- CSP: production `connect-src` allows only `ipc:` and `http://ipc.localhost`; `yarn tauri:dev:hmr` merges `tauri.hmr.conf.json` (Vite on 5173). Closes the Step 37 dev-port item for production builds.
- Dead code: `readReservationJournal`, `reserveDurableEgress`, `parseDNSAnswer` removed; `staticcheck` clean on macOS, Linux and Windows for the controller, and on Linux for the agent.
- Accessibility: the two modals are `<div role="dialog">`; svelte-check 0 errors, 0 warnings.
- Not changed: SvelteKit audit findings (server side; the app uses `adapter-static`); the large packages' file layout (kept by decision).
- Verified on macOS with Go 1.26.11: gofmt, vet (3 OSes), test and `-race` for both modules; Prettier, svelte-check; `cargo fmt --check`, clippy `-D warnings`, 10 Rust tests.

**One-hour soak on macOS with Lima (`scripts/soak/macos-lima.sh`, 2026-11-30 14:19 to 15:20).** Local alpha.4 build (`4f28e7a`, helper `3aaac8d2`), recovery with 3 attempts, `wg0` down at 30 min, one request at a time plus one 2 KB/s download.
- 240 requests: 238 matched, 0 mismatched, 2 failed (one `LAB_FAULTED` curl 97 at the injected fault, recovered on attempt 1 of 3 at the same address; one hung request ended by the second fault). Median 2.6 s, p95 8.9 s.
- A second, non-injected fault at the end: the Cloudflare source gave no answer five times in a row, health ran out and the monitor faulted the lab; teardown 1 s later stopped the recovery. Cause unknown (VPN path or load on the Mac).
- Helper RSS 10.8–11.5 MB, 7–25 descriptors, 8–9 threads; 158 healthy checks; nothing left after teardown.
- Finding: a slow client learns of a fault only after the buffered data. About 3.2 MB were buffered between helper and curl at the fault; curl kept receiving for 25.6 more minutes. The relay ends a client only when its reader reaches the end of stream, after everything buffered. Options, left as a decision: the endpoint closes a faulted route's clients as soon as recovery sees the fault; or bound per-stream bytes in flight (would also address the OVH resets).

### Traffic windows, plane creation and releases under profile guards (Step 40.2.5, 2026-11-30)

Every operation changing one profile's tunnel state takes its guard, then `LabLifecycle.mu`.

- Traffic window: the keeper's window takes its plane's profile guard. `WithPreparedTrafficWindow` resolves the attempt under a `TryLock` of `l.mu` (`resolveTrafficWindowState`), releases it, takes the guards, then re-checks shutdown, validates the registry and requires the same attempt (a replacement is refused, never used).
- Releases: `lockPreemptingProxyStreams` takes guard and `l.mu` for checked and unchecked capabilities; the guard is not kept through the 5 s wait.
- Plane creation: the locked path of `joinProxyPlane` takes the guard; joining a running plane does not (its keeper holds the guard through each window).
- After this step: fast path takes neither lock; shutdown, `ListLabs`, policy read, shared containment and the exported window's lookup take `l.mu` only.
- Tests: `profile_traffic_lock_test.go`, `TestProfileProxyJoinGuard` (Linux). Mutations 10/11 caught. Not covered: removing the shutdown/context check after the locks (no hook can make `Close` begin in between); kept as a defense.
- Verified: macOS 100x under `-race`, `helperipc` `-race`, vet; Lima 100x each and `-race` for `helperipc`.

### Monitor under profile guards (Step 40.2.4, 2026-11-30)

- Order: read membership under the registry read lock and release it; per attempt take the profile guard, then `LabLifecycle.mu`; run the unchanged `monitorProfilePreparedLocked`. The probe still runs under `LabLifecycle.mu`.
- A profile whose guard or lifecycle lock is busy is skipped and renews nothing. A diverged registry is contained only after a non-waiting lock and re-validation; with the lock busy it waits for the next tick.
- `tunnelProfile` and `namespace` are immutable after registration (set only in `claimLocked`), so they are read without `LabLifecycle.mu`. `monitorPreparedLocked` removed.
- Tests: `profile_monitor_lock_test.go`. Mutations 8/9 caught, 1 equivalent.
- Verified: macOS 100x under `-race`, vet; Lima 100x, regression set 20x, module `-race`.

### Release barriers per reservation (Step 40.2.3, 2026-11-30)

Helper-wide `proxyHalt` became `proxyReleaseBarriers`, keyed by the exact release binding (profile, namespace, generation, authority, reservation). A release no longer holds back another reservation's streams, keeper or monitor, even another generation of the same profile. The 32-stream limit stays helper-wide.

- Barrier: `begin` counts (several releases may wait) and returns an idempotent end; `submit` queues only while no barrier stands for the plane's binding, under the barrier's read lock.
- `lockPreemptingProxyStreams` returns its unlock or nil. An unchecked capability only tries the lock, raises no barrier. A checked release raises its barrier, cancels only a plane with exactly its binding, and stops when the helper closes. `revokeEgressLease` answers `RUNTIME_UNAVAILABLE` if the helper closed while waiting, else `LAB_BUSY`. Preemption is not retirement proof.
- Checked at: the fast path, the locked join, authorization before each dial, the traffic window (`LAB_BUSY`, no fault), and the monitor (yields only to its own reservation's release, renews nothing meanwhile).
- `publishedPlane()` and `proxyHalt` removed.
- Tests: `proxy_release_barrier_test.go` plus updated revocation, proxy and monitor tests. Mutations 19/19 caught or equivalent.
- Verified: macOS 100x under `-race`, vet; Lima 100x, Linux set 20x, module `-race`. No Codex review (model refused for the account).

### Shared shutdown and containment (Step 40.2.2C, 2026-11-30)

`blockCreation`, `contained` and `closed` became `lifecycleSafety` with its own read-write lock.

- States: closed (no new operation); creation blocked (no new resource or authorization; valid cleanup or release still runs); profile contained (ownership unprovable, its namespace is never cleaned up). All one-way for the helper's lifetime; no reset in production. Containing profiles also blocks creation, even with no profile named. The lock is never held across other work.
- `Close` marks closed before waiting for `LabLifecycle.mu`, so new authorization stops while an accepted operation finishes. `snapshot` (`ListLabs`) answers `RUNTIME_UNAVAILABLE` once closed.
- Proxy fast path checks `allowsAuthorization` each round and refuses before the queue. Limitation: a request that passed just before shutdown can still enter a queue, so this is not yet a full shutdown barrier for several profiles.
- Revocation: a closed helper refuses before preemption; a creation block never refuses a release. Error codes and check order unchanged.
- Tests: `lifecycle_safety_test.go`, two in `profile_proxy_linux_test.go`. Mutations 15/15 caught or equivalent.
- Verified: macOS 100x under `-race`, vet; Lima 100x and module `-race`. No Codex review.

### Tunnel registry under its own lock (Step 40.2.2B, 2026-11-30)

- `profileTunnelRegistry.mu` (`RWMutex`): read lock for lookups and validation, write lock for claims, retirements and publication; never held across kernel or network work, nor with `retirementMu`. The fast path reads the published copy lock-free.
- `…RegistryLocked` methods need the lock held; `validateLocked`, `requireLocked`, `canClaimLocked`, `getLocked`, `cleanupStateLocked`, `claimLocked`, `retireLocked` take it themselves.
- `validatedStatesLocked` returns a detached, validated list (monitor, window lookup, policy read); the lock is released before probing or opening a window. `knownStatesLocked` returns every attempt the map or published copy names, even when they disagree; only containment and shutdown use it.
- Tests use `setForTest` and `dropForTest`. Tests: `profile_registry_lock_test.go`. Mutations 15/15 caught.
- Verified: macOS 100x under `-race`, vet; Lima same and module `-race`. No Codex review.

### Candidate retirement records under their own lock (Step 40.2.2A, 2026-11-30)

- `retirementMu` (`RWMutex`) guards `candidateRetirements`; only `candidate_retirement_store.go` touches the map. Taken after `LabLifecycle.mu`, never before; never held across kernel or network work.
- Store: `registerCandidateRetirement` re-checks nonce and capacity and inserts under the write lock
  - `canRegisterCandidateRetirement` is the read-only pre-check before consumption;
  - `candidateRetirementSnapshot` returns a copy;
  - `bindCandidateRetirement` is a compare-and-swap (refuses a changed record or another reservation; a preparation needs an unretired, unprepared record and records its nonce);
  - `candidateRetirementConfirmed` reads the stored record;
  - `markCandidateGenerationRetiredLocked` only after a confirmed cleanup.
- Callers: a refused bind in preparation returns `STATE_UNCERTAIN` with the candidate already gone. The revocation's cleanup runs with `retirementMu` free, and its receipt rests on `candidateRetirementConfirmed`, not on the earlier copy.
- Tests: `candidate_retirement_store_test.go`. Mutations 19/19 caught.
- Verified: macOS 100x under `-race`, vet; Lima 100x and module `-race`. No Codex review.

### Profile operation locks (Step 40.2.1, 2026-11-30)

- `profileOperationLocks` (`profile_operation_locks.go`): one guard per profile; `tryAcquire` never waits; each acquisition is its own token, so a stale release cannot free a later one; no entry kept after an operation; its mutex never held across network or kernel work.
- `tryLockProfileOperation` (`profile_operation.go`): guard, then `LabLifecycle.mu`, both non-waiting; a busy mutex releases the guard at once. A function holding `l.mu` never takes a guard.
- Converted: `execute`, `reserveEgressCandidate`, `prepareEgressLease`, `readMultiProbeTarget`, `executeMultiProbe`, `executeProbe` (intent validated first, refusal before consumption). Not converted at this step: revocation, monitor, traffic window, proxy admission, `Close`, `snapshot`, policy read.
- Tests: `profile_operation_locks_test.go`, `TestProfileOperationGuardsEveryEntryPoint`. Mutations 13/13 caught.
- Verified: macOS 100x under `-race`, vet; Lima 100x and module `-race`. No Codex review.

### The race detector in Lima, and `b5a5d91` on two runtimes (2026-11-30)

**Toolchain.** `egresslab` has `gcc` and `libc6-dev` (gcc 13.3) and Go 1.25.1 linux/arm64 (checked against the go.dev SHA-256) in `~/.local/sdk/go` for the normal user; nothing on the system `PATH`, not used by the helper. `egresslab-b` has neither. Copy a tree in (`git archive` or a tar) and run:

```bash
PATH=$HOME/.local/sdk/go/bin:$PATH CGO_ENABLED=1 go test -race ./...
```

- At `b5a5d91` (40.1.4B and 40.1.5): vet, `go test ./...`, module `-race`, `TestCrossProfile` 100x, `TestProfileSnapshotConcurrentReaders` on 1 and 2 CPUs; all passed.
- Real run with runtime and controller from `b5a5d91` (helper `ce6f35cb`; first real run of the 40.1.4B helper code) on both instances, endpoints with `-recover -recover-attempts 3`:
  - name requests matched on both routes; 16 concurrent downloads on A all connected (Hetzner answered 14 with its own HTTP 429: admission shown, not throughput);
  - both routes faulted at once (`wg0` down): each traffic window faulted its lab within a second (`network configuration drifted: addresses`); both replaced at the same address within 16 s in 1 of 3 attempts; `runtimes.json` kept both bindings;
  - only injected faults, no clock step or dial failure; teardown clean (`generation_retired: true`, alpha.3 reinstalled, stages revoked).

### Cross-profile isolation (Step 40.1.5, 2026-11-30)

Tests only (`profile_isolation_test.go`): the whole lifecycle while the tunnel passes from profile A to B.

- `TestCrossProfileIsolationLifecycle`: B is refused while A holds the slot; A's failed cleanup keeps A registered, drops its plane and lease, proves no retirement; A's confirmed cleanup retires its generation and B's refused capability then connects. A's late probe, reservation, preparation, keeper and monitor do nothing; A's late revocation answers `generation_retired`; deleting A's lab leaves B alone.
- `TestCrossProfileConcurrentAdmission`: one of two concurrent connects is admitted; the loser always got `LAB_BUSY` from the lifecycle lock. Mainly `-race` covers both orders (without it B won 300/300).
- Mutations: 5 caught; the keeper window's and monitor's pointer comparisons are not caught by design (the registry lookup already refuses A; older-attempt tests cover them).
- Verified: macOS 100x with and without `-race`; Lima 100x without `-race` and the `helperipc` package. At this step `-race` ran on macOS only, without the Linux-only proxy files.

### No idle state, lookups by profile (Step 40.1.4B, 2026-11-30)

- No idle state: an empty registry holds no state; `invalidateAllAuthorizationLocked` walks the map and published copy only. `singleStateLocked` and `idleCleanLocked` removed. `validateLocked` checks the copy against the map and each attempt (profile key, state under that key, namespace); more than one attempt still refused (`canClaimLocked` answers `LAB_BUSY`).
- Lookups by profile: `requireLocked` takes the lab's profile entry and requires its namespace; `cleanupStateLocked` never cleans a namespace another profile's attempt holds; a configured lab with no attempt is uncertain.
- `retireLocked` refuses an attempt that still has evidence, candidate, lease or plane; the candidate generation stays for the retirement proof.
- Monitor walks every attempt with a lease (first failure ends the pass); the registry is validated first, so a diverged copy is contained even with no lease. Pointer comparison leaves a same-profile newer attempt alone.
- `WithPreparedTrafficWindow` refuses a reservation two attempts hold. Proxy admission checks the registry, then the request's profile entry. Policy read walks every attempt.
- Tests: `profile_registry_ownership_test.go`, `TestRetirementStateGuards`, `TestProfileTrafficWindowContainsDivergenceWithoutLease`, `TestProfileProxyDivergenceWithoutLeaseContains` (Linux). Mutations 17/17 caught.
- Verified: macOS `-race` for `helperipc` and `agent`, vet; Lima all 240 `helperipc` tests (no `-race` then: no cgo; ran later the same day, see "The race detector in Lima, and `b5a5d91` on two runtimes"). No Codex review. Committed as `2c40519`; the two no-lease tests came after that commit.

### Tests on macOS and two Lima runtimes at `f677ce6` (2026-11-30)

Everything from the clock-step change to the published registry snapshot ran on macOS and Lima (Apple Silicon, Go 1.25.1); before, only on Windows and WSL.

- macOS: gofmt, vet (native and cross for Windows, Linux, macOS on amd64 and arm64), `go test` and `-race` pass for both modules. The `flock` lock code ran for the first time on macOS (`internal/control` 8 tests 20x, lab CLI 8 tests 10x, under `-race`). `TestHTTPConnectWithCurl` ran with system curl.
- Lima (`egresslab`, normal user): every agent package's Linux test binary passes (`agent` 307 tests, `helperipc` 230); `TestManagedTunnelRegistryRealKernel` skips without opt-in. Desktop checks unchanged and passing.
- Real run (runtime `f677ce6`, helper `d49cb6e6`, on both instances; guest clocks within 0.14 s of the host):
  - SOCKS5 (`socks5h`) and a temporary HTTP CONNECT endpoint: every request left from the reserved address; wrong or missing proxy credentials got 407.
  - Bursts: 24 downloads at once from speed.cloudflare.com, twice: 6 and 8 failed with `DESTINATION_UNREACHABLE`, all in the same second, 3 s (the dial worker's connect timeout) after the window following a monitor check opened; logged by the controller as `RUNTIME_UNAVAILABLE: helper refused the proxy stream`. With the DNS cache the 24 dials share one lookup and start together; whether the loss is tunnel packet loss or 24 workers on 2 vCPUs was not established (later judged most likely a per-address limit at that destination; see "Open items and an external review").
  - Recovery on A: monitor faulted the lab 4 s after `wg0` down; replaced at the same address in 1 of 3 attempts; requests matched again 19 s after `wg0` went down. Downloads ended at the fault (`streams closed`) with about 4.6 MB sent against 1.4 MB read.
  - The HTTP CONNECT endpoint without `-recover` answered 403 after the fault (`reservation is not held`), as documented.
  - Both routes faulted at once: B by its traffic window, A by its monitor; both replaced at the same address; `runtimes.json` kept both bindings (first macOS run of the runtime state lock).
  - Long 5 KB/s downloads were reset by the destination after 12–16.5 min (7–8.5 MB) while curl had read about half; the helper ended none. The unexplained 2026-11-27 closes were most likely the same read-ahead effect.
  - Monitor: 116 and 84 healthy checks, only injected faults; 39/39 name requests matched during long downloads.
  - Teardown clean; alpha.3 reinstalled; `state.json` and `runtimes.json` back to their earlier content. The `f677ce6` controller left lock files and `endpoint-credentials/` (SOCKS5 endpoint nonces) in the data folder; an alpha.3 controller ignores both.
- Not run: `TestManagedTunnelRegistryRealKernel` (needs a disposable VM without a helper); a soak; desktop window checks.

### Published registry snapshot (Step 40.1.4A, 2026-11-29)

- `active` became `published`: an immutable copy of the registry map made by `claimLocked` and `retireLocked` after each change; states are never copied and a published map is never changed. `singleStateLocked` checks the copy against the map pointer for pointer (an empty map is published as nil). Nothing republishes to hide a difference: it is `STATE_UNCERTAIN`, and the caller contains where it contains. Containment covers map, published and idle states.
- Proxy fast path reads one snapshot: another profile's tunnel refuses at once. A malformed snapshot is `STATE_UNCERTAIN`; with the lock free and barrier down, the locked path contains it.
- `current()` lives in a test file only. The policy read uses `singleStateLocked()` and refuses an inconsistent registry without containing (it is only a read).
- Codex review fixes: an empty copy beside an empty map passed the check; `{A: nil}` gave different refusals to A and B; a malformed copy never reached containment. Left: with a malformed multi-entry copy, release preemption sees no plane and may wait its 5 s and answer `LAB_BUSY` (nothing released wrongly; the next monitor check or window contains).
- Tests: `profile_tunnel_snapshot_test.go`, `TestProfileProxySnapshotLookup`, `TestProfileProxyMalformedSnapshotContains`, `TestProfileRegistryRefusesWrongState`. Mutations 28 caught (5 survivors of the first round led to the last test).
- Verified: WSL `go test ./...`, `-race` for `helperipc`, snapshot tests 10x under `-race`; Windows tests and vet (no race detector on Windows here). The concurrent test fails after 10 s if no reader sees a state.

### Linux tests and the race detector after the soak (2026-11-29)

Run in WSL as a normal user after the third soak, on the 40.1.3D tree.

- network-agent: `go test ./...` and `-race` pass, including Linux-only tests that had only compiled since 39.1 (`TestProxyStreamRefusedWhileReleaseWaits`, `TestProxyStreamClosedByRelease`).
- controller: `-race` found a race in `TestServeEndpointRecoveryHoldsTheBinding` (a fake runtime hook and the test goroutine both wrote the harness output buffer). The hook now uses `runAside`; the package passes `-race` 3x. The binding and credentials lock tests now ran on Linux through `flock`.
- Not run: the opt-in real-kernel test (`EGRESSLAB_TEST_REAL_KERNEL=1`, as root).

### Profile-aware proxy admission (Step 40.1.3D, 2026-11-29)

- A stream request must name exactly the prepared lease's binding (profile, namespace, generation, reservation, authority, runtime, egress address, nonces); `matchesProxyBinding` rebuilds it from the plane's revocation intent. The fast path refuses another binding or UID before any queue, reading only the published plane's immutable fields. The locked path refuses another binding before touching a plane and refuses (`STATE_UNCERTAIN`) a plane not serving its lease (before, it closed another reservation's plane and started a new one).
- The keeper's chain (`authorizeProxyRequestLocked`, `holdProxyWindowLocked`, `runProxyPlane`) carries its own state and plane; a dial is authorized only for the current uncancelled plane, the keeper's UID, matching request and lease.
- Codex finding fixed: checking the release barrier before the fast path let another reservation's release (which raises the barrier briefly when it finds no plane) turn a valid stream into `LAB_BUSY` after its capability was consumed. The fast path comes first.
- Tests: `profile_proxy_linux_test.go` (Linux, no root). Mutations 8/8 caught.
- Verified: WSL new tests 20x, `helperipc` `-race`; Windows tests and vet.

### Profile-aware monitor and traffic gate (Step 40.1.3C, 2026-11-29)

- Monitor checks the registered attempt's lease through `preparedOwnerLocked`. The overlay and the "due while streams run" rule take only a plane that `matchesPreparedLease` (full revocation intent, generation included).
- The keeper opens windows through `withProfileTrafficWindow`, bound to its own state and plane; an older attempt's keeper, a stale or non-matching plane, a cancelled plane or another UID gets `errLabAuthorization` and nothing is faulted, so a late keeper cannot hurt a newer attempt.
- Two kinds of inconsistency: an inconsistent registry runs `containPreparedOwnershipLocked` (`blockCreation`, all authorization dropped, every lab contained and faulted, no cleanup, no proof). A lease that is not its attempt's under a consistent registry drops only that state's authorization and sets `blockCreation`; its release and cleanup stay open so the address can be freed (Codex finding: containing everything stranded other profiles' labs and kept the address held).
- Tests: `profile_traffic_window_test.go` and overlay tests. Mutations 12/13 caught; the gate's explicit ownership check is equivalent in a one-lab fixture.
- Not run: the keeper itself (Linux only) and the race detector; the keeper's exit after a refusal with a replacement plane is not covered.

### Profile-aware cleanup and revocation (Step 40.1.3B, 2026-11-29)

- `cleanupStateLocked(lab)` tells a lab without a tunnel from broken ownership. Refused as inconsistent: a broken one-tunnel invariant, a configured lab without a state, an active state naming the lab without its own entry.
  - `clearTunnelLocked`, `disconnectTunnelLocked` and `verifyTunnelLocked` then fail closed through `failTunnelOwnershipLocked` (`blockCreation` until restart, all authorization dropped, lab faulted, `STATE_UNCERTAIN`, no namespace cleaned).
  - Before, `clearTunnelLocked` returned nil with no state and a delete went ahead.
- Containment is sticky: a contained profile's lab is never cleaned up again until a restart (fixed defect: a retried delete or shutdown took the contained, faulted lab for one without a tunnel and deleted its namespace).
- `invalidateAuthorizationLocked` drops one state's plane, evidence, candidate and lease and keeps its candidate generation. The state is retired before its generation is marked retired, so the proof never precedes the state's removal.
- Preemption bound to its reservation: a plane records its lease's revocation intent before publication; a release cancels and halts only for that reservation (or when no plane runs). Another reservation's release waits for a gap between the keeper's windows (6 s each, 250 ms apart) until its 5 s deadline, without holding streams back.
- Codex fixes: two candidates sharing a generation (an older candidate's release could retire the generation under the other's prepared lease; it now gets `LAB_BUSY` while another reservation's lease is prepared); the barrier now follows the plane each round; `requireLocked` requires exactly one entry while there is one tunnel.
- Documented, not changed: a stream opener that passed the halt check just before a release can publish a plane whose window outlasts the 5 s wait (release gets `LAB_BUSY`, can retry; predates this step); an older candidate's release stays `LAB_BUSY` while the other candidate's prepared lease is neither released nor torn down (e.g. a lost preparation reply); releasing that lease or deleting the lab frees it.
- Tests: `profile_cleanup_test.go`; 307 helperipc tests pass. Mutations 15/15 caught. The Linux-only release tests only compiled at this step.

### Profile-aware authorization lookup (Step 40.1.3A, 2026-11-29)

- `requireLocked(lab)` returns the registry state for exactly that lab (same profile and namespace). Used by the generation-bound probe, target read, single-source probe, candidate and its record, prepared lease and `currentGenerationLocked(lab)`. `clearTunnelLocked` checks the profile before any cleanup; the revocation calls `requireLocked` before consuming its capability (Codex fix: it tolerated a faulted lab's generation-read error and so consumed the capability on an ownership refusal).
- The prepared-lease `LAB_BUSY` checks moved after the lab lookup, still before consumption.
- Every caller of the generation read already checked that its lab holds the tunnel, so no working case changed.
- Tests: `profile_authorization_test.go`; 291 helperipc tests pass. Mutations 9/11 caught; two equivalent while there is one tunnel (they matter once several states exist).

### Tunnel state registry (Step 40.1.2, 2026-11-29)

- `LabLifecycle.slot` became `tunnelStates` (`profileTunnelRegistry`): states by profile plus an atomic pointer to the active one, still at most one. `current()` returned the active or an idle state as a bridge (replaced in 40.1.3).
- A new state per attempt: `connectTunnelLocked` checks the registry before consuming the capability and claims a new state before any kernel change; a vault-refused stage retires it at once; `clearTunnelLocked` retires it only after `CleanupStage` succeeded. A new attempt inherits nothing because its state is new.
- The proxy keeper clears only its own state's plane.
- Tests: `profile_tunnel_registry_test.go`; 283 helperipc tests pass. Mutations 9/9 caught. Codex test gap fixed: three tests checked `current()` after a disconnect (then idle) and passed regardless.
- Not run at this step: Linux-only tests and the race detector.

### Tunnel state in one struct (Step 40.1.1, 2026-11-29)

Refactor with no behaviour change.

- Seven `helperipc.LabLifecycle` fields form `profileTunnelState` (`profile_tunnel_state.go`): owner, evidence, candidate, prepared lease, candidate generation and its contradiction flag, proxy plane.
- Helper-wide on purpose: the lock, the lab registry, `blockCreation`, shared backends, `candidateRetirements` (proof must outlive a tunnel's cleanup to free its reservation), `proxyCount` (stays helper-wide: each stream holds one of the server's 40 connections, `maxConnections`, 32 streams plus 8, and the rest must stay free for a release), `proxyHalt` (until per-profile locking).
- Proof of rename only: rewritten with `gofmt -r "x.F -> x.slot.F"`; replacing `.slot.` with `.` restores the 25 other files at `6e5dbd1` exactly.
- Verified on Windows: 280 helperipc tests before and after (`-count=3`), vet (3 OSes). `proxyPlane` is also cleared by the keeper with `CompareAndSwap` (comment fixed).

### Refusals lost to a reset on Windows (2026-11-29)

- Defect: CI on Windows failed `TestDomainRefusals/empty_domain` (`wsarecv: An existing connection was forcibly closed by the remote host`). The SOCKS5 server answered and closed with the request's port bytes unread; a socket closed with unread input sends RST, and Windows drops the unread reply. Any refusal with unread input could do this.
- `TestRefusalsSurviveALateRead` reproduced all five cases (empty domain, refused port with early data, IPv6 address type, unsupported command, HTTP CONNECT 407 with 8 KiB early data) 25/25 on Windows before the fix.
- Fix: an empty domain is refused after its port is read. Every refused SOCKS5 or HTTP CONNECT connection gets its answer and a FIN; further input is read and dropped until the client closes, for at most 1 s and 64 KiB. The context callback stays registered through the drain.
- Limitations: a drain holds the client's serving slot up to 1 s (the handshake timeout is 60 s); past 64 KiB or 1 s a reset is still possible; a request cut short before its port gets no answer; tests shorten the linger to 100 ms.
- Verified on Windows: controller `go test ./...`, vet (3 OSes), the tests 100x; 4 mutations caught.

### Soak runs (scripts/soak)

`scripts/soak/windows-wsl.ps1` runs one soak on Windows with a WSL runtime; `scripts/soak/wsl-root.sh` is its root side. Start it detached so it outlives the shell:

```powershell
Start-Process powershell -WindowStyle Hidden -ArgumentList '-NoProfile','-ExecutionPolicy','Bypass','-File','scripts\soak\windows-wsl.ps1',
  '-ControllerDir','<folder with both controller binaries>','-ProfileId','<profile ID>','-OutDir','<results folder>','-Hours','1','-FaultAfterMinutes','30'
```

The orchestrator:
- keeps the machine awake (`SetThreadExecutionState`);
- starts the helper, builds a route with one approved hold, creates an endpoint and serves it with `-recover -recover-ip same`;
- sends one hostname request every 15 s, keeps one 2 KB/s download running, optionally takes `wg0` down once;
- writes one sample a minute to `samples.csv` (helper RSS, fds, threads; controller memory, handles, threads; `wsl.exe` processes; journal size; recoveries and request results; helper log counts: healthy and soft checks including `pin_confirmed`, clock steps, faults, authorization pauses, stream ends by reason), plus `requests.csv`, `downloads.csv`, `clocksteps.log` and `events.log`;
- tears down endpoint, hold, lab and helper, then writes `summary.json`. The helper (and the runner lock) is stopped only once the profile has no hold left; otherwise both keep running for a person to check.

On macOS with Lima, `scripts/soak/macos-lima.sh` does the same with `wsl-root.sh` as its root side. The profile's config must already be staged in the instance's vault. Start it detached:

```bash
nohup scripts/soak/macos-lima.sh -c CONTROLLER_DIR -p PROFILE_ID -o RESULTS_DIR [-i egresslab] [-h HOURS] [-f FAULT_MINUTE] \
  [-a ATTEMPTS] [-e ENDPOINT_ID | -P PORT] > /dev/null 2>&1 &
```

- Keeps the Mac awake with `caffeinate`; serves the given endpoint or creates one on PORT (default 1090) and deletes it at the end; stops the helper only when no hold remains. Samples keep the Windows column names for `summarize.py`: `lab_ws_mb`, `lab_handles`, `lab_threads` are the `serve-endpoint` process's RSS, fds and threads; `wsl_processes` counts `limactl` processes.
- Addresses are compared, never written; SOCKS credentials are deleted at the end.
- A file named `stop` in the results folder ends a run early with the same teardown.
- `scripts/soak/summarize.py RUN_DIR` prints the figures. Its helper log counts come from the last minute sample (up to a minute missing); for the whole log run `wsl-root.sh logcounts <helper log> 0` as root.
- Each real soak below reserved real egress and was explicitly approved beforehand.

First run (2026-11-28, 1 h, Windows and WSL2; runtime `56e03a8`, helper `e2bfe8a4`; earlier binaries in `/root/egresslab-bin-backup-pre-soak`; `-recover-attempts 3`, `wg0` down at minute 30):
- The keeper's window faulted the lab (`Traffic window fault`); route replaced at the same address within 24 s, 1 of 3 attempts; one curl 97.
- 228/231 requests at the reserved address, none elsewhere; median 5.0 s, p95 11.1 s.
- Clock stepped 106 times (+1.23 to +1.85 s); 12 soft clock-step rechecks, 165 healthy checks, no monitor fault.
- Helper RSS 12.7–14.0 MB; controller handles 209 to 329 (the second run leveled off). Nothing left after teardown.
- Findings:
  - Latency: a new connection waits for the keeper's next traffic window (about 6 s), and a hostname request opens two in a row (DoH, then CONNECT): medians about 5 s, tail near 15 s. This is the traffic gate's design and matters for a messaging client's first connections.
  - A fault ends a stream as a FIN: `helperctl` forwards the helper's close as the destination's FIN, so a client sees a clean half-close after buffered data.
  - Half-closed streams lingered 2–12 min, each holding one of the 32 slots; since 2026-11-28 the relay ends such a stream after a minute with nothing from the destination.

Second run (2026-11-28, planned 24 h, same binaries, `-recover-attempts 5`, no injected fault):
- Ended early at 13:00 (about 3 h 20 min) by stopping `serve-endpoint`; the orchestrator's teardown ran.
- One natural fault (`cloudflare_trace` `HTTPS_TLS_FAILED`, probably a stalled handshake): new connections refused 25 s, route replaced at the same address in 1 of 5 attempts.
- 769/773 requests at the reserved address; median 5.3 s, p95 11.7 s. Clock stepped 352 times; 517 healthy checks, 59 soft rechecks, 1 monitor fault.
- Controller handles rose in steps to 306–314 and leveled off (pools filling, not a leak, but 3 hours cannot rule out slow growth). Nothing left after teardown.
- Since this run, helper log counts include `pin_confirmed` (soft checks where the other source confirmed the pin after an `HTTPS_TLS_INTERRUPTED` cut).

Third run (24 h, 2026-11-28 16:19 to 2026-11-29 16:19, runtime and controller from `c5b661f`, `-recover-attempts 5`, ended on its own as `completed`):
- One natural fault: `cloudflare_trace` `HTTPS_NO_ANSWER` for about 34 s, health expired, monitor faulted the lab; attempt 1 found no fresh evidence, attempt 2 replaced the route at the same address (77 s without new connections, none from another address).
- 5557/5564 requests at the reserved address; median 4.7 s, p95 9.8 s. 7 failures, all curl 97 (6 during the fault, 1 `DESTINATION_UNREACHABLE` dial logged as `RUNTIME_UNAVAILABLE: helper refused the proxy stream`, the code on which the DNS cache drops an answer).
- 4015 healthy checks, 98 soft (92 clock steps, all before 23:45), 1 monitor fault, `pin_confirmed` 0 (no handshake was cut). Clock stepped 1217 times (+0.40 to +3.73 s).
- The 2 KB/s download was reset by the destination about every 40 min; curl ended about 6 min later after draining roughly 800 KB of buffered data.
- Helper RSS 11.7–13.3 MB; controller handles about 300–316 for the last 20 h; no growth over the day. Heavy host test load brought no fault.
- Teardown clean; `state.json` unchanged; `runtimes.json` kept one runtime and one binding, no lab record after the delete.

## Security Notes

- Never commit `.env` files containing secrets.
- Never include Bearer Tokens in documentation or logs.
- Run the Agent as your normal user. It refuses to start as root or with networking capabilities.
- Persisting WireGuard configs is opt-in: the helper's managed vault (`vault-init`/`vault-stage`, root-only paths under `/etc/egresslab/vault` and `/var/lib/egresslab/vault`), or the lab CLI `egresslab-wg-vault-lab -store ... -key ...` with your own paths, never the managed ones. Configs are encrypted with AES-256-GCM; the key file must be `0600` and in a different directory than the data file. This protects backups and copies, not against root on the VM.
- Do not expose the Agent's HTTP API publicly.
- Authenticated communication between the macOS Controller and the Linux VM must be secured before privileged networking operations are introduced.

## Multi-source HTTPS endpoint provisioning

The ident.me destination (Step 29C.2) is provisioned through trusted configuration, outside the lab namespace. Check a candidate address over HTTPS with explicit pinning and normal certificate verification, and check who announces it:

```bash
dig +short A 4.ident.me
whois -h whois.cymru.com " -v <candidate IPv4>"      # must not be Cloudflare (AS13335)
curl -q --noproxy '*' --ipv4 --proto '=https' --connect-timeout 5 --max-time 10 \
  --resolve "4.ident.me:443:<candidate IPv4>" -H 'Accept-Encoding: identity' -fsS https://4.ident.me/
```

Ubuntu 22.04 (the WSL2 distribution) has no `whois` by default; use `dig +short TXT <reversed IPv4>.origin.asn.cymru.com` (first field is the ASN).

- If DNS returns several addresses, do not take the first one blindly.
- The provider does not promise a stable address: on 2026-11-27 `4.ident.me` moved, the old pin stopped answering, and every multi-source probe faulted its lab until the pin was provisioned again.
- Not allowed: DNS at probe time, automatic replacement of the address, skipping certificate verification (`curl -k`).
- A host-side check reveals the host's own public IP to the provider; it is not a managed observation and never activates an egress lease.
- The helper reads the approved pin from `/etc/egresslab/multi-probe-pin` at startup (Step 29C.4b, see "Multi-source helper").

## Windows checks

Done:
- A second controller using the same data directory is refused, and nothing listens on 8787 ([IPC and listener lifecycle](VERIFICATION.md#ipc-and-listener-lifecycle)).
- On 2026-12-09 a release build had nothing listening on 8787, 5173 or 1430 and left no controller after a normal exit ([J1 run](#2026-12-09-native-windows-j1-and-wsl-66-cohorts-at-8fd8b93)).
- On 2026-12-09 the release build's sidecar showed no visible window (only a headless `conhost`) and answered IPC. After the app process was force-killed, the sidecar exited within 0.27 s and no controller was left. Not repeated under `yarn tauri:dev`.

Pending (more and longer streams): with a route up through WSL2, open more than eight streams at once through `serve-endpoint` (each with its own `wsl.exe`) and keep one open for more than 30 minutes.

Done on 2026-11-26 (see "Windows and WSL2 run (Step 35)"):
1. Shared journal read lock: passed (lock tests 20x; `go test` for both modules with Go 1.26.2 and 1.23.2; `-race` needs cgo, missing on that Windows machine, so it ran in WSL).
2. Controller state files during `serve-endpoint`: saves and some CONNECTs failed; fixed in the store's read and save paths shared by every lab command and the API (delete sharing, POSIX rename, bounded retries).

## Next Milestone

- The network engine MVP is complete: release v0.3.0-alpha.1 (Step 36), checked with its release binaries on Windows through WSL2, and on macOS with two Lima runtimes using a local build of the release commit; v0.3.0-alpha.2 adds the `list-labs` fix. A source without an answer no longer faults a lab since then, which needs a new release.
- Further work belongs to the next product phase (VPN rotation, UDP, IPv6, automatic VM management, desktop activation, Universal Messenger integration), not the engine MVP.
- It builds on (details in the step entries):
  - the monitor overlay, isolated DNS, proxy plane, API-created endpoints, several streams per runtime and the endpoint-to-runtime integration (Step 35, Windows/WSL2 and Lima)
  - the SOCKS5 proxy runtime (34); the kernel-timed traffic gate (33); continuous egress monitoring (32)
  - reboot-bound reservation recovery and the helper epoch witness (31E.3, 31E.3a); cross-process authority races, concurrent reservations and the cross-runtime collision refusal (31E.2, 31E.1)
  - the reservation lifecycle on the real tunnel (31D.3e) with release command, release journal, generation-bound revocation, lease preparation, prepared lease, provisioned authority and signed orchestration (31D.1–31D.3d.2)
  - the durable authority and its registry (31B, 31C); the local egress candidate (31A); the generation-scoped pin (30A); the signed generation binding and V2 cutover (30B.1, 30B.2).
- Open: the first signed attempt of a session sometimes fails because a probe worker exits with an error the helper does not record.
  - Seen in Steps 29B.1, 29B.2b, 29C.4c, 30A and 30B.2 on Lima, and the single-source probe on WSL2; in 31E.1 and 31E.2 it was the first probe about a second after `connect-tunnel`, and a fresh lab probed 10 s after connecting then succeeded; in 31E.3 both reservations, 10 s after `connect-tunnel`, succeeded at once.
  - Since Step 32 a failed worker names a coded reason in the helper's error, but no failure has recurred, so the cause is still unknown.
  - The 2026-11-27 `ident_me … HTTPS_REQUEST_FAILED` failures on Lima had a different, known cause: `4.ident.me` had moved.
- WSL2 ran the single-source and multi-source paths on 2026-11-25, and the proxy plane, monitor overlay and isolated DNS resolver on 2026-11-26 (the first probe of every session succeeded). Native Linux has not been run. See `docs/PRIVILEGED-HELPER.md`.
