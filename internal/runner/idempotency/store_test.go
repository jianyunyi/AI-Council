package idempotency

import (
	"path/filepath"
	"testing"

	runnerv1 "github.com/aicouncil/aicouncil/internal/runner/rpc/generated"
	"github.com/aicouncil/aicouncil/internal/storage/sqlite"
	"github.com/stretchr/testify/require"
)

func TestStoreRecoversCompletedResultAcrossProcesses(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "runner.db"))
	require.NoError(t, err)
	sqlDB, _ := db.DB()
	t.Cleanup(func() { _ = sqlDB.Close() })
	first := NewWithDB(db)
	response := &runnerv1.ExecuteApprovedPlanResponse{RequestId: "cross-process", Status: "SUCCEEDED"}
	saved, release, err := first.Claim(response.RequestId, "signature", "nonce")
	require.Nil(t, saved)
	require.NoError(t, err)
	release()
	require.NoError(t, first.Complete(response.RequestId, response))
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
	_, release, err := first.Claim("running", "signature", "nonce")
	require.NoError(t, err)
	defer release()
	second := NewWithDB(db)
	_, _, err = second.Claim("running", "signature", "nonce")
	require.ErrorIs(t, err, ErrInProgress)
}

// A running row left by a crashed process is recovered to a terminal
// runner_interrupted failure, so the key no longer blocks as InProgress.
func TestRecoverInterruptedMarksRunningAsFailed(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "runner.db"))
	require.NoError(t, err)
	sqlDB, _ := db.DB()
	t.Cleanup(func() { _ = sqlDB.Close() })
	require.NoError(t, db.Create(&sqlite.ExecutionRecord{RequestID: "stuck", RequestSignature: "signature", Status: "running", ResponseJSON: []byte("{}")}).Error)

	store := NewWithDB(db)
	require.NoError(t, store.RecoverInterrupted())

	got, ok := store.Get("stuck")
	require.True(t, ok)
	require.Equal(t, "FAILED", got.Status)
	require.Equal(t, "runner_interrupted", got.ErrorCode)
	// The same claim returns the terminal result and cannot execute again.
	saved, release, err := NewWithDB(db).Claim("stuck", "signature", "nonce")
	require.NoError(t, err)
	require.Nil(t, release)
	require.Equal(t, "runner_interrupted", saved.ErrorCode)
}

func TestClaimReservesRequestAndNonceAtomically(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "runner.db"))
	require.NoError(t, err)
	pool, _ := db.DB()
	t.Cleanup(func() { _ = pool.Close() })
	store := NewWithDB(db)
	_, release, err := store.Claim("first", "sig-first", "once")
	require.NoError(t, err)
	defer release()
	_, _, err = store.Claim("second", "sig-second", "once")
	require.ErrorIs(t, err, ErrNonceUsed)
	var count int64
	require.NoError(t, db.Model(&sqlite.ExecutionRecord{}).Where("request_id = ?", "second").Count(&count).Error)
	require.Zero(t, count)
	require.NoError(t, store.Complete("first", &runnerv1.ExecuteApprovedPlanResponse{RequestId: "first", Status: "SUCCEEDED"}))
	saved, releaseAgain, err := NewWithDB(db).Claim("first", "sig-first", "once")
	require.NoError(t, err)
	require.Nil(t, releaseAgain)
	require.Equal(t, "SUCCEEDED", saved.Status)
	_, _, err = store.Claim("first", "another-valid-signature", "new-nonce")
	require.ErrorIs(t, err, ErrRequestMismatch)
}

func TestLegacyExecutionCannotBeClaimedWithNewApproval(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "runner.db"))
	require.NoError(t, err)
	pool, _ := db.DB()
	t.Cleanup(func() { _ = pool.Close() })
	require.NoError(t, db.Create(&sqlite.ExecutionRecord{RequestID: "legacy", Status: "complete", ResponseJSON: []byte(`{"requestId":"legacy","status":"SUCCEEDED"}`)}).Error)
	_, _, err = NewWithDB(db).Claim("legacy", "new-signature", "new-nonce")
	require.ErrorIs(t, err, ErrRequestMismatch)
}
