# EgressLab Architecture

## Scope

A desktop workstation for configuring and observing network routing resources. The v1.1.1 Claude Design prototype is a UX reference only (see "UX source"); no prototype runtime is reused.

### Components

1. **Desktop UI**: SvelteKit SPA in a Tauri 2 window. It reaches the Go controller only through Tauri's Rust supervisor and private pipes (see "Desktop supervisor and private IPC"). The HTTP API is for development.
2. **Go control plane**: persists routing profiles and proxy endpoint *definitions*; read-only status and CRUD endpoints. The API itself handles no network traffic.
3. **Linux network agent** (`services/network-agent`):
   - **Read-only HTTP API**: GET-only discovery (system info, capabilities, links, namespaces) behind a bearer token. Must run unprivileged.
   - **Lab code, CLI only, run with `sudo`**: owned lab namespaces with ownership markers and crash recovery; a sealed nftables table with kernel readback and drift blocking; a per-tunnel VM-side underlay policy (fwmark plus an endpoint-only table); egress probing with sticky active-IP leases; an encrypted, opt-in WireGuard config store.
   - No HTTP handler can trigger lab code. The boundary required before that changes is in `docs/PRIVILEGED-HELPER.md`.
4. **Proxy data plane**: SOCKS5 and HTTP CONNECT listeners (`serve-endpoint` and the desktop endpoint manager), only for a verified route with a durable reservation.
   - The helper authorizes each CONNECT, dialed inside the lab namespace; hostnames resolve through an isolated DNS-over-HTTPS resolver on the same route.
   - See "Proxy" in `docs/PRIVILEGED-HELPER.md`.

### Invariants

- No profile is considered active merely because it exists.
- No proxy listener is started before its route has passed verification.
- Unique public egress IP across isolated profiles is mandatory; no manual override.
- Mandatory kill-switch and no direct fallback when the tunnel becomes unavailable.
- No statement of verification without a real egress check.
- No credentials or VPN private keys are stored in control-plane state.
- A local-only control API is *not* sufficient authorization for privileged network actions; those need authenticated IPC or a mutually authenticated transport.

### Trust boundary (J4.F, J4.G)

| Threat | Guarantee |
|---|---|
| A remote client without credentials | refused |
| A managed probe or proxy-dial worker | not root, no capabilities or supplementary groups, `no_new_privs`; cannot read the vault or the key |
| A capability with a bad signature, or expired | refused |
| A lost runtime | no direct fallback |
| A corrupt journal | fail-closed |
| A process of the same host user | not isolated: it can read the user's files, the DPAPI key and an unlocked Keychain |
| An administrator or root | outside the boundary |
| A filesystem or snapshot rolled back to an older valid journal | not detected |
| A controller or installer older than the maintenance fence | not supported: every controller and installer of an authority upgrades together; an older one run outside the upgrade procedure is not stopped |
| A maintenance receipt | matched to its ticket, not signed: trusted as far as the installer and the command that ran it |
| An echoing agent | its replies never carry the controller's whole token into discovery |
| More than 4,096 reservations in an authority's history | refused; no compaction |
| A power loss on Windows | no directory flush: a name just published may be lost |
| A provider that changes its NAT | two routes may share an exit address until a monitor sees it |

- Secret-bearing text is kept out where it starts, not redacted afterwards: an operation logs its metadata, a helper call given input drops the helper's stderr, the endpoint request error is fixed, and the parsers refuse with fixed messages. A helper's own failure text still reaches the error, and recovery logs keep the engine's error text.
- `limactl` and the guest system tools are found only in fixed locations and checked for ownership; system tools run with an explicit environment list. This guards against a careless filesystem, not against root.
- The app tries to clear a copied secret after 30 s if unchanged. A clipboard history or another program may keep it before then, a busy clipboard can defeat the clear, and the check-then-clear is not atomic on the native clipboard.

### Repeated JSON keys

Two checks, one per trust boundary, kept apart on purpose. Change one only with the other in view.

- Controller (`control/strict_json.go`): the state file and profile and endpoint request bodies; since J4.E also every helper reply (`labruntime` responses and proxy-stream acknowledgements), the agent's health and discovery replies, DoH answers and the maintenance receipt. Keys compared as `encoding/json` matches field names (ASCII case and Unicode simple folding), at any depth. A repeated key in a helper reply is `INTERNAL` ("ambiguous helper response"), never a success.
- Helper (`strictjson`): JSON from `ip` and `nft`, the vault file and, since J4.E, every helper IPC frame and helperctl's stdin (capability, stage input, proxy capability frame). ASCII case-insensitive; refuses non-ASCII keys and nesting deeper than 64. It scans keys only, so no copy of a value (a config) is made. A refused request frame gets the same `INVALID_REQUEST` as any malformed frame.

### Data model (v0.1)

- `RoutingProfile`: `id`, `name`, `status=unconfigured`, `unique_ip_required=true`, `kill_switch_required=true`, and an optional `route` (`docs/ROUTE-TOPOLOGY.md`).
  - `route`: `topology` (`single_hop` or `double_hop`), `transport` (`direct`), `provider_multi_hop` (single hop only: the provider's chain, exit verified only). Set when the profile is created (`POST /api/v1/profiles` with `name` and `route`); no route means single hop, direct, and that default is never stored spelled out.
  - The state is version 1 until a profile has a route, then version 2, so a controller from before routes refuses it rather than drop the route. A present `route` must be a whole object (no `null`, `{}` or empty field); no key may repeat anywhere in the state or in a profile or endpoint request body (`POST /api/v1/...`), compared case-insensitively as Go matches field names. Startup also refuses a route in version 1, a spelled-out default and any unknown value.
  - The helper builds single hops and direct Double-hop routes (`docs/ROUTE-TOPOLOGY.md`; helper interfaces 3 to 6 behind the route flags). Any other route (a provider multi-hop with a Double-hop, another transport) is refused with `ROUTE_TOPOLOGY_UNSUPPORTED` before a helper call (the desktop already at admission), and the lab, stage, connect and probe signers refuse it too.
  - An unsupported route edited into the state under a running endpoint is not served again: each new stream's guard discards the signed capability, and a recovery stops (a new hold it already made stays, with its lab, for release). Teardown (disconnect, delete-lab, release, revocation, unbind) never checks the route.
- `ProxyEndpoint`: `id`, `name`, `protocol`, `listen_host=127.0.0.1`, `port`, `profile_id`, `status=draft`.
- JSON state in the OS config directory, or `EGRESSLAB_DATA_DIR`. Writes are serialized and atomic (temporary file, then rename on the same filesystem). Each write reloads the file first, so an edit saved before the write starts is kept (one saved during it can be lost) and an invalid file refuses the write. Once the file is replaced the store keeps the change; a failed directory sync after it is reported, not rolled back.
- Outcome of a synchronous profile or endpoint configuration reply (HTTP profile deletion included):
  - committed: 2xx, saved with the platform's sync (Windows has no directory sync);
  - not committed: any other refusal, the change was not made;
  - uncertain durability: `500 STATE_UNSYNCED`, the change is in force and shown, but a crash could undo it. The app refreshes, shows a warning until dismissed, and never retries it; an endpoint deletion is still recorded, as a warning.
  - A lost reply leaves the outcome unknown. Not covered yet: the desktop's `delete_profile` operation (same store, through the operation path), the operations store, recovery policies, runtime state and credential rotation, which keep their codes.
- Windows: readers open state files with delete sharing and a save renames with POSIX semantics (`FileRenameInfoEx`), so a save can replace a file another process (`serve-endpoint`, on every CONNECT) is reading. A transient refusal (e.g. a scanner under `%APPDATA%`) is retried up to 5 s on a save; on a read 250 ms, or 25 ms for a missing file.

### Network API

- `GET /api/v1/health`, `GET /api/v1/overview`.
- `GET`/`POST /api/v1/profiles`, `DELETE /api/v1/profiles/{id}` (see "Proxy integration, Batch 3").
- `GET`/`POST /api/v1/endpoints`, `DELETE /api/v1/endpoints/{id}`.
- `POST /api/v1/endpoints/{id}/start`: always `409 ROUTE_NOT_VERIFIED`.
- `GET /api/v1/tunnels`: WireGuard interfaces the agent discovered, all `managed=false`.
- `GET /api/v1/agents`: agent health and sanitized read-only discovery; empty without `EGRESSLAB_AGENT_TOKEN`.
- `GET /api/v1/discovery`: both of the above from one agent snapshot, as `{agents, tunnels}`.

Rules:

- **Paging.** Profiles and endpoints with no query list everything. `?limit=N&offset=M` (each exactly once, `limit` 1 to 500, `offset` 0 or more, nothing else) returns one page, plus `next_offset` when more follow. Any other query, malformed included, is `400 BAD_PAGE`.
- **Startup.** The controller re-validates every invariant of the persisted state and refuses to start on any failure: ID formats, unique names, ports and IDs, endpoint-to-profile references, statuses, the loopback listener, enabled policy flags.
- **Scope.** Loopback only, not a remote management API. CORS allows the Tauri origins, and the Vite development origins only in an unstamped build (`0.3.0-dev`); this is not process authentication. `EGRESSLAB_CONTROL_TOKEN` must be 64 hex characters (32 random bytes).

### Desktop supervisor and private IPC (Step 37)

The desktop app starts and owns its controller; nothing listens on 127.0.0.1:8787 in desktop mode.

- **Sidecar.**
  - The Go controller is a Tauri sidecar (`bundle.externalBin`), built by `yarn build:sidecar` as `src-tauri/binaries/egresslab-controller-<target triple>` (`TAURI_ENV_TARGET_TRIPLE`, else the Rust host).
  - `universal-apple-darwin` gets arm64 and x86_64 sidecars joined with `lipo`.
  - The macOS bundle requires macOS 15.0 (the Go 1.26 sidecar alone needs 12.0).
  - The supervisor starts only that binary, with `-desktop`, on the main window's first request.
- **Pipe protocol** (version 2). One JSON object per line: `{version, id, method, path, body}` on stdin, `{version, id, status, body}` on stdout; logs on stderr.
  - At most 32 KiB a request. Replies come back as they finish, each with its request's `id`. Up to 8 requests at once: GETs side by side; changes (every other method, and the credentials read, which writes the endpoint's nonce on first use) one at a time, in the order they were read.
  - A reply over 1 MiB becomes `500 IPC_REPLY_TOO_LARGE`; the session goes on. Profiles and endpoints are read in pages of 200; `/runtime-config` (one entry per trusted runtime and bound profile) is not paged.
  - A malformed request (not JSON, unknown field, trailing data, other version, no `id`, oversized line) ends the controller without a reply, once the requests already running are answered.
  - The desktop is the only writer. Paged reads run in turn through `inTurn` (`src/lib/api/queue.ts`, used by `listAll`), so two reads of one list do not interleave their pages; writes do not use it, so one can land between two pages.
- **Allowlist.** Allowed requests are replayed through the HTTP handlers in memory (`httptest.NewRecorder`), no socket. Each route is admitted with its method and exact query form; no wildcard.
  - Base API: `GET` health, overview, profiles, endpoints, agents, tunnels, discovery, and one page in exactly the form `?limit=N&offset=M`; `POST` profiles and endpoints; `DELETE` an endpoint by a well-formed ID.
  - Desktop-only routes are listed in their sections below.
  - Anything else is `403 IPC_OPERATION_DENIED`, including `POST /endpoints/{id}/start` and `DELETE /profiles/{id}`.
- **Supervisor** (`apps/desktop/src-tauri/src/controller.rs`): answers only the main window's `controller_request`. Requests go out through one writer thread and replies come back through one reader thread that hands each to its request by `id`, so a slow read (`/runtime-targets`, up to 8 s) holds no other. The webview gets `{status, body}` only.
  - At most 8 requests sent and unanswered; more wait for a slot. 15 s per request from when it is made, that wait included. A request out of time before it is written is refused unsent (rechecked by the writer), and the controller is kept.
  - A request that failed or timed out after being sent discards the controller and is never replayed. The other requests on it fail at once (a change among them may or may not have run), and nothing more is written to it. The next request waits until it is stopped, then starts a new one. Only the controller that failed is discarded, not one that replaced it meanwhile. A reply with an unknown `id` ends the session.
  - JavaScript gets no shell permission.
- **Lifetime.** The app's exit kills the controller at once, even mid-request; one still starting is stopped before any work. If the app dies, the controller sees EOF on stdin and exits.
  - At EOF the requests' context is cancelled and those running are answered. A change read while another change had not finished, and whose turn comes after EOF, never starts and gets no reply; the supervisor has already failed its waiters (J4.E.06). A reader waiting for a slot stops at EOF too.
  - On Unix a FIFO stdin is made non-blocking, so when the session ends on a failed reply the reader is stopped by a read deadline and waited for (up to 2 s). Any other input is left to the process's exit.
- **Dev modes.**
  - `yarn tauri:dev` embeds the built frontend in the dev binary (`--no-dev-server`, `src-tauri/tauri.embedded-dev.conf.json` without `devUrl`). No port serves the window, so no other process can serve the page that gets `controller_request`; a frontend change needs a restart.
  - `yarn tauri:dev:hmr` keeps Vite hot reload, so it trusts whatever serves `127.0.0.1:5173`. It refuses to start while that port accepts connections and Vite uses `--strictPort`, but a process taking the port during the sidecar build would still serve the page. Plain `yarn tauri dev` lacks the port check.
- **Refreshes.** Every 15 s. A store skips a tick while its own refresh runs (the shell's snapshot is still sent); an action's refresh supersedes running ones, so an older result never overwrites a newer one.
- **CSP.** Only Tauri's IPC origins and the dev server; `127.0.0.1:8787` is not allowed.
- **One writer.**
  - Both modes lock `controller-writer.lock` in the data directory (`flock` or `LockFileEx`) before loading the Store.
  - A second controller exits with status 3 ("another EgressLab controller is using this data directory").
  - After a failed request the supervisor waits up to 0.5 s for that status and shows "Another EgressLab controller is using this data directory. Stop it, then retry."
  - The lock ends with its handle. Controllers older than Step 37 take no lock.
- **Browser.** Under `yarn dev`, `transport/http.ts` uses the HTTP API on 8787, 15 s per request. Set `VITE_EGRESSLAB_CONTROL_TOKEN` in the local Vite process to match the controller's `EGRESSLAB_CONTROL_TOKEN`. Desktop-only routes answer 404 there.

### Desktop app on the network engine (Batch 1)

- **`GET /runtime-config`** (desktop only, no query; `DesktopRuntimeHandler` in `internal/control/desktop_runtime.go`): the trusted runtimes and profile bindings of `runtimes.json`, read as the lab CLI reads them.
  - An unreadable file is `503 RUNTIME_STATE_UNAVAILABLE`, without path or cause.
  - It is configuration, not live state: the UI derives no status from a binding's namespace or helper epoch.
- **Errors.** `ApiError` (`src/lib/api/errors.ts`) keeps the backend `code` and HTTP status. A supervisor rejection becomes `DESKTOP_CONTROLLER_UNAVAILABLE`. A reply of the wrong shape becomes `INVALID_RESPONSE`, with the field path, never the value, in `detail`.

#### Frontend layout

`src/lib/api/` keeps sending, reply handling and the calls apart; no path is written inline.

- `endpoints.ts`: every controller path and `withQuery()`; the page query keeps the order `limit`, `offset`, as the allowlist requires.
- `config.ts`: the Tauri command, the HTTP root (`VITE_EGRESSLAB_API_URL`, else `http://127.0.0.1:8787`) and `/api/v1` prefix, the 15 s timeout, page size 200, 10 s health interval, 15 s refresh.
- `transport/`: raw status and body through Tauri IPC (`desktop.ts`) or `fetch` under `yarn dev` (`http.ts`). A build outside Tauri gets `DESKTOP_RUNTIME_REQUIRED`.
- `request.ts`: a path and a required decoder; non-2xx becomes `ApiError`; nothing is cast unchecked. `queue.ts` holds `inTurn`, `pagination.ts` `listAll`.
- `decode.ts`: in-house decoders, no library. `optional` accepts only a missing field (Go's `omitempty`), not `null`. `object` drops unknown fields, so a new backend field breaks nothing.
- `schemas/`: one decoder per reply, against `src/lib/types/` (e.g. the runtime provider is exactly `lima`, `wsl` or `native`). Every new route gets one.
- `connection.ts`: reports each request's outcome (transport threw: unreachable; any status: reachable). No Svelte state.
- `services/`: the calls, one file per area, e.g. `listAll(endpoints.profiles, decodeRoutingProfile)`.

Other folders in `src/lib/`: `types/`, `health/`, `i18n/`, `styles/`, `theme/`, `state/`, `assets/`, `components/<group>/`, `layouts/`, `features/`.

**Health monitor** (`health/index.svelte.ts`, started by `AppShell`) holds the controller health shown in the top bar.

- `GET /health` every 10 s. A request that cannot reach the controller turns it red at once; one that reaches it while red triggers a probe.
- One probe at a time, never a probe for a probe's failure, so a dead controller is asked once per interval. A tick is skipped while green if other requests got through, and while the page is hidden; showing it probes at once.
- A probe goes through the supervisor, which restarts a stopped sidecar. Restarting a dead controller is the supervisor's job, not the monitor's: while hidden, only the startup loop and an operation's follow-up reach the controller.

#### Text and languages

- No hardcoded UI text; a small in-house module, no dependency.
- `src/lib/i18n/messages/en.ts` is the source of truth. `messages/vi.ts` is `Record<MessageKey, string>`, so svelte-check fails on a missing key.
- Components call `t(key, params)`; `{name}` placeholders come from `params`.
- Locale: `LanguageSwitcher` in the header, saved as `egresslab.locale` in `localStorage`. With nothing saved, a `vi*` browser language picks Vietnamese, else English. It sets `<html lang>` and the date format.
- An error shows its `errors.<CODE>` text, else the backend message, else "Unexpected error". The code is always shown, untranslated.
- `scripts/check-i18n.mjs` (in `yarn run check`) fails on a missing, empty or unknown key, on placeholders that differ from `en`, and on letters in markup text or in a literal `title`, `aria-label`, `placeholder` or `alt`. Only "EgressLab" is allowed.

#### Styles

Values follow the Egress Design Language in `design/DesignSystem.html`, under descriptive names. The root layout imports four files from `src/lib/styles/`:

- `fonts.css`: npm fonts (SIL OFL) bundled and split by Unicode range; nothing is fetched at run time, and the CSP allows fonts only from the app. Inter Variable for English, Be Vietnam Pro for Vietnamese.
- `tokens.css`: CSS variables only.
  - `--font-sans` switches to Be Vietnam Pro under `:root:lang(vi)`, so the language picks the font.
  - Colors `--color-*` (dark on `:root`, light on `:root[data-theme='light']`), type roles `--type-*`, spacing `--space-xs` to `--space-2xl` (4, 8, 12, 16, 24, 32 px), `--radius-*`, `--layout-*`, `--duration-*`, `--layer-*` and the rest.
- `base.css`: reset, body text 13/20, `h1` to `h3` as page, section and card titles, focus ring, scrollbar, reduced motion, and the `.text-*` utility classes.
- `motion.css`: keyframes shared by several components (Svelte scopes component styles).
- **Theme** (`src/lib/theme/index.svelte.ts`): `dark` (default) or `light`, set as `<html data-theme>` and saved as `egresslab.theme`. `ThemeToggle` in the top bar is labelled with the action ("Switch to light theme"). Following the OS setting is not built.

#### Components

Built from `design/DesignSystem.html` on the tokens, in `src/lib/components/<group>/` (`typography`, `buttons`, `inputs`, `status`, `feedback`, `data`, `overlays`, `navigation`, `patterns`, `charts`, `icons`, `brand`).

- **`Text`** is the one way to set text in a role (`variant`, `tone`, `truncate`, `tabular`, `as`). It applies the `.text-*` classes, so values stay in `tokens.css`; roles, tones and default elements are in `typography/text.ts`.
- **Icons.**
  - One 24×24 SVG per file in `src/lib/assets/icons/`, kebab-case, `stroke="currentColor"`.
  - `components/icons/index.ts` imports them as `?raw` and defines `IconName`: a misspelled name fails svelte-check, a missing file fails the build.
  - `Icon` inserts the markup with `{@html}`, safe only because the files come from the repository: never pass other text to it.
  - Without a `label` an icon is `aria-hidden`.
- **Logo.** Master `src/lib/assets/brand/egresslab-logo.svg`, a flat tile with no gradients or ids, so it can be inlined more than once. `yarn brand:icons` regenerates the favicon and the Tauri icons from it.
- **Tone.** `tone.ts`: success, warning, critical, info, accent, neutral, each with a default icon, so status never relies on color alone.

##### Elements

HTML elements that mean what they show; ARIA roles only where HTML has none.

- `Modal`, `Drawer`, `Popover`: `<dialog>` opened with `show()`, not `showModal()`, which would put them in the top layer above the toasts and make the toasts' live region inert. Backdrop, focus trap and Escape stack are our own.
- An open `Modal` makes everything outside it inert (`inertOutside`, `overlays/layers.ts`) except `staysActive` elements (only the toasts). Closing restores only what it changed, before focus returns to the opener.
- `ProgressBar` is `<progress>`; `MenuSeparator` `<hr>`; `CodeBlock` `<pre><code>`; `SearchInput` sits in `<search>`.
- `Switch` is `<input type="checkbox" role="switch">` (a `locked` one stays focusable and cancels the click). `SegmentedControl` is a `fieldset` of native radios; `OptionCard` a `label` with a native radio. Checked and focus looks use `:has(:checked)` and `:has(:focus-visible)`.
- `MetricTiles`, `KeyValueList`, `Guarantees` are `<dl>`. A clickable `MetricTile` puts its `button` in the `dt`, stretched over the tile.
- `Sidebar` is `<aside>` (`header`, `nav`, optional `footer`); `NavGroup` a `ul`; `NavItem` an `li`.
- `Card` is a labelled `section`; `Toaster` an `ol`; dates `<time datetime>`; the top bar's controller status a `p` with `role="status"`.
- `Menu` keeps `role="menu"` (a checked `MenuItem` is a `menuitemradio`), and `Tabs` keeps `tablist`/`tab`: HTML has no element for either.

##### Behaviour

- Escape closes only the top-most layer (`overlays/layers.ts`).
- `Modal` makes the page inert, keeps focus inside and returns it to the opener. `Drawer` is non-modal: it focuses its close button on open and returns focus on close if focus was inside. Toasts stay above a modal.
- `Menu` and `Tabs` move with the arrow keys, Home and End; `Tabs` has one tab in the Tab order; `Menu` closes on Escape, Tab or an outside click. Focused tabs and clickable tiles use `--focus-ring-inset`.
- Toasts: polite, at most four, each closes after 5 s.
- Components take text from the caller; their own words (close, copy, dismiss, loading and so on) are i18n keys.
- **Gallery** (`src/routes/dev/components/`): every component and icon, the color tokens with dark and light values and WCAG contrast, spacing and shape, and typography, all read from the tokens or the rendered text.
  - Sample text is English only (`samples.ts`).
  - `load()` answers 404 outside `yarn dev`, but the code ships in the production bundle; deleting the folder removes it.
- **Not built** (whole screens rather than parts): topology canvas, lanes map, crosshair chart, incident, recovery and connection-test flows, command palette, wizard, log rows, settings rows, window chrome mock.
- Observed runtime, route and operation states map to tones in `src/lib/features/presentation.ts`; `TunnelStatus` and `EndpointStatus` have none yet.

### Shared engine and desktop operations (Batch 2)

The desktop controller runs the lab CLI's code to trust and untrust runtimes and to connect, disconnect and unbind profiles. The app's screens drive it (see "App screens").

- **`internal/labops`** holds the lab CLI's use cases (runtime trust, labs, tunnel, probes, reservations, release, recovery).
  - A `Session` carries the data directory, runtime provider, context, key store, clock and reservation root.
  - The CLI wraps it, keeps the printing, and builds a fresh `Session` per call, so a recovery step keeps its own context.
  - Orchestration stays out of `control`, which `labruntime` imports.
- **`internal/desktop`** is wired only in the `-desktop` controller; the HTTP API serves none of its routes:
  - `GET /runtime-status`: the runtime observer's last snapshot.
  - `GET /runtime-targets`: `{provider, items: [{name, running, helper}], error_code}` for the trust form.
  - `GET /routes`: one reconcile as `{observed_at, tunnels, reservations, leases, error_code}`, so the lists never come from different reads.
    - `tunnels`: per bound or held profile: runtime, namespace, lab state, tunnel generation, route state (`ready`, `disconnected`, `attention`, `unknown`), error code; the topology the profile asks for (`desired_topology`, read from disk each round, absent when the profile or store cannot be read), the one the helper built (`observed_topology`, `single_hop` while it shows a lab) and, only while `ready`, `verified_topology`.
    - `reservations`: every journal hold: ID, owner (profile, runtime, namespace, generation), reserved IPv4, time.
    - `leases`: per held profile: whether the helper holds its prepared lease, and whether the monitor is healthy.
    - Empty lists before the first reconcile. `error_code` is the runtime state's, else the journal's.
    - IDs, states and the reserved address only: never a nonce, key, key hash, capability or WireGuard config (`TestReadRoutesShowOnlyMetadata`).
  - `POST /operations` (`202` with the operation), `GET /operations` (newest first), `GET /operations/{id}`. IDs are `op_` plus 32 hex digits (`control.ValidDesktopOperationID`).
  - `PATCH /api/v1/profiles/{id}` with `{"name"}`: rename only; the ID, which bindings, stages and holds name, stays. Desktop only.
- **Runtime targets.** Provider `labruntime.DefaultKind` (WSL on Windows, Lima on macOS, native on Linux). Items from `wsl.exe --list --quiet` and `--list --running --quiet` (`WSL_UTF8=1`, read as UTF-16LE when ignored) or `limactl list`. Names a runtime would refuse are left out.
  - A failing full WSL list (as when WSL is not set up) or any list over 5 s gives `RUNTIME_TARGETS_UNAVAILABLE` with no items; commands are killed at the deadline (1 s `WaitDelay`). A failing running list means none running.
  - `helper`: the read-only helper-info call (a trust's first call) answered. Only running targets are asked, in parallel, up to 3 s after the list; a later answer reads `false` until Refresh. A stopped target is never asked: asking would start it, and nothing would start its helper (no systemd unit yet).
  - It runs on each read, so the app reads it after the page's first reads and on Refresh only: never in the poll, never twice at once.
- **Ready.** A route is `ready` only with one owner across the binding, the journal and the answering helper; otherwise `attention`:
  - the helper is the trusted runtime's (`RequireSigningRuntime`: runtime ID and helper key pinned at trust-runtime) and speaks the app's interface level;
  - the hold names the bound runtime, the pinned key, the lab's namespace and the answering helper's epoch; the binding names the same namespace and epoch;
  - the lab is `tunnel_configured`, and the lease is prepared for the profile, that namespace, that reservation and the journal's authority ID;
  - the monitor is healthy;
  - the profile asks for the topology the helper built. A profile edited to ask for another topology, or deleted, under its tunnel reads `attention`: at once in the routes, endpoint, dashboard, topology and IP views, which read the last round against the profiles held now, and in the app's profile, tunnel and endpoint screens, which check a ready route against the profile they show; from disk at the next round. Diagnostics shows the round as read. The dashboard still counts that tunnel.

#### Runtime observer

`runtime.go`. `InspectRuntime` checks the helper's identity and reachability only; every mutation still checks the controller key and its own authorization.

- **Interface level.**
  - `HelperInfo` reports `interface` (`helperipc.HelperInterface`; 1 adds `LeaseInfo`, 2 adds `StageWireGuardConfigV1`, 3 the role-bound stages and `ConnectRouteV1`, 4 to 6 the route probe, monitor and traffic behind the helper's route flags; missing counts as 0).
  - The app needs 1 (`control.LabHelperInterface`); the import needs 2; a Double-hop profile needs 3 to stage, 5 to connect and 6 to serve an endpoint.
  - Below that a trusted helper reads `incompatible`: a reconcile stops at `HelperInfo`, its routes read `unknown` with `HELPER_INCOMPATIBLE`, and a connect refuses before creating anything.
- **Compatibility.** Older controllers decode `helperctl` output strictly, so `helperctl helper-info` keeps the old shape and `helper-interface` adds `interface`.
  - The controller asks `helper-interface` and reads `helper-info` only when `helperctl` answers with its usage (`INVALID_REQUEST`); helpers built between `b05085b` and the split report their level there. Other errors are returned.
  - A transport remembers a helper whose `helperctl` lacks `helper-interface` but whose `helper-info` carries a level, and asks it `helper-info` alone (one process per CONNECT) while the same helper ID answers with a level above 0. Anything else re-runs the full sequence in the same call.
- **Rounds.** Every 30 s and after each operation, 20 s per runtime. IPC reads only the cached snapshot. Each round also reconciles routes (`Manager.RefreshRoutes`: journal, runtime state, labs and leases of every bound or held profile), so outside changes and lease health stay current.
  - `RESERVATION_BUSY` is not retried: routes read `unknown` until the next round. A runtime not online is not called again; its routes read `unknown` with `RUNTIME_UNAVAILABLE`, `RUNTIME_UNTRUSTED` or `HELPER_INCOMPATIBLE`.
  - The round kicked by a startup or operation reconcile skips its own reconcile (`freshRoutes`) when that one read everything without an error code under 5 s before and every runtime is online. A read timed ahead of the clock is never fresh.
  - Rounds are skipped while an operation runs (its steps do not retry a busy helper); the operation kicks the observer when the lock frees.
  - On WSL each round starts `wsl.exe`, which keeps the distribution running while the app is open.

#### Operations

`operations.go`, `operation_store.go`. The `Operation` type, its kinds and statuses are the contract with the app.

- **Request.** A kind and IDs only; unknown or foreign fields are `400`. Commands, capabilities, namespaces and arguments never come from the desktop.
  - `trust_runtime`: provider and target. `untrust_runtime`: runtime.
  - `connect_profile`: profile, runtime and optionally the confirmed stage. `disconnect_profile`, `unbind_profile`: profile.
  - `start_endpoint`, `stop_endpoint`: endpoint (see "Proxy endpoint manager").
  - `import_wireguard`: profile, runtime and the config, which the Rust shell adds (see "WireGuard import").
  - Batch 3 adds `delete_profile`, `rotate_credentials`, `start_profile_endpoints`, `stop_profile_endpoints` and `check_connection`; a recovery is recorded as `recover_profile`.
- **Admission** reads local files only: the profile exists and the runtime is trusted; disconnect and unbind need a binding; untrust needs no bound profile (`RUNTIME_IN_USE`); a trust target must be a name `labruntime` accepts (no leading `-`) and exactly the provider's target.
- **Recording.** The intent is durable before the `202`, else `503 OPERATION_STORE_UNAVAILABLE`.
  - History: `desktop-operations.json`, the last 100, replaced atomically (`control.ReplaceStateFile`; on Windows readers never block it). A trust's provider and target are stored but not shown.
  - Endpoint operations (any with an endpoint ID, plus the profile-wide start and stop) stay in memory: their effects end with the controller, and older controllers decode the file strictly and would refuse `endpoint_id`. They are capped at 100 separately.
  - An unreadable history refuses new operations and is reconciled once.
- **One at a time**, else `409 OPERATION_ACTIVE`. Handlers never wait for the engine.
- **Steps** are written before they run; an unwritable step stops the operation before it runs. With no mutating step before it, that is `failed` with `OPERATION_STORE_UNAVAILABLE`; after one, `uncertain` with `STATE_UNCERTAIN` ("the previous step may have changed state"), for every kind and for a tracked recovery alike (J4.E.06).
  - `verify_egress` is a mutating step: the probe opens a window in the lab, and a failed one faults it.
- **Outcome.**
  - On a mutating step only a definite coded refusal is `failed`.
  - `RUNTIME_UNAVAILABLE` (also a killed `helperctl`), `INTERNAL`, uncoded errors, `STATE_UNCERTAIN`, `*_UNCONFIRMED`, a corrupt or unavailable journal and a deadline are `uncertain`.
  - On a read step any error is `failed`.
  - A record lost after a committed step does not make it a failure.
- **Restart.** Queued or running operations become `interrupted` and are never replayed.
- **Reconcile** reads bindings (`runtimes.json`), labs and leases (trusted helpers) and holds (journal, shared lock) at every start, after each operation and in every round. Operation history is never the source of truth for a hold. A route shows its hold's generation only while the helper holds that hold's lease.
  - At a clean start it runs in the background; admitted operations wait for it. After interrupted operations, or with an unreadable history, nothing is admitted until it ends.
- **Untrust** never calls the runtime or builds a provider, so a runtime that is gone can be removed.
  - `check_runtime`: trusted, no bound profile, no journal hold it owns (`RUNTIME_RESERVATION_HELD`; only the CLI's `release-egress` or `recover-egress` can release such a hold).
  - `untrust_runtime` (mutating, last, so a later record-write failure cannot fail it): `labops.UntrustUnusedRuntime` re-checks bindings under the runtime state lock and removes the record. The CLI's `untrust-runtime` also drops the bindings.
  - Both hold the journal's shared lock across the change. They refuse a runtime the journal holds an address for (`RUNTIME_RESERVATION_HELD`) and a journal that cannot be read: damaged, another controller key, or no authority root.
  - They, and `abandon-runtime`, also refuse a runtime under a pending maintenance fence (`RUNTIME_MAINTENANCE_PENDING`; see the upgrade flow below), or any runtime of an authority whose fence is unreadable (`RUNTIME_MAINTENANCE_INVALID`).
  - With no authority ever initialized, they check under `runtimes.lock` that it is still absent.
  - The lab CLI's `abandon-runtime RUNTIME_ID` takes the same locks for a runtime that is gone for good.
    - It removes the runtime and its bindings even while the journal holds addresses for it, and prints the profiles it unbound and the holds it kept.
    - The journal stays byte for byte, because only a retirement receipt or a reboot recovery may release a hold.
    - The addresses therefore stay held, and their profiles can neither reserve nor be deleted.
    - The same runtime trusted again can release them.
    - It builds no provider and makes no liveness check, so abandoning a live runtime only costs its trust record.
    - The desktop shows a hold on an untrusted runtime as `RUNTIME_UNTRUSTED`, as before.
  - The helper keeps running; trusting it again restores the runtime.
  - The Runtimes page offers Untrust, with a confirmation, only on a runtime with no bound profile, and shows the last failed or unfinished untrust.

#### Connect, disconnect, unbind

- **Connect** (`tunnel.go`) holds the profile's `recover-<id>.lock` for the whole operation; a profile supervised by `serve-endpoint -recover`, or with a served endpoint, is `ENDPOINT_ACTIVE`.
  1. **Validate** the profile, the trusted runtime and its helper (`RequireSigningRuntime`), and no hold for the profile (it would refuse the reserve after the lab and tunnel exist).
  2. **Stage**: a confirmed stage must still be current; otherwise the current one is used and recorded. An incompatible stage stops here.
  3. `CreateLab`.
  4. `ConnectTunnel`.
  5. `ProbeEgressMulti`, retried on `EVIDENCE_UNAVAILABLE` only, up to 4 times, 5 s apart.
  6. `ReserveEgress`, retried on `RESERVATION_BUSY` only, up to 6 times.
  7. **Prepared lease** naming the profile, namespace, reservation and authority.
  8. **Fresh monitor health**: normally at once; else re-read every 2 s for 30 s (the monitor's renewal budget), then `failed` with `MONITOR_UNHEALTHY`.

  Each labops call has its own 300 s. A failure cleans nothing up: the lab, tunnel and hold stay for the snapshot and a disconnect.
- **Disconnect** works from the actual state, each step only if needed, so it also cleans up a failed, interrupted or uncertain connect.
  1. **Listener checks.**
     - Hold `recover-<profile>.lock` to the end, so no `serve-endpoint -recover` rebuilds the route (already held: `ENDPOINT_ACTIVE`).
     - Also `ENDPOINT_ACTIVE`: a stored endpoint of the profile whose port on 127.0.0.1 cannot be bound, or one the app starts or serves (at admission and here).
     - The app never stops an endpoint on its own.
  2. **Owner.** The hold's owner must match the binding (runtime, namespace, helper epoch, key), else `OWNERSHIP_MISMATCH` and nothing is released.
  3. `ReleaseEgress`, retried on `RESERVATION_BUSY` only; any other error stops the workflow. It must report a retired generation, else `EGRESS_REVOCATION_UNCONFIRMED`; the lab is never deleted past an unconfirmed release.
  4. **Holds re-read** right before the delete; a new hold leaves the lab.
  5. `DeleteLab` for the lab the trusted helper lists for the profile (with a current record, the one it names).
- **Unbind** frees a profile from its runtime so the next connect can choose one. It creates, releases and deletes nothing, and never runs on its own.
  1. `check_route`: the recovery lock and listener checks; the binding's trusted runtime and helper; no hold for the profile (`RESERVATION_HELD`), since a hold names the runtime that must release it.
  2. `unbind` (mutating), as the CLI's `unbind-profile`: under the binding lock the runtime must still be the binding's (`OWNERSHIP_MISMATCH`) and its helper must list no lab for the profile (`LAB_EXISTS`).

#### App screens

Sidebar pages in `apps/desktop/src` (observability screens: see "Observability and diagnostics, Batch 4"):

- **Runtimes** (`/`): trusted runtimes (connectivity, helper epoch, ID, helper key), the bindings, and the trust form.
  - The form lists the detected provider's untrusted targets (names compared case-insensitively, as `wsl.exe` and the Mac's disk do). Only a running target whose helper answered can be chosen; others show a hint (`limactl start`, or start the helper).
  - A typed name, checked against the controller's rule, is accepted only when the list cannot be read.
- **Routing profiles** (`/profiles`): create, rename; runtime, route state, reserved IP, lease, monitor, last stage and last operation.
  - Connect is offered only while the route reads `disconnected` with no lab or hold, through a trusted runtime (a bound profile only through its binding's). The connect and the helper still refuse a hold or a second lab (`LAB_EXISTS`).
  - Disconnect, and Unbind on a bound `disconnected` profile, ask first. An `uncertain` or `interrupted` last operation shows a warning and is never retried.
- **VPN tunnels** (`/tunnels`): each managed lab with its lifecycle (lab, tunnel, IP reserved, lease prepared, monitor healthy) and details, then every reserved IP in the journal.
- **Proxy endpoints** (`/endpoints`): see "Proxy endpoint manager".
- **Operations** (`/operations`): the history, filtered by status.

**State** (`src/lib/state/`):

- **Polling.** The shell polls every 15 s with one request, `GET /api/v1/shell-snapshot` (desktop IPC only, no query). Its parts are the replies of `/runtime-config`, `/runtime-status`, `/profiles?limit=200&offset=0`, `/routes`, `/endpoint-status` and `/operations`, each `{status, body}` as that route answers through the same handler, so one part can fail alone; a part that is not JSON is left out and logged. No part asks a helper or takes the operation gate: they wait only on short locks and state-file reads and writes, so the six in turn fit the supervisor's 15 s for one request. Each store reads its part as its own reply, under a refresh ticket taken when the snapshot is sent (`state/shell.ts`). A snapshot the desktop transport fails (no reply, the supervisor's timeout, an oversized frame) fails every store with that error and nothing more is sent; any other failure (a reply over the IPC limit, a controller without the route), a missing part or a second page of profiles leaves the store to its own reads. At startup it reads every 1.5 s, up to 30 s, until the routes and runtimes carry an `observed_at` and the operations read cleanly; a failed read does not end this early (the sidecar may still be starting). Recovery policies are read by Profiles only, on entry and every 15 s.
- **Hidden window.** Polls (`startPolling`), the health monitor, the live counters and the clock pause while the page is hidden, and polls catch up when it is shown; the startup loop and an operation's follow-up keep reading. Hidden (`state/visibility.ts`) is `document.hidden` or a minimised window: WebView2 leaves `document.hidden` false for a minimised Tauri window, so each resize or focus change reads Tauri's `isMinimized`, one read at a time. No listener, a refused read or one unanswered in 2 s counts as shown. The live counters read their history again on the first tick shown.
- **Active operation.** Read every 1.5 s, and every button that starts an operation is disabled (profile create and rename stay).
  - Failed reads back off by doubling until the 15 s poll takes over (at once if unreachable or not found). Whichever read first sees the end announces it.
  - A list whose read started before a submit's reply was applied is discarded, since it may lack the new operation. The supervisor serializes requests; `yarn dev` does not.
  - The controller records the end before reconciling, so the buttons stay disabled until the routes (for a trust, the runtime status) carry an `observed_at` no earlier than `completed_at`, at most 150 s. A failed read of that view ends the wait and marks it unread. A toast reports the result.
  - `409 OPERATION_ACTIVE` reloads the operations.
- **Stale routes.** Routes count as read only while the last read succeeded, has an `observed_at` and no error code, and is at most 90 s old (`apiConfig.routeStaleMs`; `state/clock.svelte.ts` ticks every 5 s, so a view goes stale without a request).
  - Otherwise profiles read `unknown` with no IP, lease, monitor or action, `/tunnels` shows no route or hold, and a banner says why (failed, unread with the code, out of date). A failed read clears the view.
  - A profile without a route item reads `disconnected` only while routes are read.
  - The observer pauses during an operation, so in a long connect the routes go stale and read `unknown` until the next reconcile.
- The stage shown is the last connect's or a later import's; none is shown before the first (a missing one fails the connect with `STAGE_NOT_FOUND`).
- Services for these routes call `request()` directly, since the IPC refuses a query string on them.

#### Limits

- **Listeners.** The checks see stored endpoints, `-recover` supervisors and the app's own listeners only. An ad-hoc `serve-socks` on another port is invisible; a `serve-endpoint` started after the check fails at its first CONNECT, because the lease is revoked.
- **Helper restarted** (e.g. a WSL distribution restart): the hold needs `recover-egress`, a separate CLI approval. The desktop does not fall back to it; the release fails.
- **Stale record.** A binding left for a lab the same helper no longer has refuses the next connect with `LAB_EXISTS`; `unbind-profile` or the app's Unbind clears it.

### Proxy endpoint manager

The desktop app serves stored endpoints itself, through the code `serve-endpoint` runs (`internal/labops`: `ListenProxy` and the endpoint checks; the CLI wraps them). The lease busy wait (45 s, 250 ms apart) is a `Session` setting.

- **Start** (`start_endpoint`):
  1. `check_endpoint` (read): stored (`ENDPOINT_NOT_FOUND`), not starting or served (`ENDPOINT_ACTIVE`); admission also needs the profile's binding (`PROFILE_NOT_BOUND`).
  2. The checks of `serve-endpoint` without `-recover`: the reservation authority and controller key; the profile's current hold, agreeing with the binding and trusted runtime; the helper that prepared it; its prepared lease (a `LAB_BUSY` re-read for up to 45 s); the endpoint route now. Each helper read has its own 30 s.
  3. `listen` (read): bind the port on 127.0.0.1 with the endpoint's derived credentials; a bound port fails here.
  4. `listening`: pinned to that hold and generation; every CONNECT is minted, guarded and resolved as in `serve-endpoint`. Without a recovery policy a later route change refuses its CONNECTs until a new start; with one, the recovery supervisor replaces the route (see "Proxy integration, Batch 3").
- **Stop** (`stop_endpoint`): `stop_listener` (mutating) closes the port and ends its clients within 10 s, else `uncertain` with `STATE_UNCERTAIN`. A starting endpoint is `ENDPOINT_ACTIVE`.
- **Registry** (`internal/desktop/endpoints.go`): listeners live in `endpointRegistry` with its own lock, so no CONNECT or status read waits for the operation gate. A listener that ends on its own leaves a fault until the next start. Client errors are logged as their code only.
- **Routes** (desktop only):
  - `GET /api/v1/endpoint-status`: `{observed_at, items, error_code}`; per stored endpoint: ID, name, profile, protocol, listen host, port, state, `listener_id`, error code, and the hold, start time and `metrics` while served.
    - `observed_at` is the routes snapshot's.
    - Never credentials.
    - An unreadable store gives `200` with `STATE_UNAVAILABLE` and only the starting or served endpoints, so they can still be seen and stopped.
  - `GET /api/v1/endpoints/{id}/credentials`: reads the endpoint's username and password with `control.LoadEndpointCredentials`, using either its generation nonce or an encrypted custom credential record, and sets `Cache-Control: no-store`. The private desktop create request accepts `authentication.mode` of `random`, `custom`, or `none`. Mode `none` omits the credential record and serves only loopback clients. Custom credentials are encrypted with an endpoint-specific key from the controller signer. Rotation replaces the previous credentials with generated credentials.
    - `404 ENDPOINT_NOT_FOUND`; `503 KEYS_UNAVAILABLE` if the key cannot be opened or used, or does not answer within 5 s (a request past the supervisor's 15 s would restart the controller and drop every listener).
  - `DELETE /api/v1/endpoints/{id}`: `409 ENDPOINT_ACTIVE` while starting or served; `409 CONFLICT` while another process serves it (its serving lock; kept, decided 2026-12-05), which the app names as another process serving it (`ENDPOINT_SERVED_ELSEWHERE`, a client-side code). Check and delete run under the registry lock, so no start claims it in between; a start that read it before fails when it re-reads it.
- **States:** `stopped`; `starting`; `listening` (served; routes unread, unknown or with an error code); `ready` (served; route ready on its hold); `degraded` (served; route not ready on its hold); `faulted` (`ENDPOINT_FAILED`: the listener ended on its own); `recovering`, `stopping` (Batch 3).
  - An endpoint deleted from outside the app after a start claimed it stays listed as it was claimed, `starting` or `degraded` with `ENDPOINT_NOT_FOUND`, until stopped: its CONNECTs are refused and its port stays bound.
- **Disconnect and unbind** refuse with `ENDPOINT_ACTIVE` while the app starts or serves an endpoint of the profile (at admission and under the recovery lock).
- **Page** (`/endpoints`): profile, listen address, protocol, state, start time.
  - Start only while the profile's route reads ready; Delete only while stopped with no operation on it pending; New endpoint takes a name, profile, protocol and port 1024 to 65535.
  - A served endpoint reads `ready` or `degraded` only while the routes are read (the 90 s rule), else `listening`; one with its own error code keeps its state.
  - Credentials are read only when their dialog opens, masked until shown, dropped on close.
  - A row notes the last failed, uncertain or interrupted operation. The startup reads (see "State") include the endpoint view.
  - A profile with a served endpoint offers no Disconnect or Unbind and names the endpoint to stop.
- **Limits.** A listener lives in the controller. The app's exit, or a request the supervisor gives up on (15 s, a broken frame), kills the controller and every listener; the next controller reports them `faulted` with `LISTENER_LOST`, and nothing restarts on its own.

### WireGuard import

A profile's WireGuard config is replaced from the Routing profiles page, without `vault-stage` in the runtime: a native file picker in the Rust shell and a signed helper operation.

- **Data path.**
  - The Rust shell takes the config from the picked file or the clipboard (`prepare_wireguard_config`), keeps it in a pending slot per stage role, and returns only an allowlisted preview; `stage_wireguard_config` sends `POST /operations` (`import_wireguard`, config base64-encoded); `discard_wireguard_config` drops it.
  - The controller keeps it in memory for that operation only; `helperctl stage-config` passes it on stdin to the helper, which stores it encrypted in its vault.
  - "No credentials or VPN private keys in control-plane state" holds:
    - the webview never sees the config, only the preview;
    - the operation record, history file, logs, errors and `helperctl`'s argv never carry it;
    - cleared after use: the read buffer and pending slot in Rust (`Zeroizing`), the controller's IPC line (its buffer is allocated at full size, so it never regrows and leaves copies), the request body, the decoded config, the `helperctl` payload and the helper's decoded request;
    - not cleared, left in memory until reused (`docs/NEXT_MILESTONES.md`): copies made by Go's JSON decoders, `io.ReadAll`, `os/exec` and the helper's frame reader; for a line over about 16 KiB, what `bufio.Scanner` read before moving the line to the front of its buffer;
    - a pending config stays in Rust for a retry until it is staged, discarded, replaced, the app quits or the webview starts loading a page (a reload clears it, and a picker or clipboard read begun before the reload keeps nothing).
- **Rust** (`src-tauri/src/wireguard_import.rs`, `tauri-plugin-dialog`): checks the window and both IDs, then, off the main thread, picks one `.conf`.
  - It opens the file once, non-blocking, and checks that handle: anything but a regular file is refused (`CONFIG_UNREADABLE`, so a FIFO cannot hang it), an empty file (`CONFIG_EMPTY`) and one over 16 KiB (`CONFIG_TOO_LARGE`).
  - The preview refuses what the helper's parser refuses (`CONFIG_INVALID`): a byte-order mark, a section other than one `[Interface]` then one `[Peer]`, an unknown, misplaced or repeated option (only `Address` and `DNS` repeat), an entry without a key or value, and non-UTF-8 text outside a comment. Values are left to the helper.
  - The request goes through the supervisor under its 15 s.
  - The webview gets no dialog or file permission.
- **Size limits.** The helper takes at most 16 KiB (`MaxStagedConfigBytes`, `control.MaxWireGuardConfigBytes`); base64 makes 21.8 KiB; the operation handler reads at most 24 KiB; the IPC frame stays under 32 KiB. Tests send the largest import through the real sidecar.
- **Operation** (`ImportConfig`) holds the profile's `recover-<id>.lock` for the whole operation, like a connect.
  - **Admission:** the profile exists, the runtime is trusted, a bound profile names its own runtime (`OWNERSHIP_MISMATCH`), none of its endpoints is served (`ENDPOINT_ACTIVE`).
  - **`validate`:**
    - the profile still exists (`PROFILE_NOT_FOUND`);
    - the runtime reached is the trusted one with the pinned helper key (`RUNTIME_UNTRUSTED`);
    - its helper speaks interface 2 (`control.LabStageConfigInterface`, else `HELPER_INCOMPATIBLE`; the app's own level stays 1, so connects work on older helpers);
    - no hold for the profile (`EGRESS_RESERVATION_HELD`).
  - **`stage_config`** (mutating, `labops.StageConfig`): under the binding lock, check the helper key, refuse a binding to another runtime and a lab of the current helper (`LAB_EXISTS`), sign `StageWireGuardConfigV1` over the config's SHA-256 and send it.
    - `CONFIG_INVALID` and other definite refusals are `failed`; `RUNTIME_UNAVAILABLE` and `INTERNAL` are `uncertain`, since the stage may have been saved.
  - It records the new stage ID and binds nothing: the stage lives in that runtime's vault; a connect on another runtime uses that runtime's stage.
- **Helper** (see "Managed WireGuard vault" in `docs/PRIVILEGED-HELPER.md`): checks the digest, the profile's guard and that it owns no lab, and only then consumes the capability; a refused config is `CONFIG_INVALID` with a fixed message.
  - An older helper or `helperctl` reads as `OPERATION_DISABLED`; the runtime must be reinstalled with an interface-2 build.
- **Screen.** A disconnected profile offers **Import config** next to Connect, on the runtime Connect would use; disabled while an endpoint of the profile is served. A dialog explains before the picker opens; mutations stay locked meanwhile. The result shows as the profile's last operation.

### Proxy integration, Batch 3

Profile delete, credential rotation, per-profile recovery, restart reporting, profile-wide start and stop, the connection check and metrics. Acceptance on a real runtime is tracked in `docs/NEXT_MILESTONES.md`.

- **Profile delete** (`delete_profile`).
  - The IPC has no `DELETE /profiles/{id}`. The HTTP API's `DELETE` runs the same checks through `labops.ProfileDeleter`; without it, `409 PROFILE_DELETE_UNAVAILABLE`.
  - Admission order: a readable state file (`503 STATE_STORE_UNAVAILABLE`, as for an endpoint delete; the file is left untouched), exists (`PROFILE_NOT_FOUND`), no endpoint (`PROFILE_HAS_ENDPOINTS`), none starting or served (`ENDPOINT_ACTIVE`), no binding (`PROFILE_BOUND`).
  - Run: `check_profile`; then, holding the recovery lock (`PROFILE_SUPERVISED` while the CLI's `serve-endpoint -recover` has it) and the binding lock, re-read the binding and the journal's holds (`EGRESS_RESERVATION_HELD`) and run `delete_profile` (mutating, last): the store's delete and the policy's removal.
  - No binding means no lab: `create-lab` binds before it creates, and `newLab` reads the profile under the binding lock, so a delete either comes first or finds the binding.
  - A never-provisioned authority (neither file exists) holds nothing, so the journal is not read.
  - The profile's WireGuard stages stay in the helper's vault; no helper IPC operation deletes one. An operator removes them offline with the helper stopped: `vault-inventory`, then a checked `vault-revoke PROFILE_ID ROLE=STAGE_ID ...` (J4.C.02).
  - Deleting a profile, revoking its stages and releasing its address are separate actions; see "Data deletion contract" below.
- **Credentials.**
  - `rotate_credentials` only while the endpoint is stopped; admission and the run both refuse a served one (`ENDPOINT_ACTIVE`). The key is read before the mutating step, so a missing key is a definite `KEYS_UNAVAILABLE`; the nonce is written only after the derivation, so a failed signature writes nothing.
  - **Serving lock.**
    - A listener holds `endpoint-serving/<id>.lock` in the data directory while it serves; the app, the CLI's `serve-endpoint` and every rotation (app or `rotate-endpoint-credentials`) take it.
    - While any process serves an endpoint, its credentials cannot change (`ErrEndpointServed`), a second listener is refused, and the store does not delete it.
- **Recovery policy.**
  - One per profile in `profile-recovery.json`: `{version: 1, profiles: {id: {enabled, same_ip, max_attempts}}}`. `state.json` stays as older controllers and the CLI read it.
  - Default off, same IP, 3 attempts; the user turns it on. Attempts 1 to 20 over the supervisor's life. The window field (`json:"-"`) is never stored and stays 0.
  - `GET /api/v1/recovery-policies` lists all. `PUT /api/v1/profiles/{id}/recovery` takes exactly the three fields: `404` for an unknown profile, `409 ENDPOINT_ACTIVE` while an endpoint of the profile is served (a supervisor keeps its starting policy).
  - An unreadable file is `503 RECOVERY_POLICY_UNAVAILABLE` and refuses every start. Policies of deleted profiles are dropped.
- **Recovery supervisor** (`internal/labops/recovery.go`, shared with the CLI's `serve-endpoint -recover`; `internal/desktop/recovery.go`).
  - One per profile, started with its first endpoint when the policy is enabled; it holds `recover-<id>.lock` in the reservation root (the CLI's lock). With the policy off there is none, and an endpoint stays pinned to its hold.
  - **Routes.**
    - A profile's listeners share one `profileRoutes`: an `atomic.Pointer` to an immutable set, with `Suspend`, `Route(endpointID)` and `Publish` (copies the map).
    - A client keeps the route it connected on; while suspended, new clients are refused.
    - Each route counts its clients; a suspend closes every route under the registry lock, so a client that read a route just before the suspend and joins after it is refused, and the drain sees every client.
  - **Order:**
    1. The helper confirms a faulted lab (the route is read every 5 s).
    2. Suspend the set; close its routes to new clients.
    3. Check the budget (`RECOVERY_EXHAUSTED`).
    4. Drain: end every client of the faulted routes (the helper already closed their streams), waiting up to 10 s; a client still counted after that stops the recovery before the release (both topologies).
    5. Release the old hold; its generation retires.
    6. Attempts: each takes the binding lock, checks every served endpoint is still stored and unchanged, creates the lab, connects, probes (same IP if required), reserves and confirms the lease. Every served endpoint is then verified on the new hold.
    7. Publish only once all are verified. If one fails, nothing is published, the recovery stops and every listener of the profile ends with the code.
  - **Stops.** An unconfirmed release or unknown ownership stops the recovery (`RECOVERY_STOPPED`, or the release's code); a hold is never deleted by force. A route that can no longer be read ends the profile's listeners with `ROUTE_LOST`.
  - **Locking.** The release and each attempt hold the operation gate; the backoff (30 s, doubling to 5 min) and the drain do not. A user's operation is still admitted and waits on the gate. Connect is refused while the profile is served.
  - **Record.**
    - A tracked `recover_profile` operation with steps `release`, `attempt`, `publish_routes`; each attempt records its number before it runs (a `recover_profile.running` event); a restart reads it as interrupted.
    - The release and each attempt run only once their step is written; an unwritable step ends the recovery before that step and ends the profile's endpoints with its code: `failed` with `OPERATION_STORE_UNAVAILABLE` before any change, else `uncertain` with `STATE_UNCERTAIN`.
    - A lost write of `publish_routes` or the outcome is only logged.
  - **Stopping.**
    - Stopping the profile's last endpoint ends the supervisor; the stop waits for it (`STATE_UNCERTAIN` after 10 s).
    - A stop acts before its operation waits for the gate: the endpoints read `stopping`, refuse new clients and end their clients at once (`SignalStop`). The last listener to leave cancels the supervisor, so a phase holding the gate ends and frees it; the rest of the stop runs under the gate.
    - A cancelled phase cancels the helper call in flight.
      - A killed `helperctl` may have committed, so a stop during a phase can leave a lab, or a hold whose release or reservation is unknown, until the routes are re-read and the user runs Disconnect; the recovery reads `interrupted`.
      - Accepted: Disconnect cleans up both a lab left without a hold and a faulted hold and lab.
    - A stop that leaves other endpoints of the profile served does not cancel the recovery.
    - The registry keeps every running supervisor and the profile of an ended listener, so a stop also waits for a supervisor whose profile already left.
    - A recovery that ends the profile releases `recover-<id>.lock` while still holding the gate.
    - A listener reads `stopping` from when its `Serve` returns until it has left its profile and the restart record.
  - **New codes:** `PROFILE_RECOVERING`, `RECOVERY_EXHAUSTED`, `RECOVERY_STOPPED`, `ROUTE_LOST`.
- **After a restart.**
  - `served-endpoints.json` names the endpoints this controller serves: written before the port binds, removed when the listener ends.
  - The next controller reports what is left as `faulted` with `LISTENER_LOST`, clears the record and never restarts a listener.
  - An unreadable record is cleared at startup (logged); an unwritable one refuses the start (`OPERATION_STORE_UNAVAILABLE`).
- **Profile-wide start and stop.**
  - `start_profile_endpoints` starts the stopped endpoints in ID order, stopping at the first failure; those started stay served. Admission needs a binding and a stopped endpoint.
  - `stop_profile_endpoints` stops all served endpoints at once and waits up to 10 s in all, so a slow listener never keeps the others serving. A late one is `STATE_UNCERTAIN` naming it, which wins over `ENDPOINT_ACTIVE`. A profile ended by its recovery stops its listeners the same way.
  - A rotation changes credentials on disk but stays in memory like other endpoint operations, so a crash during one is not reported after a restart (open item).
- **Connection check** (`check_connection`).
  - `check_url`: HTTPS, at most 2048 bytes, no user info or fragment. The app uses `https://api4.ipify.org/` (`apiConfig.connectionCheckUrl`). ident.me and the probe addresses are refused by the proxy.
  - TLS uses the embedded Mozilla public CA bundle. This keeps certificate verification offline and requires a chain to those public roots, including when an operator enters a custom check URL.
  - The controller sends a `GET` through the endpoint's own listener with its credentials. The transport dials only the endpoint's `listen_host:port` (always `127.0.0.1`), verifies the certificate against the system roots, and gives up after 30 s.
  - The answer must be at most 64 bytes, one IPv4 address, equal to the hold's. Otherwise `EGRESS_MISMATCH` (other address) or `CONNECTION_CHECK_FAILED`; a stopped endpoint is `ENDPOINT_NOT_SERVED`, a recovering one `PROFILE_RECOVERING`. On success the in-memory operation records `egress_ip`.
- **Metrics.** Per listener: active and accepted connections, failures (full queue, slot timeout, client error), and bytes sent and received on every stream it opened, DNS included. Shown in `endpoint-status` while served; reset with each start.
- **Listen address.** `endpoint-status` carries `listen_host` for every endpoint, so the UI never assumes one.
- **No system-wide proxy.** The app never changes system proxy settings. The credentials dialog shows the protocol and a proxy URL, masked until shown; for SOCKS5 it is `socks5h://`, so clients resolve names through the proxy.
- **Constants.**
  - Go: protocols, listen host, statuses, port and name bounds in `internal/control/store.go`; observed runtime statuses in `internal/desktop/runtime.go`; API error codes in one block in `internal/control/api.go`. A timing is a named field set once in its constructor (`stopWait`, `drainWait`) or a named constant (`gatePoll`, `drainPoll`).
  - App: every value the controller sends or accepts is a named object with its derived list and type, in `src/lib/types`, `api/errors.ts` (`controllerErrorCodes`) and `api/transport/types.ts`. Timings live in `api/config.ts`; a component's own UI timing or size is a named constant in it.
  - Rust: `controller.rs` names the sidecar, `-desktop`, the IPC version and `MAIN_WINDOW`; `wireguard_import.rs` names the operation and the ID formats it accepts.
- **Screens.**
  - Profiles: Delete, with a confirmation, only once bindings and endpoints are read and the profile is unbound, has no endpoint and shows no lab or hold (an unread route is left to the controller's checks); served endpoint count; Start and Stop endpoints; a Recovery dialog, locked while an endpoint is served.
  - A banner shows a recovery from when the endpoints read `recovering`. A recovery takes no active slot: only the profile's starts are disabled while it runs, and when it ends every mutation waits for routes read after it.
  - Endpoints: a Traffic column; Check connection, only on a `ready` endpoint (the exit IP shows until the endpoint restarts or its profile recovers); Rotate in the credentials dialog, only while stopped, with a confirmation.

#### Data deletion contract (J4.C.01)

Deleting a profile, revoking its staged configs and releasing its address are three separate actions. None of them performs another, and there is no distributed delete transaction.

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

Neither deleting a profile nor revoking its stages is a secure erase: copies of the vault in backups or filesystem snapshots may remain. The vault commands are in `docs/PRIVILEGED-HELPER.md`, "Managed WireGuard vault".

#### Stop, disconnect and release (J4.C.03)

Each operation acts only on its own column; none performs another's step.

| Operation | Listener | Tunnel | Reservation | Binding |
|---|---|---|---|---|
| Stop Endpoint | stopped | kept | kept | kept |
| Stop Profile Endpoints | every one of the profile's stopped | kept | kept | kept |
| Release Egress | not stopped by it | generation retired | released with the retirement proof | kept |
| Desktop Disconnect | must already be stopped | deleted after the retirement | released, confirmed | kept |
| Unbind | must already be stopped | no lab may remain | never released implicitly | removed |
| Delete Profile | no endpoint may remain | no binding may remain | no hold may remain | gone |

- A reservation takes the profile's binding lock before it reads anything and keeps it through the journal commit (lock order: recovery supervisor, binding, journal). Recovery, which already holds the binding lock, uses the same commit without taking it again.
- `DeleteLabWithoutHold` reads the journal and deletes the lab under that binding lock, refusing with `EGRESS_RESERVATION_HELD` while the profile holds an address. Desktop Disconnect and recovery's leftover cleanup use it, so a cleanup never deletes the lab a reservation is being committed on, and a reservation never commits on a lab a cleanup is deleting.
- The lab CLI's `delete-lab` stays an administrator's raw delete. It never releases a hold.

#### Endpoint races (J4.C.04)

Each endpoint has its own serving lock (`endpoint-serving/<endpoint_id>.lock`), an OS file lock, so it holds across processes and is released when its holder dies. There is no global endpoint lock: serving one endpoint never delays a change to another.

| Race | Outcome |
|---|---|
| Start and Delete | exactly one wins; a start that waited finds the endpoint gone |
| Start and Rotate | the listener holds the credentials in force |
| Delete and Rotate | no record is created for a deleted endpoint |
| Delete and Update Port | the deleted endpoint is not restored |
| Stop past its wait and Delete | the listener keeps the serving lock until it ends; the delete is refused until then |
| Controller crash and Delete | the delete succeeds once the OS released the dead process's lock |

#### Credential rotation (J4.C.05)

- Rotation is refused while any process serves the endpoint (`ENDPOINT_ACTIVE`), and for an endpoint without authentication (`ENDPOINT_AUTHENTICATION_DISABLED`). It always makes new generated credentials, replacing custom ones.
- A failed signature, or a write that fails before the new record replaces the old one, keeps the old credentials.
- A record that replaced the old one but whose folder sync failed is in force but not known to be durable: the rotation and a first read report `STATE_UNCERTAIN` ("read them again"), and nothing rotates again on its own.
- A restarted controller or a second process reads the rotated credentials; the old password is refused at the listener.

#### Credential cleanup after a delete (J4.C.06)

`removeEndpointCredentialsRecord` removes a deleted endpoint's record under the credentials lock and syncs the folder. `removeEndpointCredentials` calls it and only logs a failure (endpoint ID and the kind of failure, never a path or the record): the delete stands either way. There is no automatic collection of leftover records.

| Case | Handling |
|---|---|
| Deletion persisted | the record is removed and its folder synced |
| Deletion returned `ErrUnsynced` | the record is kept, since a crash could restore the endpoint |
| Crash before the cleanup | the record may remain; nothing restores the endpoint from it, and no read, rotation or start uses it |
| Damaged record | refused (`ErrEndpointCredentialsDamaged`); no read or start replaces it |
| Credentials lock busy | the record is left behind and logged; the endpoint stays deleted |
| Key storage unavailable | refused (`KEYS_UNAVAILABLE`); no credential is derived |
| Controller key missing | a new key is made only while no stored endpoint has a credential record; otherwise refused (`KEYS_UNAVAILABLE`), since a new key would change those credentials silently |

An endpoint ID is never reused, so a leftover record serves no endpoint.

### Observability and diagnostics, Batch 4

Overview, topology, traffic, exit address, log and diagnostics screens. No new route calls a helper: each answers from controller memory and the endpoint store. No HTTP or WebSocket server, no database. Acceptance on a real runtime is tracked in `docs/NEXT_MILESTONES.md`.

- **Routes** (`GET`, private IPC, allowlisted with their exact query):
  - `/api/v1/metrics`: each served listener's last sample and rate, and the totals.
  - `/api/v1/metrics/history?range=live|hour|day` (default `live`): at most 32 series (live first, then most recently ended), `omitted` counting the rest. A sample does not repeat the listener ID.
  - `/api/v1/events?after=<id>` (default `0`): later events, oldest first.
  - `/api/v1/dashboard`, `/api/v1/topology`, `/api/v1/ip-status`, `/api/v1/diagnostics`.
  - A bad `range` or `after` is `400 INVALID_REQUEST`.
- **Samples.**
  - Each start gets a `listener_id` (`lst_` plus 16 hex digits), so a restarted endpoint starts a new series and never reads as a drop or spike.
  - The collector (`internal/desktop/telemetry`) reads the registry's counters under its lock, no helper call, stamping each round with its own `sampled_at`; the next round starts a second after one ends. The routes' `observed_at` is never a traffic time.
  - A listener keeps its starting runtime, and its end names its last route's hold.
  - A rate needs two samples of one listener, time between them, and no counter going down (`telemetry.Between`, as the app's `calculateRate`).
  - Kept per listener: 180 samples a second apart (3 min) and one a minute for 24 h. Ended listeners' series stay 24 h, at most 24. Totals add each ended listener's last sample, so bytes after it are not counted.
  - Ranges: `live` 3 min every 2 s, `hour` 1 h every minute, `day` 24 h every 15 min, picked by wall-clock slot so all series share rounds. Each series keeps its first and last samples in the range.
  - Download is bytes read from the tunnel, upload bytes a client sent: proxy traffic including DNS streams, never WireGuard overhead or the network card's.
- **Events.**
  - `{id, timestamp, level, code, profile_id, runtime_id, endpoint_id, operation_id, reservation_id, error_code}`; levels `info`, `warning`, `error`.
  - Codes: `controller.started`; `operation.<kind>.<status>`; `runtime.<status>` and `route.<state>` on a change since the last read that could read the state file; `reservation.added|removed` between two snapshots that both read the journal; `endpoint.started|stopped|failed|lost`, and `endpoint.deleted` once a delete through the desktop controller succeeds (not one made outside the app); `recovery.route_faulted|route_replaced|route_lost|stopped|exhausted`.
  - Resources by ID only: never a key, password, WireGuard config, capability, URL or anything a client sent.
  - A ring of 1000 in memory, which stays under 1 MiB at its largest. IDs are a sequence within one controller (`boot_id`); `truncated` says events after `after` were dropped. Its lock is a leaf, taken under the registry's and the manager's.
- **Exit addresses** (`/ip-status`): each hold with route state, lease, monitor, endpoints and last check. The history (500 entries, in memory) records holds appearing and going and each check's outcome; a mismatching address is not kept. The first snapshot that reads the journal adds the holds it finds; a release is timed when first seen.
- **Topology:** endpoint -> profile -> runtime -> tunnel -> exit address. Profiles may share a runtime node, never an exit address node. A profile bound to an unlisted runtime gets its own runtime node (untrusted, or unknown until read). No node stands for an application: nothing says which one uses an endpoint.
  - A node's optional `error_code` is that of the read its state comes from: the route's for profile, tunnel and exit address nodes, the endpoint's own for an endpoint node; none for a runtime node.
- **Overview** (`/dashboard`): counts of runtimes, profiles, tunnels, endpoints and exit addresses, healthy or needing attention; traffic totals; incidents; the last 7 events.
- **Diagnostics:** controller and Go versions, OS, PID, start time; runtimes; route states and codes; operation record and gate state; registry counts; collector and event log state.
- **Screens** (Overview, Network Topology, Traffic Monitor, IP Intelligence, Activity & Logs, diagnostics panel):
  - A screen claims nothing it did not read. "No items" only after a successful empty read; after a failed read it shows when it last read, `—` where it never read, and never labels old counters as current.
  - With routes old or unread, nothing derived from them shows, a route node's `error_code` included. An endpoint node with its own `error_code` keeps its state. The details panel shows a node's error.
  - Bytes in a range: the deltas between consecutive samples of each listener, plus the first sample of a listener started inside the range. A deleted endpoint is named so only when the endpoint list was read.
  - Charts do not join samples further apart than 2.5 times the larger of the slot and the 5 s slow poll. Overview and Traffic share one live read, so switching does not re-read the seed (`/metrics/history?range=live`, about 350 KB).
  - Activity: expansion is keyed by the controller's boot ID, so a restart collapses it.
- **Reply size.** History and events stay below the IPC's 1 MiB (`IPC_REPLY_TOO_LARGE`); tests build the largest of each.
- **Limits.** All of this is lost when the controller restarts. Persistent logs, when added, need retention and rotation.

### Shared egress reservation authority (Step 31B)

The unique-IP invariant needs one authority across runtimes: two runtimes, each with its own helper, can see the same exit address and both produce a local candidate (`docs/PRIVILEGED-HELPER.md`, "Egress candidates"). Its core is an in-process registry in `internal/control`, behind the durable journal below. The HTTP API does not reach it.

- A reservation owner is one managed tunnel's lifetime: profile, runtime, helper epoch, namespace, tunnel generation.
- A candidate is admitted only when the helper's receipt agrees with the trusted runtime and its pinned key, the strict profile and its configured lab, the original V2 probe (generation, nonce, observation time, unanimously verified address), and both capabilities this controller issued, with signatures checked against the pinned public key.
- The admission deadline never extends the helper's evidence: the earlier of 60 s after the probe was sent and the helper's deadline minus 5 s.
- Four indexes (owner, public IPv4, profile, reservation ID) change together. Validation, collision checks and publication run under one mutex, so one registry never holds an address twice, and an existing hold is never overwritten or evicted.
- Several holds may share a runtime and helper epoch, but two holds of one runtime never share a namespace, and two of one helper epoch never share a tunnel generation. Replay applies the same check; a journal with such a pair is corrupt.
- Expiry ends eligibility for activation, not the hold. An address is released only once a confirmed retirement of its owner's generation is committed to the journal.

### Durable reservation authority (Step 31C)

Exclusive IPv4 ownership lives in an append-only journal, `egress-reservations.journal` (`internal/control/reservation_journal.go`), reached in production only through the provisioned authority.
Every participating controller must use the same journal on a trusted local filesystem (NTFS, APFS, ext4): not OneDrive, a network share, or a filesystem with unverified locking and flush semantics.

- **Locking.**
  - An OS lock on the journal serializes processes (`LockFileEx` on Windows, `flock` on Linux and macOS).
  - Writes take it exclusive.
  - Reads (opening the authority, listing, a lookup, a preflight) take it shared, so readers never block each other but never overlap a write.
  - A held lock fails at once as busy, with no retry.
  - Other platforms have no authority and no mutex-only fallback.
- `flock` is advisory: it binds controllers that follow the protocol, not an administrator or a process that edits or replaces the file. Renaming the journal during a transaction can split the authority on Linux and macOS; Windows refuses the rename while it is open.
- **Transactions.** One transaction holds the lock while it loads and validates the whole journal, rebuilds the four indexes, admits the candidate, checks collisions, appends one record and flushes it. No registry is cached between writes.
- **Inspection** (a list, or the lookup every proxied CONNECT makes) takes the same lock, flushes and reads the whole journal each time, and reuses the holds parsed from bytes with the same SHA-256, per journal and authority (a full parse takes 3 ms at 16 holds, 360 ms at 4096).
- **Format.**
  - A record is a length prefix, canonical JSON (at most 8 KiB, exactly the writer's bytes) and a SHA-256 digest chained to the previous record, starting from the header's digest.
  - A damaged or partial frame, a non-canonical payload, an invalid record or duplicate ownership invalidates the whole journal: allocation and inspection fail, and no partial list is returned.
- **No self-repair.** Normal operation never creates a missing journal, truncates or repairs a damaged one, or drops a hold; an empty file is corrupt. Provisioning is a separate, explicit step (`init-reservations`), because a missing journal is no proof that nothing was ever reserved.
- **Durability.**
  - A reservation is returned only after its record and, on Linux and macOS, the journal's directory entry are flushed.
  - If eligibility ends during the flush, the hold stays and no grant is returned.
  - A failure after the write began is uncertain: inspect durable state, do not retry with a new capability.
  - Every transaction, inspection included, flushes the journal before reading, so a complete record from a writer that died before its flush is made durable, not reported from cache.
- **Holds outlive the process**: an exit releases the lock, not the ownership. A record read back is a recovered hold; its timestamps lost the monotonic reading, so it keeps its address but is never eligible for activation. Expiry does not release an address either.
- **Limits.** The checksum chain detects corruption, not deliberate rewriting or a rollback to an earlier complete prefix. No coordination across data directories or hosts. Windows has no directory flush. Locking and recovery are tested with real child processes on Windows and Linux; macOS runs the same tests in CI.

### Journal recovery contract (J4.D)

- The chain proves a journal whole, not latest. A backup, a filesystem snapshot or an administrator can put back an earlier prefix of whole frames, and it replays cleanly (`TestJournalRejectsEveryTornFrame`). That can drop active holds or bring retired history back.
- So nothing restores, repairs, truncates or re-initializes a journal: not the controller, an installer rollback or a maintenance resume. A journal that does not verify stops reservation admission for every profile until a person recovers it.
- A backup is input to a checked manual recovery, never a retirement proof.
- A failed write is uncertain, never evidence that nothing was committed: inspect the journal.
- The marker, the journal and a maintenance fence each mark a provisioned authority; any one left refuses a first-run initialization. A directory lost whole still looks like a first run.
- A fence is flushed, name included, before resume, status, a reservation or finish acts on it; if that fails they refuse. A sealed guest receipt is flushed the same way before the guest reports it or unpins its ticket. Windows has no directory flush.
- Rollback resistance against snapshots or an administrator needs an external monotonic checkpoint. None is built.

### Signed reservation orchestration (Step 31D.1)

`ReserveVerifiedEgress` (`internal/control/egress_reservation_flow.go`), a method of the provisioned authority, runs one reservation attempt through the trusted runtime transport.
Its context comes from trusted controller state and the runtime in use, never from a request body.
The transport must belong to the trusted runtime's provider target (the CLI's `currentRuntime` ensures it); the workflow cannot check this, because the receipt carries no helper signature.

1. **Preflight:** the journal exists and is healthy, the profile holds no reservation, the registry has room. This only rejects early, before any runtime call or signature; the lock is released, and the durable transaction decides uniqueness.
2. Discover the current tunnel generation, sign one `PermitMultiProbeV2` and validate the observation.
3. Sign one `ReserveEgressCandidateV1` for exactly that attempt; the signer needs the original probe capability and the validated observation, not just a generation. Each capability is re-checked right before submission, since the key store (DPAPI, Keychain) can be slow; a candidate request no longer fresh for the evidence is not submitted.
4. Check the receipt against both capabilities and the original verified IPv4. The admission uses this operation's own observations only; the authority reloads its journal under the exclusive lock for the final admission and uniqueness checks.
5. Still under that lock, take `runtimes.lock` in the controller's data folder (`ReservationContext.RuntimeStateDir`, absolute, never from a request) and read `runtimes.json` again.
   - The commit needs the same trusted runtime: provider, target, ID, key fingerprint and trust time.
   - It also needs the profile's binding with the same runtime, namespace, helper epoch and update time.
   - Any change refuses the commit: `ErrReservationRuntimeChanged` (`RUNTIME_UNTRUSTED`) or `ErrReservationBindingChanged` (`OWNERSHIP_MISMATCH`). Nothing is appended and no lease is prepared.
   - The consumed candidate is not retried.
   - The lock is held until the append returns, and waited for at most 2 s (`LAB_BUSY`). Its writers only do file I/O.
   - A served CONNECT's hold lookup does not wait for the journal lock: one that meets a commit fails, as it did before.
   - Every admission path (single-hop, Double-hop, monitored preparation, route rebuild) commits here.

- No journal lock or `runtimes.lock` is held during network operations. A failed phase stops every later one.
- Lock order: the journal lock, then `runtimes.lock`. An untrust takes the journal's shared lock and refuses a runtime that owns a hold, then changes `runtimes.json` under its lock. Whichever comes first wins: a committed hold refuses the untrust, and an untrust first refuses the commit. Because the journal lock never waits, the one that meets the other's lock gets `RESERVATION_BUSY` instead.
- A failed global reservation does not restore consumed helper evidence; a lost candidate response is uncertain. Nothing is retried, falls back, activates or releases.
- A cancellation before the journal append leaves nothing durable; after the commit, cancellation or expiry keeps the hold and returns no grant.
- A collision does not disconnect the tunnel: cleanup needs the right owner and generation.
- A durable reservation is an exclusive address hold, not an active lease.

### Reservation authority provisioning (Step 31D.2)

The authority lives in a fixed per-user directory, `os.UserConfigDir()` + `EgressLab` (`%APPDATA%\EgressLab` on Windows, `~/Library/Application Support/EgressLab` on macOS, `$XDG_CONFIG_HOME/EgressLab` or `~/.config/EgressLab` on Linux), independent of `EGRESSLAB_DATA_DIR`, the runtime and the profile. There is no flag for it.

- Another data directory never selects another authority, and one whose signing key differs from the authority's is refused. Changing `APPDATA`, `HOME` or `XDG_CONFIG_HOME` does select another root; that is unsupported.
- **Provisioning** is explicit and once (`-approve init-reservations`).
  - The immutable marker `reservation-authority.json` holds the authority's random ID, its canonical directory (symlinks resolved; later compared by directory identity, not spelling) and the controller key fingerprint.
  - It is written to a private temporary file, flushed and hard-linked into place exclusively; the journal is then published the same way, so neither name ever shows an empty or partial file that a concurrent reader could lock and strand.
  - The V2 journal header binds the journal to the marker with the SHA-256 of its canonical form.
- An existing marker, journal or maintenance fence, even a broken symlink or an interrupted initialization's leftover, prevents another initialization.
  - A missing, mismatched, non-canonical or corrupted marker or journal blocks allocation and listing; a corrupt fence blocks allocation and maintenance. Nothing recreates, repairs or migrates them, and V1 journals are not migrated.
  - A marker left by an interrupted initialization blocks the authority until a trusted recovery exists.
- Every operation re-reads the marker and keeps it locked with the journal throughout, compares it with the identity it opened, and requires the journal header, the controller key and every stored hold's key to agree. No key rotation, no migration.
- `init-reservations` and `list-reservations` are local and never reach a runtime.
  - `-approve reserve-egress PROFILE_ID NAMESPACE` opens the authority first, then checks the trusted runtime, the profile's binding and the helper's configured lab, and runs one signed verification, candidate consumption and durable commit, then the signed lease preparation (Step 31D.3b).
  - It takes no address, path or override argument.
- Errors map to stable codes (`RESERVATION_AUTHORITY_UNAVAILABLE`, `RESERVATION_BUSY`, `EGRESS_IP_COLLISION`, `EGRESS_RESERVATION_HELD` and others); a collision leaves the journal unchanged. An uncertain or committed-expired outcome, or a receipt that could not be written after the commit, is `STATE_UNCERTAIN`.
- A reservation activates no lease, proxy endpoint or application networking and changes no profile, endpoint or binding; its output says `activation_allowed: false` and `network_ready: false`.
- **Boundary.** Cooperating controller processes of one OS user sharing the configuration root on a supported local filesystem. Deleting or rolling back all authority files is outside the guarantee. A hold stays until `release-egress` or `recover-egress` releases it. Key rotation and authority migration are not implemented.

### Prepared egress leases (Step 31D.3a)

A durable reservation is exclusive address ownership at the controller.
A prepared lease is a helper-owned authorization record binding it to one verified tunnel generation: `PrepareEgressLeaseV1` names the authority and reservation IDs, and the helper requires everything else (profile, runtime, namespace, generation, pin, address, evidence and candidate nonces) to equal its own candidate, which it consumes once.

- Neither authorizes application traffic; that also needs continuous monitoring, the kill-switch and data-plane enforcement (Steps 32 to 35).
- Single-use, with the original evidence deadline. It never refreshes itself, changes the address or moves to another generation.
- The helper cannot read the journal, so the controller signs a preparation only after its durable commit, in the same approved operation. A reservation read back from disk is not fresh evidence.
- The controller never releases ownership because a prepared lease expired or vanished from helper memory. Release relies on the helper's revocation, which retires the generation so stale signed operations cannot recreate authorization.

### Controller lease preparation (Step 31D.3b)

`ReservationAuthority.ReserveAndPrepareEgress` does verification, candidate consumption, the durable reservation and the signed preparation (`PrepareEgressLeaseV1`) in one approved operation. `reserve-egress` uses it and answers `"state": "prepared"` only after a matching receipt.

- The signing gate needs the fresh in-process hold this operation committed and its matching journal record. A reservation recovered from storage never authorizes a preparation; nothing signs one for a reservation ID from the CLI or an API.
- It is signed and sent only with at least 5 s of eligibility left beyond the clock-skew margin, so the helper's tunnel verification cannot run into the evidence deadline and fault the lab.
- The receipt must match the signed capability and the durable hold, including the original evidence timestamps and the key fingerprint, which the signed intent does not carry.
- Any failure after the commit (signing, expiry, refusal, lost response, mismatched receipt) keeps the address held and returns `EGRESS_PREPARATION_UNCONFIRMED`, which does not prove the helper made no lease. Nothing is retried, released or activated.
- A cooperating controller can release the hold between the journal check and the submission only through `release-egress`, which revokes the generation first, so a late preparation finds no candidate.

### Generation retirement (Step 31D.3c)

Durable address ownership must outlive the invalidation of local authorization and an uncertain cleanup.

- A reservation is released only through an authority transaction backed by a confirmed retirement of its exact managed tunnel generation: the helper's `RevokeEgressLeaseV1` receipt, checked against the authority, reservation, runtime, helper epoch and the signed revocation attempt. Never a receipt a user supplies.
- Expiry, a missing prepared lease and a controller exit are not release proofs.
- Retirement records live in one helper epoch and do not authorize a release after an unverified runtime recovery.

### Durable release journal (Step 31D.3d.1)

The journal records releases as well as holds, on the same frames and checksum chain. A release record is `{"type":"release", "receipt":..., "released_at":...}`: the helper's retirement receipt, no key or reusable authorization.

- A release needs trusted, generation-bound retirement evidence for the exact current hold (`docs/PRIVILEGED-HELPER.md`, "Durable release admission").
- The release transaction reloads and validates the whole journal under its exclusive lock, compares the hold, checks the evidence, applies the release to the private replayed state, and appends and flushes one release frame. The lock is never held while a helper cleans up. A failure after the write began is uncertain.
- Only a durable release frame removes ownership. Replay applies frames in order; a release naming no current hold, another authority, generation or helper epoch, or the same hold twice is corruption, as is an unknown record type. V1 journals cannot carry releases.
- Every reservation ID and owner ever held stays known, so stale authorization cannot resurrect a released generation: a retired owner cannot reserve again, and a late release of an old hold cannot touch a later owner of the same address. A new generation of the same profile can reserve.
- Capacity: at most 1024 active holds and 4096 reservations in a journal's history, with room for one release frame per historical hold (at most 8192 frames). A full history refuses new holds, already in the preflight, never a release.
- Existing V2 journals stay readable. A controller older than this step refuses a journal with a release record: do not downgrade after the first release.
- Not implemented: journal compaction, moving an authority between hosts (a Windows authority is not a macOS one), and recovery after lost helper retirement records.

### Controller release integration (Step 31D.3d.2)

`release-egress RESERVATION_ID` needs operator approval and only the ID.
The controller loads the exact current hold, requires its original trusted runtime, helper epoch and pinned key, signs one `RevokeEgressLeaseV1`, validates the retirement receipt, and commits the release (reloading the journal under the exclusive lock before appending and flushing).
No lock is held while the helper cleans up.

- Release needs neither fresh probe evidence nor a surviving binding or lab.
- An uncertain revocation keeps ownership; an uncertain persistence outcome requires inspecting the journal.
- No automatic retry, forced release or fallback to an unsigned disconnect. A hold whose helper crashed is released only by reboot-bound recovery; one whose helper restarted within the same kernel boot, or whose generation the backend contradicted, cannot be released by any command.

### Cross-process authority races (Step 31E.2)

Independent OS processes (`internal/control/reservation_authority_process_test.go`) race reservations of one address, a release against a reservation of the same address, and duplicate releases; a barrier makes them meet at the journal lock, not at a shared-memory mutex.

- The authority never grants overlapping ownership or releases a hold twice, and a stale release cannot remove a later owner.
- Lock contention is a valid fail-closed outcome: while another process holds the marker, the journal or both, a reservation, release or listing answers `ErrReservationBusy` at once; nothing waits or retries.
- A reservation process opened before another process commits a release is granted afterwards (it reloads the journal), and the stale release is then refused.

### Reboot-bound recovery foundation (Step 31E.3a)

A helper restart does not prove its managed kernel resources are gone. Persistent epoch witnesses record the kernel boot of each multi-probe helper lifetime, in a root-owned, checksummed ledger in the managed vault, committed before the helper serves any request.

- Missing witnesses, same-boot restarts and identity mismatches cannot authorize recovery.
- A witness authorizes nothing by itself; only the signed recovery below uses it.
- VM cloning, snapshot rollback and untrusted runtime administration are outside the guarantee.

### Reboot-bound reservation recovery (Step 31E.3)

An explicitly approved `recover-egress` may release an orphaned reservation only after the trusted runtime confirms a kernel reboot.
It needs persistent witnesses for the original and current helper epochs, the same runtime identity and controller key, and distinct kernel boot IDs.
The helper answers the signed `RecoverRetiredGenerationV1` with a receipt naming both boots; the durable release transaction validates and commits it, and replay checks it again.

- Same-boot restarts, missing witnesses, invalid identities and uncertain persistence fail closed.
- Normal revocation stays bound to the original helper epoch. Recovery is never an automatic fallback.
- A controller older than this step cannot read a journal holding a recovery release; upgrade every controller sharing the authority first.
- VM cloning, snapshot rollback and untrusted root administration are outside the guarantee.

### Continuous egress monitoring (Step 32)

The helper re-verifies the public IPv4 of a prepared generation about every 20 s, with the mandatory multi-source verification policy. A success renews monitoring health, not the original preparation evidence.

- Address drift, invalid observations, generation changes and verification failures fault the tunnel and invalidate its local authorization.
- Durable ownership stays held until a confirmed release or reboot-bound recovery.
- Monitoring runs independently of the controller CLI and stops with the helper. While a check runs, other lifecycle operations answer `LAB_BUSY`.
- Polling cannot guarantee instantaneous detection of a public address change.

### Kernel-timed traffic enforcement (Step 33)

Traffic windows need an exact prepared reservation, tunnel generation and fresh monitoring health. The namespace firewall permits only IPv4 TCP over the approved interface, with outbound sockets bound to a dedicated UID.

- Both directions depend on a kernel-expiring set (10 s). No unconditional established-connection permit survives the timeout; only replies of connections the proxy permit admitted (a conntrack mark) come back.
- A window never runs past the monitor's renewal deadline and leaves time to close. A refusal before opening is retryable; any other failure faults the tunnel.
- A monitor probe window can carry an overlay of the gate for connections the gate already marked: sealed rules first, then the overlay, then the probe, and the whole composite policy is verified. While streams run, the check is due as soon as no window may open any more.
- Windows are not persisted as firewall baselines; closing one restores and verifies the sealed policy.
- The primitive is not exposed through IPC; only a proxy stream opens it.

### SOCKS5 proxy runtime (Step 34)

A loopback SOCKS5 endpoint on the controller host carries IPv4 TCP streams through the prepared generation of one reservation. Every CONNECT is a signed `OpenProxyStreamV1` for one destination, accepted only by the helper epoch that prepared the reservation and only while its monitoring health is fresh.

- Application networking as a whole stays disabled; a reservation, a prepared lease or monitoring health authorizes no traffic by itself.
- An unprivileged worker opens the socket inside the lab namespace and hands it to the helper (`SCM_RIGHTS`). The socket keeps the namespace's routes, firewall and the proxy user's UID; no process stays in the namespace.
- The helper renews kernel-timed windows for its streams through the monitor's check interval. While the monitor probes, an overlay of the gate keeps the established connections it marked and admits no new one. Faults, releases and new tunnels close the streams first.
- The SOCKS parser never dials. The runtime transport is framed in both directions, since the launcher carries no close signal of its own.
- Destinations: IPv4 addresses and domain names. Names resolve by DNS over HTTPS through the reservation's own signed streams to Google Public DNS, with built-in roots, and a cache that lives and ends with its route; no host resolver or fallback. Only tests replace the roots (`labops.Deps.DoHRoots`). An IPv4 address sent as a SOCKS5 name is dialed as an address, as in HTTP CONNECT.

### Endpoint-to-runtime integration (Step 35)

An explicitly approved `serve-endpoint` resolves a stored endpoint to its routing profile, trusted runtime and current durable reservation; no runtime or reservation is given by hand.

- The listener is pinned to the approved reservation and tunnel generation.
  - For each new CONNECT, minting looks the pinned hold up in the journal once, under the shared read lock, after the helper call; the stored endpoint, runtime binding and trust are then re-read, and the capability is sent only if they still agree.
  - A released hold, or a later one for the same profile, is refused until a new approved start.
- Independent endpoints serve different trusted runtimes under one shared reservation authority.
- The streams of a prepared reservation share one keeper in the helper, which chains traffic windows while any stream or request remains and admits and dials new streams inside the open window, so a new stream never interrupts the others.
  - At most 32 streams per helper, admitted and waiting together; the listener serves as many clients at once.
  - A stream lives at most 24 hours.
- The HTTP API cannot activate privileged networking: endpoint definitions stay separate from live network authorization, and its start still answers 409.

### Upgrade and rollback compatibility (J3.D)

Formats change lazily: a file moves to a newer format only when it stores data that needs it, never because the release changed. There is no migration engine. Each persisted format carries its own version:

| Version | Covers | Current |
| --- | --- | --- |
| Release | the package | given to `build-release.sh` (`vX.Y.Z`); `0.3.0-dev` unstamped |
| Maintenance interface | the helper taking part in an installer transaction | `1` |
| Maintenance ticket | the host fence `runtime-maintenance.json` and the guest receipts | `1` |
| Helper interface | the operations a controller may call | `3` to `6` by provisioning |
| Controller state | profiles and endpoints (`state.json`) | `1`, or `2` with a route or preferred runtime |
| Vault | encrypted stages (`wg-vault.json`) | `1`, or `2` with an entry or exit stage |
| Runtime state | trusted runtimes and bindings (`runtimes.json`) | `1` |
| Reservation journal | durable address holds | header `egresslab-reservations/v1` or `v2` |

No version stands for another: a helper at interface 6 promises nothing about a later vault format.

- `egresslab-controller-lab inspect-state-compatibility` reports the stored and effective state versions. It changes nothing.
  - The stored version is what an older controller must read. The effective version is what a save would write now.
  - A version 2 file left with nothing of version 2 reports effective `1`. Only a save rewrites it as version 1, and the lower effective version never allows a downgrade by itself.
- `egresslab-helper vault-check` opens the vault as the helper does and writes no key, data or stage. A pending import is refused. While a helper with `-enable-vault` runs, it reports the vault in use.
  - The vault reader refuses repeated JSON keys (see "Repeated JSON keys"), for the helper and the check alike.
- Both readers refuse unknown fields, so an older reader refuses data it cannot represent. The refusal leaves the file unchanged. The version number alone does not settle it:

| Stored | Before routes (controller 4eea57c, helper de4f144) | Routes, no preferred runtime (controller 6d128ed) | Current |
| --- | --- | --- | --- |
| State v1 | reads | reads | reads |
| State v2 with a route | refuses (`route`) | reads | reads |
| State v2 with a preferred runtime | refuses | refuses (`preferred_runtime_id`) | reads |
| Vault v1 | reads | — | reads |
| Vault v2 | refuses as malformed (`role`) | — | reads |
| Unknown version, corrupt data | refuses | refuses | refuses |

A rollback past these revisions therefore needs the version 2 data removed first, through the newer release. Once no profile keeps a route or a preferred runtime, the next save writes the state as version 1. Once no entry or exit stage remains (revoking a profile removes all its stages), the vault is saved as version 1. Both were then read by the older revisions.

The upgrade flow:
1. Stop the endpoints and confirm retirement.
2. Publish the host maintenance fence (J4.B.05) and hand its ticket to the guest.
3. Verify the candidate package.
4. Check that the candidate reads the persisted data.
5. Stage and publish the binaries.
6. Verify the installed binary set.
7. Commit the installation receipt.
8. Seal the ticket in the guest; the host removes the fence only for that sealed receipt.
9. Verify the runtime authorization after the restart.

The fence lives in the reservation authority directory, so every controller of the authority
sees it. It has no expiry: only the guest's sealed receipt for the same ticket, read back from
the installer through the maintenance command, removes it. A sealed ticket never starts a
guest mutation again, so a delayed or repeated installer run with it changes nothing. Older
controllers and installers do not know the fence; the boundary is in "Maintenance fence and
receipt" in `docs/DEV-LINUX-VM.md`.

Step 4 is the candidate helper's `staged-vault-check`, run by the installer under its maintenance and vault locks (J3.D.04). It runs once before `transaction.json` is written, and again when a transaction is resumed, before any binary is replaced. A refusal before the transaction keeps the old release; one at resume leaves the transaction interrupted, for a rollback. The vault is unchanged either way.

| Vault | Installer |
| --- | --- |
| No key, no vault data | goes on without the check; refuses if the epoch ledger exists (a used runtime with no key) |
| Data without its key, or a pending import | refuses |
| Key present | goes on only if the candidate opens the vault |
| Wrong key on a vault with stages, corrupt data, unknown version | refuses (the candidate cannot open it) |
| Key present, candidate without the command | refuses |

- The installed helper's `vault-check` is never used instead: it proves nothing about the candidate.
- A rollback skips the check, so a candidate that cannot read the vault cannot block it. With no previous receipt it still runs the candidate's preflight scanner, as before J3.D.
- The commit is the removal of `transaction.json`. A staging cleanup failure after it is reported as `cleanup_pending: true`, never rolled back; the next install retries it.
- Every install, resume and rollback also removes the `.egresslab-XXXXXXXX` temporaries a killed `atomic_write` left in the runtime directories. An unsafe one (not a single-link, root-owned regular file of an installer mode) refuses the install before its transaction, or leaves `cleanup_pending` after a commit.
- Rollback (J3.D.05) exists only for an interrupted transaction. `install` refuses a lower release version, and the same version with other binaries. The reservation journal, the vault key and the runtime identity are never rolled back.

Uninstall (J3.D.06) removes the runtime binaries, the receipt, staging and the temporaries a killed `atomic_write` left, and keeps all user data. Removing configuration and purging data stay separate, manual steps.
- It needs explicit approval and a host maintenance snapshot with no hold for the runtime. It refuses a running runtime process, the agent included, a helper socket, a lab and any unverified binary before it removes anything.
- `/var/lib/egresslab/uninstall.pending` is written first and removed last. It pins the runtime, the authority and the receipt, so a resume can only finish the same uninstall. Meanwhile the helper and the agent refuse to start. The agent also refuses when it cannot look for the marker; `install` keeps `/var/lib/egresslab` at 0755 for it (J3.D.08), never the vault or `maintenance/`. `scripts/soak/wsl-root.sh` refuses `install`, `start-helper` and `stage` over the marker. `inspect` reports `uninstall_interrupted`, and every other installer operation but `uninstall` refuses.
- A helper older than the marker ignores it, so a resume checks processes and, while the scanner remains, labs again. It refuses files the removal order cannot leave.
- A resume syncs every directory the killed run changed before removing anything, and every run syncs them again before removing the marker, so a power loss cannot leave removals without the marker.
- Procedure: "Runtime uninstall" in `docs/DEV-LINUX-VM.md`.

### Windows / macOS / Linux

- The Go control plane runs natively on Windows and macOS.
- The Linux network agent will later run in WSL2, a VM or on a Linux host; a running WSL2 process is not yet wired to the desktop shell.
- The desktop shell starts its own controller (see "Desktop supervisor and private IPC").

### UX source

Prototype v1.1.1: palette #0B1018 / #101722 / #151E2B, Geist-like typography, 248px sidebar, resource tables and profile cards. The UI is implemented afresh and evolves during development.
