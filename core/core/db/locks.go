package db

import (
	"sync"
)

// groupLocks serialise mutations of one group without holding db.mu for the
// whole import. Entries are never removed: a holder may still reference the
// mutex after DeleteGroup.
var groupLocks = struct {
	sync.Mutex
	m map[int]*sync.Mutex
}{m: make(map[int]*sync.Mutex)}

// maintenanceLock blocks a streaming import while the whole database is being
// replaced by RestoreSnapshot.
var maintenanceLock sync.Mutex

func groupLock(groupID int) *sync.Mutex {
	groupLocks.Lock()
	defer groupLocks.Unlock()
	l, ok := groupLocks.m[groupID]
	if !ok {
		l = &sync.Mutex{}
		groupLocks.m[groupID] = l
	}
	return l
}

func (db *DB) lockGroup(groupID int) func() {
	l := groupLock(groupID)
	l.Lock()
	return l.Unlock
}

func (db *DB) tryLockGroup(groupID int) (func(), bool) {
	l := groupLock(groupID)
	if !l.TryLock() {
		return nil, false
	}
	return l.Unlock, true
}

// lockGroups takes two group locks in id order so MoveProfile cannot deadlock
// with another move in the opposite direction.
func (db *DB) lockGroups(a, b int) func() {
	if a == b {
		return db.lockGroup(a)
	}
	if a > b {
		a, b = b, a
	}
	first := db.lockGroup(a)
	second := db.lockGroup(b)
	return func() {
		second()
		first()
	}
}

func (db *DB) lockMaintenance() func() {
	maintenanceLock.Lock()
	return maintenanceLock.Unlock
}
