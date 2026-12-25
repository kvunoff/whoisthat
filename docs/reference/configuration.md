---
title: "Configuration Files Reference"
description: "`config.toml`, `config.json`, setting keys, defaults, and data paths."
audience: "operator"
type: "reference"
---

# Configuration Files Reference

WhoisThat stores user preferences, daemon network rules, and encrypted credentials in standardized XDG configuration and data paths.

---

## TUI configuration (`config.toml`)

**Location**: `~/.config/whoisthat/config.toml`

Manages client-side settings, visual preferences, and IPC endpoint resolution:

```toml
# Port used when connecting via legacy TCP (default: 4897)
core_tcp_port = 4897

# Host for legacy TCP connection (default: "127.0.0.1")
# Must be a loopback host; remote TCP is not supported.
core_host = "127.0.0.1"

# Legacy one-shot migration flag: promotes the old TUI autoconnect into the
# core's autoconnect-enabled setting. Runtime autoconnect lives in config.json.
autoconnect = false
autoconnect_migrated = false

# Last connected group/profile (used for autoconnect and CLI toggles)
last_group_id = 0
last_profile_id = 0

# Last seen core version from the IPC handshake (display fallback only)
core_version = "0.7.1"

# Display public IP address in the header
show_ip = true

# Public IP detection method: dns (DNS reflector) or stun (STUN Binding).
# IPv4 and IPv6 are queried independently; IPv6 is left unavailable when the
# host has no IPv6 route.
ip_lookup = "dns"

# Provider for the selected method.
# dns:  cloudflare (default), google, opendns
# stun: cloudflare (default), google, twilio
ip_provider = "cloudflare"

# Active color palette: graphite-dark, graphite-light, tokyo-night, dracula
theme = "graphite-dark"

# Verbose TUI file logging. When false, the TUI level is capped at warn
# (errors always, warnings unless log_level = "error"); when true, it receives
# log_level and above.
log_enabled = false

# Minimum log severity: error, warn, info, debug, trace.
# Changing it in Settings applies to the TUI immediately and, while
# core_log_level is empty (or an env override is active), sends it to the
# running core over IPC. CLI/direct edits take effect on the next TUI start.
log_level = "warn"

# Core-only log level; empty = inherit log_level. Changing it in Settings sends
# the explicit level to the running core immediately; CLI/direct edits take
# effect on the next TUI start/spawn. RUST_LOG / WHOISTHAT_LOG_LEVEL override
# both for one session.
core_log_level = ""

# Terminal emulator used when the desktop launcher starts the TUI.
# Empty = auto-detect: $TERMINAL, then common emulators (alacritty, ghostty,
# kitty, foot, wezterm, konsole, ...), then the system default
# (xdg-terminal-exec / x-terminal-emulator).
# Include flags if the emulator needs them: terminal = "wezterm start --"
terminal = ""

# Latency test method: tcp, http-get, http-head
test_method = "http-get"

# Test engine parameters (mirrored to the core over IPC).
# The TUI cycles fixed presets for samples/concurrency/timeout/endpoint;
# CLI or direct config edits accept other valid values (e.g. timeout 1..120,
# any http(s) endpoint). See docs/usage/settings.md.
test_concurrency = 16
test_timeout_seconds = 5
test_samples = 3
test_endpoint = "https://cp.cloudflare.com/generate_204"
auto_test_on_subscribe = true

# Check GitHub for a newer stable TUI release at startup (at most once every 4 hours)
check_updates = true

# Release the user asked not to be reminded about (without the "v" prefix)
skipped_version = ""

# Unix time of the last network check (service field)
last_update_check = 0

# Last release seen on GitHub (service field, without the "v")
latest_version = ""

# Last visited Settings section/group and expanded sections (service fields)
last_settings_section = ""
last_settings_group = ""
last_settings_expanded = []

# Tab shown on startup: profiles, routing, traffic, logs, settings or last.
# With "last", last_tab (service field) is used; invalid values fall back to profiles.
startup_tab = "profiles"
last_tab = ""

# Traffic display units (bytes|bits) and chart window in seconds
# (TUI presets 60/120/300; CLI/config accept 30..600).
traffic_units = "bytes"
traffic_window = 60

# Initial Logs tab filter/source/auto-scroll.
logs_default_level = "all"   # all, error, warn, info, debug, trace
logs_default_source = "core" # core, tui
logs_autoscroll = true

# UI symbol set (unicode|ascii) and mouse capture (mouse takes effect after restart).
symbols = "unicode"
mouse = true

# Interface name for TUN adapter (mirrors core configuration)
tun_name = "whoisthattun"

# State of Kill-Switch firewall protection
kill_switch_enabled = false

# Custom Unix socket path (blank = runtime-dir default, see below)
ipc_socket_path = ""

# Connect via legacy loopback TCP instead of Unix Domain Socket
# (core_host must be loopback)
use_tcp = false
```

`RUST_LOG` or `WHOISTHAT_LOG_LEVEL` (a bare level or `whoisthat=debug`) overrides
`log_enabled`, `log_level` and `core_log_level` for the current session and
applies the level to the core; nothing is written back to this file.

### Public IP lookup

`ip_lookup` chooses the protocol and `ip_provider` the provider:

- **DNS** (`dns`, default): `cloudflare` (default) queries the Cloudflare
  `whoami.cloudflare` CH TXT service; `google` queries
  `o-o.myaddr.l.google.com` TXT against Google's authoritative servers;
  `opendns` queries `myip.opendns.com` A/AAAA and tries public OpenDNS
  resolvers in turn if one returns no answer.
- **STUN** (`stun`): `cloudflare` (default) tries UDP port 3478 then UDP port
  53; `google` uses port 19302; `twilio` uses port 3478.

The provider must match the selected method. Changing or resetting `ip_lookup`
without `ip_provider` keeps a provider supported by both methods and otherwise
resets it to `cloudflare`; explicitly setting an incompatible pair is rejected
by the CLI. IPv4 and IPv6 are queried independently over matching sockets with
bounded timeouts. If the host has no IPv6 route the IPv6 lookup fails fast and
the TUI shows IPv4 only; stale addresses are cleared when a lookup or provider
change fails. Twilio's STUN endpoint has no IPv6 address. The TUI refreshes
while `show_ip = true`; `whoisthat ip` performs one lookup and reports each
family (see [CLI Reference](/reference/cli#systemd-links-and-utilities)).

### Saving, backup and recovery

The TUI and CLI update `config.toml` with a read-modify-write under an advisory
lock (`config.toml.lock`, mode `0600`), changing only the fields you edited so
concurrent TUI and CLI changes do not overwrite each other. Known keys are
updated in place: comments, key order and unknown keys are preserved. Unknown
keys are reported as a warning (stderr in the CLI, a startup warning in the
TUI) and ignored for behavior. The file is written atomically with mode `0600`.

Before a valid `config.toml` is replaced, its previous contents are kept as
`~/.config/whoisthat/config.toml.bak` (last known good copy). If `config.toml`
cannot be parsed:

- the TUI starts with in-memory defaults and shows **Repair Settings** while
  leaving the damaged file untouched until you choose: <kbd>Enter</kbd>
  restores `config.toml.bak` when a valid backup exists and moves the damaged
  file aside as `config.toml.corrupt-<timestamp>`; <kbd>Esc</kbd> continues with
  defaults and also renames the damaged file to
  `config.toml.corrupt-<timestamp>` so later saves are unblocked;
- the CLI prints a warning to stderr and local mutating settings commands (for
  example `whoisthat settings set theme=...`) refuse to overwrite the invalid
  file until it is repaired or moved aside.

Manual recovery: copy `config.toml.bak` over `config.toml` only after
confirming the backup parses, or move the damaged file aside so the next start
creates defaults. A `.bak` is only created from a previously valid config; if
no backup exists, no backup is invented from the broken file.

Set `check_updates = false`, run `whoisthat settings set check-updates=off`, or
set `WHOISTHAT_NO_UPDATE_CHECK=1` to disable the GitHub release check. The
environment override is session-only and is not written to `config.toml`.

The check itself is a single unauthenticated `GET` of
`https://github.com/kvunoff/whoisthat/releases/latest` (the version is read
from the redirect target; no GitHub token is sent), at most once every four
hours. Development builds are detected by executable path (`/target/debug/`,
`/target/release/`, or under `$CARGO_HOME/bin`) and never check. Note that
`make install-dev` / `make DEV=1 install` / `install.sh --dev` install
debug-profile binaries from `/usr/bin`, so they are classified as a normal
`install.sh` installation and still perform update checks unless disabled.
**Check for updates now** in **Settings → Startup & updates → Updates**
ignores the four-hour throttle and reports the result (`No newer release
found`, a cached update popup, or an error) immediately; it is disabled by
`WHOISTHAT_NO_UPDATE_CHECK`, `WHOISTHAT_TEST_MODE=1` and path-detected
development builds. When a newer release is known, the popup suggests the
update command for your install source: a pinned `--release vX.Y.Z` install.sh
download, `apt install whoisthat` when the kvunoff PPA is configured, the
direct `.deb`/`.rpm` asset otherwise, or your AUR helper package.

---

## Core daemon configuration (`config.json`)

**Location**: `~/.config/whoisthat/config.json`

Auto-generated and synchronized by the Go core daemon:

```json
{
  "socks-port": 3090,
  "http-port": 3091,
  "core-tcp-port": 4897,
  "test-port-range": {
    "start": 3095,
    "end": 30120
  },
  "dns-servers": [
    "1.1.1.1",
    "8.8.8.8",
    "2606:4700:4700::1111",
    "2001:4860:4860::8888"
  ],
  "tun-name": "whoisthattun",
  "tun-mtu": 1400,
  "disable-transparent-huge-pages": false,
  "hwid-enabled": true,
  "hwid": "1fb1e0141ab3e35a",
  "user-agent": "whoisthat/v0.7.1",
  "kill-switch-enabled": false,
  "autoconnect-enabled": false,
  "autoconnect-group-id": 0,
  "autoconnect-profile-id": 0,
  "autoconnect-mode": "proxy",
  "split-tunnel": {
    "mode": "off"
  },
  "test-config": {
    "concurrency": 16,
    "timeout-seconds": 5,
    "samples-per-test": 3,
    "test-endpoint": "https://cp.cloudflare.com/generate_204",
    "auto-test-on-subscribe": true
  },
  "anti-dpi": {
    "fragment": {
      "enabled": false,
      "packets": "tlshello",
      "length": "100-200",
      "interval": "10-20"
    },
    "noise": {
      "enabled": false,
      "type": "rand",
      "packet": "50-100",
      "delay": "10-16"
    }
  },
  "tcp-enabled": false
}
```

`ipc-socket-path` is omitted while empty (`omitempty`) and only appears when a custom socket path is configured.

### Key Parameter Explanations:
* **`dns-servers`**:
  * Used for resolving remote proxy hostnames (queries configured servers sequentially and merges A/AAAA answers).
  * Injected into Xray's `freedom` (direct) outbound domain resolver when a Happ profile does not provide its own DNS section.
  * In TUN mode without Happ DNS (manual routing or profiles without DNS fields), the **first IPv4/IPv6** entries are targeted by the legacy kernel-level DNS hijack.
  * When the active Happ profile supplies DNS, its `RemoteDNS*` / `DomesticDNS*` servers take precedence; `dns-servers` are only used as a fallback. Happ DNS uses the reserved sink addresses `198.18.0.53` / `fd00::53` rather than the configured resolvers.
  * Changing `dns-servers` through `set-network-settings` takes effect on the next connect. Live reconciliation applies only to a Happ profile change or a split-tunnel mode change, not to this setting.
* **`tun-mtu`**: MTU of the Xray native TUN inbound and the kernel `whoisthattun` interface. Default `1400`, allowed range `1280..1500` (1280 is the minimum IPv6 link MTU per RFC 8200; 1500 is Ethernet). Applies on the next connect; an active connection keeps its current MTU.
* **`tcp-enabled`**: Opens the opt-in loopback TCP IPC listener (`127.0.0.1:4897` / `[::1]:4897`) in addition to the Unix socket. TCP requires the token from `ipc.token` and is intended for trusted local scenarios; it cannot distinguish local users, so a local process can occupy its connection slots without completing the handshake. TCP and UDS limits are independent, and the TUI/CLI on UDS are not affected by a TCP flood. See [Security & Cryptography](/architecture/security).
* **`socks-port` / `http-port`**: loopback proxy listen ports, each `1..65535`
  and distinct from each other and `core-tcp-port` (avoid overlapping
  `test-port-range` so latency-test instances do not collide with them).
  Defaults `3090` and `3091`. Change them through `set-proxy-ports` (TUI
  **Network → Interface** or `whoisthat settings set socks-port=1080
  http-port=8080`); the next connect or live reload uses the new ports, while
  the current session keeps its ports until then. Requires the `proxy-ports`
  IPC feature. Invalid values loaded from `config.json` fall back to these
  defaults.
* **`disable-transparent-huge-pages`**: When `true`, the daemon calls `prctl(PR_SET_THP_DISABLE)` at startup; the setting is inherited by Xray and other children. Default `false` means "do not touch", so an inherited THP setting is preserved. Change it through `set-memory-settings` (TUI **Network → Interface → Disable THP** or `whoisthat settings set disable-transparent-huge-pages=true`); the effect requires a core restart. The effect depends on the kernel THP mode; it does not change the system-wide policy. Requires the `memory-settings` IPC feature. See [Memory Footprint](/reference/memory) for measured RAM impact.
* **`test-port-range`**: Ephemeral port boundary leased dynamically for concurrent latency test instances, the stats API listener and the WARP loopback probe inbound (`warpProbePort`).
* **`split-tunnel.mode`**: Can be `"off"`, `"exclude"`, or `"include"`.
* **`anti-dpi`**: Global fragment/noise masks. `fragment.packets` is
  `tlshello` or any `N-M` range with `1 <= N <= M <= 2147483647`; the TUI only
  cycles four presets, but arbitrary ranges are a supported feature.
  `fragment.length` is `1..65535`, `fragment.interval` and `noise.delay` are
  `0..60000` ms. `noise.type` is `rand`, `str`, `base64`, or `hex`; for `rand`,
  `noise.packet` is a length range `1..4096`, otherwise it is a literal payload
  of at most 4096 bytes. Invalid values loaded from disk are replaced per-field
  with the defaults; an invalid block type resets the whole block. See
  [Supported Protocols & Transports](/networking/protocols) for transport and
  precedence behavior, and [Settings Reference](/usage/settings) for the screen.

### Setting keys via CLI

`whoisthat settings` is the single entry point for both files. Core-authoritative keys are read from
`application-state` and written through
IPC; local keys are written to `config.toml`.

| CLI key | File / backend | Notes |
| :--- | :--- | :--- |
| `kill-switch`, `split-tunnel`, `autoconnect`, `autoconnect-mode` | core (`config.json`) | applied live; the daemon is authoritative |
| `kill-switch-armed` | core (`application-state`) | read-only; actual kernel state (`kill-switch-enabled` is the intent) |
| `autoconnect-profile` | core | explicit target, persisted as `autoconnect-group-id` / `autoconnect-profile-id` |
| `tun-name` | core (`config.json`) | applies on the next reconnect |
| `hwid-enabled`, `user-agent` | core (`config.json`) | subscription headers |
| `test.concurrency`, `test.timeout`, `test.samples`, `test.endpoint`, `test.auto-on-subscribe` | core (`config.json` → `test-config`) | sanitized by the daemon; the CLI re-reads state afterwards |
| `anti-dpi.fragment.enabled`, `anti-dpi.fragment.packets`, `anti-dpi.fragment.length`, `anti-dpi.fragment.interval`, `anti-dpi.noise.enabled`, `anti-dpi.noise.type`, `anti-dpi.noise.packet`, `anti-dpi.noise.delay` | core (`config.json` → `anti-dpi`) | applies on the next connect; `noise.packet` depends on `noise.type`; sanitized by the daemon |
| `warp` | core (`application-state.warp` / `set-warp`, saved in encrypted `db/warp.json` — **not** in `config.json` or `config.toml`) | `CoreOptional` boolean (`true`/`false`, `on`/`off`); applies on the next connect. `set`/`toggle` fail with an `unsupported` error on a core without WARP while `get` prints `"unsupported"` (exit `0`); `get`/`toggle` fail when `warp.error` is non-empty. Profile import/deletion/status: `whoisthat warp` ([CLI Reference](/reference/cli#cloudflare-warp)). |
| `tun-mtu`, `socks-port`, `http-port` | core (`config.json`) | TUN MTU applies on the next connect; proxy ports (`set-proxy-ports`) apply on the next connect/reload and require the `proxy-ports` feature. |
| `dns-servers` | core (`config.json` key `dns-servers`) | sent via `set-network-settings` with `tun-mtu`; applies on the next connect. |
| `disable-transparent-huge-pages` | core (`config.json` key `disable-transparent-huge-pages`) | sent via `set-memory-settings` (`memory_settings` block in `application-state`); persists immediately, applies after the next core restart; requires the `memory-settings` feature. |
| `theme`, `show-ip`, `ip-lookup`, `ip-provider`, `log-enabled`, `log-level`, `core-log-level`, `terminal`, `startup-tab`, `symbols`, `mouse`, `traffic-units`, `traffic-window`, `logs-default-level`, `logs-default-source`, `logs-autoscroll`, `test-method`, `check-updates` | TUI (`config.toml`) | `core-log-level` empty inherits `log-level`; `terminal` empty auto-detects; `mouse` applies after restart; `ip-provider` must match `ip-lookup` (`dns`: cloudflare/google/opendns, `stun`: cloudflare/google/twilio); changing `ip-lookup` resets an incompatible provider to `cloudflare`; CLI edits apply on the next TUI start |
| `core.host`, `core.port`, `core.use-tcp`, `core.socket` | TUI (`config.toml`) | affects the next CLI/TUI connection |

```bash
whoisthat settings list --json
whoisthat settings set split-tunnel=exclude kill-switch=true
whoisthat settings set theme=tokyo-night log-level=debug
whoisthat settings set kill-switch=false --force   # unverifiable firewall: remove best-effort
```

`kill-switch-enabled` in `config.json` is the user's intent. The actual state is
reported as `kill_switch_armed` in `application-state`; if they disagree, the
rules could not be installed or inspected (see `core.log` and
`whoisthat doctor`).

Pick the terminal the desktop launcher opens (`terminal`). An empty value restores
auto-detection; emulators that need flags can be given as a command prefix:

```bash
whoisthat settings set terminal=alacritty
whoisthat settings set 'terminal=wezterm start --'
whoisthat settings set terminal=
```

---

## Xray runtime

WhoisThat uses a pinned **Xray-core v26.11.9**. The core looks for the runtime
in `~/.local/share/whoisthat/runtimes/xray/v26.11.9/`. If it is missing, it
downloads the official release archive from GitHub, falls back to the
`ghfast.top` mirror for the archive, and fetches the official `.dgst` file
**only from GitHub**. The SHA-256 is verified before the archive is unpacked; a
missing or mismatched checksum aborts the install.

If `/usr/local/bin/xray` or `/usr/bin/xray` exists and exactly matches the
pinned version, the core adopts the system binary. Hysteria2 support is compiled
into the pinned Xray build, so no separate `hysteria` binary is required.

If the runtime is missing and cannot be downloaded (for example offline), the
core emits a high-priority `warn` event with an installation hint; connect-time
errors forward the underlying error to the client.

---

## Data and cache storage directories

| Directory Path | Content & Purpose | Permissions |
| :--- | :--- | :---: |
| `~/.local/share/whoisthat/db/` | AES-256-GCM encrypted database: `routing.json`, optional `warp.json` (WARP profile), and per-group directories (`groups/<id>/group_config.json`, profile files). The daemon `config.json` lives in `~/.config/whoisthat/`. | `0700` |
| `~/.local/share/whoisthat/db/warp.json` | Optional encrypted WARP profile and saved on/off intent (see [WARP overlay storage](#warp-overlay-storage-warpjson)). Absent until first saved profile. | `0600` |
| `~/.local/share/whoisthat/backups/db-YYYYMMDD/` | Daily database snapshot (last three kept) used by **Repair WhoisThat** on the next start. | `0700` |
| `~/.config/whoisthat/config.json.bak` | Last known good copy of the daemon settings; `config.json` is never replaced by defaults when it cannot be parsed. | `0600` |
| `~/.config/whoisthat/config.toml` | TUI/CLI settings (`config.toml`); comments, key order and unknown keys are preserved on updates. | `0600` |
| `~/.config/whoisthat/config.toml.bak` | Last known good TUI settings, written before a valid `config.toml` is replaced. | `0600` |
| `~/.config/whoisthat/config.toml.lock` | Advisory lock serializing concurrent `config.toml` read-modify-write updates. | `0600` |
| `~/.config/whoisthat/config.toml.corrupt-<timestamp>` | Damaged `config.toml` kept aside when continuing with defaults or restoring `.bak`; never deleted automatically. | `0600` |
| `~/.local/share/whoisthat/db/routing.json` | Global manual routing rules shared by groups that inherit them. | `0600` |
| `~/.local/share/whoisthat/db/groups/<id>/routing/manual.json` | Custom manual routing rules for one group (`manual_routing_mode = "custom"`). | `0600` |
| `~/.config/whoisthat/db.key` | 32-byte cryptographic master key. | `0600` |
| `/etc/whoisthat/authorized.d/<uid>` | Root-written allowlist entry: a uid may start `whoisthat-core` with network capabilities. Manage with `authorize-core --add/--remove/--remove-all/--list`. | `0644` |
| `/var/lib/whoisthat/run.lock` | Host-wide `flock` that keeps exactly one core alive. | `0644` |
| `~/.local/share/whoisthat/runtimes/xray/v26.11.9/` | Pinned official Xray-core binary (versioned runtime directory). | `0755` |
| `~/.config/whoisthat/geo/` | Global routing databases (`geoip.dat`, `geosite.dat`). | `0755` |
| `~/.local/share/whoisthat/db/groups/<id>/routing/geo/<profile_id>/<version>/` | Isolated Happ routing profile geo assets. | `0700` |
| `$XDG_RUNTIME_DIR/whoisthat/core.sock` | Active Unix Domain Socket IPC endpoint. Resolution order: `/run/whoisthat/<uid>/whoisthat/core.sock`, then `$XDG_RUNTIME_DIR/whoisthat/core.sock`, then `/tmp/whoisthat-<uid>/whoisthat/core.sock`. The init backend uses the canonical `/run/whoisthat/<uid>` path with no fallback. | `0600` |
| `$XDG_RUNTIME_DIR/whoisthat/ipc.token` | Shared secret required by the opt-in TCP IPC transport (64 hex chars). | `0600` |

## WARP overlay storage (`warp.json`)

The optional Cloudflare WARP overlay stores its configuration in
`$XDG_DATA_HOME/whoisthat/db/warp.json` (`~/.local/share/whoisthat/db/warp.json`
by default) inside the encrypted database directory — **not** in `config.json`.
`AppConfig` has no WARP key: neither `config.json`, `config.json.bak`,
`config.toml`, `application-state`, logs nor `doctor` contain the WARP private key.

Properties of `warp.json`:

- **Contents**: a single `WarpRecord` holding `enabled` (saved boolean intent)
  and `profile` (private key, addresses, peer public key, optional preshared key,
  endpoint, optional `reserved` bytes, `allowed_ips`, `mtu`, `keep_alive`).
  Keeping intent and profile in one file makes a `set-warp` toggle or import one
  atomic update.
- **In-memory cache**: the core reads and decrypts `warp.json` once and caches
  the decoded record (or its error) under `db.mu`; `LoadWarp` returns deep
  copies. `SaveWarp`, `UpdateWarp`, `DeleteWarp`, database startup
  (`Initialize`) and snapshot restore invalidate the cache, so `set-warp`,
  `clear` and `restore-db` take effect immediately. A manual edit of
  `warp.json` while the core is running is not observed until the core restarts
  (or the cache is invalidated through one of those commands). The cache is
  memory-only and never contains plaintext on disk.
- **Encryption and writes**: AES-256-GCM wrapper `{"ciphertext": "<base64...>"}`
  with a non-empty string `ciphertext` and **no plaintext fallback**, mode
  `0600`, written atomically (temp file + `fsync` + rename + directory `fsync`).
  No special migration runs: the file is created encrypted on first save and is
  absent while no profile is configured.
- **Client and IPC management**: clients read state from `application-state.warp`
  and write through IPC `set-warp` (wire schemas in
  [IPC & Wire Protocol](/reference/protocol)). The CLI and TUI expose it as:
  - `whoisthat settings get/set/toggle/list warp` and the TUI **Network → WARP**
    group (toggle plus Profile display, Import profile and Clear profile
    actions): this `warp` key is a `CoreOptional` core setting backed by
    `warp.json`, **not** a key in `config.json` or `config.toml`. The TUI import
    action reads a local path (max 16 KiB, keys never displayed); API
    registration is not built in. On an old core without
    `application-state.warp` the client prechecks support before sending
    `set-warp` and reports `unsupported` (CLI) or `unsupported (core)` (TUI).
  - `whoisthat warp import <file>` (or `whoisthat warp import -` for stdin):
    validates non-empty, ≤ 16 KiB input before connecting, then imports it with
    `enabled` omitted (keeps saved intent; a first import defaults to disabled).
  - `whoisthat warp clear`: disables WARP and deletes `warp.json` (idempotent).
  - `whoisthat warp status [--json]`: read-only status (`Session::open`, never
    spawns a core); shows `error` with priority and never prints keys.

  Command syntax, flags, exit codes and `--json` output are owned by
  [CLI Subcommands & Flags](/reference/cli#cloudflare-warp).
- **Next-connect semantics**: `set-warp` writes only saved state; an active
  session keeps its `connect`-time snapshot and reloads reuse it (re-probing the
  handshake). New settings apply on the next `connect`
  (`application-state.warp.pending` signals that difference while connected).
  `application-state.warp.active` becomes true only after the connect/reload
  handshake probe succeeds; all-failed `connect` stays closed and disconnected.

Stage-1 limits (full rules and carrier/transport allowlists in
[Cloudflare WARP Overlay](/networking/warp)): exactly one VPN proxy outbound
(share-link or single-proxy managed JSON), dual-stack WARP addresses (IPv4 +
IPv6), full `AllowedIPs` coverage of both families, `MTU` fixed at `1280` (TUN
MTU stays `tun-mtu`, default `1400`), TCP-based carrier protocol/transport
allowlists, and no multi-proxy-outbound JSON, balancers selecting the carrier,
`routing.script`, foreign `dialerProxy` chains, or a provider inbound/outbound or
rule using the reserved `warp-probe-in` tag or probe port. `set-warp` validates
the WireGuard profile itself; carrier, routing and probe compatibility are
checked at `connect`/preflight/TUN reload. Successful `connect`/reload requires
a passing handshake probe, and failed connect candidates are retried
automatically within the probe budget.

### Corrupted `warp.json` blocks `connect`

A present but unreadable `warp.json` is never treated as "WARP off". `LoadWarp`
returns an error and `connect` fails closed with `warn` key `connect-failed`
**even if** the saved intent inside a readable record would have been
`enabled: false`.

`application-state.warp` then reports:

- `enabled: false` and `configured: false` (placeholders), `pending` omitted
  (`false`), `active` reflecting the live runtime snapshot if an older session
  is still running, and `error` set to a sanitized message;
- `error` takes **priority** over displaying `off` or `not configured` in clients.

Error classes and `db_status` (details in
[Data & Encryption](/architecture/data-and-encryption#warp-profile-file)):

- Malformed wrapper (plaintext JSON, missing/empty/non-string `ciphertext`, or
  truncated JSON): `warp.error`, while `db_status` stays `ok` (not degraded).
- Non-empty valid-string `ciphertext` that fails base64 decode or AES-GCM
  decryption: `warp.error` **and** `db_status.state: "read-only"` in the same
  `application-state` (core marks the DB degraded).
- Decrypts cleanly but holds an invalid record/profile: `warp.error` without
  degrading `db_status`.

A read-only/degraded DB refuses WARP saves and toggles, but permits deleting
only `warp.json` via `clear`.

### Recovering a corrupted `warp.json`

1. **Delete the damaged WARP file**: run `whoisthat warp clear` (or send `set-warp`
   `{"clear": true}` from a custom IPC client). `clear` runs before `LoadWarp`, is
   idempotent, removes only `warp.json`, and works on corrupted or undecryptable
   files and in a read-only/degraded DB. Over raw IPC, do not combine `clear` with
   `enabled` or `wireguard_config` (rejected with `set-warp-failed`).
2. **Clear the read-only flag if decryption failed**: deleting the file
   invalidates the cached WARP result, but does not reset the DB degraded flag.
   Restart the core (`whoisthat core restart`) or restore a database snapshot so
   `db_status` returns to `ok`. Then verify
   `db_status` before importing.
3. **Import a valid WireGuard profile again**: run `whoisthat warp import <file>`
   (or use the TUI **Network → WARP → Import profile** action)
   and enable it with `whoisthat settings set warp on` (or over IPC `set-warp` with
   `wireguard_config` plus `enabled: true`). Alternatively, if you prefer a
   known-good backup over deleting, restore the database snapshot first (see
   [Maintenance](/guide/maintenance#manual-database-restore)).

### Daily snapshots and WARP state

Daily snapshots (`backups/db-YYYYMMDD/`) hardlink-copy the `db/` tree, so they
include `warp.json` whenever it exists at snapshot time. Snapshots are taken at
core startup, at most once per day (`snapshotAfterStartup` calls
`snapshotDaily(false)`, which keeps an already-existing snapshot for today; a
forced replacement happens only to replace a legacy plaintext snapshot). This
means:

- A `warp.json` **created after today's snapshot** is not added to today's
  snapshot on normal same-day restarts; it first appears in **tomorrow's** (the
  next day's) startup snapshot, or in a later day's first snapshot. (Exception:
  if today's existing snapshot is detected to contain legacy plaintext files,
  startup forces a snapshot replacement and rebuilds today's snapshot from the
  current `db/` tree.)
- A `warp.json` **updated after today's snapshot** is replaced by rename
  (atomic write), which breaks the hardlink: today's snapshot keeps the older
  file version from snapshot time, not the new one.
- **Restore returns the snapshot-time WARP state**: restoring a snapshot
  invalidates the in-memory WARP cache and brings back the `warp.json` (and
  saved `enabled`/profile) as it was in that snapshot — or leaves no `warp.json`
  if none existed then. Importing a new profile right after a restore overwrites
  the restored WARP record.

## See also

- [Data & Encryption](/architecture/data-and-encryption)
- [Cloudflare WARP Overlay](/networking/warp)
- [Maintenance, Upgrading & Recovery](/guide/maintenance)
- [IPC & Wire Protocol](/reference/protocol)
