package sqlite

import (
	"context"
	"github.com/stretchr/testify/require"
	"path/filepath"
	"testing"
)

func TestEventRepositorySequencesAndResumes(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "db.sqlite"))
	require.NoError(t, err)
	sqlDB, _ := db.DB()
	t.Cleanup(func() { _ = sqlDB.Close() })
	r := NewEventRepository(db)
	ctx := context.Background()
	e1, err := r.Append(ctx, "run-1", "task.created", map[string]string{"x": "1"})
	require.NoError(t, err)
	e2, err := r.Append(ctx, "run-1", "state.changed", map[string]string{"state": "ANALYZING"})
	require.NoError(t, err)
	require.Equal(t, int64(1), e1.Sequence)
	require.Equal(t, int64(2), e2.Sequence)
	events, err := r.After(ctx, "run-1", 1, 10)
	require.NoError(t, err)
	require.Len(t, events, 1)
	require.Equal(t, int64(2), events[0].Sequence)
}
func TestApprovalRepositoryInvalidatesPriorApproval(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "db.sqlite"))
	require.NoError(t, err)
	sqlDB, _ := db.DB()
	t.Cleanup(func() { _ = sqlDB.Close() })
	r := NewApprovalRepository(db)
	ctx := context.Background()
	require.NoError(t, r.Save(ctx, ApprovalRecord{ID: "a1", RunID: "run-1", PlanVersion: 1, SnapshotHash: "hash", Decision: "approved", Actor: "user"}))
	got, err := r.Current(ctx, "run-1", 1)
	require.NoError(t, err)
	require.Equal(t, "hash", got.SnapshotHash)
	require.NoError(t, r.Invalidate(ctx, "run-1"))
	_, err = r.Current(ctx, "run-1", 1)
	require.Error(t, err)
}

func TestApprovalRepositoryConsumesMatchingApprovalOnlyOnce(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "db.sqlite"))
	require.NoError(t, err)
	sqlDB, _ := db.DB()
	t.Cleanup(func() { _ = sqlDB.Close() })
	r := NewApprovalRepository(db)
	ctx := context.Background()
	require.NoError(t, r.Save(ctx, ApprovalRecord{ID: "a1", RunID: "run-1", PlanVersion: 1, SnapshotHash: "hash", Decision: "approved", Actor: "user"}))

	consumed, err := r.Consume(ctx, "run-1", 1, "hash")
	require.NoError(t, err)
	require.True(t, consumed)
	consumed, err = r.Consume(ctx, "run-1", 1, "hash")
	require.NoError(t, err)
	require.False(t, consumed)
}

func TestApprovalRepositoryConsumeAndMarkExecutingRollsBackWhenTaskIsNoLongerAwaitingApproval(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "state.sqlite"))
	require.NoError(t, err)
	sqlDB, _ := db.DB()
	t.Cleanup(func() { _ = sqlDB.Close() })
	r := NewApprovalRepository(db)
	ctx := context.Background()
	require.NoError(t, db.Create(&TaskRecord{ID: "run-1", State: "DRAFT", PlanVersion: 1, ApprovalHash: "hash", ApprovalGranted: true}).Error)
	require.NoError(t, r.Save(ctx, ApprovalRecord{ID: "a1", RunID: "run-1", PlanVersion: 1, SnapshotHash: "hash", Decision: "approved", Actor: "user"}))

	started, err := r.ConsumeAndMarkExecuting(ctx, "run-1", 1, "hash", 0)

	require.NoError(t, err)
	require.False(t, started)
	consumed, err := r.Consume(ctx, "run-1", 1, "hash")
	require.NoError(t, err)
	require.True(t, consumed)
}

func TestApprovalGrantPersistsCredentialsAtomically(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "state.sqlite"))
	require.NoError(t, err)
	pool, _ := db.DB()
	t.Cleanup(func() { _ = pool.Close() })
	repo := NewApprovalRepository(db)
	require.NoError(t, db.Create(&TaskRecord{ID: "run", State: "AWAITING_APPROVAL", PlanVersion: 1, ApprovalHash: "plan"}).Error)
	record := ApprovalRecord{ID: "first", RunID: "run", PlanVersion: 1, SnapshotHash: "plan", Decision: "approved"}
	require.NoError(t, repo.GrantTaskApproval(context.Background(), record, "signature", 1234, "nonce", 0))
	var task TaskRecord
	require.NoError(t, db.First(&task, "id = ?", "run").Error)
	require.True(t, task.ApprovalGranted)
	require.Equal(t, "signature", task.ApprovalSignature)
	require.EqualValues(t, 1234, task.ApprovalExpiresAt)
	require.Equal(t, "nonce", task.ApprovalNonce)
	record.ID = "stale"
	record.PlanVersion = 2
	require.Error(t, repo.GrantTaskApproval(context.Background(), record, "other", 9999, "other", task.RowVersion))
	var first ApprovalRecord
	require.NoError(t, db.First(&first, "id = ?", "first").Error)
	require.Nil(t, first.InvalidatedAt)
	var count int64
	require.NoError(t, db.Model(&ApprovalRecord{}).Where("id = ?", "stale").Count(&count).Error)
	require.Zero(t, count)
}
