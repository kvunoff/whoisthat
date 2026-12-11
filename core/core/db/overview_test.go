package db

import (
	"os"
	"path/filepath"
	"testing"

	"whoisthat-core/structs"
)

func addTestGroup(t *testing.T, d *DB, name string) int {
	t.Helper()
	group, err := d.AddGroup(name, "")
	if err != nil {
		t.Fatalf("AddGroup(%q): %v", name, err)
	}
	return group.Id
}

func addTestProfile(t *testing.T, d *DB, groupID int, name string) structs.Profile {
	t.Helper()
	profile, err := d.AddProfile(structs.DBAddProfileData{
		GroupId:  groupID,
		Name:     name,
		Protocol: "vless",
		Uri:      "vless://" + name,
	})
	if err != nil {
		t.Fatalf("AddProfile(%q): %v", name, err)
	}
	return profile
}

func TestGroupsOverviewMatchesFullSnapshot(t *testing.T) {
	d := newTestDB(t)
	g1 := addTestGroup(t, d, "G1")
	g2 := addTestGroup(t, d, "G2")
	p1 := addTestProfile(t, d, g1, "p1")
	p2 := addTestProfile(t, d, g1, "p2")
	addTestProfile(t, d, g2, "p3")
	if err := d.ReorderProfiles(g1, []int{p2.Id, p1.Id}); err != nil {
		t.Fatalf("ReorderProfiles: %v", err)
	}

	full, err := d.GetAllGroupsAndProfiles()
	if err != nil {
		t.Fatalf("GetAllGroupsAndProfiles: %v", err)
	}
	overview, err := d.GetAllGroupsOverview()
	if err != nil {
		t.Fatalf("GetAllGroupsOverview: %v", err)
	}
	if len(overview) != len(full) {
		t.Fatalf("overview groups = %d, full = %d", len(overview), len(full))
	}
	for i := range full {
		if overview[i].Group.Id != full[i].Group.Id {
			t.Fatalf("group %d: overview id = %d, full id = %d", i, overview[i].Group.Id, full[i].Group.Id)
		}
		if overview[i].ProfileCount != len(full[i].Profiles) {
			t.Fatalf("group %d: count = %d, full = %d", i, overview[i].ProfileCount, len(full[i].Profiles))
		}
		if len(overview[i].Profiles) != 0 {
			t.Fatalf("group %d: overview returned profiles", i)
		}
		if len(overview[i].Group.ProfileOrder) != len(full[i].Group.ProfileOrder) {
			t.Fatalf("group %d: order length differs", i)
		}
		for j := range full[i].Group.ProfileOrder {
			if overview[i].Group.ProfileOrder[j] != full[i].Group.ProfileOrder[j] {
				t.Fatalf("group %d order[%d] = %d, full = %d", i, j, overview[i].Group.ProfileOrder[j], full[i].Group.ProfileOrder[j])
			}
		}
	}
}

func TestGroupsOverviewSkipsStaleGroup(t *testing.T) {
	d := newTestDB(t)
	addTestGroup(t, d, "real")
	stale := filepath.Join(d.GetGroupsDirPath(), "999")
	if err := os.MkdirAll(stale, 0700); err != nil {
		t.Fatal(err)
	}

	overview, err := d.GetAllGroupsOverview()
	if err != nil {
		t.Fatalf("GetAllGroupsOverview: %v", err)
	}
	for _, group := range overview {
		if group.Group.Id == 999 {
			t.Fatal("stale group without group_config.json leaked into the overview")
		}
	}
}

func TestGetGroupProfilesPagination(t *testing.T) {
	d := newTestDB(t)
	gid := addTestGroup(t, d, "G")
	p1 := addTestProfile(t, d, gid, "p1")
	p2 := addTestProfile(t, d, gid, "p2")
	p3 := addTestProfile(t, d, gid, "p3")
	if err := d.ReorderProfiles(gid, []int{p3.Id, p1.Id, p2.Id}); err != nil {
		t.Fatalf("ReorderProfiles: %v", err)
	}

	first, err := d.GetGroupProfiles(gid, 0, 2)
	if err != nil {
		t.Fatalf("GetGroupProfiles first page: %v", err)
	}
	if first.Total != 3 || first.Offset != 0 || first.Limit != 2 {
		t.Fatalf("first page metadata = %+v", first)
	}
	if len(first.Profiles) != 2 || first.Profiles[0].Id != p3.Id || first.Profiles[1].Id != p1.Id {
		t.Fatalf("first page = %+v", first.Profiles)
	}

	second, err := d.GetGroupProfiles(gid, 2, 2)
	if err != nil {
		t.Fatalf("GetGroupProfiles second page: %v", err)
	}
	if len(second.Profiles) != 1 || second.Profiles[0].Id != p2.Id {
		t.Fatalf("second page = %+v", second.Profiles)
	}

	clamped, err := d.GetGroupProfiles(gid, 99, 5000)
	if err != nil {
		t.Fatalf("GetGroupProfiles clamped page: %v", err)
	}
	if clamped.Offset != 3 || clamped.Limit != maxGroupProfilesLimit || len(clamped.Profiles) != 0 {
		t.Fatalf("clamped page = %+v", clamped)
	}

	if _, err := d.GetGroupProfiles(999, 0, 10); err == nil {
		t.Fatal("unknown group must return an error")
	}
}

func TestGroupOverviewCountsCorruptProfiles(t *testing.T) {
	d := newTestDB(t)
	gid := addTestGroup(t, d, "G")
	p1 := addTestProfile(t, d, gid, "p1")
	addTestProfile(t, d, gid, "p2")
	if err := os.WriteFile(d.GetProfileFilePath(gid, p1.Id), []byte("not encrypted json"), 0600); err != nil {
		t.Fatal(err)
	}

	overview, err := d.GetAllGroupsOverview()
	if err != nil {
		t.Fatalf("GetAllGroupsOverview: %v", err)
	}
	if len(overview) != 1 || overview[0].ProfileCount != 2 {
		t.Fatalf("overview count = %+v, want an upper bound of 2", overview)
	}

	full, err := d.GetAllGroupsAndProfiles()
	if err != nil {
		t.Fatalf("GetAllGroupsAndProfiles: %v", err)
	}
	if len(full[0].Profiles) != 1 {
		t.Fatalf("full snapshot returned %d readable profiles, want 1", len(full[0].Profiles))
	}

	page, err := d.GetGroupProfiles(gid, 0, 10)
	if err != nil {
		t.Fatalf("GetGroupProfiles: %v", err)
	}
	if page.Total != 2 || len(page.Profiles) != 1 {
		t.Fatalf("corrupt page = %+v", page)
	}
	next, err := d.GetGroupProfiles(gid, page.Limit, page.Limit)
	if err != nil {
		t.Fatalf("GetGroupProfiles next page: %v", err)
	}
	if next.Offset != page.Total || len(next.Profiles) != 0 {
		t.Fatalf("next page did not terminate at the effective total: %+v", next)
	}
}
