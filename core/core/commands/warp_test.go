package cmd

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"whoisthat-core/db"
	"whoisthat-core/lib"
	"whoisthat-core/lib/logger"
	"whoisthat-core/lib/proxy/mainproxy"
	tunmode "whoisthat-core/lib/proxy/tun"
	"whoisthat-core/lib/warp"
	"whoisthat-core/structs"
)

type warpFrame struct {
	Msg  string          `json:"msg"`
	Data json.RawMessage `json:"data"`
	ID   string          `json:"id"`
}

type warpCmdEnv struct {
	t          *testing.T
	db         *db.DB
	pm         *mainproxy.ProxyManager
	tm         *tunmode.TunModeManager
	mu         sync.Mutex
	broadcasts [][]byte
	replies    [][]byte
	cmd        *Cmd
}

func newWarpCmdEnv(t *testing.T, database *db.DB) *warpCmdEnv {
	t.Helper()
	t.Setenv("WHOISTHAT_TEST_MODE", "1")
	if database == nil {
		database = &db.DB{Path: t.TempDir()}
		database.Initialize()
	}
	env := &warpCmdEnv{
		t:  t,
		db: database,
		pm: &mainproxy.ProxyManager{DB: database},
		tm: &tunmode.TunModeManager{},
	}
	env.cmd = &Cmd{
		DB:        database,
		RequestID: "req1",
		Broadcast: env.recordBroadcast,
		Reply:     env.recordReply,
	}
	return env
}

func (e *warpCmdEnv) recordBroadcast(b []byte) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.broadcasts = append(e.broadcasts, append([]byte(nil), b...))
}

func (e *warpCmdEnv) recordReply(msg string, obj any) {
	b := lib.CreateJsonNotificationWithID(msg, obj, e.cmd.RequestID)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.replies = append(e.replies, b)
}

func (e *warpCmdEnv) resetFrames() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.broadcasts = nil
	e.replies = nil
}

func decodeWarpFrames(t *testing.T, raws [][]byte) []warpFrame {
	t.Helper()
	out := make([]warpFrame, 0, len(raws))
	for _, b := range raws {
		var f warpFrame
		if err := json.Unmarshal(b, &f); err != nil {
			t.Fatalf("bad frame %s: %v", b, err)
		}
		out = append(out, f)
	}
	return out
}

func (e *warpCmdEnv) broadcastFrames() []warpFrame {
	e.mu.Lock()
	defer e.mu.Unlock()
	return decodeWarpFrames(e.t, append([][]byte(nil), e.broadcasts...))
}

func (e *warpCmdEnv) replyFrames() []warpFrame {
	e.mu.Lock()
	defer e.mu.Unlock()
	return decodeWarpFrames(e.t, append([][]byte(nil), e.replies...))
}

func (e *warpCmdEnv) rawReplyAndBroadcast() []byte {
	e.mu.Lock()
	defer e.mu.Unlock()
	parts := append([][]byte{}, e.replies...)
	parts = append(parts, e.broadcasts...)
	return bytes.Join(parts, []byte("\n"))
}

func findLastFrame(frames []warpFrame, msg string) *warpFrame {
	for i := len(frames) - 1; i >= 0; i-- {
		if frames[i].Msg == msg {
			return &frames[i]
		}
	}
	return nil
}

func countFrames(frames []warpFrame, msg string) int {
	n := 0
	for _, f := range frames {
		if f.Msg == msg {
			n++
		}
	}
	return n
}

func warpEnvProfile(t *testing.T, endpoint string) structs.WarpProfile {
	t.Helper()
	return structs.WarpProfile{
		PrivateKey:    base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")),
		Addresses:     []string{"172.16.0.2/32", "2606:4700:110:8000::2/128"},
		PeerPublicKey: base64.StdEncoding.EncodeToString([]byte("abcdef0123456789abcdef0123456789")),
		Endpoint:      endpoint,
		MTU:           1280,
	}
}

func warpEnvINI(p structs.WarpProfile) string {
	return "[Interface]\nPrivateKey = " + p.PrivateKey + "\nAddress = " + strings.Join(p.Addresses, ", ") +
		"\nMTU = 1280\n[Peer]\nPublicKey = " + p.PeerPublicKey + "\nEndpoint = " + p.Endpoint + "\nAllowedIPs = 0.0.0.0/0, ::/0\n"
}

func warpBoolPtr(b bool) *bool { return &b }

func warpStateFromFrame(t *testing.T, f *warpFrame) structs.WarpState {
	t.Helper()
	var wu structs.WarpUpdated
	if err := json.Unmarshal(f.Data, &wu); err != nil {
		t.Fatalf("decode warp-updated data %s: %v", f.Data, err)
	}
	return wu.State
}

func assertNoWarpSecrets(t *testing.T, raw []byte, prof structs.WarpProfile) {
	t.Helper()
	s := string(raw)
	for _, secret := range []string{prof.PrivateKey, prof.PeerPublicKey, prof.PeerPreSharedKey} {
		if secret != "" && strings.Contains(s, secret) {
			t.Fatalf("key material leaked into IPC frame JSON: found secret in %s", s)
		}
	}
}

func TestSetWarpImportToggleAndBroadcast(t *testing.T) {
	env := newWarpCmdEnv(t, nil)
	prof := warpEnvProfile(t, "162.159.192.1:2408")

	// Import without enabled: Enabled=false default, Configured=true.
	env.cmd.SetWarp(structs.SetWarpData{WireGuardConfig: warpEnvINI(prof)}, env.pm, env.tm)

	rf := env.replyFrames()
	bf := env.broadcastFrames()
	wu := findLastFrame(rf, "warp-updated")
	if wu == nil {
		t.Fatalf("no warp-updated reply, got %+v", rf)
	}
	if wu.ID != "req1" {
		t.Errorf("warp-updated id = %q, want req1 (request-scoped)", wu.ID)
	}
	if countFrames(bf, "warp-updated") != 0 {
		t.Fatal("warp-updated was broadcast — must be request-scoped only")
	}
	st := warpStateFromFrame(t, wu)
	if st.Enabled || !st.Configured || st.MTU != 1280 || st.Error != "" {
		t.Errorf("import state = %+v", st)
	}

	appFrame := findLastFrame(bf, "application-state")
	if appFrame == nil {
		t.Fatalf("no application-state broadcast, got %+v", bf)
	}
	var appData map[string]json.RawMessage
	if err := json.Unmarshal(appFrame.Data, &appData); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"warp", "tun-status", "ipc_features", "db_status"} {
		if _, ok := appData[key]; !ok {
			t.Errorf("application-state missing %q", key)
		}
	}
	var feats []string
	_ = json.Unmarshal(appData["ipc_features"], &feats)
	hasWarp := false
	for _, f := range feats {
		if f == "warp" {
			hasWarp = true
		}
	}
	if !hasWarp {
		t.Errorf("ipc_features %v missing warp", feats)
	}
	var appWarp structs.WarpState
	_ = json.Unmarshal(appData["warp"], &appWarp)
	if !reflect.DeepEqual(appWarp, st) {
		t.Errorf("application-state warp %+v != warp-updated state %+v", appWarp, st)
	}

	assertNoWarpSecrets(t, env.rawReplyAndBroadcast(), prof)

	// enable=true toggles.
	env.resetFrames()
	env.cmd.SetWarp(structs.SetWarpData{Enabled: warpBoolPtr(true)}, env.pm, env.tm)
	if got := warpStateFromFrame(t, findLastFrame(env.replyFrames(), "warp-updated")); !got.Enabled {
		t.Errorf("enable=true state = %+v", got)
	}

	// Import + enabled:true in one call, then replace profile with Enabled:nil keeps Enabled=true.
	prof2 := warpEnvProfile(t, "162.159.193.5:2408")
	prof2.PeerPreSharedKey = base64.StdEncoding.EncodeToString([]byte("99999999999999999999999999999999"))
	// Use a distinct valid key for profile2 (reuse psk as key is fine for 32-byte validation, keep separate).
	prof2.PrivateKey = base64.StdEncoding.EncodeToString([]byte("ZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZ"))
	prof2.PeerPreSharedKey = base64.StdEncoding.EncodeToString([]byte("pppppppppppppppppppppppppppppppp"))
	if err := warp.ValidateWarpProfile(&prof2); err != nil {
		t.Fatalf("prof2 invalid: %v", err)
	}
	env.resetFrames()
	env.cmd.SetWarp(structs.SetWarpData{WireGuardConfig: warpEnvINI(prof2), Enabled: warpBoolPtr(true)}, env.pm, env.tm)
	st2 := warpStateFromFrame(t, findLastFrame(env.replyFrames(), "warp-updated"))
	if !st2.Enabled || st2.Endpoint != "162.159.193.5:2408" {
		t.Errorf("import+enable state = %+v", st2)
	}

	prof3 := warpEnvProfile(t, "162.159.194.7:2408")
	env.cmd.SetWarp(structs.SetWarpData{WireGuardConfig: warpEnvINI(prof3)}, env.pm, env.tm)
	st3 := warpStateFromFrame(t, findLastFrame(env.replyFrames(), "warp-updated"))
	if !st3.Enabled {
		t.Errorf("replacing profile with Enabled:nil should keep previous Enabled=true: %+v", st3)
	}

	// PreSharedKey must never appear in frames.
	env.cmd.SetWarp(structs.SetWarpData{WireGuardConfig: warpEnvINI(prof2)}, env.pm, env.tm)
	assertNoWarpSecrets(t, env.rawReplyAndBroadcast(), prof2)

	// warp-updated struct serialized directly never carries keys either.
	wuJSON, _ := json.Marshal(structs.WarpUpdated{State: env.pm.GetWarpState()})
	assertNoWarpSecrets(t, wuJSON, prof2)
}

func TestSetWarpNoProfileAndValidationErrors(t *testing.T) {
	warpFileExists := func(d *db.DB) bool {
		_, err := os.Stat(filepath.Join(d.Path, "warp.json"))
		return err == nil
	}
	lastWarnKey := func(t *testing.T, f warpFrame) string {
		t.Helper()
		var w structs.Warning
		if err := json.Unmarshal(f.Data, &w); err != nil {
			t.Fatal(err)
		}
		return w.Key
	}

	t.Run("enable without profile fails and creates no file", func(t *testing.T) {
		env := newWarpCmdEnv(t, nil)
		env.cmd.SetWarp(structs.SetWarpData{Enabled: warpBoolPtr(true)}, env.pm, env.tm)
		rf := env.replyFrames()
		if findLastFrame(rf, "warp-updated") != nil {
			t.Fatal("unexpected warp-updated for enable without profile")
		}
		warn := findLastFrame(rf, "warn")
		if warn == nil || lastWarnKey(t, *warn) != "set-warp-failed" {
			t.Fatalf("expected set-warp-failed warn, got %+v", rf)
		}
		if warpFileExists(env.db) {
			t.Fatal("warp.json created by failed enable without profile")
		}
		if st := env.pm.GetWarpState(); st.Error != "" || st.Configured {
			t.Errorf("unexpected warp.error for not-configured state: %+v", st)
		}
	})

	t.Run("disable without profile is noop success and creates no file", func(t *testing.T) {
		env := newWarpCmdEnv(t, nil)
		env.resetFrames()
		env.cmd.SetWarp(structs.SetWarpData{Enabled: warpBoolPtr(false)}, env.pm, env.tm)
		st := warpStateFromFrame(t, findLastFrame(env.replyFrames(), "warp-updated"))
		if st.Enabled || st.Configured {
			t.Errorf("disable noop state = %+v", st)
		}
		if warpFileExists(env.db) {
			t.Fatal("warp.json created by disable without profile")
		}
	})

	t.Run("invalid configs rejected without file change or app-state broadcast", func(t *testing.T) {
		env := newWarpCmdEnv(t, nil)
		good := warpEnvProfile(t, "162.159.192.1:2408")
		if err := env.db.SaveWarp(structs.WarpRecord{Enabled: true, Profile: good}); err != nil {
			t.Fatal(err)
		}
		before, _ := os.ReadFile(filepath.Join(env.db.Path, "warp.json"))

		mtuBad := warpEnvINI(good)
		mtuBad = strings.ReplaceAll(mtuBad, "MTU = 1280", "MTU = 1400")
		badKey := strings.Replace(warpEnvINI(good), good.PrivateKey, "not-a-valid-key", 1)
		oversize := strings.Repeat("a", 17*1024)

		for _, badCfg := range []string{mtuBad, badKey, oversize} {
			env.resetFrames()
			env.cmd.SetWarp(structs.SetWarpData{WireGuardConfig: badCfg}, env.pm, env.tm)
			rf := env.replyFrames()
			warn := findLastFrame(rf, "warn")
			if warn == nil || lastWarnKey(t, *warn) != "set-warp-failed" {
				t.Fatalf("expected set-warp-failed for invalid config, got %+v", rf)
			}
			if countFrames(env.broadcastFrames(), "application-state") != 0 {
				t.Fatal("invalid config broadcast application-state")
			}
			if findLastFrame(rf, "warp-updated") != nil {
				t.Fatal("invalid config produced warp-updated")
			}
			after, _ := os.ReadFile(filepath.Join(env.db.Path, "warp.json"))
			if !bytes.Equal(before, after) {
				t.Fatal("invalid config modified warp.json")
			}
			if strings.Contains(string(env.rawReplyAndBroadcast()), good.PrivateKey) {
				t.Fatal("error leaked private key")
			}
		}
	})

	t.Run("clear combined with enabled or config rejected", func(t *testing.T) {
		env := newWarpCmdEnv(t, nil)
		prof := warpEnvProfile(t, "162.159.192.1:2408")
		if err := env.db.SaveWarp(structs.WarpRecord{Enabled: true, Profile: prof}); err != nil {
			t.Fatal(err)
		}
		for _, d := range []structs.SetWarpData{
			{Clear: true, Enabled: warpBoolPtr(false)},
			{Clear: true, Enabled: warpBoolPtr(true)},
			{Clear: true, WireGuardConfig: warpEnvINI(prof)},
		} {
			env.resetFrames()
			env.cmd.SetWarp(d, env.pm, env.tm)
			warn := findLastFrame(env.replyFrames(), "warn")
			if warn == nil || lastWarnKey(t, *warn) != "set-warp-failed" {
				t.Fatalf("expected set-warp-failed for %+v, got %+v", d, env.replyFrames())
			}
			if countFrames(env.broadcastFrames(), "application-state") != 0 {
				t.Fatal("rejected clear combination broadcast application-state")
			}
		}
		rec, found, err := env.db.LoadWarp()
		if err != nil || !found || !rec.Enabled || rec.Profile.PrivateKey != prof.PrivateKey {
			t.Fatalf("clear combination modified stored record: %+v found=%v err=%v", rec, found, err)
		}
	})

	t.Run("nil Reply falls back to broadcast warn without panic", func(t *testing.T) {
		env := newWarpCmdEnv(t, nil)
		env.cmd.Reply = nil
		env.cmd.SetWarp(structs.SetWarpData{Enabled: warpBoolPtr(true)}, env.pm, env.tm)
		warn := findLastFrame(env.broadcastFrames(), "warn")
		if warn == nil {
			t.Fatal("expected fallback broadcast warn when Reply is nil")
		}
	})
}

func TestSetWarpClearCorruptAndDegraded(t *testing.T) {
	t.Run("clear removes profile and is idempotent", func(t *testing.T) {
		env := newWarpCmdEnv(t, nil)
		prof := warpEnvProfile(t, "162.159.192.1:2408")
		env.cmd.SetWarp(structs.SetWarpData{WireGuardConfig: warpEnvINI(prof), Enabled: warpBoolPtr(true)}, env.pm, env.tm)
		env.resetFrames()
		env.cmd.SetWarp(structs.SetWarpData{Clear: true}, env.pm, env.tm)
		st := warpStateFromFrame(t, findLastFrame(env.replyFrames(), "warp-updated"))
		if st.Enabled || st.Configured || st.Active {
			t.Errorf("cleared state = %+v", st)
		}
		if findLastFrame(env.broadcastFrames(), "application-state") == nil {
			t.Fatal("clear did not broadcast application-state")
		}
		if _, err := os.Stat(filepath.Join(env.db.Path, "warp.json")); !os.IsNotExist(err) {
			t.Fatalf("warp.json still exists after clear: %v", err)
		}
		// Second clear is idempotent.
		env.cmd.SetWarp(structs.SetWarpData{Clear: true}, env.pm, env.tm)
		if st := warpStateFromFrame(t, findLastFrame(env.replyFrames(), "warp-updated")); st.Configured || st.Enabled {
			t.Errorf("second clear state = %+v", st)
		}
	})

	t.Run("clear resets plaintext-corrupted warp.json without marking DB degraded", func(t *testing.T) {
		env := newWarpCmdEnv(t, nil)
		path := filepath.Join(env.db.Path, "warp.json")
		if err := os.WriteFile(path, []byte(`{"enabled":true}`), 0600); err != nil {
			t.Fatal(err)
		}
		env.cmd.SetWarp(structs.SetWarpData{Clear: true}, env.pm, env.tm)
		st := warpStateFromFrame(t, findLastFrame(env.replyFrames(), "warp-updated"))
		if st.Error != "" || st.Configured {
			t.Errorf("clear of corrupt file returned warp error state: %+v", st)
		}
		if env.db.Status().State != "ok" {
			t.Errorf("clear corrupted DB state: %s", env.db.Status().State)
		}
	})

	t.Run("degraded DB clear works and new DB instance recovers", func(t *testing.T) {
		env := newWarpCmdEnv(t, nil)
		prof := warpEnvProfile(t, "162.159.192.1:2408")
		if err := env.db.SaveWarp(structs.WarpRecord{Enabled: true, Profile: prof}); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(env.db.Path, "warp.json")
		if err := os.WriteFile(path, []byte(`{"ciphertext":"AAAA"}`), 0600); err != nil {
			t.Fatal(err)
		}
		// Trigger LoadWarp via GetApplicationState.
		env.cmd.GetApplicationState(structs.GetApplicationStateData{}, env.pm, env.tm)
		if env.db.Status().State != "read-only" {
			t.Fatalf("expected read-only after decrypt failure, got %s", env.db.Status().State)
		}

		// Clear deletes warp.json even in degraded DB, flag stays read-only until reload.
		env.cmd.SetWarp(structs.SetWarpData{Clear: true}, env.pm, env.tm)
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("warp.json not deleted by clear in degraded DB: %v", err)
		}
		if env.db.Status().State != "read-only" {
			t.Fatalf("clear must leave db.degraded flag untouched, got %s", env.db.Status().State)
		}

		// Non-clear import while still degraded is rejected at save, with set-warp-failed and app-state broadcast.
		env.resetFrames()
		env.cmd.SetWarp(structs.SetWarpData{WireGuardConfig: warpEnvINI(prof)}, env.pm, env.tm)
		if findLastFrame(env.replyFrames(), "warp-updated") != nil {
			t.Fatal("degraded DB save returned success warp-updated")
		}
		if findLastFrame(env.replyFrames(), "warn") == nil || findLastFrame(env.broadcastFrames(), "application-state") == nil {
			t.Fatalf("degraded save rejection missing warn/application-state: rf=%+v bf=%+v", env.replyFrames(), env.broadcastFrames())
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal("degraded save rejection created warp.json")
		}

		// Fresh DB instance on same path reloads cleanly (degraded flag reset).
		d2 := &db.DB{Path: env.db.Path}
		d2.Initialize()
		if d2.Status().State != "ok" {
			t.Fatalf("fresh DB instance still read-only: %+v", d2.Status())
		}
		env2 := newWarpCmdEnv(t, d2)
		env2.cmd.SetWarp(structs.SetWarpData{WireGuardConfig: warpEnvINI(prof), Enabled: warpBoolPtr(true)}, env2.pm, env2.tm)
		st2 := warpStateFromFrame(t, findLastFrame(env2.replyFrames(), "warp-updated"))
		if !st2.Enabled || !st2.Configured || st2.Error != "" {
			t.Fatalf("import on reloaded DB failed: %+v", st2)
		}
	})
}

func TestGetApplicationStateWarpErrorClasses(t *testing.T) {
	t.Run("absent file has warp field and no error", func(t *testing.T) {
		env := newWarpCmdEnv(t, nil)
		env.cmd.GetApplicationState(structs.GetApplicationStateData{}, env.pm, env.tm)
		f := findLastFrame(env.broadcastFrames(), "application-state")
		if f == nil {
			t.Fatal("no application-state broadcast")
		}
		var data map[string]json.RawMessage
		_ = json.Unmarshal(f.Data, &data)
		rawWarp, ok := data["warp"]
		if !ok {
			t.Fatal("warp field missing from application-state JSON")
		}
		var st structs.WarpState
		_ = json.Unmarshal(rawWarp, &st)
		if st.Configured || st.Enabled || st.Error != "" {
			t.Errorf("absent warp.json state = %+v", st)
		}
		var dbSt structs.DBStatus
		_ = json.Unmarshal(data["db_status"], &dbSt)
		if dbSt.State != "ok" {
			t.Errorf("db_status = %+v, want ok", dbSt)
		}
	})

	t.Run("summary mode includes warp via Reply", func(t *testing.T) {
		env := newWarpCmdEnv(t, nil)
		env.cmd.GetApplicationState(structs.GetApplicationStateData{ProfileMode: "summary"}, env.pm, env.tm)
		rf := findLastFrame(env.replyFrames(), "application-state")
		if rf == nil {
			t.Fatal("summary application-state not sent to Reply")
		}
		var data map[string]json.RawMessage
		_ = json.Unmarshal(rf.Data, &data)
		if _, ok := data["warp"]; !ok {
			t.Fatal("summary application-state missing warp")
		}
		if findLastFrame(env.broadcastFrames(), "application-state") != nil {
			t.Fatal("summary application-state must not broadcast")
		}
	})

	t.Run("plaintext warp.json reports warp.error but db_status ok", func(t *testing.T) {
		env := newWarpCmdEnv(t, nil)
		if err := os.WriteFile(filepath.Join(env.db.Path, "warp.json"), []byte(`{"enabled":true}`), 0600); err != nil {
			t.Fatal(err)
		}
		env.cmd.GetApplicationState(structs.GetApplicationStateData{}, env.pm, env.tm)
		f := findLastFrame(env.broadcastFrames(), "application-state")
		var data struct {
			Warp   structs.WarpState `json:"warp"`
			DBStat structs.DBStatus  `json:"db_status"`
		}
		_ = json.Unmarshal(f.Data, &data)
		if data.Warp.Error == "" || data.Warp.Enabled || data.Warp.Configured {
			t.Errorf("plaintext warp state = %+v", data.Warp)
		}
		if data.DBStat.State != "ok" {
			t.Errorf("plaintext must not degrade DB, db_status = %+v", data.DBStat)
		}
	})

	t.Run("corrupt ciphertext reports warp.error and read-only db_status in same frame", func(t *testing.T) {
		env := newWarpCmdEnv(t, nil)
		if err := os.WriteFile(filepath.Join(env.db.Path, "warp.json"), []byte(`{"ciphertext":"AAAA"}`), 0600); err != nil {
			t.Fatal(err)
		}
		env.cmd.GetApplicationState(structs.GetApplicationStateData{}, env.pm, env.tm)
		f := findLastFrame(env.broadcastFrames(), "application-state")
		var data struct {
			Warp   structs.WarpState `json:"warp"`
			DBStat structs.DBStatus  `json:"db_status"`
		}
		_ = json.Unmarshal(f.Data, &data)
		if data.Warp.Error == "" || data.Warp.Enabled || data.Warp.Configured {
			t.Errorf("corrupt ciphertext warp state = %+v", data.Warp)
		}
		if data.DBStat.State != "read-only" {
			t.Errorf("db_status.state = %q, want read-only in same frame", data.DBStat.State)
		}
		if strings.ContainsAny(data.Warp.Error, "\n\r") {
			t.Errorf("warp.error not single line: %q", data.Warp.Error)
		}
	})
}

func TestSetWarpSecondClientReceivesBroadcastState(t *testing.T) {
	envA := newWarpCmdEnv(t, nil)
	// Client B shares the daemon's Broadcast fan-out (same sink receives broadcast frames),
	// but has its own Reply sink and RequestID.
	sharedBroadcast := envA.cmd.Broadcast
	bMu := sync.Mutex{}
	var bReplies [][]byte
	cmdB := &Cmd{
		DB:        envA.db,
		RequestID: "reqB",
		Broadcast: sharedBroadcast,
		Reply: func(msg string, obj any) {
			b := lib.CreateJsonNotificationWithID(msg, obj, "reqB")
			bMu.Lock()
			bReplies = append(bReplies, b)
			bMu.Unlock()
		},
	}

	prof := warpEnvProfile(t, "162.159.192.1:2408")
	envA.cmd.SetWarp(structs.SetWarpData{WireGuardConfig: warpEnvINI(prof), Enabled: warpBoolPtr(true)}, envA.pm, envA.tm)
	cmdB.SetWarp(structs.SetWarpData{Enabled: warpBoolPtr(false)}, envA.pm, envA.tm)

	// Both SetWarp calls broadcast application-state on the shared bus with the updated warp state.
	var enabledStates []bool
	for _, f := range envA.broadcastFrames() {
		if f.Msg != "application-state" {
			continue
		}
		var data struct {
			Warp structs.WarpState `json:"warp"`
		}
		if err := json.Unmarshal(f.Data, &data); err != nil {
			t.Fatal(err)
		}
		if !data.Warp.Configured {
			t.Errorf("broadcast application-state lost configured warp: %+v", data.Warp)
		}
		enabledStates = append(enabledStates, data.Warp.Enabled)
	}
	if len(enabledStates) != 2 || !enabledStates[0] || enabledStates[1] {
		t.Errorf("shared bus warp.enabled sequence = %v, want [true false]", enabledStates)
	}

	// Replies stay request-scoped: A only receives A's reply, B only receives B's.
	rfA := envA.replyFrames()
	if countFrames(rfA, "warp-updated") != 1 || findLastFrame(rfA, "warp-updated").ID != "req1" {
		t.Errorf("A replies = %+v, want exactly 1 warp-updated for req1", rfA)
	}
	bMu.Lock()
	defer bMu.Unlock()
	rfB := decodeWarpFrames(t, bReplies)
	if countFrames(rfB, "warp-updated") != 1 || findLastFrame(rfB, "warp-updated").ID != "reqB" {
		t.Errorf("B replies = %+v, want exactly 1 warp-updated for reqB", rfB)
	}
}

func TestSetWarpWithoutReplyBroadcastsState(t *testing.T) {
	env := newWarpCmdEnv(t, nil)
	env.cmd.Reply = nil
	prof := warpEnvProfile(t, "162.159.192.1:2408")

	env.cmd.SetWarp(structs.SetWarpData{WireGuardConfig: warpEnvINI(prof), Enabled: warpBoolPtr(true)}, env.pm, env.tm)

	if rf := env.replyFrames(); len(rf) != 0 {
		t.Fatalf("replies = %+v, want none without Reply hook", rf)
	}
	bf := env.broadcastFrames()
	if countFrames(bf, "warp-updated") != 0 {
		t.Fatal("warp-updated must never be broadcast")
	}
	app := findLastFrame(bf, "application-state")
	if app == nil {
		t.Fatalf("application-state broadcast missing after successful set-warp: %+v", bf)
	}
	var data struct {
		Warp structs.WarpState `json:"warp"`
	}
	if err := json.Unmarshal(app.Data, &data); err != nil {
		t.Fatal(err)
	}
	if !data.Warp.Configured || !data.Warp.Enabled || data.Warp.Active || data.Warp.Pending {
		t.Fatalf("broadcast warp state = %+v", data.Warp)
	}
}

func TestSetWarpLogsDoNotContainKeyMaterial(t *testing.T) {
	oldWriter := log.Writer()
	oldFlags := log.Flags()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	log.SetFlags(0)
	logger.SetLevel("debug")
	t.Cleanup(func() {
		log.SetOutput(oldWriter)
		log.SetFlags(oldFlags)
		logger.SetLevel("")
	})

	env := newWarpCmdEnv(t, nil)
	prof := warpEnvProfile(t, "162.159.192.1:2408")
	psk := base64.StdEncoding.EncodeToString([]byte("preshared-key-32-bytes-sentinel!"))
	ini := "[Interface]\nPrivateKey = " + prof.PrivateKey +
		"\nAddress = 172.16.0.2/32, 2606:4700:110:8000::2/128\nReserved = 7, 8, 9\nMTU = 1280\n" +
		"[Peer]\nPublicKey = " + prof.PeerPublicKey +
		"\nPresharedKey = " + psk +
		"\nEndpoint = 162.159.192.1:2408\nAllowedIPs = 0.0.0.0/0, ::/0\n"
	env.cmd.SetWarp(structs.SetWarpData{WireGuardConfig: ini}, env.pm, env.tm)
	env.cmd.SetWarp(structs.SetWarpData{Enabled: warpBoolPtr(true)}, env.pm, env.tm)
	env.cmd.SetWarp(structs.SetWarpData{Clear: true}, env.pm, env.tm)
	sentinel := "SENTINEL-PRIVATE-KEY-MATERIAL"
	env.cmd.SetWarp(structs.SetWarpData{WireGuardConfig: "[Interface]\nPrivateKey = " + sentinel + "\n"}, env.pm, env.tm)

	logs := buf.String()
	if !strings.Contains(logs, "[INFO] warp: import") || !strings.Contains(logs, "[INFO] warp: clear") {
		t.Fatalf("expected import/clear INFO logs, got %q", logs)
	}
	if !strings.Contains(logs, "[DEBU] warp: toggle") {
		t.Fatalf("expected toggle DEBUG log, got %q", logs)
	}
	if strings.Contains(logs, "[INFO] warp: toggle") || strings.Contains(logs, "[DEBU] warp: import") {
		t.Fatalf("warp actions logged at wrong levels: %q", logs)
	}
	for _, secret := range []string{prof.PrivateKey, prof.PeerPublicKey, psk, sentinel} {
		if strings.Contains(logs, secret) {
			t.Fatalf("warp log leaked %q: %s", secret, logs)
		}
	}
}
