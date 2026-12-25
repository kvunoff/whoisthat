use crossterm::event::{self, KeyCode};

use crate::config;
use crate::core_client::CoreClient;
use crate::core_client::protocol::{ProfileID, SetHwidData};
use crate::logfile::ClearAction;
use crate::logger::FileLogger;
use crate::settings::registry::SettingsId;
use crate::text_edit::edit_text_field;
use crate::ui::App;
use crate::ui::app::{ActiveTab, Focus, Popup};
use crate::ui::logs::LogSource;

use super::editors;

fn apply_restored_config(
    app: &mut App,
    cfg: &mut crate::config::AppConfig,
    logger: &'static FileLogger,
    restored: crate::config::AppConfig,
) {
    let ip_settings_changed = app.show_ip != restored.show_ip
        || app.ip_lookup != restored.ip_lookup
        || app.ip_provider != restored.ip_provider;
    let env_override = app.log_env_override;
    let active_log_level = if env_override {
        app.log_level.clone()
    } else {
        restored.log_level.clone()
    };
    let active_log_enabled = env_override || restored.log_enabled;
    *cfg = restored;
    app.show_ip = cfg.show_ip;
    app.ip_lookup = cfg.ip_lookup.clone();
    app.ip_provider = cfg.ip_provider.clone();
    app.check_updates = cfg.check_updates;
    app.log_enabled = active_log_enabled;
    app.log_level = active_log_level;
    app.core_log_level = cfg.core_log_level.clone();
    app.terminal = cfg.terminal.clone();
    app.skipped_version = cfg.skipped_version.clone();
    app.startup_tab = cfg.startup_tab.clone();
    app.traffic_units = cfg.traffic_units.clone();
    app.traffic_window_secs = cfg.traffic_window;
    app.logs_default_level = cfg.logs_default_level.clone();
    app.logs_default_source = cfg.logs_default_source.clone();
    app.logs_autoscroll = cfg.logs_autoscroll;
    app.symbols = cfg.symbols.clone();
    app.mouse_enabled = cfg.mouse;
    crate::ui::symbols::set_ascii(cfg.symbols == "ascii");
    crate::ui::app::set_traffic_bits(cfg.traffic_units == "bits");
    app.traffic_history
        .resize_window(cfg.traffic_window as usize);
    app.logs_state.apply_defaults(
        &cfg.logs_default_level,
        &cfg.logs_default_source,
        cfg.logs_autoscroll,
    );
    app.test_method = cfg.test_method.clone();
    if ip_settings_changed {
        app.public_ip.clear();
        app.public_ipv6.clear();
    }
    crate::ui::theme::set_theme(&cfg.theme);
    crate::logger::configure_logger(logger, app.log_enabled, &app.log_level);
    app.settings_state.restore(
        &cfg.last_settings_section,
        &cfg.last_settings_group,
        &cfg.last_settings_expanded,
    );
}

pub(crate) async fn handle_popup_input(
    app: &mut App,
    client: &CoreClient,
    key: event::KeyEvent,
    cfg: &mut crate::config::AppConfig,
    logger: &'static FileLogger,
) -> bool {
    match app.popup.take() {
        Some(Popup::TabSwitcher { mut cursor }) => match key.code {
            KeyCode::Esc | KeyCode::Char('q') => {
                app.popup = None;
                app.focus = Focus::LeftPanel;
            }
            KeyCode::Char('k') | KeyCode::Up | KeyCode::BackTab => {
                cursor = if cursor == 0 { 4 } else { cursor - 1 };
                app.popup = Some(Popup::TabSwitcher { cursor });
            }
            KeyCode::Char('j') | KeyCode::Down | KeyCode::Tab => {
                cursor = (cursor + 1) % 5;
                app.popup = Some(Popup::TabSwitcher { cursor });
            }
            KeyCode::Enter => {
                let target = App::tab_from_index(cursor);
                app.switch_tab(target);
                crate::input::settings::save_last_tab(app, cfg);
                app.popup = None;
                if target == ActiveTab::Routing {
                    app.routing_popup = None;
                    app.sync_routing_group_to_connected();
                    let gid = app.routing_page_group_id();
                    let _ = client.get_routing(gid).await;
                }
            }
            KeyCode::Char('1') => {
                app.switch_tab(ActiveTab::Profiles);
                crate::input::settings::save_last_tab(app, cfg);
                app.popup = None;
            }
            KeyCode::Char('2') | KeyCode::Char('r') => {
                app.switch_tab(ActiveTab::Routing);
                crate::input::settings::save_last_tab(app, cfg);
                app.popup = None;
                app.routing_popup = None;
                app.sync_routing_group_to_connected();
                let gid = app.routing_page_group_id();
                let _ = client.get_routing(gid).await;
            }
            KeyCode::Char('3') | KeyCode::Char('m') => {
                app.switch_tab(ActiveTab::Traffic);
                crate::input::settings::save_last_tab(app, cfg);
                app.popup = None;
            }
            KeyCode::Char('4') | KeyCode::Char('l') => {
                app.switch_tab(ActiveTab::Logs);
                crate::input::settings::save_last_tab(app, cfg);
                app.popup = None;
            }
            KeyCode::Char('5') | KeyCode::Char('s') => {
                app.switch_tab(ActiveTab::Settings);
                crate::input::settings::save_last_tab(app, cfg);
                app.popup = None;
            }
            _ => {
                app.popup = Some(Popup::TabSwitcher { cursor });
            }
        },
        Some(Popup::Recovery { config, db, day }) => match key.code {
            KeyCode::Enter => {
                if config {
                    let _ = client.repair_config().await;
                }
                if db {
                    let _ = client.restore_db(None).await;
                }
                app.msg("Restoring...");
                app.focus = Focus::LeftPanel;
            }
            KeyCode::Esc => {
                app.focus = Focus::LeftPanel;
            }
            _ => {
                app.popup = Some(Popup::Recovery { config, db, day });
                return false;
            }
        },
        Some(Popup::ConfigRecovery {
            can_restore,
            problem,
        }) => match key.code {
            KeyCode::Enter if can_restore => match config::restore_config_backup() {
                Ok(restored) => {
                    apply_restored_config(app, cfg, logger, restored);
                    let _ = client.get_application_state().await;
                    app.msg("Settings restored from backup");
                    app.focus = Focus::LeftPanel;
                }
                Err(e) => {
                    app.msg(format!("Restore failed: {e}"));
                    app.popup = Some(Popup::ConfigRecovery {
                        can_restore,
                        problem,
                    });
                    app.focus = Focus::Popup;
                }
            },
            KeyCode::Esc => {
                match config::quarantine_invalid_config() {
                    Ok(Some(aside)) => app.msg(format!(
                        "Damaged config kept as {}",
                        aside.file_name().unwrap_or_default().to_string_lossy()
                    )),
                    Ok(None) => {}
                    Err(e) => app.msg(format!("Could not set aside damaged config: {e}")),
                }
                app.focus = Focus::LeftPanel;
            }
            _ => {
                app.popup = Some(Popup::ConfigRecovery {
                    can_restore,
                    problem,
                });
                return false;
            }
        },
        Some(Popup::SettingInfo { id, mut scroll }) => match key.code {
            KeyCode::Esc | KeyCode::Enter | KeyCode::Char('q') | KeyCode::Char('i') => {
                app.focus = Focus::RightPanel;
            }
            KeyCode::Char('j') | KeyCode::Down => {
                let max = crate::ui::settings::setting_info_max_scroll(app, id);
                scroll = scroll.saturating_add(1).min(max);
                app.popup = Some(Popup::SettingInfo { id, scroll });
            }
            KeyCode::Char('k') | KeyCode::Up => {
                scroll = scroll.saturating_sub(1);
                app.popup = Some(Popup::SettingInfo { id, scroll });
            }
            KeyCode::PageDown => {
                let max = crate::ui::settings::setting_info_max_scroll(app, id);
                scroll = scroll.saturating_add(8).min(max);
                app.popup = Some(Popup::SettingInfo { id, scroll });
            }
            KeyCode::PageUp => {
                scroll = scroll.saturating_sub(8);
                app.popup = Some(Popup::SettingInfo { id, scroll });
            }
            _ => {
                app.popup = Some(Popup::SettingInfo { id, scroll });
                return false;
            }
        },
        Some(Popup::Update { info }) => match key.code {
            KeyCode::Enter | KeyCode::Char('u') => {
                if let Some(command) = &info.command {
                    let copied = arboard::Clipboard::new()
                        .and_then(|mut clipboard| clipboard.set_text(command.clone()));
                    match copied {
                        Ok(()) => app.msg("Update command copied"),
                        Err(_) => app.msg("Could not copy update command"),
                    }
                } else {
                    app.msg("No update command for this install");
                }
                app.focus = Focus::LeftPanel;
            }
            KeyCode::Char('s') => {
                let skipped = info.latest.clone();
                match config::update_config(|c| c.skipped_version = skipped) {
                    Ok(updated) => {
                        *cfg = updated;
                        app.skipped_version = info.latest.clone();
                        app.msg(format!("Version {} skipped", info.latest));
                        app.focus = Focus::LeftPanel;
                    }
                    Err(e) => {
                        // Keep the popup: otherwise the user thinks the skip
                        // stuck and it silently comes back after a restart.
                        app.msg(format!("Skip not saved: {e}"));
                        app.popup = Some(Popup::Update { info });
                    }
                }
            }
            KeyCode::Esc | KeyCode::Char('q') => {
                app.focus = Focus::LeftPanel;
            }
            _ => {
                app.popup = Some(Popup::Update { info });
            }
        },
        Some(Popup::Help) => match key.code {
            KeyCode::Char('j') | KeyCode::Down => {
                let max = crate::ui::app::help_max_scroll(app);
                app.help_scroll = app.help_scroll.saturating_add(1).min(max);
                app.popup = Some(Popup::Help);
            }
            KeyCode::Char('k') | KeyCode::Up => {
                app.help_scroll = app.help_scroll.saturating_sub(1);
                app.popup = Some(Popup::Help);
            }
            _ => {
                app.popup = None;
                app.focus = Focus::LeftPanel;
            }
        },
        Some(Popup::Import {
            mut input,
            mut cursor,
        }) => match key.code {
            KeyCode::Esc => {
                app.popup = None;
                app.focus = Focus::LeftPanel;
            }
            KeyCode::Enter => {
                let uris = input.trim().to_string();
                if !uris.is_empty() {
                    let gid = app.current_group().map(|g| g.group.id).unwrap_or(0);
                    let _ = client.add_profiles(&uris, gid).await;
                    app.msg("Importing...");
                    app.focus = Focus::LeftPanel;
                } else {
                    app.popup = None;
                    app.focus = Focus::LeftPanel;
                }
            }
            _ => {
                edit_text_field(&mut input, &mut cursor, key);
                app.popup = Some(Popup::Import { input, cursor });
            }
        },
        Some(Popup::EditSetting {
            id,
            mut input,
            mut cursor,
        }) => match key.code {
            KeyCode::Esc => {
                app.popup = None;
                app.focus = Focus::RightPanel;
            }
            KeyCode::Enter => {
                let value = input.trim().to_string();
                let keep_popup = match id {
                    SettingsId::Terminal => {
                        if value.chars().any(char::is_control) {
                            app.msg("Terminal command must not contain control characters");
                            true
                        } else {
                            let terminal = value.trim().to_string();
                            match config::update_config(|c| c.terminal = terminal.clone()) {
                                Ok(updated) => {
                                    *cfg = updated;
                                    app.terminal = terminal;
                                    false
                                }
                                Err(e) => {
                                    app.msg(format!("Error: {e}"));
                                    true
                                }
                            }
                        }
                    }
                    SettingsId::TunName => {
                        if value.is_empty() {
                            app.msg("TUN name cannot be empty");
                            true
                        } else {
                            // The daemon owns the value: the UI follows
                            // `tun-name-updated` instead of an optimistic edit.
                            match client.set_tun_name(&value).await {
                                Ok(()) => false,
                                Err(e) => {
                                    app.msg(format!("Error: {e}"));
                                    true
                                }
                            }
                        }
                    }
                    SettingsId::UserAgent => {
                        if value.is_empty() {
                            app.msg("User-Agent cannot be empty");
                            true
                        } else {
                            match client
                                .set_hwid(&SetHwidData {
                                    user_agent: Some(value),
                                    ..Default::default()
                                })
                                .await
                            {
                                Ok(()) => false,
                                Err(e) => {
                                    app.msg(format!("Error: {e}"));
                                    true
                                }
                            }
                        }
                    }
                    SettingsId::TunMtu | SettingsId::DnsServers => {
                        match app.network_settings.clone() {
                            Some(mut draft) => {
                                let mut error: Option<String> = None;
                                if id == SettingsId::TunMtu {
                                    match value.parse::<i32>() {
                                        Ok(mtu) if (1280..=1500).contains(&mtu) => {
                                            draft.tun_mtu = mtu
                                        }
                                        _ => error = Some("tun-mtu must be in 1280..1500".into()),
                                    }
                                } else {
                                    let servers: Vec<String> = value
                                        .split(',')
                                        .map(str::trim)
                                        .filter(|s| !s.is_empty())
                                        .map(String::from)
                                        .collect();
                                    if servers.is_empty()
                                        || servers
                                            .iter()
                                            .any(|s| s.parse::<std::net::IpAddr>().is_err())
                                    {
                                        error = Some(
                                            "dns-servers must be a comma-separated list of IP addresses"
                                                .into(),
                                        );
                                    } else {
                                        draft.dns_servers = servers;
                                    }
                                }
                                if let Some(e) = error {
                                    app.msg(format!("Error: {e}"));
                                    true
                                } else {
                                    if let Err(e) = client.set_network_settings(&draft).await {
                                        app.msg(format!("Error: {e}"));
                                    }
                                    false
                                }
                            }
                            None => {
                                app.msg("Running core does not support network settings");
                                false
                            }
                        }
                    }
                    SettingsId::SocksPort | SettingsId::HttpPort => {
                        if let Some(current) = app.proxy_ports.clone() {
                            let port: Option<i32> = match value.parse::<i32>() {
                                Ok(p) if (1..=65535).contains(&p) => Some(p),
                                _ => None,
                            };
                            if let Some(port) = port {
                                let (socks, http) = if id == SettingsId::SocksPort {
                                    (port, current.http_port)
                                } else {
                                    (current.socks_port, port)
                                };
                                if socks == http {
                                    app.msg("Error: SOCKS and HTTP ports must differ");
                                    true
                                } else {
                                    match client.set_proxy_ports(socks, http).await {
                                        Ok(()) => false,
                                        Err(e) => {
                                            app.msg(format!("Error: {e}"));
                                            true
                                        }
                                    }
                                }
                            } else {
                                app.msg("Error: port must be in 1..65535");
                                true
                            }
                        } else {
                            app.msg("Running core does not support proxy ports");
                            false
                        }
                    }
                    SettingsId::FragmentLength
                    | SettingsId::FragmentInterval
                    | SettingsId::NoisePacket
                    | SettingsId::NoiseDelay => match app.anti_dpi.clone() {
                        Some(mut draft) => {
                            match id {
                                SettingsId::FragmentLength => draft.fragment.length = value.clone(),
                                SettingsId::FragmentInterval => {
                                    draft.fragment.interval = value.clone()
                                }
                                SettingsId::NoisePacket => draft.noise.packet = value.clone(),
                                SettingsId::NoiseDelay => draft.noise.delay = value.clone(),
                                _ => unreachable!(),
                            }
                            if let Err(e) = crate::antidpi::validate(&draft) {
                                app.msg(format!("Error: {e}"));
                                true
                            } else {
                                if let Err(e) = client.set_anti_dpi(&draft).await {
                                    app.msg(format!("Error: {e}"));
                                }
                                false
                            }
                        }
                        None => {
                            app.msg("Running core does not support anti-DPI");
                            false
                        }
                    },
                    _ => false,
                };
                if keep_popup {
                    app.popup = Some(Popup::EditSetting { id, input, cursor });
                    app.focus = Focus::Popup;
                } else {
                    app.popup = None;
                    app.focus = Focus::RightPanel;
                }
            }
            _ => {
                edit_text_field(&mut input, &mut cursor, key);
                app.popup = Some(Popup::EditSetting { id, input, cursor });
            }
        },
        Some(Popup::WarpImport {
            mut input,
            mut cursor,
        }) => match key.code {
            KeyCode::Esc => {
                app.popup = None;
                app.focus = Focus::RightPanel;
            }
            KeyCode::Enter => {
                let path = input.trim().to_string();
                if path.is_empty() {
                    app.popup = None;
                    app.focus = Focus::RightPanel;
                } else {
                    match editors::read_warp_config_file(&path) {
                        Ok(text) => {
                            if let Err(e) = client.set_warp(None, Some(text), false).await {
                                app.msg(format!("Error: {e}"));
                                app.popup = Some(Popup::WarpImport { input, cursor });
                                app.focus = Focus::Popup;
                            } else {
                                app.popup = None;
                                app.focus = Focus::RightPanel;
                                app.msg("Importing WARP profile...");
                            }
                        }
                        Err(e) => {
                            app.msg(format!("Error: {e}"));
                            app.popup = Some(Popup::WarpImport { input, cursor });
                            app.focus = Focus::Popup;
                        }
                    }
                }
            }
            _ => {
                edit_text_field(&mut input, &mut cursor, key);
                app.popup = Some(Popup::WarpImport { input, cursor });
            }
        },
        Some(Popup::ConfirmClearWarp) => match key.code {
            KeyCode::Enter => match client.set_warp(None, None, true).await {
                Ok(()) => {
                    app.msg("Clearing WARP profile...");
                    app.focus = Focus::RightPanel;
                }
                Err(e) => {
                    app.msg(format!("Error: {e}"));
                    app.popup = Some(Popup::ConfirmClearWarp);
                    app.focus = Focus::Popup;
                }
            },
            KeyCode::Esc => {
                app.focus = Focus::RightPanel;
            }
            _ => {
                app.popup = Some(Popup::ConfirmClearWarp);
                return false;
            }
        },
        Some(Popup::AutostartPicker { mut cursor }) => {
            let available = crate::autostart::status().available;
            let len = available.len() + 1;
            cursor = cursor.min(len - 1);
            match key.code {
                KeyCode::Esc | KeyCode::Char('q') => {
                    app.focus = Focus::RightPanel;
                }
                KeyCode::Char('k') | KeyCode::Up | KeyCode::BackTab => {
                    cursor = if cursor == 0 { len - 1 } else { cursor - 1 };
                    app.popup = Some(Popup::AutostartPicker { cursor });
                }
                KeyCode::Char('j') | KeyCode::Down | KeyCode::Tab => {
                    cursor = (cursor + 1) % len;
                    app.popup = Some(Popup::AutostartPicker { cursor });
                }
                KeyCode::Enter => {
                    let next = if cursor == 0 {
                        None
                    } else {
                        available.get(cursor - 1).copied().map(Some).unwrap_or(None)
                    };
                    app.focus = Focus::RightPanel;
                    crate::input::settings::apply_autostart_choice(app, next).await;
                }
                _ => {
                    app.popup = Some(Popup::AutostartPicker { cursor });
                }
            }
        }
        Some(Popup::ConfirmForceKillSwitch) => match key.code {
            KeyCode::Enter => match client.set_kill_switch_force(false, true).await {
                Ok(()) => {
                    app.msg("Removing kill-switch rules...");
                    app.focus = Focus::RightPanel;
                }
                Err(e) => {
                    app.msg(format!("Error: {e}"));
                    app.popup = Some(Popup::ConfirmForceKillSwitch);
                    app.focus = Focus::Popup;
                }
            },
            KeyCode::Esc => {
                app.focus = Focus::RightPanel;
            }
            _ => {
                app.popup = Some(Popup::ConfirmForceKillSwitch);
                return false;
            }
        },
        Some(Popup::ConfirmResetHwid) => match key.code {
            KeyCode::Enter => match client
                .set_hwid(&SetHwidData {
                    reset: true,
                    ..Default::default()
                })
                .await
            {
                Ok(()) => {
                    app.msg("Resetting HWID...");
                    app.focus = Focus::RightPanel;
                }
                Err(e) => {
                    app.msg(format!("Error: {e}"));
                    app.popup = Some(Popup::ConfirmResetHwid);
                    app.focus = Focus::Popup;
                }
            },
            KeyCode::Esc => {
                app.focus = Focus::RightPanel;
            }
            _ => {
                app.popup = Some(Popup::ConfirmResetHwid);
                return false;
            }
        },
        Some(Popup::EditProfileName {
            mut input,
            mut cursor,
            group_id,
            profile_id,
        }) => match key.code {
            KeyCode::Esc => {
                app.popup = None;
                app.focus = Focus::LeftPanel;
            }
            KeyCode::Enter => {
                let name = input.trim().to_string();
                if !name.is_empty() {
                    let _ = client.rename_profile(group_id, profile_id, &name).await;
                    app.msg("Renaming...");
                }
                app.popup = None;
                app.focus = Focus::LeftPanel;
            }
            _ => {
                edit_text_field(&mut input, &mut cursor, key);
                app.popup = Some(Popup::EditProfileName {
                    input,
                    cursor,
                    group_id,
                    profile_id,
                });
            }
        },
        Some(Popup::ConfirmDelete { gid, pid, .. }) => match key.code {
            KeyCode::Enter => {
                let _ = client
                    .delete_profiles(&[ProfileID {
                        id: pid,
                        group_id: gid,
                    }])
                    .await;
                app.msg("Deleting...");
                app.focus = Focus::LeftPanel;
            }
            KeyCode::Esc => {
                app.focus = Focus::LeftPanel;
            }
            _ => {
                app.popup = Some(Popup::ConfirmDelete {
                    gid,
                    pid,
                    name: String::new(),
                });
                return false;
            }
        },
        Some(Popup::ConfirmDeleteGroup { gid, .. }) => match key.code {
            KeyCode::Enter => {
                let _ = client.delete_group(gid).await;
                app.msg("Deleting...");
                app.focus = Focus::LeftPanel;
            }
            KeyCode::Esc => {
                app.focus = Focus::LeftPanel;
            }
            _ => {
                app.popup = Some(Popup::ConfirmDeleteGroup {
                    gid,
                    name: String::new(),
                });
                return false;
            }
        },
        Some(Popup::ConfirmClearLogs { source }) => match key.code {
            KeyCode::Enter => {
                let message = match source {
                    LogSource::Tui => match logger.clear() {
                        Ok(_) => "TUI log cleared".to_string(),
                        Err(e) => format!("Clear failed: {e}"),
                    },
                    LogSource::Core => {
                        let mut results =
                            crate::logfile::clear_core(&crate::config::core_log_paths());
                        results.extend(crate::logfile::clear_crash(&crate::config::data_dir()));
                        let failed = results
                            .iter()
                            .filter(|item| item.action == ClearAction::Failed)
                            .count();
                        if failed == 0 {
                            "Core logs cleared".to_string()
                        } else {
                            format!("Clear failed for {failed} file(s) (permissions?)")
                        }
                    }
                };
                app.logs_state.reload();
                app.msg(message);
                app.focus = Focus::LeftPanel;
            }
            KeyCode::Esc => {
                app.focus = Focus::LeftPanel;
            }
            _ => {
                app.popup = Some(Popup::ConfirmClearLogs { source });
            }
        },
        Some(Popup::EditSubscription {
            name,
            url,
            group_id,
            cursor,
            field,
            auto_update,
            interval_hours,
            provider_interval_secs,
        }) => {
            editors::edit_subscription(
                app,
                client,
                key,
                name,
                url,
                group_id,
                cursor,
                field,
                auto_update,
                interval_hours,
                provider_interval_secs,
            )
            .await;
        }
        Some(Popup::AddGroup { url, cursor }) => {
            editors::add_group(app, client, key, url, cursor).await;
        }
        None => {}
    }
    false
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::core_client::connection::{CoreConnection, CoreReadHalf};
    use crate::core_client::protocol::TestConfig;
    use crate::logger::tmp_logger;
    use crossterm::event::{KeyCode, KeyEvent, KeyModifiers};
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

    fn fake_client() -> (CoreClient, CoreReadHalf, CoreReadHalf) {
        let (client_stream, server_stream) = UnixStream::pair().unwrap();
        let (client_read, write) = CoreConnection::from_unix(client_stream).into_split();
        let (peer_read, _) = CoreConnection::from_unix(server_stream).into_split();
        (CoreClient::new(write), client_read, peer_read)
    }

    fn key(code: KeyCode) -> KeyEvent {
        KeyEvent::new(code, KeyModifiers::NONE)
    }

    fn temp_warp_file(content: &[u8]) -> std::path::PathBuf {
        let path = std::env::temp_dir().join(format!(
            "whoisthat-warp-popup-{}-{}.conf",
            std::process::id(),
            std::time::SystemTime::now()
                .duration_since(std::time::UNIX_EPOCH)
                .unwrap()
                .as_nanos()
        ));
        std::fs::write(&path, content).unwrap();
        path
    }

    #[tokio::test]
    async fn warp_import_popup_validates_locally_and_sends_set_warp() {
        let (client, _client_read, mut peer_read) = fake_client();
        let (logger, log_path) = tmp_logger("warp-popup");
        let mut cfg = crate::config::AppConfig::default();
        let mut app = make_app();
        let content = "[Interface]\nPrivateKey = synthetic-test-value\n";
        let path = temp_warp_file(content.as_bytes());

        app.popup = Some(Popup::WarpImport {
            input: path.to_string_lossy().into_owned(),
            cursor: path.to_string_lossy().chars().count(),
        });
        app.focus = Focus::Popup;
        handle_popup_input(&mut app, &client, key(KeyCode::Enter), &mut cfg, logger).await;

        let msg = tokio::time::timeout(Duration::from_secs(1), peer_read.recv())
            .await
            .expect("timed out waiting for set-warp")
            .expect("peer closed");
        assert_eq!(msg.msg, "set-warp");
        assert_eq!(msg.data["wireguard_config"], content);
        assert!(msg.data.get("clear").is_none());
        assert!(msg.data.get("enabled").is_none());
        assert!(
            !app.last_msg
                .as_ref()
                .map(|(m, _)| m.contains("PrivateKey"))
                .unwrap_or(false)
        );
        assert!(app.popup.is_none());
        assert_eq!(app.focus, Focus::RightPanel);
        assert_eq!(
            app.last_msg.as_ref().map(|(m, _)| m.as_str()),
            Some("Importing WARP profile...")
        );

        // Missing file: keep the popup open for correction and send nothing.
        let missing = path.with_extension("missing");
        app.popup = Some(Popup::WarpImport {
            input: missing.to_string_lossy().into_owned(),
            cursor: missing.to_string_lossy().chars().count(),
        });
        handle_popup_input(&mut app, &client, key(KeyCode::Enter), &mut cfg, logger).await;
        assert!(matches!(app.popup, Some(Popup::WarpImport { .. })));
        assert!(
            app.last_msg
                .as_ref()
                .is_some_and(|(m, _)| m.contains("cannot open WARP config"))
        );
        assert!(
            tokio::time::timeout(Duration::from_millis(100), peer_read.recv())
                .await
                .is_err()
        );

        // Empty/whitespace input closes without sending.
        app.popup = Some(Popup::WarpImport {
            input: "   ".into(),
            cursor: 3,
        });
        handle_popup_input(&mut app, &client, key(KeyCode::Enter), &mut cfg, logger).await;
        assert!(app.popup.is_none());
        assert_eq!(app.focus, Focus::RightPanel);
        assert!(
            tokio::time::timeout(Duration::from_millis(100), peer_read.recv())
                .await
                .is_err()
        );

        // Escape closes without sending.
        app.popup = Some(Popup::WarpImport {
            input: "ignored".into(),
            cursor: 7,
        });
        handle_popup_input(&mut app, &client, key(KeyCode::Esc), &mut cfg, logger).await;
        assert!(app.popup.is_none());
        assert_eq!(app.focus, Focus::RightPanel);

        std::fs::remove_file(path).ok();
        std::fs::remove_dir_all(log_path.parent().unwrap()).ok();
    }

    #[tokio::test]
    async fn warp_clear_popup_confirms_and_cancels_without_sending_on_esc() {
        let (client, _client_read, mut peer_read) = fake_client();
        let (logger, log_path) = tmp_logger("warp-clear-popup");
        let mut cfg = crate::config::AppConfig::default();
        let mut app = make_app();

        // Non-Enter/Esc keys keep the confirmation popup open.
        app.popup = Some(Popup::ConfirmClearWarp);
        handle_popup_input(&mut app, &client, key(KeyCode::Char('x')), &mut cfg, logger).await;
        assert!(matches!(app.popup, Some(Popup::ConfirmClearWarp)));

        app.popup = Some(Popup::ConfirmClearWarp);
        handle_popup_input(&mut app, &client, key(KeyCode::Esc), &mut cfg, logger).await;
        assert!(app.popup.is_none());
        assert_eq!(app.focus, Focus::RightPanel);
        assert!(
            tokio::time::timeout(Duration::from_millis(100), peer_read.recv())
                .await
                .is_err()
        );

        app.popup = Some(Popup::ConfirmClearWarp);
        app.focus = Focus::Popup;
        handle_popup_input(&mut app, &client, key(KeyCode::Enter), &mut cfg, logger).await;
        let msg = tokio::time::timeout(Duration::from_secs(1), peer_read.recv())
            .await
            .expect("timed out waiting for set-warp clear")
            .expect("peer closed");
        assert_eq!(msg.msg, "set-warp");
        assert_eq!(msg.data["clear"], true);
        assert!(msg.data.get("wireguard_config").is_none());
        assert!(app.popup.is_none());
        assert_eq!(app.focus, Focus::RightPanel);
        assert_eq!(
            app.last_msg.as_ref().map(|(m, _)| m.as_str()),
            Some("Clearing WARP profile...")
        );

        std::fs::remove_dir_all(log_path.parent().unwrap()).ok();
    }

    #[tokio::test]
    async fn proxy_port_setting_validates_and_sends_full_pair() {
        let (client, _client_read, mut peer_read) = fake_client();
        let (logger, log_path) = tmp_logger("proxy-port-popup");
        let mut cfg = crate::config::AppConfig::default();
        let mut app = make_app();
        app.proxy_ports_supported = true;
        app.proxy_ports = Some(crate::core_client::protocol::ProxyPorts {
            socks_port: 3090,
            http_port: 3091,
        });

        // Colliding ports keep the popup open and send nothing.
        app.popup = Some(Popup::EditSetting {
            id: SettingsId::SocksPort,
            input: "3091".into(),
            cursor: 4,
        });
        app.focus = Focus::Popup;
        handle_popup_input(&mut app, &client, key(KeyCode::Enter), &mut cfg, logger).await;
        assert!(matches!(
            app.popup,
            Some(Popup::EditSetting {
                id: SettingsId::SocksPort,
                ..
            })
        ));
        assert!(
            app.last_msg
                .as_ref()
                .is_some_and(|(m, _)| m.contains("must differ"))
        );
        assert!(
            tokio::time::timeout(Duration::from_millis(100), peer_read.recv())
                .await
                .is_err()
        );

        // Valid edit sends the complete pair (unedited HTTP port preserved).
        app.popup = Some(Popup::EditSetting {
            id: SettingsId::SocksPort,
            input: "1080".into(),
            cursor: 4,
        });
        handle_popup_input(&mut app, &client, key(KeyCode::Enter), &mut cfg, logger).await;
        let msg = tokio::time::timeout(Duration::from_secs(1), peer_read.recv())
            .await
            .expect("timed out waiting for set-proxy-ports")
            .expect("peer closed");
        assert_eq!(msg.msg, "set-proxy-ports");
        assert_eq!(msg.data["socks_port"], 1080);
        assert_eq!(msg.data["http_port"], 3091);
        assert!(app.popup.is_none());
        std::fs::remove_dir_all(log_path.parent().unwrap()).ok();
    }

    #[tokio::test]
    async fn force_kill_switch_popup_confirms_and_cancels_without_sending_on_esc() {
        let (client, _client_read, mut peer_read) = fake_client();
        let (logger, log_path) = tmp_logger("force-kill-switch-popup");
        let mut cfg = crate::config::AppConfig::default();
        let mut app = make_app();

        app.popup = Some(Popup::ConfirmForceKillSwitch);
        handle_popup_input(&mut app, &client, key(KeyCode::Esc), &mut cfg, logger).await;
        assert!(app.popup.is_none());
        assert_eq!(app.focus, Focus::RightPanel);
        assert!(
            tokio::time::timeout(Duration::from_millis(100), peer_read.recv())
                .await
                .is_err()
        );

        app.popup = Some(Popup::ConfirmForceKillSwitch);
        app.focus = Focus::Popup;
        handle_popup_input(&mut app, &client, key(KeyCode::Enter), &mut cfg, logger).await;
        let msg = tokio::time::timeout(Duration::from_secs(1), peer_read.recv())
            .await
            .expect("timed out waiting for force remove")
            .expect("peer closed");
        assert_eq!(msg.msg, "set-kill-switch");
        assert_eq!(msg.data["enabled"], false);
        assert_eq!(msg.data["force"], true);
        assert!(app.popup.is_none());
        assert_eq!(app.focus, Focus::RightPanel);
        std::fs::remove_dir_all(log_path.parent().unwrap()).ok();
    }

    #[tokio::test]
    async fn autostart_picker_escape_cancels_without_changes() {
        let (client, _client_read, _peer_read) = fake_client();
        let (logger, log_path) = tmp_logger("autostart-picker");
        let mut cfg = crate::config::AppConfig::default();
        let mut app = make_app();
        app.popup = Some(Popup::AutostartPicker { cursor: 0 });
        app.focus = Focus::Popup;
        let before = (app.autostart_enabled, app.autostart_backend.clone());
        handle_popup_input(&mut app, &client, key(KeyCode::Esc), &mut cfg, logger).await;
        assert!(app.popup.is_none());
        assert_eq!(app.focus, Focus::RightPanel);
        assert_eq!(
            (app.autostart_enabled, app.autostart_backend.clone()),
            before
        );
        std::fs::remove_dir_all(log_path.parent().unwrap()).ok();
    }

    #[tokio::test]
    async fn setting_info_scroll_stops_at_content_bottom() {
        let (client, _client_read, _peer_read) = fake_client();
        let (logger, log_path) = tmp_logger("setting-info-scroll");
        let mut cfg = crate::config::AppConfig::default();
        let mut app = make_app();
        app.last_area = ratatui::layout::Rect::new(0, 0, 70, 10);
        let id = SettingsId::Warp;
        let max = crate::ui::settings::setting_info_max_scroll(&app, id);
        assert!(max > 0, "small popup should be scrollable: {max}");
        app.popup = Some(Popup::SettingInfo { id, scroll: 0 });
        app.focus = Focus::Popup;
        for _ in 0..30 {
            handle_popup_input(&mut app, &client, key(KeyCode::PageDown), &mut cfg, logger).await;
        }
        let Some(Popup::SettingInfo { scroll, .. }) = app.popup else {
            panic!("popup closed");
        };
        assert_eq!(scroll, max);
        handle_popup_input(&mut app, &client, key(KeyCode::Char('k')), &mut cfg, logger).await;
        let Some(Popup::SettingInfo { scroll, .. }) = app.popup else {
            panic!("popup closed");
        };
        assert_eq!(scroll, max - 1);
        std::fs::remove_dir_all(log_path.parent().unwrap()).ok();
    }

    #[tokio::test]
    async fn help_popup_scroll_stops_at_bottom() {
        let (client, _client_read, _peer_read) = fake_client();
        let (logger, log_path) = tmp_logger("help-scroll");
        let mut cfg = crate::config::AppConfig::default();
        let mut app = make_app();
        app.last_area = ratatui::layout::Rect::new(0, 0, 70, 12);
        let max = crate::ui::app::help_max_scroll(&app);
        assert!(max > 0, "small help popup should be scrollable: {max}");
        app.popup = Some(Popup::Help);
        app.focus = Focus::Popup;
        for _ in 0..50 {
            handle_popup_input(&mut app, &client, key(KeyCode::Char('j')), &mut cfg, logger).await;
        }
        assert_eq!(app.help_scroll, max);
        handle_popup_input(&mut app, &client, key(KeyCode::Char('k')), &mut cfg, logger).await;
        assert_eq!(app.help_scroll, max - 1);
        std::fs::remove_dir_all(log_path.parent().unwrap()).ok();
    }

    #[tokio::test]
    async fn reset_hwid_popup_confirms_and_cancels_without_sending_on_esc() {
        let (client, _client_read, mut peer_read) = fake_client();
        let (logger, log_path) = tmp_logger("reset-hwid-popup");
        let mut cfg = crate::config::AppConfig::default();
        let mut app = make_app();

        app.popup = Some(Popup::ConfirmResetHwid);
        handle_popup_input(&mut app, &client, key(KeyCode::Char('x')), &mut cfg, logger).await;
        assert!(matches!(app.popup, Some(Popup::ConfirmResetHwid)));

        app.popup = Some(Popup::ConfirmResetHwid);
        handle_popup_input(&mut app, &client, key(KeyCode::Esc), &mut cfg, logger).await;
        assert!(app.popup.is_none());
        assert_eq!(app.focus, Focus::RightPanel);
        assert!(
            tokio::time::timeout(Duration::from_millis(100), peer_read.recv())
                .await
                .is_err()
        );

        app.popup = Some(Popup::ConfirmResetHwid);
        app.focus = Focus::Popup;
        handle_popup_input(&mut app, &client, key(KeyCode::Enter), &mut cfg, logger).await;
        let msg = tokio::time::timeout(Duration::from_secs(1), peer_read.recv())
            .await
            .expect("timed out waiting for set-hwid reset")
            .expect("peer closed");
        assert_eq!(msg.msg, "set-hwid");
        assert_eq!(msg.data["reset"], true);
        assert!(app.popup.is_none());
        assert_eq!(app.focus, Focus::RightPanel);
        assert_eq!(
            app.last_msg.as_ref().map(|(m, _)| m.as_str()),
            Some("Resetting HWID...")
        );
        std::fs::remove_dir_all(log_path.parent().unwrap()).ok();
    }

    #[tokio::test]
    async fn config_recovery_popup_keeps_open_on_other_keys_and_esc_closes() {
        let (client, _client_read, _peer_read) = fake_client();
        let (logger, log_path) = tmp_logger("config-recovery-popup");
        let mut cfg = crate::config::AppConfig::default();
        let mut app = make_app();
        let problem = "config.toml is invalid (synthetic); using defaults".to_string();

        app.popup = Some(Popup::ConfigRecovery {
            can_restore: false,
            problem: problem.clone(),
        });
        app.focus = Focus::Popup;
        handle_popup_input(&mut app, &client, key(KeyCode::Char('x')), &mut cfg, logger).await;
        assert!(matches!(
            app.popup,
            Some(Popup::ConfigRecovery {
                can_restore: false,
                ..
            })
        ));

        handle_popup_input(&mut app, &client, key(KeyCode::Esc), &mut cfg, logger).await;
        assert!(app.popup.is_none());
        assert_eq!(app.focus, Focus::LeftPanel);
        std::fs::remove_dir_all(log_path.parent().unwrap()).ok();
    }

    #[tokio::test]
    async fn edit_setting_rejects_empty_values_and_keeps_popup_open() {
        let (client, _client_read, mut peer_read) = fake_client();
        let (logger, log_path) = tmp_logger("edit-setting-empty");
        let mut cfg = crate::config::AppConfig::default();
        let mut app = make_app();

        for (id, needle) in [
            (SettingsId::TunName, "TUN name cannot be empty"),
            (SettingsId::UserAgent, "User-Agent cannot be empty"),
        ] {
            app.popup = Some(Popup::EditSetting {
                id,
                input: "   ".into(),
                cursor: 3,
            });
            app.focus = Focus::Popup;
            handle_popup_input(&mut app, &client, key(KeyCode::Enter), &mut cfg, logger).await;
            assert!(matches!(
                app.popup,
                Some(Popup::EditSetting { id: kept, .. }) if kept == id
            ));
            assert!(
                app.last_msg
                    .as_ref()
                    .is_some_and(|(m, _)| m.contains(needle)),
                "missing message for {id:?}: {:?}",
                app.last_msg
            );
            assert!(
                tokio::time::timeout(Duration::from_millis(100), peer_read.recv())
                    .await
                    .is_err()
            );
        }
        std::fs::remove_dir_all(log_path.parent().unwrap()).ok();
    }
}
