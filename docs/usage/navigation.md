---
title: "Navigation & Keybindings Cheat Sheet"
description: "Keyboard, mouse, and tab navigation in the WhoisThat TUI."
audience: "user"
type: "reference"
---

# Navigation & Keybindings Cheat Sheet

WhoisThat features a high-speed, keyboard-driven interface with vim-inspired
motions, modal switchers, and mouse support for lists, top-bar actions and the
Tab Switcher. For the full CLI surface see the [CLI Reference](/reference/cli).

## Global Navigation Keys

| Key | Alternative | Action |
| :---: | :---: | :--- |
| <kbd>[</kbd> / <kbd>]</kbd> | — | Switch to previous / next tab without popups |
| <kbd>1</kbd> – <kbd>5</kbd> | — | Jump directly to tab 1..5 |
| <kbd>Tab</kbd> | <kbd>BackTab</kbd> | Toggle focus between Tree and Details panels |
| <kbd>w</kbd> | — | Open compact **Tab Switcher** modal |
| <kbd>j</kbd> | <kbd>↓</kbd> | Move cursor down |
| <kbd>k</kbd> | <kbd>↑</kbd> | Move cursor up |
| <kbd>Ctrl+D</kbd> / <kbd>Ctrl+U</kbd> | <kbd>PgDn</kbd> / <kbd>PgUp</kbd> | Page down / page up (`Ctrl+D`/`Ctrl+U` in the Details and Logs panes, `PgDn`/`PgUp` in the profile tree) |
| <kbd>g</kbd> | — | Jump to the first item in the active view |
| <kbd>G</kbd> | — | Jump to the last item in the active view |
| <kbd>/</kbd> | — | Open live search / filter bar (filter by name, protocol, host, address) |
| <kbd>Esc</kbd> | — | Clear search, close modal popup, or return focus from Details to Tree |
| <kbd>v</kbd> | — | Toggle between TUN mode (system-wide) and Proxy mode |
| <kbd>d</kbd> | — | Disconnect active VPN session |
| <kbd>q</kbd> | — | **Detach** TUI (leaves VPN running in background) |
| <kbd>Q</kbd> | <kbd>Ctrl+C</kbd> | **Quit** completely (terminates VPN tunnel and exits daemon) |
| <kbd>?</kbd> | — | Open interactive help dialog |
| <kbd>u</kbd> / <kbd>Enter</kbd> | — | Update popup: copy the update command to the clipboard |
| <kbd>s</kbd> | — | Update popup: skip this version until the next release |

---

## Connection & Latency Testing

| Key | Context | Action |
| :---: | :--- | :--- |
| <kbd>c</kbd> / <kbd>Enter</kbd> | Profile Item | Connect to highlighted server profile |
| <kbd>d</kbd> | Any View | Disconnect active VPN session |
| <kbd>v</kbd> | Any View | Toggle between TUN mode (system-wide) and Proxy mode |
| <kbd>t</kbd> | Profiles Tab | **Test Focused**: Test highlighted profile or subscription group |
| <kbd>T</kbd> | Profiles Tab | **Test All**: queue every profile in the tree (deduplicated by group/profile ID) |
| <kbd>C</kbd> | Any View | **Cancel Tests**: drop queued tests; a sample already in flight finishes or times out |

---

## Profile & Group Management (Tab 1)

| Key | Context | Action |
| :---: | :--- | :--- |
| <kbd>Space</kbd> / <kbd>Enter</kbd> | Group Header | Fold or unfold subscription group (collapsible tree) |
| <kbd>h</kbd> / <kbd>←</kbd> | Group Header | Collapse group, or jump from child profile to parent group |
| <kbd>l</kbd> / <kbd>→</kbd> | Group Header | Expand group, or shift focus to the Details pane |
| <kbd>Tab</kbd> | Profiles View | **Switch Focus**: Toggle focus between Tree and Details pane |
| <kbd>J</kbd> / <kbd>Alt+↓</kbd> / <kbd>Shift+↓</kbd> | Profile / Group | **Move Down**: Reorder profile or group downwards (instant & persistent) |
| <kbd>K</kbd> / <kbd>Alt+↑</kbd> / <kbd>Shift+↑</kbd> | Profile / Group | **Move Up**: Reorder profile or group upwards (instant & persistent) |
| <kbd>A</kbd> / <kbd>n</kbd> | Profiles Tab | **Add Group**: Create a new group from a subscription URL (name comes from the provider or URL host) |
| <kbd>u</kbd> / <kbd>r</kbd> | Group (tree or Details) | **Update Subscription**: Fetch fresh profiles from subscription URL |
| <kbd>Ctrl+X</kbd> | Profile/Group Tree or Details | **Cancel Import**: Stop an active subscription import and keep the previous profile list. See [Profiles & Subscription Groups](/usage/profiles#large-subscriptions-and-imports). |
| <kbd>a</kbd> | Profiles Tab | **Import Profile**: imports clipboard text immediately when it contains a URI; otherwise opens the paste popup (`vless://`, `hysteria2://`, `trojan://`, etc.) |
| <kbd>e</kbd> | Profile / Group (tree or Details) | **Edit / Rename**: Modify group URL/name or rename selected profile |
| <kbd>x</kbd> | Profile (tree or Details) | **Delete Profile**: Delete selected server profile |
| <kbd>X</kbd> | Group (tree or Details) | **Delete Group**: Delete entire subscription group and all its profiles |
| <kbd>y</kbd> | Profile Item | **Copy URI**: Copy raw proxy URI to system clipboard |
| <kbd>Ctrl+V</kbd> | Input Popups | Paste text from system clipboard |

---

## Routing Tab Shortcuts (Tab 2)

| Key | Context | Action |
| :---: | :--- | :--- |
| <kbd>h</kbd> / <kbd>l</kbd> / <kbd>←</kbd> / <kbd>→</kbd> | Routing Tab | Switch pages: Global rules and per-group routing |
| <kbd>g</kbd> / <kbd>G</kbd> | Group Page | Toggle between Global and the group's custom rules |
| <kbd>H</kbd> | Routing Tab | Open **Happ Routing Profiles** modal (<kbd>Enter</kbd> activate, <kbd>o</kbd> deactivate, <kbd>d</kbd>/<kbd>x</kbd> delete, <kbd>m</kbd> cycle group routing mode) |
| <kbd>m</kbd> | Routing Tab | Cycle group routing mode (`auto` → `manual` → `subscription` → `auto`) |
| <kbd>i</kbd> | Routing Tab | Import Happ routing profile link (`happ://routing/...`) from clipboard |
| <kbd>p</kbd> / <kbd>P</kbd> | Routing Tab | Open the **Presets Catalog** (11 presets: Bypass Russia/LAN/China, Block Ads, Media, Telegram, AI, Socials, torrent block/direct, Steam) |
| <kbd>a</kbd> | Routing Tab | Add new manual routing rule |
| <kbd>Space</kbd> | Rule Item | **Toggle Rule**: Enable/disable rule with instant live hot-reload |
| <kbd>e</kbd> / <kbd>Enter</kbd> | Rule Item | Edit selected rule parameters |
| <kbd>x</kbd> / <kbd>Delete</kbd> | Rule Item | Delete selected routing rule |

---

## Settings Tab Shortcuts (Tab 5)

| Key | Context | Action |
| :---: | :--- | :--- |
| <kbd>j</kbd> / <kbd>k</kbd>, <kbd>↓</kbd> / <kbd>↑</kbd> | Tree / settings | Move the cursor in the focused panel |
| <kbd>Tab</kbd> / <kbd>BackTab</kbd> | Settings | Switch focus between the section tree and the settings panel |
| <kbd>Enter</kbd> / <kbd>Space</kbd> | Section | Expand or collapse the section |
| <kbd>Enter</kbd> / <kbd>Space</kbd> | Group | Open the group's settings in the right panel |
| <kbd>Enter</kbd> / <kbd>Space</kbd> | Setting | Toggle, cycle, open the text editor, or run the action |
| <kbd>i</kbd> | Setting | Open the scrollable **Setting Info** popup with the full description, current/default values, source, CLI key and caution note; scroll with <kbd>j</kbd>/<kbd>k</kbd> or <kbd>PgUp</kbd>/<kbd>PgDn</kbd>, close with <kbd>Esc</kbd>/<kbd>Enter</kbd>/<kbd>i</kbd> |
| <kbd>h</kbd> / <kbd>l</kbd>, <kbd>←</kbd> / <kbd>→</kbd> | Tree | Collapse / expand the highlighted section |
| <kbd>h</kbd> / <kbd>l</kbd>, <kbd>←</kbd> / <kbd>→</kbd> | Theme row | Cycle the palette backward / forward with live preview |
| <kbd>/</kbd> | Settings | Search all settings by name, section, group or CLI key (case/separator-insensitive); results show their path, <kbd>Enter</kbd> jumps to the match, <kbd>Esc</kbd> clears; clicking a result selects it |
| <kbd>Esc</kbd> | Settings | Return focus to the tree, or clear the search |

On terminals narrower than 80 columns the tree is hidden and the settings are
shown as one list; <kbd>Tab</kbd> does nothing there. The threshold matches the
compact width tier used by the rest of the TUI (`WidthTier::Compact`).

Settings popups and confirmations:

| Key | Context | Action |
| :---: | :--- | :--- |
| <kbd>j</kbd>/<kbd>k</kbd>, <kbd>↑</kbd>/<kbd>↓</kbd>, <kbd>Tab</kbd>/<kbd>BackTab</kbd> | Autostart picker | Move between `off` and detected backends |
| <kbd>Enter</kbd> | Autostart picker | Apply the highlighted choice |
| <kbd>Esc</kbd> / <kbd>q</kbd> | Autostart picker | Close without changes |
| <kbd>Enter</kbd> | Repair Settings | Restore `config.toml.bak` when available; damaged file is kept aside |
| <kbd>Esc</kbd> | Repair Settings | Continue with defaults; damaged file is kept aside |
| <kbd>Enter</kbd> / <kbd>Esc</kbd> | Reset HWID, Force remove kill-switch rules, Clear profile | Confirm / cancel |

---

## Tab Switching Shortcuts

| Shortcut | Destination Tab | Key Highlights |
| :---: | :--- | :--- |
| <kbd>[</kbd> / <kbd>]</kbd> | **Prev / Next** | Cycle tabs horizontally without modal interruptions |
| <kbd>1</kbd> | **Profiles** | Tree navigation, details panel, latency indicators |
| <kbd>2</kbd> | **Routing** | Rule editor, presets catalog, Happ profiles modal |
| <kbd>3</kbd> | **Traffic** | Real-time Braille bandwidth monitor (RX green, TX red) |
| <kbd>4</kbd> | **Logs** | Live core/TUI log tail (<kbd>s</kbd> switches source) with level filter (<kbd>f</kbd>), search (<kbd>/</kbd>) and clear (<kbd>c</kbd>) |
| <kbd>5</kbd> | **Settings** | Tree of sections on the left, settings on the right, global <kbd>/</kbd> search |

---

## Full Mouse Navigation

* **Click Profile / Group**: Selects and highlights the item.
* **Double Click Profile**: Connects immediately.
* **Double Click / Click Group Header**: Folds or unfolds the group tree.
* **Bottom Status Bar**: Clicking the `TUN`/mode area toggles TUN mode on or off.
* **Top Bar Right Side**: Opens the Tab Switcher; the far-right help and quit areas open Help or exit.
* **Settings**: Clicking a section or group selects it (groups also open their settings), clicking a setting row selects it, and clicking a search result selects that match without touching hidden panels. The mouse wheel moves the focused tree/settings list or search results.
* **Tab Switcher / Presets Modals**: Clickable list items. Other form popups are keyboard-only (Tab to move between fields).

When **Mouse support** is off (`mouse = false` in Settings), mouse capture is
disabled until the TUI is restarted; keyboard navigation is unchanged.

## See also

- [Profiles & Subscription Groups](/usage/profiles)
- [CLI Reference](/reference/cli)
- [Logs](/usage/logs)
- [Traffic Monitoring](/usage/traffic)
