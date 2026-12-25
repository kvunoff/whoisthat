---
title: "Memory Footprint"
description: "Measured RAM use of the TUI, core and Xray in idle, proxy and TUN modes."
audience: "operator"
type: "reference"
review_by: "2027-06-01"
---

# Memory Footprint

Use these numbers to size a VM, container or desktop session. They describe the
process working set measured with PSS, not a hard limit: the kernel, Xray
configuration and traffic pattern can move them. The numbers below include the
TUI only when the row explicitly says so; proxy and TUN rows include the core
and its Xray child.

## Measured footprint

Measurements were taken on x86_64 Linux in a container with the pinned Xray
runtime, local SOCKS5 upstream and HTTP traffic through the proxy. PSS was read
from `/proc/<pid>/smaps_rollup` for the process and its descendants, after a
warm-up. Values are rounded and should be treated as a baseline for comparison,
not a guarantee.

| Scenario | PSS |
| :--- | ---: |
| TUI, 500 profiles, 120×30 terminal | ≈ 6.6 MiB |
| TUI, 500 profiles, 240×65 terminal | ≈ 8.0 MiB |
| Core idle, no connection and no Xray | ≈ 22.7 MiB |
| Core + Xray, proxy traffic | ≈ 77 MiB |
| Core + Xray, TUN traffic | ≈ 69 MiB |
| Core + Xray, TUN traffic with `disable-transparent-huge-pages: true` | ≈ 59 MiB |

RSS was close to PSS in these runs. The TUI row is the client process alone; the
core is a separate process and is not counted there.

## What changes these numbers

- **Profiles and terminal size.** The TUI keeps the profile list, search state
  and rendering buffers. Only visible rows are materialized, so a taller
  terminal still needs more render space, but the cost no longer grows with the
  full profile count on every frame.
- **Proxy vs TUN.** Both rows include the Xray child. TUN adds the TUN device,
  policy routing, firewall rules and DNS state, while the core and Xray keep
  their heaps.
- **Traffic and routing.** A real provider can add routing profiles, geosite
  data, DNS servers and more Xray state. The measurements used a local upstream
  and simple routing; they are a lower bound for a complex provider setup.
- **`disable-transparent-huge-pages`.** The default is `false`, so WhoisThat
  does not change the host's THP policy. When `true`, the core and Xray inherit
  `THP_enabled=0`; in the TUN measurement that saved about 10 MiB. The gain is
  mostly in Xray, which starts after the process applies the setting. If the
  host already runs THP in `never` mode, the key has no effect. See
  [Configuration Files Reference](/reference/configuration) for the key and
  restart behavior.
- **Large subscriptions.** The 50k normal-URI test (btrfs, TUI attached, code
  before staged imports) measured the core at about 124 MiB and the TUI at about
  84 MiB; the full `application-state` was 15.5 MB. The TUI requests that full
  snapshot for its tree. Commands that do not need profile data request summary
  state (including `core status` and `core stop`); `profile list` pages profiles
  but still reads every selected profile, and `test-group` reads only the
  selected group.
  None of these run periodically; [IPC & Event Flow](/architecture/ipc-flow)
  describes when summary state is used. A staged import writes the new files to disk but
  still holds O(profiles) metadata in RAM; a URI import
  also holds the body string. JSON subscriptions are streamed one configuration
  at a time, so the peak holds one raw config plus indexes, not the full body.
  The exact import limits are in
  [Profiles & Subscription Groups](/usage/profiles#large-subscriptions-and-imports).
- **One core per host.** TUN, kill-switch and DNS are system-wide; starting a
  second core is refused by the host-wide lock. Two clients attach to the same
  core instead of doubling daemon memory.

### Large imports (test mode, no Xray)

These measurements use rootless Podman on overlayfs with `WHOISTHAT_TEST_MODE=1`,
no Xray/TUN, and no TUI. A fresh core handled each row:

| Scenario | Core PSS | Import | Full `application-state` |
| :--- | ---: | ---: | ---: |
| 50k normal URI profiles | 89.1 MiB | 1.30 s | 0.55 s |
| 20k fat JSON profiles, 16 KiB/config | 44.3 MiB | 4.08 s | 0.23 s |
| 50k fat JSON profiles, 16 KiB/config | 93.9 MiB | 10.51 s | 0.62 s |

The 50k fat row dropped to 75.6 MiB after 3 seconds, once the import had
finished and staging was released. Import and `application-state` times are wall
time, not CPU time. The environment differs from the btrfs/TUI rows above; do
not combine numbers across the two tables.

## Reducing memory

For a headless or low-memory host, use the CLI instead of the TUI:

```bash
whoisthat status --short
whoisthat core status
```

The TUI is only needed for interactive profile, routing and settings screens.
If you keep the TUI, the profile count and terminal height are the main
client-side variables.

To enable the THP control, use **Network → Interface → Disable THP**,
`whoisthat settings set disable-transparent-huge-pages=true`, or edit
`config.json`, then restart the core:

```json
{
  "disable-transparent-huge-pages": true
}
```

The setting is persisted immediately via `set-memory-settings` (or file edit)
but applied only at core startup; it is also exposed in Settings. Measure your
own traffic before enabling it on every host; disabling huge pages can cost TLB
performance on memory-bound workloads even when it saves RAM.

## See also

- [Profiles & Subscription Groups](/usage/profiles)
- [Configuration Files Reference](/reference/configuration)
- [Traffic Monitoring](/usage/traffic)
- [TUN Mode & Capabilities](/networking/tun-mode)
- [Go Core Daemon](/architecture/go-core)
