---
title: "IPC & Event Flow"
description: "How requests, replies, broadcasts, reconnects, and protocol mismatches flow between the client and core."
audience: "developer"
type: "explanation"
---

# IPC & Event Flow

The client and core speak a length-prefixed JSON protocol over a Unix socket
(or opt-in TCP). The wire schema, command table and payload shapes are in
[IPC & Wire Protocol](/reference/protocol). This page is about the flow: who
waits for what, how replies are correlated, and what happens when the core
disappears.

## Framing and transports

Each frame is a 4-byte big-endian length followed by UTF-8 JSON:

```text
[uint32 length][{"msg":"...","data":{...}}]
```

The 64 MiB cap is enforced on both sides. The pre-auth TCP `hello` is capped at
64 KiB, so an unauthenticated client cannot make the core allocate a full frame
before the token check. UDS is the default (`0600`,
`$XDG_RUNTIME_DIR/whoisthat/core.sock` or the runtime-dir fallback). The TCP
listener is loopback-only and requires a `hello` with the token from
`ipc.token` plus the protocol version in `protocol.txt`. A failed handshake is
closed without processing commands. The client refuses a non-loopback host (and
a `localhost` that resolves outside loopback) before reading or sending the
token.

Broadcasts start only after the handshake succeeds: a pre-auth TCP client
receives no frames. TCP and UDS connection counts are capped independently
(32 and 128), and excess connections are closed before a handler starts. A TCP
flood therefore cannot consume UDS slots.

## Attach sequence

1. The client connects to the UDS or TCP endpoint.
2. On attach the TUI sends full `get-application-state` with a unique `id` on
   the same socket it will keep reading. On a core that advertises the features,
   read-only CLI commands may instead send `profile_mode: "summary"` and page
   profiles with `get-group-profiles`; those replies are request-scoped and
   never broadcast.
3. The core may emit connection-wide `warn`/`error` frames before the reply; the
   client keeps them, ignores snapshots carrying another client's `id`, and
   applies the matching `application-state` once.
4. The reply carries the current `traffic` snapshot, so a fresh client renders
   rates immediately instead of waiting for the next tick.
5. The TUI applies the snapshot, then keeps the read loop open for `CoreEvent`s.
   It does not send a second immediate `get-application-state`.

The CLI protocol handshake (`get-application-state` expecting
`application-state`) runs under a fixed 2-second overall deadline that ignores
`--timeout`; unrelated broadcast frames do not extend it. Ordinary waits keep
`--timeout` as a per-frame timeout, so `subscription-progress` frames still
reset it. `core stop` probes the kill-switch under a 1-second absolute deadline
and still sends `die` after a probe timeout, then drops the session without
further reads.

`application-state` does not wait for an in-progress `connect`. Connection and
TUN fields may therefore be transiently inconsistent with each other; clients
apply the later `status-changed` and `tun-status-changed` frames instead of
treating one snapshot as an atomic transition.

Read-only CLI commands do not spawn a core. Mutating commands call
`open_or_spawn`, which starts a local core only for the default endpoint;
`--tcp`/`--socket` never spawn, because the new daemon would listen elsewhere.

## Full and summary state

The core can describe the same installation in two shapes. A **full state**
includes every group with its profile array; it is the TUI's attach snapshot.
A **summary state** keeps group and routing metadata and carries `profile_count`
when nonzero, with empty `profiles` arrays. Commands that do not need profile data use the
summary; commands that need a specific profile request the full state, and
`profile list` reads pages when it needs the profiles themselves.

```text
TUI or CLI  get-application-state (full)     → full state (broadcast)
CLI         get-application-state (summary)  → summary state (request-scoped)
CLI         get-group-profiles (page)        → profile page (request-scoped)
```

A full state reads and decrypts every profile, so its cost grows with the
profile count on each request. The summary avoids that work; the TUI's full
snapshot still reads every profile. Measured memory is in
[Memory Footprint](/reference/memory).

### Summary state

A summary is a complete snapshot, not a partial update: a client can use it for
the group tree, connection status, routing metadata and counts, but not for
profile details. It is requested on `get-application-state`; a core that
advertises the feature returns it instead of the full arrays. The exact request
field, response fields and feature name are in
[IPC & Wire Protocol](/reference/protocol).

On a core that supports summary state, the reply is request-scoped and goes
only to the connection that asked. An older TUI would replace its tree with an
empty one if it received a summary; the current TUI ignores the profile tree
from a summary and keeps its full attach state. The TUI therefore always
requests full state on attach. Only the core produces frames; a core that
broadcast a summary instead of replying would be the failure mode.

### Profile pages

When a client needs to enumerate a group's profiles, it requests one page at a
time instead of asking for the full state. The page splits a group's profile IDs into bounded chunks;
the client fetches the pages it needs. The exact offset, limit and corruption
rules are in [IPC & Wire Protocol](/reference/protocol). Refetch after
`subscription-updated`; an import can change the group between pages.

The reply is request-scoped for a related reason: `group-profiles` is an
unknown frame to an older TUI.

### Compatibility and failure modes

Cores advertise support through `application-state.ipc_features`; the feature
names are in [IPC & Wire Protocol](/reference/protocol). An older core ignores
the summary request and **broadcasts the full state**, which the client can use.
An older client ignores the new fields and uses the full arrays. The wire
protocol version does not change.

Never broadcast a summary or a profile page. The TUI turns an unknown `msg` into
an error event, and an older TUI applies every `application-state` it receives.
If a summary cannot be built, the core warns only the requester and returns an
empty group list; it does not broadcast a profile-less state.

## Requests and correlation

A request may carry an `id` string. The core copies it into a per-request
`cmd.Cmd`, and every notification produced while handling that request echoes
the id. This lets a CLI process ignore unrelated broadcasts and other clients'
events.

Two patterns coexist:

| Pattern | Example | What to wait for |
| :--- | :--- | :--- |
| Direct reply | `get-application-state`, `profile-details` | the id-carrying reply |
| Request-scoped reply | `get-application-state` with `profile_mode: "summary"`, `get-group-profiles`, `list-db-backups` | the id-carrying reply; only the requester receives it on a core that advertises the corresponding feature |
| Broadcast reply | `status-changed`, `traffic-sample`, `test-progress` | a matching broadcast, usually with a predicate |
| Two frames | `update-routing` / `set-manual-routing-source` | `group-updated`, then `routing-updated` |
| Two frames | `add-group` / `update-group` | `group-added`/`group-updated`, then `subscription-updated` |
| Two frames | `test-group` | the first `test-progress` carries the id; later ones are broadcasts |
| Opt-in progress | `update-subscription` with `progress: true` | `subscription-progress` frames (broadcast with the request id when present), then `subscription-updated` |
| No direct reply | `cancel-subscription` | the active import ends with `subscription-updated` `cancelled: true`; with no active import, a `warn` |
| Scoped reply + state broadcast | `set-warp`, `set-proxy-ports`, `set-memory-settings` | request-scoped reply (`warp-updated`, `proxy-ports-updated`, `memory-settings-updated`; or request-scoped `warn` with the matching `set-*-failed` key), then broadcast `application-state` on success |

`subscription-progress` is broadcast to every client, not unicast. The id only
correlates it with the request; the TUI sends `update-subscription` without an
id, so its progress frames are id-less. The `cancelled` frame carries the id of
the refresh request, not the cancel request.

`set-kill-switch` and `set-split-tunnel` are special: the reply is
authoritative and may be followed (or preceded) by a `*-failed` warning.
Compare the requested value with the reply, not the warning alone. The
kill-switch reply carries both `enabled` (intent) and `armed` (kernel state).

`set-proxy-ports` and `set-memory-settings` use the same request-scoped reply
plus `application-state` broadcast pattern: the reply carries the persisted
`proxy-ports-updated` / `memory-settings-updated` value only to the requester,
and failures send a request-scoped `set-proxy-ports-failed` /
`set-memory-settings-failed` warning. Older clients never send these commands
and simply ignore the additive `ipc_features` entries and optional
`memory_settings` block. Full payloads are in
[IPC & Wire Protocol](/reference/protocol).

### `set-warp` reply vs broadcast flow

`set-warp` combines a request-scoped reply with a broadcast on an **existing**
`msg` so multi-client state converges without a protocol version bump:

1. On success, `commands/warp.go` builds `WarpState` from the saved record and the
   lock-free runtime WARP snapshot and sends `warp-updated` `{"state": ...}` via
   `cmd.reply(...)` — only to the connection that issued `set-warp`, echoing its
   `id` when provided.
2. It then calls `GetApplicationState` and broadcasts the existing
   `application-state` (with updated `warp` and `tun-status`) to all clients. A
   second connected TUI or CLI already handles `application-state` and updates
   without knowing `warp-updated`.
3. On a **new-input** validation failure (bad `wireguard_config`, bad `clear`/
   `enabled` combination, enabling with no saved profile) the core sends only a
   request-scoped `warn` with key `set-warp-failed` via `cmd.replyWarn` — no
   `warp.error` is added and nothing is broadcast. Only when the IPC reply hook
   is absent (non-IPC background/test use) does warning delivery fall back to
   broadcast `cmd.warn`; real IPC requests use `replyWarn` so one client's typo
   never pops up a warning in another user's window.
4. On a saved-state read/write failure (for example corrupted `warp.json` or a
   read-only DB refusing a write), the core sends request-scoped `set-warp-failed`
   to the requester **and** broadcasts `application-state` (with `warp.error`
   populated for saved-file read errors) so other clients see the real stored
   state instead of a stale view.

**Why no broadcast `warp-updated`**: the TUI treats an unknown `msg` as an error
event, and applies every `application-state` it receives. Broadcasting a new
`warp-updated` notification to every client would break older TUIs that never
sent `set-warp`. Sending `warp-updated` strictly as a request-scoped reply is
safe under **protocol 6**: old clients never send `set-warp` and never receive
`warp-updated` or `set-warp-failed`, and they ignore the additive optional
`application-state.warp` field (`json:"warp,omitempty"`). New clients detect
support via `"warp"` in `application-state.ipc_features` and/or non-null
`application-state.warp` (absent on an old core) before sending `set-warp`; if a
future design needed a broadcast `warp-updated` notification, it would require a
protocol bump per the release policy. The Rust client consumes request-scoped
`warp-updated` on its TUI shared connection (`CoreEvent::WarpUpdated`) and via CLI
request-id correlation (`Session::set_warp`) — see
[Rust Client](/architecture/rust-client).

`WarpState.Active` is read from a lock-free atomic snapshot (never behind
`ProxyManager`'s connection mutex), so `get-application-state` and
`application-state` frames still do not wait for an in-flight `connect` — only
`enabled`/`configured`/`endpoint` may come from a `LoadWarp` DB read.

## Broadcasts

Events without a request id go to every connected client:

- `status-changed`, `tun-status-changed`;
- `traffic-sample` (1/s while connected; a cumulative snapshot with rates, not deltas);
- `test-progress` after the first frame;
- `profile-updated` from background test results;
- `subscription-updated` from the scheduler without an id, and as the reply to a
  manual refresh with the request id;
- `xray-progress`;
- `warn` with key `died`.

`subscription-progress` is also broadcast to all clients, but it carries the
request id when the request had one. The TUI consumes events through `core_rx`;
the CLI filters for the frame it needs.

## Disconnects and protocol mismatch

On UDS, a mismatched core is detected from `application-state.protocol_version`.
The TUI does not attach: it stops the mismatched core and respawns it. On TCP,
the `hello` handshake rejects the connection instead.

If the socket closes, the client read loop ends. The TUI can respawn the core
through the normal lifecycle path and reattach; a CLI command exits with code 3
when spawning is disabled or fails. Background events are not replayed: the
client requests a fresh `application-state` on the next attach.

## Client implementations

- `src/core_client/dispatch.rs` maps frames to typed `CoreEvent`s and drives the
  TUI read loop.
- `src/cli/client.rs::Session` adds request-id waiting, fatal-warning handling,
  per-command timeouts, and `open_or_spawn`.
- `lib/TCPServer/server.go` accepts connections, performs the TCP handshake,
  and copies a `Cmd` per request.
- `lib/TCPServer/dispatch.go` routes `msg` to a handler.

## Source map

| Area | Files |
| :--- | :--- |
| Client transport and read loop | `src/core_client/{connection,dispatch,commands}.rs` |
| CLI correlation | `src/cli/client.rs` |
| Core framing and server | `core/core/lib/TCPServer/{framing,server}.go` |
| Core dispatch | `core/core/lib/TCPServer/dispatch.go` |
| Per-request state | `core/core/commands/commands.go` |
| Wire schema | `docs/reference/protocol.md` |

## See also

- [IPC & Wire Protocol](/reference/protocol)
- [Rust Client](/architecture/rust-client)
- [Cloudflare WARP Overlay](/networking/warp)
- [Go Core Daemon](/architecture/go-core)
