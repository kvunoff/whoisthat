package db

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"whoisthat-core/lib/logger"
	"whoisthat-core/structs"
)

// GroupImport streams profiles into a staging directory while holding the
// group writer lock but not db.mu. Callers must Finish or Abort exactly once.
type GroupImport struct {
	db                *DB
	groupID           int
	group             structs.Group
	state             *mergeState
	staging           string
	profiles          []structs.Profile
	order             []int
	pendingKept       *structs.Profile
	unlockGroup       func()
	unlockMaintenance func()
	finished          bool
}

func (db *DB) BeginGroupImport(groupID int, keepProfileID int) (*GroupImport, error) {
	unlockMaintenance := db.lockMaintenance()
	unlockGroup := db.lockGroup(groupID)

	db.mu.Lock()
	group, err := db.getGroupDataAndProfiles(groupID)
	db.mu.Unlock()
	if err != nil {
		unlockGroup()
		unlockMaintenance()
		return nil, fmt.Errorf("error getting group: %w", err)
	}

	imp := &GroupImport{
		db:                db,
		groupID:           groupID,
		group:             group.Group,
		state:             newMergeState(group.Group, group.Profiles),
		unlockGroup:       unlockGroup,
		unlockMaintenance: unlockMaintenance,
	}
	imp.group.ProfileOrder = nil

	staging, err := db.newGroupStaging(groupID)
	if err != nil {
		imp.release()
		return nil, fmt.Errorf("create group staging: %w", err)
	}
	imp.staging = staging

	if keepProfileID != 0 {
		if kept, ok := imp.state.byID[keepProfileID]; ok {
			if kept.Managed {
				raw, _ := db.readProfileXrayConfigLocked(groupID, keepProfileID)
				if len(raw) == 0 {
					imp.pendingKept = &kept
				} else if err := imp.addKept(kept, raw); err != nil {
					imp.Abort()
					return nil, err
				}
			} else if err := imp.addKept(kept, nil); err != nil {
				imp.Abort()
				return nil, err
			}
		}
	}

	return imp, nil
}

func (db *DB) readProfileXrayConfigLocked(groupID, profileID int) ([]byte, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	raw, err := db.readProfileXrayConfig(groupID, profileID)
	return raw, err
}

func (imp *GroupImport) addKept(kept structs.Profile, raw []byte) error {
	if err := imp.db.writeProfileToDir(imp.staging, kept, raw); err != nil {
		return fmt.Errorf("failed to write kept profile %d: %w", kept.Id, err)
	}
	imp.state.keep(kept)
	imp.profiles = append(imp.profiles, kept)
	imp.order = append(imp.order, kept.Id)
	return nil
}

// Add writes one streamed profile. It returns false when the entry duplicates
// a kept profile and was skipped.
func (imp *GroupImport) Add(data structs.DBAddProfileData) (structs.Profile, bool, error) {
	if imp.finished {
		return structs.Profile{}, false, fmt.Errorf("group import is already closed")
	}
	if imp.pendingKept != nil && data.Managed && data.ProviderKey == imp.pendingKept.ProviderKey && len(data.Config) > 0 {
		kept := *imp.pendingKept
		imp.pendingKept = nil
		if err := imp.addKept(kept, data.Config); err != nil {
			return structs.Profile{}, false, err
		}
		return kept, true, nil
	}
	if imp.state.skip(data) {
		return structs.Profile{}, false, nil
	}

	profile := imp.state.assign(data)
	var raw []byte
	if profile.Managed {
		raw = data.Config
	}
	if err := imp.db.writeProfileToDir(imp.staging, profile, raw); err != nil {
		return structs.Profile{}, false, fmt.Errorf("failed to write profile %d: %w", profile.Id, err)
	}
	imp.profiles = append(imp.profiles, profile)
	imp.order = append(imp.order, profile.Id)
	return profile, true, nil
}

func (imp *GroupImport) Profiles() []structs.Profile {
	return imp.profiles
}

func (imp *GroupImport) Count() int {
	return len(imp.profiles)
}

// Finish commits the staged group. The staging data is synced before db.mu is
// taken, so the lock only covers routing links, the exchange and the parent
// fsync.
func (imp *GroupImport) Finish() ([]structs.Profile, error) {
	if imp.finished {
		return nil, fmt.Errorf("group import is already closed")
	}
	if imp.pendingKept != nil {
		logger.Warnf("db: kept managed profile %d has no xray config; dropping it", imp.pendingKept.Id)
		imp.pendingKept = nil
	}

	imp.group.LastId = imp.state.lastID
	imp.group.ProfileOrder = imp.order
	if err := imp.db.writeEncryptedJSONNoSync(filepath.Join(imp.staging, "group_config.json"), imp.group); err != nil {
		imp.Abort()
		return nil, fmt.Errorf("failed to write group config: %w", err)
	}
	if err := syncfs(imp.staging); err != nil {
		imp.Abort()
		return nil, fmt.Errorf("sync staging: %w", err)
	}

	imp.db.mu.Lock()
	if err := linkOrCopyTree(filepath.Join(imp.db.GetGroupDirPath(imp.groupID), "routing"), filepath.Join(imp.staging, "routing")); err != nil {
		imp.db.mu.Unlock()
		imp.Abort()
		return nil, fmt.Errorf("failed to link routing: %w", err)
	}
	cleanup, err := commitGroupStaging(imp.db.GetGroupsDirPath(), imp.db.GetGroupDirPath(imp.groupID), imp.staging)
	imp.db.mu.Unlock()
	if err != nil {
		if errors.Is(err, errRecoveryRequired) {
			imp.finished = true
			imp.release()
		} else {
			imp.Abort()
		}
		return nil, err
	}

	imp.finished = true
	imp.release()
	if cleanup != "" {
		if rmErr := os.RemoveAll(cleanup); rmErr != nil {
			logger.Warnf("db: cannot remove old group %s: %v", cleanup, rmErr)
		}
	}
	return imp.profiles, nil
}

// Abort removes staging and releases the locks. It is idempotent.
func (imp *GroupImport) Abort() {
	if imp.finished {
		return
	}
	imp.finished = true
	if imp.staging != "" {
		imp.db.removeStagingPath(imp.staging)
	}
	imp.release()
}

func (imp *GroupImport) release() {
	if imp.unlockGroup != nil {
		imp.unlockGroup()
		imp.unlockGroup = nil
	}
	if imp.unlockMaintenance != nil {
		imp.unlockMaintenance()
		imp.unlockMaintenance = nil
	}
}
