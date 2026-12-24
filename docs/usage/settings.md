---
title: "Settings Reference"
description: "How the Settings screen is organized, and how to find and change a setting."
audience: "user"
type: "reference"
---

# Settings Reference

The Settings tab (<kbd>5</kbd> or <kbd>[</kbd> / <kbd>]</kbd>) shows a tree of
sections on the left and the settings of the selected group on the right. Press
<kbd>/</kbd> to search every setting by name, section, or group; <kbd>Enter</kbd>
jumps to the match. On narrow terminals the two panels collapse into one list
with section headers. Keybindings and mouse actions are owned by
[Navigation & Keybindings](/usage/navigation).

The same values are available from the terminal:

```bash
whoisthat settings list
whoisthat settings set split-tunnel=exclude kill-switch=true
whoisthat settings set theme=tokyo-night log-level=debug
```

Defaults, allowed values, ranges and config keys are owned by
[Configuration Files Reference](/reference/configuration); CLI keys are owned by
the [CLI Reference](/reference/cli).

---

## Sections and groups

| Section | Group | Settings |
| :--- | :--- | :--- |
| Connection | Autoconnect | Autoconnect, Autoconnect mode |
| Appearance | Display | Theme, Show IP |
| Logging | Levels | Verbose TUI log, Log level |
| Profile tests | Engine | Test method, Test samples, Test concurrency, Test timeout, Test endpoint |
| Profile tests | Automation | Auto-test on refresh |
| Subscription & HWID | HWID | HWID enabled, HWID (read-only), Reset HWID (action) |
| Subscription & HWID | Headers | User-Agent |
| Startup & updates | Service | Autostart |
| Startup & updates | Updates | Check for updates |
| Network | Interface | TUN name, TUN MTU |
| Network | Leak protection | Kill Switch, Split tunnel |
| Network | DNS | DNS servers |
| Network | Anti-DPI masks | Fragment and Noise rows |
| Network | WARP | WARP, Profile, Import profile, Clear profile |

Autostart cycles through the backends detected on the host; the available
backends and their behavior are described in
[Platforms & Service Management](/guide/platforms).

Several rows cycle through fixed TUI presets: **Test samples** (`1`, `3`, `5`,
`10`), **Test concurrency** (`4`, `8`, `16`, `32`, `64`), **Test timeout**
(`3`, `5`, `10`, `15` seconds), **Test endpoint** (`cloudflare`, `gstatic`,
`bing`), and **Fragment: packets** (`tlshello`, `1-1`, `1-2`, `1-3`). The CLI
and `config.json` accept other valid values, including any valid `N-M` range.

The **Anti-DPI masks** group adds global Xray fragmentation and UDP noise. It
takes effect on the next connect; an active connection keeps its current masks.
Provider masks always win. The mask fields and their precedence are owned by
[Supported Protocols & Transports](/networking/protocols).

### WARP

The **WARP** group in **Network** contains everything for the optional
[Cloudflare WARP overlay](/networking/warp) (`VPN → WARP`):

| Row | Kind | Meaning |
| :--- | :--- | :--- |
| **WARP** (CLI key `warp`) | toggle | Saved enable intent. Toggle with <kbd>Enter</kbd>/<kbd>Space</kbd>; it is not optimistic and updates from the core reply (`saved, applies on next connect` when pending). With no saved profile, toggling opens the import popup instead of sending a doomed request. |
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
| `... (saved, applies on next connect)` | Saved setting differs from the running session and will apply on the next `connect`. |
| `○ off · active · off after reconnect` | WARP was disabled in saved settings while the current session still uses WARP; reconnect to turn it off. |
| `not configured · active · off after reconnect` | The saved profile was cleared while the current session still uses WARP; reconnect to release the old session.

When connected and the saved setting or profile differs from the active session,
the row appends `(saved, applies on next connect)`. Changes apply on your **next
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

### Inline caution footnotes

High-impact or risky settings have a short caution footnote. When such a row is
selected (in the wide two-panel view, the compact single-list view, or search
results), the settings panel shows the footnote in yellow/warning style in its
existing **one-line bottom footer bar** instead of the keybinding reminder. It
reuses the same fixed-height footer line, so list height and mouse click row
positions do not move. Selecting a row without a note restores the keybinding
help (`j/k navigate  │  Tab panels  │  Enter change  │  / search`).

The caution footnotes are:

| Setting | Footnote shown | Meaning |
| :--- | :--- | :--- |
| **WARP**, **Profile**, **Import profile**, **Clear profile** (`Network → WARP`) | `Experimental: needs UDP relay, hurts calls/games, applies on next connect` + action-specific notes | WARP chains VPN → WARP for privacy only; hurts real-time traffic and applies on next connect. Profile/Import/Clear notes explain encrypted storage, the 16 KiB local file bound, and that clearing disables WARP on the next connect. See [Trade-offs and downsides](/networking/warp#trade-offs-and-downsides). |
| **TUN MTU** (`Network → Interface`) | `Change only if you know why: wrong MTU stalls downloads (next connect)` | Changing TUN MTU without a reason can cause packet-size black holes or slow stalls; takes effect on next connect/reload, not a hot per-packet tweak. |
| **Kill Switch** (`Network → Leak protection`) | `Blocks non-VPN traffic and stays armed after disconnect` | Reminder that firewall blocking persists after disconnect until explicitly turned off or reconnected. |
| **Split tunnel** (`Network → Leak protection`) | `include conflicts with kill-switch; exclude bypasses VPN` | `include` is incompatible with the armed kill-switch, and `exclude` sends listed apps direct outside the VPN. |
| **DNS servers** (`Network → DNS`) | `Custom DNS must stay reachable with kill-switch armed` | Unreachable custom resolvers break name resolution when the kill-switch only permits allowlisted servers. |
| **Fragment: enabled** (`Network → Anti-DPI masks`) | `Anti-DPI only if needed: fragment masks may add latency or break servers` | Anti-DPI fragment masking helps bypass DPI on some networks but can slow or break connections to servers that reject it. |
| **Noise: enabled** (`Network → Anti-DPI masks`) | `Anti-DPI only if needed: noise adds traffic overhead` | Noise padding consumes extra bandwidth and is only needed where DPI filtering requires it. |

---

## Changing values

<kbd>Enter</kbd> or <kbd>Space</kbd> activates a row: it toggles a boolean,
cycles a choice, opens the text editor, or runs the **Reset HWID** action.
Editable rows are marked with `✎`. Changes are saved immediately to
`~/.config/whoisthat/config.toml` (TUI options) and synchronized over IPC to
`~/.config/whoisthat/config.json` (core options; WARP state instead lives in
encrypted `db/warp.json`). The daemon is authoritative
for core values: the screen follows its replies rather than applying changes
optimistically.

If the running core predates a group of settings, its rows show
`unsupported (core)` and cannot be edited. Restart the core with the newer
binary to enable them.

## See also

- [Navigation & Keybindings](/usage/navigation)
- [Configuration Files Reference](/reference/configuration)
- [CLI Reference](/reference/cli)
- [Supported Protocols & Transports](/networking/protocols)
- [Platforms & Service Management](/guide/platforms)
