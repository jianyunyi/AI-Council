package council

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/aicouncil/aicouncil/internal/council/schema"
	runnergrpc "github.com/aicouncil/aicouncil/internal/runner/grpc"
	runnerv1 "github.com/aicouncil/aicouncil/internal/runner/rpc/generated"
	"github.com/aicouncil/aicouncil/internal/storage/sqlite"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
)

// Calls the real Runner in-process; loss simulates an uncertain transport outcome.
type recoveryRunner struct {
	service  *runnergrpc.Service
	loss     string
	requests []*runnerv1.ExecuteApprovedPlanRequest
}

func (r *recoveryRunner) ExecuteApprovedPlan(ctx context.Context, req *runnerv1.ExecuteApprovedPlanRequest, _ ...grpc.CallOption) (*runnerv1.ExecuteApprovedPlanResponse, error) {
	r.requests = append(r.requests, req)
	if r.loss == "before-receive" {
		return nil, errors.New("connection lost before Runner received request")
	}
	result, err := r.service.ExecuteApprovedPlan(ctx, req)
	if r.loss == "after-finish" && err == nil {
		return nil, errors.New("Runner response lost")
	}
	return result, err
}

func TestCouncilReloadRecoversExactApprovedExecution(t *testing.T) {
	for _, point := range []string{"approved", "consumed-before-send", "before-receive", "after-finish"} {
		t.Run(point, func(t *testing.T) {
			root := t.TempDir()
			workspaceRoot := filepath.Join(root, "workspaces")
			require.NoError(t, os.MkdirAll(filepath.Join(workspaceRoot, "ws"), 0700))
			file := filepath.Join(workspaceRoot, "ws", "result.txt")
			require.NoError(t, os.WriteFile(file, []byte("old\n"), 0600))
			councilDB, err := sqlite.Open(filepath.Join(root, "council.db"))
			require.NoError(t, err)
			pool, _ := councilDB.DB()
			t.Cleanup(func() { _ = pool.Close() })
			runnerDB, err := sqlite.Open(filepath.Join(root, "runner.db"))
			require.NoError(t, err)
			runnerPool, _ := runnerDB.DB()
			t.Cleanup(func() { _ = runnerPool.Close() })
			signer := testApprovalSigner(t)
			service, err := runnergrpc.NewServiceWithDB(workspaceRoot, runnerDB)
			require.NoError(t, err)
			service.WithSigner(signer).WithTrustedSingleUser(true)
			_, err = service.RegisterWorkspace(context.Background(), &runnerv1.RegisterWorkspaceRequest{WorkspaceId: "ws", RelativePath: "ws"})
			require.NoError(t, err)
			client := &recoveryRunner{service: service}
			api := NewPersistentAPI(councilDB).WithApprovalSigner(signer).WithRunnerClient(client).WithArtifactRoot(filepath.Join(root, "artifacts"))
			registerWorkspace(api, "ws")
			hash := sha256.Sum256([]byte("old\n"))
			plan := schema.ExecutionPlan{Version: 1, Patches: []schema.Patch{{Path: "result.txt", UnifiedDiff: "@@ -1 +1 @@\n-old\n+new\n", BeforeHash: hex.EncodeToString(hash[:])}}}
			rawPlan, err := json.Marshal(plan)
			require.NoError(t, err)
			api.tasks["run"] = &task{ID: "run", State: "AWAITING_APPROVAL", WorkspaceID: "ws", PlanVersion: 1, ApprovalHash: "immutable-ui-hash", Plan: plan}
			require.NoError(t, councilDB.Create(&sqlite.TaskRecord{ID: "run", State: "AWAITING_APPROVAL", WorkspaceID: "ws", PlanVersion: 1, ApprovalHash: "immutable-ui-hash", PlanJSON: rawPlan}).Error)
			approved, _, fail := api.approveTaskCore(context.Background(), "run", 1, "immutable-ui-hash", "alice", nil)
			require.Nil(t, fail)
			signature, expiry, nonce := approved.ApprovalSignature, approved.ApprovalExpiresAt, approved.ApprovalNonce
			require.NotEmpty(t, signature)
			require.NotEmpty(t, nonce)
			if point == "consumed-before-send" {
				consumed, err := api.approvalRepo.ConsumeAndMarkExecuting(context.Background(), "run", 1, "immutable-ui-hash", api.tasks["run"].RowVersion)
				require.NoError(t, err)
				require.True(t, consumed)
			} else if point == "before-receive" || point == "after-finish" {
				client.loss = point
				_, fail = api.executeTaskCore(context.Background(), "run", nil)
				require.NotNil(t, fail)
				require.Equal(t, "runner_unavailable", fail.Code)
			}
			reloaded := NewPersistentAPI(councilDB).WithApprovalSigner(signer).WithRunnerClient(client).WithArtifactRoot(filepath.Join(root, "artifacts"))
			require.Equal(t, signature, reloaded.tasks["run"].ApprovalSignature)
			require.Equal(t, expiry, reloaded.tasks["run"].ApprovalExpiresAt)
			require.Equal(t, nonce, reloaded.tasks["run"].ApprovalNonce)
			client.loss = ""
			completed, fail := reloaded.executeTaskCore(context.Background(), "run", nil)
			require.Nil(t, fail)
			require.Equal(t, "SUCCEEDED", completed.State)
			for _, req := range client.requests {
				require.Equal(t, "run:1", req.RequestId)
				require.Equal(t, signature, req.ApprovalHash)
				require.Equal(t, expiry, req.ExpiresAt)
				require.Equal(t, nonce, req.Nonce)
			}
			data, err := os.ReadFile(file)
			require.NoError(t, err)
			require.Equal(t, "new\n", string(data))
			var executions, nonces int64
			require.NoError(t, runnerDB.Model(&sqlite.ExecutionRecord{}).Count(&executions).Error)
			require.EqualValues(t, 1, executions)
			require.NoError(t, runnerDB.Model(&sqlite.ApprovalNonceRecord{}).Count(&nonces).Error)
			require.EqualValues(t, 1, nonces)
			var approval sqlite.ApprovalRecord
			require.NoError(t, councilDB.First(&approval, "run_id = ?", "run").Error)
			require.NotNil(t, approval.ConsumedAt)
			// The signature and one-time nonce remain internal API fields.
			encoded, err := json.Marshal(completed)
			require.NoError(t, err)
			require.NotContains(t, string(encoded), signature)
			require.NotContains(t, string(encoded), nonce)
		})
	}
}

func TestCouncilReloadFinalizesPersistedVerificationWithoutRunner(t *testing.T) {
	for _, receipt := range []string{"matching", "wrong-request", "missing", "failed"} {
		t.Run(receipt, func(t *testing.T) {
			db, err := sqlite.Open(filepath.Join(t.TempDir(), "council.db"))
			require.NoError(t, err)
			pool, _ := db.DB()
			t.Cleanup(func() { _ = pool.Close() })
			verification := &runnerv1.ExecuteApprovedPlanResponse{RequestId: "run:1", Status: "SUCCEEDED"}
			if receipt == "wrong-request" {
				verification.RequestId = "other:1"
			}
			if receipt == "missing" {
				verification = nil
			}
			if receipt == "failed" {
				verification.Status = "FAILED"
			}
			raw, err := json.Marshal(verification)
			require.NoError(t, err)
			require.NoError(t, db.Create(&sqlite.TaskRecord{ID: "run", State: "VERIFYING", PlanVersion: 1, ApprovalGranted: true, VerificationJSON: raw}).Error)
			api := NewPersistentAPI(db) // No Runner client: this path must be entirely local.
			result, fail := api.executeTaskCore(context.Background(), "run", nil)
			var stored sqlite.TaskRecord
			require.NoError(t, db.First(&stored, "id = ?", "run").Error)
			if receipt == "matching" {
				require.Nil(t, fail)
				require.Equal(t, "SUCCEEDED", result.State)
				require.Equal(t, "SUCCEEDED", stored.State)
			} else {
				require.Nil(t, result)
				require.NotNil(t, fail)
				require.Equal(t, "execution_recovery_required", fail.Code)
				require.Equal(t, "VERIFYING", stored.State)
			}
		})
	}
}
