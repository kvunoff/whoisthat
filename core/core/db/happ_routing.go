package db

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"whoisthat-core/lib/happdns"
	"whoisthat-core/lib/logger"
	"whoisthat-core/structs"
)

func (db *DB) GetRoutingDir(groupID int) string {
	return filepath.Join(db.GetGroupDirPath(groupID), "routing")
}

func (db *DB) GetRoutingProfilesDir(groupID int) string {
	return filepath.Join(db.GetRoutingDir(groupID), "profiles")
}

func (db *DB) GetRoutingGeoDir(groupID int, profileID string) string {
	return filepath.Join(db.GetRoutingDir(groupID), "geo", profileID)
}

func (db *DB) GetRoutingProfileFilePath(groupID int, id string) string {
	return filepath.Join(db.GetRoutingProfilesDir(groupID), id+".json")
}

// NewGeoStagingDir creates a download directory outside the live group so a
// geo install never races the group exchange.
func (db *DB) NewGeoStagingDir(groupID int) (string, error) {
	dir := filepath.Join(db.GetGroupsDirPath(), fmt.Sprintf(".geo-staging-%d-%d", groupID, time.Now().UnixNano()))
	return dir, os.MkdirAll(dir, 0700)
}

// InstallGeoDir promotes a downloaded geo directory into the live group under
// db.mu, then updates the routing profile and prunes old versions. It returns
// found=false when the profile was deleted while downloading.
func (db *DB) InstallGeoDir(groupID int, profileID, stagingDir, destDirRel string, updatedAt int64) (structs.RoutingProfile, bool, error) {
	unlock := db.lockGroup(groupID)
	defer unlock()
	db.mu.Lock()
	defer db.mu.Unlock()

	latest, err := db.loadRoutingProfile(groupID, profileID)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			_ = os.RemoveAll(stagingDir)
			return latest, false, nil
		}
		return latest, false, err
	}

	destDirAbs := filepath.Join(db.Path, destDirRel)
	if err := os.MkdirAll(filepath.Dir(destDirAbs), 0700); err != nil {
		return latest, false, err
	}
	if err := os.Rename(stagingDir, destDirAbs); err != nil {
		return latest, false, fmt.Errorf("commit geo dir: %w", err)
	}

	latest.GeoDir = destDirRel
	latest.GeoUpdatedAt = updatedAt
	latest.State = "ready"
	latest.LastError = ""
	if err := db.saveRoutingProfile(latest); err != nil {
		_ = os.RemoveAll(destDirAbs)
		return latest, false, fmt.Errorf("save routing profile after geo update: %w", err)
	}
	pruneOldGeoDirs(db.GetRoutingGeoDir(groupID, profileID), filepath.Base(destDirRel))
	return latest, true, nil
}

func pruneOldGeoDirs(parentDir string, currentVersion string) {
	entries, err := os.ReadDir(parentDir)
	if err != nil {
		return
	}

	var versions []string
	for _, entry := range entries {
		if entry.IsDir() && entry.Name() != currentVersion && !strings.HasSuffix(entry.Name(), ".tmp") {
			versions = append(versions, entry.Name())
		}
	}

	sort.Strings(versions)
	// Keep 1 previous version for safety, delete older.
	if len(versions) > 1 {
		for _, v := range versions[:len(versions)-1] {
			_ = os.RemoveAll(filepath.Join(parentDir, v))
		}
	}
}

// dnsForProfile returns the stored DNS config, lazily decoding RawJSON for
// profiles imported before DNS support existed. A broken raw payload simply
// means "no DNS section": resolution must never fail because of it.
func dnsForProfile(p structs.RoutingProfile) *structs.HappDNSConfig {
	if p.DNS != nil {
		return p.DNS
	}
	if len(p.RawJSON) == 0 {
		return nil
	}
	cfg, _ := happdns.ParseRawJSON(p.RawJSON)
	return cfg
}

func (db *DB) saveRoutingProfile(p structs.RoutingProfile) error {
	dir := db.GetRoutingProfilesDir(p.GroupId)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("create routing profiles dir: %w", err)
	}
	path := db.GetRoutingProfileFilePath(p.GroupId, p.Id)
	return db.writeEncryptedJSON(path, p)
}

func (db *DB) SaveRoutingProfile(p structs.RoutingProfile) error {
	unlock := db.lockGroup(p.GroupId)
	defer unlock()
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.saveRoutingProfile(p)
}

func (db *DB) loadRoutingProfile(groupID int, id string) (structs.RoutingProfile, error) {
	var p structs.RoutingProfile
	path := db.GetRoutingProfileFilePath(groupID, id)
	if err := db.readEncryptedJSON(path, &p); err != nil {
		return p, err
	}
	return p, nil
}

func (db *DB) LoadRoutingProfile(groupID int, id string) (structs.RoutingProfile, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.loadRoutingProfile(groupID, id)
}

func (db *DB) listRoutingProfiles(groupID int) ([]structs.RoutingProfile, error) {
	var profiles []structs.RoutingProfile
	dir := db.GetRoutingProfilesDir(groupID)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return []structs.RoutingProfile{}, nil
		}
		return nil, fmt.Errorf("read routing profiles dir: %w", err)
	}

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		id := strings.TrimSuffix(entry.Name(), ".json")
		p, err := db.loadRoutingProfile(groupID, id)
		if err != nil {
			logger.Warnf("failed to load routing profile %s in group %d: %v", id, groupID, err)
			continue
		}
		profiles = append(profiles, p)
	}

	sort.Slice(profiles, func(i, j int) bool {
		if profiles[i].CreatedAt != profiles[j].CreatedAt {
			return profiles[i].CreatedAt < profiles[j].CreatedAt
		}
		return profiles[i].Name < profiles[j].Name
	})

	return profiles, nil
}

func (db *DB) ListRoutingProfiles(groupID int) ([]structs.RoutingProfile, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.listRoutingProfiles(groupID)
}

func (db *DB) listRoutingProfileInfos(groupID int, activeID string) ([]structs.RoutingProfileInfo, error) {
	profiles, err := db.listRoutingProfiles(groupID)
	if err != nil {
		return nil, err
	}
	var infos []structs.RoutingProfileInfo
	for _, p := range profiles {
		dns := dnsForProfile(p)
		info := structs.RoutingProfileInfo{
			Id:             p.Id,
			Name:           p.Name,
			State:          p.State,
			LastError:      p.LastError,
			Active:         p.Id == activeID,
			RulesCount:     len(p.Rules),
			GlobalProxy:    p.GlobalProxy,
			DomainStrategy: p.DomainStrategy,
			LastUpdated:    p.LastUpdated,
			GeoUpdatedAt:   p.GeoUpdatedAt,
		}
		if dns != nil {
			info.FakeDNSEnabled = dns.FakeDNSEnabled
			info.RemoteDNS = happdns.RemoteLabel(dns)
			info.DomesticDNS = happdns.DomesticLabel(dns)
		}
		infos = append(infos, info)
	}
	return infos, nil
}

func (db *DB) ListRoutingProfileInfos(groupID int, activeID string) ([]structs.RoutingProfileInfo, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.listRoutingProfileInfos(groupID, activeID)
}

// ResolveGroupGeoDir returns an absolute geo asset directory for a group, or
// "" when the group uses the global assets. JSON subscriptions get their custom
// geosite from the accompanying Happ routing profile even when that profile is
// not selected as the active routing source.
func (db *DB) ResolveGroupGeoDir(groupID int) (string, error) {
	db.mu.Lock()
	defer db.mu.Unlock()

	group, err := db.loadGroupConfig(groupID)
	if err != nil {
		return "", err
	}

	check := func(p structs.RoutingProfile) string {
		if p.GeoDir == "" {
			return ""
		}
		abs := filepath.Join(db.Path, p.GeoDir)
		if _, err := os.Stat(filepath.Join(abs, "geoip.dat")); err != nil {
			return ""
		}
		if _, err := os.Stat(filepath.Join(abs, "geosite.dat")); err != nil {
			return ""
		}
		return abs
	}

	if group.ActiveRoutingProfileId != "" {
		if p, err := db.loadRoutingProfile(groupID, group.ActiveRoutingProfileId); err == nil {
			if dir := check(p); dir != "" {
				return dir, nil
			}
		}
	}

	profiles, err := db.listRoutingProfiles(groupID)
	if err != nil {
		return "", err
	}
	for _, p := range profiles {
		if dir := check(p); dir != "" {
			return dir, nil
		}
	}
	return "", nil
}

func (db *DB) findRoutingProfileByName(groupID int, name string) (structs.RoutingProfile, error) {
	profiles, err := db.listRoutingProfiles(groupID)
	if err != nil {
		return structs.RoutingProfile{}, err
	}
	// Exact match first
	for _, p := range profiles {
		if p.Name == name {
			return p, nil
		}
	}
	// Case-insensitive match fallback
	for _, p := range profiles {
		if strings.EqualFold(p.Name, name) {
			return p, nil
		}
	}
	return structs.RoutingProfile{}, os.ErrNotExist
}

func (db *DB) FindRoutingProfileByName(groupID int, name string) (structs.RoutingProfile, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.findRoutingProfileByName(groupID, name)
}

func (db *DB) deleteRoutingProfile(groupID int, id string) error {
	filePath := db.GetRoutingProfileFilePath(groupID, id)
	_ = os.Remove(filePath)

	geoDir := db.GetRoutingGeoDir(groupID, id)
	_ = os.RemoveAll(geoDir)

	group, err := db.loadGroupConfig(groupID)
	if err == nil {
		changed := false
		if group.ActiveRoutingProfileId == id {
			group.ActiveRoutingProfileId = ""
			changed = true
		}
		if group.PendingActiveRoutingProfileId == id {
			group.PendingActiveRoutingProfileId = ""
			changed = true
		}
		if changed {
			if err := db.updateGroup(group); err != nil {
				logger.Warnf("db: group %d: cannot clear active routing profile: %v", groupID, err)
			}
		}
	}
	return nil
}

func (db *DB) DeleteRoutingProfile(groupID int, id string) error {
	unlock := db.lockGroup(groupID)
	defer unlock()
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.deleteRoutingProfile(groupID, id)
}

func (db *DB) setActiveRoutingProfile(groupID int, id string) error {
	group, err := db.loadGroupConfig(groupID)
	if err != nil {
		return fmt.Errorf("load group %d: %w", groupID, err)
	}

	if id != "" {
		p, err := db.loadRoutingProfile(groupID, id)
		if err != nil {
			return fmt.Errorf("load routing profile %s: %w", id, err)
		}
		if p.GroupId != groupID {
			return fmt.Errorf("routing profile %s does not belong to group %d", id, groupID)
		}
		if len(p.Rules) == 0 {
			return errors.New("cannot activate routing profile with no rules")
		}
		if p.GeoDir != "" {
			absGeoDir := filepath.Join(db.Path, p.GeoDir)
			if _, err := os.Stat(filepath.Join(absGeoDir, "geoip.dat")); err != nil {
				return fmt.Errorf("geoip.dat missing in %s: %w", absGeoDir, err)
			}
			if _, err := os.Stat(filepath.Join(absGeoDir, "geosite.dat")); err != nil {
				return fmt.Errorf("geosite.dat missing in %s: %w", absGeoDir, err)
			}
		}
	}

	group.ActiveRoutingProfileId = id
	group.PendingActiveRoutingProfileId = ""
	return db.updateGroup(group)
}

func (db *DB) SetActiveRoutingProfile(groupID int, id string) error {
	unlock := db.lockGroup(groupID)
	defer unlock()
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.setActiveRoutingProfile(groupID, id)
}

func (db *DB) setGroupRoutingMode(groupID int, mode string) error {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode != "auto" && mode != "manual" && mode != "subscription" {
		return fmt.Errorf("invalid routing mode %q: must be auto, manual, or subscription", mode)
	}

	group, err := db.loadGroupConfig(groupID)
	if err != nil {
		return fmt.Errorf("load group %d: %w", groupID, err)
	}

	group.RoutingMode = mode
	return db.updateGroup(group)
}

func (db *DB) SetGroupRoutingMode(groupID int, mode string) error {
	unlock := db.lockGroup(groupID)
	defer unlock()
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.setGroupRoutingMode(groupID, mode)
}

func (db *DB) resolveRouting(groupID int) (structs.RoutingSelection, error) {
	if groupID == 0 {
		cfg, err := db.loadRouting()
		return structs.RoutingSelection{
			Config: cfg,
			Source: "manual",
		}, err
	}

	group, err := db.loadGroupConfig(groupID)
	if err != nil {
		logger.Warnf("resolveRouting: failed to load group %d: %v, falling back to manual", groupID, err)
		cfg, _ := db.loadRouting()
		return structs.RoutingSelection{
			Config: cfg,
			Source: "manual",
		}, nil
	}

	mode := group.RoutingMode
	if mode == "" {
		mode = "auto"
	}

	if mode == "manual" {
		cfg, _, err := db.loadEffectiveManualRouting(groupID)
		return structs.RoutingSelection{
			Config: cfg,
			Source: "manual",
		}, err
	}

	// For auto and subscription modes, inspect active profile
	if group.ActiveRoutingProfileId != "" {
		p, err := db.loadRoutingProfile(groupID, group.ActiveRoutingProfileId)
		if err == nil && p.GroupId == groupID && len(p.Rules) > 0 {
			absGeoDir := ""
			geoOK := true
			if p.GeoDir != "" {
				absGeoDir = filepath.Join(db.Path, p.GeoDir)
				if _, err := os.Stat(filepath.Join(absGeoDir, "geoip.dat")); err != nil {
					geoOK = false
				}
				if _, err := os.Stat(filepath.Join(absGeoDir, "geosite.dat")); err != nil {
					geoOK = false
				}
			}

			if geoOK {
				return structs.RoutingSelection{
					Config: structs.RoutingConfig{
						DomainStrategy: p.DomainStrategy,
						Rules:          p.Rules,
						DNS:            dnsForProfile(p),
					},
					Source:      "happ",
					ProfileId:   p.Id,
					GeoDir:      absGeoDir,
					GlobalProxy: p.GlobalProxy,
				}, nil
			} else {
				logger.Warnf("resolveRouting: profile %s geo assets missing in %s", p.Id, absGeoDir)
			}
		} else if err != nil {
			logger.Warnf("resolveRouting: failed to load active profile %s: %v", group.ActiveRoutingProfileId, err)
		}
	}

	// Fallback when active Happ profile is not available or not ready
	if mode == "auto" {
		cfg, _, err := db.loadEffectiveManualRouting(groupID)
		return structs.RoutingSelection{
			Config: cfg,
			Source: "manual",
		}, err
	}

	// Strict subscription mode: manual rules must not be applied; apply LAN-only rule
	return structs.RoutingSelection{
		Config: structs.RoutingConfig{
			DomainStrategy: "IPIfNonMatch",
			Rules: []structs.RoutingRule{
				{
					Type:        "field",
					IP:          structs.LANRuleIP,
					OutboundTag: "direct",
					Enabled:     true,
				},
			},
		},
		Source:      "happ",
		GlobalProxy: true,
	}, nil
}

func (db *DB) ResolveRouting(groupID int) (structs.RoutingSelection, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.resolveRouting(groupID)
}
