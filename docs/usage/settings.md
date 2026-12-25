---
title: "Settings Reference"
description: "How the Settings screen is organized, and how to find and change a setting."
audience: "user"
type: "reference"
---

# Settings Reference

The Settings tab (<kbd>5</kbd> or <kbd>[</kbd> / <kbd>]</kbd>) shows a tree of
sections on the left and the settings of the selected group on the right. Press
<kbd>/</kbd> to search every setting by name, description, section, group or CLI
key; <kbd>Enter</kbd> jumps to the match. On terminals narrower than 80 columns
the two panels collapse into one list with section headers. Keybindings and
mouse actions are owned by [Navigation & Keybindings](/usage/navigation).

The selected row shows its description and default value in the footer; a `*`
marker before a value means it differs from the default. When the footer
truncates a long description or note, press <kbd>i</kbd> on the setting to open
the full text in a wrapped popup. The last visited
section/group and expanded sections are remembered in `config.toml` service
fields (`last_settings_section`, `last_settings_group`,
`last_settings_expanded`); on a fresh config all sections start expanded. The
same values are available from the terminal:

```bash
whoisthat settings list
whoisthat settings set split-tunnel=exclude kill-switch=true
whoisthat settings set theme=tokyo-night log-level=debug
whoisthat settings reset theme tun-mtu
whoisthat settings reset --help
```

Defaults, allowed values, ranges and config keys are owned by
[Configuration Files Reference](/reference/configuration); CLI keys are owned by
the [CLI Reference](/reference/cli).

---

## Sections and groups

| Section | Group | Settings |
| :--- | :--- | :--- |
| Connection | Autoconnect | Autoconnect, Autoconnect mode |
| Appearance | Display | Theme, Show IP, IP lookup, IP provider, Terminal, Startup tab, Symbol set, Mouse support |
| Appearance | Traffic | Traffic units, Traffic window |
| Logging | Levels | Verbose TUI log, Log level, Core log level |
| Logging | Log viewer | Default log level, Default log source, Log auto-scroll |
| Profile tests | Engine | Test method, Test samples, Test concurrency, Test timeout, Test endpoint |
| Profile tests | Automation | Auto-test on refresh |
| Subscription & HWID | HWID | HWID enabled, HWID (read-only), Reset HWID (action) |
| Subscription & HWID | Headers | User-Agent |
| Startup & updates | Service | Autostart |
| Startup & updates | Updates | Check for updates, Check for updates now, TUI version, Core version, Skipped version, Clear skipped version |
| Network | Interface | TUN name, TUN MTU, SOCKS port, HTTP port, Disable THP |
| Network | Leak protection | Kill Switch, Force remove kill-switch rules, Split tunnel |
| Network | DNS | DNS servers |
| Network | Anti-DPI masks | Fragment and Noise rows |
| Network | WARP | WARP, Profile, Import profile, Clear profile |

**Autostart** opens a picker with `off` and the backends detected on the host;
the available backends and their behavior are described in
[Platforms & Service Management](/guide/platforms).

The **Network → Interface** group also exposes **SOCKS port** and **HTTP port**
(1..65535, applied on the next connect/reload; they must differ from each other
and from `core-tcp-port`, and should stay outside `test-port-range`) and
**Disable THP** (`disable-transparent-huge-pages`, applied after the next core
restart). On a core without the `proxy-ports`/`memory-settings` feature bits
these rows show `unsupported (core)`.

**Show IP** displays the public addresses in the header. **IP lookup** chooses
`dns` (default) or `stun`; **IP provider** cycles the providers valid for the
active method, and switching the method resets an incompatible provider to the
default `cloudflare`. The same settings drive `whoisthat ip`. Provider domains,
lookup fallbacks, IPv6 handling and config keys are owned by
[Configuration Files Reference](/reference/configuration); CLI output is owned
by the [CLI Reference](/reference/cli).

The **Core log level** sets the core's minimum log severity independently from the
TUI **Log level**; while it shows `... (inherit TUI)` it follows the TUI level
(and the legacy behavior is preserved). `RUST_LOG`/`WHOISTHAT_LOG_LEVEL` still
overrides both for one session; see [Log Viewer & Diagnostics](/usage/logs).
**Terminal** sets the terminal command used by the desktop launcher (empty =
auto-detect). **Startup tab** selects the tab shown on launch (`last` remembers
the last active tab in `last_tab`). **Symbol set** switches the whole rendered
TUI between Unicode and plain ASCII (braille charts become an ASCII density
ramp). **Mouse support** captures clicks and wheel; changing it takes effect
after restarting the TUI.

**Traffic units** switches rates/totals between bytes and bits. **Traffic
window** changes the chart history window (TUI presets `60`/`120`/`300`
seconds; CLI/config accept `30..600`).

**Default log level**, **Default log source** and **Log auto-scroll** set the
initial Logs tab view (applied at startup and when changed in Settings).

**Updates** shows the TUI version, the running core version and the skipped
version, allows an immediate **Check for updates now** (ignoring the four-hour
throttle and respecting `WHOISTHAT_NO_UPDATE_CHECK`, `WHOISTHAT_TEST_MODE=1`
and dev-build rules), and clears the skipped version so its prompt can appear
again.

**Force remove kill-switch rules** asks for confirmation and sends a
best-effort `set-kill-switch` with `force` for the rare case where firewall state
cannot be inspected (the CLI equivalent is
`whoisthat settings set kill-switch=false --force`). It shows `none` when the
kill-switch is off and not armed.

Several rows cycle through fixed TUI presets: **Test samples** (`1`, `3`, `5`,
`10`), **Test concurrency** (`4`, `8`, `16`, `32`, `64`), **Test timeout**
(`3`, `5`, `10`, `15` seconds), **Test endpoint** (`cloudflare`, `gstatic`,
`bing`), and **Fragment: packets** (`tlshello`, `1-1`, `1-2`, `1-3`).

This is deliberate: the TUI keeps ordinary users on safe, well-tested presets so
they do not accidentally enter an arbitrary range or URL. The CLI and
`config.json`/`config.toml` accept the wider valid domain, including any valid
`N-M` range, other timeouts, or a custom http(s) test endpoint. Set those values
with `whoisthat settings set` (for example `test.timeout=7`,
`test.endpoint=https://example.com/generate_204`,
`anti-dpi.fragment.packets=1-5`) or by editing the config file. When a row holds
such a custom value, the settings footer notes that <kbd>Enter</kbd> cycles the
presets and replaces it. See [Configuration Files Reference](/reference/configuration)
and the [CLI Reference](/reference/cli#settings) for the full domains.

The **Anti-DPI masks** group adds global Xray fragmentation and UDP noise. It
takes effect on the next connect; an active connection keeps its current masks.
Provider masks always win. The mask fields and their precedence are owned by
[Supported Protocols & Transports](/networking/protocols).

### WARP

The **WARP** group in **Network** contains everything for the optional
[Cloudflare WARP overlay](/networking/warp) (`VPN → WARP`):

| Row | Kind | Meaning |
| :--- | :--- | :--- |
| **WARP** (CLI key `warp`) | toggle | Saved enable intent. Toggle with <kbd>Enter</kbd>/<kbd>Space</kbd>; it is not optimistic and updates from the core reply (`pending reconnect` in the row when pending). With no saved profile, toggling opens the import popup instead of sending a doomed request. |
| **Profile** | display | Saved endpoint and MTU (`engage.cloudflareclient.com:2408 · MTU 1280`), `not configured`, or `error`. |
| **Import profile** | action | Opens a path-entry popup for a local WireGuard `.conf` (`wgcf`/`wg-quick`, max 16 KiB). The path is validated locally (UTF-8, non-empty, size) before sending `set-warp`; files failing local validation keep the popup open for correction. A file that passes local checks but is rejected by the core closes the popup and surfaces the core's `Warning: ...` (`set-warp-failed`) toast, so reopen Import to correct it. Import is blocked (`error`) while the core reports a damaged profile; clear or restore first. Private keys are never displayed or logged. A first import starts WARP **off**; re-importing keeps the saved on/off intent. |
| **Clear profile** | action | Asks for confirmation, then sends `set-warp` `clear: true`: deletes `warp.json` and disables WARP on the next connect. Also works for a corrupted/undecryptable profile (where import is blocked until cleared or restored). The current session keeps WARP until reconnect. |

You can still import from the CLI with `whoisthat warp import <file>` first,
then enable WARP here or with `whoisthat settings set warp on`. Cloudflare API
registration is not built in; import uses your own WireGuard config file.

The WARP row shows these values, in priority order:

| WARP row value | Meaning |
| :--- | :--- |
| `unsupported (core)` | The running core predates WARP (`application-state.warp` is absent), even if it already supports TUN/DNS network settings. WARP/profile/import/clear rows cannot be used and never send `set-warp` to that core. Restart the core with a newer binary. |
| `error: <message>` | The saved `warp.json` could not be read, decrypted or validated. Shown ahead of `on`/`off` or `not configured`; the Profile and Import rows show `error`, while **Clear profile** stays available for recovery. Recover with **Clear profile** or `whoisthat warp clear` (see [Configuration Files Reference](/reference/configuration#recovering-a-corrupted-warpjson)). |
| `not configured` | Supported core, but no WARP profile is saved. Use **Import profile** (or `whoisthat warp import <file>`). |
| `○ off` / `● on` | Saved enable intent (`off` or `on`). You can toggle `on` only after importing a profile. |
| `● on · active` / `○ off · active` | The running session has WARP applied and the connect/reload handshake probe succeeded (`active` is true). |
| `... · pending reconnect` | Saved setting differs from the running session and will apply on the next `connect` (for example `● on · pending reconnect` or `● on · active · pending reconnect`). |
| `○ off · active · off after reconnect` | WARP was disabled in saved settings while the current session still uses WARP; reconnect to turn it off. |
| `not configured · active · off after reconnect` | The saved profile was cleared while the current session still uses WARP; reconnect to release the old session.

When connected and the saved setting or profile differs from the active session,
the row appends `pending reconnect` (or `off after reconnect` when disabling a
live session). Changes apply on your **next
`connect`**: an active connection keeps its `connect`-time WARP snapshot, and
live reloads (TUN toggle, routing reload, split-tunnel changes) keep using that
snapshot while re-probing the handshake. After you reconnect, `active` updates
and the pending note clears.

Think before enabling WARP: the overlay adds latency and overhead and is a poor
fit for calls and games, and shared Cloudflare CGNAT IPs can trigger CAPTCHAs and
change content country. `connect` now verifies the WARP handshake with a real
probe before reporting `connected`/`active`, so a blackholed candidate is retried
automatically and all-fail stays fail-closed (no direct fallback); there is no
periodic in-session handshake monitor. The selected WARP row shows a caution
footnote in the bottom settings bar. Full costs, endpoint reachability findings
and practical caveats live in
[Trade-offs and downsides](/networking/warp#trade-offs-and-downsides). TUI
profile latency tests measure the VPN profile only, not the WARP chain.

Toggling or importing sends `set-warp` without optimistically changing the row:
the value updates when the core's reply or `application-state` arrives, and the
TUI confirms with `WARP updated (applies on next connect)` (or `WARP profile
cleared (WARP disabled)` after clear). If the core rejects the change with
`set-warp-failed` (for example an invalid profile, or a read-only database), the
row stays at the core's real value and a `Warning: ...` toast shows the reason.
A `connect-failed` warning whose cause is `warp handshake probe failed` appends
the hint `check VPN UDP relay or turn WARP off`.

`● on` reflects saved intent, while session `active` additionally means the
connect/reload handshake probe succeeded (real `warp=on` trace through WARP); it
does not mean continuous monitoring — a mid-session path break is detected on
the next reload or reconnect.

`RUST_LOG` or `WHOISTHAT_LOG_LEVEL` overrides the TUI logging rows for one
session without writing to `config.toml`.

::: warning Kill Switch and Split Tunnel include
`Kill Switch: on` and `Split Tunnel: include` cannot be active together. Use
`exclude` or `off` with the kill-switch.
:::

### Footer and caution footnotes

The settings footer has a fixed three-row height (`SETTINGS_FOOTER_H = 3`) so
list geometry and mouse hit targets stay stable:

1. The selected row's registry description and ` · default: <value>` (truncated
   with `…` on narrow panels).
2. A single-line caution footnote truncated with `…` (the full note is in the
   <kbd>i</kbd> popup), or, when a `Cycle` row holds a value outside the TUI
   presets (set via CLI/config), `Custom value from config/CLI; Enter cycles
   presets and replaces it`. Ordinary rows leave this row empty.
3. The keybinding help always visible at the bottom (`j/k navigate │ Tab panels
   │ Enter change │ / search │ i info`; narrower panels drop `Tab panels` and
   shorten separators); in search mode it becomes `Enter: jump │ Esc: clear`.

Press <kbd>i</kbd> on a selected setting to open the scrollable **Setting Info**
popup with the setting name, current and default values, full description,
caution note, source and CLI key. Scroll it with <kbd>j</kbd>/<kbd>k</kbd> or
<kbd>PgUp</kbd>/<kbd>PgDn</kbd>; <kbd>Esc</kbd>/<kbd>Enter</kbd>/<kbd>i</kbd>
closes it.

Search matches labels, descriptions, sections, groups and CLI keys ignoring case
and separators (`killswitch` finds `Kill Switch`). Results show their
`Section / Group` path and an empty query result shows `No matches`. Mouse
actions are owned by [Navigation & Keybindings](/usage/navigation).

The caution footnotes are:

| Setting | Footnote shown | Meaning |
| :--- | :--- | :--- |
| **WARP**, **Profile**, **Import profile**, **Clear profile** (`Network → WARP`) | `Experimental: needs UDP relay, hurts calls/games, applies on next connect` + action-specific notes | WARP chains VPN → WARP for privacy only; hurts real-time traffic and applies on next connect. Profile/Import/Clear notes explain encrypted storage, the 16 KiB local file bound, and that clearing disables WARP on the next connect. See [Trade-offs and downsides](/networking/warp#trade-offs-and-downsides). |
| **TUN MTU** (`Network → Interface`) | `Change only if you know why: wrong MTU stalls downloads (next connect)` | Changing TUN MTU without a reason can cause packet-size black holes or slow stalls; takes effect on next connect/reload, not a hot per-packet tweak. |
| **SOCKS port**, **HTTP port** (`Network → Interface`) | `Applies on next connect; must differ from each other and core TCP port` | Loopback proxy listeners pick the new ports on the next connect or live reload; the current session keeps its ports until then. |
| **Disable THP** (`Network → Interface`) | `Applies after core restart; changes THP inheritance for the core and children` | The core persists the flag immediately, but applies `prctl(PR_SET_THP_DISABLE)` only at startup; restart the core to apply it. |
| **Kill Switch** (`Network → Leak protection`) | `Blocks non-VPN traffic and stays armed after disconnect` | Reminder that firewall blocking persists after disconnect until explicitly turned off or reconnected. |
| **Force remove kill-switch rules** (`Network → Leak protection`) | `Removes firewall rules even when their state cannot be verified` | Confirmation-gated best-effort cleanup for a broken firewall state/tool; same as `settings set kill-switch=false --force`. |
| **Split tunnel** (`Network → Leak protection`) | `include conflicts with kill-switch; exclude bypasses VPN` | `include` is incompatible with the armed kill-switch, and `exclude` sends listed apps direct outside the VPN. The TUI blocks switching to `include` while kill-switch is on (and enabling kill-switch while `include` is active) with a message; disable one first. |
| **DNS servers** (`Network → DNS`) | `Custom DNS must stay reachable with kill-switch armed` | Unreachable custom resolvers break name resolution when the kill-switch only permits allowlisted servers. |
| **Fragment: enabled** (`Network → Anti-DPI masks`) | `Anti-DPI only if needed: fragment masks may add latency or break servers` | Anti-DPI fragment masking helps bypass DPI on some networks but can slow or break connections to servers that reject it. |
| **Noise: enabled** (`Network → Anti-DPI masks`) | `Anti-DPI only if needed: noise adds traffic overhead` | Noise padding consumes extra bandwidth and is only needed where DPI filtering requires it. |
| **Mouse support** (`Appearance → Display`) | `Takes effect after restarting the TUI` | Mouse capture is read at startup; changed settings apply after restarting `whoisthat`. |
| **Log auto-scroll** (`Logging → Log viewer`) | `Applied at startup and when changed in Settings` | Sets whether the Logs viewer follows new lines by default; it is applied at startup and when changed in Settings. |
| **Reset HWID** (`Subscription & HWID → HWID`) | `Generates a new device HWID; subscriptions may need a refresh` | Asks for confirmation before resetting; the new HWID is applied by the core immediately and subscriptions may need a refresh. |

---

## Changing values

<kbd>Enter</kbd> or <kbd>Space</kbd> activates a row: it toggles a boolean,
cycles a choice, opens the text editor, or runs an action (for example
**Autostart** picker, **Check for updates now**, **Clear skipped version**,
**Reset HWID**, **Force remove kill-switch rules**, or WARP **Import/Clear
profile**). Editable rows are marked with `✎`. Changes are saved immediately to
`~/.config/whoisthat/config.toml` (TUI options) and synchronized over IPC to
`~/.config/whoisthat/config.json` (core options; WARP state instead lives in
encrypted `db/warp.json`). The daemon is authoritative
for core values: the screen follows its replies rather than applying changes
optimistically; failed IPC requests show an error message instead of being
ignored. Empty TUN name or User-Agent edits keep the editor open with an error.
**Reset HWID**, **Clear profile** (WARP) and **Force remove kill-switch rules**
ask for confirmation before sending.
If the running core rejects a change (for example kill-switch with `include`
split-tunnel), the row stays at the core's authoritative value and the reason is
shown as a warning.

If the running core predates a group of settings, its rows show
`unsupported (core)` and cannot be edited. Restart the core with the newer
binary to enable them.

## See also

- [Navigation & Keybindings](/usage/navigation)
- [Configuration Files Reference](/reference/configuration)
- [CLI Reference](/reference/cli)
- [Supported Protocols & Transports](/networking/protocols)
- [Platforms & Service Management](/guide/platforms)
