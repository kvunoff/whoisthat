package db

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"whoisthat-core/lib/logger"
	"whoisthat-core/structs"
)

const (
	snapshotPrefix = "db-"
	snapshotKeep   = 3

	restoreMarkerName      = ".restore-ready"
	restoreLegacyStampFmt  = "20060102-150405"
	restoreNanoStampFormat = "20060102-150405.000000000"
)

// restoreMarker is written into a staging directory only after its contents
// have been copied and synced, and travels with the directory into the live
// database. Its removal marks the end of the restore.
type restoreMarker struct {
	ID        string `json:"id"`
	CreatedNs int64  `json:"created_ns"`
}

type stagingClass int

const (
	stagingUnmarked stagingClass = iota
	stagingInvalidMarker
	stagingValidMarker
)

type restoreStaging struct {
	path      string
	name      string
	createdNs int64
	class     stagingClass
}

type brokenEntry struct {
	path    string
	name    string
	modTime time.Time
}

type brokenCandidate struct {
	path string
	name string
	ts   time.Time
	rank int
}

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
	copyTreeFn     = copyTree
	renameDirFn    = os.Rename
	fsyncDirFn     = fsyncDir
	nowFn          = time.Now
	writeMarkerFn  = writeMarkerFile
	syncMarkerFn   = syncMarkerFile
	removeMarkerFn = removeMarkerFile
)

var fileIsEncryptedFn = fileIsEncrypted

func markerPath(dir string) string {
	return filepath.Join(dir, restoreMarkerName)
}

func writeMarkerFile(path string, data []byte) error {
	return os.WriteFile(path, data, 0600)
}

func syncMarkerFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func removeMarkerFile(path string) error {
	err := os.Remove(path)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func writeRestoreMarker(dir string, marker restoreMarker) error {
	data, err := json.Marshal(marker)
	if err != nil {
		return err
	}
	path := markerPath(dir)
	if err := writeMarkerFn(path, data); err != nil {
		return err
	}
	return syncMarkerFn(path)
}

func removeRestoreMarker(dir string) error {
	return removeMarkerFn(markerPath(dir))
}

func markerExists(dir string) (bool, error) {
	_, err := os.Lstat(markerPath(dir))
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, err
}

func newRestoreMarkerID(pid int, createdNs int64) (string, error) {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return fmt.Sprintf("%d-%d-%s", pid, createdNs, hex.EncodeToString(buf)), nil
}

func stagingNameRegexp(base string) *regexp.Regexp {
	return regexp.MustCompile(`^` + regexp.QuoteMeta(base) + `\.restore-([0-9]+)-([0-9]+)$`)
}

func classifyRestoreStaging(dir, name string, re *regexp.Regexp) restoreStaging {
	st := restoreStaging{path: dir, name: name}
	match := re.FindStringSubmatch(name)
	if match == nil {
		st.class = stagingInvalidMarker
		return st
	}
	createdNs, parseErr := strconv.ParseInt(match[2], 10, 64)
	st.createdNs = createdNs
	data, err := os.ReadFile(markerPath(dir))
	if err != nil {
		if os.IsNotExist(err) {
			st.class = stagingUnmarked
		} else {
			st.class = stagingInvalidMarker
		}
		return st
	}
	var marker restoreMarker
	if json.Unmarshal(data, &marker) != nil ||
		marker.ID == "" ||
		marker.CreatedNs <= 0 ||
		parseErr != nil ||
		marker.CreatedNs != createdNs {
		st.class = stagingInvalidMarker
		return st
	}
	st.class = stagingValidMarker
	return st
}

func (db *DB) scanRestoreState(parent, base string) ([]restoreStaging, []brokenEntry, error) {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return nil, nil, err
	}
	re := stagingNameRegexp(base)
	var staging []restoreStaging
	var broken []brokenEntry
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		switch {
		case strings.HasPrefix(name, base+".restore-"):
			staging = append(staging, classifyRestoreStaging(filepath.Join(parent, name), name, re))
		case name == base+".broken" || strings.HasPrefix(name, base+".broken-"):
			info, err := entry.Info()
			if err != nil {
				return nil, nil, err
			}
			broken = append(broken, brokenEntry{
				path:    filepath.Join(parent, name),
				name:    name,
				modTime: info.ModTime(),
			})
		}
	}
	sort.Slice(staging, func(i, j int) bool { return staging[i].name < staging[j].name })
	return staging, broken, nil
}

func parseRestoreSuffix(rest string) (int, bool) {
	if rest == "" {
		return 0, true
	}
	if len(rest) < 2 || rest[0] != '-' {
		return 0, false
	}
	for _, c := range rest[1:] {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	rank, err := strconv.Atoi(rest[1:])
	if err != nil {
		return 0, false
	}
	return rank, true
}

// parseRestoreTimestamp parses the timestamp and optional "-<n>" suffix of a
// .broken/.orphan sibling name in the local time zone.
func parseRestoreTimestamp(rest string) (time.Time, int, bool) {
	if len(rest) >= len(restoreNanoStampFormat) {
		if ts, err := time.ParseInLocation(restoreNanoStampFormat, rest[:len(restoreNanoStampFormat)], time.Local); err == nil {
			if rank, ok := parseRestoreSuffix(rest[len(restoreNanoStampFormat):]); ok {
				return ts, rank, true
			}
		}
	}
	if len(rest) >= len(restoreLegacyStampFmt) {
		if ts, err := time.ParseInLocation(restoreLegacyStampFmt, rest[:len(restoreLegacyStampFmt)], time.Local); err == nil {
			if rank, ok := parseRestoreSuffix(rest[len(restoreLegacyStampFmt):]); ok {
				return ts, rank, true
			}
		}
	}
	return time.Time{}, 0, false
}

func fallbackRestoreRank(rest string) int {
	for i := len(rest) - 1; i >= 0; i-- {
		if rest[i] != '-' {
			continue
		}
		rank, ok := parseRestoreSuffix(rest[i:])
		if ok {
			return rank
		}
		return 0
	}
	return 0
}

func brokenEntryCandidate(entry brokenEntry, base string) brokenCandidate {
	cand := brokenCandidate{path: entry.path, name: entry.name}
	if entry.name == base+".broken" {
		cand.ts = entry.modTime
		return cand
	}
	rest := strings.TrimPrefix(entry.name, base+".broken-")
	if ts, rank, ok := parseRestoreTimestamp(rest); ok {
		cand.ts = ts
		cand.rank = rank
		return cand
	}
	logger.Warnf("db: %s has no restore timestamp; using modification time", entry.path)
	cand.ts = entry.modTime
	cand.rank = fallbackRestoreRank(rest)
	return cand
}

func newestBroken(entries []brokenEntry, base string) (brokenCandidate, bool) {
	var best brokenCandidate
	found := false
	for _, entry := range entries {
		cand := brokenEntryCandidate(entry, base)
		if !found || cand.ts.After(best.ts) {
			best = cand
			found = true
			continue
		}
		if cand.ts.Equal(best.ts) &&
			(cand.rank > best.rank || (cand.rank == best.rank && cand.name > best.name)) {
			best = cand
		}
	}
	return best, found
}

func newestValidStaging(staging []restoreStaging) (restoreStaging, bool) {
	var best restoreStaging
	found := false
	for _, st := range staging {
		if st.class != stagingValidMarker {
			continue
		}
		if !found || st.createdNs > best.createdNs ||
			(st.createdNs == best.createdNs && st.name > best.name) {
			best = st
			found = true
		}
	}
	return best, found
}

func pathTaken(path string) bool {
	_, err := os.Lstat(path)
	return err == nil || !os.IsNotExist(err)
}

// uniqueSiblingPath returns a non-existing path next to parent for a .broken
// or .orphan directory without relying on rename failing on an existing dir.
func uniqueSiblingPath(parent, base, kind string, timestamp time.Time) string {
	stamp := timestamp.Format(restoreNanoStampFormat)
	first := filepath.Join(parent, fmt.Sprintf("%s.%s-%s", base, kind, stamp))
	if !pathTaken(first) {
		return first
	}
	for n := 2; ; n++ {
		candidate := filepath.Join(parent, fmt.Sprintf("%s.%s-%s-%d", base, kind, stamp, n))
		if !pathTaken(candidate) {
			return candidate
		}
	}
}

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
	return db.reconcileRestoreStaging(false)
}

func (db *DB) reconcileRestoreStaging(strict bool) error {
	if err := db.reconcileRestoreStagingSteps(strict); err != nil {
		return err
	}
	if !strict {
		return nil
	}
	return db.verifyRestoreReconciled()
}

func (db *DB) verifyRestoreReconciled() error {
	parent := filepath.Dir(db.Path)
	base := filepath.Base(db.Path)
	entries, err := os.ReadDir(parent)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var leftover []string
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), base+".restore-") {
			leftover = append(leftover, filepath.Join(parent, entry.Name()))
		}
	}
	if len(leftover) > 0 {
		return fmt.Errorf("restore staging still present after reconciliation: %s", strings.Join(leftover, ", "))
	}
	exists, err := markerExists(db.Path)
	if err != nil {
		return err
	}
	if exists {
		return fmt.Errorf("restore marker still present in %s after reconciliation", db.Path)
	}
	return nil
}

// removeRestoreMarkerDurable removes .restore-ready and fsyncs its directory.
// In non-strict startup recovery a failure is a warning: the data is already
// installed or moved aside, and the next start retries the cleanup.
func removeRestoreMarkerDurable(dir string, strict bool) error {
	if err := removeRestoreMarker(dir); err != nil {
		if strict {
			return fmt.Errorf("cannot remove restore marker from %s: %w", dir, err)
		}
		logger.Warnf("db: cannot remove restore marker from %s: %v", dir, err)
		return nil
	}
	if err := fsyncDirFn(dir); err != nil {
		if strict {
			return fmt.Errorf("cannot sync %s after removing restore marker: %w", dir, err)
		}
		logger.Warnf("db: cannot sync %s after removing restore marker: %v", dir, err)
		return nil
	}
	return nil
}

func (db *DB) reconcileRestoreStagingSteps(strict bool) error {
	parent := filepath.Dir(db.Path)
	base := filepath.Base(db.Path)
	staging, broken, err := db.scanRestoreState(parent, base)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}

	liveExists := false
	if _, err := os.Lstat(db.Path); err == nil {
		liveExists = true
	} else if !os.IsNotExist(err) {
		return err
	}

	if liveExists {
		hasMarker, err := markerExists(db.Path)
		if err != nil {
			return err
		}
		if hasMarker {
			var moved []string
			for _, st := range staging {
				target := uniqueSiblingPath(parent, base, "broken", nowFn())
				if err := renameDirFn(st.path, target); err != nil {
					return fmt.Errorf("cannot move restore staging %s aside: %w", st.path, err)
				}
				moved = append(moved, target)
				logger.Warnf("db: moved stale restore staging %s to %s", st.path, target)
			}
			if len(moved) > 0 {
				if err := fsyncDirFn(parent); err != nil {
					return fmt.Errorf("cannot sync %s after moving restore staging to %s: %w", parent, strings.Join(moved, ", "), err)
				}
			}
			if err := removeRestoreMarkerDurable(db.Path, strict); err != nil {
				return err
			}
			return nil
		}

		var orphaned []string
		for _, st := range staging {
			target := uniqueSiblingPath(parent, base, "orphan", nowFn())
			if err := renameDirFn(st.path, target); err != nil {
				if strict {
					return fmt.Errorf("cannot quarantine restore staging %s: %w", st.path, err)
				}
				logger.Warnf("db: cannot quarantine restore staging %s: %v", st.path, err)
				continue
			}
			orphaned = append(orphaned, target)
			logger.Warnf("db: quarantined uninstalled restore staging %s as %s", st.path, target)
		}
		if len(orphaned) > 0 {
			if err := fsyncDirFn(parent); err != nil {
				if strict {
					return fmt.Errorf("cannot sync %s after quarantining restore staging to %s: %w", parent, strings.Join(orphaned, ", "), err)
				}
				logger.Warnf("db: cannot sync %s after quarantining restore staging: %v", parent, err)
			}
		}
		return nil
	}

	bestStaging, hasValidStaging := newestValidStaging(staging)
	if hasValidStaging {
		var orphaned []string
		for _, st := range staging {
			if st.path == bestStaging.path {
				continue
			}
			target := uniqueSiblingPath(parent, base, "orphan", nowFn())
			if err := renameDirFn(st.path, target); err != nil {
				return fmt.Errorf("cannot quarantine restore staging %s: %w", st.path, err)
			}
			orphaned = append(orphaned, target)
			logger.Warnf("db: quarantined restore staging %s as %s", st.path, target)
		}
		if len(orphaned) > 0 {
			if err := fsyncDirFn(parent); err != nil {
				return fmt.Errorf("cannot sync %s after quarantining restore staging to %s: %w", parent, strings.Join(orphaned, ", "), err)
			}
		}
		if err := renameDirFn(bestStaging.path, db.Path); err != nil {
			return fmt.Errorf("cannot install recovered restore staging %s: %w", bestStaging.path, err)
		}
		if err := fsyncDirFn(parent); err != nil {
			return fmt.Errorf("cannot sync %s after installing recovered database at %s: %w", parent, db.Path, err)
		}
		if err := removeRestoreMarkerDurable(db.Path, strict); err != nil {
			return err
		}
		logger.Warnf("db: recovered database at %s from interrupted restore", db.Path)
		return nil
	}

	if len(broken) > 0 {
		var orphaned []string
		for _, st := range staging {
			target := uniqueSiblingPath(parent, base, "orphan", nowFn())
			if err := renameDirFn(st.path, target); err != nil {
				return fmt.Errorf("cannot quarantine restore staging %s before restoring a broken database: %w", st.path, err)
			}
			orphaned = append(orphaned, target)
			logger.Warnf("db: quarantined restore staging %s as %s", st.path, target)
		}
		if len(orphaned) > 0 {
			if err := fsyncDirFn(parent); err != nil {
				return fmt.Errorf("cannot sync %s after quarantining restore staging to %s: %w", parent, strings.Join(orphaned, ", "), err)
			}
		}
		candidate, _ := newestBroken(broken, base)
		hasMarker, err := markerExists(candidate.path)
		if err != nil {
			return err
		}
		if hasMarker {
			if err := removeRestoreMarker(candidate.path); err != nil {
				return fmt.Errorf("cannot remove restore marker from broken database %s: %w", candidate.path, err)
			}
			if err := fsyncDirFn(candidate.path); err != nil {
				return fmt.Errorf("cannot sync broken database %s after removing restore marker: %w", candidate.path, err)
			}
		}
		if err := renameDirFn(candidate.path, db.Path); err != nil {
			return fmt.Errorf("cannot restore broken database %s: %w", candidate.path, err)
		}
		if err := fsyncDirFn(parent); err != nil {
			return fmt.Errorf("cannot sync %s after restoring database at %s: %w", parent, db.Path, err)
		}
		logger.Warnf("db: recovered database at %s from interrupted restore", db.Path)
		return nil
	}

	if len(staging) > 0 {
		paths := make([]string, len(staging))
		for i, st := range staging {
			paths[i] = st.path
		}
		return fmt.Errorf("cannot recover database: incomplete restore staging left at %s; inspect and remove it manually", strings.Join(paths, ", "))
	}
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
	// Invalidate up front: RestoreSnapshot can swap directories on failure
	// paths too, so any cached warp.json must be re-read afterwards.
	db.invalidateWarpCacheLocked()

	if err := db.reconcileRestoreStaging(true); err != nil {
		return "", fmt.Errorf("cannot prepare the database for restore: %w", err)
	}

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
	base := filepath.Base(db.Path)
	pid := os.Getpid()
	createdNs := nowFn().UnixNano()
	staging := fmt.Sprintf("%s.restore-%d-%d", db.Path, pid, createdNs)

	if err := copyTreeFn(src, staging); err != nil {
		_ = os.RemoveAll(staging)
		return "", fmt.Errorf("cannot restore the database backup: %w", err)
	}
	if err := syncfs(staging); err != nil {
		_ = os.RemoveAll(staging)
		return "", fmt.Errorf("cannot sync the restored database: %w", err)
	}
	markerID, err := newRestoreMarkerID(pid, createdNs)
	if err != nil {
		_ = os.RemoveAll(staging)
		return "", fmt.Errorf("cannot prepare the restore marker: %w", err)
	}
	if err := writeRestoreMarker(staging, restoreMarker{ID: markerID, CreatedNs: createdNs}); err != nil {
		_ = os.RemoveAll(staging)
		return "", fmt.Errorf("cannot write the restore marker: %w", err)
	}
	if err := fsyncDirFn(staging); err != nil {
		_ = os.RemoveAll(staging)
		return "", fmt.Errorf("cannot sync the restore marker: %w", err)
	}

	liveExists := true
	if _, err := os.Stat(db.Path); err != nil {
		if !os.IsNotExist(err) {
			_ = os.RemoveAll(staging)
			return "", fmt.Errorf("cannot inspect the current database: %w", err)
		}
		liveExists = false
	}

	if !liveExists {
		if err := renameDirFn(staging, db.Path); err != nil {
			return "", fmt.Errorf("cannot install the restored database: %w", err)
		}
		if err := fsyncDirFn(parent); err != nil {
			logger.Warnf("db: restored snapshot %s at %s but parent fsync failed: %v", day, db.Path, err)
			return db.restoreSuccess(day, "")
		}
		_ = removeRestoreMarkerDurable(db.Path, false)
		return db.restoreSuccess(day, "")
	}

	if err := renameExchangeFn(db.Path, staging); err == nil {
		// staging now holds the previous live database.
		if err := fsyncDirFn(parent); err != nil {
			logger.Warnf("db: restored snapshot %s at %s but parent fsync failed: %v", day, db.Path, err)
			return db.restoreSuccess(day, staging)
		}
		broken := uniqueSiblingPath(parent, base, "broken", nowFn())
		if err := renameDirFn(staging, broken); err != nil {
			logger.Warnf("db: restored snapshot %s; previous database left at %s: %v", day, staging, err)
			return db.restoreSuccess(day, staging)
		}
		if err := fsyncDirFn(parent); err != nil {
			logger.Warnf("db: restored snapshot %s; previous database kept at %s but parent fsync failed: %v", day, broken, err)
			return db.restoreSuccess(day, broken)
		}
		_ = removeRestoreMarkerDurable(db.Path, false)
		return db.restoreSuccess(day, broken)
	} else if exchangeUnsupported(err) {
		broken := uniqueSiblingPath(parent, base, "broken", nowFn())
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
		if err := fsyncDirFn(parent); err != nil {
			logger.Warnf("db: restored snapshot %s at %s but parent fsync failed: %v", day, db.Path, err)
			return db.restoreSuccess(day, broken)
		}
		_ = removeRestoreMarkerDurable(db.Path, false)
		return db.restoreSuccess(day, broken)
	} else {
		_ = os.RemoveAll(staging)
		return "", fmt.Errorf("cannot swap the database: %w", err)
	}
}

func (db *DB) restoreSuccess(day, previousPath string) (string, error) {
	db.invalidateWarpCacheLocked()
	db.degraded.Store(false)
	db.degradedErr.Store("")
	if previousPath == "" {
		logger.Warnf("db: restored snapshot %s", day)
	} else {
		logger.Warnf("db: restored snapshot %s (previous database kept at %s)", day, previousPath)
	}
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
		encrypted, err := fileIsEncryptedFn(path)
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
		if rel == restoreMarkerName {
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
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
		if rel == restoreMarkerName {
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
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
