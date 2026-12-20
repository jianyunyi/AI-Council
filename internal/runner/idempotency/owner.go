package idempotency

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Owner holds exclusive process ownership of a local Runner database. The
// fixed lock file stays in place: removing it would allow separate lock inodes.
type Owner struct {
	file *os.File
	once sync.Once
	err  error
}

func AcquireOwner(databasePath string) (*Owner, error) {
	if strings.TrimSpace(databasePath) == "" || strings.HasPrefix(strings.ToLower(databasePath), "file:") || strings.Contains(databasePath, "?") || databasePath == ":memory:" {
		return nil, fmt.Errorf("Runner database must be a plain local file path")
	}
	path, err := filepath.Abs(databasePath)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if _, err := os.Lstat(path); err == nil {
		realPath, err := filepath.EvalSymlinks(path)
		if err != nil {
			return nil, fmt.Errorf("resolve Runner database path: %w", err)
		}
		path = realPath
		info, err := os.Stat(path)
		if err != nil {
			return nil, fmt.Errorf("inspect Runner database: %w", err)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("Runner database must be a regular file")
		}
		links, err := databaseLinkCount(path)
		if err != nil {
			return nil, fmt.Errorf("inspect Runner database links: %w", err)
		}
		if links > 1 {
			return nil, fmt.Errorf("Runner database has multiple hard links")
		}
	} else if errors.Is(err, os.ErrNotExist) {
		parent, resolveErr := filepath.EvalSymlinks(filepath.Dir(path))
		if resolveErr != nil {
			return nil, resolveErr
		}
		path = filepath.Join(parent, filepath.Base(path))
	} else {
		return nil, fmt.Errorf("inspect Runner database path: %w", err)
	}
	file, err := os.OpenFile(path+".owner.lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := lockOwner(file); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("Runner database is already owned or cannot be locked: %w", err)
	}
	return &Owner{file: file}, nil
}

func (o *Owner) Close() error {
	o.once.Do(func() { o.err = o.file.Close() })
	return o.err
}
