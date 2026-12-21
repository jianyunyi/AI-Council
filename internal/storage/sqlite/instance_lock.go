package sqlite

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

var (
	ErrInstanceActive = errors.New("another Council instance already owns this database")
	errFileLocked     = errors.New("Council instance lock is held")
)

// InstanceLock holds exclusive process ownership of a Council database file.
type InstanceLock struct {
	file   *os.File
	unlock func() error
	once   sync.Once
	err    error
}

// AcquireInstanceLock must precede Open and remain held until the server stops.
// Only plain database paths and the exact :memory: name are accepted: a SQLite
// URI or query could otherwise make SQLite open a different file than we lock.
func AcquireInstanceLock(path string) (*InstanceLock, error) {
	if path == ":memory:" {
		return &InstanceLock{}, nil
	}
	if strings.TrimSpace(path) == "" || strings.HasPrefix(strings.ToLower(path), "file:") || strings.Contains(path, "?") || strings.HasPrefix(path, ":") || strings.ContainsRune(path, '\x00') {
		return nil, errors.New("Council instance lock requires a plain database path or exact :memory:")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create Council database directory: %w", err)
	}
	// Lock the database inode itself so symlinks and hard links cannot bypass
	// ownership. Opening it here also protects a new DB before any migrations.
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open Council instance lock: %w", err)
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("inspect Council database file: %w", err)
	}
	if !info.Mode().IsRegular() {
		_ = file.Close()
		return nil, errors.New("Council instance lock requires a regular database file")
	}
	unlock, err := lockInstanceFile(file)
	if err != nil {
		_ = file.Close()
		if errors.Is(err, errFileLocked) {
			return nil, ErrInstanceActive
		}
		return nil, fmt.Errorf("lock Council database instance: %w", err)
	}
	return &InstanceLock{file: file, unlock: unlock}, nil
}

// Close releases ownership. It is safe to call more than once or on nil.
func (l *InstanceLock) Close() error {
	if l == nil {
		return nil
	}
	l.once.Do(func() {
		var unlockErr, closeErr error
		if l.unlock != nil {
			unlockErr = l.unlock()
		}
		if l.file != nil {
			closeErr = l.file.Close()
		}
		l.err = errors.Join(unlockErr, closeErr)
	})
	return l.err
}
