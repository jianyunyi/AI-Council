package council

import (
	"context"
	"testing"

	"github.com/aicouncil/aicouncil/internal/council/schema"
	runnerv1 "github.com/aicouncil/aicouncil/internal/runner/rpc/generated"
	"github.com/stretchr/testify/require"
)

func TestRunnerResponseRequestIDMustMatchExecutingTask(t *testing.T) {
	runner := &routeRunner{response: &runnerv1.ExecuteApprovedPlanResponse{RequestId: "other:1", Status: "SUCCEEDED"}}
	a := NewAPI()
	a.runnerClient = runner
	a.tasks["task-1"] = &task{
		ID: "task-1", State: "AWAITING_APPROVAL", WorkspaceID: "ws",
		PlanVersion: 1, Plan: schema.ExecutionPlan{Version: 1}, Approved: true,
	}

	result, fail := a.executeTaskCore(context.Background(), "task-1", nil)
	require.Nil(t, result)
	require.NotNil(t, fail)
	require.Equal(t, "runner_invalid_response", fail.Code)
	require.Equal(t, 1, runner.calls)
	require.Equal(t, "task-1:1", runner.req.RequestId)
	require.Equal(t, "EXECUTING", a.tasks["task-1"].State)
	require.Nil(t, a.tasks["task-1"].Verification)
}
