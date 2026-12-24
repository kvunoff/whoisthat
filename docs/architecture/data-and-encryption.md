---
title: "Data & Encryption"
description: "How WhoisThat stores profiles, routing, keys, snapshots, and recovery state."
audience: "developer"
type: "explanation"
---

# Data & Encryption

The core persists profiles, groups, routing and provider metadata under
`~/.local/share/whoisthat/db/`. Every file is encrypted with AES-256-GCM; the
key is stored outside that directory so copying the data directory does not
copy the key.

## Layout

```text
~/.local/share/whoisthat/
├── db/
│   ├── config.json                 # DB-level config
│   ├── routing.json                # global manual routing rules
│   ├── warp.json                   # optional encrypted WARP record (enabled + profile)
│   └── groups/<group_id>/
│       ├── group_config.json
│       ├── <profile_id>.json
│       ├── xray/<profile_id>.json  # provider JSON config for managed profiles
│       └── routing/
│           ├── manual.json         # custom per-group rules
│           └── geo/<profile_id>/<version>/
└── backups/db-YYYYMMDD/            # last three daily snapshots

~/.config/whoisthat/
├── config.toml                     # client settings
├── config.json                     # daemon settings
├── config.json.bak                 # last known good daemon settings
└── db.key                          # 32-byte master key, mode 0600
```

The exact path list is also in [Configuration](/reference/configuration).

## Encryption

`lib/crypto` uses AES-256-GCM with a random nonce per write. Files are stored as:

```json
{
  "ciphertext": "<base64 nonce + ciphertext + GCM tag>"
}
```

The key is generated with `crypto/rand` on first start and written with mode
`0600`; the database directory is `0700`. Keeping `db.key` under
`~/.config/whoisthat/` means a backup of the data directory alone cannot decrypt
the database.

## Atomic writes and permissions

`utils.AtomicWriteFile` writes to a temporary file in the same directory,
`fsync`s it, renames it, and `fsync`s the directory. A crash leaves either the
old or the new file, never a truncated one. Directory modes are tightened on
write (`0700`); file modes are `0600`.

Geo assets under the database tree use `lib/geo.copyAsset`, which writes a
temporary file and renames it over the destination. That keeps the same
hardlink-snapshot invariant: an existing snapshot never sees an in-place
rewrite.

Legacy unencrypted files are detected and migrated on startup. The migration
keeps the old key handling compatible and never overwrites a file that cannot be
read. `warp.json` is never created in plaintext and needs no migration: it is
written through `writeEncryptedJSON` on first save.

### WARP profile file

`db/warp.json` (`db/warp.go`: `LoadWarp`, `SaveWarp`, `UpdateWarp`, `DeleteWarp`)
stores one `structs.WarpRecord` (`{"enabled": bool, "profile": { ...WarpProfile }}`)
holding both the saved WARP intent and the full profile (`private_key`,
`addresses`, `peer_public_key`, optional `peer_pre_shared_key`, `endpoint`,
optional `reserved` bytes encoded as base64 in JSON, `allowed_ips`, `mtu`,
`keep_alive`). Intent and profile live in one file so `set-warp` updates them in
one atomic write and never diverges from `config.json` (`AppConfig` is unchanged;
no WARP key or key material ever enters `config.json` or `config.json.bak`).

Differences from general DB file handling:

- **Strict encrypted wrapper (no plaintext fallback).** `LoadWarp` parses the
  file strictly as a JSON object with a non-empty string `ciphertext`. It does
  **not** use the lenient `isFileEncrypted` + plaintext fallback path of legacy
  `readEncryptedJSON`: plaintext JSON, a truncated/non-object JSON value, a
  missing/empty `ciphertext`, or `"ciphertext": 123` (wrong type) is always an
  error.
- **Validation before every write.** `SaveWarp` and `UpdateWarp` run
  `ValidateWarpProfile` before encryption and `writeEncryptedJSON` (temp file,
  `fsync`, rename, directory `fsync`, mode `0600`), so an invalid profile never
  overwrites a valid `warp.json`. `UpdateWarp` runs its read-modify-write
  callback under a single `db.mu` (`loadWarpLocked`/`saveWarpLocked` without
  re-locking) on deep-copied slices, and `write=false` is a no-op that neither
  creates nor modifies the file (used by `enabled: false` when no profile is
  saved). All public DB methods acquire `db.mu`.
- **In-memory cache and invalidation.** Decoded `LoadWarp` results and errors
  are cached under `db.mu`; `LoadWarp`/`loadWarpLocked` return deep copies of
  `Addresses`, `Reserved` and `AllowedIPs` so callers cannot mutate the cached
  record. The cache is invalidated by `saveWarpLocked` (every write attempt,
  including failed validation/write), `DeleteWarp` (including `IsNotExist` and
  `fsyncDir` errors), `UpdateWarp` write attempts, the start of
  `RestoreSnapshot` (covering every exit path, including failed/recovery
  restore), `restoreSuccess`, and `Initialize`. A manual edit of `warp.json`
  while the core is running is therefore not observed until the core restarts
  or one of those commands invalidates the cache.
- **Absent vs broken.** `LoadWarp` returns `found=false, err=nil` **only** for
  `os.ErrNotExist` (no `warp.error`, WARP simply unconfigured). An existing file
  that fails parsing, decryption, or validation returns `err != nil`.

Three failure classes on `LoadWarp` map to distinct DB and IPC outcomes:

| `LoadWarp` failure | `markDegraded`? | `db_status` | `warp.error` |
| :--- | :---: | :--- | :--- |
| Malformed/plaintext/empty `ciphertext` wrapper | No | `ok` (unchanged) | Set (sanitized, no secrets) |
| Valid non-empty string `ciphertext` fails base64 decode or AES-256-GCM decryption | **Yes** | `read-only` | Set |
| Decrypts, but decrypted JSON is an invalid `WarpRecord` or fails `ValidateWarpProfile` | No | `ok` (unchanged) | Set |

`GetApplicationState` computes `Warp` **before** reading `DBStatus`, so a decrypt
failure's `markDegraded` is visible in the same `application-state` frame
(`db_status.state == "read-only"` together with `warp.error`). Any `LoadWarp`
error blocks `Connect` fail-closed (even when the caller would have wanted
`enabled: false`) and produces `WarpState` placeholder `enabled=false`,
`configured=false`, `pending=false` with `error` set and `active` read from the
live runtime snapshot.

In a degraded/read-only DB the general rule is "existing files are left
untouched": normal WARP writes (`SaveWarp`, `UpdateWarp`) are refused.
**Deliberate exception**: `DeleteWarp` (invoked by `set-warp` `clear: true`, which
is handled **before** `LoadWarp`) is allowed in a degraded DB and removes **only**
`warp.json` (unlink + directory `fsync`), never touching any other DB file. This
gives a recovery path from a corrupt WARP file. `DeleteWarp` itself does **not**
call `LoadWarp`/`markDegraded` and does **not** clear an already-set degraded
flag: after a ciphertext decrypt failure, `db_status` remains `read-only` until
the core restarts (`Initialize` with a clean/absent `warp.json`) or a snapshot
restore replaces the database. `DeleteWarp` does invalidate the cached WARP
result, so after `clear` the application state reports WARP as unconfigured
(while `db_status` may remain `read-only`); restore invalidates the cache and
clears the degraded flag on success.

## Bulk group updates

A subscription refresh or a large manual import does not rewrite the live group
file by file. The core writes the new profile files, Xray configs and
`group_config.json` into `groups/.new-<gid>-…`, then calls one `syncfs` and
swaps the directory with `renameat2(RENAME_EXCHANGE)`. Filesystems without
exchange fall back to two renames; a failed second rename is rolled back in
process and, if that also fails, recovered at the next start.

The exchange is the commit point. Before it, an error leaves the old group
readable. After it, the new group is live, so a failed parent `fsync` or cleanup
is a warning rather than a rollback. Staging directories are invisible to
`application-state`, the daily snapshot and the legacy encryption migration;
startup recovery removes leftovers and restores a group left in the fallback
`.old-*` directory. Daily snapshots hardlink regular files when the filesystem
supports it (with a copy fallback); because every database write replaces a file
by rename, later updates never mutate the snapshot. Restore still copies the
snapshot back, so the restored database does not share inodes with the backup.

Because `warp.json` updates also replace by rename, updating `warp.json` after a
daily snapshot leaves the hardlinked old inode in that snapshot untouched. A
`warp.json` first **created** after today's snapshot is not linked into today's
snapshot either (`snapshotDaily(false)` returns early when today's snapshot
already exists); it is captured by the next snapshot that is actually created
(the next day's startup snapshot). Restore uses `copyTree` (never hardlinks), so
the restored live database does not share inodes with the snapshot and restoring
returns the exact snapshot-time `warp.json` state (including its absence if
`warp.json` did not exist in that snapshot).

A JSON subscription is decoded one configuration at a time into staging. A
per-group writer lock serialises group mutations for the duration of the import
without blocking readers; `RestoreSnapshot` takes the maintenance lock and
waits for any active import, whether streaming JSON, a whole-body refresh, or a
bulk add. Progress frames are opt-in, and cancelling an import aborts staging
and leaves the previous group in place.

## Read-only degradation

If a file cannot be decrypted, `db.markDegraded` switches the database to
read-only:

- `db_status.state` becomes `read-only` and carries the error;
- writes are refused with `database is read-only: ...`;
- existing files are left untouched, so a correct key or a backup can still
  recover them.

The TUI sees this in `application-state` and offers **Repair WhoisThat**.

## Snapshots and restore

`db.snapshotDaily` creates a point-in-time snapshot at core startup, at most
once per day, under `backups/db-YYYYMMDD/`, and keeps the last three. It uses
`linkTree` to hardlink regular files when the filesystem supports it and falls
back to copying each file. A snapshot is skipped when the current key cannot
open the files or when the startup encryption migration was not clean, because
that copy could be useless or contain plaintext.

Snapshots are created after the migration (`snapshotAfterStartup`). A legacy
plaintext JSON snapshot is replaced with an encrypted one via `snapshotDaily(true)`
(`force`), which swaps the snapshot directory with `RENAME_EXCHANGE` (falling back
to remove+rename) so a failed replacement leaves the previous snapshot in place;
in that replacement case a newly created `warp.json` *would* enter today's
rebuilt snapshot. Normal startups pass `force=false` and never replace an
existing non-plaintext snapshot for today. Older plaintext snapshots are removed
after the new encrypted snapshot succeeds. `routing/geo/*.dat` assets stay open by design
and are not treated as plaintext metadata.

`RestoreSnapshot` stages a copy in `db.restore-<pid>-<nano>`, runs `syncfs` on
it, and writes a `.restore-ready` marker (`{"id": ..., "created_ns": ...}`,
where `created_ns` matches the staging name) before fsyncing the marker and the
staging directory. The marker records that the copy is complete; it is excluded
from snapshots and copies by its root-relative path, so nested files with the
same name are preserved. Only then is the staging directory swapped in with
`RENAME_EXCHANGE` (or the fallback rename pair) and the parent directory
fsynced. The previous database moves to a unique `db.broken-<timestamp>` (or
`db.broken-<timestamp>-<n>` on a name collision) and is fsynced before the
marker is removed from live and the live directory is fsynced. The marker stays
with the live database until the old copy is durable, so a crash or failure
before that point never loses the previous database.

Only directories matching `db-YYYYMMDD` count; a `.tmp` left by a crash is
ignored and cleaned up. `ListSnapshots` and the daily-snapshot scan ignore
every other name, including `.broken-*`, `.orphan-*`, and `.tmp` entries. The
in-app restore uses the newest snapshot; the CLI can select a day.

If a restore is interrupted, the next start reconciles the parent directory
before creating the database directory. An incomplete or unmarked staging
directory is never installed:

- If live exists with `.restore-ready`, every `db.restore-*` staging directory
  is moved to its own unique `db.broken-*` directory and fsynced before the
  marker is removed from live.
- If live exists without a marker, each staging directory is moved to a unique
  `db.orphan-*` directory with a warning and never restored.
- If live is missing and a valid-marker staging exists, the newest one (by
  `created_ns`, then directory name) is installed and the others are moved to
  `db.orphan-*` before the rename.
- If live is missing and no valid-marker staging exists, staging directories
  are moved to `db.orphan-*` before the newest `db.broken-*` is restored. The
  newest broken directory is chosen in local time from the nano
  `YYYYMMDD-HHMMSS.nnnnnnnnn` or legacy `YYYYMMDD-HHMMSS` name, its optional
  `-<n>` suffix, and the modification time for manual `db.broken` or
  unparseable names. If there is no broken copy either, the start fails with
  the staging paths instead of creating an empty database.

`db.broken-*` and `db.orphan-*` directories are never deleted automatically:
inspect them and remove them manually. Recovery may restore the newest
`db.broken-*` when live is missing, but `db.orphan-*` is never restored.
An empty database is never created in that window.

On current installs `db.key` lives outside the database directory and is not
part of the snapshot. Legacy layouts keep a `.key` inside the database
directory, and that file is copied by `linkTree`/`copyTree` and restored with
the database. In both cases the key and the database must match.

## Repair paths

- `config.json` is restored from `config.json.bak` (and `.prev`).
- The database is restored from the newest daily snapshot.
- A damaged file set aside during a write is kept as
  `config.json.corrupt-<timestamp>`.
- A lost key cannot be recovered; move the database and key aside and let the
  core create a new empty set.

The user-facing procedure is in
[Maintenance, Upgrading & Recovery](/guide/maintenance).

## Source map

| Area | Files |
| :--- | :--- |
| Database and key | `core/core/db/{db,init}.go` |
| Snapshots and restore | `core/core/db/snapshot.go` |
| Groups, profiles, routing | `core/core/db/{groups,profiles,routing,group_sync}.go` |
| WARP record storage | `core/core/db/warp.go` |
| Group staging and bulk add | `core/core/db/{staging,bulk}.go` |
| AES-256-GCM | `core/core/lib/crypto/` |
| Atomic writes and modes | `core/core/utils/fs.go` |
| Path resolution | `core/core/utils/paths.go`, `lib/AppConfig/storage.go` |

## See also

- [Security & Threat Model](/architecture/security)
- [Go Core Daemon](/architecture/go-core)
- [Maintenance, Upgrading & Recovery](/guide/maintenance)
- [Configuration](/reference/configuration)
- [Cloudflare WARP Overlay](/networking/warp)
