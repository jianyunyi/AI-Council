package grpc

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/aicouncil/aicouncil/internal/council/schema"
	"github.com/aicouncil/aicouncil/internal/runner/files"
	"github.com/aicouncil/aicouncil/internal/runner/idempotency"
	"github.com/aicouncil/aicouncil/internal/runner/pathguard"
	runnerv1 "github.com/aicouncil/aicouncil/internal/runner/rpc/generated"
	"github.com/aicouncil/aicouncil/internal/storage/sqlite"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type waitingTransaction struct {
	inner   transaction
	started chan struct{}
	proceed chan struct{}
}

func (tx *waitingTransaction) Apply(ctx context.Context, patches []schema.Patch) ([]files.Snapshot, error) {
	close(tx.started)
	select {
	case <-tx.proceed:
		return tx.inner.Apply(ctx, patches)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (tx *waitingTransaction) Restore() error { return tx.inner.Restore() }

func TestSecondRunnerCannotRecoverAnActiveExecution(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(root, "ws"), 0o700))
	firstDB, err := sqlite.Open(filepath.Join(root, "runner.db"))
	require.NoError(t, err)
	firstPool, err := firstDB.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = firstPool.Close() })
	secondDB, err := sqlite.Open(filepath.Join(root, "runner.db"))
	require.NoError(t, err)
	secondPool, err := secondDB.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = secondPool.Close() })
	first, err := NewServiceWithDB(root, firstDB)
	require.NoError(t, err)
	t.Cleanup(func() { _ = first.Close() })
	_, err = first.RegisterWorkspace(context.Background(), &runnerv1.RegisterWorkspaceRequest{WorkspaceId: "ws", RelativePath: "ws"})
	require.NoError(t, err)
	signer := testApprovalSigner(t)
	first.WithSigner(signer).WithTrustedSingleUser(true)
	started, proceed := make(chan struct{}), make(chan struct{})
	var unblock sync.Once
	t.Cleanup(func() { unblock.Do(func() { close(proceed) }) })
	first.newTransaction = func(guard *pathguard.Guard) transaction {
		return &waitingTransaction{inner: files.NewTransaction(guard), started: started, proceed: proceed}
	}
	patch := schema.Patch{Path: "new.txt", UnifiedDiff: "@@ -0,0 +1 @@\n+created\n"}
	plan := schema.ExecutionPlan{Version: 1, Patches: []schema.Patch{patch}}
	request := &runnerv1.ExecuteApprovedPlanRequest{RequestId: "active", RunId: "run", WorkspaceId: "ws", PlanVersion: 1,
		Patches: []*runnerv1.ApprovedPatch{{Path: patch.Path, UnifiedDiff: patch.UnifiedDiff}}}
	signExecuteRequest(t, signer, request, plan)
	type outcome struct {
		response *runnerv1.ExecuteApprovedPlanResponse
		err      error
	}
	finished := make(chan outcome, 1)
	go func() {
		response, err := first.ExecuteApprovedPlan(context.Background(), request)
		finished <- outcome{response: response, err: err}
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("execution did not reach the claimed transaction")
	}
	_, err = NewServiceWithDB(root, secondDB)
	require.ErrorIs(t, err, ErrRunnerInstanceActive)
	var record sqlite.ExecutionRecord
	require.NoError(t, secondDB.First(&record, "request_id = ?", request.RequestId).Error)
	require.Equal(t, "running", record.Status)
	closed := make(chan error, 1)
	go func() { closed <- first.Close() }()
	select {
	case err := <-closed:
		t.Fatalf("Close released ownership during execution: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	_, err = NewServiceWithDB(root, secondDB)
	require.ErrorIs(t, err, ErrRunnerInstanceActive)
	unblock.Do(func() { close(proceed) })
	var result outcome
	select {
	case result = <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("execution did not finish after release")
	}
	require.NoError(t, result.err)
	require.Equal(t, "SUCCEEDED", result.response.Status)
	select {
	case err := <-closed:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not release ownership after execution finished")
	}
	_, err = first.ExecuteApprovedPlan(context.Background(), request)
	require.Equal(t, codes.Unavailable, status.Code(err), "closed instance must not run after releasing ownership")
	replacement, err := NewServiceWithDB(root, secondDB)
	require.NoError(t, err)
	t.Cleanup(func() { _ = replacement.Close() })
	saved, err := replacement.idem.GetApproved(request.RequestId, request.ApprovalHash)
	require.NoError(t, err)
	require.Equal(t, "SUCCEEDED", saved.Status)
}

func TestRunnerCrashReleasesLockAndRecoversUncertainExecution(t *testing.T) {
	if root := os.Getenv("AICOUNCIL_LOCK_CRASH_TEST_ROOT"); root != "" {
		db, err := sqlite.Open(filepath.Join(root, "runner.db"))
		if err != nil {
			os.Exit(10)
		}
		service, err := NewServiceWithDB(root, db)
		if err != nil {
			os.Exit(11)
		}
		if _, _, err := service.idem.Claim("uncertain", "signature", "nonce"); err != nil {
			os.Exit(12)
		}
		if err := os.WriteFile(filepath.Join(root, "possible-effect"), []byte("once"), 0o600); err != nil {
			os.Exit(13)
		}
		os.Exit(0) // Abrupt exit: no Close, no DB checkpoint and no deferred cleanup.
	}
	root := t.TempDir()
	binary, err := os.Executable()
	require.NoError(t, err)
	child := exec.Command(binary, "-test.run=^TestRunnerCrashReleasesLockAndRecoversUncertainExecution$")
	child.Env = append(os.Environ(), "AICOUNCIL_LOCK_CRASH_TEST_ROOT="+root)
	output, err := child.CombinedOutput()
	require.NoError(t, err, string(output))
	db, err := sqlite.Open(filepath.Join(root, "runner.db"))
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = pool.Close() })
	service, err := NewServiceWithDB(root, db)
	require.NoError(t, err)
	t.Cleanup(func() { _ = service.Close() })
	response, release, err := service.idem.Claim("uncertain", "signature", "nonce")
	require.NoError(t, err)
	require.Nil(t, release)
	require.Equal(t, "runner_interrupted", response.ErrorCode)
	_, _, err = service.idem.Claim("new-request", "new-signature", "nonce")
	require.ErrorIs(t, err, idempotency.ErrNonceUsed)
	data, err := os.ReadFile(filepath.Join(root, "possible-effect"))
	require.NoError(t, err)
	require.Equal(t, "once", string(data))
}
