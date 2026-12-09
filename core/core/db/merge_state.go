package db

import (
	"strings"

	"whoisthat-core/structs"
)

// mergeState assigns stable profile ids during a refresh. The same rules are
// used by the whole-body and streaming import paths.
type mergeState struct {
	byID    map[int]structs.Profile
	byURI   map[string][]int
	byKey   map[string][]int
	lastID  int
	usedIDs map[int]bool
	nextID  map[string]int
	nextKey map[string]int
	keepID  int
	keepURI string
	keepKey string
}

func newMergeState(group structs.Group, profiles []structs.Profile) *mergeState {
	m := &mergeState{
		byID:    make(map[int]structs.Profile, len(profiles)),
		byURI:   make(map[string][]int, len(profiles)),
		byKey:   make(map[string][]int, len(profiles)),
		lastID:  group.LastId,
		usedIDs: make(map[int]bool, len(profiles)+1),
		nextID:  make(map[string]int, len(profiles)),
		nextKey: make(map[string]int, len(profiles)),
	}
	for _, p := range profiles {
		m.byID[p.Id] = p
		if p.Managed {
			m.byKey[p.ProviderKey] = append(m.byKey[p.ProviderKey], p.Id)
		} else {
			uri := normalizeProfileURI(p.Uri)
			m.byURI[uri] = append(m.byURI[uri], p.Id)
		}
		if p.Id > m.lastID {
			m.lastID = p.Id
		}
	}
	return m
}

func (m *mergeState) keep(profile structs.Profile) {
	m.keepID = profile.Id
	m.usedIDs[profile.Id] = true
	if profile.Managed {
		m.keepKey = profile.ProviderKey
	} else {
		m.keepURI = normalizeProfileURI(profile.Uri)
	}
}

// skip reports a subscription entry that duplicates the kept profile.
func (m *mergeState) skip(data structs.DBAddProfileData) bool {
	if m.keepID == 0 {
		return false
	}
	if data.Managed && m.keepKey != "" && data.ProviderKey == m.keepKey {
		return true
	}
	return !data.Managed && m.keepKey == "" && normalizeProfileURI(data.Uri) == m.keepURI
}

func (m *mergeState) assign(data structs.DBAddProfileData) structs.Profile {
	id := 0
	if data.Managed {
		for id == 0 {
			candidates := m.byKey[data.ProviderKey]
			idx := m.nextKey[data.ProviderKey]
			if idx >= len(candidates) {
				break
			}
			m.nextKey[data.ProviderKey] = idx + 1
			if !m.usedIDs[candidates[idx]] {
				id = candidates[idx]
			}
		}
	} else {
		uriKey := normalizeProfileURI(data.Uri)
		for id == 0 {
			candidates := m.byURI[uriKey]
			idx := m.nextID[uriKey]
			if idx >= len(candidates) {
				break
			}
			m.nextID[uriKey] = idx + 1
			if !m.usedIDs[candidates[idx]] {
				id = candidates[idx]
			}
		}
	}
	if id == 0 {
		m.lastID++
		id = m.lastID
	}
	m.usedIDs[id] = true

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
	if old, ok := m.byID[id]; ok && sameProfileIdentity(old, data) {
		profile.TestResult = old.TestResult
		profile.TestedAt = old.TestedAt
		profile.LossPct = old.LossPct
		profile.JitterMs = old.JitterMs
	}
	return profile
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
