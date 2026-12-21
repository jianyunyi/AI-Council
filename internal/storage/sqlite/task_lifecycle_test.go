package sqlite

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTaskLifecycleEventsRollbackWithCASMutation(t *testing.T) {
	for _, operation := range []string{"grant", "consume", "reject"} {
		t.Run(operation, func(t *testing.T) {
			db, err := Open(filepath.Join(t.TempDir(), "task.db"))
			require.NoError(t, err)
			pool, _ := db.DB()
			t.Cleanup(func() { _ = pool.Close() })
			task := TaskRecord{ID: "task", RowVersion: 4, State: "AWAITING_APPROVAL", PlanVersion: 1, ApprovalHash: "plan", ApprovalGranted: true, ApprovalNonce: "original"}
			require.NoError(t, db.Create(&task).Error)
			require.NoError(t, db.Create(&ApprovalRecord{ID: "original", RunID: "task", PlanVersion: 1, SnapshotHash: "plan", Decision: "approved"}).Error)
			require.NoError(t, db.Exec(`CREATE TRIGGER fail_task_event BEFORE INSERT ON event_records BEGIN SELECT RAISE(ABORT, 'event storage unavailable'); END`).Error)
			ctx := context.Background()
			switch operation {
			case "grant":
				err = NewApprovalRepository(db).GrantTaskApproval(ctx, ApprovalRecord{ID: "new", RunID: "task", PlanVersion: 1, SnapshotHash: "plan", Decision: "approved"}, "new-signature", 42, "new-nonce", task.RowVersion)
			case "consume":
				_, err = NewApprovalRepository(db).ConsumeAndMarkExecuting(ctx, "task", 1, "plan", task.RowVersion)
			case "reject":
				_, err = NewRejectionRepository(db).RejectAtomically(ctx, TaskRejectionRecord{ID: "rejection", TaskID: "task", RunID: "task"}, "CANCELLED", map[string]string{"reason": "no"}, task.RowVersion)
			}
			require.Error(t, err)
			var stored TaskRecord
			require.NoError(t, db.First(&stored, "id = ?", "task").Error)
			require.Equal(t, uint64(4), stored.RowVersion)
			require.Equal(t, "AWAITING_APPROVAL", stored.State)
			require.Equal(t, "original", stored.ApprovalNonce)
			var approvals []ApprovalRecord
			require.NoError(t, db.Find(&approvals).Error)
			require.Len(t, approvals, 1)
			require.Nil(t, approvals[0].InvalidatedAt)
			require.Nil(t, approvals[0].ConsumedAt)
			var count int64
			require.NoError(t, db.Model(&TaskRejectionRecord{}).Count(&count).Error)
			require.Zero(t, count)
		})
	}
}

func TestCouncilRepositoryCASUpdatesLegacyZeroAndReturnsVersion(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "legacy.db"))
	require.NoError(t, err)
	pool, _ := db.DB()
	t.Cleanup(func() { _ = pool.Close() })
	legacy := TaskRecord{ID: "legacy", State: "DRAFT"}
	require.NoError(t, db.Create(&legacy).Error)
	stale := legacy
	legacy.State = "CANCELLED"
	repo := NewCouncilRepository(db)
	require.NoError(t, repo.SaveTask(context.Background(), &legacy))
	require.Equal(t, uint64(1), legacy.RowVersion)
	stale.State = "SUCCEEDED"
	require.ErrorIs(t, repo.SaveTask(context.Background(), &stale), ErrTaskVersionConflict)
	require.Zero(t, stale.RowVersion)
}

func TestTaskRowVersionMigrationStartsLegacyAtZero(t *testing.T) {
	path := filepath.Join(t.TempDir(), "migration.db")
	db, err := Open(path)
	require.NoError(t, err)
	require.NoError(t, db.Create(&TaskRecord{ID: "legacy", State: "DRAFT"}).Error)
	require.NoError(t, db.Migrator().DropColumn(&TaskRecord{}, "RowVersion"))
	pool, _ := db.DB()
	require.NoError(t, pool.Close())
	db, err = Open(path)
	require.NoError(t, err)
	pool, _ = db.DB()
	t.Cleanup(func() { _ = pool.Close() })
	var legacy TaskRecord
	require.NoError(t, db.First(&legacy, "id = ?", "legacy").Error)
	require.Zero(t, legacy.RowVersion)
	require.NoError(t, UpdateTaskCAS(db, legacy.ID, legacy.RowVersion, map[string]any{"state": "CANCELLED"}))
	require.NoError(t, db.First(&legacy, "id = ?", "legacy").Error)
	require.Equal(t, uint64(1), legacy.RowVersion)
}
