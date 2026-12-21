package grpc

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/aicouncil/aicouncil/internal/council/schema"
	"github.com/aicouncil/aicouncil/internal/runner/files"
	runnerv1 "github.com/aicouncil/aicouncil/internal/runner/rpc/generated"
	"github.com/aicouncil/aicouncil/internal/storage/sqlite"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func capabilityRegistry(t *testing.T, root string) *WorkspaceRegistry {
	t.Helper()
	db, err := sqlite.Open(":memory:")
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = pool.Close() })
	r, err := NewWorkspaceRegistry(root, db)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, r.Close()) })
	return r
}

func TestRegistryPinsConfiguredRootAcrossReplacement(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	require.NoError(t, os.MkdirAll(filepath.Join(root, "ws"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(root, "ws", "file.txt"), []byte("original\n"), 0o600))
	r := capabilityRegistry(t, root)
	_, err := r.Register("ws", "ws")
	require.NoError(t, err)
	guard, err := r.ResolveGuard("ws")
	require.NoError(t, err)

	moved := filepath.Join(base, "original-root")
	require.NoError(t, os.Rename(root, moved))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "ws"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(root, "ws", "file.txt"), []byte("replacement\n"), 0o600))
	resolved, err := r.ResolveGuard("ws")
	require.NoError(t, err)
	require.Same(t, guard, resolved)
	content, err := resolved.ReadFile("file.txt")
	require.NoError(t, err)
	require.Equal(t, "original\n", string(content))

	// New registrations also start at the original configured root handle.
	require.NoError(t, os.Mkdir(filepath.Join(moved, "second"), 0o700))
	_, err = r.Register("second", "second")
	require.NoError(t, err)
	require.NoError(t, r.Close())
	_, err = guard.ReadFile("file.txt")
	require.Error(t, err, "registry Close must release issued capabilities")
	_, err = r.Resolve("ws")
	require.ErrorIs(t, err, os.ErrClosed)
}

func TestIssuedWorkspaceRuntimeRemainsPinnedAfterNamespaceReplacement(t *testing.T) {
	for _, component := range []string{"users", "users/digest", "users/digest/repo"} {
		t.Run(component, func(t *testing.T) {
			root := t.TempDir()
			workspace := filepath.Join(root, "users", "digest", "repo")
			require.NoError(t, os.MkdirAll(filepath.Join(workspace, ".git"), 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(workspace, "file.txt"), []byte("old\n"), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(workspace, "go.mod"), []byte("module original\n"), 0o600))
			svc, err := NewService(root)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, svc.Close()) })
			svc.WithTrustedSingleUser(true)
			_, err = svc.RegisterWorkspace(context.Background(), &runnerv1.RegisterWorkspaceRequest{WorkspaceId: "ws", RelativePath: "users/digest/repo"})
			require.NoError(t, err)
			runtime, err := svc.runtimeForWorkspace("ws")
			require.NoError(t, err)

			original := filepath.Join(root, filepath.FromSlash(component))
			moved := filepath.Join(root, "moved")
			require.NoError(t, os.Rename(original, moved))
			require.NoError(t, os.MkdirAll(workspace, 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(workspace, "file.txt"), []byte("replacement\n"), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(workspace, "package.json"), []byte("{}\n"), 0o600))
			_, err = svc.runtimeForWorkspace("ws")
			require.Equal(t, codes.PermissionDenied, status.Code(err))
			_, err = svc.registry.Register("ws", "users/digest/repo")
			require.ErrorIs(t, err, ErrWorkspaceIDRebound)

			data, err := runtime.guard.ReadFile("file.txt")
			require.NoError(t, err)
			require.Equal(t, "old\n", string(data))
			require.Equal(t, []string{"go"}, detectedStacks(runtime.guard))
			_, isGit, dirty := workspaceState(context.Background(), runtime.guard)
			require.True(t, isGit)
			require.True(t, dirty)
			snapshot, err := runtime.collector.CollectRoot(context.Background(), runtime.guard.Handle())
			require.NoError(t, err)
			require.Len(t, snapshot.Files, 2)

			transaction := files.NewTransaction(runtime.guard)
			t.Cleanup(func() { require.NoError(t, transaction.Close()) })
			_, err = transaction.Apply(context.Background(), []schema.Patch{{Path: "file.txt", UnifiedDiff: "@@ -1 +1 @@\n-old\n+new\n"}})
			require.NoError(t, err)
			data, err = runtime.guard.ReadFile("file.txt")
			require.NoError(t, err)
			require.Equal(t, "new\n", string(data))
			require.NoError(t, transaction.Restore())
			data, err = runtime.guard.ReadFile("file.txt")
			require.NoError(t, err)
			require.Equal(t, "old\n", string(data))
			data, err = os.ReadFile(filepath.Join(workspace, "file.txt"))
			require.NoError(t, err)
			require.Equal(t, "replacement\n", string(data))
		})
	}
}

func TestRegistryRefusesAliasOfMovedIssuedWorkspace(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(root, "one"), 0o700))
	r := capabilityRegistry(t, root)
	_, err := r.Register("one", "one")
	require.NoError(t, err)
	_, err = r.ResolveGuard("one")
	require.NoError(t, err)
	require.NoError(t, os.Rename(filepath.Join(root, "one"), filepath.Join(root, "two")))
	require.NoError(t, os.Mkdir(filepath.Join(root, "one"), 0o700))
	_, err = r.Register("two", "two")
	require.ErrorIs(t, err, ErrWorkspacePathAlreadyRegistered)
}

func TestWorkspaceMetadataDoesNotFollowExternalSymlink(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "external")
	require.NoError(t, os.WriteFile(outside, []byte("outside\n"), 0o600))
	require.NoError(t, os.Mkdir(filepath.Join(root, "ws"), 0o700))
	if err := os.Symlink(outside, filepath.Join(root, "ws", "go.mod")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	r := capabilityRegistry(t, root)
	_, err := r.Register("ws", "ws")
	require.NoError(t, err)
	guard, err := r.ResolveGuard("ws")
	require.NoError(t, err)
	require.Empty(t, detectedStacks(guard))
	_, err = guard.ReadFile("go.mod")
	require.Error(t, err)
}

// The registration decision must compare the authority captured while opening,
// even if every later pathname check observes a non-overlapping replacement.
// These ordered renames reproduce the race without timing loops or test hooks.
func TestCapturedWorkspaceLineageRejectsAliasAfterPathnamesChangeBack(t *testing.T) {
	for _, candidateRelative := range []string{"two", "two/child"} {
		t.Run(candidateRelative, func(t *testing.T) {
			root := t.TempDir()
			require.NoError(t, os.MkdirAll(filepath.Join(root, "one", "child"), 0o700))
			r := capabilityRegistry(t, root)
			_, err := r.Register("one", "one")
			require.NoError(t, err)
			pinned, err := r.ResolveGuard("one")
			require.NoError(t, err)

			require.NoError(t, os.Rename(filepath.Join(root, "one"), filepath.Join(root, "two")))
			candidatePath := filepath.Join(root, filepath.FromSlash(candidateRelative))
			captured, lineage, err := r.openWorkspaceLineage(candidatePath)
			require.NoError(t, err)
			defer captured.Close()

			// Restore the existing registration's path and populate the candidate
			// path with unrelated directories before subsequent validation.
			require.NoError(t, os.Rename(filepath.Join(root, "two"), filepath.Join(root, "one")))
			require.NoError(t, os.MkdirAll(filepath.Join(root, "two", "child"), 0o700))
			require.NoError(t, r.validatePinned(sqlite.RunnerWorkspaceRecord{WorkspaceID: "one", CanonicalRoot: filepath.Join(root, "one")}))
			current, err := r.openWorkspace(candidatePath)
			require.NoError(t, err)
			defer current.Close()
			same, err := sameRoot(captured, current)
			require.NoError(t, err)
			require.False(t, same, "the candidate pathname now names a replacement")
			overlap, err := r.pathsOverlap(pinned.Root(), candidatePath)
			require.NoError(t, err)
			require.False(t, overlap, "later pathname observations alone would miss the captured alias")
			require.True(t, capabilityOverlap(lineage, r.lineages["one"]), "captured capability identity must deny equal or descendant authority")
		})
	}
}
