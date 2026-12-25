use std::time::Duration;

use tokio::sync::mpsc;

use crate::config;
use crate::core_client::CoreClient;
use crate::core_client::CoreEvent;
use crate::core_spawn::{find_core_binary, has_cap_net};
use crate::event_loop::AppEvent;
use crate::net_info::{IpLookup, fetch_public_ipv4, fetch_public_ipv6};
use crate::ui::App;

fn persist_config_change(cfg: &mut config::AppConfig, change: impl FnOnce(&mut config::AppConfig)) {
    match config::update_config(change) {
        Ok(updated) => *cfg = updated,
        Err(e) => log::warn!("failed to save config: {e}"),
    }
}

/// Fetch the public IPv4/IPv6 pair once and push it into the UI event stream.
/// The two families run independently so a host without IPv6 does not delay
/// or hide the IPv4 result. The active lookup comes from `config.toml` so the
/// periodic caller always picks up the current method/provider.
pub(crate) fn refresh_public_ip(tx: mpsc::UnboundedSender<AppEvent>, delay: Duration) {
    let cfg = config::load_config();
    if !cfg.show_ip {
        return;
    }
    let lookup = IpLookup::from_config(&cfg.ip_lookup, &cfg.ip_provider);
    let tx4 = tx.clone();
    tokio::spawn(async move {
        if !delay.is_zero() {
            tokio::time::sleep(delay).await;
        }
        let ip = tokio::task::spawn_blocking(move || fetch_public_ipv4(lookup))
            .await
            .unwrap_or(None);
        // Empty clears a stale address when the current lookup/provider fails.
        let _ = tx4.send(AppEvent::PublicIp(ip.unwrap_or_default()));
    });
    tokio::spawn(async move {
        if !delay.is_zero() {
            tokio::time::sleep(delay).await;
        }
        let ip = tokio::task::spawn_blocking(move || fetch_public_ipv6(lookup))
            .await
            .unwrap_or(None);
        // Empty clears a stale IPv6 address when this host loses IPv6 access.
        let _ = tx.send(AppEvent::PublicIpv6(ip.unwrap_or_default()));
    });
}

pub(crate) async fn handle_core_event(
    app: &mut App,
    client: &CoreClient,
    ev: CoreEvent,
    first_state: &mut bool,
    do_autoconnect: &mut bool,
    cfg: &mut config::AppConfig,
    ip_tx: &mpsc::UnboundedSender<AppEvent>,
) -> bool {
    match ev {
        CoreEvent::ApplicationState(s) => {
            let was_connected = s.connection_status.connection == "connected";
            let already_migrated = s.autoconnect.enabled;
            app.autoconnect_target_supported = s
                .ipc_features
                .iter()
                .any(|feature| feature == "config-state");
            app.autoconnect_target = s.autoconnect.target.clone();
            let config_state = s.config_status.state.clone();
            let db_state = s.db_status.state.clone();
            let db_day = s.db_status.snapshot_at.clone();
            let traffic = s.traffic.clone();
            if !s.core_version.is_empty() && cfg.core_version != s.core_version {
                let version = s.core_version.clone();
                persist_config_change(cfg, |c| c.core_version = version);
            }
            app.apply_state(*s);
            // Cold start: the core's snapshot already carries current rates,
            // so the header and chart do not wait for the next 1 Hz frame.
            if let Some(t) = traffic
                && app.traffic_history.push_snapshot(&t)
            {
                app.traffic_stats = t;
            }
            // Do not push recovered/daemon values into the offline cache while
            // the core's own settings file is damaged: that would make the
            // loss permanent. The user restores first, then the cache follows.
            let config_usable = config_state != "corrupt" && config_state != "orphaned";
            if !app.recovery_prompted {
                let needs_config = config_state == "corrupt" || config_state == "orphaned";
                let needs_db = !db_state.is_empty() && db_state != "ok";
                if needs_config || needs_db {
                    app.recovery_prompted = true;
                    app.popup = Some(crate::ui::app::Popup::Recovery {
                        config: needs_config,
                        db: needs_db,
                        day: db_day,
                    });
                }
            }
            // Mirror daemon-authoritative settings into the offline cache.
            if config_usable {
                let changed = cfg.tun_name != app.tun_name
                    || cfg.kill_switch_enabled != app.kill_switch_enabled
                    || cfg.test_concurrency != app.test_config.concurrency
                    || cfg.test_timeout_seconds != app.test_config.timeout_seconds
                    || cfg.test_samples != app.test_config.samples_per_test
                    || cfg.test_endpoint != app.test_config.test_endpoint
                    || cfg.auto_test_on_subscribe != app.test_config.auto_test_on_subscribe;
                if changed {
                    let tun_name = app.tun_name.clone();
                    let kill_switch = app.kill_switch_enabled;
                    let tc = app.test_config.clone();
                    persist_config_change(cfg, |c| {
                        c.tun_name = tun_name;
                        c.kill_switch_enabled = kill_switch;
                        c.test_concurrency = tc.concurrency;
                        c.test_timeout_seconds = tc.timeout_seconds;
                        c.test_samples = tc.samples_per_test;
                        c.test_endpoint = tc.test_endpoint;
                        c.auto_test_on_subscribe = tc.auto_test_on_subscribe;
                    });
                }
            }
            if *first_state {
                *first_state = false;
                if config_usable
                    && !cfg.autoconnect_migrated
                    && cfg.autoconnect
                    && cfg.last_profile_id != 0
                    && !already_migrated
                {
                    let _ = client
                        .set_autoconnect(true, cfg.last_group_id, cfg.last_profile_id, "proxy")
                        .await;
                    match config::update_config(|c| c.autoconnect_migrated = true) {
                        Ok(updated) => *cfg = updated,
                        Err(e) => {
                            log::warn!("failed to save autoconnect migration: {e}");
                            cfg.autoconnect_migrated = true;
                        }
                    }
                }
                if *do_autoconnect && !already_migrated && !was_connected {
                    *do_autoconnect = false;
                    let gid = cfg.last_group_id;
                    let pid = cfg.last_profile_id;
                    if gid != 0 || pid != 0 {
                        let _ = client.connect(gid, pid).await;
                        app.msg("Autoconnecting...");
                    }
                }
                if app.autoconnect_enabled
                    && app.autoconnect_mode == "tun"
                    && app.is_connected()
                    && !app.tun_enabled
                {
                    let core_path = find_core_binary();
                    if !has_cap_net(std::path::Path::new(&core_path))
                        || !crate::config::authorized()
                    {
                        app.msg(format!(
                            "TUN autostart failed: core is not authorized. Fix: sudo /usr/lib/whoisthat/authorize-core --add {}",
                            crate::config::effective_uid()
                        ));
                    } else {
                        app.msg("TUN autostart failed. Check core.log for details.");
                    }
                }
            }
        }

        CoreEvent::StatusChanged(s) => {
            let was = app.is_connected();
            log::info!(
                "StatusChanged: connected={}, connected_at={}, profile={:?}",
                s.connection,
                s.connected_at,
                s.profile.as_ref().map(|p| (p.id, p.group_id))
            );
            app.connection_status = *s;
            // Refresh `warp.active`/`warp.pending` after connect/disconnect.
            let _ = client.get_application_state().await;
            if was != app.is_connected() {
                app.clear_msg();
                if app.show_ip {
                    refresh_public_ip(ip_tx.clone(), Duration::from_secs(1));
                }
            }
            if app.is_connected()
                && let Some(ref p) = app.connection_status.profile
            {
                let group_id = p.group_id;
                let id = p.id;
                persist_config_change(cfg, |c| {
                    c.last_group_id = group_id;
                    c.last_profile_id = id;
                });
            }
        }

        CoreEvent::ProfilesAdded(p) => {
            app.apply_profiles_added(p);
            app.clear_profile_details();
            app.popup = None;
            app.msg("Ok");
        }

        CoreEvent::ProfilesDeleted(d) => {
            app.apply_profiles_deleted(&d);
            app.clear_profile_details();
            app.popup = None;
            app.msg("Ok");
        }

        CoreEvent::ProfileUpdated(p) => {
            if p.test_result != -2 {
                app.clear_msg();
            }
            app.apply_profile_updated(&p);
        }

        CoreEvent::ProfileDetails(details) => {
            app.apply_profile_details(details);
        }

        CoreEvent::TunStatusChanged(e) => {
            app.tun_enabled = e;
            // TUN enable/disable or reload can change WARP's active state.
            let _ = client.get_application_state().await;
            app.msg(if e { "Warning: TUN mode active" } else { "Ok" });
            if app.show_ip {
                refresh_public_ip(ip_tx.clone(), Duration::from_secs(1));
            }
        }

        CoreEvent::IsRootAnswer(root) => {
            if root {
                app.msg("Ok");
                let _ = client.enable_tun().await;
            } else {
                app.msg(format!(
                    "Error: no TUN permission. Run: sudo /usr/lib/whoisthat/authorize-core --add {}",
                    crate::config::effective_uid()
                ));
            }
        }

        // `set-warp-failed` also arrives here: the core replies with a
        // request-scoped `warn` frame, which dispatch maps to `Warning`.
        CoreEvent::Warning { key, content } => {
            // The synthetic disconnect notice is already logged by the read
            // loop; avoid a second copy in the TUI log.
            if key != "core-disconnect" {
                log::info!("core warning: {content}");
            }
            if content
                .to_ascii_lowercase()
                .contains("warp handshake probe failed")
            {
                // Put the short hint first so 200-char toast truncation cannot
                // clip the actionable part behind a long probe error.
                app.msg(format!(
                    "Warning: check VPN UDP relay or turn WARP off — {content}"
                ));
            } else {
                app.msg(format!("Warning: {}", content));
            }
        }

        CoreEvent::Error(e) => {
            log::error!("core error: {e}");
            app.msg(format!("Error: {}", e));
        }

        CoreEvent::TrafficSample(ts) => {
            if app.traffic_history.push(&ts) {
                app.traffic_stats = ts;
            }
        }

        CoreEvent::Disconnected => {
            log::error!("core disconnected and recovery failed");
            app.msg("Error: Core disconnected and recovery failed. Press q to quit.");
        }

        CoreEvent::Reconnected => {
            log::info!("Core reconnected; re-syncing state");
            app.clear_profile_details();
            app.msg("Core reconnected. Re-syncing state...");
            // A respawned core starts with the level from WHOISTHAT_LOG_LEVEL;
            // re-apply the current setting so a runtime change survives.
            let core_level = if app.log_env_override || cfg.core_log_level.is_empty() {
                app.log_level.clone()
            } else {
                cfg.core_log_level.clone()
            };
            let _ = client.set_log_level(&core_level).await;
            let _ = client.get_application_state().await;
            let _ = client.get_routing(0).await;
        }
        CoreEvent::SubscriptionUpdated {
            group,
            profiles,
            routing_profiles,
            auto,
        } => {
            app.apply_subscription_updated(group, profiles, routing_profiles);
            app.clear_profile_details();
            if !auto {
                app.msg("Subscription updated");
            }
        }

        CoreEvent::SubscriptionProgress(progress) => {
            app.msg(format!(
                "Subscription {}: {}, {} profiles, {} bytes{}",
                progress.group_id,
                progress.phase,
                progress.profiles,
                progress.bytes_read,
                if progress.skipped > 0 {
                    format!(", {} skipped", progress.skipped)
                } else {
                    String::new()
                }
            ));
        }

        CoreEvent::GroupAdded(g) => {
            app.apply_group_added(g);
        }

        CoreEvent::GroupDeleted(id) => {
            app.apply_group_deleted(id);
            app.clear_profile_details();
            app.popup = None;
            app.msg("Group deleted");
        }

        CoreEvent::GroupUpdated(g) => {
            app.apply_group_updated(&g);
            app.msg("Group updated");
        }

        CoreEvent::ProfilesReordered {
            group_id,
            profile_ids,
        } => {
            app.apply_profiles_reordered(group_id, &profile_ids);
        }

        CoreEvent::GroupsReordered { group_ids } => {
            app.apply_groups_reordered(&group_ids);
        }

        CoreEvent::ProfileMoved {
            old_profile,
            new_profile,
        } => {
            app.apply_profile_moved(old_profile, new_profile);
            app.clear_profile_details();
            app.popup = None;
        }

        CoreEvent::RoutingUpdated {
            group_id,
            config,
            source,
            custom,
        } => {
            app.apply_routing_updated(group_id, config, source, custom);
            if app.is_connected() && app.show_ip {
                refresh_public_ip(ip_tx.clone(), Duration::from_millis(600));
            }
        }
        CoreEvent::HwidUpdated(hw) => {
            app.hwid_info = Some(hw);
        }
        CoreEvent::TunNameUpdated(name) => {
            app.tun_name = name.clone();
            persist_config_change(cfg, |c| c.tun_name = name);
        }
        CoreEvent::KillSwitchUpdated { enabled, armed } => {
            app.kill_switch_enabled = enabled;
            app.kill_switch_armed = armed;
            // The core may reject the change (e.g. include-mode split tunnel);
            // keep config.toml in sync with the authoritative value.
            if cfg.kill_switch_enabled != enabled {
                persist_config_change(cfg, |c| c.kill_switch_enabled = enabled);
            }
        }
        CoreEvent::SplitTunnelUpdated(mode) => {
            app.split_tunnel = if mode.is_empty() {
                "off".to_string()
            } else {
                mode
            };
        }
        CoreEvent::AutoconnectUpdated(info) => {
            app.autoconnect_enabled = info.enabled;
            app.autoconnect_mode = info.mode;
            app.autoconnect_target = info.target;
        }
        CoreEvent::TestProgress(p) => {
            if p.total == 0 || p.tested >= p.total {
                app.test_progress = None;
                if p.total > 0 {
                    app.msg(format!("Tested {} profiles", p.total));
                }
            } else {
                app.test_progress = Some(p);
            }
        }
        CoreEvent::TestConfigUpdated(c) => {
            app.test_config = c;
        }
        CoreEvent::AntiDPIUpdated(c) => {
            app.anti_dpi = Some(c);
            app.msg("Anti-DPI updated (applies on next connect)");
        }
        CoreEvent::NetworkSettingsUpdated(c) => {
            app.network_settings = Some(c);
            app.msg("Network settings updated (applies on next connect)");
        }
        CoreEvent::ProxyPortsUpdated(p) => {
            app.proxy_ports = Some(p);
            app.msg("Proxy ports updated (applies on next connect)");
        }
        CoreEvent::MemorySettingsUpdated(m) => {
            app.memory_settings = Some(m);
            app.msg("Memory settings updated (applies after core restart)");
        }
        CoreEvent::WarpUpdated(w) => {
            let message = if !w.configured && w.error.is_empty() {
                "WARP profile cleared (WARP disabled)"
            } else {
                "WARP updated (applies on next connect)"
            };
            app.apply_warp_state(w);
            app.msg(message);
        }
        CoreEvent::XrayProgress(p) => {
            let ver = if p.version.is_empty() {
                "core"
            } else {
                &p.version
            };
            if p.status == "downloading" {
                app.msg(format!("Downloading Xray {} ({}%)...", ver, p.progress));
            } else if p.status == "ready" {
                app.msg(format!("Xray {} ready", ver));
            } else if p.status == "error" && !p.error.is_empty() {
                app.msg(format!("Xray download error: {}", p.error));
            }

            if let Some(ref mut st) = app.xray_status {
                st.status = p.status;
                st.version = p.version;
                st.progress = p.progress;
                st.bytes_downloaded = p.bytes_downloaded;
                st.total_bytes = p.total_bytes;
                st.error = p.error;
            } else {
                app.xray_status = Some(crate::core_client::protocol::XrayStatusInfo {
                    status: p.status,
                    version: p.version,
                    progress: p.progress,
                    bytes_downloaded: p.bytes_downloaded,
                    total_bytes: p.total_bytes,
                    error: p.error,
                    ..Default::default()
                });
            }
        }
    }
    false
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::core_client::CoreClient;
    use crate::core_client::connection::{CoreConnection, CoreReadHalf};
    use crate::core_client::protocol::{ApplicationState, ProxyStatus, TestConfig, WarpState};
    use crate::settings::registry::SettingsId;
    use crate::ui::settings::value_for;
    use serde_json::json;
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

    // Mirror `app` fields that `handle_core_event` mirrors back into `cfg` so
    // tests never write the real config.toml.
    fn safe_cfg(app: &App) -> config::AppConfig {
        config::AppConfig {
            tun_name: app.tun_name.clone(),
            kill_switch_enabled: app.kill_switch_enabled,
            test_concurrency: app.test_config.concurrency,
            test_timeout_seconds: app.test_config.timeout_seconds,
            test_samples: app.test_config.samples_per_test,
            test_endpoint: app.test_config.test_endpoint.clone(),
            auto_test_on_subscribe: app.test_config.auto_test_on_subscribe,
            autoconnect_migrated: true,
            ..Default::default()
        }
    }

    async fn send(
        app: &mut App,
        client: &CoreClient,
        ev: CoreEvent,
        cfg: &mut config::AppConfig,
        ip_tx: &mpsc::UnboundedSender<AppEvent>,
    ) {
        let mut first = false;
        let mut autoconnect = false;
        handle_core_event(app, client, ev, &mut first, &mut autoconnect, cfg, ip_tx).await;
    }

    fn state_with(conn: &str, warp: serde_json::Value) -> ApplicationState {
        serde_json::from_value(json!({
            "groups": [],
            "connection-status": {"connection": conn},
            "warp": warp,
        }))
        .unwrap()
    }

    fn warp(enabled: bool, active: bool, pending: bool, configured: bool) -> WarpState {
        WarpState {
            enabled,
            active,
            pending,
            configured,
            endpoint: String::new(),
            addresses: Vec::new(),
            mtu: 0,
            error: String::new(),
        }
    }

    #[tokio::test]
    async fn warp_lifecycle_from_connected_without_warp_to_disconnect() {
        let (client, _client_read, mut peer_read) = fake_client();
        let (ip_tx, _ip_rx) = mpsc::unbounded_channel();
        let mut app = make_app();
        let mut cfg = safe_cfg(&app);

        // 1. Connected without WARP.
        send(
            &mut app,
            &client,
            CoreEvent::ApplicationState(Box::new(state_with(
                "connected",
                json!({"enabled": false, "configured": false}),
            ))),
            &mut cfg,
            &ip_tx,
        )
        .await;
        let w = app.warp.as_ref().unwrap();
        assert!(!w.enabled && !w.active);
        assert_eq!(value_for(SettingsId::Warp, &app), "not configured");

        // 2. `set-warp enabled=true` acknowledged: saved, applies on next connect.
        send(
            &mut app,
            &client,
            CoreEvent::WarpUpdated(warp(true, false, true, true)),
            &mut cfg,
            &ip_tx,
        )
        .await;
        let w = app.warp.as_ref().unwrap();
        assert!(w.enabled && w.pending && !w.active);
        assert!(value_for(SettingsId::Warp, &app).contains("pending reconnect"));
        assert!(
            app.last_msg
                .as_ref()
                .is_some_and(|(m, _)| m == "WARP updated (applies on next connect)")
        );

        // 3. Reconnect with WARP applied: pending clears, active set.
        send(
            &mut app,
            &client,
            CoreEvent::ApplicationState(Box::new(state_with(
                "connected",
                serde_json::to_value(warp(true, true, false, true)).unwrap(),
            ))),
            &mut cfg,
            &ip_tx,
        )
        .await;
        let w = app.warp.as_ref().unwrap();
        assert!(w.enabled && w.active && !w.pending);
        let shown = value_for(SettingsId::Warp, &app);
        assert_eq!(shown, "● on · active");

        // 4. Disconnect: active clears.
        send(
            &mut app,
            &client,
            CoreEvent::ApplicationState(Box::new(state_with(
                "disconnected",
                serde_json::to_value(warp(true, false, false, true)).unwrap(),
            ))),
            &mut cfg,
            &ip_tx,
        )
        .await;
        let w = app.warp.as_ref().unwrap();
        assert!(w.enabled && !w.active && !w.pending);
        assert_eq!(value_for(SettingsId::Warp, &app), "● on");

        // A second client or old core without `warp` clears local state.
        send(
            &mut app,
            &client,
            CoreEvent::ApplicationState(Box::new(state_with("disconnected", json!(null)))),
            &mut cfg,
            &ip_tx,
        )
        .await;
        assert!(app.warp.is_none());

        // No `get-application-state` storms from ApplicationState/WarpUpdated arms.
        assert!(
            tokio::time::timeout(Duration::from_millis(100), peer_read.recv())
                .await
                .is_err()
        );
    }

    #[tokio::test]
    async fn warp_error_placeholder_and_set_warp_failed_warning() {
        let (client, _client_read, _peer_read) = fake_client();
        let (ip_tx, _ip_rx) = mpsc::unbounded_channel();
        let mut app = make_app();
        let mut cfg = safe_cfg(&app);

        send(
            &mut app,
            &client,
            CoreEvent::ApplicationState(Box::new(state_with(
                "disconnected",
                json!({
                    "enabled": false,
                    "configured": false,
                    "endpoint": "host\x1b]0;x\x07.example",
                    "addresses": ["10.0.0.1\r\n"],
                    "error": "decrypt failed\n\x1b[2J"
                }),
            ))),
            &mut cfg,
            &ip_tx,
        )
        .await;
        let w = app.warp.as_ref().unwrap();
        assert!(!w.error.chars().any(char::is_control));
        assert!(!w.endpoint.chars().any(char::is_control));
        assert!(!w.addresses.iter().any(|a| a.chars().any(char::is_control)));
        let value = value_for(SettingsId::Warp, &app);
        assert!(value.starts_with("error:"), "{value}");
        assert!(value.contains("decrypt failed"), "{value}");
        assert!(!value.chars().any(char::is_control));

        // Core rejection of `set-warp` arrives as a request-scoped `warn`.
        send(
            &mut app,
            &client,
            CoreEvent::Warning {
                key: "set-warp-failed".into(),
                content: "WARP is not configured; run whoisthat warp import <file>".into(),
            },
            &mut cfg,
            &ip_tx,
        )
        .await;
        assert!(
            app.last_msg
                .as_ref()
                .is_some_and(|(m, _)| m.starts_with("Warning: WARP is not configured"))
        );

        // Handshake probe failure adds an actionable hint for the TUI toast.
        send(
            &mut app,
            &client,
            CoreEvent::Warning {
                key: "connect-failed".into(),
                content: "warp handshake probe failed: warp probe timed out".into(),
            },
            &mut cfg,
            &ip_tx,
        )
        .await;
        assert!(
            app.last_msg
                .as_ref()
                .is_some_and(|(m, _)| m.contains("check VPN UDP relay or turn WARP off")),
            "{:?}",
            app.last_msg
        );

        // Case-insensitive match; unrelated warnings keep the plain shape.
        send(
            &mut app,
            &client,
            CoreEvent::Warning {
                key: "update-routing-failed".into(),
                content: "WARP Handshake Probe Failed: timed out".into(),
            },
            &mut cfg,
            &ip_tx,
        )
        .await;
        assert!(
            app.last_msg
                .as_ref()
                .is_some_and(|(m, _)| m.starts_with("Warning: check VPN UDP relay"))
        );
        send(
            &mut app,
            &client,
            CoreEvent::Warning {
                key: "other".into(),
                content: "synthetic unrelated warning".into(),
            },
            &mut cfg,
            &ip_tx,
        )
        .await;
        assert_eq!(
            app.last_msg.as_ref().map(|(m, _)| m.as_str()),
            Some("Warning: synthetic unrelated warning")
        );

        // Clearing the profile reports a clear message, not "applies on connect".
        send(
            &mut app,
            &client,
            CoreEvent::WarpUpdated(warp(false, false, false, false)),
            &mut cfg,
            &ip_tx,
        )
        .await;
        assert_eq!(
            app.last_msg.as_ref().map(|(m, _)| m.as_str()),
            Some("WARP profile cleared (WARP disabled)")
        );
        assert_eq!(value_for(SettingsId::Warp, &app), "not configured");
    }

    #[tokio::test]
    async fn status_and_tun_changes_request_application_state() {
        let (client, _client_read, mut peer_read) = fake_client();
        let (ip_tx, _ip_rx) = mpsc::unbounded_channel();
        let mut app = make_app();
        let mut cfg = safe_cfg(&app);

        for conn in ["connected", "disconnected"] {
            // Profile stays None so `StatusChanged` does not persist config.toml.
            app.connection_status = ProxyStatus {
                connection: conn.into(),
                profile: None,
                connected_at: 0,
                reason: String::new(),
            };
            send(
                &mut app,
                &client,
                CoreEvent::StatusChanged(Box::new(ProxyStatus {
                    connection: conn.into(),
                    profile: None,
                    connected_at: 0,
                    reason: String::new(),
                })),
                &mut cfg,
                &ip_tx,
            )
            .await;
            let msg = tokio::time::timeout(Duration::from_secs(1), peer_read.recv())
                .await
                .expect("StatusChanged must trigger get-application-state")
                .expect("peer closed");
            assert_eq!(msg.msg, "get-application-state");
        }

        send(
            &mut app,
            &client,
            CoreEvent::TunStatusChanged(true),
            &mut cfg,
            &ip_tx,
        )
        .await;
        let msg = tokio::time::timeout(Duration::from_secs(1), peer_read.recv())
            .await
            .expect("TunStatusChanged must trigger get-application-state")
            .expect("peer closed");
        assert_eq!(msg.msg, "get-application-state");
        assert!(app.tun_enabled);
    }
}
