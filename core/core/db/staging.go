package db

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"whoisthat-core/lib/logger"
)

const (
	groupStagingPrefix = ".new-"
	groupOldPrefix     = ".old-"
	groupDeletePrefix  = ".del-"
	geoStagingPrefix   = ".geo-staging-"
)

var errRecoveryRequired = errors.New("startup recovery required")

func newGroupStagingDir(groupsDir string, groupID int) (string, error) {
	dir := filepath.Join(groupsDir, fmt.Sprintf("%s%d-%d-%d",
		groupStagingPrefix, groupID, os.Getpid(), time.Now().UnixNano()))
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	return dir, nil
}

func groupOldDir(groupsDir string, groupID int) string {
	return filepath.Join(groupsDir, fmt.Sprintf("%s%d-%d-%d",
		groupOldPrefix, groupID, os.Getpid(), time.Now().UnixNano()))
}

func isStagingName(name string) bool {
	return strings.HasPrefix(name, groupStagingPrefix) ||
		strings.HasPrefix(name, groupOldPrefix) ||
		strings.HasPrefix(name, groupDeletePrefix) ||
		strings.HasPrefix(name, geoStagingPrefix)
}

func parseStagingGroupID(name, prefix string) (int, bool) {
	rest, ok := strings.CutPrefix(name, prefix)
	if !ok {
		return 0, false
	}
	idPart, _, _ := strings.Cut(rest, "-")
	id, err := strconv.Atoi(idPart)
	if err != nil {
		return 0, false
	}
	return id, true
}

// syncfs flushes every dirty page on the filesystem that contains path. One
// call replaces one fsync per staged file at commit.
func syncfs(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return unix.Syncfs(int(f.Fd()))
}

func fsyncDir(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func renameExchange(a, b string) error {
	return unix.Renameat2(unix.AT_FDCWD, a, unix.AT_FDCWD, b, unix.RENAME_EXCHANGE)
}

// Seams for tests that inject a filesystem without RENAME_EXCHANGE or a
// post-commit fsync failure.
var (
	renameExchangeFn = renameExchange
	fsyncGroupParent = fsyncDir
)

func exchangeUnsupported(err error) bool {
	return errors.Is(err, unix.ENOSYS) ||
		errors.Is(err, unix.EINVAL) ||
		errors.Is(err, unix.EOPNOTSUPP) ||
		errors.Is(err, unix.EXDEV)
}

// commitGroupStaging swaps staging into place and returns the path cleanup
// should remove after the caller releases db.mu.
//
// The exchange (or the second fallback rename) is the commit point: after it
// the new group is live, so a later fsync error is a warning, not a rollback.
func commitGroupStaging(groupsDir, groupDir, staging string) (cleanup string, err error) {
	if err := syncfs(staging); err != nil {
		return "", fmt.Errorf("sync staging: %w", err)
	}

	if err := renameExchangeFn(groupDir, staging); err == nil {
		if err := fsyncGroupParent(groupsDir); err != nil {
			logger.Warnf("db: group %s committed but parent fsync failed: %v", groupDir, err)
		}
		return staging, nil
	} else if !exchangeUnsupported(err) {
		return "", fmt.Errorf("exchange group dir: %w", err)
	}

	old := groupOldDir(groupsDir, mustGroupID(groupDir))
	if err := os.Rename(groupDir, old); err != nil {
		return "", fmt.Errorf("fallback: move group aside: %w", err)
	}
	if err := os.Rename(staging, groupDir); err != nil {
		if rollbackErr := os.Rename(old, groupDir); rollbackErr != nil {
			return "", fmt.Errorf("fallback: commit failed: %v; rollback also failed: %v: %w", err, rollbackErr, errRecoveryRequired)
		}
		return "", fmt.Errorf("fallback: commit group: %w", err)
	}
	if err := fsyncGroupParent(groupsDir); err != nil {
		logger.Warnf("db: group %s committed but parent fsync failed: %v", groupDir, err)
	}
	return old, nil
}

func mustGroupID(groupDir string) int {
	id, err := strconv.Atoi(filepath.Base(groupDir))
	if err != nil {
		return 0
	}
	return id
}

// linkOrCopyTree mirrors src into dst using hardlinks where possible. It is
// used for routing/, whose files are replaced, never modified in place.
func linkOrCopyTree(src, dst string) error {
	if _, err := os.Lstat(src); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}

	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return os.MkdirAll(dst, 0700)
		}
		target := filepath.Join(dst, rel)

		if d.IsDir() {
			if strings.HasSuffix(d.Name(), ".tmp") {
				return filepath.SkipDir
			}
			return os.MkdirAll(target, 0700)
		}

		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			if err := os.Symlink(link, target); err == nil {
				return nil
			}
			// Some filesystems refuse symlinks; copy the target instead.
			resolved, err := filepath.EvalSymlinks(path)
			if err != nil {
				return err
			}
			return copyFile(resolved, target)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		return linkOrCopyFile(path, target)
	})
}

func linkOrCopyFile(src, dst string) error {
	if err := os.Link(src, dst); err == nil {
		return nil
	}
	return copyFile(src, dst)
}

// recoverGroupStaging runs before the daily snapshot. It restores a group left
// in .old by the fallback path and removes every other staging artifact.
func (db *DB) recoverGroupStaging() error {
	groupsDir := db.GetGroupsDirPath()
	entries, err := os.ReadDir(groupsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}

	var oldDirs []os.DirEntry
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if strings.HasPrefix(entry.Name(), groupOldPrefix) {
			oldDirs = append(oldDirs, entry)
			continue
		}
		if strings.HasPrefix(entry.Name(), groupStagingPrefix) ||
			strings.HasPrefix(entry.Name(), groupDeletePrefix) ||
			strings.HasPrefix(entry.Name(), geoStagingPrefix) {
			db.removeStagingPath(filepath.Join(groupsDir, entry.Name()))
		}
	}

	for _, entry := range oldDirs {
		gid, ok := parseStagingGroupID(entry.Name(), groupOldPrefix)
		if !ok {
			db.removeStagingPath(filepath.Join(groupsDir, entry.Name()))
			continue
		}
		groupDir := db.GetGroupDirPath(gid)
		if _, err := os.Stat(groupDir); err == nil {
			db.removeStagingPath(filepath.Join(groupsDir, entry.Name()))
			continue
		}
		if err := os.Rename(filepath.Join(groupsDir, entry.Name()), groupDir); err != nil {
			logger.Errorf("db: cannot restore group %d from %s: %v", gid, entry.Name(), err)
			return err
		}
		logger.Warnf("db: restored group %d from fallback staging %s", gid, entry.Name())
	}

	db.removeStaleGeoTmpDirs()
	return nil
}

func (db *DB) removeStagingPath(path string) {
	if err := os.RemoveAll(path); err != nil {
		logger.Warnf("db: cannot remove staging %s: %v", path, err)
	}
}

func (db *DB) removeStaleGeoTmpDirs() {
	groups, err := os.ReadDir(db.GetGroupsDirPath())
	if err != nil {
		return
	}
	for _, group := range groups {
		if !group.IsDir() || isStagingName(group.Name()) {
			continue
		}
		geoRoot := filepath.Join(db.GetGroupDirPath(mustAtoi(group.Name())), "routing", "geo")
		profiles, err := os.ReadDir(geoRoot)
		if err != nil {
			continue
		}
		for _, profile := range profiles {
			if !profile.IsDir() {
				continue
			}
			versions, err := os.ReadDir(filepath.Join(geoRoot, profile.Name()))
			if err != nil {
				continue
			}
			for _, version := range versions {
				if version.IsDir() && strings.HasSuffix(version.Name(), ".tmp") {
					db.removeStagingPath(filepath.Join(geoRoot, profile.Name(), version.Name()))
				}
			}
		}
	}
}

func mustAtoi(s string) int {
	v, _ := strconv.Atoi(s)
	return v
}
