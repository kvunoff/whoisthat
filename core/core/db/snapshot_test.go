package db

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"whoisthat-core/lib/crypto"
	"whoisthat-core/structs"
	"whoisthat-core/utils"
)

func TestUndecryptableDatabaseBecomesReadOnly(t *testing.T) {
	d := newTestDB(t)

	// Write a file that the database key cannot open.
	otherKey, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := crypto.EncryptToBase64([]byte(`{"mode":"custom"}`), otherKey)
	if err != nil {
		t.Fatal(err)
	}
	wrapper, err := json.Marshal(struct {
		Ciphertext string `json:"ciphertext"`
	}{encoded})
	if err != nil {
		t.Fatal(err)
	}
	path := d.GetRoutingFilePath()
	if err := os.WriteFile(path, wrapper, 0600); err != nil {
		t.Fatal(err)
	}

	var cfg structs.RoutingConfig
	if err := d.readEncryptedJSON(path, &cfg); err == nil {
		t.Fatal("expected a decrypt error")
	}
	if got := d.Status().State; got != "read-only" {
		t.Fatalf("Status().State = %q, want read-only", got)
	}

	if err := d.SaveRouting(structs.RoutingConfig{}); err == nil {
		t.Fatal("SaveRouting must fail while the database is read-only")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(wrapper) {
		t.Error("the undecryptable file must be left untouched")
	}
}

func TestLinkTreeKeepsSnapshotContent(t *testing.T) {
	src := t.TempDir()
	dst := t.TempDir()
	live := filepath.Join(src, "live.json")
	if err := os.WriteFile(live, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := linkTree(src, dst); err != nil {
		t.Fatalf("linkTree: %v", err)
	}

	liveInfo, err := os.Stat(live)
	if err != nil {
		t.Fatal(err)
	}
	snapInfo, err := os.Stat(filepath.Join(dst, "live.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(liveInfo, snapInfo) {
		t.Fatal("snapshot file is not a hardlink")
	}

	if err := utils.AtomicWriteFile(live, []byte("new"), 0600); err != nil {
		t.Fatalf("AtomicWriteFile: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dst, "live.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "old" {
		t.Fatalf("snapshot content = %q, want old", got)
	}
}

func TestLinkTreeSkipsStaging(t *testing.T) {
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, ".new-1-1-1"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, ".new-1-1-1", "x"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	dst := t.TempDir()
	if err := linkTree(src, dst); err != nil {
		t.Fatalf("linkTree: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dst, ".new-1-1-1")); !os.IsNotExist(err) {
		t.Fatal("staging dir linked into snapshot")
	}
}

func TestSnapshotDailyIsIdempotentAndRestorable(t *testing.T) {
	root := t.TempDir()
	d := &DB{Path: filepath.Join(root, "db"), KeyPath: filepath.Join(root, "db.key")}
	d.Initialize()

	day := d.Status().SnapshotAt
	if day == "" {
		t.Fatal("no daily snapshot created")
	}

	// The snapshot must not be re-created over an existing one.
	d.snapshotDaily()
	if got := d.Status().SnapshotAt; got != day {
		t.Fatalf("SnapshotAt = %q, want %q", got, day)
	}

	if err := os.RemoveAll(d.Path); err != nil {
		t.Fatal(err)
	}
	restored, err := d.RestoreSnapshot()
	if err != nil {
		t.Fatalf("RestoreSnapshot: %v", err)
	}
	if restored != day {
		t.Errorf("restored day = %q, want %q", restored, day)
	}
	if _, err := os.Stat(d.GetDBConfigFile()); err != nil {
		t.Errorf("db config was not restored: %v", err)
	}
}
