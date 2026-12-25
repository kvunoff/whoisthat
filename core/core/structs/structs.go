package structs

import "encoding/json"

// database types
type DBAddProfileData struct {
	Uri      string `json:"uri"`
	GroupId  int    `json:"group_id"`
	Name     string `json:"name"`
	Protocol string `json:"protocol"`
	Address  string `json:"address,omitzero"`
	Host     string `json:"host,omitzero"`
	Port     int    `json:"port,omitzero"`
	NanoID   string `json:"nano-id,omitzero"`

	// Managed profiles come from a JSON subscription and carry their own full
	// Xray configuration. ProviderKey is the stable identity used to preserve
	// profile ids across subscription refreshes.
	Config      json.RawMessage `json:"config,omitzero"`
	ProviderKey string          `json:"provider_key,omitzero"`
	Managed     bool            `json:"managed,omitzero"`
}

// commands and responses
type DeleteProfilesData struct {
	Profiles []ProfileID `json:"profiles"`
}

type ProfilesDeleted struct {
	DeletedProfiles []ProfileID `json:"deleted-profiles"`
}

type AddProfilesData struct {
	Uris    string `json:"uris"`
	GroupId int    `json:"group_id"`
}

type ProfilesAdded struct {
	Profiles []Profile `json:"profiles"`
}

type AddGroupData struct {
	Name            string `json:"name"`
	SubscriptionUrl string `json:"subscription_url"`
}

type GroupAdded struct {
	Id              int    `json:"id"`
	SubscriptionUrl string `json:"subscription_url"`
	Name            string `json:"name"`
}

type DeleteGroupData struct {
	Id int `json:"id"`
}

type GroupDeleted struct {
	Id int `json:"id"`
}

type ConnectData struct {
	Profile ProfileID `json:"profile"`
}

type DisconnectData struct{}

type TestProfileData struct {
	Profile     ProfileID `json:"profile"`
	Method      string    `json:"method"`
	SampleCount int       `json:"sample_count,omitzero"`
}

type TestGroupData struct {
	GroupId     int    `json:"group_id"`
	Method      string `json:"method"`
	SampleCount int    `json:"sample_count,omitzero"`
}

type CancelTestsData struct{}

type TestConfig struct {
	Concurrency    int    `json:"concurrency"`
	TimeoutSeconds int    `json:"timeout_seconds"`
	SamplesPerTest int    `json:"samples_per_test"`
	TestEndpoint   string `json:"test_endpoint"`
	AutoTestOnSub  bool   `json:"auto_test_on_subscribe"`
}

type SetTestConfigData struct {
	Config TestConfig `json:"config"`
}

type TestConfigUpdated struct {
	Config TestConfig `json:"config"`
}

type TestProgress struct {
	GroupId int `json:"group_id,omitzero"`
	Tested  int `json:"tested"`
	Total   int `json:"total"`
}

type ProfileUpdated struct {
	Profile Profile `json:"profile"`
}

type GetApplicationStateData struct {
	// ProfileMode is empty/"full" for the complete state, or "summary" to
	// omit profiles and send the reply only to the requesting connection.
	ProfileMode string `json:"profile_mode,omitempty"`
}

type GetGroupProfilesData struct {
	GroupID int `json:"group_id"`
	Offset  int `json:"offset,omitempty"`
	Limit   int `json:"limit,omitempty"`
}

type GroupProfiles struct {
	GroupID  int       `json:"group_id"`
	Offset   int       `json:"offset"`
	Limit    int       `json:"limit"`
	Total    int       `json:"total"`
	Profiles []Profile `json:"profiles"`
}

type XrayStatusInfo struct {
	Version         string `json:"version"`
	TargetVersion   string `json:"target_version"`
	Status          string `json:"status"`   // "ready", "downloading", "missing", "error"
	Progress        int    `json:"progress"` // 0-100
	BytesDownloaded int64  `json:"bytes_downloaded,omitzero"`
	TotalBytes      int64  `json:"total_bytes,omitzero"`
	Error           string `json:"error,omitzero"`
}

type XrayProgressNotification struct {
	Status          string `json:"status"`
	Version         string `json:"version"`
	Progress        int    `json:"progress"`
	BytesDownloaded int64  `json:"bytes_downloaded,omitzero"`
	TotalBytes      int64  `json:"total_bytes,omitzero"`
	Error           string `json:"error,omitzero"`
}

type ApplicationState struct {
	IPCFeatures      []string            `json:"ipc_features,omitempty"`
	ProxyPorts       *ProxyPorts         `json:"proxy_ports,omitempty"`
	Groups           []GroupWithProfiles `json:"groups"`
	ProfilesOmitted  bool                `json:"profiles_omitted,omitzero"`
	ConnectionStatus ProxyStatus         `json:"connection-status"`
	TunStatus        bool                `json:"tun-status"`
	HwidInfo         HwidData            `json:"hwid_info"`
	KillSwitch       bool                `json:"kill_switch"`
	KillSwitchArmed  bool                `json:"kill_switch_armed,omitzero"`
	SplitTunnel      string              `json:"split_tunnel"`
	Autoconnect      AutoconnectInfo     `json:"autoconnect"`
	XrayStatus       XrayStatusInfo      `json:"xray_status"`
	CoreVersion      string              `json:"core_version,omitzero"`
	ProtocolVersion  int                 `json:"protocol_version,omitzero"`
	// TUNName and TestConfig are the daemon's authoritative values. The TUI
	// keeps the same fields in config.toml for offline startup, but overwrites
	// them from every application-state so the two cannot drift.
	TunName         string          `json:"tun_name,omitzero"`
	TestConfig      TestConfig      `json:"test_config,omitzero"`
	AntiDPI         AntiDPIConfig   `json:"anti_dpi"`
	NetworkSettings NetworkSettings `json:"network_settings,omitzero"`
	// MemorySettings is present on cores supporting set-memory-settings and
	// absent on older cores.
	MemorySettings *MemorySettings `json:"memory_settings,omitempty"`
	// Warp is present on cores supporting set-warp and absent on older cores.
	Warp *WarpState `json:"warp,omitempty"`
	// ConfigStatus and DBStatus drive the "restore settings" button: a corrupt
	// config or an unreadable database is reported here instead of failing
	// silently.
	ConfigStatus ConfigStatus `json:"config_status,omitzero"`
	DBStatus     DBStatus     `json:"db_status,omitzero"`
	// Traffic is the core's authoritative snapshot. A freshly attached client
	// renders current rates without waiting for the next broadcast.
	Traffic TrafficSample `json:"traffic,omitzero"`
}

type ConfigStatus struct {
	State string `json:"state"` // ok | missing | corrupt | repaired
	Error string `json:"error,omitempty"`
}

type DBStatus struct {
	State      string `json:"state"` // ok | read-only
	Error      string `json:"error,omitempty"`
	SnapshotAt string `json:"snapshot_at,omitempty"`
}

type DBBackup struct {
	Day        string `json:"day"` // YYYYMMDD
	SizeBytes  int64  `json:"size_bytes"`
	ModifiedAt int64  `json:"modified_at,omitzero"`
}

type DBBackups struct {
	Backups []DBBackup `json:"backups"` // newest first
}

type ListDBBackupsData struct{}

type RestoreDBData struct {
	Day string `json:"day,omitempty"` // empty restores the newest snapshot
}

type UpdateSubscriptionData struct {
	GroupId int `json:"group_id"`
	// Progress opts in to subscription-progress frames. Old clients never send
	// it, so they never see an unknown notification.
	Progress bool `json:"progress,omitzero"`
}

type CancelSubscriptionData struct {
	GroupId int `json:"group_id"`
}

type SubscriptionProgress struct {
	GroupId    int    `json:"group_id"`
	BytesRead  int64  `json:"bytes_read"`
	TotalBytes int64  `json:"total_bytes,omitzero"`
	Profiles   int    `json:"profiles"`
	Skipped    int    `json:"skipped,omitzero"`
	Phase      string `json:"phase"`
}

type SubscriptionUpdated struct {
	GroupId         int                  `json:"group_id"`
	Group           Group                `json:"group"`
	Profiles        []Profile            `json:"profiles"`
	RoutingProfiles []RoutingProfileInfo `json:"routing_profiles,omitzero"`
	// Auto marks a background refresh so the TUI can update data without
	// showing the same "Subscription updated" toast as a manual refresh.
	Auto bool `json:"auto,omitzero"`
	// Unchanged marks a 304 response: group metadata may have changed, but the
	// profile list is the previous one.
	Unchanged bool `json:"unchanged,omitzero"`
	// Cancelled marks a user cancellation; profiles are the previous list.
	Cancelled bool `json:"cancelled,omitzero"`
}

type Warning struct {
	Key     string `json:"key"`
	Content string `json:"content"`
}

type DieData struct{}

type IsRootData struct{}
type IsRootAnswer struct {
	IsRoot bool
}

type HwidData struct {
	Enabled   bool   `json:"enabled"`
	Hwid      string `json:"hwid"`
	UserAgent string `json:"user_agent"`
	Platform  string `json:"platform"`
	Kernel    string `json:"kernel"`
	Model     string `json:"model"`
}

type SetHwidData struct {
	Enabled   *bool   `json:"enabled,omitempty"`
	UserAgent *string `json:"user_agent,omitempty"`
	Reset     bool    `json:"reset"`
}

type SetTunNameData struct {
	TunName string `json:"tun_name"`
}

type UpdateProfileData struct {
	Profile ProfileID
	Name    string
}

type UpdateGroupData struct {
	Id              int    `json:"id"`
	Name            string `json:"name,omitzero"`
	SubscriptionUrl string `json:"subscription_url,omitzero"`
	AutoUpdate      *bool  `json:"auto_update,omitempty"`
	// UpdateInterval is the manual auto-update interval in seconds. A pointer
	// to 0 clears the override; nil leaves it unchanged.
	UpdateInterval *int64 `json:"update_interval,omitempty"`
}

type SetKillSwitchData struct {
	Enabled bool `json:"enabled"`
	// Force is only meaningful for disabling: skip verification and remove
	// best-effort when the firewall cannot be inspected.
	Force bool `json:"force,omitzero"`
	// Armed is the actual kernel state in replies; requests leave it false.
	Armed bool `json:"armed,omitzero"`
}

type SetSplitTunnelData struct {
	Mode string `json:"mode"`
}

type SetAutoconnectData struct {
	Enabled   bool   `json:"enabled"`
	GroupId   int    `json:"group_id"`
	ProfileId int    `json:"profile_id"`
	Mode      string `json:"mode"`
}

type ProxyPorts struct {
	SocksPort int `json:"socks_port"`
	HttpPort  int `json:"http_port"`
}

type AutoconnectInfo struct {
	Target  *ProfileID `json:"target,omitempty"`
	Enabled bool       `json:"enabled"`
	Mode    string     `json:"mode"`
}

type ReorderProfilesData struct {
	GroupId    int   `json:"group_id"`
	ProfileIds []int `json:"profile_ids"`
}

type ReorderGroupsData struct {
	GroupIds []int `json:"group_ids"`
}

type MoveProfileData struct {
	ProfileId   int `json:"profile_id"`
	FromGroupId int `json:"from_group_id"`
	ToGroupId   int `json:"to_group_id"`
}

type ProfilesReordered struct {
	GroupId    int   `json:"group_id"`
	ProfileIds []int `json:"profile_ids"`
}

type GroupsReordered struct {
	GroupIds []int `json:"group_ids"`
}

type ProfileMoved struct {
	OldProfile ProfileID `json:"old_profile"`
	NewProfile Profile   `json:"new_profile"`
}

// general types
type DBConfig struct {
	LastGroupId int   `json:"last_group_id"`
	GroupOrder  []int `json:"group_order,omitempty"`
}

type GroupWithProfiles struct {
	Group           Group                `json:"group"`
	Profiles        []Profile            `json:"profiles"`
	ProfileCount    int                  `json:"profile_count,omitzero"`
	RoutingProfiles []RoutingProfileInfo `json:"routing_profiles,omitzero"`
}

type Group struct {
	Id              int    `json:"id"`
	SubscriptionUrl string `json:"subscription_url"`
	Name            string `json:"name"`
	LastId          int    `json:"last_id"`
	SubLastUpdated  int64  `json:"sub_last_updated,omitzero"`
	SubLastChecked  int64  `json:"sub_last_checked,omitzero"`
	SubExpires      int64  `json:"sub_expires,omitzero"`
	SubUpload       int64  `json:"sub_upload,omitzero"`
	SubDownload     int64  `json:"sub_download,omitzero"`
	SubTotal        int64  `json:"sub_total,omitzero"`
	// SubUpdateInterval is the provider-advertised refresh interval in seconds
	// (0 when the provider is silent or has not been parsed yet).
	SubUpdateInterval int64 `json:"sub_update_interval,omitzero"`
	// SubUpdateIntervalOverride is a user-set interval in seconds that wins
	// over the provider value. 0 means "use the provider value".
	SubUpdateIntervalOverride int64 `json:"sub_update_interval_override,omitzero"`
	// SubAutoUpdateDisabled defaults to false, so groups created before this
	// field existed keep auto-update enabled without a migration.
	SubAutoUpdateDisabled bool  `json:"sub_auto_update_disabled,omitzero"`
	ProfileOrder          []int `json:"profile_order,omitempty"`
	// ProfileOrderCustom marks an explicit user reorder; subscription refreshes
	// then keep the user's relative order instead of adopting provider order.
	ProfileOrderCustom            bool   `json:"profile_order_custom,omitzero"`
	RoutingMode                   string `json:"routing_mode,omitzero"`
	ManualRoutingMode             string `json:"manual_routing_mode,omitzero"`
	ActiveRoutingProfileId        string `json:"active_routing_profile_id,omitzero"`
	PendingActiveRoutingProfileId string `json:"pending_active_routing_profile_id,omitzero"`
	// SubName is the provider-supplied name (profile-title header) or the URL
	// host. Name follows it while it still equals SubName; a manual rename
	// breaks that link so refreshes never overwrite the user's choice.
	SubName string `json:"sub_name,omitzero"`
	// SubscriptionFormat is "json" when the provider serves per-server Xray
	// configurations, "uri" for a normal share-link list.
	SubscriptionFormat string `json:"subscription_format,omitzero"`
	// Conditional GET state. ValidatorURL is the endpoint that produced the
	// validator, so /json and the main URL never share an ETag.
	SubETag         string `json:"sub_etag,omitzero"`
	SubLastModified string `json:"sub_last_modified,omitzero"`
	SubValidatorURL string `json:"sub_validator_url,omitzero"`
}

type Profile struct {
	Id         int    `json:"id"`
	GroupId    int    `json:"group_id"`
	NanoID     string `json:"nano-id,omitzero"`
	Name       string `json:"name"`
	Protocol   string `json:"protocol"`
	Uri        string `json:"uri"`
	Address    string `json:"address,omitzero"`
	Host       string `json:"host,omitzero"`
	TestResult int    `json:"test-result"`
	TestedAt   int64  `json:"tested_at,omitzero"`
	LossPct    int    `json:"loss-pct,omitzero"`
	JitterMs   int    `json:"jitter-ms,omitzero"`
	Port       int    `json:"port,omitzero"`
	// Managed marks a profile from a JSON subscription: its own Xray config is
	// stored separately and its routing is provider-owned (read-only).
	Managed     bool   `json:"managed,omitzero"`
	ProviderKey string `json:"provider_key,omitzero"`
}

type ProfileID struct {
	Id      int `json:"id"`
	GroupId int `json:"group_id"`
}

// ProfileDetails is the sanitized connection metadata for a managed JSON
// profile. It never contains UUIDs, passwords, auth tokens, or private keys.
type ProfileDetails struct {
	GroupId       int    `json:"group_id"`
	Id            int    `json:"id"`
	Transport     string `json:"transport,omitzero"`
	Security      string `json:"security,omitzero"`
	SNI           string `json:"sni,omitzero"`
	Flow          string `json:"flow,omitzero"`
	ALPN          string `json:"alpn,omitzero"`
	Path          string `json:"path,omitzero"`
	Host          string `json:"host,omitzero"`
	ServiceName   string `json:"service_name,omitzero"`
	Mode          string `json:"mode,omitzero"`
	Fingerprint   string `json:"fingerprint,omitzero"`
	PublicKey     string `json:"public_key,omitzero"`
	ShortId       string `json:"short_id,omitzero"`
	SpiderX       string `json:"spider_x,omitzero"`
	Obfs          string `json:"obfs,omitzero"`
	Cipher        string `json:"cipher,omitzero"`
	AllowInsecure bool   `json:"allow_insecure,omitzero"`
}

type OperationResult struct {
	Operation        string      `json:"operation"`
	OK               bool        `json:"ok"`
	ConnectionStatus ProxyStatus `json:"connection_status"`
	TunEnabled       bool        `json:"tun_enabled"`
	Error            *Warning    `json:"error,omitempty"`
}

type TCPMessage struct {
	WantResult bool            `json:"want_result,omitempty"`
	Msg        string          `json:"msg"`
	Data       json.RawMessage `json:"data"`
	// ID is an optional request correlation id echoed by the server. It is
	// currently additive and may be omitted by older clients.
	ID string `json:"id,omitempty"`
}

type HelloData struct {
	Token           string `json:"token"`
	ProtocolVersion int    `json:"protocol_version"`
}

type HelloResponse struct {
	ProtocolVersion int    `json:"protocol_version"`
	Error           string `json:"error,omitempty"`
}

type Message[T any] struct {
	Msg  string `json:"msg"`
	Data T      `json:"data"`
	ID   string `json:"id,omitempty"`
}

type ProxyStatus struct {
	Connection  string  `json:"connection"`
	Profile     Profile `json:"profile"`
	ConnectedAt int64   `json:"connected_at"`
	// Reason is set when the connection dropped without an explicit
	// disconnect request (e.g. the Xray process exited unexpectedly).
	Reason string `json:"reason,omitempty"`
}

type DisableTunData struct{}
type EnableTunData struct{}

type TunStatus struct {
	IsEnabled bool `json:"is_enabled"`
}

// TrafficSample is a cumulative snapshot of the current connection session.
// Up/Down are cumulative wire bytes; *Rate* are bytes per second over
// IntervalMs, computed by the core. Clients display; they do not accumulate.
type TrafficSample struct {
	SessionID      string `json:"session_id"`
	TimestampMs    int64  `json:"timestamp_ms"`
	IntervalMs     int64  `json:"interval_ms"`
	Connected      bool   `json:"connected"`
	Source         string `json:"source"`
	ProxyUp        int64  `json:"proxy_up"`
	ProxyDown      int64  `json:"proxy_down"`
	DirectUp       int64  `json:"direct_up"`
	DirectDown     int64  `json:"direct_down"`
	BypassUp       int64  `json:"bypass_up"`
	BypassDown     int64  `json:"bypass_down"`
	ProxyRateUp    int64  `json:"proxy_rate_up"`
	ProxyRateDown  int64  `json:"proxy_rate_down"`
	DirectRateUp   int64  `json:"direct_rate_up"`
	DirectRateDown int64  `json:"direct_rate_down"`
	BypassRateUp   int64  `json:"bypass_rate_up"`
	BypassRateDown int64  `json:"bypass_rate_down"`
}

const LANRuleIP = "10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,fc00::/7,fe80::/10,::1/128"

// routing types
type RoutingRule struct {
	Type        string `json:"type"`
	Domain      string `json:"domain,omitzero"`
	IP          string `json:"ip,omitzero"`
	Protocol    string `json:"protocol,omitzero"`
	Port        string `json:"port,omitzero"`
	Network     string `json:"network,omitzero"`
	OutboundTag string `json:"outbound_tag"`
	Enabled     bool   `json:"enabled"`
}

// HappDNSConfig is the DNS configuration extracted from a Happ routing profile.
// It is additive: manual routing and older Happ profiles leave it nil.
type HappDNSConfig struct {
	FakeDNSEnabled    bool              `json:"fake_dns_enabled,omitzero"`
	RemoteDNSType     string            `json:"remote_dns_type,omitzero"`     // "DoH" | "DoU"
	RemoteDNSDomain   string            `json:"remote_dns_domain,omitzero"`   // DoH URL
	RemoteDNSIP       string            `json:"remote_dns_ip,omitzero"`       // DoU/bootstrap address
	DomesticDNSType   string            `json:"domestic_dns_type,omitzero"`   // "DoH" | "DoU"
	DomesticDNSDomain string            `json:"domestic_dns_domain,omitzero"` // DoH URL
	DomesticDNSIP     string            `json:"domestic_dns_ip,omitzero"`     // DoU/bootstrap address
	Hosts             map[string]string `json:"hosts,omitzero"`
}

type RoutingConfig struct {
	DomainStrategy string         `json:"domain_strategy"`
	Rules          []RoutingRule  `json:"rules"`
	DNS            *HappDNSConfig `json:"dns,omitzero"`
}

// Manual routing sources. An empty ManualRoutingMode is treated as inherit,
// so groups created before the global/override split keep working unchanged.
const (
	ManualRoutingInherit = "inherit"
	ManualRoutingCustom  = "custom"

	RoutingSourceGlobal = "global"
	RoutingSourceCustom = "custom"
)

type GetRoutingData struct {
	GroupId int `json:"group_id"`
}
type UpdateRoutingData struct {
	GroupId int           `json:"group_id"`
	Config  RoutingConfig `json:"config"`
}

type RoutingUpdated struct {
	GroupId int            `json:"group_id"`
	Config  RoutingConfig  `json:"config"`
	Source  string         `json:"source"`           // "global" | "custom"
	Custom  *RoutingConfig `json:"custom,omitempty"` // stored per-group override, if any
}

type SetManualRoutingSourceData struct {
	GroupId int    `json:"group_id"`
	Source  string `json:"source"` // "inherit" | "custom"
}

type RoutingProfile struct {
	Id        string `json:"id"`
	GroupId   int    `json:"group_id"`
	Name      string `json:"name"`
	Source    string `json:"source"` // "happ"
	State     string `json:"state"`  // "ready" | "updating" | "error"
	LastError string `json:"last_error,omitzero"`

	RawJSON        json.RawMessage `json:"raw_json,omitzero"`
	Rules          []RoutingRule   `json:"rules,omitzero"`
	DomainStrategy string          `json:"domain_strategy,omitzero"`
	GlobalProxy    bool            `json:"global_proxy"`
	DNS            *HappDNSConfig  `json:"dns,omitzero"`

	GeoDir       string `json:"geo_dir,omitzero"` // relative path from DB.Path
	LastUpdated  int64  `json:"last_updated,omitzero"`
	GeoUpdatedAt int64  `json:"geo_updated_at,omitzero"`
	CreatedAt    int64  `json:"created_at,omitzero"`
	UpdatedAt    int64  `json:"updated_at,omitzero"`
}

type RoutingProfileInfo struct {
	Id             string `json:"id"`
	Name           string `json:"name"`
	State          string `json:"state"`
	LastError      string `json:"last_error,omitzero"`
	Active         bool   `json:"active"`
	RulesCount     int    `json:"rules_count"`
	GlobalProxy    bool   `json:"global_proxy"`
	DomainStrategy string `json:"domain_strategy"`
	FakeDNSEnabled bool   `json:"fake_dns_enabled,omitzero"`
	RemoteDNS      string `json:"remote_dns,omitzero"`
	DomesticDNS    string `json:"domestic_dns,omitzero"`
	LastUpdated    int64  `json:"last_updated,omitzero"`
	GeoUpdatedAt   int64  `json:"geo_updated_at,omitzero"`
}

type RoutingSelection struct {
	Config    RoutingConfig
	Source    string // "manual" | "happ"
	ProfileId string
	GeoDir    string // absolute path or ""

	// GlobalProxy mirrors RoutingProfile.GlobalProxy for Happ selections. It is
	// not serialized: it only drives DNS server selection during config synthesis.
	GlobalProxy bool
	// BootstrapHosts maps a domain (usually the VPN server host) to already
	// resolved IPs so the tunnel can be established before its own DNS works.
	BootstrapHosts map[string][]string
}

type ImportHappRoutingData struct {
	GroupId int    `json:"group_id"`
	Link    string `json:"link"`
}

type SetGroupRoutingModeData struct {
	GroupId int    `json:"group_id"`
	Mode    string `json:"mode"`
}

type SetActiveRoutingProfileData struct {
	GroupId   int    `json:"group_id"`
	ProfileId string `json:"profile_id"`
}

type DeleteRoutingProfileData struct {
	GroupId   int    `json:"group_id"`
	ProfileId string `json:"profile_id"`
}
