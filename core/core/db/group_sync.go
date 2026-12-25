package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"whoisthat-core/lib/logger"
	"whoisthat-core/structs"
)

// UpdateGroupAndProfiles replaces a subscription group as one atomic swap: the
// new profiles, xray configs and group config are written to a staging
// directory, synced once, exchanged with the live directory and only then
// cleaned up.
func (db *DB) UpdateGroupAndProfiles(group_id int, profiles []structs.DBAddProfileData, keep_profile_id int) ([]structs.Profile, error) {
	unlockMaintenance := db.lockMaintenance()
	unlockGroup := db.lockGroup(group_id)
	db.mu.Lock()
	profiles_added, cleanup, err := db.updateGroupAndProfilesLocked(group_id, profiles, keep_profile_id)
	db.mu.Unlock()
	unlockGroup()

	if cleanup != "" {
		if rmErr := os.RemoveAll(cleanup); rmErr != nil {
			logger.Warnf("db: cannot remove old group %s: %v", cleanup, rmErr)
		}
	}
	unlockMaintenance()
	return profiles_added, err
}

func (db *DB) updateGroupAndProfilesLocked(group_id int, profiles []structs.DBAddProfileData, keep_profile_id int) (profiles_added []structs.Profile, cleanup string, err error) {
	group, err := db.getGroupDataAndProfiles(group_id)
	if err != nil {
		return nil, "", fmt.Errorf("error getting group: %w", err)
	}
	group_config := group.Group
	state := newMergeState(group_config, group.Profiles)

	newConfigByKey := make(map[string]json.RawMessage, len(profiles))
	for _, data := range profiles {
		if data.Managed && len(data.Config) > 0 {
			if _, ok := newConfigByKey[data.ProviderKey]; !ok {
				newConfigByKey[data.ProviderKey] = data.Config
			}
		}
	}

	var keptProfile structs.Profile
	var keptRaw json.RawMessage
	haveKept := false
	if keep_profile_id != 0 {
		if kept, ok := state.byID[keep_profile_id]; ok {
			if kept.Managed {
				keptRaw, _ = db.readProfileXrayConfig(group_id, keep_profile_id)
				if len(keptRaw) == 0 {
					keptRaw = newConfigByKey[kept.ProviderKey]
				}
				if len(keptRaw) == 0 {
					logger.Warnf("db: kept managed profile %d has no xray config; dropping it", keep_profile_id)
					keep_profile_id = 0
				}
			}
			if keep_profile_id != 0 {
				keptProfile = kept
				state.keep(kept)
				haveKept = true
			}
		}
	}

	staging, err := db.newGroupStaging(group_id)
	if err != nil {
		return nil, "", fmt.Errorf("create group staging: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			db.removeStagingPath(staging)
		}
	}()

	oldOrder := append([]int(nil), group_config.ProfileOrder...)
	customOrder := group_config.ProfileOrderCustom
	byID := make(map[int]structs.Profile, len(profiles)+1)
	providerOrder := make([]int, 0, len(profiles)+1)
	keptPlaced := false
	if haveKept {
		if err := db.writeProfileToDir(staging, keptProfile, keptRaw); err != nil {
			return nil, "", fmt.Errorf("failed to write kept profile %d: %w", keptProfile.Id, err)
		}
		byID[keptProfile.Id] = keptProfile
	}

	for _, data := range profiles {
		if state.skip(data) {
			if haveKept && !keptPlaced {
				providerOrder = append(providerOrder, keptProfile.Id)
				keptPlaced = true
			}
			continue
		}
		profile := state.assign(data)
		var raw json.RawMessage
		if profile.Managed {
			raw = data.Config
		}
		if err := db.writeProfileToDir(staging, profile, raw); err != nil {
			return nil, "", fmt.Errorf("failed to write profile %d: %w", profile.Id, err)
		}
		byID[profile.Id] = profile
		providerOrder = append(providerOrder, profile.Id)
	}
	missingKeptID := 0
	if haveKept && !keptPlaced {
		missingKeptID = keptProfile.Id
	}

	newOrder := resolveProfileOrder(oldOrder, customOrder, providerOrder, missingKeptID)
	profiles_added = make([]structs.Profile, 0, len(newOrder))
	for _, id := range newOrder {
		if profile, ok := byID[id]; ok {
			profiles_added = append(profiles_added, profile)
		}
	}

	group_config.LastId = state.lastID
	group_config.ProfileOrder = newOrder
	if err := db.writeEncryptedJSONNoSync(filepath.Join(staging, "group_config.json"), group_config); err != nil {
		return profiles_added, "", fmt.Errorf("failed to write group config: %w", err)
	}

	if err := linkOrCopyTree(filepath.Join(db.GetGroupDirPath(group_id), "routing"), filepath.Join(staging, "routing")); err != nil {
		return profiles_added, "", fmt.Errorf("failed to link routing: %w", err)
	}

	cleanup, err = commitGroupStaging(db.GetGroupsDirPath(), db.GetGroupDirPath(group_id), staging)
	if err != nil {
		if errors.Is(err, errRecoveryRequired) {
			committed = true
		}
		return profiles_added, "", err
	}
	committed = true
	return profiles_added, cleanup, nil
}

func (db *DB) newGroupStaging(groupID int) (string, error) {
	return newGroupStagingDir(db.GetGroupsDirPath(), groupID)
}

func (db *DB) readProfileXrayConfig(groupID, profileID int) (json.RawMessage, error) {
	var raw json.RawMessage
	err := db.readEncryptedJSON(db.GetProfileXrayConfigPath(groupID, profileID), &raw)
	return raw, err
}

func (db *DB) writeProfileToDir(dir string, p structs.Profile, raw json.RawMessage) error {
	if err := db.writeEncryptedJSONNoSync(filepath.Join(dir, fmt.Sprintf("%d.json", p.Id)), p); err != nil {
		return err
	}
	if p.Managed {
		if len(raw) == 0 {
			return fmt.Errorf("managed profile %d has no xray config", p.Id)
		}
		if err := db.writeEncryptedJSONNoSync(filepath.Join(dir, "xray", fmt.Sprintf("%d.json", p.Id)), raw); err != nil {
			return err
		}
	}
	return nil
}
