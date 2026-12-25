package cmd

import (
	appconfig "whoisthat-core/lib/AppConfig"
	"whoisthat-core/lib/logger"
	proxy "whoisthat-core/lib/proxy/mainproxy"
	tunmode "whoisthat-core/lib/proxy/tun"
	"whoisthat-core/structs"
)

// SetProxyPorts persists local SOCKS/HTTP ports and replies to the requester,
// then broadcasts application-state carrying the updated proxy_ports block.
func (cmd *Cmd) SetProxyPorts(data structs.SetProxyPortsData, proxy_manager *proxy.ProxyManager, tun_manager *tunmode.TunModeManager) {
	fail := func(msg string) {
		logger.Warn("set-proxy-ports failed:", msg)
		if !cmd.replyWarn("set-proxy-ports-failed", msg) && cmd.Broadcast != nil {
			cmd.warn("set-proxy-ports-failed", msg)
		}
	}
	if err := appconfig.SetProxyPorts(data.SocksPort, data.HttpPort); err != nil {
		fail(err.Error())
		return
	}
	logger.Infof("proxy ports updated: socks=%d http=%d", data.SocksPort, data.HttpPort)
	cfg := appconfig.GetConfig()
	updated := structs.ProxyPortsUpdated{SocksPort: cfg.SocksPort, HttpPort: cfg.HttpPort}
	if !cmd.reply("proxy-ports-updated", updated) {
		logger.Warn("set-proxy-ports: no request-scoped reply channel")
	}
	if proxy_manager != nil && tun_manager != nil {
		cmd.GetApplicationState(structs.GetApplicationStateData{}, proxy_manager, tun_manager)
	}
}

// SetMemorySettings persists the memory block and replies to the requester,
// then broadcasts application-state carrying the updated memory_settings block.
func (cmd *Cmd) SetMemorySettings(data structs.SetMemorySettingsData, proxy_manager *proxy.ProxyManager, tun_manager *tunmode.TunModeManager) {
	fail := func(msg string) {
		logger.Warn("set-memory-settings failed:", msg)
		if !cmd.replyWarn("set-memory-settings-failed", msg) && cmd.Broadcast != nil {
			cmd.warn("set-memory-settings-failed", msg)
		}
	}
	if err := appconfig.SetMemorySettings(data.Config); err != nil {
		fail(err.Error())
		return
	}
	logger.Infof("memory settings updated: disable-transparent-huge-pages=%v", data.Config.DisableTransparentHugePages)
	updated := structs.MemorySettingsUpdated{Config: data.Config}
	if !cmd.reply("memory-settings-updated", updated) {
		logger.Warn("set-memory-settings: no request-scoped reply channel")
	}
	if proxy_manager != nil && tun_manager != nil {
		cmd.GetApplicationState(structs.GetApplicationStateData{}, proxy_manager, tun_manager)
	}
}
