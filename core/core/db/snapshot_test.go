package db

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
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

func TestSnapshotDaysRejectsTempsAndGarbage(t *testing.T) {
	root := t.TempDir()
	d := &DB{Path: filepath.Join(root, "db")}
	for _, name := range []string{
		"db-20260101",
		"db-20260102.tmp",
		"db-garbage",
		"db-20261301",
	} {
		if err := os.MkdirAll(filepath.Join(d.backupsDir(), name), 0700); err != nil {
			t.Fatal(err)
		}
	}

	got := d.snapshotDays()
	if len(got) != 1 || got[0] != "20260101" {
		t.Fatalf("snapshotDays() = %v, want [20260101]", got)
	}
	if d.latestSnapshotDay() != "20260101" {
		t.Fatalf("latestSnapshotDay() = %q, want 20260101", d.latestSnapshotDay())
	}
	if got := d.Status().SnapshotAt; got != "20260101" {
		t.Fatalf("Status().SnapshotAt = %q, want 20260101", got)
	}
}

func TestListSnapshotsNewestFirstAndSized(t *testing.T) {
	root := t.TempDir()
	d := &DB{Path: filepath.Join(root, "db")}
	for day, size := range map[string]int{
		"20260101": 3,
		"20260102": 5,
	} {
		dir := filepath.Join(d.backupsDir(), "db-"+day)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "f"), make([]byte, size), 0600); err != nil {
			t.Fatal(err)
		}
	}

	backups, err := d.ListSnapshots()
	if err != nil {
		t.Fatal(err)
	}
	if len(backups) != 2 {
		t.Fatalf("len(backups) = %d, want 2", len(backups))
	}
	if backups[0].Day != "20260102" || backups[1].Day != "20260101" {
		t.Fatalf("backups order = %v, want newest first", []string{backups[0].Day, backups[1].Day})
	}
	if backups[0].SizeBytes != 5 || backups[0].ModifiedAt == 0 {
		t.Fatalf("backup metadata = %+v", backups[0])
	}
}

func TestListSnapshotsReturnsEmptySlice(t *testing.T) {
	d := &DB{Path: filepath.Join(t.TempDir(), "db")}
	backups, err := d.ListSnapshots()
	if err != nil {
		t.Fatal(err)
	}
	if backups == nil || len(backups) != 0 {
		t.Fatalf("ListSnapshots() = %#v, want a non-nil empty slice", backups)
	}
}

func TestRestoreSnapshotChosenDay(t *testing.T) {
	root := t.TempDir()
	d := &DB{Path: filepath.Join(root, "db")}
	if err := os.MkdirAll(d.Path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d.Path, "live"), []byte("live"), 0600); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(d.backupsDir(), "db-20250101")
	if err := os.MkdirAll(src, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "old"), []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	stubExchangeSwap(t)

	day, err := d.RestoreSnapshot("20250101")
	if err != nil {
		t.Fatalf("RestoreSnapshot: %v", err)
	}
	if day != "20250101" {
		t.Fatalf("restored day = %q, want 20250101", day)
	}
	if got, err := os.ReadFile(filepath.Join(d.Path, "old")); err != nil || string(got) != "old" {
		t.Fatalf("restored file = %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(d.Path, "live")); !os.IsNotExist(err) {
		t.Fatal("live database was not moved aside")
	}
	requireNoRestoreMarker(t, d.Path)
}

func TestRestoreSnapshotRejectsUnknownDay(t *testing.T) {
	root := t.TempDir()
	d := &DB{Path: filepath.Join(root, "db")}
	if err := os.MkdirAll(d.Path, 0700); err != nil {
		t.Fatal(err)
	}
	live := filepath.Join(d.Path, "live")
	if err := os.WriteFile(live, []byte("live"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(d.backupsDir(), "db-20250101"), 0700); err != nil {
		t.Fatal(err)
	}

	if _, err := d.RestoreSnapshot("../../etc"); err == nil {
		t.Fatal("path traversal day must be rejected")
	}
	if _, err := d.RestoreSnapshot("20990101"); err == nil {
		t.Fatal("unknown day must be rejected")
	}
	if got, err := os.ReadFile(live); err != nil || string(got) != "live" {
		t.Fatalf("live database changed after a rejected restore: %q, %v", got, err)
	}
}

func TestSnapshotDailyCleansStaleTempsBeforeEarlyReturn(t *testing.T) {
	root := t.TempDir()
	d := &DB{Path: filepath.Join(root, "db"), KeyPath: filepath.Join(root, "db.key")}
	today := time.Now().Format("20060102")
	if err := os.MkdirAll(filepath.Join(d.backupsDir(), "db-"+today), 0700); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(d.backupsDir(), "db-20260101.tmp")
	if err := os.MkdirAll(stale, 0700); err != nil {
		t.Fatal(err)
	}

	d.snapshotDaily(false)

	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatal("stale snapshot temp survived the daily early return")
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
	if err := d.snapshotDaily(false); err != nil {
		t.Fatalf("snapshotDaily: %v", err)
	}
	if got := d.Status().SnapshotAt; got != day {
		t.Fatalf("SnapshotAt = %q, want %q", got, day)
	}

	if err := os.RemoveAll(d.Path); err != nil {
		t.Fatal(err)
	}
	restored, err := d.RestoreSnapshot("")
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
