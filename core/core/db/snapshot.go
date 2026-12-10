package db

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"whoisthat-core/lib/logger"
	"whoisthat-core/structs"
)

const (
	snapshotPrefix = "db-"
	snapshotKeep   = 3
)

func (db *DB) backupsDir() string {
	return filepath.Join(filepath.Dir(db.Path), "backups")
}

func (db *DB) snapshotDays() []string {
	entries, err := os.ReadDir(db.backupsDir())
	if err != nil {
		return nil
	}
	var days []string
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), snapshotPrefix) {
			continue
		}
		day := strings.TrimPrefix(e.Name(), snapshotPrefix)
		// A crashed snapshot leaves db-YYYYMMDD.tmp behind. Accept only
		// complete, valid daily directories so it is never listed or restored.
		if _, err := time.Parse("20060102", day); err != nil {
			continue
		}
		days = append(days, day)
	}
	sort.Strings(days)
	return days
}

// cleanupStaleSnapshotTemps removes staging directories left by a crashed
// snapshot. It is called before the daily idempotence check so a stale .tmp
// does not survive just because today's snapshot already exists.
func (db *DB) cleanupStaleSnapshotTemps() {
	entries, err := os.ReadDir(db.backupsDir())
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() && strings.HasPrefix(name, snapshotPrefix) && strings.HasSuffix(name, ".tmp") {
			_ = os.RemoveAll(filepath.Join(db.backupsDir(), name))
		}
	}
}

// ListSnapshots returns valid daily snapshots, newest first. Size is logical
// file size, so hardlinks are counted once per path, not once on disk.
func (db *DB) ListSnapshots() ([]structs.DBBackup, error) {
	backups := []structs.DBBackup{}
	days := db.snapshotDays()
	for i := len(days) - 1; i >= 0; i-- {
		day := days[i]
		dir := filepath.Join(db.backupsDir(), snapshotPrefix+day)
		info, err := os.Stat(dir)
		if err != nil {
			continue
		}
		size, err := snapshotSize(dir)
		if err != nil {
			continue
		}
		backups = append(backups, structs.DBBackup{
			Day:        day,
			SizeBytes:  size,
			ModifiedAt: info.ModTime().Unix(),
		})
	}
	return backups, nil
}

func snapshotSize(root string) (int64, error) {
	var size int64
	err := filepath.Walk(root, func(_ string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			size += info.Size()
		}
		return nil
	})
	return size, err
}

func (db *DB) latestSnapshotDay() string {
	days := db.snapshotDays()
	if len(days) == 0 {
		return ""
	}
	return days[len(days)-1]
}

// snapshotDaily keeps one copy of the database per day (the last three), so a
// damaged or undecryptable database can be restored from the UI with one click.
// Skipped for test databases (no dedicated key path) and when the current key
// already fails to open the files: that copy would be worthless.
func (db *DB) snapshotDaily() {
	db.cleanupStaleSnapshotTemps()
	day := time.Now().Format("20060102")
	for _, d := range db.snapshotDays() {
		if d == day {
			return
		}
	}

	dest := filepath.Join(db.backupsDir(), snapshotPrefix+day)
	tmp := dest + ".tmp"
	_ = os.RemoveAll(tmp)
	if err := linkTree(db.Path, tmp); err != nil {
		logger.Warnf("db: daily snapshot failed: %v", err)
		_ = os.RemoveAll(tmp)
		return
	}
	_ = os.RemoveAll(dest)
	if err := os.Rename(tmp, dest); err != nil {
		logger.Warnf("db: daily snapshot rename failed: %v", err)
		_ = os.RemoveAll(tmp)
		return
	}
	logger.Infof("db: snapshot saved to %s", dest)

	days := db.snapshotDays()
	for len(days) > snapshotKeep {
		_ = os.RemoveAll(filepath.Join(db.backupsDir(), snapshotPrefix+days[0]))
		days = days[1:]
	}
}

// RestoreSnapshot replaces the database with the newest daily snapshot, or
// with the requested day, and keeps the unreadable copy next to it for
// inspection. An empty day keeps the old "newest" behavior.
func (db *DB) RestoreSnapshot(requestedDay string) (string, error) {
	unlockMaintenance := db.lockMaintenance()
	defer unlockMaintenance()
	db.mu.Lock()
	defer db.mu.Unlock()

	days := db.snapshotDays()
	if len(days) == 0 {
		return "", errors.New("no database backup available yet")
	}
	day := days[len(days)-1]
	if requestedDay != "" {
		found := false
		for _, candidate := range days {
			if candidate == requestedDay {
				found = true
				break
			}
		}
		if !found {
			return "", fmt.Errorf("unknown database snapshot %q", requestedDay)
		}
		day = requestedDay
	}
	src := filepath.Join(db.backupsDir(), snapshotPrefix+day)

	broken := db.Path + ".broken-" + time.Now().Format("20060102-150405")
	if err := os.Rename(db.Path, broken); err != nil {
		if !os.IsNotExist(err) {
			return "", fmt.Errorf("cannot move the current database aside: %w", err)
		}
		broken = ""
	}
	if err := copyTree(src, db.Path); err != nil {
		if broken != "" {
			_ = os.Rename(broken, db.Path)
		}
		return "", fmt.Errorf("cannot restore the database backup: %w", err)
	}

	db.degraded.Store(false)
	db.degradedErr.Store("")
	logger.Warnf("db: restored snapshot %s (previous database kept at %s)", day, broken)
	return day, nil
}

// copyTree copies a directory recursively, keeping only files and dirs and
// forcing owner-only permissions. It is used by RestoreSnapshot, where the
// live database must not share inodes with the backup.
func copyTree(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			if skipSnapshotDir(info.Name()) {
				return filepath.SkipDir
			}
			return os.MkdirAll(target, 0700)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		return copyFile(path, target)
	})
}

// linkTree creates a snapshot with hardlinks where the filesystem allows it.
// Every database write replaces a file via rename, so a later update breaks
// the link instead of changing the snapshot.
func linkTree(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			if skipSnapshotDir(info.Name()) {
				return filepath.SkipDir
			}
			return os.MkdirAll(target, 0700)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		if err := os.Link(path, target); err == nil {
			return nil
		}
		return copyFile(path, target)
	})
}

func skipSnapshotDir(name string) bool {
	return isStagingName(name) || strings.HasSuffix(name, ".tmp")
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
