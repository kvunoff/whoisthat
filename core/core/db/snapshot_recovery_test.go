package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

func newLiveDBFixture(t *testing.T, content string) *DB {
	t.Helper()
	root := t.TempDir()
	d := &DB{Path: filepath.Join(root, "db")}
	writeDBFile(t, filepath.Join(d.Path, "data"), content)
	return d
}

func newSnapshotRestoreFixture(t *testing.T, live string) *DB {
	t.Helper()
	root := t.TempDir()
	d := &DB{Path: filepath.Join(root, "db")}
	if live != "" {
		writeDBFile(t, filepath.Join(d.Path, "live"), live)
	}
	writeDBFile(t, filepath.Join(d.backupsDir(), "db-20250101", "restored"), "old")
	return d
}

func writeFixtureMarker(t *testing.T, dir, raw string) {
	t.Helper()
	writeDBFile(t, markerPath(dir), raw)
}

func writeFixtureValidMarker(t *testing.T, dir string, createdNs int64) {
	t.Helper()
	raw, err := json.Marshal(restoreMarker{
		ID:        fmt.Sprintf("fixture-%d", createdNs),
		CreatedNs: createdNs,
	})
	if err != nil {
		t.Fatal(err)
	}
	writeFixtureMarker(t, dir, string(raw))
}

func makeStagingDir(t *testing.T, d *DB, pid int, createdNs int64, content string) string {
	t.Helper()
	path := fmt.Sprintf("%s.restore-%d-%d", d.Path, pid, createdNs)
	writeDBFile(t, filepath.Join(path, "data"), content)
	return path
}

func makeUnmarkedStaging(t *testing.T, d *DB, pid int, createdNs int64, content string) string {
	t.Helper()
	return makeStagingDir(t, d, pid, createdNs, content)
}

func makeValidStaging(t *testing.T, d *DB, pid int, createdNs int64, content string) string {
	t.Helper()
	path := makeStagingDir(t, d, pid, createdNs, content)
	writeFixtureValidMarker(t, path, createdNs)
	return path
}

func makeInvalidStaging(t *testing.T, d *DB, pid int, createdNs int64, content, rawMarker string) string {
	t.Helper()
	path := makeStagingDir(t, d, pid, createdNs, content)
	writeFixtureMarker(t, path, rawMarker)
	return path
}

func makeBrokenDir(t *testing.T, d *DB, suffix, content string) string {
	t.Helper()
	path := d.Path + suffix
	writeDBFile(t, filepath.Join(path, "data"), content)
	return path
}

func dirGlob(t *testing.T, pattern string) []string {
	t.Helper()
	matches, err := filepath.Glob(pattern)
	if err != nil {
		t.Fatalf("Glob(%s): %v", pattern, err)
	}
	sort.Strings(matches)
	return matches
}

func requirePathExists(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("expected %s to exist: %v", path, err)
	}
}

func requirePathAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be absent, got %v", path, err)
	}
}

func requireFileContent(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if string(got) != want {
		t.Fatalf("%s = %q, want %q", path, got, want)
	}
}

func requireNoRestoreMarker(t *testing.T, dir string) {
	t.Helper()
	requirePathAbsent(t, markerPath(dir))
}

func requireStagingAbsent(t *testing.T, d *DB) {
	t.Helper()
	if staging := dirGlob(t, d.Path+".restore-*"); len(staging) != 0 {
		t.Fatalf("restore staging left behind: %v", staging)
	}
}

func patchFsyncDir(t *testing.T, fn func(path string) error) func() {
	t.Helper()
	old := fsyncDirFn
	fsyncDirFn = fn
	restore := func() { fsyncDirFn = old }
	t.Cleanup(restore)
	return restore
}

func failFsyncForPath(t *testing.T, target string) func() {
	t.Helper()
	return patchFsyncDir(t, func(path string) error {
		if path == target {
			return errors.New("injected fsync failure")
		}
		return fsyncDir(path)
	})
}

func failParentFsyncOnCall(t *testing.T, parent string, failCall int) func() {
	t.Helper()
	calls := 0
	return patchFsyncDir(t, func(path string) error {
		if path == parent {
			calls++
			if calls == failCall {
				return errors.New("injected parent fsync failure")
			}
		}
		return fsyncDir(path)
	})
}

func failRenameWhen(t *testing.T, pred func(src, dst string) bool) func() {
	t.Helper()
	old := renameDirFn
	renameDirFn = func(src, dst string) error {
		if pred(src, dst) {
			return errors.New("injected rename failure")
		}
		return os.Rename(src, dst)
	}
	restore := func() { renameDirFn = old }
	t.Cleanup(restore)
	return restore
}

func patchMarkerRemove(t *testing.T, fn func(path string) error) func() {
	t.Helper()
	old := removeMarkerFn
	removeMarkerFn = fn
	restore := func() { removeMarkerFn = old }
	t.Cleanup(restore)
	return restore
}

func seedLiveMarker(t *testing.T, dir, raw string) {
	t.Helper()
	writeFixtureMarker(t, dir, raw)
}

func TestRecoverRestoreStagingIgnoresIncomplete(t *testing.T) {
	const stamp = int64(1700000000000000000)

	t.Run("live with marker moves every staging to broken", func(t *testing.T) {
		d := newLiveDBFixture(t, "live")
		seedLiveMarker(t, d.Path, `{"id":"live","created_ns":1}`)
		makeUnmarkedStaging(t, d, 10, stamp+1, "one")
		makeValidStaging(t, d, 11, stamp+2, "two")
		makeInvalidStaging(t, d, 12, stamp+3, "three", `{bad`)

		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("recoverRestoreStaging: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "data"), "live")
		requireNoRestoreMarker(t, d.Path)
		requireStagingAbsent(t, d)
		if orphan := dirGlob(t, d.Path+".orphan-*"); len(orphan) != 0 {
			t.Fatalf("unexpected orphan dirs: %v", orphan)
		}
		broken := dirGlob(t, d.Path+".broken-*")
		if len(broken) != 3 {
			t.Fatalf("broken dirs = %v, want 3", broken)
		}
		contents := map[string]bool{}
		for _, dir := range broken {
			data, err := os.ReadFile(filepath.Join(dir, "data"))
			if err != nil {
				t.Fatalf("read broken %s: %v", dir, err)
			}
			contents[string(data)] = true
		}
		for _, want := range []string{"one", "two", "three"} {
			if !contents[want] {
				t.Fatalf("broken content %q missing: %v", want, contents)
			}
		}
	})

	t.Run("live with invalid marker also cleans staging", func(t *testing.T) {
		d := newLiveDBFixture(t, "live")
		seedLiveMarker(t, d.Path, `not-json`)
		makeValidStaging(t, d, 1, stamp, "staging")

		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("recoverRestoreStaging: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "data"), "live")
		requireNoRestoreMarker(t, d.Path)
		requireStagingAbsent(t, d)
		if broken := dirGlob(t, d.Path+".broken-*"); len(broken) != 1 {
			t.Fatalf("broken dirs = %v, want 1", broken)
		}
	})

	t.Run("live with marker cleanup failure warns in non-strict", func(t *testing.T) {
		t.Run("remove marker", func(t *testing.T) {
			d := newLiveDBFixture(t, "live")
			seedLiveMarker(t, d.Path, `{"id":"live","created_ns":1}`)
			makeUnmarkedStaging(t, d, 1, stamp, "staging")
			patchMarkerRemove(t, func(string) error { return errors.New("injected remove failure") })

			if err := d.recoverRestoreStaging(); err != nil {
				t.Fatalf("recoverRestoreStaging must warn, not fail: %v", err)
			}
			requirePathExists(t, markerPath(d.Path))
			requireStagingAbsent(t, d)
			if broken := dirGlob(t, d.Path+".broken-*"); len(broken) != 1 {
				t.Fatalf("broken dirs = %v, want 1", broken)
			}
			requireFileContent(t, filepath.Join(d.Path, "data"), "live")
		})

		t.Run("fsync live", func(t *testing.T) {
			d := newLiveDBFixture(t, "live")
			seedLiveMarker(t, d.Path, `{"id":"live","created_ns":1}`)
			makeUnmarkedStaging(t, d, 1, stamp, "staging")
			failFsyncForPath(t, d.Path)

			if err := d.recoverRestoreStaging(); err != nil {
				t.Fatalf("recoverRestoreStaging must warn, not fail: %v", err)
			}
			requireNoRestoreMarker(t, d.Path)
			requireStagingAbsent(t, d)
			if broken := dirGlob(t, d.Path+".broken-*"); len(broken) != 1 {
				t.Fatalf("broken dirs = %v, want 1", broken)
			}
		})
	})

	t.Run("live without marker moves staging to orphan", func(t *testing.T) {
		d := newLiveDBFixture(t, "live")
		makeUnmarkedStaging(t, d, 1, stamp+1, "one")
		makeUnmarkedStaging(t, d, 2, stamp+2, "two")

		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("recoverRestoreStaging: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "data"), "live")
		requireStagingAbsent(t, d)
		if broken := dirGlob(t, d.Path+".broken-*"); len(broken) != 0 {
			t.Fatalf("unexpected broken dirs: %v", broken)
		}
		orphan := dirGlob(t, d.Path+".orphan-*")
		if len(orphan) != 2 {
			t.Fatalf("orphan dirs = %v, want 2", orphan)
		}
		contents := map[string]bool{}
		for _, dir := range orphan {
			data, err := os.ReadFile(filepath.Join(dir, "data"))
			if err != nil {
				t.Fatalf("read orphan %s: %v", dir, err)
			}
			contents[string(data)] = true
		}
		if !contents["one"] || !contents["two"] {
			t.Fatalf("orphan contents = %v, want one and two", contents)
		}
	})

	t.Run("live without marker quarantines valid and invalid staging", func(t *testing.T) {
		d := newLiveDBFixture(t, "live")
		makeValidStaging(t, d, 1, stamp+1, "valid")
		makeInvalidStaging(t, d, 2, stamp+2, "invalid", `{"id":"","created_ns":1}`)

		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("recoverRestoreStaging: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "data"), "live")
		requireStagingAbsent(t, d)
		if broken := dirGlob(t, d.Path+".broken-*"); len(broken) != 0 {
			t.Fatalf("unexpected broken dirs: %v", broken)
		}
		orphan := dirGlob(t, d.Path+".orphan-*")
		if len(orphan) != 2 {
			t.Fatalf("orphan dirs = %v, want 2", orphan)
		}
		contents := map[string]bool{}
		for _, dir := range orphan {
			data, err := os.ReadFile(filepath.Join(dir, "data"))
			if err != nil {
				t.Fatalf("read orphan %s: %v", dir, err)
			}
			contents[string(data)] = true
		}
		if !contents["valid"] || !contents["invalid"] {
			t.Fatalf("orphan contents = %v, want valid and invalid", contents)
		}
	})

	t.Run("orphan rename failure warns in non-strict and aborts strict", func(t *testing.T) {
		d := newLiveDBFixture(t, "live")
		staging := makeUnmarkedStaging(t, d, 1, stamp, "staging")
		failRenameWhen(t, func(string, string) bool { return true })

		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("non-strict orphan rename failure must warn: %v", err)
		}
		requirePathExists(t, staging)
		if orphan := dirGlob(t, d.Path+".orphan-*"); len(orphan) != 0 {
			t.Fatalf("unexpected orphan dirs: %v", orphan)
		}
		requireFileContent(t, filepath.Join(d.Path, "data"), "live")

		strict := newSnapshotRestoreFixture(t, "live")
		strictStaging := makeUnmarkedStaging(t, strict, 1, stamp, "staging")
		failRenameWhen(t, func(string, string) bool { return true })

		if _, err := strict.RestoreSnapshot("20250101"); err == nil {
			t.Fatal("strict restore accepted an orphan rename failure")
		}
		requirePathExists(t, strictStaging)
		requireFileContent(t, filepath.Join(strict.Path, "live"), "live")
		if stagingDirs := dirGlob(t, strict.Path+".restore-*"); len(stagingDirs) != 1 {
			t.Fatalf("restore staging dirs = %v, want only the original", stagingDirs)
		}
	})

	t.Run("orphan fsync failure warns in non-strict and aborts strict", func(t *testing.T) {
		d := newLiveDBFixture(t, "live")
		makeUnmarkedStaging(t, d, 1, stamp, "staging")
		failParentFsyncOnCall(t, filepath.Dir(d.Path), 1)

		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("non-strict orphan fsync failure must warn: %v", err)
		}
		requireStagingAbsent(t, d)
		if orphan := dirGlob(t, d.Path+".orphan-*"); len(orphan) != 1 {
			t.Fatalf("orphan dirs = %v, want 1", orphan)
		}

		strict := newSnapshotRestoreFixture(t, "live")
		makeUnmarkedStaging(t, strict, 1, stamp, "staging")
		failParentFsyncOnCall(t, filepath.Dir(strict.Path), 1)

		if _, err := strict.RestoreSnapshot("20250101"); err == nil {
			t.Fatal("strict restore accepted an orphan fsync failure")
		}
		requireStagingAbsent(t, strict)
		if orphan := dirGlob(t, strict.Path+".orphan-*"); len(orphan) != 1 {
			t.Fatalf("strict orphan dirs = %v, want 1", orphan)
		}
		requireFileContent(t, filepath.Join(strict.Path, "live"), "live")
	})

	t.Run("missing live installs newest valid staging and quarantines others", func(t *testing.T) {
		d := &DB{Path: filepath.Join(t.TempDir(), "db")}
		makeValidStaging(t, d, 10, stamp+200, "newest")
		makeValidStaging(t, d, 9, stamp+100, "older-valid")
		makeUnmarkedStaging(t, d, 8, stamp+150, "unmarked")
		makeInvalidStaging(t, d, 7, stamp+120, "invalid", `{bad`)

		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("recoverRestoreStaging: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "data"), "newest")
		requireNoRestoreMarker(t, d.Path)
		requireStagingAbsent(t, d)
		if broken := dirGlob(t, d.Path+".broken-*"); len(broken) != 0 {
			t.Fatalf("unexpected broken dirs: %v", broken)
		}
		orphan := dirGlob(t, d.Path+".orphan-*")
		if len(orphan) != 3 {
			t.Fatalf("orphan dirs = %v, want 3", orphan)
		}
		contents := map[string]bool{}
		for _, dir := range orphan {
			data, err := os.ReadFile(filepath.Join(dir, "data"))
			if err != nil {
				t.Fatalf("read orphan %s: %v", dir, err)
			}
			contents[string(data)] = true
		}
		for _, want := range []string{"older-valid", "unmarked", "invalid"} {
			if !contents[want] {
				t.Fatalf("orphan content %q missing: %v", want, contents)
			}
		}
	})

	t.Run("missing live valid staging quarantine fsync failure aborts", func(t *testing.T) {
		d := &DB{Path: filepath.Join(t.TempDir(), "db")}
		chosen := makeValidStaging(t, d, 2, stamp+200, "chosen")
		makeUnmarkedStaging(t, d, 1, stamp+100, "other")
		restore := failParentFsyncOnCall(t, filepath.Dir(d.Path), 1)

		if err := d.recoverRestoreStaging(); err == nil {
			t.Fatal("accepted quarantine fsync failure")
		}
		requirePathExists(t, chosen)
		requirePathExists(t, markerPath(chosen))
		requirePathAbsent(t, d.Path)
		if orphan := dirGlob(t, d.Path+".orphan-*"); len(orphan) != 1 {
			t.Fatalf("orphan dirs = %v, want 1", orphan)
		}

		restore()
		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("recovery after restoring fsync: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "data"), "chosen")
		requireNoRestoreMarker(t, d.Path)
	})

	t.Run("missing live tie break by directory name", func(t *testing.T) {
		d := &DB{Path: filepath.Join(t.TempDir(), "db")}
		makeValidStaging(t, d, 9, stamp+500, "pid-9")
		makeValidStaging(t, d, 10, stamp+500, "pid-10")

		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("recoverRestoreStaging: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "data"), "pid-9")
		requireNoRestoreMarker(t, d.Path)
		if orphan := dirGlob(t, d.Path+".orphan-*"); len(orphan) != 1 {
			t.Fatalf("orphan dirs = %v, want 1", orphan)
		}
	})

	t.Run("missing live valid install fsync failure leaves live marked", func(t *testing.T) {
		d := &DB{Path: filepath.Join(t.TempDir(), "db")}
		makeValidStaging(t, d, 2, stamp+200, "chosen")
		makeUnmarkedStaging(t, d, 1, stamp+100, "other")
		restore := failParentFsyncOnCall(t, filepath.Dir(d.Path), 2)

		if err := d.recoverRestoreStaging(); err == nil {
			t.Fatal("accepted install fsync failure")
		}
		requireFileContent(t, filepath.Join(d.Path, "data"), "chosen")
		requirePathExists(t, markerPath(d.Path))
		if broken := dirGlob(t, d.Path+".broken-*"); len(broken) != 0 {
			t.Fatalf("unexpected broken dirs: %v", broken)
		}
		if orphan := dirGlob(t, d.Path+".orphan-*"); len(orphan) != 1 {
			t.Fatalf("orphan dirs = %v, want 1", orphan)
		}
		requireStagingAbsent(t, d)

		restore()
		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("second recoverRestoreStaging: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "data"), "chosen")
		requireNoRestoreMarker(t, d.Path)
		if broken := dirGlob(t, d.Path+".broken-*"); len(broken) != 0 {
			t.Fatalf("unexpected broken dirs after cleanup: %v", broken)
		}
		if orphan := dirGlob(t, d.Path+".orphan-*"); len(orphan) != 1 {
			t.Fatalf("orphan dirs after cleanup = %v, want 1", orphan)
		}
	})

	t.Run("missing live valid rename failure preserves staging and orphan", func(t *testing.T) {
		d := &DB{Path: filepath.Join(t.TempDir(), "db")}
		chosen := makeValidStaging(t, d, 2, stamp+200, "chosen")
		makeUnmarkedStaging(t, d, 1, stamp+100, "other")
		failRenameWhen(t, func(_ string, dst string) bool { return dst == d.Path })

		if err := d.recoverRestoreStaging(); err == nil {
			t.Fatal("accepted rename failure")
		}
		requirePathExists(t, chosen)
		requirePathExists(t, markerPath(chosen))
		requirePathAbsent(t, d.Path)
		if orphan := dirGlob(t, d.Path+".orphan-*"); len(orphan) != 1 {
			t.Fatalf("orphan dirs = %v, want 1", orphan)
		}
	})

	t.Run("missing live only invalid markers stay staged", func(t *testing.T) {
		cases := []struct {
			name      string
			pid       string
			createdNs int64
			raw       string
			filename  string
		}{
			{name: "empty id", pid: "1", createdNs: stamp, raw: `{"id":"","created_ns":1700000000000000000}`},
			{name: "zero created_ns", pid: "1", createdNs: stamp, raw: `{"id":"x","created_ns":0}`},
			{name: "negative created_ns", pid: "1", createdNs: stamp, raw: `{"id":"x","created_ns":-1}`},
			{name: "malformed json", pid: "1", createdNs: stamp, raw: `{"id":`},
			{name: "created mismatch", pid: "1", createdNs: stamp, raw: `{"id":"x","created_ns":1700000000000000001}`},
			{name: "nonnumeric pid", pid: "abc", createdNs: stamp, raw: `{"id":"x","created_ns":1700000000000000000}`},
			{name: "garbage name", filename: ".restore-junk"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				d := &DB{Path: filepath.Join(t.TempDir(), "db")}
				var staging string
				if tc.filename != "" {
					staging = d.Path + tc.filename
					writeDBFile(t, filepath.Join(staging, "data"), "staging")
				} else {
					staging = fmt.Sprintf("%s.restore-%s-%d", d.Path, tc.pid, tc.createdNs)
					writeDBFile(t, filepath.Join(staging, "data"), "staging")
					writeFixtureMarker(t, staging, tc.raw)
				}

				err := d.recoverRestoreStaging()
				if err == nil {
					t.Fatal("invalid staging was promoted")
				}
				if !strings.Contains(err.Error(), staging) {
					t.Fatalf("error %q does not mention %s", err, staging)
				}
				requirePathExists(t, staging)
				requireFileContent(t, filepath.Join(staging, "data"), "staging")
				requirePathAbsent(t, d.Path)
			})
		}
	})

	t.Run("missing live only unmarked stays staged", func(t *testing.T) {
		d := &DB{Path: filepath.Join(t.TempDir(), "db")}
		staging := makeUnmarkedStaging(t, d, 1, stamp, "staging")

		err := d.recoverRestoreStaging()
		if err == nil {
			t.Fatal("unmarked staging was promoted")
		}
		if !strings.Contains(err.Error(), staging) {
			t.Fatalf("error %q does not mention %s", err, staging)
		}
		requirePathExists(t, staging)
		requirePathAbsent(t, d.Path)
		if broken := dirGlob(t, d.Path+".broken-*"); len(broken) != 0 {
			t.Fatalf("unexpected broken dirs: %v", broken)
		}
	})

	t.Run("missing live lists every preserved staging path", func(t *testing.T) {
		d := &DB{Path: filepath.Join(t.TempDir(), "db")}
		first := makeUnmarkedStaging(t, d, 1, stamp, "one")
		second := makeUnmarkedStaging(t, d, 2, stamp+1, "two")

		err := d.recoverRestoreStaging()
		if err == nil {
			t.Fatal("unmarked staging was promoted")
		}
		if !strings.Contains(err.Error(), first) || !strings.Contains(err.Error(), second) {
			t.Fatalf("error %q does not list both %s and %s", err, first, second)
		}
		requirePathExists(t, first)
		requirePathExists(t, second)
		requirePathAbsent(t, d.Path)
	})

	t.Run("missing live unmarked with broken database", func(t *testing.T) {
		t.Run("success", func(t *testing.T) {
			d := &DB{Path: filepath.Join(t.TempDir(), "db")}
			makeUnmarkedStaging(t, d, 1, stamp+100, "staging")
			makeBrokenDir(t, d, ".broken-20250101-000000", "broken")

			if err := d.recoverRestoreStaging(); err != nil {
				t.Fatalf("recoverRestoreStaging: %v", err)
			}
			requireFileContent(t, filepath.Join(d.Path, "data"), "broken")
			requireNoRestoreMarker(t, d.Path)
			requireStagingAbsent(t, d)
			if orphan := dirGlob(t, d.Path+".orphan-*"); len(orphan) != 1 {
				t.Fatalf("orphan dirs = %v, want 1", orphan)
			}
		})

		t.Run("quarantine fsync failure aborts", func(t *testing.T) {
			d := &DB{Path: filepath.Join(t.TempDir(), "db")}
			makeUnmarkedStaging(t, d, 1, stamp+100, "staging")
			broken := makeBrokenDir(t, d, ".broken-20250101-000000", "broken")
			restore := failParentFsyncOnCall(t, filepath.Dir(d.Path), 1)

			if err := d.recoverRestoreStaging(); err == nil {
				t.Fatal("accepted quarantine fsync failure")
			}
			requirePathExists(t, broken)
			requirePathAbsent(t, d.Path)
			if orphan := dirGlob(t, d.Path+".orphan-*"); len(orphan) != 1 {
				t.Fatalf("orphan dirs = %v, want 1", orphan)
			}
			restore()
			if err := d.recoverRestoreStaging(); err != nil {
				t.Fatalf("recovery after fsync restore: %v", err)
			}
			requireFileContent(t, filepath.Join(d.Path, "data"), "broken")
		})

		t.Run("quarantine rename failure aborts", func(t *testing.T) {
			d := &DB{Path: filepath.Join(t.TempDir(), "db")}
			staging := makeUnmarkedStaging(t, d, 1, stamp+100, "staging")
			broken := makeBrokenDir(t, d, ".broken-20250101-000000", "broken")
			failRenameWhen(t, func(_ string, dst string) bool {
				return strings.Contains(dst, ".orphan-")
			})

			if err := d.recoverRestoreStaging(); err == nil {
				t.Fatal("accepted quarantine rename failure")
			}
			requirePathExists(t, staging)
			requirePathExists(t, broken)
			requirePathAbsent(t, d.Path)
		})
	})

	t.Run("missing live broken with marker and unmarked staging", func(t *testing.T) {
		t.Run("success strips marker before install", func(t *testing.T) {
			d := &DB{Path: filepath.Join(t.TempDir(), "db")}
			makeUnmarkedStaging(t, d, 1, stamp+100, "staging")
			broken := makeBrokenDir(t, d, ".broken-20250101-000000.000000000", "broken")
			writeFixtureMarker(t, broken, `{"id":"old","created_ns":1}`)

			if err := d.recoverRestoreStaging(); err != nil {
				t.Fatalf("recoverRestoreStaging: %v", err)
			}
			requireFileContent(t, filepath.Join(d.Path, "data"), "broken")
			requireNoRestoreMarker(t, d.Path)
			requireStagingAbsent(t, d)
			if orphan := dirGlob(t, d.Path+".orphan-*"); len(orphan) != 1 {
				t.Fatalf("orphan dirs = %v, want 1", orphan)
			}
		})

		t.Run("marker strip failure aborts", func(t *testing.T) {
			d := &DB{Path: filepath.Join(t.TempDir(), "db")}
			makeUnmarkedStaging(t, d, 1, stamp+100, "staging")
			broken := makeBrokenDir(t, d, ".broken-20250101-000000.000000000", "broken")
			writeFixtureMarker(t, broken, `{"id":"old","created_ns":1}`)
			patchMarkerRemove(t, func(string) error { return errors.New("injected strip failure") })

			if err := d.recoverRestoreStaging(); err == nil {
				t.Fatal("accepted broken marker strip failure")
			}
			requirePathExists(t, broken)
			requirePathExists(t, markerPath(broken))
			requirePathAbsent(t, d.Path)
			if orphan := dirGlob(t, d.Path+".orphan-*"); len(orphan) != 1 {
				t.Fatalf("orphan dirs = %v, want 1", orphan)
			}
		})
	})

	t.Run("missing live broken rename and fsync failure policies", func(t *testing.T) {
		t.Run("rename broken to live failure preserves broken and orphan", func(t *testing.T) {
			d := &DB{Path: filepath.Join(t.TempDir(), "db")}
			makeUnmarkedStaging(t, d, 1, stamp+100, "staging")
			broken := makeBrokenDir(t, d, ".broken-20250101-000000", "broken")
			failRenameWhen(t, func(_ string, dst string) bool { return dst == d.Path })

			if err := d.recoverRestoreStaging(); err == nil {
				t.Fatal("accepted broken rename failure")
			}
			requirePathExists(t, broken)
			requirePathAbsent(t, d.Path)
			if orphan := dirGlob(t, d.Path+".orphan-*"); len(orphan) != 1 {
				t.Fatalf("orphan dirs = %v, want 1", orphan)
			}
		})

		t.Run("parent fsync after broken rename fails", func(t *testing.T) {
			d := &DB{Path: filepath.Join(t.TempDir(), "db")}
			makeUnmarkedStaging(t, d, 1, stamp+100, "staging")
			broken := makeBrokenDir(t, d, ".broken-20250101-000000", "broken")
			writeFixtureMarker(t, broken, `{"id":"old","created_ns":1}`)
			restore := failParentFsyncOnCall(t, filepath.Dir(d.Path), 2)

			if err := d.recoverRestoreStaging(); err == nil {
				t.Fatal("accepted broken install fsync failure")
			}
			requireFileContent(t, filepath.Join(d.Path, "data"), "broken")
			requireNoRestoreMarker(t, d.Path)
			requirePathAbsent(t, broken)
			requireStagingAbsent(t, d)
			if orphan := dirGlob(t, d.Path+".orphan-*"); len(orphan) != 1 {
				t.Fatalf("orphan dirs = %v, want 1", orphan)
			}
			restore()
			if err := d.recoverRestoreStaging(); err != nil {
				t.Fatalf("recovery after fsync restore: %v", err)
			}
			requireFileContent(t, filepath.Join(d.Path, "data"), "broken")
			if orphan := dirGlob(t, d.Path+".orphan-*"); len(orphan) != 1 {
				t.Fatalf("orphan dirs after recovery = %v, want 1", orphan)
			}
		})
	})

	t.Run("missing live fresh start is nil", func(t *testing.T) {
		d := &DB{Path: filepath.Join(t.TempDir(), "db")}
		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("recoverRestoreStaging: %v", err)
		}
		requirePathAbsent(t, d.Path)
	})
}

func TestRestoreMarkerSchemaValidity(t *testing.T) {
	const stamp = int64(1700000000000000000)

	t.Run("classification", func(t *testing.T) {
		re := stagingNameRegexp("db")
		root := t.TempDir()
		unmarkedDir := filepath.Join(root, "db.restore-1-1700000000000000000")
		writeDBFile(t, filepath.Join(unmarkedDir, "data"), "x")
		if got := classifyRestoreStaging(unmarkedDir, filepath.Base(unmarkedDir), re).class; got != stagingUnmarked {
			t.Fatalf("unmarked class = %v", got)
		}
		validDir := filepath.Join(root, "db.restore-1-1700000000000000001")
		writeDBFile(t, filepath.Join(validDir, "data"), "x")
		writeFixtureValidMarker(t, validDir, stamp+1)
		if got := classifyRestoreStaging(validDir, filepath.Base(validDir), re).class; got != stagingValidMarker {
			t.Fatalf("valid class = %v", got)
		}
		invalidDir := filepath.Join(root, "db.restore-1-1700000000000000002")
		writeDBFile(t, filepath.Join(invalidDir, "data"), "x")
		writeFixtureMarker(t, invalidDir, `{"id":"","created_ns":1700000000000000002}`)
		if got := classifyRestoreStaging(invalidDir, filepath.Base(invalidDir), re).class; got != stagingInvalidMarker {
			t.Fatalf("invalid class = %v", got)
		}
		badNameDir := filepath.Join(root, "db.restore-1")
		writeDBFile(t, filepath.Join(badNameDir, "data"), "x")
		writeFixtureValidMarker(t, badNameDir, stamp)
		if got := classifyRestoreStaging(badNameDir, filepath.Base(badNameDir), re).class; got != stagingInvalidMarker {
			t.Fatalf("invalid name with marker class = %v", got)
		}
	})

	t.Run("unknown fields are ignored", func(t *testing.T) {
		d := &DB{Path: filepath.Join(t.TempDir(), "db")}
		staging := makeStagingDir(t, d, 1, stamp, "staging")
		writeFixtureMarker(t, staging, fmt.Sprintf(`{"id":"x","created_ns":%d,"unknown":true}`, stamp))

		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("recoverRestoreStaging: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "data"), "staging")
		requireNoRestoreMarker(t, d.Path)
	})

	t.Run("regular file staging is ignored", func(t *testing.T) {
		d := &DB{Path: filepath.Join(t.TempDir(), "db")}
		regular := fmt.Sprintf("%s.restore-1-%d", d.Path, stamp)
		writeDBFile(t, regular, "not a directory")
		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("recoverRestoreStaging: %v", err)
		}
		requirePathAbsent(t, d.Path)
		requirePathExists(t, regular)

		// A regular staging file must not block the strict post-check either.
		strictDB := newSnapshotRestoreFixture(t, "live")
		strictRegular := fmt.Sprintf("%s.restore-1-%d", strictDB.Path, stamp)
		writeDBFile(t, strictRegular, "not a directory")
		stubExchangeSwap(t)
		day, err := strictDB.RestoreSnapshot("20250101")
		if err != nil {
			t.Fatalf("RestoreSnapshot with regular restore file: %v", err)
		}
		if day != "20250101" {
			t.Fatalf("restored day = %q", day)
		}
		requirePathExists(t, strictRegular)
	})

	t.Run("regular file staging does not block broken restore", func(t *testing.T) {
		d := &DB{Path: filepath.Join(t.TempDir(), "db")}
		regular := fmt.Sprintf("%s.restore-1-%d", d.Path, stamp)
		writeDBFile(t, regular, "not a directory")
		makeBrokenDir(t, d, ".broken-20250101-000000", "broken")

		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("recoverRestoreStaging: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "data"), "broken")
		requirePathExists(t, regular)
	})

	invalidMarkers := []struct {
		name string
		raw  string
	}{
		{name: "empty id", raw: fmt.Sprintf(`{"id":"","created_ns":%d}`, stamp)},
		{name: "zero created_ns", raw: `{"id":"x","created_ns":0}`},
		{name: "negative created_ns", raw: `{"id":"x","created_ns":-5}`},
		{name: "malformed json", raw: `{"id":"x","created_ns":`},
		{name: "mismatch", raw: fmt.Sprintf(`{"id":"x","created_ns":%d}`, stamp+1)},
	}
	for _, tc := range invalidMarkers {
		t.Run("invalid "+tc.name, func(t *testing.T) {
			d := &DB{Path: filepath.Join(t.TempDir(), "db")}
			staging := makeInvalidStaging(t, d, 1, stamp, "staging", tc.raw)

			err := d.recoverRestoreStaging()
			if err == nil {
				t.Fatal("invalid marker staging was promoted")
			}
			if !strings.Contains(err.Error(), staging) {
				t.Fatalf("error %q does not mention %s", err, staging)
			}
			requirePathExists(t, staging)
			requirePathAbsent(t, d.Path)
		})
	}

	t.Run("nonnumeric pid is invalid marker", func(t *testing.T) {
		d := &DB{Path: filepath.Join(t.TempDir(), "db")}
		staging := makeStagingDir(t, d, 0, stamp, "staging")
		badName := fmt.Sprintf("%s.restore-abc-%d", d.Path, stamp)
		if err := os.Rename(staging, badName); err != nil {
			t.Fatal(err)
		}
		writeFixtureMarker(t, badName, fmt.Sprintf(`{"id":"x","created_ns":%d}`, stamp))

		if err := d.recoverRestoreStaging(); err == nil {
			t.Fatal("nonnumeric pid staging was promoted")
		}
		requirePathExists(t, badName)
		requirePathAbsent(t, d.Path)
	})

	t.Run("restore prefix without regex is invalid marker", func(t *testing.T) {
		d := &DB{Path: filepath.Join(t.TempDir(), "db")}
		staging := d.Path + ".restore-junk"
		writeDBFile(t, filepath.Join(staging, "data"), "staging")

		err := d.recoverRestoreStaging()
		if err == nil {
			t.Fatal("prefix-only staging was promoted")
		}
		if !strings.Contains(err.Error(), staging) {
			t.Fatalf("error %q does not mention %s", err, staging)
		}
		requirePathExists(t, staging)
		requirePathAbsent(t, d.Path)
	})
}

func TestRecoverRestoreStagingBrokenMarkerStripFsyncFailure(t *testing.T) {
	d := &DB{Path: filepath.Join(t.TempDir(), "db")}
	staging := makeUnmarkedStaging(t, d, 1, 1700000000000000000, "staging")
	broken := makeBrokenDir(t, d, ".broken-20250101-000000", "broken")
	writeFixtureMarker(t, broken, `{"id":"old","created_ns":1}`)
	restoreFsync := patchFsyncDir(t, func(path string) error {
		if path == broken {
			return errors.New("injected broken fsync failure")
		}
		return fsyncDir(path)
	})

	if err := d.recoverRestoreStaging(); err == nil {
		t.Fatal("accepted broken marker fsync failure")
	}
	requirePathAbsent(t, d.Path)
	requirePathExists(t, broken)
	requireNoRestoreMarker(t, broken)
	requirePathAbsent(t, staging)
	requirePathExists(t, broken)
	if orphan := dirGlob(t, d.Path+".orphan-*"); len(orphan) != 1 {
		t.Fatalf("orphan dirs = %v, want 1", orphan)
	}
	restoreFsync()

	removeCalls := 0
	patchMarkerRemove(t, func(path string) error {
		removeCalls++
		return removeMarkerFile(path)
	})
	if err := d.recoverRestoreStaging(); err != nil {
		t.Fatalf("second recoverRestoreStaging: %v", err)
	}
	if removeCalls != 0 {
		t.Fatalf("marker removal called %d times on already-cleared broken dir", removeCalls)
	}
	requireFileContent(t, filepath.Join(d.Path, "data"), "broken")
	requireNoRestoreMarker(t, d.Path)
	if orphan := dirGlob(t, d.Path+".orphan-*"); len(orphan) != 1 {
		t.Fatalf("orphan dirs after recovery = %v, want 1", orphan)
	}
}

func TestRecoverRestoreStagingBrokenMoveFailurePreservesMarkerAndStaging(t *testing.T) {
	const stamp = int64(1700000000000000000)

	t.Run("rename failure", func(t *testing.T) {
		d := newLiveDBFixture(t, "live")
		seedLiveMarker(t, d.Path, `{"id":"live","created_ns":1}`)
		staging := makeUnmarkedStaging(t, d, 1, stamp, "staging")
		failRenameWhen(t, func(src, dst string) bool {
			return strings.Contains(src, ".restore-") && strings.Contains(dst, ".broken-")
		})

		if err := d.recoverRestoreStaging(); err == nil {
			t.Fatal("accepted broken rename failure")
		}
		requirePathExists(t, markerPath(d.Path))
		requirePathExists(t, staging)
		requireFileContent(t, filepath.Join(d.Path, "data"), "live")
		if broken := dirGlob(t, d.Path+".broken-*"); len(broken) != 0 {
			t.Fatalf("unexpected broken dirs: %v", broken)
		}
	})

	t.Run("fsync failure after move", func(t *testing.T) {
		d := newLiveDBFixture(t, "live")
		seedLiveMarker(t, d.Path, `{"id":"live","created_ns":1}`)
		makeUnmarkedStaging(t, d, 1, stamp, "staging")
		failParentFsyncOnCall(t, filepath.Dir(d.Path), 1)

		if err := d.recoverRestoreStaging(); err == nil {
			t.Fatal("accepted parent fsync failure")
		}
		requirePathExists(t, markerPath(d.Path))
		requireStagingAbsent(t, d)
		if broken := dirGlob(t, d.Path+".broken-*"); len(broken) != 1 {
			t.Fatalf("broken dirs = %v, want 1", broken)
		}
	})

	t.Run("marker removal failure after successful move warns", func(t *testing.T) {
		d := newLiveDBFixture(t, "live")
		seedLiveMarker(t, d.Path, `{"id":"live","created_ns":1}`)
		makeUnmarkedStaging(t, d, 1, stamp, "staging")
		patchMarkerRemove(t, func(string) error { return errors.New("injected remove failure") })

		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("marker removal failure must warn in non-strict: %v", err)
		}
		requirePathExists(t, markerPath(d.Path))
		requireStagingAbsent(t, d)
		if broken := dirGlob(t, d.Path+".broken-*"); len(broken) != 1 {
			t.Fatalf("broken dirs = %v, want 1", broken)
		}
	})

	t.Run("live fsync failure after successful move warns", func(t *testing.T) {
		d := newLiveDBFixture(t, "live")
		seedLiveMarker(t, d.Path, `{"id":"live","created_ns":1}`)
		makeUnmarkedStaging(t, d, 1, stamp, "staging")
		failFsyncForPath(t, d.Path)

		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("live fsync failure must warn in non-strict: %v", err)
		}
		requireNoRestoreMarker(t, d.Path)
		requireStagingAbsent(t, d)
		if broken := dirGlob(t, d.Path+".broken-*"); len(broken) != 1 {
			t.Fatalf("broken dirs = %v, want 1", broken)
		}
	})
}

func TestRecoverRestoreStagingStaleMarkerAfterSecondExchangeCrash(t *testing.T) {
	d := newLiveDBFixture(t, "new-live")
	seedLiveMarker(t, d.Path, `{"id":"new-live","created_ns":1}`)
	const stamp = int64(1700000000000000000)
	stale := makeValidStaging(t, d, 1, stamp, "stale-old-live")

	if err := d.recoverRestoreStaging(); err != nil {
		t.Fatalf("recoverRestoreStaging: %v", err)
	}
	requireFileContent(t, filepath.Join(d.Path, "data"), "new-live")
	requireNoRestoreMarker(t, d.Path)
	requirePathAbsent(t, stale)
	broken := dirGlob(t, d.Path+".broken-*")
	if len(broken) != 1 {
		t.Fatalf("broken dirs = %v, want 1", broken)
	}
	requireFileContent(t, filepath.Join(broken[0], "data"), "stale-old-live")
	requirePathExists(t, markerPath(broken[0]))
}

func TestRecoverRestoreStagingMarkerWithoutStaging(t *testing.T) {
	d := newLiveDBFixture(t, "live")
	seedLiveMarker(t, d.Path, `{"id":"live","created_ns":1}`)

	if err := d.recoverRestoreStaging(); err != nil {
		t.Fatalf("recoverRestoreStaging: %v", err)
	}
	requireFileContent(t, filepath.Join(d.Path, "data"), "live")
	requireNoRestoreMarker(t, d.Path)
	if broken := dirGlob(t, d.Path+".broken-*"); len(broken) != 0 {
		t.Fatalf("unexpected broken dirs: %v", broken)
	}
	if orphan := dirGlob(t, d.Path+".orphan-*"); len(orphan) != 0 {
		t.Fatalf("unexpected orphan dirs: %v", orphan)
	}
}

func TestRecoverRestoreStagingNewestBroken(t *testing.T) {
	t.Run("nano beats legacy", func(t *testing.T) {
		d := &DB{Path: filepath.Join(t.TempDir(), "db")}
		makeBrokenDir(t, d, ".broken-20240101-000000", "legacy")
		makeBrokenDir(t, d, ".broken-20250101-000000.000000000", "nano")

		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("recoverRestoreStaging: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "data"), "nano")
	})

	t.Run("suffix breaks equal timestamp", func(t *testing.T) {
		d := &DB{Path: filepath.Join(t.TempDir(), "db")}
		base := makeBrokenDir(t, d, ".broken-20250101-000000.000000000", "base")
		suffix := makeBrokenDir(t, d, ".broken-20250101-000000.000000000-2", "suffix")
		old := time.Unix(1, 0)
		if err := os.Chtimes(base, old, old); err != nil {
			t.Fatal(err)
		}

		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("recoverRestoreStaging: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "data"), "suffix")
		requirePathAbsent(t, suffix)
	})

	t.Run("non parsing uses mtime", func(t *testing.T) {
		d := &DB{Path: filepath.Join(t.TempDir(), "db")}
		named := makeBrokenDir(t, d, ".broken-20250101-000000.000000000", "named")
		garbage := makeBrokenDir(t, d, ".broken-not-a-timestamp", "garbage")
		old := time.Date(2020, 1, 1, 0, 0, 0, 0, time.Local)
		if err := os.Chtimes(named, old, old); err != nil {
			t.Fatal(err)
		}
		newer := time.Now().Add(time.Hour)
		if err := os.Chtimes(garbage, newer, newer); err != nil {
			t.Fatal(err)
		}

		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("recoverRestoreStaging: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "data"), "garbage")
	})

	t.Run("manual db.broken uses mtime", func(t *testing.T) {
		d := &DB{Path: filepath.Join(t.TempDir(), "db")}
		named := makeBrokenDir(t, d, ".broken-20250101-000000", "named")
		manual := makeBrokenDir(t, d, ".broken", "manual")
		old := time.Date(2020, 1, 1, 0, 0, 0, 0, time.Local)
		if err := os.Chtimes(named, old, old); err != nil {
			t.Fatal(err)
		}
		newer := time.Now().Add(time.Hour)
		if err := os.Chtimes(manual, newer, newer); err != nil {
			t.Fatal(err)
		}

		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("recoverRestoreStaging: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "data"), "manual")
	})
}

func TestRecoverRestoreStagingBrokenOrderUsesLocalTime(t *testing.T) {
	origLocal := time.Local
	time.Local = time.FixedZone("UTC+05:30", 5*3600+30*60)
	t.Cleanup(func() { time.Local = origLocal })

	t.Run("mtime beats local named timestamp", func(t *testing.T) {
		d := &DB{Path: filepath.Join(t.TempDir(), "db")}
		makeBrokenDir(t, d, ".broken-20250101-000000.000000000", "named")
		manual := makeBrokenDir(t, d, ".broken", "manual")
		// 2025-01-01 00:00 local (+05:30) is 2024-12-31 18:30 UTC.
		// The manual directory mtime 20:00 UTC is therefore newer.
		mt := time.Date(2024, 12, 31, 20, 0, 0, 0, time.UTC)
		if err := os.Chtimes(manual, mt, mt); err != nil {
			t.Fatal(err)
		}

		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("recoverRestoreStaging: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "data"), "manual")
	})

	t.Run("legacy and nano names parse in local zone", func(t *testing.T) {
		d := &DB{Path: filepath.Join(t.TempDir(), "db")}
		makeBrokenDir(t, d, ".broken-20241231-120000", "legacy")
		makeBrokenDir(t, d, ".broken-20241231-120000.500000000", "nano")
		manual := makeBrokenDir(t, d, ".broken", "manual")
		// 2024-12-31 12:00:00.5 local is 06:30:00.5 UTC.
		older := time.Date(2024, 12, 31, 6, 30, 0, 0, time.UTC)
		if err := os.Chtimes(manual, older, older); err != nil {
			t.Fatal(err)
		}

		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("recoverRestoreStaging: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "data"), "nano")
	})

	t.Run("suffix wins equal local timestamp", func(t *testing.T) {
		d := &DB{Path: filepath.Join(t.TempDir(), "db")}
		plain := makeBrokenDir(t, d, ".broken-20250101-000000.000000000", "plain")
		suffixed := makeBrokenDir(t, d, ".broken-20250101-000000.000000000-2", "suffixed")
		newer := time.Now().Add(time.Hour)
		if err := os.Chtimes(plain, newer, newer); err != nil {
			t.Fatal(err)
		}
		older := time.Unix(1, 0)
		if err := os.Chtimes(suffixed, older, older); err != nil {
			t.Fatal(err)
		}

		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("recoverRestoreStaging: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "data"), "suffixed")
	})
}

func TestRestoreSnapshotUniqueBrokenSuffix(t *testing.T) {
	ts := time.Date(2025, 1, 2, 3, 4, 5, 123456789, time.Local)
	stamp := ts.Format(restoreNanoStampFormat)

	t.Run("broken helper uses lstat and suffixes", func(t *testing.T) {
		parent := t.TempDir()
		first := uniqueSiblingPath(parent, "db", "broken", ts)
		wantFirst := filepath.Join(parent, "db.broken-"+stamp)
		if first != wantFirst {
			t.Fatalf("first = %q, want %q", first, wantFirst)
		}
		// An empty existing directory must be skipped even though Linux allows
		// renaming over it.
		if err := os.MkdirAll(first, 0700); err != nil {
			t.Fatal(err)
		}
		second := uniqueSiblingPath(parent, "db", "broken", ts)
		wantSecond := filepath.Join(parent, "db.broken-"+stamp+"-2")
		if second != wantSecond {
			t.Fatalf("second = %q, want %q", second, wantSecond)
		}
		if err := os.MkdirAll(second, 0700); err != nil {
			t.Fatal(err)
		}
		third := uniqueSiblingPath(parent, "db", "broken", ts)
		wantThird := filepath.Join(parent, "db.broken-"+stamp+"-3")
		if third != wantThird {
			t.Fatalf("third = %q, want %q", third, wantThird)
		}
	})

	t.Run("orphan helper uses lstat and suffixes", func(t *testing.T) {
		parent := t.TempDir()
		first := filepath.Join(parent, "db.orphan-"+stamp)
		second := filepath.Join(parent, "db.orphan-"+stamp+"-2")
		for _, dir := range []string{first, second} {
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
		}
		got := uniqueSiblingPath(parent, "db", "orphan", ts)
		want := filepath.Join(parent, "db.orphan-"+stamp+"-3")
		if got != want {
			t.Fatalf("orphan path = %q, want %q", got, want)
		}
	})

	t.Run("timestamp parsing supports legacy nano and suffixes", func(t *testing.T) {
		nano, rank, ok := parseRestoreTimestamp("20250102-030405.123456789-2")
		if !ok || rank != 2 || !nano.Equal(ts) {
			t.Fatalf("nano parse = %v, %d, %v; want %v, 2, true", nano, rank, ok, ts)
		}
		legacy, rank, ok := parseRestoreTimestamp("20250102-030405-3")
		wantLegacy := time.Date(2025, 1, 2, 3, 4, 5, 0, time.Local)
		if !ok || rank != 3 || !legacy.Equal(wantLegacy) {
			t.Fatalf("legacy parse = %v, %d, %v; want %v, 3, true", legacy, rank, ok, wantLegacy)
		}
		if _, rank, ok := parseRestoreTimestamp("20250102-030405.123456789"); !ok || rank != 0 {
			t.Fatalf("plain nano rank = %d, %v; want 0, true", rank, ok)
		}
		if _, rank, ok := parseRestoreTimestamp("20250102-030405"); !ok || rank != 0 {
			t.Fatalf("plain legacy rank = %d, %v; want 0, true", rank, ok)
		}
		if _, _, ok := parseRestoreTimestamp("not-a-timestamp"); ok {
			t.Fatal("garbage parsed as a timestamp")
		}
	})

	t.Run("equal timestamp suffix and name tie break", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			base string
			rank string
			want string
		}{
			{name: "legacy suffix", base: ".broken-20250102-030405", rank: "-2", want: "suffix"},
			{name: "nano suffix", base: ".broken-20250102-030405.123456789", rank: "-2", want: "suffix"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				d := &DB{Path: filepath.Join(t.TempDir(), "db")}
				plain := makeBrokenDir(t, d, tc.base, "plain")
				suffixed := makeBrokenDir(t, d, tc.base+tc.rank, "suffix")
				newer := time.Now().Add(time.Hour)
				if err := os.Chtimes(plain, newer, newer); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(suffixed, time.Unix(1, 0), time.Unix(1, 0)); err != nil {
					t.Fatal(err)
				}

				if err := d.recoverRestoreStaging(); err != nil {
					t.Fatalf("recoverRestoreStaging: %v", err)
				}
				requireFileContent(t, filepath.Join(d.Path, "data"), tc.want)
			})
		}
	})

	t.Run("backups ignore broken and orphan sibling fixtures", func(t *testing.T) {
		root := t.TempDir()
		d := &DB{Path: filepath.Join(root, "db")}
		backups := d.backupsDir()
		writeDBFile(t, filepath.Join(backups, "db-20250101", "f"), "snapshot")
		for _, name := range []string{
			"db.broken-" + stamp,
			"db.broken-" + stamp + "-2",
			"db.orphan-" + stamp,
			"db.orphan-" + stamp + "-2",
		} {
			if err := os.MkdirAll(filepath.Join(backups, name), 0700); err != nil {
				t.Fatal(err)
			}
		}
		days := d.snapshotDays()
		if len(days) != 1 || days[0] != "20250101" {
			t.Fatalf("snapshotDays() = %v, want [20250101]", days)
		}
		listed, err := d.ListSnapshots()
		if err != nil {
			t.Fatal(err)
		}
		if len(listed) != 1 || listed[0].Day != "20250101" {
			t.Fatalf("ListSnapshots() = %+v, want only 20250101", listed)
		}
	})
}

func TestRecoverRestoreStagingCrashScenarios(t *testing.T) {
	const stamp = int64(1700000000000000000)

	t.Run("crash after partial copy before marker", func(t *testing.T) {
		d := &DB{Path: filepath.Join(t.TempDir(), "db")}
		staging := makeUnmarkedStaging(t, d, 1, stamp, "partial")

		if err := d.recoverRestoreStaging(); err == nil {
			t.Fatal("partial staging without marker was installed")
		}
		requirePathExists(t, staging)
		requirePathAbsent(t, d.Path)
	})

	t.Run("crash after marker before rename", func(t *testing.T) {
		d := &DB{Path: filepath.Join(t.TempDir(), "db")}
		makeValidStaging(t, d, 1, stamp, "complete")

		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("recoverRestoreStaging: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "data"), "complete")
		requireNoRestoreMarker(t, d.Path)
	})

	t.Run("crash after exchange before broken rename", func(t *testing.T) {
		d := newLiveDBFixture(t, "new-live")
		seedLiveMarker(t, d.Path, `{"id":"new-live","created_ns":1}`)
		makeUnmarkedStaging(t, d, 1, stamp, "old-live")

		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("recoverRestoreStaging: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "data"), "new-live")
		requireNoRestoreMarker(t, d.Path)
		broken := dirGlob(t, d.Path+".broken-*")
		if len(broken) != 1 {
			t.Fatalf("broken dirs = %v, want 1", broken)
		}
		requireFileContent(t, filepath.Join(broken[0], "data"), "old-live")
	})

	t.Run("crash after broken rename before marker removal", func(t *testing.T) {
		d := newLiveDBFixture(t, "new-live")
		seedLiveMarker(t, d.Path, `{"id":"new-live","created_ns":1}`)
		makeBrokenDir(t, d, ".broken-20250101-000000.000000000", "old-live")

		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("recoverRestoreStaging: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "data"), "new-live")
		requireNoRestoreMarker(t, d.Path)
		if broken := dirGlob(t, d.Path+".broken-*"); len(broken) != 1 {
			t.Fatalf("broken dirs = %v, want 1", broken)
		}
	})

	t.Run("crash after marker removal leaves broken intact", func(t *testing.T) {
		d := newLiveDBFixture(t, "new-live")
		broken := makeBrokenDir(t, d, ".broken-20250101-000000.000000000", "old-live")

		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("recoverRestoreStaging: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "data"), "new-live")
		requirePathExists(t, broken)
		requireFileContent(t, filepath.Join(broken, "data"), "old-live")
	})

	t.Run("missing live install", func(t *testing.T) {
		d := &DB{Path: filepath.Join(t.TempDir(), "db")}
		broken := makeBrokenDir(t, d, ".broken-20250101-000000.000000000", "old-live")
		makeValidStaging(t, d, 1, stamp, "new-live")

		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("recoverRestoreStaging: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "data"), "new-live")
		requireNoRestoreMarker(t, d.Path)
		requirePathExists(t, broken)
		requireFileContent(t, filepath.Join(broken, "data"), "old-live")
	})

	t.Run("missing live broken fallback", func(t *testing.T) {
		d := &DB{Path: filepath.Join(t.TempDir(), "db")}
		makeBrokenDir(t, d, ".broken-20250101-000000.000000000", "old-live")
		staging := makeUnmarkedStaging(t, d, 1, stamp, "staging")

		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("recoverRestoreStaging: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "data"), "old-live")
		requireNoRestoreMarker(t, d.Path)
		requirePathAbsent(t, staging)
		if orphan := dirGlob(t, d.Path+".orphan-*"); len(orphan) != 1 {
			t.Fatalf("orphan dirs = %v, want 1", orphan)
		}
	})
}

func TestLinkTreeSkipsRestoreMarker(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, restoreMarkerName), []byte(`{"id":"x","created_ns":1}`), 0600); err != nil {
		t.Fatal(err)
	}
	writeDBFile(t, filepath.Join(src, "config.json"), "content")
	writeDBFile(t, filepath.Join(src, "sub", restoreMarkerName), "nested")

	dst := t.TempDir()
	if err := linkTree(src, dst); err != nil {
		t.Fatalf("linkTree: %v", err)
	}
	requirePathAbsent(t, filepath.Join(dst, restoreMarkerName))
	requireFileContent(t, filepath.Join(dst, "sub", restoreMarkerName), "nested")
	requireFileContent(t, filepath.Join(dst, "config.json"), "content")
	requirePathExists(t, filepath.Join(src, restoreMarkerName))

	d := &DB{Path: filepath.Join(t.TempDir(), "db")}
	if err := linkTree(src, filepath.Join(d.backupsDir(), "db-20250101")); err != nil {
		t.Fatal(err)
	}
	writeDBFile(t, filepath.Join(d.Path, "live"), "live")
	stubExchangeSwap(t)
	day, err := d.RestoreSnapshot("20250101")
	if err != nil {
		t.Fatalf("RestoreSnapshot: %v", err)
	}
	if day != "20250101" {
		t.Fatalf("restored day = %q", day)
	}
	requireNoRestoreMarker(t, d.Path)
	requireFileContent(t, filepath.Join(d.Path, "config.json"), "content")
}

func TestCopyTreeSkipsRestoreMarker(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, restoreMarkerName), []byte(`{"id":"x","created_ns":1}`), 0600); err != nil {
		t.Fatal(err)
	}
	writeDBFile(t, filepath.Join(src, "config.json"), "content")
	writeDBFile(t, filepath.Join(src, "sub", restoreMarkerName), "nested")

	dst := t.TempDir()
	if err := copyTree(src, dst); err != nil {
		t.Fatalf("copyTree: %v", err)
	}
	requirePathAbsent(t, filepath.Join(dst, restoreMarkerName))
	requireFileContent(t, filepath.Join(dst, "sub", restoreMarkerName), "nested")
	requireFileContent(t, filepath.Join(dst, "config.json"), "content")
	requirePathExists(t, filepath.Join(src, restoreMarkerName))

	// A snapshot built from a source with a stray marker restores without one.
	d := &DB{Path: filepath.Join(t.TempDir(), "db")}
	if err := copyTree(src, filepath.Join(d.backupsDir(), "db-20250101")); err != nil {
		t.Fatal(err)
	}
	writeDBFile(t, filepath.Join(d.Path, "live"), "live")
	stubExchangeSwap(t)
	day, err := d.RestoreSnapshot("20250101")
	if err != nil {
		t.Fatalf("RestoreSnapshot: %v", err)
	}
	if day != "20250101" {
		t.Fatalf("restored day = %q", day)
	}
	requireNoRestoreMarker(t, d.Path)
	requireFileContent(t, filepath.Join(d.Path, "config.json"), "content")
}

func TestMigrateToEncryptedReportsRoutingStatError(t *testing.T) {
	root := t.TempDir()
	d := &DB{Path: filepath.Join(root, "db"), KeyPath: filepath.Join(root, "db.key")}
	d.loadOrCreateKey()
	if err := os.MkdirAll(d.Path, 0700); err != nil {
		t.Fatal(err)
	}
	// A self-referencing symlink fails with ELOOP even as root.
	if err := os.Symlink("routing.json", d.GetRoutingFilePath()); err != nil {
		t.Fatal(err)
	}

	err := d.MigrateToEncrypted()
	if err == nil {
		t.Fatal("MigrateToEncrypted swallowed a non-ENOENT routing error")
	}
	if !strings.Contains(err.Error(), "routing.json") {
		t.Fatalf("error %q does not mention routing.json", err)
	}

	d.snapshotAfterStartup(true, true, err)
	if days := d.snapshotDays(); len(days) != 0 {
		t.Fatalf("snapshot created after migration error: %v", days)
	}
}

func TestSnapshotForceSweepDatOnlyKeepsDay(t *testing.T) {
	d := newTestDB(t)
	d.KeyPath = d.GetKeyFilePath()

	today := time.Now().Format("20060102")
	writeDBFile(t, filepath.Join(d.backupsDir(), "db-"+today, "config.json"), `{}`)
	datDay := "20250101"
	dat := filepath.Join(d.backupsDir(), "db-"+datDay, "groups", "1", "routing", "geo", "1", "geoip.dat")
	writeDBFile(t, dat, "geo")

	d.snapshotAfterStartup(true, true, nil)

	requirePathExists(t, filepath.Join(d.backupsDir(), "db-"+datDay))
	requireFileContent(t, dat, "geo")
	if days := d.snapshotDays(); len(days) != 2 {
		t.Fatalf("snapshotDays() = %v, want today and dat day", days)
	}
}

func TestSnapshotSweepWalkErrorKeepsDay(t *testing.T) {
	d := newTestDB(t)
	d.KeyPath = d.GetKeyFilePath()
	day := "20250101"
	writeDBFile(t, filepath.Join(d.backupsDir(), "db-"+day, "config.json"), `{}`)
	old := fileIsEncryptedFn
	fileIsEncryptedFn = func(path string) (bool, error) {
		return false, errors.New("injected read error")
	}
	t.Cleanup(func() { fileIsEncryptedFn = old })

	d.removePlaintextSnapshots(time.Now().Format("20060102"))

	requirePathExists(t, filepath.Join(d.backupsDir(), "db-"+day))
	requireFileContent(t, filepath.Join(d.backupsDir(), "db-"+day, "config.json"), `{}`)
}

func TestSnapshotSweepIgnoresForeignDirs(t *testing.T) {
	d := newTestDB(t)
	d.KeyPath = d.GetKeyFilePath()
	today := time.Now().Format("20060102")
	valid := filepath.Join(d.backupsDir(), "db-20250101")
	writeDBFile(t, filepath.Join(valid, "config.json"), `{}`)
	foreign := filepath.Join(d.backupsDir(), "not-a-day")
	writeDBFile(t, filepath.Join(foreign, "config.json"), `{}`)
	broken := filepath.Join(d.backupsDir(), "db.broken-20250101-000000")
	writeDBFile(t, filepath.Join(broken, "config.json"), `{}`)
	orphan := filepath.Join(d.backupsDir(), "db.orphan-20250101-000000")
	writeDBFile(t, filepath.Join(orphan, "config.json"), `{}`)
	tmp := filepath.Join(d.backupsDir(), "db-20250102.tmp")
	writeDBFile(t, filepath.Join(tmp, "config.json"), `{}`)

	d.removePlaintextSnapshots(today)

	for _, path := range []string{foreign, broken, orphan, tmp} {
		requirePathExists(t, path)
	}
}
