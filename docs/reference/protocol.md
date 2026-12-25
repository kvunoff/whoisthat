---
title: "TCP & IPC Wire Protocol Reference"
description: "Complete IPC command and notification schema for WhoisThat clients."
audience: "integrator"
type: "reference"
changed_in: "0.19.5"
---

# TCP & IPC Wire Protocol Reference

This document provides a complete technical specification for the length-prefixed JSON protocol utilized by `whoisthat-core`.

---

## Wire Format

```text
┌──────────────┬───────────────────────────┐
│ 4 bytes (BE) │ JSON payload              │
│ uint32 len   │ {"msg":"...","data":{...}}│
└──────────────┴───────────────────────────┘
```

* **Length Header**: Exactly 4 bytes containing an unsigned 32-bit integer (`uint32`) in big-endian (network) byte order.
* **Payload**: UTF-8 encoded JSON object.
* **Maximum Frame**: 64 MiB on both sides. Larger frames are rejected before allocation/parsing. The pre-auth TCP `hello` is additionally capped at 64 KiB.
* **Request correlation (optional)**: a client may include an `"id"` string in a request; notifications produced while handling it carry the same `"id"`. The current TUI is event-driven and does not require it.
* **Protocol Version**: `6` (shared by `core/core/lib/version/protocol.txt`). The TCP handshake rejects a mismatch; on UDS the TUI compares `application-state.protocol_version` and kills/respawns a mismatched core instead of reattaching.

### Request correlation

A client may add an `"id"` string to a request. Every notification produced *by that request*
(`cmd.send` in the Go handlers) echoes the same `"id"`. This lets a CLI process ignore unrelated
broadcasts and other clients' events. Notifications produced by background workers are broadcast
without an id.

| Kind | Examples | Has `id` |
| :--- | :--- | :---: |
| Direct command replies | `application-state`, `group-profiles`, `db-backups`, `profile-details`, `group-added`, `group-updated`, `profiles-added`, `subscription-updated`, `routing-updated`, `kill-switch-updated`, `split-tunnel-updated`, `tun-name-updated`, `hwid-updated`, `test-config-updated`, `anti-dpi-updated`, `network-settings-updated`, `proxy-ports-updated`, `memory-settings-updated`, `warp-updated`, `is-root-answer` | yes |
| Request-scoped warnings | `warn` with keys such as `connect-failed`, `add-group-failed`, `update-group-failed`, `update-subscription-failed`, `test-group-failed`, `group-profiles-failed`, `db-backups-failed`, `db-restore-failed`, `config-repair-failed`, `set-anti-dpi-failed`, `set-network-settings-failed`, `set-proxy-ports-failed`, `set-memory-settings-failed`, `set-warp-failed` | yes |
| Opt-in progress | `subscription-progress` (broadcast to all clients; echoes the request id when the request had one) | yes, if requested with an id |
| Background/broadcast events | `status-changed`, `tun-status-changed`, `traffic-sample`, `test-progress` (after the first frame), `profile-updated` (test results), `xray-progress`, `warn died` | no |
| Commands without a reply | `die`, `cancel-tests`, `set-log-level` | — |

`subscription-progress` is broadcast to every connected client; the id only correlates it with the request. The TUI sends `update-subscription` without an id, so its progress frames are id-less.

Some commands emit **two** id-carrying frames. Wait for the terminal one, not the first:

* `update-routing` and `set-manual-routing-source` → `group-updated`, then `routing-updated`;
* `add-group` / `update-group` → `group-added` / `group-updated`, then a background `subscription-updated`;
* `set-active-routing-profile` → `group-updated`, then an async `subscription-updated`;
* `test-group` → the first `test-progress` carries the id, later progress frames are broadcasts;
* `set-warp` → request-scoped `warp-updated` (sent **only** to the requesting connection, never broadcast), then a broadcast `application-state` carrying the updated `warp`. On failure the terminal request-scoped reply may instead be `warn` `set-warp-failed` (see [set-warp behavior](#set-warp-behavior));
* `set-proxy-ports` / `set-memory-settings` → request-scoped `proxy-ports-updated` / `memory-settings-updated`, then a broadcast `application-state` carrying the updated `proxy_ports` / `memory_settings`. Validation failure may instead be request-scoped `warn` `set-proxy-ports-failed` / `set-memory-settings-failed`.

`add-group` and `update-group` may terminate with a request-scoped `warn`
instead of the success frame. The keys are `add-group-failed` and
`update-group-failed`; no group is created or changed, and no background refresh
starts. The core rejects a non-empty subscription URL unless it is a public
HTTPS URL; plain HTTP and loopback are test-only. `update-group` with an empty
`subscription_url` keeps the current URL, which lets a client rename a legacy
group; a non-empty different URL must be HTTPS. `update-subscription` on a
legacy HTTP group returns `update-subscription-failed` immediately, without
waiting for the download budget, and leaves the profile list unchanged. Warning
`content` is human-readable and not stable; match the key.

`set-kill-switch` and `set-split-tunnel` are special: the reply is authoritative and may be followed
(or preceded) by a `*-failed` warning. Compare the requested value with the reply; do not treat
warnings alone as failure. For the kill-switch the reply carries two fields: `enabled` is the
persisted intent, `armed` is the actual kernel state.
* **Socket Endpoints**:
  * **Unix Domain Socket (Default)**: mode `0600`, owned by the invoking user. Resolution order: `/run/whoisthat/<uid>/whoisthat/core.sock`, then `$XDG_RUNTIME_DIR/whoisthat/core.sock`, then `/tmp/whoisthat-<uid>/whoisthat/core.sock`. The init backend uses the canonical `/run/whoisthat/<uid>` path with no fallback.
  * **Loopback TCP (Opt-in)**: `127.0.0.1:4897` / `[::1]:4897` (when `tcp-enabled: true` in `config.json`).

### Connection status

`application-state.connection-status` is a `ProxyStatus` object. The same
object contract is used for `operation-result.connection_status` and the
payload of `status-changed`:

```json
{"connection": "connected" | "disconnected", "profile": { ... }, "connected_at": int, "reason": "string"?}
```

`connection` is `"disconnected"` when no session is active, including a
freshly started core before its proxy manager is initialized (a zero-value
manager reports `disconnected`). While disconnected, `profile` is the zero
profile and `connected_at` is `0`. While connected, `profile` identifies the
active profile and `connected_at` is the Unix timestamp of the session start.
`reason` is present only when an existing connection dropped unexpectedly.

### Connection operation results

When `application-state.ipc_features` contains `operation-result`, clients may
send `"want_result": true` in the request envelope alongside a nonempty `id`.
This is supported by `connect`, `disconnect`, `enable-tun` and `disable-tun`.
`set-warp` does **not** support `want_result` and never produces an
`operation-result` frame.
The core sends one `operation-result` to the requesting connection, echoing its
`id`. Its data contains `operation`, `ok`, `connection_status` (the same
`connection-status` object as `application-state.connection-status`; see
[Connection status](#connection-status)), and `tun_enabled`. A failed operation
includes `error` with `key` and `content`. The key is the command name with
`-failed` appended, or `invalid-request` for a malformed request. A failure
can leave the previous session running or leave the core disconnected. Use
the returned status to tell which happened.

Connection and TUN broadcasts still go to all clients. They can describe
independent changes, including a subprocess exit after a successful operation.
On older cores, use the legacy broadcasts and request-scoped warnings.

When `ipc_features` contains `config-state`, `application-state.proxy_ports`
reports the configured `socks_port` and `http_port` on loopback. Zero means
the listener is disabled. `db-snapshots` advertises `list-db-backups` and the
optional `day` field on `restore-db`. `state-profile-summary` advertises
`profile_mode: "summary"` on `get-application-state`. `group-profiles`
advertises the paginated `get-group-profiles` command. The `autoconnect.target` field in `application-state`
and the `target` in `autoconnect-updated` hold a profile reference
`{"group_id": int, "id": int}` when configured. Connecting interactively
leaves the saved target unchanged. `set-autoconnect-failed` reports a failed
write, followed by the authoritative `autoconnect-updated` state. The `warp`
feature advertises the `set-warp` command and the `warp` block in
`application-state` (plus the `warp-updated` request-scoped reply). WARP support
is additive on protocol version `6`, which is unchanged.

`proxy-ports` advertises `set-proxy-ports` and its request-scoped
`proxy-ports-updated` reply; `application-state.proxy_ports` already carries the
configured `socks_port`/`http_port`. `memory-settings` advertises
`set-memory-settings`, its request-scoped `memory-settings-updated` reply, and
the optional `memory_settings` block (`{"disable_transparent_huge_pages": bool}`)
which is absent on older cores. Both are additive on protocol version `6`.

### TCP authentication handshake

UDS clients are authenticated by filesystem permissions. The opt-in TCP transport additionally requires a token that the core writes to `$XDG_RUNTIME_DIR/whoisthat/ipc.token` (`0600`). The first frame on a TCP connection must be:

```json
{"msg":"hello","data":{"token":"<64 hex chars>","protocol_version":6}}
```

The core replies with `{"msg":"hello-ok","data":{"protocol_version":6}}` or `{"msg":"hello-error","data":{"error":"..."}}` and closes the connection. Commands sent before a successful handshake are never processed. Broadcasts start only after `hello-ok`; a pre-auth client receives none. TCP and UDS connection counts are capped independently; excess TCP connections are closed before a handler starts.

---

## Client Commands (Client → Core)

| Command (`msg`) | `data` Parameter Object | Expected Response / Notification |
| :--- | :--- | :--- |
| `hello` | `{"token": "string", "protocol_version": int}` | `hello-ok` / `hello-error` (TCP only, must be first) |
| `get-application-state` | `{"profile_mode": "summary"?}` | `application-state`. Omitted/`"full"` keeps the full profile list and broadcasts; `"summary"` omits profiles, sets `profiles_omitted` and is sent only to the requester. Requires `state-profile-summary`; older cores ignore the field and return **and broadcast** the full state. |
| `get-profile-details` | `{"id": int, "group_id": int}` | `profile-details` (sanitized stream metadata for a managed JSON profile) |
| `get-group-profiles` | `{"group_id": int, "offset": int?, "limit": int?}` | `group-profiles` page. `offset` indexes the effective profile-ID list; `limit` defaults to 200 and is capped at 1000. Request-scoped; requires `group-profiles`. |
| `set-log-level` | `{"level": "error" \| "warn" \| "info" \| "debug" \| "trace"}` | No reply (fire-and-forget); an invalid value emits `warn` with key `set-log-level-failed` |
| `connect` | `{"profile": {"id": int, "group_id": int}}` | `status-changed` |
| `disconnect` | `{}` | `status-changed` |
| `add-profiles` | `{"uris": "string", "group_id": int}` | `profiles-added` |
| `delete-profiles` | `{"profiles": [{"id": int, "group_id": int}]}` | `profiles-deleted` |
| `reorder-profiles` | `{"group_id": int, "profile_ids": [int, ...]}` | `profiles-reordered` |
| `reorder-groups` | `{"group_ids": [int, ...]}` | `groups-reordered` |
| `move-profile` | `{"profile_id": int, "from_group_id": int, "to_group_id": int}` | `profile-moved` |
| `test-profile` | `{"profile": {"id": int, "group_id": int}, "method": "string", "sample_count": int?}` | `profile-updated` |
| `enable-tun` | `{}` | `tun-status-changed` |
| `disable-tun` | `{}` | `tun-status-changed` |
| `is-root` | `{}` | `is-root-answer` |
| `update-profile` | `{"Profile": {"id": int, "group_id": int}, "Name": "string"}` | `profile-updated` |
| `update-group` | `{"id": int, "name": "string", "subscription_url": "string", "auto_update": bool?, "update_interval": int?}` | `group-updated` |
| `add-group` | `{"name": "string", "subscription_url": "string"}` | `group-added` |
| `delete-group` | `{"id": int}` | `group-deleted` |
| `update-subscription` | `{"group_id": int, "progress": bool?}` | `subscription-updated` (+ optional `subscription-progress` when `progress: true`) |
| `cancel-subscription` | `{"group_id": int}` | The active import ends with `subscription-updated` `{"cancelled": true}`; no active import emits `warn` with key `cancel-subscription-failed` |
| `set-tun-name` | `{"tun_name": "string"}` | `tun-name-updated` |
| `set-hwid` | `{"enabled": bool, "user_agent": "string", "reset": bool}` | `hwid-updated` |
| `get-routing` | `{"group_id": int}` (`0` = Global) | `routing-updated` |
| `update-routing` | `{"group_id": int, "config": { ... }}` | `routing-updated` (+ `group-updated` when an inheriting group becomes custom) |
| `set-manual-routing-source` | `{"group_id": int, "source": "inherit" \| "custom"}` | `group-updated` & `routing-updated` |
| `die` | `{}` | Terminates the core daemon cleanly. |
| `set-kill-switch` | `{"enabled": bool, "force": bool?}` | `kill-switch-updated` (`{"enabled": bool, "armed": bool}`) |
| `set-split-tunnel` | `{"mode": "off" \| "exclude" \| "include"}` | `split-tunnel-updated` |
| `set-autoconnect` | `{"enabled": bool, "group_id": int, "profile_id": int, "mode": "proxy" \| "tun"}` | `autoconnect-updated` |
| `test-group` | `{"group_id": int, "method": "string", "sample_count": int?}` | `test-progress` & `profile-updated` |
| `cancel-tests` | `{}` | Cancels all active and pending latency tests. |
| `set-test-config` | `{"config": {"concurrency": int, "timeout_seconds": int, "samples_per_test": int, "test_endpoint": "str", "auto_test_on_subscribe": bool}}` | `test-config-updated` |
| `set-anti-dpi` | `{"config": {"fragment": {"enabled": bool, "packets": "str", "length": "str", "interval": "str"}, "noise": {"enabled": bool, "type": "str", "packet": "str", "delay": "str"}}}` | `anti-dpi-updated` (sanitized config); invalid values emit `warn` with key `set-anti-dpi-failed` |
| `set-network-settings` | `{"config": {"tun_mtu": int, "dns_servers": ["str"]}}` | `network-settings-updated` (persisted block); invalid values emit `warn` with key `set-network-settings-failed`. Both fields are written atomically, so clients read the current `application-state` and change only the field they edit. |
| `set-proxy-ports` | `{"socks_port": int, "http_port": int}` | Request-scoped `proxy-ports-updated` (`{"socks_port": int, "http_port": int}`), then a broadcast `application-state` with updated `proxy_ports`. Both ports are validated (`1..65535`, distinct, not `core-tcp-port`) and written atomically; applied on the next connect/reload. Invalid values emit request-scoped `warn` with key `set-proxy-ports-failed`. Requires the `proxy-ports` feature. |
| `set-memory-settings` | `{"config": {"disable_transparent_huge_pages": bool}}` | Request-scoped `memory-settings-updated` (`{"config": {"disable_transparent_huge_pages": bool}}`), then a broadcast `application-state` with updated `memory_settings`. Persisted immediately and applied at core startup; no validation errors are currently possible, and persistence failures are logged by the core (the handler reserves `set-memory-settings-failed` for future validation failures). Requires the `memory-settings` feature. |
| `set-warp` | `{"enabled": bool?, "wireguard_config": "string"?, "clear": bool?}` | Request-scoped `warp-updated` (`{"state": { ...WarpState }}`), then a broadcast `application-state` with updated `warp`. Errors emit request-scoped `warn` with key `set-warp-failed` (see [set-warp behavior](#set-warp-behavior)). Requires the `warp` feature. |
| `import-happ-routing` | `{"group_id": int, "link": "string"}` | `subscription-updated` or `warn` |
| `set-group-routing-mode` | `{"group_id": int, "mode": "auto" \| "manual" \| "subscription"}` | `group-updated` |
| `set-active-routing-profile` | `{"group_id": int, "profile_id": "string"}` (`"off"` deactivates) | `group-updated`, then `subscription-updated` after any geo refresh |
| `delete-routing-profile` | `{"group_id": int, "profile_id": "string"}` | `subscription-updated` |
| `repair-config` | `{}` | Restores `config.json` from the last known good copy and broadcasts a full `application-state` with the request id. On failure broadcasts `warn` with key `config-repair-failed` (also with the id). |
| `list-db-backups` | `{}` | `db-backups` with valid daily snapshots, newest first. **Request-scoped:** only the requesting connection receives it. Requires `db-snapshots`. |
| `restore-db` | `{"day": "YYYYMMDD"?}` | Replaces the encrypted database with the requested snapshot, or the newest one when `day` is omitted/empty, and replies with `application-state`. `day` requires `db-snapshots`; older cores ignore it and restore the newest snapshot. |

### Request-scoped replies

On a core that advertises the matching feature (`db-snapshots`,
`group-profiles`, `state-profile-summary`, `proxy-ports`, or `memory-settings`),
`db-backups`, `group-profiles`, an `application-state` requested with
`profile_mode: "summary"`, `proxy-ports-updated`, and `memory-settings-updated`
are sent only to the connection that issued the request; they are never
broadcast. `warp-updated` is likewise request-scoped on cores with the `warp`
feature (see [set-warp behavior](#set-warp-behavior)). Full `application-state`
replies (including the TUI's attach request) and mutation notifications still
go to every client. An older core ignores `profile_mode` and broadcasts the
full state; it does not know the new commands.

Clients should correlate a reply with their request `id`; a client that does
not issue one of these requests never sees the frame. This matters because the
TUI applies any `application-state` it receives and treats an unknown `msg` as
an error event. [IPC & Event Flow](/architecture/ipc-flow) explains the client
rules for choosing between full and summary state.

### `set-warp` behavior

`set-warp` updates the encrypted WARP profile and its saved on/off intent in
`db/warp.json` (`SetWarpData`). It never changes the active Xray session directly;
saved changes apply on the next `connect`, while live reloads keep the snapshot
from `connect` (see [Cloudflare WARP Overlay](/networking/warp)).

Fields (all optional in JSON):

- `enabled` (`*bool`, omitted = `null`/absent) — when present (`true` or `false`),
  sets the saved intent; when omitted, leaves the intent unchanged. An explicit
  `false` is serialized as `"enabled": false`, distinct from omission.
- `wireguard_config` (string, `omitempty`) — WireGuard INI text. Empty or omitted
  means "do not change the profile".
- `clear` (bool, `omitempty`) — `true` disables WARP and deletes `warp.json`.

Combination and no-op rules:

- `clear: true` **cannot** be combined with **any** `enabled` value (even
  `"enabled": false`) or a non-empty `wireguard_config`. Such a request is
  rejected with `set-warp-failed` and changes nothing.
- `clear: true` is handled **before** `LoadWarp` and before profile validation.
  It is idempotent, works when `warp.json` is corrupted or undecryptable (even in
  a degraded/read-only DB), and deletes **only** `warp.json` (unlink + directory
  `fsync`, no other DB files touched). It does not itself clear the DB degraded
  flag: after a decrypt failure, `db_status` stays `read-only` until a core
  restart (re-initialization) or a database restore. Recovery order is
  `clear` → restart core (or restore DB snapshot) → import the profile again.
- `enabled: true` with no saved profile and no `wireguard_config` fails with
  `set-warp-failed` (`content` reports `warp profile is not configured`).
- `enabled: false` with no saved profile is a successful no-op that does **not**
  create `warp.json`. With a saved profile, `enabled: false` updates only the
  saved intent atomically (`UpdateWarp` read-modify-write under `db.mu`).

`wireguard_config` (and the merged `WarpRecord` on save/toggle) is parsed and
validated **before** encryption and atomic write, so an invalid request never
overwrites an existing valid `warp.json`. In a degraded/read-only DB, normal
saves/toggles are refused; only `clear` is permitted.

Reply and broadcast matrix:

| Outcome | Requester receives | Broadcast to other clients? |
| :--- | :--- | :--- |
| Success (save, toggle, or `clear`) | `warp-updated` `{"state": WarpState}` via request-scoped reply (echoes request `id` if present), built from the saved record and the lock-free runtime snapshot | Core then broadcasts existing `application-state` with updated `warp` and `tun-status` |
| New `wireguard_config` fails parse/validation, or invalid field combination / `enabled: true` without profile | `warn` `{"key": "set-warp-failed", "content": "..."}` via request-scoped warning (`cmd.replyWarn`), no `warp.error` added | No — saved state did not change |
| Read/write of saved state fails (including read/validation failure of saved `warp.json` or a `clear` delete error) | `warn` `{"key": "set-warp-failed", "content": "..."}` via request-scoped warning | Core broadcasts `application-state` (carrying `warp.error` for saved-file errors) **before** sending that request-scoped `set-warp-failed`, so the request-scoped warning stays the last frame with this request `id` |

`warp-updated` is sent **only** to the connection that issued `set-warp`, never
broadcast. A client that does not send `set-warp` never receives `warp-updated`,
so older TUI/CLI peers never see an unknown `msg` (which an older TUI would treat
as an error event). No new `warp-*` broadcast notification or `warn` key is
introduced for connections. The reference Rust client consumes this contract
without any wire changes: the TUI handles request-scoped `warp-updated` on its
shared connection and also applies the follow-up broadcast `application-state`,
while CLI `Session::set_warp` matches `warp-updated`/`set-warp-failed` by request
`id` and skips broadcast `application-state` frames.

Error `warn` keys used by WARP paths:

- `set-warp-failed` — request-scoped warning for `set-warp` only.
- `connect-failed` — existing `warn` key for failed `connect` when WARP fails to
  load (`warp.json` unreadable even if saved `enabled` was `false`), strict DNS
  endpoint resolution, `ApplyWarp`/`ApplyWarpProbe`, probe-port allocation,
  fail-closed preflight, or every candidate failing the handshake probe; the
  human-readable cause is in `content` (sanitized, never keys or response
  bodies). With `want_result` on `connect`, the `operation-result.error` key is
  likewise `connect-failed` (unchanged `finishOperation` semantics). In TUN
  reload paths a pre-swap reload error can surface through existing
  `enable-tun-failed` via `tunFailure` (see `enable-tun` / TUN warnings).

Compatibility matrix (protocol version stays **`6`**):

| Pair | Behavior |
| :--- | :--- |
| New client + old core | `application-state.warp` is absent and `ipc_features` lacks `"warp"`. Client must treat WARP as unsupported and must **not** send `set-warp` (older cores ignore or reject unknown commands; feature-gate before sending). |
| Old client + new core | `application-state` contains optional `warp` (present even when off: `{"enabled": false, "configured": false}`), which old serde structs ignore. Old client never sends `set-warp`, so it never receives `warp-updated` or `set-warp-failed`; after another client changes WARP it only receives the familiar broadcast `application-state`. |
| Two new clients on one core | One client's `set-warp` returns `warp-updated` only to its own socket and broadcasts `application-state` to both, so both converge on the same saved `warp` and `tun-status` without a new broadcast message type. |

---

## Core Notifications (broadcast unless noted)

| Notification (`msg`) | `data` Object Payload | Description |
| :--- | :--- | :--- |
| `db-backups` | `{"backups": [{"day": "YYYYMMDD", "size_bytes": int, "modified_at": int?}]}` | Response to `list-db-backups`, newest first. `size_bytes` is the logical size of regular files (hardlinks are counted per path); `modified_at` is the snapshot directory mtime. Request-scoped, never broadcast. |
| `group-profiles` | `{"group_id": int, "offset": int, "limit": int, "total": int, "profiles": [ ... ]}` | Response to `get-group-profiles`, request-scoped. `total` counts profile IDs, including corrupt files that are skipped in `profiles`; `limit` is the effective clamp. A client advances by `limit`, not by `len(profiles)`. |
| `application-state` | Complete system state | Response to `get-application-state` (the TUI requests it on connect). Includes groups, profiles, active connection (`connection-status`, see [Connection status](#connection-status)), TUN status, `tun_name`, `test_config`, `anti_dpi`, and configurations. With `profile_mode: "summary"` profiles are empty and `profiles_omitted` is true; `profile_count` carries the count (an upper bound if profile files are corrupt). `tun_name`/`test_config` are authoritative: the TUI mirrors them into `config.toml` instead of the other way around. `anti_dpi` is absent only when the running core predates global anti-DPI. `network_settings` carries `tun_mtu` and `dns_servers`; it is absent only when the running core predates the TUN/DNS settings block, and clients must then show `unsupported (core)` instead of substituting defaults. `memory_settings` (`disable_transparent_huge_pages`) is present only on cores with the `memory-settings` feature. `proxy_ports` carries the configured loopback ports; change them through `set-proxy-ports` when `ipc_features` contains `proxy-ports`. `config_status` (`ok`/`missing`/`corrupt`/`repaired`/`orphaned`) and `db_status` (`ok`/`read-only` plus `snapshot_at`) report unreadable files so the TUI can offer a one-click restore. `ipc_features` advertises `warp`, `proxy-ports` and `memory-settings` when those capabilities are supported; `warp` (see [WARP state](#warp-state)) is present on a core with WARP support even when disabled and absent on an older core. |
| `profile-details` | `{"group_id": int, "id": int, "transport": "str"?, "security": "str"?, "sni": "str"?, "flow": "str"?, "alpn": "str"?, "path": "str"?, "host": "str"?, "service_name": "str"?, "mode": "str"?, "fingerprint": "str"?, "public_key": "str"?, "short_id": "str"?, "spider_x": "str"?, "obfs": "str"?, "cipher": "str"?, "allow_insecure": bool?}` | Response to `get-profile-details` for a managed JSON profile. Contains display-only stream metadata extracted from the provider config; credentials are never included. Empty fields mean the provider config does not specify them. |
| `status-changed` | `{"connection": "connected" \| "disconnected", "profile": { ... }, "connected_at": int, "reason": "string"?}` | Fired when VPN connects or disconnects. `reason` is present when the connection dropped unexpectedly. |
| `profiles-added` | `{"profiles": [ ... ]}` | Fired when new server profiles are imported. |
| `profiles-deleted` | `{"deleted-profiles": [ ... ]}` | Fired when profiles are deleted. |
| `profiles-reordered` | `{"group_id": int, "profile_ids": [int, ...]}` | Fired after a profile order change. |
| `groups-reordered` | `{"group_ids": [int, ...]}` | Fired after the group order changes. |
| `profile-moved` | `{"old_profile": {"id": int, "group_id": int}, "new_profile": { ... }}` | Fired when a profile is moved between groups. |
| `profile-updated` | `{"profile": { ... }}` | Fired when a profile is renamed or completes a latency test. |
| `group-added` | `{"id": int, "name": "string", "subscription_url": "string"}` | Fired when a new group is created. |
| `group-deleted` | `{"id": int}` | Fired when a group is deleted. |
| `group-updated` | Full `Group` structure (no embedded profiles or routing profiles) | Fired when a group's name, URL, routing mode or active routing profile changes. |
| `subscription-updated` | `{"group_id": int, "group": { ... }, "profiles": [ ... ], "routing_profiles": [ ... ], "auto": bool?, "unchanged": bool?, "cancelled": bool?}` | Fired when a subscription finishes downloading and parsing, or when Happ routing profiles/geo assets change. `auto: true` marks a background refresh; `unchanged: true` is a 304; `cancelled: true` is a user cancellation and carries the previous profile list. A manual refresh carries the request id; a scheduler refresh is broadcast without an id. |
| `subscription-progress` | `{"group_id": int, "bytes_read": int, "total_bytes": int?, "profiles": int, "skipped": int?, "phase": "connecting" \| "downloading" \| "parsing" \| "writing" \| "committing"}` | Broadcast to all clients when the matching `update-subscription` request has `"progress": true`. It echoes the request id when the request had one. `total_bytes` is `-1` when `Content-Length` is unknown; zero-valued `total_bytes`/`skipped` are omitted. |
| `tun-status-changed` | `{"is_enabled": bool}` | Fired when TUN mode is toggled. |
| `tun-name-updated` | `{"tun_name": "string"}` | Fired when the TUN interface name changes. |
| `is-root-answer` | `{"IsRoot": bool}` | Result of `CanTun()`: whether the daemon can create a TUN device (root **or** `CAP_NET_ADMIN`), not literally euid 0. |
| `hwid-updated` | `{"enabled": bool, "hwid": "str", "user_agent": "str", ...}` | Fired when HWID parameters are changed or reset. |
| `traffic-sample` | Cumulative snapshot: `session_id`, `timestamp_ms`, `interval_ms`, `connected`, `source`, `proxy_up/down`, `direct_up/down`, `bypass_up/down`, `proxy_rate_up/down`, `direct_rate_up/down`, `bypass_rate_up/down` | Broadcast every 1 second. Up/Down are cumulative bytes for the session; the rate fields are bytes per second over the interval used for that class, normally `interval_ms`. After a partial firewall read, bypass rates cover the gap since the last successful bypass read while `interval_ms` stays the sampler tick. The core owns the totals, so clients render instead of accumulating deltas. `session_id` changes on each connect/reload/stop and resets the client's view. `timestamp_ms` is strictly increasing within a session: the session-start wall time plus monotonic elapsed time, so wall-clock adjustments cannot move samples backwards. `source` is `xray`, `partial`, `resync` or `unavailable`; when conditions overlap, `unavailable` wins over `resync`, which wins over `partial`. `direct` covers Xray freedom outbounds; `bypass` covers traffic that leaves through the physical gateway without Xray (L3 bytes). `application-state` carries the same snapshot as `traffic` for cold start; clients ignore a state snapshot older than the chart. |
| `routing-updated` | `{"group_id": int, "config": { ... }, "source": "global" \| "custom", "custom": { ... }?}` | Fired when routing rules, the manual rule source, or active Happ profiles change. `custom` carries the stored per-group override when one exists. |
| `warn` | `{"key": "string", "content": "string"}` | Warning or actionable hint (e.g. missing binary, invalid routing link, capability failure). WARP uses no `warp-*` warn keys: `set-warp` fails with request-scoped `set-warp-failed`, `connect` fails with `connect-failed` (cause in `content`), and TUN activation failures use existing `enable-tun-failed`. |
| `error` | `{"key": "string", "content": "string"}` | Terminal or non-recoverable error surfaced to the client; the TUI shows it as an error rather than a warning. |
| `kill-switch-updated` | `{"enabled": bool, "armed": bool}` | Fired when Kill-Switch state changes. `enabled` is the persisted intent; `armed` is whether the kernel rules are installed. |
| `split-tunnel-updated` | `{"mode": "off" \| "exclude" \| "include"}` | Fired when split-tunnel mode changes. |
| `autoconnect-updated` | `{"enabled": bool, "mode": "proxy" \| "tun"}` | Fired when autoconnect parameters change. |
| `test-progress` | `{"group_id": int, "tested": int, "total": int}` | Broadcast during batch latency scans. |
| `test-config-updated` | `{"config": { ...TestConfig }}` | Fired when test timeout, samples, concurrency, endpoint or auto-test flag change. |
| `anti-dpi-updated` | `{"config": { ...AntiDPIConfig }}` | Fired after `set-anti-dpi`; carries the sanitized global fragment/noise settings. |
| `network-settings-updated` | `{"config": {"tun_mtu": int, "dns_servers": ["str"]}}` | Fired after `set-network-settings`; carries the persisted TUN MTU and DNS servers. |
| `proxy-ports-updated` | `{"socks_port": int, "http_port": int}` | Request-scoped reply to `set-proxy-ports`, followed by a broadcast `application-state` with updated `proxy_ports`. |
| `memory-settings-updated` | `{"config": {"disable_transparent_huge_pages": bool}}` | Request-scoped reply to `set-memory-settings`, followed by a broadcast `application-state` with updated `memory_settings`. |
| `warp-updated` | `{"state": { ...WarpState }}` | **Request-scoped reply** to `set-warp` (`cmd.reply`), sent only to the requesting connection and never broadcast. See [WARP state](#warp-state). Followed by a broadcast `application-state` on success. |
| `xray-progress` | `{"status": "downloading" \| ..., "version": "str", "progress": int, "bytes_downloaded": int?, "total_bytes": int?, "error": "str"?}` | Streamed while the pinned Xray runtime is downloading or failing. |

### Subscription progress and cancellation

`subscription-progress` is emitted on a phase change, after every 1 MiB read,
and every 100 added profiles. `bytes_read` is cumulative body bytes;
`total_bytes` is the response `Content-Length` when known (`-1` otherwise);
`profiles` counts added profiles; `skipped` counts configs rejected by the
per-config limit or parser. For URI subscriptions the byte/profile counters may
stay at zero. The core enforces fixed import limits; the values and the
skip-versus-abort rules are owned by
[Profiles & Subscription Groups](/usage/profiles#large-subscriptions-and-imports).

`cancel-subscription` has no direct reply. The active import ends with
`subscription-updated` carrying `cancelled: true` and the previous profile list;
that frame carries the id of the refresh request, not the cancel request. When
no import is active, the cancel request receives `warn` with key
`cancel-subscription-failed`.

::: warning Removed in protocol 6
`traffic-stats` was removed without a deprecation window: this is a hard
protocol break, not a legacy alias. It carried four per-second deltas that
mixed TUN interface counters with proxy counters. Raw IPC clients must
subscribe to `traffic-sample` and read its rate fields; the `status --json`
CLI contract is unchanged.
:::

## Migration from the previous release

A raw IPC client that consumed `traffic-stats` should:

1. subscribe to `traffic-sample` instead;
2. read `proxy_rate_up`/`proxy_rate_down`, `direct_rate_*` and `bypass_rate_*`
   for current speeds instead of treating the four old fields as rates;
3. read `proxy_up`/`proxy_down`, `direct_*` and `bypass_*` for session totals
   instead of accumulating deltas locally;
4. reset its view whenever `session_id` changes;
5. treat `source: partial`, `unavailable` or `resync` as degraded rather than
   zero traffic.

`whoisthat status --json` and `--watch --json` keep their existing fields.

## Changed in client 0.19.5

The core now owns cumulative traffic totals and rate computation, classifies
proxy and direct traffic by outbound tags from the generated Xray config, and
accounts bypass traffic from firewall counters.

---

## Core Data Structures

### Profile Structure
```json
{
  "id": 1,
  "group_id": 0,
  "nano-id": "abc123xyz",
  "name": "Frankfurt VLESS",
  "protocol": "vless",
  "uri": "vless://...",
  "address": "198.51.100.1",
  "host": "vpn.example.com",
  "test-result": 42,
  "tested_at": 1712345678,
  "loss-pct": 0,
  "jitter-ms": 3
}
```

#### Latency Testing Metrics:
* **`test-result`**:
  * `> 0`: Median round-trip latency in milliseconds across the configured sample count.
  * `0`: Untested server profile.
  * `-1`: Latency test failed / host unreachable.
  * `-2`: UI-only marker used by the TUI while a test is in flight; the core never stores or sends `-2`.
* **`tested_at`**: Unix epoch timestamp marking when the last successful test completed.
* **`loss-pct`**: Percentage of failed requests during the multi-sample test batch (0% to 100%).
* **`jitter-ms`**: Difference between the maximum and minimum recorded latency among successful samples (max − min).

### Group Structure
```json
{
  "id": 1,
  "name": "Premium Subscription",
  "sub_name": "Premium Subscription",
  "subscription_url": "https://provider.com/sub/token",
  "last_id": 48,
  "sub_last_updated": 1712345678,
  "sub_last_checked": 1712345999,
  "sub_expires": 1720000000,
  "sub_upload": 1048576,
  "sub_download": 52428800,
  "sub_total": 107374182400,
  "sub_update_interval": 21600,
  "sub_update_interval_override": 0,
  "sub_auto_update_disabled": false,
  "sub_etag": "\"abc123\"",
  "sub_last_modified": "Wed, 09 Dec 2026 15:00:00 GMT",
  "sub_validator_url": "https://provider.com/sub/token/json"
}
```

In `application-state`, each group is wrapped with `profiles`, `profile_count` and optional `routing_profiles`. `profile_count` is present when it is nonzero; absence means zero profiles or an older core that does not send the field. In the full state, `profile_count` equals the number of readable profiles. With `profile_mode: "summary"`, `profiles` is an empty array, `profiles_omitted` is true, and `profile_count` is an upper bound: corrupt profile files are counted in `profile_count` and in `get-group-profiles.total`, but skipped from profile arrays and from the full snapshot. Page offset, limit and corruption rules are in the `get-group-profiles` rows above. See [IPC & Event Flow](/architecture/ipc-flow) for how clients choose between full and summary state.

`profile_order` carries the effective profile-ID order and the optional `profile_order_custom` field is emitted (additive on protocol 6) after an explicit `reorder-profiles`: with it set, subscription refreshes keep the user's relative order of surviving profiles and insert new ones at their provider position instead of adopting provider order. Older cores omit the field, and older clients ignore it. Order rules are owned by [Profiles & Subscription Groups](/usage/profiles#profile-order).

Subscription metadata (`sub_*`) is automatically populated from the standard `subscription-userinfo` HTTP response header. `sub_update_interval` is the provider's `profile-update-interval` value in seconds; `sub_update_interval_override` is a user-set value in seconds that wins over it; `sub_auto_update_disabled` defaults to `false` (auto-update enabled). `sub_last_updated` is the last successful profile merge; `sub_last_checked` is the last successful HTTP check, including a 304, and the scheduler uses the newer of the two.

`sub_etag`, `sub_last_modified` and `sub_validator_url` are conditional-GET state. The client sends `If-None-Match`/`If-Modified-Since` only to the URL that produced them; changing `subscription_url` clears all three. A 304 ends as a normal `subscription-updated` with `"unchanged": true`; the profile list is unchanged, `sub_last_checked` moves, and the response headers still update `subscription-userinfo`, `profile-title` and `profile-update-interval` when present. The `routing` header is not re-read on a 304, and a missing `profile-update-interval` does not clear the stored interval.

Group naming: `add-group` with an empty `name` uses the subscription group's name, taken from the `profile-title` HTTP response header (base64-prefixed values are decoded) or, when absent, the subscription URL host. Both are stored in `sub_name`. `name` follows `sub_name` while the two are equal, so a manual rename survives later subscription refreshes. `update-group` with an empty `name` resets the group to `sub_name`.

`update-group` accepts two optional fields. Omitting `auto_update` leaves the current setting; `false` disables background refreshes. Omitting `update_interval` leaves the manual override unchanged; `0` clears it, and a positive value sets it in seconds (validated as 1–8760 hours). Older daemons ignore these fields; the current client requires protocol 6 and does not attach to a mismatched core.


### Routing Profile Info Structure

`routing_profiles` entries (in `application-state` and `subscription-updated`) contain the compiled profile summary plus the DNS display metadata:

```json
{
  "id": "c1f7b82e9a",
  "name": "Provider Full Bypass",
  "state": "ready",
  "last_error": "",
  "active": true,
  "rules_count": 42,
  "global_proxy": true,
  "domain_strategy": "IPIfNonMatch",
  "fake_dns_enabled": false,
  "remote_dns": "DoH cloudflare-dns.com",
  "domestic_dns": "DoU 8.8.8.8",
  "last_updated": 1712345678,
  "geo_updated_at": 1712345678
}
```

* **`fake_dns_enabled`**: the provider's FakeDNS preference. It is applied only in TUN mode with `GlobalProxy=true` and split mode `off`/`exclude`; other modes parse and store it without enabling fake allocation.
* **`remote_dns` / `domestic_dns`**: short display labels derived from the profile (`DoH host`, `DoU address`). Empty when the profile has no usable DNS server.
* These DNS fields are additive: older clients can ignore them without breaking the IPC handshake.

### WARP state

`application-state.warp` and `warp-updated.data.state` carry a `WarpState`
object (`core/core/structs/warp.go::WarpState`). It contains client-safe display
metadata only — **never** `PrivateKey`, `PresharedKey`, `Reserved`, or the raw
WireGuard config.

| Field | JSON type | Presence | Meaning |
| :--- | :--- | :--- | :--- |
| `enabled` | bool | Required | Saved intent stored in `warp.json` (`WarpRecord.Enabled`). |
| `active` | bool | `omitempty` | WARP is applied in the current Xray session: lock-free runtime snapshot present, `connection-status.connection == "connected"`, not mid core-swap reload, **and** the connect/reload handshake probe succeeded. |
| `pending` | bool | `omitempty` | Saved config differs from the preserved session snapshot and needs a new `connect` to take effect. |
| `configured` | bool | Required | A valid WARP profile is saved and loaded without error. |
| `endpoint` | string | `omitempty` | Saved endpoint from the original profile (original `host:port`, for display — not the resolved IP). |
| `addresses` | string[] | `omitempty` | Saved interface addresses (`Address` values). |
| `mtu` | int | `omitempty` | WireGuard interface MTU (`1280` in stage 1; distinct from TUN MTU `1400`). |
| `error` | string | `omitempty` | Sanitized error reading or validating `warp.json`. Never contains key material. |

`pending` formula:

- When `connection-status.connection != "connected"`, `pending` is `false`.
- When connected, `pending` is `saved.Enabled != hasSnapshot ||
  (saved.Enabled && hasSnapshot && savedRecord != snapshotRecord)`, where
  `hasSnapshot` is whether the session still holds its `connect`-time WARP
  snapshot (preserved across a reload core swap) and
  `savedRecord != snapshotRecord` compares the **original `WarpRecord`** (`Enabled`
  and `Profile`), not the resolved endpoint.
- Examples: connected without WARP and then saved `enabled: true` → `pending`
  `true`; connected with WARP and then replacing the profile or saving
  `enabled: false` → `pending` `true`; saved domain endpoint resolved to a
  literal `ip:port` in the active session → `pending` `false`.
- During a reload core swap `active` is `false` while the snapshot is still
  present: a matching saved record keeps `pending: false`; a genuine saved
  change keeps `pending: true` during the swap.

`active` and handshake probe: `active` is published only after Xray `Start`
**and** the handshake probe succeed (before status becomes `connected`). The
probe sends `GET https://1.1.1.1/cdn-cgi/trace` through a loopback
`warp-probe-in` SOCKS inbound whose prepended routing rule targets `warp-out`,
requires HTTP 2xx and `warp=on`, verifies TLS with the system CA store, and
runs under a shared deadline (5 s total / 2.5 s per candidate on `connect`, 3 s
/ 2 s on reload, including listener readiness). Failed connect candidates are
stopped and the next candidate is tried; all-failed `connect` returns
`connect-failed` without publishing `active`. During a reload, `active` is
`false` while the replacement core runs the probe (gated by the lock-free
reload flag); the snapshot is kept across the swap, and a failed reload
`Start`/probe clears it and publishes `disconnected`. `active` is also cleared
on stop/disconnect and unexpected Xray exit. A TUN activation failure before
the core swap leaves base Xray running in proxy mode with WARP
`active: true`. The probe runs only on `connect` and live reload — there is no
periodic in-session handshake monitor, so a working path that breaks later is
detected on the next reload or reconnect. Reads of `active` are lock-free:
`get-application-state` does not block on `connect` holding the connection mutex.

Error placeholder on `LoadWarp` failure: when reading or validating `warp.json`
returns an error, `warp` reports `enabled: false` and `configured: false` as
placeholders (never treat this as simply "off"), `error` non-empty (**higher
display priority** than `off` or `not configured`), `active` from the live
runtime session snapshot if one is still running, and `pending: false`. In that
same frame `db_status` is `read-only` if the failure was a base64/decryption
error of a well-formed `ciphertext` wrapper; a malformed/plaintext wrapper or an
invalid decrypted record sets `warp.error` while `db_status` stays `ok`. A
missing `warp.json` is `enabled: false, configured: false` with **no** `error`
and does not block `connect`. Storage and recovery details are owned by
[Configuration Files Reference](/reference/configuration) and
[Cloudflare WARP Overlay](/networking/warp).

Synthetic examples (placeholder keys are not real values; keys are shown here
only inside the request's `wireguard_config` string, never in replies):

`set-warp` request — import a profile and enable it:

```json
{
  "msg": "set-warp",
  "data": {
    "enabled": true,
    "wireguard_config": "[Interface]\nPrivateKey = <32-byte-base64-private-key>\nAddress = 172.16.0.2/32, 2606:4700:110:8::2/128\nMTU = 1280\n\n[Peer]\nPublicKey = <32-byte-base64-public-key>\nEndpoint = 198.51.100.1:2408\nAllowedIPs = 0.0.0.0/0, ::/0\nPersistentKeepalive = 25\n"
  }
}
```

`set-warp` request — import while keeping current intent unchanged, then clear:

```json
{"msg": "set-warp", "data": {"wireguard_config": "[Interface]\nPrivateKey = <32-byte-base64-private-key>\nAddress = 172.16.0.2/32, 2606:4700:110:8::2/128\n\n[Peer]\nPublicKey = <32-byte-base64-public-key>\nEndpoint = engage.cloudflareclient.com:2408\n"}}
{"msg": "set-warp", "data": {"clear": true}}
```

Request-scoped `warp-updated` reply after importing an enabled profile while
disconnected (so `active` is `false` and omitted):

```json
{
  "msg": "warp-updated",
  "data": {
    "state": {
      "enabled": true,
      "configured": true,
      "endpoint": "198.51.100.1:2408",
      "addresses": ["172.16.0.2/32", "2606:4700:110:8::2/128"],
      "mtu": 1280
    }
  }
}
```

`application-state.warp` while connected with WARP running and a different
profile saved for the next `connect` (`active` `true`, `pending` `true`):

```json
{
  "warp": {
    "enabled": true,
    "active": true,
    "pending": true,
    "configured": true,
    "endpoint": "engage.cloudflareclient.com:2408",
    "addresses": ["172.16.0.2/32", "2606:4700:110:8::2/128"],
    "mtu": 1280
  },
  "connection-status": {"connection": "connected", "profile": {}, "connected_at": 1712345678}
}
```

---

## Practical Client Implementation Example

Here is how you can communicate with `whoisthat-core` over its Unix domain socket using Python:

```python
import socket
import struct
import json
import os

# Resolve default socket path
runtime_dir = os.environ.get("XDG_RUNTIME_DIR", f"/run/user/{os.getuid()}")
socket_path = os.path.join(runtime_dir, "whoisthat", "core.sock")

# Connect to the core
sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
sock.connect(socket_path)

def send_command(msg_type: str, data: dict = None):
    payload = json.dumps({"msg": msg_type, "data": data or {}}).encode("utf-8")
    header = struct.pack(">I", len(payload))
    sock.sendall(header + payload)

def read_message():
    raw_len = sock.recv(4)
    if not raw_len:
        return None
    length = struct.unpack(">I", raw_len)[0]
    payload = b""
    while len(payload) < length:
        chunk = sock.recv(length - len(payload))
        if not chunk:
            break
        payload += chunk
    return json.loads(payload.decode("utf-8"))

# Request application state
send_command("get-application-state")
state = read_message()
print(f"Connected to WhoisThat Core v{state['data']['core_version']}")

# Stream notifications
while True:
    notification = read_message()
    if notification and notification.get("msg") == "traffic-sample":
        sample = notification["data"]
        print(f"Traffic: ↓ {sample['proxy_rate_down']} B/s ↑ {sample['proxy_rate_up']} B/s")
        print(f"Session total: ↓ {sample['proxy_down']} B ↑ {sample['proxy_up']} B")
```

## See also

- [Real-Time Traffic Monitoring](/usage/traffic)
- [Status JSON](/reference/status-json)
- [IPC & Event Flow](/architecture/ipc-flow)
- [Cloudflare WARP Overlay](/networking/warp)
- [CLI Reference](/reference/cli)
