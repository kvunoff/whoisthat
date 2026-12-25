package db

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"

	"whoisthat-core/structs"
)

func TestUpdateGroupAndProfilesLeavesNoStaging(t *testing.T) {
	db := newTestDB(t)
	if err := db.SaveGroup(structs.Group{Id: 1, Name: "g"}); err != nil {
		t.Fatalf("SaveGroup: %v", err)
	}

	added, err := db.UpdateGroupAndProfiles(1, []structs.DBAddProfileData{
		{Uri: "vless://a@example.com:443", GroupId: 1, Name: "a"},
		{Uri: "vless://b@example.com:443", GroupId: 1, Name: "b"},
	}, 0)
	if err != nil {
		t.Fatalf("UpdateGroupAndProfiles: %v", err)
	}
	if len(added) != 2 {
		t.Fatalf("added %d profiles, want 2", len(added))
	}

	entries, err := os.ReadDir(db.GetGroupsDirPath())
	if err != nil {
		t.Fatalf("read groups dir: %v", err)
	}
	for _, entry := range entries {
		if isStagingName(entry.Name()) {
			t.Errorf("staging dir left behind: %s", entry.Name())
		}
	}

	group, err := db.GetGroupDataAndProfiles(1)
	if err != nil {
		t.Fatalf("GetGroupDataAndProfiles: %v", err)
	}
	if len(group.Profiles) != 2 {
		t.Fatalf("live group has %d profiles, want 2", len(group.Profiles))
	}
	if len(group.Group.ProfileOrder) != 2 {
		t.Fatalf("order has %d ids, want 2", len(group.Group.ProfileOrder))
	}
}

func TestUpdateGroupAndProfilesKeepsManagedXray(t *testing.T) {
	db := newTestDB(t)
	if err := db.SaveGroup(structs.Group{Id: 1, Name: "g"}); err != nil {
		t.Fatalf("SaveGroup: %v", err)
	}

	raw := json.RawMessage(`{"outbounds":[{"protocol":"vless"}]}`)
	first, err := db.UpdateGroupAndProfiles(1, []structs.DBAddProfileData{
		{GroupId: 1, Name: "keep", Managed: true, ProviderKey: "keep", Config: raw},
		{GroupId: 1, Name: "other", Managed: true, ProviderKey: "other", Config: raw},
	}, 0)
	if err != nil {
		t.Fatalf("first update: %v", err)
	}
	keepID := first[0].Id

	second, err := db.UpdateGroupAndProfiles(1, []structs.DBAddProfileData{
		{GroupId: 1, Name: "other", Managed: true, ProviderKey: "other", Config: raw},
	}, keepID)
	if err != nil {
		t.Fatalf("second update: %v", err)
	}
	if len(second) != 2 || second[1].Id != keepID {
		t.Fatalf("kept profile should follow the provider profile, not jump first: %+v", second)
	}
	got, err := db.LoadProfileXrayConfig(1, keepID)
	if err != nil {
		t.Fatalf("LoadProfileXrayConfig: %v", err)
	}
	var gotCompact, wantCompact bytes.Buffer
	if err := json.Compact(&gotCompact, got); err != nil {
		t.Fatalf("compact got: %v", err)
	}
	if err := json.Compact(&wantCompact, raw); err != nil {
		t.Fatalf("compact want: %v", err)
	}
	if !bytes.Equal(gotCompact.Bytes(), wantCompact.Bytes()) {
		t.Fatalf("xray config = %s, want %s", got, raw)
	}
}

func TestAddProfilesBulkPreservesExisting(t *testing.T) {
	db := newTestDB(t)
	if err := db.SaveGroup(structs.Group{Id: 1, Name: "g"}); err != nil {
		t.Fatalf("SaveGroup: %v", err)
	}

	routingPath := filepath.Join(db.GetGroupDirPath(1), "routing", "keep.txt")
	if err := os.MkdirAll(filepath.Dir(routingPath), 0700); err != nil {
		t.Fatalf("mkdir routing: %v", err)
	}
	if err := os.WriteFile(routingPath, []byte("keep"), 0600); err != nil {
		t.Fatalf("write routing: %v", err)
	}

	var batch []structs.DBAddProfileData
	for i := 0; i < 12; i++ {
		item := structs.DBAddProfileData{
			Uri:     "vless://bulk-" + string(rune('a'+i)) + "@example.com:443",
			GroupId: 1,
			Name:    "bulk",
		}
		if i == 0 {
			item.Managed = true
			item.ProviderKey = "managed"
			item.Config = json.RawMessage(`{"outbounds":[{"protocol":"vless"}]}`)
		}
		batch = append(batch, item)
	}
	added, err := db.AddProfilesBulk(batch)
	if err != nil {
		t.Fatalf("AddProfilesBulk: %v", err)
	}
	if len(added) != len(batch) {
		t.Fatalf("added %d profiles, want %d", len(added), len(batch))
	}
	if _, err := db.LoadProfileXrayConfig(1, added[0].Id); err != nil {
		t.Fatalf("managed xray config not written: %v", err)
	}

	group, err := db.GetGroupDataAndProfiles(1)
	if err != nil {
		t.Fatalf("GetGroupDataAndProfiles: %v", err)
	}
	if len(group.Profiles) != len(batch) {
		t.Fatalf("live group has %d profiles, want %d", len(group.Profiles), len(batch))
	}
	if group.Group.LastId != len(batch) {
		t.Fatalf("LastId = %d, want %d", group.Group.LastId, len(batch))
	}
	if data, err := os.ReadFile(routingPath); err != nil || string(data) != "keep" {
		t.Fatalf("routing file not preserved: %q, %v", data, err)
	}
}

func TestAddProfilesBulkFailureKeepsOldGroup(t *testing.T) {
	db := newTestDB(t)
	if err := db.SaveGroup(structs.Group{Id: 1, Name: "g"}); err != nil {
		t.Fatalf("SaveGroup: %v", err)
	}
	first, err := db.AddProfile(structs.DBAddProfileData{
		Uri: "vless://old@example.com:443", GroupId: 1, Name: "old",
	})
	if err != nil {
		t.Fatalf("AddProfile: %v", err)
	}

	var batch []structs.DBAddProfileData
	for i := 0; i < 10; i++ {
		batch = append(batch, structs.DBAddProfileData{
			Uri: "vless://new@example.com:443", GroupId: 1, Name: "new",
		})
	}
	batch[9].Managed = true
	batch[9].ProviderKey = "broken"
	batch[9].Config = json.RawMessage(`{"outbounds":`)

	if _, err := db.AddProfilesBulk(batch); err == nil {
		t.Fatal("AddProfilesBulk accepted an invalid managed config")
	}

	group, err := db.GetGroupDataAndProfiles(1)
	if err != nil {
		t.Fatalf("GetGroupDataAndProfiles: %v", err)
	}
	if len(group.Profiles) != 1 || group.Profiles[0].Id != first.Id {
		t.Fatalf("old group changed after failed bulk add: %+v", group.Profiles)
	}
	entries, err := os.ReadDir(db.GetGroupsDirPath())
	if err != nil {
		t.Fatalf("read groups: %v", err)
	}
	for _, entry := range entries {
		if isStagingName(entry.Name()) {
			t.Errorf("staging dir left behind: %s", entry.Name())
		}
	}
}

func TestPostCommitFsyncFailureIsSuccess(t *testing.T) {
	db := newTestDB(t)
	if err := db.SaveGroup(structs.Group{Id: 1, Name: "g"}); err != nil {
		t.Fatalf("SaveGroup: %v", err)
	}

	oldFsync := fsyncGroupParent
	fsyncGroupParent = func(string) error { return errors.New("boom") }
	defer func() { fsyncGroupParent = oldFsync }()

	added, err := db.UpdateGroupAndProfiles(1, []structs.DBAddProfileData{
		{Uri: "vless://a@example.com:443", GroupId: 1, Name: "a"},
	}, 0)
	if err != nil {
		t.Fatalf("post-commit fsync must not fail the import: %v", err)
	}
	if len(added) != 1 {
		t.Fatalf("added %d profiles, want 1", len(added))
	}
	group, err := db.GetGroupDataAndProfiles(1)
	if err != nil {
		t.Fatalf("GetGroupDataAndProfiles: %v", err)
	}
	if len(group.Profiles) != 1 {
		t.Fatalf("live group has %d profiles, want 1", len(group.Profiles))
	}
}

func TestFallbackTwoRenameCommits(t *testing.T) {
	db := newTestDB(t)
	if err := db.SaveGroup(structs.Group{Id: 1, Name: "g"}); err != nil {
		t.Fatalf("SaveGroup: %v", err)
	}

	oldExchange := renameExchangeFn
	renameExchangeFn = func(string, string) error { return unix.EINVAL }
	defer func() { renameExchangeFn = oldExchange }()

	if _, err := db.UpdateGroupAndProfiles(1, []structs.DBAddProfileData{
		{Uri: "vless://a@example.com:443", GroupId: 1, Name: "a"},
	}, 0); err != nil {
		t.Fatalf("fallback commit: %v", err)
	}

	group, err := db.GetGroupDataAndProfiles(1)
	if err != nil {
		t.Fatalf("GetGroupDataAndProfiles: %v", err)
	}
	if len(group.Profiles) != 1 {
		t.Fatalf("live group has %d profiles, want 1", len(group.Profiles))
	}
	entries, err := os.ReadDir(db.GetGroupsDirPath())
	if err != nil {
		t.Fatalf("read groups: %v", err)
	}
	for _, entry := range entries {
		if isStagingName(entry.Name()) {
			t.Errorf("staging dir left behind: %s", entry.Name())
		}
	}
}

func TestRecoverGroupStaging(t *testing.T) {
	db := newTestDB(t)
	groupsDir := db.GetGroupsDirPath()
	if err := os.MkdirAll(groupsDir, 0700); err != nil {
		t.Fatalf("mkdir groups: %v", err)
	}

	oldDir := filepath.Join(groupsDir, ".old-7-1-1")
	if err := os.MkdirAll(oldDir, 0700); err != nil {
		t.Fatalf("mkdir old: %v", err)
	}
	if err := os.WriteFile(filepath.Join(oldDir, "group_config.json"), []byte("x"), 0600); err != nil {
		t.Fatalf("write old config: %v", err)
	}
	newDir := filepath.Join(groupsDir, ".new-7-1-2")
	if err := os.MkdirAll(newDir, 0700); err != nil {
		t.Fatalf("mkdir new: %v", err)
	}
	delDir := filepath.Join(groupsDir, ".del-7-1-3")
	if err := os.MkdirAll(delDir, 0700); err != nil {
		t.Fatalf("mkdir del: %v", err)
	}
	geoDir := filepath.Join(groupsDir, ".geo-staging-7-1")
	if err := os.MkdirAll(geoDir, 0700); err != nil {
		t.Fatalf("mkdir geo: %v", err)
	}

	if err := db.recoverGroupStaging(); err != nil {
		t.Fatalf("recoverGroupStaging: %v", err)
	}
	if _, err := os.Stat(db.GetGroupDirPath(7)); err != nil {
		t.Fatalf("group 7 not restored: %v", err)
	}
	for _, path := range []string{newDir, delDir, geoDir} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("staging %s still exists", path)
		}
	}
}

func TestCopyTreeSkipsStaging(t *testing.T) {
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "groups", ".new-1-1-1"), 0700); err != nil {
		t.Fatalf("mkdir staging: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(src, "groups", "1"), 0700); err != nil {
		t.Fatalf("mkdir group: %v", err)
	}
	if err := os.WriteFile(filepath.Join(src, "groups", "1", "keep"), []byte("x"), 0600); err != nil {
		t.Fatalf("write keep: %v", err)
	}

	dst := t.TempDir()
	if err := copyTree(src, dst); err != nil {
		t.Fatalf("copyTree: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dst, "groups", ".new-1-1-1")); !os.IsNotExist(err) {
		t.Fatal("staging dir copied into snapshot")
	}
	if _, err := os.Stat(filepath.Join(dst, "groups", "1", "keep")); err != nil {
		t.Fatalf("regular file not copied: %v", err)
	}
}

func TestUpdateGroupConfigClearsConditionalValidators(t *testing.T) {
	db := newTestDB(t)
	group := structs.Group{
		Id:              1,
		Name:            "g",
		SubscriptionUrl: "https://old.example/sub",
		SubETag:         `"v1"`,
		SubLastModified: "yesterday",
		SubValidatorURL: "https://old.example/sub",
	}
	if err := db.SaveGroup(group); err != nil {
		t.Fatalf("SaveGroup: %v", err)
	}
	updated, err := db.UpdateGroupConfig(1, "", "https://new.example/sub", nil, nil)
	if err != nil {
		t.Fatalf("UpdateGroupConfig: %v", err)
	}
	if updated.SubETag != "" || updated.SubLastModified != "" || updated.SubValidatorURL != "" {
		t.Fatalf("validators survived URL change: %+v", updated)
	}
}
