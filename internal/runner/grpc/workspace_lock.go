package grpc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aicouncil/aicouncil/internal/runner/pathguard"
)

var errWorkspaceLockPathChanged = errors.New("workspace path no longer names its pinned directory")

type workspaceLockTarget struct {
	file   *os.File
	shared bool
}

// workspaceExecutionLock fences Runner reads, patches, commands, and rollback
// across processes. It takes shared locks on every ancestor and an exclusive
// lock on the workspace root, so nested workspace roots also conflict without
// serializing sibling workspaces. Locks are advisory and local-filesystem scoped;
// they are not a sandbox or distributed lock.
type workspaceExecutionLock struct {
	files   []*os.File
	unlocks []func() error
}

func acquireWorkspaceExecutionLock(ctx context.Context, guard *pathguard.Guard) (*workspaceExecutionLock, error) {
	targets, err := workspaceLockTargets(guard)
	if err != nil {
		return nil, err
	}
	files := make([]*os.File, 0, len(targets))
	for _, target := range targets {
		files = append(files, target.file)
	}
	closeFiles := func() {
		for i := len(files) - 1; i >= 0; i-- {
			_ = files[i].Close()
		}
	}
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			closeFiles()
			return nil, err
		}
		unlocks := make([]func() error, 0, len(targets))
		locked := false
		for _, target := range targets {
			unlock, lockErr := lockRunnerFileMode(target.file, target.shared)
			if lockErr != nil {
				for i := len(unlocks) - 1; i >= 0; i-- {
					_ = unlocks[i]()
				}
				if errors.Is(lockErr, errRunnerFileLocked) {
					locked = true
					break
				}
				closeFiles()
				return nil, lockErr
			}
			unlocks = append(unlocks, unlock)
		}
		if !locked {
			return &workspaceExecutionLock{files: files, unlocks: unlocks}, nil
		}
		select {
		case <-ctx.Done():
			closeFiles()
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}

// workspaceLockTargets opens every directory from the filesystem root to the
// pinned workspace. Ancestors use shared locks; the workspace itself is
// exclusive. Opening from the volume root and checking the final inode prevents
// a changed display pathname from silently selecting a different lock domain.
func workspaceLockTargets(guard *pathguard.Guard) ([]workspaceLockTarget, error) {
	if guard == nil || guard.Handle() == nil {
		return nil, errors.New("workspace guard is unavailable")
	}
	if err := pathguard.Supported(); err != nil {
		return nil, err
	}
	workspacePath, err := filepath.Abs(guard.Root())
	if err != nil {
		return nil, err
	}
	volumeRoot := filepath.VolumeName(workspacePath) + string(filepath.Separator)
	if filepath.VolumeName(workspacePath) == "" {
		volumeRoot = string(filepath.Separator)
	}
	relative, err := filepath.Rel(volumeRoot, filepath.Clean(workspacePath))
	if err != nil {
		return nil, err
	}
	anchor, err := os.OpenRoot(volumeRoot)
	if err != nil {
		return nil, err
	}
	defer anchor.Close()
	if relative == "." {
		file, err := anchor.Open(".")
		if err != nil {
			return nil, err
		}
		same, statErr := sameRoot(anchor, guard.Handle())
		if statErr != nil {
			_ = file.Close()
			return nil, statErr
		}
		if !same {
			_ = file.Close()
			return nil, errWorkspaceLockPathChanged
		}
		return []workspaceLockTarget{{file: file}}, nil
	}

	parts := strings.Split(filepath.ToSlash(relative), "/")
	current := anchor
	currentOwned := false
	targets := make([]workspaceLockTarget, 0, len(parts))
	closeOpened := func() {
		if currentOwned {
			_ = current.Close()
			currentOwned = false
		}
		for i := len(targets) - 1; i >= 0; i-- {
			_ = targets[i].file.Close()
		}
	}
	for i, component := range parts {
		if component == "" || component == "." || component == ".." {
			closeOpened()
			return nil, pathguard.ErrOutsideWorkspace
		}
		child, err := pathguard.OpenDirectory(current, component)
		if err != nil {
			closeOpened()
			return nil, err
		}
		file, err := child.Open(".")
		if err != nil {
			_ = child.Close()
			closeOpened()
			return nil, err
		}
		targets = append(targets, workspaceLockTarget{file: file, shared: i < len(parts)-1})
		if currentOwned {
			_ = current.Close()
		}
		current, currentOwned = child, true
	}
	same, statErr := sameRoot(current, guard.Handle())
	if statErr != nil {
		closeOpened()
		return nil, statErr
	}
	if !same {
		closeOpened()
		return nil, errWorkspaceLockPathChanged
	}
	_ = current.Close()
	currentOwned = false
	return targets, nil
}

func (l *workspaceExecutionLock) Close() error {
	if l == nil {
		return nil
	}
	var result error
	for i := len(l.unlocks) - 1; i >= 0; i-- {
		result = errors.Join(result, l.unlocks[i]())
	}
	for i := len(l.files) - 1; i >= 0; i-- {
		result = errors.Join(result, l.files[i].Close())
	}
	l.files, l.unlocks = nil, nil
	return result
}
