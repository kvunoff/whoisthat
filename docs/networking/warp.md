---
title: "Cloudflare WARP Overlay"
description: "How the optional Cloudflare WARP overlay chains inside your VPN connection, how to manage it from CLI or TUI, and its limits."
audience: "user"
type: "explanation"
status: "experimental"
since: "0.21.0"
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
WARP is experimental as of client `0.21.0`. You can manage it from the CLI
(`whoisthat warp`, `whoisthat settings ... warp`) and the TUI
(**Network → WARP** group: toggle, Profile, Import profile, Clear profile), or
over IPC `set-warp`. Unit/contract tests cover
the chain and loopback-probe rewrites, handshake-probe readiness/deadline,
candidate rotation, port cleanup, lifecycle and production connect/reload IP
wiring, and a privileged netns test covers low-level TUN/kill-switch IP
isolation. Live verification on pinned Xray `v26.11.9` (manual, not CI)
confirmed the HTTPS probe, rotation from a blackholed first candidate, a
successful reload probe and fail-closed behaviour when every candidate fails;
earlier live proxy/TUN runs were also manual. Other live VPN server carriers,
call/UDP quality, throughput and a live interactive TUI session still require
manual verification — see [Verification status](#verification-status).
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

`xrayjson.ApplyWarpProbe` then adds a dedicated loopback SOCKS inbound
`warp-probe-in` (`listen: "127.0.0.1"`, `udp: false`, port allocated from the
core port pool) and **prepends** one routing rule
`inboundTag: ["warp-probe-in"] → outboundTag: "warp-out"`. This guarantees probe
traffic always enters `warp-out` regardless of user, provider or catch-all
rules. The probe inbound exists only while WARP is active, is not listed in
`profileIPs` or the kill-switch allowlist, and creates no kernel routes. Its
port is released on `disconnect`, failed `connect`/reload and unexpected Xray
exit.

The Xray `wireguard` outbound settings contain `secretKey`, `address`, `peers`
(`publicKey`, optional `preSharedKey`, literal IP `endpoint`, `keepAlive`,
`allowedIPs`), `mtu` (`1280`), optional `reserved`, and `noKernelTun: true`.
In pinned Xray v26.11.9 wireguard settings have no `domainStrategy` field; target
domains inside `warp-out` are resolved by the WireGuard userspace (gVisor) stack
through `remoteDNS` (defaults to Cloudflare DNS).

WARP is an optional privacy layer with real costs — read
[Trade-offs and downsides](#trade-offs-and-downsides) before using it for calls,
games or large transfers.

## Trade-offs and downsides

Turn WARP on only if you specifically need it. Its purpose is privacy chaining:
hiding destination sites from your VPN provider and hiding your VPN exit IP from
sites. It is **not** a free speed or stability upgrade.

### Latency, CPU and double encapsulation

- Traffic travels `client → VPN server → Cloudflare edge (chosen from the VPN exit) → site`.
  Adding a VPN→WARP hop typically adds extra RTT depending on geography and can
  lengthen paths to services close to you, though paths to services near the VPN
  exit can shorten.
- Inside Xray the `wireguard` outbound uses the built-in **gVisor userspace TCP/IP
  stack** (`Using built-in TCP/IP stack` in the log), not a kernel WireGuard
  interface. Every packet crosses an extra userspace network stack plus two layers
  of encryption. Expect higher CPU usage (and on laptops, more fan/battery load)
  during heavy transfers.

### Calls, games and UDP-over-TCP versus streaming

All carriers allowed in this stage (VLESS, VMess, Trojan, Shadowsocks, SOCKS) run
over TCP-based transports (`tcp`/`raw`/`ws`/`grpc`/`xhttp`, etc.), while the outer
transport of WireGuard is UDP. Real-time UDP (and the outer WireGuard datagrams
themselves) therefore travel **encapsulated inside TCP connections**.

Under WAN packet loss or congestion the outer TCP retransmits lost segments and
delivers inner packets late in bursts (**head-of-line blocking**, plus extra
jitter). Consequences by scenario:

- **Voice/video calls (WebRTC: Telegram, Discord, WhatsApp, Zoom)** and
  **real-time games** are the most sensitive: they care about jitter and RTT more
  than bandwidth. Expect added delay, jitter bursts and possible dropouts under
  loss, worse than on a plain single TCP VPN and much worse than native UDP.
- **P2P / WebRTC ICE**: inside WARP your traffic exits through Cloudflare CGNAT.
  ICE hole punching is harder and apps rely more on TURN relays (extra delay) or
  can fail if no usable TURN path exists. Real WebRTC call setups have not been
  benchmarked in this stage.
- **Buffered video streaming (HLS/DASH, YouTube/Netflix/kinopoisk-style HTTPS)** is
  often more tolerant than calls because of playback buffering: smooth playback
  after the buffer fills is plausible on a decent line. However the **peak
  throughput ceiling drops** from double encapsulation, userspace stack work and
  the smaller WireGuard MTU (`1280` vs TUN MTU `1400` / standard `1500`) packetizing
  more small packets. Heavy 4K/HDR high-bitrate streams or large downloads can
  run noticeably slower than direct VPN (budget roughly 10–20%+ overhead and test
  on your own link).
- **The TUI latency test does not measure WARP.** `test-profile` / `test-group`
  and the background tester/probes connect to the VPN profile directly, so a low
  ping in TUI does not reflect chain RTT. Measure the chain yourself, for example
  `curl -w '%{time_total}\n' -o /dev/null -s https://example.com` through the tunnel.

For calls and games, turn WARP **off** (`whoisthat settings set warp off`, then
reconnect) so traffic uses plain VPN. Do not confuse this with split-tunnel
`exclude`: excluded apps bypass **both** WARP and the VPN (`direct` from your
physical connection). Also remember WARP changes apply on the **next `connect`**,
not live.

### Shared Cloudflare CGNAT IP, country (`loc`) and provider rules

- **Egress IP and reputation:** sites see a shared Cloudflare datacenter IP
  (`AS13335`), not your VPN provider's exit IP and not a dedicated/residential IP.
  Many users share it, so sites with anti-abuse protection (Google/Cloudflare
  challenges, banks, login pages) can show more CAPTCHAs or blocks.
- **Streaming catalogs and region:** `cdn-cgi/trace` `loc` and the region a service
  assigns you come from Cloudflare WARP's view, which can differ from the VPN
  server's country (observed in testing: a `Vienna` VPN exit reported both `NL`
  and `AT` WARP `loc` across sessions). Streaming services may serve a different
  regional catalog than your VPN country or treat the well-known Cloudflare IP as
  a proxy/unblocker.
- **Provider rules stay active:** `direct` and `block` rules from routing/provider
  config are untouched. If a provider blocks `udp/443` (QUIC), QUIC stays blocked;
  browsers fall back to TCP, but apps that insist on UDP/443 can fail.

### DNS and traffic counters

- **DNS depends on mode** (details in [DNS behavior by mode](#dns-behavior-by-mode)):
  Happ `remote-dns` and proxy-mode Xray DNS go through the chain to `warp-out`, so
  their latency and reachability depend on WARP working. In **legacy TUN** mode
  (manual routing or Happ without DNS), application DNS queries are DNATed to the
  configured `dns-servers` via the **physical gateway, outside Xray/WARP** — your
  local gateway/ISP path sees resolver traffic to `1.1.1.1`/`8.8.8.8` even while
  web traffic uses VPN → WARP.
- **App traffic totals vs ISP meter:** `warp-out` user bytes are counted as `proxy`
  and the carrier transport is not double-counted. Your ISP tariff meter, however,
  counts **all** outer carrier bytes (carrier TLS/TCP/WebSocket framing plus inner
  WireGuard overhead), so billed/network traffic is higher than the WhoisThat
  proxy chart — roughly 10–15% on average TCP traffic, more for chatty small-packet
  flows.

### Handshake probe and endpoint reachability

WireGuard handshakes lazily inside Xray, so starting Xray alone says nothing
about whether the path to Cloudflare works. Before the core publishes
`connected`/`active: true`, it performs a real probe through the new session:
`GET https://1.1.1.1/cdn-cgi/trace` through the loopback `warp-probe-in` SOCKS
inbound (which is forced to `warp-out`), requiring HTTP 2xx and a `warp=on`
line. TLS certificate verification uses the system CA store (no
`InsecureSkipVerify`); a host without trust for that certificate fails closed.
The probe deadline covers listener readiness (Xray `Start` is asynchronous),
the SOCKS handshake, TLS and the response body. Only a successful probe
publishes the session snapshot and `connected`; `active: true` therefore means
the handshake and a real Cloudflare WARP round trip succeeded.

- On `connect`, a failed probe stops that candidate's Xray and tries the next
  ingress candidate within the probe budget; if every candidate fails, `connect`
  returns `connect-failed` with no `connected`/`active` and no direct leak.
- On a live reload (routing/TUN/split change), the replacement Xray is probed
  too; the pinned endpoint is tried first and stored candidates are retried
  without fresh DNS if needed. If all candidates fail, the session becomes
  `disconnected`. A failure before the old core is replaced keeps the old
  session running.
- There is **no periodic in-session handshake monitor**: if a working path
  breaks mid-session without a reload, reconnect to re-run the probe. Probe
  budgets are 5 s total / 2.5 s per candidate on `connect` and 3 s / 2 s on
  reload; a blackholed first candidate can therefore make `connect` take a few
  seconds before the probe moves on.

For context, real host testing on one VLESS+WebSocket+TLS carrier found that
plain UDP relay worked, but the single strict-DNS address `162.159.192.1:2408`
answered only about half of fresh WireGuard handshakes, while official alternates
in `188.114.96.0/22` succeeded 8/8 trials. The probe and automatic candidate
retry handle that case without manual endpoint editing or a blind first
handshake.

### Automatic ingress rotation on connect and reload (no `.conf` editing)

You do **not** need to edit your `wgcf`/WireGuard file by hand. Import it exactly
as produced by your tool. For endpoints using the official
`engage.cloudflareclient.com` hostname, the core builds a deduplicated candidate
list at `connect` time: strict-resolved A records first (via your configured
`dns-servers`), then AAAA records, then the official Cloudflare WARP ingress
fallback IPs `188.114.97.1`, `188.114.96.1` and `188.114.99.1` (port preserved
from your `Endpoint`). Consecutive `connect` attempts start at the next position
(round-robin); within one `connect`, the probe tries candidates from that
starting point (up to six) until one completes the handshake and returns
`warp=on`. After success the sequence advances past the selected candidate; if
all fail it advances by one.

- **Normal case:** `connect` just works; if the first DNS address blackholes the
  handshake, the same `connect` automatically tries the next candidate after the
  per-candidate probe timeout. No disconnect/reconnect or file edit is needed.
- **Pinned session:** the chosen literal endpoint is stored in the session
  snapshot (`candidates` list plus selected `resolvedProfile`). Routing/TUN
  reloads probe the pinned endpoint first and fall back to the remaining stored
  candidates without fresh DNS if it fails. A reload does not change the
  round-robin position (`warpConnectSeq`), and `pending` is unaffected because
  it compares your saved `WarpRecord`, not the resolved literal IP.
- **All candidates fail:** `connect` fails closed (`connect-failed`, reason
  `warp handshake probe failed: …`) without `connected`/`active`; if this
  happens during a reload, the session becomes `disconnected`. Your VPN
  provider's UDP relay/path to Cloudflare is likely the bottleneck — try
  another VPN profile with working UDP relay.
- **Scope and strict DNS:** rotation applies **only** to the
  `engage.cloudflareclient.com` hostname. Literal IP `Endpoint` values and
  custom domains yield a single candidate (still probed) and never rotate or
  get redirected to Cloudflare IPs. Strict DNS for the official domain still
  runs on every `connect` and fails closed if DNS fails — fallback IPs are
  candidates *after* successful strict resolution, not a way around DNS
  failure. Canonical details are in
  [DNS & FakeDNS — Official WARP domain ingress rotation](/networking/dns#official-warp-domain-ingress-rotation-at-connect).
- `188.114.97.1` (and peers in `188.114.96.0/22`) are official Cloudflare
  fallback examples, not a permanent guarantee for every provider or country;
  update the list if Cloudflare changes its ingress pools.

Why this is safe: WireGuard authenticates the server cryptographically by peer
`PublicKey`, not by IP address, so any official Cloudflare WARP ingress IP serves
the same peer key; the probe rejects any candidate that cannot complete the
handshake and TLS trace.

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

In the TUI, open **Settings → Network → WARP**:

- **WARP** toggles the saved overlay; it is not optimistic and updates from the
  core's reply. With no saved profile, toggling opens the import popup instead.
- **Profile** shows the saved endpoint and MTU (or `not configured`/`error`).
- **Import profile** opens a path-entry popup for a local WireGuard `.conf`
  (`wgcf`/`wg-quick`, max 16 KiB; validated locally before `set-warp`). Private
  keys are never displayed or logged. The CLI `whoisthat warp import <file>` is
  still available; Cloudflare API registration is not built in.
- **Clear profile** asks for confirmation and deletes `warp.json` (disabling
  WARP on the next connect); it also recovers a corrupted profile while keeping
  the current session until reconnect.

The WARP row shows `active`/pending states and the exact values are documented
in [Settings](/usage/settings#warp). When the row appends ` · pending reconnect`
(or ` · off after reconnect` while disabling a live session; `pending` is true),
reconnect with `whoisthat connect` for the change to take effect.

Check `whoisthat warp status` for `enabled`, `active`, `pending`, `configured`,
`endpoint`, `addresses`, `mtu` and `error` (or `--json` for a `WarpState` object).
`warp status` is read-only: it works against a running core and **never spawns**
one when the core is offline. `active: true` means the WARP outbound is applied
in the running Xray session **and** the connect/reload handshake probe succeeded
(real TLS request through WARP returned `warp=on`).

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
- **Two-pass candidate list**: for `engage.cloudflareclient.com` the core
  builds a deduplicated candidate list: strict-resolved A records first, then
  AAAA records, then official Cloudflare ingress fallbacks `188.114.97.1`,
  `188.114.96.1`, `188.114.99.1`. Literal IPs and custom domains yield a single
  candidate. See
  [Automatic ingress rotation on connect and reload](#automatic-ingress-rotation-on-connect-and-reload-no-conf-editing).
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
(original `WarpRecord`, `resolvedProfile` with literal endpoint, ordered
`candidates` list, and `bootstrapHosts`); the snapshot stays published in memory
during a reload core swap so `active` and `pending` stay accurate.

Live reloads (`reloadCoreLocked`: routing reload, enabling/disabling TUN, split
changes) rebuild from that active snapshot and its bootstrap hosts, then probe
the pinned endpoint first and fall back to the stored candidates without fresh
DNS if needed. A successful reload publishes a new immutable snapshot (same
record/candidates, possibly rotated endpoint); it does not change the
round-robin position. New `set-warp` values apply on your **next `connect`**
(this is what `pending` signals).

Three `application-state.warp` fields describe this (full schema in
[IPC & Wire Protocol](/reference/protocol)):

- `enabled` — saved intent in `warp.json`.
- `active` — WARP is applied in the currently running Xray session (lock-free
  runtime snapshot, `connection-status.connection == "connected"`, not in a
  core-swap reload) **and** the handshake probe passed. It is published after
  Xray `Start` and the probe succeed, before status becomes `connected`; it is
  `false` while a reload replaces/probes the core even though the preserved
  session snapshot is still present, and is cleared on `disconnect`/stop,
  unexpected Xray exit, failed `connect` (including all candidates failing the
  probe), and failed reload `Start`/probe after the core stopped. It is read
  without the connection mutex, so `get-application-state` does not block behind
  an in-flight `connect`.
- `pending` — `false` whenever `connection != "connected"`; when connected:
  `saved.Enabled != hasSnapshot || (saved.Enabled && hasSnapshot &&
  savedRecord != snapshotRecord)` where `hasSnapshot` is whether the session
  still holds its `connect`-time WARP snapshot (preserved across a reload swap)
  and the comparison uses the **original `WarpRecord`** (`Enabled` and
  `Profile`), not the resolved endpoint. So a matching reload swap reports
  `active: false` with `pending: false`, while a genuine settings change saved
  during the swap still shows `pending: true`. Examples: connected without WARP
  + saved `enabled: true` → `pending: true`; replacing the profile or toggling
  while connected with WARP → `pending: true`; domain endpoint resolved to a
  literal IP in the session → `pending: false`.

## Handshake health

The connect/reload probe (`GET https://1.1.1.1/cdn-cgi/trace` requiring
`warp=on` through `warp-probe-in` → `warp-out`) verifies the WireGuard handshake
and a real round trip before `connected`/`active: true` are published. There is
no periodic in-session monitor: once a session is running, a later network path
failure is not detected until the next reload or reconnect, which re-runs the
probe and rotates through the stored candidates if the pinned endpoint fails.
For endpoint-path background and the probe/rotation behaviour see
[Handshake probe and endpoint reachability](#handshake-probe-and-endpoint-reachability).
Latency tests (`test-profile`, `test-group`, the internal tester and probes) do
**not** use WARP; they measure the VPN profile directly.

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
| Carrier, routing, `ApplyWarp`/`ApplyWarpProbe` or probe-port allocation failure on `connect` | `connect-failed` (`content` holds the reason; `operation-result` with key `connect-failed` when `want_result` is used). Old Xray was already stopped at the start of `connect`, new Xray never starts (or every candidate is stopped after a failed probe), session stays `disconnected`, `apiPort`, old meter/`statsApiPort` and `warpProbePort` are released, `active` not published. |
| Preflight failure (`injectRoutingConfig`, `buildPreflightConfig`, `ApplyWarpProbe` or `xray run -test` error) with WARP active | Fatal — never "warn and skip validation". Same cleanup as above for `connect`. |
| Every ingress candidate fails the handshake probe on `connect` | `connect-failed` with `warp handshake probe failed: <sanitized reason>`; no `connected`/`active`, ports released, kill-switch stays armed. |
| `reloadCoreLocked` preflight/`ApplyWarp`/probe-port error **before** `p.core.Stop()` | Old Xray keeps running with its old config, `active`/active snapshot intact; only newly allocated ports are released. TUN activation errors surface as existing `enable-tun-failed`. |
| Reload failure **after** `p.core.Stop()` (`Start` error or every candidate fails probe) | Session becomes `disconnected`, `active: false`, snapshot cleared, `apiPort`/`statsApiPort` and `warpProbePort` released and reset. TUN path surfaces as `enable-tun-failed`/`update-routing-failed`; direct `ReloadRouting` returns an error. |

Preflight caveat: `xray run -test` preflight runs only when a verified managed
Xray binary is available. While the runtime is still downloading (or after a
failed verification), preflight validation is skipped and a malformed config
fails at Xray `Start` instead; `connect`/reload still fail closed with the same
cleanup.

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

1. Run `whoisthat warp clear`, use the TUI **Network → WARP → Clear profile**
   action (or send IPC `set-warp` with `{"clear": true}` from a custom IPC
   client). Clear is handled **before** `LoadWarp`, is idempotent, works
   on corrupted or undecryptable `warp.json` (even in a degraded DB), and deletes
   only `warp.json`. Over raw IPC it cannot be combined with any `enabled` field
   (even `false`) or non-empty `wireguard_config`.
2. If `db_status` was `read-only`, `clear` alone does **not** clear the degraded
   flag — restart the core (`whoisthat core restart`, or re-initialization with a
   clean state) **or** restore a database snapshot (`restore-db` / **Repair
   WhoisThat**) first.
3. Import a valid WireGuard profile again with `whoisthat warp import <file>` or
   the TUI **Network → WARP → Import profile** action (and `whoisthat settings
   set warp on` if you want it enabled).

See [Configuration Files Reference](/reference/configuration) for where the
record lives and [Maintenance](/guide/maintenance) for snapshot restore.

## IPC usage summary

Most users do not need raw IPC — use `whoisthat warp` and `whoisthat settings`
above, or the TUI **Network → WARP** rows (toggle, Profile, Import profile,
Clear profile). The reference Rust client uses the contract below directly: CLI
`Session::set_warp` correlates the request-scoped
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
- Pre-existing inbound/outbound/rule using the reserved probe tag
  `warp-probe-in`, or a provider inbound already bound to the probe port
  (`ApplyWarpProbe` rejects collisions instead of replacing them, including
  numeric strings and `from-to`/comma port lists; `env:`-based inbound ports are
  rejected because the resolved port cannot be checked).
- WARP over **MASQUE** — pinned Xray v26.11.9 includes `masque` outbound/inbound,
  but WARP-over-MASQUE is not supported here. WARP+ licenses and the official
  `warp-cli` client are also out of scope (it conflicts with WhoisThat TUN and
  kill-switch).
- Built-in Cloudflare API registration: the TUI **Import profile** action
  accepts a local WireGuard file path (max 16 KiB, keys never displayed) and
  `whoisthat warp import <file>`/`-`/IPC `set-warp` are the only profile sources.
  A TUI wizard that registers a new WARP account is not built in.
- Single-stack (IPv4-only or IPv6-only) WARP profiles and non-`1280` WARP MTU.
- Hysteria2 or other non-allowlisted carrier protocols, and UDP-based carrier
  transports (`quic`, `kcp`, `hysteria`, etc.), `http`/`h2`, or xHTTP/SplitHTTP
  with H3 ALPN or `downloadSettings`.
- Per-rule WARP routing (WARP applies to all traffic routed to the carrier).
- Applying `set-warp` to a live session without reconnecting, and periodic /
  in-session WARP handshake health monitoring (the handshake probe runs on
  `connect` and live reload only). Switching legacy TUN DNS hijack through
  Xray/WARP is also deferred.

## Verification status

### Automated checks in this repository

- Unit tests for INI parsing/validation, key/endpoint/MTU/dual-stack rules,
  strict `ciphertext` storage, in-memory WARP cache invalidation, degraded DB vs
  `clear` behaviour, snapshots/hardlinks, routing rewrite/catch-all rules,
  `ApplyWarpProbe` validation/reserved-tag/port-collision rules,
  `Pending`/`Active` lifecycle (including reload swap and reload probe),
  candidate ordering/budget/rotation, port cleanup on connect/reload/stop/exit,
  fail-closed preflight, explicit WARP traffic classification and IPC contract
  snapshot round-trips.
- Rust client unit tests for WARP protocol types and dispatch, non-optimistic TUI
  toggles, richer WARP status (`active`/pending/disabled-while-active), the
  Profile/Import/Clear TUI rows, path-file bounds checks, popup import/clear
  handlers and `unsupported (core)` display on cores without `warp` (including a
  core that has `network_settings` but not `warp`), and CLI `warp`/`settings warp`
  prechecks (no `set-warp` sent to old cores, `warp status` never spawning a core,
  `warp import -` stdin/size checks, `settings get warp` error handling).
- `TestWarpConfigWithXray` runs the generated WARP chain **plus**
  `warp-probe-in` and the prepended probe rule through `xray run -test` on the
  exact pinned Xray `v26.11.9` (`make test-xray` requires the exact pin with
  `WHOISTHAT_XRAY_REQUIRE_PIN=1`), for share-link and managed `Prepare` configs.
  On that pin, `tcp`, `raw`, `ws`, `websocket`, `grpc`, `httpupgrade`, `xhttp`,
  `splithttp`, `kcp` and `hysteria` transports pass `xray run -test`, while
  `http`, `h2`, `h3` and `quic` fail (the WARP allowlist rejects
  `kcp`/`hysteria` on policy grounds even though Xray still parses them). JSON
  tests assert `noKernelTun: true`, no `domainStrategy`, loopback-only probe
  inbound with `udp: false`, and the probe rule first.
- Production-wired unit tests exercise the probe seam in `Connect`,
  `ReloadRouting` and a second `Connect`: failed candidates are stopped and the
  next candidate is tried within the shared probe budget, `Start` errors abort
  candidate rotation, all-failed connect/reload fails closed and releases both
  `statsApiPort` and `warpProbePort`, reload pins the selected endpoint and tries
  stored candidates on pinned probe failure without fresh DNS, immutable
  snapshots are replaced rather than mutated, and only VPN-server IPs reach the
  pre-start hook/`profileIPs`/`GetProxyIPs`.
- WARP TUN/kill-switch netns integration test
  (`TestNetnsWarpTunAndKillSwitchIsolation`, `make integration`; CI runs it in the
  privileged netns job) drives the low-level TUN manager and
  `SetupKillSwitchBlock` with carrier-only inputs against real `ip`/`nftables`
  state in a throwaway network namespace, asserting WARP ingress IPs get no TUN
  bypass route and no allowlist entry. It does not start Xray or send packets;
  production `Connect`/reload wiring is covered by the unit tests above:
  - with TUN and kill-switch armed, the carrier IP gets the physical `phys0`
    bypass route, while WARP ingress IPs `188.114.97.1` and `162.159.192.1` route
    via the TUN interface and have **no** `/32` physical bypass route;
  - calling `SetupKillSwitchBlock` again with the same carrier-only list (the
    re-arm input used by routing reloads) keeps the invariant: the allowlist
    accepts the carrier IP and TUN interface but contains neither WARP ingress
    IP;
  - in proxy mode (TUN stopped, kill-switch armed), WARP ingress resolves via
    `phys0` and is not allowlisted, while the carrier allow rule remains.

### Manual verification recorded during development

These checks were run by hand during development and are not automated in CI.

- Live handshake-probe verification on pinned Xray `v26.11.9` in a rootless
  podman container (real capless `whoisthat-core`, ephemeral `wgcf` 2.3.1
  profile generated for the test and deleted afterwards, local strict DNS
  answering a blackholed fake address `203.0.113.99` for
  `engage.cloudflareclient.com`, and a local UDP-capable SOCKS5 carrier relay
  that dropped traffic to that fake address):
  - `connect`: the first strict-DNS candidate probe timed out after ~2.5 s; the
    same `connect` automatically rotated to fallback `188.114.97.1:2408`, the
    `https://1.1.1.1/cdn-cgi/trace` probe returned `warp=on` over system-CA TLS,
    and the session became `connected` with `active: true`, `pending: false`,
    `endpoint: engage.cloudflareclient.com:2408` after 3.33 s total. `curl` via
    the core SOCKS port returned `warp=on`.
  - Live reload (`update-routing` with unchanged config): the pinned endpoint
    probe succeeded in 0.81 s, the session stayed `connected`/active, and the
    SOCKS trace still returned `warp=on`.
  - Reload with all carrier UDP dropped: the pinned and remaining stored
    candidates failed the probe; `update-routing` reported
    `update-routing-failed` with the sanitized `warp probe timed out` reason
    after 3.04 s, the session became `disconnected` with `active: false`, and no
    Xray process remained.
  - `connect` with all carrier UDP dropped: fail-closed `connect-failed`
    (`warp handshake probe failed: warp probe timed out`) after 5.04 s, session
    `disconnected`, `active: false`, no Xray process remained.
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
- Earlier live round-robin rotation check (before the handshake probe was added)
  in an unprivileged rootless podman container with the real `whoisthat-core`
  and pinned Xray `v26.11.9`, a local strict-DNS server for
  `engage.cloudflareclient.com` (answering `162.159.192.1`) and a local
  UDP-capable SOCKS5 carrier: five `connect`/`disconnect` cycles observed
  WireGuard handshake datagrams (`msg_type = 1`) at
  `162.159.192.1:2408 → 188.114.97.1:2408 → 188.114.96.1:2408 →
  188.114.99.1:2408 → 162.159.192.1:2408`. The current probe-driven rotation
  supersedes that blind round-robin behaviour.
- One-off kernel netns check in an isolated container network namespace with the
  live pinned Xray binary and a generated `ApplyWarp` config: Xray ran with
  **no** `wg*` interface and unchanged IPv4/IPv6 route tables and `rp_filter`
  (confirming `noKernelTun: true` does not create a second TUN or touch sysctl).
- Real host testing (unprivileged proxy/TUN via user systemd dev core, no Xray
  wrapper) with a live `vless` over WebSocket+TLS carrier profile (single proxy
  outbound, managed JSON, no balancers):
  - Proxy mode via local SOCKS: with `Endpoint = 188.114.97.1:2408`,
    `connect --wait` + `warp status` reported `active: true` and
    `cdn-cgi/trace` returned `warp=on` from Cloudflare.
  - TUN mode on the host: TUN + WARP off worked (`warp=off` VPN egress). With WARP
    on and the default `162.159.192.1` endpoint, `curl` DNS timed out while
    `curl --resolve` (bypassing DNS) and `curl -4` worked at times and failed at
    others; debug logs showed `from DNS ... [xray.system... -> warp-out]` and
    `app/dns` upstream `1.1.1.1`/`1.0.0.1` timing out after 4 s, correlated with
    missing `Received handshake response` in WireGuard logs (per-session outer
    handshake failure on that endpoint path, not DNS framing).
  - With `Endpoint = 188.114.97.1:2408`, 3 consecutive proxy-mode and 3 consecutive
    TUN-mode `whoisthat` cycles all returned `warp=on` (`rc=0`), with `active: true`,
    `pending: false`, working system DNS in TUN and no `wg*` interfaces. Host WAN
    connectivity was verified restored after each automatic disconnect.

### Not yet verified

- Other live VPN carrier protocols/transports against real servers (VMess, Trojan,
  Shadowsocks, SOCKS5 UDP on remote servers, VLESS Reality/TCP/gRPC — currently
  checked via `xray run -test` on the pinned binary unless listed above), inner UDP
  flows like STUN/RTP for real calls, UDP under load, double-tunnel throughput and
  MTU/PMTU behavior with large transfers.
- Split `include`/`exclude` combinations with WARP, FakeDNS with WARP, explicit
  packet-capture leak checks with an unreachable endpoint in a privileged
  netns/VM, live reload probe under TUN/privileged netns (covered by unit tests
  only), and a live interactive TUI session. Rules and routes for the armed
  kill-switch with TUN and proxy mode are covered by the netns test above,
  production reload re-arm input by the unit tests, TUI unit/event tests
  (including caution footnotes and row rendering) and IPC tests pass, and
  probe/config fail-closed behavior is covered by unit tests and live connect/
  reload checks.
- Periodic in-session handshake monitoring is not implemented (probe runs on
  connect and reload only).

## Source map

| Area | Files |
| :--- | :--- |
| Wire structs | `core/core/structs/warp.go` |
| Profile parser/validator | `core/core/lib/warp/` |
| Encrypted storage | `core/core/db/warp.go` |
| `set-warp` handler and state builder | `core/core/commands/warp.go`, `core/core/commands/application-state.go` |
| Chain builder and strict resolver | `core/core/lib/xrayjson/warp.go`, `core/core/utils/resolve.go` |
| Session snapshot, handshake probe and preflight | `core/core/lib/proxy/mainproxy/{warp,warp_probe,preflight,routing,mainproxy}.go` |
| Probe config injection and validation | `core/core/lib/xrayjson/warp.go` |
| Rust IPC types and commands | `src/core_client/protocol.rs`, `src/core_client/commands.rs`, `src/core_client/dispatch.rs` |
| CLI commands and session correlation | `src/cli/commands/warp.rs`, `src/cli/commands/settings.rs`, `src/cli/client.rs`, `src/cli/args.rs` |
| TUI state, row value, and toggle | `src/core_events.rs`, `src/ui/app/state/`, `src/ui/settings.rs`, `src/input/settings.rs`, `src/settings/registry.rs` |

## See also

- [CLI Subcommands & Flags](/reference/cli)
- [DNS & FakeDNS](/networking/dns)
- [Configuration Files Reference](/reference/configuration)
- [Maintenance, Upgrading & Recovery](/guide/maintenance)
