---
title: "Cloudflare WARP Overlay"
description: "How the optional Cloudflare WARP overlay chains inside your VPN connection, how to manage it from CLI or TUI, and its limits."
audience: "user"
type: "explanation"
---

# Cloudflare WARP Overlay

The Cloudflare WARP overlay routes proxy-bound traffic through Cloudflare WARP
*after* it passes through your active VPN server (`VPN → WARP`). Externally you
appear with a Cloudflare IP (`https://www.cloudflare.com/cdn-cgi/trace` reports
`warp=on`). The core builds the chain inside Xray using a `wireguard` outbound
chained through `sockopt.dialerProxy`; it creates no second tunnel interface and
changes no kernel routes or firewall rules. With WARP disabled or not configured,
packet flow is unchanged.

::: note Verification scope
You can manage WARP from the CLI (`whoisthat warp`, `whoisthat settings ... warp`)
and the TUI (**Network → WARP → WARP**), or over IPC `set-warp`. Proxy-mode WARP
traffic through a UDP-capable `socks` carrier has been verified live up to
`cdn-cgi/trace` returning `warp=on`, and the TUI controls are covered by unit
tests. TUN/kill-switch netns scenarios and non-SOCKS VPN server carriers still
require hardening-stage verification — see
[Verification status](#verification-status) and test manually on your host.
:::

## The VPN → WARP chain

```text
app
  → whoisthattun (TUN mode) or local SOCKS5/HTTP inbound (proxy mode)
  → Xray routing
  → warp-out (protocol: wireguard, noKernelTun: true)
  → streamSettings.sockopt.dialerProxy: <carrierTag>
  → carrier VPN outbound (VLESS/VMess/Trojan/Shadowsocks/SOCKS)
  → VPN server → Cloudflare WARP endpoint (engage.cloudflareclient.com:2408) → internet
```

Xray's WireGuard client dials its peer endpoint through the outbound handler
named by `dialerProxy`, so the outer WireGuard UDP packets travel inside the VPN
tunnel. There are no packets from the kernel directly to the WARP endpoint.

`xrayjson.ApplyWarp` appends the `warp-out` outbound at the **end** of
`outbounds`, after `xrayjson.Prepare` / `injectRoutingConfig`, stats injection
and anti-DPI masks have run. As a result, provider fallback/balancer selection
never treats `warp-out` as a candidate, and anti-DPI `finalmask` fragment/noise
masks never apply to `warp-out`.

The Xray `wireguard` outbound settings contain `secretKey`, `address`, `peers`
(`publicKey`, optional `preSharedKey`, literal IP `endpoint`, `keepAlive`,
`allowedIPs`), `mtu` (`1280`), optional `reserved`, and `noKernelTun: true`.
In pinned Xray v26.11.9 wireguard settings have no `domainStrategy` field; target
domains inside `warp-out` are resolved by the WireGuard userspace (gVisor) stack
through `remoteDNS` (defaults to Cloudflare DNS).

## Requirements and carrier support

To use the overlay you need:

- A WARP WireGuard config in `wg-quick`/`wgcf` INI format with a dual-stack
  `Address` (both IPv4 and IPv6).
- A VPN profile with **exactly one proxy outbound**: a normal share-link profile
  (`tag: "proxy"`) or a managed JSON config with exactly one proxy outbound.
- A VPN server/provider that supports **UDP relay** (the outer WireGuard tunnel
  sends UDP datagrams through the carrier).
- Non-empty configured `dns-servers` if your WARP `Endpoint` uses a hostname
  rather than a literal IP (see [Endpoint resolution](#endpoint-resolution-and-bootstrap-dns)).

Stage 1 enforces allowlists on the carrier outbound (checked at `connect`,
preflight and TUN reload in `ApplyWarp`, **not** by `set-warp`):

| Property | Accepted | Rejected |
| :--- | :--- | :--- |
| `protocol` | `vless`, `vmess`, `trojan`, `shadowsocks`, `socks` | `http`, `wireguard`, `hysteria` (Hysteria2 uses protocol `"hysteria"`), unknown |
| Effective transport | `""`/`tcp`, `raw`, `ws`/`websocket`, `grpc`, `httpupgrade`, `xhttp`, `splithttp` | `http`/`h2` (removed in pinned Xray), `h3`, `quic` (removed in pinned Xray), `kcp`, `hysteria`, `masque`, unknown |

The effective transport is `streamSettings.method` when set, otherwise
`streamSettings.network`. For `xhttp`/`splithttp` two extra rules apply:

- `tlsSettings.alpn` (an Xray `StringList`: comma-separated string or string
  array) must not contain `h3`, including `"h3,h2"` or `["h3","h2"]`.
- Any `downloadSettings` is rejected — in `xhttpSettings`, `splithttpSettings`,
  or nested inside `extra` (whether `extra` is an object or a JSON string).
  Both `xhttpSettings` and `splithttpSettings` are checked even though
  `xhttpSettings` overrides `splithttpSettings`.

All non-service outbounds must have non-empty, unique `tag` values; an untagged
non-service outbound is rejected so it cannot silently bypass WARP as a default.

## Enabling WARP from CLI or TUI

Import the profile, turn the overlay on, reconnect, and check the result:

```bash
whoisthat warp import <file>               # or: cat <file> | whoisthat warp import -
whoisthat settings set warp on             # or toggle: whoisthat settings toggle warp
whoisthat connect <profile>                # saved changes apply on the next connect
whoisthat warp status                      # check enabled/active/pending/error
```

For stdin import use `-` (`whoisthat warp import -`). `warp import` checks the file
before connecting that it is non-empty and at most 16 KiB, imports it with your
previous enable intent unchanged (a first import stays **off**), and never prints
private keys. Enable the overlay with `whoisthat settings set warp on` (or `off`,
or `whoisthat settings toggle warp`); there are no `warp enable`/`warp disable`
subcommands.

In the TUI, open **Settings → Network → WARP → WARP** and press <kbd>Enter</kbd> or
<kbd>Space</kbd>. The toggle is not optimistic: it updates from the core's reply.
When the row shows `(saved, applies on next connect)` (`pending` is true), reconnect
with `whoisthat connect` for the change to take effect. There is **no TUI import
wizard** — profile import is done with `whoisthat warp import <file>`.

Check `whoisthat warp status` for `enabled`, `active`, `pending`, `configured`,
`endpoint`, `addresses`, `mtu` and `error` (or `--json` for a `WarpState` object).
`warp status` is read-only: it works against a running core and **never spawns**
one when the core is offline. `active: true` only means the WARP outbound is in the
connected Xray session — WireGuard handshakes are lazy, so it is not a handshake
guarantee.

To confirm externally visible WARP traffic manually, send a request **through the
tunnel** (TUN mode, or via Xray's local SOCKS5/HTTP proxy port in proxy mode) and
look for `warp=on` in the output:

```bash
# Proxy mode (default ports: SOCKS5 3090, HTTP 3091):
curl --proxy socks5h://127.0.0.1:3090 https://www.cloudflare.com/cdn-cgi/trace
# TUN mode routes traffic transparently:
curl https://www.cloudflare.com/cdn-cgi/trace
```

Exact command syntax, flags, exit codes and `unsupported` prechecks are owned by
[CLI Subcommands & Flags](/reference/cli#cloudflare-warp). Both CLI and TUI precheck
core support before sending `set-warp`: an older core without `application-state.warp`
produces an `unsupported` error in the CLI and `unsupported (core)` in the TUI row.

## WireGuard profile format and validation

`set-warp` parses and validates the WireGuard INI **before** saving it. Validation
(`ValidateWarpProfile` plus INI structure checks) runs on import, on `LoadWarp`,
and in `ApplyWarp`.

| Rule | Detail |
| :--- | :--- |
| Sections | Exactly one `[Interface]` and one `[Peer]`; multiple peers rejected. `#`/`;` comments and blank lines allowed. |
| Input size | At most **16 KiB**. |
| Allowed keys | `[Interface]`: `PrivateKey`, `Address`, `MTU`, `DNS`, `Reserved`. `[Peer]`: `PublicKey`, `PresharedKey`, `AllowedIPs`, `Endpoint`, `PersistentKeepalive`, `Reserved`. Unknown keys or sections fail with line/key name. |
| Repetition | Only `Address`, `AllowedIPs` and `DNS` may repeat or hold comma-separated lists. Repeating any scalar key is an error. |
| Keys | `PrivateKey`, `PublicKey` and optional `PresharedKey` must decode to exactly **32 bytes** (base64 standard/raw or hex). Error messages name the key and reason, never the key value. |
| `Address` | Valid IPs/CIDRs that must include **both IPv4 and IPv6**; single-family profiles are rejected. |
| `AllowedIPs` | Defaults to `0.0.0.0/0, ::/0` when absent or empty. If set, must cover both families semantically (`netip.ParsePrefix` prefix length `0`, so `::0/0` equals `::/0`); partial coverage is rejected. |
| `Endpoint` | `host:port` parsed with `net.SplitHostPort` (including `[2001:db8::1]:2408`), port `1..65535`, non-empty host with no whitespace or control characters (blocks terminal escape injection). |
| `MTU` | Optional; defaults to **1280**. Only `1280` is accepted in stage 1 — any other explicit value is rejected to avoid PMTU black holes. |
| `PersistentKeepalive` | Optional; integer `0..3600`, default **25**. |
| `Reserved` | Optional; exact `a,b,c` of three decimal bytes `0..255` (spaces around commas allowed). Accepted in `[Interface]` or `[Peer]`; if in both, values must match. |
| `DNS` | Accepted but **ignored** (may repeat). Xray's DNS configuration governs DNS; see [DNS behavior by mode](#dns-behavior-by-mode). |

## Endpoint resolution and bootstrap DNS

When WARP is enabled, the core resolves the peer endpoint **before** building the
Xray config and before starting Xray:

- A literal IP host is used directly.
- A domain host is resolved with a strict resolver (`ResolveDomainNoFallback`)
  that queries **only** your configured `DnsServers` (`dns-servers`), never the
  system resolver or `/etc/resolv.conf` fallback. An empty `DnsServers` list is an
  immediate error. Queries to configured servers run in parallel under one
  shared **5-second** budget using context-aware exchanges (`ExchangeContext`).
- IPv4 is preferred when any A record exists; otherwise an AAAA address is
  formatted with `net.JoinHostPort` as `[ip]:port`.
- `peers[0].endpoint` in the Xray config is always a literal `ip:port`. The
  original endpoint hostname and the VPN server hostname are merged
  non-overwriting into bootstrap `dns.hosts` across legacy/share-link (where
  `injectRoutingConfig` previously ignored bootstrap hosts), Happ and managed
  JSON paths.

Any resolution error fails `connect` closed (`connect-failed`) before Xray
starts. `ApplyWarp` itself performs no DNS queries. The resolved WARP endpoint IP
is **not** added to `profileIPs`, kill-switch allowlists, or `setupProxyIpRoutes`
exceptions. Full resolver details are in [DNS & FakeDNS](/networking/dns).

## Routing and unmatched traffic

The exact precedence contract is owned by
[Routing Precedence](/reference/routing-precedence). In summary:

- `outbounds` order is preserved and `warp-out` is appended at the end.
- Rules with `outboundTag` equal to the carrier tag are rewritten to `warp-out`
  (so `port 53 → proxy` and Happ `remote-dns → proxy` become `→ warp-out`).
  Rules to `direct`, `block`, `dns-out` and `api` are untouched.
- The original default outbound is `outbounds[0]`. If it is the carrier and
  `routing.rules` has **no** existing effective catch-all (Xray first-match wins),
  one terminal rule is appended:
  `{"type": "field", "network": "tcp,udp", "outboundTag": "warp-out"}`.
- An existing catch-all that was rewritten from carrier to `warp-out` is not
  duplicated. An existing catch-all to `direct` or `block` keeps its priority and
  unmatched traffic keeps going there. If the original default is not the
  carrier (for example `direct`), no catch-all is added. If `routing` is absent
  and the default is the carrier, `routing.rules` is created with the catch-all.

## Proxy mode and TUN mode

In **proxy mode**, applications send traffic to Xray's local SOCKS5/HTTP inbound
and the chain runs over `dialerProxy`. In **TUN mode**, packets flow from
`whoisthattun` into `tun-in` → Xray routing → `warp-out` → `dialerProxy` carrier.

`noKernelTun: true` is mandatory: without it Xray's
`proxy/wireguard/tun_linux.go` would create a kernel `wg*` interface and change
`sysctl` (`rp_filter`, etc.), routes and policy rules. With `noKernelTun: true`,
`warp-out` also sets no `sockopt.mark`. The kernel sees only the existing
`whoisthattun` and the existing VPN connection: `ip rule` tables 100/200,
`sysctl` values, routes, kill-switch rules and the TUN MTU (default `1400`) are
unchanged.

The WARP interface MTU is `1280` (smaller than TUN MTU `1400`) to leave headroom
for outer VPN framing and WireGuard encapsulation and avoid PMTU black holes
inside the double tunnel.

## DNS behavior by mode

The canonical resolver matrix is in [DNS & FakeDNS](/networking/dns). With WARP
enabled:

| Mode / path | Behavior with WARP |
| :--- | :--- |
| Happ DNS `remote-dns` | Routing rule `inboundTag: remote-dns → proxy` becomes `→ warp-out`, so remote DNS travels VPN → WARP. |
| Happ DNS `domestic-dns` | Stays `→ direct` by provider rules. |
| Proxy mode, DNS through Xray | Legacy `port 53 udp → proxy` rule becomes `→ warp-out`, so DNS handled by Xray goes through WARP. |
| Legacy TUN DNS (manual routing/share-link, or Happ without DNS) | **Application DNS does not go through Xray or WARP.** Kernel DNAT still sends port 53 to configured `dns-servers` via the physical gateway (stage-1 limitation). Internal Xray DNS queries matching the legacy port-53 rule go to `warp-out`. |
| Managed JSON DNS (port 53 via `dns-out` sink) | `dns-out`/`tun-in` port-53 rules are untouched. Xray's own DNS queries go through the router: without matching provider rules they follow the default handler — carrier default + catch-all → `warp-out`, `direct` default → `direct`. Provider rules keep priority. |

FakeDNS and sniffing work as before. Moving legacy kernel DNS hijack into Xray is
a separate future stage.

## IPv6 and MTU

Stage 1 requires a dual-stack WARP profile (IPv4 and IPv6 addresses, and
`AllowedIPs` covering both families). IPv6 traffic that routing sends to the
proxy goes through `warp-out`. Existing `direct` IPv6 rules stay `direct`, and no
extra IPv6 block rules are added.

## Kill-switch and split tunneling

- **Kill-switch** needs no new exceptions: outer WireGuard UDP to Cloudflare
  travels inside the VPN tunnel, so its allowlist (VPN server IPs, TUN,
  configured DNS and direct-rule destinations) is unchanged. If the WARP
  endpoint is unreachable, traffic fails inside the chain and never falls back
  to direct egress or plain VPN egress.
- **Split tunneling**: `exclude` apps go `direct` and bypass both VPN and WARP;
  `include` apps go through VPN → WARP; `off` sends all tunneled traffic through
  VPN → WARP. `include` remains incompatible with kill-switch (the combination
  is still refused or normalized off as before).
- **TUN activation failure**: an `enableTun` failure *before* the Xray core swap
  (TUN setup or pre-reload validation) leaves the base Xray running with WARP in
  proxy mode — `active` stays `true` and the client receives `enable-tun-failed`.

Kill-switch specifics are in [Kill-Switch](/usage/kill-switch).

## Active session vs saved settings

`set-warp` updates only the **saved** profile and intent in the encrypted
database. An active connection keeps the WARP snapshot captured at `connect`
(original `WarpRecord`, `resolvedProfile` with literal endpoint, and
`bootstrapHosts`).

Live reloads (`reloadCoreLocked`: routing reload, enabling/disabling TUN, split
changes) rebuild from that active snapshot and its bootstrap hosts. New `set-warp`
values apply on your **next `connect`** (this is what `pending` signals).

Three `application-state.warp` fields describe this (full schema in
[IPC & Wire Protocol](/reference/protocol)):

- `enabled` — saved intent in `warp.json`.
- `active` — WARP is applied in the currently running Xray session (lock-free
  runtime snapshot **and** `connection-status.connection == "connected"`).
  It is published after Xray `Start` succeeds before status becomes `connected`,
  and cleared on `disconnect`/stop, unexpected Xray exit, failed `connect` after
  the old core stopped, and failed reload `Start` after the core stopped. It is
  read without the connection mutex, so `get-application-state` does not block
  behind an in-flight `connect`.
- `pending` — `false` whenever `connection != "connected"`; when connected:
  `saved.Enabled != activeBool || (saved.Enabled && activeBool && savedRecord != activeRecord)`
  where `activeBool` is the active WARP snapshot flag and the comparison uses the
  **original `WarpRecord`** (`Enabled` and `Profile`), not the resolved endpoint.
  Examples: connected without WARP + saved `enabled: true` → `pending: true`;
  replacing the profile or toggling while connected with WARP → `pending: true`;
  domain endpoint resolved to a literal IP in the session → `pending: false`.

## Lazy WireGuard handshake and health

WireGuard handshakes are **lazy**: Xray initiates one on the first traffic, not
when the outbound is constructed. Consequently `enabled: true`, `active: true`
and `connection: "connected"` do **not** prove that the WARP handshake completed
or that traffic reaches Cloudflare.

Stage 1 has no WARP handshake health check. If the WARP endpoint is unreachable,
`connect` can still succeed and report `connected` and `active: true`, while
traffic through WARP fails — without leaking direct or falling back to VPN
without WARP. Latency tests (`test-profile`, `test-group`, the internal tester
and probes) do **not** use WARP; they measure the VPN profile directly.

## Traffic accounting

In a WARP chain (`warp-out` with `protocol: "wireguard"` and `dialerProxy`), traffic
accounting classifies `warp-out` as `proxy` and a carrier used purely as
`dialerProxy` transport (not targeted by any rule/balancer, with default covered
by a catch-all) as `other` rather than `proxy`, so encapsulated bytes are not
counted twice. Provider JSON with `dialerProxy` and no WARP is classified as
before. See [Real-Time Traffic Monitoring](/usage/traffic).

## Failure modes and recovery

WARP is fail-closed: there is never a silent fallback to VPN-without-WARP or to
`direct` when WARP is enabled or its stored file is unreadable.

| Failure | Core result |
| :--- | :--- |
| Invalid `wireguard_config` passed to `set-warp` | Saved state unchanged; **only** a request-scoped `warn` `set-warp-failed` (no `warp.error`, no broadcast). |
| Invalid `set-warp` combination, or `enabled: true` with no saved profile | Saved state unchanged; **only** a request-scoped `warn` `set-warp-failed` (no broadcast). |
| Read/write failure of saved state (including `clear` deletion error) | Core broadcasts `application-state` (with `warp.error` for saved-file read errors) first, then sends the request-scoped `set-warp-failed` so it remains the terminal frame for that request id. |
| Carrier, routing or `ApplyWarp` incompatibility on `connect` | `connect-failed` (`content` holds the reason; `operation-result` with key `connect-failed` when `want_result` is used). Old Xray was already stopped at the start of `connect`, new Xray never starts, session stays `disconnected`, `apiPort` (and old meter/`statsApiPort`) released, `active` not published. |
| Preflight failure (`injectRoutingConfig`, `buildPreflightConfig` or `xray run -test` error) with WARP active | Fatal — never "warn and skip validation". Same cleanup as above for `connect`. |
| `reloadCoreLocked` preflight/`ApplyWarp` error **before** `p.core.Stop()` | Old Xray keeps running with its old config, `active`/`activeWarp` intact; only the newly allocated `apiPort` is released. TUN activation errors surface as existing `enable-tun-failed`. |
| Reload failure **after** `p.core.Stop()` (e.g. new `Start` fails) | Session becomes `disconnected`, `active: false`, `apiPort`/`statsApiPort` released and reset. |

### Corrupted `warp.json`

`warp.json` is accepted **only** as an encrypted AES-256-GCM `ciphertext` wrapper —
there is no plaintext fallback:

1. **Malformed wrapper** (not a JSON object with a non-empty string
   `ciphertext`, truncated, plaintext JSON, or wrong field type): `warp.error` is
   set, `db_status` stays `ok` (no `markDegraded`).
2. **Valid wrapper, failing base64/decrypt**: `markDegraded` marks the DB
   read-only, so `application-state` carries **both** `db_status: "read-only"`
   and `warp.error` in the same frame (`Warp` is computed before `DBStatus`).
3. **Decrypts, but invalid `WarpRecord`** (or fails `ValidateWarpProfile`):
   `warp.error` without degrading the DB.

Whenever `LoadWarp` fails, `application-state.warp` reports placeholders
`enabled: false` and `configured: false` together with non-empty `error` (which
takes priority over displaying `off` or `not configured`), `active` from the live
runtime snapshot if any, and `pending: false`. `connect` fails on a `LoadWarp`
error **even if** the stored intent was `enabled: false` — a corrupted file is
never treated as "off". Meanwhile a missing `warp.json` (`found=false, err=nil`)
is normal "not configured" and never blocks `connect` when disabled.

A read-only/degraded DB refuses normal WARP writes (`SaveWarp`/`UpdateWarp`), but
allows deleting only `warp.json`.

### Recovery sequence

1. Run `whoisthat warp clear` (or send IPC `set-warp` with `{"clear": true}` from a
   custom IPC client). Clear is handled **before** `LoadWarp`, is idempotent, works
   on corrupted or undecryptable `warp.json` (even in a degraded DB), and deletes
   only `warp.json`. Over raw IPC it cannot be combined with any `enabled` field
   (even `false`) or non-empty `wireguard_config`.
2. If `db_status` was `read-only`, `clear` alone does **not** clear the degraded
   flag — restart the core (`whoisthat core restart`, or re-initialization with a
   clean state) **or** restore a database snapshot (`restore-db` / **Repair
   WhoisThat**) first.
3. Import a valid WireGuard profile again with `whoisthat warp import <file>` (and
   `whoisthat settings set warp on` if you want it enabled).

See [Configuration Files Reference](/reference/configuration) for where the
record lives and [Maintenance](/guide/maintenance) for snapshot restore.

## IPC usage summary

Most users do not need raw IPC — use `whoisthat warp` and `whoisthat settings`
above, or the TUI **Network → WARP** toggle. The reference Rust client uses the
contract below directly: CLI `Session::set_warp` correlates the request-scoped
`warp-updated` reply by request `id` (and fails fast on `set-warp-failed`), while
the TUI consumes request-scoped `warp-updated` on its shared connection and also
applies the follow-up broadcast `application-state`.

Exact wire schemas, field tags, warning keys and compatibility rules are owned by
[IPC & Wire Protocol](/reference/protocol) (and routing order by
[Routing Precedence](/reference/routing-precedence)). Protocol version stays **`6`**; WARP
support is advertised by `"warp"` in `application-state.ipc_features` (and
presence of non-null `application-state.warp`).

Import a profile and enable it in one request (synthetic placeholders only):

```json
{
  "msg": "set-warp",
  "data": {
    "enabled": true,
    "wireguard_config": "[Interface]\nPrivateKey = <32-byte-base64-private-key>\nAddress = 172.16.0.2/32, 2606:4700:110:8::2/128\nMTU = 1280\n\n[Peer]\nPublicKey = <32-byte-base64-public-key>\nEndpoint = engage.cloudflareclient.com:2408\nAllowedIPs = 0.0.0.0/0, ::/0\nPersistentKeepalive = 25\n"
  }
}
```

Toggle off (omit `enabled` to leave intent unchanged; omit `wireguard_config` to
leave the profile unchanged), or clear and delete the profile:

```json
{"msg": "set-warp", "data": {"enabled": false}}
{"msg": "set-warp", "data": {"clear": true}}
```

On success the core replies **only to the requester** with request-scoped
`warp-updated` and then broadcasts the existing `application-state` (carrying the
updated `warp` and `tun-status`) so other connected clients update without any
new broadcast notification type:

```json
{
  "msg": "warp-updated",
  "data": {
    "state": {
      "enabled": true,
      "active": false,
      "configured": true,
      "endpoint": "engage.cloudflareclient.com:2408",
      "addresses": ["172.16.0.2/32", "2606:4700:110:8::2/128"],
      "mtu": 1280
    }
  }
}
```

`pending` and `active` are omitted when `false` (`omitempty`), as are empty
strings/slices and zero `mtu`. No private key, preshared key or `Reserved` bytes
ever appear in IPC state.

Compatibility: a client talking to an older core sees no `warp` field and no
`"warp"` feature and must treat WARP as unsupported (never send `set-warp`). An
older client talking to a newer core ignores the optional `warp` field and never
receives `warp-updated` unless it sends `set-warp` itself.

## Not supported in this stage

- Multi-proxy-outbound JSON configs, even when a default catch-all exists.
- `balancerTag` in rules; any `balancers[].selector` (prefix match in Xray, so
  `""`, `","`, `"warp"` or any prefix matching the carrier or `warp-out` fails —
  note empty entries match everything) or `fallbackTag` pointing at the carrier
  or `warp-out`. `dialerProxy` cannot reference a balancer at all because Xray's
  outbound manager resolves handlers by tag, not router balancers.
- Non-empty `routing.script` (even with `domainStrategy: null` and empty rules).
- Foreign chaining: any other outbound with `sockopt.dialerProxy == carrierTag`
  or `proxySettings.tag == carrierTag` (`proxySettings` is also removed in pinned
  Xray v26.11.9 and fails Xray itself).
- Pre-existing outbound tag `warp-out`, or pre-existing rules/balancers already
  referencing tag `warp-out` (`ApplyWarp` is not idempotent: a second call on the
  same config fails rather than renaming with suffixes).
- WARP over **MASQUE** — pinned Xray v26.11.9 includes `masque` outbound/inbound,
  but WARP-over-MASQUE is not supported here. WARP+ licenses and the official
  `warp-cli` client are also out of scope (it conflicts with WhoisThat TUN and
  kill-switch).
- Built-in Cloudflare API registration and a TUI import wizard: importing an
  existing WireGuard file via `whoisthat warp import <file>` (or IPC `set-warp`)
  is the only source.
- Single-stack (IPv4-only or IPv6-only) WARP profiles and non-`1280` WARP MTU.
- Hysteria2 or other non-allowlisted carrier protocols, and UDP-based carrier
  transports (`quic`, `kcp`, `hysteria`, etc.), `http`/`h2`, or xHTTP/SplitHTTP
  with H3 ALPN or `downloadSettings`.
- Per-rule WARP routing (WARP applies to all traffic routed to the carrier).
- Applying `set-warp` to a live session without reconnecting, and WARP handshake
  health monitoring. Switching legacy TUN DNS hijack through Xray/WARP is also
  deferred.

## Verification status

Verified by automated checks (core and client unit/contract tests):

- Unit tests for INI parsing/validation, key/endpoint/MTU/dual-stack rules, strict
  `ciphertext` storage, degraded DB vs `clear` behavior, snapshots/hardlinks,
  routing rewrite/catch-all rules, `Pending`/`Active` lifecycle, fail-closed
  preflight and traffic classification, plus IPC contract snapshot round-trips.
- Rust client unit tests for WARP protocol types and dispatch, non-optimistic TUI
  toggles and `unsupported (core)` display on cores without `warp` (including a
  core that has `network_settings` but not `warp`), and CLI `warp`/`settings warp`
  prechecks (no `set-warp` sent to old cores, `warp status` never spawning a core,
  `warp import -` stdin and size checks, `settings get warp` error handling).
- `TestWarpConfigWithXray` runs the generated WARP chain through `xray run -test`
  on the exact pinned Xray `v26.11.9` (`make test-xray` requires the exact pin with
  `WHOISTHAT_XRAY_REQUIRE_PIN=1`). On that pin, `tcp`, `raw`, `ws`, `websocket`,
  `grpc`, `httpupgrade`, `xhttp`, `splithttp`, `kcp` and `hysteria` transports pass
  `xray run -test`, while `http`, `h2`, `h3` and `quic` fail (the WARP allowlist
  rejects `kcp`/`hysteria` on policy grounds even though Xray still parses them).
  JSON tests also assert `noKernelTun: true` and the absence of `domainStrategy`.

- Live WARP chain checks on pinned Xray `v26.11.9` (proxy mode, synthetic
  `wgcf` 2.3.1 profile — real tool format confirmed: single-line comma-separated
  `Address`, `MTU = 1280`, no `Reserved`, domain `Endpoint`): through `ApplyWarp`
  with a UDP-capable `socks` carrier (`dialerProxy` → SOCKS5 `UDP ASSOCIATE`
  relay → Cloudflare) the WireGuard handshake completed and
  `curl https://www.cloudflare.com/cdn-cgi/trace` returned `warp=on` with a
  Cloudflare egress IP distinct from the direct WAN IP.
- Full-stack container E2E in an unprivileged rootless podman container (proxy
  mode, real `whoisthat-core` + Rust `whoisthat` CLI, local SOCKS5 UDP relay as
  carrier): `warp import`, `settings get/set/toggle/list warp`, `connect --wait`,
  `warp status` (`active`/`pending`), live `warp=on` through the daemon's SOCKS
  port, saved-off-while-connected `pending=true` with the old session still on
  WARP until next connect, fail-closed `connect` on corrupted `warp.json`,
  recovery via `warp clear`, and `warp status` not spawning an offline core
  (repeated in three consecutive runs). IPC `set-warp` smoke is also covered in
  `make test-e2e` and `make test-core-e2e`.
- Kernel netns check in an isolated container network namespace with the live
  pinned Xray binary and a generated `ApplyWarp` config: Xray ran with **no**
  `wg*` interface and unchanged IPv4/IPv6 route tables and `rp_filter`
  (confirming `noKernelTun: true` does not create a second TUN or touch sysctl).

**Not yet verified** (planned for the hardening stage):

- Live VPN-server carriers other than the local SOCKS5 UDP-relay carrier
  (VLESS/VMess/Trojan/Shadowsocks against real servers — currently validated via
  `xray run -test` on the pinned binary only), UDP datagrams under load,
  double-tunnel throughput, and MTU/PMTU behavior with large transfers.
- Privileged `whoisthattun` TUN-mode and armed kill-switch scenarios with WARP
  (routes/tables 100/200, split include/exclude, FakeDNS, unreachable-endpoint
  no-direct-leak checks) in a privileged netns/VM, plus a live interactive TUI
  session. The TUI unit/event tests and IPC tests pass, and lazy-handshake
  no-direct-fallback is designed in, but privileged kernel confirmation is pending.

## Source map

| Area | Files |
| :--- | :--- |
| Wire structs | `core/core/structs/warp.go` |
| Profile parser/validator | `core/core/lib/warp/` |
| Encrypted storage | `core/core/db/warp.go` |
| `set-warp` handler and state builder | `core/core/commands/warp.go`, `core/core/commands/application-state.go` |
| Chain builder and strict resolver | `core/core/lib/xrayjson/warp.go`, `core/core/utils/resolve.go` |
| Session snapshot and preflight | `core/core/lib/proxy/mainproxy/` |
| Rust IPC types and commands | `src/core_client/protocol.rs`, `src/core_client/commands.rs`, `src/core_client/dispatch.rs` |
| CLI commands and session correlation | `src/cli/commands/warp.rs`, `src/cli/commands/settings.rs`, `src/cli/client.rs`, `src/cli/args.rs` |
| TUI state, row value, and toggle | `src/core_events.rs`, `src/ui/app/state/`, `src/ui/settings.rs`, `src/input/settings.rs`, `src/settings/registry.rs` |

## See also

- [CLI Subcommands & Flags](/reference/cli)
- [DNS & FakeDNS](/networking/dns)
- [Configuration Files Reference](/reference/configuration)
- [Maintenance, Upgrading & Recovery](/guide/maintenance)
