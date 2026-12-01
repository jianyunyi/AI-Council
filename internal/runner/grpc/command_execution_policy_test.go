package grpc

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/aicouncil/aicouncil/internal/council/schema"
	runnerv1 "github.com/aicouncil/aicouncil/internal/runner/rpc/generated"
	"github.com/aicouncil/aicouncil/internal/storage/sqlite"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestExecuteApprovedPlanSharedModeFailsClosed(t *testing.T) {
	constructors := []struct {
		name string
		new  func(*testing.T, string) *Service
	}{
		{"memory", func(t *testing.T, root string) *Service {
			svc, err := NewService(root)
			require.NoError(t, err)
			return svc
		}},
		{"persistent", func(t *testing.T, root string) *Service {
			db, err := sqlite.Open(filepath.Join(root, "runner.db"))
			require.NoError(t, err)
			pool, err := db.DB()
			require.NoError(t, err)
			t.Cleanup(func() { _ = pool.Close() })
			svc, err := NewServiceWithDB(root, db)
			require.NoError(t, err)
			return svc
		}},
	}
	for _, constructor := range constructors {
		t.Run(constructor.name, func(t *testing.T) {
			for _, allowCommands := range []bool{false, true} {
				name := map[bool]string{false: "default", true: "generic-command-opt-in"}[allowCommands]
				t.Run(name, func(t *testing.T) {
					for _, kind := range []string{"command", "verification", "both", "patch-only", "command-only", "verification-only"} {
						t.Run(kind, func(t *testing.T) {
							root := t.TempDir()
							svc := constructor.new(t, root)
							t.Cleanup(func() { require.NoError(t, svc.Close()) })
							svc.WithCommandExecutionEnabled(allowCommands)
							req, path := commandPolicyRequest(t, svc, root, kind)
							response, err := svc.ExecuteApprovedPlan(context.Background(), req)
							require.Equal(t, codes.FailedPrecondition, status.Code(err))
							require.Contains(t, status.Convert(err).Message(), "shared mode")
							require.Nil(t, response)
							got, err := os.ReadFile(path)
							require.NoError(t, err)
							require.Equal(t, "old\n", string(got), "shared mode must not apply patches")
							_, saved := svc.idem.Get(req.RequestId)
							require.False(t, saved, "denied command plans must not claim an execution")
							var nonces int64
							require.NoError(t, svc.db.Model(&sqlite.ApprovalNonceRecord{}).Where("nonce = ?", req.Nonce).Count(&nonces).Error)
							require.Zero(t, nonces, "denied command plans must not consume approval")
						})
					}
				})
			}
		})
	}
}

func TestExecuteApprovedPlanSharedDenialPrecedesWorkspaceResolution(t *testing.T) {
	svc, err := NewService(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, svc.Close()) })
	signer := testApprovalSigner(t)
	svc.WithSigner(signer).WithCommandExecutionEnabled(true)
	patch := schema.Patch{Path: "../unsafe", UnifiedDiff: "unsafe"}
	req := &runnerv1.ExecuteApprovedPlanRequest{
		RequestId: "unresolved", RunId: "run", WorkspaceId: "not-registered", PlanVersion: 1,
		Patches: []*runnerv1.ApprovedPatch{{Path: patch.Path, UnifiedDiff: patch.UnifiedDiff}},
	}
	signExecuteRequest(t, signer, req, schema.ExecutionPlan{Version: 1, Patches: []schema.Patch{patch}})
	response, err := svc.ExecuteApprovedPlan(context.Background(), req)
	require.Equal(t, codes.FailedPrecondition, status.Code(err), "must deny before returning workspace-not-found or resolving a patch path")
	require.Nil(t, response)
	var nonces, executions int64
	require.NoError(t, svc.db.Model(&sqlite.ApprovalNonceRecord{}).Count(&nonces).Error)
	require.NoError(t, svc.db.Model(&sqlite.ExecutionRecord{}).Count(&executions).Error)
	require.Zero(t, nonces)
	require.Zero(t, executions)
}

func TestExecuteApprovedPlanTrustedSingleUserCommandPolicyDefaults(t *testing.T) {
	for _, kind := range []string{"command", "verification", "both", "patch-only", "command-only", "verification-only"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			svc, err := NewService(root)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, svc.Close()) })
			svc.WithTrustedSingleUser(true)
			req, path := commandPolicyRequest(t, svc, root, kind)
			response, err := svc.ExecuteApprovedPlan(context.Background(), req)
			require.NoError(t, err)
			got, err := os.ReadFile(path)
			require.NoError(t, err)
			if kind == "patch-only" {
				require.Equal(t, "SUCCEEDED", response.Status)
				require.Equal(t, "new\n", string(got))
				return
			}
			require.Equal(t, "FAILED", response.Status)
			require.Equal(t, "command_execution_disabled", response.ErrorCode)
			require.Empty(t, response.Steps)
			require.Equal(t, "old\n", string(got))
			_, saved := svc.idem.Get(req.RequestId)
			require.False(t, saved)
			var nonces int64
			require.NoError(t, svc.db.Model(&sqlite.ApprovalNonceRecord{}).Where("nonce = ?", req.Nonce).Count(&nonces).Error)
			require.Zero(t, nonces)
		})
	}
}

func TestExecuteApprovedPlanCommandExecutionPolicyExplicitOptInAndCachedRetry(t *testing.T) {
	root := t.TempDir()
	svc, err := NewService(root)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, svc.Close()) })
	svc.WithTrustedSingleUser(true)
	req, path := commandPolicyRequest(t, svc, root, "both")
	denied, err := svc.ExecuteApprovedPlan(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, "command_execution_disabled", denied.ErrorCode)

	// The same signed approval is still available after policy denial. The
	// operator also explicitly enables command execution for this trusted Runner.
	svc.WithCommandExecutionEnabled(true)
	response, err := svc.ExecuteApprovedPlan(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, "SUCCEEDED", response.Status)
	require.Len(t, response.Steps, 2)
	require.Equal(t, "command", response.Steps[0].Kind)
	require.Equal(t, "verification", response.Steps[1].Kind)
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "new\n", string(got))

	// Closing the gate must prevent new execution while allowing retrieval of
	// the authenticated, already-completed result without applying the patch again.
	svc.WithTrustedSingleUser(false).WithCommandExecutionEnabled(false)
	retry, err := svc.ExecuteApprovedPlan(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, response, retry)
	req.Patches[0].UnifiedDiff = "tampered"
	_, err = svc.ExecuteApprovedPlan(context.Background(), req)
	require.Equal(t, codes.PermissionDenied, status.Code(err), "shared-mode cached retries must still authenticate the exact plan")
}

func commandPolicyRequest(t *testing.T, svc *Service, root, kind string) (*runnerv1.ExecuteApprovedPlanRequest, string) {
	t.Helper()
	require.NoError(t, os.Mkdir(filepath.Join(root, "ws"), 0o700))
	_, err := svc.RegisterWorkspace(context.Background(), &runnerv1.RegisterWorkspaceRequest{WorkspaceId: "ws", RelativePath: "ws"})
	require.NoError(t, err)
	signer := testApprovalSigner(t)
	svc.WithSigner(signer)
	path := filepath.Join(root, "ws", "policy.txt")
	require.NoError(t, os.WriteFile(path, []byte("old\n"), 0o600))
	hash := sha256.Sum256([]byte("old\n"))
	patch := schema.Patch{Path: "policy.txt", UnifiedDiff: "@@ -1 +1 @@\n-old\n+new\n", BeforeHash: hex.EncodeToString(hash[:])}
	plan := schema.ExecutionPlan{Version: 1, Patches: []schema.Patch{patch}}
	req := &runnerv1.ExecuteApprovedPlanRequest{
		RequestId: "policy-" + kind, RunId: "run", WorkspaceId: "ws", PlanVersion: 1,
		Patches: []*runnerv1.ApprovedPatch{{Path: patch.Path, UnifiedDiff: patch.UnifiedDiff, BeforeHash: patch.BeforeHash}},
	}
	if kind == "command-only" || kind == "verification-only" {
		plan.Patches = []schema.Patch{}
		req.Patches = nil
	}
	if kind == "command" || kind == "command-only" || kind == "both" {
		plan.Commands = []schema.Command{{Executable: "go", Args: []string{"version"}, TimeoutSeconds: 5}}
		req.Commands = []*runnerv1.ApprovedCommand{{Executable: "go", Args: []string{"version"}, TimeoutSeconds: 5}}
	}
	if kind == "verification" || kind == "verification-only" || kind == "both" {
		plan.VerificationCommands = []schema.Command{{Executable: "go", Args: []string{"version"}, TimeoutSeconds: 5}}
		req.VerificationCommands = []*runnerv1.ApprovedCommand{{Executable: "go", Args: []string{"version"}, TimeoutSeconds: 5}}
	}
	signExecuteRequest(t, signer, req, plan)
	return req, path
}
