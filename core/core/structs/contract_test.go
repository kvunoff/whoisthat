package structs

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// The Rust client and the Go daemon share these JSON payloads by hand. The
// snapshot below is generated from the Go structs and verified by a Rust test
// that deserializes the same file into its own types. Updating one side
// without the other fails CI.
var updateIPCContract = flag.Bool("update-contract", false, "rewrite testdata/ipc-contract.json")

const ipcContractPath = "../testdata/ipc-contract.json"

func TestIPCContractSnapshots(t *testing.T) {
	fixtures := ipcContractFixtures()

	if *updateIPCContract {
		data, err := json.MarshalIndent(fixtures, "", "  ")
		if err != nil {
			t.Fatalf("marshal contract: %v", err)
		}
		if err := os.MkdirAll(filepath.Dir(ipcContractPath), 0o755); err != nil {
			t.Fatalf("create testdata: %v", err)
		}
		if err := os.WriteFile(ipcContractPath, append(data, '\n'), 0o644); err != nil {
			t.Fatalf("write contract: %v", err)
		}
		t.Logf("updated %s", ipcContractPath)
		return
	}

	raw, err := os.ReadFile(ipcContractPath)
	if err != nil {
		t.Fatalf("read %s: %v (run: go test ./structs -update-contract)", ipcContractPath, err)
	}
	var golden map[string]json.RawMessage
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatalf("parse %s: %v", ipcContractPath, err)
	}

	for name, fixture := range fixtures {
		wantJSON, err := json.Marshal(fixture)
		if err != nil {
			t.Errorf("%s: marshal: %v", name, err)
			continue
		}
		gotRaw, ok := golden[name]
		if !ok {
			t.Errorf("%s: missing fixture (run: go test ./structs -update-contract)", name)
			continue
		}
		var want, got any
		if err := json.Unmarshal(wantJSON, &want); err != nil {
			t.Errorf("%s: unmarshal current: %v", name, err)
			continue
		}
		if err := json.Unmarshal(gotRaw, &got); err != nil {
			t.Errorf("%s: unmarshal golden: %v", name, err)
			continue
		}
		if !reflect.DeepEqual(want, got) {
			t.Errorf("%s: Go structs no longer match %s (run: go test ./structs -update-contract)", name, ipcContractPath)
		}
	}

	for name := range golden {
		if _, ok := fixtures[name]; !ok {
			t.Errorf("%s: stale fixture not produced by structs (run: go test ./structs -update-contract)", name)
		}
	}
}

func ipcContractPtr[T any](v T) *T { return &v }

func ipcContractFixtures() map[string]any {
	profile := Profile{
		Id:          7,
		GroupId:     3,
		Name:        "Frankfurt VLESS",
		Protocol:    "vless",
		Uri:         "vless://uuid@vpn.example.test:443?security=reality#Frankfurt",
		Address:     "198.51.100.7",
		Host:        "vpn.example.test",
		TestResult:  42,
		TestedAt:    1712345678,
		LossPct:     1,
		JitterMs:    3,
		Port:        443,
		Managed:     true,
		ProviderKey: "provider-key-1",
	}
	group := Group{
		Id:                            3,
		SubscriptionUrl:               "https://provider.test/sub/token",
		Name:                          "Premium",
		LastId:                        7,
		SubLastUpdated:                1712345678,
		SubLastChecked:                1712345999,
		SubExpires:                    1720000000,
		SubUpload:                     1048576,
		SubDownload:                   52428800,
		SubTotal:                      107374182400,
		SubUpdateInterval:             21600,
		SubUpdateIntervalOverride:     43200,
		SubAutoUpdateDisabled:         true,
		ProfileOrder:                  []int{7},
		ProfileOrderCustom:            true,
		RoutingMode:                   "auto",
		ManualRoutingMode:             "custom",
		ActiveRoutingProfileId:        "rp-1",
		PendingActiveRoutingProfileId: "rp-2",
		SubscriptionFormat:            "json",
		SubETag:                       `"abc123"`,
		SubLastModified:               "Wed, 09 Dec 2026 15:00:00 GMT",
		SubValidatorURL:               "https://provider.test/sub/token/json",
	}
	routingProfile := RoutingProfileInfo{
		Id:             "rp-1",
		Name:           "Provider Full Bypass",
		State:          "ready",
		LastError:      "none",
		Active:         true,
		RulesCount:     42,
		GlobalProxy:    true,
		DomainStrategy: "IPIfNonMatch",
		FakeDNSEnabled: true,
		RemoteDNS:      "DoH cloudflare-dns.com",
		DomesticDNS:    "DoU 8.8.8.8",
		LastUpdated:    1712345678,
		GeoUpdatedAt:   1712345678,
	}
	testConfig := TestConfig{
		Concurrency:    16,
		TimeoutSeconds: 5,
		SamplesPerTest: 3,
		TestEndpoint:   "https://cp.cloudflare.com/generate_204",
		AutoTestOnSub:  true,
	}
	xrayStatus := XrayStatusInfo{
		Version:         "v26.11.9",
		TargetVersion:   "v26.11.9",
		Status:          "ready",
		Progress:        100,
		BytesDownloaded: 1,
		TotalBytes:      2,
		Error:           "none",
	}
	proxyStatus := ProxyStatus{
		Connection:  "connected",
		Profile:     profile,
		ConnectedAt: 1712345678,
		Reason:      "none",
	}
	trafficSample := TrafficSample{
		SessionID:      "7-1712345678000",
		TimestampMs:    1712345678000,
		IntervalMs:     1000,
		Connected:      true,
		Source:         "xray",
		ProxyUp:        12000,
		ProxyDown:      48000,
		DirectUp:       3000,
		DirectDown:     9000,
		BypassUp:       500,
		BypassDown:     1500,
		ProxyRateUp:    1000,
		ProxyRateDown:  4000,
		DirectRateUp:   250,
		DirectRateDown: 750,
		BypassRateUp:   40,
		BypassRateDown: 125,
	}
	networkSettings := NetworkSettings{
		TunMTU:     1400,
		DnsServers: []string{"9.9.9.9", "2620:fe::fe"},
	}
	applicationState := ApplicationState{
		IPCFeatures: []string{"operation-result", "config-state", "db-snapshots", "state-profile-summary", "group-profiles"},
		ProxyPorts:  &ProxyPorts{SocksPort: 3090, HttpPort: 0},
		Groups: []GroupWithProfiles{{
			Group:           group,
			Profiles:        []Profile{profile},
			ProfileCount:    1,
			RoutingProfiles: []RoutingProfileInfo{routingProfile},
		}},
		ConnectionStatus: proxyStatus,
		TunStatus:        true,
		HwidInfo: HwidData{
			Enabled:   true,
			Hwid:      "1fb1e0141ab3e35a",
			UserAgent: "whoisthat/v0.4.3",
			Platform:  "linux",
			Kernel:    "6.12.0-arch1-1",
			Model:     "Arch Linux",
		},
		KillSwitch:      true,
		SplitTunnel:     "exclude",
		Autoconnect:     AutoconnectInfo{Enabled: true, Mode: "tun", Target: &ProfileID{Id: 7, GroupId: 3}},
		XrayStatus:      xrayStatus,
		CoreVersion:     "0.4.3",
		ProtocolVersion: 5,
		TunName:         "whoisthattun",
		TestConfig:      testConfig,
		AntiDPI: AntiDPIConfig{
			Fragment: AntiDPIFragment{Enabled: true, Packets: "tlshello", Length: "100-200", Interval: "10-20"},
			Noise:    AntiDPINoise{Enabled: true, Type: "rand", Packet: "50-100", Delay: "10-16"},
		},
		NetworkSettings: networkSettings,
		ConfigStatus:    ConfigStatus{State: "ok", Error: "none"},
		DBStatus:        DBStatus{State: "ok", Error: "none", SnapshotAt: "20261102"},
		Traffic:         trafficSample,
	}
	routingConfig := RoutingConfig{
		DomainStrategy: "IPIfNonMatch",
		Rules: []RoutingRule{{
			Type:        "field",
			Domain:      "example.test",
			IP:          "192.0.2.0/24",
			Protocol:    "tls",
			Port:        "443",
			Network:     "tcp,udp",
			OutboundTag: "proxy",
			Enabled:     true,
		}},
		DNS: &HappDNSConfig{
			FakeDNSEnabled:    true,
			RemoteDNSType:     "DoH",
			RemoteDNSDomain:   "https://cloudflare-dns.com/dns-query",
			RemoteDNSIP:       "1.1.1.1",
			DomesticDNSType:   "DoU",
			DomesticDNSDomain: "dns.example.test",
			DomesticDNSIP:     "8.8.8.8",
			Hosts:             map[string]string{"vpn.example.test": "203.0.113.7"},
		},
	}

	dbBackups := DBBackups{Backups: []DBBackup{{
		Day:        "20261209",
		SizeBytes:  4096,
		ModifiedAt: 1712345678,
	}}}
	groupProfiles := GroupProfiles{
		GroupID:  3,
		Offset:   0,
		Limit:    200,
		Total:    1,
		Profiles: []Profile{profile},
	}

	warpState := WarpState{
		Enabled:    true,
		Active:     true,
		Configured: true,
		Endpoint:   "engage.cloudflareclient.com:2408",
		Addresses:  []string{"172.16.0.2/32", "2606:4700:110:8000::2/128"},
		MTU:        1280,
	}
	applicationState.Warp = &warpState
	applicationState.IPCFeatures = append(applicationState.IPCFeatures, "warp", "proxy-ports", "memory-settings")
	memorySettings := MemorySettings{DisableTransparentHugePages: true}
	applicationState.MemorySettings = &memorySettings
	summaryState := applicationState
	summaryState.ProfilesOmitted = true
	summaryState.Groups = []GroupWithProfiles{{
		Group:           group,
		Profiles:        []Profile{},
		ProfileCount:    1,
		RoutingProfiles: []RoutingProfileInfo{routingProfile},
	}}

	return map[string]any{
		"operation_result":             OperationResult{Operation: "enable-tun", ConnectionStatus: proxyStatus, Error: &Warning{Key: "enable-tun-failed", Content: "test failure"}},
		"db_backups":                   dbBackups,
		"list_db_backups_request":      ListDBBackupsData{},
		"restore_db_request":           RestoreDBData{Day: "20261208"},
		"restore_db_request_newest":    RestoreDBData{},
		"application_state":            applicationState,
		"application_state_summary":    summaryState,
		"get_group_profiles_request":   GetGroupProfilesData{GroupID: 3, Offset: 0, Limit: 200},
		"group_profiles":               groupProfiles,
		"profile_updated":              ProfileUpdated{Profile: profile},
		"subscription_updated":         SubscriptionUpdated{GroupId: 3, Group: group, Profiles: []Profile{profile}, RoutingProfiles: []RoutingProfileInfo{routingProfile}, Auto: true, Unchanged: true, Cancelled: true},
		"routing_updated":              RoutingUpdated{GroupId: 3, Config: routingConfig, Source: "happ", Custom: &routingConfig},
		"status_changed":               proxyStatus,
		"connect_request":              ConnectData{Profile: ProfileID{Id: 7, GroupId: 3}},
		"update_group_request":         UpdateGroupData{Id: 3, Name: "Premium", SubscriptionUrl: "https://provider.test/sub/token", AutoUpdate: ipcContractPtr(true), UpdateInterval: ipcContractPtr(int64(21600))},
		"set_test_config_request":      SetTestConfigData{Config: testConfig},
		"set_anti_dpi_request":         SetAntiDPIData{Config: applicationState.AntiDPI},
		"anti_dpi_updated":             AntiDPIUpdated{Config: applicationState.AntiDPI},
		"set_network_settings_request": SetNetworkSettingsData{Config: networkSettings},
		"network_settings_updated":     NetworkSettingsUpdated{Config: networkSettings},
		"set_proxy_ports_request":      SetProxyPortsData{SocksPort: 3090, HttpPort: 3091},
		"proxy_ports_updated":          ProxyPortsUpdated{SocksPort: 1080, HttpPort: 8080},
		"set_memory_settings_request":  SetMemorySettingsData{Config: memorySettings},
		"memory_settings_updated":      MemorySettingsUpdated{Config: memorySettings},
		"warp_state":                   warpState,
		"set_warp_request":             SetWarpData{Enabled: ipcContractPtr(false)},
		"set_warp_import_request":      SetWarpData{WireGuardConfig: "[Interface]\nPrivateKey = ...\n"},
		"warp_updated":                 WarpUpdated{State: warpState},
		"set_autoconnect_request":      SetAutoconnectData{Enabled: true, GroupId: 3, ProfileId: 7, Mode: "tun"},
		"test_config_updated":          TestConfigUpdated{Config: testConfig},
		"traffic_sample":               trafficSample,
		"update_subscription_request":  UpdateSubscriptionData{GroupId: 3, Progress: true},
		"cancel_subscription_request":  CancelSubscriptionData{GroupId: 3},
		"subscription_progress":        SubscriptionProgress{GroupId: 3, BytesRead: 4096, TotalBytes: 8192, Profiles: 7, Skipped: 1, Phase: "writing"},
	}
}
