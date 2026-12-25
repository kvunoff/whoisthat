use log::warn;
use std::time::Duration;
use tokio::sync::mpsc;

use super::CoreClient;
use super::connection::{CoreConnection, CoreReadHalf, Endpoint};
use super::protocol::*;

use crate::core_spawn::spawn_core;

#[derive(Debug, Clone)]
pub enum CoreEvent {
    ApplicationState(Box<ApplicationState>),
    StatusChanged(Box<ProxyStatus>),
    ProfilesAdded(Vec<Profile>),
    ProfilesDeleted(Vec<ProfileID>),
    ProfileUpdated(Profile),
    ProfileDetails(ProfileDetails),
    GroupAdded(Group),
    GroupDeleted(i32),
    GroupUpdated(Group),
    SubscriptionUpdated {
        group: Group,
        profiles: Vec<Profile>,
        routing_profiles: Vec<RoutingProfileInfo>,
        auto: bool,
    },
    SubscriptionProgress(SubscriptionProgress),
    TunStatusChanged(bool),
    IsRootAnswer(bool),
    Warning {
        key: String,
        content: String,
    },
    Error(String),
    TrafficSample(TrafficSample),
    RoutingUpdated {
        group_id: i32,
        config: RoutingConfig,
        source: String,
        custom: Option<RoutingConfig>,
    },
    HwidUpdated(HwidData),
    TunNameUpdated(String),
    KillSwitchUpdated {
        enabled: bool,
        armed: bool,
    },
    SplitTunnelUpdated(String),
    AutoconnectUpdated(AutoconnectInfo),
    TestProgress(TestProgress),
    TestConfigUpdated(TestConfig),
    AntiDPIUpdated(AntiDPIConfig),
    NetworkSettingsUpdated(NetworkSettings),
    ProxyPortsUpdated(crate::core_client::protocol::ProxyPorts),
    MemorySettingsUpdated(MemorySettings),
    WarpUpdated(WarpState),
    XrayProgress(XrayProgressNotification),
    ProfilesReordered {
        group_id: i32,
        profile_ids: Vec<i32>,
    },
    GroupsReordered {
        group_ids: Vec<i32>,
    },
    ProfileMoved {
        old_profile: ProfileID,
        new_profile: Profile,
    },
    Reconnected,
    Disconnected,
}

macro_rules! try_dispatch {
    ($msg:expr_2021, $name:expr_2021, $ty:ty, |$d:ident| $map:expr_2021) => {
        serde_json::from_value::<$ty>(($msg).data)
            .map(|$d| $map)
            .unwrap_or_else(|e| {
                warn!(concat!("Invalid ", $name, ": {}"), e);
                CoreEvent::Error(concat!("Invalid ", $name).into())
            })
    };
    ($msg:expr_2021, $name:expr_2021, $ty:ty, $var:ident) => {
        try_dispatch!($msg, $name, $ty, |d| CoreEvent::$var(d))
    };
}

/// Spawn a supervised read loop with automatic reconnect/respawn on disconnect.
///
/// On read error this attempts to recover by:
/// 1. Trying to reconnect to the still-running core (5 attempts × 500 ms).
/// 2. If that fails, spawning a fresh core and waiting up to 30 s for it to listen.
/// 3. On success: replaces both the read and the command connections inline
///    and emits `CoreEvent::Reconnected` so the UI can re-sync state.
/// 4. On failure: emits `CoreEvent::Disconnected` and terminates (terminal).
pub fn spawn_read_loop(
    mut conn: CoreReadHalf,
    client: CoreClient,
    endpoint: Endpoint,
    log_level: String,
    initial: Vec<CoreEvent>,
) -> mpsc::UnboundedReceiver<CoreEvent> {
    let (tx, rx) = mpsc::unbounded_channel();
    for event in initial {
        let _ = tx.send(event);
    }

    tokio::spawn(async move {
        loop {
            // Inner read loop — exit on read error.
            loop {
                match conn.recv().await {
                    Ok(msg) => {
                        let event = dispatch(msg);
                        if tx.send(event).is_err() {
                            return;
                        }
                    }
                    Err(e) => {
                        log::debug!("Core read error: {e}");
                        break;
                    }
                }
            }

            // Recovery phase.
            let _ = tx.send(CoreEvent::Warning {
                key: "core-disconnect".into(),
                content: "Core disconnected. Reconnecting...".into(),
            });
            log::info!("Core read loop disconnected; attempting recovery");

            let mut recovered = false;

            // (1) Try reconnecting to a still-alive core. The init wrapper
            // needs longer than the systemd path: it sleeps 2 s between
            // restarts, so the default 2.5 s window is far too short.
            let attempts =
                if crate::lifecycle::effective_backend() == crate::lifecycle::Backend::Init {
                    60
                } else {
                    5
                };
            for attempt in 1..=attempts {
                tokio::time::sleep(Duration::from_millis(500)).await;
                let Ok((read_half, write_half)) = CoreConnection::connect_split(&endpoint).await
                else {
                    log::debug!("reconnect attempt {attempt}/{attempts} failed (core connect)");
                    continue;
                };
                client.replace_writer(write_half).await;
                conn = read_half;
                recovered = true;
                break;
            }

            // (2) Respawn core from scratch if reconnect failed.
            if !recovered {
                log::info!("Reconnect failed; spawning fresh core");
                if let Err(e) = spawn_core(&log_level) {
                    log::error!("Failed to respawn core: {e}");
                } else {
                    for _ in 0..30 {
                        if CoreConnection::connect_endpoint(&endpoint).await.is_ok() {
                            recovered = true;
                            break;
                        }
                        tokio::time::sleep(Duration::from_secs(1)).await;
                    }
                    if recovered {
                        match CoreConnection::connect_split(&endpoint).await {
                            Ok((read_half, write_half)) => {
                                client.replace_writer(write_half).await;
                                conn = read_half;
                            }
                            Err(_) => recovered = false,
                        }
                    }
                }
            }

            if recovered {
                log::info!("Recovery succeeded; resuming read loop");
                if tx.send(CoreEvent::Reconnected).is_err() {
                    return;
                }
                continue;
            }

            log::error!("Recovery failed; giving up");
            let _ = tx.send(CoreEvent::Disconnected);
            return;
        }
    });

    rx
}

pub(crate) fn dispatch(msg: TcpMessage) -> CoreEvent {
    match msg.msg.as_str() {
        "application-state" => {
            try_dispatch!(msg, "application-state", ApplicationState, |d| {
                CoreEvent::ApplicationState(Box::new(d))
            })
        }
        "status-changed" => try_dispatch!(msg, "status-changed", ProxyStatus, |d| {
            CoreEvent::StatusChanged(Box::new(d))
        }),
        "profiles-added" => try_dispatch!(msg, "profiles-added", ProfilesAdded, |d| {
            CoreEvent::ProfilesAdded(d.profiles)
        }),
        "profiles-deleted" => try_dispatch!(msg, "profiles-deleted", ProfilesDeleted, |d| {
            CoreEvent::ProfilesDeleted(d.deleted_profiles)
        }),
        "profile-updated" => try_dispatch!(msg, "profile-updated", ProfileUpdated, |d| {
            CoreEvent::ProfileUpdated(d.profile)
        }),
        "profile-details" => {
            try_dispatch!(msg, "profile-details", ProfileDetails, ProfileDetails)
        }
        "group-added" => try_dispatch!(msg, "group-added", GroupAdded, |d| CoreEvent::GroupAdded(
            Group {
                id: d.id,
                name: d.name,
                subscription_url: d.subscription_url,
                last_id: 0,
                ..Default::default()
            }
        )),
        "group-deleted" => try_dispatch!(msg, "group-deleted", GroupDeleted, |d| {
            CoreEvent::GroupDeleted(d.id)
        }),
        "group-updated" => try_dispatch!(msg, "group-updated", Group, GroupUpdated),
        "subscription-updated" => {
            try_dispatch!(msg, "subscription-updated", SubscriptionUpdated, |d| {
                CoreEvent::SubscriptionUpdated {
                    group: d.group,
                    profiles: d.profiles,
                    routing_profiles: d.routing_profiles,
                    auto: d.auto,
                }
            })
        }
        "subscription-progress" => {
            try_dispatch!(msg, "subscription-progress", SubscriptionProgress, |d| {
                CoreEvent::SubscriptionProgress(d)
            })
        }
        "profiles-reordered" => {
            try_dispatch!(msg, "profiles-reordered", ProfilesReordered, |d| {
                CoreEvent::ProfilesReordered {
                    group_id: d.group_id,
                    profile_ids: d.profile_ids,
                }
            })
        }
        "groups-reordered" => {
            try_dispatch!(msg, "groups-reordered", GroupsReordered, |d| {
                CoreEvent::GroupsReordered {
                    group_ids: d.group_ids,
                }
            })
        }
        "profile-moved" => {
            try_dispatch!(msg, "profile-moved", ProfileMoved, |d| {
                CoreEvent::ProfileMoved {
                    old_profile: d.old_profile,
                    new_profile: d.new_profile,
                }
            })
        }
        "tun-status-changed" => try_dispatch!(msg, "tun-status-changed", TunStatus, |d| {
            CoreEvent::TunStatusChanged(d.is_enabled)
        }),
        "is-root-answer" => try_dispatch!(msg, "is-root-answer", IsRootAnswer, |d| {
            CoreEvent::IsRootAnswer(d.is_root)
        }),
        "warn" => try_dispatch!(msg, "warn", Warning, |d| CoreEvent::Warning {
            key: d.key,
            content: d.content,
        }),
        "error" => try_dispatch!(msg, "error", Warning, |d| CoreEvent::Error(d.content)),
        "traffic-sample" => try_dispatch!(msg, "traffic-sample", TrafficSample, TrafficSample),
        "routing-updated" => try_dispatch!(msg, "routing-updated", RoutingUpdated, |d| {
            CoreEvent::RoutingUpdated {
                group_id: d.group_id,
                config: d.config,
                source: d.source,
                custom: d.custom,
            }
        }),
        "hwid-updated" => try_dispatch!(msg, "hwid-updated", HwidData, HwidUpdated),
        "tun-name-updated" => try_dispatch!(msg, "tun-name-updated", SetTunNameData, |d| {
            CoreEvent::TunNameUpdated(d.tun_name)
        }),
        "kill-switch-updated" => {
            try_dispatch!(msg, "kill-switch-updated", SetKillSwitchData, |d| {
                CoreEvent::KillSwitchUpdated {
                    enabled: d.enabled,
                    armed: d.armed,
                }
            })
        }
        "split-tunnel-updated" => {
            try_dispatch!(msg, "split-tunnel-updated", SetSplitTunnelData, |d| {
                CoreEvent::SplitTunnelUpdated(d.mode)
            })
        }
        "autoconnect-updated" => try_dispatch!(
            msg,
            "autoconnect-updated",
            AutoconnectInfo,
            AutoconnectUpdated
        ),
        "test-progress" => {
            try_dispatch!(msg, "test-progress", TestProgress, TestProgress)
        }
        "test-config-updated" => {
            try_dispatch!(msg, "test-config-updated", TestConfigUpdated, |d| {
                CoreEvent::TestConfigUpdated(d.config)
            })
        }
        "anti-dpi-updated" => {
            try_dispatch!(msg, "anti-dpi-updated", AntiDPIUpdated, |d| {
                CoreEvent::AntiDPIUpdated(d.config)
            })
        }
        "network-settings-updated" => {
            try_dispatch!(
                msg,
                "network-settings-updated",
                NetworkSettingsUpdated,
                |d| { CoreEvent::NetworkSettingsUpdated(d.config) }
            )
        }
        "proxy-ports-updated" => {
            try_dispatch!(msg, "proxy-ports-updated", ProxyPortsUpdated, |d| {
                CoreEvent::ProxyPortsUpdated(crate::core_client::protocol::ProxyPorts {
                    socks_port: d.socks_port,
                    http_port: d.http_port,
                })
            })
        }
        "memory-settings-updated" => {
            try_dispatch!(msg, "memory-settings-updated", MemorySettingsUpdated, |d| {
                CoreEvent::MemorySettingsUpdated(d.config)
            })
        }
        "warp-updated" => {
            try_dispatch!(msg, "warp-updated", WarpUpdated, |d| {
                CoreEvent::WarpUpdated(d.state)
            })
        }
        "xray-progress" => {
            try_dispatch!(msg, "xray-progress", XrayProgressNotification, |d| {
                CoreEvent::XrayProgress(d)
            })
        }
        other => {
            warn!("Unknown message type: {}", other);
            CoreEvent::Error(format!("Unknown message: {}", other))
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn make_msg(msg: &str, data: serde_json::Value) -> TcpMessage {
        TcpMessage {
            msg: msg.to_string(),
            data,
            id: None,
        }
    }

    #[test]
    fn test_dispatch_application_state() {
        let event = dispatch(make_msg(
            "application-state",
            json!({
                "groups": [],
                "connection-status": { "connection": "disconnected", "connected_at": 0 },
                "tun-status": false
            }),
        ));
        assert!(matches!(event, CoreEvent::ApplicationState(_)));
        // Legacy core without version fields defaults to 0/empty.
        if let CoreEvent::ApplicationState(s) = event {
            assert_eq!(s.protocol_version, 0);
            assert!(s.core_version.is_empty());
        } else {
            panic!("expected ApplicationState");
        }
    }

    #[test]
    fn test_dispatch_application_state_with_core_version() {
        let event = dispatch(make_msg(
            "application-state",
            json!({
                "groups": [],
                "connection-status": { "connection": "disconnected", "connected_at": 0 },
                "tun-status": false,
                "core_version": "0.1.1",
                "protocol_version": 1
            }),
        ));
        if let CoreEvent::ApplicationState(s) = event {
            assert_eq!(s.core_version, "0.1.1");
            assert_eq!(s.protocol_version, 1);
        } else {
            panic!("expected ApplicationState");
        }
    }

    #[test]
    fn test_dispatch_application_state_armed_flag() {
        let event = dispatch(make_msg(
            "application-state",
            json!({
                "groups": [],
                "connection-status": { "connection": "disconnected", "connected_at": 0 },
                "tun-status": false,
                "kill_switch": true,
                "kill_switch_armed": true
            }),
        ));
        match event {
            CoreEvent::ApplicationState(s) => {
                assert!(s.kill_switch);
                assert!(s.kill_switch_armed);
            }
            other => panic!("unexpected event: {other:?}"),
        }
    }

    #[test]
    fn test_dispatch_kill_switch_updated_carries_armed() {
        let event = dispatch(make_msg(
            "kill-switch-updated",
            json!({"enabled": true, "armed": false}),
        ));
        match event {
            CoreEvent::KillSwitchUpdated { enabled, armed } => {
                assert!(enabled);
                assert!(!armed);
            }
            other => panic!("unexpected event: {other:?}"),
        }
    }

    #[test]
    fn test_dispatch_status_changed() {
        let event = dispatch(make_msg(
            "status-changed",
            json!({
                "connection": "connected",
                "connected_at": 1234567890
            }),
        ));
        assert!(matches!(event, CoreEvent::StatusChanged(_)));
    }

    #[test]
    fn test_dispatch_profiles_added() {
        let event = dispatch(make_msg(
            "profiles-added",
            json!({
                "profiles": [{ "id": 1, "group_id": 2 }]
            }),
        ));
        if let CoreEvent::ProfilesAdded(profiles) = event {
            assert_eq!(profiles.len(), 1);
            assert_eq!(profiles[0].id, 1);
        } else {
            panic!("expected ProfilesAdded");
        }
    }

    #[test]
    fn test_dispatch_profiles_deleted() {
        let event = dispatch(make_msg(
            "profiles-deleted",
            json!({
                "deleted-profiles": [{ "id": 3, "group_id": 1 }]
            }),
        ));
        if let CoreEvent::ProfilesDeleted(ids) = event {
            assert_eq!(ids.len(), 1);
            assert_eq!(ids[0].id, 3);
        } else {
            panic!("expected ProfilesDeleted");
        }
    }

    #[test]
    fn test_dispatch_profile_updated() {
        let event = dispatch(make_msg(
            "profile-updated",
            json!({
                "profile": { "id": 5, "group_id": 2 }
            }),
        ));
        if let CoreEvent::ProfileUpdated(p) = event {
            assert_eq!(p.id, 5);
        } else {
            panic!("expected ProfileUpdated");
        }
    }

    #[test]
    fn test_dispatch_group_added() {
        let event = dispatch(make_msg(
            "group-added",
            json!({
                "id": 10, "name": "MyGroup", "subscription_url": ""
            }),
        ));
        if let CoreEvent::GroupAdded(g) = event {
            assert_eq!(g.id, 10);
            assert_eq!(g.name, "MyGroup");
            assert_eq!(g.last_id, 0);
        } else {
            panic!("expected GroupAdded");
        }
    }

    #[test]
    fn test_dispatch_group_deleted() {
        let event = dispatch(make_msg("group-deleted", json!({ "id": 7 })));
        assert!(matches!(event, CoreEvent::GroupDeleted(7)));
    }

    #[test]
    fn test_dispatch_group_updated() {
        let event = dispatch(make_msg(
            "group-updated",
            json!({ "id": 3, "name": "Updated" }),
        ));
        if let CoreEvent::GroupUpdated(g) = event {
            assert_eq!(g.id, 3);
        } else {
            panic!("expected GroupUpdated");
        }
    }

    #[test]
    fn test_dispatch_subscription_updated() {
        let event = dispatch(make_msg(
            "subscription-updated",
            json!({
                "group_id": 1,
                "group": { "id": 1, "name": "Sub" },
                "profiles": [{ "id": 1, "group_id": 1 }]
            }),
        ));
        if let CoreEvent::SubscriptionUpdated {
            group,
            profiles,
            routing_profiles,
            auto,
        } = event
        {
            assert_eq!(group.id, 1);
            assert_eq!(profiles.len(), 1);
            assert_eq!(routing_profiles.len(), 0);
            assert!(!auto);
        } else {
            panic!("expected SubscriptionUpdated");
        }
    }

    #[test]
    fn test_dispatch_subscription_updated_with_routing_profiles() {
        let event = dispatch(make_msg(
            "subscription-updated",
            json!({
                "group_id": 1,
                "group": { "id": 1, "name": "Sub", "routing_mode": "auto", "active_routing_profile_id": "r1" },
                "profiles": [],
                "routing_profiles": [{
                    "id": "r1",
                    "name": "Route 1",
                    "state": "ready",
                    "active": true,
                    "rules_count": 5
                }]
            }),
        ));
        if let CoreEvent::SubscriptionUpdated {
            group,
            profiles: _,
            routing_profiles,
            auto: _,
        } = event
        {
            assert_eq!(group.routing_mode, "auto");
            assert_eq!(group.active_routing_profile_id, "r1");
            assert_eq!(routing_profiles.len(), 1);
            assert_eq!(routing_profiles[0].id, "r1");
            assert_eq!(routing_profiles[0].name, "Route 1");
            assert!(routing_profiles[0].active);
            assert_eq!(routing_profiles[0].rules_count, 5);
        } else {
            panic!("expected SubscriptionUpdated");
        }
    }

    #[test]
    fn test_dispatch_tun_status_changed() {
        let event = dispatch(make_msg(
            "tun-status-changed",
            json!({ "is_enabled": true }),
        ));
        assert!(matches!(event, CoreEvent::TunStatusChanged(true)));
    }

    #[test]
    fn test_dispatch_is_root_answer() {
        let event = dispatch(make_msg("is-root-answer", json!({ "IsRoot": false })));
        assert!(matches!(event, CoreEvent::IsRootAnswer(false)));
    }

    #[test]
    fn test_dispatch_warn() {
        let event = dispatch(make_msg("warn", json!({ "key": "k1", "content": "msg" })));
        if let CoreEvent::Warning { key, content } = event {
            assert_eq!(key, "k1");
            assert_eq!(content, "msg");
        } else {
            panic!("expected Warning");
        }
    }

    #[test]
    fn test_dispatch_error() {
        let event = dispatch(make_msg("error", json!({ "key": "", "content": "boom" })));
        if let CoreEvent::Error(msg) = event {
            assert_eq!(msg, "boom");
        } else {
            panic!("expected Error");
        }
    }

    #[test]
    fn test_dispatch_traffic_sample() {
        let event = dispatch(make_msg(
            "traffic-sample",
            json!({
                "session_id": "1-1000", "proxy_up": 100, "proxy_down": 200,
                "proxy_rate_up": 10, "proxy_rate_down": 20
            }),
        ));
        if let CoreEvent::TrafficSample(s) = event {
            assert_eq!(s.session_id, "1-1000");
            assert_eq!(s.proxy_up, 100);
            assert_eq!(s.proxy_down, 200);
            assert_eq!(s.proxy_rate_down, 20);
        } else {
            panic!("expected TrafficSample");
        }
    }

    #[test]
    fn test_dispatch_routing_updated() {
        let event = dispatch(make_msg(
            "routing-updated",
            json!({
                "group_id": 1,
                "source": "custom",
                "config": { "domain_strategy": "IPIfNonMatch", "rules": [] },
                "custom": { "domain_strategy": "AsIs", "rules": [] }
            }),
        ));
        if let CoreEvent::RoutingUpdated {
            group_id,
            config,
            source,
            custom,
        } = event
        {
            assert_eq!(group_id, 1);
            assert_eq!(config.domain_strategy, "IPIfNonMatch");
            assert_eq!(source, "custom");
            assert!(custom.is_some());
        } else {
            panic!("expected RoutingUpdated");
        }
    }

    #[test]
    fn test_dispatch_routing_updated_legacy_payload() {
        let event = dispatch(make_msg(
            "routing-updated",
            json!({
                "config": { "domain_strategy": "IPIfNonMatch", "rules": [] }
            }),
        ));
        if let CoreEvent::RoutingUpdated {
            group_id,
            source,
            custom,
            ..
        } = event
        {
            assert_eq!(group_id, 0);
            assert!(source.is_empty());
            assert!(custom.is_none());
        } else {
            panic!("expected RoutingUpdated");
        }
    }

    #[test]
    fn test_dispatch_hwid_updated() {
        let event = dispatch(make_msg(
            "hwid-updated",
            json!({
                "enabled": true, "hwid": "abc123", "user_agent": "", "platform": "", "kernel": "", "model": ""
            }),
        ));
        if let CoreEvent::HwidUpdated(h) = event {
            assert!(h.enabled);
            assert_eq!(h.hwid, "abc123");
        } else {
            panic!("expected HwidUpdated");
        }
    }

    #[test]
    fn test_dispatch_unknown_message() {
        let event = dispatch(make_msg("totally-unknown", json!({})));
        assert!(matches!(event, CoreEvent::Error(_)));
        if let CoreEvent::Error(msg) = event {
            assert!(msg.contains("totally-unknown"));
        }
    }

    #[test]
    fn test_dispatch_invalid_json_for_known_type() {
        // "groups" field is required for application-state but missing
        let event = dispatch(make_msg("application-state", json!({ "garbage": true })));
        assert!(matches!(event, CoreEvent::Error(_)));
    }

    #[test]
    fn test_dispatch_tun_name_updated() {
        let event = dispatch(make_msg(
            "tun-name-updated",
            json!({ "tun_name": "mytun0" }),
        ));
        if let CoreEvent::TunNameUpdated(name) = event {
            assert_eq!(name, "mytun0");
        } else {
            panic!("expected TunNameUpdated");
        }
    }

    #[test]
    fn test_dispatch_autoconnect_updated() {
        let event = dispatch(make_msg(
            "autoconnect-updated",
            json!({
                "enabled": true, "mode": "tun"
            }),
        ));
        if let CoreEvent::AutoconnectUpdated(info) = event {
            assert!(info.enabled);
            assert_eq!(info.mode, "tun");
        } else {
            panic!("expected AutoconnectUpdated");
        }
    }

    #[test]
    fn test_dispatch_test_progress() {
        let event = dispatch(make_msg(
            "test-progress",
            json!({ "group_id": 5, "tested": 12, "total": 30 }),
        ));
        if let CoreEvent::TestProgress(p) = event {
            assert_eq!(p.group_id, 5);
            assert_eq!(p.tested, 12);
            assert_eq!(p.total, 30);
        } else {
            panic!("expected TestProgress");
        }
    }

    #[test]
    fn test_dispatch_warp_updated() {
        let event = dispatch(make_msg(
            "warp-updated",
            json!({"state": {"enabled": true, "configured": true, "pending": true}}),
        ));
        match event {
            CoreEvent::WarpUpdated(w) => {
                assert!(w.enabled && w.pending && !w.active && w.configured);
            }
            other => panic!("expected WarpUpdated, got {other:?}"),
        }
    }

    #[test]
    fn test_dispatch_anti_dpi_updated() {
        let event = dispatch(make_msg(
            "anti-dpi-updated",
            json!({
                "config": {
                    "fragment": {
                        "enabled": true,
                        "packets": "tlshello",
                        "length": "100-200",
                        "interval": "10-20"
                    },
                    "noise": {
                        "enabled": true,
                        "type": "hex",
                        "packet": "00ff",
                        "delay": "10-16"
                    }
                }
            }),
        ));
        if let CoreEvent::AntiDPIUpdated(c) = event {
            assert!(c.fragment.enabled);
            assert_eq!(c.fragment.packets, "tlshello");
            assert_eq!(c.noise.noise_type, "hex");
            assert_eq!(c.noise.packet, "00ff");
        } else {
            panic!("expected AntiDPIUpdated");
        }
    }

    #[test]
    fn test_dispatch_profile_updated_rich_fields() {
        let event = dispatch(make_msg(
            "profile-updated",
            json!({
                "profile": {
                    "id": 5, "group_id": 2,
                    "test-result": 120,
                    "tested_at": 1700000000,
                    "loss-pct": 0,
                    "jitter-ms": 8
                }
            }),
        ));
        if let CoreEvent::ProfileUpdated(p) = event {
            assert_eq!(p.test_result, 120);
            assert_eq!(p.tested_at, 1700000000);
            assert_eq!(p.jitter_ms, 8);
            assert_eq!(p.loss_pct, 0);
        } else {
            panic!("expected ProfileUpdated");
        }
    }

    #[test]
    fn test_dispatch_xray_progress() {
        let event = dispatch(make_msg(
            "xray-progress",
            json!({
                "status": "downloading",
                "version": "v26.3.27",
                "progress": 42,
                "bytes_downloaded": 4200,
                "total_bytes": 10000
            }),
        ));
        if let CoreEvent::XrayProgress(p) = event {
            assert_eq!(p.status, "downloading");
            assert_eq!(p.version, "v26.3.27");
            assert_eq!(p.progress, 42);
            assert_eq!(p.bytes_downloaded, 4200);
            assert_eq!(p.total_bytes, 10000);
        } else {
            panic!("expected XrayProgress");
        }
    }

    #[test]
    fn test_dispatch_profiles_reordered() {
        let event = dispatch(make_msg(
            "profiles-reordered",
            json!({
                "group_id": 3,
                "profile_ids": [10, 30, 20]
            }),
        ));
        if let CoreEvent::ProfilesReordered {
            group_id,
            profile_ids,
        } = event
        {
            assert_eq!(group_id, 3);
            assert_eq!(profile_ids, vec![10, 30, 20]);
        } else {
            panic!("expected ProfilesReordered");
        }
    }

    #[test]
    fn test_dispatch_groups_reordered() {
        let event = dispatch(make_msg(
            "groups-reordered",
            json!({
                "group_ids": [2, 1, 3]
            }),
        ));
        if let CoreEvent::GroupsReordered { group_ids } = event {
            assert_eq!(group_ids, vec![2, 1, 3]);
        } else {
            panic!("expected GroupsReordered");
        }
    }

    #[test]
    fn test_dispatch_proxy_ports_and_memory_settings() {
        match dispatch(make_msg(
            "proxy-ports-updated",
            json!({"socks_port": 1080, "http_port": 8080}),
        )) {
            CoreEvent::ProxyPortsUpdated(p) => {
                assert_eq!(p.socks_port, 1080);
                assert_eq!(p.http_port, 8080);
            }
            other => panic!("unexpected event: {other:?}"),
        }
        match dispatch(make_msg(
            "memory-settings-updated",
            json!({"config": {"disable_transparent_huge_pages": true}}),
        )) {
            CoreEvent::MemorySettingsUpdated(m) => {
                assert!(m.disable_transparent_huge_pages);
            }
            other => panic!("unexpected event: {other:?}"),
        }
    }

    #[test]
    fn test_dispatch_profile_details() {
        let event = dispatch(make_msg(
            "profile-details",
            json!({
                "group_id": 1,
                "id": 9,
                "transport": "ws",
                "security": "tls",
                "sni": "example.com",
                "path": "/ws"
            }),
        ));
        if let CoreEvent::ProfileDetails(details) = event {
            assert_eq!(details.group_id, 1);
            assert_eq!(details.id, 9);
            assert_eq!(details.transport, "ws");
            assert_eq!(details.security, "tls");
            assert_eq!(details.sni, "example.com");
            assert_eq!(details.path, "/ws");
        } else {
            panic!("expected ProfileDetails");
        }
    }

    #[test]
    fn test_dispatch_profile_moved() {
        let event = dispatch(make_msg(
            "profile-moved",
            json!({
                "old_profile": { "id": 5, "group_id": 1 },
                "new_profile": { "id": 9, "group_id": 2, "name": "Moved" }
            }),
        ));
        if let CoreEvent::ProfileMoved {
            old_profile,
            new_profile,
        } = event
        {
            assert_eq!(old_profile.id, 5);
            assert_eq!(old_profile.group_id, 1);
            assert_eq!(new_profile.id, 9);
            assert_eq!(new_profile.group_id, 2);
            assert_eq!(new_profile.name, "Moved");
        } else {
            panic!("expected ProfileMoved");
        }
    }
}
