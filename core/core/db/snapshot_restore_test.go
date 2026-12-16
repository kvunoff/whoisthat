package db

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"whoisthat-core/lib/crypto"
	"whoisthat-core/structs"
)

func writeDBFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestRestoreSnapshotCopyFailureLeavesLive(t *testing.T) {
	root := t.TempDir()
	d := &DB{Path: filepath.Join(root, "db")}
	writeDBFile(t, filepath.Join(d.Path, "live"), "live")
	d.degraded.Store(true)
	d.degradedErr.Store("boom")
	src := filepath.Join(d.backupsDir(), "db-20250101")
	writeDBFile(t, filepath.Join(src, "old"), "old")

	oldCopy := copyTreeFn
	copyTreeFn = func(src, dst string) error {
		if err := os.MkdirAll(dst, 0700); err != nil {
			return err
		}
		_ = os.WriteFile(filepath.Join(dst, "partial"), []byte("partial"), 0600)
		return errors.New("injected copy failure")
	}
	t.Cleanup(func() { copyTreeFn = oldCopy })

	if _, err := d.RestoreSnapshot("20250101"); err == nil {
		t.Fatal("RestoreSnapshot accepted a failed copy")
	}
	if got, err := os.ReadFile(filepath.Join(d.Path, "live")); err != nil || string(got) != "live" {
		t.Fatalf("live database changed: %q, %v", got, err)
	}
	if staging, _ := filepath.Glob(d.Path + ".restore-*"); len(staging) != 0 {
		t.Fatalf("staging left behind: %v", staging)
	}
	if broken, _ := filepath.Glob(d.Path + ".broken-*"); len(broken) != 0 {
		t.Fatalf("broken copy created on pre-commit failure: %v", broken)
	}
	if !d.degraded.Load() {
		t.Fatal("pre-commit failure cleared degraded state")
	}
	if got, ok := d.degradedErr.Load().(string); !ok || got != "boom" {
		t.Fatalf("degradedErr = %v, want boom", d.degradedErr.Load())
	}
	if st := d.Status(); st.State != "read-only" || st.Error != "boom" {
		t.Fatalf("Status() = %+v, want read-only with boom", st)
	}
}

func TestRestoreSnapshotExchangeFallback(t *testing.T) {
	root := t.TempDir()
	d := &DB{Path: filepath.Join(root, "db")}
	writeDBFile(t, filepath.Join(d.Path, "live"), "live")
	src := filepath.Join(d.backupsDir(), "db-20250101")
	writeDBFile(t, filepath.Join(src, "old"), "old")

	oldExchange := renameExchangeFn
	renameExchangeFn = func(string, string) error { return unix.EINVAL }
	t.Cleanup(func() { renameExchangeFn = oldExchange })

	if _, err := d.RestoreSnapshot("20250101"); err != nil {
		t.Fatalf("RestoreSnapshot: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(d.Path, "old")); err != nil || string(got) != "old" {
		t.Fatalf("restored database = %q, %v", got, err)
	}
	broken, _ := filepath.Glob(d.Path + ".broken-*")
	if len(broken) != 1 {
		t.Fatalf("broken copies = %v, want one", broken)
	}
	if got, err := os.ReadFile(filepath.Join(broken[0], "live")); err != nil || string(got) != "live" {
		t.Fatalf("previous database = %q, %v", got, err)
	}
	for _, dir := range []string{d.Path, broken[0]} {
		if _, err := os.Stat(markerPath(dir)); !os.IsNotExist(err) {
			t.Fatalf("restore marker left behind in %s", dir)
		}
	}
	if staging, _ := filepath.Glob(d.Path + ".restore-*"); len(staging) != 0 {
		t.Fatalf("staging left behind: %v", staging)
	}
}

func TestRecoverRestoreStaging(t *testing.T) {
	const stamp = int64(1700000000000000000)

	t.Run("live wins and staging moves to orphan", func(t *testing.T) {
		root := t.TempDir()
		d := &DB{Path: filepath.Join(root, "db")}
		writeDBFile(t, filepath.Join(d.Path, "live"), "live")
		staging := makeUnmarkedStaging(t, d, 1, stamp, "staging")

		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("recoverRestoreStaging: %v", err)
		}
		requirePathAbsent(t, staging)
		orphan := dirGlob(t, d.Path+".orphan-*")
		if len(orphan) != 1 {
			t.Fatalf("orphan dirs = %v, want 1", orphan)
		}
		requireFileContent(t, filepath.Join(orphan[0], "data"), "staging")
		requireFileContent(t, filepath.Join(d.Path, "live"), "live")
		if broken := dirGlob(t, d.Path+".broken-*"); len(broken) != 0 {
			t.Fatalf("unexpected broken dirs: %v", broken)
		}
	})

	t.Run("staging completes an interrupted restore", func(t *testing.T) {
		root := t.TempDir()
		d := &DB{Path: filepath.Join(root, "db")}
		makeValidStaging(t, d, 1, stamp, "staging")

		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("recoverRestoreStaging: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "data"), "staging")
		requireNoRestoreMarker(t, d.Path)
		requireStagingAbsent(t, d)
		if orphan := dirGlob(t, d.Path+".orphan-*"); len(orphan) != 0 {
			t.Fatalf("unexpected orphan dirs: %v", orphan)
		}
		if broken := dirGlob(t, d.Path+".broken-*"); len(broken) != 0 {
			t.Fatalf("unexpected broken dirs: %v", broken)
		}
	})

	t.Run("newest broken database is restored", func(t *testing.T) {
		root := t.TempDir()
		d := &DB{Path: filepath.Join(root, "db")}
		writeDBFile(t, filepath.Join(d.Path+".broken-20250101-000000", "marker"), "old")

		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("recoverRestoreStaging: %v", err)
		}
		if got, err := os.ReadFile(filepath.Join(d.Path, "marker")); err != nil || string(got) != "old" {
			t.Fatalf("recovered database = %q, %v", got, err)
		}
		requireNoRestoreMarker(t, d.Path)
	})

	t.Run("invalid staging name is not promoted", func(t *testing.T) {
		root := t.TempDir()
		d := &DB{Path: filepath.Join(root, "db")}
		invalid := d.Path + ".restore-1"
		writeDBFile(t, filepath.Join(invalid, "marker"), "staging")

		err := d.recoverRestoreStaging()
		if err == nil {
			t.Fatal("recoverRestoreStaging promoted an invalid staging name")
		}
		if !strings.Contains(err.Error(), invalid) {
			t.Fatalf("error %q does not mention %s", err, invalid)
		}
		requirePathExists(t, invalid)
		requirePathAbsent(t, d.Path)
	})

	t.Run("rename failure is returned", func(t *testing.T) {
		root := t.TempDir()
		d := &DB{Path: filepath.Join(root, "db")}
		chosen := makeValidStaging(t, d, 10, stamp+200, "chosen")
		makeUnmarkedStaging(t, d, 11, stamp+100, "other")

		oldRename := renameDirFn
		renameDirFn = func(src, dst string) error {
			if dst == d.Path {
				return errors.New("injected rename failure")
			}
			return os.Rename(src, dst)
		}
		t.Cleanup(func() { renameDirFn = oldRename })

		if err := d.recoverRestoreStaging(); err == nil {
			t.Fatal("recoverRestoreStaging accepted a failed rename")
		}
		requirePathExists(t, chosen)
		requirePathExists(t, markerPath(chosen))
		requireFileContent(t, filepath.Join(chosen, "data"), "chosen")
		requirePathAbsent(t, d.Path)
		orphan := dirGlob(t, d.Path+".orphan-*")
		if len(orphan) != 1 {
			t.Fatalf("orphan dirs = %v, want 1", orphan)
		}
		requireFileContent(t, filepath.Join(orphan[0], "data"), "other")
	})
}

func TestInitializeMigratesBeforeSnapshot(t *testing.T) {
	root := t.TempDir()
	d := &DB{Path: filepath.Join(root, "db"), KeyPath: filepath.Join(root, "db.key")}
	writeDBFile(t, d.GetDBConfigFile(), `{"mode":"custom"}`)
	writeDBFile(t, d.GetRoutingFilePath(), `{}`)
	writeDBFile(t, d.GetGroupConfigFilePath(1), `{"id":1,"name":"g"}`)
	writeDBFile(t, filepath.Join(d.GetGroupDirPath(1), "1.json"), `{"uri":"vless://x"}`)
	geo := []byte("geoip-binary")
	writeDBFile(t, filepath.Join(d.GetRoutingGeoDir(1, "1"), "geoip.dat"), string(geo))

	d.Initialize()

	day := d.Status().SnapshotAt
	if day == "" {
		t.Fatal("clean migration did not create a snapshot")
	}
	snap := filepath.Join(d.backupsDir(), snapshotPrefix+day)
	err := filepath.WalkDir(snap, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		head := make([]byte, 14)
		n, _ := f.Read(head)
		if n != 14 || string(head) != `{"ciphertext":` {
			t.Errorf("%s is not encrypted: %q", path, head[:n])
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	gotGeo, err := os.ReadFile(filepath.Join(snap, "groups", "1", "routing", "geo", "1", "geoip.dat"))
	if err != nil || string(gotGeo) != string(geo) {
		t.Fatalf("geo asset in snapshot = %q, %v", gotGeo, err)
	}
}

func TestInitializeSkipsSnapshotAfterPartialMigration(t *testing.T) {
	root := t.TempDir()
	d := &DB{Path: filepath.Join(root, "db"), KeyPath: filepath.Join(root, "db.key")}
	writeDBFile(t, d.GetDBConfigFile(), `{}`)
	writeDBFile(t, d.GetGroupConfigFilePath(1), `{}`)
	writeDBFile(t, filepath.Join(d.GetGroupDirPath(1), "1.json"), `{}`)
	// A symlink to a directory makes os.ReadFile fail with EISDIR even as root,
	// so the migration is deterministic and incomplete.
	target := t.TempDir()
	if err := os.Symlink(target, filepath.Join(d.GetGroupDirPath(1), "2.json")); err != nil {
		t.Fatal(err)
	}

	d.Initialize()

	if got := d.Status().SnapshotAt; got != "" {
		t.Fatalf("snapshot %q created after a partial migration", got)
	}
	head := make([]byte, 14)
	f, err := os.Open(d.GetDBConfigFile())
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	n, _ := f.Read(head)
	if n != 14 || string(head) != `{"ciphertext":` {
		t.Fatalf("config was not migrated: %q", head[:n])
	}
}

func TestGroupMetadataWritersStayEncrypted(t *testing.T) {
	d := newTestDB(t)
	if err := d.SaveGroup(structs.Group{Id: 1, Name: "g"}); err != nil {
		t.Fatal(err)
	}
	if err := d.saveProfileXrayConfig(1, 1, json.RawMessage(`{"outbounds":[]}`)); err != nil {
		t.Fatal(err)
	}
	if err := d.SaveGroupRouting(1, structs.RoutingConfig{}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		d.GetProfileXrayConfigPath(1, 1),
		d.GetGroupRoutingFilePath(1),
	} {
		head := make([]byte, 14)
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		n, _ := f.Read(head)
		_ = f.Close()
		if n != 14 || string(head) != `{"ciphertext":` {
			t.Fatalf("%s is not encrypted: %q", path, head[:n])
		}
	}
}

func TestSnapshotAfterStartupReplacesAndSweepsPlaintext(t *testing.T) {
	d := newTestDB(t)
	d.KeyPath = d.GetKeyFilePath()

	today := time.Now().Format("20060102")
	yesterday := time.Now().AddDate(0, 0, -1).Format("20060102")
	writeDBFile(t, filepath.Join(d.backupsDir(), "db-"+today, "config.json"), `{}`)
	writeDBFile(t, filepath.Join(d.backupsDir(), "db-"+yesterday, "config.json"), `{}`)

	// A day with encrypted metadata and an open geo asset must survive.
	encryptedDay := filepath.Join(d.backupsDir(), "db-20250101")
	if err := d.writeEncryptedJSON(filepath.Join(encryptedDay, "config.json"), struct{}{}); err != nil {
		t.Fatal(err)
	}
	writeDBFile(t, filepath.Join(encryptedDay, "groups", "1", "routing", "geo", "1", "geoip.dat"), "geo")

	d.snapshotAfterStartup(true, true, nil)

	head := make([]byte, 14)
	f, err := os.Open(filepath.Join(d.backupsDir(), "db-"+today, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	n, _ := f.Read(head)
	_ = f.Close()
	if n != 14 || string(head) != `{"ciphertext":` {
		t.Fatalf("today's snapshot was not replaced: %q", head[:n])
	}
	if _, err := os.Stat(filepath.Join(d.backupsDir(), "db-"+yesterday)); !os.IsNotExist(err) {
		t.Fatal("plaintext snapshot from yesterday survived the sweep")
	}
	if got, err := os.ReadFile(filepath.Join(encryptedDay, "groups", "1", "routing", "geo", "1", "geoip.dat")); err != nil || string(got) != "geo" {
		t.Fatalf("encrypted+geo snapshot was removed: %q, %v", got, err)
	}
}

func TestSnapshotDailyForceUsesFallback(t *testing.T) {
	d := newTestDB(t)
	d.KeyPath = d.GetKeyFilePath()
	today := time.Now().Format("20060102")
	writeDBFile(t, filepath.Join(d.backupsDir(), "db-"+today, "config.json"), `{}`)

	oldExchange := renameExchangeFn
	renameExchangeFn = func(string, string) error { return unix.EINVAL }
	t.Cleanup(func() { renameExchangeFn = oldExchange })

	if err := d.snapshotDaily(true); err != nil {
		t.Fatalf("snapshotDaily: %v", err)
	}
	head := make([]byte, 14)
	f, err := os.Open(filepath.Join(d.backupsDir(), "db-"+today, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	n, _ := f.Read(head)
	_ = f.Close()
	if n != 14 || string(head) != `{"ciphertext":` {
		t.Fatalf("fallback did not replace today's snapshot: %q", head[:n])
	}
}

func TestInitializeDoesNotSnapshotRecreatedDatabase(t *testing.T) {
	root := t.TempDir()
	d := &DB{Path: filepath.Join(root, "db"), KeyPath: filepath.Join(root, "db.key")}
	writeDBFile(t, filepath.Join(d.backupsDir(), "db-20250101", "config.json"), `{}`)

	d.Initialize()

	head := make([]byte, 14)
	f, err := os.Open(d.GetDBConfigFile())
	if err != nil {
		t.Fatal(err)
	}
	n, _ := f.Read(head)
	_ = f.Close()
	if n != 14 || string(head) != `{"ciphertext":` {
		t.Fatalf("new database was not encrypted: %q", head[:n])
	}
	today := time.Now().Format("20060102")
	if _, err := os.Stat(filepath.Join(d.backupsDir(), "db-"+today)); !os.IsNotExist(err) {
		t.Fatal("recreated empty database was snapshotted")
	}
}

func TestSnapshotAfterStartupSkipsUnreadableDatabase(t *testing.T) {
	d := newTestDB(t)
	d.KeyPath = d.GetKeyFilePath()

	otherKey, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := crypto.EncryptToBase64([]byte(`{}`), otherKey)
	if err != nil {
		t.Fatal(err)
	}
	wrapper, err := json.Marshal(struct {
		Ciphertext string `json:"ciphertext"`
	}{encoded})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(d.GetDBConfigFile(), wrapper, 0600); err != nil {
		t.Fatal(err)
	}

	d.snapshotAfterStartup(true, true, nil)

	if days := d.snapshotDays(); len(days) != 0 {
		t.Fatalf("snapshots created for an unreadable database: %v", days)
	}
}
