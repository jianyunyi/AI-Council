package backup

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aicouncil/aicouncil/internal/runner/idempotency"
	"github.com/aicouncil/aicouncil/internal/security/providerkeys"
	"github.com/aicouncil/aicouncil/internal/storage/sqlite"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func liveWALDatabase(t *testing.T, path string) *gorm.DB {
	t.Helper()
	db, err := sqlite.Open(path)
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = pool.Close() })
	pool.SetMaxOpenConns(1)
	_, err = pool.Exec("PRAGMA wal_autocheckpoint = 0")
	require.NoError(t, err)
	_, err = pool.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
	require.NoError(t, err)
	return db
}

func requireWALOnlyRows(t *testing.T, path, table string) {
	t.Helper()
	info, err := os.Stat(path + "-wal")
	require.NoError(t, err)
	require.Greater(t, info.Size(), int64(32), "fixture must retain committed WAL frames")
	// Reproduce the old DB-only copy: none of the post-checkpoint fixture rows
	// should be present without the original WAL.
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	copyPath := path + ".db-only"
	require.NoError(t, os.WriteFile(copyPath, raw, 0600))
	db, err := openSQLite(copyPath)
	require.NoError(t, err)
	defer db.Close()
	var count int
	require.NoError(t, db.QueryRow("SELECT COUNT(*) FROM "+table).Scan(&count))
	require.Zero(t, count, "fixture must expose committed data lost by a DB-only copy")
}

func TestOnlineWALArchiveRestoresRecoveryStateAndProviderCredentials(t *testing.T) {
	root := t.TempDir()
	ctx := context.Background()
	councilPath := filepath.Join(root, "council.db")
	runnerPath := filepath.Join(root, "runner.db")
	council := liveWALDatabase(t, councilPath)
	runner := liveWALDatabase(t, runnerPath)
	now := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	approval := sqlite.ApprovalRecord{ID: "approval-recovery", RunID: "run-recovery", PlanVersion: 3, SnapshotHash: "approved-plan-hash", Decision: "approved", Actor: "owner", CreatedAt: now, ConsumedAt: &now}
	task := sqlite.TaskRecord{ID: approval.RunID, OwnerUserID: "owner", WorkspaceID: "workspace-recovery", State: "EXECUTING", PlanVersion: approval.PlanVersion, ApprovalHash: approval.SnapshotHash, ApprovalGranted: true, ApprovalSignature: "signed-approval", ApprovalExpiresAt: now.Add(time.Hour).Unix(), ApprovalNonce: "nonce-recovery"}
	workspace := sqlite.WorkspaceRecord{ID: task.WorkspaceID, OwnerUserID: "owner", CanonicalRoot: "/workspace/project", RunnerPath: "project", RunnerID: task.WorkspaceID, Kind: "standard"}
	for _, record := range []any{&approval, &task, &workspace} {
		require.NoError(t, council.Create(record).Error)
	}
	// This key represents PROVIDER_KEY_ENCRYPTION_KEY, which is maintained
	// outside the archive and is independent of AICOUNCIL_BACKUP_KEY.
	providerKey := bytes.Repeat([]byte{0x22}, 32)
	credentials, err := providerkeys.New(council, providerKey)
	require.NoError(t, err)
	profile, err := credentials.Create(ctx, "owner", "openai", "model-recovery", "provider-secret-recovery")
	require.NoError(t, err)
	var encryptedProfile sqlite.ProviderProfileRecord
	require.NoError(t, council.First(&encryptedProfile, "id = ?", profile.ID).Error)
	require.NotContains(t, string(encryptedProfile.APIKeyCiphertext), "provider-secret-recovery")
	model := sqlite.AIModelRecord{ID: "model-recovery", ProviderProfileID: profile.ID, Model: "model-recovery", Handle: "recovery", DisplayName: "Recovery model", DefaultParamsJSON: []byte(`{"temperature":0.2}`), Status: "active", CreatedBy: "owner"}
	require.NoError(t, council.Create(&model).Error)
	execution := sqlite.ExecutionRecord{RequestID: "request-recovery", RequestSignature: task.ApprovalSignature, Status: "complete", ResponseJSON: []byte(`{"requestId":"request-recovery","status":"SUCCEEDED"}`), CreatedAt: now, UpdatedAt: now}
	nonce := sqlite.ApprovalNonceRecord{Nonce: task.ApprovalNonce, ConsumedAt: now}
	registration := sqlite.RunnerWorkspaceRecord{WorkspaceID: workspace.ID, CanonicalRoot: workspace.CanonicalRoot, CreatedAt: now}
	for _, record := range []any{&execution, &nonce, &registration} {
		require.NoError(t, runner.Create(record).Error)
	}
	requireWALOnlyRows(t, councilPath, "approval_records")
	requireWALOnlyRows(t, runnerPath, "execution_records")

	// Follow the Compose flow: snapshot beside Runner's live DB/WAL, then
	// transfer just the self-contained snapshot into Council's data directory.
	runnerSnapshot := filepath.Join(root, "runner-snapshot.db")
	require.NoError(t, Snapshot(runnerPath, runnerSnapshot))
	transferredSnapshot := filepath.Join(root, "transferred", "runner.db")
	require.NoError(t, os.Mkdir(filepath.Dir(transferredSnapshot), 0700))
	data, err := os.ReadFile(runnerSnapshot)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(transferredSnapshot, data, 0600))
	artifacts := filepath.Join(root, "artifacts")
	require.NoError(t, os.Mkdir(artifacts, 0700))
	require.NoError(t, os.WriteFile(filepath.Join(artifacts, "result.json"), []byte(`{"ok":true}`), 0600))
	archiveKey := bytes.Repeat([]byte{0x11}, 32)
	archive := filepath.Join(root, "online.aicb")
	require.NoError(t, CreateWithRunner(councilPath, transferredSnapshot, artifacts, archive, archiveKey))
	destination := filepath.Join(root, "restored")
	require.NoError(t, Restore(archive, destination, archiveKey))

	restoredCouncil, err := sqlite.Open(filepath.Join(destination, "council.db"))
	require.NoError(t, err)
	pool, err := restoredCouncil.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = pool.Close() })
	var restoredApproval sqlite.ApprovalRecord
	require.NoError(t, restoredCouncil.First(&restoredApproval, "id = ?", approval.ID).Error)
	require.Equal(t, approval.SnapshotHash, restoredApproval.SnapshotHash)
	require.Equal(t, approval.PlanVersion, restoredApproval.PlanVersion)
	require.NotNil(t, restoredApproval.ConsumedAt)
	consumedAgain, err := sqlite.NewApprovalRepository(restoredCouncil).Consume(ctx, approval.RunID, approval.PlanVersion, approval.SnapshotHash)
	require.NoError(t, err)
	require.False(t, consumedAgain, "recovery must not reactivate consumed approval")
	var restoredTask sqlite.TaskRecord
	require.NoError(t, restoredCouncil.First(&restoredTask, "id = ?", task.ID).Error)
	require.Equal(t, task.State, restoredTask.State)
	require.Equal(t, task.ApprovalSignature, restoredTask.ApprovalSignature)
	require.Equal(t, task.ApprovalExpiresAt, restoredTask.ApprovalExpiresAt)
	require.Equal(t, task.ApprovalNonce, restoredTask.ApprovalNonce)
	var restoredWorkspace sqlite.WorkspaceRecord
	require.NoError(t, restoredCouncil.First(&restoredWorkspace, "id = ?", workspace.ID).Error)
	require.Equal(t, workspace, restoredWorkspace)
	var restoredProfile sqlite.ProviderProfileRecord
	require.NoError(t, restoredCouncil.First(&restoredProfile, "id = ?", profile.ID).Error)
	require.Equal(t, encryptedProfile.APIKeyCiphertext, restoredProfile.APIKeyCiphertext)
	var restoredModel sqlite.AIModelRecord
	require.NoError(t, restoredCouncil.First(&restoredModel, "id = ?", model.ID).Error)
	require.Equal(t, model.ProviderProfileID, restoredModel.ProviderProfileID)
	require.Equal(t, model.Model, restoredModel.Model)
	require.Equal(t, model.Handle, restoredModel.Handle)
	require.Equal(t, model.DefaultParamsJSON, restoredModel.DefaultParamsJSON)
	restoredCredentials, err := providerkeys.New(restoredCouncil, providerKey)
	require.NoError(t, err)
	secret, err := restoredCredentials.Secret(ctx, "owner", profile.ID)
	require.NoError(t, err)
	require.Equal(t, "provider-secret-recovery", secret)
	wrongCredentials, err := providerkeys.New(restoredCouncil, archiveKey)
	require.NoError(t, err)
	_, err = wrongCredentials.Secret(ctx, "owner", profile.ID)
	require.ErrorIs(t, err, providerkeys.ErrCorruptSecret)

	restoredRunner, err := sqlite.Open(filepath.Join(destination, "runner.db"))
	require.NoError(t, err)
	runnerPool, err := restoredRunner.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = runnerPool.Close() })
	var restoredExecution sqlite.ExecutionRecord
	require.NoError(t, restoredRunner.First(&restoredExecution, "request_id = ?", execution.RequestID).Error)
	require.Equal(t, execution.RequestSignature, restoredExecution.RequestSignature)
	require.Equal(t, execution.Status, restoredExecution.Status)
	require.Equal(t, execution.ResponseJSON, restoredExecution.ResponseJSON)
	var restoredNonce sqlite.ApprovalNonceRecord
	require.NoError(t, restoredRunner.First(&restoredNonce, "nonce = ?", nonce.Nonce).Error)
	require.True(t, nonce.ConsumedAt.Equal(restoredNonce.ConsumedAt))
	var restoredRegistration sqlite.RunnerWorkspaceRecord
	require.NoError(t, restoredRunner.First(&restoredRegistration, "workspace_id = ?", registration.WorkspaceID).Error)
	require.Equal(t, registration.CanonicalRoot, restoredRegistration.CanonicalRoot)
	idempotencyStore := idempotency.NewWithDB(restoredRunner)
	saved, err := idempotencyStore.GetApproved(execution.RequestID, execution.RequestSignature)
	require.NoError(t, err)
	require.NotNil(t, saved)
	require.Equal(t, "SUCCEEDED", saved.Status)
	_, release, err := idempotencyStore.Claim("replayed-new-request", execution.RequestSignature, nonce.Nonce)
	require.ErrorIs(t, err, idempotency.ErrNonceUsed)
	require.Nil(t, release, "restored nonce must prevent a fresh execution claim")
	artifact, err := os.ReadFile(filepath.Join(destination, "artifacts", "result.json"))
	require.NoError(t, err)
	require.Equal(t, `{"ok":true}`, string(artifact))
}

func TestSnapshotRejectsMissingDatabaseAndExistingOutputAndCleansFailure(t *testing.T) {
	root := t.TempDir()
	output := filepath.Join(root, "snapshot.db")
	require.Error(t, Snapshot(filepath.Join(root, "missing.db"), output))
	require.NoFileExists(t, output)
	source := filepath.Join(root, "source.db")
	_ = liveWALDatabase(t, source)
	require.NoError(t, os.WriteFile(output, []byte("keep"), 0600))
	require.Error(t, Snapshot(source, output))
	before, err := os.ReadFile(output)
	require.NoError(t, err)
	require.Equal(t, "keep", string(before))
	require.NoError(t, os.Remove(output))
	invalid := filepath.Join(root, "invalid.db")
	require.NoError(t, os.WriteFile(invalid, []byte("invalid sqlite bytes"), 0600))
	require.Error(t, Snapshot(invalid, output))
	require.NoFileExists(t, output)
	leftovers, err := filepath.Glob(filepath.Join(root, ".aicouncil-snapshot-*"))
	require.NoError(t, err)
	require.Empty(t, leftovers)
}
