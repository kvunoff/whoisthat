use std::sync::Arc;
use std::sync::atomic::{AtomicU64, Ordering};
use tokio::sync::Mutex;

use super::connection::CoreWriteHalf;
use super::protocol::*;

static REPAIR_ID: AtomicU64 = AtomicU64::new(0);

pub struct CoreClient {
    writer: Arc<Mutex<CoreWriteHalf>>,
}

impl CoreClient {
    pub fn new(writer: CoreWriteHalf) -> Self {
        Self {
            writer: Arc::new(Mutex::new(writer)),
        }
    }

    pub async fn replace_writer(&self, new_writer: CoreWriteHalf) {
        *self.writer.lock().await = new_writer;
    }

    pub fn clone_ref(&self) -> Self {
        Self {
            writer: self.writer.clone(),
        }
    }

    pub async fn get_application_state(&self) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send("get-application-state", &GetApplicationStateData::default())
            .await
    }

    /// Ask for sanitized stream metadata of a managed JSON profile. Older cores
    /// do not know the command and simply do not reply; the TUI keeps its
    /// URI-based fallback.
    pub async fn get_profile_details(&self, group_id: i32, profile_id: i32) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send(
                "get-profile-details",
                &ProfileID {
                    id: profile_id,
                    group_id,
                },
            )
            .await
    }

    pub async fn connect(&self, group_id: i32, profile_id: i32) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send(
                "connect",
                &ConnectData {
                    profile: ProfileID {
                        id: profile_id,
                        group_id,
                    },
                },
            )
            .await
    }

    pub async fn disconnect(&self) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send("disconnect", &DisconnectData {})
            .await
    }

    /// Fire-and-forget: the core logs the change and does not reply, so no
    /// client (including CLI listeners) sees an unexpected `ok` frame.
    pub async fn set_log_level(&self, level: &str) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send(
                "set-log-level",
                &SetLogLevelData {
                    level: level.to_string(),
                },
            )
            .await
    }

    pub async fn add_profiles(&self, uris: &str, group_id: i32) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send(
                "add-profiles",
                &AddProfilesData {
                    uris: uris.to_string(),
                    group_id,
                },
            )
            .await
    }

    pub async fn delete_profiles(&self, profiles: &[ProfileID]) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send(
                "delete-profiles",
                &DeleteProfilesData {
                    profiles: profiles.to_vec(),
                },
            )
            .await
    }

    pub async fn test_profile(
        &self,
        group_id: i32,
        profile_id: i32,
        method: &str,
    ) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send(
                "test-profile",
                &TestProfileData {
                    profile: ProfileID {
                        id: profile_id,
                        group_id,
                    },
                    method: method.to_string(),
                    sample_count: 0,
                },
            )
            .await
    }

    pub async fn test_group(
        &self,
        group_id: i32,
        method: &str,
        sample_count: i32,
    ) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send(
                "test-group",
                &TestGroupData {
                    group_id,
                    method: method.to_string(),
                    sample_count,
                },
            )
            .await
    }

    pub async fn cancel_tests(&self) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send("cancel-tests", &CancelTestsData {})
            .await
    }

    pub async fn set_test_config(&self, config: &TestConfig) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send(
                "set-test-config",
                &SetTestConfigData {
                    config: config.clone(),
                },
            )
            .await
    }

    pub async fn set_anti_dpi(&self, config: &AntiDPIConfig) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send(
                "set-anti-dpi",
                &SetAntiDPIData {
                    config: config.clone(),
                },
            )
            .await
    }

    pub async fn set_network_settings(&self, config: &NetworkSettings) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send(
                "set-network-settings",
                &SetNetworkSettingsData {
                    config: config.clone(),
                },
            )
            .await
    }

    pub async fn set_proxy_ports(&self, socks_port: i32, http_port: i32) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send(
                "set-proxy-ports",
                &SetProxyPortsData {
                    socks_port,
                    http_port,
                },
            )
            .await
    }

    pub async fn set_memory_settings(&self, config: &MemorySettings) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send(
                "set-memory-settings",
                &SetMemorySettingsData {
                    config: config.clone(),
                },
            )
            .await
    }

    pub async fn set_warp(
        &self,
        enabled: Option<bool>,
        wireguard_config: Option<String>,
        clear: bool,
    ) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send(
                "set-warp",
                &SetWarpData {
                    enabled,
                    wireguard_config: wireguard_config.unwrap_or_default(),
                    clear,
                },
            )
            .await
    }

    pub async fn enable_tun(&self) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send("enable-tun", &EnableTunData {})
            .await
    }

    pub async fn disable_tun(&self) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send("disable-tun", &DisableTunData {})
            .await
    }

    pub async fn set_tun_name(&self, name: &str) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send(
                "set-tun-name",
                &SetTunNameData {
                    tun_name: name.to_string(),
                },
            )
            .await
    }

    pub async fn is_root(&self) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send("is-root", &IsRootData {})
            .await
    }

    /// Restore config.json from the core's last known good copy.
    pub async fn repair_config(&self) -> std::io::Result<()> {
        let id = format!(
            "repair-config-{}-{}",
            std::process::id(),
            REPAIR_ID.fetch_add(1, Ordering::Relaxed)
        );
        self.writer
            .lock()
            .await
            .send_with_id(&id, "repair-config", &serde_json::json!({}))
            .await
    }

    /// Restore the encrypted database from a daily snapshot. `None` restores
    /// the newest one, matching older cores.
    pub async fn restore_db(&self, day: Option<&str>) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send(
                "restore-db",
                &RestoreDbData {
                    day: day.unwrap_or_default().to_string(),
                },
            )
            .await
    }

    pub async fn rename_profile(
        &self,
        group_id: i32,
        profile_id: i32,
        name: &str,
    ) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send(
                "update-profile",
                &UpdateProfileData {
                    profile: ProfileID {
                        id: profile_id,
                        group_id,
                    },
                    name: name.to_string(),
                },
            )
            .await
    }

    pub async fn die(&self) -> std::io::Result<()> {
        self.writer.lock().await.send("die", &DieData {}).await
    }

    pub async fn update_subscription(&self, group_id: i32) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send(
                "update-subscription",
                &UpdateSubscriptionData {
                    group_id,
                    progress: true,
                },
            )
            .await
    }

    pub async fn cancel_subscription(&self, group_id: i32) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send("cancel-subscription", &CancelSubscriptionData { group_id })
            .await
    }

    pub async fn reorder_profiles(
        &self,
        group_id: i32,
        profile_ids: Vec<i32>,
    ) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send(
                "reorder-profiles",
                &ReorderProfilesData {
                    group_id,
                    profile_ids,
                },
            )
            .await
    }

    pub async fn reorder_groups(&self, group_ids: Vec<i32>) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send("reorder-groups", &ReorderGroupsData { group_ids })
            .await
    }

    pub async fn delete_group(&self, id: i32) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send("delete-group", &DeleteGroupData { id })
            .await
    }

    pub async fn add_group(&self, name: &str, subscription_url: &str) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send(
                "add-group",
                &AddGroupData {
                    name: name.to_string(),
                    subscription_url: subscription_url.to_string(),
                },
            )
            .await
    }

    pub async fn update_group(
        &self,
        id: i32,
        name: &str,
        subscription_url: &str,
        auto_update: Option<bool>,
        update_interval: Option<i64>,
    ) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send(
                "update-group",
                &UpdateGroupData {
                    id,
                    name: name.to_string(),
                    subscription_url: subscription_url.to_string(),
                    auto_update,
                    update_interval,
                },
            )
            .await
    }

    pub async fn get_routing(&self, group_id: i32) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send("get-routing", &GetRoutingData { group_id })
            .await
    }

    pub async fn update_routing(
        &self,
        group_id: i32,
        config: &RoutingConfig,
    ) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send(
                "update-routing",
                &UpdateRoutingData {
                    group_id,
                    config: config.clone(),
                },
            )
            .await
    }

    pub async fn set_manual_routing_source(
        &self,
        group_id: i32,
        source: &str,
    ) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send(
                "set-manual-routing-source",
                &SetManualRoutingSourceData {
                    group_id,
                    source: source.to_string(),
                },
            )
            .await
    }

    pub async fn set_hwid(&self, data: &SetHwidData) -> std::io::Result<()> {
        self.writer.lock().await.send("set-hwid", data).await
    }

    pub async fn set_kill_switch(&self, enabled: bool) -> std::io::Result<()> {
        self.set_kill_switch_force(enabled, false).await
    }

    pub async fn set_kill_switch_force(&self, enabled: bool, force: bool) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send(
                "set-kill-switch",
                &SetKillSwitchData {
                    enabled,
                    force,
                    armed: false,
                },
            )
            .await
    }

    pub async fn set_split_tunnel(&self, mode: &str) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send(
                "set-split-tunnel",
                &SetSplitTunnelData {
                    mode: mode.to_string(),
                },
            )
            .await
    }

    pub async fn set_autoconnect(
        &self,
        enabled: bool,
        group_id: i32,
        profile_id: i32,
        mode: &str,
    ) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send(
                "set-autoconnect",
                &SetAutoconnectData {
                    enabled,
                    group_id,
                    profile_id,
                    mode: mode.to_string(),
                },
            )
            .await
    }

    pub async fn import_happ_routing(&self, group_id: i32, link: &str) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send(
                "import-happ-routing",
                &ImportHappRoutingData {
                    group_id,
                    link: link.to_string(),
                },
            )
            .await
    }

    pub async fn set_group_routing_mode(&self, group_id: i32, mode: &str) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send(
                "set-group-routing-mode",
                &SetGroupRoutingModeData {
                    group_id,
                    mode: mode.to_string(),
                },
            )
            .await
    }

    pub async fn set_active_routing_profile(
        &self,
        group_id: i32,
        profile_id: &str,
    ) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send(
                "set-active-routing-profile",
                &SetActiveRoutingProfileData {
                    group_id,
                    profile_id: profile_id.to_string(),
                },
            )
            .await
    }

    pub async fn delete_routing_profile(
        &self,
        group_id: i32,
        profile_id: &str,
    ) -> std::io::Result<()> {
        self.writer
            .lock()
            .await
            .send(
                "delete-routing-profile",
                &DeleteRoutingProfileData {
                    group_id,
                    profile_id: profile_id.to_string(),
                },
            )
            .await
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::core_client::connection::CoreConnection;
    use tokio::net::UnixStream;

    #[tokio::test]
    async fn set_log_level_sends_a_fire_and_forget_frame() {
        let (client_stream, server_stream) = UnixStream::pair().unwrap();
        let (_, write) = CoreConnection::from_unix(client_stream).into_split();
        let client = CoreClient::new(write);
        let (mut peer_read, _) = CoreConnection::from_unix(server_stream).into_split();

        client.set_log_level("debug").await.unwrap();
        let msg = peer_read.recv().await.unwrap();

        assert_eq!(msg.msg, "set-log-level");
        assert_eq!(msg.data["level"], "debug");
        assert!(msg.id.is_none(), "must not await a reply");
    }

    #[tokio::test]
    async fn repair_config_sends_an_id_with_the_request() {
        let (client_stream, server_stream) = UnixStream::pair().unwrap();
        let (_, write) = CoreConnection::from_unix(client_stream).into_split();
        let client = CoreClient::new(write);
        let (mut peer_read, _) = CoreConnection::from_unix(server_stream).into_split();

        client.repair_config().await.unwrap();
        let msg = peer_read.recv().await.unwrap();

        assert_eq!(msg.msg, "repair-config");
        assert_eq!(msg.data, serde_json::json!({}));
        assert!(
            msg.id
                .as_deref()
                .is_some_and(|id| id.starts_with("repair-config-")),
            "repair-config must carry a correlation id"
        );
    }
}
