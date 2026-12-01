package grpc

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/aicouncil/aicouncil/internal/storage/sqlite"
	"github.com/stretchr/testify/require"
)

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
	require.NoError(t, os.Mkdir(filepath.Join(root, "one"), 0o700))
	registered, err := registry.Register("ws-one", "one")
	require.NoError(t, err)
	require.Equal(t, filepath.Join(root, "one"), registered)
	_, err = registry.Register("ws-two", "one")
	require.ErrorIs(t, err, ErrWorkspacePathAlreadyRegistered)
	_, err = registry.Register("ws-one", "../other")
	require.ErrorIs(t, err, ErrWorkspaceIDRebound)
	resolved, err := registry.Resolve("ws-one")
	require.NoError(t, err)
	require.Equal(t, filepath.Join(root, "one"), resolved)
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
	require.Equal(t, filepath.Join(root, "one"), resolved)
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

func TestWorkspaceRegistryRejectsSymlinkNamespaceComponents(t *testing.T) {
	base := t.TempDir()
	db, err := sqlite.Open(filepath.Join(base, "runner.db"))
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = pool.Close() })
	for _, tc := range []struct {
		name, relative, link, target string
	}{
		{"workspace", "alias", "alias", "private"},
		{"workspace-parent", "alias/repo", "alias", "private"},
		{"users-directory", "users/digest/repo", "users", "private"},
		{"user-namespace", "users/digest/repo", "users/digest", "private"},
		{"global-root-alias", "alias", "alias", "."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := filepath.Join(base, tc.name)
			require.NoError(t, os.MkdirAll(filepath.Join(root, "private", "digest", "repo"), 0o700))
			require.NoError(t, os.MkdirAll(filepath.Join(root, "private", "repo"), 0o700))
			link := filepath.Join(root, filepath.FromSlash(tc.link))
			require.NoError(t, os.MkdirAll(filepath.Dir(link), 0o700))
			if err := os.Symlink(filepath.Join(root, tc.target), link); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			registry, err := NewWorkspaceRegistry(root, db)
			require.NoError(t, err)
			_, err = registry.Register(tc.name, tc.relative)
			require.ErrorIs(t, err, ErrWorkspacePathOutsideRoot)
		})
	}
}

func TestWorkspaceRegistryResolveRejectsReplacedNamespaceComponents(t *testing.T) {
	for _, component := range []string{"users", "users/digest", "users/digest/repo"} {
		t.Run(component, func(t *testing.T) {
			base := t.TempDir()
			root := filepath.Join(base, "root")
			require.NoError(t, os.MkdirAll(filepath.Join(root, "users", "digest", "repo"), 0o700))
			db, err := sqlite.Open(filepath.Join(base, "runner.db"))
			require.NoError(t, err)
			pool, err := db.DB()
			require.NoError(t, err)
			t.Cleanup(func() { _ = pool.Close() })
			registry, err := NewWorkspaceRegistry(root, db)
			require.NoError(t, err)
			_, err = registry.Register("workspace", "users/digest/repo")
			require.NoError(t, err)

			original := filepath.Join(root, filepath.FromSlash(component))
			moved := filepath.Join(root, "moved")
			require.NoError(t, os.Rename(original, moved))
			if err := os.Symlink(moved, original); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			_, err = registry.Resolve("workspace")
			require.ErrorIs(t, err, ErrWorkspacePathOutsideRoot)
		})
	}
}

func TestWorkspaceRegistryRejectsParentChildOverlaps(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	for _, path := range []string{
		filepath.Join(root, "team", "service", "private"),
		filepath.Join(root, "team", "other", "service", "private"),
		filepath.Join(root, "legacy", "private"),
		filepath.Join(root, "unrelated"),
	} {
		require.NoError(t, os.MkdirAll(path, 0o700))
	}
	db, err := sqlite.Open(filepath.Join(base, "runner.db"))
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	defer pool.Close()
	registry, err := NewWorkspaceRegistry(root, db)
	require.NoError(t, err)

	_, err = registry.Register("ws-parent-first", "team/service")
	require.NoError(t, err)
	_, err = registry.Register("ws-child-second", "team/service/private")
	require.ErrorIs(t, err, ErrWorkspacePathAlreadyRegistered)

	_, err = registry.Register("ws-child-first", "team/other/service/private")
	require.NoError(t, err)
	_, err = registry.Register("ws-parent-second", "team/other/service")
	require.ErrorIs(t, err, ErrWorkspacePathAlreadyRegistered)

	_, err = registry.Register("ws-unrelated", "unrelated")
	require.NoError(t, err)

	now := time.Now().UTC()
	legacyParent := filepath.Join(root, "legacy")
	legacyChild := filepath.Join(legacyParent, "private")
	require.NoError(t, db.Create(&sqlite.RunnerWorkspaceRecord{WorkspaceID: "legacy-parent", CanonicalRoot: legacyParent, CreatedAt: now}).Error)
	require.NoError(t, db.Create(&sqlite.RunnerWorkspaceRecord{WorkspaceID: "legacy-child", CanonicalRoot: legacyChild, CreatedAt: now}).Error)
	_, err = registry.Register("legacy-parent", "legacy")
	require.ErrorIs(t, err, ErrWorkspacePathAlreadyRegistered)
	for _, id := range []string{"legacy-parent", "legacy-child"} {
		resolved, err := registry.Resolve(id)
		require.ErrorIs(t, err, ErrWorkspacePathAlreadyRegistered, id)
		require.Empty(t, resolved, id)
	}
}

func TestWorkspaceRegistrySerializesConcurrentOverlappingRegistrations(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	require.NoError(t, os.MkdirAll(filepath.Join(root, "team", "service", "private"), 0o700))
	db, err := sqlite.Open(filepath.Join(base, "runner.db"))
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	defer pool.Close()
	first, err := NewWorkspaceRegistry(root, db)
	require.NoError(t, err)
	second, err := NewWorkspaceRegistry(root, db)
	require.NoError(t, err)

	type outcome struct{ err error }
	start := make(chan struct{})
	results := make(chan outcome, 2)
	var wg sync.WaitGroup
	for _, registration := range []struct {
		registry *WorkspaceRegistry
		id       string
		path     string
	}{
		{first, "ws-parent", "team/service"},
		{second, "ws-child", "team/service/private"},
	} {
		wg.Add(1)
		go func(registry *WorkspaceRegistry, id, path string) {
			defer wg.Done()
			<-start
			_, err := registry.Register(id, path)
			results <- outcome{err: err}
		}(registration.registry, registration.id, registration.path)
	}
	close(start)
	wg.Wait()
	close(results)

	successes, overlaps := 0, 0
	for result := range results {
		if result.err == nil {
			successes++
			continue
		}
		require.ErrorIs(t, result.err, ErrWorkspacePathAlreadyRegistered)
		overlaps++
	}
	require.Equal(t, 1, successes)
	require.Equal(t, 1, overlaps)
}

func TestSameDirectoryAsAncestorReturnsInspectionErrors(t *testing.T) {
	db, err := sqlite.Open(":memory:")
	require.NoError(t, err)
	registry, err := NewWorkspaceRegistry(t.TempDir(), db)
	require.NoError(t, err)
	t.Cleanup(func() { _ = registry.Close() })
	overlap, err := registry.sameDirectoryAsAncestor("invalid\x00path", t.TempDir())
	require.Error(t, err)
	require.False(t, overlap)
}

func TestWorkspaceRegistryResolveRejectsCaseInsensitiveAliasOverlaps(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	parent := filepath.Join(root, "legacy")
	child := filepath.Join(root, "LEGACY", "private")
	require.NoError(t, os.MkdirAll(filepath.Join(parent, "private"), 0o700))
	lowerInfo, err := os.Stat(parent)
	require.NoError(t, err)
	upperInfo, err := os.Stat(filepath.Join(root, "LEGACY"))
	if err != nil || !os.SameFile(lowerInfo, upperInfo) {
		t.Skip("filesystem is case-sensitive; no case-alias regression to exercise")
	}
	db, err := sqlite.Open(filepath.Join(base, "runner.db"))
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	defer pool.Close()
	registry, err := NewWorkspaceRegistry(root, db)
	require.NoError(t, err)
	now := time.Now().UTC()
	require.NoError(t, db.Create(&sqlite.RunnerWorkspaceRecord{WorkspaceID: "legacy-parent", CanonicalRoot: parent, CreatedAt: now}).Error)
	_, err = registry.Register("legacy-new-child", "LEGACY/private")
	require.ErrorIs(t, err, ErrWorkspacePathAlreadyRegistered)
	require.NoError(t, db.Create(&sqlite.RunnerWorkspaceRecord{WorkspaceID: "legacy-child", CanonicalRoot: child, CreatedAt: now}).Error)
	for _, id := range []string{"legacy-parent", "legacy-child"} {
		resolved, err := registry.Resolve(id)
		require.ErrorIs(t, err, ErrWorkspacePathAlreadyRegistered, id)
		require.Empty(t, resolved, id)
	}
}
