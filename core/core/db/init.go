package db

import (
	"os"
	"path/filepath"
	"whoisthat-core/lib/logger"
	"whoisthat-core/structs"
	"whoisthat-core/utils"
)

func (db *DB) Initialize() {
	db.invalidateWarpCache()
	if db.Path == "" {
		db.Path = filepath.Join(utils.DataDir(), "db")
		// Keep the production key outside the database directory so a
		// backup/copy of the data directory does not also contain the key
		// that decrypts it. Tests and tools that pass an explicit Path keep
		// the legacy per-directory key unless they set KeyPath themselves.
		if db.KeyPath == "" {
			db.KeyPath = filepath.Join(utils.ConfigDir(), "db.key")
		}
	}
	liveExisted := false
	if _, err := os.Stat(db.Path); err == nil {
		liveExisted = true
	} else if !os.IsNotExist(err) {
		logger.Fatal("cannot inspect database directory " + db.Path + ": " + err.Error())
	}
	// Finish or roll back an interrupted restore before MkdirAll can create an
	// empty database that would later be snapshotted as the newest backup.
	if err := db.recoverRestoreStaging(); err != nil {
		logger.Fatal("cannot recover an interrupted database restore: " + err.Error())
	}
	if err := os.MkdirAll(db.Path, 0700); err != nil {
		logger.Fatal("failed to create database directory " + db.Path + ": " + err.Error())
	}
	// Tighten directories created by older releases with a wider mode.
	utils.EnsurePerms(db.Path, 0700)
	if err := os.MkdirAll(db.GetGroupsDirPath(), 0700); err != nil {
		logger.Warnf("failed to initialize groups directory: %v", err)
	}
	db.loadOrCreateKey()
	db.ensureDBConfigExistance()
	// Restore a group left in fallback staging and remove every other staging
	// artifact before a snapshot can copy it.
	recovered := db.recoverGroupStaging() == nil
	db.cleanupStaleSnapshotTemps()
	migErr := db.MigrateToEncrypted()
	db.snapshotAfterStartup(recovered, liveExisted, migErr)
}

func (db *DB) ensureDBConfigExistance() {
	db_config_path := db.GetDBConfigFile()

	if _, err := os.Stat(db_config_path); err == nil {
		logger.Debug("using existing DB config")
	} else if !os.IsNotExist(err) {
		logger.Fatal("error checking for database config " + db_config_path + ": " + err.Error())
	} else {
		db_config := structs.DBConfig{}
		if err := db.writeEncryptedJSON(db_config_path, db_config); err != nil {
			logger.Fatal("failed to write db config " + db_config_path + ": " + err.Error())
		}
	}
}
