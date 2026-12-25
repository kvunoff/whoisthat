---
title: "Testing"
description: "Run the Rust, Go, contract, netns, end-to-end, and fuzz test suites."
audience: "developer"
type: "how-to"
---

# Testing

The test suites are layered: fast in-memory unit tests, contract snapshots, privileged network tests, and an end-to-end IPC smoke test.

## Test suites

Both the Rust client and Go daemon feature extensive unit test suites that run entirely in memory in milliseconds without requiring network access.

### Rust Test Suite

```bash
cargo test
```

**Areas Covered:**
* **Protocol Framing & Dispatch** (`src/core_client/`): Tests handling of all core notification types, deserialization resilience, profile moving, and reordering.
* **Responsive Layout Tiers** (`src/ui/layout.rs`, `src/ui/app/helpers.rs`): Tests width tiers (Compact, Medium, Wide, UltraWide), height tiers (Tiny, Short, Normal, Tall), adaptive panel collapsing, and safety threshold (<45x8).
* **Routing Logic & Presets** (`src/ui/routing/`): Form-to-rule and rule-to-form round trips for all 6 match types, preset idempotency, live rule toggling, and Global / inherited / custom page rendering.
* **Global & Per-Group Routing State** (`src/ui/app/state/`): Page navigation including the Global page, inheritance fallback, custom-rule seeding, cached overrides, and page clamping after group deletion.
* **Text Editing & Cyrillic** (`src/text_edit.rs`): UTF-8 character insertion, boundary backspace, cursor positioning, Home/End boundaries.
* **Traffic History** (`src/ui/traffic.rs`): configurable time-based buffer window (default 60 s; TUI presets 60/120/300, config/CLI 30..600), session-epoch reset, totals read from core snapshots, and dynamic max-Y scale calculations.
* **Deep Links** (`src/deeplink/`): Scheme parser validation for `wit://sub`, `wit://import`, `wit://toggle`, and raw proxy URIs, plus desktop entry/icon generation.
* **Terminal Launch** (`src/terminal.rs`): Terminal detection order, per-emulator flags, explicit `terminal`/`$TERMINAL` prefixes, and system-default fallbacks.
* **CLI** (`src/cli/`): clap definition consistency, legacy alias normalization, selector resolution, settings validation (including `ip-lookup`/`ip-provider` pair normalization and reset), log parsing, secret masking, fake-core request-id correlation, and WARP commands/settings prechecks (`unsupported` before sending `set-warp` on old cores, `warp status` never spawning a core, `warp import -` stdin/size checks, `settings get/toggle warp` error priority). WARP TUI unit tests cover `WarpUpdated`/`apply_warp_state` label sanitization, non-optimistic toggles, active/pending row labels, `unsupported (core)` when `network_settings` exists without `warp`, and the WARP Profile/Import/Clear rows, local 16 KiB/UTF-8 path validation and import/clear popup handlers.
* **Settings registry and UI** (`src/settings/registry.rs`, `src/ui/settings.rs`, `src/input/settings.rs`): registry uniqueness/defaults/options validation, compact `<80` layout, search and footer geometry, footer description/default/notes/custom-value warning, `*` modified markers, `i` Setting Info popup clamping, dynamic IP-provider cycling, IPC error surfacing, confirmation popups and `settings reset`/`list --json` metadata.
* **Configuration recovery** (`src/config.rs`, `src/popups/general.rs`): TOML comment/order/unknown-key preservation, advisory locking under concurrent writers, atomic writes, `.bak` backup/restore, parse-error redaction, quarantine and config recovery popup behavior.
* **Public IP lookup** (`src/net_info.rs`, `src/core_events.rs`): direct DNS wire queries (TXT/A/AAAA, compressed names, NODATA fallback, ID/rcode/truncation checks) and STUN Binding requests via the `stun` crate, IPv4 and IPv6 loopback UDP tests, provider/default normalization and stale-address clearing.

### Go Core Test Suite

```bash
cd core/core
go test ./...
```

**Areas Covered:**
* **AES-256-GCM Crypto** (`lib/crypto`): Nonce uniqueness, key validation, tampering detection, base64 wrapping, short ciphertext handling.
* **Database Operations** (`db`): Encrypted read/write round-trips, key persistence across restarts, directory initialization, manual routing inheritance, custom-rule seeding, and cleanup on group deletion.
* **Proxy URI Parsers** (`lib/parser`): In-memory compilation of VLESS (Reality, Vision, xHTTP, gRPC), VMess, Trojan, Shadowsocks, SOCKS5, and Hysteria2 URIs into Xray JSON.
* **PortPool Allocator** (`lib/PortPool`): Concurrent ephemeral port lease and release without race conditions.
* **Core settings and IPC** (`lib/AppConfig`, `commands/core-settings.go`, `lib/TCPServer`): proxy-port validation (range, distinct ports, not `core-tcp-port`), config sanitization, memory-settings persistence, request-scoped `set-proxy-ports`/`set-memory-settings` dispatch and replies, and contract snapshots for the new optional blocks.
* **Startup Reconcile & Split** (`lib/proxy/tun`): Idempotency of nftables teardown scripts and routing table rule restoration.

**Known gaps:** Hysteria2 routing reload is not covered. `TestReloadRouting_Hysteria` exits before reloading because the fake Xray core is not running, so real `reloadCoreLocked` coverage needs a separate refactor.

### IPC contract snapshots

`core/core/testdata/ipc-contract.json` is generated from the Go structs and parsed back by the Rust types. The Go test fails when the structs change, and the Rust test fails when the client can no longer round-trip the same payloads — so a field rename cannot silently drift across the language boundary.

After an intentional IPC change:

```bash
cd core/core && go test ./structs -update-contract
cd ../.. && cargo test ipc_contract_matches_go_snapshots
```

### Privileged network-namespace tests

`go test ./...` only checks the *text* of the ip/nftables scripts. The
`integration` build tag adds tests that actually execute them inside a
throwaway network namespace: TUN create/delete, startup reconcile after a
simulated crash, kill-switch install/remove, and `rp_filter` save/restore.

```bash
sudo -E go test -tags=integration ./lib/proxy/tun/ -run 'TestNetns' -v
# or, equivalently
sudo -E make integration
```

They require root (or `CAP_NET_ADMIN`), `nft` and `ip`, and skip themselves
when `/dev/net/tun` is unavailable. CI runs them on every push.

---

### End-to-end IPC smoke test

The contract snapshot above checks the payload types, not the transport or the
daemon startup. `scripts/ipc-e2e.test.sh` starts a real `whoisthat-core` in a
throwaway XDG sandbox and reads its state back through
`whoisthat core status --json`.

`WHOISTHAT_TEST_MODE=1` skips the geo/Xray downloads, the startup firewall
reconcile and subscription updates, so the test needs neither root nor network
and leaves the user's config and nftables alone.

Subscription unit tests that use a plain-HTTP `httptest` server must set
`WHOISTHAT_TEST_MODE=1` for the test; the subscription validator allows
loopback HTTP only in test mode.

```bash
make core && cargo build   # both binaries are required
make test-e2e
```

It refuses to run as root.

---

### Standalone core smoke test

`make core test-core-e2e` runs the daemon in normal mode as an unprivileged
user with a private XDG tree. A Python client covers opt-in and legacy IPC,
real proxy traffic through Xray, and autoconnect after a restart. The core
fetches the pinned Xray runtime and geo assets on first launch. To run
offline, set `WHOISTHAT_E2E_XRAY_DIR` to a verified runtime directory and
`WHOISTHAT_E2E_GEO_DIR` to a directory containing the geo files.

### Xray binary validation (`make test-xray`)

`make test-xray` runs two checks against a real Xray binary (`WHOISTHAT_XRAY_BIN`
when set, otherwise a managed/system binary found by the target):

- **Finalmask and TUN MTU checks** (`TestFinalmaskConfigsWithXray`,
  `TestTunInboundMTUWithXray`): every fragment/noise combination and TUN MTU
  through `xray run -test`. These skip when no binary is available.
- **WARP chain check** (`TestWarpConfigWithXray` in `./lib/xrayjson`): builds the
  WARP chain (`wireguard` outbound with `noKernelTun: true`, MTU `1280`, literal
  endpoint and no `domainStrategy` in settings, `sockopt.dialerProxy` to the
  carrier, rules rewritten to `warp-out` and terminal catch-all with
  `network: "tcp,udp"`) and runs `xray run -test` on it. The test checks the
  binary's reported version against `PinnedVersion` (`v26.11.9`):
  - plain `go test` **skips** (`t.Skip`) when the binary is absent or its version
    differs from `PinnedVersion` — so a local Xray of another version never
    fails or contaminates results;
  - `make test-xray` exports `WHOISTHAT_XRAY_REQUIRE_PIN=1`, which turns a
    missing binary or version mismatch into a hard failure (`t.Fatal`).

PR CI (`ci.yml`) and the weekly security workflow (`security.yml`) download the
exact pinned Xray release (`PinnedVersion`, like the existing version-pinned
download in `security.yml`) so `TestWarpConfigWithXray` runs against `v26.11.9`
on every pull request as well as weekly. Run `make test-xray` with
`WHOISTHAT_XRAY_BIN` pointing at an exact `v26.11.9` binary before a release that
changes anti-DPI or the WARP chain.

`make test-fuzz` runs four fuzz targets (`FUZZTIME` each):
`FuzzParseUri` (`./lib/parser`), `FuzzParseLink` (`./lib/happ`), `FuzzParse`
(`./lib/xrayjson`) and `FuzzParseWarpConfig` (`./lib/warp`, fuzzing untrusted
WARP WireGuard INI input against parser/validator panics and invariants). On a
fuzzing failure, PR CI (`ci.yml`) uploads the new failing corpus under
`core/core/lib/warp/testdata/fuzz/**` alongside the other parser corpora.

### Verification limits of WARP tests

Unit and `xray run -test` checks prove config syntax, schema (including
`noKernelTun: true`, absence of `domainStrategy`, the loopback `warp-probe-in`
inbound and prepended probe rule), rule rewriting, probe validation and IPC
contracts. `xray run -test` does **not** prove that a live Xray process creates
no `wg*` kernel interface or leaves sysctl/routes untouched at runtime, and it
never contacts a real WARP server. Probe handshake/rotation/reload/cleanup tests
use a probe seam in `mainproxy`; the real probe readiness, hard deadline and
TLS/SOCKS path are additionally covered by manual live verification.

The committed privileged netns test
(`TestNetnsWarpTunAndKillSwitchIsolation`, run by `make integration` and CI's
netns job) drives the low-level TUN manager and kill-switch scripts with
carrier-only inputs against real `ip`/`nftables` state, asserting WARP ingress
IPs get no TUN bypass route and no allowlist entry. It does not start Xray or
send packets; production `Connect`/`ReloadRouting` wiring (including probe
rotation, reload probe and probe-port release) is covered by mainproxy unit
tests asserting that only VPN-server IPs reach the pre-start hook, `profileIPs`
and `GetProxyIPs`, including on reload re-arm.

A live Xray kernel netns check (no `wg*`, unchanged sysctl/routes), live
proxy-mode WARP traffic, live handshake-probe rotation/reload/fail-closed runs,
rootless podman full-stack CLI runs and real-host TUN/proxy testing were manual
verification recorded in
[Cloudflare WARP Overlay](/networking/warp#verification-status), not automated
CI checks. Split/FakeDNS with WARP, packet-capture leak checks, inner UDP for
calls/games, throughput/PMTU behavior, periodic in-session handshake monitoring
and a live interactive TUI session remain manual or future work.

---

## CI

Every pull request runs the workflows in `.github/workflows/`. The jobs are
independent and parallel: each answers one question, so a failure points at an
area instead of a single "CI failed" check.

| Job | What it checks |
| :--- | :--- |
| `Rust / lint` | `cargo fmt`, `cargo clippy -D warnings` and `cargo audit` |
| `Rust / test` | the Rust suite under `cargo llvm-cov`, plus the line floor |
| `Rust / msrv` | `cargo check --all-targets --locked` on the declared minimum |
| `Go / lint` | `gofmt`, `go vet`, `go mod tidy -diff`, the swallowed-error gate and a build |
| `Go / test` | `go test -race -shuffle=on`, plus the line floor |
| `Go / vuln` | `govulncheck` |
| `Go / fuzz` | every fuzz target for a short run |
| `Repo / hygiene` | `shellcheck`, `actionlint` and version-mirror consistency |
| `Scripts / tests` | every `scripts/*.test.sh` and the init-detection check |
| `Package / ppa smoke` | builds a PPA source package and checks the `.deb` contents |
| `Docs / build` | VitePress build and `scripts/check-docs.sh` |
| `Build / musl` | the static musl build, asserting no `INTERP` segment |
| `E2E / ipc` | builds both binaries and reads a sandboxed core through the CLI |
| `E2E / netns` | the privileged TUN/firewall suite in a network namespace |

`ci.yml` also downloads the exact pinned Xray (`PinnedVersion`) for the job that
runs `make test-xray` (finalmask, MTU and WARP chain checks under
`WHOISTHAT_XRAY_REQUIRE_PIN=1`), and its `Go / fuzz` failure upload includes
`core/core/lib/warp/testdata/fuzz/**`. `security.yml` runs the same pinned-Xray
WARP/finalmask check weekly alongside its longer fuzzing run.

::: info Coverage floors
Both floors live in `.github/workflows/ci.yml`. `make coverage` enforces the same
numbers locally.
:::

::: info Weekly security run
`security.yml` repeats `cargo audit`, `govulncheck` and a longer fuzzing run
every week, so an advisory published after a merge is not invisible until the
next push.
:::

::: tip Reproduce locally
See [Build & Run](/developers/build) for the `make` targets. `make test` runs the
same script tests as `Scripts / tests`.
:::

::: warning Not covered by `make test`
`E2E / netns` needs root, `Build / musl` needs the musl toolchain, and
`Package / ppa smoke` needs `dpkg-dev`. Run `make integration`, add the musl
target, or run `make test-ppa` explicitly.
:::

## Manual release QA on non-systemd

CI has no non-systemd runner, so this is the release checklist:

```sh
sudo /usr/lib/whoisthat/cgroup-setup "$USER"
sudo /usr/lib/whoisthat/install-init cgroup enable
sudo /usr/lib/whoisthat/install-init runner enable "$USER" "$HOME"
sudo /usr/lib/whoisthat/install-init core enable "$USER" "$HOME"

whoisthat doctor
whoisthat run /bin/sh -c 'cat /proc/self/cgroup'   # /whoisthat-<uid>
whoisthat run vim /tmp/x                            # full-screen, Ctrl-C, resize
whoisthat core stop; whoisthat core start; whoisthat core restart
whoisthat autostart status --json
```

Reboot once and repeat: the cgroup hook must recreate
`/sys/fs/cgroup/whoisthat-<uid>`, clear `core-stop`/`core-*` markers, and start
the core before login. Then check `whoisthat autostart enable --backend init`
survives a reboot and `disable` stops the core after it exits.

## Latency tester internals

The tester does not use ICMP. Each sample simulates application traffic:

- `tcp`: fast direct TCP handshake prefilter.
- `http-get` (default): starts a temporary Xray instance and performs an HTTP
  GET over SOCKS5.
- `http-head`: same path with a lighter HEAD request.

The median of the configured samples is shown in the tree; jitter is
`max - min`; loss is the share of failed samples. Pending profiles show `…`, and
the status bar reports `[Testing done/total]`. The core throttles failure
warnings to one per reason per five seconds.

When **Auto-test on refresh** is enabled, a subscription refresh schedules tests
for the imported profiles; groups larger than 50 profiles are skipped to avoid a
test storm.

---

## See also

- [Build & Run](/developers/build)
- [Debugging](/developers/debugging)
- [Profiles & Subscriptions](/usage/profiles)
