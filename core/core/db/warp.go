package db

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"whoisthat-core/lib/crypto"
	"whoisthat-core/lib/warp"
	"whoisthat-core/structs"
)

type warpCacheState struct {
	loaded bool
	record structs.WarpRecord
	found  bool
	err    error
}

func cloneWarpRecord(record structs.WarpRecord) structs.WarpRecord {
	record.Profile.Addresses = append([]string(nil), record.Profile.Addresses...)
	record.Profile.Reserved = append([]byte(nil), record.Profile.Reserved...)
	record.Profile.AllowedIPs = append([]string(nil), record.Profile.AllowedIPs...)
	return record
}

func (db *DB) invalidateWarpCacheLocked() {
	db.warpCache = warpCacheState{}
}

func (db *DB) invalidateWarpCache() {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.invalidateWarpCacheLocked()
}

func (db *DB) warpFilePath() string {
	return filepath.Join(db.Path, "warp.json")
}

// LoadWarp loads the encrypted WARP record. found=false, err=nil means no file.
func (db *DB) LoadWarp() (record structs.WarpRecord, found bool, err error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.loadWarpLocked()
}

func (db *DB) loadWarpLocked() (structs.WarpRecord, bool, error) {
	if !db.warpCache.loaded {
		rec, found, err := db.readWarpLocked()
		db.warpCache = warpCacheState{loaded: true, err: err}
		if err == nil {
			db.warpCache.record = cloneWarpRecord(rec)
			db.warpCache.found = found
		}
	}
	if db.warpCache.err != nil {
		return structs.WarpRecord{}, false, db.warpCache.err
	}
	return cloneWarpRecord(db.warpCache.record), db.warpCache.found, nil
}

func (db *DB) readWarpLocked() (structs.WarpRecord, bool, error) {
	data, err := os.ReadFile(db.warpFilePath())
	if os.IsNotExist(err) {
		return structs.WarpRecord{}, false, nil
	}
	if err != nil {
		return structs.WarpRecord{}, false, fmt.Errorf("read warp.json: %w", err)
	}

	// Strict wrapper only: never fall back to plaintext like readEncryptedJSON.
	var wrapper map[string]json.RawMessage
	if err := json.Unmarshal(data, &wrapper); err != nil || wrapper == nil {
		return structs.WarpRecord{}, false, errors.New("warp.json is not a valid encrypted wrapper")
	}
	rawCt, ok := wrapper["ciphertext"]
	if !ok {
		return structs.WarpRecord{}, false, errors.New("warp.json wrapper is missing ciphertext")
	}
	var ct string
	if err := json.Unmarshal(rawCt, &ct); err != nil || ct == "" {
		return structs.WarpRecord{}, false, errors.New("warp.json ciphertext must be a non-empty string")
	}

	plain, err := crypto.DecryptBase64(ct, db.key)
	if err != nil {
		db.markDegraded(err)
		return structs.WarpRecord{}, false, fmt.Errorf("decrypt warp.json: %w", err)
	}

	trimmed := bytes.TrimSpace(plain)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return structs.WarpRecord{}, false, errors.New("decrypted warp.json is not a JSON object")
	}
	var rec structs.WarpRecord
	if err := json.Unmarshal(trimmed, &rec); err != nil {
		return structs.WarpRecord{}, false, fmt.Errorf("unmarshal warp record: %w", err)
	}
	if err := warp.ValidateWarpProfile(&rec.Profile); err != nil {
		return structs.WarpRecord{}, false, fmt.Errorf("invalid warp profile in warp.json: %w", err)
	}
	return rec, true, nil
}

// SaveWarp validates and atomically persists a WARP record.
func (db *DB) SaveWarp(record structs.WarpRecord) error {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.saveWarpLocked(record)
}

func (db *DB) saveWarpLocked(record structs.WarpRecord) error {
	// Invalidate on every write attempt so a failed/partial write cannot leave
	// a stale cached record behind.
	db.invalidateWarpCacheLocked()
	if err := warp.ValidateWarpProfile(&record.Profile); err != nil {
		return fmt.Errorf("invalid warp profile: %w", err)
	}
	return db.writeEncryptedJSON(db.warpFilePath(), record)
}

// UpdateWarp atomically mutates the WARP record under db.mu.
func (db *DB) UpdateWarp(fn func(*structs.WarpRecord) (write bool, err error)) error {
	db.mu.Lock()
	defer db.mu.Unlock()

	rec, _, err := db.loadWarpLocked()
	if err != nil {
		return err
	}
	write, err := fn(&rec)
	if err != nil || !write {
		return err
	}
	return db.saveWarpLocked(rec)
}

// DeleteWarp removes warp.json (only that file), even in a degraded DB.
func (db *DB) DeleteWarp() error {
	db.mu.Lock()
	defer db.mu.Unlock()

	// Invalidate before removing/fsyncing so even a failed fsync cannot leave a
	// stale cached record; the next Load re-reads the on-disk state.
	db.invalidateWarpCacheLocked()
	err := os.Remove(db.warpFilePath())
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return fsyncDirFn(db.Path)
}
