use std::cell::RefCell;
use std::collections::{HashMap, HashSet};
use std::time::Instant;

use ratatui::layout::Rect;

use crate::core_client::protocol::*;
use crate::ui::logs::LogsState;
use crate::ui::routing::RoutingPopup;
use crate::ui::settings::SettingsState;
use crate::ui::traffic::TrafficHistory;
use crate::ui::uri::ParsedUri;

use super::types::*;

mod details;
mod events;
mod routing;
mod tree;

#[cfg(test)]
mod tests;

#[derive(Debug, Clone, Default)]
pub struct GroupRoutingView {
    pub effective: RoutingConfig,
    pub custom: Option<RoutingConfig>,
}

pub struct App {
    pub groups: Vec<GroupWithProfiles>,
    pub connection_status: ProxyStatus,
    pub tun_enabled: bool,
    /// Status message and the instant it disappears on its own.
    pub last_msg: Option<(String, Instant)>,
    pub show_ip: bool,
    pub ip_lookup: String,
    pub ip_provider: String,
    pub check_updates: bool,
    pub log_enabled: bool,
    pub log_level: String,
    pub log_env_override: bool,
    pub core_log_level: String,
    pub terminal: String,
    pub skipped_version: String,
    pub startup_tab: String,
    pub traffic_units: String,
    pub traffic_window_secs: u32,
    pub logs_default_level: String,
    pub logs_default_source: String,
    pub logs_autoscroll: bool,
    pub symbols: String,
    pub mouse_enabled: bool,
    pub test_method: String,
    pub tun_name: String,
    pub hwid_info: Option<HwidData>,
    pub kill_switch_enabled: bool,
    pub kill_switch_armed: bool,
    pub split_tunnel: String,
    pub autoconnect_enabled: bool,
    pub autoconnect_mode: String,
    pub autoconnect_target_supported: bool,
    pub autoconnect_target: Option<crate::core_client::protocol::ProfileID>,
    pub autostart_backend: Option<String>,
    pub autostart_enabled: bool,
    pub autostart_available: bool,
    pub public_ip: String,
    pub public_ipv6: String,

    pub tab: ActiveTab,
    pub focus: Focus,
    pub cursor: usize,
    pub tree_scroll: usize,
    pub details_scroll: usize,
    pub popup: Option<Popup>,
    pub help_scroll: usize,
    /// A newer release that arrived while another modal was open.
    pub pending_update: Option<crate::update_check::UpdateInfo>,
    /// Set once the "settings/database need repair" popup was offered, so it
    /// does not reappear after the user dismisses it.
    pub recovery_prompted: bool,

    pub settings_state: SettingsState,
    pub logs_state: LogsState,
    pub traffic_stats: TrafficSample,
    pub traffic_history: TrafficHistory,
    pub routing: RoutingConfig,
    pub profile_details: HashMap<(i32, i32), ProfileDetails>,
    pub profile_details_pending: HashSet<(i32, i32)>,
    pub group_routing: HashMap<i32, GroupRoutingView>,
    pub routing_cursor: usize,
    pub routing_group_index: usize,
    pub routing_popup: Option<RoutingPopup>,
    pub search_query: Option<String>,
    pub search_input: String,
    pub search_mode: bool,

    pub test_progress: Option<TestProgress>,
    pub test_config: TestConfig,
    /// `None` means the running core is older and does not support anti-DPI.
    pub anti_dpi: Option<AntiDPIConfig>,
    pub network_settings: Option<crate::core_client::protocol::NetworkSettings>,
    pub proxy_ports: Option<crate::core_client::protocol::ProxyPorts>,
    pub proxy_ports_supported: bool,
    pub memory_settings: Option<crate::core_client::protocol::MemorySettings>,
    /// `None` means the running core is older and does not support WARP.
    pub warp: Option<WarpState>,

    pub collapsed_groups: HashSet<i32>,
    pub last_area: Rect,
    pub layout: crate::ui::layout::LayoutGeometry,
    pub xray_status: Option<XrayStatusInfo>,
    pub core_version: String,
    pub core_protocol_version: u32,

    uri_cache: RefCell<Option<(i32, i32, ParsedUri)>>,
}

impl App {
    pub fn new(
        show_ip: bool,
        log_enabled: bool,
        log_level: String,
        test_method: String,
        tun_name: String,
        kill_switch_enabled: bool,
        test_config: TestConfig,
    ) -> Self {
        debug_assert!(
            crate::settings::registry::validate_registry().is_ok(),
            "settings registry is inconsistent"
        );
        Self {
            groups: Vec::new(),
            connection_status: ProxyStatus {
                connection: "disconnected".into(),
                profile: None,
                connected_at: 0,
                reason: String::new(),
            },
            tun_enabled: false,
            last_msg: None,
            show_ip,
            ip_lookup: crate::net_info::DEFAULT_IP_LOOKUP.into(),
            ip_provider: crate::net_info::DEFAULT_IP_PROVIDER.into(),
            check_updates: false,
            log_enabled,
            log_level,
            log_env_override: false,
            core_log_level: String::new(),
            terminal: String::new(),
            skipped_version: String::new(),
            startup_tab: "profiles".into(),
            traffic_units: "bytes".into(),
            traffic_window_secs: 60,
            logs_default_level: "all".into(),
            logs_default_source: "core".into(),
            logs_autoscroll: true,
            symbols: "unicode".into(),
            mouse_enabled: true,
            test_method,
            tun_name,
            hwid_info: None,
            kill_switch_enabled,
            kill_switch_armed: false,
            split_tunnel: "off".to_string(),
            autoconnect_enabled: false,
            autoconnect_mode: "proxy".to_string(),
            autoconnect_target_supported: false,
            autoconnect_target: None,
            autostart_backend: None,
            autostart_enabled: false,
            autostart_available: false,
            public_ip: String::new(),
            public_ipv6: String::new(),
            tab: ActiveTab::Profiles,
            focus: Focus::LeftPanel,
            cursor: 0,
            tree_scroll: 0,
            details_scroll: 0,
            popup: None,
            help_scroll: 0,
            pending_update: None,
            recovery_prompted: false,
            settings_state: SettingsState::new(),
            logs_state: LogsState::new(),
            traffic_stats: TrafficSample::default(),
            traffic_history: TrafficHistory::new(),
            routing: RoutingConfig::default(),
            profile_details: HashMap::new(),
            profile_details_pending: HashSet::new(),
            group_routing: HashMap::new(),
            routing_cursor: 0,
            routing_group_index: 0,
            routing_popup: None,
            search_query: None,
            search_input: String::new(),
            search_mode: false,
            test_progress: None,
            test_config,
            anti_dpi: None,
            network_settings: None,
            proxy_ports: None,
            proxy_ports_supported: false,
            memory_settings: None,
            warp: None,
            collapsed_groups: HashSet::new(),
            last_area: Rect::default(),
            layout: crate::ui::layout::LayoutGeometry::default(),
            xray_status: None,
            core_version: String::new(),
            core_protocol_version: 0,
            uri_cache: RefCell::new(None),
        }
    }

    /// Show a pending update once no other modal or search is active.
    pub fn promote_pending_update(&mut self) {
        if self.popup.is_some() || self.routing_popup.is_some() || self.search_mode {
            return;
        }
        if let Some(info) = self.pending_update.take() {
            self.popup = Some(Popup::Update { info });
            self.focus = Focus::Popup;
        }
    }

    // --- tree helpers ---

    pub fn tree_len(&self) -> usize {
        match &self.search_query {
            None => {
                let mut n = 0;
                for g in &self.groups {
                    n += 1;
                    if !self.collapsed_groups.contains(&g.group.id) {
                        n += g.profiles.len();
                    }
                }
                n
            }
            Some(q) => {
                let ql = q.to_lowercase();
                let mut n = 0;
                for g in &self.groups {
                    for p in &g.profiles {
                        if self.profile_matches(&ql, p) {
                            n += 1;
                        }
                    }
                }
                n
            }
        }
    }

    pub(super) fn profile_matches(&self, query: &str, p: &Profile) -> bool {
        p.name.to_lowercase().contains(query)
            || p.protocol.to_lowercase().contains(query)
            || p.address.to_lowercase().contains(query)
            || p.host.to_lowercase().contains(query)
    }

    pub fn tree_node_at(&self, cursor: usize) -> Option<TreeNode> {
        match &self.search_query {
            None => {
                let mut pos = 0;
                for (gi, g) in self.groups.iter().enumerate() {
                    if pos == cursor {
                        return Some(TreeNode::Group(gi));
                    }
                    pos += 1;
                    if !self.collapsed_groups.contains(&g.group.id) {
                        let plen = g.profiles.len();
                        if cursor < pos + plen {
                            return Some(TreeNode::Profile(gi, cursor - pos));
                        }
                        pos += plen;
                    }
                }
                None
            }
            Some(q) => {
                let ql = q.to_lowercase();
                let mut pos = 0;
                for (gi, g) in self.groups.iter().enumerate() {
                    for (pi, p) in g.profiles.iter().enumerate() {
                        if self.profile_matches(&ql, p) {
                            if pos == cursor {
                                return Some(TreeNode::Profile(gi, pi));
                            }
                            pos += 1;
                        }
                    }
                }
                None
            }
        }
    }

    pub fn clamp_cursor(&mut self) {
        let len = self.tree_len();
        if len == 0 {
            self.cursor = 0;
        } else if self.cursor >= len {
            self.cursor = len - 1;
        }
    }

    // --- helpers (used by main.rs and rendering) ---

    pub fn current_group(&self) -> Option<&GroupWithProfiles> {
        match self.tree_node_at(self.cursor)? {
            TreeNode::Group(gi) => self.groups.get(gi),
            TreeNode::Profile(gi, _) => self.groups.get(gi),
        }
    }

    pub fn selected_profile(&self) -> Option<&Profile> {
        match self.tree_node_at(self.cursor)? {
            TreeNode::Profile(gi, pi) => self.groups.get(gi)?.profiles.get(pi),
            TreeNode::Group(_) => None,
        }
    }

    pub fn on_group(&self) -> bool {
        matches!(self.tree_node_at(self.cursor), Some(TreeNode::Group(_)))
    }

    pub fn tab_index(&self) -> usize {
        match self.tab {
            ActiveTab::Profiles => 0,
            ActiveTab::Routing => 1,
            ActiveTab::Traffic => 2,
            ActiveTab::Logs => 3,
            ActiveTab::Settings => 4,
        }
    }

    pub fn tab_from_index(idx: usize) -> ActiveTab {
        match idx {
            1 => ActiveTab::Routing,
            2 => ActiveTab::Traffic,
            3 => ActiveTab::Logs,
            4 => ActiveTab::Settings,
            _ => ActiveTab::Profiles,
        }
    }

    pub fn next_tab(&self) -> ActiveTab {
        Self::tab_from_index((self.tab_index() + 1) % 5)
    }

    pub fn prev_tab(&self) -> ActiveTab {
        let cur = self.tab_index();
        Self::tab_from_index(if cur == 0 { 4 } else { cur - 1 })
    }

    /// Only place that changes the active tab: it clears search state so a
    /// Settings query never leaks into Profiles, and normalises the focus.
    pub fn switch_tab(&mut self, target: ActiveTab) {
        self.tab = target;
        self.cancel_search();
        self.normalize_settings_focus();
    }

    pub fn cancel_search(&mut self) {
        self.search_mode = false;
        self.search_query = None;
        self.search_input.clear();
    }

    pub fn normalize_settings_focus(&mut self) {
        if self.tab != ActiveTab::Settings {
            self.focus = Focus::LeftPanel;
        } else if crate::ui::settings::settings_is_compact(
            self.last_area.width,
            self.layout.width_tier,
        ) {
            // Compact renders a single list: the tree panel does not exist.
            self.focus = Focus::RightPanel;
        } else if !matches!(self.focus, Focus::LeftPanel | Focus::RightPanel) {
            self.focus = Focus::LeftPanel;
        }
    }

    pub fn toggle_focus(&mut self) {
        match self.tab {
            ActiveTab::Profiles => {
                self.focus = match self.focus {
                    Focus::LeftPanel => {
                        if self.tree_node_at(self.cursor).is_some() {
                            Focus::RightPanel
                        } else {
                            Focus::LeftPanel
                        }
                    }
                    Focus::RightPanel => Focus::LeftPanel,
                    Focus::Popup => Focus::Popup,
                };
            }
            ActiveTab::Settings => {
                if crate::ui::settings::settings_is_compact(
                    self.last_area.width,
                    self.layout.width_tier,
                ) {
                    return;
                }
                self.focus = match self.focus {
                    Focus::LeftPanel => Focus::RightPanel,
                    Focus::RightPanel => Focus::LeftPanel,
                    Focus::Popup => Focus::Popup,
                };
            }
            _ => {}
        }
    }

    pub fn is_connected(&self) -> bool {
        self.connection_status.connection == "connected"
    }

    pub fn connected_id(&self) -> Option<(i32, i32)> {
        self.connection_status
            .profile
            .as_ref()
            .map(|p| (p.group_id, p.id))
    }

    pub fn connected_profile_name(&self) -> Option<&str> {
        self.connection_status
            .profile
            .as_ref()
            .map(|p| p.name.as_str())
    }

    pub fn clear_msg(&mut self) {
        self.last_msg = None;
    }
}
