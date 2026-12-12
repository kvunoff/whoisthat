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

// Seams for restore failure injection. Tests replace these and restore them in
// t.Cleanup; there are no parallel tests in this package.
var (
	copyTreeFn  = copyTree
	renameDirFn = os.Rename
)

// snapshotDaily keeps one copy of the database per day (the last three), so a
// damaged or undecryptable database can be restored from the UI with one click.
// Skipped for test databases (no dedicated key path) and when the current key
// already fails to open the files: that copy would be worthless.
//
// force replaces today's snapshot instead of returning early. On filesystems
// with RENAME_EXCHANGE the old directory is swapped out atomically, so a failed
// replacement leaves the previous snapshot in place.
func (db *DB) snapshotDaily(force bool) error {
	db.cleanupStaleSnapshotTemps()
	day := time.Now().Format("20060102")
	dest := filepath.Join(db.backupsDir(), snapshotPrefix+day)
	if !force {
		for _, d := range db.snapshotDays() {
			if d == day {
				return nil
			}
		}
	}

	tmp := dest + ".tmp"
	_ = os.RemoveAll(tmp)
	if err := linkTree(db.Path, tmp); err != nil {
		logger.Warnf("db: daily snapshot failed: %v", err)
		_ = os.RemoveAll(tmp)
		return err
	}

	if force {
		if _, err := os.Stat(dest); err == nil {
			if err := renameExchangeFn(dest, tmp); err == nil {
				_ = os.RemoveAll(tmp)
			} else if exchangeUnsupported(err) {
				if err := os.RemoveAll(dest); err != nil {
					_ = os.RemoveAll(tmp)
					return err
				}
				if err := os.Rename(tmp, dest); err != nil {
					_ = os.RemoveAll(tmp)
					return err
				}
			} else {
				_ = os.RemoveAll(tmp)
				return err
			}
		} else if os.IsNotExist(err) {
			if err := os.Rename(tmp, dest); err != nil {
				_ = os.RemoveAll(tmp)
				return err
			}
		} else {
			_ = os.RemoveAll(tmp)
			return err
		}
	} else if err := os.Rename(tmp, dest); err != nil {
		logger.Warnf("db: daily snapshot rename failed: %v", err)
		_ = os.RemoveAll(tmp)
		return err
	}
	logger.Infof("db: snapshot saved to %s", dest)

	days := db.snapshotDays()
	for len(days) > snapshotKeep {
		_ = os.RemoveAll(filepath.Join(db.backupsDir(), snapshotPrefix+days[0]))
		days = days[1:]
	}
	return nil
}

// recoverRestoreStaging runs before the database directory is created. It
// finishes or rolls back an interrupted restore instead of letting Initialize
// create an empty database and snapshot it as the newest backup.
func (db *DB) recoverRestoreStaging() error {
	parent := filepath.Dir(db.Path)
	base := filepath.Base(db.Path)
	entries, err := os.ReadDir(parent)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}

	var staging, broken []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		switch {
		case strings.HasPrefix(name, base+".restore-"):
			staging = append(staging, filepath.Join(parent, name))
		case name == base+".broken" || strings.HasPrefix(name, base+".broken-"):
			broken = append(broken, filepath.Join(parent, name))
		}
	}

	if _, err := os.Lstat(db.Path); err == nil {
		for _, path := range staging {
			logger.Warnf("db: removing stale restore staging %s", path)
			db.removeStagingPath(path)
		}
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}

	sort.Strings(staging)
	sort.Strings(broken)
	var src string
	switch {
	case len(staging) > 0:
		src = staging[len(staging)-1]
	case len(broken) > 0:
		src = broken[len(broken)-1]
	default:
		return nil
	}
	if err := renameDirFn(src, db.Path); err != nil {
		return fmt.Errorf("cannot put %s back: %w", src, err)
	}
	_ = fsyncDir(parent)
	logger.Warnf("db: recovered database from %s after an interrupted restore", src)
	return nil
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
	parent := filepath.Dir(db.Path)
	staging := fmt.Sprintf("%s.restore-%d-%d", db.Path, os.Getpid(), time.Now().UnixNano())

	if err := copyTreeFn(src, staging); err != nil {
		_ = os.RemoveAll(staging)
		return "", fmt.Errorf("cannot restore the database backup: %w", err)
	}
	if err := syncfs(staging); err != nil {
		_ = os.RemoveAll(staging)
		return "", fmt.Errorf("cannot sync the restored database: %w", err)
	}

	broken := fmt.Sprintf("%s.broken-%s", db.Path, time.Now().Format("20060102-150405.000000000"))
	liveExists := true
	if _, err := os.Stat(db.Path); err != nil {
		if !os.IsNotExist(err) {
			_ = os.RemoveAll(staging)
			return "", fmt.Errorf("cannot inspect the current database: %w", err)
		}
		liveExists = false
	}

	var oldPath string
	if !liveExists {
		if err := renameDirFn(staging, db.Path); err != nil {
			_ = os.RemoveAll(staging)
			return "", fmt.Errorf("cannot install the restored database: %w", err)
		}
		_ = fsyncDir(parent)
	} else if err := renameExchangeFn(db.Path, staging); err == nil {
		// staging now holds the previous live database.
		if err := renameDirFn(staging, broken); err != nil {
			oldPath = staging
			logger.Warnf("db: restored snapshot %s; previous database left at %s: %v", day, staging, err)
		} else {
			oldPath = broken
			_ = fsyncDir(parent)
		}
	} else if exchangeUnsupported(err) {
		if err := renameDirFn(db.Path, broken); err != nil {
			_ = os.RemoveAll(staging)
			return "", fmt.Errorf("cannot move the current database aside: %w", err)
		}
		if err := renameDirFn(staging, db.Path); err != nil {
			if rollbackErr := renameDirFn(broken, db.Path); rollbackErr != nil {
				return "", fmt.Errorf("restore failed: %v; rollback also failed: %v: %w", err, rollbackErr, errRecoveryRequired)
			}
			_ = os.RemoveAll(staging)
			return "", fmt.Errorf("cannot install the restored database: %w", err)
		}
		oldPath = broken
		_ = fsyncDir(parent)
	} else {
		_ = os.RemoveAll(staging)
		return "", fmt.Errorf("cannot swap the database: %w", err)
	}

	db.degraded.Store(false)
	db.degradedErr.Store("")
	logger.Warnf("db: restored snapshot %s (previous database kept at %s)", day, oldPath)
	return day, nil
}

// containsPlaintextJSON reports whether any JSON metadata under root is not in
// the encrypted {"ciphertext":...} wrapper. Geo .dat assets are open by
// design and are ignored.
func (db *DB) containsPlaintextJSON(root string) (bool, error) {
	if _, err := os.Lstat(root); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	plain := false
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		relSlash := filepath.ToSlash(rel)
		if entry.IsDir() {
			if strings.Contains(relSlash, "routing/geo") {
				return filepath.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".json") {
			return nil
		}
		encrypted, err := fileIsEncrypted(path)
		if err != nil {
			return err
		}
		if !encrypted {
			plain = true
			return filepath.SkipAll
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return plain, nil
}

func fileIsEncrypted(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	head := make([]byte, 14)
	n, err := f.Read(head)
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	return n == 14 && string(head) == `{"ciphertext":`, nil
}

// removePlaintextSnapshots deletes older snapshots that still contain
// plaintext JSON metadata. It runs only after a successful encrypted snapshot,
// so a failure cannot leave the user without backups.
func (db *DB) removePlaintextSnapshots(today string) {
	for _, day := range db.snapshotDays() {
		if day == today {
			continue
		}
		dir := filepath.Join(db.backupsDir(), snapshotPrefix+day)
		plain, err := db.containsPlaintextJSON(dir)
		if err != nil {
			logger.Warnf("db: cannot inspect snapshot %s, keeping it: %v", day, err)
			continue
		}
		if !plain {
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			logger.Warnf("db: cannot remove plaintext snapshot %s: %v", day, err)
			continue
		}
		logger.Warnf("db: removed plaintext snapshot %s", day)
	}
}

// snapshotAfterStartup creates or replaces today's snapshot only when the
// migration was clean and the current key opens the database. It also runs the
// plaintext sweep on every start, so leftovers from older releases are removed
// after a later clean start.
func (db *DB) snapshotAfterStartup(recovered, liveExisted bool, migErr error) {
	if !recovered || db.KeyPath == "" || migErr != nil {
		return
	}
	matches, checked := db.keyMatchesDatabase(db.key)
	if !checked || !matches {
		return
	}
	if !liveExisted && len(db.snapshotDays()) > 0 {
		logger.Warn("db: database was recreated; keeping existing snapshots")
		return
	}

	today := time.Now().Format("20060102")
	dir := filepath.Join(db.backupsDir(), snapshotPrefix+today)
	plain, err := db.containsPlaintextJSON(dir)
	if err != nil {
		logger.Warnf("db: cannot inspect today's snapshot, keeping it: %v", err)
		if err := db.snapshotDaily(false); err != nil {
			logger.Warnf("db: daily snapshot failed: %v", err)
		}
		return
	}
	if err := db.snapshotDaily(plain); err != nil {
		logger.Warnf("db: daily snapshot failed: %v", err)
		return
	}
	db.removePlaintextSnapshots(today)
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
