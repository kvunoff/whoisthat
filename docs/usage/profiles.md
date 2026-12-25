---
title: "Profiles & Subscription Groups"
description: "Manage subscription groups, profiles, metadata, and latency tests in the TUI."
audience: "user"
type: "how-to"
---

# Profiles & Subscription Groups

WhoisThat organizes VPN servers into a flexible hierarchical tree consisting of **Subscription Groups** and individual **Profiles**.

CLI equivalents:

```bash
whoisthat sub list
whoisthat sub refresh --all
whoisthat profile list
whoisthat profile rename 12:6 "Frankfurt"
whoisthat profile move 12:6 --to Personal
```

---

## Group Operations

Groups allow you to categorize profiles (e.g. by provider, protocol, or geographic location) and associate subscription update URLs.

| Action | Shortcut | Description |
| :--- | :---: | :--- |
| **Add Group** | <kbd>A</kbd> / <kbd>n</kbd> | Opens a modal asking only for the subscription URL. The group name comes from the provider (`profile-title` response header) or, if absent, from the URL host. |
| **Edit Group** | <kbd>e</kbd> | Edit group name, subscription URL, auto-update toggle and manual interval. Updating the URL automatically triggers an immediate profile fetch! |
| **Reset Group Name** | <kbd>Ctrl+R</kbd> (in Edit Group) | Restores the provider's name. Manual renames are never overwritten by subscription refreshes. |
| **Delete Group** | <kbd>X</kbd> | Prompts confirmation to delete the entire group and all contained profiles. |
| **Refresh Group** | <kbd>u</kbd> / <kbd>r</kbd> | Fetches the latest server list from the subscription provider, updating metadata and profiles. |
| **Cancel Import** | <kbd>Ctrl+X</kbd> | Stops an active subscription import and keeps the previous profile list. |
| **Move Group** | <kbd>J</kbd> / <kbd>K</kbd> | Move group up or down in the tree. Order is saved persistently to disk. |
| **Fold / Unfold** | <kbd>Space</kbd> / <kbd>Enter</kbd> | Toggle collapsing or expanding the group tree node (<kbd>h</kbd> to collapse, <kbd>l</kbd> to expand). |

---

## Subscription Metadata

When a subscription URL is fetched, the core daemon inspects HTTP response headers (`subscription-userinfo`, `profile-title`, `profile-update-interval`):

```text
upload=1048576; download=52428800; total=107374182400; expire=1720000000
```

The group is named after the provider's `profile-title` header (both plain and `base64:` values are supported) and falls back to the subscription URL host when the header is missing. Renaming the group manually pins your name; use <kbd>Ctrl+R</kbd> in the Edit Group modal to go back to the provider name.

### Automatic subscription refresh

The core reads the standard `profile-update-interval` response header (hours) and also accepts a `#profile-update-interval: N` directive in the body (plain or base64). Auto-update is enabled by default for every group. The Edit Group modal (<kbd>e</kbd>) exposes:

* **Auto-update** — on/off per subscription.
* **Interval, hours** — optional manual override; blank means "use the provider value". Enter `0` or clear the field to remove the override.

A manual value always wins over the provider value. If the provider stops sending the header, the stored interval is cleared and the schedule waits for a manual value.

The daemon checks subscriptions every 10 minutes. On startup, after autoconnect, it performs one probe for groups whose interval is not known yet, so missed updates after a long shutdown are picked up automatically. Background refreshes download and store new profiles but do not run latency tests or reconfigure a live DNS/routing/TUN session; the new configuration applies on the next connect or a manual refresh (<kbd>u</kbd>). A failed background refresh keeps the old profiles and retries with exponential backoff (30m → 1h → 2h → 4h → 6h).

When the provider supports `ETag` or `Last-Modified`, the daemon asks conditionally. A `304 Not Modified` response refreshes `subscription-userinfo`, `profile-title` and `profile-update-interval` (when present) plus the last-checked timestamp, but leaves the profile list alone. **Last Updated** tracks the last profile merge, not the last check, so a 304 does not move it. Changing the subscription URL clears the stored validators. For the JSON endpoint's 304 behavior, see [JSON Subscriptions](/networking/json-subscriptions#delivery).

The Details panel dynamically displays:
* **Used Bandwidth**: Total data consumed (Upload + Download) formatted in human-readable units (e.g., `51.0 MB`).
* **Data Limit**: Total quota allocated to the account (e.g., `100.0 GB`).
* **Expiration Date**: Calendar timestamp when the subscription expires.
* **Last Updated**: Relative timestamp since the last successful sync.
* **Auto-update**: Whether the background refresh is on, and whether the interval came from the provider or a manual override.

---

## Subscription transport

Subscription URLs are credentials: providers often put the access token in the
path, so every request must stay on HTTPS. The core accepts only public
`https://` URLs. Plain `http://` and every loopback host — HTTP or HTTPS — are
rejected outside the automated test mode, including URLs arriving through a
[deep link](/integrations/deeplinks). A rejected `add-group` creates no group,
and a rejected `update-group` leaves the name, URL and profiles untouched.

When a provider redirects, every hop must also be HTTPS. The core never sends a
`Referer` on a redirect, and when the hostname changes it drops the HWID and
device headers (`x-hwid`, `x-device-os`, `x-ver-os`, `x-device-model`) plus
`If-None-Match`/`If-Modified-Since`; the `user-agent` is kept because providers
use it to select the subscription format. A subdomain counts as a different
host. If a provider redirects to a CDN that requires HWID, use the final URL
directly. See [HWID & Device Fingerprinting](/integrations/hwid) and
[Security & Cryptography](/architecture/security).

Groups created before this rule keep their profiles. Their refresh fails fast
with a clear error instead of hanging or sending the token in cleartext; renaming
the group, or changing only its auto-update interval, still works. Open the Edit
Group modal (<kbd>e</kbd>) or run `whoisthat sub url <group> --set https://…` to
move the group to HTTPS. If the provider does not offer HTTPS, the subscription
cannot be refreshed; rotate the token because it may have been exposed.

---

## Profile Operations

| Action | Shortcut | Description |
| :--- | :---: | :--- |
| **Import Profile** | <kbd>a</kbd> | Paste one or more proxy URIs (`vless://`, `vmess://`, `trojan://`, `ss://`, `socks://`, `hysteria2://`, `hy2://`). |
| **Switch Focus** | <kbd>Tab</kbd> | Toggle focus between Profile Tree and Server Details pane. |
| **Rename Profile** | <kbd>e</kbd> | Rename selected profile alias. |
| **Copy URI** | <kbd>y</kbd> | Copies the selected profile's raw URI to the system clipboard (Wayland / X11). |
| **Delete Profile** | <kbd>x</kbd> | Delete the selected profile. |
| **Reorder Profile** | <kbd>J</kbd> / <kbd>K</kbd> | Move profile up or down within its group (<kbd>Alt+↓</kbd> / <kbd>Alt+↑</kbd>). |
| **Page Scroll** | <kbd>Ctrl+D</kbd> / <kbd>Ctrl+U</kbd> | Fast half-page scroll down / up through long server lists. |

### Profile order

By default a subscription group keeps the provider's order — the order of the
servers in the subscription response. A refresh adopts that order as delivered;
the active profile stays at its provider position and is not moved to the top.
If the provider removes the active profile, it is kept in the list so the live
connection survives: at the end by default, or at its previous position in a
user-ordered group.

Manual reordering (<kbd>J</kbd>/<kbd>K</kbd> or `whoisthat profile reorder`) marks
the group as user-ordered (`profile_order_custom`). Later refreshes keep the
relative order of servers that still exist and place new servers at their
provider position: leading entries at the front, middle entries after their
provider predecessor, trailing entries at the end. The order is stored in the
encrypted group configuration, so it survives refreshes, core restarts and
snapshots.

---

## Large subscriptions and imports

A non-JSON subscription body may be up to 64 MiB. A larger body is rejected
with an explicit error; the previous profile list is left untouched, and the
warning does not include the subscription URL or its token.

JSON subscriptions are streamed one configuration at a time. The import accepts
up to 2 GiB of decoded body, 50,000 profiles and 4 MiB per profile. A single
config larger than 4 MiB is skipped with a warning; a config that cannot be
parsed is skipped and logged at `debug`. Exceeding the 2 GiB or 50,000-profile
limit on the final URL aborts the import. If the `/json` endpoint fails, returns
no usable profiles, or hits a limit, the core retries the main subscription URL
before giving up. The previous group stays readable until the staged directory
is swapped in, and the active profile and connection survive a refresh when the
profile is still present.

Profile imports are staged: the new profile files, Xray configs and group config
are written to a temporary directory, synced once, and swapped with the live
group atomically. On a typical btrfs system, 50,000 normal URI profiles import
in seconds. Streaming a fat JSON subscription keeps only one raw config in
memory; disk use is still the provider's profile size.

Each refresh has an overall 10-minute download budget and aborts after 60
seconds without data. A timed-out refresh keeps the previous profiles and lets
later refreshes and restore proceed. The budget starts after the core acquires
the subscription lock, so a manual refresh can wait for refreshes already
queued ahead of it.

The TUI requests the full profile list because it renders the tree. Commands
that do not need profile data — `status`, `sub list`, `sub show` and `route list`
— request a lighter summary. `profile list` pages profiles, but still reads
every selected profile. Commands that need a specific profile, such as
`profile show` or `test`, request the full list. The flow is described in
[IPC & Event Flow](/architecture/ipc-flow), the exact contract in
[IPC & Wire Protocol](/reference/protocol); a full TUI snapshot on a
50,000-profile group costs about a second of wall time. See
[Data & Encryption](/architecture/data-and-encryption) for the storage internals
and [Memory Footprint](/reference/memory) for measured values and their
environments.

`whoisthat sub refresh` prints progress phases and byte/profile counters to
stderr; `--quiet` suppresses them. `--json` keeps stdout clean because progress
stays on stderr. For URI subscriptions the byte/profile counters can stay at
zero; the phases still show progress. The TUI shows the same progress in the
status line. Background refreshes do not emit progress unless a client opts in.

`whoisthat sub cancel <group>` sends a cancellation request and exits; it does
not wait for the import to unwind. The active `sub refresh` ends with
`cancelled: true` and the previous profile list. In the TUI, <kbd>Ctrl+X</kbd>
does the same.

## Latency Testing Engine

WhoisThat includes a high-precision multi-sample latency testing subsystem:

### Test Controls
* <kbd>t</kbd>: **Test Focused** — Tests only the selected profile, or all profiles within the selected group (using the optimized `test-group` command).
* <kbd>T</kbd>: **Scan All** — Queues every profile across all groups (the focused profile/group first), deduplicated by group/profile ID.
* <kbd>C</kbd>: **Cancel Tests** — Drops queued tests via the internal epoch counter. A test already in flight finishes its current sample or times out; it is not killed mid-connection.

### How results are measured

Tests simulate real traffic rather than ICMP. The median round-trip time is shown
in the tree; jitter and loss are shown in the details pane. Method, sample count,
concurrency, timeout and endpoint are configured in Settings. With **Auto-test on
refresh** enabled, refreshing a group schedules tests for the imported profiles;
groups larger than 50 profiles are skipped.

The test pipeline, methods and warning throttling are described in
[Testing](/developers/testing#latency-tester-internals).

## See also

- [JSON Subscriptions](/networking/json-subscriptions)
- [IPC & Wire Protocol](/reference/protocol)
- [Maintenance, Upgrading & Recovery](/guide/maintenance)
- [Memory Footprint](/reference/memory)
- [Troubleshooting & FAQ](/reference/troubleshooting)
