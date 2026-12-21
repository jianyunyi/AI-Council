package council

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/aicouncil/aicouncil/internal/app/wskind"
	runnergrpc "github.com/aicouncil/aicouncil/internal/runner/grpc"
	runnerv1 "github.com/aicouncil/aicouncil/internal/runner/rpc/generated"
	"github.com/aicouncil/aicouncil/internal/storage/sqlite"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type workspaceReconcileRunner struct {
	runnerv1.WorkspaceRunnerClient
	service  *runnergrpc.Service
	requests []*runnerv1.RegisterWorkspaceRequest
}

func (r *workspaceReconcileRunner) RegisterWorkspace(ctx context.Context, req *runnerv1.RegisterWorkspaceRequest, _ ...grpc.CallOption) (*runnerv1.RegisterWorkspaceResponse, error) {
	r.requests = append(r.requests, req)
	return r.service.RegisterWorkspace(ctx, req)
}

func newWorkspaceReconcileRunner(t *testing.T, root, database string) *workspaceReconcileRunner {
	t.Helper()
	db, err := sqlite.Open(database)
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = pool.Close() })
	service, err := runnergrpc.NewServiceWithDB(root, db)
	require.NoError(t, err)
	t.Cleanup(func() { _ = service.Close() })
	return &workspaceReconcileRunner{service: service}
}

func TestCreateWorkspaceReconcilesAfterRunnerRegistryReset(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "workspaces")
	runnerPath, ok := userWorkspaceRunnerPath("internal-user-alice", "repo")
	require.True(t, ok)
	require.NoError(t, os.MkdirAll(filepath.Join(root, filepath.FromSlash(runnerPath)), 0o700))
	db, err := sqlite.Open(filepath.Join(base, "council.db"))
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = pool.Close() })
	runner := newWorkspaceReconcileRunner(t, root, filepath.Join(base, "runner-before.db"))
	a := NewPersistentAPI(db).WithRunnerClient(runner)
	handler := routeHandler(t, a.Routes(), http.MethodPost, "/api/v1/workspaces")
	create := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/workspaces", bytes.NewBufferString(`{"root":"repo"}`))
		handler(rec, withUser(req, "internal-user-alice", "workspace:write"))
		return rec
	}
	first := create()
	require.Equal(t, http.StatusCreated, first.Code, first.Body.String())
	var original sqlite.WorkspaceRecord
	require.NoError(t, db.First(&original, "id = ?", "workspace-1").Error)
	require.Equal(t, runnerPath, original.RunnerPath)

	// Replace Runner with a real service backed by fresh metadata while keeping
	// Council's existing workspace and the same provisioned directory.
	require.NoError(t, runner.service.Close())
	reset := newWorkspaceReconcileRunner(t, root, filepath.Join(base, "runner-after.db"))
	runner.service = reset.service
	_, err = runner.service.DescribeWorkspace(context.Background(), &runnerv1.DescribeWorkspaceRequest{WorkspaceId: original.ID})
	require.Equal(t, codes.NotFound, status.Code(err))
	second := create()
	require.Equal(t, http.StatusOK, second.Code, second.Body.String())
	require.Len(t, runner.requests, 2)
	require.Equal(t, original.ID, runner.requests[1].WorkspaceId)
	registered, err := runner.service.DescribeWorkspace(context.Background(), &runnerv1.DescribeWorkspaceRequest{WorkspaceId: original.ID})
	require.NoError(t, err)
	require.Equal(t, original.CanonicalRoot, registered.Root)
	var reconciled sqlite.WorkspaceRecord
	require.NoError(t, db.First(&reconciled, "id = ?", original.ID).Error)
	require.Equal(t, original.CanonicalRoot, reconciled.CanonicalRoot)
	var count int64
	require.NoError(t, db.Model(&sqlite.WorkspaceRecord{}).Count(&count).Error)
	require.EqualValues(t, 1, count)
}

func TestCreateWorkspaceReconciliationRejectsInvalidRunnerRegistration(t *testing.T) {
	for _, failure := range []string{"error", "nil", "empty-root", "changed-root", "stored-root-changed"} {
		t.Run(failure, func(t *testing.T) {
			db, err := sqlite.Open(filepath.Join(t.TempDir(), "council.db"))
			require.NoError(t, err)
			pool, err := db.DB()
			require.NoError(t, err)
			t.Cleanup(func() { _ = pool.Close() })
			runner := &routeRunner{}
			a := NewPersistentAPI(db).WithRunnerClient(runner)
			handler := routeHandler(t, a.Routes(), http.MethodPost, "/api/v1/workspaces")
			create := func() *httptest.ResponseRecorder {
				rec := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, "/api/v1/workspaces", bytes.NewBufferString(`{"root":"repo"}`))
				handler(rec, withUser(req, "internal-user-alice", "workspace:write"))
				return rec
			}
			first := create()
			require.Equal(t, http.StatusCreated, first.Code, first.Body.String())
			original := a.workspaces["workspace-1"]
			storedRoot := original.Root
			switch failure {
			case "error":
				runner.registerErr = errors.New("Runner unavailable")
			case "nil":
				runner.registerNil = true
			case "empty-root":
				runner.registerResponse = &runnerv1.RegisterWorkspaceResponse{Root: " "}
			case "changed-root":
				runner.registerResponse = &runnerv1.RegisterWorkspaceResponse{Root: "different-root"}
			case "stored-root-changed":
				storedRoot = "persisted-root"
				require.NoError(t, db.Model(&sqlite.WorkspaceRecord{}).Where("id = ?", original.ID).Update("canonical_root", storedRoot).Error)
			}
			failed := create()
			require.Equal(t, http.StatusBadGateway, failed.Code, failed.Body.String())
			require.Contains(t, failed.Body.String(), "runner_registration_failed")
			require.Equal(t, 2, runner.registers)
			require.Equal(t, original.ID, runner.registerReq.WorkspaceId)
			require.Equal(t, original, a.workspaces[original.ID])
			var stored sqlite.WorkspaceRecord
			require.NoError(t, db.First(&stored, "id = ?", original.ID).Error)
			require.Equal(t, storedRoot, stored.CanonicalRoot)
			require.Equal(t, original.IsGit, stored.IsGit)
			require.Equal(t, original.Dirty, stored.Dirty)
		})
	}
}

func TestCreateWorkspaceRejectsMissingRunnerRoot(t *testing.T) {
	for _, missing := range []string{"nil", "empty-root"} {
		t.Run(missing, func(t *testing.T) {
			runner := &routeRunner{registerNil: missing == "nil"}
			if missing == "empty-root" {
				runner.registerResponse = &runnerv1.RegisterWorkspaceResponse{}
			}
			a := NewAPI().WithRunnerClient(runner)
			handler := routeHandler(t, a.Routes(), http.MethodPost, "/api/v1/workspaces")
			rec := httptest.NewRecorder()
			handler(rec, httptest.NewRequest(http.MethodPost, "/api/v1/workspaces", bytes.NewBufferString(`{"root":"repo"}`)))
			require.Equal(t, http.StatusBadGateway, rec.Code, rec.Body.String())
			require.Empty(t, a.workspaces)
			require.Zero(t, a.nextID)
		})
	}
}

func TestAIModelWorkspaceReconcilesAfterRunnerRegistryReset(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "workspaces")
	require.NoError(t, os.MkdirAll(filepath.Join(root, "models", "example"), 0o700))
	db, err := sqlite.Open(filepath.Join(base, "council.db"))
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = pool.Close() })
	require.NoError(t, db.Create(&sqlite.WorkspaceRecord{ID: "model-workspace", RunnerPath: "models/example", Kind: wskind.ModelPrivate}).Error)
	runner := newWorkspaceReconcileRunner(t, root, filepath.Join(base, "runner-before.db"))
	a := NewPersistentAPI(db).WithRunnerClient(runner)
	adapter := &aiModelWorkspaceAdapter{a: a}
	for i := 0; i < 2; i++ {
		id, err := adapter.EnsureRunnerWorkspace(context.Background(), "model-workspace")
		require.NoError(t, err)
		require.Equal(t, "model-workspace", id)
	}
	require.Len(t, runner.requests, 2, "cached canonical metadata must not skip registration")
	var original sqlite.WorkspaceRecord
	require.NoError(t, db.First(&original, "id = ?", "model-workspace").Error)
	require.NotEmpty(t, original.CanonicalRoot)
	require.NoError(t, runner.service.Close())
	reset := newWorkspaceReconcileRunner(t, root, filepath.Join(base, "runner-after.db"))
	runner.service = reset.service
	_, err = runner.service.DescribeWorkspace(context.Background(), &runnerv1.DescribeWorkspaceRequest{WorkspaceId: original.ID})
	require.Equal(t, codes.NotFound, status.Code(err))
	id, err := adapter.EnsureRunnerWorkspace(context.Background(), original.ID)
	require.NoError(t, err)
	require.Equal(t, original.ID, id)
	registered, err := runner.service.DescribeWorkspace(context.Background(), &runnerv1.DescribeWorkspaceRequest{WorkspaceId: original.ID})
	require.NoError(t, err)
	require.Equal(t, original.CanonicalRoot, registered.Root)
	require.Len(t, runner.requests, 3)
}

func TestAIModelWorkspaceReconciliationRejectsInvalidRunnerRegistration(t *testing.T) {
	for _, failure := range []string{"error", "nil", "empty-root", "changed-root"} {
		t.Run(failure, func(t *testing.T) {
			db, err := sqlite.Open(filepath.Join(t.TempDir(), "council.db"))
			require.NoError(t, err)
			pool, err := db.DB()
			require.NoError(t, err)
			t.Cleanup(func() { _ = pool.Close() })
			require.NoError(t, db.Create(&sqlite.WorkspaceRecord{ID: "model-workspace", RunnerPath: "models/example", CanonicalRoot: "original-root", IsGit: true, Dirty: true, Kind: wskind.ModelPrivate}).Error)
			runner := &routeRunner{}
			switch failure {
			case "error":
				runner.registerErr = errors.New("Runner unavailable")
			case "nil":
				runner.registerNil = true
			case "empty-root":
				runner.registerResponse = &runnerv1.RegisterWorkspaceResponse{Root: " "}
			case "changed-root":
				runner.registerResponse = &runnerv1.RegisterWorkspaceResponse{Root: "different-root"}
			}
			a := NewPersistentAPI(db).WithRunnerClient(runner)
			original := a.workspaces["model-workspace"]
			id, err := (&aiModelWorkspaceAdapter{a: a}).EnsureRunnerWorkspace(context.Background(), original.ID)
			require.Error(t, err)
			require.Empty(t, id)
			require.Equal(t, 1, runner.registers)
			require.Equal(t, original.ID, runner.registerReq.WorkspaceId)
			require.Equal(t, original, a.workspaces[original.ID])
			var stored sqlite.WorkspaceRecord
			require.NoError(t, db.First(&stored, "id = ?", original.ID).Error)
			require.Equal(t, "original-root", stored.CanonicalRoot)
			require.True(t, stored.IsGit)
			require.True(t, stored.Dirty)
		})
	}
}
