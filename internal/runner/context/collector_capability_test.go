package context

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/aicouncil/aicouncil/internal/runner/pathguard"
	"github.com/stretchr/testify/require"
)

func TestCollectRootUsesPinnedWorkspaceAfterDirectoryReplacement(t *testing.T) {
	base := t.TempDir()
	workspace := filepath.Join(base, "workspace")
	require.NoError(t, os.Mkdir(workspace, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "value.txt"), []byte("original"), 0o600))
	guard, err := pathguard.New(workspace, 100)
	require.NoError(t, err)
	defer guard.Close()
	if err := os.Rename(workspace, filepath.Join(base, "moved")); err != nil {
		t.Skipf("platform does not permit renaming open directories: %v", err)
	}
	outside := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(outside, "value.txt"), []byte("external"), 0o600))
	if err := os.Symlink(outside, workspace); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	snapshot, err := NewCollector(Limits{}).CollectRoot(context.Background(), guard.Handle())
	require.NoError(t, err)
	require.Equal(t, []File{{Path: "value.txt", Content: "original"}}, snapshot.Files)
}
