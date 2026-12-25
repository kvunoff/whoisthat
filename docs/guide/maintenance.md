---
title: "Maintenance, Upgrading & Recovery"
description: "Upgrade, downgrade, back up, repair, and uninstall WhoisThat without losing data."
audience: "user"
type: "how-to"
changed_in: "0.19.3"
---

# Maintenance, Upgrading & Recovery

WhoisThat ships as two independently versioned binaries — the Rust TUI/CLI
(`whoisthat`) and the Go daemon (`whoisthat-core`) — plus a pinned Xray runtime.
Upgrading replaces the binaries; your configuration and encrypted database are
kept.

WhoisThat also keeps last-known-good copies of its settings and daily snapshots
of the encrypted database. If a file is damaged or unreadable, the daemon does
**not** overwrite it with defaults; it reports the problem and keeps the damaged
copy for recovery.

## Check what you have

```bash
whoisthat version          # TUI + core versions
whoisthat core version     # daemon version only
whoisthat doctor           # versions, capabilities, IPC, storage
```

The doctor header also shows the **IPC protocol version**. TUI and core must
agree on it:

- over the Unix socket, a mismatched core is stopped and respawned;
- over TCP, the `hello` handshake rejects the connection.

`whoisthat-core` and the pinned Xray runtime are matched to the release that
installed them. Mixing an old `whoisthat-core` with a new TUI is what the
protocol check is for.

## Upgrade

### Installer / updater

Re-run the same command you installed with:

```bash
curl -fsSL https://raw.githubusercontent.com/kvunoff/whoisthat/main/install.sh | bash
```

By default it downloads the **latest stable release bundle**, verifies its
`SHA256SUMS`, replaces both binaries, refreshes the Xray runtime, reinstalls to
`/usr/bin`, reapplies file capabilities and removes legacy copies from
`/usr/local/bin`. No Rust or Go toolchain is required.

Useful flags:

| Flag | Effect |
| :--- | :--- |
| `--yes` | Accepted for compatibility; the installer is non-interactive |
| `--release vX.Y.Z` | Install a specific release instead of the latest one |
| `--from-source` | Build from source instead of downloading the release bundle |
| `--branch vX.Y.Z` | Build a specific tag/branch (implies `--from-source`) |
| `--local` | Build from the current checkout (implies `--from-source`) |
| `--dev` | Build debug-profile binaries for local testing (requires a source build flag) |
| `--insecure-skip-verify` | Skip release and Xray checksums (dangerous, not recommended) |
| `--skip-attestation` | Skip GitHub provenance verification (old/offline releases) |
| `--uninstall` | Remove unowned binaries, units, desktop/autostart entries and icon (data is kept) |

The installer stops the core and clears firewall/routing/TUN state during
`--uninstall`; `--uninstall` refuses to touch a package-managed install. Package
removal (`apt`/`dnf`/`pacman`) runs the same network teardown in its `prerm` /
`pre_remove` hook before files are removed. If you use a custom
`XDG_CONFIG_HOME` that is set only in a login profile (not visible to `sudo`),
also remove `$XDG_CONFIG_HOME/autostart/whoisthat-core.desktop` manually.

### Arch Linux (AUR)

The prebuilt package is recommended:

```bash
paru -Syu whoisthat-bin
# or
yay -Syu whoisthat-bin
```

To build from source instead, use `whoisthat`. The two packages conflict, so
pacman will prompt to remove the other when you switch.

If `whoisthat` was installed with `install.sh`, AUR packages refuse to install
over the files pacman does not own. Remove the script install first with
`install.sh --uninstall`, then install from the AUR.

### Ubuntu PPA

```bash
sudo apt update
sudo apt upgrade whoisthat
```

The PPA is refreshed for every release on Ubuntu 24.04 LTS (Noble) and 26.04
(Resolute).

If you installed WhoisThat as a `.deb` or `.rpm`, upgrade it with the package
manager (`apt upgrade`, `dnf upgrade`) rather than the installer.

Installations from before the authorization allowlist had no entry in
`/etc/whoisthat/authorized.d/`. Until your user is authorized, a capped core
exits with status 78. The TUI offers a `pkexec` prompt the next time it starts
the core or enables autostart, and patches the user unit with
`RestartPreventExitStatus=78`; a unit written by an older release can restart
the core until that happens. Run
`sudo /usr/lib/whoisthat/authorize-core --add $USER` to stop that immediately.
The allowlist is managed with
`sudo /usr/lib/whoisthat/authorize-core --list`, `--remove <user>` and
`--remove-all`; only one core runs per host. See
[TUN Mode & Capabilities](/networking/tun-mode) for the model.

### Manual build

```bash
make build
make install
```

`make install` installs to `/usr/bin`, applies the capabilities and adds your
user to the allowlist. If you build by hand, remember that a new `go build`
output has a new inode and **loses its capabilities**:

```bash
sudo /usr/lib/whoisthat/authorize-core --add $USER
whoisthat doctor
```

See [Build & Run](/developers/build) for the full loop.

### Update notification in the TUI

The TUI checks `github.com/kvunoff/whoisthat/releases/latest` at most once every
4 hours and shows a popup when a newer stable release exists. The last version
seen is cached, so the popup still appears on later launches without another
network request.

- Only stable TUI releases (`vX.Y.Z`) are considered; `core-v*` tags are ignored.
- The install source is detected automatically: pacman/dpkg/rpm package,
  `install.sh`, a manual copy, or a development build.
- The popup shows the update command for that source and copies it with
  <kbd>Enter</kbd>/<kbd>u</kbd>; nothing is executed from the TUI. `.deb`/`.rpm`
  commands also verify the release `SHA256SUMS`.
- <kbd>s</kbd> skips that version; <kbd>Esc</kbd> postpones until the next launch.
- Development builds detected by path (`cargo run`, `make build` with
  `/target/debug/` or `/target/release/`, or `$CARGO_HOME/bin`) and
  `WHOISTHAT_TEST_MODE=1` are never checked. Debug-profile binaries installed
  under `/usr/bin` by `make install-dev` / `install.sh --dev` are treated as an
  `install.sh` install and still check unless disabled.

Disable the check with `check_updates = false`,
`whoisthat settings set check-updates=off`, or `WHOISTHAT_NO_UPDATE_CHECK=1`.
If GitHub is unreachable, no new request is made and any previously cached
version is still shown.

## After upgrading

```bash
whoisthat doctor
whoisthat logs --level error --lines 200
```

- The encrypted database and `config.toml` are migrated automatically when
  needed; nothing is rewritten until it parses.
- A new pinned Xray release gets its own directory under
  `~/.local/share/whoisthat/runtimes/xray/`. Once a managed runtime is verified
  ready, the core keeps the current version and the newest other version
  directory as a rollback target, and removes older version directories.
  Non-version entries and files are left alone; removal failures are logged.
- Package installs upgrade the binaries through dpkg/rpm/pacman; the encrypted
  data and runtime directory live in the user's home, outside the package
  manager.
- If a profile suddenly fails, check that no stale `whoisthat-core` shadows the
  new one: `which -a whoisthat-core` should not list `/usr/local/bin`.
- Subscription groups that still use plain HTTP or a loopback address stop
  refreshing; their profiles stay, and renaming the group still works. Move the
  URL to a public HTTPS address in Edit Group or with
  `whoisthat sub url <group> --set https://…`. If the provider cannot serve
  HTTPS, the subscription cannot refresh; rotate the token because it may have
  been fetched in cleartext. `whoisthat doctor` reports groups that need a new
  URL.

## Downgrade and rollback

Install the older release explicitly:

```bash
curl -fsSL https://raw.githubusercontent.com/kvunoff/whoisthat/main/install.sh | bash -s -- --release vX.Y.Z
```

AUR users can install an older package version with their helper's
downgrade/cache support (`whoisthat-bin` or `whoisthat`). PPA users can pin an
older version explicitly:

```bash
sudo apt install whoisthat=<version>-1~ubuntu24.04.1
```

When TUI and core versions no longer match the same protocol, the TUI respawns
the daemon instead of attaching to it.

An older core accepts plain HTTP subscription URLs again. The database format
does not change, so downgrading keeps profiles; rotate a token that may have
been fetched over HTTP while the old core was running.

## What gets backed up

| Path | Contents | Kept |
| :--- | :--- | :--- |
| `~/.config/whoisthat/config.json.bak` | Last known good daemon settings | One generation (+ `.prev`) |
| `~/.config/whoisthat/config.toml.bak` | Last known good TUI settings (`config.toml`) | One generation (written before a valid config is replaced) |
| `~/.local/share/whoisthat/backups/db-YYYYMMDD/` | Encrypted database snapshot (includes `warp.json` when it existed at snapshot time) | Last three days |
| `~/.config/whoisthat/db.key` | AES-256-GCM master key | **Not** backed up automatically |

Snapshots are point-in-time copies of the database, created when the core
starts, at most once per day; the last three are kept. On filesystems that
support hardlinks, regular files are hardlinked; otherwise the core falls back
to copying. Because database writes replace files by rename, later updates do
not mutate an existing snapshot. A `db-YYYYMMDD.tmp` directory left by a crash
is not a valid snapshot and is removed on the next start. Restore stages the
snapshot next to the database, writes a completion marker, and swaps it in
only after the copy is synced, so the live database and the backup do not
share inodes and an incomplete staging copy is never installed. The previous
database is kept as `db.broken-<timestamp>` (or `db.broken-<timestamp>-2`,
`-3`, … if that name already exists). An interrupted restore is finished or
quarantined on the next start: complete staging can become live, staging next
to a marked live database is moved to `db.broken-*`, other staging is kept as
`db.orphan-*`, and the newest `db.broken-*` can be put back when no live
database exists. With no live database, no valid staging, and no `db.broken-*`,
startup fails with `db.restore-*` kept for manual inspection instead of creating
an empty database. `db.broken-*` and `db.orphan-*` are never deleted
automatically; inspect them and remove them manually after recovery.
`db.orphan-*` is never restored automatically.

For an encrypted database the snapshot files stay encrypted and can only be
restored with the same `db.key`. A snapshot is skipped when the current key
cannot open the database or when the startup migration was incomplete. A
database from a pre-encryption release is migrated before its snapshot; legacy
plaintext JSON snapshots are replaced with encrypted ones and older plaintext
days are removed after the new snapshot succeeds. `routing/geo/*.dat` assets
remain open by design.

WARP profiles saved in `db/warp.json` are part of the encrypted database and are
included in daily snapshots and database backups/restores (back up `db.key` too,
or the restored `warp.json` cannot be decrypted). The core caches the decoded
WARP record in memory: `set-warp`, `warp clear`, `restore-db` and a core restart
invalidate it, but a manual edit of `warp.json` while the core is running is not
seen until one of those happens. Keep snapshot timing in mind:

- Snapshots are taken at core startup, at most once per day; an existing snapshot
  for today is normally kept on same-day restarts.
- `warp.json` is updated by atomic rename, which breaks the hardlink to today's
  snapshot: **updating or toggling a saved WARP profile after today's snapshot
  does not change today's snapshot** — the snapshot keeps the version from when
  it was taken.
- A `warp.json` **created after today's snapshot** (first WARP import of the day)
  is not in today's snapshot and appears in the next snapshot that is created
  (normally the next day's startup snapshot). Rare exception: if today's
  snapshot still contains legacy plaintext files, startup replaces today's
  snapshot with a fresh encrypted copy of the current database.
- Restoring a snapshot returns `warp.json` (and its saved `enabled` intent and
  profile) **as of that snapshot's time** — rolling back a newer profile or
  enabled toggle made after that snapshot, and leaving no `warp.json` if none
  existed then. Restore invalidates the cached WARP record and clears the
  read-only/degraded DB flag on success, so the restored state is visible
  immediately. After a core restart following restore, you can re-import or
  re-toggle WARP. Hardlink and staging internals are in
  [Data & Encryption](/architecture/data-and-encryption#snapshots-and-restore).

If an import is running, restore waits for it to finish. Cancel the import with
`whoisthat sub cancel <group>` or <kbd>Ctrl+X</kbd> if the repair prompt does not
complete.

## The Repair WhoisThat prompt

When the TUI connects and `application-state` reports `config_status` or
`db_status` as unreadable, it shows **Repair WhoisThat**:

- <kbd>Enter</kbd> restores settings from `config.json.bak` and/or the newest
  database snapshot;
- <kbd>Esc</kbd> postpones the repair and leaves the damaged files untouched for
  manual inspection.

The prompt restores the newest snapshot. The CLI can repair settings and list
or restore database snapshots without the TUI:

```bash
whoisthat core repair
whoisthat core backups
whoisthat core restore --day 20261209 --yes
```

`core repair` restores `config.json` from the last known good backup through the
running core and prints the resulting config status; a missing backup fails
immediately. `core restore` without `--day` uses the newest snapshot. These
commands need a running core and do not spawn one. The same operations are
available as IPC commands (`repair-config`, `restore-db`, `list-db-backups`) if
you are writing your own client — see [Wire Protocol](/reference/protocol).

Status values in `application-state`:

- `config_status`: `ok`, `missing`, `corrupt`, `repaired`, `orphaned`;
- `db_status`: `ok` or `read-only` (with `snapshot_at` when a snapshot exists).

Client-only preferences live in `config.toml` and use a separate prompt: if
that file cannot be parsed, the TUI offers **Repair Settings** (<kbd>Enter</kbd>
restores `config.toml.bak` when valid, <kbd>Esc</kbd> continues with defaults).
In both cases the damaged file is kept aside as
`config.toml.corrupt-<timestamp>` so later saves are unblocked. Details and
manual recovery are in
[Configuration Files Reference](/reference/configuration#saving-backup-and-recovery).

## Manual settings restore

When a core is running, `whoisthat core repair` restores the last known good
backup online. For manual recovery, stop the core/TUI first, then copy the
backup back. On non-systemd hosts use `whoisthat core stop` instead of
`systemctl --user stop`:

```bash
systemctl --user stop whoisthat-core 2>/dev/null || pkill -TERM -x whoisthat-core
cp ~/.config/whoisthat/config.json.bak ~/.config/whoisthat/config.json
chmod 0600 ~/.config/whoisthat/config.json
```

If the newest backup is unusable, try `config.json.bak.prev`. A damaged file
that was set aside during a write is kept as
`config.json.corrupt-<timestamp>`; inspect it before deleting anything.

## Manual database restore

Prefer `whoisthat core restore --day YYYYMMDD --yes` or the in-app repair. If
you need to do it by hand, keep the current directory:

```bash
systemctl --user stop whoisthat-core 2>/dev/null || pkill -TERM -x whoisthat-core
mv ~/.local/share/whoisthat/db ~/.local/share/whoisthat/db.broken
cp -a ~/.local/share/whoisthat/backups/db-YYYYMMDD ~/.local/share/whoisthat/db
```

Keep `~/.config/whoisthat/db.key` in place — the snapshot is encrypted with it.
The in-app restore does the same and automatically renames the old database to
`db.broken-<timestamp>` (adding `-2`, `-3`, … if that name exists). If a
restore was interrupted, start the core once to finish or quarantine the
staging copy; do not create an empty database by hand. Recovery may put the
newest `db.broken-*` (including a manual `db.broken` by modification time)
back when the live database is missing, but it never restores `db.orphan-*`
and never deletes either kind of directory automatically — inspect and remove
them manually after checking their contents.

### Recovering a corrupted WARP profile (`warp.json`)

If `db_status` is `read-only` or `application-state.warp` carries an `error`
message and connections fail with `connect-failed` mentioning WARP, only
`warp.json` may be damaged (a corrupted WARP file blocks `connect` even when WARP
was toggled off). Prefer restoring a database snapshot if it predates the damage
(`whoisthat core restore --day YYYYMMDD --yes` or the repair prompt above), which
also resets the read-only DB state.

To discard just the broken WARP profile without touching profiles or groups, run
`whoisthat warp clear` (equivalently, custom IPC clients can send `set-warp` with
`{"clear": true}`):

1. Run `whoisthat warp clear` (or IPC `set-warp` `{"clear": true}`). It deletes
   **only** `~/.local/share/whoisthat/db/warp.json`, works even on an
   undecryptable file and in a `read-only` database, and is safe to repeat.
2. If `db_status` became `read-only` from a decryption error, **restart the core**
   (`whoisthat core restart`) or restore a database snapshot — `clear` removes
   the file and invalidates the cached WARP error, but does not clear the core's
   read-only flag by itself.
3. Once `db_status` is `ok`, import a fresh WARP WireGuard config with
   `whoisthat warp import <file>` (and enable with `whoisthat settings set warp on`,
   or IPC `set-warp` with `wireguard_config` and `enabled: true`). Full field and
   error details are in [Configuration Files Reference](/reference/configuration#recovering-a-corrupted-warpjson) and [IPC & Wire Protocol](/reference/protocol#set-warp-behavior).

## Lost or corrupted key

`db.key` is a 32-byte random key with mode `0600`. There is no passphrase or
recovery phrase.

- If you have a backup of the key, restore it before starting the core and keep
  the mode `0600`.
- If the key is gone but the encrypted database remains, the profiles cannot be
  decrypted. Either restore both the key and the database from a backup, or move
  the old database aside and let the core generate a new key and an empty
  database:

```bash
systemctl --user stop whoisthat-core 2>/dev/null || whoisthat core stop
mv ~/.local/share/whoisthat ~/.local/share/whoisthat.old
mv ~/.config/whoisthat/db.key ~/.config/whoisthat/db.key.old
# next start generates a new key and an empty database
```

The key lives in `~/.config/whoisthat`, not in the data directory, so moving the
database alone is not enough. Re-add subscriptions afterwards. Never delete
`db.key` while copying the database — you would lose the only way to read it.

## Leftover firewall and routing rules

If the daemon crashed or the machine lost power during TUN or kill-switch
operation, rules can be left behind. The next core start runs
`ReconcileOrphanedRules()` when no other core is live and then re-arms the
kill-switch if `kill-switch-enabled` is still true, so restarting is usually
enough:

```bash
whoisthat core restart
```

Manual cleanup, if the daemon cannot start:

```bash
sudo nft delete table inet whoisthat_ks 2>/dev/null
sudo nft delete table inet whoisthat_split 2>/dev/null
sudo nft delete table ip whoisthat 2>/dev/null
sudo nft delete table ip6 whoisthat 2>/dev/null
sudo nft delete table ip whoisthat_mangle 2>/dev/null
sudo nft delete table ip6 whoisthat_mangle 2>/dev/null
ip rule show | grep -E 'table (100|200)'   # inspect before deleting
```

See [Kill-Switch](/usage/kill-switch#self-healing-and-orphaned-rules) for the
policy details.

## Diagnose before deleting

```bash
whoisthat doctor --logs
whoisthat logs --level error --lines 200
whoisthat logs --source tui --lines 200
```

`doctor --logs` reports log paths, modes, rotation, recent errors and whether
`core-crash.log` contains a previous panic. Collect that output before wiping
anything.

## Uninstall

For a script install:

```bash
curl -fsSL https://raw.githubusercontent.com/kvunoff/whoisthat/main/install.sh | bash -s -- --uninstall
```

For a package install:

```bash
sudo pacman -Rns whoisthat-bin      # or whoisthat
sudo apt remove whoisthat           # Debian / Ubuntu
sudo dnf remove whoisthat           # Fedora / RHEL
```

If you installed from the PPA, remove the repository as well:

```bash
sudo add-apt-repository --remove ppa:kvunoff/whoisthat
```

The script installer stops the user service and removes unowned binaries, the
systemd unit, and the desktop entries. It deliberately leaves files owned by
dpkg/rpm in place. Package removal only deletes package-owned files; stop the
user service first if it is running. Both paths also clear the allowlist, the
host-wide lock and the file capabilities, so a later reinstall needs
`sudo /usr/lib/whoisthat/authorize-core --add $USER` again. **Configuration and
data are preserved** either way:

- `~/.config/whoisthat/` — settings, key, logs, geo assets
- `~/.local/share/whoisthat/` — encrypted database, backups, Xray runtimes

To remove everything, including profiles and the encryption key:

```bash
rm -rf ~/.config/whoisthat ~/.local/share/whoisthat
```

::: danger Irreversible
Deleting `~/.config/whoisthat/db.key` makes the encrypted database unreadable.
Back it up before wiping the config directory.
:::

## See also

- [Platforms & Service Management](/guide/platforms)
- [Configuration Files Reference](/reference/configuration)
- [Doctor Diagnostics](/reference/doctor)
- [Cloudflare WARP Overlay](/networking/warp)
- [Troubleshooting & FAQ](/reference/troubleshooting)
