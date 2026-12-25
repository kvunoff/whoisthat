package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"whoisthat-core/lib/logger"
	"whoisthat-core/structs"
	"whoisthat-core/utils"
)

func (db *DB) updateGroup(group structs.Group) error {
	group_config_path := db.GetGroupConfigFilePath(group.Id)
	if err := db.writeEncryptedJSON(group_config_path, group); err != nil {
		return fmt.Errorf("failed to write %s: %w", group_config_path, err)
	}
	return nil
}

func (db *DB) SaveGroup(group structs.Group) error {
	unlock := db.lockGroup(group.Id)
	defer unlock()
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.updateGroup(group)
}

// SubscriptionFields is a partial update for subscription-derived group state.
// Nil fields are left untouched; pointers to zero values clear the field. The
// merge happens under db.mu against a freshly loaded group, so a network fetch
// can never overwrite a concurrent rename or auto-update toggle.

func (db *DB) GetAllGroupConfigs() ([]structs.Group, error) {
	db.mu.Lock()
	defer db.mu.Unlock()

	groups := []structs.Group{}
	entries, err := os.ReadDir(db.GetGroupsDirPath())
	if err != nil {
		return groups, fmt.Errorf("Error reading directory: %w", err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		group_id, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		group, err := db.loadGroupConfig(group_id)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			logger.Warn("warning while gathering group configs:", err)
			continue
		}
		groups = append(groups, group)
	}
	return groups, nil
}

func (db *DB) GetAllGroupsAndProfiles() ([]structs.GroupWithProfiles, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.getAllGroupsLocked(db.getGroupDataAndProfiles)
}

// GetAllGroupsOverview returns group metadata and profile counts without
// decrypting profile files. ProfileCount is an upper bound: corrupt profile
// files are counted but skipped by GetGroupProfiles and the full snapshot.
func (db *DB) GetAllGroupsOverview() ([]structs.GroupWithProfiles, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.getAllGroupsLocked(db.getGroupOverview)
}

func (db *DB) getAllGroupsLocked(load func(int) (structs.GroupWithProfiles, error)) ([]structs.GroupWithProfiles, error) {
	groups_with_profiles := []structs.GroupWithProfiles{}
	entries, err := os.ReadDir(db.GetGroupsDirPath())
	if err != nil {
		return groups_with_profiles, fmt.Errorf("Error reading directory: %w", err)
	}

	groupsMap := make(map[int]structs.GroupWithProfiles)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		group_id, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		group, err := load(group_id)
		if err != nil {
			// A group directory without group_config.json is a stale leftover
			// from an interrupted delete/import. It is not a loadable group, so
			// skip it silently instead of spamming the log on every state query.
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			logger.Warn("warning while gathering all groups:", err)
			continue
		}
		groupsMap[group_id] = group
	}

	db_config, _ := db.loadDBConfig()
	for _, gid := range db_config.GroupOrder {
		if g, exists := groupsMap[gid]; exists {
			groups_with_profiles = append(groups_with_profiles, g)
			delete(groupsMap, gid)
		}
	}

	if len(groupsMap) > 0 {
		remaining := make([]int, 0, len(groupsMap))
		for gid := range groupsMap {
			remaining = append(remaining, gid)
		}
		sort.Ints(remaining)
		for _, gid := range remaining {
			groups_with_profiles = append(groups_with_profiles, groupsMap[gid])
		}
	}

	return groups_with_profiles, nil
}

func (db *DB) GetGroupDataAndProfiles(groupID int) (structs.GroupWithProfiles, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.getGroupDataAndProfiles(groupID)
}

func (db *DB) getGroupDataAndProfiles(group_id int) (structs.GroupWithProfiles, error) {
	var group_with_profiles structs.GroupWithProfiles = structs.GroupWithProfiles{
		Profiles: []structs.Profile{},
	}
	dir_path := db.GetGroupDirPath(group_id)
	group_config, err := db.loadGroupConfig(group_id)
	if err != nil {
		return group_with_profiles, err
	}
	group_with_profiles.Group = group_config

	entries, err := os.ReadDir(dir_path)
	if err != nil {
		return group_with_profiles, fmt.Errorf("Error reading directory: %w", err)
	}

	profilesMap := make(map[int]structs.Profile)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") || entry.Name() == "group_config.json" {
			continue
		}
		profile_id_str, _ := strings.CutSuffix(entry.Name(), ".json")
		profile_id, err := strconv.Atoi(profile_id_str)
		if err != nil {
			continue
		}
		profile, err := db.getProfile(group_id, profile_id)
		if err != nil {
			continue
		}
		profilesMap[profile_id] = profile
	}

	available := make([]int, 0, len(profilesMap))
	for pid := range profilesMap {
		available = append(available, pid)
	}
	effectiveOrder := orderedProfileIDs(group_config, available)
	for _, pid := range effectiveOrder {
		group_with_profiles.Profiles = append(group_with_profiles.Profiles, profilesMap[pid])
	}

	group_with_profiles.ProfileCount = len(effectiveOrder)
	group_with_profiles.Group.ProfileOrder = effectiveOrder
	routingProfiles, _ := db.listRoutingProfileInfos(group_id, group_config.ActiveRoutingProfileId)
	group_with_profiles.RoutingProfiles = routingProfiles
	return group_with_profiles, nil
}

// getGroupOverview is the non-decrypting counterpart of
// getGroupDataAndProfiles. It counts profile files and keeps the effective
// order without reading their encrypted contents.
func (db *DB) getGroupOverview(group_id int) (structs.GroupWithProfiles, error) {
	overview := structs.GroupWithProfiles{Profiles: []structs.Profile{}}
	group_config, err := db.loadGroupConfig(group_id)
	if err != nil {
		return overview, err
	}
	entries, err := os.ReadDir(db.GetGroupDirPath(group_id))
	if err != nil {
		return overview, fmt.Errorf("Error reading directory: %w", err)
	}
	order := orderedProfileIDs(group_config, profileFileIDs(entries))
	group_config.ProfileOrder = order
	overview.Group = group_config
	overview.ProfileCount = len(order)
	routingProfiles, _ := db.listRoutingProfileInfos(group_id, group_config.ActiveRoutingProfileId)
	overview.RoutingProfiles = routingProfiles
	return overview, nil
}

const (
	defaultGroupProfilesLimit = 200
	maxGroupProfilesLimit     = 1000
)

func profileFileIDs(entries []os.DirEntry) []int {
	ids := make([]int, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") || entry.Name() == "group_config.json" {
			continue
		}
		id, err := strconv.Atoi(strings.TrimSuffix(entry.Name(), ".json"))
		if err != nil {
			continue
		}
		ids = append(ids, id)
	}
	sort.Ints(ids)
	return ids
}

func orderedProfileIDs(group_config structs.Group, available []int) []int {
	present := make(map[int]bool, len(available))
	for _, pid := range available {
		present[pid] = true
	}
	ordered := make([]int, 0, len(available))
	for _, pid := range group_config.ProfileOrder {
		if present[pid] {
			ordered = append(ordered, pid)
			delete(present, pid)
		}
	}
	remaining := make([]int, 0, len(present))
	for pid := range present {
		remaining = append(remaining, pid)
	}
	sort.Ints(remaining)
	return append(ordered, remaining...)
}

// GetGroupProfiles returns one page of a group's profiles. Offset indexes the
// effective profile-ID list, not the returned (possibly shorter) profile slice.
func (db *DB) GetGroupProfiles(group_id int, offset int, limit int) (structs.GroupProfiles, error) {
	db.mu.Lock()
	defer db.mu.Unlock()

	result := structs.GroupProfiles{
		GroupID:  group_id,
		Profiles: []structs.Profile{},
	}
	group_config, err := db.loadGroupConfig(group_id)
	if err != nil {
		return result, err
	}
	entries, err := os.ReadDir(db.GetGroupDirPath(group_id))
	if err != nil {
		return result, fmt.Errorf("Error reading directory: %w", err)
	}
	order := orderedProfileIDs(group_config, profileFileIDs(entries))
	result.Total = len(order)

	if offset < 0 {
		offset = 0
	}
	if offset > result.Total {
		offset = result.Total
	}
	if limit <= 0 {
		limit = defaultGroupProfilesLimit
	}
	if limit > maxGroupProfilesLimit {
		limit = maxGroupProfilesLimit
	}
	end := offset + limit
	if end > result.Total {
		end = result.Total
	}
	result.Offset = offset
	result.Limit = limit
	for _, pid := range order[offset:end] {
		profile, err := db.getProfile(group_id, pid)
		if err != nil {
			continue
		}
		result.Profiles = append(result.Profiles, profile)
	}
	return result, nil
}

func (db *DB) DeleteGroup(id int) error {
	unlockGroup := db.lockGroup(id)
	db.mu.Lock()
	trash, err := db.deleteGroup(id)
	db.mu.Unlock()
	unlockGroup()

	if trash != "" {
		if rmErr := os.RemoveAll(trash); rmErr != nil {
			logger.Warnf("db: cannot remove deleted group %s: %v", trash, rmErr)
		}
	}
	return err
}

func (db *DB) deleteGroup(id int) (trash string, err error) {
	group_config_dir := db.GetGroupDirPath(id)
	trash = filepath.Join(db.GetGroupsDirPath(), fmt.Sprintf("%s%d-%d-%d",
		groupDeletePrefix, id, os.Getpid(), time.Now().UnixNano()))
	if err := os.Rename(group_config_dir, trash); err != nil {
		if !os.IsNotExist(err) {
			return "", fmt.Errorf("Failed to move group dir aside %w", err)
		}
		trash = ""
	}

	if db_config, err := db.loadDBConfig(); err == nil {
		var newOrder []int
		for _, gid := range db_config.GroupOrder {
			if gid != id {
				newOrder = append(newOrder, gid)
			}
		}
		db_config.GroupOrder = newOrder
		if err := db.saveDBConfig(db_config); err != nil {
			logger.Warnf("db: cannot persist group order: %v", err)
		}
	}
	return trash, nil
}

func (db *DB) AddGroup(name string, subscription_url string) (structs.GroupAdded, error) {
	var group_added structs.GroupAdded
	if subscription_url != "" {
		if err := utils.ValidateSubscriptionURL(subscription_url); err != nil {
			return group_added, err
		}
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	db_config, err := db.loadDBConfig()
	if err != nil {
		return group_added, err
	}
	db_config.LastGroupId++
	group_id := db_config.LastGroupId
	db_config.GroupOrder = append(db_config.GroupOrder, group_id)
	err = db.saveDBConfig(db_config)
	if err != nil {
		return group_added, err
	}

	group_dir_path := db.GetGroupDirPath(group_id)
	group_config_path := db.GetGroupConfigFilePath(group_id)
	err = os.RemoveAll(group_dir_path)
	if err != nil {
		return group_added, err
	}

	err = os.MkdirAll(group_dir_path, 0700)
	if err != nil {
		return group_added, err
	}

	group := structs.Group{
		Id:              group_id,
		SubscriptionUrl: subscription_url,
		Name:            name,
		SubName:         utils.SubscriptionHost(subscription_url),
		LastId:          0,
		ProfileOrder:    []int{},
	}
	if group.Name == "" {
		group.Name = group.SubName
		if group.Name == "" {
			group.Name = "Group " + strconv.Itoa(group_id)
		}
	}

	if err := db.writeEncryptedJSON(group_config_path, group); err != nil {
		return group_added, fmt.Errorf("failed to write %s: %w", group_config_path, err)
	}

	group_added = structs.GroupAdded{
		Id:              group_id,
		Name:            group.Name,
		SubscriptionUrl: subscription_url,
	}

	return group_added, nil
}

func (db *DB) ReorderProfiles(group_id int, profile_ids []int) error {
	unlock := db.lockGroup(group_id)
	defer unlock()
	db.mu.Lock()
	defer db.mu.Unlock()

	group_config, err := db.loadGroupConfig(group_id)
	if err != nil {
		return fmt.Errorf("failed to load group %d: %w", group_id, err)
	}

	group_config.ProfileOrder = profile_ids
	group_config.ProfileOrderCustom = true
	return db.saveGroupConfig(group_config)
}

func (db *DB) ReorderGroups(group_ids []int) error {
	db.mu.Lock()
	defer db.mu.Unlock()

	db_config, err := db.loadDBConfig()
	if err != nil {
		return fmt.Errorf("failed to load db config: %w", err)
	}

	db_config.GroupOrder = group_ids
	return db.saveDBConfig(db_config)
}

func (db *DB) MoveProfile(from_group_id int, to_group_id int, profile_id int) (structs.Profile, error) {
	unlock := db.lockGroups(from_group_id, to_group_id)
	defer unlock()
	db.mu.Lock()
	defer db.mu.Unlock()

	var moved structs.Profile
	if from_group_id == to_group_id {
		return moved, fmt.Errorf("source and destination groups are the same")
	}

	old_profile, err := db.getProfile(from_group_id, profile_id)
	if err != nil {
		return moved, fmt.Errorf("failed to get profile %d in group %d: %w", profile_id, from_group_id, err)
	}

	to_group, err := db.loadGroupConfig(to_group_id)
	if err != nil {
		return moved, fmt.Errorf("failed to load target group %d: %w", to_group_id, err)
	}
	to_group.LastId++
	new_id := to_group.LastId

	moved = old_profile
	moved.GroupId = to_group_id
	moved.Id = new_id

	new_path := db.GetProfileFilePath(to_group_id, new_id)
	if err := db.writeEncryptedJSON(new_path, moved); err != nil {
		return moved, fmt.Errorf("failed to write moved profile %s: %w", new_path, err)
	}
	if old_profile.Managed {
		var raw json.RawMessage
		if err := db.readEncryptedJSON(db.GetProfileXrayConfigPath(from_group_id, profile_id), &raw); err == nil {
			if err := db.saveProfileXrayConfig(to_group_id, new_id, raw); err != nil {
				return moved, fmt.Errorf("failed to move xray config: %w", err)
			}
		}
	}

	to_group.ProfileOrder = append(to_group.ProfileOrder, new_id)
	if err := db.saveGroupConfig(to_group); err != nil {
		_ = os.Remove(new_path)
		return moved, fmt.Errorf("failed to save target group %d config: %w", to_group_id, err)
	}

	old_path := db.GetProfileFilePath(from_group_id, profile_id)
	_ = os.Remove(old_path)
	db.deleteProfileXrayConfig(from_group_id, profile_id)
	if from_group, err := db.loadGroupConfig(from_group_id); err == nil {
		var newOrder []int
		for _, pid := range from_group.ProfileOrder {
			if pid != profile_id {
				newOrder = append(newOrder, pid)
			}
		}
		from_group.ProfileOrder = newOrder
		// saveGroupConfig logs write failures itself.
		_ = db.saveGroupConfig(from_group)
	}

	return moved, nil
}

func (db *DB) UpdateGroupConfig(group_id int, name string, subscription_url string, auto_update *bool, update_interval *int64) (structs.Group, error) {
	unlock := db.lockGroup(group_id)
	defer unlock()
	db.mu.Lock()
	defer db.mu.Unlock()

	group, err := db.loadGroupConfig(group_id)
	if err != nil {
		return group, fmt.Errorf("failed to load group %d: %w", group_id, err)
	}
	// Validate under the same locks as the write: a concurrent rename used to
	// be able to write back the URL it read before another client changed it.
	if subscription_url != "" && subscription_url != group.SubscriptionUrl {
		if err := utils.ValidateSubscriptionURL(subscription_url); err != nil {
			return group, err
		}
	}
	if auto_update != nil {
		group.SubAutoUpdateDisabled = !*auto_update
	}
	if update_interval != nil {
		if *update_interval < 0 {
			return group, fmt.Errorf("invalid update interval %d", *update_interval)
		}
		group.SubUpdateIntervalOverride = *update_interval
	}
	// An auto-named group still carries the last provider/host name; anything
	// else is a manual rename that a URL change must not discard.
	autoNamed := group.Name == "" || group.Name == group.SubName
	if subscription_url != "" {
		if host := utils.SubscriptionHost(subscription_url); host != "" {
			group.SubName = host
		}
		if group.SubscriptionUrl != subscription_url {
			group.SubETag = ""
			group.SubLastModified = ""
			group.SubValidatorURL = ""
		}
		group.SubscriptionUrl = subscription_url
	}
	switch {
	case name == "" || (autoNamed && name == group.Name):
		// Empty name (or an unchanged auto name) = follow the provider name.
		group.Name = group.SubName
		if group.Name == "" {
			group.Name = "Group " + strconv.Itoa(group_id)
		}
	default:
		group.Name = name
	}
	err = db.updateGroup(group)
	return group, err
}

func (db *DB) LoadGroupConfig(id int) (structs.Group, error) {
	db.mu.Lock()
	defer db.mu.Unlock()

	return db.loadGroupConfig(id)
}

func (db *DB) loadGroupConfig(id int) (structs.Group, error) {
	var group_data structs.Group
	group_conf_file := db.GetGroupConfigFilePath(id)
	if err := db.readEncryptedJSON(group_conf_file, &group_data); err != nil {
		return group_data, fmt.Errorf("Failed to load group data for %d: %w", id, err)
	}
	return group_data, nil
}

func (db *DB) saveGroupConfig(group structs.Group) error {
	group_conf_file := db.GetGroupConfigFilePath(group.Id)
	if err := db.writeEncryptedJSON(group_conf_file, group); err != nil {
		// Don't Fatal: a transient write error shouldn't kill the running VPN.
		// Surface the error to the caller so it can propagate up to the TUI.
		logger.Errorf("failed to write group config %s: %v", group_conf_file, err)
		return fmt.Errorf("failed to write group config %s: %w", group_conf_file, err)
	}
	return nil
}
