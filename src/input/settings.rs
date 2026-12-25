use tokio::sync::mpsc;

use crate::antidpi::{default_packet_for_type, next_noise_type, next_packets};
use crate::autostart::{self, Backend};
use crate::config;
use crate::core_client::CoreClient;
use crate::core_client::protocol::{AntiDPIConfig, SetHwidData};
use crate::core_events::refresh_public_ip;
use crate::event_loop::AppEvent;
use crate::keymap::AppAction;
use crate::logger::{FileLogger, configure_logger};
use crate::settings::registry::{self, GroupId, Kind, SettingDef, SettingsId, Source};
use crate::testing::persist_and_sync_test_config;
use crate::ui::App;
use crate::ui::app::{ActiveTab, Focus, Popup};
use crate::ui::settings::{SettingsTreeRow, next_split_tunnel_mode, settings_is_compact};

async fn send_anti_dpi(app: &mut App, client: &CoreClient, cfg: AntiDPIConfig) {
    if let Err(e) = client.set_anti_dpi(&cfg).await {
        app.msg(format!("Error: {e}"));
    }
}

fn anti_dpi_unsupported(app: &mut App) {
    app.msg("Running core does not support anti-DPI; restart it with the new binary");
}

/// Apply only this setting's change to the latest `config.toml` under the
/// config lock, then refresh the in-memory copy from disk.
fn persist(
    app: &mut App,
    cfg: &mut config::AppConfig,
    change: impl FnOnce(&mut config::AppConfig),
) -> bool {
    match config::update_config(change) {
        Ok(updated) => {
            *cfg = updated;
            true
        }
        Err(e) => {
            app.msg(format!("Config not saved: {e}"));
            false
        }
    }
}

fn current(app: &App) -> &'static SettingDef {
    let compact = settings_is_compact(app.last_area.width, app.layout.width_tier);
    registry::by_id(app.settings_state.current_id(compact))
}

fn is_compact(app: &App) -> bool {
    settings_is_compact(app.last_area.width, app.layout.width_tier)
}

/// Persist the last visited Settings location without touching other fields.
pub(super) fn save_settings_location(app: &App, cfg: &mut config::AppConfig) {
    let section = app.settings_state.section.as_str().to_string();
    let group = app.settings_state.group.as_str().to_string();
    let expanded: Vec<String> = registry::sections()
        .iter()
        .filter(|s| app.settings_state.expanded.contains(&s.id))
        .map(|s| s.id.as_str().to_string())
        .collect();
    if cfg.last_settings_section == section
        && cfg.last_settings_group == group
        && cfg.last_settings_expanded == expanded
    {
        return;
    }
    match config::update_config(move |c| {
        c.last_settings_section = section;
        c.last_settings_group = group;
        c.last_settings_expanded = expanded;
    }) {
        Ok(updated) => *cfg = updated,
        Err(e) => log::warn!("failed to save settings location: {e}"),
    }
}

/// Persist the currently active tab for `startup-tab = last`.
pub(crate) fn save_last_tab(app: &App, cfg: &mut config::AppConfig) {
    let tab = app.tab.as_str().to_string();
    if cfg.last_tab == tab {
        return;
    }
    match config::update_config(move |c| c.last_tab = tab.clone()) {
        Ok(updated) => *cfg = updated,
        Err(e) => log::warn!("failed to save last tab: {e}"),
    }
}

fn unsupported_optional(app: &mut App, def: &SettingDef) -> bool {
    if def.source != Source::CoreOptional {
        return false;
    }
    match def.id {
        SettingsId::SocksPort | SettingsId::HttpPort => {
            if !app.proxy_ports_supported {
                app.msg(
                    "Running core does not support proxy ports; restart it with the new binary",
                );
                return true;
            }
            return false;
        }
        SettingsId::DisableThp => {
            if app.memory_settings.is_none() {
                app.msg(
                    "Running core does not support memory settings; restart it with the new binary",
                );
                return true;
            }
            return false;
        }
        _ => {}
    }
    let missing = match def.group {
        GroupId::AntiDpiMasks => app.anti_dpi.is_none(),
        GroupId::Warp => app.warp.is_none(),
        _ => app.network_settings.is_none(),
    };
    if !missing {
        return false;
    }
    if def.group == GroupId::AntiDpiMasks {
        anti_dpi_unsupported(app);
    } else if def.group == GroupId::Warp {
        app.msg("Running core does not support WARP; update whoisthat-core");
    } else {
        app.msg("Running core does not support network settings; restart it with the new binary");
    }
    true
}

pub(super) async fn handle(
    action: AppAction,
    app: &mut App,
    client: &CoreClient,
    cfg: &mut config::AppConfig,
    logger: &'static FileLogger,
    ip_tx: &mpsc::UnboundedSender<AppEvent>,
) -> Option<bool> {
    Some(match action {
        AppAction::StartSearch => {
            if app.tab != ActiveTab::Settings {
                return None;
            }
            app.cancel_search();
            app.search_mode = true;
            app.search_query = Some(String::new());
            app.settings_state.search_cursor = 0;
            false
        }
        AppAction::SettingsPrev => {
            let compact = is_compact(app);
            if !compact && app.focus == Focus::LeftPanel {
                app.settings_state.collapse_or_expand(false);
                save_settings_location(app, cfg);
            } else if current(app).id == SettingsId::Theme {
                let prev_theme = crate::ui::theme::cycle_theme_prev();
                if persist(app, cfg, |c| c.theme = prev_theme.to_string()) {
                    app.msg(format!("Theme: {}", crate::ui::theme::current_theme().name));
                }
            }
            false
        }
        AppAction::SettingsNext => {
            let compact = is_compact(app);
            if !compact && app.focus == Focus::LeftPanel {
                app.settings_state.collapse_or_expand(true);
                save_settings_location(app, cfg);
            } else if current(app).id == SettingsId::Theme {
                let next_theme = crate::ui::theme::cycle_theme();
                if persist(app, cfg, |c| c.theme = next_theme.to_string()) {
                    app.msg(format!("Theme: {}", crate::ui::theme::current_theme().name));
                }
            }
            false
        }
        AppAction::SettingsInfo => {
            if !is_compact(app) && app.focus == Focus::LeftPanel {
                return Some(false);
            }
            let id = current(app).id;
            app.popup = Some(Popup::SettingInfo { id, scroll: 0 });
            app.focus = Focus::Popup;
            false
        }
        AppAction::SettingsActivate => {
            let compact = is_compact(app);
            if !compact && app.focus == Focus::LeftPanel {
                let row = app
                    .settings_state
                    .tree_rows()
                    .get(app.settings_state.tree_cursor)
                    .copied();
                app.settings_state.activate_tree();
                save_settings_location(app, cfg);
                if matches!(row, Some(SettingsTreeRow::Group(..))) {
                    app.focus = Focus::RightPanel;
                }
                return Some(false);
            }
            let def = current(app);
            match def.kind {
                Kind::Toggle => apply_toggle(app, cfg, def, client, logger, ip_tx).await,
                Kind::Cycle => apply_cycle(app, cfg, def, client, logger, ip_tx).await,
                Kind::Editable => apply_editable(app, def),
                Kind::Action => apply_action(app, def, cfg, ip_tx).await,
                Kind::Display => {}
            }
            false
        }
        _ => return None,
    })
}

fn saved_autoconnect_target(app: &App, cfg: &config::AppConfig) -> (i32, i32) {
    if let Some(target) = &app.autoconnect_target {
        (target.group_id, target.id)
    } else if app.autoconnect_target_supported {
        (0, 0)
    } else {
        (cfg.last_group_id, cfg.last_profile_id)
    }
}

async fn apply_toggle(
    app: &mut App,
    cfg: &mut config::AppConfig,
    def: &SettingDef,
    client: &CoreClient,
    logger: &'static FileLogger,
    ip_tx: &mpsc::UnboundedSender<AppEvent>,
) {
    if unsupported_optional(app, def) {
        return;
    }
    match def.id {
        SettingsId::Autoconnect => {
            let enabled = !app.autoconnect_enabled;
            let (mut group_id, mut id) = saved_autoconnect_target(app, cfg);
            if enabled && id == 0 {
                if let Some(profile) = &app.connection_status.profile {
                    (group_id, id) = (profile.group_id, profile.id);
                } else {
                    app.msg("Connect a profile before enabling autoconnect.");
                    return;
                }
            }
            if let Err(e) = client
                .set_autoconnect(enabled, group_id, id, &app.autoconnect_mode)
                .await
            {
                app.msg(format!("Error: {e}"));
            }
        }
        SettingsId::ShowIp => {
            let show_ip = !app.show_ip;
            if persist(app, cfg, |c| c.show_ip = show_ip) {
                app.show_ip = show_ip;
                if show_ip {
                    refresh_public_ip(ip_tx.clone(), std::time::Duration::ZERO);
                } else {
                    app.public_ip = String::new();
                    app.public_ipv6 = String::new();
                }
            }
        }
        SettingsId::VerboseTuiLog => {
            app.log_enabled = !app.log_enabled;
            let log_enabled = app.log_enabled;
            configure_logger(logger, app.log_env_override || log_enabled, &app.log_level);
            if persist(app, cfg, |c| c.log_enabled = log_enabled) {
                app.msg(if app.log_enabled {
                    "Verbose TUI logging enabled"
                } else {
                    "TUI logging: warnings and errors only"
                });
            }
        }
        SettingsId::KillSwitch => {
            if !app.kill_switch_enabled && app.split_tunnel == "include" {
                app.msg("Disable split-tunnel include mode before enabling kill-switch");
                return;
            }
            // Wait for `kill-switch-updated` before changing what the UI shows:
            // an unconfirmed optimistic toggle made settings look "reset".
            if let Err(e) = client.set_kill_switch(!app.kill_switch_enabled).await {
                app.msg(format!("Error: {e}"));
            }
        }
        SettingsId::Warp => toggle_warp(app, client).await,
        SettingsId::AutoTestOnRefresh => {
            app.test_config.auto_test_on_subscribe = !app.test_config.auto_test_on_subscribe;
            persist_and_sync_test_config(app, cfg, client).await;
        }
        SettingsId::HwidEnabled => {
            if let Some(ref hw) = app.hwid_info
                && let Err(e) = client
                    .set_hwid(&SetHwidData {
                        enabled: Some(!hw.enabled),
                        ..Default::default()
                    })
                    .await
            {
                app.msg(format!("Error: {e}"));
            }
        }
        SettingsId::CheckUpdates => {
            app.check_updates = !app.check_updates;
            let check_updates = app.check_updates;
            if persist(app, cfg, |c| c.check_updates = check_updates) {
                app.msg(if app.check_updates {
                    "Update check enabled"
                } else {
                    "Update check disabled"
                });
            }
        }
        SettingsId::FragmentEnabled => {
            if let Some(mut next) = app.anti_dpi.clone() {
                next.fragment.enabled = !next.fragment.enabled;
                send_anti_dpi(app, client, next).await;
            }
        }
        SettingsId::NoiseEnabled => {
            if let Some(mut next) = app.anti_dpi.clone() {
                next.noise.enabled = !next.noise.enabled;
                send_anti_dpi(app, client, next).await;
            }
        }
        SettingsId::DisableThp => {
            if let Some(mut next) = app.memory_settings.clone() {
                next.disable_transparent_huge_pages = !next.disable_transparent_huge_pages;
                if let Err(e) = client.set_memory_settings(&next).await {
                    app.msg(format!("Error: {e}"));
                }
            }
        }
        SettingsId::Mouse => {
            let enabled = !app.mouse_enabled;
            if persist(app, cfg, |c| c.mouse = enabled) {
                app.mouse_enabled = enabled;
                app.msg(format!(
                    "Mouse support: {} (restart TUI to apply)",
                    if enabled { "on" } else { "off" }
                ));
            }
        }
        SettingsId::LogsAutoScroll => {
            let enabled = !app.logs_autoscroll;
            if persist(app, cfg, |c| c.logs_autoscroll = enabled) {
                app.logs_autoscroll = enabled;
                app.logs_state.apply_defaults(
                    &app.logs_default_level,
                    &app.logs_default_source,
                    app.logs_autoscroll,
                );
                app.msg(format!(
                    "Log auto-scroll: {}",
                    if enabled { "on" } else { "off" }
                ));
            }
        }
        _ => unreachable!("non-toggle id in apply_toggle"),
    }
}

/// Non-optimistic WARP toggle: the row changes on `WarpUpdated` (or a rejected
/// `set-warp-failed` warning) rather than assuming the core accepted it.
async fn toggle_warp(app: &mut App, client: &CoreClient) {
    let Some(w) = app.warp.as_ref() else {
        unsupported_optional(app, registry::by_id(SettingsId::Warp));
        return;
    };
    if !w.error.is_empty() {
        app.msg("WARP profile has an error; clear or restore it first");
        return;
    }
    if !w.configured {
        app.msg("Import a WARP profile first");
        app.popup = Some(Popup::WarpImport {
            input: String::new(),
            cursor: 0,
        });
        app.focus = Focus::Popup;
        return;
    }
    if let Err(e) = client.set_warp(Some(!w.enabled), None, false).await {
        app.msg(format!("Error: {e}"));
    }
}

async fn apply_cycle(
    app: &mut App,
    cfg: &mut config::AppConfig,
    def: &SettingDef,
    client: &CoreClient,
    logger: &'static FileLogger,
    ip_tx: &mpsc::UnboundedSender<AppEvent>,
) {
    if unsupported_optional(app, def) {
        return;
    }
    match def.id {
        SettingsId::AutoconnectMode => {
            let modes = ["proxy", "tun"];
            let current = modes
                .iter()
                .position(|m| *m == app.autoconnect_mode.as_str())
                .unwrap_or(0);
            let new_mode = modes[(current + 1) % modes.len()];
            let (group_id, id) = saved_autoconnect_target(app, cfg);
            if let Err(e) = client
                .set_autoconnect(app.autoconnect_enabled, group_id, id, new_mode)
                .await
            {
                app.msg(format!("Error: {e}"));
            }
        }
        SettingsId::TrafficUnits => {
            let opts = ["bytes", "bits"];
            let cur = opts
                .iter()
                .position(|o| *o == app.traffic_units.as_str())
                .unwrap_or(0);
            let next = opts[(cur + 1) % opts.len()].to_string();
            if persist(app, cfg, |c| c.traffic_units = next.clone()) {
                app.traffic_units = next.clone();
                crate::ui::app::set_traffic_bits(next == "bits");
                app.msg(format!("Traffic units: {next}"));
            }
        }
        SettingsId::TrafficWindow => {
            let opts = [60u32, 120, 300];
            let cur = opts
                .iter()
                .position(|v| *v == app.traffic_window_secs)
                .unwrap_or(0);
            let next = opts[(cur + 1) % opts.len()];
            if persist(app, cfg, |c| c.traffic_window = next) {
                app.traffic_window_secs = next;
                app.traffic_history.resize_window(next as usize);
                app.msg(format!("Traffic window: {next}s"));
            }
        }
        SettingsId::LogsDefaultLevel => {
            let opts = ["all", "error", "warn", "info", "debug", "trace"];
            let cur = opts
                .iter()
                .position(|o| *o == app.logs_default_level.as_str())
                .unwrap_or(0);
            let next = opts[(cur + 1) % opts.len()].to_string();
            if persist(app, cfg, |c| c.logs_default_level = next.clone()) {
                app.logs_default_level = next.clone();
                app.logs_state.apply_defaults(
                    &app.logs_default_level,
                    &app.logs_default_source,
                    app.logs_autoscroll,
                );
                app.msg(format!("Default log level: {next}"));
            }
        }
        SettingsId::LogsDefaultSource => {
            let opts = ["core", "tui"];
            let cur = opts
                .iter()
                .position(|o| *o == app.logs_default_source.as_str())
                .unwrap_or(0);
            let next = opts[(cur + 1) % opts.len()].to_string();
            if persist(app, cfg, |c| c.logs_default_source = next.clone()) {
                app.logs_default_source = next.clone();
                app.logs_state.apply_defaults(
                    &app.logs_default_level,
                    &app.logs_default_source,
                    app.logs_autoscroll,
                );
                app.msg(format!("Default log source: {next}"));
            }
        }
        SettingsId::StartupTab => {
            let opts = ["profiles", "routing", "traffic", "logs", "settings", "last"];
            let cur = opts
                .iter()
                .position(|o| *o == app.startup_tab.as_str())
                .unwrap_or(0);
            let next = opts[(cur + 1) % opts.len()].to_string();
            if persist(app, cfg, |c| c.startup_tab = next.clone()) {
                app.startup_tab = next.clone();
                app.msg(format!("Startup tab: {next}"));
            }
        }
        SettingsId::Symbols => {
            let opts = ["unicode", "ascii"];
            let cur = opts
                .iter()
                .position(|o| *o == app.symbols.as_str())
                .unwrap_or(0);
            let next = opts[(cur + 1) % opts.len()].to_string();
            if persist(app, cfg, |c| c.symbols = next.clone()) {
                app.symbols = next.clone();
                crate::ui::symbols::set_ascii(next == "ascii");
                app.msg(format!("Symbol set: {next}"));
            }
        }
        SettingsId::IpLookup => {
            let (next, provider) = next_ip_lookup(&app.ip_lookup, &app.ip_provider);
            let saved_provider = provider.clone();
            let saved_lookup = next.clone();
            if persist(app, cfg, move |c| {
                c.ip_lookup = saved_lookup;
                c.ip_provider = saved_provider;
            }) {
                app.ip_lookup = next.clone();
                app.ip_provider = provider;
                app.public_ip.clear();
                app.public_ipv6.clear();
                refresh_public_ip(ip_tx.clone(), std::time::Duration::ZERO);
                app.msg(format!("IP lookup: {next}"));
            }
        }
        SettingsId::IpProvider => {
            let next = next_ip_provider(&app.ip_lookup, &app.ip_provider);
            if persist(app, cfg, |c| c.ip_provider = next.clone()) {
                app.ip_provider = next.clone();
                app.public_ip.clear();
                app.public_ipv6.clear();
                refresh_public_ip(ip_tx.clone(), std::time::Duration::ZERO);
                app.msg(format!("IP provider: {next}"));
            }
        }
        SettingsId::CoreLogLevel => {
            let levels = ["error", "warn", "info", "debug", "trace"];
            let current = if app.core_log_level.is_empty() {
                app.log_level.as_str()
            } else {
                app.core_log_level.as_str()
            };
            let cur = levels.iter().position(|l| *l == current).unwrap_or(1);
            let next = levels[(cur + 1) % levels.len()].to_string();
            let saved = persist(app, cfg, |c| c.core_log_level = next.clone());
            if saved {
                app.core_log_level = next.clone();
            }
            if let Err(e) = client.set_log_level(&next).await {
                app.msg(format!("Error: {e}"));
            } else if saved {
                app.msg(format!("Core log level: {next}"));
            }
        }
        SettingsId::Theme => {
            let next_theme = crate::ui::theme::cycle_theme();
            if persist(app, cfg, |c| c.theme = next_theme.to_string()) {
                app.msg(format!("Theme: {}", crate::ui::theme::current_theme().name));
            }
        }
        SettingsId::LogLevel => {
            let levels = ["error", "warn", "info", "debug", "trace"];
            let current = levels
                .iter()
                .position(|l| *l == app.log_level.as_str())
                .unwrap_or(1);
            app.log_level = levels[(current + 1) % levels.len()].to_string();
            let level = app.log_level.clone();
            let saved = persist(app, cfg, |c| c.log_level = level);
            configure_logger(
                logger,
                app.log_env_override || cfg.log_enabled,
                &app.log_level,
            );
            let core_applied = if app.core_log_level.is_empty() || app.log_env_override {
                match client.set_log_level(&app.log_level).await {
                    Ok(()) => true,
                    Err(e) => {
                        log::warn!("failed to set core log level: {e}");
                        if saved {
                            app.msg(format!("Core log level not applied: {e}"));
                        }
                        false
                    }
                }
            } else {
                true
            };
            if core_applied && saved {
                app.msg(format!("Log level: {}", app.log_level));
            }
        }
        SettingsId::SplitTunnel => {
            let next = next_split_tunnel_mode(&app.split_tunnel);
            if next == "include" && app.kill_switch_enabled {
                app.msg("Disable kill-switch before enabling include mode");
                return;
            }
            if let Err(e) = client.set_split_tunnel(next).await {
                app.msg(format!("Error: {e}"));
            }
        }
        SettingsId::TestMethod => {
            let methods = ["tcp", "http-get", "http-head"];
            let current = methods
                .iter()
                .position(|m| *m == app.test_method.as_str())
                .unwrap_or(1);
            app.test_method = methods[(current + 1) % methods.len()].to_string();
            let method = app.test_method.clone();
            persist(app, cfg, |c| c.test_method = method);
        }
        SettingsId::TestSamples => {
            let opts = [1, 3, 5, 10];
            let cur = opts
                .iter()
                .position(|&v| v == app.test_config.samples_per_test)
                .unwrap_or(1);
            app.test_config.samples_per_test = opts[(cur + 1) % opts.len()];
            persist_and_sync_test_config(app, cfg, client).await;
        }
        SettingsId::TestConcurrency => {
            let opts = [4, 8, 16, 32, 64];
            let cur = opts
                .iter()
                .position(|&v| v == app.test_config.concurrency)
                .unwrap_or(2);
            app.test_config.concurrency = opts[(cur + 1) % opts.len()];
            persist_and_sync_test_config(app, cfg, client).await;
        }
        SettingsId::TestTimeout => {
            let opts = [3, 5, 10, 15];
            let cur = opts
                .iter()
                .position(|&v| v == app.test_config.timeout_seconds)
                .unwrap_or(1);
            app.test_config.timeout_seconds = opts[(cur + 1) % opts.len()];
            persist_and_sync_test_config(app, cfg, client).await;
        }
        SettingsId::TestEndpoint => {
            let opts = [
                ("cloudflare", "https://cp.cloudflare.com/generate_204"),
                ("gstatic", "https://www.gstatic.com/generate_204"),
                ("bing", "https://www.bing.com/"),
            ];
            let cur = opts
                .iter()
                .position(|(_, url)| *url == app.test_config.test_endpoint)
                .unwrap_or(0);
            app.test_config.test_endpoint = opts[(cur + 1) % opts.len()].1.to_string();
            persist_and_sync_test_config(app, cfg, client).await;
        }
        SettingsId::FragmentPackets => {
            if let Some(mut next) = app.anti_dpi.clone() {
                next.fragment.packets = next_packets(&next.fragment.packets).to_string();
                send_anti_dpi(app, client, next).await;
            }
        }
        SettingsId::NoiseType => {
            if let Some(mut next) = app.anti_dpi.clone() {
                let noise_type = next_noise_type(&next.noise.noise_type).to_string();
                next.noise.packet = default_packet_for_type(&noise_type).to_string();
                next.noise.noise_type = noise_type;
                send_anti_dpi(app, client, next).await;
            }
        }
        _ => unreachable!("non-cycle id in apply_cycle"),
    }
}

fn next_ip_lookup(current: &str, provider: &str) -> (String, String) {
    let opts = crate::net_info::IP_LOOKUPS;
    let cur = opts
        .iter()
        .position(|o| o.eq_ignore_ascii_case(current))
        .unwrap_or(0);
    let next = opts[(cur + 1) % opts.len()].to_string();
    let provider = if crate::net_info::is_supported_provider(&next, provider) {
        provider.to_string()
    } else {
        crate::net_info::DEFAULT_IP_PROVIDER.to_string()
    };
    (next, provider)
}

fn next_ip_provider(lookup: &str, current: &str) -> String {
    let opts = crate::net_info::providers_for_lookup(lookup);
    let cur = opts
        .iter()
        .position(|o| o.eq_ignore_ascii_case(current))
        .unwrap_or(0);
    opts[(cur + 1) % opts.len()].to_string()
}

fn apply_editable(app: &mut App, def: &SettingDef) {
    if unsupported_optional(app, def) {
        return;
    }
    let input = match def.id {
        SettingsId::TunName => app.tun_name.clone(),
        SettingsId::Terminal => app.terminal.clone(),
        SettingsId::UserAgent => app
            .hwid_info
            .as_ref()
            .map(|h| h.user_agent.clone())
            .unwrap_or_default(),
        SettingsId::FragmentLength => app
            .anti_dpi
            .as_ref()
            .map(|a| a.fragment.length.clone())
            .unwrap_or_default(),
        SettingsId::FragmentInterval => app
            .anti_dpi
            .as_ref()
            .map(|a| a.fragment.interval.clone())
            .unwrap_or_default(),
        SettingsId::NoisePacket => app
            .anti_dpi
            .as_ref()
            .map(|a| a.noise.packet.clone())
            .unwrap_or_default(),
        SettingsId::NoiseDelay => app
            .anti_dpi
            .as_ref()
            .map(|a| a.noise.delay.clone())
            .unwrap_or_default(),
        SettingsId::TunMtu => app
            .network_settings
            .as_ref()
            .map(|n| n.tun_mtu.to_string())
            .unwrap_or_default(),
        SettingsId::SocksPort => app
            .proxy_ports
            .as_ref()
            .map(|p| p.socks_port.to_string())
            .unwrap_or_default(),
        SettingsId::HttpPort => app
            .proxy_ports
            .as_ref()
            .map(|p| p.http_port.to_string())
            .unwrap_or_default(),
        SettingsId::DnsServers => app
            .network_settings
            .as_ref()
            .map(|n| n.dns_servers.join(", "))
            .unwrap_or_default(),
        _ => unreachable!("non-editable id in apply_editable"),
    };
    let cursor = input.chars().count();
    app.popup = Some(Popup::EditSetting {
        id: def.id,
        input,
        cursor,
    });
    app.focus = Focus::Popup;
}

pub(crate) async fn apply_autostart_choice(app: &mut App, next: Option<Backend>) {
    let result = tokio::task::spawn_blocking(move || match next {
        None => autostart::disable(),
        Some(backend) => autostart::enable(backend),
    })
    .await;
    match result {
        Ok(Ok(())) => {
            let status = autostart::status();
            app.autostart_backend = status.backend.map(|b| b.name().to_string());
            app.autostart_enabled = status.enabled;
            app.autostart_available = !status.available.is_empty();
            app.msg(match next {
                None => "Autostart disabled".to_string(),
                Some(backend) => format!("Autostart: {}", backend.name()),
            });
        }
        Ok(Err(e)) => app.msg(format!("Error: {e}")),
        Err(e) => app.msg(format!("Error: {e}")),
    }
}

async fn apply_action(
    app: &mut App,
    def: &SettingDef,
    cfg: &mut config::AppConfig,
    ip_tx: &mpsc::UnboundedSender<AppEvent>,
) {
    match def.id {
        SettingsId::WarpImport => {
            let Some(w) = app.warp.as_ref() else {
                app.msg("Running core does not support WARP; update whoisthat-core");
                return;
            };
            if !w.error.is_empty() {
                app.msg("WARP profile has an error; clear or restore it first");
                return;
            }
            app.popup = Some(Popup::WarpImport {
                input: String::new(),
                cursor: 0,
            });
            app.focus = Focus::Popup;
        }
        SettingsId::WarpClear => {
            let Some(w) = app.warp.as_ref() else {
                app.msg("Running core does not support WARP; update whoisthat-core");
                return;
            };
            if !w.configured && w.error.is_empty() {
                app.msg("No saved WARP profile to clear");
                return;
            }
            app.popup = Some(Popup::ConfirmClearWarp);
            app.focus = Focus::Popup;
        }
        SettingsId::Autostart => {
            if !app.autostart_available {
                app.msg("Autostart unavailable: no backend detected");
                return;
            }
            let current = autostart::status();
            if current.available.is_empty() {
                app.msg("Autostart unavailable: no backend detected");
                return;
            }
            let mut order: Vec<Option<Backend>> = vec![None];
            order.extend(current.available.iter().copied().map(Some));
            let active = if current.enabled {
                current.backend
            } else {
                None
            };
            let index = order
                .iter()
                .position(|candidate| *candidate == active)
                .unwrap_or(0);
            app.popup = Some(Popup::AutostartPicker { cursor: index });
            app.focus = Focus::Popup;
        }
        SettingsId::CheckUpdatesNow => {
            if std::env::var("WHOISTHAT_NO_UPDATE_CHECK").as_deref() == Ok("1") {
                app.msg("Update check disabled by WHOISTHAT_NO_UPDATE_CHECK");
                return;
            }
            if std::env::var("WHOISTHAT_TEST_MODE").as_deref() == Ok("1") {
                app.msg("Update check disabled in test mode");
                return;
            }
            let exe = std::env::current_exe().unwrap_or_default();
            if crate::update_check::is_dev_build(&exe) {
                app.msg("Development build: update checks are disabled");
                return;
            }
            crate::update_check::spawn_manual(cfg.skipped_version.clone(), ip_tx.clone());
            app.msg("Checking for updates...");
        }
        SettingsId::ClearSkippedVersion => {
            if app.skipped_version.is_empty() {
                app.msg("No skipped version");
                return;
            }
            match config::update_config(|c| c.skipped_version.clear()) {
                Ok(updated) => {
                    *cfg = updated;
                    app.skipped_version.clear();
                    app.msg("Skipped version cleared");
                }
                Err(e) => app.msg(format!("Error: {e}")),
            }
        }
        SettingsId::ForceKillSwitch => {
            if !app.kill_switch_enabled && !app.kill_switch_armed {
                app.msg("Kill-switch is not enabled");
                return;
            }
            app.popup = Some(Popup::ConfirmForceKillSwitch);
            app.focus = Focus::Popup;
        }
        SettingsId::ResetHwid => {
            app.popup = Some(Popup::ConfirmResetHwid);
            app.focus = Focus::Popup;
        }
        _ => unreachable!("non-action id in apply_action"),
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::core_client::connection::{CoreConnection, CoreReadHalf};
    use crate::core_client::protocol::{NetworkSettings, TestConfig, WarpState};
    use std::time::Duration;
    use tokio::net::UnixStream;

    fn make_app() -> App {
        App::new(
            false,
            false,
            "warn".into(),
            "http-get".into(),
            "whoisthattun".into(),
            false,
            TestConfig::default(),
        )
    }

    fn warp(enabled: bool) -> WarpState {
        WarpState {
            enabled,
            active: false,
            pending: false,
            configured: true,
            endpoint: String::new(),
            addresses: Vec::new(),
            mtu: 0,
            error: String::new(),
        }
    }

    fn fake_client() -> (CoreClient, CoreReadHalf, CoreReadHalf) {
        let (client_stream, server_stream) = UnixStream::pair().unwrap();
        let (client_read, write) = CoreConnection::from_unix(client_stream).into_split();
        let (peer_read, _) = CoreConnection::from_unix(server_stream).into_split();
        (CoreClient::new(write), client_read, peer_read)
    }

    #[test]
    fn ip_lookup_cycles_and_resets_unsupported_provider() {
        assert_eq!(
            next_ip_lookup("dns", "opendns"),
            ("stun".to_string(), "cloudflare".to_string())
        );
        assert_eq!(
            next_ip_lookup("stun", "twilio"),
            ("dns".to_string(), "cloudflare".to_string())
        );
        assert_eq!(
            next_ip_lookup("stun", "google"),
            ("dns".to_string(), "google".to_string())
        );
        assert_eq!(
            next_ip_lookup("STUN", "Google"),
            ("dns".to_string(), "Google".to_string())
        );
        assert_eq!(next_ip_provider("dns", "cloudflare"), "google");
        assert_eq!(next_ip_provider("dns", "opendns"), "cloudflare");
        assert_eq!(next_ip_provider("dns", "OpenDNS"), "cloudflare");
        assert_eq!(next_ip_provider("stun", "cloudflare"), "google");
        assert_eq!(next_ip_provider("stun", "twilio"), "cloudflare");
    }

    #[test]
    fn warp_unsupported_only_when_warp_missing() {
        let def = registry::by_id(SettingsId::Warp);
        let mut app = make_app();
        // Old core that already supports network settings but not WARP.
        app.network_settings = Some(NetworkSettings::default());
        assert!(unsupported_optional(&mut app, def));
        let msg = app.last_msg.as_ref().map(|(m, _)| m.as_str()).unwrap_or("");
        assert!(msg.contains("WARP"), "{msg}");
        assert_eq!(
            crate::ui::settings::value_for(SettingsId::Warp, &app),
            "unsupported (core)"
        );

        app.warp = Some(warp(false));
        app.last_msg = None;
        assert!(!unsupported_optional(&mut app, def));
        assert!(app.last_msg.is_none());
    }

    #[tokio::test]
    async fn warp_toggle_on_old_core_sends_nothing() {
        let (client, _client_read, mut peer_read) = fake_client();
        let mut app = make_app();
        app.network_settings = Some(NetworkSettings::default());

        toggle_warp(&mut app, &client).await;

        assert!(
            tokio::time::timeout(Duration::from_millis(150), peer_read.recv())
                .await
                .is_err(),
            "set-warp must not be sent to a core without WARP support"
        );
        assert!(app.warp.is_none());
        assert!(
            app.last_msg
                .as_ref()
                .is_some_and(|(m, _)| m.contains("does not support WARP"))
        );
    }

    #[tokio::test]
    async fn warp_toggle_sends_inverse_enabled_without_optimistic_mutation() {
        let (client, _client_read, mut peer_read) = fake_client();
        let mut app = make_app();
        app.warp = Some(warp(false));

        toggle_warp(&mut app, &client).await;
        let msg = tokio::time::timeout(Duration::from_secs(1), peer_read.recv())
            .await
            .expect("timed out waiting for set-warp")
            .expect("peer closed");
        assert_eq!(msg.msg, "set-warp");
        assert_eq!(msg.data["enabled"], true);
        assert!(msg.data.get("wireguard_config").is_none());
        assert!(msg.data.get("private_key").is_none());
        // Not optimistic: waits for `warp-updated` / `application-state`.
        assert!(!app.warp.as_ref().unwrap().enabled);

        app.apply_warp_state(warp(true));
        assert!(app.warp.as_ref().unwrap().enabled);
        toggle_warp(&mut app, &client).await;
        let msg = tokio::time::timeout(Duration::from_secs(1), peer_read.recv())
            .await
            .expect("timed out waiting for set-warp off")
            .expect("peer closed");
        assert_eq!(msg.msg, "set-warp");
        assert_eq!(msg.data["enabled"], false);
        assert!(app.warp.as_ref().unwrap().enabled);
    }

    #[tokio::test]
    async fn warp_toggle_without_profile_opens_import_popup() {
        let (client, _client_read, mut peer_read) = fake_client();
        let mut app = make_app();
        app.warp = Some(WarpState {
            configured: false,
            ..warp(false)
        });

        toggle_warp(&mut app, &client).await;

        assert!(
            tokio::time::timeout(Duration::from_millis(150), peer_read.recv())
                .await
                .is_err(),
            "set-warp must not be sent without a saved profile"
        );
        assert!(matches!(app.popup, Some(Popup::WarpImport { .. })));
        assert_eq!(app.focus, Focus::Popup);
        assert!(
            app.last_msg
                .as_ref()
                .is_some_and(|(m, _)| m.contains("Import a WARP profile first"))
        );
    }

    #[tokio::test]
    async fn warp_toggle_with_error_profile_does_not_open_import() {
        let (client, _client_read, mut peer_read) = fake_client();
        let mut app = make_app();
        app.warp = Some(WarpState {
            configured: false,
            error: "decrypt failed".into(),
            ..warp(false)
        });

        toggle_warp(&mut app, &client).await;

        assert!(
            tokio::time::timeout(Duration::from_millis(150), peer_read.recv())
                .await
                .is_err()
        );
        assert!(app.popup.is_none());
        assert!(
            app.last_msg
                .as_ref()
                .is_some_and(|(m, _)| m.contains("clear or restore it first"))
        );
    }

    #[tokio::test]
    async fn warp_actions_open_import_and_clear_popups() {
        let (_client, _client_read, _peer_read) = fake_client();
        let mut cfg = config::AppConfig::default();
        let (ip_tx, _ip_rx) = mpsc::unbounded_channel();
        let mut app = make_app();
        let import_def = registry::by_id(SettingsId::WarpImport);
        let clear_def = registry::by_id(SettingsId::WarpClear);

        // Unsupported core: no popup, actionable message.
        apply_action(&mut app, import_def, &mut cfg, &ip_tx).await;
        assert!(app.popup.is_none());
        assert!(
            app.last_msg
                .as_ref()
                .is_some_and(|(m, _)| m.contains("does not support WARP"))
        );

        app.warp = Some(warp(false));
        apply_action(&mut app, import_def, &mut cfg, &ip_tx).await;
        assert!(matches!(app.popup, Some(Popup::WarpImport { .. })));
        assert_eq!(app.focus, Focus::Popup);

        // Corrupted profile cannot be replaced by import; clear/restore first.
        app.popup = None;
        app.warp = Some(WarpState {
            configured: false,
            error: "decrypt failed".into(),
            ..warp(false)
        });
        apply_action(&mut app, import_def, &mut cfg, &ip_tx).await;
        assert!(app.popup.is_none());
        assert!(
            app.last_msg
                .as_ref()
                .is_some_and(|(m, _)| m.contains("clear or restore it first"))
        );

        app.warp = Some(warp(false));
        app.popup = None;
        app.focus = Focus::RightPanel;
        apply_action(&mut app, clear_def, &mut cfg, &ip_tx).await;
        assert!(matches!(app.popup, Some(Popup::ConfirmClearWarp)));
        assert_eq!(app.focus, Focus::Popup);

        // Configured false with no error: nothing to clear.
        app.popup = None;
        app.warp = Some(WarpState {
            configured: false,
            ..warp(false)
        });
        apply_action(&mut app, clear_def, &mut cfg, &ip_tx).await;
        assert!(app.popup.is_none());
        assert!(
            app.last_msg
                .as_ref()
                .is_some_and(|(m, _)| m.contains("No saved WARP profile"))
        );
    }

    #[tokio::test]
    async fn compact_activation_at_70_columns_edits_the_visible_row() {
        let (client, _client_read, mut peer_read) = fake_client();
        let (logger, log_path) = crate::logger::tmp_logger("settings-compact-70");
        let (ip_tx, _ip_rx) = mpsc::unbounded_channel();
        let mut app = make_app();
        let mut cfg = config::AppConfig::default();
        app.tab = ActiveTab::Settings;
        app.focus = Focus::LeftPanel;
        app.last_area = ratatui::layout::Rect::new(0, 0, 70, 30);
        app.hwid_info = Some(crate::core_client::protocol::HwidData {
            enabled: true,
            hwid: "test".into(),
            user_agent: "test".into(),
            platform: String::new(),
            kernel: String::new(),
            model: String::new(),
        });
        app.settings_state.compact_cursor =
            crate::ui::settings::value_index(SettingsId::HwidEnabled);

        handle(
            AppAction::SettingsActivate,
            &mut app,
            &client,
            &mut cfg,
            logger,
            &ip_tx,
        )
        .await;

        let msg = tokio::time::timeout(Duration::from_secs(1), peer_read.recv())
            .await
            .expect("timed out waiting for set-hwid")
            .expect("peer closed");
        assert_eq!(msg.msg, "set-hwid");
        assert_eq!(msg.data["enabled"], false);
        assert_eq!(app.settings_state.tree_cursor, 1);
        std::fs::remove_dir_all(log_path.parent().unwrap()).ok();
    }

    #[tokio::test]
    async fn settings_ipc_errors_are_surfaced() {
        let (client, _client_read, peer_read) = fake_client();
        let (logger, log_path) = crate::logger::tmp_logger("settings-ipc-error");
        let (ip_tx, _ip_rx) = mpsc::unbounded_channel();
        let mut app = make_app();
        let mut cfg = config::AppConfig::default();
        app.hwid_info = Some(crate::core_client::protocol::HwidData {
            enabled: true,
            hwid: "test".into(),
            user_agent: "test".into(),
            platform: String::new(),
            kernel: String::new(),
            model: String::new(),
        });
        drop(peer_read);

        apply_toggle(
            &mut app,
            &mut cfg,
            registry::by_id(SettingsId::HwidEnabled),
            &client,
            logger,
            &ip_tx,
        )
        .await;

        assert!(
            app.last_msg
                .as_ref()
                .is_some_and(|(m, _)| m.starts_with("Error:")),
            "missing IPC error message: {:?}",
            app.last_msg
        );
        std::fs::remove_dir_all(log_path.parent().unwrap()).ok();
    }

    #[tokio::test]
    async fn kill_switch_and_include_conflict_is_rejected_in_tui() {
        let (client, _client_read, mut peer_read) = fake_client();
        let (logger, log_path) = crate::logger::tmp_logger("settings-conflict");
        let (ip_tx, _ip_rx) = mpsc::unbounded_channel();
        let mut app = make_app();
        let mut cfg = config::AppConfig::default();
        app.kill_switch_enabled = true;
        app.split_tunnel = "exclude".into();

        apply_cycle(
            &mut app,
            &mut cfg,
            registry::by_id(SettingsId::SplitTunnel),
            &client,
            logger,
            &ip_tx,
        )
        .await;

        assert_eq!(app.split_tunnel, "exclude");
        assert!(
            app.last_msg
                .as_ref()
                .is_some_and(|(m, _)| m.contains("Disable kill-switch"))
        );
        assert!(
            tokio::time::timeout(Duration::from_millis(100), peer_read.recv())
                .await
                .is_err()
        );

        app.kill_switch_enabled = false;
        app.split_tunnel = "include".into();
        app.last_msg = None;
        apply_toggle(
            &mut app,
            &mut cfg,
            registry::by_id(SettingsId::KillSwitch),
            &client,
            logger,
            &ip_tx,
        )
        .await;
        assert!(!app.kill_switch_enabled);
        assert!(
            app.last_msg
                .as_ref()
                .is_some_and(|(m, _)| m.contains("include mode"))
        );
        assert!(
            tokio::time::timeout(Duration::from_millis(100), peer_read.recv())
                .await
                .is_err()
        );
        std::fs::remove_dir_all(log_path.parent().unwrap()).ok();
    }

    #[tokio::test]
    async fn reset_hwid_action_opens_confirmation_popup() {
        let (_client, _client_read, mut peer_read) = fake_client();
        let mut cfg = config::AppConfig::default();
        let (ip_tx, _ip_rx) = mpsc::unbounded_channel();
        let mut app = make_app();
        let def = registry::by_id(SettingsId::ResetHwid);
        apply_action(&mut app, def, &mut cfg, &ip_tx).await;
        assert!(matches!(app.popup, Some(Popup::ConfirmResetHwid)));
        assert_eq!(app.focus, Focus::Popup);
        assert!(
            tokio::time::timeout(Duration::from_millis(100), peer_read.recv())
                .await
                .is_err()
        );
    }
}
