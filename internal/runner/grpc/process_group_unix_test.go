//go:build linux || darwin || freebsd || openbsd || netbsd || dragonfly || solaris

package grpc

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aicouncil/aicouncil/internal/council/schema"
	runnerv1 "github.com/aicouncil/aicouncil/internal/runner/rpc/generated"
	"github.com/stretchr/testify/require"
)

func TestExecuteApprovedPlanStopsDescendantBeforeRollback(t *testing.T) {
	root := t.TempDir()
	svc := newRegisteredService(t, root, "ws-descendant")
	t.Cleanup(func() { _ = svc.Close() })
	signer := testApprovalSigner(t)
	svc.WithSigner(signer)

	path := filepath.Join(root, "ws-descendant", "main.go")
	require.NoError(t, os.WriteFile(path, []byte("old\n"), 0o600))
	hash := sha256.Sum256([]byte("old\n"))
	script := fmt.Sprintf("(sleep 1; printf late > '%s') >/dev/null 2>&1 & exit 7", path)
	command := schema.Command{Executable: "sh", Args: []string{"-c", script}, WorkDir: ".", TimeoutSeconds: 5}
	plan := schema.ExecutionPlan{
		Version:  1,
		Patches:  []schema.Patch{{Path: "main.go", UnifiedDiff: "@@ -1 +1 @@\n-old\n+new\n", BeforeHash: hex.EncodeToString(hash[:])}},
		Commands: []schema.Command{command},
	}
	req := &runnerv1.ExecuteApprovedPlanRequest{
		RequestId: "req-descendant-rollback", RunId: "run-descendant-rollback", WorkspaceId: "ws-descendant", PlanVersion: 1,
		Patches:  []*runnerv1.ApprovedPatch{{Path: "main.go", UnifiedDiff: plan.Patches[0].UnifiedDiff, BeforeHash: plan.Patches[0].BeforeHash}},
		Commands: []*runnerv1.ApprovedCommand{{Executable: command.Executable, Args: command.Args, WorkDir: command.WorkDir, TimeoutSeconds: int32(command.TimeoutSeconds)}},
	}
	signExecuteRequest(t, signer, req, plan)

	response, err := svc.ExecuteApprovedPlan(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, "FAILED", response.Status)
	require.Equal(t, "command_failed:sh", response.ErrorCode)
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "old\n", string(got), "the failed command must trigger rollback")

	time.Sleep(1200 * time.Millisecond)
	got, err = os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "old\n", string(got), "a descendant must not overwrite the file after rollback")
}
