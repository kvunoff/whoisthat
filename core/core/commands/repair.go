package cmd

import (
	appconfig "whoisthat-core/lib/AppConfig"
	"whoisthat-core/lib/logger"
	proxy "whoisthat-core/lib/proxy/mainproxy"
	tunmode "whoisthat-core/lib/proxy/tun"
	"whoisthat-core/structs"
)

// RepairConfig restores config.json from the last known good copy and pushes a
// fresh application-state so the TUI immediately shows the recovered values.
func (cmd *Cmd) RepairConfig(proxy_manager *proxy.ProxyManager, tun_manager *tunmode.TunModeManager) {
	if err := appconfig.RestoreFromBackup(); err != nil {
		logger.Warnf("repair-config: %v", err)
		cmd.warn("config-repair-failed", err.Error())
		return
	}
	logger.Warn("config: settings restored from backup")
	cmd.GetApplicationState(structs.GetApplicationStateData{}, proxy_manager, tun_manager)
}

// ListDBBackups reports the valid daily snapshots to the requesting client.
func (cmd *Cmd) ListDBBackups() {
	backups, err := cmd.DB.ListSnapshots()
	if err != nil {
		logger.Warnf("list-db-backups: %v", err)
		if !cmd.replyWarn("db-backups-failed", err.Error()) {
			cmd.warn("db-backups-failed", err.Error())
		}
		return
	}
	if !cmd.reply("db-backups", structs.DBBackups{Backups: backups}) {
		logger.Warn("list-db-backups: no request-scoped reply channel")
	}
}

// RestoreDB replaces the database with the requested daily snapshot, or the
// newest one when the request has no day.
func (cmd *Cmd) RestoreDB(data structs.RestoreDBData, proxy_manager *proxy.ProxyManager, tun_manager *tunmode.TunModeManager) {
	day, err := cmd.DB.RestoreSnapshot(data.Day)
	if err != nil {
		logger.Warnf("restore-db: %v", err)
		cmd.warn("db-restore-failed", err.Error())
		return
	}
	logger.Warnf("db: restored snapshot %s", day)
	cmd.GetApplicationState(structs.GetApplicationStateData{}, proxy_manager, tun_manager)
}
