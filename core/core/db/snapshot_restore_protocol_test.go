package db

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// stubExchangeSwap replaces the exchange syscall with a real three-rename swap
// so exchange-path tests do not depend on the filesystem supporting
// RENAME_EXCHANGE. It uses os.Rename directly, not the injected renameDirFn.
func stubExchangeSwap(t *testing.T) {
	t.Helper()
	old := renameExchangeFn
	renameExchangeFn = func(a, b string) error {
		tmp := filepath.Join(filepath.Dir(a), ".exchange-swap-"+strconv.FormatInt(time.Now().UnixNano(), 10))
		if err := os.Rename(a, tmp); err != nil {
			return err
		}
		if err := os.Rename(b, a); err != nil {
			_ = os.Rename(tmp, a)
			return err
		}
		return os.Rename(tmp, b)
	}
	t.Cleanup(func() { renameExchangeFn = old })
}

func assertDegradedRestoreSuccess(t *testing.T, d *DB, day string, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("RestoreSnapshot: %v", err)
	}
	if want := d.latestSnapshotDay(); day != want {
		t.Fatalf("restored day = %q, want %q", day, want)
	}
	if d.degraded.Load() {
		t.Fatal("degraded flag still set after successful restore")
	}
	if got := d.degradedErr.Load(); got != "" {
		t.Fatalf("degradedErr = %v, want empty", got)
	}
	if st := d.Status(); st.State != "ok" || st.Error != "" {
		t.Fatalf("Status() = %+v, want ok", st)
	}
}

func useFallbackExchange(t *testing.T) {
	t.Helper()
	old := renameExchangeFn
	renameExchangeFn = func(string, string) error { return unix.EINVAL }
	t.Cleanup(func() { renameExchangeFn = old })
}

func patchNow(t *testing.T, ts time.Time) {
	t.Helper()
	old := nowFn
	nowFn = func() time.Time { return ts }
	t.Cleanup(func() { nowFn = old })
}

func brokenContains(t *testing.T, brokenDir, file, content string) bool {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(brokenDir, file))
	return err == nil && string(got) == content
}

func TestRestoreSnapshotExchangeSuccessKeepsOldDatabase(t *testing.T) {
	d := newSnapshotRestoreFixture(t, "live")
	d.degraded.Store(true)
	d.degradedErr.Store("boom")
	stubExchangeSwap(t)

	day, err := d.RestoreSnapshot("20250101")
	assertDegradedRestoreSuccess(t, d, day, err)
	requireFileContent(t, filepath.Join(d.Path, "restored"), "old")
	requireNoRestoreMarker(t, d.Path)
	requireStagingAbsent(t, d)
	broken := dirGlob(t, d.Path+".broken-*")
	if len(broken) != 1 {
		t.Fatalf("broken dirs = %v, want 1", broken)
	}
	requireFileContent(t, filepath.Join(broken[0], "live"), "live")
	requireNoRestoreMarker(t, broken[0])
	if orphan := dirGlob(t, d.Path+".orphan-*"); len(orphan) != 0 {
		t.Fatalf("unexpected orphan dirs: %v", orphan)
	}
}

func TestRestoreSnapshotBrokenRenameFailureRecoveredOnRestart(t *testing.T) {
	d := newSnapshotRestoreFixture(t, "live")
	d.degraded.Store(true)
	d.degradedErr.Store("boom")
	ts := time.Date(2025, 1, 2, 3, 4, 5, 123456789, time.Local)
	patchNow(t, ts)
	stamp := ts.Format(restoreNanoStampFormat)
	existingBroken := d.Path + ".broken-" + stamp
	if err := os.MkdirAll(existingBroken, 0700); err != nil {
		t.Fatal(err)
	}
	stubExchangeSwap(t)
	restoreRename := failRenameWhen(t, func(src, dst string) bool {
		return strings.Contains(filepath.Base(src), "db.restore-") &&
			strings.Contains(filepath.Base(dst), "db.broken-")
	})

	day, err := d.RestoreSnapshot("20250101")
	assertDegradedRestoreSuccess(t, d, day, err)
	requireFileContent(t, filepath.Join(d.Path, "restored"), "old")
	requirePathExists(t, markerPath(d.Path))
	staging := dirGlob(t, d.Path+".restore-*")
	if len(staging) != 1 {
		t.Fatalf("staging dirs = %v, want 1", staging)
	}
	requireFileContent(t, filepath.Join(staging[0], "live"), "live")
	requireNoRestoreMarker(t, staging[0])
	if broken := dirGlob(t, d.Path+".broken-*"); len(broken) != 1 || broken[0] != existingBroken {
		t.Fatalf("broken dirs before recovery = %v, want only %s", broken, existingBroken)
	}

	restoreRename()
	if err := d.recoverRestoreStaging(); err != nil {
		t.Fatalf("recoverRestoreStaging: %v", err)
	}
	requireFileContent(t, filepath.Join(d.Path, "restored"), "old")
	requireNoRestoreMarker(t, d.Path)
	requireStagingAbsent(t, d)
	broken := dirGlob(t, d.Path+".broken-*")
	if len(broken) != 2 {
		t.Fatalf("broken dirs = %v, want existing + suffix", broken)
	}
	suffixed := d.Path + ".broken-" + stamp + "-2"
	requireFileContent(t, filepath.Join(suffixed, "live"), "live")
	requirePathExists(t, existingBroken)
	entries, err := os.ReadDir(existingBroken)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("existing broken dir changed: %v", entries)
	}
	requireNoRestoreMarker(t, suffixed)
}

func TestRestoreSnapshotReconciliationStrict(t *testing.T) {
	const stamp = int64(1700000000000000000)

	t.Run("a stale live marker removal failure aborts", func(t *testing.T) {
		d := newSnapshotRestoreFixture(t, "live")
		seedLiveMarker(t, d.Path, `{"id":"live","created_ns":1}`)
		patchMarkerRemove(t, func(string) error { return errors.New("injected marker remove failure") })

		if _, err := d.RestoreSnapshot("20250101"); err == nil {
			t.Fatal("strict restore accepted a stale marker removal failure")
		}
		requireFileContent(t, filepath.Join(d.Path, "live"), "live")
		requirePathExists(t, markerPath(d.Path))
		requireStagingAbsent(t, d)
		if broken := dirGlob(t, d.Path+".broken-*"); len(broken) != 0 {
			t.Fatalf("unexpected broken dirs: %v", broken)
		}
	})

	t.Run("b1 live marker fsync failure aborts", func(t *testing.T) {
		d := newSnapshotRestoreFixture(t, "live")
		seedLiveMarker(t, d.Path, `{"id":"live","created_ns":1}`)
		failFsyncForPath(t, d.Path)

		if _, err := d.RestoreSnapshot("20250101"); err == nil {
			t.Fatal("strict restore accepted live marker fsync failure")
		}
		requireFileContent(t, filepath.Join(d.Path, "live"), "live")
		requireNoRestoreMarker(t, d.Path)
		requireStagingAbsent(t, d)
		if broken := dirGlob(t, d.Path+".broken-*"); len(broken) != 0 {
			t.Fatalf("unexpected broken dirs: %v", broken)
		}
	})

	t.Run("b2 non-strict live marker fsync failure warns", func(t *testing.T) {
		d := newSnapshotRestoreFixture(t, "live")
		seedLiveMarker(t, d.Path, `{"id":"live","created_ns":1}`)
		restore := failFsyncForPath(t, d.Path)

		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("non-strict recovery must warn, not fail: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "live"), "live")
		requireNoRestoreMarker(t, d.Path)

		restore()
		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("second recovery after cleanup: %v", err)
		}
		requireNoRestoreMarker(t, d.Path)
	})

	t.Run("b3a non-strict marker removal failure warns", func(t *testing.T) {
		d := &DB{Path: filepath.Join(t.TempDir(), "db")}
		makeValidStaging(t, d, 1, stamp, "recovered")
		restoreRemove := patchMarkerRemove(t, func(path string) error {
			if path == markerPath(d.Path) {
				return errors.New("injected remove failure")
			}
			return removeMarkerFile(path)
		})

		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("non-strict recovery must warn, not fail: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "data"), "recovered")
		requirePathExists(t, markerPath(d.Path))
		requireStagingAbsent(t, d)

		restoreRemove()
		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("second recovery: %v", err)
		}
		requireNoRestoreMarker(t, d.Path)
	})

	t.Run("b3a strict marker removal failure aborts", func(t *testing.T) {
		d := newSnapshotRestoreFixture(t, "")
		makeValidStaging(t, d, 1, stamp, "recovered")
		patchMarkerRemove(t, func(path string) error {
			if path == markerPath(d.Path) {
				return errors.New("injected remove failure")
			}
			return removeMarkerFile(path)
		})

		if _, err := d.RestoreSnapshot("20250101"); err == nil {
			t.Fatal("strict restore accepted marker cleanup failure")
		}
		requireFileContent(t, filepath.Join(d.Path, "data"), "recovered")
		requirePathExists(t, markerPath(d.Path))
		requireStagingAbsent(t, d)
		requirePathAbsent(t, filepath.Join(d.Path, "restored"))
		if broken := dirGlob(t, d.Path+".broken-*"); len(broken) != 0 {
			t.Fatalf("unexpected broken dirs: %v", broken)
		}
	})

	t.Run("b3b non-strict live fsync failure warns and leaves clean live", func(t *testing.T) {
		d := newSnapshotRestoreFixture(t, "")
		makeValidStaging(t, d, 1, stamp, "recovered")
		restore := failFsyncForPath(t, d.Path)

		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("non-strict recovery must warn, not fail: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "data"), "recovered")
		requireNoRestoreMarker(t, d.Path)
		requireStagingAbsent(t, d)

		restore()
		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("second recovery: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "data"), "recovered")
		requireNoRestoreMarker(t, d.Path)

		stubExchangeSwap(t)
		day, err := d.RestoreSnapshot("20250101")
		if err != nil {
			t.Fatalf("strict restore on cleaned state: %v", err)
		}
		if day != "20250101" {
			t.Fatalf("restored day = %q", day)
		}
		requireFileContent(t, filepath.Join(d.Path, "restored"), "old")
	})

	t.Run("b3b strict live fsync failure aborts", func(t *testing.T) {
		d := newSnapshotRestoreFixture(t, "")
		makeValidStaging(t, d, 1, stamp, "recovered")
		failFsyncForPath(t, d.Path)

		if _, err := d.RestoreSnapshot("20250101"); err == nil {
			t.Fatal("strict restore accepted live fsync failure")
		}
		requireFileContent(t, filepath.Join(d.Path, "data"), "recovered")
		requireNoRestoreMarker(t, d.Path)
		requireStagingAbsent(t, d)
		requirePathAbsent(t, filepath.Join(d.Path, "restored"))
	})

	t.Run("c1 orphan fsync failure aborts", func(t *testing.T) {
		d := newSnapshotRestoreFixture(t, "live")
		makeUnmarkedStaging(t, d, 1, stamp, "staging")
		failParentFsyncOnCall(t, filepath.Dir(d.Path), 1)

		if _, err := d.RestoreSnapshot("20250101"); err == nil {
			t.Fatal("strict restore accepted orphan fsync failure")
		}
		requireFileContent(t, filepath.Join(d.Path, "live"), "live")
		requireStagingAbsent(t, d)
		if orphan := dirGlob(t, d.Path+".orphan-*"); len(orphan) != 1 {
			t.Fatalf("orphan dirs = %v, want 1", orphan)
		}
	})

	t.Run("c2 orphan fsync failure non-strict warns and strict aborts", func(t *testing.T) {
		d := newSnapshotRestoreFixture(t, "live")
		makeUnmarkedStaging(t, d, 1, stamp, "staging")
		restore := failParentFsyncOnCall(t, filepath.Dir(d.Path), 1)
		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("non-strict recovery must warn: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "live"), "live")
		requireStagingAbsent(t, d)
		if orphan := dirGlob(t, d.Path+".orphan-*"); len(orphan) != 1 {
			t.Fatalf("orphan dirs = %v, want 1", orphan)
		}
		restore()

		strict := newSnapshotRestoreFixture(t, "live")
		makeUnmarkedStaging(t, strict, 1, stamp, "staging")
		failParentFsyncOnCall(t, filepath.Dir(strict.Path), 1)
		if _, err := strict.RestoreSnapshot("20250101"); err == nil {
			t.Fatal("strict restore accepted orphan fsync failure")
		}
		requireFileContent(t, filepath.Join(strict.Path, "live"), "live")
		requireStagingAbsent(t, strict)
		if orphan := dirGlob(t, strict.Path+".orphan-*"); len(orphan) != 1 {
			t.Fatalf("strict orphan dirs = %v, want 1", orphan)
		}
	})

	t.Run("d1 staging to broken rename failure errors in both modes", func(t *testing.T) {
		d := newLiveDBFixture(t, "live")
		seedLiveMarker(t, d.Path, `{"id":"live","created_ns":1}`)
		staging := makeUnmarkedStaging(t, d, 1, stamp, "staging")
		restore := failRenameWhen(t, func(src, dst string) bool {
			return strings.Contains(filepath.Base(src), "db.restore-") &&
				strings.Contains(filepath.Base(dst), "db.broken-")
		})
		if err := d.recoverRestoreStaging(); err == nil {
			t.Fatal("non-strict accepted broken rename failure")
		}
		requirePathExists(t, staging)
		requirePathExists(t, markerPath(d.Path))
		restore()

		strict := newSnapshotRestoreFixture(t, "live")
		seedLiveMarker(t, strict.Path, `{"id":"live","created_ns":1}`)
		strictStaging := makeUnmarkedStaging(t, strict, 1, stamp, "staging")
		failRenameWhen(t, func(src, dst string) bool {
			return strings.Contains(filepath.Base(src), "db.restore-") &&
				strings.Contains(filepath.Base(dst), "db.broken-")
		})
		if _, err := strict.RestoreSnapshot("20250101"); err == nil {
			t.Fatal("strict restore accepted broken rename failure")
		}
		requirePathExists(t, strictStaging)
		requirePathExists(t, markerPath(strict.Path))
	})

	t.Run("d2 staging to orphan rename failure warns and strict errors", func(t *testing.T) {
		d := newLiveDBFixture(t, "live")
		staging := makeUnmarkedStaging(t, d, 1, stamp, "staging")
		restore := failRenameWhen(t, func(_ string, dst string) bool {
			return strings.Contains(dst, ".orphan-")
		})
		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("non-strict recovery must warn: %v", err)
		}
		requirePathExists(t, staging)
		requireFileContent(t, filepath.Join(d.Path, "data"), "live")
		restore()

		strict := newSnapshotRestoreFixture(t, "live")
		strictStaging := makeUnmarkedStaging(t, strict, 1, stamp, "staging")
		failRenameWhen(t, func(_ string, dst string) bool {
			return strings.Contains(dst, ".orphan-")
		})
		if _, err := strict.RestoreSnapshot("20250101"); err == nil {
			t.Fatal("strict restore accepted orphan rename failure")
		}
		requirePathExists(t, strictStaging)
		requireFileContent(t, filepath.Join(strict.Path, "live"), "live")
	})

	t.Run("e successful step zero cleans state before exchange", func(t *testing.T) {
		d := newSnapshotRestoreFixture(t, "live")
		seedLiveMarker(t, d.Path, `{"id":"live","created_ns":1}`)
		stale := makeValidStaging(t, d, 1, stamp, "stale-staging")
		stubExchangeSwap(t)

		day, err := d.RestoreSnapshot("20250101")
		if err != nil {
			t.Fatalf("RestoreSnapshot: %v", err)
		}
		if day != "20250101" {
			t.Fatalf("restored day = %q", day)
		}
		requireFileContent(t, filepath.Join(d.Path, "restored"), "old")
		requireNoRestoreMarker(t, d.Path)
		requireStagingAbsent(t, d)
		requirePathAbsent(t, stale)
		if orphan := dirGlob(t, d.Path+".orphan-*"); len(orphan) != 0 {
			t.Fatalf("unexpected orphan dirs: %v", orphan)
		}
		broken := dirGlob(t, d.Path+".broken-*")
		if len(broken) != 2 {
			t.Fatalf("broken dirs = %v, want 2", broken)
		}
		foundStale, foundOldLive := false, false
		for _, dir := range broken {
			if brokenContains(t, dir, "data", "stale-staging") {
				foundStale = true
			}
			if brokenContains(t, dir, "live", "live") {
				foundOldLive = true
			}
		}
		if !foundStale || !foundOldLive {
			t.Fatalf("broken dirs missing stale=%v oldLive=%v: %v", foundStale, foundOldLive, broken)
		}
	})

	t.Run("f strict step zero installs valid staging then restores", func(t *testing.T) {
		d := newSnapshotRestoreFixture(t, "")
		makeValidStaging(t, d, 1, stamp, "recovered")
		stubExchangeSwap(t)

		day, err := d.RestoreSnapshot("20250101")
		if err != nil {
			t.Fatalf("RestoreSnapshot: %v", err)
		}
		if day != "20250101" {
			t.Fatalf("restored day = %q", day)
		}
		requireFileContent(t, filepath.Join(d.Path, "restored"), "old")
		requireNoRestoreMarker(t, d.Path)
		requireStagingAbsent(t, d)
		broken := dirGlob(t, d.Path+".broken-*")
		if len(broken) != 1 {
			t.Fatalf("broken dirs = %v, want 1", broken)
		}
		requireFileContent(t, filepath.Join(broken[0], "data"), "recovered")
	})

	t.Run("f strict step zero installs broken then restores", func(t *testing.T) {
		d := newSnapshotRestoreFixture(t, "")
		oldBroken := makeBrokenDir(t, d, ".broken-20250101-000000", "recovered-broken")
		stubExchangeSwap(t)

		day, err := d.RestoreSnapshot("20250101")
		if err != nil {
			t.Fatalf("RestoreSnapshot: %v", err)
		}
		if day != "20250101" {
			t.Fatalf("restored day = %q", day)
		}
		requireFileContent(t, filepath.Join(d.Path, "restored"), "old")
		requireNoRestoreMarker(t, d.Path)
		requireStagingAbsent(t, d)
		requirePathAbsent(t, oldBroken)
		broken := dirGlob(t, d.Path+".broken-*")
		if len(broken) != 1 {
			t.Fatalf("broken dirs = %v, want 1", broken)
		}
		requireFileContent(t, filepath.Join(broken[0], "data"), "recovered-broken")
	})

	t.Run("g non-strict helper warns on marker removal failure", func(t *testing.T) {
		d := newSnapshotRestoreFixture(t, "live")
		seedLiveMarker(t, d.Path, `{"id":"live","created_ns":1}`)
		patchMarkerRemove(t, func(string) error { return errors.New("injected marker remove failure") })

		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("non-strict helper returned error: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "live"), "live")
		requirePathExists(t, markerPath(d.Path))
	})

	t.Run("h strict missing-live marker cleanup failures abort", func(t *testing.T) {
		t.Run("marker remove failure", func(t *testing.T) {
			d := newSnapshotRestoreFixture(t, "")
			makeValidStaging(t, d, 1, stamp, "recovered")
			patchMarkerRemove(t, func(path string) error {
				if path == markerPath(d.Path) {
					return errors.New("injected remove failure")
				}
				return removeMarkerFile(path)
			})
			if _, err := d.RestoreSnapshot("20250101"); err == nil {
				t.Fatal("strict restore accepted marker removal failure")
			}
			requireFileContent(t, filepath.Join(d.Path, "data"), "recovered")
			requirePathExists(t, markerPath(d.Path))
			requireStagingAbsent(t, d)
			requirePathAbsent(t, filepath.Join(d.Path, "restored"))
		})

		t.Run("live fsync failure", func(t *testing.T) {
			d := newSnapshotRestoreFixture(t, "")
			makeValidStaging(t, d, 1, stamp, "recovered")
			failFsyncForPath(t, d.Path)
			if _, err := d.RestoreSnapshot("20250101"); err == nil {
				t.Fatal("strict restore accepted live fsync failure")
			}
			requireFileContent(t, filepath.Join(d.Path, "data"), "recovered")
			requireNoRestoreMarker(t, d.Path)
			requireStagingAbsent(t, d)
			requirePathAbsent(t, filepath.Join(d.Path, "restored"))
		})
	})

	t.Run("i step zero runs before invalid day returns", func(t *testing.T) {
		d := newSnapshotRestoreFixture(t, "live")
		seedLiveMarker(t, d.Path, `{"id":"live","created_ns":1}`)
		stale := makeUnmarkedStaging(t, d, 1, stamp, "staging")

		if _, err := d.RestoreSnapshot("20990101"); err == nil {
			t.Fatal("RestoreSnapshot accepted an unknown day")
		}
		requireFileContent(t, filepath.Join(d.Path, "live"), "live")
		requirePathAbsent(t, filepath.Join(d.Path, "restored"))
		requireNoRestoreMarker(t, d.Path)
		requirePathAbsent(t, stale)
		if broken := dirGlob(t, d.Path+".broken-*"); len(broken) != 1 {
			t.Fatalf("broken dirs = %v, want 1", broken)
		}
	})
}

func TestRestoreSnapshotFallbackStep3FsyncFailure(t *testing.T) {
	d := newSnapshotRestoreFixture(t, "live")
	d.degraded.Store(true)
	d.degradedErr.Store("boom")
	useFallbackExchange(t)
	restoreFsync := failParentFsyncOnCall(t, filepath.Dir(d.Path), 1)

	day, err := d.RestoreSnapshot("20250101")
	assertDegradedRestoreSuccess(t, d, day, err)
	requireFileContent(t, filepath.Join(d.Path, "restored"), "old")
	requirePathExists(t, markerPath(d.Path))
	requireStagingAbsent(t, d)
	broken := dirGlob(t, d.Path+".broken-*")
	if len(broken) != 1 {
		t.Fatalf("broken dirs = %v, want 1", broken)
	}
	requireFileContent(t, filepath.Join(broken[0], "live"), "live")

	restoreFsync()
	if err := d.recoverRestoreStaging(); err != nil {
		t.Fatalf("recoverRestoreStaging: %v", err)
	}
	requireFileContent(t, filepath.Join(d.Path, "restored"), "old")
	requireNoRestoreMarker(t, d.Path)
	if broken := dirGlob(t, d.Path+".broken-*"); len(broken) != 1 {
		t.Fatalf("broken dirs after recovery = %v, want 1", broken)
	}
}

func TestRestoreSnapshotFallbackRollbackPolicy(t *testing.T) {
	t.Run("fallback success", func(t *testing.T) {
		d := newSnapshotRestoreFixture(t, "live")
		d.degraded.Store(true)
		d.degradedErr.Store("boom")
		useFallbackExchange(t)

		day, err := d.RestoreSnapshot("20250101")
		assertDegradedRestoreSuccess(t, d, day, err)
		requireFileContent(t, filepath.Join(d.Path, "restored"), "old")
		requireNoRestoreMarker(t, d.Path)
		requireStagingAbsent(t, d)
		broken := dirGlob(t, d.Path+".broken-*")
		if len(broken) != 1 {
			t.Fatalf("broken dirs = %v, want 1", broken)
		}
		requireFileContent(t, filepath.Join(broken[0], "live"), "live")
		requireNoRestoreMarker(t, broken[0])
	})

	t.Run("rollback success removes staging", func(t *testing.T) {
		d := newSnapshotRestoreFixture(t, "live")
		useFallbackExchange(t)
		failRenameWhen(t, func(src, dst string) bool {
			return strings.Contains(filepath.Base(src), "db.restore-") && dst == d.Path
		})

		_, err := d.RestoreSnapshot("20250101")
		if err == nil {
			t.Fatal("accepted failed second fallback rename")
		}
		if errors.Is(err, errRecoveryRequired) {
			t.Fatalf("rollback success must not require recovery: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "live"), "live")
		requirePathAbsent(t, filepath.Join(d.Path, "restored"))
		requireStagingAbsent(t, d)
		if broken := dirGlob(t, d.Path+".broken-*"); len(broken) != 0 {
			t.Fatalf("unexpected broken dirs: %v", broken)
		}
	})

	t.Run("rollback failure preserves staging and broken", func(t *testing.T) {
		d := newSnapshotRestoreFixture(t, "live")
		useFallbackExchange(t)
		restoreRename := failRenameWhen(t, func(src, dst string) bool {
			if dst != d.Path {
				return false
			}
			base := filepath.Base(src)
			return strings.Contains(base, "db.restore-") || strings.Contains(base, "db.broken-")
		})

		_, err := d.RestoreSnapshot("20250101")
		if !errors.Is(err, errRecoveryRequired) {
			t.Fatalf("RestoreSnapshot error = %v, want errRecoveryRequired", err)
		}
		requirePathAbsent(t, d.Path)
		staging := dirGlob(t, d.Path+".restore-*")
		if len(staging) != 1 {
			t.Fatalf("staging dirs = %v, want 1", staging)
		}
		requireFileContent(t, filepath.Join(staging[0], "restored"), "old")
		requirePathExists(t, markerPath(staging[0]))
		broken := dirGlob(t, d.Path+".broken-*")
		if len(broken) != 1 {
			t.Fatalf("broken dirs = %v, want 1", broken)
		}
		requireFileContent(t, filepath.Join(broken[0], "live"), "live")

		restoreRename()
		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("recoverRestoreStaging: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "restored"), "old")
		requireNoRestoreMarker(t, d.Path)
		requireStagingAbsent(t, d)
		if got := dirGlob(t, d.Path+".broken-*"); len(got) != 1 || got[0] != broken[0] {
			t.Fatalf("broken dirs after recovery = %v, want %s", got, broken[0])
		}
		requireFileContent(t, filepath.Join(broken[0], "live"), "live")
	})
}

func TestRestoreSnapshotBrokenRenameKeepsMarker(t *testing.T) {
	t.Run("broken rename failure", func(t *testing.T) {
		d := newSnapshotRestoreFixture(t, "live")
		d.degraded.Store(true)
		d.degradedErr.Store("boom")
		stubExchangeSwap(t)
		restoreRename := failRenameWhen(t, func(src, dst string) bool {
			return strings.Contains(filepath.Base(src), "db.restore-") &&
				strings.Contains(filepath.Base(dst), "db.broken-")
		})

		day, err := d.RestoreSnapshot("20250101")
		assertDegradedRestoreSuccess(t, d, day, err)
		requireFileContent(t, filepath.Join(d.Path, "restored"), "old")
		requirePathExists(t, markerPath(d.Path))
		staging := dirGlob(t, d.Path+".restore-*")
		if len(staging) != 1 {
			t.Fatalf("staging dirs = %v, want 1", staging)
		}
		requireFileContent(t, filepath.Join(staging[0], "live"), "live")
		requireNoRestoreMarker(t, staging[0])
		if broken := dirGlob(t, d.Path+".broken-*"); len(broken) != 0 {
			t.Fatalf("unexpected broken dirs: %v", broken)
		}
		restoreRename()

		oldRemove := removeMarkerFn
		markerRemovedAfterMove := false
		removeMarkerFn = func(path string) error {
			if path == markerPath(d.Path) {
				if _, err := os.Lstat(staging[0]); !os.IsNotExist(err) {
					return errors.New("marker removed before staging was moved")
				}
				if matches, _ := filepath.Glob(d.Path + ".broken-*"); len(matches) == 0 {
					return errors.New("marker removed before broken directory existed")
				}
				markerRemovedAfterMove = true
			}
			return oldRemove(path)
		}
		t.Cleanup(func() { removeMarkerFn = oldRemove })

		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("recoverRestoreStaging: %v", err)
		}
		if !markerRemovedAfterMove {
			t.Fatal("recovery did not remove the marker from live")
		}
		requireFileContent(t, filepath.Join(d.Path, "restored"), "old")
		requireNoRestoreMarker(t, d.Path)
		requireStagingAbsent(t, d)
		broken := dirGlob(t, d.Path+".broken-*")
		if len(broken) != 1 {
			t.Fatalf("broken dirs = %v, want 1", broken)
		}
		requireFileContent(t, filepath.Join(broken[0], "live"), "live")
	})

	t.Run("post broken rename fsync failure", func(t *testing.T) {
		d := newSnapshotRestoreFixture(t, "live")
		d.degraded.Store(true)
		d.degradedErr.Store("boom")
		stubExchangeSwap(t)
		restoreFsync := failParentFsyncOnCall(t, filepath.Dir(d.Path), 2)

		day, err := d.RestoreSnapshot("20250101")
		assertDegradedRestoreSuccess(t, d, day, err)
		requireFileContent(t, filepath.Join(d.Path, "restored"), "old")
		requirePathExists(t, markerPath(d.Path))
		requireStagingAbsent(t, d)
		broken := dirGlob(t, d.Path+".broken-*")
		if len(broken) != 1 {
			t.Fatalf("broken dirs = %v, want 1", broken)
		}
		requireFileContent(t, filepath.Join(broken[0], "live"), "live")

		restoreFsync()
		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("recoverRestoreStaging: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "restored"), "old")
		requireNoRestoreMarker(t, d.Path)
		if got := dirGlob(t, d.Path+".broken-*"); len(got) != 1 {
			t.Fatalf("broken dirs after recovery = %v, want 1", got)
		}
	})
}

func TestRestoreSnapshotMissingLiveFailurePolicy(t *testing.T) {
	t.Run("rename failure keeps marked staging", func(t *testing.T) {
		d := newSnapshotRestoreFixture(t, "")
		restoreRename := failRenameWhen(t, func(_ string, dst string) bool { return dst == d.Path })

		day, err := d.RestoreSnapshot("20250101")
		if err == nil {
			t.Fatal("accepted missing-live rename failure")
		}
		if day != "" {
			t.Fatalf("day = %q on failed restore", day)
		}
		requirePathAbsent(t, d.Path)
		staging := dirGlob(t, d.Path+".restore-*")
		if len(staging) != 1 {
			t.Fatalf("staging dirs = %v, want 1", staging)
		}
		requireFileContent(t, filepath.Join(staging[0], "restored"), "old")

		raw, err := os.ReadFile(markerPath(staging[0]))
		if err != nil {
			t.Fatalf("read staging marker: %v", err)
		}
		var marker restoreMarker
		if err := json.Unmarshal(raw, &marker); err != nil {
			t.Fatalf("staging marker is not valid JSON: %v (%s)", err, raw)
		}
		if marker.ID == "" {
			t.Fatal("staging marker id is empty")
		}
		re := stagingNameRegexp(filepath.Base(d.Path))
		match := re.FindStringSubmatch(filepath.Base(staging[0]))
		if match == nil {
			t.Fatalf("staging name %q does not match regexp", filepath.Base(staging[0]))
		}
		nameNs, err := strconv.ParseInt(match[2], 10, 64)
		if err != nil {
			t.Fatalf("parse staging created_ns: %v", err)
		}
		if marker.CreatedNs != nameNs {
			t.Fatalf("marker created_ns = %d, want staging name %d", marker.CreatedNs, nameNs)
		}
		if marker.CreatedNs == 0 {
			t.Fatal("marker created_ns is zero")
		}

		restoreRename()
		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("recoverRestoreStaging: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "restored"), "old")
		requireNoRestoreMarker(t, d.Path)
		requireStagingAbsent(t, d)
		if broken := dirGlob(t, d.Path+".broken-*"); len(broken) != 0 {
			t.Fatalf("unexpected broken dirs: %v", broken)
		}
	})

	t.Run("post rename fsync failure returns success with marker", func(t *testing.T) {
		d := newSnapshotRestoreFixture(t, "")
		d.degraded.Store(true)
		d.degradedErr.Store("boom")
		restoreFsync := failFsyncForPath(t, filepath.Dir(d.Path))

		day, err := d.RestoreSnapshot("20250101")
		assertDegradedRestoreSuccess(t, d, day, err)
		requireFileContent(t, filepath.Join(d.Path, "restored"), "old")
		requirePathExists(t, markerPath(d.Path))
		requireStagingAbsent(t, d)
		if broken := dirGlob(t, d.Path+".broken-*"); len(broken) != 0 {
			t.Fatalf("unexpected broken dirs: %v", broken)
		}
		if orphan := dirGlob(t, d.Path+".orphan-*"); len(orphan) != 0 {
			t.Fatalf("unexpected orphan dirs: %v", orphan)
		}

		restoreFsync()
		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("recoverRestoreStaging: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "restored"), "old")
		requireNoRestoreMarker(t, d.Path)
		if broken := dirGlob(t, d.Path+".broken-*"); len(broken) != 0 {
			t.Fatalf("unexpected broken dirs after recovery: %v", broken)
		}
	})
}

func TestRestoreSnapshotMarkerCleanupFailureWarns(t *testing.T) {
	t.Run("marker removal failure", func(t *testing.T) {
		d := newSnapshotRestoreFixture(t, "live")
		d.degraded.Store(true)
		d.degradedErr.Store("boom")
		stubExchangeSwap(t)
		restoreRemove := patchMarkerRemove(t, func(path string) error {
			if path == markerPath(d.Path) {
				return errors.New("injected remove failure")
			}
			return removeMarkerFile(path)
		})

		day, err := d.RestoreSnapshot("20250101")
		assertDegradedRestoreSuccess(t, d, day, err)
		requireFileContent(t, filepath.Join(d.Path, "restored"), "old")
		requirePathExists(t, markerPath(d.Path))
		requireStagingAbsent(t, d)
		broken := dirGlob(t, d.Path+".broken-*")
		if len(broken) != 1 {
			t.Fatalf("broken dirs = %v, want 1", broken)
		}
		requireFileContent(t, filepath.Join(broken[0], "live"), "live")
		requireNoRestoreMarker(t, broken[0])

		restoreRemove()
		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("recoverRestoreStaging: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "restored"), "old")
		requireNoRestoreMarker(t, d.Path)
		if got := dirGlob(t, d.Path+".broken-*"); len(got) != 1 {
			t.Fatalf("broken dirs after recovery = %v, want 1", got)
		}
	})

	t.Run("live fsync failure", func(t *testing.T) {
		d := newSnapshotRestoreFixture(t, "live")
		d.degraded.Store(true)
		d.degradedErr.Store("boom")
		stubExchangeSwap(t)
		restoreFsync := failFsyncForPath(t, d.Path)

		day, err := d.RestoreSnapshot("20250101")
		assertDegradedRestoreSuccess(t, d, day, err)
		requireFileContent(t, filepath.Join(d.Path, "restored"), "old")
		requireNoRestoreMarker(t, d.Path)
		requireStagingAbsent(t, d)
		broken := dirGlob(t, d.Path+".broken-*")
		if len(broken) != 1 {
			t.Fatalf("broken dirs = %v, want 1", broken)
		}
		requireFileContent(t, filepath.Join(broken[0], "live"), "live")

		restoreFsync()
		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("recoverRestoreStaging: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "restored"), "old")
		requireNoRestoreMarker(t, d.Path)
		if got := dirGlob(t, d.Path+".broken-*"); len(got) != 1 {
			t.Fatalf("broken dirs after recovery = %v, want 1", got)
		}
	})
}

func TestRestoreSnapshotMarkerWriteOrFsyncFailure(t *testing.T) {
	checkUnchanged := func(t *testing.T, d *DB) {
		t.Helper()
		requireFileContent(t, filepath.Join(d.Path, "live"), "live")
		requirePathAbsent(t, filepath.Join(d.Path, "restored"))
		requireNoRestoreMarker(t, d.Path)
		requireStagingAbsent(t, d)
		if broken := dirGlob(t, d.Path+".broken-*"); len(broken) != 0 {
			t.Fatalf("unexpected broken dirs: %v", broken)
		}
	}

	t.Run("marker file write failure", func(t *testing.T) {
		d := newSnapshotRestoreFixture(t, "live")
		old := writeMarkerFn
		writeMarkerFn = func(string, []byte) error { return errors.New("injected marker write failure") }
		t.Cleanup(func() { writeMarkerFn = old })

		if _, err := d.RestoreSnapshot("20250101"); err == nil {
			t.Fatal("accepted marker write failure")
		}
		checkUnchanged(t, d)
	})

	t.Run("marker file sync failure", func(t *testing.T) {
		d := newSnapshotRestoreFixture(t, "live")
		old := syncMarkerFn
		syncMarkerFn = func(string) error { return errors.New("injected marker sync failure") }
		t.Cleanup(func() { syncMarkerFn = old })

		if _, err := d.RestoreSnapshot("20250101"); err == nil {
			t.Fatal("accepted marker sync failure")
		}
		checkUnchanged(t, d)
	})

	t.Run("marker directory sync failure", func(t *testing.T) {
		d := newSnapshotRestoreFixture(t, "live")
		patchFsyncDir(t, func(path string) error {
			if strings.Contains(filepath.Base(path), ".restore-") {
				return errors.New("injected marker dir sync failure")
			}
			return fsyncDir(path)
		})

		if _, err := d.RestoreSnapshot("20250101"); err == nil {
			t.Fatal("accepted marker directory sync failure")
		}
		checkUnchanged(t, d)
	})
}

func TestRestoreSnapshotParentFsyncFailureKeepsMarker(t *testing.T) {
	t.Run("step 3 fsync failure", func(t *testing.T) {
		d := newSnapshotRestoreFixture(t, "live")
		d.degraded.Store(true)
		d.degradedErr.Store("boom")
		stubExchangeSwap(t)
		restoreFsync := failParentFsyncOnCall(t, filepath.Dir(d.Path), 1)

		day, err := d.RestoreSnapshot("20250101")
		assertDegradedRestoreSuccess(t, d, day, err)
		requireFileContent(t, filepath.Join(d.Path, "restored"), "old")
		requirePathExists(t, markerPath(d.Path))
		staging := dirGlob(t, d.Path+".restore-*")
		if len(staging) != 1 {
			t.Fatalf("staging dirs after step 3 failure = %v, want 1", staging)
		}
		requireFileContent(t, filepath.Join(staging[0], "live"), "live")
		requireNoRestoreMarker(t, staging[0])
		broken := dirGlob(t, d.Path+".broken-*")
		if len(broken) != 0 {
			t.Fatalf("unexpected broken dirs after step 3 failure: %v", broken)
		}

		restoreFsync()
		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("recoverRestoreStaging: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "restored"), "old")
		requireNoRestoreMarker(t, d.Path)
		requireStagingAbsent(t, d)
		broken = dirGlob(t, d.Path+".broken-*")
		if len(broken) != 1 {
			t.Fatalf("broken dirs = %v, want 1", broken)
		}
		requireFileContent(t, filepath.Join(broken[0], "live"), "live")
		requireNoRestoreMarker(t, broken[0])
	})

	t.Run("step 4 fsync failure", func(t *testing.T) {
		d := newSnapshotRestoreFixture(t, "live")
		d.degraded.Store(true)
		d.degradedErr.Store("boom")
		stubExchangeSwap(t)
		restoreFsync := failParentFsyncOnCall(t, filepath.Dir(d.Path), 2)

		day, err := d.RestoreSnapshot("20250101")
		assertDegradedRestoreSuccess(t, d, day, err)
		requireFileContent(t, filepath.Join(d.Path, "restored"), "old")
		requirePathExists(t, markerPath(d.Path))
		requireStagingAbsent(t, d)
		broken := dirGlob(t, d.Path+".broken-*")
		if len(broken) != 1 {
			t.Fatalf("broken dirs = %v, want 1", broken)
		}
		requireFileContent(t, filepath.Join(broken[0], "live"), "live")

		restoreFsync()
		if err := d.recoverRestoreStaging(); err != nil {
			t.Fatalf("recoverRestoreStaging: %v", err)
		}
		requireFileContent(t, filepath.Join(d.Path, "restored"), "old")
		requireNoRestoreMarker(t, d.Path)
		if got := dirGlob(t, d.Path+".broken-*"); len(got) != 1 {
			t.Fatalf("broken dirs after recovery = %v, want 1", got)
		}
	})
}

func TestRestoreSnapshotMissingLiveNoBroken(t *testing.T) {
	d := newSnapshotRestoreFixture(t, "")
	d.degraded.Store(true)
	d.degradedErr.Store("boom")

	day, err := d.RestoreSnapshot("20250101")
	assertDegradedRestoreSuccess(t, d, day, err)
	requireFileContent(t, filepath.Join(d.Path, "restored"), "old")
	requireNoRestoreMarker(t, d.Path)
	requireStagingAbsent(t, d)
	if broken := dirGlob(t, d.Path+".broken-*"); len(broken) != 0 {
		t.Fatalf("unexpected broken dirs: %v", broken)
	}
	if orphan := dirGlob(t, d.Path+".orphan-*"); len(orphan) != 0 {
		t.Fatalf("unexpected orphan dirs: %v", orphan)
	}
}
