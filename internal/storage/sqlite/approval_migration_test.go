package sqlite

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestApprovalRecoveryColumnsMigrateExistingDatabaseWithoutInventingCredentials(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.sqlite")
	db, err := Open(path)
	require.NoError(t, err)
	require.NoError(t, db.Create(&TaskRecord{ID: "legacy-task", State: "EXECUTING", ApprovalGranted: true, PlanVersion: 1, ApprovalHash: "plan"}).Error)
	require.NoError(t, db.Create(&ExecutionRecord{RequestID: "legacy-task:1", Status: "running", ResponseJSON: []byte("{}")}).Error)
	for _, field := range []string{"ApprovalSignature", "ApprovalExpiresAt", "ApprovalNonce"} {
		require.NoError(t, db.Migrator().DropColumn(&TaskRecord{}, field))
	}
	require.NoError(t, db.Migrator().DropColumn(&ExecutionRecord{}, "RequestSignature"))
	pool, _ := db.DB()
	require.NoError(t, pool.Close())
	migrated, err := Open(path)
	require.NoError(t, err)
	pool, _ = migrated.DB()
	t.Cleanup(func() { _ = pool.Close() })
	var task TaskRecord
	require.NoError(t, migrated.First(&task, "id = ?", "legacy-task").Error)
	require.Equal(t, "EXECUTING", task.State)
	require.True(t, task.ApprovalGranted)
	require.Equal(t, "plan", task.ApprovalHash)
	require.Empty(t, task.ApprovalSignature)
	require.Empty(t, task.ApprovalNonce)
	require.Zero(t, task.ApprovalExpiresAt)
	var execution ExecutionRecord
	require.NoError(t, migrated.First(&execution, "request_id = ?", "legacy-task:1").Error)
	require.Equal(t, "running", execution.Status)
	require.Empty(t, execution.RequestSignature)
}
