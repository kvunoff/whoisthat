---
title: "Debugging"
description: "Find log files, raise log levels, and inspect the core socket, routing, and firewall."
audience: "developer"
type: "how-to"
---

# Debugging

Start with logs, then inspect the socket and kernel state. For runtime diagnostics use `whoisthat doctor`.

## Log files

| Log File | Produced by | Lifecycle & Rotation | Default Severity |
| :--- | :--- | :--- | :---: |
| `~/.config/whoisthat/core.log` | Go Core | Lumberjack, 20 MB max, 2 backups | `info` (standalone); `warn` when spawned by the TUI |
| `$TMPDIR/whoisthat-<uid>/core.log` | Go Core | Same rotation; used when the config dir is not writable | same |
| `~/.local/share/whoisthat/tui.log` | Rust TUI | Rotated on write at 10 MiB, one `.1` backup, `0600` | `warn`; `info`+ with **Verbose TUI log** |
| `$TMPDIR/whoisthat-<uid>/tui.log` | Rust TUI | Same rotation; used when the data dir is not writable | same |
| `~/.local/share/whoisthat/core-crash.log` | Go Core | Unhandled panics/fatal errors; rotated at startup above 1 MB | always |

Both components write `YYYY/MM/DD HH:MM:SS [LEVEL] message` (no fractional seconds, so older clients can still parse `core.log`).

Normal IPC client disconnects (`EOF`, connection reset, or a closed socket, including before the TCP `hello` handshake) are debug-level records; warnings are reserved for unexpected read/parse failures and real failures.

---

## Runtime debugging and inspection

### Verbose Logging

The TUI reads `log_enabled` and `log_level` from `config.toml` and the core's
separate `core_log_level` (empty = inherit the TUI level). When `log_enabled =
false` the TUI level is capped at `warn` (errors always, warnings unless
`log_level = "error"`); enabling **Verbose TUI log** removes the cap and writes
the configured level. `RUST_LOG` or `WHOISTHAT_LOG_LEVEL` (a bare level, or
`whoisthat=debug`) overrides both TUI and core levels for the session; the
override is not saved to `config.toml`. The TUI also passes the configured core
level when spawning the core and applies changes to a running core over IPC
(`set-log-level`). In **Settings → Logging → Levels**, changing **Core log
level** sends that explicit level immediately; `inherit TUI` follows the TUI
level.

`tui.log` excludes ordinary records from third-party crates; panic records are always written. Core warnings received over IPC are mirrored into the TUI log at `info`, so they appear when the effective TUI log level is `info`, `debug`, or `trace` (set `log_level` with **Verbose TUI log** enabled, or use `RUST_LOG`/`WHOISTHAT_LOG_LEVEL`).

For a standalone daemon with debug logging:

```bash
WHOISTHAT_LOG_LEVEL=debug ./core/core/whoisthat-core
```

Without the variable a standalone daemon uses `info`. `WHOISTHAT_LOG_LEVEL=debug cargo run` enables TUI debug output for that session. Debug logs are shared with all clients of the daemon.

### Manual Socket and Daemon Inspection

```bash
# Check if the Unix domain socket is active (default)
ss -xlp | grep core.sock

# Check if legacy TCP listener is active (when tcp-enabled: true)
ss -tlnp | grep 4897

# Live tail of the core's rotating log
tail -f ~/.config/whoisthat/core.log

# Inspect active Linux policy routing rules
ip rule show
ip route show table 100
ip route show table 200

# Inspect active nftables firewall tables
nft list table inet whoisthat_split
nft list table inet whoisthat_ks
```

---

## See also

- [Log Viewer & Diagnostics](/usage/logs)
- [Doctor Diagnostics](/reference/doctor)
- [Testing](/developers/testing)
