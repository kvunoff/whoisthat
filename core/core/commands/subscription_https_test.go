package cmd

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"whoisthat-core/structs"
)

func waitForWarn(t *testing.T, ch chan []byte, key string, timeout time.Duration) structs.Warning {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case raw := <-ch:
			var frame struct {
				Msg  string          `json:"msg"`
				Data structs.Warning `json:"data"`
			}
			if err := json.Unmarshal(raw, &frame); err != nil {
				t.Fatalf("unmarshal frame: %v", err)
			}
			if frame.Msg == "warn" && frame.Data.Key == key {
				return frame.Data
			}
		case <-deadline:
			t.Fatalf("timed out waiting for warn %q", key)
		}
	}
}

func expectNoMessage(t *testing.T, ch chan []byte, msg string, timeout time.Duration) {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case raw := <-ch:
			var frame struct {
				Msg string `json:"msg"`
			}
			if err := json.Unmarshal(raw, &frame); err == nil && frame.Msg == msg {
				t.Fatalf("unexpected %s frame", msg)
			}
		case <-deadline:
			return
		}
	}
}

func TestAddGroupRejectsInsecureURL(t *testing.T) {
	t.Setenv("WHOISTHAT_TEST_MODE", "")
	cmd, pm, msgChan := newTestCmd(t)

	cmd.AddGroup(structs.AddGroupData{Name: "bad", SubscriptionUrl: "http://example.com/sub"}, pm)
	warn := waitForWarn(t, msgChan, "add-group-failed", 2*time.Second)
	if !strings.Contains(warn.Content, "https") {
		t.Fatalf("warn content = %q", warn.Content)
	}
	groups, err := cmd.DB.GetAllGroupConfigs()
	if err != nil {
		t.Fatalf("GetAllGroupConfigs: %v", err)
	}
	if len(groups) != 0 {
		t.Fatalf("rejected group was created: %+v", groups)
	}

	cmd.AddGroup(structs.AddGroupData{Name: "manual"}, pm)
	raw := waitForMessage(t, msgChan, "group-added", 2*time.Second)
	var frame struct {
		Data structs.GroupAdded `json:"data"`
	}
	if err := json.Unmarshal(raw, &frame); err != nil {
		t.Fatalf("unmarshal group-added: %v", err)
	}
	if frame.Data.Id != 1 {
		t.Fatalf("rejected add consumed an id: got %d, want 1", frame.Data.Id)
	}
}

func TestUpdateGroupLegacyHTTP(t *testing.T) {
	t.Setenv("WHOISTHAT_TEST_MODE", "")
	cmd, pm, msgChan := newTestCmd(t)
	if err := cmd.DB.SaveGroup(structs.Group{
		Id:              1,
		Name:            "Legacy",
		SubscriptionUrl: "http://example.com/sub",
	}); err != nil {
		t.Fatalf("SaveGroup: %v", err)
	}

	cmd.UpdateGroup(structs.UpdateGroupData{
		Id:              1,
		Name:            "Renamed",
		SubscriptionUrl: "http://example.com/sub",
	}, nil)
	raw := waitForMessage(t, msgChan, "group-updated", 2*time.Second)
	var updated struct {
		Data structs.Group `json:"data"`
	}
	if err := json.Unmarshal(raw, &updated); err != nil {
		t.Fatalf("unmarshal group-updated: %v", err)
	}
	if updated.Data.Name != "Renamed" || updated.Data.SubscriptionUrl != "http://example.com/sub" {
		t.Fatalf("rename changed the group: %+v", updated.Data)
	}

	cmd.UpdateGroup(structs.UpdateGroupData{
		Id:              1,
		Name:            "Renamed",
		SubscriptionUrl: "http://other.example/sub",
	}, pm)
	warn := waitForWarn(t, msgChan, "update-group-failed", 2*time.Second)
	if !strings.Contains(warn.Content, "https") {
		t.Fatalf("warn content = %q", warn.Content)
	}
	cmd.waitBackground()
	expectNoMessage(t, msgChan, "subscription-updated", 100*time.Millisecond)

	loaded, err := cmd.DB.LoadGroupConfig(1)
	if err != nil {
		t.Fatalf("LoadGroupConfig: %v", err)
	}
	if loaded.Name != "Renamed" || loaded.SubscriptionUrl != "http://example.com/sub" {
		t.Fatalf("rejected update changed the group: %+v", loaded)
	}
}

func TestUpdateSubscriptionLegacyHTTPFailsFast(t *testing.T) {
	t.Setenv("WHOISTHAT_TEST_MODE", "")
	cmd, pm, msgChan := newTestCmd(t)
	if err := cmd.DB.SaveGroup(structs.Group{
		Id:              1,
		Name:            "Legacy",
		SubscriptionUrl: "http://example.com/sub",
	}); err != nil {
		t.Fatalf("SaveGroup: %v", err)
	}
	cmd.AddProfiles(structs.AddProfilesData{
		Uris:    "vless://11111111-2222-3333-4444-555555555555@example.com:443?security=none&type=tcp#kept",
		GroupId: 1,
	})
	waitForMessage(t, msgChan, "profiles-added", 2*time.Second)
	before, err := cmd.DB.GetGroupDataAndProfiles(1)
	if err != nil {
		t.Fatalf("GetGroupDataAndProfiles: %v", err)
	}
	if len(before.Profiles) != 1 {
		t.Fatalf("profiles before = %d, want 1", len(before.Profiles))
	}

	start := time.Now()
	cmd.UpdateSubscription(structs.UpdateSubscriptionData{GroupId: 1}, pm)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("legacy http refresh took %v", elapsed)
	}
	warn := waitForWarn(t, msgChan, "update-subscription-failed", time.Second)
	if !strings.Contains(warn.Content, "https") {
		t.Fatalf("warn content = %q", warn.Content)
	}

	after, err := cmd.DB.GetGroupDataAndProfiles(1)
	if err != nil {
		t.Fatalf("GetGroupDataAndProfiles: %v", err)
	}
	if len(after.Profiles) != len(before.Profiles) {
		t.Fatalf("profiles after = %d, want %d", len(after.Profiles), len(before.Profiles))
	}
	if !subscription_mutex.TryLock() {
		t.Fatal("subscription mutex is still held")
	}
	subscription_mutex.Unlock()
}

func TestAutoUpdateSubscriptionLegacyHTTPFailsFast(t *testing.T) {
	t.Setenv("WHOISTHAT_TEST_MODE", "")
	cmd, pm, msgChan := newTestCmd(t)
	if err := cmd.DB.SaveGroup(structs.Group{
		Id:              1,
		Name:            "Legacy",
		SubscriptionUrl: "http://example.com/sub",
	}); err != nil {
		t.Fatalf("SaveGroup: %v", err)
	}

	ok, attempted := cmd.AutoUpdateSubscription(structs.UpdateSubscriptionData{GroupId: 1}, pm, true)
	if ok || !attempted {
		t.Fatalf("AutoUpdateSubscription = (%v, %v), want (false, true)", ok, attempted)
	}
	warn := waitForWarn(t, msgChan, "update-subscription-failed", time.Second)
	if !strings.Contains(warn.Content, "https") {
		t.Fatalf("warn content = %q", warn.Content)
	}
}
