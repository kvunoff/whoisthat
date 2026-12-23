package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"whoisthat-core/lib"
	"whoisthat-core/lib/crypto"
	tunmode "whoisthat-core/lib/proxy/tun"
	"whoisthat-core/structs"
)

func TestConnectWarpFailureWarningKeys(t *testing.T) {
	prof := warpEnvProfile(t, "engage.cloudflareclient.com:2408")
	validRec := structs.WarpRecord{Enabled: false, Profile: prof}

	for _, tc := range []struct {
		name        string
		writeFile   func(t *testing.T, env *warpCmdEnv)
		wantDBState string
	}{
		{
			name: "decrypt failure degrades DB and fails connect even when saved enabled was false",
			writeFile: func(t *testing.T, env *warpCmdEnv) {
				t.Helper()
				if err := env.db.SaveWarp(validRec); err != nil {
					t.Fatal(err)
				}
				// Valid non-empty base64 ciphertext that fails AES-GCM auth.
				bad, err := crypto.EncryptToBase64([]byte(`{"enabled":false}`), []byte("0123456789abcdef0123456789abcdef"))
				if err != nil {
					t.Fatal(err)
				}
				wrapper, _ := json.Marshal(map[string]string{"ciphertext": bad})
				if err := os.WriteFile(filepath.Join(env.db.Path, "warp.json"), wrapper, 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantDBState: "read-only",
		},
		{
			name: "plaintext warp.json fails without degrading DB",
			writeFile: func(t *testing.T, env *warpCmdEnv) {
				t.Helper()
				plain, _ := json.Marshal(validRec)
				if err := os.WriteFile(filepath.Join(env.db.Path, "warp.json"), plain, 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantDBState: "ok",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newWarpCmdEnv(t, nil)
			env.tm.Init()
			group, err := env.db.AddGroup("wg-cmd", "")
			if err != nil {
				t.Fatal(err)
			}
			profile, err := env.db.AddProfile(structs.DBAddProfileData{
				GroupId: group.Id, Name: "vpn", Protocol: "vless",
				Uri:     "vless://00000000-0000-0000-0000-000000000000@203.0.113.9:443?type=tcp#vpn",
				Address: "203.0.113.9", Port: 443,
			})
			if err != nil {
				t.Fatal(err)
			}
			tc.writeFile(t, env)
			env.resetFrames()

			var results []structs.OperationResult
			env.cmd.OperationReply = func(r structs.OperationResult) { results = append(results, r) }

			err = env.cmd.Connect(structs.ConnectData{Profile: structs.ProfileID{GroupId: profile.GroupId, Id: profile.Id}}, env.pm, env.tm)
			if err == nil || !strings.Contains(strings.ToLower(err.Error()), "warp") {
				t.Fatalf("Connect error = %v, want WARP cause", err)
			}
			if env.db.Status().State != tc.wantDBState {
				t.Fatalf("db_status = %s, want %s", env.db.Status().State, tc.wantDBState)
			}

			// Broadcast side: exactly connect-failed (no enable-tun-failed, no warp-updated).
			warns := 0
			for _, f := range env.broadcastFrames() {
				if f.Msg == "warp-updated" {
					t.Fatal("warp-updated was broadcast during failed connect")
				}
				if f.Msg != "warn" {
					continue
				}
				var w structs.Warning
				if err := json.Unmarshal(f.Data, &w); err != nil {
					t.Fatal(err)
				}
				if w.Key == "enable-tun-failed" {
					t.Fatalf("WARP proxy_connect failure emitted enable-tun-failed: %+v", w)
				}
				if w.Key != "connect-failed" {
					t.Fatalf("unexpected warn key %q: %+v", w.Key, w)
				}
				warns++
				if !strings.Contains(strings.ToLower(w.Content), "warp") {
					t.Fatalf("connect-failed content lacks WARP cause: %q", w.Content)
				}
				if strings.Contains(w.Content, prof.PrivateKey) || strings.Contains(w.Content, prof.PeerPublicKey) {
					t.Fatalf("connect-failed leaked key material: %q", w.Content)
				}
			}
			if warns != 1 {
				t.Fatalf("connect-failed broadcast count = %d, want 1", warns)
			}

			if len(results) != 1 || results[0].OK || results[0].Error == nil || results[0].Error.Key != "connect-failed" {
				t.Fatalf("operation-result = %+v, want single failed connect-failed", results)
			}
			if results[0].ConnectionStatus.Connection != "disconnected" || env.pm.GetWarpState().Active {
				t.Fatalf("session must stay disconnected/inactive on WARP failure: %+v", results[0].ConnectionStatus)
			}

			// Without want_result (no OperationReply): only warn, no operation-result.
			env.resetFrames()
			results = nil
			env.cmd.OperationReply = nil
			if err := env.cmd.Connect(structs.ConnectData{Profile: structs.ProfileID{GroupId: profile.GroupId, Id: profile.Id}}, env.pm, env.tm); err == nil {
				t.Fatal("Connect without want_result should still fail")
			}
			if len(results) != 0 {
				t.Fatalf("operation-result emitted without OperationReply: %+v", results)
			}
			foundWarn := false
			for _, f := range env.broadcastFrames() {
				if f.Msg == "warn" {
					var w structs.Warning
					_ = json.Unmarshal(f.Data, &w)
					if w.Key == "connect-failed" {
						foundWarn = true
					}
				}
			}
			if !foundWarn {
				t.Fatal("missing connect-failed warn broadcast when want_result is off")
			}
		})
	}
}

func TestConnectWarpTunStageFailureKeysNotMixed(t *testing.T) {
	cmd, pm, msgChan := newTestCmd(t)
	tm := &tunmode.TunModeManager{}
	tm.Init()

	oldHasNetAdmin := hasNetAdmin
	hasNetAdmin = func() bool { return false }
	t.Cleanup(func() { hasNetAdmin = oldHasNetAdmin })

	var results []structs.OperationResult
	cmd.OperationReply = func(r structs.OperationResult) { results = append(results, r) }

	// In connectLocked, when proxy_manager.Connect succeeds and was_tun_enabled
	// is true, `return cmd.enableTun(...)` flows into deferred
	// finishOperation("connect", err, ...). Reproduce that exact tail path.
	profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Address: "203.0.113.9", Uri: "vless://x@203.0.113.9:443"}
	err := cmd.enableTun(profile, pm, tm)
	if err == nil {
		t.Fatal("enableTun should fail without CAP_NET_ADMIN")
	}
	cmd.finishOperation("connect", err, pm, tm)

	warn := waitForWarn(t, msgChan, "enable-tun-failed", time.Second)
	if !strings.Contains(warn.Content, "TUN unavailable") {
		t.Fatalf("enable-tun-failed content = %q", warn.Content)
	}
	if len(results) != 1 || results[0].OK || results[0].Error == nil || results[0].Error.Key != "connect-failed" {
		t.Fatalf("operation-result for connect after TUN-stage failure = %+v, want error key connect-failed", results)
	}
	assertNoBroadcast(t, msgChan)
}

func TestSetWarpFailureBroadcastMatrixAndOrder(t *testing.T) {
	t.Run("enable true without profile broadcasts nothing", func(t *testing.T) {
		env := newWarpCmdEnv(t, nil)
		env.cmd.SetWarp(structs.SetWarpData{Enabled: warpBoolPtr(true)}, env.pm, env.tm)
		if len(env.broadcastFrames()) != 0 {
			t.Fatalf("enable without profile must not broadcast: %d broadcast frames", len(env.broadcastFrames()))
		}
		if len(env.replyFrames()) != 1 {
			t.Fatalf("expected exactly one request-scoped reply/warn frame, got %d", len(env.replyFrames()))
		}
	})

	t.Run("write refusal in degraded DB broadcasts state before terminal warn", func(t *testing.T) {
		env := newWarpCmdEnv(t, nil)
		if err := env.db.SaveWarp(structs.WarpRecord{Enabled: false, Profile: warpEnvProfile(t, "162.159.192.1:2408")}); err != nil {
			t.Fatal(err)
		}
		// Trigger markDegraded through an unrelated DB file so warp.json itself stays valid.
		bad, err := crypto.EncryptToBase64([]byte(`{"dns_servers":[]}`), []byte("0123456789abcdef0123456789abcdef"))
		if err != nil {
			t.Fatal(err)
		}
		wrapper, _ := json.Marshal(map[string]string{"ciphertext": bad})
		if err := os.WriteFile(env.db.GetDBConfigFile(), wrapper, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := env.db.AddGroup("trigger-degrade", ""); err == nil {
			t.Fatal("AddGroup on corrupt config.json should fail and degrade DB")
		}
		if env.db.Status().State != "read-only" {
			t.Fatalf("expected degraded read-only DB, got %s", env.db.Status().State)
		}

		// Record a single ordered stream of frames seen by a client (broadcast + own replies).
		var order []string
		var statePayload []byte
		var warnKey string
		env.cmd.Broadcast = func(b []byte) {
			var f warpFrame
			if json.Unmarshal(b, &f) == nil {
				order = append(order, "bcast:"+f.Msg)
				if f.Msg == "application-state" {
					statePayload = append([]byte(nil), f.Data...)
				}
			}
		}
		env.cmd.Reply = func(msg string, obj any) {
			b := lib.CreateJsonNotificationWithID(msg, obj, env.cmd.RequestID)
			var f warpFrame
			if json.Unmarshal(b, &f) == nil {
				order = append(order, "reply:"+f.Msg)
				if f.Msg == "warn" {
					var w structs.Warning
					_ = json.Unmarshal(f.Data, &w)
					warnKey = w.Key
				}
			}
		}

		env.cmd.SetWarp(structs.SetWarpData{Enabled: warpBoolPtr(true)}, env.pm, env.tm)

		if len(order) != 2 || order[0] != "bcast:application-state" || order[1] != "reply:warn" {
			t.Fatalf("frame order = %v, want [bcast:application-state reply:warn]", order)
		}
		if warnKey != "set-warp-failed" {
			t.Fatalf("request-scoped warn key = %q, want set-warp-failed", warnKey)
		}
		var st structs.ApplicationState
		if err := json.Unmarshal(statePayload, &st); err != nil {
			t.Fatal(err)
		}
		if st.Warp == nil || st.Warp.Error != "" || st.Warp.Enabled || !st.Warp.Configured {
			t.Fatalf("valid warp.json must stay configured/enabled=false with no warp.error in read-only refresh: %+v", st.Warp)
		}
		if st.DBStatus.State != "read-only" {
			t.Fatalf("application-state db_status = %s, want read-only", st.DBStatus.State)
		}
	})
}
