package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"whoisthat-core/lib/logger"
	"whoisthat-core/structs"
)

// UpdateGroupAndProfiles replaces a subscription group as one atomic swap: the
// new profiles, xray configs and group config are written to a staging
// directory, synced once, exchanged with the live directory and only then
// cleaned up.
func (db *DB) UpdateGroupAndProfiles(group_id int, profiles []structs.DBAddProfileData, keep_profile_id int) ([]structs.Profile, error) {
	db.mu.Lock()
	profiles_added, cleanup, err := db.updateGroupAndProfilesLocked(group_id, profiles, keep_profile_id)
	db.mu.Unlock()

	if cleanup != "" {
		if rmErr := os.RemoveAll(cleanup); rmErr != nil {
			logger.Warnf("db: cannot remove old group %s: %v", cleanup, rmErr)
		}
	}
	return profiles_added, err
}

func (db *DB) updateGroupAndProfilesLocked(group_id int, profiles []structs.DBAddProfileData, keep_profile_id int) (profiles_added []structs.Profile, cleanup string, err error) {
	group, err := db.getGroupDataAndProfiles(group_id)
	if err != nil {
		return nil, "", fmt.Errorf("error getting group: %w", err)
	}
	group_config := group.Group

	profiles_added = []structs.Profile{}
	byID := make(map[int]structs.Profile, len(group.Profiles))
	// byURI keeps every known id per URI in ProfileOrder, so duplicate URIs
	// inside one subscription get a stable id per occurrence instead of a new
	// id on every refresh. JSON-subscription profiles have no URI and are
	// matched by ProviderKey instead.
	byURI := make(map[string][]int, len(group.Profiles))
	byKey := make(map[string][]int, len(group.Profiles))
	newConfigByKey := make(map[string]json.RawMessage, len(profiles))
	lastID := group_config.LastId
	for _, p := range group.Profiles {
		byID[p.Id] = p
		if p.Managed {
			byKey[p.ProviderKey] = append(byKey[p.ProviderKey], p.Id)
		} else {
			uri := normalizeProfileURI(p.Uri)
			byURI[uri] = append(byURI[uri], p.Id)
		}
		if p.Id > lastID {
			lastID = p.Id
		}
	}
	for _, data := range profiles {
		if data.Managed && len(data.Config) > 0 {
			if _, ok := newConfigByKey[data.ProviderKey]; !ok {
				newConfigByKey[data.ProviderKey] = data.Config
			}
		}
	}

	keepURI := ""
	keepKey := ""
	var keptProfile structs.Profile
	var keptRaw json.RawMessage
	haveKept := false
	if keep_profile_id != 0 {
		if kept, ok := byID[keep_profile_id]; ok {
			if kept.Managed {
				keepKey = kept.ProviderKey
				keptRaw, _ = db.readProfileXrayConfig(group_id, keep_profile_id)
				if len(keptRaw) == 0 {
					keptRaw = newConfigByKey[keepKey]
				}
				if len(keptRaw) == 0 {
					logger.Warnf("db: kept managed profile %d has no xray config; dropping it", keep_profile_id)
					keep_profile_id = 0
				}
			} else {
				keepURI = normalizeProfileURI(kept.Uri)
			}
			if keep_profile_id != 0 {
				keptProfile = kept
				haveKept = true
			}
		} else {
			keep_profile_id = 0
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

	usedIDs := make(map[int]bool, len(profiles)+1)
	newOrder := make([]int, 0, len(profiles)+1)
	if haveKept {
		if err := db.writeProfileToDir(staging, keptProfile, keptRaw); err != nil {
			return profiles_added, "", fmt.Errorf("failed to write kept profile %d: %w", keptProfile.Id, err)
		}
		profiles_added = append(profiles_added, keptProfile)
		usedIDs[keptProfile.Id] = true
		newOrder = append(newOrder, keptProfile.Id)
	}

	// nextID indexes into byURI/byKey: occurrences of the same identity in the
	// new subscription consume old ids in order, so the n-th duplicate keeps
	// the n-th old id across refreshes.
	nextID := make(map[string]int, len(profiles))
	nextKey := make(map[string]int, len(profiles))
	for _, data := range profiles {
		if keep_profile_id != 0 {
			if data.Managed && keepKey != "" && data.ProviderKey == keepKey {
				continue
			}
			if !data.Managed && keepKey == "" && normalizeProfileURI(data.Uri) == keepURI {
				continue
			}
		}

		id := 0
		if data.Managed {
			for id == 0 {
				candidates := byKey[data.ProviderKey]
				idx := nextKey[data.ProviderKey]
				if idx >= len(candidates) {
					break
				}
				nextKey[data.ProviderKey] = idx + 1
				if !usedIDs[candidates[idx]] {
					id = candidates[idx]
				}
			}
		} else {
			uriKey := normalizeProfileURI(data.Uri)
			for id == 0 {
				candidates := byURI[uriKey]
				idx := nextID[uriKey]
				if idx >= len(candidates) {
					break
				}
				nextID[uriKey] = idx + 1
				if !usedIDs[candidates[idx]] {
					id = candidates[idx]
				}
			}
		}
		if id == 0 {
			lastID++
			id = lastID
		}
		usedIDs[id] = true

		profile := structs.Profile{
			Id:          id,
			GroupId:     data.GroupId,
			NanoID:      data.NanoID,
			Name:        data.Name,
			Protocol:    data.Protocol,
			Uri:         data.Uri,
			Host:        data.Host,
			Address:     data.Address,
			Port:        data.Port,
			Managed:     data.Managed && len(data.Config) > 0,
			ProviderKey: data.ProviderKey,
		}
		// Keep latency results when the same identity is still present.
		if old, ok := byID[id]; ok && sameProfileIdentity(old, data) {
			profile.TestResult = old.TestResult
			profile.TestedAt = old.TestedAt
			profile.LossPct = old.LossPct
			profile.JitterMs = old.JitterMs
		}

		var raw json.RawMessage
		if profile.Managed {
			raw = data.Config
		}
		if err := db.writeProfileToDir(staging, profile, raw); err != nil {
			return profiles_added, "", fmt.Errorf("failed to write profile %d: %w", id, err)
		}
		newOrder = append(newOrder, id)
		profiles_added = append(profiles_added, profile)
	}

	group_config.LastId = lastID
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

func normalizeProfileURI(uri string) string {
	return strings.TrimSpace(uri)
}

func sameProfileIdentity(old structs.Profile, data structs.DBAddProfileData) bool {
	if old.Managed != data.Managed {
		return false
	}
	if data.Managed {
		return old.ProviderKey == data.ProviderKey
	}
	return normalizeProfileURI(old.Uri) == normalizeProfileURI(data.Uri)
}
