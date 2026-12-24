---
title: "Routing Precedence"
description: "The canonical first-match order for manual, Happ, and JSON routing."
audience: "developer"
type: "reference"
---

# Routing Precedence

Xray evaluates routing rules **top to bottom; the first match wins**. WhoisThat builds that list from structural rules, manual rules, a Happ profile, or a provider JSON baseline depending on the group and its mode. This page is the canonical order; editing UI and presets are covered in [Routing Rules & Presets](/networking/routing-rules).

---

## Structural rules

These are emitted by the core, not by the provider, and always come first:

| Order | Rule | When |
| :---: | :--- | :--- |
| 1 | Stats API traffic (`inboundTag: api → api`) | Stats enabled |
| 2 | TUN DNS capture (`tun-in`, port 53, tcp+udp → `dns-out`) | TUN + Happ DNS |
| 3 | Tagged resolvers (`domestic-dns → direct`, `remote-dns → proxy` — `remote-dns` becomes `warp-out` with WARP) | TUN + Happ DNS |
| 4 | Legacy DNS (`port 53, udp → proxy` — becomes `port 53, udp → warp-out` with WARP) | No Happ DNS section |

The legacy Xray rule keeps DNS queries that reach Xray away from user domain
rules. Separately, the kernel DNAT path sends system port-53 traffic to the
configured `dns-servers` through the physical gateway; both exist in legacy
mode. With Happ DNS, rules 2–3 replace the Xray legacy rule. With WARP enabled
the two proxy-bound rules above are rewritten to `warp-out`; rules 1 and 2
(`api` and `dns-out`) are not rewritten.

---

## Effective routing source

For a group, `ResolveRouting` picks one source:

| Group mode | Manual source | Active Happ profile usable? | Effective source |
| :--- | :--- | :---: | :--- |
| `manual` | global or custom | — | **manual** |
| `auto` *(default)* | global or custom | yes | **Happ** |
| `auto` | global or custom | no | **manual** (global or custom) |
| `subscription` | any | yes | **Happ** |
| `subscription` | any | no | **LAN-only fail-safe** |

A Happ profile is usable when it is active, its compiled rule list is non-empty, and every referenced geo file exists on disk. The profile's `state` string is not the gate — a profile whose files were deleted after a successful download falls back.

- **Global rules** (group `0`) are always manual and cannot be switched to inherit/custom.
- **`manual_routing_mode`** is `inherit` (default, also stored as empty) or `custom`. `custom` uses the group's own rule file instead of Global.
- Editing a rule on an inheriting group switches it to `custom`, seeded from the stored override or from Global.
- `subscription` never falls back to manual rules; without a usable profile it installs `LAN → direct` and nothing else.

---

## Manual and Happ rule order

For a normal (share-link) profile, the structural rules are followed by the rules of the **effective source** — manual or Happ, never both:

- **Manual source**: the global or custom rules in stored order.
- **Happ source**: the compiled profile rules:
   1. LAN / loopback (`10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`, `::1/128`, `fc00::/7`, `fe80::/10 → direct`);
   2. `BlockSites → block`;
   3. `BlockIp → block`;
   4. `DirectSites → direct`;
   5. `DirectIp → direct`;
   6. `ProxySites → proxy`;
   7. `ProxyIp → proxy`;
   8. catch-all `network: tcp,udp → direct` when `GlobalProxy=false`.

With `GlobalProxy=true` there is no terminal catch-all: unmatched traffic falls through to the default outbound (the active proxy).

Manual rules use the six match types described in [Routing](/usage/routing#supported-rule-match-types): domain, IP, protocol, port, geoip and geosite. GeoIP/GeoSite values are stored in the `ip`/`domain` fields.

---

## JSON subscription groups

JSON subscriptions keep the provider's own routing as a baseline, so they bypass the Happ/manual selection above:

1. structural rules (API, TUN DNS capture);
2. **manual rules** from the Routing tab;
3. **provider JSON rules** and balancers.

Consequences:

- manual overrides always win over the provider policy;
- `auto`/`manual`/`subscription` and Happ profile activation are disabled for these groups;
- bundled Happ profiles are used for their geo assets only;
- manual `proxy` rules are mapped to the provider's proxy outbound, its single proxy outbound, or the target of the provider's first catch-all rule (usually the main balancer);
- `whoisthat-user-proxy` is generated only as a fallback when no usable provider catch-all exists, excluding chained outbounds that use `dialerProxy`.

See [JSON Subscriptions](/networking/json-subscriptions) for the format and runtime adaptations.

---

## Cloudflare WARP overlay rewrite

When WARP is enabled and valid for the active profile, `xrayjson.ApplyWarp`
rewrites proxy targets to a WireGuard outbound tagged `warp-out` and appends
`warp-out` **at the end of `outbounds`** (order is never rearranged):

- **Carrier tag**: share-link profiles use `proxy`; managed JSON must have
  exactly one proxy outbound (`len(ProxyTags) == 1`), and its tag is the carrier.
  `ApplyWarp` runs after provider preparation/manual rule mapping and anti-DPI,
  so rules already pointing at the carrier are unambiguous.
- **Rules rewritten**: every rule with `outboundTag` equal to the carrier tag is
  rewritten to `warp-out` (this includes proxy-targeted manual rules, Happ
  `ProxySites`/`ProxyIp` rules, and proxy-targeted structural rules 3 and 4
  above). Rules targeting `direct`, `block`, `dns-out` or `api` are untouched.
- **Default outbound**: Xray's default for traffic matching no rule is
  `outbounds[0]` — the first outbound in the array, not "whichever proxy". The
  original `outbounds[0]` is evaluated **before** rewriting.
- **Terminal catch-all**: added at the end of `routing.rules` **only if** the
  original default outbound (`outbounds[0]`) is the carrier **and** the existing
  `routing.rules` contains **no** effective catch-all (Xray matches the first
  matching rule, not the last). The appended rule is a full field rule because
  Xray rejects a rule with no effective fields:
  ```json
  {"type": "field", "network": "tcp,udp", "outboundTag": "warp-out"}
  ```
  If `routing` is absent and the default is the carrier, `routing.rules` is
  created with this catch-all.
- **Existing catch-all priority**:
  - A catch-all that pointed at the carrier and was just rewritten to `warp-out`
    already covers unmatched traffic — no second `warp-out` catch-all is added.
  - A catch-all to `direct` or `block` (for example Happ `GlobalProxy=false` or a
    provider JSON `→ direct` catch-all) **keeps its priority**: it matches before
    any appended rule, unmatched traffic goes to `direct`/`block`, and no
    `warp-out` catch-all is appended. (`domainStrategy` is left unchanged.)
  - If the original default is not the carrier (for example `outbounds[0]` is
    `direct`), **no** `warp-out` catch-all is added; only explicit proxy rules
    go to `warp-out` and unmatched traffic keeps its original default.
- **Carrier stays as transport only**: the carrier outbound object remains in
  `outbounds` unchanged as the handler referenced by
  `warp-out.streamSettings.sockopt.dialerProxy`, and `warp-out` is never
  targeted by `dialerProxy` itself (no loop).
- **Handshake probe rule comes first**: `xrayjson.ApplyWarpProbe` runs after
  `ApplyWarp` and prepends
  `{"type":"field","inboundTag":["warp-probe-in"],"outboundTag":"warp-out"}`
  at index 0 of `routing.rules`, with a loopback SOCKS inbound
  `warp-probe-in` (`127.0.0.1`, probe port from the core port pool). Because
  Xray matches the first rule, probe traffic always bypasses user/provider/
  catch-all rules and enters `warp-out`; existing rule order is otherwise
  unchanged (the probe rule is inserted, not replacing anything).

Multi-proxy-outbound configs, `balancerTag` rules, balancer selectors or
`fallbackTag` that can select the carrier or `warp-out`, and non-empty
`routing.script` are rejected before this rewrite rather than partially
rewritten. See [Cloudflare WARP Overlay](/networking/warp) for the full limits.

---

## Domain strategy and fallback

The final `domainStrategy` is `IPIfNonMatch` unless the profile or manual config sets another value. FakeDNS forces `IPIfNonMatch` even if the profile asked for `AsIs`, otherwise IP rules would see fake addresses.

Changing rules, activating a Happ profile, or switching modes triggers a routing reload. The order above is rebuilt from scratch on every reload; the TUN device and system routes stay up. When WARP is enabled, live reloads rebuild and re-apply `ApplyWarp` + `ApplyWarpProbe` from the active session's WARP snapshot (not from unapplied `set-warp` edits saved after `connect`), then probe the pinned handshake endpoint first and fall back to the stored ingress candidates without fresh DNS if it fails. All-fail disconnects the session; a pre-Stop failure keeps the old session running.

## See also

- [Cloudflare WARP Overlay](/networking/warp)
- [Routing Engine](/architecture/routing-engine)
- [DNS & FakeDNS](/networking/dns)
