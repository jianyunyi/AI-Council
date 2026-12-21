package council

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aicouncil/aicouncil/internal/council/schema"
	"github.com/aicouncil/aicouncil/internal/provider"
	"github.com/aicouncil/aicouncil/internal/provider/openai"
	"github.com/stretchr/testify/require"
)

type budgetProvider struct {
	mu       sync.Mutex
	requests []provider.Request
	generate func(context.Context, provider.Request) (provider.Response, error)
}

func (*budgetProvider) Name() string { return "budget" }
func (p *budgetProvider) Generate(ctx context.Context, req provider.Request) (provider.Response, error) {
	p.mu.Lock()
	p.requests = append(p.requests, req)
	p.mu.Unlock()
	return p.generate(ctx, req)
}
func (p *budgetProvider) calls() []provider.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]provider.Request(nil), p.requests...)
}

func budgetResponse(model string, usage provider.Usage) provider.Response {
	var value any = schema.Proposal{Summary: model}
	switch model {
	case "review", "review-a", "review-c":
		value = schema.PeerReview{Verdict: "accept"}
	case "judge":
		value = schema.CouncilDecision{Plan: schema.ExecutionPlan{Version: 1, Commands: []schema.Command{{Executable: "go", TimeoutSeconds: 1}}}}
	case "redteam":
		value = schema.RedTeamReport{Blocking: []string{}, NonBlocking: []string{}, Recommendation: "proceed"}
	}
	body, _ := json.Marshal(value)
	return provider.Response{Content: body, Usage: usage}
}

func budgetSeat(id, model string) Seat { return Seat{ID: id, Provider: "budget", Model: model} }
func budgetWorkflow(p *budgetProvider, limits Limits) *Workflow {
	return NewWorkflow(NewEngine(provider.NewRegistry(p), nil, limits),
		[]Seat{budgetSeat("p", "propose")}, []Seat{budgetSeat("r", "review")}, budgetSeat("j", "judge"), budgetSeat("red", "redteam"))
}

func TestProposalQuorumKeepsOriginalAliases(t *testing.T) {
	for _, quorum := range []int{0, 2, 3} {
		t.Run(string(rune('0'+quorum)), func(t *testing.T) {
			p := &budgetProvider{generate: func(_ context.Context, req provider.Request) (provider.Response, error) {
				if req.Model == "failed" {
					return provider.Response{}, errors.New("seat unavailable")
				}
				return budgetResponse(req.Model, provider.Usage{}), nil
			}}
			e := NewEngine(provider.NewRegistry(p), nil, Limits{Quorum: quorum})
			got, err := e.Propose(context.Background(), schema.TaskBrief{}, []Seat{budgetSeat("a", "ok"), budgetSeat("b", "failed"), budgetSeat("c", "ok")})
			if quorum != 2 {
				require.ErrorIs(t, err, ErrQuorumNotMet)
				require.Empty(t, got)
				return
			}
			require.NoError(t, err)
			require.Len(t, got, 2)
			require.Equal(t, "Proposal A", got[0].Seat.ProposalAlias)
			require.Equal(t, "Proposal C", got[1].Seat.ProposalAlias)
		})
	}
}

func TestProviderErrorUsageCountsTowardProposalBudget(t *testing.T) {
	ready := make(chan struct{})
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct{ Model string }
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		if calls.Add(1) == 2 {
			close(ready)
		}
		select {
		case <-ready:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if request.Model == "invalid" {
			_, _ = w.Write([]byte(`{"id":"bad-output","choices":[],"usage":{"prompt_tokens":4}}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "good-output",
			"choices": []any{map[string]any{"message": map[string]string{
				"content": string(budgetResponse("good", provider.Usage{}).Content),
			}}},
		})
	}))
	defer server.Close()
	model := openai.New(openai.Config{APIKey: "test", BaseURL: server.URL})
	e := NewEngine(provider.NewRegistry(model), nil, Limits{Quorum: 1, MaxInputTokens: 3, Timeout: 5 * time.Second})
	_, err := e.Propose(context.Background(), schema.TaskBrief{}, []Seat{{ID: "good", Provider: "openai", Model: "good"}, {ID: "bad", Provider: "openai", Model: "invalid"}})
	require.ErrorIs(t, err, ErrBudgetExceeded)
	require.EqualValues(t, 2, calls.Load())
}

func TestPartialQuorumFiltersFailedProposerReviewersAndRetainsIndependentReviewers(t *testing.T) {
	p := &budgetProvider{generate: func(_ context.Context, req provider.Request) (provider.Response, error) {
		if req.Model == "failed" {
			return provider.Response{}, errors.New("seat unavailable")
		}
		return budgetResponse(req.Model, provider.Usage{}), nil
	}}
	w := budgetWorkflow(p, Limits{Quorum: 2})
	w.Proposers = []Seat{budgetSeat("a", "propose"), budgetSeat("b", "failed"), budgetSeat("c", "propose")}
	w.Reviewers = []Seat{budgetSeat("a", "review-a"), budgetSeat("b", "failed-reviewer"), budgetSeat("c", "review-c"), budgetSeat("independent", "review")}
	_, err := w.Deliberate(context.Background(), "test quorum")
	require.NoError(t, err)
	reviews := 0
	for _, req := range p.calls() {
		require.NotEqual(t, "failed-reviewer", req.Model)
		if !strings.HasPrefix(req.Model, "review") {
			continue
		}
		reviews++
		prompt := req.Messages[0].Content
		require.NotContains(t, prompt, `"alias":"Proposal B"`)
		if req.Model == "review-a" {
			require.Contains(t, prompt, `"alias":"Proposal C"`)
		}
		if req.Model == "review-c" {
			require.Contains(t, prompt, `"alias":"Proposal A"`)
		}
		if strings.Contains(prompt, `"summary":"propose"`) {
			require.True(t, strings.Contains(prompt, `"alias":"Proposal A"`) || strings.Contains(prompt, `"alias":"Proposal C"`))
		}
	}
	require.Equal(t, 4, reviews, "two peer reviews plus two independent reviews; no self reviews")
}

func TestReviewRejectsZeroPeerReviews(t *testing.T) {
	p := &budgetProvider{generate: func(_ context.Context, req provider.Request) (provider.Response, error) {
		return budgetResponse(req.Model, provider.Usage{}), nil
	}}
	w := budgetWorkflow(p, Limits{})
	w.Reviewers = []Seat{budgetSeat("p", "review")}
	plan, err := w.Deliberate(context.Background(), "test")
	require.ErrorContains(t, err, "no peer reviews")
	require.Empty(t, plan)
	require.Len(t, p.calls(), 1)
}

func TestWorkflowBudgetStopsEveryStageAndAllowsExactFinalLimit(t *testing.T) {
	for _, limit := range []int64{1, 2, 3, 4} {
		t.Run(string(rune('0'+limit)), func(t *testing.T) {
			p := &budgetProvider{generate: func(_ context.Context, req provider.Request) (provider.Response, error) {
				return budgetResponse(req.Model, provider.Usage{InputTokens: 1}), nil
			}}
			plan, err := budgetWorkflow(p, Limits{MaxInputTokens: limit}).Deliberate(context.Background(), "test")
			if limit == 4 {
				require.NoError(t, err)
				require.Equal(t, 1, plan.Version)
			} else {
				require.ErrorIs(t, err, ErrBudgetExceeded)
				require.Empty(t, plan)
			}
			require.Len(t, p.calls(), int(limit))
		})
	}
}

func TestAllGenerationEntrypointsRejectOverspendBeforeParsing(t *testing.T) {
	for _, stage := range []string{"propose", "review", "judge", "redteam"} {
		for _, content := range []string{"valid", "invalid"} {
			t.Run(stage+"/"+content, func(t *testing.T) {
				p := &budgetProvider{generate: func(_ context.Context, req provider.Request) (provider.Response, error) {
					resp := budgetResponse(req.Model, provider.Usage{OutputTokens: 2})
					if content == "invalid" {
						resp.Content = []byte("invalid JSON")
					}
					return resp, nil
				}}
				e := NewEngine(provider.NewRegistry(p), nil, Limits{MaxOutputTokens: 1})
				var err error
				switch stage {
				case "propose":
					_, err = e.Propose(context.Background(), schema.TaskBrief{}, []Seat{budgetSeat("p", stage)})
				case "review":
					_, err = e.Review(context.Background(), []Generated[schema.Proposal]{{Seat: budgetSeat("p", "propose")}}, []Seat{budgetSeat("r", stage)})
				case "judge":
					_, err = e.Judge(context.Background(), nil, nil, budgetSeat("j", stage))
				case "redteam":
					_, err = e.RedTeam(context.Background(), schema.CouncilDecision{}, budgetSeat("red", stage))
				}
				require.ErrorIs(t, err, ErrBudgetExceeded)
				require.Len(t, p.calls(), 1)
			})
		}
	}
}

func TestJudgeRepairAccountsForInvalidFirstResponseAndStopsAtBudget(t *testing.T) {
	for _, limit := range []int64{1, 2, 3} {
		t.Run(string(rune('0'+limit)), func(t *testing.T) {
			p := &budgetProvider{generate: func(_ context.Context, req provider.Request) (provider.Response, error) {
				resp := budgetResponse(req.Model, provider.Usage{EstimatedCostMicros: 1})
				if len(req.Messages) == 1 {
					resp.Content = []byte("invalid decision")
				}
				return resp, nil
			}}
			_, err := NewEngine(provider.NewRegistry(p), nil, Limits{MaxCostMicros: limit}).Judge(context.Background(), nil, nil, budgetSeat("j", "judge"))
			if limit == 1 {
				require.ErrorIs(t, err, ErrBudgetExceeded)
				require.Len(t, p.calls(), 1)
			} else {
				require.NoError(t, err)
				require.Len(t, p.calls(), 2)
			}
		})
	}
}

func TestBudgetErrorsCannotBeAbsorbedByProposalQuorum(t *testing.T) {
	p := &budgetProvider{generate: func(_ context.Context, req provider.Request) (provider.Response, error) {
		if req.Model == "bad" {
			return provider.Response{Usage: provider.Usage{InputTokens: 2}}, errors.New("provider failure")
		}
		return budgetResponse(req.Model, provider.Usage{}), nil
	}}
	e := NewEngine(provider.NewRegistry(p), nil, Limits{Quorum: 1, MaxInputTokens: 1})
	got, err := e.Propose(context.Background(), schema.TaskBrief{}, []Seat{budgetSeat("a", "good"), budgetSeat("b", "bad")})
	require.ErrorIs(t, err, ErrBudgetExceeded)
	require.Empty(t, got)
}

func TestConcurrentWorkflowBudgetsAreIndependent(t *testing.T) {
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	p := &budgetProvider{generate: func(_ context.Context, req provider.Request) (provider.Response, error) {
		if req.Model == "propose" {
			started <- struct{}{}
			<-release
		}
		return budgetResponse(req.Model, provider.Usage{InputTokens: 1}), nil
	}}
	w := budgetWorkflow(p, Limits{MaxInputTokens: 4})
	results := make(chan error, 2)
	for range 2 {
		go func() { _, err := w.Deliberate(context.Background(), "concurrent"); results <- err }()
	}
	for range 2 {
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("concurrent runs did not start")
		}
	}
	close(release)
	require.NoError(t, <-results)
	require.NoError(t, <-results)
	require.Len(t, p.calls(), 8)
	_, err := w.Deliberate(context.Background(), "next run")
	require.NoError(t, err)
	require.Len(t, p.calls(), 12)
}

func TestMeterRejectsNegativeUsageAndOverflowEvenWithoutLimits(t *testing.T) {
	for _, usage := range []provider.Usage{{InputTokens: -1}, {OutputTokens: -1}, {EstimatedCostMicros: -1}} {
		require.False(t, (Meter{}).Allows(usage, Limits{}))
	}
	for _, tc := range []struct {
		meter Meter
		usage provider.Usage
	}{
		{Meter{InputTokens: math.MaxInt64}, provider.Usage{InputTokens: 1}},
		{Meter{OutputTokens: math.MaxInt64}, provider.Usage{OutputTokens: 1}},
		{Meter{CostMicros: math.MaxInt64}, provider.Usage{EstimatedCostMicros: 1}},
	} {
		require.False(t, tc.meter.Allows(tc.usage, Limits{}))
	}
	require.True(t, (Meter{}).Allows(provider.Usage{InputTokens: math.MaxInt64}, Limits{MaxInputTokens: math.MaxInt64}))
}

func TestFailedProposalUsageStillConsumesWorkflowBudget(t *testing.T) {
	for _, failure := range []string{"invalid JSON", "provider error"} {
		t.Run(failure, func(t *testing.T) {
			p := &budgetProvider{generate: func(_ context.Context, req provider.Request) (provider.Response, error) {
				resp := budgetResponse(req.Model, provider.Usage{InputTokens: 1})
				if req.Model == "failed" {
					if failure == "provider error" {
						return resp, errors.New("unavailable")
					}
					resp.Content = []byte("invalid JSON")
				}
				return resp, nil
			}}
			w := budgetWorkflow(p, Limits{Quorum: 1, MaxInputTokens: 3})
			w.Proposers = []Seat{budgetSeat("p", "propose"), budgetSeat("failed", "failed")}
			plan, err := w.Deliberate(context.Background(), "test")
			require.ErrorIs(t, err, ErrBudgetExceeded)
			require.Empty(t, plan)
			require.Len(t, p.calls(), 3, "both proposals and review consume budget, leaving no judge call")
		})
	}
}

func TestInFlightProposalCallsFinishButNoCallsStartAfterLimit(t *testing.T) {
	for _, limit := range []int64{1, 2} {
		t.Run(string(rune('0'+limit)), func(t *testing.T) {
			started := make(chan struct{}, 2)
			release := make(chan struct{})
			p := &budgetProvider{generate: func(_ context.Context, req provider.Request) (provider.Response, error) {
				started <- struct{}{}
				<-release
				return budgetResponse(req.Model, provider.Usage{InputTokens: 1}), nil
			}}
			e := NewEngine(provider.NewRegistry(p), nil, Limits{MaxInputTokens: limit})
			ctx := newBudgetContext(context.Background(), e.limits)
			result := make(chan error, 1)
			go func() {
				_, err := e.Propose(ctx, schema.TaskBrief{}, []Seat{budgetSeat("a", "propose"), budgetSeat("b", "propose")})
				result <- err
			}()
			for range 2 {
				select {
				case <-started:
				case <-time.After(5 * time.Second):
					t.Fatal("proposals did not start concurrently")
				}
			}
			close(release)
			if limit == 1 {
				require.ErrorIs(t, <-result, ErrBudgetExceeded)
			} else {
				require.NoError(t, <-result)
			}
			_, err := e.Judge(ctx, nil, nil, budgetSeat("j", "judge"))
			require.ErrorIs(t, err, ErrBudgetExceeded)
			require.Len(t, p.calls(), 2)
		})
	}
}

func TestPublicStageRejectsNegativeUsageAndCumulativeOverflow(t *testing.T) {
	for _, usage := range []provider.Usage{{InputTokens: -1}, {OutputTokens: -1}, {EstimatedCostMicros: -1}, {InputTokens: math.MaxInt64}, {OutputTokens: math.MaxInt64}, {EstimatedCostMicros: math.MaxInt64}} {
		p := &budgetProvider{generate: func(_ context.Context, req provider.Request) (provider.Response, error) {
			return budgetResponse(req.Model, usage), nil
		}}
		e := NewEngine(provider.NewRegistry(p), nil, Limits{})
		proposals := []Generated[schema.Proposal]{{Seat: budgetSeat("a", "propose")}, {Seat: budgetSeat("b", "propose")}}
		_, err := e.Review(context.Background(), proposals, []Seat{budgetSeat("r", "review")})
		require.ErrorIs(t, err, ErrBudgetExceeded)
	}
}

func TestReviewUsesCarriedAliasForPromptAndResult(t *testing.T) {
	p := &budgetProvider{generate: func(_ context.Context, req provider.Request) (provider.Response, error) {
		return budgetResponse("review", provider.Usage{}), nil
	}}
	e := NewEngine(provider.NewRegistry(p), nil, Limits{})
	reviews, err := e.Review(context.Background(), []Generated[schema.Proposal]{{Seat: Seat{ID: "c", ProposalAlias: "Proposal C"}}}, []Seat{budgetSeat("r", "review")})
	require.NoError(t, err)
	require.Equal(t, "Proposal C", reviews[0].Value.ProposalAlias)
	require.Contains(t, p.calls()[0].Messages[0].Content, `"alias":"Proposal C"`)
}

func TestWorkflowOverspendAtAnyStageReturnsNoPlan(t *testing.T) {
	for i, stage := range []string{"propose", "review", "judge", "redteam"} {
		t.Run(stage, func(t *testing.T) {
			p := &budgetProvider{generate: func(_ context.Context, req provider.Request) (provider.Response, error) {
				usage := provider.Usage{}
				if req.Model == stage {
					usage.EstimatedCostMicros = 2
				}
				return budgetResponse(req.Model, usage), nil
			}}
			plan, err := budgetWorkflow(p, Limits{MaxCostMicros: 1}).Deliberate(context.Background(), "test")
			require.ErrorIs(t, err, ErrBudgetExceeded)
			require.Empty(t, plan)
			require.Len(t, p.calls(), i+1)
		})
	}
}

func TestJudgeRepairOverspendReturnsNoDecision(t *testing.T) {
	p := &budgetProvider{generate: func(_ context.Context, req provider.Request) (provider.Response, error) {
		resp := budgetResponse("judge", provider.Usage{InputTokens: 2})
		if len(req.Messages) == 1 {
			resp.Content = []byte("invalid")
			resp.Usage.InputTokens = 1
		}
		return resp, nil
	}}
	decision, err := NewEngine(provider.NewRegistry(p), nil, Limits{MaxInputTokens: 2}).Judge(context.Background(), nil, nil, budgetSeat("j", "judge"))
	require.ErrorIs(t, err, ErrBudgetExceeded)
	require.Empty(t, decision)
	require.Len(t, p.calls(), 2)
}
