package cmd

import (
	"whoisthat-core/lib/logger"
	"whoisthat-core/structs"
)

// GetGroupProfiles returns one page to the requesting connection. Corrupt
// profiles are skipped; Total and the page offset still refer to the full
// effective ID list so a client can advance by the effective Limit.
func (cmd *Cmd) GetGroupProfiles(data structs.GetGroupProfilesData) {
	profiles, err := cmd.DB.GetGroupProfiles(data.GroupID, data.Offset, data.Limit)
	if err != nil {
		logger.Warnf("get-group-profiles: %v", err)
		if !cmd.replyWarn("group-profiles-failed", err.Error()) {
			cmd.warn("group-profiles-failed", err.Error())
		}
		return
	}
	if !cmd.reply("group-profiles", profiles) {
		logger.Warn("get-group-profiles: no request-scoped reply channel")
	}
}
