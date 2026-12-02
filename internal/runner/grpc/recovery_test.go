package grpc

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aicouncil/aicouncil/internal/council/schema"
	runnerv1 "github.com/aicouncil/aicouncil/internal/runner/rpc/generated"
	"github.com/aicouncil/aicouncil/internal/storage/sqlite"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

func TestApprovedExecutionReloadNeverRepeatsSideEffects(t *testing.T) {
	for _, point := range []string{"completed", "claimed-before-effect", "effect-before-result"} {
		t.Run(point, func(t *testing.T) {
			root := t.TempDir()
			require.NoError(t, os.Mkdir(filepath.Join(root, "ws"), 0700))
			file := filepath.Join(root, "ws", "result.txt")
			require.NoError(t, os.WriteFile(file, []byte("old\n"), 0600))
			db, err := sqlite.Open(filepath.Join(root, "runner.db"))
			require.NoError(t, err)
			pool, _ := db.DB()
			t.Cleanup(func() { _ = pool.Close() })
			signer := testApprovalSigner(t)
			first, err := NewServiceWithDB(root, db)
			require.NoError(t, err)
			first.WithSigner(signer).WithTrustedSingleUser(true)
			_, err = first.RegisterWorkspace(context.Background(), &runnerv1.RegisterWorkspaceRequest{WorkspaceId: "ws", RelativePath: "ws"})
			require.NoError(t, err)
			h := sha256.Sum256([]byte("old\n"))
			patch := schema.Patch{Path: "result.txt", UnifiedDiff: "@@ -1 +1 @@\n-old\n+new\n", BeforeHash: hex.EncodeToString(h[:])}
			plan := schema.ExecutionPlan{Version: 1, Patches: []schema.Patch{patch}}
			req := &runnerv1.ExecuteApprovedPlanRequest{RequestId: "run:1", RunId: "run", WorkspaceId: "ws", PlanVersion: 1, Patches: []*runnerv1.ApprovedPatch{{Path: patch.Path, UnifiedDiff: patch.UnifiedDiff, BeforeHash: patch.BeforeHash}}}
			signExecuteRequest(t, signer, req, plan)
			if point == "completed" {
				result, err := first.ExecuteApprovedPlan(context.Background(), req)
				require.NoError(t, err)
				require.Equal(t, "SUCCEEDED", result.Status)
			} else {
				_, release, err := first.idem.Claim(req.RequestId, req.ApprovalHash, req.Nonce)
				require.NoError(t, err)
				release()
				if point == "effect-before-result" {
					require.NoError(t, os.WriteFile(file, []byte("new\n"), 0600))
				}
			}
			require.NoError(t, first.Close())
			reloaded, err := NewServiceWithDB(root, db)
			require.NoError(t, err)
			reloaded.WithSigner(signer).WithTrustedSingleUser(true)
			result, err := reloaded.ExecuteApprovedPlan(context.Background(), req)
			require.NoError(t, err)
			if point == "completed" {
				require.Equal(t, "SUCCEEDED", result.Status)
			} else {
				require.Equal(t, "FAILED", result.Status)
				require.Equal(t, "runner_interrupted", result.ErrorCode)
			}
			data, err := os.ReadFile(file)
			require.NoError(t, err)
			if point == "claimed-before-effect" {
				require.Equal(t, "old\n", string(data))
			} else {
				require.Equal(t, "new\n", string(data))
			}
			replay := proto.Clone(req).(*runnerv1.ExecuteApprovedPlanRequest)
			replay.RequestId = "replay"
			_, err = reloaded.ExecuteApprovedPlan(context.Background(), replay)
			require.Equal(t, codes.PermissionDenied, status.Code(err))
			altered := proto.Clone(req).(*runnerv1.ExecuteApprovedPlanRequest)
			altered.Patches[0].UnifiedDiff = "tampered"
			_, err = reloaded.ExecuteApprovedPlan(context.Background(), altered)
			require.Equal(t, codes.PermissionDenied, status.Code(err))
		})
	}
}

func TestExpiredApprovalCanOnlyRetrieveItsBoundResult(t *testing.T) {
	root := t.TempDir()
	svc := newRegisteredService(t, root, "ws").WithCommandExecutionEnabled(false)
	signer := testApprovalSigner(t)
	svc.WithSigner(signer)
	req := &runnerv1.ExecuteApprovedPlanRequest{RequestId: "saved", RunId: "run", WorkspaceId: "ws", PlanVersion: 1, ExpiresAt: time.Now().Add(-time.Minute).Unix(), Nonce: "old-nonce"}
	sig, err := signer.Sign(req.RunId, req.WorkspaceId, 1, schema.ExecutionPlan{Version: 1}, req.ExpiresAt, req.Nonce)
	require.NoError(t, err)
	req.ApprovalHash = sig
	_, release, err := svc.idem.Claim(req.RequestId, sig, req.Nonce)
	require.NoError(t, err)
	defer release()
	require.NoError(t, svc.idem.Complete(req.RequestId, &runnerv1.ExecuteApprovedPlanResponse{RequestId: req.RequestId, Status: "SUCCEEDED"}))
	saved, err := svc.ExecuteApprovedPlan(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, "SUCCEEDED", saved.Status)
	req.RequestId = "new-id"
	_, err = svc.ExecuteApprovedPlan(context.Background(), req)
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	var count int64
	require.NoError(t, svc.db.Model(&sqlite.ExecutionRecord{}).Where("request_id = ?", req.RequestId).Count(&count).Error)
	require.Zero(t, count)
}

func TestInvalidApprovalDoesNotPoisonStableRequestID(t *testing.T) {
	svc := newRegisteredService(t, t.TempDir(), "ws")
	signer := testApprovalSigner(t)
	svc.WithSigner(signer)
	req := &runnerv1.ExecuteApprovedPlanRequest{RequestId: "stable", RunId: "run", WorkspaceId: "ws", PlanVersion: 1}
	signExecuteRequest(t, signer, req, schema.ExecutionPlan{Version: 1})
	valid := req.ApprovalHash
	req.ApprovalHash = "invalid"
	_, err := svc.ExecuteApprovedPlan(context.Background(), req)
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	req.ApprovalHash = valid
	result, err := svc.ExecuteApprovedPlan(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, "SUCCEEDED", result.Status)
}
