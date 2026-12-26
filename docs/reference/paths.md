---
title: "Files, Directories & Paths"
description: "Every configuration, data, runtime, log, backup, and autostart path used by WhoisThat."
audience: "user"
type: "reference"
---

# Files, Directories & Paths

WhoisThat keeps user preferences, the encrypted database, logs, snapshots,
runtimes, and integration files in a small set of XDG directories plus a few
system-managed paths. This page is the complete inventory. Run
`whoisthat paths` on your machine to print every path resolved for your current
environment, its existence state, and a one-line description. It is read-only
and works offline: it checks path metadata, reads the optional
`ipc-socket-path` value from `config.json`, and never modifies files or prints
file contents (the shared CLI startup also loads `config.toml` for settings).

## Contract

The command uses the client's user-path helpers (and this resolution order):

```text
<config>  = $XDG_CONFIG_HOME/whoisthat   or ~/.config/whoisthat
<data>    = $XDG_DATA_HOME/whoisthat     or ~/.local/share/whoisthat
<base>    = /run/whoisthat/<uid>         preferred when private (0700);
            else $XDG_RUNTIME_DIR;       else $TMPDIR/whoisthat-<uid>
<runtime> = <base>/whoisthat
<tmp>     = $TMPDIR/whoisthat-<uid>
```

Run it as your normal user; `sudo`/`pkexec` is refused so root `$HOME` can
never be mixed with your real uid's runtime directory. Under a normal login
these paths match the core's XDG paths (the core also follows `$HOME` for
config/data when configured that way by the same user).

The init backend always uses `/run/whoisthat/<uid>` with no fallback. The
client honours `ipc_socket_path` (and `use_tcp`) in `config.toml`; the core
honours `ipc-socket-path` in `config.json` (the `core_socket` entry reflects
that core value). `<uid>` is the real user id, `<group_id>`, `<profile_id>`,
`<routing_profile_id>`, `<version>` and `<timestamp>` are placeholders in
pattern entries.

```bash
whoisthat paths
whoisthat paths --json
```

`--json` returns one object:

```json
{
  "paths": [
    {
      "id": "config_toml",
      "group": "client",
      "kind": "file",
      "owner": "client",
      "path": "/home/you/.config/whoisthat/config.toml",
      "exists": true,
      "description": "TUI and CLI settings; ..."
    },
    {
      "id": "config_toml_corrupt",
      "group": "client",
      "kind": "pattern",
      "owner": "client",
      "path": "/home/you/.config/whoisthat/config.toml.corrupt-<timestamp>",
      "description": "Damaged config.toml kept aside ..."
    }
  ]
}
```

`kind` is `directory`, `file`, `socket`, or `pattern`. `owner` is `client`,
`core`, `shared`, or `system`. `group` is one of `roots`, `client`, `core`,
`database`, `runtime`, `logs`, `runtime-assets`, `autostart`, or `system`.
`exists` is present only for concrete paths; it is omitted for patterns and
when metadata cannot be read. `id`, `group`, `kind`, `owner`, and `description`
are stable. Paths are absolute except for an explicitly relative
`ipc-socket-path` override in `config.json`, which is shown verbatim because the
core uses it verbatim.

### Roots

| Path | Kind | Owner | Purpose |
| :--- | :--- | :--- | :--- |
| `<config>` | directory | shared | Configuration root: settings, master key, core log, geo assets. `0700` when created by the core. |
| `<data>` | directory | shared | Data root: encrypted database, snapshots, Xray runtimes, TUI log. |
| `<base>` | directory | shared | Runtime base chosen by the resolution order above. |
| `<runtime>` | directory | shared | Active runtime directory: IPC socket, token, locks and transient state (`0700`). |
| `/run/whoisthat/<uid>/whoisthat` | directory | shared | Canonical runtime directory; required by the init backend. |
| `<tmp>` | directory | shared | Fallback log/runtime directory; `0700`, owned by the current user. |
| `<tmp>/whoisthat` | directory | shared | Last-resort runtime directory when neither the canonical nor XDG runtime directory is usable. |

### Client configuration and state

| Path | Kind | Mode | Owner | Purpose |
| :--- | :--- | :---: | :--- | :--- |
| `<config>/config.toml` | file | 0600 | client | TUI/CLI settings; comments, unknown keys and key order are preserved. |
| `<config>/config.toml.bak` | file | 0600 | client | Last known good copy, written before a valid config is replaced. |
| `<config>/config.toml.lock` | file | 0600 | client | Advisory lock for concurrent config updates. |
| `<config>/config.toml.corrupt-<timestamp>` | pattern | original | client | Damaged config kept aside (renamed, permissions unchanged); never deleted automatically. |
| `<config>/autostart-backend` | file | 0600 | client | Selected autostart backend: `systemd`, `init`, or `desktop`. |
| `<config>/autostart` | file | 0600 | client | Init-backend autostart marker. |
| `<config>/core-{start,stop,restart,run}` | pattern | 0600 | client | Session-scoped lifecycle markers for the init wrapper. |
| `<config>/core.pid` | file | 0600 | client | PID of the core started by the init wrapper; used for TERM/KILL fallback. |

### Core daemon configuration

| Path | Kind | Mode | Owner | Purpose |
| :--- | :--- | :---: | :--- | :--- |
| `<config>/config.json` | file | 0600 | core | Daemon settings: ports, tun-name/MTU, kill-switch intent, autoconnect, split-tunnel, tests, anti-DPI. |
| `<config>/config.json.bak` | file | 0600 | core | Last known good daemon settings. |
| `<config>/config.json.bak.prev` | file | 0600 | core | Previous generation of `config.json.bak`. |
| `<config>/config.json.corrupt-<timestamp>` | pattern | 0600 | core | Damaged daemon config saved aside before the next write. |

### Encrypted database, snapshots and recovery

Every database file is encrypted with AES-256-GCM unless noted otherwise.
`<config>/db.key` is the 32-byte master key; it lives outside `<data>/db` so a
copy of the data directory alone cannot decrypt the database.

| Path | Kind | Mode | Owner | Purpose |
| :--- | :--- | :---: | :--- | :--- |
| `<config>/db.key` | file | 0600 | core | AES-256-GCM master key. Back it up with the database and never share it. |
| `<config>/db.key.stale-<timestamp>` | pattern | 0600 | core | Key quarantined after a decryption failure before the valid key was restored. |
| `<data>/db/.key` | pattern | 0600 | core | Legacy co-located key; migrated to `db.key` and removed on startup. |
| `<data>/db/` | directory | 0700 | core | Encrypted profile, group, routing and WARP database. |
| `<data>/db/config.json` | file | 0600 | core | Encrypted DB index: last group id and group order. |
| `<data>/db/routing.json` | file | 0600 | core | Encrypted global manual routing rules. |
| `<data>/db/warp.json` | file | 0600 | core | Optional encrypted Cloudflare WARP record (intent + profile); no plaintext fallback. |
| `<data>/db/groups/` | directory | 0700 | core | Per-group directories. |
| `<data>/db/groups/<group_id>/` | pattern | 0700 | core | One subscription or manual group. |
| `<data>/db/groups/<group_id>/group_config.json` | pattern | 0600 | core | Group metadata: subscription state, name, profile order, routing selection. |
| `<data>/db/groups/<group_id>/<profile_id>.json` | pattern | 0600 | core | Profile metadata: name, protocol, host/address, URI, test results. |
| `<data>/db/groups/<group_id>/xray/<profile_id>.json` | pattern | 0600 | core | Provider Xray config for managed JSON profiles. |
| `<data>/db/groups/<group_id>/routing/manual.json` | pattern | 0600 | core | Custom manual routing rules for a group. |
| `<data>/db/groups/<group_id>/routing/profiles/<routing_profile_id>.json` | pattern | 0600 | core | Happ routing profile (rules, DNS, selectors). |
| `<data>/db/groups/<group_id>/routing/geo/<routing_profile_id>/<version>/` | pattern | 0700 | core | Plaintext provider geo assets: `geoip.dat`, `geosite.dat`, optional `geoip-global.dat` / `geosite-global.dat`. |
| `<data>/db/groups/.new-<group_id>-<pid>-<nano>` | pattern | — | core | Transient group staging; siblings `.old-*`, `.del-*`, `.geo-staging-*`; cleaned on startup. |
| `<data>/db.restore-<pid>-<nano>` | pattern | 0700 | core | Interrupted snapshot-restore staging; reconciled on next core start. |
| `<data>/db.broken-<timestamp>` | pattern | 0700 | core | Previous database kept after restore/recovery. |
| `<data>/db.orphan-<timestamp>` | pattern | 0700 | core | Quarantined incomplete restore or old database copy. |
| `<data>/backups/` | directory | 0700 | core | Daily database snapshots (last three kept). |
| `<data>/backups/db-YYYYMMDD/` | pattern | 0700 | core | One encrypted snapshot (hardlink copy; includes `warp.json` when present). |
| `<data>/backups/db-YYYYMMDD.tmp` | pattern | — | core | In-progress snapshot staging; ignored and cleaned after a crash. |

### Runtime IPC and locks

| Path | Kind | Mode | Owner | Purpose |
| :--- | :--- | :---: | :--- | :--- |
| `<runtime>/core.sock` | socket | 0600 | shared | Unix Domain Socket IPC endpoint (`config.json` `ipc-socket-path` overrides it). |
| `<runtime>/core.lock` | file | 0600 | core | Per-user flock enforcing one core per user session. |
| `<runtime>/ipc.token` | file | 0600 | core | 64-hex shared secret for the opt-in loopback TCP IPC transport. |
| `<runtime>/runner.sock` | socket | 0600 | shared | Per-user split-tunnel runner socket on non-systemd hosts. |
| `<runtime>/rp_filter.state` | file | 0600 | core | Saved `rp_filter` state for TUN teardown/uninstall cleanup. |

### Logs

| Path | Kind | Mode | Owner | Purpose |
| :--- | :--- | :---: | :--- | :--- |
| `<config>/core.log` | file | 0600 | core | Primary daemon log (lumberjack, 20 MB, up to two backups). |
| `<config>/core-YYYY-MM-DDTHH-MM-SS.mmm.log` | pattern | 0600 | core | Rotated daemon log backup. |
| `<tmp>/core.log` | file | 0600 | core | Fallback daemon log when `<config>` is not writable. |
| `<tmp>/core-YYYY-MM-DDTHH-MM-SS.mmm.log` | pattern | 0600 | core | Rotated fallback daemon log. |
| `<data>/core-crash.log` | file | 0600 | core | Unhandled Go panic/fatal output; rotated at startup above 1 MB. |
| `<data>/core-crash.log.1` | file | 0600 | core | Previous crash log after rotation. |
| `<data>/tui.log` | file | 0600 | client | TUI log (rotated on write at 10 MiB, one `.1` backup). |
| `<data>/tui.log.1` | file | 0600 | client | Previous TUI log; removed at startup when older than a week. |
| `<tmp>/tui.log` | file | 0600 | client | Fallback TUI log when `<data>` is not writable. |
| `<tmp>/tui.log.1` | file | 0600 | client | Previous fallback TUI log. |

Log format, rotation, clearing and verbosity rules are owned by
[Log Viewer & Diagnostics](/usage/logs).

### Xray runtime and geo assets

| Path | Kind | Mode | Owner | Purpose |
| :--- | :--- | :---: | :--- | :--- |
| `<data>/runtimes/xray/` | directory | 0755 | core | Managed Xray runtime versions (current and one previous kept). |
| `<data>/runtimes/xray/v<version>/` | directory | 0755 | core | Pinned Xray runtime directory; the exact version is printed by `whoisthat paths`. |
| `<data>/runtimes/xray/v<version>/xray` | file | — | core | Managed Xray binary; verified against `xray.sha256` before execution. |
| `<data>/runtimes/xray/v<version>/xray.sha256` | file | 0600 | core | SHA-256 digest of the managed binary. |
| `<config>/geo/` | directory | 0755 | core | Global geo databases used by routing rules. |
| `<config>/geo/geoip.dat` | file | — | core | Global geoip database (~10 MiB minimum). |
| `<config>/geo/geosite.dat` | file | — | core | Global geosite/domain database (~1 MiB minimum). |
| `<config>/geo/.geo-tags` | file | 0644 | core | Pinned geo tag sidecar used to refresh stale assets. |

Provider-specific geo assets live under `<data>/db/groups/<group_id>/routing/geo/`
in the database table above.

### Autostart, desktop and shell integration

| Path | Kind | Owner | Purpose |
| :--- | :--- | :--- | :--- |
| `$XDG_CONFIG_HOME/systemd/user/whoisthat-core.service` | file | client | Generated systemd user unit for the core daemon. |
| `$XDG_CONFIG_HOME/autostart/whoisthat-core.desktop` | file | client | XDG desktop autostart entry for the core daemon (`0644`). |
| `~/.local/share/applications/whoisthat.desktop` | file | client | Desktop launcher entry for the TUI (`whoisthat link register`). |
| `~/.local/share/applications/whoisthat-url.desktop` | file | client | Hidden `x-scheme-handler/wit` deep-link handler. |
| `~/.local/share/icons/hicolor/scalable/apps/whoisthat.svg` | file | client | User-level desktop integration icon. |
| `$XDG_DATA_HOME/bash-completion/completions/whoisthat` | file | client | User bash completion script when no system copy exists. |
| `~/.zfunc/_whoisthat` | file | client | User zsh completion script; add `~/.zfunc` to `fpath`. |
| `$XDG_CONFIG_HOME/fish/completions/whoisthat.fish` | file | client | User fish completion script when no system copy exists. |

### System integration

| Path | Kind | Mode | Owner | Purpose |
| :--- | :--- | :---: | :--- | :--- |
| `/etc/whoisthat/authorized.d/` | directory | — | system | Root-owned allowlist directory for capped cores. |
| `/etc/whoisthat/authorized.d/<uid>` | file | 0644 | system | Entry permitting this uid to run a core with network capabilities. |
| `/etc/whoisthat/init-user-<uid>` | file | — | system | Init-service user marker written by `install-init` on non-systemd hosts. |
| `/var/lib/whoisthat/run.lock` | file | 0644 | system | Host-wide flock keeping exactly one capped core across users. |
| `/sys/fs/cgroup/whoisthat-<uid>` | directory | 0755 | system | Root-created cgroup v2 directory for split tunneling on non-systemd hosts; chowned to the invoking `uid:gid`. |

## Examples

```bash
# All paths for the current user, grouped and with existence markers
whoisthat paths

# Machine-readable inventory; jq is optional
whoisthat paths --json
whoisthat paths --json | jq -r '.paths[] | select(.exists != true and .kind != "pattern") | .path'
```

The command exits `0` even when optional files such as `warp.json` or
`ipc.token` do not exist yet; `exists: false` means "not created at this path
yet". It never starts or contacts `whoisthat-core`.

## Notes

- **Permissions**: database/config data files created by the core/client are
  `0600` and private data directories are `0700`. Exceptions include generated
  systemd/desktop/completion files (normal filesystem modes; desktop autostart
  is `0644`), the managed Xray binary (`0755`), the `geo/` directory (`0755`)
  and `.geo-tags` (`0644`), and corrupt copies that keep the original file's
  mode. The system allowlist entry and `run.lock` are root-owned `0644`; the
  split-tunnel cgroup is root-created but chowned to your `uid:gid`. Do not
  widen permissions.
- **Client socket override**: `core_socket` shows the core side (from
  `config.json`). The client can connect elsewhere via `ipc_socket_path` or
  `use_tcp` in `config.toml`; check `whoisthat settings get core.socket` /
  `core.use-tcp` (or the `core.*` entries in `whoisthat settings list`) if the
  client is using a non-default endpoint.
- **Sensitive files**: `db.key` plus the encrypted database decrypt your
  subscriptions and credentials; `config.json`, logs and backups can contain
  tokens, server addresses and HWIDs. Inspect or redact them before sharing.
- **Backups**: daily snapshots under `<data>/backups/db-YYYYMMDD/` need the same
  `db.key` to restore. `db.broken-*` and `db.orphan-*` are recovery copies, not
  live data.
- **Fallbacks**: when `<config>` or `<data>` is not writable, logs move to
  `<tmp>`; when the canonical runtime directory is unusable, the socket/token
  move to `<runtime>` derived from `$XDG_RUNTIME_DIR` or `<tmp>/whoisthat`.
- **Transient files**: staging directories (`groups/.new-*`, `.old-*`,
  `.del-*`, `.geo-staging-*`, `db.restore-*`, `backups/*.tmp`) exist only
  during an operation or after a crash and are cleaned on startup.
- **Out of scope**: installed binaries and helpers (for example `/usr/bin` and
  `/usr/lib/whoisthat`), init service files under `/etc/init.d`, `/etc/dinit.d`
  or `/etc/runit`, and system-wide completion files are owned by your package
  manager or `install.sh`; `whoisthat paths` lists user/runtime state and the
  system-managed authorization/lock/cgroup paths that affect the client.

## See also

- [Configuration Files Reference](/reference/configuration)
- [CLI Subcommands & Flags](/reference/cli)
- [Log Viewer & Diagnostics](/usage/logs)
- [Data & Encryption](/architecture/data-and-encryption)
- [Maintenance, Upgrading & Recovery](/guide/maintenance)
