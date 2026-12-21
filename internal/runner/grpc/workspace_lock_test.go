//go:build linux || darwin || freebsd

package grpc

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/aicouncil/aicouncil/internal/runner/pathguard"
	"github.com/stretchr/testify/require"
)

const childRootEnv = "AICOUNCIL_WORKSPACE_LOCK_CHILD_ROOT"

func TestWorkspaceExecutionLockChild(t *testing.T) {
	root := os.Getenv(childRootEnv)
	if root == "" {
		return
	}
	guard, err := pathguard.New(root, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Close()
	lock, err := acquireWorkspaceExecutionLock(context.Background(), guard)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := os.WriteFile(filepath.Join(root, "lock-ready"), []byte("ready"), 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(root, "lock-release")); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for parent to release child")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestWorkspaceExecutionLockAcrossProcesses(t *testing.T) {
	root := t.TempDir()
	assertProcessLockConflict(t, root, root)
}

func TestWorkspaceExecutionLockConflictsWithNestedWorkspaceAcrossProcesses(t *testing.T) {
	parentRoot := t.TempDir()
	nestedRoot := filepath.Join(parentRoot, "nested")
	require.NoError(t, os.Mkdir(nestedRoot, 0o700))
	assertProcessLockConflict(t, nestedRoot, parentRoot)
}

func TestWorkspaceExecutionLockAllowsSiblingWorkspacesAcrossProcesses(t *testing.T) {
	base := t.TempDir()
	childRoot := filepath.Join(base, "child")
	siblingRoot := filepath.Join(base, "sibling")
	require.NoError(t, os.Mkdir(childRoot, 0o700))
	require.NoError(t, os.Mkdir(siblingRoot, 0o700))

	cmd := exec.Command(os.Args[0], "-test.run=^TestWorkspaceExecutionLockChild$")
	cmd.Env = append(os.Environ(), childRootEnv+"="+childRoot)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	require.NoError(t, cmd.Start())
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()

	readyDeadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(childRoot, "lock-ready")); err == nil {
			break
		}
		require.Less(t, time.Now(), readyDeadline, "child did not acquire workspace lock")
		time.Sleep(10 * time.Millisecond)
	}

	guard, err := pathguard.New(siblingRoot, 1<<20)
	require.NoError(t, err)
	defer guard.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	lock, err := acquireWorkspaceExecutionLock(ctx, guard)
	require.NoError(t, err, "sibling workspace should not be serialized behind the child lock")
	require.NoError(t, lock.Close())
	require.Nil(t, cmd.ProcessState, "child should still hold its lock until signaled")

	require.NoError(t, os.WriteFile(filepath.Join(childRoot, "lock-release"), []byte("release"), 0o600))
	require.NoError(t, cmd.Wait())
}

func assertProcessLockConflict(t *testing.T, childRoot, parentRoot string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestWorkspaceExecutionLockChild$")
	cmd.Env = append(os.Environ(), childRootEnv+"="+childRoot)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	require.NoError(t, cmd.Start())
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	readyDeadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(childRoot, "lock-ready")); err == nil {
			break
		}
		require.Less(t, time.Now(), readyDeadline, "child did not acquire workspace lock")
		time.Sleep(10 * time.Millisecond)
	}

	guard, err := pathguard.New(parentRoot, 1<<20)
	require.NoError(t, err)
	defer guard.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()
	_, err = acquireWorkspaceExecutionLock(ctx, guard)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.NoError(t, os.WriteFile(filepath.Join(childRoot, "lock-release"), []byte("release"), 0o600))
	require.NoError(t, cmd.Wait())

	ctx, cancel = context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	lock, err := acquireWorkspaceExecutionLock(ctx, guard)
	require.NoError(t, err)
	require.NoError(t, lock.Close())
}
