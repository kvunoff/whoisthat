---
title: "Routing Engine"
description: "How profiles, Happ and JSON subscriptions become Xray routing, and how live reload works."
audience: "developer"
type: "explanation"
---

# Routing Engine

Routing is assembled in memory from three inputs: manual rules stored in the
encrypted database, an optional Happ routing profile, and an optional provider
JSON configuration. The result is one Xray config that is validated before it
replaces a live process. The user-facing side is in [Routing](/usage/routing);
the exact first-match order is in
[Routing Precedence](/reference/routing-precedence).

## Pipeline

```text
share link / JSON subscription
        │
        ▼
lib/parser or lib/xrayjson          parse and normalize
        │
        ▼
db                                  store profile/rules encrypted
        │
        ▼
mainproxy.ResolveRouting            merge precedence
        │
        ▼
lib/xrayjson                        build routing, DNS, outbounds, inbounds (stats, anti-DPI)
        │
        ▼
xrayjson.ApplyWarp (if WARP on)     append warp-out, rewrite rules and catch-all
        │
        ▼
xrayjson.ApplyWarpProbe            add loopback warp-probe-in + first rule to warp-out
        │
        ▼
xray run -test                      preflight the generated config (fail-closed with WARP)
        │
        ▼
start Xray per candidate → probe    HTTPS trace warp=on; retry next candidate on failure
        │
        ▼
mainproxy.ReloadRouting             stop old Xray, wait ~30 ms, start new one + probe
```

The TUN device and system policy routing are not recreated for a routing-only
change. The old Xray process is stopped, the generated config is validated, and
a new process starts after a short gap; with WARP active, the new process must
also pass the handshake probe before the reload succeeds. Without WARP, a failed
preflight keeps the old session or surfaces a warning per the non-WARP path;
**with WARP enabled/active, preflight, config-build and probe failures are
fail-closed** (never "warn and continue with an unvalidated config"). In
`reloadCoreLocked` an error raised before `p.core.Stop()` leaves the old Xray
running untouched; errors after `Stop` (Start/probe failure) publish
`disconnected` and release both the stats and probe ports. `connect` stops the
old Xray at its start, so a failed WARP connect (including every candidate
failing the probe) leaves the session `disconnected`.

## Manual rules

Rules are stored per group plus a global group. Each rule has a matcher
(domain, IP, CIDR, port, process, protocol, GeoIP/GeoSite) and an action
(`proxy`, `direct`, `block`). The resolver emits structural rules first, then
manual rules, then provider rules, then the catch-all. Manual rules keep
priority over provider rules.

`SetActiveRoutingProfile` stores the selected profile for a group. A failed
database write must not update the in-memory group state; otherwise the UI shows
a profile that disappears after restart.

## Happ profiles

A Happ profile is a provider-owned routing document delivered as a
`happ://routing/...` link or via `wit://`. The ingestion path:

1. Decode the tolerant Base64 payload from the link.
2. Validate size and structure; provider labels are stripped of control
   characters.
3. Upsert the profile into the encrypted database, keyed by group and name.
4. Compile the provider rules into Xray rules.
5. Download provider Geo assets into an isolated per-profile directory, verify
   them, and reload the live config when the active profile changes.

Provider rules are immutable in the editor. A group can run in `auto`, `manual`,
or `subscription` mode; the manual layer still takes priority. The 7-day geo
refresh cooldown and the 100 MiB cap are enforced by the downloader. The format
contract is in [Happ Format Reference](/reference/happ-format).

## JSON subscriptions

A JSON subscription is detected before the URI parsers see the body. Each server
entry is stored as a managed profile with the provider's raw Xray config. The
provider owns routing, DNS, balancers, and outbounds; the daemon adapts only the
parts that must be local:

- `ext-ip:` / `ext-domain:` placeholders are resolved;
- `dialerProxy` and balancer references are mapped to the local outbounds;
- statistics and inbound settings are injected;
- the config is preflighted like a manual one.

Managed profiles are marked `Managed` and cannot be edited in the same way as
share-link profiles. A refresh replaces the provider payload without touching
manual rules. See [JSON Subscriptions](/networking/json-subscriptions).

## WARP overlay integration (`ApplyWarp`)

When WARP is enabled for the upcoming session, `xrayjson.ApplyWarp(config,
profile, carrierTag)` (`core/core/lib/xrayjson/warp.go`) runs **after** normal
assembly — after `Prepare` (managed JSON) or `injectRoutingConfig` (legacy/share
link and Happ), manual rule mapping, stats injection and anti-DPI `finalmask`
application — and **before** preflight and `Start`. Because provider fallback and
balancer helpers (`proxyTagsWithoutDialerProxy`, `collectProxyTags`,
`defaultProxyTarget`) already ran and `warp-out` carries `sockopt.dialerProxy`,
`warp-out` is never selected as a provider fallback candidate and receives no
anti-DPI masks (`antidpi.go` itself is unchanged).

`ApplyWarp` and `ApplyWarpProbe` are called from all three config-producing
paths so preflight and the running config match:

- `mainproxy.Connect` (share-link and managed paths);
- `mainproxy.reloadCoreLocked` (routing reload, TUN enable/disable, split changes);
- `mainproxy.buildPreflightConfig` (so `xray run -test` validates the exact WARP
  chain and probe inbound/rule that will run). `buildPreflightConfig` and the
  managed path in `Connect`/`reloadCoreLocked` pass `prepared.ProxyTags` from
  `xrayjson.Prepare` through instead of discarding them.

After preflight, `Connect`/`reloadCoreLocked` start Xray with a candidate
endpoint and run `probeWarpHandshake` (loopback `warp-probe-in` →
`warp-out`, HTTPS `1.1.1.1/cdn-cgi/trace` requiring `warp=on`) under the shared
probe budget; a failed candidate is stopped and the next stored candidate is
started. `ApplyWarpProbe` validates reserved tag/rule conflicts, malformed
`inbounds`/`routing`/`rules`, port range and inbound port collisions. The probe
port is allocated from the same port pool as `statsApiPort` and released on
all failure/stop/exit paths (reload's defer is the single owner on reload).

The `carrierTag` is derived from the single proxy tag: `"proxy"` for a share-link
profile, or the single `ProxyTags` entry for a managed JSON config
(`len(proxyTags) == 1`). Multi-proxy JSON, `balancerTag` rules, balancer
`selector` prefixes (parsed as an Xray `StringList`: comma-separated string or
array, empty elements included — `""` or `","` match everything by prefix) or
`fallbackTag` selecting the carrier/`warp-out`, non-empty `routing.script`,
foreign `dialerProxy`/`proxySettings` chains to the carrier, untagged non-service
outbounds, or a pre-existing `warp-out` tag/rule reference are all rejected.
`ApplyWarp` is intentionally **not idempotent**: calling it a second time on an
already-processed config fails.

Exact `outboundTag` rewrite and terminal catch-all rules
(`{"type":"field","network":"tcp,udp","outboundTag":"warp-out"}` when original
`outbounds[0]` default is carrier and no effective catch-all exists) are owned by
[Routing Precedence](/reference/routing-precedence). WARP also requires an
`injectRoutingConfig` success on legacy/Happ assembly: with WARP enabled an
`injectRoutingConfig` error is fatal rather than log-and-continue on the
unmodified config.

**Active snapshot vs saved settings**: `Connect` resolves the ordered ingress
candidates, builds the config per candidate, and on success captures the WARP
snapshot
`{record, resolvedProfile (literal endpoint), candidates, bootstrapHosts}` and
publishes it to the lock-free `activeWarp` field only after Xray `Start` **and**
the handshake probe (`probeWarpHandshake` through loopback `warp-probe-in` →
`warp-out`, `GET https://1.1.1.1/cdn-cgi/trace` requiring `warp=on`) succeed
before status becomes `connected`. A failed candidate is stopped and the next
candidate is tried within the shared 5 s probe budget; if all fail, `connect`
returns `connect-failed` without publishing a snapshot and releases both the
stats port and the probe port. `reloadCoreLocked` always rebuilds from that
`activeWarp` snapshot and its saved bootstrap hosts — not from newer `set-warp`
edits in `warp.json` — and re-probes the pinned endpoint first (falling back to
the stored candidates without fresh DNS) within a 3 s reload budget. On failure
after the old core stopped, the snapshot is cleared and the session becomes
`disconnected`; on success a new immutable snapshot with the same record/
candidates is published. Saved WARP changes apply on the next `connect`
(reported via `application-state.warp.pending`). WARP snapshot fields are never
passed to tester/probe configs; the `warp-probe-in` tag and probe port are
reserved from provider collisions.

## DNS assembly

The routing builder also emits the DNS block:

- legacy resolver list for direct queries;
- tagged `domestic-dns` and `remote-dns` servers for Happ mode;
- `dns-out` and the port-53 hijack;
- FakeDNS allocation when TUN, global proxy, and split mode allow it.

The resolver matrix belongs to [DNS & FakeDNS](/networking/dns); the kernel
side is in [Kernel Networking](/architecture/networking).

## Failure modes

- Invalid provider payload: rejected before it reaches the database.
- Failed `xray run -test` (without WARP): the old session is kept and a warning is emitted. With WARP enabled/active the failure is fatal: pre-core-stop reload errors keep the old Xray with active snapshot intact and release only newly allocated stats/probe ports; `connect` errors leave `disconnected` and release its ports.
- Failed database write: in-memory state must not diverge from disk.
- Missing split cgroup: TUN start fails with an actionable error rather than
  running without the requested split.
- Live reload during a subscription update: provider rules are swapped only
  after a successful preflight.

## Source map

| Area | Files |
| :--- | :--- |
| URI parsers | `core/core/lib/parser/` |
| Xray config assembly | `core/core/lib/xrayjson/` |
| Happ ingestion | `core/core/lib/happ/` |
| Happ DNS and FakeDNS | `core/core/lib/happdns/` |
| Resolution and reload | `core/core/lib/proxy/mainproxy/{routing,mainproxy}.go` |
| Database | `core/core/db/` |
| WARP chain builder | `core/core/lib/xrayjson/warp.go` |
| Precedence contract | `docs/reference/routing-precedence.md` |

## See also

- [Routing](/usage/routing)
- [Routing Precedence](/reference/routing-precedence)
- [Happ Format Reference](/reference/happ-format)
- [JSON Subscriptions](/networking/json-subscriptions)
- [Kernel Networking](/architecture/networking)
- [Cloudflare WARP Overlay](/networking/warp)
