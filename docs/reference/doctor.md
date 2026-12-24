---
title: "Doctor Diagnostics (`whoisthat doctor`)"
description: "Doctor categories, checks, JSON output, and remediation."
audience: "operator"
type: "reference"
---

# Doctor Diagnostics (`whoisthat doctor`)

WhoisThat features a built-in diagnostic and health inspection suite accessible via the command line:

```bash
whoisthat doctor
```

For programmatic monitoring, desktop widget checks, or CI pipelines, output machine-readable JSON:

```bash
whoisthat doctor --json
```

Add the log-file diagnostics (paths, permissions, rotation, recent errors):

```bash
whoisthat doctor --logs
```

---

## The Diagnostic Categories

The diagnostic engine performs comprehensive, non-destructive system inspections divided into six categories implemented in `src/doctor/checks/`. `--logs` appends a seventh, `Logs`:

```text
┌────────────────────────────────────────────────────────┐
│                  whoisthat doctor                      │
├────────────────────────────────────────────────────────┤
│  1. Binaries & Runtimes          (whoisthat, core, xray)│
│  2. Linux Capabilities & Kernel  (caps, /dev/net, fw)  │
│  3. Polkit & Permissions         (polkit, pkexec, linger)│
│  4. IPC & Daemon                 (UDS socket, handshake)│
│  5. DNS & Routing               (sink, pools, hijack, KS)│
│  6. Configuration & Storage      (DB key, configs, geo) │
│  7. Logs (--logs)                (paths, perms, rotation)│
└────────────────────────────────────────────────────────┘
```

### Binaries & Runtimes
* **`whoisthat` (Client)**: Resolves the active binary path (`std::env::current_exe()`) and confirms it matches the compiled crate version (`CARGO_PKG_VERSION`).
* **`whoisthat-core` (Core)**: Searches `PATH`, `./whoisthat-core`, `./core/core/whoisthat-core`, `./bin/whoisthat-core`, `/usr/bin`, and the legacy `/usr/local/bin` for the core binary.
* **`xray-core` (Proxy Runtime)**: Probes for available Xray-core runtimes in `~/.local/share/whoisthat/runtimes/xray/` and standard system locations, checking that the version matches the pinned **v26.11.9** release. The core's own runtime loader validates digest/ownership and never executes unvalidated PATH/relative binaries.
* **System CLI Tools**: Validates the presence of essential Linux networking utilities: `ip` (`iproute2`), `getcap` & `setcap` (`libcap`), `pkexec` (`polkit`), `setpriv` (`util-linux`), and `whoisthat-runner`.

### Linux Capabilities & Kernel
* **`whoisthat-core caps`**: Runs `getcap` against the daemon binary to verify all three required capabilities are granted:
  * `cap_net_admin`: Required for creating virtual TUN adapters and manipulating routing tables.
  * `cap_net_raw`: Required for raw socket binding and packet marking.
  * `cap_setpcap`: Required for elevating capabilities into the ambient set.
* **Core authorization**: When the binary carries capabilities, checks that `cap_net_admin`, `cap_net_raw` and `cap_setpcap` all have the effective flag, that the core binary is a real root-owned file not writable by group/others, and that the uid entry/directories in `/etc/whoisthat/authorized.d/` and the host-wide `/var/lib/whoisthat/run.lock` have safe owners/modes and no symlinks; warns about legacy `/usr/local` copies that still carry capabilities. A missing entry/lock or an unsafe owner/mode/symlink is reported as a failure with the `authorize-core --add` hint.
* **IPC socket and token**: Checks the Unix socket owner/mode (`0600`), and for opt-in TCP mode that the configured host is loopback and `ipc.token` is a regular `0600` file owned by the user.
* **`/dev/net/tun` Device**: Confirms `/dev/net/tun` exists and is a valid character device with read/write access.
* **Firewall Backend**: Detects whether modern **nftables** or legacy **iptables** is active. Warns if neither is available.
* **cgroup v2 Controller**: Checks for `/sys/fs/cgroup/cgroup.controllers`. Confirms the unified cgroup v2 hierarchy is active for application split tunneling (`whoisthat run`).
* **Split runner**: On non-systemd hosts, checks that `runner.sock` is reachable; without it `whoisthat run` cannot launch applications.

### Polkit & User Permissions
* **Polkit Daemon**: Checks if `polkit.service` is active via `systemctl is-active`.
* **`pkexec` Helper**: Confirms `pkexec` binary is installed to allow graphical authentication dialogs during first-time TUN setup.
* **Systemd User Linger**: Runs `loginctl show-user $USER --property=Linger` to check if user services can start at boot before interactive login.

### IPC & Daemon Runtime Status
* **`XDG_RUNTIME_DIR`**: Validates the user runtime directory environment variable and permissions.
* **Unix Domain Socket**: Resolves the runtime path (`/run/whoisthat/<uid>/whoisthat/core.sock`, then `$XDG_RUNTIME_DIR/whoisthat/core.sock`, then `/tmp/whoisthat-<uid>/whoisthat/core.sock`), verifying mode `0600` and ownership.
* **Daemon Handshake**: Transmits an IPC `get-application-state` probe to verify the daemon is responsive. The reported `core_version`/`protocol_version` are shown in the report header but are not interpreted as a pass/fail gate.
* **Subscription URLs**: When the daemon is online, counts subscription groups that still use plain HTTP. Reports a warning with the count and a fix hint, a pass when every subscription group uses HTTPS, and an informational item when there are no subscription groups. Group names, URLs and tokens are never printed.
* **Systemd User Service**: Reports `systemctl --user is-active` / `is-enabled` for `whoisthat-core.service` as informational.
* **Legacy TCP Port**: If TCP is enabled, reports the configured `host:port`.

### DNS & Routing
* **DNS sink address**: Verifies that `198.18.0.53` / `fd00::53` are **not** assigned to any interface. If they are, kernel local delivery bypasses the TUN inbound and DNS hijack stops working.
* **FakeDNS pools**: Checks the TUN interface addresses against `198.19.0.0/16` and `fc00::/18`; an overlap means real traffic could collide with fake addresses.
* **DNS hijack rules**: Inspects the `ip whoisthat` / `ip6 whoisthat` nftables tables (or the iptables `WHOISTHAT_DNS_*` chains) and reports the active mode: Happ sink, legacy resolver, disabled in `include`, or TUN inactive.
* **DNS hijack mode / IPv6 DNS hijack**: In Happ mode, warns when the sink table still contains `masquerade` (legacy leftovers) or when the `ip6 whoisthat` table is missing.
* **DNS safety returns**: In Happ mode, verifies that the `mark 1` and sink return rules are present. Missing returns can loop Xray's direct DNS or capture split-excluded apps.
* **systemd-resolved**: If `resolvectl` is installed, verifies that the TUN interface points at the Happ sink. A missing or inactive systemd-resolved is informational, not a warning or failure — kernel DNAT still works.
* **Split-tunnel routing**: In `exclude` mode with TUN up, checks that `ip rule` still has `fwmark 1 -> table 100` and that Table 100 has a default route. A dropped route silently sends split apps through the tunnel.
* **Kill-switch firewall**: In any connection mode, checks that the rules are present when the switch is enabled, absent when it is disabled, and that the allowlist still contains the TUN interface, the DNS sink, and `mark 1`. Inspects both nftables and the legacy iptables chains.

::: tip Root permissions
Reading nftables/iptables state usually requires root. When `whoisthat doctor` runs unprivileged, firewall items are reported as `info` with the exact inspection command (`sudo nft list table ip whoisthat`) instead of failing.
:::

### Configuration & Storage
* **TUI Config**: Confirms `~/.config/whoisthat/config.toml` exists and echoes the active theme/test method. It does not re-parse the file (the TUI already does that with a backup/fallback on error).
* **Core Config**: Parses `~/.config/whoisthat/config.json` as JSON and reports the SOCKS/HTTP ports; invalid JSON is a warning because the core recreates defaults.
* **Encrypted DB**: Checks that `~/.local/share/whoisthat/db/` exists and inspects the key (`~/.config/whoisthat/db.key`, legacy `db/.key`): exactly 32 bytes and mode `0600`. The DB directory mode itself is not asserted.
* **Geo Assets**: Confirms `geoip.dat` and `geosite.dat` exist in `~/.config/whoisthat/geo/` and warns when `geoip.dat` is under 10 MiB. `geosite.dat` size is reported but not thresholded (the core's own floor is 1 MiB).

### Logs (`--logs`)
* **`core` / `tui` log**: path (primary or fallback), size, mode and age. A mode broader than `0600` is a warning with a `chmod 600` hint.
* **Backups**: `tui.log.1` size and mode; for the core, the number and total size of lumberjack's timestamped `core-…log` backups.
* **Recent errors**: up to five last `[ERRO]`/`[FATA]` lines from the last 256 KiB of each file, truncated for the report.
* **`core-crash.log`**: warns when the file is non-empty (a previous panic was recorded) and reports the `.1` backup if present. Inspect it before clearing with `whoisthat logs clear --source core --yes`.

This category is opt-in so the default report keeps its existing shape and item count.

---

## Machine-Readable JSON Output Format

When running `whoisthat doctor --json`:

```json
{
  "version": "0.21.0",
  "core_version": "0.7.0",
  "core_protocol_version": 6,
  "categories": [
    {
      "title": "Binaries & Runtimes",
      "items": [
        {
          "name": "whoisthat",
          "status": "pass",
          "message": "/usr/bin/whoisthat (v0.21.0)"
        },
        {
          "name": "whoisthat-core",
          "status": "pass",
          "message": "/usr/bin/whoisthat-core"
        },
        {
          "name": "xray-core",
          "status": "pass",
          "message": "~/.local/share/whoisthat/runtimes/xray/v26.11.9/xray (v26.11.9)"
        }
      ]
    },
    {
      "title": "Linux Capabilities & Kernel",
      "items": [
        {
          "name": "whoisthat-core caps",
          "status": "warn",
          "message": "missing required network capabilities for rootless TUN mode",
          "fix_hint": "sudo /usr/lib/whoisthat/authorize-core --add 1000"
        }
      ]
    }
  ],
  "summary": {
    "passed": 18,
    "warnings": 1,
    "failed": 0,
    "info": 2,
    "is_healthy": true
  }
}
```

`fix_hint` is omitted entirely when there is no suggested fix. `summary.is_healthy` is `true` when `failed == 0`.

---

## Fixing failures

`doctor` reports the problem and a short `fix_hint`; the symptom-to-fix matrix
and step-by-step remediation live in [Troubleshooting](/reference/troubleshooting).
This page owns the categories and the JSON schema, not the repair recipes.

## See also

- [Troubleshooting & FAQ](/reference/troubleshooting)
- [Configuration](/reference/configuration)
- [CLI Reference](/reference/cli)
