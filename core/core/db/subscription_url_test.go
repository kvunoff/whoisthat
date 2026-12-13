package db

import (
	"errors"
	"testing"
	"whoisthat-core/structs"
	"whoisthat-core/utils"
)

func TestAddGroupRejectsInsecureURLAndKeepsIDs(t *testing.T) {
	t.Setenv("WHOISTHAT_TEST_MODE", "")
	database := newTestDB(t)

	if _, err := database.AddGroup("", "http://example.com/sub"); !errors.Is(err, utils.ErrInsecureSubscriptionURL) {
		t.Fatalf("http remote error = %v, want ErrInsecureSubscriptionURL", err)
	}
	if _, err := database.AddGroup("", "http://127.0.0.1/sub"); !errors.Is(err, utils.ErrLoopbackSubscriptionURL) {
		t.Fatalf("http loopback error = %v, want ErrLoopbackSubscriptionURL", err)
	}

	sub, err := database.AddGroup("Sub", "https://example.com/sub")
	if err != nil {
		t.Fatalf("https AddGroup: %v", err)
	}
	if sub.Id != 1 {
		t.Fatalf("rejected groups consumed an id: got %d, want 1", sub.Id)
	}

	manual, err := database.AddGroup("Manual", "")
	if err != nil {
		t.Fatalf("manual AddGroup: %v", err)
	}
	if manual.Id != 2 {
		t.Fatalf("manual group id = %d, want 2", manual.Id)
	}
}

func TestUpdateGroupConfigRejectsInsecureURL(t *testing.T) {
	t.Setenv("WHOISTHAT_TEST_MODE", "")
	database := newTestDB(t)

	legacy := structs.Group{
		Id:              1,
		Name:            "Legacy",
		SubscriptionUrl: "http://example.com/sub",
		SubETag:         "etag",
		SubLastModified: "date",
		SubValidatorURL: "http://example.com/sub",
	}
	if err := database.SaveGroup(legacy); err != nil {
		t.Fatalf("SaveGroup: %v", err)
	}

	group, err := database.UpdateGroupConfig(1, "Renamed", "", nil, nil)
	if err != nil {
		t.Fatalf("rename with empty URL: %v", err)
	}
	if group.Name != "Renamed" || group.SubscriptionUrl != legacy.SubscriptionUrl {
		t.Fatalf("rename changed URL or name: %+v", group)
	}

	if _, err := database.UpdateGroupConfig(1, "Renamed", legacy.SubscriptionUrl, nil, nil); err != nil {
		t.Fatalf("rename with the current legacy URL: %v", err)
	}

	_, err = database.UpdateGroupConfig(1, "Renamed", "http://other.example/sub", nil, nil)
	if !errors.Is(err, utils.ErrInsecureSubscriptionURL) {
		t.Fatalf("changed http URL error = %v, want ErrInsecureSubscriptionURL", err)
	}
	loaded, err := database.LoadGroupConfig(1)
	if err != nil {
		t.Fatalf("LoadGroupConfig: %v", err)
	}
	if loaded.Name != "Renamed" || loaded.SubscriptionUrl != legacy.SubscriptionUrl {
		t.Fatalf("rejected update changed the group: %+v", loaded)
	}

	group, err = database.UpdateGroupConfig(1, "Renamed", "https://new.example/sub", nil, nil)
	if err != nil {
		t.Fatalf("https update: %v", err)
	}
	if group.SubscriptionUrl != "https://new.example/sub" {
		t.Fatalf("URL = %q", group.SubscriptionUrl)
	}
	if group.SubETag != "" || group.SubLastModified != "" || group.SubValidatorURL != "" {
		t.Fatalf("validators not cleared: %+v", group)
	}
}
