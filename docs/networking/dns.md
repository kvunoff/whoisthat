---
title: "DNS & FakeDNS"
description: "Resolver paths, DNS hijacking, FakeDNS, and leak limits in TUN mode."
audience: "user"
type: "explanation"
---

# DNS & FakeDNS

WhoisThat intercepts DNS in TUN mode so queries cannot leave through the physical interface behind the VPN's back. Which resolver answers depends on the active profile: the legacy path uses your configured `dns-servers`, while a Happ profile can supply its own domestic/remote resolvers and FakeDNS.

---

## Modes at a glance

| Mode | When it is used | Resolver |
| :--- | :--- | :--- |
| **Legacy** | Manual routing, or a Happ profile without a DNS section | `dns-servers` from `config.json`, reached through the physical gateway (with WARP enabled, **still direct** for application queries) |
| **Happ DNS** | The active Happ profile has `RemoteDNS*` / `DomesticDNS*` | Xray's tagged `remote-dns` (through the proxy, or through `warp-out` with WARP) and `domestic-dns` (direct) |
| **FakeDNS** | Happ DNS plus TUN, `GlobalProxy=true`, split mode `off`/`exclude` | Fake pool first, then the real Happ resolvers |
| **Managed JSON** | JSON subscription profile with provider DNS | Port 53 to `dns-out` sink (TUN); Xray's own DNS queries follow provider rules, then the default handler |

The hijack rules are installed only while TUN is active. Proxy mode has no
kernel-level DNS interception; applications must use the SOCKS5/HTTP inbound.

## Choosing a resolver

- With manual routing or a profile without DNS fields, set `dns-servers` in
  `config.json` (or through `whoisthat settings`) to resolvers you trust. They
  are reached through the physical gateway.
- With a Happ profile, use the provider's `RemoteDNS`/`DomesticDNS` values. Do
  not override them unless you know which queries should go direct and which
  should go through the proxy.
- Changing `dns-servers` through `whoisthat settings` takes effect on the next
  connect; an active connection keeps its current resolvers. Live reconciliation
  of the hijack, cgroup rules and `resolvectl` applies only to a Happ profile
  change or a split-tunnel mode change.

## Limits

- Only destination port 53 is hijacked. DoH/DoT to another port, or an
  application with its own resolver, is not intercepted.
- In `include` split mode the Happ hijack and FakeDNS are disabled by design;
  only the launched apps use the tunnel.
- FakeDNS does not map ICMP; a successful `ping <fake-ip>` does not prove
  reachability.
- QUIC/HTTP-3 is not in the FakeDNS `destOverride` list, so it may be routed by
  IP instead of domain.

---

## Legacy resolver hijack

With the legacy path:

1. `nat OUTPUT` and `nat PREROUTING` DNAT outbound UDP **and** TCP port 53 to the first IPv4/IPv6 address in `dns-servers`.
2. The DNATed query is routed through the physical gateway and masqueraded there, so it does not enter the TUN default route.
3. Xray's `freedom` outbound uses `dns-servers` for direct destinations.

`dns-servers` are also used to resolve the proxy server's own hostname: entries are queried sequentially and A/AAAA answers are merged (no parallel race or "fastest IP" selection). (The optional WARP endpoint hostname uses a separate strict parallel resolver described in [WARP endpoint resolution](#warp-endpoint-resolution).)

::: warning Legacy TUN DNS with WARP enabled
When the legacy resolver path is active in TUN mode (manual routing, a share-link
profile, or a Happ profile without DNS) and Cloudflare WARP is enabled, the
kernel DNAT above is unchanged: **application DNS queries still go directly to
`dns-servers` through the physical gateway — they do not enter Xray or WARP.**
Early returns for `fwmark 1` (split-`exclude` apps, Xray direct sockets) are also
unchanged. This is a deliberate stage-1 limitation; switching legacy TUN DNS to
an Xray sink is a future stage.

What *does* change in legacy configs with WARP is Xray's **internal** routing
rule `port 53, udp → proxy`: it becomes `port 53, udp → warp-out`. So internal
DNS queries issued by Xray (and any DNS that reaches Xray's routing engine in
proxy mode) go VPN → WARP, while kernel-hijacked TUN application DNS bypasses
Xray and stays direct. For application DNS through WARP in TUN mode, use a Happ
DNS profile (`remote-dns`) or proxy mode.
:::

The legacy hijack is independent of the split-tunnel mode: when the legacy path is active it stays installed in `off`, `exclude` and `include`.

---

## Happ DNS

A Happ profile can replace Xray's DNS section entirely. WhoisThat routes queries through two tagged resolvers:

- **`remote-dns`** — resolved through the proxy outbound (`inboundTag: remote-dns → proxy`; with Cloudflare WARP enabled this rule is rewritten to `remote-dns → warp-out`, so `remote-dns` travels VPN → WARP);
- **`domestic-dns`** — resolved directly (`domestic-dns → direct`, unchanged with WARP).

The kernel side uses two **sink addresses** that are not assigned to any interface:

- `198.18.0.53` (IPv4)
- `fd00::53` (IPv6)

Queries are DNATed to a sink, survive the DNAT, follow the TUN default route and are read by Xray's TUN inbound. Xray then matches `tun-in :53 → dns-out`. Sink packets must never be delivered locally: if one of these addresses is assigned to an interface, the hijack stops working.

The hijack installs early returns so it never captures:

- sockets marked `1` (Xray's `freedom` outbound and split-`exclude` apps);
- traffic already addressed to the sink;
- the active VPN server IPs (a server listening on port 53 stays reachable).

`resolvectl dns <tun> 198.18.0.53` + `resolvectl domain <tun> "~."` points systemd-resolved at the same sink.

Alongside those, the core sets per-link `resolvectl dnsovertls <tun> no` for the Happ sink. Without it, a global `DNSOverTLS=yes` makes systemd-resolved attempt TLS to the sink on port 853, where nothing listens — the sink and Xray's TUN inbound serve plain port 53 — and resolution times out. The legacy hijack leaves the link's DNS-over-TLS setting untouched because its address is the configured resolver, not the Happ sink.

The setting is per-link only: the global `resolved.conf` is not changed. `resolvectl revert <tun>` clears it when the hijack is reapplied, and removing the link on stop drops it with the other per-link values. On systemd versions without per-link `dnsovertls`, the command fails silently and the old failure under a global `DNSOverTLS=yes` remains.

### Resolver selection and bootstrap

- `GlobalProxy = true`: `domestic-dns` is emitted only for the profile's direct domains (with `skipFallback`); `remote-dns` is the fallback for everything else.
- `GlobalProxy = false`: `domestic-dns` is the primary fallback; `remote-dns` is used only for the profile's proxy domains (with `skipFallback`).
- If the profile has no usable resolvers, `dns-servers` is used as a fallback.

`dns.hosts` is merged in this order (first value wins):

1. `DnsHosts` from the profile;
2. the DoH/DoU hostname mapped to `RemoteDNSIP`;
3. the domestic DoH/DoU hostname mapped to `DomesticDNSIP`;
4. the resolved IPs of the VPN server itself.

The last entry is required in TUN mode: when Xray reconnects, the system resolver is already captured, so the server domain must be resolvable without asking the tunnel it is about to establish. When WARP is enabled, the original WARP endpoint hostname (if not already a literal IP) and its resolved IPs are merged into `dns.hosts` non-overwriting in all config paths — Happ, managed JSON, and legacy/share-link (where `injectRoutingConfig` now merges bootstrap hosts too). Live reloads keep the active session's WARP bootstrap hosts.

---

## Managed JSON DNS

For managed (JSON subscription) profiles the provider supplies its own `dns` and
routing rules. In TUN mode, port 53 is captured to a Happ-like sink and Xray
routes `tun-in` port-53 traffic to `dns-out` (`dns-out` and `tun-in` port-53
rules are left untouched by WARP).

Xray's **own** DNS queries also traverse Xray's router. With WARP enabled, their
path depends on the provider's rules and default outbound:

- **Provider rules win first**: any rule matching the DNS query's destination
  (domain, IP, port, inbound tag) keeps its normal priority and target.
- **Without matching provider rules** the query falls to the default handler:
  - carrier first outbound (`outbounds[0]` is carrier) + `warp-out` catch-all
    (or rewritten carrier catch-all) → query goes to `warp-out` (VPN → WARP);
  - non-carrier default (for example `direct` as `outbounds[0]`, or an existing
    `direct` catch-all) → query goes `direct` (no `warp-out` catch-all is forced).

## WARP endpoint resolution

### Official WARP domain ingress rotation at connect

For the official `engage.cloudflareclient.com` endpoint host, each new `connect`
strictly resolves the domain through `dns-servers` first (unchanged fail-closed
rules above) and builds an ordered candidate IP list: resolved IPv4 addresses
followed by resolved IPv6 addresses, then the deduplicated official Cloudflare
WARP ingress fallback IPs `188.114.97.1`, `188.114.96.1` and `188.114.99.1`
(port preserved). The `connect` attempt starts at the next position
(`warpConnectSeq % len`) and tries candidates in order until the WARP handshake
probe succeeds; success advances the sequence past that candidate, all-fail
advances by one.

Why: the peer `PublicKey` in your WireGuard profile cryptographically
authenticates the WARP server regardless of which official Cloudflare ingress IP
receives the packets, while some provider networks have partially blackholed
transit paths to a single anycast IP (`162.159.192.1`) where WireGuard
handshakes get dropped per UDP flow. Before publishing `connected`/`active:
true`, the core sends an HTTPS `GET https://1.1.1.1/cdn-cgi/trace` probe through
a dedicated loopback `warp-probe-in` inbound routed to `warp-out` (see
[Cloudflare WARP Overlay — Handshake probe and endpoint reachability](/networking/warp#handshake-probe-and-endpoint-reachability)).
A candidate that times out or fails the probe is stopped and the next candidate
is tried automatically within the probe budget, so landing on a blackholed path
does **not** require editing `.conf` or manually reconnecting.

Once chosen, the literal IP endpoint is **pinned in the active session snapshot**
(which also stores the ordered `candidates` list): routing/TUN reloads and
`enable-tun` probe the pinned endpoint first and fall back to the stored
candidates without fresh DNS if it fails. Reloads do not change the round-robin
position; `pending` is unaffected by rotation because it compares the original
saved `WarpRecord`, not the resolved literal endpoint. Literal IP `Endpoint`
values and non-Cloudflare hostnames yield a single candidate (still probed) and
are never rotated or redirected to Cloudflare IPs.

The peer `Endpoint` in your WARP WireGuard config is resolved by the core
**before** building Xray JSON, using a dedicated strict resolver
(`ResolveDomainNoFallback`), not the sequential VPN-host resolver and not
system DNS:

- **Literal IP endpoint**: used directly with no DNS lookup.
- **Domain endpoint**: resolved **only** via the configured `DnsServers`
  (`dns-servers` in `config.json`). There is **no** `/etc/resolv.conf` or system
  resolver fallback. An empty `DnsServers` list is an immediate error.
- **Shared 5-second budget**: all server queries share one context deadline and
  run in parallel via `ExchangeContext`, so one black-holed DNS server does not
  serialize timeouts across the whole list.
- **Address family and format (single-candidate domains)**: IPv4 is preferred
  if any A record is returned; otherwise an AAAA address is used and formatted
  with `net.JoinHostPort` as `[ip]:port` (IPv6 brackets handled correctly). The
  official domain uses every resolved candidate plus fallbacks as above.
- **Literal endpoint in Xray**: `peers[0].endpoint` in `warp-out` is set to this
  literal `ip:port` for each probed candidate, fixing the endpoint address
  family and avoiding further DNS lookups for the endpoint at dial time. The
  original hostname is still recorded in `application-state.warp.endpoint` for
  display and merged into `dns.hosts`.

If resolution fails (or no configured DNS server answers within the 5-second
budget, even when system DNS would answer), `connect` **fails closed** with
`connect-failed` before Xray starts. Because the kernel only ever sends packets
to the VPN server (outer WireGuard UDP rides inside `dialerProxy`), the resolved
WARP endpoint IP is **not** added to `profileIPs`, direct-route exceptions
(`setupProxyIpRoutes`) or the kill-switch allowlist. Full overlay rules are in
[Cloudflare WARP Overlay](/networking/warp).

---

## FakeDNS

FakeDNS is enabled only when **all** of these are true:

- TUN mode is active;
- the active source is a Happ profile with a DNS section;
- the profile sets `FakeDNS: "true"`;
- `GlobalProxy == true`;
- split mode is `off` or `exclude` (not `include`).

When active, WhoisThat:

- adds `198.19.0.0/16` and `fc00::/18` fake pools to Xray;
- prepends a tagged `fakedns` server to `dns.servers`;
- adds `fakedns` to `destOverride` on `tun-in` only;
- keeps `routeOnly: false` and forces `IPIfNonMatch` if the profile asked for `AsIs`.

The pools do not overlap the TUN address (`198.18.0.1`), the DNS sink (`198.18.0.53`) or their IPv6 counterparts.

Limitations:

- ICMP is not mapped back to the real host. The TUN stack may answer `ping <fake-ip>` locally, so a successful ping does not prove reachability. Use TCP/HTTP.
- QUIC/HTTP-3 is not in `destOverride`, so HTTP/3 to a fake domain may bypass domain sniffing.
- Fake allocations are per Xray process: a reload invalidates old fake addresses.

---

## Split tunneling and the kill-switch

| Split mode | Happ hijack | FakeDNS | Resolution of split apps |
| :--- | :---: | :---: | :--- |
| `off` | on | per profile | — |
| `exclude` | on | per profile | marked `1`, resolve directly |
| `include` | **off** | **off** | leave through the physical resolver |

In `include` mode only explicitly launched apps use the tunnel; the rest of the system keeps its resolver. Hijacking port 53 system-wide would break every non-included application, so the Happ hijack and `resolvectl` changes are disabled. The legacy hijack is independent and remains installed.

With the kill-switch armed, its nftables table must allow the configured resolvers and the DNS sink (`198.18.0.53`, `fd00::53`); `whoisthat doctor` checks this.

---

## Diagnostics

```bash
whoisthat doctor                 # DNS sink, fake pools, hijack mode, safety returns
nft list table ip whoisthat      # IPv4 hijack rules
nft list table ip6 whoisthat     # IPv6 hijack rules
resolvectl dns <tun-name>        # what systemd-resolved was pointed at
```

`doctor` reports the active mode as Happ sink, legacy resolver, disabled in `include`, or TUN inactive. If it cannot read firewall state without root, it prints the exact `sudo` command instead of failing.

See [Troubleshooting](/reference/troubleshooting) for leak symptoms and the HTTP/3 caveat.

## See also

- [Cloudflare WARP Overlay](/networking/warp)
- [Kernel Networking](/architecture/networking)
- [TUN Mode & Capabilities](/networking/tun-mode)
- [Split Tunneling](/usage/split-tunnel)
