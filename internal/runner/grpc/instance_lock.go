package grpc

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"gorm.io/gorm"
)

var (
	ErrRunnerInstanceActive = errors.New("another Runner instance already owns this database")
	errRunnerFileLocked     = errors.New("Runner instance lock is held")
)

type runnerInstanceLock struct {
	file   *os.File
	unlock func() error
}

var memoryRunnerInstances sync.Map

type databaseListEntry struct {
	Seq  int
	Name string
	File string
}

func acquireRunnerInstanceLock(db *gorm.DB) (*runnerInstanceLock, error) {
	if db == nil {
		return nil, nil
	}
	var databases []databaseListEntry
	if err := db.Raw("PRAGMA database_list").Scan(&databases).Error; err != nil {
		return nil, fmt.Errorf("identify Runner database for instance lock: %w", err)
	}
	var databasePath string
	foundMain := false
	for _, entry := range databases {
		if entry.Name == "main" {
			databasePath = entry.File
			foundMain = true
			break
		}
	}
	if !foundMain {
		return nil, errors.New("Runner main database could not be identified")
	}
	if databasePath == "" {
		pool, err := db.DB()
		if err != nil {
			return nil, err
		}
		if _, loaded := memoryRunnerInstances.LoadOrStore(pool, struct{}{}); loaded {
			return nil, ErrRunnerInstanceActive
		}
		return &runnerInstanceLock{unlock: func() error { memoryRunnerInstances.Delete(pool); return nil }}, nil
	}
	path, err := filepath.Abs(databasePath)
	if err != nil {
		return nil, err
	}
	if resolved, resolveErr := filepath.EvalSymlinks(path); resolveErr == nil {
		path = resolved
	}
	// Lock the DB inode itself so a second pathname or hard link cannot bypass
	// ownership. This lock does not use SQLite's own reserved locking region.
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("open Runner instance lock: %w", err)
	}
	unlock, err := lockRunnerFile(file)
	if err != nil {
		_ = file.Close()
		if errors.Is(err, errRunnerFileLocked) {
			return nil, ErrRunnerInstanceActive
		}
		return nil, fmt.Errorf("lock Runner database instance: %w", err)
	}
	return &runnerInstanceLock{file: file, unlock: unlock}, nil
}

func (l *runnerInstanceLock) Close() error {
	if l == nil {
		return nil
	}
	var unlockErr error
	if l.unlock != nil {
		unlockErr = l.unlock()
	}
	var closeErr error
	if l.file != nil {
		closeErr = l.file.Close()
	}
	l.file, l.unlock = nil, nil
	return errors.Join(unlockErr, closeErr)
}
