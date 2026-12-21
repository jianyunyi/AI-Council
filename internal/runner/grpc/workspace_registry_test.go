package grpc

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/aicouncil/aicouncil/internal/storage/sqlite"
	"github.com/stretchr/testify/require"
)

func TestWorkspaceRegistryRejectsOverlappingRoots(t *testing.T) {
	for _, paths := range [][2]string{{"alice", "."}, {".", "alice"}, {"alice/nested", "alice"}, {"alice", "alice/nested"}} {
		t.Run(paths[0]+" then "+paths[1], func(t *testing.T) {
			root := t.TempDir()
			require.NoError(t, os.MkdirAll(filepath.Join(root, "alice", "nested"), 0o700))
			db, err := sqlite.Open(filepath.Join(t.TempDir(), "runner.db"))
			require.NoError(t, err)
			pool, err := db.DB()
			require.NoError(t, err)
			t.Cleanup(func() { _ = pool.Close() })
			registry, err := NewWorkspaceRegistry(root, db)
			require.NoError(t, err)
			_, err = registry.Register("first", paths[0])
			require.NoError(t, err)
			_, err = registry.Register("second", paths[1])
			require.ErrorIs(t, err, ErrWorkspacePathAlreadyRegistered)
			_, err = registry.Resolve("second")
			require.ErrorIs(t, err, ErrWorkspaceNotRegistered)
		})
	}
}

func TestWorkspaceRegistryRejectsPersistedOverlapsAtStartup(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(root, "alice"), 0o700))
	root, err := filepath.EvalSymlinks(root)
	require.NoError(t, err)
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "runner.db"))
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = pool.Close() })
	require.NoError(t, db.Create(&[]sqlite.RunnerWorkspaceRecord{
		{WorkspaceID: "parent", CanonicalRoot: root},
		{WorkspaceID: "child", CanonicalRoot: filepath.Join(root, "alice")},
	}).Error)
	_, err = NewWorkspaceRegistry(root, db)
	require.ErrorIs(t, err, ErrWorkspacePathAlreadyRegistered)
}

func TestWorkspaceRegistryAllowsDisjointRootsWithCommonPrefix(t *testing.T) {
	root := t.TempDir()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "runner.db"))
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = pool.Close() })
	registry, err := NewWorkspaceRegistry(root, db)
	require.NoError(t, err)
	for _, name := range []string{"alice", "alice-other"} {
		require.NoError(t, os.Mkdir(filepath.Join(root, name), 0o700))
		_, err := registry.Register(name, name)
		require.NoError(t, err)
	}
}

func TestWorkspaceRegistryConcurrentOverlapsAcrossConnections(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(root, "alice"), 0o700))
	require.NoError(t, os.Mkdir(filepath.Join(root, "alice-other"), 0o700))
	dbPath := filepath.Join(t.TempDir(), "runner.db")
	registries := make([]*WorkspaceRegistry, 2)
	for i := range registries {
		db, err := sqlite.Open(dbPath)
		require.NoError(t, err)
		pool, err := db.DB()
		require.NoError(t, err)
		t.Cleanup(func() { _ = pool.Close() })
		registries[i], err = NewWorkspaceRegistry(root, db)
		require.NoError(t, err)
	}
	start := make(chan struct{})
	errors := make(chan error, 2)
	var wg sync.WaitGroup
	for i, entry := range []struct{ id, path string }{{"parent", "."}, {"child", "alice"}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := registries[i].Register(entry.id, entry.path)
			errors <- err
		}()
	}
	close(start)
	wg.Wait()
	close(errors)
	successes := 0
	for err := range errors {
		if err == nil {
			successes++
		}
	}
	require.Equal(t, 1, successes, "overlapping paths must never both be committed")
	var records []sqlite.RunnerWorkspaceRecord
	require.NoError(t, registries[0].db.Find(&records).Error)
	require.Len(t, records, 1)
}

func TestWorkspaceRegistryPersistsAndRejectsRebindingOrAliasing(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	require.NoError(t, os.Mkdir(root, 0o700))
	root, err := filepath.EvalSymlinks(root)
	require.NoError(t, err)
	db, err := sqlite.Open(filepath.Join(base, "runner.db"))
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	defer pool.Close()
	registry, err := NewWorkspaceRegistry(root, db)
	require.NoError(t, err)
	registered, err := registry.Register("ws-one", ".")
	require.NoError(t, err)
	require.Equal(t, root, registered)
	_, err = registry.Register("ws-two", ".")
	require.ErrorIs(t, err, ErrWorkspacePathAlreadyRegistered)
	_, err = registry.Register("ws-one", "../other")
	require.ErrorIs(t, err, ErrWorkspaceIDRebound)
	resolved, err := registry.Resolve("ws-one")
	require.NoError(t, err)
	require.Equal(t, root, resolved)
	_, err = registry.Resolve("missing")
	require.ErrorIs(t, err, ErrWorkspaceNotRegistered)

	require.NoError(t, pool.Close())
	db, err = sqlite.Open(filepath.Join(base, "runner.db"))
	require.NoError(t, err)
	pool, err = db.DB()
	require.NoError(t, err)
	defer pool.Close()
	registry, err = NewWorkspaceRegistry(root, db)
	require.NoError(t, err)
	resolved, err = registry.Resolve("ws-one")
	require.NoError(t, err)
	require.Equal(t, root, resolved)
}

func TestWorkspaceRegistryRejectsUnsafePaths(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	outside := filepath.Join(base, "outside")
	require.NoError(t, os.Mkdir(root, 0o700))
	require.NoError(t, os.Mkdir(outside, 0o700))
	db, err := sqlite.Open(filepath.Join(base, "runner.db"))
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	defer pool.Close()
	registry, err := NewWorkspaceRegistry(root, db)
	require.NoError(t, err)
	for _, path := range []string{"", "../outside", outside} {
		_, err = registry.Register("workspace-"+filepath.Base(filepath.Clean(path)), path)
		require.ErrorIs(t, err, ErrWorkspacePathOutsideRoot, path)
	}
	link := filepath.Join(root, "escape")
	if err := os.Symlink(outside, link); err == nil {
		_, err = registry.Register("symlink", "escape")
		require.ErrorIs(t, err, ErrWorkspacePathOutsideRoot)
	}
}
