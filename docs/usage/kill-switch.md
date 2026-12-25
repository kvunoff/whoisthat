---
title: "Kill-Switch"
description: "Block non-VPN traffic when the connection drops, and understand enabled vs armed."
audience: "user"
type: "how-to"
---

# Kill-Switch

The **Kill-Switch** prevents accidental data and IP leaks by automatically
blocking all outbound network traffic if the VPN connection drops unexpectedly.
It works in both proxy and TUN mode.

The switch installs a dedicated `inet whoisthat_ks` nftables table (or
`WHOISTHAT_KS` chains on the iptables fallback). It does not append rules to
your existing firewall, so it does not conflict with `ufw`, `firewalld`, Docker,
or custom rules. The packet flow and allowlist are described in
[Networking internals](/architecture/networking#kill-switch).

## Enabled vs armed

`kill-switch-enabled` is the user's **intent**. The daemon reports the actual
kernel state separately:

- `kill_switch_armed: true` — the rules are installed and verified.
- `kill_switch_armed: false` — the switch is requested but the rules could not
  be installed or inspected. The TUI shows `Kill switch: ▲ on (not armed)` and
  `whoisthat doctor` reports it.

The block is installed at startup, when the switch is enabled while
disconnected, and refreshed before every Xray start. It survives disconnect, an
Xray crash, and an explicit `whoisthat core stop`; it is removed only by
`kill-switch=false`.

## Direct rules

A routing rule with `--outbound direct` is an exception, not part of the
tunnel: that destination is meant to keep leaving over the physical interface.
While the switch is armed those addresses would otherwise be dropped by the
catch-all, so they are resolved when the switch arms (through the system
resolver, so `/etc/hosts` wins over DNS), accepted above the drop, and pinned to
the physical gateway so they do not fall back into the TUN. The set is rebuilt
on every arm, and a routing edit re-arms it, so a rule added mid-session takes
effect on that reload.

The pinned Xray does not apply `sockopt.mark` to its freedom outbound, which is
why the switch accepts these destinations by address rather than relying on the
direct fwmark. That also means a domain rule opens only the addresses it
resolves to at arm time: a host behind a rotating CDN keeps only the addresses
it had then, and subdomains are not resolved separately. Re-arm after a
rotation, or list the addresses explicitly when it matters.

Two limits are deliberate. A name that does not resolve is skipped with a
warning, so the switch stays fail-closed for that destination instead of
failing to arm. An exception shorter than `/8` (v4) or `/16` (v6) is rejected
as too coarse to be meaningful, and the total is capped at 64 so a provider
list cannot add up to the same thing. Addresses already covered by one of the
interface's on-link routes, or that already have a route of their own, are left
alone: replacing them would cut the LAN off the wire or lose a user route. Only
the host routes this switch installs (tagged `proto 198`) are removed when it
disarms. In proxy mode there is no TUN default route to escape, so no pins are
installed.

Private LAN, link-local, and multicast destinations are already allowed by the
switch, so they keep working with or without a direct rule and are not pinned.
An exception is per address, not per rule: if a direct rule also matches a port
or protocol, the whole destination is accepted while the switch is armed,
because the firewall has no per-rule context.

## Kill-switch with Cloudflare WARP

When the optional [Cloudflare WARP overlay](/networking/warp) is enabled, the
kill-switch allowlist does **not** gain entries for the WARP endpoint IP (for
example `engage.cloudflareclient.com:2408`). WireGuard packets to Cloudflare
leave `warp-out` through `sockopt.dialerProxy` *inside* the VPN carrier tunnel —
they are encapsulated toward the VPN server IP, which the kill-switch already
allows, and Xray never opens a kernel socket to the WARP endpoint directly.
The WARP endpoint IP is also not added to `profileIPs` or direct-route pins.

Behavior with the switch armed:

- **Fail-closed connect**: a corrupted `warp.json`, failed strict endpoint DNS
  lookup, or WARP carrier/preflight error aborts `connect` (`connect-failed`).
  The kill-switch block is not removed during connect, and remains in place.
- **Unreachable WARP endpoint**: before publishing `connected`/`active: true`,
  the core probes the handshake with an HTTPS `warp=on` trace through the
  loopback `warp-probe-in` inbound forced to `warp-out`. On `connect`, a failed
  candidate is stopped and the next ingress candidate is tried; if all fail,
  `connect` fails closed (`connect-failed`) without `connected`/`active`. On a
  live reload, all-fail disconnects the session. No traffic leaks `direct`
  around the VPN or falls back to VPN-without-WARP; the firewall allowlist
  stays unchanged.
- **`include` incompatibility**: kill-switch remains incompatible with
  `split-tunnel: include` (see below) — WARP does not relax or change that rule.
  `exclude` apps continue to be allowed by their `fwmark 1`/direct exceptions
  and bypass both VPN and WARP.
- **`enable-tun-failed` vs `connect-failed`**: if enabling TUN with WARP fails
  *before* the Xray core swap (TUN setup or pre-reload validation), base Xray
  keeps running in proxy mode with WARP still active (`warp.active: true`) and
  the core broadcasts `enable-tun-failed`. If a reload already stopped the old
  core and the new Xray fails to start or fails its handshake probe, the session
  becomes `disconnected` with `warp.active: false` (and the kill-switch block
  stays up as usual).

Verification status: rule generation, `noKernelTun: true` config properties,
probe config validation/deadline/rotation/reload/port cleanup, production
`Connect`/`reload` IP wiring and fail-closed code paths are covered by
unit/config tests. Low-level TUN route and kill-switch allowlist isolation is
covered by the privileged netns integration test
(`TestNetnsWarpTunAndKillSwitchIsolation`).

Live handshake-probe rotation/reload/fail-closed runs and live WARP traffic on a
real carrier were manual verification; packet-capture leak checks with an
unreachable endpoint remain manual/future — see
[Cloudflare WARP Overlay](/networking/warp#verification-status).

## Include-mode incompatibility

Kill-Switch is **not compatible with `split-tunnel: include`**. Include mode
deliberately routes only the apps in the split slice through the VPN and lets
everything else use the physical interface; a system-wide kill-switch would
block exactly that "everything else". The core rejects enabling either feature
while the other is active and normalizes a hand-edited config to
`kill-switch: false`. The TUI also blocks both directions client-side with a
message: switching to `include` while the kill-switch is on, or enabling the
kill-switch while `include` is active, is rejected before sending the IPC
command; disable one first.

## Toggle in the TUI

1. Open Settings (<kbd>5</kbd>).
2. Open **Network → Leak protection → Kill Switch** and press <kbd>Enter</kbd> or
   <kbd>Space</kbd> to toggle `on` / `off`. You can also find it with
   <kbd>/</kbd>.

Enabling the Kill-Switch while connected arms the firewall immediately; there is
no need to reconnect.

## Toggle from the CLI

```bash
# Toggle Kill-Switch state
whoisthat settings toggle kill-switch
whoisthat -kt                       # legacy alias

# Explicitly enable / disable
whoisthat settings set kill-switch=true
whoisthat settings set kill-switch=false

# Force-disable when the firewall state cannot be verified
# (broken nft, lost capabilities): removes the rules best-effort
whoisthat settings set kill-switch=false --force

# Read the persisted intent and the actual kernel state
whoisthat settings get kill-switch
whoisthat settings get kill-switch-armed

# Legacy aliases
whoisthat --killswitch-on
whoisthat --killswitch-off
```

`settings set` validates the value before contacting the daemon and reports the
value the daemon actually ended up with. `kill-switch=true armed=false` means
the intent is stored but traffic is not currently protected; check `core.log`
and `whoisthat doctor`.

In the TUI, the same best-effort recovery is **Network → Leak protection →
Force remove kill-switch rules**: it asks for confirmation and sends the
equivalent `set-kill-switch` with `force: true`.

## Stopping the daemon

The rules deliberately survive `whoisthat core stop` and a systemd unit stop:
stopping the client must not silently expose the machine. Use
`whoisthat settings set kill-switch=false` before stopping, or remove the table
manually:

```bash
sudo nft delete table inet whoisthat_ks 2>/dev/null
```

The uninstaller removes it as part of `install.sh --uninstall`.

**Not covered:** only locally-generated traffic (`OUTPUT`) is filtered.
Forwarded traffic — Docker containers, virtual machines, NAT on this host — is
not blocked by the kill-switch.

## Self-healing and orphaned rules

If the machine loses power or reboots while the Kill-Switch is active, the
firewall block could persist and leave the internet disconnected. On every
startup the daemon checks whether another core is running. If not, it runs
`tunmode.ReconcileOrphanedRules()` to tear down lingering `whoisthat_*` tables,
then re-arms the kill-switch if `kill-switch-enabled` is still true.

Manual recovery, if ever needed:

```bash
whoisthat core restart
# or
sudo nft delete table inet whoisthat_ks 2>/dev/null
```

## See also

- [Split Tunneling](/usage/split-tunnel)
- [Settings Reference](/usage/settings)
- [Networking internals](/architecture/networking)
- [Cloudflare WARP Overlay](/networking/warp)
- [Troubleshooting & FAQ](/reference/troubleshooting)
