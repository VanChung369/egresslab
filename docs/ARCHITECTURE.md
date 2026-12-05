# EgressLab Architecture — iteration 0.1

## Scope

The project is a desktop workstation for configuring and observing network routing resources.
It uses the v1.1.1 Claude Design prototype as UX reference only; no HTML prototype runtime is reused.

### Components

1. **Desktop UI** — SvelteKit SPA rendered inside a Tauri 2 window. Since Step 37 it reaches the Go controller only through Tauri's Rust supervisor and private pipes (see "Desktop supervisor and private IPC"); the HTTP API is for development. On 2026-12-03 the old screens, styles and API client were deleted, to be rebuilt on the network engine (see "Desktop app on the network engine"). The supervisor, the IPC and the build setup remain.
2. **Go Control Plane** — persists routing profiles and proxy endpoint *definitions*; exposes read-only status and CRUD endpoints. It does not handle network traffic.
3. **Linux Network Agent** (`services/network-agent`) has two parts:
   - **Read-only HTTP API**: GET-only discovery (system info, capabilities, links, namespaces) behind a bearer token. It must run unprivileged.
   - **Lab code, CLI only, run with `sudo`**: owned lab namespaces with ownership markers and crash recovery; a sealed nftables table with kernel readback and drift blocking; a per-tunnel VM-side underlay policy (fwmark plus an endpoint-only table); egress probing with sticky active-IP leases; and an encrypted, opt-in WireGuard config store.

   No HTTP handler can trigger lab code. The boundary required before that changes is in `docs/PRIVILEGED-HELPER.md`.
4. **Proxy Data Plane** — SOCKS5 and HTTP CONNECT listeners (`serve-endpoint`, since Steps 34 and 35, and the desktop app's endpoint manager since 2026-12-04), only for a verified route with a durable reservation. Each CONNECT is authorized by the helper and dialed inside the lab namespace; hostnames resolve through an isolated DNS-over-HTTPS resolver on the same route. See "Proxy" in `docs/PRIVILEGED-HELPER.md`.

### Invariants

- No profile is considered active merely because it exists.
- No proxy listener is started before its route has passed verification.
- Unique public egress IP across isolated profiles is mandatory; no manual override.
- Mandatory kill-switch and no direct fallback when tunnel becomes unavailable.
- No statement of verification without performing a real egress check.
- No credentials or VPN private keys are stored in current control-plane state.
- Local-only control API is *not* sufficient authorization for privileged network actions. The API must move to authenticated IPC or a mutually authenticated transport before privileged control is added.

### Data model (v0.1)

- `RoutingProfile`: `id`, `name`, `status=unconfigured`, `unique_ip_required=true`, `kill_switch_required=true`.
- `ProxyEndpoint`: `id`, `name`, `protocol`, `listen_host=127.0.0.1`, `port`, `profile_id`, `status=draft`.

JSON persistence lives in the user's OS config directory by default, configurable through `EGRESSLAB_DATA_DIR`.
Write operations are serialized; persistence is atomic to a temporary file and rename on the current filesystem.
On Windows, readers open the state files with delete sharing, and a save renames with POSIX semantics (`FileRenameInfoEx`). A save can therefore replace a file that another process (`serve-endpoint`, on every CONNECT) is reading. A transient refusal, such as a scanner under `%APPDATA%`, is retried: for up to 5 s on a save; on a read, 250 ms, or 25 ms for a missing file.

### Network API

`GET /api/v1/health`, `GET /api/v1/overview`, `GET /api/v1/profiles`,
`POST /api/v1/profiles`, `DELETE /api/v1/profiles/{id}`,
`GET /api/v1/endpoints`, `POST /api/v1/endpoints`, `DELETE /api/v1/endpoints/{id}`,
`POST /api/v1/endpoints/{id}/start` (always `409 ROUTE_NOT_VERIFIED` in v0.1),
`GET /api/v1/tunnels` (WireGuard interfaces discovered by the agent, all `managed=false`),
`GET /api/v1/agents` (agent health plus sanitized read-only discovery; empty without `EGRESSLAB_AGENT_TOKEN`),
`GET /api/v1/discovery` (both of the last two from one agent snapshot, as `{agents, tunnels}`).

`GET` profiles and endpoints list everything without a query. With `?limit=N&offset=M` (each exactly once, `limit` 1–500, `offset` 0 or more, nothing else) they answer one page, plus `next_offset` when more items follow; any other query, a malformed one included, is `400 BAD_PAGE`.

On startup, the controller re-validates every invariant of the persisted state and refuses to start if any fails. The checks cover ID formats, unique names, ports and IDs, endpoint-to-profile references, statuses, the loopback listener, and enabled policy flags.

This API is intentionally *not* a remote management API and listens on loopback only.
CORS is restricted to local development and Tauri origins. This is not full process authentication.

### Desktop supervisor and private IPC (Step 37)

The desktop app starts and owns its controller; nothing listens on 127.0.0.1:8787 in desktop mode.

- **The sidecar.** The Go controller is bundled as a Tauri sidecar (`bundle.externalBin`). `yarn build:sidecar` builds it as `src-tauri/binaries/egresslab-controller-<target triple>`, for the target Tauri names (`TAURI_ENV_TARGET_TRIPLE`), or for the Rust host when run alone. For `universal-apple-darwin` it builds the arm64 and x86_64 sidecars, which Tauri's per-architecture Rust builds need, and combines them with `lipo`. The macOS bundle requires macOS 15.0, the user's choice (2026-12-03); the sidecar built with Go 1.25 needs only 12.0. The Rust supervisor starts it with `-desktop` on the first request from the main window, and only that binary.
- **The pipe protocol.** One JSON object per line on stdin (`version`, `method`, `path`, `body`), one per line on stdout (`version`, `status`, `body`); logs stay on stderr.
  - Requests are served one at a time, at most 32 KiB each.
  - A reply over 1 MiB is answered with `500 IPC_REPLY_TOO_LARGE` instead, and the session goes on. The desktop reads profiles and endpoints in pages of 200 (see "Network API"), so a list never needs one large reply. Pages are separate requests. The desktop is the only writer. Its writes and its paged reads run in turn through `inTurn` (`src/lib/api/queue.ts`); `listAll` (`src/lib/api/pagination.ts`) uses it, and every future write must too. So no write lands between the pages of one read. `/runtime-config` is not paged: it holds one entry per trusted runtime and per bound profile, and a larger reply gets `IPC_REPLY_TOO_LARGE`.
  - A malformed request (not JSON, an unknown field, trailing data, another version, an oversized line) ends the controller without a reply.
- **Routes.** The controller replays an allowlist through its existing HTTP handlers in memory (`httptest.NewRecorder`), with no socket:
  - `GET` health, overview, profiles, endpoints, agents, tunnels and discovery, plus one page of profiles or endpoints in exactly the form `?limit=N&offset=M`;
  - `POST` profiles and endpoints;
  - `DELETE` a profile or endpoint by a well-formed ID.

  Anything else, `POST /endpoints/{id}/start` included, answers `403 IPC_OPERATION_DENIED`.
- **The supervisor** (`apps/desktop/src-tauri/src/controller.rs`) answers only the main window's `controller_request` command. It sends one request at a time. Each has 15 s from the moment it is made, including the wait behind earlier requests. One whose time ran out before it was sent, including while a new controller started, is refused without being sent; the pipe worker checks the deadline again right before it writes. A request that failed or timed out after being sent discards the controller and is never replayed; the next request starts a new one. The JavaScript side gets no shell permission. The removed UI asked for agents and tunnels with one `/discovery` request, so the agent was asked once per refresh and no request waited behind another one's agent calls.
- **Lifetime.** The controller is killed when the app exits, at once, even while a request waits on it. A controller that was starting when the exit began is stopped before any work is sent to it. If the app dies, the controller sees EOF on stdin and exits.
- **Development modes.** `yarn tauri:dev` builds the frontend and embeds it in the dev binary, as a packaged app does (`--no-dev-server` with `src-tauri/tauri.embedded-dev.conf.json`, which removes `devUrl` and waits for the frontend and sidecar builds before Cargo starts). No port serves the window, so no other process can serve the page that gets `controller_request`; a frontend change needs a restart. `yarn tauri:dev:hmr` keeps Vite's hot reload and therefore trusts whatever serves `127.0.0.1:5173`, because Tauri only checks that the port answers. It refuses to start while anything accepts connections on that port, and Vite runs with `--strictPort`, but a process that takes the port while the sidecar builds would still serve the page. Plain `yarn tauri dev` is the same without the check.
- **Refreshes.** The window refreshes every 15 s. A tick is skipped while a refresh runs, and a refresh started by an action (create, delete, retry) supersedes the running ones, so an older result never overwrites a newer one.
- **Content Security Policy.** The window may connect only to Tauri's IPC origins and the dev server; `127.0.0.1:8787` is not allowed, so the desktop window cannot reach an HTTP controller even by mistake.
- **One writer.** Both modes take an exclusive OS lock on `controller-writer.lock` in the data directory before loading the Store (`flock` or `LockFileEx`, as for the journal). A second controller exits with status 3 and "another EgressLab controller is using this data directory"; after any failed request the supervisor waits up to 0.5 s for the controller's exit status, and turns 3 into "Another EgressLab controller is using this data directory. Stop it, then retry." for the UI. The file stays; the lock ends with its handle. Controllers built before Step 37 take no lock, so stop them before starting a new one.
- **In the browser.** Under `yarn dev` in a browser, `src/lib/api/transport/http.ts` uses the HTTP API on 8787, with each request bounded at 15 s like the supervisor's. The desktop build never falls back to it. Desktop-only routes such as `/runtime-config` answer 404 there.

### Desktop app on the network engine (Batch 1, 2026-12-03)

The desktop is being rebuilt on the network engine. The first batch reads saved configuration only; it changes nothing.

- **Desktop-only routes.** `DesktopRuntimeHandler` (`internal/control/desktop_runtime.go`) wraps the HTTP API's handler in `-desktop` mode only. It adds `GET /runtime-config`: the trusted runtimes and profile bindings of `runtimes.json`, read the way the lab CLI reads them.
  - The IPC allowlist admits it for GET, with no query.
  - The HTTP API does not serve it.
  - An unreadable file answers `503 RUNTIME_STATE_UNAVAILABLE`, without the path or the cause.
- **What it means.** It is configuration, not live state. A binding's namespace and helper epoch hold only while that helper runs, and the UI derives no status from them.
- **Errors.** `ApiError` (`src/lib/api/errors.ts`) keeps the backend's `code` and HTTP status. A supervisor rejection, which comes as a bare string, becomes `DESKTOP_CONTROLLER_UNAVAILABLE`. A reply whose shape does not match becomes `INVALID_RESPONSE`, with the field path, never the value, in `detail` (for example `$.runtimes[0].trusted_at: expected timestamp`).
- **Frontend layout.**
  - `src/lib/api/` is split at the user's request, so that sending a request, handling its reply and the calls themselves live apart, and no path is written inline:
    - `endpoints.ts` holds every controller path, plus `withQuery()` for query strings. The page query keeps the order `limit`, then `offset`, which the IPC allowlist requires.
    - `config.ts` holds the settings: the Tauri command, the HTTP root (`VITE_EGRESSLAB_API_URL`, else `http://127.0.0.1:8787`) and its `/api/v1` prefix, the 15 s timeout, the page size of 200, the 10 s health interval and the 15 s refresh interval of the Runtimes view.
    - `transport/` sends a request and returns the raw status and body. `desktop.ts` goes through Tauri IPC, `http.ts` through `fetch` under `yarn dev`, and `index.ts` picks one. A build outside Tauri gets `DESKTOP_RUNTIME_REQUIRED`.
    - `request.ts` takes a path and a decoder, which is required. It checks that the reply has a numeric status, turns a status outside 2xx into an `ApiError`, and passes the body through the decoder; nothing is cast to a type unchecked. `queue.ts` holds `inTurn`, and `pagination.ts` holds `listAll`, which takes the decoder of one item.
    - `decode.ts` holds small decoders written in-house, with no library: `string`, `boolean`, `integer`, `timestamp` (a string that parses as a date), `oneOf`, `optional`, `array`, `record` and `object`. `optional` accepts only a missing field, as Go's `omitempty` leaves it; `null` fails. `object` keeps the known fields and drops the others, so a new backend field breaks nothing.
    - `schemas/` holds one decoder per reply, written against the types in `src/lib/types/`: `health.ts`, `runtime-config.ts` (provider exactly `lima`, `wsl` or `native`; timestamps must parse) and `profile.ts`. Every new route gets its decoder here; the lease, reservation and operation routes will need them when the frontend uses them.
    - `connection.ts` reports every request's outcome to listeners: a transport that threw means unreachable, and any status, even an error status, means reachable. It holds no Svelte state.
    - `errors.ts` holds `ApiError` and the client's own error codes.
    - `services/` holds the calls, one file per area: `health.ts`, `runtime-config.ts` and `profiles.ts`. A call names its path from `endpoints` and its decoder from `schemas`, for example `listAll(endpoints.profiles, decodeRoutingProfile)`.
  - The reply types are in `src/lib/types/`: `health.ts`, `runtime-config.ts` and `profile.ts`.
  - `src/lib/types/runtime.ts` holds the runtime providers and the separate runtime, tunnel and endpoint status types. The status types are for routes still to come.
  - `src/lib/health/index.svelte.ts` holds the controller's health as shared state, which the top bar shows. `startHealthMonitor()`, started by `AppShell`, asks `GET /health` every 10 s and also follows `connection.ts`: a request that cannot reach the controller turns the status red at once, and a request that reaches it while the status is red asks for health at once. A probe never answers its own failure with another probe, and a tick is skipped while one is running, so a dead controller is asked once per interval. A tick is also skipped while the status is green and another request reached the controller since the last tick, so a busy app sends no probes, and while the window is hidden (`document.hidden`); showing the window asks at once. In the desktop app each probe goes through the supervisor, which starts the sidecar again if it had stopped. While the window is hidden, only the Runtimes view's own refresh still reaches the controller, so restarting a dead controller must not rely on this monitor; that belongs to the supervisor.
  - `src/lib/i18n/` holds the translations; see "Text and languages" below.
  - `src/lib/styles/` holds the design tokens and base styles; see "Styles" below.
  - `src/lib/assets/icons/` holds the icon files, and `src/lib/components/<group>/` the components; see "Components" below.
  - The rest are `layouts/` and `features/runtimes/`.
- **Text and languages (2026-12-03).** The UI has no hardcoded text. It uses a small in-house module with no new dependency.
  - `src/lib/i18n/messages/en.ts` is the source of truth. `messages/vi.ts` is typed `Record<MessageKey, string>`, so svelte-check fails on a missing key.
  - Components call `t(key, params)`. `{name}` placeholders are filled from `params`.
  - The locale is chosen in the header with `LanguageSwitcher`. It is saved in `localStorage` under `egresslab.locale`; with nothing saved, a `vi*` browser language picks Vietnamese and anything else English. The locale also sets `<html lang>` and the date format.
  - An error is shown from its `errors.<CODE>` key. For a code with no key, the banner shows the backend's message, and otherwise "Unexpected error". The code itself is always shown, untranslated.
  - `scripts/check-i18n.mjs` runs in `yarn run check`. It fails on a missing, empty or unknown key, on placeholders that differ from `en`, and on letters in markup text or in a literal `title`, `aria-label`, `placeholder` or `alt`. Only the brand name "EgressLab" is allowed.
- **Styles (2026-12-03).** The values follow the Egress Design Language in `design/DesignSystem.html`. The names were made descriptive at the user's request, and the fonts were chosen per language. The root layout imports four files from `src/lib/styles/`, which replace the old `src/app.css`.
  - **`fonts.css`** bundles two fonts from npm, both under SIL OFL, so nothing is fetched at run time. The Tauri CSP allows fonts only from the app itself.
    - Inter Variable (`@fontsource-variable/inter`) is used for English.
    - Be Vietnam Pro, weights 400 to 700 (`@fontsource/be-vietnam-pro`), is used for Vietnamese.
    - Each `@font-face` is split by Unicode range, so a page loads only the subsets it shows.
  - **`tokens.css`** defines CSS variables only:
    - `--font-sans` is Inter; `:root:lang(vi)` switches it to Be Vietnam Pro. The i18n module sets `<html lang>`, so changing the language changes the font. `--font-mono` is the system monospace font: SF Mono, Menlo or Consolas.
    - Colors: `--color-*`, for example `--color-background`, `--color-surface-raised`, `--color-text-secondary`, `--color-critical-border` and `--color-chart-download`. The dark set is on `:root` and the light set on `:root[data-theme='light']`.
    - Type roles as `font` shorthands: `--type-page-title`, `--type-section-title`, `--type-card-title`, `--type-body`, `--type-default`, `--type-label`, `--type-caption`, `--type-overline`, `--type-metric`, `--type-code` and `--type-code-small`. Their tracking is in `--letter-spacing-*`.
    - Spacing: `--space-xs` to `--space-2xl` (4, 8, 12, 16, 24 and 32 px).
    - Radii: `--radius-tag`, `-control`, `-node`, `-card` and `-pill`.
    - Sizes: `--layout-*` for the sidebar, top bar, table rows and drawer.
    - Also `--shadow-floating`, `--color-backdrop`, `--focus-ring`, `--duration-*`, `--easing-standard` and the z-index layers `--layer-*`.
  - **`base.css`** holds:
    - the reset and the body text (13/20);
    - `h1` to `h3` as the page, section and card titles;
    - monospace `code`, the focus ring, the scrollbar and reduced motion;
    - the type utility classes `.text-page-title`, `.text-label`, `.text-caption`, `.text-overline`, `.text-metric`, `.text-code`, `.text-muted`, `.text-secondary`, `.text-success`, `.text-critical`, `.text-truncate` and so on.
  - **`motion.css`** holds the shared keyframes: `spin`, `pulse`, `fade-in`, `pop-in`, `rise-in`, `slide-in`, `shimmer` and `indeterminate`. Svelte scopes component styles, so keyframes used by several components live here.
  - **Theme (2026-12-03).** The user chose a button in the top bar.
    - `src/lib/theme/index.svelte.ts` holds the theme, `dark` or `light`. It sets `<html data-theme>` when the app starts and whenever the theme changes, and saves the choice in `localStorage` under `egresslab.theme`. With nothing saved, the theme is dark.
    - `ThemeToggle` shows a sun in dark and a moon in light. Its label, which is also its tooltip, is the action ("Switch to light theme"), translated.
    - Following the OS setting was not built.
- **Components (2026-12-03).** Built from the components in `design/DesignSystem.html`, on the tokens above, with descriptive names.
  - **Logo (2026-12-03).** At the user's request the logo was redrawn as one source node fanning out to three distinct exits: one machine, isolated routes, each with its own exit IP. It replaces both the sidebar's "exit bracket" and the hexagon of the favicon and app icon.
    - The master is `src/lib/assets/brand/egresslab-logo.svg`. It is a flat 1024 px tile with no gradients or ids, so it can be inlined more than once.
    - `components/brand/Logo.svelte` draws it inline, through `{@html}` like `Icon`, at any `size`. It is decorative unless given a `label`. The sidebar uses it at 28 px.
    - `yarn brand:icons` (`scripts/brand-icons.mjs`) regenerates `static/favicon.svg` and `src-tauri/icons/icon.png` (1024 px), `icon.ico` and `icon.icns` from the master with `tauri icon`. Tauri's Android, iOS and Windows Store icons are left out.
    - The monochrome `egresslab-logo` icon is the same shape for 24 px strokes.
  - **Icons.** At the user's request each icon is its own file in `src/lib/assets/icons/`, the folder SvelteKit uses for assets that code imports. They are named in kebab-case: `layout-dashboard.svg`, `shield-check.svg`, `alert-triangle.svg`, `more-horizontal.svg` and so on. There are 66, from the design. The design's `tunnel` icon was the same drawing as `shieldOk`, so it became `shield-check`.
    - Each file is a complete 24×24 SVG with `stroke="currentColor"`, so it also opens on its own.
    - `src/lib/components/icons/index.ts` imports each file as text (`?raw`) and gives `IconName`. A misspelled name fails svelte-check, and a missing file fails the build. Adding an icon means adding its file and one import line.
    - `components/icons/Icon.svelte` takes the file's `viewBox` (through `svgParts` in `components/icons/svg.ts`, shared with `Logo`) and inner markup and draws them in its own `<svg>`, with the `size`, a stroke width that follows the size as in the design, and the accessibility attributes. Without a `label` it is `aria-hidden`. The markup is inserted with `{@html}`, which is safe only because the files come from the repository; never pass other text to it.
  - **Groups** in `src/lib/components/`:
    - `typography/`: `Text`, the one way to set text in a role. `variant` picks the type role (`page-title`, `section-title`, `card-title`, `body`, `default`, `label`, `caption`, `overline`, `metric`, `code` or `code-small`). `tone` picks the color, and `truncate` and `tabular` are flags. Each variant has its own default element, for example `h1` for `page-title` and `code` for `code`; `as` overrides it. It applies the `.text-*` classes of `base.css`, so the values stay in `tokens.css`. The roles, tones and default elements are listed in `typography/text.ts`.
    - `buttons/`: `Button` (secondary, primary, ghost and danger; four sizes; icon-only needs a `label`; `busy`) and `TextButton`.
    - `inputs/`: `Field` (label, hint and error), `Fieldset` (a `fieldset` with its `legend`, which `hideLegend` keeps for screen readers only), `TextInput`, `Textarea`, `Select`, `SearchInput`, `Checkbox`, `Switch`, `SegmentedControl`, `Chip` and `OptionCard`. `OptionCard` is a native radio: options that share a `name` and `bind:group` move with the arrow keys.
    - `status/`: `Badge`, `Tag`, `CountryFlag`, `Kbd`, `StatusDot` and `CopyButton`.
    - `feedback/`: `Banner`, `ErrorBanner` (rebuilt on `Banner`), `Toaster` with `showToast()`, `EmptyState`, `Skeleton` and `ProgressBar`.
    - `data/`: `Card`, `MetricTiles` and `MetricTile`, `KeyValueList`, `Table`, `SortButton`, `CellTitle`, `BulkActionBar`, `CodeBlock` and `Tabs`.
    - `overlays/`: `Modal`, `Drawer`, `Menu` with `MenuItem`, `MenuSeparator` and `MenuLabel`, `Popover` and `Tooltip`. A `MenuItem` given `checked` becomes a `menuitemradio` with `aria-checked` and a check mark; the menu's arrow keys move over both kinds.
    - `navigation/`: `Sidebar`, `NavGroup`, `NavItem`, `TopBar`, `Breadcrumbs`, `HealthButton`, `LanguageSwitcher` and `ThemeToggle`. `LanguageSwitcher` is a ghost button with the globe icon and the current language's own name, opening a menu of the languages in `locales`. Each name is marked with its `lang`, and choosing one calls `setLocale`.
    - `patterns/`: `Lifecycle`, `StageStrip`, `StatusStrip`, `Guarantees` and `RoutePath`.
    - `charts/`: `ShareBar`, `Sparkline` and `ChartLegend`, colored by series (download, upload).
  - **Elements.** Components use the HTML element that means what they show, and ARIA roles only where HTML has none:
    - `Modal`, `Drawer` and `Popover` are `<dialog>`, opened with `show()`, not `showModal()`. `showModal()` would put the dialog in the browser's top layer, above the toasts, and make the toasts' live region inert. The backdrop, the focus trap and the Escape stack stay our own. An open `Modal` makes everything outside it inert itself (`inertOutside` in `overlays/layers.ts`), except elements marked `staysActive`, which only the toasts use; closing it restores only what it changed, before focus returns to the opener.
    - `ProgressBar` is `<progress>`; without a value it is indeterminate. `MenuSeparator` is `<hr>`. `CodeBlock` is `<pre><code>`. `SearchInput` is wrapped in `<search>`.
    - `Switch` is `<input type="checkbox" role="switch">`; a `locked` switch stays focusable and cancels the click. `SegmentedControl` is a `fieldset` of native radios behind its pills. `OptionCard` is a `label` holding a native radio. Their checked and focused looks come from `:has(:checked)` and `:has(:focus-visible)`.
    - `MetricTiles`, `KeyValueList` and `Guarantees` are `<dl>`. In `MetricTiles` and `Guarantees` each item is a `div` with a `dt` for the label and `dd` for the value; `KeyValueList` lays its `dt`/`dd` pairs straight on a grid. A clickable `MetricTile` puts its `button` in the `dt` and stretches it over the tile.
    - `Sidebar` is `<aside>` with a `header` for the brand, `nav` for the groups and an optional `footer`. `NavGroup` is a `ul` (labelled by its `h2` when it has a label), and each `NavItem` is an `li`.
    - `Card` is a `section` labelled by its title. `Toaster` is an `ol` of `li`. A `Banner`'s title is `strong`. Dates in `RuntimesView` are `<time datetime>`, and the controller status in the top bar is a `p` with `role="status"`.
    - `Menu` keeps `role="menu"` with `menuitem` buttons, and `Tabs` keeps `tablist` and `tab`: HTML has no element for either pattern.
  - **Tone.** `tone.ts` defines one `Tone`: success, warning, critical, info, accent or neutral. Each tone has a default icon, so status never relies on color alone.
  - **Behaviour:**
    - A focused tab or clickable metric tile shows `--focus-ring-inset`, because the outer ring would be clipped there.
    - Escape closes the top-most layer only (`overlays/layers.ts`). With a drawer and a modal open, the first Escape closes the modal and the second the drawer.
    - `Modal` is modal: the rest of the page is inert while it is open. It moves focus inside, keeps Tab inside and returns focus to the opener when it closes. `Drawer` is non-modal; opening it moves focus to its close button, and closing it returns focus to the opener when focus was still in the drawer. Toasts stay above an open modal.
    - `Menu` moves with the arrow keys, Home and End. It closes on Escape, Tab or a click outside, and focus returns to its trigger.
    - `Tabs` is a `tablist` moved with the arrow keys, Home and End, with one tab in the Tab order.
    - Toasts are announced politely. At most four show at once, and each closes after 5 s.
    - Components take their text from the caller. Their own words (close, copy, copied, dismiss, notifications, loading, navigation) are i18n keys.
  - **In use.** The app shell is `Sidebar`, `NavItem`, `TopBar`, `Breadcrumbs`, `StatusDot` and `LanguageSwitcher`. The four screens of Batch 2 (below) also use `Badge`, `Banner`, `Field`, `Select`, `TextInput`, `Modal`, `Tabs`, `KeyValueList`, `Guarantees` and `Lifecycle`.
  - **Gallery.** `src/routes/dev/components/` shows every component and icon with sample data from the design. It opens with the design's foundations:
    - **Color** lists every `--color-*` token, read from the `:root` rules of `tokens.css`, with its dark and light values. Text and status colors show their WCAG contrast on the surface, and `--color-on-accent` on the accent. The top bar's theme button switches what the swatches show, and the contrasts are recomputed.
    - **Spacing & shape** shows the spacing scale, the radii, the layout sizes and the two elevations. Every value is read from the tokens.
    - The token reading is in `src/routes/dev/components/tokens.ts`.
  - Its Typography section reads each role's size, line height, weight and tracking from the rendered text, and shows the font in use, so it follows the tokens and the language. Its `load()` answers 404 outside `yarn dev`, but its code is still in the production bundle. The sample text is English only and lives in `samples.ts`, so the i18n check passes. Deleting that folder removes the gallery.
  - **Not built,** because they are whole screens rather than parts: the topology canvas, the lanes map, the crosshair chart, the incident, recovery and connection-test flows, the command palette, the wizard, log rows, settings rows and the window chrome mock. The observed runtime, route and operation states map to tones in `src/lib/features/presentation.ts`; `TunnelStatus` and `EndpointStatus` still have none.
- **Not yet built:** listener status, and active proxies, which the plan leaves out of this stage.

### Shared engine and desktop operations (Batch 2, 2026-12-03)

From the user's pasted plan (sections 2 to 11). The desktop controller can trust a runtime, connect a profile and disconnect it, through the code the lab CLI runs, and the app's screens drive it (see "App screens" below).

- **`internal/labops`** holds the lab CLI's use cases, moved there unchanged: `RuntimeStatus`, `TrustRuntime`, `UntrustRuntime`, `ListLabs`, `CreateLab` (and `CreateLabForRecovery`), `VerifyLab`, `DeleteLab`, `Disconnect`, `UnbindProfile`, `StageInfo`, `ConnectTunnel`, `ProbeEgress`, `ProbeEgressMulti`, `InitReservations`, `ListReservations`, `ReserveEgress`, `ReleaseEgress` and `RecoverEgress`.
  - A `Session` carries the data directory, the runtime provider, the context and the injected key store, clock and reservation root.
  - The CLI's `session` methods are now one-line wrappers. The CLI builds a fresh `labops.Session` for every call, so a recovery step's copy of the session keeps its own context.
  - Signing, capabilities, timeouts, the journal, the reservation authority and the firewall policy are unchanged. Every moved body was compared with the old one: the differences are only return types, printing (which stays in the CLI) and one map lookup written as a `switch`.
  - Orchestration stays out of `control`, which `labruntime` imports.
- **`internal/desktop`** is wired only in the `-desktop` controller (`desktop.Start`). The HTTP API serves none of its routes.
  - `GET /runtime-status`: the runtime observer's last snapshot.
  - `GET /runtime-targets` (2026-12-04): `{provider, items: [{name, running, helper}], error_code}` for the trust form. The provider is `labruntime.DefaultKind` (WSL on Windows, Lima on macOS, native on Linux); the items are `wsl.exe --list --quiet` and `--list --running --quiet` (with `WSL_UTF8=1`, read as UTF-16LE when it is ignored), or `limactl list --format '{{.Name}} {{.Status}}'`. Names a runtime would refuse are left out. A full WSL list that exits non-zero is a failure, since `wsl.exe` does so too when WSL is not set up; the running list exits non-zero when nothing runs, so that reads as none running. A list that fails or outlives 5 s answers `RUNTIME_TARGETS_UNAVAILABLE` with no items: the reply does not wait for a list that ignores its context, and each command is killed at the deadline, with 1 s (`WaitDelay`) for its pipes to close. `helper` says a helper answered the read-only helper-info call on that target, the call a trust makes first. Only running targets are asked, all at once, for at most 3 s after the list; one that has not answered by then reads `false`. A stopped target is never asked, since asking would start it, and nothing starts the helper with it (no systemd unit yet; see `docs/PRIVILEGED-HELPER.md`). A helper slower than 3 s reads `false` until a Refresh. It runs on each read, so the app reads it once the page's first reads are in and on Refresh, never in the poll and never two at once.
  - `GET /routes`: one reconcile as `{observed_at, tunnels, reservations, leases, error_code}`, so the three lists never come from different reads:
    - `tunnels`: one item per bound or held profile: runtime, namespace, lab state, tunnel generation, route state (`ready`, `disconnected`, `attention`, `unknown`) and an error code;
    - `reservations`: every hold in the journal: ID, owner (profile, runtime, namespace, generation), the reserved IPv4 and when it was reserved;
    - `leases`: one item per held profile: whether the helper holds a prepared lease for that hold, and whether its monitor is healthy.
  - `POST /operations`: answers `202` with the operation.
  - `GET /operations`: newest first.
  - `GET /operations/{id}`.

  Before the first reconcile `/routes` answers `{"tunnels": [], "reservations": [], "leases": []}`. It carries IDs, states and the reserved address only: never a nonce, a key, its hash, a capability or a WireGuard config (`TestReadRoutesShowOnlyMetadata` pins each item's keys). The `error_code` is the runtime state's, else the journal's. The IPC allowlist admits each route with its method; there is no wildcard. An operation ID must match `op_` followed by 32 hex digits (`control.ValidDesktopOperationID`).
  - **Ready** needs one owner across the binding, the journal and the helper that answered. Every one of these must hold, otherwise the route reads `attention`:
    - the helper is the trusted runtime's (`RequireSigningRuntime`: the runtime ID and the helper key pinned at trust-runtime) and speaks the app's interface level;
    - the hold names the bound runtime, the pinned key, the lab's namespace and the epoch of the helper that answered; the binding names the same namespace and helper epoch;
    - the lab is `tunnel_configured`, and the helper's lease is prepared for the profile, that namespace, that reservation and the journal's authority ID;
    - the monitor is healthy.
  - **Profile rename.** `PATCH /api/v1/profiles/{id}` with `{"name"}` changes the name only (`Store.RenameProfile`); the ID, which bindings, stages and holds name, stays. Only the desktop serves it (`control.DesktopProfileHandler`, in front of the base API); the HTTP API refuses it. The IPC allows it for a valid profile ID.
- **Runtime observer** (`runtime.go`). `InspectRuntime` is the plan's code. It checks the helper's identity and reachability only. Every mutation still checks the controller key and its own authorization.
  - **Helper interface.** `HelperInfo` reports `interface`, the level of the operations a controller may call (`helperipc.HelperInterface`; 1 adds `LeaseInfo`, 2 adds `StageWireGuardConfigV1`). The app needs `control.LabHelperInterface` (1); only the import needs 2. A trusted helper below it reads `incompatible`: a reconcile or refresh stops at its `HelperInfo` and does not call `ListLabs` or `LeaseInfo`, its routes read `unknown` with `HELPER_INCOMPATIBLE`, and a connect refuses with that code before anything is created. A helper older than the field reports none, which counts as 0.
    - **Old controllers.** Controllers built before the level decode `helperctl`'s output strictly, so an unknown key fails the whole reply. `helperctl helper-info` therefore prints the old shape, without `interface`, and `helperctl helper-interface` prints the same reply with it. The controller asks `helper-interface`. A `helperctl` without it answers with its usage (`INVALID_REQUEST`), and only then is `helper-info` read: a helper older than the level reports none there, and one built between `b05085b` and the split reports its level there. Any other error is returned as is. Since 2026-12-05 a transport remembers a helper whose `helperctl` refused `helper-interface` while its `helper-info` carried a level, and asks it `helper-info` alone while the same helper ID answers with a level above 0 (one process per CONNECT instead of two); a level of 0, which a newer `helperctl` prints there, another helper ID or a refused `helper-info` runs the full sequence again. On 2026-12-03 such a helper took a connect through the reserve and then refused `lease-info`, leaving a lab and a hold that only the lab CLI could release.
  - A background goroutine inspects each trusted runtime every 30 s, and again after each operation, with 20 s per runtime. IPC reads only the cached snapshot.
  - After the runtimes, the same round reconciles again (`Manager.RefreshRoutes`): the journal, the runtime state and the labs and leases of every bound or held profile, so a hold made or released outside the app, and lease health, stay current. A journal held by a writer at that moment (`RESERVATION_BUSY`) is not retried: the round's routes read `unknown` until the next round, 30 s later. A runtime the round found not online is not called again; its routes read `unknown` with `RUNTIME_UNAVAILABLE`, `RUNTIME_UNTRUSTED` or `HELPER_INCOMPATIBLE`. The round a startup or operation reconcile kicked skips this when the helpers were read less than 5 s before (`freshRoutes`), but only when that reconcile read everything without an error code (runtime state, journal and every route) and this round found every runtime online. A read whose time is ahead of the clock (the clock stepped back) is never fresh.
  - A round is skipped while an operation runs: the operation's steps do not retry a busy helper. The operation kicks the observer once the shared lock is free, so the round it asks for is not skipped.
  - On WSL each round starts `wsl.exe`, which keeps the distribution running while the app is open.
- **Operations** (`operations.go`, `operation_store.go`). The `Operation` type and its kinds and statuses are the plan's contract.
  - **Request.** The desktop sends only a kind and IDs:
    - `trust_runtime`: provider and target;
    - `untrust_runtime`: runtime (2026-12-04, see below);
    - `connect_profile`: profile, runtime and optionally the stage it confirmed;
    - `disconnect_profile`: profile;
    - `unbind_profile`: profile;
    - `start_endpoint` and `stop_endpoint`: endpoint (see "Proxy endpoint manager");
    - `import_wireguard`: profile, runtime and the config, which the Rust shell adds (see "WireGuard import").

    Unknown fields, and fields of another kind, are refused (`400`). Commands, capabilities, namespaces and arguments never come from the desktop.
  - **Admission** reads local files only:
    - the profile must exist and the runtime must be trusted;
    - a disconnect or an unbind needs a binding;
    - an untrust needs the runtime trusted and no profile bound to it (`RUNTIME_IN_USE`);
    - a trust target must be a name `labruntime` accepts, which refuses one that starts with `-`, and the provider's target must be exactly the one asked for.
  - **Recording.** The intent is written durably before the `202`. Without the record there is no `202` (`503 OPERATION_STORE_UNAVAILABLE`).
    - The history is `desktop-operations.json` in the data directory: the last 100 operations, written atomically through `control.ReplaceStateFile` (on Windows a reader never blocks the replace).
    - A trust intent's provider and target are kept in the file but not shown in `Operation`.
    - An endpoint's operations are kept in memory only: what they change ends with the controller, and a controller built before them decodes the file strictly and would refuse a history with an `endpoint_id` in it. They are trimmed to the last 100 on their own count, so they never push a written operation out.
    - An unreadable history refuses new operations and is reconciled once.
  - **One at a time.** A second request while one is queued or running gets `409 OPERATION_ACTIVE`. Handlers never wait for the engine.
  - **Untrust** (`labEngine.Untrust`, 2026-12-04, asked for by the user after untrusting `egresslab-b` from the CLI). It never calls the runtime, so a runtime that is gone can be removed too.
    - `check_runtime`: the runtime is trusted, no profile is bound to it, and the journal holds nothing it owns (`RUNTIME_RESERVATION_HELD`: with no profile bound, only the lab CLI's `release-egress` or `recover-egress` can release it).
    - `untrust_runtime` (mutating): `labops.UntrustUnusedRuntime` checks the bindings again under the runtime state's lock and removes the record. It is the last step, as for a trust, so a record write that fails after it cannot turn the untrust into a failure. The CLI's `untrust-runtime` keeps its old behaviour and drops the bindings with the runtime.
    - No runtime provider is built, so a WSL runtime on a Mac, or one whose instance is gone, is removed too.
    - The runtime's helper is left running, and the runtime returns by trusting it again.
    - The Runtimes page offers **Untrust** on each runtime no profile is bound to, after a confirmation; a bound one shows how many profiles are bound instead. The last untrust that failed or did not finish shows above the list.
  - **Steps.** Each step is written to disk before it runs. A step that cannot be written stops the operation before that step, as `failed` with `OPERATION_STORE_UNAVAILABLE`.
  - **Outcome.**
    - On a mutating step, only a definite coded refusal is `failed`.
    - `RUNTIME_UNAVAILABLE`, which is also what a killed `helperctl` returns, is `uncertain`, as are `INTERNAL` and uncoded errors, `STATE_UNCERTAIN`, every `*_UNCONFIRMED` code, a corrupt or unavailable journal and a deadline.
    - On a read step, any error is `failed`.
    - A record lost after a committed step does not turn the outcome into a failure.
  - **Restart.** The Rust supervisor kills the controller when the app exits and after any request that failed or timed out. When it starts again, whatever was queued or running becomes `interrupted` and is never replayed.
  - **Reconcile** reads bindings from `runtimes.json`, labs and leases from each runtime's trusted helper, and holds from the journal (a shared lock, read only). It runs once at every start, after each operation and on every observer round. The operation history is never the source of truth for a hold. A route shows its hold's tunnel generation only while the helper holds that hold's lease, since a reconnect in the same lab makes a new generation.
    - At a clean start it runs in the background and operations are admitted meanwhile; an admitted one waits for it.
    - After interrupted operations, or with an unreadable history, nothing is admitted until it ends.
- **Connect** (`tunnel.go`) runs these steps:
  1. **Validate.** The profile, the trusted runtime and its helper (`CurrentRuntime`, `RequireSigningRuntime`), and no hold for the profile. A hold would refuse the reserve after the lab and tunnel exist.
  2. **Read the stage.** A stage the user confirmed must still be the current one; without one, the current stage is used and recorded. An incompatible stage stops here.
  3. **`CreateLab`.**
  4. **`ConnectTunnel`.**
  5. **`ProbeEgressMulti`.** Retried on `EVIDENCE_UNAVAILABLE` only, up to 4 times, 5 s apart, as serve-endpoint's recovery does.
  6. **`ReserveEgress`.** Retried on `RESERVATION_BUSY` only, up to 6 times.
  7. **Prepared lease.** The helper's lease must name the profile, the namespace, the reservation and the authority.
  8. **Fresh monitor health.** The helper starts the health from the candidate's evidence, so it is normally fresh at once. Otherwise it is read again every 2 s for 30 s, the monitor's renewal budget, and then `failed` with `MONITOR_UNHEALTHY`.

  Each labops call has its own 300 s, as each CLI command has. A failure cleans nothing up: the lab, the tunnel and the hold stay for the snapshot and for a disconnect.
- **Disconnect** runs from the actual state, each step only if needed, so it also cleans up after a failed, interrupted or uncertain connect:
  1. **Listener checks.** It takes the profile's recovery lock (`recover-<profile>.lock`) and holds it to the end, so no `serve-endpoint -recover` rebuilds the route meanwhile. A lock already held is `ENDPOINT_ACTIVE`. Then any stored endpoint of the profile whose port on 127.0.0.1 cannot be bound is `ENDPOINT_ACTIVE`. An endpoint of the profile that the app starts or serves is `ENDPOINT_ACTIVE` too, at admission and again here; the app never stops it on its own.
  2. **The profile's hold.** Its owner must match the binding (runtime, namespace, helper epoch, key), as serve-endpoint requires; otherwise `OWNERSHIP_MISMATCH`, and nothing is released.
  3. **`ReleaseEgress`.** Retried on `RESERVATION_BUSY` only. Any other error stops the workflow. The release must report a retired generation, otherwise `EGRESS_REVOCATION_UNCONFIRMED`; the lab is never deleted past an unconfirmed release.
  4. **Holds read again** right before the delete, as recovery's `dropLeftover` does. A new hold leaves the lab.
  5. **`DeleteLab`**, for the lab the trusted helper lists for the profile. With a current record, that lab must be the one it names.
- **Unbind** releases a profile from its runtime, so that its next connect can choose one. It creates, releases and deletes nothing, and nothing runs it on its own:
  1. **Checks** (`check_route`). The profile's recovery lock and the listener checks, as for a disconnect. Then, from the binding's trusted runtime: its helper (`CurrentRuntime`, `RequireSigningRuntime`), and no hold for the profile in the journal, otherwise `RESERVATION_HELD`. A hold names the runtime that must release it, so it is never left without one.
  2. **`UnbindProfile`** (`unbind`, mutating), as the CLI's `unbind-profile`: under the binding lock, the runtime must still be the binding's (`OWNERSHIP_MISMATCH`) and its helper must list no lab for the profile (`LAB_EXISTS`).
- **App screens** (`apps/desktop/src`, sections 7 to 9 of the plan). Five pages in the sidebar:
  - **Runtimes** (`/`): each trusted runtime with its connectivity and helper epoch from `/runtime-status`, its ID and helper key, and a form that trusts a runtime as an operation. The form shows the provider `/runtime-targets` detected and offers its targets that are not trusted yet (a name matches in any case, as `wsl.exe` and the Mac's disk do), each running, stopped or without a helper. Only a running target whose helper answered can be chosen: the others are disabled, with a hint (`limactl start` for a stopped Lima instance; start the helper for a stopped WSL distribution, or for a running target where none answers), since a trust's first step reads the helper. Only when the list cannot be read does the form take a typed name, checked against the controller's rule. A machine with nothing installed, or with every target trusted, says so and offers no trust. The profile bindings follow.
  - **Routing profiles** (`/profiles`): create and rename, and for each profile its runtime, route state, reserved IP, lease and monitor, the stage of its last connect and its last operation. Connect picks a trusted runtime; disconnect asks first. An `uncertain` or `interrupted` last operation shows a warning, and the app never retries it. Connect is offered again only while the reconcile reads the route `disconnected`, with no lab and no hold; the connect still refuses a hold it finds before any change, and the helper refuses a second lab for the profile (`LAB_EXISTS`). A bound profile connects only through its binding's runtime, which must still be trusted; otherwise the card says so and offers no runtime choice. A bound profile that reads `disconnected` offers Unbind, which asks first.
  - **VPN tunnels** (`/tunnels`): each managed lab with its route lifecycle (lab, tunnel, IP reserved, lease prepared, monitor healthy), namespace, generation, lab state, reserved IP and monitor, then every reserved IP in the journal.
  - **Proxy endpoints** (`/endpoints`): see "Proxy endpoint manager".
  - **Operations** (`/operations`): the history, filtered by running, completed, failed, interrupted or uncertain.
  - **State.** `src/lib/state/{runtime,profiles,operations}.svelte.ts` hold what the screens show. The app shell polls the reads every 15 s, and at startup every 1.5 s until the routes and the runtimes carry their first `observed_at` and the operations have been read without an error (at most 30 s). The operations are read again in that loop only while their last read failed. A failed read does not end that early, since the sidecar may still be starting; against a controller that cannot start, it is 30 s of retries. While an operation is queued or running, `operations.svelte.ts` reads it every 1.5 s, and every button that would start an operation is disabled. Profile create and rename stay available: they change no runtime.
    - The polls (`startPolling`, the shell's and each screen's) read once when started, then nothing while the window is hidden; shown again, a read that fell due meanwhile runs at once, and one not yet due keeps its time. The startup loop and an operation's follow-up still read while hidden. The recovery policies are read only by Profiles, on entry and every 15 s.
    - After a failed read of the operation it is read again, waiting twice as long each time; once the wait would pass the 15 s poll, or at once when the controller cannot be reached or the operation is not found, the 15 s operations poll takes over and follows it again after its next successful read; a failed poll does not. A successful read clears the error. Whichever read first sees an operation the app watched end announces it, so a poll that sees the end first leaves no gap with the buttons enabled.
    - A list of operations whose read started before a submit's reply was applied is not applied, whether it started before the submit or while it was in flight: it may lack the new operation and enable the buttons again. A submit that fails changes nothing. In the desktop app the supervisor answers one request at a time, so such a list arrives before the submit's reply; under `yarn dev` the HTTP API answers them concurrently.
    - The controller records an operation's end before it reconciles and before its observer reads the runtimes again. So when one ends, the app keeps the buttons disabled and reads again until the routes (for a trust, the runtime status) carry an `observed_at` no earlier than the operation's `completed_at`, at most 150 s. A failed read of the routes (for a trust, of the runtime status) ends the wait; the routes, or the runtimes, then read as unread. A failed read of the other kind does not. A toast says how it ended.
    - A `409 OPERATION_ACTIVE` reloads the operations, so an operation started elsewhere shows up.
    - The routes count as read only while the last read succeeded, carries an `observed_at` and no error code, and is at most 90 s old (`apiConfig.routeStaleMs`; a clock in `state/clock.svelte.ts` ticks every 5 s, so a view goes stale without a new request). Otherwise every profile reads `unknown`, with no reserved IP, lease or monitor, and offers no action, and `/tunnels` shows no route and no hold; a banner says which: failed, unread (with the code) or out of date. A failed read clears the last view. A profile with no route item reads `disconnected` only while the routes are read.
    - An operation holds the controller's lock, and the observer skips its rounds meanwhile, so during a long connect the routes age past 90 s and read `unknown` until the reconcile that follows it.
    - Connect offers only trusted runtimes. The stage shown is that of the profile's last connect, or of a successful import after it.
  - **API.** `src/lib/api/services/` and `schemas/` add `runtime-status`, `runtime-targets`, `routes`, `operations` and the profile create and rename. Every reply goes through a decoder. The new services call `request()` directly, since the IPC refuses a query string on these routes.
  - **Not shown:** a stage before the first connect or import (the app reads none; a missing one fails the connect with `STAGE_NOT_FOUND`), and profile deletion.
- **Limits:**
  - **Listeners.** The check sees stored endpoints, `-recover` supervisors and the app's own listeners only. An ad-hoc `serve-socks` on another port is invisible to it, and a `serve-endpoint` started after the check still fails at its first CONNECT, because the lease is revoked.
  - **Helper restarted.** After a helper restart, for example a WSL distribution restart, the hold needs `recover-egress`, which is a separate approval in the CLI. The desktop does not fall back to it, and the release fails.
  - **Stale record.** A binding record left for a lab the same helper no longer has refuses the next connect with `LAB_EXISTS`, as in the CLI. `unbind-profile`, or the app's Unbind, clears it.

### Proxy endpoint manager (2026-12-04)

From the user's progress table ("Proxy Endpoint Manager: Chưa triển khai"). The desktop app serves stored endpoints itself, through the code `serve-endpoint` runs.

- **`internal/labops`** now holds the serve path, moved from the lab CLI with the bodies unchanged (compared after normalizing names): `LookupEndpoint`, `ReadEndpointRoute`, `ReadEndpointPlan`, `RequirePreparingHelper`, `RequirePreparedLease`, `EndpointLive`, and `ListenProxy` with its `ProxyListener` (`Addr`, `Credentials`, `ReservationID`, `Serve`, `Close`). The CLI's functions are wrappers; `serve-endpoint`, `serve-socks` and their recovery are unchanged. The lease busy wait (45 s, 250 ms apart) is a `Session` setting, which the CLI keeps at its own values.
- **Start** (`start_endpoint`, an operation):
  1. `check_endpoint` (read). The endpoint must be stored (`ENDPOINT_NOT_FOUND`) and not already starting or served (`ENDPOINT_ACTIVE`); admission also requires its profile's binding (`PROFILE_NOT_BOUND`).
  2. The same checks as `serve-endpoint` without `-recover`: the reservation authority and the controller key, the profile's current hold, which must agree with the binding and the trusted runtime; the helper that prepared it (`RequirePreparingHelper`); its prepared lease (`RequirePreparedLease`, a `LAB_BUSY` read again for up to 45 s); the endpoint route at that moment (`EndpointLive`). Each helper read has its own 30 s, as in the CLI.
  3. `listen` (read): the port is bound on 127.0.0.1, with the endpoint's derived credentials. A port already bound fails here.
  4. `listening`. The listener is pinned to that hold and generation; every CONNECT is minted, guarded and resolved as in `serve-endpoint`. A route that changes later refuses its CONNECTs until a new start; nothing recovers it.
- **Stop** (`stop_endpoint`): `stop_listener` (mutating) closes the port and ends its clients, waiting up to 10 s; past that the operation is `uncertain` with `STATE_UNCERTAIN`. An endpoint still starting is `ENDPOINT_ACTIVE`; a stopped one has nothing to do.
- **Registry** (`internal/desktop/endpoints.go`). The listeners live in `endpointRegistry`, with its own lock: no CONNECT and no status read waits for the operation gate. A listener that ends on its own (not by a stop) leaves a fault, shown until the next start. Client errors are logged as their code only.
- **Routes** (desktop only; the IPC allowlist names each one):
  - `GET /api/v1/endpoint-status`: `{observed_at, items, error_code}`, one item per stored endpoint: ID, name, profile, protocol, listen host (since Batch 3), port and state, plus the hold and start time while served, and an error code. `observed_at` is the routes snapshot's. It never carries credentials. An unreadable store answers `200` with `STATE_UNAVAILABLE` and only the endpoints starting or served, as they were when started, so they can still be seen and stopped.
  - `GET /api/v1/endpoints/{id}/credentials`: the endpoint's username and password, derived from the controller key (`control.LoadEndpointCredentials`), with `Cache-Control: no-store`. `404 ENDPOINT_NOT_FOUND`; `503 KEYS_UNAVAILABLE` when the key cannot be opened or used, or does not answer within 5 s (a request past the supervisor's 15 s would restart the controller and drop every listener).
  - `DELETE /api/v1/endpoints/{id}` is refused with `409 ENDPOINT_ACTIVE` while the endpoint starts or is served, and with `409 CONFLICT` while another process serves it (its serving lock, since the review of Batch 3). The check and the deletion run under the registry's lock, so no start claims the endpoint in between; a start that read it before the deletion fails when it reads it again.
- **States.** `stopped`; `starting`; `listening` (served, but the routes are unread, unknown or carry an error code); `ready` (served, and the route reads ready on the hold it started on); `degraded` (served, but the route is not ready on that hold); `faulted` (`ENDPOINT_FAILED`, the listener ended on its own). An endpoint deleted after a start claimed it (from outside the app: while it starts, or by editing `state.json`, since the store refuses to delete a served one) stays listed, with the name, protocol and port it was claimed with, as `starting` or `degraded` with `ENDPOINT_NOT_FOUND` until it is stopped: its CONNECTs are refused, its port stays bound.
- **Disconnect and unbind** refuse with `ENDPOINT_ACTIVE` while the app starts or serves an endpoint of the profile (in `Admit`, and again under the recovery lock).
- **The page** (`/endpoints`). A table of the endpoints with their profile, listen address, protocol, state and start time; Start (only while the profile's route reads ready), Stop, Credentials and Delete (only while stopped), and New endpoint (name, profile, protocol as radios, port 1024–65535). A served endpoint reads `ready` or `degraded` only while the routes are read (the same 90 s rule as the profiles), otherwise `listening`. An endpoint with its own error code reads its state whatever the routes say. Credentials are read only when their dialog opens, masked until shown, and dropped when it closes. Delete is disabled while an operation on that endpoint is queued or runs. An endpoint's last failed, uncertain or interrupted operation is noted in its row. The startup reads (see "State") wait for the endpoint view too. On the profiles page a profile with a served endpoint offers no Disconnect or Unbind, and says which endpoint to stop.
- **Limits:**
  - **Lifetime.** A listener lives in the controller. The app's exit, or a request the supervisor gives up on (15 s, a broken frame), kills the controller and every listener with it; since Batch 3 the next controller reports those endpoints `faulted` with `LISTENER_LOST`, and nothing starts again on its own.
  - **Recovery** is off by default; Batch 3 adds it per profile, enabled by the user (below).
  - **Not run** on a real runtime: the tests use a stand-in listener, and the moved serve path keeps the CLI's tests.

### WireGuard import (2026-12-04)

The user asked for the import from the app and chose its design: a new signed helper operation, and a native file picker in the Rust shell. A profile's WireGuard config can now be replaced from the Routing profiles page, without `vault-stage` in the runtime.

- **Where the config goes.** The Rust shell opens the picker, reads the file and sends it to the controller as `POST /operations` (`import_wireguard`, the config base64-encoded). The controller holds it in memory for that operation only, and `helperctl stage-config` takes it on stdin to the helper, which saves it encrypted in its vault. The invariant "no credentials or VPN private keys in control-plane state" holds:
  - the webview never sees the file: `import_wireguard_config` returns only the controller's reply (the operation) or nothing when the picker is cancelled;
  - the operation record, the history file, the logs, the errors and `helperctl`'s argv never carry it;
  - cleared after use: the file's bytes in Rust, the controller's IPC line (its buffer is allocated at full size, so it never regrows and leaves copies), the request body, the decoded config, the `helperctl` payload and the helper's decoded request. Not cleared: the base64 request the Rust supervisor encodes and writes, the copies Go's JSON decoders, `io.ReadAll`, `os/exec` and the helper's frame reader make, and, for a request line over about 16 KiB, the part `bufio.Scanner` read before moving the line to the front of its buffer; they stay in memory until it is reused (logged in `docs/NEXT_MILESTONES.md`);
  - nothing is cached for a retry: an interrupted import is gone, and the user picks the file again.
- **Rust** (`src-tauri/src/wireguard_import.rs`, `tauri-plugin-dialog`). The command checks the window and the two IDs, then, off the main thread, picks one `.conf`, refuses anything but a regular file before opening it, so a FIFO cannot hang it (`CONFIG_UNREADABLE`), an empty one (`CONFIG_EMPTY`) and one over 16 KiB (`CONFIG_TOO_LARGE`), and sends the request through the supervisor like any other, under its 15 s. The webview gets no dialog or file permission; `capabilities/default.json` is unchanged.
- **Limits.** The helper takes at most 16 KiB (`MaxStagedConfigBytes`, `control.MaxWireGuardConfigBytes`). Base64 makes that 21.8 KiB; the operation handler reads at most 24 KiB and the IPC frame stays under its 32 KiB (`TestLargestImportFitsTheLimits`, and the Rust `carries_the_largest_import` through the real sidecar).
- **Operation** (`ImportConfig`):
  - **Admission:** the profile exists, the runtime is trusted, a bound profile names its own runtime (`OWNERSHIP_MISMATCH`), and none of its endpoints is served (`ENDPOINT_ACTIVE`).
  - **`validate`:** the profile still exists (`PROFILE_NOT_FOUND`), the runtime reached is the trusted one and its helper key the pinned one (`RUNTIME_UNTRUSTED`), its helper speaks interface 2 (`control.LabStageConfigInterface`, otherwise `HELPER_INCOMPATIBLE`; the app's own level, `LabHelperInterface`, stays 1, so connects keep working on older helpers) and the journal has no hold for the profile (`EGRESS_RESERVATION_HELD`).
  - **`stage_config`** (mutating): `labops.StageConfig` takes the profile's binding lock, checks the helper key, refuses a binding to another runtime and a lab of the current helper (`LAB_EXISTS`), signs `StageWireGuardConfigV1` over the config's SHA-256 and sends it. `CONFIG_INVALID` and the other definite refusals are `failed`; `RUNTIME_UNAVAILABLE` and `INTERNAL` are `uncertain`, since the stage may have been saved.
  - The operation records the new stage ID. The import binds nothing: the stage lives in that runtime's vault, and a connect on another runtime uses that runtime's stage.
- **Helper.** See "Managed WireGuard vault" in `docs/PRIVILEGED-HELPER.md`: the helper checks the digest, then the profile's guard and that it owns no lab, and only then consumes the capability; a refused config answers `CONFIG_INVALID` with a fixed message. An older helper refuses the request frame, and an older `helperctl` answers with its usage; both read as `OPERATION_DISABLED`. Using it needs the runtime reinstalled with this build (interface 2).
- **Screen.** A disconnected profile offers **Import config** next to Connect, on the runtime Connect would use; it is disabled while an endpoint of the profile is served. A dialog says what happens before the picker opens. Mutations stay locked while the picker is open. The result shows as the profile's last operation, and a refused file as the action's error.

### Proxy integration, Batch 3 (2026-12-04)

The user's Batch 3 plan, after a review that found no traffic leak and no break of the reservation invariant. It closes five findings and finishes the endpoint work in one batch. Nothing here has run on a real runtime; the plan's ten acceptance runs wait for the user's go-ahead.

- **Findings closed:**
  - P1, an unprotected profile delete: now the `delete_profile` operation.
  - P1, no automatic recovery in the app: a supervisor per profile, opt-in.
  - P2, a CLI rotation while the app serves: rotation is refused while any process serves the endpoint.
  - P2, a restart losing every listener: still true, but now reported as `LISTENER_LOST`, never as recovered.
  - P3, committed `.pyc` files: untracked, ignored, and CI runs `python3 -I -B`.
- **Profile delete** (`delete_profile`):
  - The IPC allowlist no longer has `DELETE /profiles/{id}`.
  - The HTTP API's `DELETE` goes through `labops.ProfileDeleter`, which runs the same checks; without it, the handler answers `409 PROFILE_DELETE_UNAVAILABLE`.
  - Admission order: the profile exists (`PROFILE_NOT_FOUND`), has no endpoint (`PROFILE_HAS_ENDPOINTS`), none starting or served (`ENDPOINT_ACTIVE`), and no binding (`PROFILE_BOUND`).
  - The run: `check_profile`, then `labops.Session.DeleteProfile`, which holds the profile's recovery lock (`PROFILE_SUPERVISED` while the CLI's `serve-endpoint -recover` has it) and its binding lock.
  - Under both locks it reads the binding again and the journal's holds (`EGRESS_RESERVATION_HELD`), then runs `delete_profile` (mutating, last): the store's delete and the policy's removal.
  - Decisions:
    - No binding means no lab. `create-lab` binds before it creates, and `newLab` now reads the profile under the binding lock, so a delete either comes first or finds the binding.
    - A reservation authority that was never provisioned (neither file exists) holds nothing, so the journal is not read.
  - A WireGuard stage of the deleted profile stays in the helper's vault, since no helper operation deletes a stage (`docs/NEXT_MILESTONES.md`).
- **Credentials:**
  - **Rotation** is the `rotate_credentials` operation, only while the endpoint is stopped. Admission and the run both refuse a served endpoint with `ENDPOINT_ACTIVE`.
  - The key is read before the mutating step, so a missing key is a definite `KEYS_UNAVAILABLE`. A failed signature writes nothing anyway, since the nonce is written only after the derivation.
  - **The serving lock.** A listener holds `endpoint-serving/<id>.lock` in the data directory for as long as it serves; both the app and the CLI's `serve-endpoint` take it. A rotation takes the same lock, from the app or from `rotate-endpoint-credentials`.
  - While any process serves the endpoint, its credentials cannot change (`ErrEndpointServed`), a second listener for it is refused, and the store does not delete it.
- **Recovery policy:**
  - One per profile, in `profile-recovery.json`: `{version: 1, profiles: {id: {enabled, same_ip, max_attempts}}}`. `state.json` stays as older controllers and the CLI read it.
  - The default is off, same IP, 3 attempts; the user turns it on. Attempts range from 1 to 20 over the supervisor's life. The window field (`json:"-"`) is never stored and stays 0.
  - `GET /api/v1/recovery-policies` lists every profile's policy.
  - `PUT /api/v1/profiles/{id}/recovery` takes exactly the three fields. It answers `404` for an unknown profile, and `409 ENDPOINT_ACTIVE` while an endpoint of the profile is served, because a supervisor keeps the policy it started with.
  - An unreadable file is `503 RECOVERY_POLICY_UNAVAILABLE` and refuses every start. Policies of deleted profiles are dropped.
- **The recovery supervisor:**
  - **Where the code lives.**
    - In `internal/labops`: `recovery.go` (`Recovery`, `WatchRoute`, `RecoveredEndpoint`, the release and the attempts) and `recovery_policy.go` (`RecoveryPolicy`, `RecoveryBudget`).
    - The lab CLI's `recover.go` is wrappers over these, so `serve-endpoint -recover` behaves as before.
    - In `internal/desktop`: `recovery.go` and `recovery_policies.go`.
  - **One per profile.** It starts with the profile's first endpoint when its policy is enabled, and holds `recover-<id>.lock` in the reservation root, the CLI's lock. With the policy off there is no supervisor, and an endpoint stays pinned to its hold as before.
  - **Routes.** All of a profile's listeners read one `profileRoutes`: an `atomic.Pointer` to an immutable set, with `Suspend`, `Route(endpointID)` and `Publish`, which copies the map. A client keeps the route it found when it connected. With the set suspended, a new client is refused.
    - Each route counts its clients (`labops.RouteClients`). A client joins the route it read; a suspend closes every route of the set under the registry lock, so a client that read a route just before the suspend and joins after it is refused, and every client the drain sees is counted.
  - **Order:**
    1. The helper confirms a faulted lab; the route is read every 5 s.
    2. Suspend the set and close its routes to new clients.
    3. Check the budget (`RECOVERY_EXHAUSTED`).
    4. Drain: end every client of the faulted routes (their streams are already closed by the helper), then wait up to 10 s for them to go.
    5. Release the old hold: its generation retires.
    6. Attempts. Each one takes the binding lock and checks that every served endpoint is still stored and unchanged. It then creates the lab, connects the tunnel, probes and checks the same IP if required, reserves, and confirms the lease. Finally every served endpoint is verified again on the new hold (`RecoveredEndpoint`).
    7. Publish, only once all are verified. If one fails, none is published, the recovery stops, and every listener of the profile ends with the code.
  - **Stops.** A release that is unconfirmed or has unknown ownership stops the recovery (`RECOVERY_STOPPED`, or the release's own code); a hold is never deleted by force. A route that can no longer be read ends the profile's listeners with `ROUTE_LOST`.
  - **Locking.**
    - The release and each attempt hold the operation gate; the backoff (30 s, doubling to 5 min) and the drain do not.
    - A user's operation is still admitted, and waits on the gate during a phase.
    - Connect is refused while the profile is served.
  - **Record.** A recovery is a tracked `recover_profile` operation, written to the history with the steps `release`, `attempt` and `publish_routes`. A restart reads it as interrupted.
    - The release and each attempt run only once their step is written. A step that cannot be written ends the recovery before it changes anything (`OPERATION_STORE_UNAVAILABLE`, `failed`), and the profile's endpoints end with that code. A lost write of `publish_routes` or of the outcome is logged, as for the user's operations.
  - **Stopping.** Stopping the profile's last endpoint ends the supervisor, and the stop waits for it (`STATE_UNCERTAIN` after 10 s).
    - A stop takes effect before its operation waits for the gate: its endpoints read `stopping`, refuse new clients and end their clients at once (`SignalStop`, called by the operation's worker before the gate). The profile's last listener to leave cancels its supervisor, so a recovery phase holding the gate ends and frees it; the rest of the stop (waiting for the listeners and the supervisor, the record) runs under the gate. The registry remembers the profile of an endpoint whose listener ended, so the stop still waits for that supervisor.
    - A cancelled phase cancels the helper call in flight: the release, a lab's creation or deletion, the tunnel's connection, the probe or the reserve. A killed `helperctl` may have committed, so a stop during a phase can leave a hold whose release or reservation is unknown, or a lab, until the routes are read again and the user acts (Disconnect). The recovery reads `interrupted`. Before this fix only a listener ending on its own mid-phase did this; now any stop of the profile's last endpoint during a phase does. The user chose to keep this (2026-12-04); on Lima, a stop during an attempt left its lab with no hold and a stop at the release left the faulted hold and lab, and Disconnect cleaned up both.
    - A stop that leaves other endpoints of the profile served does not cancel the recovery; its operation completes once the gate is free.
    - The registry keeps every running supervisor, so a stop also waits for one whose profile already left, as when the profile's last listener is ending on its own at the time of the stop. A listener that ended before any stop leaves its supervisor ending in the background; a later stop of its endpoint still waits for it, since the registry remembers the profile.
    - A recovery that ends the profile releases `recover-<id>.lock` while it still holds the gate, so the next gated operation finds the lock free.
    - A listener reads `stopping` from the moment its `Serve` returns until it has left its profile and the restart record.
  - **New states and codes.** The endpoint states `recovering` and `stopping`, and the codes `PROFILE_RECOVERING`, `RECOVERY_EXHAUSTED`, `RECOVERY_STOPPED` and `ROUTE_LOST`.
- **After a restart.**
  - `served-endpoints.json` names the endpoints this controller serves. An endpoint is written there before its port binds and removed when its listener ends.
  - The next controller reports what is left as `faulted` with `LISTENER_LOST` and clears the record. It never starts a listener again.
  - An unreadable record is cleared at startup, with the error logged. A record that cannot be written refuses the start (`OPERATION_STORE_UNAVAILABLE`).
- **Start and stop every endpoint of a profile:**
  - `start_profile_endpoints` starts the stopped endpoints in ID order, each as `start_endpoint` would. It stops at the first failure, and the endpoints already started stay served. Admission needs a binding and at least one stopped endpoint.
  - `stop_profile_endpoints` asks every served endpoint of the profile to stop at once, then waits for them together, up to 10 s in all; a slow listener never keeps the others serving. A late one is `STATE_UNCERTAIN` naming it, which wins over a starting one (`ENDPOINT_ACTIVE`). The last listener to leave ends the supervisor. A profile ended by its recovery stops its listeners the same way.
  - Every operation with an endpoint ID, and these two, stays in memory: a controller from before them reads the history strictly and would refuse `endpoint_id`. What a listener operation changes ends with the process. A rotation changes the credentials on disk, so a crash during one is not reported after a restart (open item).
- **Connection check** (`check_connection`):
  - The request carries `check_url`: HTTPS, at most 2048 bytes, no user info or fragment. The app's `apiConfig.connectionCheckUrl` is `https://api4.ipify.org/`. ident.me and the probe addresses cannot be used, because the proxy refuses them.
  - The controller sends a `GET` through the endpoint's own listener, with its credentials, as a client would. The transport dials only the endpoint's `listen_host:port` (always `127.0.0.1`), verifies the certificate against the system's roots, and gives up after 30 s.
  - The answer must be at most 64 bytes, one IPv4 address, equal to the hold's address. A different address is `EGRESS_MISMATCH`; any other failure is `CONNECTION_CHECK_FAILED`. Checking a stopped endpoint is `ENDPOINT_NOT_SERVED`, and checking a recovering one is `PROFILE_RECOVERING`.
  - On success the in-memory operation records `egress_ip`.
- **Metrics.** Each listener counts its active connections and the connections it accepted, and its failures: a full queue, a slot timeout, or a client error.
  - It also counts the bytes sent and received on every stream it opened, DNS streams included.
  - `endpoint-status` shows them as `metrics` while the endpoint is served. They start from zero with each start.
- **Listen address.** `endpoint-status` carries `listen_host` for every endpoint, served or stopped, so the Endpoints view and the proxy URL show the stored address and never assume one.
- **Constants.**
  - Go (`internal/control/store.go`): `ProxyProtocolSOCKS5`, `ProxyProtocolHTTPConnect`, `ValidProxyProtocol`, `EndpointListenHost`, `EndpointDraft`, `ProfileUnconfigured`, `MinProxyPort`/`MaxProxyPort` and the name length bounds. The store, its validation, the signers, the listener, the lab CLI and the connection check use them. `internal/desktop/runtime.go` names the observed runtime statuses (`RuntimeOnline` and the rest), which the routes refresh switches on. The HTTP API's error codes (`CodeBadJSON`, `CodeRuntimeStateUnavailable` and the rest) are one block in `internal/control/api.go`. A timing is a named field set once in its constructor (`stopWait`, `drainWait`…) or a named constant (`gatePoll`, `drainPoll`).
  - App: every value the controller sends or accepts is a named object with its derived list and type, in `src/lib/types` (`operationKind`, `operationStatus`, `endpointState`, `proxyProtocol`, `proxyUrlSchemes`, `routeState`, `labState`, `observedStatus`, `runtimeProvider`, `nameLengthRange`, `defaultRecoveryPolicy`), `api/errors.ts` (`controllerErrorCodes`) and `api/transport/types.ts` (`httpMethod`). Timings stay in `api/config.ts`; a component's own UI timing or size is a named constant in it (`copiedMs`, `bytesPerUnit`).
  - Rust: `controller.rs` names the sidecar, its `-desktop` flag, the IPC version and the main window's label (`MAIN_WINDOW`, shared with the import command); `wireguard_import.rs` names the operation it sends and the ID formats it accepts.
- **No system-wide proxy.** The app never changes the system's proxy settings. The credentials dialog shows the protocol and a proxy URL, masked until shown, which a client can be given. For SOCKS5 the URL is `socks5h://`, so a client resolves names through the proxy (as the README says), not through its own DNS.
- **Screens:**
  - **Profiles:**
    - Delete, with a confirmation. It is enabled only once the bindings and endpoints are read, while the profile is unbound, has no endpoint, and no lab or hold is seen for it. An unread route, as with no reservation authority, is left to the controller's checks.
    - The number of served endpoints, and the recovery policy.
    - Start endpoints (route ready, some stopped) and Stop endpoints.
    - A Recovery dialog: checkboxes in a fieldset and an attempts field, locked while an endpoint is served.
    - A banner while the profile recovers: from the moment its endpoints read `recovering`, before the `recover_profile` operation exists. A recovery takes no active slot. While it runs, only the profile's starts are disabled. When it ends, every mutation waits for routes read after it, as after any operation.
  - **Endpoints:**
    - A Traffic column.
    - Check connection, only on a `ready` endpoint. The exit IP is noted after a successful check, until the endpoint is started again or its profile recovers.
    - Rotate in the credentials dialog, only while stopped, with a confirmation.

### Observability and diagnostics, Batch 4 (2026-12-04)

The user's Batch 4 plan. It starts with the open items of the Batch 3 review, then adds the overview, topology, traffic, address and log screens. No new route calls a helper: each answers from the controller's memory, and the endpoint store as `endpoint-status` reads it. There is no HTTP or WebSocket server and no database. Nothing here has run on a real runtime; the plan's validation runs wait for the user's go-ahead.

- **Batch 3 items closed:**
  - Connect and a WireGuard import now hold `recover-<id>.lock` for the whole operation, as a recovery does, instead of checking it once. A profile that a `serve-endpoint -recover` supervises, or with an endpoint served, is refused with `ENDPOINT_ACTIVE`.
  - A connection check runs through a SOCKS5 endpoint in the tests too, and the proxy's byte counters are tested for direction: bytes a client writes count as sent, bytes read from the tunnel as received.
- **Routes,** all `GET` over the private IPC, each in the allowlist with its exact query:
  - `/api/v1/metrics`: each served listener's last sample and its rate since the one before, and the totals.
  - `/api/v1/metrics/history?range=live|hour|day` (default `live`): the listeners' series in the range, at most 32 (live ones first, then the most recently ended), with `omitted` counting the rest. A sample in a series does not repeat the listener's ID.
  - `/api/v1/events?after=<id>` (default `0`): the events after that ID, oldest first.
  - `/api/v1/dashboard`, `/api/v1/topology`, `/api/v1/ip-status`, `/api/v1/diagnostics`.
  - A bad `range` or `after` answers `400 INVALID_REQUEST`.
- **Listeners and samples:**
  - Each start of an endpoint gets a `listener_id` (`lst_` and 16 hex digits), shown in `endpoint-status`. A restarted endpoint is a new listener, so its counters start a new series and never read as a drop or a spike.
  - The collector (`internal/desktop/telemetry`) reads the registry's in-memory counters under the registry's lock, with no helper call, and stamps each round with its own `sampled_at`. The next round starts a second after a round ends, so a round delayed by the lock is never followed at once. The routes snapshot's `observed_at` is never a traffic time.
  - A listener keeps the runtime it started on, and its end names the hold of its last route, so a listener whose route has already gone is still read with its runtime.
  - A rate needs two samples of the same listener, time between them, and no counter that went down (`telemetry.Between`, as the app's `calculateRate`).
  - Kept per listener: 180 samples a second apart (3 min) and one a minute for 24 h. An ended listener's series stays for 24 h, at most 24 of them. Totals add the last sample of every ended listener, so bytes after its last sample are not counted.
  - Ranges: `live` is 3 min with a sample every 2 s, `hour` 1 h a minute apart, `day` 24 h every 15 min. Samples are picked by wall-clock slot, so every series has the same rounds. Each series also keeps its first and last samples in the range, so a listener that ran between two slots still counts, and a chart reaches the live counters.
  - Download is the bytes read from the tunnel, upload the bytes a client sent. The counters include DNS streams and no WireGuard overhead: they are the proxy's traffic, never the network card's or the VPN's.
- **Events:**
  - `{id, timestamp, level, code, profile_id, runtime_id, endpoint_id, operation_id, reservation_id, error_code}`. The plan had no `error_code`; it was added, so a failure says why.
  - Levels `info`, `warning`, `error`. Codes: `controller.started`; `operation.<kind>.<status>` when an operation runs and when it ends; `runtime.<status>` and `route.<state>` on a change since the last read that could read the state file, so a failed read never repeats every route; `reservation.added|removed` between two snapshots that both read the journal; `endpoint.started|stopped|failed|lost`; `recovery.route_faulted|route_replaced|route_lost|stopped|exhausted`.
  - An event names resources by ID only: never a key, password, WireGuard config, capability, URL or anything a client sent.
  - A ring of 1000 in memory, so a read of all of them, each field at its largest, stays under the IPC's 1 MiB (447 KB in the test). IDs are a sequence within one controller, which `boot_id` names; `truncated` says events after `after` were dropped. Its lock is a leaf, taken under the registry's and the manager's.
- **Exit addresses** (`/ip-status`): each hold with its route state, lease and monitor, its endpoints and the last connection check. The history (500 entries, in memory) records holds as they appear and go, and each check's outcome; a mismatching address is not kept. The first snapshot that reads the journal adds the holds it finds; a release is timed when it is first seen.
- **Topology:** endpoint → profile → runtime → tunnel → exit address, from the bindings, the routes and the registry. Two profiles may share a runtime node, never an exit address node. A profile bound to a runtime the observer does not list gets a runtime node of its own: untrusted, or unknown until the runtimes are read. No node stands for an application, since nothing says which application uses an endpoint.
- **Overview** (`/dashboard`): counts of runtimes, profiles, tunnels, endpoints and exit addresses, each healthy or needing attention; the traffic totals; incidents from the same reads; the last 7 events.
- **Diagnostics:** the controller's version, Go version, OS, PID and start time; the runtimes; the routes' states and codes; whether the operation record is readable and an operation runs; the registry's counts; the collector's and the event log's state.
- **Screens** (Overview, Network Topology, Traffic Monitor, IP Intelligence, Activity & Logs, and the diagnostics panel):
  - A screen claims nothing it did not read. "No items" shows only after a read that succeeded with none; after a failed read the screen says when it last read (`Not read since …`), shows `—` where it never read, and never labels the last counters as current.
  - With the routes old or unread, what came from them is not shown: a route's state, and an endpoint degraded by its route. An endpoint with its own error code (deleted while served) keeps its state; `TopologyNode` has no `error_code`, so the app looks it up in `endpoint-status`.
  - Bytes in a range: the counts between consecutive samples of each listener, plus the first sample of a listener that started inside the range, since its counters started at zero with it. A deleted endpoint is named so only when the endpoint list was read.
  - Charts do not join two samples further apart than 2.5 times the larger of the slot and the 5 s slow poll; a lone sample is a dot. A range switch makes one history read, and returning to a range shows the loading state, not the earlier visit's chart. Overview and Traffic share one live read; moving from one to the other keeps the live series rather than reading the seed (`/metrics/history?range=live`, about 350 KB) again.
  - Activity: what was expanded belongs to the controller's boot ID, so a restart collapses it; events before today show their date.
- **Reply size:** the IPC refuses a body over 1 MiB (`IPC_REPLY_TOO_LARGE`), so the history and the events are bounded below it: tests build the largest of each (every counter and ID at its largest) and check it fits.
- **Limits:** everything here is lost when the controller restarts. Persistent logs, when they come, need retention and rotation.

### Shared egress reservation authority (Step 31B)

The unique-IP invariant needs one authority across runtimes: two Linux runtimes, each with its own helper, can see the same exit address and both produce a local candidate (`docs/PRIVILEGED-HELPER.md`, "Egress candidates"). The controller holds that authority's core, an in-process registry in `internal/control`:

- A reservation owner is one managed tunnel's lifetime: profile, runtime, helper epoch, namespace and tunnel generation.
- A candidate is admitted only when the helper's receipt agrees with the trusted runtime and its pinned key, the strict profile and its configured lab, the original V2 probe (generation, nonce, observation time and the unanimously verified address) and both capabilities this controller issued, whose signatures are checked against the pinned public key. The admission deadline never extends the helper's evidence: it is the earlier of 60 s after the probe was sent and the helper's deadline minus 5 s.
- Four indexes (owner, public IPv4, profile and reservation ID) change together; validation, the collision checks and publication run under one mutex, so requests through one registry instance never hold the same address twice, and an existing hold is never overwritten or evicted.
- Several holds may share a runtime and a helper epoch (Step 41), but two holds of one runtime never share a namespace, and two of one helper epoch never share a tunnel generation. Journal replay applies the same check, so a journal holding such a pair is corrupt.
- Expiry ends eligibility for activation, not the hold: an address is released only once a confirmed retirement of its owner's generation is committed to the journal (Step 31D.3d.1).

The registry alone is in memory and coordinates one process; Step 31C puts it behind a durable journal shared by controller processes. The signed reservation workflow (Step 31D.1) and the provisioned authority with its CLI commands (Step 31D.2) build on it; the HTTP API does not reach it. Lease preparation (Steps 31D.3a and 31D.3b) and the helper's generation-bound revocation (Step 31D.3c) build on it too; the controller's revocation and release (Step 31D.3d), the collision and race tests (Steps 31E.1 and 31E.2) and the reboot-bound recovery (Step 31E.3) followed; no application traffic is allowed.

### Durable reservation authority (Step 31C)

The controller keeps exclusive IPv4 ownership in an append-only journal, `egress-reservations.journal` (`internal/control/reservation_journal.go`), which production code reaches only through the provisioned authority (Step 31D.2). Every participating controller process must use the same journal on a trusted local filesystem (NTFS, APFS, ext4), not on OneDrive, a network share or a filesystem whose locking and flush semantics are unverified.

- An OS lock on the journal itself serializes processes: `LockFileEx` on Windows, `flock` on Linux and macOS. Every write takes it exclusively; since Step 35 a read (opening the authority, listing, a lookup, a preflight) takes it shared, so readers never block each other but never overlap a write. A held lock fails at once as busy, with no retry. Other platforms have no authority and no mutex-only fallback. `flock` is advisory: it binds controllers that follow the protocol, not an administrator or a process that edits or replaces the file outside it. Renaming the journal during a transaction can split the authority on Linux and macOS; Windows refuses the rename while the journal is open.
- One transaction holds the lock while it loads and validates the whole journal, rebuilds the four ownership indexes, admits the candidate and checks collisions (Step 31B), appends one record and flushes it. No registry is cached between writes. Inspection (a list, a lookup, which every proxied CONNECT makes) takes the same lock, flushes and reads the whole journal each time, and since 2026-12-05 reuses the holds parsed from bytes with the same SHA-256, per journal and authority: parsing every frame again took 3 ms at 16 holds and 360 ms at 4096.
- A record is a length prefix, canonical JSON (at most 8 KiB, exactly the writer's bytes) and a SHA-256 digest chained to the previous record, starting from the header's digest. A damaged or partial frame, a non-canonical payload, an invalid record or duplicate ownership invalidates the whole journal: allocation and inspection fail, and no partial list is returned.
- Normal operation never creates a missing journal, truncates or repairs a damaged one, or drops a hold; an empty file is corrupt. Provisioning is a separate, explicit step (`init-reservations`, Step 31D.2), because a missing journal is no proof that nothing was ever reserved.
- A reservation is returned only after its record and, on Linux and macOS, the journal's directory entry are flushed. If eligibility ends during the flush, the hold stays and no grant is returned. A failure after the write began is uncertain: the caller must inspect durable state, not retry with a new capability. Every transaction, inspection included, flushes the journal before reading it, so a complete record left by a writer that died before its own flush is made durable instead of being reported from the cache.
- Holds survive the process: an exit releases the lock, not the ownership. A record read back is a recovered hold; its timestamps lost the monotonic reading, so it keeps its address but is never eligible for activation. Expiry does not release an address either.

The checksum chain detects corruption, not deliberate rewriting or a rollback to an earlier complete prefix. The authority does not coordinate separate data directories or hosts, and Windows has no directory flush. Locking and recovery are tested with real child processes on Windows and Linux; macOS runs the same tests in CI. Revocation (Step 31D.3c) and the release journal (Step 31D.3d.1) exist, the release command (Step 31D.3d.2) is pending; no application traffic is allowed.

### Signed reservation orchestration (Step 31D.1)

`ReserveVerifiedEgress` (`internal/control/egress_reservation_flow.go`) runs one complete reservation attempt through the trusted runtime transport, from a context the caller assembles from trusted controller state and the runtime in use, never from a request body. The transport must belong to the same provider target as that trusted runtime, as the CLI's `currentRuntime` ensures; the workflow cannot check it, because the receipt carries no helper signature.

1. Preflight: the journal must exist and be healthy, the profile must hold no reservation and the registry must have room. This only rejects early, before any runtime call or signature; the lock is released again, and the durable transaction decides uniqueness.
2. It discovers the current tunnel generation, signs one `PermitMultiProbeV2` capability and validates the returned observation.
3. It signs one `ReserveEgressCandidateV1` capability for exactly that attempt; the signer needs the original probe capability and the validated observation, not just a generation. Each capability is checked again right before it is submitted, since the key store (DPAPI, Keychain) can be slow, and a candidate request that is no longer fresh for the evidence is not submitted.
4. The candidate receipt is checked against both controller-issued capabilities and the original verified public IPv4. The internal admission is built from this operation's own observations only, and the durable authority reloads its journal under the exclusive OS lock for the final admission and uniqueness checks.

No journal lock is held during network operations, and a failed phase stops every later one. A failed global reservation does not restore consumed helper evidence, and a lost candidate response is an uncertain outcome. Nothing is retried, falls back, activates or releases. A cancellation up to the journal append leaves nothing durable; after the commit, cancellation or expiry keeps the hold and returns no grant. Collisions do not disconnect the tunnel: cleanup needs the right owner and generation and belongs to the lease lifecycle. A durable reservation remains an exclusive address hold, not an active lease. Step 31D.2 makes it a method of the provisioned authority and runs it from the CLI; the workflow is tested with synthetic observations, real signatures and real journals.

### Reservation authority provisioning (Step 31D.2)

The reservation authority lives in a fixed per-user configuration directory, `os.UserConfigDir()` + `EgressLab` (`%APPDATA%\EgressLab` on Windows, `~/Library/Application Support/EgressLab` on macOS, `$XDG_CONFIG_HOME/EgressLab` or `~/.config/EgressLab` on Linux), independent of the `EGRESSLAB_DATA_DIR` override, the runtime and the profile; there is no flag for it. Another data directory (`EGRESSLAB_DATA_DIR`) never selects another authority, and one whose signing key differs from the authority's is refused; changing `APPDATA`, `HOME` or `XDG_CONFIG_HOME` does select another root, which is outside the supported setup.

- It is provisioned explicitly, once (`-approve init-reservations`). The immutable marker `reservation-authority.json` holds the authority's random ID, its canonical directory (symlinks resolved, later compared by directory identity rather than spelling) and the controller key fingerprint. It is written to a private temporary file, flushed and hard-linked into place exclusively, and the journal is then published the same way, so neither name ever shows an empty or partial file that a concurrent reader could lock and strand. The V2 journal header binds the journal to the marker with the SHA-256 digest of its canonical form.
- An existing marker or journal, even a broken symlink or the leftover of an interrupted initialization, prevents another initialization. Missing, mismatched, non-canonical or corrupted authority files block allocation and listing; nothing recreates, repairs or migrates them, and V1 journals are not migrated. A marker left by an interrupted initialization blocks the authority until a trusted recovery exists.
- Every operation re-reads the marker and keeps it locked together with the journal for its whole duration, compares it with the identity it opened, and requires the journal header, the controller key and every stored hold's key to agree. There is no key rotation and no migration.
- `init-reservations` and `list-reservations` are local and never reach a runtime. `-approve reserve-egress PROFILE_ID NAMESPACE` opens the authority first, then checks the trusted runtime, the profile's binding and the helper's configured lab, and runs one signed verification, candidate consumption and durable commit (Step 31D.1), followed since Step 31D.3b by the signed lease preparation; it takes no address, path or override arguments. Errors map to stable controller codes (`RESERVATION_AUTHORITY_UNAVAILABLE`, `RESERVATION_BUSY`, `EGRESS_IP_COLLISION`, `EGRESS_RESERVATION_HELD` and others); an uncertain or committed-expired outcome, or a receipt that could not be written after the commit, stays `STATE_UNCERTAIN`.
- A reservation does not activate a lease, a proxy endpoint or application networking, and changes no profile, endpoint or binding; its output says `activation_allowed: false` and `network_ready: false`.

The authority covers cooperating controller processes of one OS user that share the configuration root on a supported local filesystem; the deletion or rollback of all authority files is outside the guarantee boundary. No hold is released yet: a real `reserve-egress` keeps its address for good until `release-egress` (Step 31D.3d.2) releases it. Key rotation and authority migration remain pending.

### Prepared egress leases (Step 31D.3a)

A durable reservation is exclusive address ownership at the controller. A prepared lease is a helper-owned authorization record that binds that reservation to one verified tunnel generation: `PrepareEgressLeaseV1` names the authority and reservation IDs, and the helper requires everything else (profile, runtime, namespace, generation, pin, address, evidence and candidate nonces) to equal its own candidate, which it consumes once.

- Neither state authorizes application networking. An active lease also needs continuous monitoring, the kill-switch and data-plane enforcement (later steps).
- The prepared lease is single-use and keeps the original evidence deadline; it never refreshes itself, changes the address or moves to another generation.
- The helper cannot read the controller's journal, so the controller must sign a preparation only after its durable commit (Step 31D.3b), within the same approved operation; a reservation read back from disk is not fresh evidence.
- The controller must never release durable ownership because a prepared lease expired or disappeared from helper memory. The helper's revocation (Step 31D.3c) retires the generation, so stale signed operations cannot recreate authorization; release (Step 31D.3d) must rely on it.

### Controller lease preparation (Step 31D.3b)

`ReservationAuthority.ReserveAndPrepareEgress` completes verification, candidate consumption, the durable reservation and the signed lease preparation (`PrepareEgressLeaseV1`) in one approved operation; `reserve-egress` uses it and answers `"state": "prepared"` only after a matching receipt.

- The signing gate requires both the fresh in-process hold this operation committed and its matching record in the authority's journal. A reservation recovered from storage never authorizes a preparation, and nothing signs one for a reservation ID from the CLI or an API.
- The preparation is signed and sent only with at least 5 s of eligibility left, on top of the clock-skew margin, so the helper's tunnel verification cannot run into the evidence deadline and fault the lab.
- The helper's receipt must match the signed capability and the durable hold, the original evidence timestamps and the key fingerprint included, which the signed intent does not carry.
- Any failure after the durable commit, whether signing, expiry, a refusal, a lost response or a mismatched receipt, keeps the address held and returns `EGRESS_PREPARATION_UNCONFIRMED`. That does not prove the helper made no prepared lease. Nothing is retried, released or activated.

Application networking stays disabled. A cooperating controller can release the hold between the journal check and the submission only through `release-egress`, which revokes the generation first (Step 31D.3d.2): a preparation that arrives later finds no candidate.

### Generation retirement (Step 31D.3c)

Durable address ownership must outlive the invalidation of local authorization and an uncertain cleanup.

- A reservation may be released only through an authority transaction (Step 31D.3d.1) backed by a confirmed retirement of its exact managed tunnel generation: the helper's `RevokeEgressLeaseV1` receipt, checked against the authority, reservation, runtime, helper epoch and the signed revocation attempt, never a receipt a user supplies.
- Expiry, a missing prepared lease and a controller process exit are not release proofs.
- The retirement records live in one helper epoch and do not authorize a release after an unverified runtime recovery.

### Durable release journal (Step 31D.3d.1)

The authority's append-only journal records releases as well as holds, on the same frames and checksum chain; a hold record is unchanged, a release record is `{"type":"release", "receipt":…, "released_at":…}` with the helper's retirement receipt and no key or reusable authorization.

- A release needs trusted, generation-bound retirement evidence for the exact current hold (`docs/PRIVILEGED-HELPER.md`, "Durable release admission").
- The release transaction reloads and validates the whole journal under its exclusive OS lock, compares the hold, checks the evidence, applies the release to the private replayed state and appends and flushes one release frame. The lock is never held while a helper cleans up. A failure after the write began is uncertain, as for a hold.
- Only a durable release frame removes active ownership. Replay applies the frames in order; a release that names no current hold, another authority, generation or helper epoch, or the same hold twice, is corruption, as is any unknown record type, and V1 journals cannot carry releases.
- Every reservation ID and owner ever held stays known after its release, so stale authorization cannot resurrect a released generation: a retired owner cannot reserve again, and a late release of an old hold cannot touch a later owner of the same address. A new generation of the same profile can.
- At most 1024 holds are active and 4096 reservations exist in a journal's history, with room reserved for one release frame per historical hold (at most 8192 frames): a full history refuses new holds, already in the preflight, never a release.
- Existing V2 journals stay readable; a controller older than this step refuses a journal with a release record, so do not downgrade after the first release.

Journal compaction, migrating an authority between hosts (a Windows authority is not a macOS one) and recovery after lost helper retirement records remain pending; the release command came in Step 31D.3d.2, and no application traffic is allowed.

### Controller release integration (Step 31D.3d.2)

`release-egress RESERVATION_ID` needs operator approval and nothing but the ID. The controller loads the exact current hold and requires its original trusted runtime, helper epoch and pinned controller key; it signs one `RevokeEgressLeaseV1` and validates the trusted runtime's retirement receipt, then commits the release, reloading the journal under its exclusive lock before appending and flushing the release frame. No lock is held while the helper cleans up.

- Release depends on neither fresh probe evidence nor a surviving profile binding or lab.
- An uncertain revocation keeps durable ownership; an uncertain persistence outcome requires inspecting the journal.
- No automatic retry, forced release or fallback to an unsigned disconnect exists. A hold whose helper crashed is released only by the reboot-bound recovery below; one whose helper restarted within the same kernel boot, or whose generation the backend contradicted, cannot be released by any command.
- Application networking remains disabled.

The whole lifecycle (reserve, prepare, revoke, release, reconnect, reserve the same address again) ran on Lima against the real WireGuard tunnel in Step 31D.3e (`docs/DEV-LINUX-VM.md`). Step 31E.1 ran it on two Lima runtimes sharing the controller key and the authority: the second runtime's reservation of an address the first one held answered `EGRESS_IP_COLLISION` with the journal unchanged, and succeeded once the first runtime released it.

### Cross-process authority races (Step 31E.2)

The provisioned V2 authority is exercised through independent operating-system processes (`internal/control/reservation_authority_process_test.go`): concurrent reservations of one address, a release against a reservation of the same address, and a duplicate release of one hold. Each child process opens the authority and builds its complete admission (real signatures, a synthetic receipt, no network cleanup) before a process barrier releases all of them together, so the transactions meet at the journal lock, not at a mutex in shared memory.

- The authority never grants overlapping ownership of an address and never releases a hold twice, and a stale release cannot remove a later owner. Refusing a retired owner's new hold is covered in process by `reservation_release_test.go`.
- Lock contention is a valid fail-closed outcome: while another process holds the authority marker, the journal or both, a reservation, a release and a listing answer `ErrReservationBusy` at once; nothing waits or retries.
- A sequential case covers the ownership transfer that the barrier never produces: a new owner's reservation process, opened before another process commits the release, is granted afterwards (it reloads the journal), and the stale release is then refused.
- Synthetic same-address admissions exercise the durable transaction boundary independently of the VPN provider.

### Reboot-bound recovery foundation (Step 31E.3a)

A helper process restart does not prove that its managed kernel resources are gone. Persistent epoch witnesses record the Linux kernel boot to which each multi-probe helper lifetime belonged, in a root-owned, checksummed ledger in the managed vault, committed before the helper serves any request. A future recovery operation may use a trusted kernel reboot boundary to attest the retirement of an older generation.

- Missing witnesses, same-boot restarts and identity mismatches cannot authorize recovery.
- A witness authorizes nothing by itself; only the signed recovery below uses it.
- VM cloning, snapshot rollback and untrusted runtime administration are outside this recovery guarantee.

### Reboot-bound reservation recovery (Step 31E.3)

An explicitly approved `recover-egress` operation may release an orphaned reservation only after the trusted runtime confirms a kernel reboot. Recovery requires persistent witnesses for the original and current helper epochs, the same runtime identity and controller key, and distinct kernel boot IDs. The helper answers the signed `RecoverRetiredGenerationV1` with a receipt naming both boots; the existing durable release transaction validates and commits it, and journal replay checks it again.

- Same-boot restarts, missing witnesses, invalid identities and uncertain persistence fail closed.
- Normal revocation remains bound to the original helper epoch. Recovery is never an automatic fallback.
- A journal holding a recovery release cannot be read by a controller built before this step; all controllers sharing the authority are upgraded first.
- VM cloning, snapshot rollback and untrusted root administration are outside the guarantee.

Application networking remains disabled. The recovery ran on Lima through a real helper crash and guest reboot (`docs/DEV-LINUX-VM.md`).

### Continuous egress monitoring (Step 32)

The privileged helper periodically verifies the public IPv4 address of a prepared generation, about every 20 s, with the existing mandatory multi-source verification policy. A successful observation renews monitoring health, not the original preparation evidence.

- Address drift, invalid observations, generation changes and verification failures fault the tunnel and invalidate its local authorization.
- Durable ownership remains held until a confirmed release or reboot-bound recovery.
- Monitoring runs independently of the controller CLI and stops with the helper lifecycle; while a check runs, other lifecycle operations answer `LAB_BUSY`.

Application networking remains disabled. Polling does not guarantee instantaneous detection of public address changes.

### Kernel-timed traffic enforcement (Step 33)

Managed traffic windows require an exact prepared reservation, tunnel generation and fresh monitoring health. The namespace firewall permits only IPv4 TCP over the approved interface, with outbound sockets bound to a dedicated UID.

- Both directions depend on a kernel-expiring set (10 s). No unconditional established-connection permit survives the timeout, and only replies of connections the proxy permit admitted (a conntrack mark) come back.
- A window never runs past the monitor's renewal deadline and leaves time to close; a refusal before opening is retryable, any other failure faults the tunnel.
- Since Step 35, a monitor probe window can carry an overlay of the gate for the connections the gate already marked. Sealed rules come first, then the overlay, then the probe; the whole composite policy is verified. While streams run, the check is due as soon as no window may open any more.
- Traffic windows are not persisted as firewall baselines. Closing a window must restore and verify the sealed policy.
- The primitive itself is not exposed through IPC; only a proxy stream opens it (Step 34).

Application networking remains disabled until the supervised proxy runtime is implemented.

### SOCKS5 proxy runtime (Step 34)

A loopback SOCKS5 endpoint on the controller host carries IPv4 TCP streams through the prepared generation of one reservation. Every CONNECT is a signed `OpenProxyStreamV1` for one destination, accepted only by the helper epoch that prepared the reservation and only while its monitoring health is fresh.

- An unprivileged worker opens the socket inside the lab namespace and hands it to the helper (`SCM_RIGHTS`); the socket keeps the namespace's routes, firewall and the proxy user's UID, and no process stays in the namespace.
- The helper renews kernel-timed traffic windows for its streams, through the monitor's check interval. Since Step 35, while the monitor probes, an overlay of the gate keeps the established connections it marked, admitting no new connection. Faults, releases and new tunnels close the streams first.
- The SOCKS parser never dials; the runtime transport is framed in both directions, since the launcher carries no close signal of its own.
- Destinations:
  - In Step 34, IPv4 only.
  - Since Step 35, also domain names. They are resolved by DNS over HTTPS through the reservation's own signed streams, to Google Public DNS, with built-in roots. There is no host resolver, no cache and no fallback. An IPv4 address sent as a SOCKS5 name is dialed as an address, as in HTTP CONNECT (2026-12-04).
- One stream per runtime in Step 34; several since Step 35.

Application networking as a whole remains disabled.

### Endpoint-to-runtime integration (Step 35)

An explicitly approved `serve-endpoint` command resolves a stored SOCKS5 endpoint to its routing profile, trusted runtime and current durable reservation, with no runtime or reservation given by hand.

- The listener is pinned to the approved reservation and tunnel generation. For each new CONNECT, minting looks the pinned hold up in the journal once, under the shared read lock, after the helper call; the stored endpoint, the runtime binding and trust are then re-read, and the capability is sent only if they still agree. A released hold, or a later one for the same profile, is refused until a new approved start.
- Independent endpoints serve different trusted runtimes under one shared reservation authority.
- Several streams per runtime: the streams of a prepared reservation share one keeper in the helper, which chains the traffic windows while any stream or request remains and admits and dials new streams inside the open window, so a new stream never interrupts the others. At most 32 per helper, admitted and waiting together (eight until 2026-11-27); the listener serves as many clients at once. A stream lives at most 24 hours.
- The HTTP API cannot activate privileged networking: endpoint definitions stay separate from live network authorization, and its start still answers 409.

### Windows / macOS / Linux

The Go control plane can run natively on Windows and macOS.
The Linux network agent will later run in WSL2, a VM or on a Linux host. A running WSL2 process is not yet wired to the desktop shell. Since Step 37 the desktop shell starts its own controller (see "Desktop supervisor and private IPC").

### UX source

Prototype v1.1.1: palette #0B1018 / #101722 / #151E2B, Geist-like typography,
248px sidebar, resource tables and profile cards. UI is implemented afresh, and will evolve during development.
