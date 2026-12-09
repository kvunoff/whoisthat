package utils

import (
	"os"
	"path/filepath"

	"whoisthat-core/lib/logger"
)

// EnsurePerms tightens permissions and reports a failure. A filesystem that
// cannot store modes must not crash the daemon, but the gap must be visible.
func EnsurePerms(path string, mode os.FileMode) {
	if err := os.Chmod(path, mode); err != nil && !os.IsNotExist(err) {
		logger.Warnf("cannot set %04o on %s: %v", mode, path, err)
	}
}

// WriteFileNoSync writes data to a fresh file without fsync. It is used for
// group staging, where one syncfs at commit replaces per-file durability.
// O_EXCL keeps a reused staging path from appending to an old file.
func WriteFileNoSync(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}

	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	if err := f.Chmod(perm); err != nil {
		f.Close()
		os.Remove(path)
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(path)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(path)
		return err
	}
	return nil
}

// AtomicWriteFile writes data to path atomically: it creates a temporary file
// in the same directory, fsyncs it, renames it over the destination and then
// fsyncs the containing directory. A crash or power loss can therefore leave
// either the old or the new file, never a partially written one.
//
// The temporary file is created with the requested permission from the start,
// so secrets are never briefly world-readable.
func AtomicWriteFile(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}

	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()

	cleanup := func() {
		tmp.Close()
		os.Remove(tmpPath)
	}

	if err := tmp.Chmod(perm); err != nil {
		cleanup()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		os.Remove(tmpPath)
		return err
	}

	// Best-effort directory fsync so the rename itself is durable.
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
