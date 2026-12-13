package cmd

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
	"whoisthat-core/db"
	appconfig "whoisthat-core/lib/AppConfig"
	"whoisthat-core/lib/proxy/mainproxy"
	tunmode "whoisthat-core/lib/proxy/tun"
	"whoisthat-core/structs"
)

func newTestCmd(t *testing.T) (*Cmd, *mainproxy.ProxyManager, chan []byte) {
	t.Helper()
	testDB := &db.DB{Path: t.TempDir()}
	testDB.Initialize()

	pm := &mainproxy.ProxyManager{DB: testDB}
	pm.Init()

	msgChan := make(chan []byte, 100)
	var mu sync.Mutex
	broadcast := func(data []byte) {
		mu.Lock()
		defer mu.Unlock()
		select {
		case msgChan <- data:
		default:
		}
	}

	cmd := &Cmd{
		DB:        testDB,
		Broadcast: broadcast,
	}
	t.Cleanup(cmd.waitBackground)

	return cmd, pm, msgChan
}

func waitForMessage(t *testing.T, ch chan []byte, expectedMsg string, timeout time.Duration) []byte {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case data := <-ch:
			var raw struct {
				Msg string `json:"msg"`
			}
			if err := json.Unmarshal(data, &raw); err == nil && raw.Msg == expectedMsg {
				return data
			}
		case <-deadline:
			t.Fatalf("timed out waiting for message %q", expectedMsg)
			return nil
		}
	}
}

// waitBackgroundForTest waits for the subscription download that
// AddGroup/UpdateGroup start in the background, instead of guessing a
// wall-clock budget for its broadcast.
func waitBackgroundForTest(t *testing.T, cmd *Cmd) {
	t.Helper()
	cmd.waitBackground()
}

func TestSummaryApplicationStateUsesReply(t *testing.T) {
	cmd, pm, _ := newTestCmd(t)
	group, err := cmd.DB.AddGroup("Summary", "")
	if err != nil {
		t.Fatalf("AddGroup: %v", err)
	}
	for _, name := range []string{"p1", "p2"} {
		if _, err := cmd.DB.AddProfile(structs.DBAddProfileData{
			GroupId:  group.Id,
			Name:     name,
			Protocol: "vless",
			Uri:      "vless://" + name,
		}); err != nil {
			t.Fatalf("AddProfile(%s): %v", name, err)
		}
	}

	var replyMsg string
	var state structs.ApplicationState
	cmd.Reply = func(msg string, obj any) {
		replyMsg = msg
		state = obj.(structs.ApplicationState)
	}
	broadcast := make(chan struct{}, 1)
	cmd.Broadcast = func([]byte) {
		broadcast <- struct{}{}
	}

	cmd.GetApplicationState(structs.GetApplicationStateData{ProfileMode: "summary"}, pm, &tunmode.TunModeManager{})

	if replyMsg != "application-state" {
		t.Fatalf("reply msg = %q, want application-state", replyMsg)
	}
	if !state.ProfilesOmitted {
		t.Fatal("summary state must set ProfilesOmitted")
	}
	if len(state.Groups) != 1 {
		t.Fatalf("groups = %d, want 1", len(state.Groups))
	}
	if len(state.Groups[0].Profiles) != 0 {
		t.Fatal("summary state must not contain profiles")
	}
	if state.Groups[0].ProfileCount != 2 {
		t.Fatalf("ProfileCount = %d, want 2", state.Groups[0].ProfileCount)
	}
	select {
	case <-broadcast:
		t.Fatal("summary state must not be broadcast")
	default:
	}
}

func TestApplicationStateDoesNotWaitForConnectionMutex(t *testing.T) {
	t.Setenv("WHOISTHAT_TEST_MODE", "1")
	cmd, pm, _ := newTestCmd(t)
	tm := &tunmode.TunModeManager{}

	ConnectionMutex.Lock()
	defer ConnectionMutex.Unlock()

	done := make(chan struct{})
	go func() {
		defer close(done)
		cmd.GetApplicationState(
			structs.GetApplicationStateData{ProfileMode: "summary"},
			pm,
			tm,
		)
	}()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("GetApplicationState waited for ConnectionMutex")
	}
}

func TestGroupProfilesUsesRequestScopedReply(t *testing.T) {
	cmd, _, _ := newTestCmd(t)
	group, err := cmd.DB.AddGroup("Paged", "")
	if err != nil {
		t.Fatalf("AddGroup: %v", err)
	}
	profile, err := cmd.DB.AddProfile(structs.DBAddProfileData{
		GroupId:  group.Id,
		Name:     "p1",
		Protocol: "vless",
		Uri:      "vless://p1",
	})
	if err != nil {
		t.Fatalf("AddProfile: %v", err)
	}

	var got structs.GroupProfiles
	cmd.Reply = func(msg string, obj any) {
		if msg != "group-profiles" {
			t.Fatalf("reply msg = %q, want group-profiles", msg)
		}
		got = obj.(structs.GroupProfiles)
	}
	broadcast := make(chan struct{}, 1)
	cmd.Broadcast = func([]byte) { broadcast <- struct{}{} }

	cmd.GetGroupProfiles(structs.GetGroupProfilesData{GroupID: group.Id, Offset: 0, Limit: 10})

	if got.Total != 1 || len(got.Profiles) != 1 || got.Profiles[0].Id != profile.Id {
		t.Fatalf("page = %+v", got)
	}
	select {
	case <-broadcast:
		t.Fatal("group-profiles must not be broadcast")
	default:
	}
}

func TestListDBBackupsUsesRequestScopedReply(t *testing.T) {
	cmd := &Cmd{DB: &db.DB{Path: t.TempDir()}}
	broadcast := false
	cmd.Broadcast = func([]byte) { broadcast = true }

	var gotMsg string
	var gotObj any
	cmd.Reply = func(msg string, obj any) {
		gotMsg = msg
		gotObj = obj
	}

	cmd.ListDBBackups()

	if broadcast {
		t.Fatal("db-backups must not be broadcast")
	}
	if gotMsg != "db-backups" {
		t.Fatalf("reply msg = %q, want db-backups", gotMsg)
	}
	backups, ok := gotObj.(structs.DBBackups)
	if !ok {
		t.Fatalf("reply payload type = %T, want structs.DBBackups", gotObj)
	}
	if backups.Backups == nil || len(backups.Backups) != 0 {
		t.Fatalf("backups = %#v, want a non-nil empty slice", backups.Backups)
	}
}

func TestAddGroup_WithSubscriptionUrl_AutoUpdates(t *testing.T) {
	t.Setenv("WHOISTHAT_TEST_MODE", "1")
	cmd, pm, msgChan := newTestCmd(t)

	// Mock subscription server returning a valid base64 subscription
	profileURI := "vless://11111111-2222-3333-4444-555555555555@1.2.3.4:443?type=tcp&security=none#AutoSubServer\n"
	subContent := base64.StdEncoding.EncodeToString([]byte(profileURI))

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("subscription-userinfo", "upload=100; download=200; total=1000; expire=1700000000")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(subContent))
	}))
	defer ts.Close()

	cmd.AddGroup(structs.AddGroupData{
		Name:            "My Auto Sub",
		SubscriptionUrl: ts.URL,
	}, pm)
	waitBackgroundForTest(t, cmd)

	// 1. Should broadcast "group-added"
	waitForMessage(t, msgChan, "group-added", 2*time.Second)

	// 2. Should automatically trigger update and broadcast "subscription-updated"
	subUpdatedBytes := waitForMessage(t, msgChan, "subscription-updated", 3*time.Second)

	var subUpdated struct {
		Msg  string                      `json:"msg"`
		Data structs.SubscriptionUpdated `json:"data"`
	}
	if err := json.Unmarshal(subUpdatedBytes, &subUpdated); err != nil {
		t.Fatalf("failed to unmarshal subscription-updated: %v", err)
	}

	if len(subUpdated.Data.Profiles) != 1 {
		t.Fatalf("expected 1 profile, got %d", len(subUpdated.Data.Profiles))
	}
	if subUpdated.Data.Profiles[0].Name != "AutoSubServer" {
		t.Errorf("expected profile name 'AutoSubServer', got %q", subUpdated.Data.Profiles[0].Name)
	}
	if subUpdated.Data.Group.SubTotal != 1000 {
		t.Errorf("expected sub total 1000, got %d", subUpdated.Data.Group.SubTotal)
	}
}

func TestAddGroup_WithoutSubscriptionUrl_NoAutoUpdate(t *testing.T) {
	cmd, pm, msgChan := newTestCmd(t)

	cmd.AddGroup(structs.AddGroupData{
		Name:            "Manual Group",
		SubscriptionUrl: "",
	}, pm)

	// Should broadcast "group-added"
	waitForMessage(t, msgChan, "group-added", 2*time.Second)

	// Should NOT broadcast "subscription-updated"
	select {
	case data := <-msgChan:
		var raw struct {
			Msg string `json:"msg"`
		}
		_ = json.Unmarshal(data, &raw)
		if raw.Msg == "subscription-updated" {
			t.Fatalf("unexpected subscription-updated for empty subscription URL")
		}
	case <-time.After(300 * time.Millisecond):
		// Expected timeout, no update fired
	}
}

func TestUpdateGroup_UrlChanged_AutoUpdates(t *testing.T) {
	t.Setenv("WHOISTHAT_TEST_MODE", "1")
	cmd, pm, msgChan := newTestCmd(t)

	// First add an empty group
	cmd.AddGroup(structs.AddGroupData{
		Name:            "Initial Group",
		SubscriptionUrl: "",
	}, pm)
	waitForMessage(t, msgChan, "group-added", 2*time.Second)

	profileURI := "vless://22222222-3333-4444-5555-666666666666@5.6.7.8:443?type=tcp&security=none#UpdatedServer\n"
	subContent := base64.StdEncoding.EncodeToString([]byte(profileURI))

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(subContent))
	}))
	defer ts.Close()

	// Update the group with a new subscription URL
	cmd.UpdateGroup(structs.UpdateGroupData{
		Id:              1,
		Name:            "Renamed Group",
		SubscriptionUrl: ts.URL,
	}, pm)
	waitBackgroundForTest(t, cmd)

	waitForMessage(t, msgChan, "group-updated", 2*time.Second)
	subUpdatedBytes := waitForMessage(t, msgChan, "subscription-updated", 3*time.Second)

	var subUpdated struct {
		Msg  string                      `json:"msg"`
		Data structs.SubscriptionUpdated `json:"data"`
	}
	if err := json.Unmarshal(subUpdatedBytes, &subUpdated); err != nil {
		t.Fatalf("failed to unmarshal subscription-updated: %v", err)
	}
	if len(subUpdated.Data.Profiles) != 1 {
		t.Fatalf("expected 1 profile, got %d", len(subUpdated.Data.Profiles))
	}
	if subUpdated.Data.Profiles[0].Name != "UpdatedServer" {
		t.Errorf("expected profile name 'UpdatedServer', got %q", subUpdated.Data.Profiles[0].Name)
	}
}

func TestUpdateSubscription_ExtractsHappRouting(t *testing.T) {
	t.Setenv("WHOISTHAT_TEST_MODE", "1")
	cmd, pm, msgChan := newTestCmd(t)

	happJSON := `{"Name":"HappProvider","GlobalProxy":true,"LastUpdated":"1000","ProxySites":["google.com"]}`
	happB64 := base64.StdEncoding.EncodeToString([]byte(happJSON))
	happLink := "happ://routing/onadd/" + happB64

	profileURI := "vless://22222222-3333-4444-5555-666666666666@5.6.7.8:443?type=tcp&security=none#Server1\n"
	subContent := base64.StdEncoding.EncodeToString([]byte(profileURI))

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Routing", happLink)
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(subContent))
	}))
	defer ts.Close()

	cmd.AddGroup(structs.AddGroupData{
		Name:            "HappGroup",
		SubscriptionUrl: ts.URL,
	}, pm)
	waitBackgroundForTest(t, cmd)
	waitForMessage(t, msgChan, "group-added", 2*time.Second)

	subUpdatedBytes := waitForMessage(t, msgChan, "subscription-updated", 3*time.Second)
	var subUpdated struct {
		Msg  string                      `json:"msg"`
		Data structs.SubscriptionUpdated `json:"data"`
	}
	if err := json.Unmarshal(subUpdatedBytes, &subUpdated); err != nil {
		t.Fatalf("failed to unmarshal subscription-updated: %v", err)
	}

	if len(subUpdated.Data.Profiles) != 1 {
		t.Fatalf("expected 1 proxy profile, got %d", len(subUpdated.Data.Profiles))
	}
	if len(subUpdated.Data.RoutingProfiles) != 1 {
		t.Fatalf("expected 1 routing profile, got %d", len(subUpdated.Data.RoutingProfiles))
	}
	rp := subUpdated.Data.RoutingProfiles[0]
	if rp.Name != "HappProvider" {
		t.Errorf("expected routing profile name 'HappProvider', got %q", rp.Name)
	}
	if !rp.Active {
		t.Errorf("expected routing profile to be active because of onadd, got active=%v", rp.Active)
	}
}

func TestHappRoutingCommands_CRUD_Lifecycle(t *testing.T) {
	cmd, pm, msgChan := newTestCmd(t)

	// 1. Add a group
	groupAdded, err := cmd.DB.AddGroup("TestGroup", "")
	if err != nil {
		t.Fatalf("failed to add group: %v", err)
	}
	gid := groupAdded.Id

	// 2. Import routing link via cmd.ImportHappRouting
	linkJSON := `{"Name":"CustomRoute","GlobalProxy":"true","DirectSites":["geosite:cn"],"ProxySites":["domain:google.com"]}`
	linkB64 := base64.StdEncoding.EncodeToString([]byte(linkJSON))
	happLink := "happ://routing/add/" + linkB64

	cmd.ImportHappRouting(structs.ImportHappRoutingData{
		GroupId: gid,
		Link:    happLink,
	}, pm)

	subUpdatedBytes := waitForMessage(t, msgChan, "subscription-updated", 2*time.Second)
	var subUpdated struct {
		Msg  string                      `json:"msg"`
		Data structs.SubscriptionUpdated `json:"data"`
	}
	if err := json.Unmarshal(subUpdatedBytes, &subUpdated); err != nil {
		t.Fatalf("failed to unmarshal subscription-updated: %v", err)
	}
	if len(subUpdated.Data.RoutingProfiles) != 1 {
		t.Fatalf("expected 1 routing profile, got %d", len(subUpdated.Data.RoutingProfiles))
	}
	rp := subUpdated.Data.RoutingProfiles[0]
	if rp.Name != "CustomRoute" {
		t.Errorf("expected CustomRoute, got %s", rp.Name)
	}
	if !rp.Active {
		t.Errorf("first add profile with no active profile should become active")
	}

	// 3. Set routing mode to "manual"
	cmd.SetGroupRoutingMode(structs.SetGroupRoutingModeData{
		GroupId: gid,
		Mode:    "manual",
	}, pm)

	grpUpdatedBytes := waitForMessage(t, msgChan, "group-updated", 2*time.Second)
	var grpUpdated struct {
		Msg  string        `json:"msg"`
		Data structs.Group `json:"data"`
	}
	if err := json.Unmarshal(grpUpdatedBytes, &grpUpdated); err != nil {
		t.Fatalf("failed to unmarshal group-updated: %v", err)
	}
	if grpUpdated.Data.RoutingMode != "manual" {
		t.Errorf("expected RoutingMode 'manual', got %q", grpUpdated.Data.RoutingMode)
	}

	// Invalid routing mode should trigger warn
	cmd.SetGroupRoutingMode(structs.SetGroupRoutingModeData{
		GroupId: gid,
		Mode:    "invalid-mode",
	}, pm)
	waitForMessage(t, msgChan, "warn", 2*time.Second)

	// 4. Deactivate routing profile with "off"
	cmd.SetActiveRoutingProfile(structs.SetActiveRoutingProfileData{
		GroupId:   gid,
		ProfileId: "off",
	}, pm)

	grpUpdatedBytes2 := waitForMessage(t, msgChan, "group-updated", 2*time.Second)
	var grpUpdated2 struct {
		Msg  string        `json:"msg"`
		Data structs.Group `json:"data"`
	}
	if err := json.Unmarshal(grpUpdatedBytes2, &grpUpdated2); err != nil {
		t.Fatalf("failed to unmarshal group-updated: %v", err)
	}
	if grpUpdated2.Data.ActiveRoutingProfileId != "" {
		t.Errorf("expected active routing profile to be empty after 'off', got %q", grpUpdated2.Data.ActiveRoutingProfileId)
	}

	// Reactivate profile
	cmd.SetActiveRoutingProfile(structs.SetActiveRoutingProfileData{
		GroupId:   gid,
		ProfileId: rp.Id,
	}, pm)
	grpUpdatedBytes3 := waitForMessage(t, msgChan, "group-updated", 2*time.Second)
	var grpUpdated3 struct {
		Msg  string        `json:"msg"`
		Data structs.Group `json:"data"`
	}
	if err := json.Unmarshal(grpUpdatedBytes3, &grpUpdated3); err != nil {
		t.Fatalf("failed to unmarshal group-updated: %v", err)
	}
	if grpUpdated3.Data.ActiveRoutingProfileId != rp.Id {
		t.Errorf("expected active routing profile to be %q, got %q", rp.Id, grpUpdated3.Data.ActiveRoutingProfileId)
	}

	// 5. Delete routing profile
	cmd.DeleteRoutingProfile(structs.DeleteRoutingProfileData{
		GroupId:   gid,
		ProfileId: rp.Id,
	}, pm)

	subUpdatedBytes2 := waitForMessage(t, msgChan, "subscription-updated", 2*time.Second)
	var subUpdated2 struct {
		Msg  string                      `json:"msg"`
		Data structs.SubscriptionUpdated `json:"data"`
	}
	if err := json.Unmarshal(subUpdatedBytes2, &subUpdated2); err != nil {
		t.Fatalf("failed to unmarshal subscription-updated: %v", err)
	}
	if len(subUpdated2.Data.RoutingProfiles) != 0 {
		t.Errorf("expected 0 routing profiles after delete, got %d", len(subUpdated2.Data.RoutingProfiles))
	}
	if subUpdated2.Data.Group.ActiveRoutingProfileId != "" {
		t.Errorf("expected active routing profile to be empty after delete, got %q", subUpdated2.Data.Group.ActiveRoutingProfileId)
	}
}

func TestDecodeProfileTitle(t *testing.T) {
	plain := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	cases := []struct{ in, want string }{
		{"base64:" + plain("Tuqise"), "Tuqise"},
		{"base64:" + base64.RawStdEncoding.EncodeToString([]byte("@OutlineKeysRobot")), "@OutlineKeysRobot"},
		{`  "Plain Provider"  `, "Plain Provider"},
		{`"base64:` + plain("Quoted") + `"`, "Quoted"},
		{"base64:not-valid-*", ""},
		{"", ""},
	}
	for _, c := range cases {
		if got := decodeProfileTitle(c.in); got != c.want {
			t.Errorf("decodeProfileTitle(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func subTestServer(t *testing.T, title string) *httptest.Server {
	t.Helper()
	profileURI := "vless://11111111-2222-3333-4444-555555555555@1.2.3.4:443?type=tcp&security=none#Node\n"
	content := base64.StdEncoding.EncodeToString([]byte(profileURI))
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if title != "" {
			w.Header().Set("profile-title", title)
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(content))
	}))
	t.Cleanup(ts.Close)
	return ts
}

func TestUpdateSubscriptionUsesProfileTitle(t *testing.T) {
	t.Setenv("WHOISTHAT_TEST_MODE", "1")
	cmd, pm, msgChan := newTestCmd(t)
	ts := subTestServer(t, "base64:"+base64.StdEncoding.EncodeToString([]byte("Provider One")))

	cmd.AddGroup(structs.AddGroupData{SubscriptionUrl: ts.URL}, pm)
	waitBackgroundForTest(t, cmd)
	waitForMessage(t, msgChan, "group-added", 2*time.Second)
	raw := waitForMessage(t, msgChan, "subscription-updated", 3*time.Second)
	var updated struct {
		Data structs.SubscriptionUpdated `json:"data"`
	}
	if err := json.Unmarshal(raw, &updated); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if updated.Data.Group.Name != "Provider One" || updated.Data.Group.SubName != "Provider One" {
		t.Errorf("group = %q/%q, want Provider One", updated.Data.Group.Name, updated.Data.Group.SubName)
	}
}

func TestSubscriptionTitleFallsBackToHostAndRenameSurvives(t *testing.T) {
	t.Setenv("WHOISTHAT_TEST_MODE", "1")
	cmd, pm, msgChan := newTestCmd(t)
	ts := subTestServer(t, "")

	cmd.AddGroup(structs.AddGroupData{SubscriptionUrl: ts.URL}, pm)
	waitBackgroundForTest(t, cmd)
	waitForMessage(t, msgChan, "group-added", 2*time.Second)
	raw := waitForMessage(t, msgChan, "subscription-updated", 3*time.Second)
	var updated struct {
		Data structs.SubscriptionUpdated `json:"data"`
	}
	if err := json.Unmarshal(raw, &updated); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	gid := updated.Data.GroupId
	if updated.Data.Group.Name != "127.0.0.1" {
		t.Fatalf("fallback name = %q, want host 127.0.0.1", updated.Data.Group.Name)
	}

	cmd.UpdateGroup(structs.UpdateGroupData{Id: gid, Name: "Mine", SubscriptionUrl: ts.URL}, pm)
	waitForMessage(t, msgChan, "group-updated", 2*time.Second)

	cmd.UpdateSubscription(structs.UpdateSubscriptionData{GroupId: gid}, pm)
	raw = waitForMessage(t, msgChan, "subscription-updated", 3*time.Second)
	if err := json.Unmarshal(raw, &updated); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if updated.Data.Group.Name != "Mine" {
		t.Errorf("manual name overwritten by refresh: %q", updated.Data.Group.Name)
	}

	// Empty name resets to the provider fallback.
	cmd.UpdateGroup(structs.UpdateGroupData{Id: gid, SubscriptionUrl: ts.URL}, pm)
	raw = waitForMessage(t, msgChan, "group-updated", 2*time.Second)
	var grp struct {
		Data structs.Group `json:"data"`
	}
	if err := json.Unmarshal(raw, &grp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if grp.Data.Name != "127.0.0.1" {
		t.Errorf("reset name = %q, want 127.0.0.1", grp.Data.Name)
	}
}

func jsonSubscriptionFixture() string {
	return `[
  {"remarks":"Berlin","outbounds":[{"tag":"proxy","protocol":"vless","settings":{"vnext":[{"address":"berlin.example","port":443}]}}]},
  {"remarks":"Paris","outbounds":[{"tag":"proxy","protocol":"trojan","settings":{"servers":[{"address":"paris.example","port":8443}]}}]}
]`
}

func TestUpdateSubscriptionPrefersJSONFormat(t *testing.T) {
	t.Setenv("WHOISTHAT_TEST_MODE", "1")
	cmd, pm, msgChan := newTestCmd(t)

	linkList := base64.StdEncoding.EncodeToString([]byte(
		"vless://22222222-3333-4444-5555-666666666666@5.6.7.8:443?type=tcp&security=none#UriOnly\n",
	))

	var requested []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested = append(requested, r.URL.Path)
		if r.URL.Path == "/json" {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(jsonSubscriptionFixture()))
			return
		}
		w.Write([]byte(linkList))
	}))
	defer ts.Close()

	cmd.AddGroup(structs.AddGroupData{Name: "JSON", SubscriptionUrl: ts.URL}, pm)
	waitBackgroundForTest(t, cmd)
	waitForMessage(t, msgChan, "group-added", 2*time.Second)
	raw := waitForMessage(t, msgChan, "subscription-updated", 3*time.Second)

	var updated struct {
		Data structs.SubscriptionUpdated `json:"data"`
	}
	if err := json.Unmarshal(raw, &updated); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(updated.Data.Profiles) != 2 {
		t.Fatalf("profiles = %d, want 2 JSON configs", len(updated.Data.Profiles))
	}
	if updated.Data.Group.SubscriptionFormat != "json" {
		t.Errorf("subscription format = %q, want json", updated.Data.Group.SubscriptionFormat)
	}
	for _, p := range updated.Data.Profiles {
		if !p.Managed {
			t.Errorf("profile %s is not managed", p.Name)
		}
		if _, err := cmd.DB.LoadProfileXrayConfig(p.GroupId, p.Id); err != nil {
			t.Errorf("missing stored config for %s: %v", p.Name, err)
		}
	}
	if len(requested) == 0 || requested[0] != "/json" {
		t.Errorf("JSON endpoint was not probed first: %v", requested)
	}
}

func TestUpdateSubscriptionFallsBackWhenJSONMissing(t *testing.T) {
	t.Setenv("WHOISTHAT_TEST_MODE", "1")
	cmd, pm, msgChan := newTestCmd(t)

	linkList := base64.StdEncoding.EncodeToString([]byte(
		"vless://22222222-3333-4444-5555-666666666666@5.6.7.8:443?type=tcp&security=none#UriOnly\n",
	))

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/json" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(linkList))
	}))
	defer ts.Close()

	cmd.AddGroup(structs.AddGroupData{Name: "URI", SubscriptionUrl: ts.URL}, pm)
	waitBackgroundForTest(t, cmd)
	waitForMessage(t, msgChan, "group-added", 2*time.Second)
	raw := waitForMessage(t, msgChan, "subscription-updated", 3*time.Second)

	var updated struct {
		Data structs.SubscriptionUpdated `json:"data"`
	}
	if err := json.Unmarshal(raw, &updated); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(updated.Data.Profiles) != 1 || updated.Data.Profiles[0].Managed {
		t.Fatalf("expected one share-link profile, got %+v", updated.Data.Profiles)
	}
	if updated.Data.Group.SubscriptionFormat != "uri" {
		t.Errorf("subscription format = %q, want uri", updated.Data.Group.SubscriptionFormat)
	}
}

func TestJSONGroupRejectsProviderRoutingChanges(t *testing.T) {
	cmd, pm, msgChan := newTestCmd(t)
	added, err := cmd.DB.AddGroup("JSON", "")
	if err != nil {
		t.Fatalf("AddGroup: %v", err)
	}
	group, err := cmd.DB.LoadGroupConfig(added.Id)
	if err != nil {
		t.Fatalf("LoadGroupConfig: %v", err)
	}
	group.SubscriptionFormat = "json"
	if err := cmd.DB.SaveGroup(group); err != nil {
		t.Fatalf("SaveGroup: %v", err)
	}

	cmd.SetGroupRoutingMode(structs.SetGroupRoutingModeData{GroupId: group.Id, Mode: "manual"}, pm)
	raw := waitForMessage(t, msgChan, "warn", 2*time.Second)
	var warning struct {
		Data structs.Warning `json:"data"`
	}
	if err := json.Unmarshal(raw, &warning); err != nil {
		t.Fatalf("unmarshal warning: %v", err)
	}
	if warning.Data.Key != "set-group-routing-mode-failed" {
		t.Errorf("warning key = %q, want set-group-routing-mode-failed", warning.Data.Key)
	}

	link := "happ://routing/add/" + base64.StdEncoding.EncodeToString([]byte(`{"Name":"X"}`))
	cmd.ImportHappRouting(structs.ImportHappRoutingData{GroupId: group.Id, Link: link}, pm)
	raw = waitForMessage(t, msgChan, "warn", 2*time.Second)
	if err := json.Unmarshal(raw, &warning); err != nil {
		t.Fatalf("unmarshal warning: %v", err)
	}
	if warning.Data.Key != "import-happ-routing-failed" {
		t.Errorf("warning key = %q, want import-happ-routing-failed", warning.Data.Key)
	}
}

func TestSubscriptionJSONURLPreservesQuery(t *testing.T) {
	got, ok := subscriptionJSONURL("https://example.com/sub/token?x=1")
	if !ok || got != "https://example.com/sub/token/json?x=1" {
		t.Fatalf("subscriptionJSONURL = %q, %v", got, ok)
	}
	if _, ok := subscriptionJSONURL("https://example.com/sub/token/json"); ok {
		t.Fatal("already-JSON URL must not be probed again")
	}
}

func TestSetAntiDPI(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("XDG_DATA_HOME", dir)
	appconfig.LoadConfig()

	cmd, _, msgChan := newTestCmd(t)
	cfg := structs.AntiDPIConfig{
		Fragment: structs.AntiDPIFragment{
			Enabled:  true,
			Packets:  "1-2",
			Length:   "100-200",
			Interval: "10-20",
		},
		Noise: structs.AntiDPINoise{
			Enabled: true,
			Type:    "hex",
			Packet:  "00ff",
			Delay:   "10-16",
		},
	}
	cmd.SetAntiDPI(structs.SetAntiDPIData{Config: cfg})
	raw := waitForMessage(t, msgChan, "anti-dpi-updated", 2*time.Second)
	var updated struct {
		Data structs.AntiDPIUpdated `json:"data"`
	}
	if err := json.Unmarshal(raw, &updated); err != nil {
		t.Fatalf("unmarshal anti-dpi-updated: %v", err)
	}
	if !updated.Data.Config.Fragment.Enabled || updated.Data.Config.Fragment.Packets != "1-2" {
		t.Errorf("fragment not applied: %+v", updated.Data.Config.Fragment)
	}
	if updated.Data.Config.Noise.Type != "hex" || updated.Data.Config.Noise.Packet != "00ff" {
		t.Errorf("noise not applied: %+v", updated.Data.Config.Noise)
	}
}

func TestSetAntiDPIRejectsInvalid(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("XDG_DATA_HOME", dir)
	appconfig.LoadConfig()

	cmd, _, msgChan := newTestCmd(t)
	cfg := structs.AntiDPIConfig{
		Fragment: structs.AntiDPIFragment{Packets: "0-1", Length: "100-200", Interval: "10-20"},
		Noise:    structs.AntiDPINoise{Type: "rand", Packet: "50-100", Delay: "10-16"},
	}
	cmd.SetAntiDPI(structs.SetAntiDPIData{Config: cfg})
	raw := waitForMessage(t, msgChan, "warn", 2*time.Second)
	var warning struct {
		Data structs.Warning `json:"data"`
	}
	if err := json.Unmarshal(raw, &warning); err != nil {
		t.Fatalf("unmarshal warning: %v", err)
	}
	if warning.Data.Key != "set-anti-dpi-failed" {
		t.Errorf("warning key = %q, want set-anti-dpi-failed", warning.Data.Key)
	}
}
