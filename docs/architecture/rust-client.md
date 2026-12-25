---
title: "Rust Client"
description: "How the Rust TUI, CLI, event loop, UI state, and core client fit together."
audience: "developer"
type: "explanation"
---

# Rust Client

The `whoisthat` binary is both the TUI and the CLI. It never owns VPN state:
profiles, routing, TUN, the database and Xray belong to the Go core. The Rust
side renders, collects input, and translates commands and events over IPC.

## Startup

`src/main.rs` is the entry point:

1. A `wit://` argument is routed to `deeplink::run_deeplink` and exits.
2. `cli::run` parses the command tree. A subcommand runs head-less and exits;
   no subcommand continues into the TUI.
3. Privilege-wrapper checks reject `sudo`/`pkexec` launches.
4. `config::load_config_with_status` loads `config.toml`, preserving comments
   and unknown keys on updates under a lock with atomic writes and backups;
   parse/read failures fall back to defaults and queue the **Repair Settings**
   prompt. `terminal::relaunch` re-execs in a terminal when the desktop entry
   starts without a tty.
5. The core is attached or spawned with one correlated
   `get-application-state` on the socket the TUI keeps; preflight warnings and
   the snapshot are queued before live events, and the TUI enters
   `event_loop::run_loop`.

Attach distinguishes two failures. `Unreachable` means the socket is absent or
the core closed it before replying, so the TUI may spawn a fresh core.
`Unresponsive` means the socket is open but the state did not arrive within the
2-second deadline; the TUI exits with a restart instruction instead of spawning
or killing a core that may be busy. A protocol mismatch is a successful attach;
the TUI restarts the mismatched core as before.

CLI commands open a session and ask for a summary state as a handshake. The
handshake has a fixed 2-second overall deadline that ignores `--timeout`;
unrelated broadcast frames do not extend it. Lifecycle commands
(`core status/start/stop/restart`) and `wait_for_core` use the raw transport
instead, so they keep working against an older core during an upgrade. Ordinary
replies keep `--timeout` as a per-frame timeout, so subscription progress frames
still reset it.

The CLI and TUI share `core_client`; they differ in who owns the terminal and
whether they keep a long-lived event stream.

## Event loop

`src/event_loop.rs` defines `AppEvent` and a single `tokio::select!` loop:

```text
core_rx (CoreEvent) ─┐
input_rx (AppEvent) ─┼─► run_loop ─► handle_core_event / handle_input
ticks / public IP  ─┘                     │
                                          ▼
                                       App::render
```

`run_loop` draws every iteration, then waits for one of:

- a `CoreEvent` from the IPC read loop;
- an input or timer event (`Input`, `Tick`, `PublicIp`, `PublicIpv6`,
  `UpdateAvailable`, `UpdateCheckFinished`);
- channel closure, which ends the loop.

Before drawing, the loop asks for details of the selected managed JSON profile
once (`request_selected_profile_details`). This keeps provider stream metadata
out of `application-state`.

Public IP lookups are driven by `refresh_public_ip` in `src/core_events.rs`: it
reads `show_ip`, `ip_lookup` and `ip_provider` from `config.toml`, queries IPv4
and IPv6 independently in `src/net_info.rs` (direct UDP DNS reflectors or STUN
Binding requests through the `stun` crate), and sends `PublicIp`/`PublicIpv6`.
A failed lookup sends an empty value so a stale address is cleared; a host
without IPv6 only waits on the IPv6 task, never the IPv4 display. `main.rs` keeps
the 30-second timer running while `refresh_public_ip` skips network work when
`show_ip` is off, and `whoisthat ip` reuses the same lookup functions.

Manual update checks use `UpdateCheckFinished` to report `No newer release
found`, an update popup, or an error immediately (`spawn_manual` in
`src/update_check.rs`); automatic checks stay silent unless a newer release is
found.

## Core events and UI state

`src/core_events.rs::handle_core_event` maps each `CoreEvent` into the UI:

- `ApplicationState` applies the full attach snapshot: groups, profiles,
  connection, TUN, routing, `config_status`/`db_status`, `anti_dpi`, and the
  core's authoritative `tun_name` / `test_config`. A summary state
  (`profiles_omitted`) updates the non-profile fields but never replaces the
  tree; summaries belong to CLI commands that do not need profile arrays;
- `StatusChanged`, `TunStatusChanged`, `TrafficStats`, `ProfileUpdated` update
  live state; `StatusChanged` and `TunStatusChanged` also request
  `client.get_application_state()` (like `Reconnected`) so session-derived fields
  such as `app.warp.active` and `app.warp.pending` refresh after
  connect/disconnect and TUN reloads;
- `WarpUpdated` applies the request-scoped WARP reply to `app.warp` and shows the
  notice `WARP updated (applies on next connect)`;
- `AntiDPIUpdated` applies the sanitized global fragment/noise settings;
- `NetworkSettingsUpdated` applies the persisted TUN MTU and DNS servers, or is
  absent when the running core predates the optional `network_settings` block;
- `ProxyPortsUpdated` applies the request-scoped `socks_port`/`http_port` reply
  and `MemorySettingsUpdated` applies the persisted
  `disable_transparent_huge_pages` block (both followed by
  `application-state`); `unsupported (core)` rows never send those commands on
  older cores;
- `Warning` and `Error` become notices;
- `SubscriptionUpdated` replaces a group and its profiles. The core also sends
  `unchanged` (304) and `cancelled` (user cancel); the current TUI drops both
  and shows a generic “Subscription updated” notice for manual refreshes, while
  other clients can distinguish them;
- `SubscriptionProgress` updates the status line with the phase, profile and
  byte counters. The TUI does not filter these broadcasts by request id or
  group, so an import started by another client can appear in its status line.

The state machine lives in `src/ui/app/state/`; rendering is split into
`render.rs`, `tree.rs`, `details.rs`, and `popups.rs`. Input dispatch lives in
`src/input/` and is resolved through `src/keymap/` (`KeyContext`,
`resolve_action`), so the help tables and the actual bindings share one source.
Large profile lists materialize only visible rows; measured TUI memory is in
[Memory Footprint](/reference/memory).

`src/settings/registry.rs` is the single source of truth for settings metadata
(56 rows across sections and groups): each row declares its `SettingsId`,
section, group, label, description, static default, kind, source, CLI key and
cycle options. The TUI, CLI `settings list --json`, `settings reset` and footer
renderer all read the registry; values and writes stay in their own layers, so
the registry never depends on `ui::App`. The Go core knows nothing about
sections or ordering: another client can group the same settings differently.
`src/ui/settings.rs` owns the tree, the shared panel geometry, compact `<80`
layout, search (`/`) results, the `<i>` Setting Info popup and rendered values;
`src/input/settings.rs` dispatches changes by `SettingsId` without a catch-all
branch, so adding a row cannot silently lose its handler. Settings popups live in
`src/ui/app/types.rs` and `src/ui/app/popups.rs`: `SettingInfo` (`i`, scrollable),
`AutostartPicker`, `ConfigRecovery`, `ConfirmResetHwid`,
`ConfirmForceKillSwitch`, `EditSetting` and the WARP import/clear dialogs.
`src/ui/app/render.rs` runs `ui::symbols::apply_ascii` over the rendered buffer
after each frame (including the too-small screen), rewriting TUI glyphs and
mapping Braille chart cells to an ASCII density ramp when the symbol set is
`ascii`; `src/ui/symbols.rs` holds the mapping and atomic mode flag.

## Core client

`src/core_client/` owns the transport:

| Module | Responsibility |
| :--- | :--- |
| `connection.rs` | `CoreConnection`, UDS/TCP streams, 4-byte frame I/O, 64 MiB cap |
| `dispatch.rs` | read loop, typed `CoreEvent`, reconnect/respawn |
| `commands.rs` | typed request helpers |
| `protocol.rs` | serde types mirroring `core/core/structs/` |

The TUI uses `CoreClient` and a broadcast channel. The CLI uses
`cli/client.rs::Session`, which adds request-id correlation: a request can wait
for a frame carrying its `id`, while background broadcasts are ignored.
`Session::state_summary` requests metadata without profiles; a current core
answers it request-scoped, while an older core ignores the mode and broadcasts
the full state. `Session::group_profiles` reads one page on a core that
advertises the feature. `Session::wait_with_progress` additionally filters `subscription-progress`
frames by request id before printing them. The same file implements the spawn
policy (`open_or_spawn`) and the per-command reply timeouts. `sub cancel` uses
`send` rather than `wait`: it requests cancellation and exits without waiting
for the refresh to unwind.

### WARP types and client flow

`src/core_client/protocol.rs` mirrors the Go WARP wire structs from
`core/core/structs/warp.go` (wire contract owned by
[IPC & Wire Protocol](/reference/protocol#warp-state)):

- `ApplicationState` gains `pub warp: Option<WarpState>` with
  `#[serde(rename = "warp", default, skip_serializing_if = "Option::is_none")]`.
  `None` means an older core that predates WARP — the client must treat WARP as
  unsupported on that core (no `"warp"` in `ipc_features` either) and must never
  send `set-warp` to it. A new core sends `warp` even when off
  (`{"enabled": false, "configured": false}`), which deserializes to `Some`.
- `WarpState` has required `enabled: bool` and `configured: bool`, and value-typed
  fields matching Go's `omitempty` tags so `assert_ipc_roundtrip` against
  `core/core/testdata/ipc-contract.json` produces byte-identical field sets:
  - `active: bool`, `pending: bool` with `#[serde(default, skip_serializing_if = "is_false")]`;
  - `endpoint: String`, `error: String` with `#[serde(default, skip_serializing_if = "String::is_empty")]`;
  - `addresses: Vec<String>` with `#[serde(default, skip_serializing_if = "Vec::is_empty")]`;
  - `mtu: i32` with `#[serde(default, skip_serializing_if = "is_zero_i32")]` (the
    `is_zero_i32` helper is unit-tested alongside minimal `{"enabled":false,"configured":false}`
    deserialization). `default` is required on every `omitempty` field or serde
    would fail to read frames that omit them.
- `SetWarpData` has `enabled: Option<bool>` (`default`, `skip_serializing_if =
  "Option::is_none"`), `wireguard_config: String` (`default`,
  `String::is_empty`), and `clear: bool` (`default`, `is_false`). Because
  `enabled` is an `Option<bool>`, `SetWarpData { enabled: Some(false), .. }`
  serializes `"enabled": false` (explicit off), whereas `None` omits the field
  (do not change intent). An all-omitted `{}` deserializes via `Default`.
- `WarpUpdated` wraps `pub state: WarpState` (`{"state": ...}`).

These types are used in production client paths (`CoreClient::set_warp`,
`Session::set_warp`, `CoreEvent::WarpUpdated` and `App::apply_warp_state`), so they
carry no temporary `#[allow(dead_code)]` markers. Contract round-trip tests cover
the `warp_state`, `set_warp_request`, `set_warp_import_request` and `warp_updated`
fixtures.

The `pending` meaning encoded in `WarpState` matches the core formula (owned by
[IPC & Wire Protocol](/reference/protocol#warp-state)): `false` whenever
`connection-status.connection != "connected"`; otherwise `saved.enabled !=
active` or (when both are `true`) the saved record differs from the active
session's original `WarpRecord` (not the resolved endpoint). `whoisthat warp
status` surfaces `pending` as `saved, applies on next connect`; the TUI row uses
the shorter ` · pending reconnect`.

**TUI path.** `CoreClient::set_warp(enabled: Option<bool>, wireguard_config:
Option<String>, clear: bool)` in `src/core_client/commands.rs` sends `set-warp`
over the shared TUI writer with **no request id** (like `set_kill_switch`).
`src/core_client/dispatch.rs` maps the `warp-updated` reply to
`CoreEvent::WarpUpdated(WarpState)`. That arm is safe on the shared TUI socket
because the core sends `warp-updated` **only** to the requesting connection and
never broadcasts it: an older TUI never sends `set-warp` and never receives it.
`src/core_events.rs` applies it through `App::apply_warp_state` in `src/ui/app/state/`
(alongside `apply_state` for `application-state`) and shows `WARP updated (applies
on next connect)` (or `WARP profile cleared (WARP disabled)` when the reply has
no configured profile and no error). Both helpers pass `endpoint`, `error` and
`addresses` through `clean_label` so control characters cannot inject terminal
escapes. A `connect-failed` warning containing `warp handshake probe failed` adds
the hint `check VPN UDP relay or turn WARP off` to the toast. Other connected
clients converge through the core's follow-up broadcast `application-state`, and
`StatusChanged`/`TunStatusChanged` re-fetch `application-state` so
`active`/`pending` do not go stale after connect, disconnect or TUN reload.

The WARP settings group (`GroupId::Warp` titled `"WARP"` in `SectionId::Network`,
group order: Interface, Leak protection, DNS, Anti-DPI masks, WARP) has four
rows:

- `SettingsId::Warp` (`Kind::Toggle`, `Source::CoreOptional`, `cli_key: "warp"`,
  `Hook::None`) — the saved on/off toggle. `unsupported_optional` has an explicit
  `GroupId::Warp => app.warp.is_none()` branch: a core that has `network_settings`
  but predates `warp` shows `unsupported (core)` and never receives `set-warp`.
  Toggling calls `client.set_warp(Some(!enabled), None, false)` without optimistic
  UI mutation (the same pattern as `KillSwitch`); the row updates on
  `WarpUpdated`/`application-state`. If the profile is not configured (and has no
  error), toggling opens `Popup::WarpImport` instead of sending `set-warp`;
  if `warp.error` is non-empty it tells the user to clear or restore first.
- `SettingsId::WarpProfile` (`Kind::Display`, `Source::Core`) — shows the saved
  endpoint and MTU (`endpoint · MTU 1280`), `error`, `not configured`, or
  `unsupported (core)`.
- `SettingsId::WarpImport` (`Kind::Action`, `Source::Core`) — opens
  `Popup::WarpImport { input, cursor }` (a text popup similar to the profile URI
  import). `read_warp_config_file` in `src/popups/editors.rs` mirrors the CLI
  bounds (≤ 16 KiB, valid UTF-8, non-empty), sends `set_warp(None, Some(text),
  false)` on Enter, closes on success, and keeps the popup open on local errors.
  Private-key contents are never shown or logged.
- `SettingsId::WarpClear` (`Kind::Action`, `Source::Core`) — opens
  `Popup::ConfirmClearWarp` and on Enter sends `set_warp(None, None, true)`.
  Clear is allowed for a corrupted profile (recovery path), reports `Clearing
  WARP profile...` and updates from the `WarpUpdated` event.

`value_for` in `src/ui/settings.rs` renders the toggle row by priority:

1. `unsupported (core)` when `app.warp` is `None`;
2. `error: <cleaned message>` when `warp.error` is non-empty (ahead of `off` or
   `not configured`);
3. `not configured` when `!configured`;
4. otherwise `● on`/`○ off` from saved `enabled`, plus ` · active` when the
   running session has probe-verified WARP; pending appends
   ` · pending reconnect`, except disabling WARP while the old session is still
   active appends ` · off after reconnect`.

Caution/action footnotes for high-impact settings (WARP, Profile, Import/Clear
profile, TUN MTU, SOCKS/HTTP ports, Disable THP, Kill Switch, Force remove
kill-switch rules, Split Tunnel, DNS servers, Mouse support, Log auto-scroll,
Reset HWID and anti-DPI enable toggles) live in `setting_note` in
`src/ui/settings.rs` and are rendered by `render_footer` with `s_warn()` into
the fixed three-row `SETTINGS_FOOTER_H` footer bar: row 1 is the registry
description + `default: X`, row 2 is the single-line truncated note (full text
in the `i` popup) or custom-value warning, and row 3 always shows the
keybinding help (wide/compact views pass `current_id`; search passes the
selected match). When a `Cycle` row holds a value outside the TUI presets (set
via CLI/config), row 2 shows the custom-value warning. Modified rows carry a `*`
marker before the value (`is_modified` compares `raw_value_for` with
`SettingDef::default_value`).
`settings_layout`, `settings_is_compact`, and `SETTINGS_FOOTER_H` are shared
with the mouse handler so `item_rows` and click geometry never drift.
`SettingsState::restore` loads
`last_settings_section`/`last_settings_group`/`last_settings_expanded` from
`config.toml` (all sections expand by default).

**CLI path.** `Session::set_warp` in `src/cli/client.rs` sends `set-warp` and waits
request-scoped for `warp-updated` via `Reply::Id { expect: ["warp-updated"],
fatal_warns: ["set-warp-failed"] }`. It skips broadcast `application-state` frames
(including any carrying the same request id), fails immediately on a
`set-warp-failed` warning rather than waiting out `--timeout`, and never logs the
request body — only the IPC message name and id (`ipc -> set-warp`).

`src/cli/commands/warp.rs` implements the three `warp` subcommands, and
`src/cli/mod.rs` classifies `warp status` as read-only in `is_read_only` (allowed
under the privilege wrapper) while `warp import` and `warp clear` are mutating:

- `warp status` opens a read-only `Session::open` (never spawns a core), prechecks
  `application-state.warp` and prints the fields with control characters stripped
  and `error` first when non-empty.
- `warp import <file|->` (`allow_hyphen_values = true` for `-` on stdin) reads at
  most 16 KiB + 1 bytes and checks non-empty-after-trim and ≤ 16 KiB **before**
  connecting, then opens `Session::open_or_spawn` and prechecks `state.warp`
  before sending `set-warp` with `wireguard_config` and `enabled` omitted (keeps
  saved intent; a fresh import defaults to disabled in core).
- `warp clear` uses `Session::open_or_spawn`, prechecks `state.warp` and sends
  `set-warp` `{"clear": true}`.

On an older core all of these fail immediately with a CLI error containing
`unsupported` and send no command. `src/cli/commands/settings.rs` handles `warp`
explicitly in `apply_core`, `validate`, `is_bool_key` and `core_value` (it is a
boolean `CoreOptional` key): `set` opens with `open_or_spawn` (`toggle` reads state
via `Session::open` first, then calls `set_values` which opens via `open_or_spawn`)
and prechecks `state.warp` before sending `set-warp` `{"enabled": ...}` (`Some(false)`
serializes `"enabled": false` explicitly). `settings get warp` returns a CLI error
(non-zero exit, never `false`) when `warp.error` is non-empty, and prints
`"unsupported"` with exit `0` when WARP is unsupported (matching `CoreOptional`
keys like `tun-mtu`); `toggle` refuses on `warp.error` or unsupported cores; `settings list` prints
`"unsupported"` when unsupported, `error: ...` when `warp.error` is set, the
boolean `enabled` otherwise, and `"unknown"` when the core is offline.

In the profiles tree and details pane, <kbd>Ctrl+X</kbd> resolves to
`AppAction::CancelSubscription`; it sends `cancel-subscription` for the current
group.

If the core protocol version does not match
`EXPECTED_CORE_PROTOCOL_VERSION`, the TUI does not attach: it stops a mismatched
core and respawns it. [IPC & Event Flow](/architecture/ipc-flow) describes the
wire side.

## Lifecycle and services

`src/lifecycle.rs` selects the service backend (`systemd`, `init`, `desktop`)
and writes the session markers used by the init wrapper. `src/autostart.rs`
handles enable/disable, `src/systemd.rs` renders the user unit, and
`src/core_spawn.rs` resolves the core binary, checks capabilities, and offers
`pkexec` only when the situation allows it.

`whoisthat-runner` is a separate binary (`src/bin/whoisthat-runner.rs`) built
from `src/runner/`: framed spawn/control messages, a socket server, and PTY
handling. It is the non-systemd split-tunnel path.

## Logging and diagnostics

`src/logger.rs` writes the TUI log with rotation; `src/logfile.rs` tails log
files; `src/logfmt.rs` parses the shared line format. The TUI applies its level
locally and sends `set-log-level` to the core. `src/doctor/` is a separate
diagnostic framework with typed checks and a JSON report.

## Source map

| Area | Files |
| :--- | :--- |
| Entry point and startup | `src/main.rs`, `src/core_spawn.rs`, `src/terminal.rs`, `src/config.rs` |
| Event loop | `src/event_loop.rs`, `src/core_events.rs` |
| Public IP lookup | `src/net_info.rs`, `src/core_events.rs` (`refresh_public_ip`) |
| Settings registry and screen | `src/settings/registry.rs`, `src/ui/settings.rs`, `src/input/settings.rs` |
| UI and state | `src/ui/app/`, `src/ui/` (including `src/ui/symbols.rs` ASCII pass) |
| Input and keymap | `src/input/`, `src/keymap/` |
| Core client | `src/core_client/`, `src/cli/client.rs` |
| Lifecycle and services | `src/lifecycle.rs`, `src/autostart.rs`, `src/systemd.rs`, `src/platform.rs` |
| Runner | `src/bin/whoisthat-runner.rs`, `src/runner/` |
| Logging and doctor | `src/logger.rs`, `src/logfile.rs`, `src/logfmt.rs`, `src/doctor/` |

## See also

- [IPC & Event Flow](/architecture/ipc-flow)
- [Go Core Daemon](/architecture/go-core)
- [Cloudflare WARP Overlay](/networking/warp)
- [Repository Map](/developers/repository)
