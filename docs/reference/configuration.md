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
core_version = "0.6.2"

# Display public IP address in the header
show_ip = true

# Active color palette: graphite-dark, graphite-light, tokyo-night, dracula
theme = "graphite-dark"

# Verbose TUI file logging. When false, the TUI level is capped at warn
# (errors always, warnings unless log_level = "error"); when true, it receives
# log_level and above.
log_enabled = false

# Minimum log severity: error, warn, info, debug, trace.
# Applied to the TUI immediately and to the running core over IPC.
# RUST_LOG / WHOISTHAT_LOG_LEVEL override both log settings for one session.
log_level = "warn"

# Terminal emulator used when the desktop launcher starts the TUI.
# Empty = auto-detect: $TERMINAL, then common emulators (alacritty, ghostty,
# kitty, foot, wezterm, konsole, ...), then the system default
# (xdg-terminal-exec / x-terminal-emulator).
# Include flags if the emulator needs them: terminal = "wezterm start --"
terminal = ""

# Latency test method: tcp, http-get, http-head
test_method = "http-get"

# Test engine parameters (mirrored to the core over IPC)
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
`log_enabled`/`log_level` for the current session and applies the level to the
core; nothing is written back to this file.

Set `check_updates = false`, run `whoisthat settings set check-updates=off`, or
set `WHOISTHAT_NO_UPDATE_CHECK=1` to disable the GitHub release check. The
environment override is session-only and is not written to `config.toml`.

The check itself is a single unauthenticated `GET` of
`https://github.com/kvunoff/whoisthat/releases/latest` (the version is read
from the redirect target; no GitHub token is sent), at most once every four
hours. Development builds (`cargo run`, `~/.cargo/bin`) never check. When a
newer release is known, the popup suggests the update command for your
install source: a pinned `--release vX.Y.Z` install.sh download, `apt install
whoisthat` when the kvunoff PPA is configured, the direct `.deb`/`.rpm`
asset otherwise, or your AUR helper package.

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
  "user-agent": "whoisthat/v0.6.2",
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
* **`disable-transparent-huge-pages`**: When `true`, the daemon calls `prctl(PR_SET_THP_DISABLE)` at startup; the setting is inherited by Xray and other children. Default `false` means "do not touch", so an inherited THP setting is preserved. It is file-only: there is no IPC command or TUI row, and a change requires a daemon restart. The effect depends on the kernel THP mode; it does not change the system-wide policy. See [Memory Footprint](/reference/memory) for measured RAM impact.
* **`test-port-range`**: Ephemeral port boundary leased dynamically for concurrent latency test instances.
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
| `theme`, `show-ip`, `log-enabled`, `log-level`, `terminal`, `test-method` | TUI (`config.toml`) | |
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
| `~/.local/share/whoisthat/db/` | AES-256-GCM encrypted database: `routing.json` and per-group directories (`groups/<id>/group_config.json`, profile files). The daemon `config.json` lives in `~/.config/whoisthat/`. | `0700` |
| `~/.local/share/whoisthat/backups/db-YYYYMMDD/` | Daily database snapshot (last three kept) used by **Repair WhoisThat** on the next start. | `0700` |
| `~/.config/whoisthat/config.json.bak` | Last known good copy of the daemon settings; `config.json` is never replaced by defaults when it cannot be parsed. | `0600` |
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
