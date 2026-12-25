use std::collections::HashSet;

use ratatui::{
    Frame,
    layout::{Alignment, Constraint, Layout, Rect},
    style::{Modifier, Style},
    text::{Line, Span},
    widgets::{Block, BorderType, Borders, List, ListItem, ListState, Paragraph},
};

use crate::settings::registry::{self, GroupId, Kind, SectionId, SettingsId};
use crate::ui::App;
use crate::ui::layout::WidthTier;

use super::theme::*;

/// Fixed settings footer height so notes can wrap and mouse geometry stays shared.
pub const SETTINGS_FOOTER_H: u16 = 3;

/// Geometry shared by the renderer and the mouse handler. A local calculation
/// in either place would make clicks land on the wrong row.
#[derive(Debug, Clone, Copy)]
pub struct SettingsLayout {
    pub tree: Rect,
    pub items: Rect,
    pub compact: bool,
}

pub struct SettingsView<'a> {
    pub values: &'a [String],
    pub custom_values: &'a [bool],
    pub modified_values: &'a [bool],
    pub focused_tree: bool,
    pub focused_items: bool,
    pub search_query: Option<&'a str>,
    pub width_tier: WidthTier,
}

/// Single compact-mode threshold shared by rendering, input handling and docs:
/// the two-panel layout only fits from 80 columns.
pub fn settings_is_compact(width: u16, width_tier: WidthTier) -> bool {
    width < 80 || width_tier == WidthTier::Compact
}

pub fn settings_layout(area: Rect, width_tier: WidthTier) -> SettingsLayout {
    if settings_is_compact(area.width, width_tier) {
        return SettingsLayout {
            tree: Rect::default(),
            items: area,
            compact: true,
        };
    }
    let parts = Layout::horizontal([Constraint::Length(24), Constraint::Min(0)]).split(area);
    SettingsLayout {
        tree: parts[0],
        items: parts[1],
        compact: false,
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum SettingsTreeRow {
    Section(SectionId),
    Group(SectionId, GroupId),
}

pub fn visible_rows(expanded: &HashSet<SectionId>) -> Vec<SettingsTreeRow> {
    let mut rows = Vec::new();
    for section in registry::sections() {
        rows.push(SettingsTreeRow::Section(section.id));
        if expanded.contains(&section.id) {
            for group in registry::groups(section.id) {
                rows.push(SettingsTreeRow::Group(section.id, group.id));
            }
        }
    }
    rows
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum ItemRow {
    SubHeader(&'static str),
    Item(SettingsId),
}

/// Rows of the right panel. Shared with the mouse handler so clicks and the
/// renderer never disagree about subheader positions.
pub fn item_rows(section: SectionId, group: GroupId) -> Vec<ItemRow> {
    let mut rows = Vec::new();
    for (i, def) in registry::items(section, group).enumerate() {
        if group == GroupId::AntiDpiMasks && (i == 0 || i == 4) {
            rows.push(ItemRow::SubHeader(if i == 0 {
                "Fragment"
            } else {
                "Noise"
            }));
        }
        rows.push(ItemRow::Item(def.id));
    }
    rows
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum CompactRow {
    Section(&'static str),
    Group(&'static str),
    Item(SettingsId),
}

/// Rows of the single-list Compact layout. Also shared with the mouse handler.
pub fn compact_rows() -> Vec<CompactRow> {
    let mut rows = Vec::new();
    let mut last_section: Option<SectionId> = None;
    let mut last_group: Option<GroupId> = None;
    for def in registry::all() {
        if last_section != Some(def.section) {
            let title = registry::sections()
                .iter()
                .find(|s| s.id == def.section)
                .map(|s| s.title)
                .unwrap_or("");
            rows.push(CompactRow::Section(title));
            last_section = Some(def.section);
            last_group = None;
        }
        if last_group != Some(def.group) {
            let title = registry::groups(def.section)
                .iter()
                .find(|g| g.id == def.group)
                .map(|g| g.title)
                .unwrap_or("");
            rows.push(CompactRow::Group(title));
            last_group = Some(def.group);
        }
        rows.push(CompactRow::Item(def.id));
    }
    rows
}

#[derive(Debug, Clone)]
pub struct SettingsState {
    pub tree_cursor: usize,
    pub tree_scroll: usize,
    pub expanded: HashSet<SectionId>,
    pub section: SectionId,
    pub group: GroupId,
    pub item_cursor: usize,
    pub item_scroll: usize,
    pub compact_cursor: usize,
    pub search_cursor: usize,
}

impl SettingsState {
    pub fn new() -> Self {
        let first = registry::sections().first().copied().expect("sections");
        let group = registry::groups(first.id)
            .first()
            .copied()
            .expect("first group")
            .id;
        let expanded: HashSet<SectionId> = registry::sections().iter().map(|s| s.id).collect();
        Self {
            tree_cursor: 1,
            tree_scroll: 0,
            expanded,
            section: first.id,
            group,
            item_cursor: 0,
            item_scroll: 0,
            compact_cursor: 0,
            search_cursor: 0,
        }
    }

    /// Restore the last visited section/group and expanded sections. Unknown
    /// values are ignored; the selected group is always kept visible.
    pub fn restore(&mut self, section: &str, group: &str, expanded: &[String]) {
        if let Some(sec) = SectionId::parse(section)
            && let Some(grp) = GroupId::parse(group)
            && registry::groups(sec).iter().any(|g| g.id == grp)
        {
            self.section = sec;
            self.group = grp;
            self.item_cursor = 0;
            self.item_scroll = 0;
            self.compact_cursor = registry::all()
                .position(|d| d.section == sec && d.group == grp)
                .unwrap_or(0);
            self.expanded.insert(sec);
        }
        let saved: HashSet<SectionId> = expanded
            .iter()
            .filter_map(|s| SectionId::parse(s))
            .collect();
        if !saved.is_empty() {
            self.expanded = saved;
            self.expanded.insert(self.section);
        }
        self.sync_tree_cursor_to_selection();
    }

    pub fn tree_rows(&self) -> Vec<SettingsTreeRow> {
        visible_rows(&self.expanded)
    }

    pub fn tree_down(&mut self) {
        let max = self.tree_rows().len().saturating_sub(1);
        if self.tree_cursor < max {
            self.tree_cursor += 1;
        }
    }

    pub fn tree_up(&mut self) {
        self.tree_cursor = self.tree_cursor.saturating_sub(1);
    }

    /// `Enter` on a section toggles it; `Enter` on a group selects it.
    pub fn activate_tree(&mut self) {
        let Some(row) = self.tree_rows().get(self.tree_cursor).copied() else {
            return;
        };
        match row {
            SettingsTreeRow::Section(id) => {
                if !self.expanded.remove(&id) {
                    self.expanded.insert(id);
                }
            }
            SettingsTreeRow::Group(section, group) => {
                self.section = section;
                self.group = group;
                self.item_cursor = 0;
                self.item_scroll = 0;
                self.sync_tree_cursor_to_selection();
            }
        }
    }

    pub fn collapse_or_expand(&mut self, expand: bool) {
        let Some(row) = self.tree_rows().get(self.tree_cursor).copied() else {
            return;
        };
        if let SettingsTreeRow::Section(id) = row {
            if expand {
                self.expanded.insert(id);
            } else {
                self.expanded.remove(&id);
            }
        }
    }

    fn sync_tree_cursor_to_selection(&mut self) {
        let rows = self.tree_rows();
        if let Some(i) = rows
            .iter()
            .position(|r| *r == SettingsTreeRow::Group(self.section, self.group))
        {
            self.tree_cursor = i;
        }
    }

    pub fn item_down(&mut self, compact: bool) {
        if compact {
            self.compact_cursor = (self.compact_cursor + 1).min(registry::all().count() - 1);
            return;
        }
        let max = registry::items(self.section, self.group)
            .count()
            .saturating_sub(1);
        if self.item_cursor < max {
            self.item_cursor += 1;
        }
    }

    pub fn item_up(&mut self, compact: bool) {
        if compact {
            self.compact_cursor = self.compact_cursor.saturating_sub(1);
            return;
        }
        self.item_cursor = self.item_cursor.saturating_sub(1);
    }

    pub fn current_id(&self, compact: bool) -> SettingsId {
        if compact {
            return id_at(self.compact_cursor);
        }
        registry::items(self.section, self.group)
            .nth(self.item_cursor)
            .map(|d| d.id)
            .unwrap_or(SettingsId::Autoconnect)
    }

    pub fn search_matches(&self, query: &str) -> Vec<SettingsId> {
        let needle = normalize_search(query);
        registry::all()
            .filter(|d| {
                let section = registry::sections()
                    .iter()
                    .find(|s| s.id == d.section)
                    .map(|s| s.title)
                    .unwrap_or("");
                let group = registry::groups(d.section)
                    .iter()
                    .find(|g| g.id == d.group)
                    .map(|g| g.title)
                    .unwrap_or("");
                normalize_search(&format!(
                    "{} {} {} {} {}",
                    d.label, section, group, d.cli_key, d.description
                ))
                .contains(&needle)
            })
            .map(|d| d.id)
            .collect()
    }

    pub fn clamp_search_cursor(&mut self, len: usize) {
        self.search_cursor = self.search_cursor.min(len.saturating_sub(1));
    }

    pub fn apply_search_result(&mut self, id: SettingsId) {
        let def = registry::by_id(id);
        self.expanded.insert(def.section);
        self.section = def.section;
        self.group = def.group;
        self.item_cursor = registry::items(def.section, def.group)
            .position(|d| d.id == id)
            .unwrap_or(0);
        self.compact_cursor = registry::all().position(|d| d.id == id).unwrap_or(0);
        self.item_scroll = 0;
        self.sync_tree_cursor_to_selection();
    }
}

pub fn id_at(cursor: usize) -> SettingsId {
    registry::all()
        .nth(cursor)
        .map(|d| d.id)
        .unwrap_or(SettingsId::Autoconnect)
}

pub fn value_index(id: SettingsId) -> usize {
    registry::all()
        .position(|d| d.id == id)
        .expect("every id is in the registry")
}

/// Search ignores case and separators so `killswitch` finds `Kill Switch`.
fn normalize_search(value: &str) -> String {
    value
        .chars()
        .filter(|c| c.is_alphanumeric())
        .flat_map(char::to_lowercase)
        .collect()
}

fn section_title(id: SectionId) -> &'static str {
    registry::sections()
        .iter()
        .find(|s| s.id == id)
        .map(|s| s.title)
        .unwrap_or("")
}

fn group_title(section: SectionId, id: GroupId) -> &'static str {
    registry::groups(section)
        .iter()
        .find(|g| g.id == id)
        .map(|g| g.title)
        .unwrap_or("")
}

fn search_path(id: SettingsId) -> String {
    let def = registry::by_id(id);
    format!(
        "{} / {}",
        section_title(def.section),
        group_title(def.section, def.group)
    )
}

/// Raw (CLI/config representation) value for comparing with the static default.
pub fn raw_value_for(id: SettingsId, app: &App) -> Option<String> {
    let b = |v: bool| v.to_string();
    Some(match id {
        SettingsId::Autoconnect => b(app.autoconnect_enabled),
        SettingsId::AutoconnectMode => app.autoconnect_mode.clone(),
        SettingsId::Theme => crate::ui::theme::current_theme().id.to_string(),
        SettingsId::ShowIp => b(app.show_ip),
        SettingsId::IpLookup => app.ip_lookup.clone(),
        SettingsId::IpProvider => app.ip_provider.clone(),
        SettingsId::VerboseTuiLog => b(app.log_enabled),
        SettingsId::LogLevel => app.log_level.clone(),
        SettingsId::TunName => app.tun_name.clone(),
        SettingsId::KillSwitch => b(app.kill_switch_enabled),
        SettingsId::SplitTunnel => app.split_tunnel.clone(),
        SettingsId::TestMethod => app.test_method.clone(),
        SettingsId::TestSamples => app.test_config.samples_per_test.to_string(),
        SettingsId::TestConcurrency => app.test_config.concurrency.to_string(),
        SettingsId::TestTimeout => app.test_config.timeout_seconds.to_string(),
        SettingsId::TestEndpoint => app.test_config.test_endpoint.clone(),
        SettingsId::AutoTestOnRefresh => b(app.test_config.auto_test_on_subscribe),
        SettingsId::HwidEnabled => app.hwid_info.as_ref().map(|h| b(h.enabled))?,
        SettingsId::UserAgent => app.hwid_info.as_ref().map(|h| h.user_agent.clone())?,
        SettingsId::CheckUpdates => b(app.check_updates),
        SettingsId::Terminal => app.terminal.clone(),
        SettingsId::CoreLogLevel => app.core_log_level.clone(),
        SettingsId::StartupTab => app.startup_tab.clone(),
        SettingsId::Symbols => app.symbols.clone(),
        SettingsId::Mouse => b(app.mouse_enabled),
        SettingsId::TrafficUnits => app.traffic_units.clone(),
        SettingsId::TrafficWindow => app.traffic_window_secs.to_string(),
        SettingsId::LogsDefaultLevel => app.logs_default_level.clone(),
        SettingsId::LogsDefaultSource => app.logs_default_source.clone(),
        SettingsId::LogsAutoScroll => b(app.logs_autoscroll),
        SettingsId::FragmentEnabled => b(app.anti_dpi.as_ref()?.fragment.enabled),
        SettingsId::FragmentPackets => app.anti_dpi.as_ref()?.fragment.packets.clone(),
        SettingsId::FragmentLength => app.anti_dpi.as_ref()?.fragment.length.clone(),
        SettingsId::FragmentInterval => app.anti_dpi.as_ref()?.fragment.interval.clone(),
        SettingsId::NoiseEnabled => b(app.anti_dpi.as_ref()?.noise.enabled),
        SettingsId::NoiseType => app.anti_dpi.as_ref()?.noise.noise_type.clone(),
        SettingsId::NoisePacket => app.anti_dpi.as_ref()?.noise.packet.clone(),
        SettingsId::NoiseDelay => app.anti_dpi.as_ref()?.noise.delay.clone(),
        SettingsId::TunMtu => app.network_settings.as_ref()?.tun_mtu.to_string(),
        SettingsId::SocksPort => {
            if !app.proxy_ports_supported {
                return None;
            }
            app.proxy_ports.as_ref()?.socks_port.to_string()
        }
        SettingsId::HttpPort => {
            if !app.proxy_ports_supported {
                return None;
            }
            app.proxy_ports.as_ref()?.http_port.to_string()
        }
        SettingsId::DisableThp => b(app.memory_settings.as_ref()?.disable_transparent_huge_pages),
        SettingsId::DnsServers => app.network_settings.as_ref()?.dns_servers.join(","),
        SettingsId::Warp => {
            let w = app.warp.as_ref()?;
            if !w.error.is_empty() {
                return None;
            }
            b(w.enabled)
        }
        _ => return None,
    })
}

/// True when the current value differs from the registry default.
pub fn is_modified(id: SettingsId, app: &App) -> bool {
    let def = registry::by_id(id);
    match (def.default_value, raw_value_for(id, app)) {
        (Some(default), Some(value)) => value != default,
        _ => false,
    }
}

/// True when a Cycle row holds a value outside the TUI presets (set via
/// CLI/config). TUI intentionally cycles presets only; warn before overwrite.
pub fn custom_cycle_value(id: SettingsId, app: &App) -> bool {
    let def = registry::by_id(id);
    if def.kind != Kind::Cycle || def.options.is_empty() {
        return false;
    }
    let Some(raw) = raw_value_for(id, app) else {
        return false;
    };
    if id == SettingsId::IpProvider {
        return !crate::net_info::is_supported_provider(&app.ip_lookup, &raw);
    }
    if id == SettingsId::IpLookup {
        return !crate::net_info::is_supported_lookup(&raw);
    }
    if id == SettingsId::CoreLogLevel && raw.is_empty() {
        return false;
    }
    let value = match id {
        // Registry options store the friendly preset label; raw values are URLs.
        SettingsId::TestEndpoint => match raw.as_str() {
            "https://cp.cloudflare.com/generate_204" => "cloudflare".to_string(),
            "https://www.gstatic.com/generate_204" => "gstatic".to_string(),
            "https://www.bing.com/" => "bing".to_string(),
            _ => raw,
        },
        _ => raw,
    };
    !def.options.contains(&value.as_str())
}

fn label_width<'a>(labels: impl Iterator<Item = &'a str>, available: u16) -> usize {
    let max = available.saturating_sub(10).clamp(12, 32) as usize;
    labels
        .map(|label| label.chars().count())
        .max()
        .unwrap_or(16)
        .clamp(12, max)
}

fn fit_label(label: &str, width: usize) -> String {
    let count = label.chars().count();
    if count < width {
        let mut padded = label.to_string();
        padded.extend(std::iter::repeat_n(' ', width - count));
        padded
    } else if count == width {
        label.to_string()
    } else {
        let mut truncated: String = label.chars().take(width.saturating_sub(1)).collect();
        truncated.push('…');
        truncated
    }
}

/// Human-readable label for a split-tunnel mode value.
pub fn split_tunnel_label(mode: &str) -> &'static str {
    match mode {
        "exclude" => "exclude (apps bypass)",
        "include" => "include (only apps)",
        _ => "off",
    }
}

/// The next split-tunnel mode when the setting is cycled.
pub fn next_split_tunnel_mode(mode: &str) -> &'static str {
    match mode {
        "off" => "exclude",
        "exclude" => "include",
        _ => "off",
    }
}

/// Rendered value for one row. Values live here, not in the registry: the
/// registry must not depend on `ui::App`.
pub fn value_for(id: SettingsId, app: &App) -> String {
    let on_off = |on: bool| if on { "● on" } else { "○ off" }.to_string();
    let unsupported = || "unsupported (core)".to_string();
    match id {
        SettingsId::Autoconnect => on_off(app.autoconnect_enabled),
        SettingsId::AutoconnectMode => app.autoconnect_mode.clone(),
        SettingsId::Autostart => {
            if !app.autostart_available {
                "unavailable".into()
            } else if app.autostart_enabled {
                format!("● {}", app.autostart_backend.as_deref().unwrap_or("off"))
            } else {
                "○ off".into()
            }
        }
        SettingsId::Theme => crate::ui::theme::current_theme().name.to_string(),
        SettingsId::ShowIp => on_off(app.show_ip),
        SettingsId::IpLookup => app.ip_lookup.clone(),
        SettingsId::IpProvider => app.ip_provider.clone(),
        SettingsId::VerboseTuiLog => on_off(app.log_enabled),
        SettingsId::LogLevel => app.log_level.clone(),
        SettingsId::TunName => app.tun_name.clone(),
        SettingsId::KillSwitch => {
            if app.kill_switch_enabled {
                if app.kill_switch_armed {
                    "● on".into()
                } else {
                    "▲ on (not armed)".into()
                }
            } else {
                "○ off".into()
            }
        }
        SettingsId::SplitTunnel => split_tunnel_label(&app.split_tunnel).to_string(),
        SettingsId::TestMethod => app.test_method.clone(),
        SettingsId::TestSamples => app.test_config.samples_per_test.to_string(),
        SettingsId::TestConcurrency => app.test_config.concurrency.to_string(),
        SettingsId::TestTimeout => format!("{}s", app.test_config.timeout_seconds),
        SettingsId::TestEndpoint => match app.test_config.test_endpoint.as_str() {
            "https://cp.cloudflare.com/generate_204" => "cloudflare".into(),
            "https://www.gstatic.com/generate_204" => "gstatic".into(),
            "https://www.bing.com/" => "bing".into(),
            other => other.to_string(),
        },
        SettingsId::AutoTestOnRefresh => on_off(app.test_config.auto_test_on_subscribe),
        SettingsId::HwidEnabled => on_off(app.hwid_info.as_ref().is_some_and(|h| h.enabled)),
        SettingsId::Hwid => app
            .hwid_info
            .as_ref()
            .map(|h| h.hwid.clone())
            .unwrap_or_default(),
        SettingsId::ResetHwid => "⏎".into(),
        SettingsId::UserAgent => app
            .hwid_info
            .as_ref()
            .map(|h| h.user_agent.clone())
            .unwrap_or_default(),
        SettingsId::CheckUpdates => on_off(app.check_updates),
        SettingsId::CheckUpdatesNow => "⏎".into(),
        SettingsId::TuiVersion => env!("CARGO_PKG_VERSION").to_string(),
        SettingsId::CoreVersion => {
            if app.core_version.is_empty() {
                "not reported".into()
            } else {
                app.core_version.clone()
            }
        }
        SettingsId::SkippedVersion => {
            if app.skipped_version.is_empty() {
                "none".into()
            } else {
                app.skipped_version.clone()
            }
        }
        SettingsId::ClearSkippedVersion => {
            if app.skipped_version.is_empty() {
                "none".into()
            } else {
                "⏎".into()
            }
        }
        SettingsId::Terminal => {
            if app.terminal.trim().is_empty() {
                "auto".into()
            } else {
                app.terminal.clone()
            }
        }
        SettingsId::StartupTab => app.startup_tab.clone(),
        SettingsId::Symbols => app.symbols.clone(),
        SettingsId::Mouse => on_off(app.mouse_enabled),
        SettingsId::TrafficUnits => app.traffic_units.clone(),
        SettingsId::TrafficWindow => format!("{}s", app.traffic_window_secs),
        SettingsId::LogsDefaultLevel => app.logs_default_level.clone(),
        SettingsId::LogsDefaultSource => app.logs_default_source.clone(),
        SettingsId::LogsAutoScroll => on_off(app.logs_autoscroll),
        SettingsId::CoreLogLevel => {
            if app.core_log_level.is_empty() {
                format!("{} (inherit TUI)", app.log_level)
            } else {
                app.core_log_level.clone()
            }
        }
        SettingsId::ForceKillSwitch => {
            if app.kill_switch_enabled || app.kill_switch_armed {
                "⏎".into()
            } else {
                "none".into()
            }
        }
        SettingsId::FragmentEnabled => app
            .anti_dpi
            .as_ref()
            .map(|a| on_off(a.fragment.enabled))
            .unwrap_or_else(unsupported),
        SettingsId::FragmentPackets => app
            .anti_dpi
            .as_ref()
            .map(|a| a.fragment.packets.clone())
            .unwrap_or_else(unsupported),
        SettingsId::FragmentLength => app
            .anti_dpi
            .as_ref()
            .map(|a| a.fragment.length.clone())
            .unwrap_or_else(unsupported),
        SettingsId::FragmentInterval => app
            .anti_dpi
            .as_ref()
            .map(|a| a.fragment.interval.clone())
            .unwrap_or_else(unsupported),
        SettingsId::NoiseEnabled => app
            .anti_dpi
            .as_ref()
            .map(|a| on_off(a.noise.enabled))
            .unwrap_or_else(unsupported),
        SettingsId::NoiseType => app
            .anti_dpi
            .as_ref()
            .map(|a| a.noise.noise_type.clone())
            .unwrap_or_else(unsupported),
        SettingsId::NoisePacket => app
            .anti_dpi
            .as_ref()
            .map(|a| a.noise.packet.clone())
            .unwrap_or_else(unsupported),
        SettingsId::NoiseDelay => app
            .anti_dpi
            .as_ref()
            .map(|a| a.noise.delay.clone())
            .unwrap_or_else(unsupported),
        SettingsId::TunMtu => app
            .network_settings
            .as_ref()
            .map(|n| n.tun_mtu.to_string())
            .unwrap_or_else(unsupported),
        SettingsId::SocksPort => {
            if !app.proxy_ports_supported {
                unsupported()
            } else {
                app.proxy_ports
                    .as_ref()
                    .map(|p| p.socks_port.to_string())
                    .unwrap_or_else(unsupported)
            }
        }
        SettingsId::HttpPort => {
            if !app.proxy_ports_supported {
                unsupported()
            } else {
                app.proxy_ports
                    .as_ref()
                    .map(|p| p.http_port.to_string())
                    .unwrap_or_else(unsupported)
            }
        }
        SettingsId::DisableThp => app
            .memory_settings
            .as_ref()
            .map(|m| on_off(m.disable_transparent_huge_pages))
            .unwrap_or_else(unsupported),
        SettingsId::DnsServers => app
            .network_settings
            .as_ref()
            .map(|n| n.dns_servers.join(", "))
            .unwrap_or_else(unsupported),
        SettingsId::Warp => match app.warp.as_ref() {
            None => unsupported(),
            Some(w) if !w.error.is_empty() => {
                format!("error: {}", crate::ui::app::clean_label(&w.error))
            }
            Some(w) => {
                let mut text = if w.configured {
                    on_off(w.enabled)
                } else {
                    "not configured".to_string()
                };
                if w.active {
                    text.push_str(" · active");
                }
                if w.pending {
                    if w.active && !w.enabled {
                        text.push_str(" · off after reconnect");
                    } else {
                        text.push_str(" · pending reconnect");
                    }
                }
                text
            }
        },
        SettingsId::WarpProfile => match app.warp.as_ref() {
            None => unsupported(),
            Some(w) if !w.error.is_empty() => "error".into(),
            Some(w) if w.configured => {
                let endpoint = crate::ui::app::clean_label(&w.endpoint);
                if w.mtu > 0 {
                    format!("{endpoint} · MTU {}", w.mtu)
                } else {
                    endpoint
                }
            }
            Some(_) => "not configured".into(),
        },
        SettingsId::WarpImport => match app.warp.as_ref() {
            None => unsupported(),
            Some(w) if !w.error.is_empty() => "error".into(),
            Some(_) => "⏎".into(),
        },
        SettingsId::WarpClear => match app.warp.as_ref() {
            None => unsupported(),
            Some(w) if w.configured || !w.error.is_empty() => "⏎".into(),
            Some(_) => "none".into(),
        },
    }
}

/// Short caution footnote for high-impact settings, shown truncated in the
/// middle row of the fixed three-row settings footer (full text in the `i`
/// Setting Info popup). Keeping them out of `value_for` and fixed-height rows
/// leaves mouse geometry and list layout untouched.
pub(crate) fn setting_note(id: SettingsId) -> Option<&'static str> {
    match id {
        SettingsId::Warp => {
            Some("Experimental: needs UDP relay, hurts calls/games, applies on next connect")
        }
        SettingsId::WarpProfile => {
            Some("WARP profile is stored encrypted; private keys are never displayed")
        }
        SettingsId::WarpImport => {
            Some("Reads a local wgcf/WireGuard .conf (max 16 KiB); private keys stay hidden")
        }
        SettingsId::WarpClear => {
            Some("Deletes the saved WARP profile and disables WARP on next connect")
        }
        SettingsId::TunMtu => {
            Some("Change only if you know why: wrong MTU stalls downloads (next connect)")
        }
        SettingsId::SocksPort | SettingsId::HttpPort => {
            Some("Applies on next connect; must differ from each other and core TCP port")
        }
        SettingsId::DisableThp => {
            Some("Applies after core restart; changes THP inheritance for the core and children")
        }
        SettingsId::Mouse => Some("Takes effect after restarting the TUI"),
        SettingsId::LogsAutoScroll => Some("Applied at startup and when changed in Settings"),
        SettingsId::KillSwitch => Some("Blocks non-VPN traffic and stays armed after disconnect"),
        SettingsId::ForceKillSwitch => {
            Some("Removes firewall rules even when their state cannot be verified")
        }
        SettingsId::SplitTunnel => Some("include conflicts with kill-switch; exclude bypasses VPN"),
        SettingsId::ResetHwid => {
            Some("Generates a new device HWID; subscriptions may need a refresh")
        }
        SettingsId::DnsServers => Some("Custom DNS must stay reachable with kill-switch armed"),
        SettingsId::FragmentEnabled => {
            Some("Anti-DPI only if needed: fragment masks may add latency or break servers")
        }
        SettingsId::NoiseEnabled => Some("Anti-DPI only if needed: noise adds traffic overhead"),
        _ => None,
    }
}

fn truncate_chars(text: &str, max: usize) -> String {
    let count = text.chars().count();
    if count <= max {
        return text.to_string();
    }
    if max == 0 {
        return String::new();
    }
    let mut out: String = text.chars().take(max.saturating_sub(1)).collect();
    out.push('…');
    out
}

fn wrap_info_text(text: &str, width: usize) -> Vec<String> {
    let width = width.max(1);
    let mut out = Vec::new();
    let mut current = String::new();
    for word in text.split_whitespace() {
        let mid_word = |word: &str, out: &mut Vec<String>, current: &mut String| {
            let mut chunk = String::new();
            for ch in word.chars() {
                if chunk.chars().count() == width {
                    out.push(std::mem::take(&mut chunk));
                }
                chunk.push(ch);
            }
            *current = chunk;
        };
        if current.is_empty() {
            if word.chars().count() <= width {
                current.push_str(word);
            } else {
                mid_word(word, &mut out, &mut current);
            }
        } else if current.chars().count() + 1 + word.chars().count() <= width {
            current.push(' ');
            current.push_str(word);
        } else {
            out.push(std::mem::take(&mut current));
            if word.chars().count() <= width {
                current.push_str(word);
            } else {
                mid_word(word, &mut out, &mut current);
            }
        }
    }
    if !current.is_empty() || text.is_empty() {
        out.push(current);
    }
    out
}

fn push_info_line(
    lines: &mut Vec<Line<'static>>,
    prefix: &'static str,
    prefix_style: Style,
    text: &str,
    text_style: Style,
    width: usize,
) {
    let prefix_len = prefix.chars().count();
    let avail = width.saturating_sub(prefix_len).max(1);
    for (i, chunk) in wrap_info_text(text, avail).into_iter().enumerate() {
        let mut spans = Vec::new();
        if i == 0 {
            spans.push(Span::styled(prefix, prefix_style));
        } else if prefix_len > 0 {
            spans.push(Span::styled(" ".repeat(prefix_len), s_faint()));
        }
        spans.push(Span::styled(chunk, text_style));
        lines.push(Line::from(spans));
    }
}

/// Lines shown in the full "Setting Info" popup, pre-wrapped to `width`.
pub(crate) fn setting_info_lines(app: &App, id: SettingsId, width: usize) -> Vec<Line<'static>> {
    let def = registry::by_id(id);
    let mut lines: Vec<Line<'static>> = Vec::new();
    push_info_line(
        &mut lines,
        " Setting: ",
        s_faint(),
        def.label,
        s_accent_bold(),
        width,
    );
    push_info_line(
        &mut lines,
        " Current: ",
        s_faint(),
        &value_for(id, app),
        s_text(),
        width,
    );
    if let Some(default) = def.default_value {
        push_info_line(
            &mut lines,
            " Default: ",
            s_faint(),
            &default_display(id, default),
            s_text(),
            width,
        );
    }
    lines.push(Line::from(""));
    push_info_line(
        &mut lines,
        " Description: ",
        s_faint(),
        def.description,
        s_text(),
        width,
    );
    if let Some(note) = setting_note(id) {
        lines.push(Line::from(""));
        push_info_line(&mut lines, " Caution: ", s_warn(), note, s_warn(), width);
    }
    lines.push(Line::from(""));
    let source = match def.source {
        registry::Source::Local => "config.toml",
        registry::Source::Core | registry::Source::CoreOptional => "core",
        registry::Source::System => "system",
    };
    let key = if def.cli_key.is_empty() {
        "—"
    } else {
        def.cli_key
    };
    push_info_line(
        &mut lines,
        " Source: ",
        s_faint(),
        &format!("{source}  ·  key: {key}"),
        s_faint(),
        width,
    );
    lines
}

/// Maximum scroll offset for the Setting Info popup at the current terminal size.
pub(crate) fn setting_info_max_scroll(app: &App, id: SettingsId) -> usize {
    let pa = crate::ui::app::responsive_rect(64, 14, 92, 80, app.last_area);
    let inner = Rect::new(
        pa.x.saturating_add(1),
        pa.y.saturating_add(1),
        pa.width.saturating_sub(2),
        pa.height.saturating_sub(2),
    );
    let rows = Layout::vertical([Constraint::Min(3), Constraint::Length(1)]).split(inner);
    let content = rows[0];
    let lines = setting_info_lines(app, id, content.width as usize);
    lines.len().saturating_sub(content.height as usize)
}

fn default_display(id: SettingsId, raw: &str) -> String {
    match id {
        SettingsId::TestEndpoint => match raw {
            "https://cp.cloudflare.com/generate_204" => "cloudflare".into(),
            "https://www.gstatic.com/generate_204" => "gstatic".into(),
            "https://www.bing.com/" => "bing".into(),
            other => other.to_string(),
        },
        SettingsId::TestTimeout => format!("{raw}s"),
        SettingsId::Terminal if raw.is_empty() => "auto".into(),
        SettingsId::CoreLogLevel if raw.is_empty() => "inherit TUI".into(),
        _ => raw.to_string(),
    }
}

fn render_footer(
    f: &mut Frame,
    area: Rect,
    default_help: &str,
    current: Option<SettingsId>,
    custom: bool,
) {
    let rows = Layout::vertical([
        Constraint::Length(1),
        Constraint::Length(1),
        Constraint::Length(1),
    ])
    .split(area);
    let width = area.width as usize;

    if let Some(id) = current {
        let def = registry::by_id(id);
        let mut spans = vec![Span::styled(" ", s_faint())];
        let default_suffix = def
            .default_value
            .map(|default| format!("  ·  default: {}", default_display(id, default)));
        let reserve = default_suffix
            .as_ref()
            .map(|s| s.chars().count())
            .unwrap_or(0);
        let desc_room = if reserve + 2 < width {
            width - reserve - 2
        } else {
            width.saturating_sub(2)
        };
        let desc = truncate_chars(def.description, desc_room.max(1));
        spans.push(Span::styled(desc, s_dim()));
        if let Some(suffix) = default_suffix {
            let suffix = truncate_chars(&suffix, width.saturating_sub(2));
            if !suffix.is_empty() {
                spans.push(Span::styled(suffix, s_faint()));
            }
        }
        f.render_widget(Paragraph::new(Line::from(spans)), rows[0]);
    }

    if let Some(note) = current.and_then(setting_note) {
        let text = truncate_chars(&format!("! {note}"), width.saturating_sub(2));
        f.render_widget(Paragraph::new(format!(" {text}")).style(s_warn()), rows[1]);
    } else if custom {
        let text = "Custom value from config/CLI; Enter cycles presets and replaces it";
        let text = truncate_chars(&format!("! {text}"), width.saturating_sub(2));
        f.render_widget(Paragraph::new(format!(" {text}")).style(s_warn()), rows[1]);
    }
    f.render_widget(
        Paragraph::new(default_help)
            .style(s_faint())
            .alignment(Alignment::Center),
        rows[2],
    );
}

fn row_value_style(kind: Kind, value: &str) -> Style {
    match kind {
        Kind::Toggle => {
            if value.starts_with('●') {
                s_success()
            } else {
                s_disconnected()
            }
        }
        Kind::Cycle => s_accent().add_modifier(Modifier::BOLD),
        Kind::Editable => s_text().add_modifier(Modifier::BOLD),
        Kind::Action => s_accent().add_modifier(Modifier::BOLD),
        Kind::Display => s_text(),
    }
}

#[allow(clippy::too_many_arguments)]
fn row_line_with_suffix(
    prefix: &str,
    label: &str,
    value: &str,
    kind: Kind,
    selected: bool,
    modified: bool,
    width: usize,
    suffix: Option<String>,
) -> ListItem<'static> {
    let val_style = row_value_style(kind, value);
    let extra = if kind == Kind::Editable { "  ✎" } else { "" };
    let mut spans = vec![
        Span::styled(
            prefix.to_string(),
            if selected { s_accent_bold() } else { s_faint() },
        ),
        Span::styled(fit_label(label, width), s_dim()),
        Span::styled("  ", s_faint()),
    ];
    if modified {
        spans.push(Span::styled("* ", s_warn()));
    }
    spans.push(Span::styled(value.to_string(), val_style));
    spans.push(Span::styled(extra, s_faint()));
    if let Some(suffix) = suffix {
        spans.push(Span::styled(suffix, s_faint()));
    }
    ListItem::new(Line::from(spans))
}

#[allow(clippy::too_many_arguments)]
fn row_line(
    prefix: &str,
    label: &str,
    value: &str,
    kind: Kind,
    selected: bool,
    modified: bool,
    width: usize,
) -> ListItem<'static> {
    row_line_with_suffix(prefix, label, value, kind, selected, modified, width, None)
}

fn panel_block(title: String, focused: bool) -> Block<'static> {
    Block::default()
        .title(format!(" {title} "))
        .borders(Borders::ALL)
        .border_type(BorderType::Rounded)
        .border_style(Style::default().fg(if focused { border_active() } else { border() }))
        .style(s_bg())
}

fn render_list(
    f: &mut Frame,
    area: Rect,
    items: Vec<ListItem<'static>>,
    selected: Option<usize>,
    scroll: &mut usize,
    focused: bool,
) {
    let visible = area.height.saturating_sub(1) as usize;
    if let Some(sel) = selected {
        if sel < *scroll {
            *scroll = sel;
        } else if visible > 0 && sel >= *scroll + visible {
            *scroll = sel.saturating_sub(visible).saturating_add(1);
        }
    }
    let mut list_state = ListState::default()
        .with_selected(selected)
        .with_offset(*scroll);
    let list = List::new(items)
        .highlight_style(if focused {
            Style::default().bg(surface())
        } else {
            Style::default()
        })
        .scroll_padding(3);
    f.render_stateful_widget(list, area, &mut list_state);
    *scroll = list_state.offset();
}

pub fn render_settings(
    f: &mut Frame,
    area: Rect,
    state: &mut SettingsState,
    view: &SettingsView<'_>,
) {
    let layout = settings_layout(area, view.width_tier);
    let value = |id: SettingsId| view.values[value_index(id)].clone();
    let custom = |id: SettingsId| view.custom_values[value_index(id)];
    let modified = |id: SettingsId| view.modified_values[value_index(id)];

    if let Some(query) = view.search_query {
        render_search(f, layout.items, state, query, view.focused_items, view);
        return;
    }

    if layout.compact {
        render_compact(f, layout.items, state, view.focused_items, view);
        return;
    }

    let tree_block = panel_block("Sections".into(), view.focused_tree);
    let tree_inner = tree_block.inner(layout.tree);
    f.render_widget(tree_block, layout.tree);
    let tree_rows = state.tree_rows();
    let tree_items: Vec<ListItem<'static>> = tree_rows
        .iter()
        .enumerate()
        .map(|(i, row)| {
            let (label, style) = match row {
                SettingsTreeRow::Section(id) => {
                    let title = registry::sections()
                        .iter()
                        .find(|s| s.id == *id)
                        .map(|s| s.title)
                        .unwrap_or("");
                    let mark = if state.expanded.contains(id) {
                        "▾ "
                    } else {
                        "▸ "
                    };
                    (format!("{mark}{title}"), s_accent())
                }
                SettingsTreeRow::Group(section, id) => {
                    let title = registry::groups(*section)
                        .iter()
                        .find(|g| g.id == *id)
                        .map(|g| g.title)
                        .unwrap_or("");
                    (format!("   {title}"), s_dim())
                }
            };
            let style = if i == state.tree_cursor {
                s_accent_bold()
            } else {
                style
            };
            ListItem::new(Line::from(Span::styled(label, style)))
        })
        .collect();
    let tree_split = Layout::vertical([Constraint::Min(0)]).split(tree_inner);
    render_list(
        f,
        tree_split[0],
        tree_items,
        Some(state.tree_cursor),
        &mut state.tree_scroll,
        view.focused_tree,
    );

    let section_title = registry::sections()
        .iter()
        .find(|s| s.id == state.section)
        .map(|s| s.title)
        .unwrap_or("");
    let group_title = registry::groups(state.section)
        .iter()
        .find(|g| g.id == state.group)
        .map(|g| g.title)
        .unwrap_or("");
    let item_block = panel_block(
        format!("{section_title} / {group_title}"),
        view.focused_items,
    );
    let item_inner = item_block.inner(layout.items);
    f.render_widget(item_block, layout.items);
    let item_split = Layout::vertical([Constraint::Min(0), Constraint::Length(SETTINGS_FOOTER_H)])
        .split(item_inner);
    let content_area = item_split[0];

    let rows = item_rows(state.section, state.group);
    let current = state.current_id(false);
    let label_w = label_width(
        registry::items(state.section, state.group).map(|def| def.label),
        content_area.width,
    );
    let items: Vec<ListItem<'static>> = rows
        .iter()
        .map(|row| match row {
            ItemRow::SubHeader(title) => {
                ListItem::new(Line::from(Span::styled(format!(" {title} "), s_accent())))
            }
            ItemRow::Item(id) => {
                let def = registry::by_id(*id);
                row_line(
                    if *id == current { "> " } else { "  " },
                    def.label,
                    &value(*id),
                    def.kind,
                    *id == current,
                    modified(*id),
                    label_w,
                )
            }
        })
        .collect();
    let selected = rows
        .iter()
        .position(|r| *r == ItemRow::Item(current))
        .unwrap_or(0);
    render_list(
        f,
        content_area,
        items,
        Some(selected),
        &mut state.item_scroll,
        view.focused_items,
    );

    let help_text = footer_help(content_area.width, false);
    render_footer(f, item_split[1], help_text, Some(current), custom(current));
}

fn render_compact(
    f: &mut Frame,
    area: Rect,
    state: &mut SettingsState,
    focused: bool,
    view: &SettingsView<'_>,
) {
    let value = |id: SettingsId| view.values[value_index(id)].clone();
    let custom = |id: SettingsId| view.custom_values[value_index(id)];
    let modified = |id: SettingsId| view.modified_values[value_index(id)];
    let block = panel_block("Settings".into(), focused);
    let inner = block.inner(area);
    f.render_widget(block, area);
    let split =
        Layout::vertical([Constraint::Min(0), Constraint::Length(SETTINGS_FOOTER_H)]).split(inner);
    let content_area = split[0];
    let label_w = label_width(registry::all().map(|def| def.label), content_area.width);

    let rows = compact_rows();
    let current = state.current_id(true);
    let items: Vec<ListItem<'static>> = rows
        .iter()
        .map(|row| match row {
            CompactRow::Section(title) => ListItem::new(Line::from(Span::styled(
                format!(" ── {title} ── "),
                s_accent(),
            ))),
            CompactRow::Group(title) => {
                ListItem::new(Line::from(Span::styled(format!("   {title}"), s_dim())))
            }
            CompactRow::Item(id) => {
                let def = registry::by_id(*id);
                row_line(
                    if *id == current { "> " } else { "  " },
                    def.label,
                    &value(*id),
                    def.kind,
                    *id == current,
                    modified(*id),
                    label_w,
                )
            }
        })
        .collect();
    let selected = rows
        .iter()
        .position(|r| *r == CompactRow::Item(current))
        .unwrap_or(0);
    render_list(
        f,
        content_area,
        items,
        Some(selected),
        &mut state.item_scroll,
        focused,
    );
    render_footer(
        f,
        split[1],
        footer_help(content_area.width, false),
        Some(current),
        custom(current),
    );
}

fn render_search(
    f: &mut Frame,
    area: Rect,
    state: &mut SettingsState,
    query: &str,
    focused: bool,
    view: &SettingsView<'_>,
) {
    let value = |id: SettingsId| view.values[value_index(id)].clone();
    let custom = |id: SettingsId| view.custom_values[value_index(id)];
    let modified = |id: SettingsId| view.modified_values[value_index(id)];
    let matches = state.search_matches(query);
    state.clamp_search_cursor(matches.len());
    let block = panel_block(format!("Search: /{query}"), focused);
    let inner = block.inner(area);
    f.render_widget(block, area);
    let split =
        Layout::vertical([Constraint::Min(0), Constraint::Length(SETTINGS_FOOTER_H)]).split(inner);
    let label_w = if matches.is_empty() {
        16
    } else {
        label_width(
            matches.iter().map(|id| registry::by_id(*id).label),
            split[0].width,
        )
    };
    let items: Vec<ListItem<'static>> = if matches.is_empty() {
        vec![ListItem::new(Line::from(Span::styled(
            " No matches",
            s_dim(),
        )))]
    } else {
        matches
            .iter()
            .enumerate()
            .map(|(i, id)| {
                let def = registry::by_id(*id);
                row_line_with_suffix(
                    if i == state.search_cursor { "> " } else { "  " },
                    def.label,
                    &value(*id),
                    def.kind,
                    i == state.search_cursor,
                    modified(*id),
                    label_w,
                    Some(format!("  {}", search_path(*id))),
                )
            })
            .collect()
    };
    let selected = if matches.is_empty() {
        None
    } else {
        Some(state.search_cursor)
    };
    render_list(
        f,
        split[0],
        items,
        selected,
        &mut state.item_scroll,
        focused,
    );
    let current = matches.get(state.search_cursor).copied();
    render_footer(
        f,
        split[1],
        " Enter: jump  │  Esc: clear",
        current,
        current.is_some_and(custom),
    );
}

fn footer_help(width: u16, search: bool) -> &'static str {
    if search {
        return " Enter: jump │ Esc: clear";
    }
    if width >= 88 {
        " j/k navigate  │  Tab panels  │  Enter change  │  / search  │  i info"
    } else if width >= 52 {
        " j/k navigate │ Enter change │ / search │ i info"
    } else {
        " j/k navigate │ / search │ i info"
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::core_client::protocol::TestConfig;

    fn app() -> App {
        App::new(
            true,
            false,
            "warn".into(),
            "http-get".into(),
            "whoisthattun".into(),
            false,
            TestConfig::default(),
        )
    }

    fn buffer_row_text(buf: &ratatui::buffer::Buffer, y: u16) -> String {
        let mut s = String::new();
        for x in 0..buf.area.width {
            s.push_str(buf[(x, y)].symbol());
        }
        s
    }

    #[test]
    fn setting_notes_cover_risky_settings_without_control_chars() {
        for id in [
            SettingsId::Warp,
            SettingsId::WarpProfile,
            SettingsId::WarpImport,
            SettingsId::WarpClear,
            SettingsId::TunMtu,
            SettingsId::KillSwitch,
            SettingsId::SplitTunnel,
            SettingsId::DnsServers,
            SettingsId::FragmentEnabled,
            SettingsId::NoiseEnabled,
        ] {
            let note = setting_note(id).expect("risky setting has a caution note");
            assert!(!note.is_empty());
            assert!(!note.chars().any(char::is_control), "{note:?}");
        }
        assert!(
            setting_note(SettingsId::Warp)
                .unwrap()
                .contains("Experimental")
        );
        assert!(setting_note(SettingsId::Theme).is_none());
        assert!(setting_note(SettingsId::ShowIp).is_none());
    }

    #[test]
    fn footer_shows_note_for_selected_risky_setting_and_keeps_geometry() {
        use ratatui::{Terminal, backend::TestBackend};

        let app = app();
        let values: Vec<String> = registry::all().map(|d| value_for(d.id, &app)).collect();
        let custom_values: Vec<bool> = registry::all()
            .map(|d| custom_cycle_value(d.id, &app))
            .collect();
        let modified_values: Vec<bool> = registry::all().map(|d| is_modified(d.id, &app)).collect();
        let view = SettingsView {
            values: &values,
            custom_values: &custom_values,
            modified_values: &modified_values,
            focused_tree: false,
            focused_items: true,
            search_query: None,
            width_tier: WidthTier::Medium,
        };

        let mut s = SettingsState::new();
        s.section = SectionId::Network;
        s.group = GroupId::Warp;
        s.item_cursor = 0;

        let mut terminal = Terminal::new(TestBackend::new(110, 30)).unwrap();
        terminal
            .draw(|f| render_settings(f, f.area(), &mut s, &view))
            .unwrap();
        let buf = terminal.backend().buffer();
        let mut rows_text = String::new();
        for y in 0..buf.area.height {
            rows_text.push_str(&buffer_row_text(buf, y));
            rows_text.push('\n');
        }
        assert!(
            rows_text.contains("Experimental: needs UDP relay"),
            "footer missing WARP caution note:\n{rows_text}"
        );

        // Plain setting keeps keybinding help in the footer.
        s.section = SectionId::Appearance;
        s.group = GroupId::Display;
        s.item_cursor = 0;
        assert!(setting_note(s.current_id(false)).is_none());
        terminal
            .draw(|f| render_settings(f, f.area(), &mut s, &view))
            .unwrap();
        let buf = terminal.backend().buffer();
        let mut plain_text = String::new();
        for y in 0..buf.area.height {
            plain_text.push_str(&buffer_row_text(buf, y));
            plain_text.push('\n');
        }
        assert!(plain_text.contains("Enter change"), "{plain_text}");

        // Compact view also renders notes.
        let mut s_compact = s;
        s_compact.compact_cursor = registry::all()
            .position(|d| d.id == SettingsId::Warp)
            .unwrap();
        let small_view = SettingsView {
            width_tier: WidthTier::Compact,
            ..view
        };
        terminal
            .draw(|f| render_settings(f, f.area(), &mut s_compact, &small_view))
            .unwrap();
        let compact_buf = terminal.backend().buffer();
        let mut compact_text = String::new();
        for y in 0..compact_buf.area.height {
            compact_text.push_str(&buffer_row_text(compact_buf, y));
            compact_text.push('\n');
        }
        assert!(
            compact_text.contains("Experimental: needs UDP relay"),
            "{compact_text}"
        );
    }

    #[test]
    fn ip_lookup_rows_show_raw_values_and_respect_dynamic_providers() {
        let mut app = app();
        assert_eq!(value_for(SettingsId::IpLookup, &app), "dns");
        assert_eq!(value_for(SettingsId::IpProvider, &app), "cloudflare");
        assert!(!is_modified(SettingsId::IpLookup, &app));
        assert!(!is_modified(SettingsId::IpProvider, &app));
        assert!(!custom_cycle_value(SettingsId::IpProvider, &app));
        app.ip_lookup = "stun".into();
        app.ip_provider = "twilio".into();
        assert!(!custom_cycle_value(SettingsId::IpProvider, &app));
        app.ip_provider = "opendns".into();
        assert!(custom_cycle_value(SettingsId::IpProvider, &app));
    }

    #[test]
    fn value_for_covers_every_row() {
        let app = app();
        for (i, def) in registry::all().enumerate() {
            assert_eq!(id_at(i), def.id);
            assert_eq!(value_index(def.id), i);
            let _ = value_for(def.id, &app);
        }
        assert_eq!(id_at(usize::MAX), SettingsId::Autoconnect);
    }

    #[test]
    fn tree_starts_on_the_first_group() {
        let s = SettingsState::new();
        assert_eq!(s.section, SectionId::Connection);
        assert_eq!(s.group, GroupId::Autoconnect);
        assert_eq!(
            s.tree_rows()[s.tree_cursor],
            SettingsTreeRow::Group(SectionId::Connection, GroupId::Autoconnect)
        );
        assert!(
            !registry::items(s.section, s.group)
                .collect::<Vec<_>>()
                .is_empty()
        );
    }

    #[test]
    fn expanding_sections_changes_visible_rows() {
        let mut s = SettingsState::new();
        // First run expands every section so no group is hidden.
        assert!(s.expanded.contains(&SectionId::Network));
        assert!(s.tree_rows().contains(&SettingsTreeRow::Group(
            SectionId::Network,
            GroupId::Interface
        )));
        let all_rows = s.tree_rows().len();
        s.expanded.remove(&SectionId::Network);
        assert!(s.tree_rows().len() < all_rows);
        assert!(!s.tree_rows().contains(&SettingsTreeRow::Group(
            SectionId::Network,
            GroupId::Interface
        )));
    }

    #[test]
    fn item_cursor_stays_inside_the_group() {
        let mut s = SettingsState::new();
        for _ in 0..20 {
            s.item_down(false);
        }
        assert_eq!(
            s.item_cursor,
            registry::items(s.section, s.group).count() - 1
        );
        for _ in 0..20 {
            s.item_up(false);
        }
        assert_eq!(s.item_cursor, 0);
    }

    #[test]
    fn compact_cursor_walks_the_whole_registry() {
        let mut s = SettingsState::new();
        for _ in 0..100 {
            s.item_down(true);
        }
        assert_eq!(s.current_id(true), registry::all().last().unwrap().id);
        for _ in 0..100 {
            s.item_up(true);
        }
        assert_eq!(s.current_id(true), SettingsId::Autoconnect);
    }

    #[test]
    fn search_matches_labels_sections_and_groups() {
        let s = SettingsState::new();
        assert!(s.search_matches("KILL").contains(&SettingsId::KillSwitch));
        assert!(s.search_matches("network").contains(&SettingsId::TunName));
        assert!(
            s.search_matches("engine")
                .contains(&SettingsId::TestSamples)
        );
        assert!(s.search_matches("zzzz").is_empty());
    }

    #[test]
    fn applying_a_search_result_reveals_its_path() {
        let mut s = SettingsState::new();
        s.apply_search_result(SettingsId::NoiseDelay);
        assert!(s.expanded.contains(&SectionId::Network));
        assert_eq!(s.group, GroupId::AntiDpiMasks);
        assert_eq!(s.current_id(false), SettingsId::NoiseDelay);
        assert_eq!(
            s.tree_rows()[s.tree_cursor],
            SettingsTreeRow::Group(SectionId::Network, GroupId::AntiDpiMasks)
        );
    }

    #[test]
    fn settings_layout_shared_geometry() {
        let wide = settings_layout(Rect::new(0, 0, 100, 30), WidthTier::Medium);
        assert!(!wide.compact);
        assert!(wide.tree.width > 0 && wide.items.width > 0);
        let narrow = settings_layout(Rect::new(0, 0, 79, 30), WidthTier::Compact);
        assert!(narrow.compact);
        assert_eq!(narrow.items, Rect::new(0, 0, 79, 30));
    }

    fn warp_state() -> crate::core_client::protocol::WarpState {
        crate::core_client::protocol::WarpState {
            enabled: false,
            active: false,
            pending: false,
            configured: false,
            endpoint: String::new(),
            addresses: Vec::new(),
            mtu: 0,
            error: String::new(),
        }
    }

    #[test]
    fn schema_2_values_reflect_core_support() {
        let mut app = app();
        assert_eq!(value_for(SettingsId::SocksPort, &app), "unsupported (core)");
        assert_eq!(value_for(SettingsId::HttpPort, &app), "unsupported (core)");
        assert_eq!(
            value_for(SettingsId::DisableThp, &app),
            "unsupported (core)"
        );
        app.proxy_ports = Some(crate::core_client::protocol::ProxyPorts {
            socks_port: 3090,
            http_port: 3091,
        });
        assert_eq!(value_for(SettingsId::SocksPort, &app), "unsupported (core)");
        app.proxy_ports_supported = true;
        assert_eq!(value_for(SettingsId::SocksPort, &app), "3090");
        assert_eq!(value_for(SettingsId::HttpPort, &app), "3091");
        assert!(!is_modified(SettingsId::SocksPort, &app));
        app.memory_settings = Some(crate::core_client::protocol::MemorySettings {
            disable_transparent_huge_pages: true,
        });
        assert_eq!(value_for(SettingsId::DisableThp, &app), "● on");
        assert!(is_modified(SettingsId::DisableThp, &app));
    }

    #[test]
    fn warp_value_reflects_core_state() {
        let mut app = app();
        assert_eq!(value_for(SettingsId::Warp, &app), "unsupported (core)");
        assert_eq!(
            value_for(SettingsId::WarpProfile, &app),
            "unsupported (core)"
        );
        assert_eq!(
            value_for(SettingsId::WarpImport, &app),
            "unsupported (core)"
        );
        assert_eq!(value_for(SettingsId::WarpClear, &app), "unsupported (core)");

        app.warp = Some(warp_state());
        assert_eq!(value_for(SettingsId::Warp, &app), "not configured");
        assert_eq!(value_for(SettingsId::WarpProfile, &app), "not configured");
        assert_eq!(value_for(SettingsId::WarpImport, &app), "⏎");
        assert_eq!(value_for(SettingsId::WarpClear, &app), "none");

        // Cleared while the old session still uses WARP.
        app.warp = Some(crate::core_client::protocol::WarpState {
            enabled: false,
            active: true,
            pending: true,
            configured: false,
            ..warp_state()
        });
        assert_eq!(
            value_for(SettingsId::Warp, &app),
            "not configured · active · off after reconnect"
        );
        app.warp = Some(warp_state());

        let w = app.warp.as_mut().unwrap();
        w.configured = true;
        w.endpoint = "engage.cloudflareclient.com:2408".into();
        w.mtu = 1280;
        assert_eq!(value_for(SettingsId::Warp, &app), "○ off");
        assert_eq!(
            value_for(SettingsId::WarpProfile, &app),
            "engage.cloudflareclient.com:2408 · MTU 1280"
        );
        assert_eq!(value_for(SettingsId::WarpClear, &app), "⏎");

        app.warp.as_mut().unwrap().enabled = true;
        assert_eq!(value_for(SettingsId::Warp, &app), "● on");

        app.warp.as_mut().unwrap().active = true;
        assert_eq!(value_for(SettingsId::Warp, &app), "● on · active");

        app.warp.as_mut().unwrap().pending = true;
        let pending = value_for(SettingsId::Warp, &app);
        assert!(pending.starts_with("● on · active"), "{pending}");
        assert!(pending.contains("pending reconnect"), "{pending}");

        // Saved off while the old session is still active: show it clearly.
        let w = app.warp.as_mut().unwrap();
        w.enabled = false;
        let disabled_while_active = value_for(SettingsId::Warp, &app);
        assert_eq!(
            disabled_while_active,
            "○ off · active · off after reconnect"
        );

        // Active WARP cleared while connected: not configured yet still pending.
        let w = app.warp.as_mut().unwrap();
        w.active = false;
        w.configured = false;
        let pending_clear = value_for(SettingsId::Warp, &app);
        assert!(
            pending_clear.starts_with("not configured"),
            "{pending_clear}"
        );
        assert!(
            pending_clear.contains("pending reconnect"),
            "{pending_clear}"
        );

        // Error state: Profile shows `error`, Import is blocked, Clear stays
        // available for recovery.
        app.warp = Some(crate::core_client::protocol::WarpState {
            enabled: false,
            configured: false,
            error: "decrypt failed".into(),
            ..warp_state()
        });
        assert_eq!(value_for(SettingsId::WarpProfile, &app), "error");
        assert_eq!(value_for(SettingsId::WarpImport, &app), "error");
        assert_eq!(value_for(SettingsId::WarpClear, &app), "⏎");
    }

    #[test]
    fn warp_error_takes_priority_and_strips_control_chars() {
        let mut app = app();
        app.warp = Some(crate::core_client::protocol::WarpState {
            enabled: false,
            configured: false,
            error: "decrypt failed\n\x1b[2J".into(),
            ..warp_state()
        });
        let value = value_for(SettingsId::Warp, &app);
        assert!(value.starts_with("error:"), "{value}");
        assert!(value.contains("decrypt failed"), "{value}");
        assert!(value.contains("[2J"), "{value}");
        assert!(value != "○ off" && value != "not configured");
        assert!(!value.chars().any(char::is_control), "{value:?}");

        app.warp.as_mut().unwrap().enabled = true;
        app.warp.as_mut().unwrap().configured = true;
        let on_error = value_for(SettingsId::Warp, &app);
        assert!(on_error.starts_with("error:"), "{on_error}");
        assert!(!on_error.starts_with('●'));
    }

    #[test]
    fn restore_uses_valid_saved_location_and_ignores_unknown_values() {
        let mut s = SettingsState::new();
        s.restore(
            "network",
            "warp",
            &[
                "appearance".to_string(),
                "network".to_string(),
                "bogus".into(),
            ],
        );
        assert_eq!(s.section, SectionId::Network);
        assert_eq!(s.group, GroupId::Warp);
        assert_eq!(s.current_id(false), SettingsId::Warp);
        assert!(s.expanded.contains(&SectionId::Appearance));
        assert!(s.expanded.contains(&SectionId::Network));
        assert!(!s.expanded.contains(&SectionId::Logging));
        assert_eq!(
            s.tree_rows()[s.tree_cursor],
            SettingsTreeRow::Group(SectionId::Network, GroupId::Warp)
        );

        // Invalid group/section leave the selection alone; selected section is
        // always kept visible even if the saved expanded list omitted it.
        let before = (s.section, s.group);
        s.restore("bogus", "warp", &["appearance".to_string()]);
        assert_eq!((s.section, s.group), before);
        assert!(s.expanded.contains(&SectionId::Network));

        s.restore("logging", "headers", &[]);
        assert_ne!((s.section, s.group), (SectionId::Logging, GroupId::Headers));
    }

    #[test]
    fn footer_shows_description_default_and_modified_marker() {
        use ratatui::{Terminal, backend::TestBackend};

        let mut app = app();
        assert!(!is_modified(SettingsId::ShowIp, &app));
        assert_eq!(
            raw_value_for(SettingsId::ShowIp, &app).as_deref(),
            Some("true")
        );
        app.show_ip = false;
        assert!(is_modified(SettingsId::ShowIp, &app));

        let values: Vec<String> = registry::all().map(|d| value_for(d.id, &app)).collect();
        let custom_values: Vec<bool> = registry::all()
            .map(|d| custom_cycle_value(d.id, &app))
            .collect();
        let modified_values: Vec<bool> = registry::all().map(|d| is_modified(d.id, &app)).collect();
        let view = SettingsView {
            values: &values,
            custom_values: &custom_values,
            modified_values: &modified_values,
            focused_tree: false,
            focused_items: true,
            search_query: None,
            width_tier: WidthTier::Medium,
        };
        let mut s = SettingsState::new();
        s.section = SectionId::Appearance;
        s.group = GroupId::Display;
        s.item_cursor = registry::items(s.section, s.group)
            .position(|d| d.id == SettingsId::ShowIp)
            .unwrap();
        let mut terminal = Terminal::new(TestBackend::new(110, 30)).unwrap();
        terminal
            .draw(|f| render_settings(f, f.area(), &mut s, &view))
            .unwrap();
        let buf = terminal.backend().buffer();
        let mut text = String::new();
        for y in 0..buf.area.height {
            text.push_str(&buffer_row_text(buf, y));
            text.push('\n');
        }
        assert!(
            text.contains("Show the public IP address in the header."),
            "{text}"
        );
        assert!(text.contains("default: true"), "{text}");
        assert!(
            text.lines()
                .any(|line| line.contains("Show IP") && line.contains('*')),
            "modified marker missing:\n{text}"
        );
    }

    #[test]
    fn warp_row_is_in_network_group_tree_and_search() {
        let items: Vec<_> = registry::items(SectionId::Network, GroupId::Warp).collect();
        assert_eq!(
            items.iter().map(|d| d.id).collect::<Vec<_>>(),
            vec![
                SettingsId::Warp,
                SettingsId::WarpProfile,
                SettingsId::WarpImport,
                SettingsId::WarpClear,
            ]
        );
        assert_eq!(items[0].label, "WARP",);
        assert!(
            registry::groups(SectionId::Network)
                .iter()
                .any(|g| g.id == GroupId::Warp && g.title == "WARP")
        );

        let mut s = SettingsState::new();
        assert!(s.search_matches("warp").contains(&SettingsId::Warp));
        assert!(s.search_matches("warp").contains(&SettingsId::WarpImport));
        s.apply_search_result(SettingsId::Warp);
        assert_eq!(s.section, SectionId::Network);
        assert_eq!(s.group, GroupId::Warp);
        assert_eq!(s.current_id(false), SettingsId::Warp);
        assert!(item_rows(s.section, s.group).contains(&ItemRow::Item(SettingsId::Warp)));
        assert!(item_rows(s.section, s.group).contains(&ItemRow::Item(SettingsId::WarpImport)));
    }

    #[test]
    fn label_width_uses_available_space_and_caps_at_longest_label() {
        let labels = ["Force remove kill-switch rules"].into_iter();
        assert_eq!(label_width(labels, 86), 30);
        let labels = ["Force remove kill-switch rules"].into_iter();
        assert_eq!(label_width(labels, 70), 30);
        let labels = ["Force remove kill-switch rules"].into_iter();
        assert_eq!(label_width(labels, 30), 20);
    }

    #[test]
    fn fit_label_pads_and_truncates_without_gluing_value() {
        assert_eq!(fit_label("abc", 6), "abc   ");
        assert_eq!(fit_label("abcdef", 6), "abcdef");
        assert_eq!(fit_label("abcdefgh", 6), "abcde…");
        assert_eq!(
            fit_label("Force remove kill-switch rules", 12),
            "Force remov…"
        );
        assert_eq!(truncate_chars("abcdef", 4), "abc…");
        assert_eq!(truncate_chars("abc", 4), "abc");
        assert_eq!(default_display(SettingsId::Terminal, ""), "auto");
        assert_eq!(default_display(SettingsId::CoreLogLevel, ""), "inherit TUI");
    }

    #[test]
    fn value_style_is_visually_distinct_from_label() {
        for (kind, value) in [
            (Kind::Cycle, "tokyo-night"),
            (Kind::Editable, "3090"),
            (Kind::Action, "⏎"),
            (Kind::Display, "0.21.1"),
        ] {
            let style = row_value_style(kind, value);
            assert_ne!(style, s_dim(), "{kind:?} value must differ from label");
            assert!(
                style.fg != s_dim().fg || style.add_modifier.contains(Modifier::BOLD),
                "{kind:?} value needs a distinct color or weight"
            );
        }
    }

    #[test]
    fn compact_threshold_is_80_columns_everywhere() {
        assert!(settings_is_compact(60, WidthTier::Medium));
        assert!(settings_is_compact(79, WidthTier::Medium));
        assert!(!settings_is_compact(80, WidthTier::Medium));
        assert!(settings_is_compact(100, WidthTier::Compact));
        let narrow = settings_layout(Rect::new(0, 0, 70, 30), WidthTier::Compact);
        assert!(narrow.compact);
        assert_eq!(narrow.items, Rect::new(0, 0, 70, 30));
        let wide = settings_layout(Rect::new(0, 0, 80, 30), WidthTier::Medium);
        assert!(!wide.compact);
        assert!(wide.tree.width > 0 && wide.items.width > 0);
    }

    #[test]
    fn search_normalizes_separators_and_matches_cli_keys() {
        let s = SettingsState::new();
        assert!(
            s.search_matches("killswitch")
                .contains(&SettingsId::KillSwitch)
        );
        assert!(
            s.search_matches("test.timeout")
                .contains(&SettingsId::TestTimeout)
        );
        assert!(
            s.search_matches("anti dpi")
                .contains(&SettingsId::FragmentEnabled)
        );
        assert!(s.search_matches("palette").contains(&SettingsId::Theme));
    }

    #[test]
    fn search_results_show_path_and_note_when_empty() {
        use ratatui::{Terminal, backend::TestBackend};

        let app = app();
        let values: Vec<String> = registry::all().map(|d| value_for(d.id, &app)).collect();
        let custom_values: Vec<bool> = registry::all()
            .map(|d| custom_cycle_value(d.id, &app))
            .collect();
        let modified_values: Vec<bool> = registry::all().map(|d| is_modified(d.id, &app)).collect();
        let mut s = SettingsState::new();
        let mut terminal = Terminal::new(TestBackend::new(110, 30)).unwrap();

        let view = SettingsView {
            values: &values,
            custom_values: &custom_values,
            modified_values: &modified_values,
            focused_tree: false,
            focused_items: true,
            search_query: Some("kill"),
            width_tier: WidthTier::Medium,
        };
        terminal
            .draw(|f| render_settings(f, f.area(), &mut s, &view))
            .unwrap();
        let buf = terminal.backend().buffer();
        let mut text = String::new();
        for y in 0..buf.area.height {
            text.push_str(&buffer_row_text(buf, y));
            text.push('\n');
        }
        assert!(text.contains("Kill Switch"), "{text}");
        assert!(text.contains("Network / Leak protection"), "{text}");

        let view_empty = SettingsView {
            search_query: Some("zzzz"),
            ..view
        };
        terminal
            .draw(|f| render_settings(f, f.area(), &mut s, &view_empty))
            .unwrap();
        let buf = terminal.backend().buffer();
        let mut empty_text = String::new();
        for y in 0..buf.area.height {
            empty_text.push_str(&buffer_row_text(buf, y));
            empty_text.push('\n');
        }
        assert!(empty_text.contains("No matches"), "{empty_text}");
    }

    #[test]
    fn custom_cycle_value_is_flagged_and_shown_as_a_footer_hint() {
        use ratatui::{Terminal, backend::TestBackend};

        let mut app = app();
        app.test_config.timeout_seconds = 5;
        assert!(!custom_cycle_value(SettingsId::TestTimeout, &app));
        app.test_config.timeout_seconds = 7;
        assert!(custom_cycle_value(SettingsId::TestTimeout, &app));
        app.test_config.test_endpoint = "https://example.com/204".into();
        assert!(custom_cycle_value(SettingsId::TestEndpoint, &app));

        let values: Vec<String> = registry::all().map(|d| value_for(d.id, &app)).collect();
        let custom_values: Vec<bool> = registry::all()
            .map(|d| custom_cycle_value(d.id, &app))
            .collect();
        let modified_values: Vec<bool> = registry::all().map(|d| is_modified(d.id, &app)).collect();
        let view = SettingsView {
            values: &values,
            custom_values: &custom_values,
            modified_values: &modified_values,
            focused_tree: false,
            focused_items: true,
            search_query: None,
            width_tier: WidthTier::Medium,
        };
        let mut s = SettingsState::new();
        s.section = SectionId::ProfileTests;
        s.group = GroupId::Engine;
        s.item_cursor = registry::items(s.section, s.group)
            .position(|d| d.id == SettingsId::TestTimeout)
            .unwrap();

        let mut terminal = Terminal::new(TestBackend::new(110, 30)).unwrap();
        terminal
            .draw(|f| render_settings(f, f.area(), &mut s, &view))
            .unwrap();
        let buf = terminal.backend().buffer();
        let mut text = String::new();
        for y in 0..buf.area.height {
            text.push_str(&buffer_row_text(buf, y));
            text.push('\n');
        }
        assert!(
            text.split_whitespace()
                .collect::<Vec<_>>()
                .join(" ")
                .contains("Custom value from config/CLI"),
            "{text}"
        );
    }

    #[test]
    fn compact_footer_shows_note_and_keeps_navigation() {
        use ratatui::{Terminal, backend::TestBackend};

        let app = app();
        let values: Vec<String> = registry::all().map(|d| value_for(d.id, &app)).collect();
        let custom_values: Vec<bool> = registry::all()
            .map(|d| custom_cycle_value(d.id, &app))
            .collect();
        let modified_values: Vec<bool> = registry::all().map(|d| is_modified(d.id, &app)).collect();
        let view = SettingsView {
            values: &values,
            custom_values: &custom_values,
            modified_values: &modified_values,
            focused_tree: false,
            focused_items: true,
            search_query: None,
            width_tier: WidthTier::Compact,
        };
        let mut s = SettingsState::new();
        s.compact_cursor = registry::all()
            .position(|d| d.id == SettingsId::Warp)
            .unwrap();
        let mut terminal = Terminal::new(TestBackend::new(45, 20)).unwrap();
        terminal
            .draw(|f| render_settings(f, f.area(), &mut s, &view))
            .unwrap();
        let buf = terminal.backend().buffer();
        let mut text = String::new();
        for y in 0..buf.area.height {
            text.push_str(&buffer_row_text(buf, y));
            text.push('\n');
        }
        let normalized = text.split_whitespace().collect::<Vec<_>>().join(" ");
        assert!(
            normalized.contains("Experimental: needs UDP relay"),
            "footer missing note:\n{text}"
        );
        assert!(
            normalized.contains("j/k navigate") && normalized.contains("/ search"),
            "note must not replace navigation help:\n{text}"
        );
    }
}
