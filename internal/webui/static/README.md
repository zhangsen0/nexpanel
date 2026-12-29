# NexPanel Web Shell — static assets & UI ABI 1

This directory contains the browser Shell for NexPanel. It is plain
HTML/CSS/JavaScript with **no build step, no CDN, no external fonts and no
third-party framework**. The core serves these files under `/static/` and
serves the Shell document at `/`.

| File | Purpose |
| --- | --- |
| `index.html` | Shell document: login view, app chrome skeleton, command palette, toast host |
| `panel.css` | Design tokens, light/dark themes, layout, pages and responsive rules |
| `panel.js` | Auth, navigation, tabs, router, market/settings/tasks/users pages, plugin iframe host, `<np-*>` Web Components |
| `plugin-bridge.js` | Helper loaded by plugin pages inside their sandboxed iframe; exposes `window.NexPanel` |

Everything is embedded by the core (lead-owned `//go:embed` file). All routes
are hash-based (`#/market`, `#/plugins/<plugin_id>/<route>`), so the server only
needs to serve `index.html` at `/` plus the static files and plugin UI paths.

## Routes rendered by the Shell

| Hash route | Page |
| --- | --- |
| `#/` | Redirects to the home target from navigation (currently `core.dashboard` UI at `/plugins/core.dashboard/overview`) |
| `#/market` | Market: plugin catalog, market sources, add-source form, install dialog, refresh |
| `#/settings` | Host identity, capabilities matrix, panel update check/apply, users list |
| `#/tasks` | Task center: list, detail drawer, logs (paged by byte offset), cancel, SSE refresh |
| `#/users` | Read-only user list (CLI remains the account management path for now) |
| `#/plugins/<plugin_id>/<route>` | Generic plugin host: iframe + nonce handshake + invoke proxy |

Unknown routes render a "页面不存在" page. The sidebar is built from
`GET /api/v1/navigation`; when a shell prefers/needs fallbacks it injects home,
market, settings, tasks and users entries. Item and group ordering follow
`order` then localized title then id.

### Tabs, breadcrumbs, preferences

* Current route lives in `location.hash`; the last route and open tabs are
  persisted in `localStorage` (`np.route`, `np.tabs`). The 首页 tab is not
  closable. At most 12 tabs are kept.
* Open sidebar groups, sidebar collapse state, theme and notifications are
  stored in `np.groups`, `np.sidebar`, `np.theme` and `np.notifications`.
* Theme is applied on `<html data-theme="light|dark">`; `prefers-color-scheme`
  is used until the user explicitly toggles. The theme is included in
  `shell.init` and pushed with `shell.theme`.
* Keyboard: `Ctrl/Cmd+K` opens the menu search; arrow keys/Home/End/Enter
  navigate results; `Esc` closes dialogs, popovers and the mobile drawer.
* The mobile drawer is opened by the header menu button; the sidebar
  collapses to an icon rail on desktop.

## Authentication and CSRF

* Login: `POST /api/v1/auth/login` with `{username,password}`. The response
  may carry `csrf_token`; the Shell then always calls
  `GET /api/v1/auth/session` to obtain `{user, csrf_token, capabilities}`.
* The session cookie is HttpOnly and never read by JavaScript. All non-GET
  requests send `X-CSRF-Token` from the session response. On a
  `CSRF_INVALID` 403 the Shell refreshes the session and retries once.
* Any 401 from an authenticated call switches to the login screen, stops SSE
  and polling, clears the current page and shows the login error.
* `GET /api/v1/bootstrap` is read for `first_run` and the public version.
  When first-run is detected or the login page is reached due to
  `AUTH_REQUIRED`, a bootstrap hint (`nexpanel user create --role owner`) is
  shown. The server's error message is always displayed; the Shell never
  invents accounts or tokens.
* Logout: `POST /api/v1/auth/logout`; local session data, tabs and recent
  route are cleared regardless of the response.

## API assumptions (all response data is unwrapped from `{ok,data,request_id}`)

Verified against the current core handlers:

| Call | Shape used |
| --- | --- |
| `GET /api/v1/navigation` | `{groups:[{id,title,icon,order,direct?,direct_route?,items:[{id,title,icon,route,route_path,plugin_id,plugin_version,required_capabilities,order}]}], fixed:[{id,title,icon,route,route_path,order}]}`. `route_path` may be absent; `/plugins/<plugin_id>/<route>` is then derived. Invalid/external route paths are rejected. |
| `GET /api/v1/system/identity` | `{hostname, os, distro, version, kernel, arch, is_admin}` |
| `GET /api/v1/system/capabilities` | `{os, distro, version, arch, capabilities:{name:{supported, reason}}}` (list/map variants are also accepted) |
| `GET /api/v1/system/update/check` | `{current_version, update_available, metadata:{version, channel, published_at, ...}, artifact?}`; flat variants are accepted |
| `POST /api/v1/system/update/apply` | `{version}` (CSRF protected) |
| `GET /api/v1/tasks` | array of job objects (`id, plugin_id, handler, state, progress, created_at, updated_at, request_id, log_ref, log_size, error_code`) |
| `GET /api/v1/tasks/{id}` | one job object |
| `POST /api/v1/tasks/{id}/cancel` | `{}` (CSRF protected) |
| `GET /api/v1/tasks/{id}/logs?offset=&limit=` | `{id, offset, content}`; `content` is a string and offsets/limits are **bytes**. The Shell requests 32 KiB pages and advances by the UTF-8 byte length. |
| `GET /api/v1/events/stream` | SSE events `ready`, `job`, `notification`, `audit`; `job` data may be a job or `{job:...}`. The Shell also accepts default `message` events wrapping typed JSON. |
| `GET /api/v1/market/sources` | sources array with `id, repo_url, ref, index_path, enabled, trust_key_id, public_key?, trust_fingerprint?, status, official, cached, last_error, updated_at` |
| `POST /api/v1/market/sources` | `{repo_url, ref, index_path, trust_key_id, trust_public_key?, enabled:true}`. The core currently accepts `trust_public_key` as an alias for `public_key` and generates `id` when omitted. The form field is labelled "信任公钥"; it is optional only when using a built-in trust key id. |
| `POST /api/v1/market/refresh` | `{source_id?}` |
| `GET /api/v1/market/plugins` | market plugin views: `id, name, description, author, category, repository, source_id, source_name, latest_stable, latest_beta, versions[], platforms[], size_bytes, capabilities[], installed, installed_version, signature_verified, source_cached, source_error`. `versions[]` items: `version, channel, min_core_version, platforms[], size_bytes, sha256, key_id, compatible, installed`. |
| `POST /api/v1/market/plugins/{id}/install` | `{version, approve_capabilities:true}`. The HTTP handler parses either `true` or a capability array; the Shell sends `true` after the user confirms the permission list. |
| `GET /api/v1/users` | array of public users (`username, display_name?, role, disabled, created_at, updated_at`). 404/403 are shown inline as info/warning states, not errors. |

Market source **removal** and account creation/role changes are intentionally
not exposed by the Shell UI (the current navigation/commands available to the
Shell do not define those flows). The built-in CLI remains the path for account
management while the users API is read-only in the UI.

## Plugin iframe ABI

Plugin UI lives at `/plugins/<plugin_id>/ui/index.html` and is embedded with:

```html
<iframe sandbox="allow-scripts" src="/plugins/<id>/ui/index.html?route=<route>"
        referrerpolicy="no-referrer"></iframe>
```

`allow-same-origin` is never granted; the iframe has an opaque origin and
cannot read the Shell DOM, cookies, `localStorage` or CSRF tokens. The Shell
generates a fresh random nonce for each iframe load and only accepts
`plugin.invoke` messages whose `event.source === iframe.contentWindow`, whose
nonce and `plugin_id` match the active frame, whose `protocol === 1`, whose
method matches `[A-Za-z0-9_.-]{1,64}` and whose `args` JSON is ≤ 512 KiB. It
proxies the call as `POST /api/v1/plugins/{id}/invoke/{method}` with the
session cookie and `X-CSRF-Token`, then posts the result back. The Shell never
forwards cookies or CSRF tokens into the frame.

Messages (all `protocol: 1`):

```text
Shell -> iframe  {type:"shell.init", nonce, plugin_id, route, user:{id,username,display_name,role}, theme}
iframe -> Shell  {type:"plugin.invoke", nonce, request_id, plugin_id, method, args}
Shell -> iframe  {type:"plugin.result", nonce, request_id, ok, data, error:{code,message,retryable}}
Shell -> iframe  {type:"shell.theme", theme}
```

Plugin pages include the absolute helper `<script src="/static/plugin-bridge.js"></script>`.
It exposes `window.NexPanel`:

* `invoke(method, args)` → Promise resolving to `{ok:true, data, request_id}`;
  rejects with an Error carrying `.code`, `.message`, `.request_id` and
  `.retryable`. Calls made before `shell.init` are queued; requests time out
  after 30 s; invalid method names and non-JSON/oversized args reject locally.
* `ready()` → Promise resolving with the init payload.
* `route`, `pluginId`, `user`, `theme`, `initialized`, `protocol`,
  `bridgeVersion` getters.
* `on("init" | "theme" | "error", callback)` / `off(...)`.
* The bridge applies `data-theme` on its own `document.documentElement`, so
  self-contained plugin CSS can share the Shell's light/dark choice without
  accessing the Shell origin.

### Built-in plugin UIs

The five built-ins live under `builtin-plugins/<dir>/ui/` and are served by
the plugin manager at `/plugins/core.<name>/ui/index.html`:

| Plugin | UI | Methods called |
| --- | --- | --- |
| `core.dashboard` | `dashboard/ui` — CPU/memory/disk/network/uptime cards, host info, recent tasks, 10 s auto refresh | `get_dashboard` |
| `core.file-manager` | `file-manager/ui` — breadcrumb/path bar, directory listing, text preview/edit (UTF-8, Base64 write), mkdir, rename, delete | `list`, `read`, `write`, `mkdir`, `delete`, `rename` |
| `core.process-manager` | `process-manager/ui` — 进程/服务 tabs, process search/limit, signal dialog, service control dialog | `list_processes`, `signal_process`, `list_services`, `control_service` |
| `core.task-center` | `task-center/ui` — list, filters, detail dialog, byte-paged logs, cancel, 5 s auto refresh | `list`, `get`, `cancel`, `logs` |
| `core.plugin-center` | `plugin-center/ui` — market/installed/sources tabs, install/update dialogs, enable/disable, rollback, refresh | `market_plugins`, `installed`, `sources`, `refresh`, `install`, `update`, `rollback`, `enable`, `disable` |

* File manager starts at `/` and lets the operator type another path (for
  example an approved root) if `/` is not authorized. `read` returns
  `{content, encoding, size, truncated}`; Base64 files and truncated files are
  preview-only. Saving sends `{path, mode?, data_base64}` where `mode` is
  parsed from the entry's mode string when possible. Recursive delete sends
  `{path, recursive:true, confirm:true}`; the core requires `confirm`.
* Process manager's signal choices are `TERM, KILL, HUP, INT, USR1, USR2`
  (the core accepts exactly these); service actions are `start, stop,
  restart, reload`.
* The plugin-center UI sends `approve_capabilities:["*"]` to `install` and
  `update` because the capability broker expects a string array for those
  plugin methods (the Shell's HTTP market install path uses the boolean form).
  `enable`/`disable` are shown for non-builtin plugins (disable asks for
  confirmation). Uninstall is not exposed by the current plugin-center UI.
* Upload/download are not implemented in the file-manager UI (the streaming
  upload endpoint requires a multipart POST that the structured invoke bridge
  does not carry).

The Shell detects the plugin route from the nav `/api/v1/navigation` data;
non-nav routes under `/plugins/<id>/<route>` still open the generic loader if
the id and route are syntactically valid. Permission enforcement remains on
the core API for every invoke.

## Web Components (`<np-*>`)

Defined in `panel.js` (open shadow DOM, no dependencies, CSS variables
inherited from the Shell theme):

* `<np-card heading subheading icon flush>` — content slots directly; named
  slot `actions` for header buttons.
* `<np-table>` — data-driven: assign `.columns` / `.rows`, set
  `.loading`, `.error`, `.emptyText`, `.rowSearchText`. Columns support
  `{key,label,sortable,format,render,width}`. Provides client-side search,
  sorting, pagination, loading/empty/error states and retry (`np-retry`),
  `np-row-click` when the `row-click` attribute is present. Named slot
  `tools` adds filter controls.
* `<np-form>` — assign `.fields` (`{name,label,type,required,value,options,
  placeholder,help,span,rows,min,max,step,pattern,validate}`), read `.values`,
  call `.setBusy(bool)`, `.setError(name,msg)`, `.setFormError(msg)`,
  `.setValues(obj)`, `.reset()`. Emits `np-submit` (`detail.values`) and
  `np-cancel`.
* `<np-input>` / `<np-select>` — standalone labelled controls with `.value`,
  `.setError()`, `.focus()`, dispatching composed `input`/`change` events.
* `<np-dialog>` / `<np-drawer>` — native `<dialog>` based modals with
  `.open()`, `.close()`, header via `heading`, footer buttons via
  `slot="footer"`; `np-close` bubbles on dismissal/Esc/backdrop click.
* `<np-tabs>` — `.tabs = [{id,label}]`, `.active`; emits `np-tab-change`.
* `<np-badge tone>`, `<np-alert tone title dismissible>`, `<np-empty
  heading description icon>`, `<np-progress value max tone indeterminate>`,
  `<np-log-viewer>` (`.setLines()`, `.append(text)`, `.clear()`, optional
  `height`/`wrap`/`autoscroll`).

Interactive controls are native buttons/inputs/links with visible focus
rings. Modals use the browser's native focus trapping; the mobile drawer is
closed by its backdrop, navigation or `Esc`. Server data is always inserted
via `textContent`/DOM APIs — `innerHTML` is used only for trusted static SVG
icon templates.

## Serving notes for the core

* Serve `/static/{index.html,panel.css,panel.js,plugin-bridge.js}` with
  `Content-Type` text/html, text/css and text/javascript. `/static/panel.js`
  is large (~7,000 lines) and should be cache-busted by ETag or `no-cache`.
* Serve `/` with `index.html`. Deep links use the hash, so no SPA fallback is
  needed. Do not cache `index.html`; plugin/cache headers for `/static/*` are
  up to the core.
* Plugin pages must be allowed to load `/static/plugin-bridge.js` from an
  opaque-origin iframe. If a CSP is added for plugin pages, allow
  `script-src 'self'` plus the Shell origin's `/static/plugin-bridge.js`,
  `style-src 'self'` and `connect-src 'none'` (plugin JS uses only
  `postMessage`). The Shell itself has no inline scripts.
* `/api/v1/auth/session` 401 must use the standard error envelope
  (`AUTH_REQUIRED`) so the login-first flow and bootstrap hint trigger.

## Verification performed

* `node --check` on `panel.js`, `plugin-bridge.js` and all five plugin
  `main.js` files.
* Unit exercise of `plugin-bridge.js` with a mocked `window.parent`: queue
  until `shell.init`, invoke shape, success/error mapping, invalid method,
  512 KiB rejection, wrong-nonce rejection and `ready()`.
* Live smoke test against the real core binary with a temporary data
  directory: `/`, `/static/*` and `/plugins/core.*/ui/*` returned 200; login,
  session, navigation, identity, capabilities, users, tasks and plugin
  invokes (`get_dashboard`, `list_processes`, `list_services`,
  `core.task-center/list`, file-manager list/read/write/mkdir/delete) matched
  these assumptions. A headless browser was not runnable in the build
  environment (Chromium libraries missing), so visual/interaction testing of
  the rendered Shell remains a manual follow-up.
* Known core/plugin mismatch observed during testing: file-manager `rename`
  forwarded only `old_path/new_path` while the capability broker required
  `path`; sdk-nexscript fixed the export and added a regression test. The
  rename call was re-verified live against a freshly rebuilt core binary.
