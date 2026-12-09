package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"whoisthat-core/lib/logger"
	"whoisthat-core/structs"
)

// AddProfilesBulk appends many profiles to a group with one staging directory
// and one swap instead of rewriting group_config.json per profile. It is used
// for manual imports above a small threshold; single adds keep the per-file
// path.
func (db *DB) AddProfilesBulk(profiles []structs.DBAddProfileData) ([]structs.Profile, error) {
	if len(profiles) == 0 {
		return nil, nil
	}
	groupID := profiles[0].GroupId

	unlockMaintenance := db.lockMaintenance()
	unlockGroup := db.lockGroup(groupID)
	db.mu.Lock()
	added, cleanup, err := db.addProfilesBulkLocked(groupID, profiles)
	db.mu.Unlock()
	unlockGroup()

	if cleanup != "" {
		if rmErr := os.RemoveAll(cleanup); rmErr != nil {
			logger.Warnf("db: cannot remove old group %s: %v", cleanup, rmErr)
		}
	}
	unlockMaintenance()
	return added, err
}

func (db *DB) addProfilesBulkLocked(groupID int, profiles []structs.DBAddProfileData) (added []structs.Profile, cleanup string, err error) {
	group, err := db.loadGroupConfig(groupID)
	if err != nil {
		return nil, "", fmt.Errorf("load group %d: %w", groupID, err)
	}

	staging, err := db.newGroupStaging(groupID)
	if err != nil {
		return nil, "", fmt.Errorf("create group staging: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			db.removeStagingPath(staging)
		}
	}()

	lastID := group.LastId
	groupDir := db.GetGroupDirPath(groupID)
	entries, err := os.ReadDir(groupDir)
	if err != nil {
		return nil, "", fmt.Errorf("read group dir: %w", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == "group_config.json" {
			continue
		}
		src := filepath.Join(groupDir, name)
		dst := filepath.Join(staging, name)
		if entry.IsDir() {
			if name == "xray" || name == "routing" {
				if err := linkOrCopyTree(src, dst); err != nil {
					return nil, "", fmt.Errorf("link %s: %w", name, err)
				}
			}
			continue
		}
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		if err := linkOrCopyFile(src, dst); err != nil {
			return nil, "", fmt.Errorf("link profile %s: %w", name, err)
		}
		if id, ok := profileIDFromName(name); ok && id > lastID {
			lastID = id
		}
	}

	order := append([]int(nil), group.ProfileOrder...)
	newProfiles := make([]structs.Profile, 0, len(profiles))
	for _, data := range profiles {
		lastID++
		profile := structs.Profile{
			Id:          lastID,
			GroupId:     groupID,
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
		var raw json.RawMessage
		if profile.Managed {
			raw = data.Config
		}
		if err := db.writeProfileToDir(staging, profile, raw); err != nil {
			return nil, "", fmt.Errorf("write profile %d: %w", profile.Id, err)
		}
		order = append(order, profile.Id)
		newProfiles = append(newProfiles, profile)
	}

	group.LastId = lastID
	group.ProfileOrder = order
	if err := db.writeEncryptedJSONNoSync(filepath.Join(staging, "group_config.json"), group); err != nil {
		return nil, "", fmt.Errorf("write group config: %w", err)
	}

	cleanup, err = commitGroupStaging(db.GetGroupsDirPath(), groupDir, staging)
	if err != nil {
		if errors.Is(err, errRecoveryRequired) {
			committed = true
		}
		return nil, "", err
	}
	committed = true
	return newProfiles, cleanup, nil
}

func profileIDFromName(name string) (int, bool) {
	idPart, ok := strings.CutSuffix(name, ".json")
	if !ok {
		return 0, false
	}
	id, err := strconv.Atoi(idPart)
	if err != nil {
		return 0, false
	}
	return id, true
}
