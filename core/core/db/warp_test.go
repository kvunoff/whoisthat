package db

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"whoisthat-core/lib/crypto"
	"whoisthat-core/structs"
)

const (
	warpTestPrivB64 = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8="
	warpTestPeerB64 = "ICEiIyQlJicoKSorLC0uLzAxMjM0NTY3ODk6Ozw9Pj8="
)

func validWarpProfile() structs.WarpProfile {
	return structs.WarpProfile{
		PrivateKey:    warpTestPrivB64,
		Addresses:     []string{"172.16.0.2/32", "2606:4700:110:8::2/128"},
		PeerPublicKey: warpTestPeerB64,
		Endpoint:      "engage.cloudflareclient.com:2408",
		MTU:           1280,
		KeepAlive:     25,
	}
}

func writeWarpRaw(t *testing.T, d *DB, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(d.Path, "warp.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestWarpAbsentAndUpdateNoop(t *testing.T) {
	d := newTestDB(t)

	rec, found, err := d.LoadWarp()
	if err != nil || found || rec.Enabled || rec.Profile.PrivateKey != "" {
		t.Fatalf("absent LoadWarp = (%+v, %v, %v)", rec, found, err)
	}

	err = d.UpdateWarp(func(r *structs.WarpRecord) (bool, error) {
		r.Enabled = true
		r.Profile = validWarpProfile()
		return false, nil
	})
	if err != nil {
		t.Fatalf("UpdateWarp noop: %v", err)
	}
	if _, err := os.Stat(filepath.Join(d.Path, "warp.json")); !os.IsNotExist(err) {
		t.Fatalf("UpdateWarp write=false must not create warp.json: %v", err)
	}

	// Also no-op must not modify an existing file.
	if err := d.SaveWarp(structs.WarpRecord{Enabled: true, Profile: validWarpProfile()}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(d.Path, "warp.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := d.UpdateWarp(func(r *structs.WarpRecord) (bool, error) {
		r.Enabled = false
		return false, nil
	}); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(filepath.Join(d.Path, "warp.json"))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("UpdateWarp write=false modified existing warp.json")
	}
}

func TestWarpSaveLoadEncryptedRoundtrip(t *testing.T) {
	d := newTestDB(t)
	for _, enabled := range []bool{true, false} {
		want := structs.WarpRecord{Enabled: enabled, Profile: validWarpProfile()}
		if err := d.SaveWarp(want); err != nil {
			t.Fatal(err)
		}

		raw, err := os.ReadFile(filepath.Join(d.Path, "warp.json"))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.HasPrefix(raw, []byte(`{"ciphertext":`)) {
			t.Fatalf("wrapper must start with {\"ciphertext\":, got %s", raw)
		}
		for _, leaked := range [][]byte{
			[]byte(warpTestPrivB64),
			[]byte("private_key"),
			[]byte("172.16.0.2"),
			[]byte("engage.cloudflareclient.com"),
		} {
			if bytes.Contains(raw, leaked) {
				t.Fatalf("plaintext secret %q leaked into warp.json", leaked)
			}
		}

		got, found, err := d.LoadWarp()
		if err != nil || !found {
			t.Fatalf("LoadWarp: found=%v err=%v", found, err)
		}
		if got.Enabled != want.Enabled || got.Profile.PrivateKey != want.Profile.PrivateKey ||
			got.Profile.Endpoint != want.Profile.Endpoint {
			t.Fatalf("roundtrip mismatch: got %+v want %+v", got, want)
		}
	}
}

func TestWarpSaveInvalidProfileDoesNotOverwrite(t *testing.T) {
	d := newTestDB(t)
	good := structs.WarpRecord{Enabled: true, Profile: validWarpProfile()}
	if err := d.SaveWarp(good); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(filepath.Join(d.Path, "warp.json"))

	badProfile := good
	badProfile.Profile.MTU = 1420
	if err := d.SaveWarp(badProfile); err == nil {
		t.Fatal("SaveWarp with invalid MTU must fail")
	}
	badProfile = good
	badProfile.Profile.Addresses = []string{"172.16.0.2/32"}
	if err := d.SaveWarp(badProfile); err == nil {
		t.Fatal("SaveWarp with IPv4-only addresses must fail")
	}

	after, _ := os.ReadFile(filepath.Join(d.Path, "warp.json"))
	if !bytes.Equal(before, after) {
		t.Fatal("invalid SaveWarp overwrote existing warp.json")
	}
}

func TestWarpStrictWrapperErrorsDoNotDegrade(t *testing.T) {
	d := newTestDB(t)
	plaintextProfile, _ := json.Marshal(structs.WarpRecord{Enabled: true, Profile: validWarpProfile()})

	cases := map[string][]byte{
		"plaintext config json": plaintextProfile,
		"plaintext enabled":     []byte(`{"enabled":false}`),
		"ciphertext number":     []byte(`{"ciphertext":123}`),
		"ciphertext empty":      []byte(`{"ciphertext":""}`),
		"ciphertext null":       []byte(`{"ciphertext":null}`),
		"empty object":          []byte(`{}`),
		"json null":             []byte(`null`),
		"json array":            []byte(`[{"ciphertext":"AAAA"}]`),
		"truncated wrapper":     []byte(`{"ciphertext":`),
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			writeWarpRaw(t, d, data)
			d.invalidateWarpCache()
			rec, found, err := d.LoadWarp()
			if err == nil || found {
				t.Fatalf("LoadWarp = (%+v, %v, %v), want error and found=false", rec, found, err)
			}
			if got := d.Status().State; got != "ok" {
				t.Fatalf("Status().State = %q, want ok (wrapper errors must not degrade DB)", got)
			}
		})
	}
}

func TestWarpUndecryptableCiphertextDegrades(t *testing.T) {
	t.Run("short base64 ciphertext", func(t *testing.T) {
		d := newTestDB(t)
		writeWarpRaw(t, d, []byte(`{"ciphertext":"AAAA"}`))
		_, found, err := d.LoadWarp()
		if err == nil || found {
			t.Fatal("expected decrypt failure")
		}
		if d.Status().State != "read-only" {
			t.Fatalf("expected degraded read-only state, got %q", d.Status().State)
		}
	})

	t.Run("ciphertext encrypted with different key", func(t *testing.T) {
		d := newTestDB(t)
		otherKey, err := crypto.GenerateKey()
		if err != nil {
			t.Fatal(err)
		}
		ct, err := crypto.EncryptToBase64([]byte(`{"enabled":true}`), otherKey)
		if err != nil {
			t.Fatal(err)
		}
		wrapper, _ := json.Marshal(map[string]string{"ciphertext": ct})
		writeWarpRaw(t, d, wrapper)
		_, _, err = d.LoadWarp()
		if err == nil {
			t.Fatal("expected decrypt failure for wrong key")
		}
		if d.Status().State != "read-only" {
			t.Fatalf("expected degraded read-only state, got %q", d.Status().State)
		}
	})
}

func TestWarpInvalidDecryptedRecordDoesNotDegrade(t *testing.T) {
	d := newTestDB(t)
	cases := [][]byte{
		[]byte(`null`),
		[]byte(`{}`),
		[]byte(`{"enabled":true,"profile":{}}`),
		[]byte(`[1,2,3]`),
		[]byte(`{"enabled":true,"profile":{"private_key":"AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8="}}`),
	}
	for _, plain := range cases {
		ct, err := crypto.EncryptToBase64(plain, d.key)
		if err != nil {
			t.Fatal(err)
		}
		wrapper, _ := json.Marshal(map[string]string{"ciphertext": ct})
		writeWarpRaw(t, d, wrapper)
		d.invalidateWarpCache()

		_, found, err := d.LoadWarp()
		if err == nil || found {
			t.Fatalf("expected invalid WarpRecord rejection for %s", plain)
		}
		if d.Status().State != "ok" {
			t.Fatalf("invalid WarpRecord must NOT mark DB degraded (%s)", plain)
		}
	}

	// writeEncryptedJSON directly also bypasses validation on write; LoadWarp rejects it.
	if err := d.writeEncryptedJSON(filepath.Join(d.Path, "warp.json"), structs.WarpRecord{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	d.invalidateWarpCache()
	if _, _, err := d.LoadWarp(); err == nil || d.Status().State != "ok" {
		t.Fatalf("expected non-degrading error, err=%v state=%s", err, d.Status().State)
	}
}

func TestWarpUpdateSemanticsAndErrors(t *testing.T) {
	d := newTestDB(t)
	sentinel := errors.New("stop update")
	called := false
	err := d.UpdateWarp(func(r *structs.WarpRecord) (bool, error) {
		called = true
		return true, sentinel
	})
	if !errors.Is(err, sentinel) || !called {
		t.Fatalf("expected sentinel error from fn, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(d.Path, "warp.json")); !os.IsNotExist(err) {
		t.Fatal("fn error must not create warp.json")
	}

	// Corrupt existing warp.json must not invoke fn and must leave file untouched.
	corrupt := []byte(`{"ciphertext":123}`)
	writeWarpRaw(t, d, corrupt)
	d.invalidateWarpCache()
	called = false
	err = d.UpdateWarp(func(r *structs.WarpRecord) (bool, error) {
		called = true
		return true, nil
	})
	if err == nil || called {
		t.Fatalf("UpdateWarp on corrupt file: err=%v called=%v", err, called)
	}
	after, _ := os.ReadFile(filepath.Join(d.Path, "warp.json"))
	if !bytes.Equal(after, corrupt) {
		t.Fatal("UpdateWarp touched corrupt file")
	}

	// Valid write through UpdateWarp.
	if err := d.DeleteWarp(); err != nil {
		t.Fatal(err)
	}
	if err := d.UpdateWarp(func(r *structs.WarpRecord) (bool, error) {
		r.Enabled = true
		r.Profile = validWarpProfile()
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	got, found, err := d.LoadWarp()
	if err != nil || !found || !got.Enabled {
		t.Fatalf("UpdateWarp write failed: %+v %v %v", got, found, err)
	}
}

func TestWarpUpdateConcurrentNoDeadlockNoLostUpdates(t *testing.T) {
	d := newTestDB(t)
	initial := structs.WarpRecord{Enabled: false, Profile: validWarpProfile()}
	initial.Profile.KeepAlive = 1
	if err := d.SaveWarp(initial); err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		const n = 50
		var wg sync.WaitGroup
		wg.Add(n)
		for i := 0; i < n; i++ {
			go func() {
				defer wg.Done()
				if err := d.UpdateWarp(func(r *structs.WarpRecord) (bool, error) {
					r.Profile.KeepAlive++ // counter fits KeepAlive 0..3600 range
					r.Enabled = !r.Enabled
					return true, nil
				}); err != nil {
					t.Errorf("UpdateWarp: %v", err)
				}
			}()
		}
		wg.Wait()
	}()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("concurrent UpdateWarp deadlocked or timed out (nested db.mu lock?)")
	}

	got, found, err := d.LoadWarp()
	if err != nil || !found {
		t.Fatalf("LoadWarp after concurrent updates: %v", err)
	}
	if got.Profile.KeepAlive != 51 {
		t.Fatalf("lost updates: KeepAlive = %d, want 51", got.Profile.KeepAlive)
	}
}

func TestWarpDegradedDeleteAndRestart(t *testing.T) {
	d := newTestDB(t)
	if err := d.SaveWarp(structs.WarpRecord{Enabled: true, Profile: validWarpProfile()}); err != nil {
		t.Fatal(err)
	}
	writeWarpRaw(t, d, []byte(`{"ciphertext":"AAAA"}`))
	if _, _, err := d.LoadWarp(); err == nil {
		t.Fatal("expected LoadWarp decrypt error")
	}
	if d.Status().State != "read-only" {
		t.Fatal("expected degraded DB")
	}

	// Invalid profile and valid profile SaveWarp must fail in degraded state.
	if err := d.SaveWarp(structs.WarpRecord{Enabled: true, Profile: validWarpProfile()}); err == nil {
		t.Fatal("SaveWarp must fail while degraded")
	}
	if err := d.UpdateWarp(func(r *structs.WarpRecord) (bool, error) {
		return true, nil
	}); err == nil {
		t.Fatal("UpdateWarp on corrupt warp.json must fail while degraded")
	}

	// DeleteWarp removes ONLY warp.json and works in degraded mode.
	if err := d.DeleteWarp(); err != nil {
		t.Fatalf("DeleteWarp in degraded DB: %v", err)
	}
	if _, err := os.Stat(filepath.Join(d.Path, "config.json")); err != nil {
		t.Fatalf("config.json must be untouched by DeleteWarp: %v", err)
	}
	_, found, err := d.LoadWarp()
	if err != nil || found {
		t.Fatalf("LoadWarp after DeleteWarp = found=%v err=%v", found, err)
	}
	if d.Status().State != "read-only" {
		t.Fatal("DeleteWarp must NOT clear degraded flag")
	}

	// Even with warp.json absent, writes stay refused while degraded.
	if err := d.SaveWarp(structs.WarpRecord{Enabled: true, Profile: validWarpProfile()}); err == nil {
		t.Fatal("SaveWarp must still fail when degraded and warp.json absent")
	}
	if err := d.UpdateWarp(func(r *structs.WarpRecord) (bool, error) {
		r.Profile = validWarpProfile()
		return true, nil
	}); err == nil {
		t.Fatal("UpdateWarp write=true must fail when degraded")
	}

	// Fresh instance on same Path simulates daemon restart.
	d2 := &DB{Path: d.Path, KeyPath: d.KeyPath}
	d2.loadOrCreateKey()
	_, found, err = d2.LoadWarp()
	if err != nil || found {
		t.Fatalf("restarted LoadWarp = found=%v err=%v", found, err)
	}
	if err := d2.SaveWarp(structs.WarpRecord{Enabled: true, Profile: validWarpProfile()}); err != nil {
		t.Fatalf("restarted SaveWarp: %v", err)
	}
	if _, found, err := d2.LoadWarp(); err != nil || !found {
		t.Fatalf("restarted LoadWarp after save = found=%v err=%v", found, err)
	}
}

func TestWarpSnapshotHardlinkSafetyAndRestore(t *testing.T) {
	root := t.TempDir()
	d := &DB{Path: filepath.Join(root, "db"), KeyPath: filepath.Join(root, "db.key")}
	d.Initialize()
	stubExchangeSwap(t)

	profOld := validWarpProfile()
	recOld := structs.WarpRecord{Enabled: true, Profile: profOld}
	if err := d.SaveWarp(recOld); err != nil {
		t.Fatal(err)
	}
	if err := d.snapshotDaily(true); err != nil {
		t.Fatalf("snapshotDaily: %v", err)
	}
	day := time.Now().Format("20060102")

	profNew := validWarpProfile()
	profNew.Endpoint = "162.159.192.1:2408"
	recNew := structs.WarpRecord{Enabled: true, Profile: profNew}
	if err := d.SaveWarp(recNew); err != nil {
		t.Fatal(err)
	}
	// Populate the WARP cache with recNew; restore must invalidate it.
	if cached, found, err := d.LoadWarp(); err != nil || !found || cached.Profile.Endpoint != profNew.Endpoint {
		t.Fatalf("pre-restore LoadWarp = (%+v, %v, %v)", cached, found, err)
	}

	// Snapshot's hardlinked copy must still decrypt to recOld (SaveWarp uses atomic rename).
	snapPath := filepath.Join(d.backupsDir(), "db-"+day, "warp.json")
	snapRaw, err := os.ReadFile(snapPath)
	if err != nil {
		t.Fatalf("read snapshot warp.json: %v", err)
	}
	var wrapper struct {
		Ciphertext string `json:"ciphertext"`
	}
	if err := json.Unmarshal(snapRaw, &wrapper); err != nil {
		t.Fatal(err)
	}
	plain, err := crypto.DecryptBase64(wrapper.Ciphertext, d.key)
	if err != nil {
		t.Fatalf("decrypt snapshot warp.json: %v", err)
	}
	var snapRec structs.WarpRecord
	if err := json.Unmarshal(plain, &snapRec); err != nil {
		t.Fatal(err)
	}
	if snapRec.Profile.Endpoint != profOld.Endpoint {
		t.Fatalf("snapshot warp.json changed: endpoint = %q, want %q", snapRec.Profile.Endpoint, profOld.Endpoint)
	}

	restoredDay, err := d.RestoreSnapshot(day)
	if err != nil {
		t.Fatalf("RestoreSnapshot: %v", err)
	}
	if restoredDay != day {
		t.Fatalf("restored day = %q, want %q", restoredDay, day)
	}
	got, found, err := d.LoadWarp()
	if err != nil || !found || got.Profile.Endpoint != profOld.Endpoint {
		t.Fatalf("restored warp.json = (%+v, %v, %v), want endpoint %q", got, found, err, profOld.Endpoint)
	}
}

func TestWarpCacheCachedLoadsAndInvalidation(t *testing.T) {
	t.Run("repeated load does not re-read external file changes", func(t *testing.T) {
		d := newTestDB(t)
		want := structs.WarpRecord{Enabled: true, Profile: validWarpProfile()}
		if err := d.SaveWarp(want); err != nil {
			t.Fatal(err)
		}
		if got, found, err := d.LoadWarp(); err != nil || !found || got.Profile.Endpoint != want.Profile.Endpoint {
			t.Fatalf("LoadWarp = (%+v, %v, %v)", got, found, err)
		}
		// External corruption while cached must not be observed until an
		// API mutation or restart invalidates the cache.
		writeWarpRaw(t, d, []byte(`{"ciphertext":123}`))
		if got, found, err := d.LoadWarp(); err != nil || !found || got.Profile.Endpoint != want.Profile.Endpoint {
			t.Fatalf("cached LoadWarp = (%+v, %v, %v), want cached record", got, found, err)
		}

		next := want
		next.Profile.KeepAlive = 30
		if err := d.SaveWarp(next); err != nil {
			t.Fatal(err)
		}
		if got, found, err := d.LoadWarp(); err != nil || !found || got.Profile.KeepAlive != 30 {
			t.Fatalf("LoadWarp after Save = (%+v, %v, %v), want KeepAlive=30", got, found, err)
		}
	})

	t.Run("LoadWarp returns deep copies", func(t *testing.T) {
		d := newTestDB(t)
		want := structs.WarpRecord{Enabled: true, Profile: validWarpProfile()}
		want.Profile.Addresses = append(want.Profile.Addresses, "192.0.2.1/32")
		want.Profile.Reserved = []byte{1, 2, 3}
		want.Profile.AllowedIPs = []string{"0.0.0.0/0", "::/0"}
		if err := d.SaveWarp(want); err != nil {
			t.Fatal(err)
		}
		got, _, err := d.LoadWarp()
		if err != nil {
			t.Fatal(err)
		}
		got.Profile.Addresses[0] = "mutated"
		got.Profile.Reserved[0] = 9
		got.Profile.AllowedIPs[0] = "mutated"
		again, _, err := d.LoadWarp()
		if err != nil {
			t.Fatal(err)
		}
		if again.Profile.Addresses[0] != want.Profile.Addresses[0] {
			t.Fatalf("Addresses leaked mutation: %v", again.Profile.Addresses)
		}
		if again.Profile.Reserved[0] != 1 {
			t.Fatalf("Reserved leaked mutation: %v", again.Profile.Reserved)
		}
		if again.Profile.AllowedIPs[0] != want.Profile.AllowedIPs[0] {
			t.Fatalf("AllowedIPs leaked mutation: %v", again.Profile.AllowedIPs)
		}
	})

	t.Run("UpdateWarp failed callback cannot mutate cached slices", func(t *testing.T) {
		d := newTestDB(t)
		want := structs.WarpRecord{Enabled: true, Profile: validWarpProfile()}
		want.Profile.Reserved = []byte{1, 2, 3}
		if err := d.SaveWarp(want); err != nil {
			t.Fatal(err)
		}
		if _, _, err := d.LoadWarp(); err != nil {
			t.Fatal(err)
		}
		sentinel := errors.New("stop")
		err := d.UpdateWarp(func(r *structs.WarpRecord) (bool, error) {
			r.Profile.Addresses[0] = "mutated"
			r.Profile.Reserved[0] = 9
			return true, sentinel
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("UpdateWarp err = %v, want sentinel", err)
		}
		got, found, err := d.LoadWarp()
		if err != nil || !found {
			t.Fatalf("LoadWarp after failed UpdateWarp = (%+v, %v, %v)", got, found, err)
		}
		if got.Profile.Addresses[0] != want.Profile.Addresses[0] || got.Profile.Reserved[0] != 1 {
			t.Fatalf("failed UpdateWarp mutated cache: %+v", got.Profile)
		}
	})

	t.Run("DeleteWarp invalidates cached record and missing state", func(t *testing.T) {
		d := newTestDB(t)
		want := structs.WarpRecord{Enabled: true, Profile: validWarpProfile()}
		if err := d.SaveWarp(want); err != nil {
			t.Fatal(err)
		}
		if _, found, err := d.LoadWarp(); err != nil || !found {
			t.Fatalf("LoadWarp = found %v err %v", found, err)
		}
		if err := d.DeleteWarp(); err != nil {
			t.Fatal(err)
		}
		if _, found, err := d.LoadWarp(); err != nil || found {
			t.Fatalf("LoadWarp after DeleteWarp = found %v err %v, want absent", found, err)
		}
		// Invalidate an absent cached state too: external file appears and is
		// ignored until an explicit mutation.
		writeWarpRaw(t, d, []byte(`{"ciphertext":123}`))
		if _, found, err := d.LoadWarp(); err != nil || found {
			t.Fatalf("cached absent LoadWarp = found %v err %v", found, err)
		}
		if err := d.DeleteWarp(); err != nil {
			t.Fatal(err)
		}
		if _, found, err := d.LoadWarp(); err != nil || found {
			t.Fatalf("LoadWarp after DeleteWarp of corrupt file = found %v err %v", found, err)
		}
	})

	t.Run("decrypt error is cached until clear or invalidate", func(t *testing.T) {
		d := newTestDB(t)
		want := structs.WarpRecord{Enabled: true, Profile: validWarpProfile()}
		if err := d.SaveWarp(want); err != nil {
			t.Fatal(err)
		}
		writeWarpRaw(t, d, []byte(`{"ciphertext":"AAAA"}`))
		d.invalidateWarpCache()
		if _, _, err := d.LoadWarp(); err == nil {
			t.Fatal("expected decrypt error")
		}
		if d.Status().State != "read-only" {
			t.Fatalf("Status = %q, want read-only", d.Status().State)
		}

		// Replace the file with a valid wrapper externally: the cached error
		// must persist until the cache is invalidated.
		plain, _ := json.Marshal(want)
		ct, err := crypto.EncryptToBase64(plain, d.key)
		if err != nil {
			t.Fatal(err)
		}
		wrapper, _ := json.Marshal(map[string]string{"ciphertext": ct})
		writeWarpRaw(t, d, wrapper)
		if _, _, err := d.LoadWarp(); err == nil {
			t.Fatal("cached decrypt error was not preserved")
		}

		if err := d.DeleteWarp(); err != nil {
			t.Fatal(err)
		}
		if _, found, err := d.LoadWarp(); err != nil || found {
			t.Fatalf("LoadWarp after clear = found %v err %v, want absent without error", found, err)
		}
		if d.Status().State != "read-only" {
			t.Fatal("DeleteWarp must keep degraded flag until restart/restore")
		}
	})

	t.Run("Initialize resets cached state", func(t *testing.T) {
		d := newTestDB(t)
		want := structs.WarpRecord{Enabled: true, Profile: validWarpProfile()}
		if err := d.SaveWarp(want); err != nil {
			t.Fatal(err)
		}
		if _, found, err := d.LoadWarp(); err != nil || !found {
			t.Fatalf("LoadWarp = found %v err %v", found, err)
		}
		writeWarpRaw(t, d, []byte(`{"ciphertext":123}`))
		d.Initialize()
		if _, found, err := d.LoadWarp(); err == nil || found {
			t.Fatalf("LoadWarp after Initialize with corrupt file = found %v err %v, want error", found, err)
		}
	})
}

func TestWarpDeleteFsyncErrorStillInvalidatesCache(t *testing.T) {
	d := newTestDB(t)
	want := structs.WarpRecord{Enabled: true, Profile: validWarpProfile()}
	if err := d.SaveWarp(want); err != nil {
		t.Fatal(err)
	}
	if _, found, err := d.LoadWarp(); err != nil || !found {
		t.Fatalf("LoadWarp cache seed = found %v err %v", found, err)
	}
	oldFsync := fsyncDirFn
	fsyncDirFn = func(string) error { return errors.New("synthetic fsync failure") }
	t.Cleanup(func() { fsyncDirFn = oldFsync })

	if err := d.DeleteWarp(); err == nil {
		t.Fatal("DeleteWarp must surface fsync error")
	}
	// The cache must be invalidated even though fsync failed: the file is gone
	// and the next LoadWarp re-reads the disk state instead of returning stale data.
	if rec, found, err := d.LoadWarp(); err != nil || found || rec.Enabled {
		t.Fatalf("LoadWarp after failed fsync = (%+v, %v, %v), want absent", rec, found, err)
	}
}

func TestWarpCacheUpdateWarpNoWriteMutation(t *testing.T) {
	d := newTestDB(t)
	want := structs.WarpRecord{Enabled: true, Profile: validWarpProfile()}
	want.Profile.Reserved = []byte{1, 2, 3}
	if err := d.SaveWarp(want); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.LoadWarp(); err != nil {
		t.Fatal(err)
	}
	err := d.UpdateWarp(func(r *structs.WarpRecord) (bool, error) {
		r.Profile.Addresses[0] = "mutated"
		r.Profile.Reserved[0] = 9
		r.Profile.AllowedIPs[0] = "mutated"
		r.Enabled = false
		return false, nil
	})
	if err != nil {
		t.Fatalf("UpdateWarp write=false: %v", err)
	}
	got, found, err := d.LoadWarp()
	if err != nil || !found {
		t.Fatalf("LoadWarp after write=false = (%+v, %v, %v)", got, found, err)
	}
	if got.Profile.Addresses[0] != want.Profile.Addresses[0] || got.Profile.Reserved[0] != 1 ||
		got.Profile.AllowedIPs[0] != "0.0.0.0/0" || !got.Enabled {
		t.Fatalf("write=false callback mutated cache: %+v", got)
	}
}

func TestWarpCacheInvalidatedOnRestoreSnapshotFailures(t *testing.T) {
	t.Run("early restore error invalidates cache", func(t *testing.T) {
		d := newTestDB(t)
		if err := d.SaveWarp(structs.WarpRecord{Enabled: true, Profile: validWarpProfile()}); err != nil {
			t.Fatal(err)
		}
		if _, found, err := d.LoadWarp(); err != nil || !found {
			t.Fatalf("LoadWarp cache seed = found %v err %v", found, err)
		}
		// Change the on-disk file externally while the cache is warm; an early
		// RestoreSnapshot error must still invalidate the cache.
		writeWarpRaw(t, d, []byte(`{"ciphertext":123}`))
		if _, err := d.RestoreSnapshot(""); err == nil {
			t.Fatal("RestoreSnapshot without backups should fail")
		}
		if _, found, err := d.LoadWarp(); err == nil || found {
			t.Fatalf("LoadWarp after failed restore = found %v err %v, want disk error", found, err)
		}
	})

	t.Run("recovery-required restore failure invalidates cache", func(t *testing.T) {
		d := newTestDB(t)
		want := structs.WarpRecord{Enabled: true, Profile: validWarpProfile()}
		if err := d.SaveWarp(want); err != nil {
			t.Fatal(err)
		}
		if _, found, err := d.LoadWarp(); err != nil || !found {
			t.Fatalf("LoadWarp cache seed = found %v err %v", found, err)
		}
		if err := d.snapshotDaily(true); err != nil {
			t.Fatalf("snapshotDaily: %v", err)
		}
		useFallbackExchange(t)
		failRenameWhen(t, func(src, dst string) bool {
			if dst != d.Path {
				return false
			}
			base := filepath.Base(src)
			return strings.Contains(base, ".restore-") || strings.Contains(base, ".broken-")
		})
		if _, err := d.RestoreSnapshot(""); !errors.Is(err, errRecoveryRequired) {
			t.Fatalf("RestoreSnapshot err = %v, want errRecoveryRequired", err)
		}
		// The failed rollback left the live db path absent; a warm cache would
		// still return the old record instead of re-reading the missing path.
		if rec, found, err := d.LoadWarp(); err != nil || found || rec.Enabled {
			t.Fatalf("LoadWarp after recovery-required failure = (%+v, %v, %v), want absent", rec, found, err)
		}
	})
}
