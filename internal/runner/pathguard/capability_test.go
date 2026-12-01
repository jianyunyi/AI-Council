package pathguard

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCapabilityPinsWorkspaceAndOpenFileAcrossReplacement(t *testing.T) {
	base := t.TempDir()
	workspace := filepath.Join(base, "workspace")
	require.NoError(t, os.Mkdir(workspace, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "value.txt"), []byte("original"), 0o600))
	guard, err := New(workspace, 100)
	require.NoError(t, err)
	defer guard.Close()
	file, err := guard.OpenRead("value.txt")
	require.NoError(t, err)
	defer file.Close()
	moved := filepath.Join(base, "moved")
	if err := os.Rename(workspace, moved); err != nil {
		t.Skipf("platform does not permit renaming open directories: %v", err)
	}
	require.NoError(t, os.Mkdir(workspace, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "value.txt"), []byte("replacement"), 0o600))
	data, err := io.ReadAll(file)
	require.NoError(t, err)
	require.Equal(t, "original", string(data))
	data, err = guard.ReadFile("value.txt")
	require.NoError(t, err)
	require.Equal(t, "original", string(data))
}

func TestChildCapabilitySurvivesParentEntryReplacedByExternalSymlink(t *testing.T) {
	workspace := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(workspace, "child"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "child", "value.txt"), []byte("original"), 0o600))
	guard, err := New(workspace, 100)
	require.NoError(t, err)
	defer guard.Close()
	child, err := guard.OpenDirectory("child")
	require.NoError(t, err)
	defer child.Close()
	if err := os.Rename(filepath.Join(workspace, "child"), filepath.Join(workspace, "moved")); err != nil {
		t.Skipf("platform does not permit renaming open directories: %v", err)
	}
	outside := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(outside, "value.txt"), []byte("external"), 0o600))
	if err := os.Symlink(outside, filepath.Join(workspace, "child")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	_, err = guard.OpenRead("child/value.txt")
	require.Error(t, err)
	file, err := OpenFile(child, "value.txt")
	require.NoError(t, err)
	defer file.Close()
	data, err := io.ReadAll(file)
	require.NoError(t, err)
	require.Equal(t, "original", string(data))
}

func TestNewFromRootOwnsIndependentCapability(t *testing.T) {
	workspace := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "value.txt"), []byte("original"), 0o600))
	root, err := os.OpenRoot(workspace)
	require.NoError(t, err)
	guard, err := NewFromRoot(root, workspace, 100)
	require.NoError(t, err)
	require.NoError(t, root.Close())
	data, err := guard.ReadFile("value.txt")
	require.NoError(t, err)
	require.Equal(t, "original", string(data))
	require.NoError(t, guard.Close())
	_, err = guard.ReadFile("value.txt")
	require.Error(t, err)
}

func TestReadRefusesFinalExternalAndInternalSymlinks(t *testing.T) {
	workspace := t.TempDir()
	outside := filepath.Join(t.TempDir(), "external.txt")
	require.NoError(t, os.WriteFile(outside, []byte("external"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "inside.txt"), []byte("internal"), 0o600))
	for name, target := range map[string]string{"external-link": outside, "internal-link": "inside.txt"} {
		if err := os.Symlink(target, filepath.Join(workspace, name)); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	guard, err := New(workspace, 100)
	require.NoError(t, err)
	defer guard.Close()
	for _, name := range []string{"external-link", "internal-link"} {
		_, err := guard.ReadFile(name)
		require.Error(t, err)
	}
}
