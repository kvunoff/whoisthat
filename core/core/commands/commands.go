package cmd

import (
	"fmt"
	"strings"
	"sync"
	"whoisthat-core/db"
	"whoisthat-core/lib"
	"whoisthat-core/lib/logger"
	"whoisthat-core/lib/proxy/mainproxy"
	tunmode "whoisthat-core/lib/proxy/tun"
	"whoisthat-core/structs"
	"whoisthat-core/utils"
)

type Cmd struct {
	Broadcast  func([]byte)
	DB         *db.DB
	TunManager *tunmode.TunModeManager
	// RequestID is echoed on notifications produced by the current request.
	// Empty for UDS/TUI traffic that does not opt into correlation.
	RequestID string
	// Reply sends one frame to the connection that issued the current
	// request. Nil for background work and unit tests that only set Broadcast.
	Reply          func(msg string, obj any)
	OperationReply func(structs.OperationResult)

	// background tracks subscription refreshes started by AddGroup/UpdateGroup.
	// It is a pointer because Cmd is copied per request; tests wait on it so a
	// goroutine cannot keep reading the global config after the test reset it.
	background *sync.WaitGroup
}

func (cmd *Cmd) ensureBackground() *sync.WaitGroup {
	if cmd.background == nil {
		cmd.background = &sync.WaitGroup{}
	}
	return cmd.background
}

func (cmd *Cmd) waitBackground() {
	if cmd.background != nil {
		cmd.background.Wait()
	}
}

func (cmd *Cmd) DeleteGroup(data structs.DeleteGroupData) {
	err := cmd.DB.DeleteGroup(data.Id)
	if err != nil {
		logger.Warnf("failed to delete group %d: %s", data.Id, err.Error())
		cmd.warn("delete-group-failed", "there was an error deleting group")
		return
	}
	group_deleted := structs.GroupDeleted{
		Id: data.Id,
	}
	cmd.send("group-deleted", group_deleted)
}

func (cmd *Cmd) AddGroup(data structs.AddGroupData, proxy_manager *mainproxy.ProxyManager) {
	group_added, err := cmd.DB.AddGroup(data.Name, data.SubscriptionUrl)
	if err != nil {
		if utils.IsSubscriptionURLError(err) {
			cmd.warn("add-group-failed", err.Error())
			return
		}
		logger.Warnf("failed to add group: %s", err.Error())
		cmd.warn("add-group-failed", "there was an error adding group")
		return
	}
	cmd.send("group-added", group_added)

	if strings.TrimSpace(data.SubscriptionUrl) != "" && proxy_manager != nil {
		wg := cmd.ensureBackground()
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd.UpdateSubscription(structs.UpdateSubscriptionData{GroupId: group_added.Id}, proxy_manager)
		}()
	}
}

func (cmd *Cmd) AddProfiles(data structs.AddProfilesData) {
	profiles_added, err := lib.AddProfiles(cmd.DB, data)
	if err != nil {
		logger.Warnf("failed to add profiles: %v", err)
		cmd.warn("add-profiles-failed", "there was an error adding profiles")
		// Keep the request terminal for clients that only wait for this frame.
		cmd.send("profiles-added", structs.ProfilesAdded{Profiles: []structs.Profile{}})
		return
	}
	cmd.send("profiles-added", profiles_added)
}

func (cmd *Cmd) UpdateProfile(data structs.UpdateProfileData) {
	profile_data, err := cmd.DB.RenameProfile(data.Profile, data.Name)
	if err != nil {
		logger.Warnf("failed to update profile %d,%d: %s", data.Profile.GroupId, data.Profile.Id, err.Error())
		cmd.warn("update-profile-failed", "there was an error updating the profile")
		return
	}
	profile_updated := structs.ProfileUpdated{
		Profile: profile_data,
	}
	cmd.send("profile-updated", profile_updated)
}

func (cmd *Cmd) UpdateGroup(data structs.UpdateGroupData, proxy_manager *mainproxy.ProxyManager) {
	if data.UpdateInterval != nil && (*data.UpdateInterval < 0 || *data.UpdateInterval > maxUpdateIntervalSeconds) {
		logger.Warnf("update-group: group %d: update interval out of range", data.Id)
		cmd.warn("update-group-failed", "Update interval must be between 0 and 8760 hours")
		return
	}
	oldGroup, _ := cmd.DB.LoadGroupConfig(data.Id)
	group, err := cmd.DB.UpdateGroupConfig(data.Id, data.Name, data.SubscriptionUrl, data.AutoUpdate, data.UpdateInterval)
	if err != nil {
		if utils.IsSubscriptionURLError(err) {
			cmd.warn("update-group-failed", err.Error())
			return
		}
		logger.Warnf("failed to update group %d: %s", data.Id, err.Error())
		cmd.warn("update-group-failed", "there was an error updating the group")
		return
	}
	cmd.send("group-updated", group)

	trimmedSub := strings.TrimSpace(data.SubscriptionUrl)
	if trimmedSub != "" && trimmedSub != strings.TrimSpace(oldGroup.SubscriptionUrl) && proxy_manager != nil {
		wg := cmd.ensureBackground()
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd.UpdateSubscription(structs.UpdateSubscriptionData{GroupId: data.Id}, proxy_manager)
		}()
	}
}

func (cmd *Cmd) DeleteProfiles(data structs.DeleteProfilesData) {
	var deleted structs.ProfilesDeleted
	for _, profile := range data.Profiles {
		err := cmd.DB.DeleteProfile(profile.GroupId, profile.Id)
		if err == nil {
			deleted.DeletedProfiles = append(deleted.DeletedProfiles, profile)
		} else {
			logger.Warn("failed to delete profile:", err)
		}
	}
	cmd.send("profiles-deleted", deleted)
}

func (cmd *Cmd) ReorderProfiles(data structs.ReorderProfilesData) {
	err := cmd.DB.ReorderProfiles(data.GroupId, data.ProfileIds)
	if err != nil {
		logger.Warnf("failed to reorder profiles in group %d: %s", data.GroupId, err.Error())
		cmd.warn("reorder-profiles-failed", "there was an error reordering profiles")
		return
	}
	cmd.send("profiles-reordered", structs.ProfilesReordered{
		GroupId:    data.GroupId,
		ProfileIds: data.ProfileIds,
	})
}

func (cmd *Cmd) ReorderGroups(data structs.ReorderGroupsData) {
	err := cmd.DB.ReorderGroups(data.GroupIds)
	if err != nil {
		logger.Warnf("failed to reorder groups: %s", err.Error())
		cmd.warn("reorder-groups-failed", "there was an error reordering groups")
		return
	}
	cmd.send("groups-reordered", structs.GroupsReordered{
		GroupIds: data.GroupIds,
	})
}

func (cmd *Cmd) MoveProfile(data structs.MoveProfileData, pm *mainproxy.ProxyManager) {
	moved, err := cmd.DB.MoveProfile(data.FromGroupId, data.ToGroupId, data.ProfileId)
	if err != nil {
		logger.Warnf("failed to move profile %d from %d to %d: %s", data.ProfileId, data.FromGroupId, data.ToGroupId, err.Error())
		cmd.warn("move-profile-failed", fmt.Sprintf("failed to move profile: %s", err.Error()))
		return
	}
	if pm != nil {
		pm.UpdateMovedProfile(structs.ProfileID{GroupId: data.FromGroupId, Id: data.ProfileId}, moved)
	}
	cmd.send("profile-moved", structs.ProfileMoved{
		OldProfile: structs.ProfileID{GroupId: data.FromGroupId, Id: data.ProfileId},
		NewProfile: moved,
	})
}

func (cmd *Cmd) warn(key string, msg string) {
	logger.Debugf("warn %s: %s", key, msg)
	cmd.Broadcast(lib.CreateJsonNotificationWithID("warn", structs.Warning{Key: key, Content: msg}, cmd.RequestID))
}

// Warn lets the IPC dispatcher emit the same user-facing warning shape for
// protocol-level errors (e.g. an invalid log level).
func (cmd *Cmd) Warn(key string, msg string) {
	cmd.warn(key, msg)
}

// reloadRouting reconfigures a live session and reports a failed swap instead
// of leaving the UI on the old routing while claiming success.
func (cmd *Cmd) reloadRouting(pm *mainproxy.ProxyManager, tunName string) {
	if pm == nil {
		return
	}
	if err := pm.ReloadRouting(tunName); err != nil {
		logger.Warnf("failed to reload routing in running proxy: %v", err)
		cmd.warn("update-routing-failed", fmt.Sprintf("failed to reload routing: %v", err))
	}
}

func (cmd *Cmd) send(msg string, obj any) {
	cmd.Broadcast(lib.CreateJsonNotificationWithID(msg, obj, cmd.RequestID))
}

// reply sends a frame only to the connection that issued the request. It
// returns false when no request-scoped channel is available (background work
// or a unit test).
func (cmd *Cmd) reply(msg string, obj any) bool {
	if cmd.Reply == nil {
		return false
	}
	cmd.Reply(msg, obj)
	return true
}

func (cmd *Cmd) replyWarn(key string, msg string) bool {
	logger.Debugf("reply warn %s: %s", key, msg)
	return cmd.reply("warn", structs.Warning{Key: key, Content: msg})
}
