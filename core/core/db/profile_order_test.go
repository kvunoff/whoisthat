package db

import (
	"encoding/json"
	"testing"

	"whoisthat-core/structs"
)

func profileIDs(profiles []structs.Profile) []int {
	ids := make([]int, len(profiles))
	for i, p := range profiles {
		ids[i] = p.Id
	}
	return ids
}

func sameIDs(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func storedProfileOrder(t *testing.T, db *DB, groupID int) []int {
	t.Helper()
	group, err := db.GetGroupDataAndProfiles(groupID)
	if err != nil {
		t.Fatalf("GetGroupDataAndProfiles: %v", err)
	}
	if got := profileIDs(group.Profiles); !sameIDs(got, group.Group.ProfileOrder) {
		t.Fatalf("profiles order %v != group profile_order %v", got, group.Group.ProfileOrder)
	}
	return group.Group.ProfileOrder
}

func uriFeed(groupID int, uris ...string) []structs.DBAddProfileData {
	feed := make([]structs.DBAddProfileData, 0, len(uris))
	for _, uri := range uris {
		feed = append(feed, structs.DBAddProfileData{
			GroupId:  groupID,
			Name:     uri,
			Protocol: "vless",
			Uri:      "vless://" + uri,
		})
	}
	return feed
}

func managedFeed(groupID int, keys ...string) []structs.DBAddProfileData {
	feed := make([]structs.DBAddProfileData, 0, len(keys))
	for _, key := range keys {
		feed = append(feed, structs.DBAddProfileData{
			GroupId:     groupID,
			Name:        key,
			Protocol:    "vless",
			Managed:     true,
			ProviderKey: key,
			Config:      json.RawMessage(`{"outbounds":[{"tag":"proxy"}]}`),
		})
	}
	return feed
}

func importManaged(t *testing.T, db *DB, groupID, keepID int, keys ...string) []structs.Profile {
	t.Helper()
	imp, err := db.BeginGroupImport(groupID, keepID)
	if err != nil {
		t.Fatalf("BeginGroupImport: %v", err)
	}
	for _, data := range managedFeed(groupID, keys...) {
		if _, _, err := imp.Add(data); err != nil {
			imp.Abort()
			t.Fatalf("Add %s: %v", data.ProviderKey, err)
		}
	}
	profiles, err := imp.Finish()
	if err != nil {
		t.Fatalf("Finish: %v", err)
	}
	return profiles
}

func TestRefreshKeepsProviderOrderWithActiveProfile(t *testing.T) {
	t.Run("whole import", func(t *testing.T) {
		db := newTestDB(t)
		if err := db.SaveGroup(structs.Group{Id: 1, Name: "sub"}); err != nil {
			t.Fatal(err)
		}
		first, err := db.UpdateGroupAndProfiles(1, uriFeed(1, "a", "b", "c"), 0)
		if err != nil {
			t.Fatal(err)
		}
		ids := map[string]int{}
		for _, p := range first {
			ids[p.Name] = p.Id
		}

		second, err := db.UpdateGroupAndProfiles(1, uriFeed(1, "c", "a", "b"), ids["b"])
		if err != nil {
			t.Fatal(err)
		}
		want := []int{ids["c"], ids["a"], ids["b"]}
		if got := profileIDs(second); !sameIDs(got, want) {
			t.Fatalf("returned order = %v, want provider order with active b at its feed position %v", got, want)
		}
		if got := storedProfileOrder(t, db, 1); !sameIDs(got, want) {
			t.Fatalf("stored order = %v, want %v", got, want)
		}
	})

	t.Run("streaming import", func(t *testing.T) {
		db := newTestDB(t)
		if err := db.SaveGroup(structs.Group{Id: 1, Name: "sub"}); err != nil {
			t.Fatal(err)
		}
		first := importManaged(t, db, 1, 0, "a", "b", "c")
		ids := map[string]int{}
		for _, p := range first {
			ids[p.ProviderKey] = p.Id
		}

		second := importManaged(t, db, 1, ids["b"], "c", "a", "b")
		want := []int{ids["c"], ids["a"], ids["b"]}
		if got := profileIDs(second); !sameIDs(got, want) {
			t.Fatalf("returned order = %v, want provider order with active b at its feed position %v", got, want)
		}
		if got := storedProfileOrder(t, db, 1); !sameIDs(got, want) {
			t.Fatalf("stored order = %v, want %v", got, want)
		}
	})
}

func TestUserReorderSurvivesRefresh(t *testing.T) {
	t.Run("whole import", func(t *testing.T) {
		db := newTestDB(t)
		if err := db.SaveGroup(structs.Group{Id: 1, Name: "sub"}); err != nil {
			t.Fatal(err)
		}
		first, err := db.UpdateGroupAndProfiles(1, uriFeed(1, "a", "b", "c", "d"), 0)
		if err != nil {
			t.Fatal(err)
		}
		ids := map[string]int{}
		for _, p := range first {
			ids[p.Name] = p.Id
		}
		if err := db.ReorderProfiles(1, []int{ids["d"], ids["b"], ids["a"], ids["c"]}); err != nil {
			t.Fatal(err)
		}
		group, err := db.LoadGroupConfig(1)
		if err != nil {
			t.Fatal(err)
		}
		if !group.ProfileOrderCustom {
			t.Fatal("ReorderProfiles did not mark the order custom")
		}

		second, err := db.UpdateGroupAndProfiles(1, uriFeed(1, "c", "a", "b", "d", "e"), ids["b"])
		if err != nil {
			t.Fatal(err)
		}
		want := []int{ids["d"], ids["b"], ids["a"], ids["c"], second[4].Id}
		if got := profileIDs(second); !sameIDs(got, want) {
			t.Fatalf("returned order = %v, want %v", got, want)
		}
		if got := storedProfileOrder(t, db, 1); !sameIDs(got, want) {
			t.Fatalf("stored order = %v, want %v", got, want)
		}
		if second[len(second)-1].Name != "e" {
			t.Fatalf("new profile = %q, want e at the end", second[len(second)-1].Name)
		}
	})

	t.Run("streaming import", func(t *testing.T) {
		db := newTestDB(t)
		if err := db.SaveGroup(structs.Group{Id: 1, Name: "sub"}); err != nil {
			t.Fatal(err)
		}
		first := importManaged(t, db, 1, 0, "a", "b", "c", "d")
		ids := map[string]int{}
		for _, p := range first {
			ids[p.ProviderKey] = p.Id
		}
		if err := db.ReorderProfiles(1, []int{ids["d"], ids["b"], ids["a"], ids["c"]}); err != nil {
			t.Fatal(err)
		}

		second := importManaged(t, db, 1, ids["b"], "c", "a", "b", "d", "e")
		want := []int{ids["d"], ids["b"], ids["a"], ids["c"], second[len(second)-1].Id}
		if got := profileIDs(second); !sameIDs(got, want) {
			t.Fatalf("returned order = %v, want %v", got, want)
		}
		if got := storedProfileOrder(t, db, 1); !sameIDs(got, want) {
			t.Fatalf("stored order = %v, want %v", got, want)
		}
		if second[len(second)-1].ProviderKey != "e" {
			t.Fatalf("new profile = %q, want e at the end", second[len(second)-1].ProviderKey)
		}
	})
}

func TestUserReorderWithRemovedActiveKeepsTrailingNewAtEnd(t *testing.T) {
	t.Run("whole import", func(t *testing.T) {
		db := newTestDB(t)
		if err := db.SaveGroup(structs.Group{Id: 1, Name: "sub"}); err != nil {
			t.Fatal(err)
		}
		first, err := db.UpdateGroupAndProfiles(1, uriFeed(1, "a", "b", "k"), 0)
		if err != nil {
			t.Fatal(err)
		}
		ids := map[string]int{}
		for _, p := range first {
			ids[p.Name] = p.Id
		}
		if err := db.ReorderProfiles(1, []int{ids["b"], ids["k"], ids["a"]}); err != nil {
			t.Fatal(err)
		}

		second, err := db.UpdateGroupAndProfiles(1, uriFeed(1, "a", "b", "n"), ids["k"])
		if err != nil {
			t.Fatal(err)
		}
		want := []int{ids["b"], ids["k"], ids["a"], second[len(second)-1].Id}
		if got := profileIDs(second); !sameIDs(got, want) {
			t.Fatalf("returned order = %v, want %v", got, want)
		}
		if got := storedProfileOrder(t, db, 1); !sameIDs(got, want) {
			t.Fatalf("stored order = %v, want %v", got, want)
		}
		if second[len(second)-1].Name != "n" {
			t.Fatalf("new profile = %q, want n at the end", second[len(second)-1].Name)
		}
	})

	t.Run("streaming import", func(t *testing.T) {
		db := newTestDB(t)
		if err := db.SaveGroup(structs.Group{Id: 1, Name: "sub"}); err != nil {
			t.Fatal(err)
		}
		first := importManaged(t, db, 1, 0, "a", "b", "k")
		ids := map[string]int{}
		for _, p := range first {
			ids[p.ProviderKey] = p.Id
		}
		if err := db.ReorderProfiles(1, []int{ids["b"], ids["k"], ids["a"]}); err != nil {
			t.Fatal(err)
		}

		second := importManaged(t, db, 1, ids["k"], "a", "b", "n")
		want := []int{ids["b"], ids["k"], ids["a"], second[len(second)-1].Id}
		if got := profileIDs(second); !sameIDs(got, want) {
			t.Fatalf("returned order = %v, want %v", got, want)
		}
		if got := storedProfileOrder(t, db, 1); !sameIDs(got, want) {
			t.Fatalf("stored order = %v, want %v", got, want)
		}
		if second[len(second)-1].ProviderKey != "n" {
			t.Fatalf("new profile = %q, want n at the end", second[len(second)-1].ProviderKey)
		}
	})
}

func TestResolveProfileOrder(t *testing.T) {
	provider := []int{1, 5, 2, 6, 3, 4, 7}
	old := []int{4, 2, 1, 3}

	if got := resolveProfileOrder(old, false, provider, 0); !sameIDs(got, provider) {
		t.Fatalf("default order = %v, want provider order %v", got, provider)
	}

	wantCustom := []int{4, 2, 6, 1, 5, 3, 7}
	if got := resolveProfileOrder(old, true, provider, 0); !sameIDs(got, wantCustom) {
		t.Fatalf("custom order = %v, want %v", got, wantCustom)
	}

	leading := resolveProfileOrder(old, true, []int{9, 1, 2, 3, 4}, 0)
	if want := []int{9, 4, 2, 1, 3}; !sameIDs(leading, want) {
		t.Fatalf("leading new profile = %v, want %v", leading, want)
	}

	withMissingKept := resolveProfileOrder([]int{2, 99, 1}, true, []int{1, 2, 7}, 99)
	if want := []int{2, 99, 1, 7}; !sameIDs(withMissingKept, want) {
		t.Fatalf("removed active kept profile = %v, want %v", withMissingKept, want)
	}
	if got := resolveProfileOrder([]int{2, 99, 1}, false, []int{1, 2}, 99); !sameIDs(got, []int{1, 2, 99}) {
		t.Fatalf("default missing kept = %v, want [1 2 99]", got)
	}
	deduped := resolveProfileOrder(nil, false, []int{1, 2, 1}, 0)
	if !sameIDs(deduped, []int{1, 2}) {
		t.Fatalf("duplicate provider ids = %v, want [1 2]", deduped)
	}
}
