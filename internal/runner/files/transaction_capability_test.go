package files

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/aicouncil/aicouncil/internal/council/schema"
	"github.com/aicouncil/aicouncil/internal/runner/pathguard"
	"github.com/stretchr/testify/require"
)

func TestTransactionReadsAndWritesPinnedWorkspaceAfterRootReplacement(t *testing.T) {
	base := t.TempDir()
	workspace := filepath.Join(base, "workspace")
	require.NoError(t, os.Mkdir(workspace, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "value.txt"), []byte("old\n"), 0o600))
	guard, err := pathguard.New(workspace, 100)
	require.NoError(t, err)
	defer guard.Close()
	moved := filepath.Join(base, "moved")
	if err := os.Rename(workspace, moved); err != nil {
		t.Skipf("platform does not permit renaming open directories: %v", err)
	}
	require.NoError(t, os.Mkdir(workspace, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "value.txt"), []byte("replacement\n"), 0o600))
	tx := NewTransaction(guard)
	defer tx.Close()
	_, err = tx.Apply(context.Background(), []schema.Patch{{Path: "value.txt", UnifiedDiff: "@@ -1 +1 @@\n-old\n+new\n"}})
	require.NoError(t, err)
	data, err := os.ReadFile(filepath.Join(moved, "value.txt"))
	require.NoError(t, err)
	require.Equal(t, "new\n", string(data))
	data, err = os.ReadFile(filepath.Join(workspace, "value.txt"))
	require.NoError(t, err)
	require.Equal(t, "replacement\n", string(data))
	require.NoError(t, tx.Restore())
	data, err = os.ReadFile(filepath.Join(moved, "value.txt"))
	require.NoError(t, err)
	require.Equal(t, "old\n", string(data))
}

func TestRollbackKeepsPinnedParentForRestoreRemoveAndTemporaryFiles(t *testing.T) {
	workspace := t.TempDir()
	parent := filepath.Join(workspace, "parent")
	require.NoError(t, os.Mkdir(parent, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(parent, "value.txt"), []byte("old\n"), 0o600))
	guard, err := pathguard.New(workspace, 100)
	require.NoError(t, err)
	defer guard.Close()
	tx := NewTransaction(guard)
	defer tx.Close()
	_, err = tx.Apply(context.Background(), []schema.Patch{
		{Path: "parent/value.txt", UnifiedDiff: "@@ -1 +1 @@\n-old\n+new\n"},
		{Path: "parent/created.txt", UnifiedDiff: "@@ -0,0 +1 @@\n+created\n"},
	})
	require.NoError(t, err)
	moved := filepath.Join(workspace, "moved")
	if err := os.Rename(parent, moved); err != nil {
		t.Skipf("platform does not permit renaming open directories: %v", err)
	}
	outside := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(outside, "value.txt"), []byte("external\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(outside, "created.txt"), []byte("external-created\n"), 0o600))
	if err := os.Symlink(outside, parent); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	require.NoError(t, tx.Restore())
	data, err := os.ReadFile(filepath.Join(moved, "value.txt"))
	require.NoError(t, err)
	require.Equal(t, "old\n", string(data))
	_, err = os.Stat(filepath.Join(moved, "created.txt"))
	require.True(t, os.IsNotExist(err))
	for name, expected := range map[string]string{"value.txt": "external\n", "created.txt": "external-created\n"} {
		data, err := os.ReadFile(filepath.Join(outside, name))
		require.NoError(t, err)
		require.Equal(t, expected, string(data))
	}
	entries, err := os.ReadDir(moved)
	require.NoError(t, err)
	require.Len(t, entries, 1, "all temporary files must be removed through the pinned parent")
	require.Equal(t, "value.txt", entries[0].Name())
}

type cancelBeforeSecondWrite struct {
	context.Context
	calls int
}

func (c *cancelBeforeSecondWrite) Err() error {
	c.calls++
	if c.calls == 4 {
		return context.Canceled
	}
	return nil
}

func TestApplyFailureRestoresAlreadyWrittenFilesDeterministically(t *testing.T) {
	workspace := t.TempDir()
	for _, name := range []string{"one.txt", "two.txt"} {
		require.NoError(t, os.WriteFile(filepath.Join(workspace, name), []byte("old\n"), 0o600))
	}
	guard, err := pathguard.New(workspace, 100)
	require.NoError(t, err)
	defer guard.Close()
	tx := NewTransaction(guard)
	defer tx.Close()
	_, err = tx.Apply(&cancelBeforeSecondWrite{Context: context.Background()}, []schema.Patch{
		{Path: "one.txt", UnifiedDiff: "@@ -1 +1 @@\n-old\n+new\n"},
		{Path: "two.txt", UnifiedDiff: "@@ -1 +1 @@\n-old\n+new\n"},
	})
	require.ErrorIs(t, err, context.Canceled)
	for _, name := range []string{"one.txt", "two.txt"} {
		data, err := os.ReadFile(filepath.Join(workspace, name))
		require.NoError(t, err)
		require.Equal(t, "old\n", string(data))
	}
	entries, err := os.ReadDir(workspace)
	require.NoError(t, err)
	require.Len(t, entries, 2)
}
