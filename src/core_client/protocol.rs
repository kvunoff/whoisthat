use serde::{Deserialize, Serialize};

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct TcpMessage {
    pub msg: String,
    pub data: serde_json::Value,
    /// Optional request-correlation id (forward-compatible; the current TUI
    /// does not require it).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub id: Option<String>,
}

#[derive(Debug, Clone, Serialize, Deserialize, Default)]
pub struct Profile {
    pub id: i32,
    pub group_id: i32,
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub protocol: String,
    #[serde(default)]
    pub uri: String,
    #[serde(default)]
    pub address: String,
    #[serde(default)]
    pub host: String,
    #[serde(rename = "test-result", default)]
    pub test_result: i32,
    #[serde(rename = "tested_at", default)]
    pub tested_at: i64,
    #[serde(rename = "loss-pct", default)]
    pub loss_pct: i32,
    #[serde(rename = "jitter-ms", default)]
    pub jitter_ms: i32,
    #[serde(default)]
    pub port: i32,
    /// True for profiles from a JSON subscription: the provider Xray config is
    /// stored separately and its routing is read-only.
    #[serde(default)]
    pub managed: bool,
    #[serde(default)]
    pub provider_key: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct ProfileID {
    pub id: i32,
    pub group_id: i32,
}

/// Sanitized stream metadata for a managed JSON profile. The core never sends
/// credentials here, only display fields.
#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct ProfileDetails {
    pub group_id: i32,
    pub id: i32,
    #[serde(default)]
    pub transport: String,
    #[serde(default)]
    pub security: String,
    #[serde(default)]
    pub sni: String,
    #[serde(default)]
    pub flow: String,
    #[serde(default)]
    pub alpn: String,
    #[serde(default)]
    pub path: String,
    #[serde(default)]
    pub host: String,
    #[serde(rename = "service_name", default)]
    pub service_name: String,
    #[serde(default)]
    pub mode: String,
    #[serde(default)]
    pub fingerprint: String,
    #[serde(rename = "public_key", default)]
    pub public_key: String,
    #[serde(rename = "short_id", default)]
    pub short_id: String,
    #[serde(rename = "spider_x", default)]
    pub spider_x: String,
    #[serde(default)]
    pub obfs: String,
    #[serde(default)]
    pub cipher: String,
    #[serde(rename = "allow_insecure", default)]
    pub allow_insecure: bool,
}

#[derive(Debug, Clone, Serialize, Deserialize, Default, PartialEq)]
pub struct RoutingProfileInfo {
    #[serde(default)]
    pub id: String,
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub state: String,
    #[serde(default)]
    pub last_error: String,
    #[serde(default)]
    pub active: bool,
    #[serde(default)]
    pub rules_count: usize,
    #[serde(default)]
    pub global_proxy: bool,
    #[serde(default)]
    pub domain_strategy: String,
    #[serde(default)]
    pub fake_dns_enabled: bool,
    #[serde(default)]
    pub remote_dns: String,
    #[serde(default)]
    pub domestic_dns: String,
    #[serde(default)]
    pub last_updated: i64,
    #[serde(default)]
    pub geo_updated_at: i64,
}

#[derive(Debug, Clone, Serialize, Deserialize, Default)]
pub struct Group {
    pub id: i32,
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub subscription_url: String,
    #[serde(default)]
    pub last_id: i32,
    #[serde(default)]
    pub sub_last_updated: i64,
    /// Last successful HTTP check (200 or 304); scheduling uses the newer of
    /// this and `sub_last_updated`.
    #[serde(default)]
    pub sub_last_checked: i64,
    #[serde(default)]
    pub sub_expires: i64,
    #[serde(default)]
    pub sub_upload: i64,
    #[serde(default)]
    pub sub_download: i64,
    #[serde(default)]
    pub sub_total: i64,
    /// Provider-advertised refresh interval in seconds (0 = unknown/silent).
    #[serde(default)]
    pub sub_update_interval: i64,
    /// User override in seconds (0 = use the provider value).
    #[serde(default)]
    pub sub_update_interval_override: i64,
    /// Inverted so old groups (missing field) default to auto-update enabled.
    #[serde(default)]
    pub sub_auto_update_disabled: bool,
    #[serde(default)]
    pub profile_order: Vec<i32>,
    /// Explicit user reorder: subscription refreshes keep the user's relative
    /// order instead of adopting provider order.
    #[serde(default, skip_serializing_if = "is_false")]
    pub profile_order_custom: bool,
    #[serde(default)]
    pub routing_mode: String,
    /// "inherit" (default, use the global manual rules) or "custom".
    #[serde(default)]
    pub manual_routing_mode: String,
    #[serde(default)]
    pub active_routing_profile_id: String,
    #[serde(default)]
    pub pending_active_routing_profile_id: String,
    /// "json" for per-server Xray-config subscriptions, "uri" for share links.
    #[serde(default)]
    pub subscription_format: String,
    /// Conditional-GET state, stored with the URL that produced it.
    #[serde(default)]
    pub sub_etag: String,
    #[serde(default)]
    pub sub_last_modified: String,
    #[serde(default)]
    pub sub_validator_url: String,
}

#[derive(Debug, Clone, Serialize, Deserialize, Default)]
pub struct GroupWithProfiles {
    pub group: Group,
    pub profiles: Vec<Profile>,
    #[serde(default, skip_serializing_if = "is_zero_usize")]
    pub profile_count: usize,
    #[serde(default)]
    pub routing_profiles: Vec<RoutingProfileInfo>,
}

impl GroupWithProfiles {
    /// Full snapshots and new summary snapshots both expose an exact count.
    /// An older core only sends the profile array.
    pub fn profile_count(&self) -> usize {
        if self.profile_count > 0 {
            self.profile_count
        } else {
            self.profiles.len()
        }
    }
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct ProxyStatus {
    #[serde(default)]
    pub connection: String,
    #[serde(default)]
    pub profile: Option<Profile>,
    #[serde(default)]
    pub connected_at: i64,
    /// Set when the connection dropped without an explicit disconnect.
    #[serde(default)]
    pub reason: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct ProxyPorts {
    pub socks_port: i32,
    pub http_port: i32,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct OperationResult {
    pub operation: String,
    pub ok: bool,
    pub connection_status: ProxyStatus,
    pub tun_enabled: bool,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub error: Option<Warning>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct ApplicationState {
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub ipc_features: Vec<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub proxy_ports: Option<ProxyPorts>,
    pub groups: Vec<GroupWithProfiles>,
    #[serde(rename = "profiles_omitted", default, skip_serializing_if = "is_false")]
    pub profiles_omitted: bool,
    #[serde(rename = "connection-status")]
    pub connection_status: ProxyStatus,
    #[serde(rename = "tun-status", default)]
    pub tun_status: bool,
    #[serde(rename = "hwid_info", default)]
    pub hwid_info: Option<HwidData>,
    #[serde(rename = "kill_switch", default)]
    pub kill_switch: bool,
    #[serde(
        rename = "kill_switch_armed",
        default,
        skip_serializing_if = "is_false"
    )]
    pub kill_switch_armed: bool,
    #[serde(rename = "split_tunnel", default)]
    pub split_tunnel: String,
    #[serde(default)]
    pub autoconnect: AutoconnectInfo,
    #[serde(rename = "xray_status", default)]
    pub xray_status: Option<XrayStatusInfo>,
    #[serde(rename = "core_version", default)]
    pub core_version: String,
    #[serde(rename = "protocol_version", default)]
    pub protocol_version: u32,
    /// Daemon-authoritative TUN name. Mirrored into config.toml for offline
    /// startup, but the value from this message always wins.
    #[serde(rename = "tun_name", default)]
    pub tun_name: String,
    /// Daemon-authoritative latency-test settings.
    #[serde(rename = "test_config", default)]
    pub test_config: TestConfig,
    /// Global anti-DPI settings. `None` means the running core is older and
    /// does not support `set-anti-dpi`; do not substitute defaults.
    #[serde(rename = "anti_dpi", default, skip_serializing_if = "Option::is_none")]
    pub anti_dpi: Option<AntiDPIConfig>,
    /// TUN MTU and DNS servers. `None` means the running core is older and
    /// does not support `set-network-settings`; do not substitute defaults.
    #[serde(
        rename = "network_settings",
        default,
        skip_serializing_if = "Option::is_none"
    )]
    pub network_settings: Option<NetworkSettings>,
    /// Optional core memory block; absent on older cores without
    /// `set-memory-settings`.
    #[serde(
        rename = "memory_settings",
        default,
        skip_serializing_if = "Option::is_none"
    )]
    pub memory_settings: Option<MemorySettings>,
    /// WARP overlay state. `None` means the running core predates `set-warp`.
    #[serde(rename = "warp", default, skip_serializing_if = "Option::is_none")]
    pub warp: Option<WarpState>,
    /// How config.json was read; drives the one-click settings restore.
    #[serde(rename = "config_status", default)]
    pub config_status: ConfigStatus,
    /// Encrypted database state; drives the one-click profiles restore.
    #[serde(rename = "db_status", default)]
    pub db_status: DbStatus,
    /// Core-authoritative traffic snapshot, so a freshly attached client can
    /// render current rates without waiting for the next broadcast.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub traffic: Option<TrafficSample>,
}

#[derive(Debug, Clone, Serialize, Deserialize, Default, PartialEq)]
pub struct ConfigStatus {
    /// "ok" | "missing" | "corrupt" | "repaired" | "orphaned"
    #[serde(default)]
    pub state: String,
    #[serde(default)]
    pub error: String,
}

#[derive(Debug, Clone, Serialize, Deserialize, Default, PartialEq)]
pub struct DbStatus {
    /// "ok" | "read-only"
    #[serde(default)]
    pub state: String,
    #[serde(default)]
    pub error: String,
    #[serde(rename = "snapshot_at", default)]
    pub snapshot_at: String,
}

#[derive(Debug, Clone, Serialize, Deserialize, Default, PartialEq)]
pub struct DbBackup {
    pub day: String,
    #[serde(default)]
    pub size_bytes: i64,
    #[serde(rename = "modified_at", default, skip_serializing_if = "is_zero_i64")]
    pub modified_at: i64,
}

#[derive(Debug, Clone, Serialize, Deserialize, Default, PartialEq)]
pub struct DbBackups {
    #[serde(default)]
    pub backups: Vec<DbBackup>,
}

#[derive(Debug, Clone, Serialize, Deserialize, Default, PartialEq)]
pub struct ListDbBackupsData {}

#[derive(Debug, Clone, Serialize, Deserialize, Default, PartialEq)]
pub struct RestoreDbData {
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub day: String,
}

/// IPC contract version expected by this TUI. The value is mirrored in
/// `core/core/lib/version/protocol.txt` (embedded by both sides); the test
/// below fails if they drift.
/// A running core is reused while versions match; on mismatch it is restarted.
pub const EXPECTED_CORE_PROTOCOL_VERSION: u32 = 6;

#[derive(Debug, Clone, Serialize, Deserialize, Default, PartialEq)]
pub struct XrayStatusInfo {
    #[serde(default)]
    pub version: String,
    #[serde(default)]
    pub target_version: String,
    #[serde(default)]
    pub status: String,
    #[serde(default)]
    pub progress: i32,
    #[serde(default)]
    pub bytes_downloaded: i64,
    #[serde(default)]
    pub total_bytes: i64,
    #[serde(default)]
    pub error: String,
}

#[derive(Debug, Clone, Serialize, Deserialize, Default, PartialEq)]
pub struct XrayProgressNotification {
    #[serde(default)]
    pub status: String,
    #[serde(default)]
    pub version: String,
    #[serde(default)]
    pub progress: i32,
    #[serde(default)]
    pub bytes_downloaded: i64,
    #[serde(default)]
    pub total_bytes: i64,
    #[serde(default)]
    pub error: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct Warning {
    #[serde(default)]
    pub key: String,
    #[serde(default)]
    pub content: String,
}

// --- Request types ---

#[derive(Debug, Clone, Serialize, Deserialize, Default)]
pub struct GetApplicationStateData {
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub profile_mode: String,
}

#[derive(Debug, Clone, Serialize, Deserialize, Default, PartialEq)]
pub struct GetGroupProfilesData {
    pub group_id: i32,
    #[serde(default, skip_serializing_if = "is_zero_usize")]
    pub offset: usize,
    #[serde(default, skip_serializing_if = "is_zero_usize")]
    pub limit: usize,
}

#[derive(Debug, Clone, Serialize, Deserialize, Default)]
pub struct GroupProfiles {
    pub group_id: i32,
    pub offset: usize,
    pub limit: usize,
    pub total: usize,
    #[serde(default)]
    pub profiles: Vec<Profile>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct ConnectData {
    pub profile: ProfileID,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct DisconnectData {}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct SetLogLevelData {
    pub level: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct AddProfilesData {
    pub uris: String,
    pub group_id: i32,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct DeleteProfilesData {
    pub profiles: Vec<ProfileID>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct AddGroupData {
    pub name: String,
    pub subscription_url: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct DeleteGroupData {
    pub id: i32,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct UpdateSubscriptionData {
    pub group_id: i32,
    /// Opt in to subscription-progress frames; old clients leave it false.
    #[serde(default)]
    pub progress: bool,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct CancelSubscriptionData {
    pub group_id: i32,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct SubscriptionProgress {
    pub group_id: i32,
    #[serde(default)]
    pub bytes_read: i64,
    #[serde(default)]
    pub total_bytes: i64,
    #[serde(default)]
    pub profiles: i32,
    #[serde(default)]
    pub skipped: i32,
    #[serde(default)]
    pub phase: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct MoveProfileData {
    pub profile_id: i32,
    pub from_group_id: i32,
    pub to_group_id: i32,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct TestProfileData {
    pub profile: ProfileID,
    pub method: String,
    #[serde(default)]
    pub sample_count: i32,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct TestGroupData {
    pub group_id: i32,
    pub method: String,
    #[serde(default)]
    pub sample_count: i32,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct CancelTestsData {}

#[derive(Debug, Clone, Serialize, Deserialize, Default)]
pub struct TestConfig {
    pub concurrency: i32,
    pub timeout_seconds: i32,
    pub samples_per_test: i32,
    pub test_endpoint: String,
    pub auto_test_on_subscribe: bool,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct SetTestConfigData {
    pub config: TestConfig,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct TestConfigUpdated {
    pub config: TestConfig,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct AntiDPIFragment {
    pub enabled: bool,
    pub packets: String,
    pub length: String,
    pub interval: String,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct AntiDPINoise {
    pub enabled: bool,
    #[serde(rename = "type")]
    pub noise_type: String,
    pub packet: String,
    pub delay: String,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq, Default)]
pub struct AntiDPIConfig {
    pub fragment: AntiDPIFragment,
    pub noise: AntiDPINoise,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct SetAntiDPIData {
    pub config: AntiDPIConfig,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct AntiDPIUpdated {
    pub config: AntiDPIConfig,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq, Default)]
pub struct NetworkSettings {
    pub tun_mtu: i32,
    #[serde(default)]
    pub dns_servers: Vec<String>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct SetNetworkSettingsData {
    pub config: NetworkSettings,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct NetworkSettingsUpdated {
    pub config: NetworkSettings,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct SetProxyPortsData {
    pub socks_port: i32,
    pub http_port: i32,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct ProxyPortsUpdated {
    pub socks_port: i32,
    pub http_port: i32,
}

#[derive(Debug, Clone, Serialize, Deserialize, Default, PartialEq, Eq)]
pub struct MemorySettings {
    #[serde(default)]
    pub disable_transparent_huge_pages: bool,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct SetMemorySettingsData {
    pub config: MemorySettings,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct MemorySettingsUpdated {
    pub config: MemorySettings,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct WarpState {
    pub enabled: bool,
    #[serde(default, skip_serializing_if = "is_false")]
    pub active: bool,
    #[serde(default, skip_serializing_if = "is_false")]
    pub pending: bool,
    pub configured: bool,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub endpoint: String,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub addresses: Vec<String>,
    #[serde(default, skip_serializing_if = "is_zero_i32")]
    pub mtu: i32,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub error: String,
}

#[derive(Debug, Clone, Serialize, Deserialize, Default, PartialEq, Eq)]
pub struct SetWarpData {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub enabled: Option<bool>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub wireguard_config: String,
    #[serde(default, skip_serializing_if = "is_false")]
    pub clear: bool,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct WarpUpdated {
    pub state: WarpState,
}

#[derive(Debug, Clone, Serialize, Deserialize, Default)]
pub struct TestProgress {
    #[serde(default)]
    pub group_id: i32,
    pub tested: i32,
    pub total: i32,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct EnableTunData {}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct DisableTunData {}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct SetTunNameData {
    pub tun_name: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct IsRootData {}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct UpdateProfileData {
    #[serde(rename = "Profile")]
    pub profile: ProfileID,
    #[serde(rename = "Name")]
    pub name: String,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct UpdateGroupData {
    pub id: i32,
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub subscription_url: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub auto_update: Option<bool>,
    /// Manual update interval in seconds; `Some(0)` clears the override.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub update_interval: Option<i64>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct ReorderProfilesData {
    pub group_id: i32,
    pub profile_ids: Vec<i32>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct ReorderGroupsData {
    pub group_ids: Vec<i32>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct DieData {}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct HwidData {
    #[serde(default)]
    pub enabled: bool,
    #[serde(default)]
    pub hwid: String,
    #[serde(default)]
    pub user_agent: String,
    #[serde(default)]
    pub platform: String,
    #[serde(default)]
    pub kernel: String,
    #[serde(default)]
    pub model: String,
}

#[derive(Debug, Clone, Serialize, Deserialize, Default)]
pub struct SetHwidData {
    #[serde(default)]
    pub enabled: Option<bool>,
    #[serde(default)]
    pub user_agent: Option<String>,
    #[serde(default)]
    pub reset: bool,
}

// --- Notification/response types ---

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct ProfilesAdded {
    pub profiles: Vec<Profile>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct ProfilesDeleted {
    #[serde(rename = "deleted-profiles")]
    pub deleted_profiles: Vec<ProfileID>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct ProfileUpdated {
    pub profile: Profile,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct GroupAdded {
    pub id: i32,
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub subscription_url: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct GroupDeleted {
    pub id: i32,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct SubscriptionUpdated {
    pub group_id: i32,
    pub group: Group,
    pub profiles: Vec<Profile>,
    #[serde(default)]
    pub routing_profiles: Vec<RoutingProfileInfo>,
    /// True for background auto-refreshes: apply data, but do not toast.
    #[serde(default)]
    pub auto: bool,
    /// True for a 304: metadata may have changed, profiles did not.
    #[serde(default)]
    pub unchanged: bool,
    /// True for a user cancellation: profiles are the previous list.
    #[serde(default)]
    pub cancelled: bool,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct ProfilesReordered {
    pub group_id: i32,
    pub profile_ids: Vec<i32>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct GroupsReordered {
    pub group_ids: Vec<i32>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct ProfileMoved {
    pub old_profile: ProfileID,
    pub new_profile: Profile,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct TunStatus {
    pub is_enabled: bool,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct IsRootAnswer {
    #[serde(rename = "IsRoot")]
    pub is_root: bool,
}

/// Cumulative snapshot of the current connection session. Up/Down are
/// cumulative wire bytes; the rate fields are bytes per second over
/// `interval_ms`. The core owns both; clients only render them.
#[derive(Debug, Clone, Serialize, Deserialize, Default, PartialEq)]
pub struct TrafficSample {
    #[serde(default)]
    pub session_id: String,
    #[serde(default)]
    pub timestamp_ms: i64,
    #[serde(default)]
    pub interval_ms: i64,
    #[serde(default)]
    pub connected: bool,
    #[serde(default)]
    pub source: String,
    #[serde(default)]
    pub proxy_up: i64,
    #[serde(default)]
    pub proxy_down: i64,
    #[serde(default)]
    pub direct_up: i64,
    #[serde(default)]
    pub direct_down: i64,
    #[serde(default)]
    pub bypass_up: i64,
    #[serde(default)]
    pub bypass_down: i64,
    #[serde(default)]
    pub proxy_rate_up: i64,
    #[serde(default)]
    pub proxy_rate_down: i64,
    #[serde(default)]
    pub direct_rate_up: i64,
    #[serde(default)]
    pub direct_rate_down: i64,
    #[serde(default)]
    pub bypass_rate_up: i64,
    #[serde(default)]
    pub bypass_rate_down: i64,
}

// routing types
#[derive(Debug, Clone, Serialize, Deserialize, Default)]
pub struct RoutingRule {
    #[serde(default)]
    pub r#type: String,
    #[serde(default)]
    pub domain: String,
    #[serde(default)]
    pub ip: String,
    #[serde(default)]
    pub protocol: String,
    #[serde(default)]
    pub port: String,
    #[serde(default)]
    pub network: String,
    #[serde(default)]
    pub outbound_tag: String,
    #[serde(default = "default_true")]
    pub enabled: bool,
}

#[derive(Debug, Clone, Serialize, Deserialize, Default)]
pub struct RoutingConfig {
    #[serde(default = "default_ipifnonmatch")]
    pub domain_strategy: String,
    #[serde(default)]
    pub rules: Vec<RoutingRule>,
    /// Happ DNS section, kept opaque so CLI read-modify-write does not drop it.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub dns: Option<serde_json::Value>,
}

fn default_ipifnonmatch() -> String {
    "IPIfNonMatch".into()
}

fn default_true() -> bool {
    true
}

#[derive(Debug, Clone, Serialize, Deserialize, Default)]
pub struct GetRoutingData {
    #[serde(default)]
    pub group_id: i32,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct UpdateRoutingData {
    #[serde(default)]
    pub group_id: i32,
    pub config: RoutingConfig,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct RoutingUpdated {
    #[serde(default)]
    pub group_id: i32,
    pub config: RoutingConfig,
    #[serde(default)]
    pub source: String,
    #[serde(default)]
    pub custom: Option<RoutingConfig>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct SetManualRoutingSourceData {
    pub group_id: i32,
    pub source: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct SetKillSwitchData {
    pub enabled: bool,
    /// Only meaningful when disabling: skip verification and remove best-effort.
    #[serde(default, skip_serializing_if = "is_false")]
    pub force: bool,
    /// Actual kernel state in replies; requests leave it false.
    #[serde(default, skip_serializing_if = "is_false")]
    pub armed: bool,
}

fn is_false(value: &bool) -> bool {
    !*value
}

fn is_zero_i32(value: &i32) -> bool {
    *value == 0
}

fn is_zero_i64(value: &i64) -> bool {
    *value == 0
}

fn is_zero_usize(value: &usize) -> bool {
    *value == 0
}

/// Split-tunnel mode: "off", "exclude" (split apps bypass tunnel), or
/// "include" (only split apps use the tunnel).
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct SetSplitTunnelData {
    pub mode: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct SetAutoconnectData {
    pub enabled: bool,
    pub group_id: i32,
    pub profile_id: i32,
    pub mode: String,
}

#[derive(Debug, Clone, Serialize, Deserialize, Default)]
pub struct AutoconnectInfo {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub target: Option<ProfileID>,
    #[serde(default)]
    pub enabled: bool,
    #[serde(default = "default_autoconnect_mode")]
    pub mode: String,
}

fn default_autoconnect_mode() -> String {
    "proxy".into()
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct ImportHappRoutingData {
    pub group_id: i32,
    pub link: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct SetGroupRoutingModeData {
    pub group_id: i32,
    pub mode: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct SetActiveRoutingProfileData {
    pub group_id: i32,
    pub profile_id: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct DeleteRoutingProfileData {
    pub group_id: i32,
    pub profile_id: String,
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn routing_profile_info_decodes_dns_fields() {
        let json = r#"{
            "id": "p1",
            "name": "DNS Profile",
            "state": "ready",
            "active": true,
            "rules_count": 3,
            "global_proxy": true,
            "domain_strategy": "AsIs",
            "fake_dns_enabled": true,
            "remote_dns": "DoH cloudflare-dns.com",
            "domestic_dns": "DoU 8.8.8.8"
        }"#;

        let info: RoutingProfileInfo =
            serde_json::from_str(json).expect("decode routing profile info");
        assert!(info.fake_dns_enabled);
        assert_eq!(info.remote_dns, "DoH cloudflare-dns.com");
        assert_eq!(info.domestic_dns, "DoU 8.8.8.8");
    }

    #[test]
    fn routing_profile_info_decodes_old_payload_without_dns_fields() {
        let json = r#"{"id":"p2","name":"Old","state":"ready","active":false,"rules_count":1}"#;

        let info: RoutingProfileInfo =
            serde_json::from_str(json).expect("decode old routing profile info");
        assert!(!info.fake_dns_enabled);
        assert!(info.remote_dns.is_empty());
        assert!(info.domestic_dns.is_empty());
    }

    #[test]
    fn warp_state_decodes_minimal_and_omits_zero_fields() {
        let state: WarpState = serde_json::from_str(r#"{"enabled":false,"configured":false}"#)
            .expect("decode minimal WarpState");
        assert!(!state.enabled && !state.active && !state.pending && !state.configured);
        let encoded = serde_json::to_value(&state).unwrap();
        assert_eq!(
            encoded,
            serde_json::json!({"enabled": false, "configured": false})
        );
        assert!(is_zero_i32(&0));
        assert!(!is_zero_i32(&1280));
    }

    #[test]
    fn set_warp_data_serializes_some_false_and_skips_absent() {
        let off = SetWarpData {
            enabled: Some(false),
            ..Default::default()
        };
        assert_eq!(
            serde_json::to_value(&off).unwrap(),
            serde_json::json!({"enabled": false})
        );
        let absent: SetWarpData = serde_json::from_str("{}").unwrap();
        assert_eq!(
            serde_json::to_value(&absent).unwrap(),
            serde_json::json!({})
        );
    }

    #[test]
    fn application_state_without_warp_still_decodes() {
        let fixtures: serde_json::Value =
            serde_json::from_str(include_str!("../../core/core/testdata/ipc-contract.json"))
                .unwrap();
        let mut state = fixtures["application_state"].clone();
        state.as_object_mut().unwrap().remove("warp");
        let decoded: ApplicationState = serde_json::from_value(state).unwrap();
        assert!(decoded.warp.is_none());
    }

    #[test]
    fn group_defaults_keep_auto_update_enabled() {
        let group: Group = serde_json::from_str(r#"{"id":1,"name":"Old"}"#).expect("decode group");
        assert!(!group.sub_auto_update_disabled);
        assert!(!group.profile_order_custom);
        assert_eq!(group.sub_update_interval, 0);
        assert_eq!(group.sub_update_interval_override, 0);
        assert!(
            !serde_json::to_string(&group)
                .unwrap()
                .contains("profile_order_custom")
        );
    }

    #[test]
    fn update_group_data_omits_absent_options() {
        let data = UpdateGroupData {
            id: 1,
            name: "Name".into(),
            subscription_url: "https://example.test/sub".into(),
            ..Default::default()
        };
        let json = serde_json::to_string(&data).expect("encode update group");
        assert!(!json.contains("auto_update"));
        assert!(!json.contains("update_interval"));
    }

    #[test]
    fn protocol_version_matches_shared_file() {
        let shared: u32 = include_str!("../../core/core/lib/version/protocol.txt")
            .trim()
            .parse()
            .expect("protocol.txt must contain a single integer");
        assert_eq!(
            super::EXPECTED_CORE_PROTOCOL_VERSION,
            shared,
            "Rust and Go protocol versions drifted; update core/core/lib/version/protocol.txt"
        );
    }

    fn assert_ipc_roundtrip<T>(fixtures: &serde_json::Value, name: &str)
    where
        T: serde::de::DeserializeOwned + serde::Serialize,
    {
        let expected = fixtures
            .get(name)
            .unwrap_or_else(|| panic!("missing IPC fixture {name}"))
            .clone();
        let typed: T = serde_json::from_value(expected.clone())
            .unwrap_or_else(|e| panic!("decode {name}: {e}"));
        let actual = serde_json::to_value(&typed).expect("encode IPC fixture");
        assert_eq!(actual, expected, "IPC contract drift for {name}");
    }

    #[test]
    fn ipc_contract_matches_go_snapshots() {
        let fixtures: serde_json::Value =
            serde_json::from_str(include_str!("../../core/core/testdata/ipc-contract.json"))
                .expect("parse testdata/ipc-contract.json");

        assert_ipc_roundtrip::<ApplicationState>(&fixtures, "application_state");
        assert_ipc_roundtrip::<ApplicationState>(&fixtures, "application_state_summary");
        assert_ipc_roundtrip::<GetGroupProfilesData>(&fixtures, "get_group_profiles_request");
        assert_ipc_roundtrip::<GroupProfiles>(&fixtures, "group_profiles");
        assert_ipc_roundtrip::<OperationResult>(&fixtures, "operation_result");
        assert_ipc_roundtrip::<ProfileUpdated>(&fixtures, "profile_updated");
        assert_ipc_roundtrip::<SubscriptionUpdated>(&fixtures, "subscription_updated");
        assert_ipc_roundtrip::<RoutingUpdated>(&fixtures, "routing_updated");
        assert_ipc_roundtrip::<ProxyStatus>(&fixtures, "status_changed");
        assert_ipc_roundtrip::<ConnectData>(&fixtures, "connect_request");
        assert_ipc_roundtrip::<UpdateGroupData>(&fixtures, "update_group_request");
        assert_ipc_roundtrip::<SetTestConfigData>(&fixtures, "set_test_config_request");
        assert_ipc_roundtrip::<SetAntiDPIData>(&fixtures, "set_anti_dpi_request");
        assert_ipc_roundtrip::<AntiDPIUpdated>(&fixtures, "anti_dpi_updated");
        assert_ipc_roundtrip::<SetNetworkSettingsData>(&fixtures, "set_network_settings_request");
        assert_ipc_roundtrip::<NetworkSettingsUpdated>(&fixtures, "network_settings_updated");
        assert_ipc_roundtrip::<SetProxyPortsData>(&fixtures, "set_proxy_ports_request");
        assert_ipc_roundtrip::<ProxyPortsUpdated>(&fixtures, "proxy_ports_updated");
        assert_ipc_roundtrip::<SetMemorySettingsData>(&fixtures, "set_memory_settings_request");
        assert_ipc_roundtrip::<MemorySettingsUpdated>(&fixtures, "memory_settings_updated");
        assert_ipc_roundtrip::<WarpState>(&fixtures, "warp_state");
        assert_ipc_roundtrip::<SetWarpData>(&fixtures, "set_warp_request");
        assert_ipc_roundtrip::<SetWarpData>(&fixtures, "set_warp_import_request");
        assert_ipc_roundtrip::<WarpUpdated>(&fixtures, "warp_updated");
        assert_ipc_roundtrip::<SetAutoconnectData>(&fixtures, "set_autoconnect_request");
        assert_ipc_roundtrip::<TestConfigUpdated>(&fixtures, "test_config_updated");
        assert_ipc_roundtrip::<TrafficSample>(&fixtures, "traffic_sample");
        assert_ipc_roundtrip::<DbBackups>(&fixtures, "db_backups");
        assert_ipc_roundtrip::<ListDbBackupsData>(&fixtures, "list_db_backups_request");
        assert_ipc_roundtrip::<RestoreDbData>(&fixtures, "restore_db_request");
        assert_ipc_roundtrip::<RestoreDbData>(&fixtures, "restore_db_request_newest");
        assert_ipc_roundtrip::<UpdateSubscriptionData>(&fixtures, "update_subscription_request");
        assert_ipc_roundtrip::<CancelSubscriptionData>(&fixtures, "cancel_subscription_request");
        assert_ipc_roundtrip::<SubscriptionProgress>(&fixtures, "subscription_progress");
    }
}
