package council

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aicouncil/aicouncil/internal/council/schema"
	runnerv1 "github.com/aicouncil/aicouncil/internal/runner/rpc/generated"
	storage "github.com/aicouncil/aicouncil/internal/storage/sqlite"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"gorm.io/gorm"
)

// These are independent pools and API caches. The production singleton lock is
// deliberately unchanged; this exercises the database's stale-write boundary.
func casAPIs(t *testing.T, record *storage.TaskRecord) (*API, *API, *gorm.DB) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "council.db")
	db, err := storage.Open(path)
	require.NoError(t, err)
	pool, _ := db.DB()
	t.Cleanup(func() { _ = pool.Close() })
	require.NoError(t, db.Create(&storage.WorkspaceRecord{ID: "ws", Kind: "standard"}).Error)
	if record != nil {
		record.ID, record.WorkspaceID = "task-1", "ws"
		record.RowVersion = 1
		require.NoError(t, db.Create(record).Error)
	}
	otherDB, err := storage.Open(path)
	require.NoError(t, err)
	otherPool, _ := otherDB.DB()
	t.Cleanup(func() { _ = otherPool.Close() })
	first := NewPersistentAPI(db).WithApprovalSigner(testApprovalSigner(t)).WithArtifactRoot(filepath.Join(dir, "artifacts"))
	second := NewPersistentAPI(otherDB).WithApprovalSigner(testApprovalSigner(t)).WithArtifactRoot(filepath.Join(dir, "artifacts"))
	return first, second, db
}

func casRow(t *testing.T, db *gorm.DB) storage.TaskRecord {
	t.Helper()
	var row storage.TaskRecord
	require.NoError(t, db.First(&row, "id = ?", "task-1").Error)
	return row
}

func TestTaskCASStalePlanAndCancelRefreshWinner(t *testing.T) {
	first, second, db := casAPIs(t, &storage.TaskRecord{State: "DRAFT", PlanVersion: 1})
	stale := cloneTask(second.tasks["task-1"])
	winner := cloneTask(first.tasks["task-1"])
	winner.PlanVersion = 2
	winner.Plan = schema.ExecutionPlan{Version: 2, Acceptance: []string{"winning plan"}}
	require.NoError(t, first.transitionTask(winner, "ANALYZING"))
	_, fail := second.cancelTaskCore("task-1", nil)
	require.NotNil(t, fail)
	require.Equal(t, http.StatusConflict, fail.Status)
	require.Equal(t, "task_version_conflict", fail.Code)
	require.Equal(t, uint64(2), second.tasks["task-1"].RowVersion)
	require.Equal(t, "ANALYZING", second.tasks["task-1"].State)
	stale.PlanVersion = 3
	require.ErrorIs(t, second.transitionTask(stale, "AWAITING_APPROVAL"), storage.ErrTaskVersionConflict)
	row := casRow(t, db)
	require.Equal(t, uint64(2), row.RowVersion)
	require.Equal(t, 2, row.PlanVersion)
	require.Contains(t, string(row.PlanJSON), "winning plan")
	events, err := first.eventRepo.After(context.Background(), row.ID, 0, 100)
	require.NoError(t, err)
	require.Len(t, events, 1, "failed CAS must not append a lifecycle event")
	// The refreshed cache is useful on a subsequent explicit operation.
	cancelled, fail := second.cancelTaskCore("task-1", nil)
	require.Nil(t, fail)
	require.Equal(t, uint64(3), cancelled.RowVersion)
}

func TestTaskCASCreationNeverOverwritesCollidingID(t *testing.T) {
	for _, pushdown := range []bool{false, true} {
		t.Run(map[bool]string{false: "direct", true: "pushdown"}[pushdown], func(t *testing.T) {
			first, second, db := casAPIs(t, nil)
			if pushdown {
				_, created, err := first.createTaskWithPlan(context.Background(), "ws", "", "winner", []string{"ok"}, schema.ExecutionPlan{Version: 1}, "first", "")
				require.NoError(t, err)
				require.True(t, created)
				_, _, err = second.createTaskWithPlan(context.Background(), "ws", "", "stale", []string{"ok"}, schema.ExecutionPlan{Version: 1}, "second", "")
				require.Error(t, err)
			} else {
				create := func(api *API, requirement string) int {
					rec := httptest.NewRecorder()
					api.createTask(rec, httptest.NewRequest(http.MethodPost, "/api/v1/tasks", strings.NewReader(`{"workspace_id":"ws","requirement":"`+requirement+`","acceptance":["ok"]}`)))
					return rec.Code
				}
				require.Equal(t, http.StatusCreated, create(first, "winner"))
				require.Equal(t, http.StatusInternalServerError, create(second, "stale"))
			}
			row := casRow(t, db)
			require.Equal(t, "winner", row.Requirement)
			require.Equal(t, uint64(1), row.RowVersion)
			events, err := first.eventRepo.After(context.Background(), row.ID, 0, 100)
			require.NoError(t, err)
			require.Len(t, events, 1)
		})
	}
}

func TestTaskCASApprovalGrantRollsBackStaleCredentialsAndEvent(t *testing.T) {
	first, second, db := casAPIs(t, &storage.TaskRecord{State: "AWAITING_APPROVAL", PlanVersion: 1, ApprovalHash: "plan"})
	approved, approvalID, fail := first.approveTaskCore(context.Background(), "task-1", 1, "plan", "winner", nil)
	require.Nil(t, fail)
	require.Equal(t, uint64(2), approved.RowVersion)
	_, _, fail = second.approveTaskCore(context.Background(), "task-1", 1, "plan", "stale", nil)
	require.NotNil(t, fail)
	require.Equal(t, "task_version_conflict", fail.Code)
	require.Equal(t, approved.ApprovalNonce, second.tasks["task-1"].ApprovalNonce)
	row := casRow(t, db)
	require.Equal(t, approved.ApprovalSignature, row.ApprovalSignature)
	require.Equal(t, uint64(2), row.RowVersion)
	var approvals []storage.ApprovalRecord
	require.NoError(t, db.Find(&approvals).Error)
	require.Len(t, approvals, 1)
	require.Equal(t, approvalID, approvals[0].ID)
	require.Nil(t, approvals[0].InvalidatedAt)
	events, err := first.eventRepo.After(context.Background(), row.ID, 0, 100)
	require.NoError(t, err)
	require.Len(t, events, 1)
}

func TestTaskCASConsumeDoesNotLoseApprovalOrCallRunner(t *testing.T) {
	first, second, db := casAPIs(t, &storage.TaskRecord{State: "AWAITING_APPROVAL", PlanVersion: 1, ApprovalHash: "plan", ApprovalGranted: true})
	require.NoError(t, first.approvalRepo.Save(context.Background(), storage.ApprovalRecord{ID: "approval", RunID: "task-1", PlanVersion: 1, SnapshotHash: "plan", Decision: "approved"}))
	winner := cloneTask(first.tasks["task-1"])
	require.NoError(t, first.persistTask(winner))
	runner := &routeRunner{}
	second.WithRunnerClient(runner)
	_, fail := second.executeTaskCore(context.Background(), "task-1", nil)
	require.NotNil(t, fail)
	require.Equal(t, "task_version_conflict", fail.Code)
	require.Zero(t, runner.calls)
	var approval storage.ApprovalRecord
	require.NoError(t, db.First(&approval, "id = ?", "approval").Error)
	require.Nil(t, approval.ConsumedAt)
	require.Equal(t, uint64(2), casRow(t, db).RowVersion)
	completed, fail := second.executeTaskCore(context.Background(), "task-1", nil)
	require.Nil(t, fail)
	require.Equal(t, "SUCCEEDED", completed.State)
	require.Equal(t, uint64(5), completed.RowVersion)
}

func TestTaskCASRejectionRollsBackAllDependentRows(t *testing.T) {
	first, second, db := casAPIs(t, &storage.TaskRecord{State: "AWAITING_APPROVAL", PlanVersion: 1, ApprovalHash: "plan"})
	approved, _, fail := first.approveTaskCore(context.Background(), "task-1", 1, "plan", "winner", nil)
	require.Nil(t, fail)
	rec := callReject(t, second, "task-1", `{"reason":"stale","plan_version":1}`)
	require.Equal(t, http.StatusConflict, rec.Code)
	var count int64
	require.NoError(t, db.Model(&storage.TaskRejectionRecord{}).Count(&count).Error)
	require.Zero(t, count)
	active, err := first.approvalRepo.Current(context.Background(), "task-1", 1)
	require.NoError(t, err)
	require.Nil(t, active.InvalidatedAt)
	require.Equal(t, uint64(2), casRow(t, db).RowVersion)
	require.Equal(t, approved.ApprovalNonce, second.tasks["task-1"].ApprovalNonce)
	events, err := first.eventRepo.After(context.Background(), "task-1", 0, 100)
	require.NoError(t, err)
	require.Len(t, events, 1)
	// A fresh rejection clears persisted credentials and advances the token.
	rec = callReject(t, second, "task-1", `{"reason":"fresh","plan_version":1}`)
	require.Equal(t, http.StatusOK, rec.Code)
	row := casRow(t, db)
	require.Equal(t, uint64(3), row.RowVersion)
	require.Empty(t, row.ApprovalNonce)
	require.Empty(t, row.ApprovalSignature)
}

type casCallbackRunner struct{ callback func() }

func (r casCallbackRunner) ExecuteApprovedPlan(_ context.Context, req *runnerv1.ExecuteApprovedPlanRequest, _ ...grpc.CallOption) (*runnerv1.ExecuteApprovedPlanResponse, error) {
	r.callback()
	return &runnerv1.ExecuteApprovedPlanResponse{RequestId: req.RequestId, Status: "SUCCEEDED"}, nil
}

func TestTaskCASExecutionReceiptAndRestartResumeCannotOverwriteWinner(t *testing.T) {
	first, second, db := casAPIs(t, &storage.TaskRecord{State: "EXECUTING", PlanVersion: 1})
	runnerCalls := 0
	first.WithRunnerClient(casCallbackRunner{callback: func() {
		runnerCalls++
		second.mu.Lock()
		defer second.mu.Unlock()
		second.refreshTask("task-1")
		newer := cloneTask(second.tasks["task-1"])
		require.NoError(t, second.transitionTask(newer, "FAILED"))
	}})
	_, fail := first.executeTaskCore(context.Background(), "task-1", nil)
	require.NotNil(t, fail)
	require.Equal(t, "task_version_conflict", fail.Code)
	require.Equal(t, 1, runnerCalls)
	require.Equal(t, "FAILED", casRow(t, db).State)
	require.Equal(t, "FAILED", first.tasks["task-1"].State)
	var artifactCount int64
	require.NoError(t, db.Model(&storage.ArtifactRecord{}).Count(&artifactCount).Error)
	require.Zero(t, artifactCount, "a losing VERIFYING CAS must not publish a verification artifact")
	// A separately loaded EXECUTING snapshot must CAS before resending.
	stale := taskFromRecord(storage.TaskRecord{ID: "task-1", WorkspaceID: "ws", State: "EXECUTING", PlanVersion: 1, RowVersion: 1})
	first.tasks["task-1"] = stale
	_, fail = first.executeTaskCore(context.Background(), "task-1", nil)
	require.NotNil(t, fail)
	require.Equal(t, "task_version_conflict", fail.Code)
	require.Equal(t, 1, runnerCalls)
}

func TestTaskCASVerificationFinalizationCannotOverwriteWinner(t *testing.T) {
	raw, err := json.Marshal(&runnerv1.ExecuteApprovedPlanResponse{RequestId: "task-1:1", Status: "SUCCEEDED"})
	require.NoError(t, err)
	first, second, db := casAPIs(t, &storage.TaskRecord{State: "VERIFYING", PlanVersion: 1, VerificationJSON: raw})
	_, fail := first.cancelTaskCore("task-1", nil)
	require.Nil(t, fail)
	_, fail = second.executeTaskCore(context.Background(), "task-1", nil)
	require.NotNil(t, fail)
	require.Equal(t, "task_version_conflict", fail.Code)
	require.Equal(t, "CANCELLED", second.tasks["task-1"].State)
	require.Equal(t, "CANCELLED", casRow(t, db).State)
}
