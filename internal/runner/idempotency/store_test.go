package idempotency

import (
	"path/filepath"
	"testing"

	runnerv1 "github.com/aicouncil/aicouncil/internal/runner/rpc/generated"
	"github.com/aicouncil/aicouncil/internal/storage/sqlite"
	"github.com/stretchr/testify/require"
)

func TestRecoverInterruptedIsDurableAndPreservesCompleted(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "runner.db"))
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	defer pool.Close()
	store := NewWithDB(db)
	release, err := store.Begin("interrupted")
	require.NoError(t, err)
	release()
	store.Complete("complete", &runnerv1.ExecuteApprovedPlanResponse{RequestId: "complete", Status: "SUCCEEDED"})
	// Recovery is an explicit startup operation, never implicit in NewWithDB.
	for range 2 {
		require.NoError(t, store.RecoverInterrupted())
	}
	restarted := NewWithDB(db)
	got, ok := restarted.Get("interrupted")
	require.True(t, ok)
	require.Equal(t, "FAILED", got.Status)
	require.Equal(t, "runner_interrupted", got.ErrorCode)
	got, ok = restarted.Get("complete")
	require.True(t, ok)
	require.Equal(t, "SUCCEEDED", got.Status)
}

func TestCompleteDoesNotCacheResultWhenPersistenceFails(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "runner.db"))
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	store := NewWithDB(db)
	release, err := store.Begin("failed-save")
	require.NoError(t, err)
	defer release()
	require.NoError(t, pool.Close())
	require.Error(t, store.Complete("failed-save", &runnerv1.ExecuteApprovedPlanResponse{RequestId: "failed-save", Status: "SUCCEEDED"}))
	_, ok := store.Get("failed-save")
	require.False(t, ok, "unpersisted success must not be returned from memory")
}

func TestStoreRecoversCompletedResultAcrossProcesses(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "runner.db"))
	require.NoError(t, err)
	sqlDB, _ := db.DB()
	t.Cleanup(func() { _ = sqlDB.Close() })
	first := NewWithDB(db)
	response := &runnerv1.ExecuteApprovedPlanResponse{RequestId: "cross-process", Status: "SUCCEEDED"}
	release, err := first.Begin(response.RequestId)
	require.NoError(t, err)
	release()
	first.Complete(response.RequestId, response)
	second := NewWithDB(db)
	recovered, ok := second.Get(response.RequestId)
	require.True(t, ok)
	require.Equal(t, response.Status, recovered.Status)
}

func TestStoreClaimsRunningRequestAcrossProcesses(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "runner.db"))
	require.NoError(t, err)
	sqlDB, _ := db.DB()
	t.Cleanup(func() { _ = sqlDB.Close() })
	first := NewWithDB(db)
	release, err := first.Begin("running")
	require.NoError(t, err)
	defer release()
	second := NewWithDB(db)
	_, err = second.Begin("running")
	require.ErrorIs(t, err, ErrInProgress)
}
