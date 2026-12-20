package council

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/aicouncil/aicouncil/internal/council/schema"
	"github.com/aicouncil/aicouncil/internal/provider"
	"github.com/stretchr/testify/require"
)

func TestArtifactIntegerOverflowDoesNotExposeResponseValue(t *testing.T) {
	const sensitiveNumber = "1234567890123456789012345678901234567890"
	for _, stage := range []string{"proposal", "judge repair"} {
		t.Run(stage, func(t *testing.T) {
			model := &judgeSequenceProvider{}
			engine := NewEngine(provider.NewRegistry(model), nil, Limits{})
			var err error
			if stage == "proposal" {
				model.responses = []provider.Response{{Content: []byte(`{"evidence":[{"line":` + sensitiveNumber + `}]}`)}}
				_, err = engine.Propose(context.Background(), schema.TaskBrief{Requirement: "test"}, []Seat{{ID: "p", Provider: "judge"}})
			} else {
				model.responses = []provider.Response{{Content: []byte(`invalid`)}, {Content: []byte(`{"plan":{"version":` + sensitiveNumber + `}}`)}}
				_, err = engine.Judge(context.Background(), nil, nil, Seat{ID: "j", Provider: "judge"})
			}
			require.ErrorIs(t, err, ErrInvalidArtifact)
			require.ErrorContains(t, err, stage+" response JSON decode")
			require.ErrorContains(t, err, "int")
			require.NotContains(t, err.Error(), sensitiveNumber)
		})
	}
}

func TestRedTeamRejectsIncompleteReport(t *testing.T) {
	for _, raw := range []string{
		`null`, `{}`,
		`{"non_blocking":[],"recommendation":"proceed"}`,
		`{"blocking":null,"non_blocking":[],"recommendation":"proceed"}`,
		`{"blocking":[],"recommendation":"proceed"}`,
		`{"blocking":[],"non_blocking":null,"recommendation":"proceed"}`,
		`{"blocking":[],"non_blocking":[]}`,
		`{"blocking":[],"non_blocking":[],"recommendation":null}`,
		`{"blocking":[],"non_blocking":[],"recommendation":" \t\n"}`,
	} {
		t.Run(raw, func(t *testing.T) {
			model := &judgeSequenceProvider{responses: []provider.Response{{Content: []byte(raw)}}}
			engine := NewEngine(provider.NewRegistry(model), nil, Limits{})
			got, err := engine.RedTeam(context.Background(), schema.CouncilDecision{}, Seat{ID: "red-team", Provider: "judge"})
			require.ErrorIs(t, err, ErrInvalidArtifact)
			require.Empty(t, got)
			require.Len(t, model.requests, 1)
		})
	}
}

func TestJudgeRepairReplacesPartiallyDecodedDecision(t *testing.T) {
	initial := []byte(`{"selected_aliases":42,"reasons":["stale reason"],"rejected":{"Proposal B":["stale rejection"]},"plan":{"version":1,"patches":[{"path":"stale.txt","unified_diff":"stale diff","before_hash":"stale hash"}],"commands":[{"executable":"stale-command","timeout_seconds":10}]}}`)
	for _, repaired := range []string{
		`null`, `{}`,
		`{"selected_aliases":["Proposal A"],"reasons":["new reason"],"rejected":{},"plan":{"version":1,"patches":[{"path":"message.txt","unified_diff":"@@ -1 +1 @@\n-before\n+after\n"}]}}`,
	} {
		t.Run(repaired, func(t *testing.T) {
			model := &judgeSequenceProvider{responses: []provider.Response{{Content: initial}, {Content: []byte(repaired)}}}
			engine := NewEngine(provider.NewRegistry(model), nil, Limits{})
			got, err := engine.Judge(context.Background(), nil, nil, Seat{ID: "judge", Provider: "judge"})
			require.NoError(t, err)
			require.Len(t, model.requests, 2)
			var expected schema.CouncilDecision
			require.NoError(t, json.Unmarshal([]byte(repaired), &expected))
			require.Equal(t, expected, got.Value, "repair must replace every partially decoded field")
			_, err = BuildExecutionPlan(got.Value, schema.RedTeamReport{Blocking: []string{}, NonBlocking: []string{}, Recommendation: "proceed"}, nil)
			if len(expected.Plan.Patches) == 0 {
				require.ErrorContains(t, err, "must include patches or commands")
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestWorkflowRequiresValidRedTeamReportBeforeReturningPlan(t *testing.T) {
	for _, test := range []struct {
		name    string
		report  any
		invalid bool
		blocked bool
	}{
		{name: "null report", report: nil, invalid: true},
		{name: "empty report", report: map[string]any{}, invalid: true},
		{name: "no findings", report: schema.RedTeamReport{Blocking: []string{}, NonBlocking: []string{}, Recommendation: "proceed"}},
		{name: "nonblocking finding", report: schema.RedTeamReport{Blocking: []string{}, NonBlocking: []string{"review naming"}, Recommendation: "proceed"}},
		{name: "blocking finding", report: schema.RedTeamReport{Blocking: []string{"unsafe"}, NonBlocking: []string{}, Recommendation: "reject"}, blocked: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			proposer := &stagedProvider{name: "proposer", values: []any{schema.Proposal{ID: "p1"}}}
			reviewer := &stagedProvider{name: "reviewer", values: []any{schema.PeerReview{Verdict: "approve"}}}
			plan := schema.ExecutionPlan{Version: 1, Commands: []schema.Command{{Executable: "go", Args: []string{"test", "./..."}, TimeoutSeconds: 30}}}
			judge := &stagedProvider{name: "judge", values: []any{schema.CouncilDecision{Plan: plan}}}
			redTeam := &stagedProvider{name: "red-team", values: []any{test.report}}
			workflow := NewWorkflow(NewEngine(provider.NewRegistry(proposer, reviewer, judge, redTeam), nil, Limits{}),
				[]Seat{{ID: "proposer", Provider: "proposer"}}, []Seat{{ID: "reviewer", Provider: "reviewer"}},
				Seat{ID: "judge", Provider: "judge"}, Seat{ID: "red-team", Provider: "red-team"})
			var stages []WorkflowStage
			got, err := workflow.DeliberateWithProgress(context.Background(), "implement it", func(stage WorkflowStage) error {
				stages = append(stages, stage)
				return nil
			})
			switch {
			case test.invalid:
				require.ErrorIs(t, err, ErrInvalidArtifact)
				require.Empty(t, got)
				require.NotContains(t, stages, StageRedTeam)
			case test.blocked:
				require.ErrorContains(t, err, "red-team report contains blocking findings")
				require.Empty(t, got)
			default:
				require.NoError(t, err)
				require.Equal(t, plan, got)
				require.Contains(t, stages, StageRedTeam)
			}
		})
	}
}
