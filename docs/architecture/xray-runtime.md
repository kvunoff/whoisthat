---
title: "Xray Runtime"
description: "How the pinned Xray-core runtime is downloaded, verified, adopted, and used."
audience: "developer"
type: "explanation"
---

# Xray Runtime

WhoisThat does not ship Xray inside its own binary. `xraymgr` manages a pinned
release, verifies it, and exposes the binary to the proxy manager.

## Pin and layout

The pin is `core/core/lib/xraymgr/version.go::PinnedVersion` (`v26.11.9` for
this client release). The runtime lives under:

```text
~/.local/share/whoisthat/runtimes/xray/v26.11.9/
```

`Manager.Status` exposes `TargetVersion`, `Status`, `Version`, `Progress`,
`BytesDownloaded`, `TotalBytes` and `Error`. The status is one of `missing`,
`downloading`, `ready`, or `error`.

## Init sequence

`Manager.Init`:

1. Verifies the managed binary's SHA-256 digest (`xray.sha256`) **before**
   executing it, then checks its version.
2. If it is missing, validates `/usr/local/bin/xray` and `/usr/bin/xray`
   (resolved symlink target must be a regular root-owned file not writable by
   group/others) without executing unvalidated candidates. `PATH` and relative
   paths are not searched.
3. Copies a validated candidate from the opened descriptor into the managed
   runtime and verifies the copy's version; a failed copy/validation never falls
   back to executing the system path directly.
4. Sets `ready` or leaves `missing` for the background download.

Geo verification and config preflight use only the verified managed runtime;
non-privileged probes run with ambient capabilities cleared.

A second core does not download into the same directory: the single-instance
lock and the runtime directory layout prevent a race.

When a managed runtime becomes verifiably ready (an existing managed binary,
an adopted system binary, or a fresh download), `cleanupOldRuntimes` keeps the
current pinned version and the newest other version directory as a rollback
target, and deletes older version directories. Non-version entries and files
are left alone; removal errors are logged and do not fail initialization.

## Download and verification

`downloadAndInstall`:

1. Fetches the official `.dgst` file **only from GitHub**.
2. Downloads the archive from GitHub, falling back to the `ghfast.top` mirror.
3. Verifies SHA-256 before unpacking.
4. Unpacks into a temporary directory next to the runtime.
5. Runs the binary's version check and compares it with the pin.
6. Renames the temporary directory into place.

A missing or mismatched checksum aborts the install. Progress is streamed as
`xray-progress` notifications; a failed download becomes `error` with the
underlying message.

## Use by the proxy manager

`GetXrayBin` returns the managed path only when the status is `ready`; while
`downloading` it returns a clear error. The proxy manager:

- generates the Xray JSON in memory (see [Routing Engine](/architecture/routing-engine));
- runs `xray run -test` as a preflight;
- pipes the config to `xray run` over stdin;
- reads stats and exposes latency-test results.

When Cloudflare WARP is enabled, the generated config contains the
`warp-out` outbound (`protocol: "wireguard"`, `noKernelTun: true`, MTU `1280`,
peer `endpoint` as a literal `ip:port`, `remoteDNS` defaulting to Cloudflare DNS
for the gVisor stack — no `domainStrategy` field in pinned Xray `v26.11.9`
wireguard settings) chained to the carrier via
`streamSettings.sockopt.dialerProxy: "<carrierTag>"`. `dialerProxy` resolves a
handler by tag in Xray's outbound manager, so it must reference a concrete
outbound tag — a balancer tag is never valid there. `ApplyWarp` emits no
`domainStrategy` and performs no DNS resolution itself.

`ApplyWarpProbe` then appends a loopback `warp-probe-in` SOCKS inbound
(`127.0.0.1:<probePort>`, `udp: false`) and prepends a routing rule
`inboundTag: ["warp-probe-in"] → warp-out`. This is the path used by
`probeWarpHandshake` before publishing `connected`/`active`: it waits for the
inbound to bind (Xray `Start` returns before config parsing), then performs one
HTTPS `GET https://1.1.1.1/cdn-cgi/trace` through that loopback SOCKS port and
requires `warp=on`, all under one hard deadline (5 s total / 2.5 s per candidate
on connect, 3 s / 2 s on reload). The probe port comes from `lib/PortPool`
alongside the stats port and is released on stop/failure/exit; it adds no
kernel routes or kill-switch entries.

Preflight (`validateXrayConfig`, i.e. `xray run -test` on the exact same chain
including `warp-out`, `ApplyWarpProbe`, the routing rewrite/catch-all and any
user/provider rules) is **fail-closed** when WARP is enabled/active: a
`buildPreflightConfig` or `xray run -test` failure is fatal and is never
downgraded to "warning and skip validation". When no verified managed Xray
binary is available yet, preflight is skipped and a malformed config still fails
closed at Xray `Start`. `xray run -test` validates JSON schema and references
only — it does not prove that Xray creates no kernel `wg*` interface at runtime
(covered by the `noKernelTun: true` JSON assertion and a one-off live Xray
kernel netns check recorded in
[Cloudflare WARP Overlay](/networking/warp#verification-status), not automated
in CI).

`make test-xray` runs `TestWarpConfigWithXray` (in `core/core/lib/xrayjson`)
alongside the finalmask and TUN MTU tests with `WHOISTHAT_XRAY_REQUIRE_PIN=1`:
`TestWarpConfigWithXray` checks that `WHOISTHAT_XRAY_BIN` is exactly
`PinnedVersion` (`v26.11.9`) and **fails** (`t.Fatal`) when the binary is missing
or the version differs, instead of skipping. Plain `go test` on
`./lib/xrayjson` skips `TestWarpConfigWithXray` (`t.Skip`) when no binary is set
or its version differs from `PinnedVersion`. PR CI (`ci.yml`) and the weekly
security workflow (`security.yml`) download the exact pinned Xray release so the
WARP chain is verified on `v26.11.9` in every PR as well as weekly.

Temporary test instances lease ports from `lib/PortPool` (default range
`3095`–`30120`); a port is returned as soon as the sample finishes or times out.

## Missing runtime

If the runtime is absent and cannot be downloaded (offline install, blocked
network), the core emits a high-priority `warn` with an actionable hint. A
connect attempt fails with the underlying error; the TUI does not pretend the
VPN is up.

## Source map

| Area | Files |
| :--- | :--- |
| Pin and manager | `core/core/lib/xraymgr/{version,xraymgr}.go` |
| Download, digest, adoption | `core/core/lib/xraymgr/download.go` |
| Port leasing | `core/core/lib/PortPool/port-pool.go` |
| Preflight and start | `core/core/lib/proxy/mainproxy/{preflight,mainproxy}.go` |
| WARP outbound chain | `core/core/lib/xrayjson/warp.go` |
| Stats and tester | `core/core/lib/proxy/mainproxy/{stats,tester}.go` |
| Progress event | `lib/TCPServer`, `core_events` |

## See also

- [Routing Engine](/architecture/routing-engine)
- [Go Core Daemon](/architecture/go-core)
- [Configuration](/reference/configuration#xray-runtime)
- [Cloudflare WARP Overlay](/networking/warp)
- [Troubleshooting & FAQ](/reference/troubleshooting)
