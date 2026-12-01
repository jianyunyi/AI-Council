package council

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	artifactcore "github.com/aicouncil/aicouncil/internal/core/artifact"
	councilengine "github.com/aicouncil/aicouncil/internal/council"
	"github.com/aicouncil/aicouncil/internal/storage/sqlite"
	"github.com/stretchr/testify/require"
	"github.com/zeromicro/go-zero/rest/pathvar"
)

type snapshotBoundaryCouncil struct {
	routeCouncil
	snapshot  []byte
	onAnalyze func()
	eventHook councilengine.EventHook
}

type blockingStartCouncil struct {
	routeCouncil
	started chan struct{}
	release chan struct{}
}

func (c *blockingStartCouncil) Analyze(ctx context.Context, _ string) error {
	c.analyzed = true
	close(c.started)
	select {
	case <-c.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *snapshotBoundaryCouncil) Analyze(ctx context.Context, requirement string) error {
	c.analyzed = true
	if c.onAnalyze != nil {
		c.onAnalyze()
	}
	if c.eventHook != nil {
		c.eventHook("council.slot_skipped", map[string]any{"role": "proposer"})
	}
	return c.analyzeErr
}

func (c *snapshotBoundaryCouncil) SetEventHook(hook councilengine.EventHook) {
	c.eventHook = hook
}

func (c *snapshotBoundaryCouncil) CouncilSnapshot() []byte {
	return append([]byte(nil), c.snapshot...)
}

func TestVerificationArtifactRecoveryAfterVerifyingCommit(t *testing.T) {
	root := t.TempDir()
	db, err := sqlite.Open(filepath.Join(root, "council.db"))
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = pool.Close() })

	receipt, err := json.Marshal(map[string]any{"request_id": "task-1:1", "status": "SUCCEEDED"})
	require.NoError(t, err)
	// Persist the state/receipt pair as if the process stopped after VERIFYING
	// committed but before the artifact file and index were created.
	require.NoError(t, db.Create(&sqlite.TaskRecord{
		ID: "task-1", WorkspaceID: "ws", State: "VERIFYING", PlanVersion: 1,
		VerificationJSON: receipt,
	}).Error)
	api := NewPersistentAPI(db).WithArtifactRoot(filepath.Join(root, "artifacts"))
	registerWorkspace(api, "ws")
	artifactID := verificationArtifactIDFor("task-1", 1)
	getArtifact := routeHandler(t, api.Routes(), http.MethodGet, "/api/v1/tasks/:id/artifacts/:artifactId")
	get := func() *httptest.ResponseRecorder {
		req := pathvar.WithVars(httptest.NewRequest(http.MethodGet, "/api/v1/tasks/task-1/artifacts/"+artifactID, nil), map[string]string{"id": "task-1", "artifactId": artifactID})
		rec := httptest.NewRecorder()
		getArtifact(rec, req)
		return rec
	}
	require.Equal(t, http.StatusNotFound, get().Code, "verification artifact must not be visible before SUCCEEDED")

	// Simulate the crash window after artifact file/index persistence but before
	// the task's SUCCEEDED CAS. Both public and group-internal reads must remain
	// hidden until the durable task state commits.
	env, err := artifactcore.New("runner.verification", artifactID, "task-1", api.tasks["task-1"].Verification)
	require.NoError(t, err)
	require.NoError(t, api.artifactRepo.SaveOwned(context.Background(), "", "task-1", env))
	require.Equal(t, http.StatusNotFound, get().Code, "an indexed artifact must remain hidden while VERIFYING")
	bridge := artifactBridge{api: api}
	listed, err := bridge.ListTaskArtifacts(context.Background(), "task-1")
	require.NoError(t, err)
	require.Empty(t, listed, "group copy-up must not list a verification artifact before SUCCEEDED")
	_, err = bridge.Open(context.Background(), artifactID)
	require.Error(t, err, "group copy-up must not open a verification artifact before SUCCEEDED")

	require.NoError(t, db.Model(&sqlite.TaskRecord{}).Where("id = ?", "task-1").Update("state", "CANCELLED").Error)
	require.Equal(t, http.StatusNotFound, get().Code, "a cancelled task must not expose its verification artifact")
	listed, err = bridge.ListTaskArtifacts(context.Background(), "task-1")
	require.NoError(t, err)
	require.Empty(t, listed)
	_, err = bridge.Open(context.Background(), artifactID)
	require.Error(t, err)
	require.NoError(t, db.Model(&sqlite.TaskRecord{}).Where("id = ?", "task-1").Update("state", "VERIFYING").Error)

	completed, fail := api.executeTaskCore(context.Background(), "task-1", nil)
	require.Nil(t, fail)
	require.Equal(t, "SUCCEEDED", completed.State)
	require.Equal(t, http.StatusOK, get().Code, "recovery should create the artifact and then publish it")
	listed, err = bridge.ListTaskArtifacts(context.Background(), "task-1")
	require.NoError(t, err)
	require.Len(t, listed, 1, "group copy-up may list the artifact after SUCCEEDED commits")
	opened, err := bridge.Open(context.Background(), artifactID)
	require.NoError(t, err)
	require.NoError(t, opened.Close())
	var stored sqlite.ArtifactRecord
	require.NoError(t, db.First(&stored, "id = ?", artifactID).Error)
	require.Equal(t, "task-1", stored.RunID)
}

func TestCouncilSnapshotIsNotWrittenWhenAnalyzingCASLoses(t *testing.T) {
	first, second, db := casAPIs(t, &sqlite.TaskRecord{State: "DRAFT", PlanVersion: 1})
	council := &snapshotBoundaryCouncil{snapshot: []byte(`{"provider":"resolved"}`)}
	first.council = council
	first.councilRoles = sqlite.NewCouncilRolesRepository(db)
	first.runnerClient = &routeRunner{}
	second.mu.Lock()
	winner := second.taskForMutation("task-1")
	require.NoError(t, second.transitionTask(winner, "FAILED"))
	second.mu.Unlock()
	start := routeHandler(t, first.Routes(), http.MethodPost, "/api/v1/tasks/:id/start")
	req := pathvar.WithVars(httptest.NewRequest(http.MethodPost, "/api/v1/tasks/task-1/start", nil), map[string]string{"id": "task-1"})
	rec := httptest.NewRecorder()
	start(rec, req)
	require.Equal(t, http.StatusConflict, rec.Code)
	require.False(t, council.analyzed, "the losing instance must not call Analyze after its claim loses CAS")
	require.False(t, council.deliberated)
	var runs int64
	require.NoError(t, db.Model(&sqlite.RunRecord{}).Count(&runs).Error)
	require.Zero(t, runs, "a losing task CAS must not publish the resolved-config snapshot")
	events, err := first.eventRepo.After(context.Background(), "task-1", 0, 10)
	require.NoError(t, err)
	require.Len(t, events, 1, "only the winning state transition event should be visible")
}

func TestConcurrentPersistentCouncilStartOnlyWinnerAnalyzes(t *testing.T) {
	first, second, db := casAPIs(t, &sqlite.TaskRecord{State: "DRAFT", PlanVersion: 1})
	winner := &blockingStartCouncil{started: make(chan struct{}), release: make(chan struct{})}
	loser := &routeCouncil{}
	first.council, first.runnerClient = winner, &routeRunner{}
	second.council, second.runnerClient = loser, &routeRunner{}
	firstStart := routeHandler(t, first.Routes(), http.MethodPost, "/api/v1/tasks/:id/start")
	secondStart := routeHandler(t, second.Routes(), http.MethodPost, "/api/v1/tasks/:id/start")
	firstDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		req := pathvar.WithVars(httptest.NewRequest(http.MethodPost, "/api/v1/tasks/task-1/start", nil), map[string]string{"id": "task-1"})
		firstStart(rec, req)
		firstDone <- rec
	}()
	select {
	case <-winner.started:
	case <-time.After(3 * time.Second):
		t.Fatal("the winning instance did not enter Analyze")
	}

	loserRec := httptest.NewRecorder()
	loserReq := pathvar.WithVars(httptest.NewRequest(http.MethodPost, "/api/v1/tasks/task-1/start", nil), map[string]string{"id": "task-1"})
	secondStart(loserRec, loserReq)
	require.Equal(t, http.StatusConflict, loserRec.Code)
	require.False(t, loser.analyzed, "a stale second instance must not perform duplicate model work")
	require.Equal(t, "ANALYZING", casRow(t, db).State)

	close(winner.release)
	select {
	case rec := <-firstDone:
		require.Equal(t, http.StatusOK, rec.Code)
	case <-time.After(3 * time.Second):
		t.Fatal("the winning start request did not complete")
	}
	require.True(t, winner.analyzed)
	require.True(t, winner.deliberated)
	require.Equal(t, "AWAITING_APPROVAL", casRow(t, db).State)
}

func TestCouncilAnalyzeFailureMarksClaimFailed(t *testing.T) {
	first, _, db := casAPIs(t, &sqlite.TaskRecord{State: "DRAFT", PlanVersion: 1})
	council := &routeCouncil{analyzeErr: errors.New("provider unavailable")}
	first.council, first.runnerClient = council, &routeRunner{}
	start := routeHandler(t, first.Routes(), http.MethodPost, "/api/v1/tasks/:id/start")
	req := pathvar.WithVars(httptest.NewRequest(http.MethodPost, "/api/v1/tasks/task-1/start", nil), map[string]string{"id": "task-1"})
	rec := httptest.NewRecorder()
	start(rec, req)
	require.Equal(t, http.StatusBadGateway, rec.Code)
	require.Equal(t, "FAILED", casRow(t, db).State, "Analyze failure must not strand a retryable-looking ANALYZING row")
	require.True(t, council.analyzed)
	require.False(t, council.deliberated)
	events, err := first.eventRepo.After(context.Background(), "task-1", 0, 10)
	require.NoError(t, err)
	require.Len(t, events, 2, "claim and terminal failure must both be durable lifecycle events")
}

func TestCouncilAnalyzeCancellationMarksClaimFailed(t *testing.T) {
	first, _, db := casAPIs(t, &sqlite.TaskRecord{State: "DRAFT", PlanVersion: 1})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	council := &snapshotBoundaryCouncil{routeCouncil: routeCouncil{analyzeErr: context.Canceled}, onAnalyze: cancel}
	first.council, first.runnerClient = council, &routeRunner{}
	start := routeHandler(t, first.Routes(), http.MethodPost, "/api/v1/tasks/:id/start")
	req := httptest.NewRequest(http.MethodPost, "/api/v1/tasks/task-1/start", nil).WithContext(ctx)
	req = pathvar.WithVars(req, map[string]string{"id": "task-1"})
	rec := httptest.NewRecorder()
	start(rec, req)
	require.Equal(t, http.StatusBadGateway, rec.Code)
	require.Equal(t, "FAILED", casRow(t, db).State, "request cancellation must not strand an active claim")
}

func TestConcurrentCancellationWinsCouncilAnalyzeFailure(t *testing.T) {
	first, second, db := casAPIs(t, &sqlite.TaskRecord{State: "DRAFT", PlanVersion: 1})
	council := &snapshotBoundaryCouncil{routeCouncil: routeCouncil{analyzeErr: context.Canceled}}
	council.onAnalyze = func() {
		second.mu.Lock()
		second.refreshTask("task-1")
		second.mu.Unlock()
		_, fail := second.cancelTaskCore("task-1", nil)
		require.Nil(t, fail)
	}
	first.council, first.runnerClient = council, &routeRunner{}
	start := routeHandler(t, first.Routes(), http.MethodPost, "/api/v1/tasks/:id/start")
	req := pathvar.WithVars(httptest.NewRequest(http.MethodPost, "/api/v1/tasks/task-1/start", nil), map[string]string{"id": "task-1"})
	rec := httptest.NewRecorder()
	start(rec, req)
	require.Equal(t, http.StatusConflict, rec.Code)
	require.Equal(t, "CANCELLED", casRow(t, db).State, "Analyze failure must not overwrite a concurrent cancellation")
}

func TestCouncilClaimIsNotAutomaticallyReplayedAfterRestart(t *testing.T) {
	first, _, db := casAPIs(t, &sqlite.TaskRecord{State: "DRAFT", PlanVersion: 1})
	first.mu.Lock()
	claimed := first.taskForMutation("task-1")
	require.NoError(t, first.transitionTask(claimed, "ANALYZING"))
	first.mu.Unlock()

	// A fresh API cache represents process restart after the durable claim but
	// before the Council result was committed. Retrying could double-bill.
	restarted := NewPersistentAPI(db)
	council := &routeCouncil{}
	restarted.council, restarted.runnerClient = council, &routeRunner{}
	start := routeHandler(t, restarted.Routes(), http.MethodPost, "/api/v1/tasks/:id/start")
	req := pathvar.WithVars(httptest.NewRequest(http.MethodPost, "/api/v1/tasks/task-1/start", nil), map[string]string{"id": "task-1"})
	rec := httptest.NewRecorder()
	start(rec, req)
	require.Equal(t, http.StatusConflict, rec.Code)
	require.False(t, council.analyzed)
	require.Equal(t, "ANALYZING", casRow(t, db).State, "startup must not guess whether a provider call already happened")
}

func TestCouncilSnapshotAndAnalyzingEventRollbackTogether(t *testing.T) {
	first, _, db := casAPIs(t, &sqlite.TaskRecord{State: "DRAFT", PlanVersion: 1})
	council := &snapshotBoundaryCouncil{snapshot: []byte(`{"provider":"resolved"}`)}
	first.council = council
	first.councilRoles = sqlite.NewCouncilRolesRepository(db)
	first.runnerClient = &routeRunner{}
	require.NoError(t, db.Exec(`CREATE TRIGGER reject_run_snapshot BEFORE INSERT ON run_records BEGIN SELECT RAISE(ABORT, 'snapshot write rejected'); END`).Error)
	start := routeHandler(t, first.Routes(), http.MethodPost, "/api/v1/tasks/:id/start")
	req := pathvar.WithVars(httptest.NewRequest(http.MethodPost, "/api/v1/tasks/task-1/start", nil), map[string]string{"id": "task-1"})
	rec := httptest.NewRecorder()
	start(rec, req)
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	require.False(t, council.analyzed, "provider calls must not run after snapshot claim persistence fails")
	require.False(t, council.deliberated, "downstream Council stages must not run after snapshot persistence fails")
	row := casRow(t, db)
	require.Equal(t, "DRAFT", row.State)
	require.Equal(t, uint64(1), row.RowVersion)
	var runs int64
	require.NoError(t, db.Model(&sqlite.RunRecord{}).Count(&runs).Error)
	require.Zero(t, runs)
	events, err := first.eventRepo.After(context.Background(), "task-1", 0, 10)
	require.NoError(t, err)
	require.Empty(t, events, "task state, lifecycle event, and snapshot must roll back together")
}
