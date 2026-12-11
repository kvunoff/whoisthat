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

## Attach sequence

1. The client connects to the UDS or TCP endpoint.
2. On attach the TUI sends full `get-application-state` with a unique `id` on
   the same socket it will keep reading. Read-only CLI commands may instead send
   `profile_mode: "summary"` and page profiles with `get-group-profiles`; those
   replies are request-scoped and never broadcast.
3. The core may emit connection-wide `warn`/`error` frames before the reply; the
   client keeps them, ignores snapshots carrying another client's `id`, and
   applies the matching `application-state` once.
4. The reply carries the current `traffic` snapshot, so a fresh client renders
   rates immediately instead of waiting for the next tick.
5. The TUI applies the snapshot, then keeps the read loop open for `CoreEvent`s.
   It does not send a second immediate `get-application-state`.

Read-only CLI commands do not spawn a core. Mutating commands call
`open_or_spawn`, which starts a local core only for the default endpoint;
`--tcp`/`--socket` never spawn, because the new daemon would listen elsewhere.

## Full and summary state

The core can describe the same installation in two shapes. A **full state**
includes every group with its profile array; it is the TUI's attach snapshot.
A **summary state** keeps group and routing metadata and adds `profile_count`,
but sends no profile arrays. Metadata-only list commands use the summary;
commands that need a specific profile request the full state.

```text
TUI  get-application-state {}                     → full state (broadcast)
CLI  get-application-state {profile_mode:summary} → summary (request-scoped)
CLI  get-group-profiles {group_id,offset,limit}   → profile page (request-scoped)
```

The distinction matters because a full state reads and decrypts every profile.
On a 50,000-profile subscription that is O(n) work on each poll. The summary
skips that work and returns only counts; the TUI's full attach snapshot remains
O(n) and is the larger memory user.

### Summary state

`get-application-state` accepts the optional `profile_mode` field. Omitted or
`"full"` returns the full state and keeps the existing broadcast behavior.
`"summary"` returns groups with an empty `profiles` array, sets
`profiles_omitted: true`, and adds `profile_count` when it is nonzero. The
summary is a complete snapshot, not a partial update: a client can use it to
render the group tree, connection status, routing metadata and counts, but not
profiles.

Summary replies are request-scoped. They go only to the connection that sent
the request, because the TUI applies any `application-state` it receives. A
broadcast summary would make an attached TUI replace its profile tree with an
empty one. The TUI therefore requests full state on attach and ignores a
summary state for the tree if one arrives from a buggy peer.

### Profile pages

`get-group-profiles` reads profiles only when a client needs them. `offset` is
an index into the effective profile-ID list; `limit` defaults to 200 and is
capped at 1000. `total` is the upper bound of that list, and `limit` in the
response is the effective clamp. A client must advance by the effective `limit`,
not by `len(profiles)`, because a corrupt profile is counted in `total` but
skipped from the page. Refetch after `subscription-updated`; a concurrent
import can change the group between pages.

The reply is request-scoped for the same reason as the summary: `group-profiles`
is a new frame that an older TUI does not know.

### Compatibility and failure modes

Both features are advertised in `application-state.ipc_features`:
`state-profile-summary` and `group-profiles`. An older core ignores
`profile_mode` and returns the full state; an older client ignores the new
fields. The wire protocol version does not change.

Never broadcast a summary or a profile page. The TUI turns an unknown `msg` into
an error event, and an older TUI applies every `application-state` it receives.
If a summary cannot be built, the core sends the warning only to the requester
and keeps the group list empty; it does not fall back to broadcasting a
profile-less state.

Exact fields and limits are in
[IPC & Wire Protocol](/reference/protocol).

## Requests and correlation

A request may carry an `id` string. The core copies it into a per-request
`cmd.Cmd`, and every notification produced while handling that request echoes
the id. This lets a CLI process ignore unrelated broadcasts and other clients'
events.

Two patterns coexist:

| Pattern | Example | What to wait for |
| :--- | :--- | :--- |
| Direct reply | `get-application-state`, `profile-details` | the id-carrying reply |
| Request-scoped reply | `get-application-state` with `profile_mode: "summary"`, `get-group-profiles`, `list-db-backups` | the id-carrying reply; only the requester receives it |
| Broadcast reply | `status-changed`, `traffic-sample`, `test-progress` | a matching broadcast, usually with a predicate |
| Two frames | `update-routing` / `set-manual-routing-source` | `group-updated`, then `routing-updated` |
| Two frames | `add-group` / `update-group` | `group-added`/`group-updated`, then `subscription-updated` |
| Two frames | `test-group` | the first `test-progress` carries the id; later ones are broadcasts |
| Opt-in progress | `update-subscription` with `progress: true` | `subscription-progress` frames (broadcast with the request id when present), then `subscription-updated` |
| No direct reply | `cancel-subscription` | the active import ends with `subscription-updated` `cancelled: true`; with no active import, a `warn` |

`subscription-progress` is broadcast to every client, not unicast. The id only
correlates it with the request; the TUI sends `update-subscription` without an
id, so its progress frames are id-less. The `cancelled` frame carries the id of
the refresh request, not the cancel request.

`set-kill-switch` and `set-split-tunnel` are special: the reply is
authoritative and may be followed (or preceded) by a `*-failed` warning.
Compare the requested value with the reply, not the warning alone. The
kill-switch reply carries both `enabled` (intent) and `armed` (kernel state).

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
- [Go Core Daemon](/architecture/go-core)
- [Glossary](/reference/glossary)
