---
title: "Go Core Daemon (`whoisthat-core`)"
description: "How the Go daemon starts, dispatches commands, manages state, and tears down."
audience: "developer"
type: "explanation"
---

# Go Core Daemon (`whoisthat-core`)

The core is a long-running Go daemon. It owns the encrypted database,
subscriptions, routing, TUN, the kill-switch, the pinned Xray runtime and the
IPC server. The Rust client only sends commands and renders events.

## Startup lifecycle

`core/core/main.go` runs this sequence:

1. Parse `--version`/`--help`.
2. Configure the rotating log and crash output.
3. Refuse to start (exit 78) when the process holds `CAP_NET_ADMIN` but the uid
   has no entry in `/etc/whoisthat/authorized.d/`. Capless builds skip this.
4. Take the host-wide `flock` on `/var/lib/whoisthat/run.lock` and exit 78 when
   another core holds it; this keeps exactly one core on the host. A capless
   build continues when the lock file is absent; a capped core fails closed.
5. Create and validate the runtime directory (owner, mode `0700`, no symlink).
6. Load `config.json` (`AppConfig`). This happens before the per-uid lock so an
   `ipc-socket-path` override is known.
7. Acquire the per-uid single-instance flock. A second core of the same uid
   exits 0, so systemd `Restart=on-failure` does not loop.
8. Raise permitted network capabilities (`CAP_NET_ADMIN`, `CAP_NET_RAW`) into
   the inheritable and ambient sets for privileged children.
9. Refuse to start if another core still owns the IPC socket, and refuse (exit
   78) when an older core that does not take the global lock is still running.
10. If no core is live, run `tunmode.ReconcileOrphanedRules()` and re-arm the
    kill-switch when `kill-switch-enabled` is set.
11. Ensure geo assets (`geoip.dat`, `geosite.dat`).
12. Initialize the encrypted database and load the master key. Before creating
    the database directory, reconcile an interrupted snapshot restore: an
    incomplete or unmarked `db.restore-*` staging directory is never installed,
    staging next to a markerless live is moved to `db.orphan-*`, staging next
    to a marked live is moved to `db.broken-*`, and with no live database the
    newest complete staging or `db.broken-*` copy is restored. Before the daily
    snapshot, recover a group left in fallback staging, remove
    `.new-*`/`.del-*`/`.geo-staging-*` leftovers, and only then run the legacy
    encryption migration; a migration error skips the snapshot.
13. Initialize `ProxyManager`, its pre-start kill-switch handler, and the
    persisted test config.
14. Initialize `TunModeManager`.
15. Initialize `xraymgr` and, if needed, start a background runtime download.
16. Check for missing external binaries and prepare the warning hints.
17. Start `TCPServer` (UDS, optional TCP).
18. Start boot autoconnect and the subscription auto-update loop in a
    goroutine.
19. Install the SIGINT/SIGTERM handler and block.

The startup order matters: the lock and socket probes run before the orphan
reconcile, so a new core never tears down rules owned by a live one.

## Command dispatch

`lib/TCPServer` accepts connections and reads frames:

- 4-byte big-endian length + JSON, maximum 64 MiB (`framing.go`);
- UDS is gated by filesystem mode `0600` and a `SO_PEERCRED` uid check;
- the opt-in TCP listener requires a `hello` with the per-user token and a
  matching protocol version before any command is processed.

`dispatch.go` switches on `msg` and unmarshals into the matching
`structs.*Data` type. A per-request `cmd.Cmd` carries:

- `DB`, `TunManager` and `Broadcast`;
- `RequestID`, echoed on notifications produced by the request;
- a `Reply` hook that enqueues a frame only to the requesting connection;
- an optional background `WaitGroup` for subscription work started by
  `AddGroup`/`UpdateGroup`.

The server copies `Cmd` per request, so one request cannot mutate another's
correlation id or wait group. `commands/connection-mutex.go` serializes
connection changes so two clients cannot race the Xray/TUN transition.

## State and subsystems

- `db` owns the encrypted files, group/profile/routing persistence, snapshots
  and the degraded read-only state. Subscription refreshes and large manual
  imports stage the whole group and swap it in with one `syncfs` and an atomic
  directory exchange; JSON subscriptions stream one config at a time under a
  per-group writer lock, and single profile edits stay per-file. `update-subscription`
  can opt into progress; `cancel-subscription` aborts staging and leaves the
  previous group in place. `RestoreSnapshot` waits for any active import. See
  [Data & Encryption](/architecture/data-and-encryption#bulk-group-updates) and
  [IPC & Wire Protocol](/reference/protocol#subscription-progress-and-cancellation).
- `ProxyManager` resolves routing, builds Xray JSON in memory, preflights it,
  starts/stops Xray and publishes stats. Global anti-DPI settings are compiled
  into `streamSettings.finalmask` for URI and managed JSON profiles; provider
  masks win and only missing directions are filled. When WARP is enabled,
  `mainproxy` loads the WARP record, strict-resolves ordered endpoint candidates
  before config assembly, appends `warp-out` via `xrayjson.ApplyWarp`
  (`xrayjson.ApplyWarpProbe` adds the loopback `warp-probe-in` inbound and first
  routing rule), starts Xray per candidate, runs `probeWarpHandshake` (HTTPS
  trace `warp=on` through that loopback inbound under a shared deadline), and
  publishes an immutable active session WARP snapshot
  (`record`, `resolvedProfile`, `candidates`, `bootstrapHosts`) in a lock-free
  field only after `Start` and the probe succeed. Candidate retry on `connect`
  and reload uses `p.statsApiPort` plus `p.warpProbePort` from the port pool;
  both are released on failure/stop/exit, with reload's deferred cleanup as the
  single owner. A core-swap reload preserves the snapshot, gates `active` with
  a separate lock-free reloading flag so `pending` is still computed from the
  preserved snapshot, probes the pinned endpoint first and retries stored
  candidates without fresh DNS, replacing the snapshot only on success. Traffic
  classification takes an explicit per-session `warpApplied` flag
  (`traffic.ClassifyOutboundsForSession`) rather than inferring WARP from
  outbound tags in config JSON.
- WARP overlay state (`core/core/structs/warp.go`): `lib/warp` parses and
  validates the WireGuard INI (`ValidateWarpProfile` is shared by the parser, DB
  layer and `ApplyWarp`). `db/warp.go` (`LoadWarp`, `SaveWarp`, `UpdateWarp`,
  `DeleteWarp`, all under `db.mu`) persists `WarpRecord` in strict AES-256-GCM
  `warp.json` with no plaintext fallback, caches the decoded `LoadWarp` result
  (deep-copied on return) and invalidates it on writes, `DeleteWarp`, snapshot
  restore and `Initialize`. `commands/warp.go` (`SetWarp`) handles `clear` before
  `LoadWarp`, replies request-scoped `warp-updated` (logging if no reply channel
  exists) and broadcasts `application-state`. The `application-state.warp` builder computes `Active`
  and `Pending` from the saved record plus lock-free runtime snapshot (`Active`
  reads do not take `ProxyManager`'s connection mutex), and reads `warp` before
  `db_status` so a decrypt failure's `markDegraded` appears in the same frame.
  Full behavior is in [Cloudflare WARP Overlay](/networking/warp) and wire schema
  in [IPC & Wire Protocol](/reference/protocol).
- `TunModeManager` owns TUN, policy routing, split cgroups, DNS hijack,
  kill-switch and orphan reconciliation. The `network_settings` block (`tun_mtu`
  and `dns_servers`) is stored in `AppConfig` and applied on the next connect:
  the MTU reaches the Xray native TUN inbound through `parser.ParseUriWithTun`
  and `xrayjson.Options`, and the kernel `whoisthattun` interface through
  `tunmode.createTun`. `commands/network-settings.go` writes both fields
  atomically; an older core simply never sends the optional block.
- `AppConfig` also stores the loopback proxy ports (`socks-port`/`http-port`)
  and `disable-transparent-huge-pages`. `commands/core-settings.go` implements
  `set-proxy-ports` (validates both ports are in `1..65535`, differ, and differ
  from `core-tcp-port`; applied by the next connect or live reload) and
  `set-memory-settings` (persisted immediately, applied at core startup through
  `prctl(PR_SET_THP_DISABLE)`), replying request-scoped before broadcasting
  `application-state`. Load-time sanitization resets invalid ports to the
  `3090`/`3091` defaults. New cores advertise `proxy-ports` and
  `memory-settings` in `ipc_features` and expose `memory_settings` alongside the
  existing `proxy_ports` block.
- `xraymgr` pins the Xray version, downloads and verifies it, and can adopt an
  exact system binary.
- `PortPool` leases ephemeral ports to temporary test Xray instances.
- `commands/subscription_scheduler.go` probes unknown intervals, then refreshes
  groups on their provider or manual schedule with backoff. A 304 counts as a
  successful check: the scheduler uses the newer of `sub_last_updated` and
  `sub_last_checked`, so an interval-less group is not re-probed on every tick.
  Changing the subscription URL clears the stored validators. Background
  refreshes do not run latency tests or reload a live DNS/routing/TUN session.

## Traffic accounting

`lib/traffic` owns one sampler per connection generation. `injectStatsConfig`
enables Xray's inbound/outbound counters and exposes `StatsService` on a
loopback port; `XraySource` reads all per-outbound counters over one reused gRPC
connection and classifies them by the protocol of the outbound in the config
actually handed to Xray (`freedom` is direct, `dns`/`blackhole`/`api` are
excluded). For a WARP chain (`warp-out` wireguard with `dialerProxy`),
`ClassifyOutbounds` classifies `warp-out` as `proxy` and a carrier used purely as
`dialerProxy` transport (not targeted by rules/balancers, default covered by
catch-all) as `other` so encapsulated traffic is not counted twice; non-WARP
provider configs with `dialerProxy` keep their existing classification.
`tunmode.BypassCounters()` reads the byte counters of the firewall
rules that mark split-`exclude` and conntrack-bypass traffic; it reads only the
tables WhoisThat owns (`ip`/`ip6 whoisthat_mangle`, and `inet whoisthat_split`
in `exclude`), never the whole ruleset, and skips the poll in `include`.
`CompositeSource` merges the two.

`Meter` keeps monotone session totals, computes rates over the real elapsed
interval, resyncs on a counter rollback and emits a `traffic-sample` frame on
every tick, including idle and degraded ticks. Bypass keeps its own successful
baseline and time, so a failed firewall poll neither resets the baseline nor
adds already-counted bytes on recovery. A separate atomic snapshot backs
`ProxyManager.GetTraffic()`, so `application-state` can serve a cold-start
read without consuming a broadcast. The wire schema is owned by
[IPC & Wire Protocol](/reference/protocol). Measured process memory and the
conditions behind it are in [Memory Footprint](/reference/memory).

## Warnings, errors, and logs

Commands report recoverable failures with `cmd.warn(key, message)`, which emits
a `warn` notification carrying the request id. Fatal protocol/notification
problems use the `error` notification. Handlers log the underlying cause and
avoid claiming success after a failed state write.

The core log is `~/.config/whoisthat/core.log` (Lumberjack, 20 MB, two backups).
`core-crash.log` captures Go panic output. The TUI can change the live level
with `set-log-level`.

## Shutdown

SIGINT/SIGTERM or the `die` command starts a bounded teardown:

1. `ProxyManager.Stop()` stops the Xray child.
2. `TunModeManager.Stop()` removes TUN, policy routing, split and DNS-hijack
   rules.
3. The Unix socket is removed.
4. A `warn` with key `died` is broadcast.
5. Cleanup is bounded to 10 seconds; the next startup reconcile removes
   anything left behind.

The kill-switch block is deliberately **not** removed on shutdown. It is
removed only by `kill-switch=false` or by the startup reconcile (which re-arms
it if the intent is still enabled).

## Source map

| Area | Files |
| :--- | :--- |
| Entry point and startup | `core/core/main.go` |
| IPC server and dispatch | `core/core/lib/TCPServer/` |
| Command handlers | `core/core/commands/` |
| Database | `core/core/db/` |
| Group staging and bulk add | `core/core/db/{staging,bulk}.go` |
| Streaming import, locks, and scheduling | `core/core/commands/subscription_{import,runs,source,scheduler}.go`, `core/core/db/{import,locks}.go` |
| Proxy, routing, tester | `core/core/lib/proxy/mainproxy/` |
| Traffic accounting | `core/core/lib/traffic/`, `core/core/lib/proxy/tun/counters.go` |
| TUN and kernel networking | `core/core/lib/proxy/tun/` |
| Xray runtime | `core/core/lib/xraymgr/` |
| Port leasing | `core/core/lib/PortPool/` |
| Config and storage | `core/core/lib/AppConfig/` |
| Network settings contract | `core/core/structs/network.go`, `core/core/commands/network-settings.go` |
| Proxy ports and memory settings | `core/core/structs/memory.go`, `core/core/structs/network.go`, `core/core/commands/core-settings.go` |
| WARP structs and IPC command | `core/core/structs/warp.go`, `core/core/commands/warp.go`, `core/core/commands/application-state.go` |
| WARP profile parser and storage | `core/core/lib/warp/`, `core/core/db/warp.go` |
| WARP Xray chain builder | `core/core/lib/xrayjson/warp.go` |

## See also

- [Rust Client](/architecture/rust-client)
- [IPC & Event Flow](/architecture/ipc-flow)
- [Kernel Networking](/architecture/networking)
- [Routing Engine](/architecture/routing-engine)
- [Cloudflare WARP Overlay](/networking/warp)
