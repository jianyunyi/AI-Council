package council

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aicouncil/aicouncil/internal/council/schema"
	"github.com/aicouncil/aicouncil/internal/provider"
	"github.com/stretchr/testify/require"
)

type invalidJSONProvider struct{}

func (invalidJSONProvider) Name() string { return `one` }
func (invalidJSONProvider) Generate(context.Context, provider.Request) (provider.Response, error) {
	return provider.Response{Content: []byte(`not valid JSON`)}, nil
}

func TestProposeInvalidJSONErrorIncludesStageAndDecoderReasonWithoutResponseBody(t *testing.T) {
	e := NewEngine(provider.NewRegistry(invalidJSONProvider{}), nil, Limits{})

	_, err := e.Propose(context.Background(), schema.TaskBrief{Requirement: `test`}, []Seat{{ID: `s1`, Provider: `one`, Model: `m1`}})

	require.ErrorIs(t, err, ErrInvalidArtifact)
	require.ErrorContains(t, err, `proposal response JSON decode`)
	require.ErrorContains(t, err, `invalid character`)
	require.NotContains(t, err.Error(), `not valid JSON`)
}

func TestProposePromptShowsConcreteJSONArrayShapes(t *testing.T) {
	model := &recordingProvider{name: "one"}
	e := NewEngine(provider.NewRegistry(model), nil, Limits{})

	_, err := e.Propose(context.Background(), schema.TaskBrief{Requirement: "test"}, []Seat{{ID: "s1", Provider: "one", Model: "m1"}})
	require.NoError(t, err)

	model.mu.Lock()
	require.Len(t, model.requests, 1)
	prompt := model.requests[0].Messages[0].Content
	model.mu.Unlock()

	require.Contains(t, prompt, `"approach":["step"]`)
	require.Contains(t, prompt, `"files":[{"path":"path/to/file"`)
	require.Contains(t, prompt, `Array-valued fields must remain JSON arrays`)
}

type recordingProvider struct {
	name     string
	release  <-chan struct{}
	mu       sync.Mutex
	requests []provider.Request
}

func (p *recordingProvider) Name() string { return p.name }
func (p *recordingProvider) Generate(_ context.Context, req provider.Request) (provider.Response, error) {
	p.mu.Lock()
	p.requests = append(p.requests, req)
	p.mu.Unlock()
	if p.release != nil {
		<-p.release
	}
	body, _ := json.Marshal(schema.Proposal{ID: p.name, Summary: "independent"})
	return provider.Response{Content: body, Usage: provider.Usage{InputTokens: 1, OutputTokens: 1}}, nil
}

func TestProposeStartsAllSeatsConcurrentlyAndKeepsPromptsIndependent(t *testing.T) {
	release := make(chan struct{})
	providers := []*recordingProvider{{name: "one", release: release}, {name: "two", release: release}, {name: "three", release: release}}
	reg := provider.NewRegistry(providers[0], providers[1], providers[2])
	e := NewEngine(reg, nil, Limits{Quorum: 2, Timeout: time.Second})
	result := make(chan []Generated[schema.Proposal], 1)
	go func() {
		got, _ := e.Propose(context.Background(), schema.TaskBrief{Requirement: "same requirement"}, []Seat{{ID: "s1", Provider: "one", Model: "m1"}, {ID: "s2", Provider: "two", Model: "m2"}, {ID: "s3", Provider: "three", Model: "m3"}})
		result <- got
	}()
	deadline := time.After(time.Second)
	for {
		count := 0
		for _, p := range providers {
			p.mu.Lock()
			count += len(p.requests)
			p.mu.Unlock()
		}
		if count == 3 {
			break
		}
		select {
		case <-deadline:
			t.Fatal("providers did not start concurrently")
		case <-time.After(time.Millisecond):
		}
	}
	close(release)
	proposals := <-result
	require.Len(t, proposals, 3)
	for i, p := range providers {
		p.mu.Lock()
		req := p.requests[0]
		p.mu.Unlock()
		require.Contains(t, req.Messages[0].Content, "same requirement")
		require.NotContains(t, req.Messages[0].Content, providers[(i+1)%3].name+" output")
		require.Equal(t, "Proposal "+string(rune('A'+i)), proposals[i].Seat.ProposalAlias)
	}
}

func TestReviewIsBlindAndNeverSelfReviews(t *testing.T) {
	providers := []*recordingProvider{{name: "one"}, {name: "two"}, {name: "three"}}
	reg := provider.NewRegistry(providers[0], providers[1], providers[2])
	e := NewEngine(reg, nil, Limits{})
	proposals := []Generated[schema.Proposal]{
		{Seat: Seat{ID: "s1", Provider: "one", Model: "m1", ProposalAlias: "Proposal A"}, Value: schema.Proposal{Summary: "alpha"}},
		{Seat: Seat{ID: "s2", Provider: "two", Model: "m2", ProposalAlias: "Proposal B"}, Value: schema.Proposal{Summary: "beta"}},
		{Seat: Seat{ID: "s3", Provider: "three", Model: "m3", ProposalAlias: "Proposal C"}, Value: schema.Proposal{Summary: "gamma"}},
	}
	reviews, err := e.Review(context.Background(), proposals, []Seat{{ID: "s1", Provider: "one", Model: "m1"}, {ID: "s2", Provider: "two", Model: "m2"}, {ID: "s3", Provider: "three", Model: "m3"}})
	require.NoError(t, err)
	require.Len(t, reviews, 6)
	for _, review := range reviews {
		require.NotEqual(t, review.Seat.ID, review.Value.ProposalAlias)
		require.NotContains(t, review.Value.ProposalAlias, "one")
	}
	for _, p := range providers {
		p.mu.Lock()
		for _, req := range p.requests {
			require.NotContains(t, req.Messages[0].Content, `"Provider":"one"`)
			require.NotContains(t, req.Messages[0].Content, `"Provider":"two"`)
		}
		p.mu.Unlock()
	}
}

func TestBuildExecutionPlanRejectsEmptyDecisionPlan(t *testing.T) {
	_, err := BuildExecutionPlan(schema.CouncilDecision{Plan: schema.ExecutionPlan{Version: 1}}, schema.RedTeamReport{}, []string{"task acceptance"})
	require.Error(t, err)
}

func TestBuildExecutionPlanUsesValidatedDecisionPlanAndTaskAcceptance(t *testing.T) {
	decision := schema.CouncilDecision{Plan: schema.ExecutionPlan{
		Version:              1,
		Patches:              []schema.Patch{{Path: "internal/example.go", UnifiedDiff: "@@ -1 +1 @@\n-old\n+new\n"}},
		Commands:             []schema.Command{{Executable: "go", Args: []string{"test", "./..."}, TimeoutSeconds: 30}},
		VerificationCommands: []schema.Command{{Executable: "go", Args: []string{"vet", "./..."}, TimeoutSeconds: 30}},
		Acceptance:           []string{"judge acceptance"},
	}}

	got, err := BuildExecutionPlan(decision, schema.RedTeamReport{}, []string{"task acceptance"})
	require.NoError(t, err)
	require.Equal(t, decision.Plan.Patches, got.Patches)
	require.Equal(t, decision.Plan.Commands, got.Commands)
	require.Equal(t, decision.Plan.VerificationCommands, got.VerificationCommands)
	require.Equal(t, []string{"task acceptance"}, got.Acceptance)
}

type judgeSequenceProvider struct {
	responses []provider.Response
	errors    []error
	requests  []provider.Request
}

type deadlineProvider struct {
	generate func(context.Context, provider.Request) (provider.Response, error)
}

func (model deadlineProvider) Name() string { return "deadline" }

func (model deadlineProvider) Generate(ctx context.Context, request provider.Request) (provider.Response, error) {
	return model.generate(ctx, request)
}

func TestDecisionStagesRespectTimeoutBudget(t *testing.T) {
	for _, stage := range []string{"judge", "judge repair", "redteam"} {
		for _, budget := range []struct {
			name   string
			stage  time.Duration
			parent time.Duration
		}{
			{name: "stage deadline", stage: 20 * time.Millisecond, parent: time.Second},
			{name: "earlier parent deadline", stage: time.Second, parent: 20 * time.Millisecond},
			{name: "unconfigured stage deadline", parent: 20 * time.Millisecond},
		} {
			t.Run(stage+"/"+budget.name, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), budget.parent)
				defer cancel()
				parentDeadline, _ := ctx.Deadline()
				var firstDeadline time.Time
				calls := 0
				model := deadlineProvider{generate: func(callContext context.Context, _ provider.Request) (provider.Response, error) {
					calls++
					deadline, present := callContext.Deadline()
					require.True(t, present)
					if budget.stage > 0 && budget.stage < budget.parent {
						if !deadline.Before(parentDeadline) {
							return provider.Response{}, errors.New("configured stage deadline was not applied")
						}
					} else {
						require.Equal(t, parentDeadline, deadline)
					}
					if stage == "judge repair" && calls == 1 {
						firstDeadline = deadline
						return provider.Response{Content: []byte("invalid decision")}, nil
					}
					if stage == "judge repair" {
						require.Equal(t, firstDeadline, deadline)
					}
					<-callContext.Done()
					return provider.Response{}, callContext.Err()
				}}
				engine := NewEngine(provider.NewRegistry(model), nil, Limits{Timeout: budget.stage})
				seat := Seat{ID: "decision", Provider: "deadline"}
				var err error
				if stage == "redteam" {
					_, err = engine.RedTeam(ctx, schema.CouncilDecision{}, seat)
				} else {
					_, err = engine.Judge(ctx, nil, nil, seat)
				}
				require.ErrorContains(t, err, context.DeadlineExceeded.Error())
				if stage == "judge repair" {
					require.Equal(t, 2, calls)
				} else {
					require.Equal(t, 1, calls)
				}
			})
		}
	}
}

func (model *judgeSequenceProvider) Name() string { return "judge" }

func (model *judgeSequenceProvider) Generate(_ context.Context, request provider.Request) (provider.Response, error) {
	index := len(model.requests)
	model.requests = append(model.requests, request)
	if index < len(model.errors) && model.errors[index] != nil {
		return provider.Response{}, model.errors[index]
	}
	if index >= len(model.responses) {
		return provider.Response{}, errors.New("unexpected judge request")
	}
	return model.responses[index], nil
}

func TestJudgeRepairPreservesDecisionContextAndStrictJSONContract(t *testing.T) {
	valid := []byte(`{"selected_aliases":["Proposal A"],"plan":{"version":1,"patches":[{"path":"message.txt","unified_diff":"@@ -1 +1 @@\n-before\n+after\n","before_hash":"expected-hash"}]}}`)
	initial := []byte("invalid initial decision")
	requestFailure := errors.New("provider unavailable")
	cases := []struct {
		name      string
		responses []provider.Response
		errors    []error
		calls     int
		wantError string
	}{
		{name: "valid initial decision", responses: []provider.Response{{Content: valid}}, calls: 1},
		{name: "repair succeeds", responses: []provider.Response{{Content: initial}, {Content: valid}}, calls: 2},
		{name: "repair remains invalid", responses: []provider.Response{{Content: initial}, {Content: []byte("still invalid")}}, calls: 2, wantError: "judge repair response JSON decode"},
		{name: "repair remains fenced", responses: []provider.Response{{Content: initial}, {Content: []byte("```json\n" + string(valid) + "\n```")}}, calls: 2, wantError: "judge repair response JSON decode"},
		{name: "initial provider failure", errors: []error{requestFailure}, calls: 1, wantError: "provider unavailable"},
		{name: "repair provider failure", responses: []provider.Response{{Content: initial}}, errors: []error{nil, requestFailure}, calls: 2, wantError: "judge response repair request failed"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			model := &judgeSequenceProvider{responses: test.responses, errors: test.errors}
			engine := NewEngine(provider.NewRegistry(model), nil, Limits{})
			proposals := []Generated[schema.Proposal]{{Seat: Seat{ID: "proposer"}, Value: schema.Proposal{Summary: "fixture-only proposal"}}}

			decision, err := engine.Judge(context.Background(), proposals, nil, Seat{ID: "judge", Provider: "judge", Model: "free"})

			if test.wantError != "" {
				require.ErrorContains(t, err, test.wantError)
				if test.calls == 2 {
					require.ErrorIs(t, err, ErrInvalidArtifact)
				}
			} else {
				require.NoError(t, err)
				require.Equal(t, 1, decision.Value.Plan.Version)
				require.Equal(t, "message.txt", decision.Value.Plan.Patches[0].Path)
			}
			require.Len(t, model.requests, test.calls)
			if test.calls == 2 {
				repair := model.requests[1]
				require.Len(t, repair.Messages, 3)
				require.Equal(t, model.requests[0].Messages[0], repair.Messages[0])
				require.Equal(t, "assistant", repair.Messages[1].Role)
				require.Equal(t, string(initial), repair.Messages[1].Content)
				require.Equal(t, "user", repair.Messages[2].Role)
				require.Contains(t, repair.Messages[2].Content, `"plan":{"version":1`)
				require.Contains(t, repair.Messages[2].Content, "without Markdown fences or surrounding text")
			}
		})
	}
}

func TestRedTeamPromptExplainsNativePatchPreconditions(t *testing.T) {
	model := &judgeSequenceProvider{responses: []provider.Response{{Content: []byte(`{"blocking":[],"non_blocking":[],"recommendation":"proceed"}`)}}}
	engine := NewEngine(provider.NewRegistry(model), nil, Limits{})
	decision := schema.CouncilDecision{Plan: schema.ExecutionPlan{
		Version: 1,
		Patches: []schema.Patch{{Path: "message.txt", UnifiedDiff: "@@ -1 +1 @@\n-before\n+after\n", BeforeHash: "expected-hash"}},
	}}

	_, err := engine.RedTeam(context.Background(), decision, Seat{ID: "red-team", Provider: "judge", Model: "m1"})
	require.NoError(t, err)

	require.Len(t, model.requests, 1)
	prompt := model.requests[0].Messages[0].Content
	require.Contains(t, prompt, "Runner checks each nonempty before_hash against the current file bytes before writing any patch")
	require.Contains(t, prompt, "verification_commands run after patches and commands, not before patches")
	require.Contains(t, prompt, "Empty commands or verification_commands alone are not blocking findings")
	require.Contains(t, prompt, "Report concrete remaining risks")
	require.Contains(t, prompt, `"blocking":[]`)
	require.NotContains(t, prompt, `"blocking":["blocking finding"]`)
}

func TestBuildExecutionPlanAcceptsPatchOnlyWithNativeHashPrecondition(t *testing.T) {
	decision := schema.CouncilDecision{Plan: schema.ExecutionPlan{
		Version: 1,
		Patches: []schema.Patch{{Path: "message.txt", UnifiedDiff: "@@ -1 +1 @@\n-before\n+after\n", BeforeHash: "expected-hash"}},
	}}

	plan, err := BuildExecutionPlan(decision, schema.RedTeamReport{}, []string{"message.txt contains after followed by LF"})

	require.NoError(t, err)
	require.Equal(t, decision.Plan.Patches, plan.Patches)
	require.Empty(t, plan.Commands)
	require.Empty(t, plan.VerificationCommands)
}

func TestBuildExecutionPlanRejectsRedTeamBlockers(t *testing.T) {
	decision := schema.CouncilDecision{Plan: schema.ExecutionPlan{Version: 1, Commands: []schema.Command{{Executable: "go", TimeoutSeconds: 30}}}}
	_, err := BuildExecutionPlan(decision, schema.RedTeamReport{Blocking: []string{"unsafe"}}, nil)
	require.Error(t, err)
}

func TestProposeIncludesWorkspaceFilesInPrompt(t *testing.T) {
	p := &recordingProvider{name: "one"}
	e := NewEngine(provider.NewRegistry(p), nil, Limits{})
	_, err := e.Propose(context.Background(), schema.TaskBrief{
		Requirement:    "add a test",
		WorkspaceFiles: []schema.WorkspaceFile{{Path: "internal/example.go", Content: "package example"}},
	}, []Seat{{ID: "s1", Provider: "one", Model: "m1"}})
	require.NoError(t, err)
	p.mu.Lock()
	defer p.mu.Unlock()
	require.Contains(t, p.requests[0].Messages[0].Content, "internal/example.go")
	require.Contains(t, p.requests[0].Messages[0].Content, "package example")
}

func TestProposeRejectsWorkspaceFilesOutsideContextEnvelopeBeforeProvider(t *testing.T) {
	maxFileBytes := 64 << 10
	cases := []struct {
		name  string
		files []schema.WorkspaceFile
	}{
		{
			name:  "more than 200 files",
			files: make([]schema.WorkspaceFile, 201),
		},
		{
			name:  "file content larger than 64 KiB",
			files: []schema.WorkspaceFile{{Path: "large.go", Content: strings.Repeat("x", maxFileBytes+1)}},
		},
		{
			name: "combined UTF-8 content larger than 2 MiB",
			files: func() []schema.WorkspaceFile {
				files := make([]schema.WorkspaceFile, 33)
				for i := range files {
					files[i] = schema.WorkspaceFile{Path: "file.go", Content: strings.Repeat("x", maxFileBytes)}
				}
				return files
			}(),
		},
		{
			name:  "absolute workspace path",
			files: []schema.WorkspaceFile{{Path: `C:\\outside.go`, Content: "package outside"}},
		},
		{
			name:  "workspace path traversal",
			files: []schema.WorkspaceFile{{Path: `..\\outside.go`, Content: "package outside"}},
		},
		{
			name:  "invalid UTF-8 workspace content",
			files: []schema.WorkspaceFile{{Path: "internal/example.go", Content: string([]byte{0xff})}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := &recordingProvider{name: "one"}
			e := NewEngine(provider.NewRegistry(p), nil, Limits{})

			_, err := e.Propose(context.Background(), schema.TaskBrief{WorkspaceFiles: tc.files}, []Seat{{ID: "s1", Provider: "one", Model: "m1"}})

			require.Error(t, err)
			p.mu.Lock()
			defer p.mu.Unlock()
			require.Empty(t, p.requests)
		})
	}
}

func TestBuildExecutionPlanRejectsInvalidPlanFields(t *testing.T) {
	validCommand := schema.Command{Executable: "go", TimeoutSeconds: 30}
	cases := []struct {
		name string
		plan schema.ExecutionPlan
	}{
		{name: "nonpositive version", plan: schema.ExecutionPlan{Version: 0, Commands: []schema.Command{validCommand}}},
		{name: "absolute patch path", plan: schema.ExecutionPlan{Version: 1, Patches: []schema.Patch{{Path: `C:\\outside.go`}}}},
		{name: "traversal patch path", plan: schema.ExecutionPlan{Version: 1, Patches: []schema.Patch{{Path: "../outside.go"}}}},
		{name: "empty patch path", plan: schema.ExecutionPlan{Version: 1, Patches: []schema.Patch{{Path: " "}}}},
		{name: "blank command executable", plan: schema.ExecutionPlan{Version: 1, Commands: []schema.Command{{Executable: " ", TimeoutSeconds: 30}}}},
		{name: "nonpositive command timeout", plan: schema.ExecutionPlan{Version: 1, Commands: []schema.Command{{Executable: "go", TimeoutSeconds: 0}}}},
		{name: "blank verification executable", plan: schema.ExecutionPlan{Version: 1, Commands: []schema.Command{validCommand}, VerificationCommands: []schema.Command{{Executable: " ", TimeoutSeconds: 30}}}},
		{name: "nonpositive verification timeout", plan: schema.ExecutionPlan{Version: 1, Commands: []schema.Command{validCommand}, VerificationCommands: []schema.Command{{Executable: "go", TimeoutSeconds: -1}}}},
		{name: "absolute command work directory", plan: schema.ExecutionPlan{Version: 1, Commands: []schema.Command{{Executable: "go", TimeoutSeconds: 30, WorkDir: `C:\\outside`}}}},
		{name: "traversal command work directory", plan: schema.ExecutionPlan{Version: 1, Commands: []schema.Command{{Executable: "go", TimeoutSeconds: 30, WorkDir: `..\\outside`}}}},
		{name: "absolute verification work directory", plan: schema.ExecutionPlan{Version: 1, Commands: []schema.Command{validCommand}, VerificationCommands: []schema.Command{{Executable: "go", TimeoutSeconds: 30, WorkDir: `C:\\outside`}}}},
		{name: "traversal verification work directory", plan: schema.ExecutionPlan{Version: 1, Commands: []schema.Command{validCommand}, VerificationCommands: []schema.Command{{Executable: "go", TimeoutSeconds: 30, WorkDir: `..\\outside`}}}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := BuildExecutionPlan(schema.CouncilDecision{Plan: tc.plan}, schema.RedTeamReport{}, nil)
			require.Error(t, err)
		})
	}
}
