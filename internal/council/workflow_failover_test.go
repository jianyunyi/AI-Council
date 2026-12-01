package council

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/aicouncil/aicouncil/internal/council/schema"
	"github.com/aicouncil/aicouncil/internal/provider"
	"github.com/stretchr/testify/require"
)

type concurrentWorkflowProvider struct {
	name    string
	value   any
	err     error
	entered chan<- struct{}
	release <-chan struct{}
}

func (p *concurrentWorkflowProvider) Name() string { return p.name }

func (p *concurrentWorkflowProvider) Generate(ctx context.Context, _ provider.Request) (provider.Response, error) {
	if p.entered != nil {
		p.entered <- struct{}{}
		select {
		case <-p.release:
		case <-ctx.Done():
			return provider.Response{}, ctx.Err()
		}
	}
	if p.err != nil {
		return provider.Response{}, p.err
	}
	body, err := json.Marshal(p.value)
	return provider.Response{Content: body}, err
}

func TestWorkflowInvocationEventSinksAreIsolatedOnSharedWorkflow(t *testing.T) {
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	proposer := &concurrentWorkflowProvider{name: "proposer", value: schema.Proposal{ID: "p1"}, entered: entered, release: release}
	judgeDown := &concurrentWorkflowProvider{name: "judge-down", err: errors.New("judge primary down")}
	judgeBackup := &concurrentWorkflowProvider{name: "judge-backup", value: planDecision()}
	workflow := NewWorkflow(NewEngine(provider.NewRegistry(proposer, judgeDown, judgeBackup), nil, Limits{}),
		[]Seat{{ID: "proposer", Provider: "proposer", Model: "m"}}, nil,
		Seat{ID: "judge", Provider: "judge-down", Model: "m"}, Seat{},
	).WithFailovers([]Seat{{ID: "judge-2", Provider: "judge-backup", Model: "m"}}, nil)
	var legacyMu sync.Mutex
	var legacyEvents int
	workflow.SetEventHook(func(string, map[string]any) {
		legacyMu.Lock()
		legacyEvents++
		legacyMu.Unlock()
	})

	type result struct {
		err    error
		events []string
	}
	results := make(chan result, 2)
	for i := 0; i < 2; i++ {
		go func() {
			var mu sync.Mutex
			var events []string
			_, err := workflow.DeliberateWithWorkspaceProgressAndEvents(context.Background(), "implement it", nil, nil,
				func(eventType string, data map[string]any) error {
					mu.Lock()
					events = append(events, eventType+":"+data["role"].(string))
					mu.Unlock()
					return nil
				})
			mu.Lock()
			defer mu.Unlock()
			results <- result{err: err, events: append([]string(nil), events...)}
		}()
	}
	<-entered
	<-entered
	close(release)
	first, second := <-results, <-results
	require.NoError(t, first.err)
	require.NoError(t, second.err)
	require.Equal(t, []string{"council.slot_skipped:judge"}, first.events)
	require.Equal(t, []string{"council.slot_skipped:judge"}, second.events)
	legacyMu.Lock()
	defer legacyMu.Unlock()
	require.Zero(t, legacyEvents, "per-invocation sinks must not read or mutate the shared legacy hook")
}

func TestWorkflowStopsWhenInvocationEventSinkFails(t *testing.T) {
	proposer := &stagedProvider{name: "proposer", values: []any{schema.Proposal{ID: "p1"}}}
	judgeDown := &stagedProvider{name: "judge-down", err: errors.New("judge primary down")}
	judgeBackup := &stagedProvider{name: "judge-backup", values: []any{planDecision()}}
	workflow := NewWorkflow(NewEngine(provider.NewRegistry(proposer, judgeDown, judgeBackup), nil, Limits{}),
		[]Seat{{ID: "proposer", Provider: "proposer", Model: "m"}}, nil,
		Seat{ID: "judge", Provider: "judge-down", Model: "m"}, Seat{},
	).WithFailovers([]Seat{{ID: "judge-2", Provider: "judge-backup", Model: "m"}}, nil)
	writeErr := errors.New("event persistence rejected")

	_, err := workflow.DeliberateWithWorkspaceProgressAndEvents(context.Background(), "implement it", nil, nil,
		func(string, map[string]any) error { return writeErr })
	require.ErrorIs(t, err, writeErr)
	require.Zero(t, judgeBackup.next, "must not continue to failover when event persistence fails")
}

func planDecision() schema.CouncilDecision {
	return schema.CouncilDecision{Plan: schema.ExecutionPlan{Version: 1, Commands: []schema.Command{{Executable: "go", Args: []string{"test", "./..."}, TimeoutSeconds: 30}}}}
}

type eventCapture struct{ events []map[string]any }

func (c *eventCapture) hook() EventHook {
	return func(_ string, data map[string]any) { c.events = append(c.events, data) }
}

func (c *eventCapture) roles() []string {
	roles := make([]string, 0, len(c.events))
	for _, event := range c.events {
		roles = append(roles, event["role"].(string))
	}
	return roles
}

func TestWorkflowJudgeFailoverUsesNextSeatAndEmitsSkip(t *testing.T) {
	proposer := &stagedProvider{name: "proposer", values: []any{schema.Proposal{ID: "p1"}}}
	judgeDown := &stagedProvider{name: "judge-down", err: errors.New("judge primary down")}
	judgeBackup := &stagedProvider{name: "judge-backup", values: []any{planDecision()}}
	workflow := NewWorkflow(NewEngine(provider.NewRegistry(proposer, judgeDown, judgeBackup), nil, Limits{}),
		[]Seat{{ID: "proposer", Provider: "proposer", Model: "m"}},
		nil,
		Seat{ID: "judge", Provider: "judge-down", Model: "m", ProfileID: "prof-judge", Ordinal: 0},
		Seat{},
	).WithFailovers([]Seat{{ID: "judge-2", Provider: "judge-backup", Model: "m", ProfileID: "prof-judge-2", Ordinal: 1}}, nil)
	capture := &eventCapture{}
	workflow.SetEventHook(capture.hook())

	plan, err := workflow.Deliberate(context.Background(), "implement it")
	require.NoError(t, err)
	require.Equal(t, 1, plan.Version)
	require.Equal(t, []string{"judge"}, capture.roles())
	require.Equal(t, "prof-judge", capture.events[0]["provider_profile_id"])
}

func TestWorkflowJudgeUnavailableWhenAllJudgeSeatsFail(t *testing.T) {
	proposer := &stagedProvider{name: "proposer", values: []any{schema.Proposal{ID: "p1"}}}
	judgeDown := &stagedProvider{name: "judge-down", err: errors.New("down")}
	judgeDown2 := &stagedProvider{name: "judge-down-2", err: errors.New("also down")}
	workflow := NewWorkflow(NewEngine(provider.NewRegistry(proposer, judgeDown, judgeDown2), nil, Limits{}),
		[]Seat{{ID: "proposer", Provider: "proposer", Model: "m"}},
		nil,
		Seat{ID: "judge", Provider: "judge-down", Model: "m"},
		Seat{},
	).WithFailovers([]Seat{{ID: "judge-2", Provider: "judge-down-2", Model: "m"}}, nil)

	_, err := workflow.Deliberate(context.Background(), "implement it")
	require.ErrorIs(t, err, ErrJudgeUnavailable)
	require.ErrorContains(t, err, "judge_unavailable")
}

func TestWorkflowSkipsFailedProposerAndReviewerSlots(t *testing.T) {
	good := &stagedProvider{name: "good", values: []any{schema.Proposal{ID: "p1"}, schema.Proposal{ID: "p1"}}}
	bad := &stagedProvider{name: "bad", err: errors.New("proposer down")}
	reviewerGood := &stagedProvider{name: "reviewer-good", values: []any{schema.PeerReview{Verdict: "approve"}, schema.PeerReview{Verdict: "approve"}}}
	reviewerBad := &stagedProvider{name: "reviewer-bad", err: errors.New("reviewer down")}
	judge := &stagedProvider{name: "judge", values: []any{planDecision()}}
	redTeam := &stagedProvider{name: "red-team", values: []any{schema.RedTeamReport{}}}
	workflow := NewWorkflow(NewEngine(provider.NewRegistry(good, bad, reviewerGood, reviewerBad, judge, redTeam), nil, Limits{}),
		[]Seat{{ID: "proposer-good", Provider: "good", Model: "m", ProfileID: "prof-good"}, {ID: "proposer-bad", Provider: "bad", Model: "m", ProfileID: "prof-bad"}},
		[]Seat{{ID: "reviewer-good", Provider: "reviewer-good", Model: "m"}, {ID: "reviewer-bad", Provider: "reviewer-bad", Model: "m", ProfileID: "prof-rbad"}},
		Seat{ID: "judge", Provider: "judge", Model: "m"},
		Seat{ID: "red-team", Provider: "red-team", Model: "m"},
	)
	capture := &eventCapture{}
	workflow.SetEventHook(capture.hook())

	_, err := workflow.Deliberate(context.Background(), "implement it")
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"proposer", "reviewer"}, capture.roles())
}

func TestWorkflowRunsWithoutReviewersOrRedTeam(t *testing.T) {
	proposer := &stagedProvider{name: "proposer", values: []any{schema.Proposal{ID: "p1"}}}
	judge := &stagedProvider{name: "judge", values: []any{planDecision()}}
	workflow := NewWorkflow(NewEngine(provider.NewRegistry(proposer, judge), nil, Limits{}),
		[]Seat{{ID: "proposer", Provider: "proposer", Model: "m"}},
		nil,
		Seat{ID: "judge", Provider: "judge", Model: "m"},
		Seat{},
	)
	require.NoError(t, workflow.Analyze(context.Background(), "implement it"))
	plan, err := workflow.Deliberate(context.Background(), "implement it")
	require.NoError(t, err)
	require.Equal(t, 1, plan.Version)
}

func TestWorkflowRedTeamFailover(t *testing.T) {
	proposer := &stagedProvider{name: "proposer", values: []any{schema.Proposal{ID: "p1"}}}
	judge := &stagedProvider{name: "judge", values: []any{planDecision()}}
	redDown := &stagedProvider{name: "red-down", err: errors.New("red down")}
	redBackup := &stagedProvider{name: "red-backup", values: []any{schema.RedTeamReport{}}}
	workflow := NewWorkflow(NewEngine(provider.NewRegistry(proposer, judge, redDown, redBackup), nil, Limits{}),
		[]Seat{{ID: "proposer", Provider: "proposer", Model: "m"}},
		nil,
		Seat{ID: "judge", Provider: "judge", Model: "m"},
		Seat{ID: "red-team", Provider: "red-down", Model: "m", ProfileID: "prof-red"},
	).WithFailovers(nil, []Seat{{ID: "red-team-2", Provider: "red-backup", Model: "m", ProfileID: "prof-red-2", Ordinal: 1}})
	capture := &eventCapture{}
	workflow.SetEventHook(capture.hook())

	_, err := workflow.Deliberate(context.Background(), "implement it")
	require.NoError(t, err)
	require.Equal(t, []string{"red_team"}, capture.roles())
}

func TestWorkflowAllProposersFailingFailsRun(t *testing.T) {
	bad := &stagedProvider{name: "bad", err: errors.New("down")}
	judge := &stagedProvider{name: "judge", values: []any{planDecision()}}
	workflow := NewWorkflow(NewEngine(provider.NewRegistry(bad, judge), nil, Limits{}),
		[]Seat{{ID: "proposer-bad", Provider: "bad", Model: "m"}},
		nil,
		Seat{ID: "judge", Provider: "judge", Model: "m"},
		Seat{},
	)
	_, err := workflow.Deliberate(context.Background(), "implement it")
	require.ErrorContains(t, err, "all proposer seats failed")
}
