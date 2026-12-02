package main

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSnapshotNeedsNoArchiveKey(t *testing.T) {
	t.Setenv("AICOUNCIL_BACKUP_KEY", "")
	root := t.TempDir()
	source := filepath.Join(root, "source.db")
	db, err := sql.Open("sqlite", source)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.Exec("CREATE TABLE probe(value TEXT)")
	require.NoError(t, err)
	_, err = db.Exec("INSERT INTO probe VALUES ('snapshot')")
	require.NoError(t, err)
	output := filepath.Join(root, "snapshot.db")
	require.NoError(t, run([]string{"snapshot", "--db", source, "--out", output}))
	snapshot, err := sql.Open("sqlite", output)
	require.NoError(t, err)
	t.Cleanup(func() { _ = snapshot.Close() })
	var value string
	require.NoError(t, snapshot.QueryRow("SELECT value FROM probe").Scan(&value))
	require.Equal(t, "snapshot", value)
}

func TestArchiveCommandsStillRequireArchiveKey(t *testing.T) {
	t.Setenv("AICOUNCIL_BACKUP_KEY", "")
	for _, args := range [][]string{{"backup", "--out", "unused.aicb"}, {"restore", "--in", "unused.aicb", "--dest", "unused"}} {
		err := run(args)
		require.EqualError(t, err, "AICOUNCIL_BACKUP_KEY must be 64 hex characters")
	}
}

func TestCleanupOnlyRemovesGeneratedRegularTemporaryFilesWithoutKey(t *testing.T) {
	t.Setenv("AICOUNCIL_BACKUP_KEY", "")
	root := t.TempDir()
	generated := filepath.Join(root, ".aicouncil-backup-test.db")
	require.NoError(t, os.WriteFile(generated, []byte("temporary"), 0600))
	require.NoError(t, run([]string{"cleanup", "--file", generated}))
	require.NoFileExists(t, generated)
	require.NoError(t, run([]string{"cleanup", "--file", generated}))
	userFile := filepath.Join(root, "runner.db")
	require.NoError(t, os.WriteFile(userFile, []byte("keep"), 0600))
	require.Error(t, run([]string{"cleanup", "--file", userFile}))
	data, err := os.ReadFile(userFile)
	require.NoError(t, err)
	require.Equal(t, "keep", string(data))
	require.NoError(t, os.Mkdir(generated, 0700))
	require.Error(t, run([]string{"cleanup", "--file", generated}))
	require.DirExists(t, generated)
	require.NoError(t, os.Remove(generated))
	if err := os.Symlink(userFile, generated); err == nil {
		require.Error(t, run([]string{"cleanup", "--file", generated}))
		data, err = os.ReadFile(userFile)
		require.NoError(t, err)
		require.Equal(t, "keep", string(data))
	}
}
