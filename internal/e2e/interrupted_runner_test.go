package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/aicouncil/aicouncil/internal/approval"
	"github.com/aicouncil/aicouncil/internal/council/schema"
	runnergrpc "github.com/aicouncil/aicouncil/internal/runner/grpc"
	"github.com/aicouncil/aicouncil/internal/runner/idempotency"
	runnerv1 "github.com/aicouncil/aicouncil/internal/runner/rpc/generated"
	"github.com/aicouncil/aicouncil/internal/storage/sqlite"
	transport "github.com/aicouncil/aicouncil/internal/transport/council"
	"github.com/stretchr/testify/require"
)

func TestInterruptedRunnerResultConvergesCouncilWithoutReplayingPatch(t *testing.T) {
	t.Run("workspace present", func(t *testing.T) { checkInterruptedRunner(t, false) })
	t.Run("workspace moved", func(t *testing.T) { checkInterruptedRunner(t, true) })
}

func checkInterruptedRunner(t *testing.T, moveWorkspace bool) {
	root := t.TempDir()
	workspace := filepath.Join(root, "repo")
	require.NoError(t, os.Mkdir(workspace, 0o700))
	message := filepath.Join(workspace, "message.txt")
	require.NoError(t, os.WriteFile(message, []byte("original\n"), 0o600))
	dbPath := filepath.Join(t.TempDir(), "runner.db")
	owner, err := idempotency.AcquireOwner(dbPath)
	require.NoError(t, err)
	defer owner.Close()
	db, err := sqlite.Open(dbPath)
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	defer pool.Close()
	before, err := runnergrpc.NewServiceWithDB(root, db)
	require.NoError(t, err)
	_, err = before.RegisterWorkspace(context.Background(), &runnerv1.RegisterWorkspaceRequest{WorkspaceId: "ws", RelativePath: "repo"})
	require.NoError(t, err)
	release, err := idempotency.NewWithDB(db).Begin("interrupted-task:1")
	require.NoError(t, err)
	release()
	require.NoError(t, idempotency.NewWithDB(db).RecoverInterrupted())
	restarted, err := runnergrpc.NewServiceWithDB(root, db)
	require.NoError(t, err)
	connection, stopRunner := startProductionRunner(t, restarted, "recovery-test")
	defer stopRunner()
	councilDB, err := sqlite.Open(filepath.Join(t.TempDir(), "council.db"))
	require.NoError(t, err)
	councilPool, err := councilDB.DB()
	require.NoError(t, err)
	defer councilPool.Close()
	plan := schema.ExecutionPlan{Version: 1, Patches: []schema.Patch{{Path: "message.txt", UnifiedDiff: "@@ -1 +1 @@\n-original\n+replayed\n"}}}
	hash, err := approval.Hash("interrupted-task", "ws", plan)
	require.NoError(t, err)
	planJSON, err := json.Marshal(plan)
	require.NoError(t, err)
	require.NoError(t, councilDB.Create(&sqlite.WorkspaceRecord{ID: "ws", CanonicalRoot: "repo"}).Error)
	if moveWorkspace {
		moved := filepath.Join(root, "repo-moved")
		require.NoError(t, os.Rename(workspace, moved))
		message = filepath.Join(moved, "message.txt")
	}
	require.NoError(t, councilDB.Create(&sqlite.TaskRecord{ID: "interrupted-task", WorkspaceID: "ws", State: "EXECUTING", PlanVersion: 1, PlanJSON: planJSON, ApprovalHash: hash}).Error)
	api := transport.NewPersistentAPI(councilDB).WithRunnerClient(runnerv1.NewWorkspaceRunnerClient(connection))
	result := e2eCall(t, api, http.MethodPost, "/api/v1/tasks/interrupted-task/execute", "", "interrupted-task")
	require.Equal(t, http.StatusConflict, result.Code, result.Body.String())
	require.Contains(t, result.Body.String(), "runner_interrupted")
	require.Equal(t, "original\n", string(mustReadFile(t, message)))
	readback := e2eCall(t, transport.NewPersistentAPI(councilDB), http.MethodGet, "/api/v1/tasks/interrupted-task", "", "interrupted-task")
	require.Equal(t, "FAILED", e2eData(t, readback)["state"])
	request := productionExecutionRequest("interrupted-task", "ws", hash, plan)
	client := runnerv1.NewWorkspaceRunnerClient(connection)
	for range 2 {
		response, err := client.ExecuteApprovedPlan(context.Background(), request)
		require.NoError(t, err)
		require.Equal(t, "FAILED", response.Status)
		require.Equal(t, "runner_interrupted", response.ErrorCode)
		require.Empty(t, response.Steps)
		require.Equal(t, "original\n", string(mustReadFile(t, message)))
	}
}
