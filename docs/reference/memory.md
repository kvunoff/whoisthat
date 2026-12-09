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
- **Large subscriptions.** In the 50k normal-URI test (test mode, no Xray) the
  core was about 124 MiB and the TUI about 84 MiB; `application-state` was
  15.5 MB. A staged import adds one copy of the profile metadata and body
  buffers. JSON subscriptions are streamed one configuration at a time, so the
  peak holds one raw config plus indexes, not the full 2 GiB body.
- **One core per host.** TUN, kill-switch and DNS are system-wide; starting a
  second core is refused by the host-wide lock. Two clients attach to the same
  core instead of doubling daemon memory.

## Reducing memory

For a headless or low-memory host, use the CLI instead of the TUI:

```bash
whoisthat status --short
whoisthat core status
```

The TUI is only needed for interactive profile, routing and settings screens.
If you keep the TUI, the profile count and terminal height are the main
client-side variables.

To enable the THP control, add the key to the core's `config.json` and restart
the core:

```json
{
  "disable-transparent-huge-pages": true
}
```

The setting is file-only: there is no IPC command or Settings row. Measure your
own traffic before enabling it on every host; disabling huge pages can cost TLB
performance on memory-bound workloads even when it saves RAM.

## See also

- [Configuration Files Reference](/reference/configuration)
- [Traffic Monitoring](/usage/traffic)
- [TUN Mode & Capabilities](/networking/tun-mode)
- [Go Core Daemon](/architecture/go-core)
