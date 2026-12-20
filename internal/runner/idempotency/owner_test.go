package idempotency

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/aicouncil/aicouncil/internal/storage/sqlite"
	"github.com/stretchr/testify/require"
)

func TestOwnerProcessHelper(t *testing.T) {
	path := os.Getenv("AICOUNCIL_OWNER_TEST_DB")
	if path == "" {
		return
	}
	owner, err := AcquireOwner(path)
	if err != nil {
		panic(err)
	}
	defer owner.Close()
	db, err := sqlite.Open(path)
	if err != nil {
		panic(err)
	}
	store := NewWithDB(db)
	if err := store.RecoverInterrupted(); err != nil {
		panic(err)
	}
	if _, err := store.Begin("killed-process"); err != nil {
		panic(err)
	}
	fmt.Println("owner-ready")
	_, _ = os.Stdin.Read(make([]byte, 1))
}

func TestOwnerRejectsDatabaseConnectionStrings(t *testing.T) {
	for _, path := range []string{"", ":memory:", "file:runner.db", "file::memory:?cache=shared", "runner.db?mode=rwc"} {
		owner, err := AcquireOwner(path)
		if owner != nil {
			_ = owner.Close()
		}
		require.Error(t, err, path)
	}
}

func TestOwnerRejectsDatabaseHardLinks(t *testing.T) {
	databasePath := filepath.Join(t.TempDir(), "runner.db")
	db, err := sqlite.Open(databasePath)
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	require.NoError(t, pool.Close())

	aliasPath := databasePath + ".alias"
	if err := os.Link(databasePath, aliasPath); err != nil {
		t.Skipf("filesystem does not support hard links: %v", err)
	}
	for _, path := range []string{databasePath, aliasPath} {
		owner, err := AcquireOwner(path)
		if owner != nil {
			_ = owner.Close()
		}
		require.ErrorContains(t, err, "hard link", path)
	}
}

func TestOwnerCanonicalizesSymlinkAndRejectsDanglingSymlink(t *testing.T) {
	directory := t.TempDir()
	databasePath := filepath.Join(directory, "runner.db")
	db, err := sqlite.Open(databasePath)
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	require.NoError(t, pool.Close())

	aliasPath := filepath.Join(directory, "runner-link.db")
	if err := os.Symlink(databasePath, aliasPath); err != nil {
		t.Skipf("filesystem does not support symlinks: %v", err)
	}
	owner, err := AcquireOwner(databasePath)
	require.NoError(t, err)
	aliasOwner, aliasErr := AcquireOwner(aliasPath)
	if aliasOwner != nil {
		_ = aliasOwner.Close()
	}
	require.Error(t, aliasErr, "symlink aliases must share one lock")
	require.NoError(t, owner.Close())

	danglingPath := filepath.Join(directory, "dangling.db")
	if err := os.Symlink(filepath.Join(directory, "missing.db"), danglingPath); err != nil {
		t.Skipf("filesystem does not support symlinks: %v", err)
	}
	owner, err = AcquireOwner(danglingPath)
	if owner != nil {
		_ = owner.Close()
	}
	require.Error(t, err, "dangling database symlinks must be rejected")
}

func TestOwnerExcludesLiveProcessAndRecoversAfterKill(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "runner.db")
	cmd := exec.Command(os.Args[0], "-test.run=^TestOwnerProcessHelper$")
	cmd.Env = append(os.Environ(), "AICOUNCIL_OWNER_TEST_DB="+dbPath)
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	require.NoError(t, err)
	defer stdin.Close()
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	ready := make(chan bool, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			if scanner.Text() == "owner-ready" {
				ready <- true
				return
			}
		}
		ready <- false
	}()
	select {
	case ok := <-ready:
		require.True(t, ok, "child did not acquire ownership")
	case <-time.After(30 * time.Second):
		t.Fatal("child startup timed out")
	}
	owner, err := AcquireOwner(dbPath)
	if owner != nil {
		_ = owner.Close()
	}
	require.Error(t, err, "a live Runner must never be treated as interrupted")
	require.NoError(t, cmd.Process.Kill())
	require.Error(t, cmd.Wait())
	owner, err = AcquireOwner(dbPath)
	require.NoError(t, err, "OS must release ownership after process death")
	defer owner.Close()
	db, err := sqlite.Open(dbPath)
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	defer pool.Close()
	var row sqlite.ExecutionRecord
	require.NoError(t, db.First(&row, "request_id = ?", "killed-process").Error)
	require.Equal(t, "running", row.Status, "rejected second owner must not change durable state")
	store := NewWithDB(db)
	require.NoError(t, store.RecoverInterrupted())
	response, ok := store.Get("killed-process")
	require.True(t, ok)
	require.Equal(t, "runner_interrupted", response.ErrorCode)
	require.Equal(t, "FAILED", response.Status)
}
