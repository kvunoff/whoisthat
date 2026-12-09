package db

import (
	"testing"

	"whoisthat-core/structs"
)

func TestGroupImportStreamsAndCommits(t *testing.T) {
	db := newTestDB(t)
	if err := db.SaveGroup(structs.Group{Id: 1, Name: "g"}); err != nil {
		t.Fatalf("SaveGroup: %v", err)
	}
	imp, err := db.BeginGroupImport(1, 0)
	if err != nil {
		t.Fatalf("BeginGroupImport: %v", err)
	}
	for i := 0; i < 3; i++ {
		if _, added, err := imp.Add(structs.DBAddProfileData{
			Uri:     "vless://u@example.com:443",
			GroupId: 1,
			Name:    "p",
		}); err != nil || !added {
			t.Fatalf("Add: added=%v err=%v", added, err)
		}
	}
	profiles, err := imp.Finish()
	if err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if len(profiles) != 3 {
		t.Fatalf("profiles = %d, want 3", len(profiles))
	}
	group, err := db.GetGroupDataAndProfiles(1)
	if err != nil {
		t.Fatalf("GetGroupDataAndProfiles: %v", err)
	}
	if len(group.Profiles) != 3 || len(group.Group.ProfileOrder) != 3 {
		t.Fatalf("committed group = %d profiles, %d order", len(group.Profiles), len(group.Group.ProfileOrder))
	}
}

func TestGroupImportSkipsTestResultWrites(t *testing.T) {
	db := newTestDB(t)
	if err := db.SaveGroup(structs.Group{Id: 1, Name: "g"}); err != nil {
		t.Fatalf("SaveGroup: %v", err)
	}
	profile, err := db.AddProfile(structs.DBAddProfileData{
		Uri: "vless://u@example.com:443", GroupId: 1, Name: "p",
	})
	if err != nil {
		t.Fatalf("AddProfile: %v", err)
	}
	imp, err := db.BeginGroupImport(1, 0)
	if err != nil {
		t.Fatalf("BeginGroupImport: %v", err)
	}
	defer imp.Abort()

	profile.Name = "renamed"
	if err := db.UpdateProfile(profile); err != nil {
		t.Fatalf("UpdateProfile during import: %v", err)
	}
	got, err := db.GetProfile(1, profile.Id)
	if err != nil {
		t.Fatalf("GetProfile: %v", err)
	}
	if got.Name != "p" {
		t.Fatalf("test result write was not skipped: %q", got.Name)
	}
}
