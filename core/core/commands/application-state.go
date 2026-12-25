package cmd

import (
	appconfig "whoisthat-core/lib/AppConfig"
	"whoisthat-core/lib/logger"
	proxy "whoisthat-core/lib/proxy/mainproxy"
	tunmode "whoisthat-core/lib/proxy/tun"
	"whoisthat-core/lib/version"
	"whoisthat-core/lib/xraymgr"
	"whoisthat-core/structs"
	"whoisthat-core/utils"
)

func (cmd *Cmd) GetApplicationState(data structs.GetApplicationStateData, proxy_manager *proxy.ProxyManager, tun_manager *tunmode.TunModeManager) {
	summary := data.ProfileMode == "summary"
	var groups []structs.GroupWithProfiles
	var err error
	if summary {
		groups, err = cmd.DB.GetAllGroupsOverview()
	} else {
		groups, err = cmd.DB.GetAllGroupsAndProfiles()
	}
	if err != nil {
		// The TUI mirrors split/tun/autoconnect from this frame, so dropping the
		// whole reply makes every setting look reset until the next reconnect.
		// Degrade to an empty profile list instead.
		logger.Warn("failed to read groups for application state:", err)
		if summary {
			if !cmd.replyWarn("read-groups-failed", "failed to read groups") {
				cmd.warn("read-groups-failed", "failed to read groups")
			}
		} else {
			cmd.warn("read-groups-failed", "failed to read groups")
		}
		groups = []structs.GroupWithProfiles{}
	}

	cfg := appconfig.GetConfig()
	// Compute WARP state (which may LoadWarp and mark the DB degraded on a
	// decrypt failure) before DBStatus so db_status reflects it in this frame.
	warpState := structs.WarpState{}
	if proxy_manager != nil {
		warpState = proxy_manager.GetWarpState()
	}
	application_state := structs.ApplicationState{
		Groups:           groups,
		ProfilesOmitted:  summary,
		ConnectionStatus: proxy_manager.GetStatus(),
		TunStatus:        tun_manager.Enabled(),
		HwidInfo:         GetHwidInfo(),
		KillSwitch:       proxy_manager.KillSwitchEnabled(),
		KillSwitchArmed:  killSwitchArmed(proxy_manager),
		SplitTunnel:      cfg.SplitTunnel.Mode,
		IPCFeatures:      []string{"operation-result", "config-state", "db-snapshots", "state-profile-summary", "group-profiles", "warp", "proxy-ports", "memory-settings"},
		ProxyPorts:       &structs.ProxyPorts{SocksPort: max(cfg.SocksPort, 0), HttpPort: max(cfg.HttpPort, 0)},
		MemorySettings:   &structs.MemorySettings{DisableTransparentHugePages: cfg.DisableTransparentHugePages},
		Autoconnect:      autoconnectInfo(cfg),
		XrayStatus:       xraymgr.GetManager().GetStatus(),
		CoreVersion:      version.CoreVersion,
		ProtocolVersion:  version.ProtocolVersion,
		TunName:          cfg.TunName,
		TestConfig:       proxy_manager.GetTestConfig(),
		AntiDPI:          cfg.AntiDPI,
		Warp:             &warpState,
		NetworkSettings: structs.NetworkSettings{
			TunMTU:     cfg.TunMTU,
			DnsServers: cfg.DnsServers,
		},
		ConfigStatus: structs.ConfigStatus{State: appconfig.Status().State, Error: appconfig.Status().Error},
		DBStatus:     structs.DBStatus(cmd.DB.Status()),
		Traffic:      proxy_manager.GetTraffic(),
	}

	if summary {
		if !cmd.reply("application-state", application_state) {
			logger.Warn("summary application-state: no request-scoped reply channel")
		}
		return
	}
	cmd.send("application-state", application_state)
}

// killSwitchArmed never over-claims protection: an inspection failure is
// reported as "not armed" and leaves a log line for doctor/diagnostics.
func killSwitchArmed(proxy_manager *proxy.ProxyManager) bool {
	if utils.TestMode() || proxy_manager == nil || !proxy_manager.KillSwitchEnabled() {
		return false
	}
	armed, err := probeKillSwitchArmed()
	if err != nil {
		logger.Warn("kill-switch: cannot inspect state:", err)
		return false
	}
	return armed
}
