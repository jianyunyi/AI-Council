package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	runnerv1 "github.com/aicouncil/aicouncil/internal/runner/rpc/generated"
	"github.com/aicouncil/aicouncil/internal/storage/sqlite"
	transport "github.com/aicouncil/aicouncil/internal/transport/council"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
)

type workspaceMigrationRunner struct {
	requests   []*runnerv1.RegisterWorkspaceRequest
	err        error
	root       string
	response   *runnerv1.RegisterWorkspaceResponse
	noResponse bool
}

func (r *workspaceMigrationRunner) RegisterWorkspace(_ context.Context, req *runnerv1.RegisterWorkspaceRequest, _ ...grpc.CallOption) (*runnerv1.RegisterWorkspaceResponse, error) {
	r.requests = append(r.requests, req)
	if r.err != nil {
		return nil, r.err
	}
	if r.noResponse {
		return nil, nil
	}
	if r.response != nil {
		return r.response, nil
	}
	return &runnerv1.RegisterWorkspaceResponse{Root: filepath.Join(r.root, filepath.FromSlash(req.RelativePath)), IsGit: true}, nil
}

func TestMigrateRunnerWorkspacesRegistersLegacyPathsAndFailsClosedOutsideRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), "workspace")
	repo := filepath.Join(root, "repo")
	require.NoError(t, os.MkdirAll(repo, 0o700))
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "council.db"))
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	defer pool.Close()
	require.NoError(t, db.Create(&sqlite.WorkspaceRecord{ID: "legacy", CanonicalRoot: repo}).Error)
	runner := &workspaceMigrationRunner{root: root}
	require.NoError(t, migrateRunnerWorkspaces(context.Background(), db, runner, root, false))
	require.Len(t, runner.requests, 1)
	require.Equal(t, "repo", runner.requests[0].RelativePath)
	var migrated sqlite.WorkspaceRecord
	require.NoError(t, db.First(&migrated, "id = ?", "legacy").Error)
	require.Equal(t, "repo", migrated.RunnerPath)
	require.Equal(t, repo, migrated.CanonicalRoot)
	require.True(t, migrated.IsGit)

	outside := filepath.Join(t.TempDir(), "outside")
	require.NoError(t, db.Create(&sqlite.WorkspaceRecord{ID: "unsafe", CanonicalRoot: outside}).Error)
	require.ErrorContains(t, migrateRunnerWorkspaces(context.Background(), db, runner, root, false), `legacy workspace "unsafe" is outside Runner root`)
	require.Len(t, runner.requests, 1)
	require.NoError(t, db.Delete(&sqlite.WorkspaceRecord{}, "id = ?", "unsafe").Error)

	// A transient Runner failure for a legacy single-user workspace is skipped.
	runner.err = errors.New("runner unavailable")
	require.NoError(t, migrateRunnerWorkspaces(context.Background(), db, runner, root, false))
}

// A workspace whose directory has been deleted is skipped in legacy single-user mode.
func TestMigrateRunnerWorkspacesSkipsMissingDirectory(t *testing.T) {
	root := filepath.Join(t.TempDir(), "workspace")
	require.NoError(t, os.MkdirAll(root, 0o700))
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "council.db"))
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	defer pool.Close()
	// RunnerPath set, but the directory does not exist and the runner rejects it.
	require.NoError(t, db.Create(&sqlite.WorkspaceRecord{ID: "gone", CanonicalRoot: filepath.Join(root, "gone"), RunnerPath: "gone"}).Error)
	runner := &workspaceMigrationRunner{root: root, err: errors.New("workspace registration rejected")}
	require.NoError(t, migrateRunnerWorkspaces(context.Background(), db, runner, root, false))
}

func TestMigrateRunnerWorkspacesRejectsOwnerNamespaceMismatchBeforeRPC(t *testing.T) {
	const aliceNamespace = "users/2bd806c97f0e00af1a1fc3328fa763a9269723c8db8fac4f93af71db186d6e90"
	for _, tc := range []struct {
		name, kind, owner, relative, canonicalRelative, wantError string
	}{
		{"legacy-relative", "standard", "alice", "repo", "", "owner namespace"},
		{"other-owner", "standard", "bob", aliceNamespace + "/repo", "", "owner namespace"},
		{"unowned", "standard", "", aliceNamespace + "/repo", "", "owner namespace"},
		{"namespace-root", "standard", "alice", aliceNamespace, "", "owner namespace"},
		{"cleaned-outside", "standard", "alice", aliceNamespace + "/../other/repo", "", "owner namespace"},
		{"empty-kind", "", "alice", "repo", "", "owner namespace"},
		{"canonical-mismatch", "standard", "alice", aliceNamespace + "/repo", "users/not-alice/repo", "canonical root"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "workspace")
			db, err := sqlite.Open(filepath.Join(t.TempDir(), "council.db"))
			require.NoError(t, err)
			pool, err := db.DB()
			require.NoError(t, err)
			defer pool.Close()
			require.NoError(t, db.Create(&sqlite.WorkspaceRecord{ID: "a-valid", OwnerUserID: "alice", RunnerPath: aliceNamespace + "/valid"}).Error)
			canonicalRoot := ""
			if tc.canonicalRelative != "" {
				canonicalRoot = filepath.Join(root, filepath.FromSlash(tc.canonicalRelative))
			}
			require.NoError(t, db.Create(&sqlite.WorkspaceRecord{ID: "z-invalid", OwnerUserID: tc.owner, Kind: tc.kind, RunnerPath: tc.relative, CanonicalRoot: canonicalRoot}).Error)
			if tc.kind == "" {
				require.NoError(t, db.Model(&sqlite.WorkspaceRecord{}).Where("id = ?", "z-invalid").Update("kind", "").Error)
			}
			runner := &workspaceMigrationRunner{root: root}
			err = migrateRunnerWorkspaces(context.Background(), db, runner, root, true)
			require.ErrorContains(t, err, tc.wantError)
			require.Empty(t, runner.requests, "all records are validated before any Runner registration")
		})
	}
}

func TestMigrateRunnerWorkspacesRestoresRBACNamespaceAndFailsOnRunnerError(t *testing.T) {
	const relative = "users/2bd806c97f0e00af1a1fc3328fa763a9269723c8db8fac4f93af71db186d6e90/repo"
	root := filepath.Join(t.TempDir(), "workspace")
	canonical := filepath.Join(root, filepath.FromSlash(relative))
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "council.db"))
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	defer pool.Close()
	require.NoError(t, db.Create(&sqlite.WorkspaceRecord{ID: "personal", OwnerUserID: "alice", CanonicalRoot: canonical, RunnerPath: relative}).Error)
	runner := &workspaceMigrationRunner{root: root}
	require.NoError(t, migrateRunnerWorkspaces(context.Background(), db, runner, root, true))
	require.Len(t, runner.requests, 1)
	require.Equal(t, relative, runner.requests[0].RelativePath)
	var restored sqlite.WorkspaceRecord
	require.NoError(t, db.First(&restored, "id = ?", "personal").Error)
	require.Equal(t, relative, restored.RunnerPath)
	require.Equal(t, canonical, restored.CanonicalRoot)

	runner.err = errors.New("runner unavailable")
	require.ErrorIs(t, migrateRunnerWorkspaces(context.Background(), db, runner, root, true), runner.err)
	require.Len(t, runner.requests, 2)
}

func TestMigrateRunnerWorkspacesPreservesInternalWorkspaceSemanticsInRBACMode(t *testing.T) {
	root := filepath.Join(t.TempDir(), "workspace")
	relative := "models/private"
	canonical := filepath.Join(root, filepath.FromSlash(relative))
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "council.db"))
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	defer pool.Close()
	require.NoError(t, db.Create(&sqlite.WorkspaceRecord{ID: "model-private", OwnerUserID: "alice", Kind: "model_private", CanonicalRoot: canonical, RunnerPath: relative}).Error)
	runner := &workspaceMigrationRunner{root: root, err: errors.New("runner unavailable")}
	require.NoError(t, migrateRunnerWorkspaces(context.Background(), db, runner, root, true))
	require.Len(t, runner.requests, 1)
}

func TestMigrateRunnerWorkspacesRejectsInvalidRunnerResponsesInRBACMode(t *testing.T) {
	const relative = "users/2bd806c97f0e00af1a1fc3328fa763a9269723c8db8fac4f93af71db186d6e90/repo"
	for _, tc := range []struct {
		name, responseRoot, wantError string
		noResponse                    bool
	}{
		{"nil-response", "", "Runner returned no response", true},
		{"empty-root", "", "empty Runner root", false},
		{"different-root", "different", "different canonical Runner root", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "workspace")
			canonical := filepath.Join(root, filepath.FromSlash(relative))
			db, err := sqlite.Open(filepath.Join(t.TempDir(), "council.db"))
			require.NoError(t, err)
			pool, err := db.DB()
			require.NoError(t, err)
			defer pool.Close()
			require.NoError(t, db.Create(&sqlite.WorkspaceRecord{ID: "personal", OwnerUserID: "alice", CanonicalRoot: canonical, RunnerPath: relative}).Error)
			runner := &workspaceMigrationRunner{root: root, noResponse: tc.noResponse}
			if !tc.noResponse {
				runner.response = &runnerv1.RegisterWorkspaceResponse{Root: tc.responseRoot}
				if tc.responseRoot == "different" {
					runner.response.Root = filepath.Join(root, "different")
				}
			}
			err = migrateRunnerWorkspaces(context.Background(), db, runner, root, true)
			require.ErrorContains(t, err, tc.wantError)
			require.Len(t, runner.requests, 1)
		})
	}
}

func TestMigrateRunnerWorkspacesSkipsNilResponseInLegacyMode(t *testing.T) {
	root := filepath.Join(t.TempDir(), "workspace")
	relative := "repo"
	canonical := filepath.Join(root, relative)
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "council.db"))
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	defer pool.Close()
	require.NoError(t, db.Create(&sqlite.WorkspaceRecord{ID: "legacy", CanonicalRoot: canonical, RunnerPath: relative}).Error)
	runner := &workspaceMigrationRunner{root: root, noResponse: true}
	require.NoError(t, migrateRunnerWorkspaces(context.Background(), db, runner, root, false))
	require.Len(t, runner.requests, 1)
}

func TestMigrateRunnerWorkspacesNormalizesCanonicalRootComparison(t *testing.T) {
	const relative = "users/2bd806c97f0e00af1a1fc3328fa763a9269723c8db8fac4f93af71db186d6e90/repo"
	root := filepath.Join(t.TempDir(), "workspace")
	canonical := filepath.Join(root, filepath.FromSlash(relative)) + string(filepath.Separator) + "."
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "council.db"))
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	defer pool.Close()
	require.NoError(t, db.Create(&sqlite.WorkspaceRecord{ID: "personal", OwnerUserID: "alice", CanonicalRoot: canonical, RunnerPath: relative}).Error)
	runner := &workspaceMigrationRunner{root: root}
	require.NoError(t, migrateRunnerWorkspaces(context.Background(), db, runner, root, true))
	require.Len(t, runner.requests, 1)
	var migrated sqlite.WorkspaceRecord
	require.NoError(t, db.First(&migrated, "id = ?", "personal").Error)
	require.Equal(t, filepath.Clean(canonical), migrated.CanonicalRoot)
}

func TestIsUserWorkspaceRunnerPathMatchesCreatePathAndOwner(t *testing.T) {
	path, ok := transport.UserWorkspaceRunnerPath("alice", "repo")
	require.True(t, ok)
	require.True(t, transport.IsUserWorkspaceRunnerPath("alice", path))
	require.False(t, transport.IsUserWorkspaceRunnerPath("bob", path))
}

func TestMigrateRunnerWorkspacesCanonicalizesSymlinkRootInRBACMode(t *testing.T) {
	base := t.TempDir()
	actualRoot := filepath.Join(base, "workspace")
	require.NoError(t, os.MkdirAll(actualRoot, 0o700))
	rootLink := filepath.Join(base, "workspace-link")
	if err := os.Symlink(actualRoot, rootLink); err != nil {
		t.Skipf("symlinks are unavailable: %v", err)
	}
	const relative = "users/2bd806c97f0e00af1a1fc3328fa763a9269723c8db8fac4f93af71db186d6e90/repo"
	canonical := filepath.Join(actualRoot, filepath.FromSlash(relative))
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "council.db"))
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	defer pool.Close()
	require.NoError(t, db.Create(&sqlite.WorkspaceRecord{ID: "personal", OwnerUserID: "alice", CanonicalRoot: canonical, RunnerPath: relative}).Error)
	runner := &workspaceMigrationRunner{root: actualRoot}
	require.NoError(t, migrateRunnerWorkspaces(context.Background(), db, runner, rootLink, true))
	require.Len(t, runner.requests, 1)
	require.Equal(t, relative, runner.requests[0].RelativePath)
}

func TestMigrateRunnerWorkspacesValidatesRunnerRootWhenCanonicalRootMissing(t *testing.T) {
	const relative = "users/2bd806c97f0e00af1a1fc3328fa763a9269723c8db8fac4f93af71db186d6e90/repo"
	for _, tc := range []struct {
		name            string
		responseMatches bool
	}{
		{name: "matching-response", responseMatches: true},
		{name: "different-response", responseMatches: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "workspace")
			expectedRoot := filepath.Join(root, filepath.FromSlash(relative))
			require.NoError(t, os.MkdirAll(expectedRoot, 0o700))
			db, err := sqlite.Open(filepath.Join(t.TempDir(), "council.db"))
			require.NoError(t, err)
			pool, err := db.DB()
			require.NoError(t, err)
			defer pool.Close()
			require.NoError(t, db.Create(&sqlite.WorkspaceRecord{ID: "personal", OwnerUserID: "alice", RunnerPath: relative}).Error)
			runner := &workspaceMigrationRunner{root: root}
			runner.response = &runnerv1.RegisterWorkspaceResponse{Root: expectedRoot}
			if !tc.responseMatches {
				runner.response.Root = filepath.Join(root, "different")
			}
			err = migrateRunnerWorkspaces(context.Background(), db, runner, root, true)
			if tc.responseMatches {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "different canonical Runner root")
			}
			require.Len(t, runner.requests, 1)
			var restored sqlite.WorkspaceRecord
			require.NoError(t, db.First(&restored, "id = ?", "personal").Error)
			if tc.responseMatches {
				require.Equal(t, expectedRoot, restored.CanonicalRoot)
			} else {
				require.Empty(t, restored.CanonicalRoot, "invalid Runner response must not be persisted")
			}
		})
	}
}
