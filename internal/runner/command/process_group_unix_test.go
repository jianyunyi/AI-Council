//go:build linux || darwin || freebsd || openbsd || netbsd || dragonfly || solaris

package command

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aicouncil/aicouncil/internal/runner/pathguard"
	"github.com/stretchr/testify/require"
)

func TestExecutorKillsOrphanedDescendantAfterCommandExit(t *testing.T) {
	root := t.TempDir()
	guard, err := pathguard.New(root, 1<<20)
	require.NoError(t, err)
	defer guard.Close()

	marker := filepath.Join(root, "late-write.txt")
	script := fmt.Sprintf("(sleep 1; printf late > '%s') >/dev/null 2>&1 & exit 7", marker)
	result, err := NewExecutor(guard).Run(context.Background(), Spec{
		Executable: "sh", Args: []string{"-c", script}, WorkDir: ".",
		Timeout: 5 * time.Second, OutputLimit: 1024,
	})
	require.NoError(t, err)
	require.Equal(t, 7, result.ExitCode)
	time.Sleep(1200 * time.Millisecond)
	_, err = os.Stat(marker)
	require.ErrorIs(t, err, os.ErrNotExist, "a background child must not write after its command has returned")
}

func TestExecutorTimeoutKillsEntireProcessGroup(t *testing.T) {
	root := t.TempDir()
	guard, err := pathguard.New(root, 1<<20)
	require.NoError(t, err)
	defer guard.Close()

	marker := filepath.Join(root, "late-timeout-write.txt")
	script := fmt.Sprintf("(sleep 1; printf late > '%s') >/dev/null 2>&1 & wait", marker)
	started := time.Now()
	result, err := NewExecutor(guard).Run(context.Background(), Spec{
		Executable: "sh", Args: []string{"-c", script}, WorkDir: ".",
		Timeout: 100 * time.Millisecond, OutputLimit: 1024,
	})
	require.NoError(t, err)
	require.True(t, result.TimedOut)
	require.Less(t, time.Since(started), 2*time.Second, "timeout must not wait for descendants")
	time.Sleep(1200 * time.Millisecond)
	_, err = os.Stat(marker)
	require.ErrorIs(t, err, os.ErrNotExist, "a timed-out descendant must not write after the command returns")
}
