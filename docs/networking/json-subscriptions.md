---
title: "JSON Subscriptions"
description: "How Xray JSON subscriptions are imported and kept provider-owned."
audience: "user"
type: "explanation"
---

# JSON Subscriptions

Some providers ship a second subscription format where every server is a complete Xray client configuration instead of a share link. Happ calls these **JSON subscriptions** (`content-type: application/json`). WhoisThat imports them and keeps the provider's per-server routing intact.

## How the format looks

The body is a JSON array; each element is a full Xray config with its own `outbounds`, `routing`, `dns` and a display name in `remarks`:

```json
[
  {
    "remarks": "Germany Auto",
    "dns": { "servers": ["https://8.8.8.8/dns-query"] },
    "routing": {
      "rules": [
        { "type": "field", "domain": ["geosite:category-ru"], "outboundTag": "direct" },
        { "type": "field", "domain": ["geosite:youtube"], "balancerTag": "Germany_Balancer" }
      ],
      "balancers": [
        { "tag": "Germany_Balancer", "selector": ["proxy-1", "proxy-2"], "strategy": { "type": "leastPing" } }
      ]
    },
    "inbounds": [
      { "tag": "socks", "protocol": "socks", "port": 10808 },
      { "tag": "http", "protocol": "http", "port": 10809 }
    ],
    "outbounds": [
      { "tag": "proxy-1", "protocol": "vless", "settings": { "vnext": [{ "address": "de1.example.com", "port": 443 }] } },
      { "tag": "proxy-2", "protocol": "trojan", "settings": { "servers": [{ "address": "de2.example.com", "port": 443 }] } },
      { "tag": "direct", "protocol": "freedom" },
      { "tag": "block", "protocol": "blackhole" }
    ]
  }
]
```

A single configuration object is accepted too, but per-server routing is the interesting case.

## Delivery

On every refresh (`u`) WhoisThat probes `<subscription-url>/json` first:

- if it returns a usable array of Xray configs, that body is imported and the group is marked `subscription_format: json`;
- if the JSON endpoint fails, returns no usable profiles, or hits an import limit, the normal share-link list is fetched, so providers without a usable JSON endpoint keep working;
- a URL that already ends in `/json` is fetched directly;
- a `304 Not Modified` on the `/json` endpoint ends the refresh as unchanged; it does not fall back to the main URL.

The main URL and the `/json` endpoint follow the same HTTPS-only transport
policy; see [Profiles & Subscription Groups](/usage/profiles#subscription-transport).

The core stores `ETag` and `Last-Modified` with the URL that produced them and sends them only to that endpoint. A 304 refreshes `subscription-userinfo`, `profile-title` and `profile-update-interval` (when present) plus the last-checked timestamp, but not the profile list. Changing the subscription URL clears the stored validators.

The provider's `routing` response header is still imported. JSON configs often reference custom `geosite:` / `geoip:` codes (for example `geosite:win-spy`), and that header carries the matching `Geoipurl` / `Geositeurl` assets. The `routing` header is not re-read on a 304.

## Large imports and progress

A JSON subscription is decoded one configuration at a time into a staged group. The exact body, profile and per-config limits live in [Profiles & Subscription Groups](/usage/profiles#large-subscriptions-and-imports); this page only describes how the JSON path behaves.

- A config larger than the per-config limit is skipped with a warning. A config that cannot be parsed is skipped and logged at `debug`; the `skipped` progress counter is the user-visible signal.
- Exceeding the body or profile limit on the final URL aborts the import. The previous group stays readable until the staged directory is exchanged.
- If the `/json` endpoint hits a limit, the core retries the main URL before giving up. A 304 is terminal and is not retried.
- `whoisthat sub refresh` prints progress phases and byte/profile counters to stderr; `--quiet` suppresses them, while `--json` keeps stdout clean because progress stays on stderr. The TUI shows the same progress in the status line.
- `whoisthat sub cancel <group>` sends a cancellation request and exits; the active refresh ends with `cancelled: true` and the previous profile list. In the TUI, <kbd>Ctrl+X</kbd> does the same.
- Background refreshes do not emit progress unless a client opts in.

The wire fields and phases are in [IPC & Wire Protocol](/reference/protocol); the staging and exchange internals are in [Data & Encryption](/architecture/data-and-encryption#bulk-group-updates).

## Failure modes

| Symptom | Result |
| :--- | :--- |
| `/json` returns an error object or no usable profiles | Fall back to the main subscription URL. |
| `/json` exceeds an import limit | Fall back to the main subscription URL; only the final URL's failure aborts the import. |
| One config is too large or cannot be parsed | Skip that config, increment `skipped`, keep the rest. |
| The final URL exceeds a limit or fails | Abort the import; the previous group stays readable. |
| The refresh is cancelled | Abort staging; the previous profile list stays live. |
| The endpoint returns 304 | Finish as unchanged; do not touch the profile list or fall back. |

## Immutability and update semantics

The embedded provider configuration — outbounds, routing rules, balancers, DNS — is **read-only**. WhoisThat never edits it in the UI or CLI.

On subscription refresh the configuration is replaced wholesale. Profiles are matched by their `remarks` value, so ids and latency results survive reordering and display-name renames. Removed entries delete their stored config; a provider-side change is visible after the next `u`. Profile order follows the provider's array order unless the user reordered profiles manually; see [Profiles & Subscription Groups](/usage/profiles#profile-order).

## Rule priority

Manual rules from the Routing tab still apply and are checked first:

```text
stats/api rule
TUN DNS capture rule
manual rules (Routing tab)
provider JSON rules
```

So a user override always wins, while anything not overridden falls through to the provider's policy. Provider `domainStrategy` and balancers are preserved. Manual rules that target `proxy` are mapped to the provider's `proxy` outbound, its single proxy outbound, or the target of the provider's first catch-all rule (usually the main balancer). A generated `whoisthat-user-proxy` balancer is used only as a fallback when the provider has no usable catch-all; it excludes chained outbounds that use `dialerProxy`.

The canonical order across share-link, Happ and JSON groups is in [Routing Precedence](/reference/routing-precedence#json-subscription-groups).

Happ profiles delivered by the same subscription are used for their geo assets only; their rules are not stacked on top of the JSON routing. Importing, activating or deleting Happ profiles and changing the routing mode is disabled for JSON groups.

## Cloudflare WARP overlay limits for JSON providers

Stage-1 Cloudflare WARP support requires **exactly one proxy outbound**
(`len(proxyTags) == 1`) on a managed JSON profile — just like share-link
profiles use their single `proxy` outbound. Because `set-warp` validates only
the WARP WireGuard profile and has no Xray config in hand, these provider
restrictions are checked in `xrayjson.ApplyWarp` during `connect` and
preflight/TUN reload, **not** during WARP import or subscription refresh:

- **Multiple proxy outbounds** are rejected even if the config has a default
  catch-all or a generated `whoisthat-user-proxy` fallback. Pick or edit to a
  single-proxy JSON config or disable WARP before connecting.
- **Balancers that can select the carrier or `warp-out`** are rejected:
  `balancerTag` on any rule; any `balancers[].selector` whose prefix list (Xray
  `StringList`: comma-separated string or string array, matched by prefix) can
  match the carrier or `warp-out` — including `""` or `","` (empty entries match
  every tag by prefix) or prefixes like `"warp"`; and any
  `balancers[].fallbackTag` equal to the carrier tag or `warp-out`.
- **Scripted routing**: any non-empty `routing.script` is rejected, even when
  `domainStrategy` is `null` and `rules` is empty (a script could return the
  carrier tag directly).
- **Foreign chaining to the carrier**: any other outbound with
  `streamSettings.sockopt.dialerProxy` equal to the carrier tag or
  `proxySettings.tag` equal to the carrier tag is rejected (`proxySettings` is
  also removed in pinned Xray `v26.11.9`, so Xray itself would reject it; this
  check gives a clear stage-1 error first). Otherwise such an outbound (for
  example `dns-out` after `fixDanglingDialerProxy`) would dial the carrier
  directly and bypass WARP. Untagged non-service outbounds are also rejected.
- **Reserved tag/port conflicts**: an existing outbound already tagged `warp-out`,
  or rules/balancers already referencing `warp-out`, are rejected. After
  `ApplyWarp`, `ApplyWarpProbe` reserves `warp-probe-in` and a loopback probe
  port; an existing inbound/outbound/rule using `warp-probe-in`, a duplicate
  probe injection, or an inbound already bound to the probe port is rejected.

`ApplyWarp` runs **after** `xrayjson.Prepare` provider adaptation (and after
anti-DPI and stats), and `ApplyWarpProbe` runs after `ApplyWarp`, so `warp-out`
is never added to provider balancers, `collectProxyTags` or
`whoisthat-user-proxy` fallback candidates, and probe traffic is always routed
to `warp-out` by the prepended first rule. On failure
`connect` fails closed with `warn` key `connect-failed` (cause in `content`), or
a pre-swap TUN reload failure surfaces `enable-tun-failed` while the previous
Xray session keeps running; there is never a fallback to plain VPN routing.

Full carrier/transport allowlists and recovery steps are in
[Cloudflare WARP Overlay](/networking/warp).

## How it works

The provider payload is stored as a managed profile; the daemon adapts ports, marks, stats and DNS without changing provider routing. See [Routing Engine](/architecture/routing-engine).

## See also

- [Profiles & Subscription Groups](/usage/profiles)
- [IPC & Wire Protocol](/reference/protocol)
- [Data & Encryption](/architecture/data-and-encryption)
- [Routing Engine](/architecture/routing-engine)
- [Routing Precedence](/reference/routing-precedence)
