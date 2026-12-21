package group

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	store "github.com/aicouncil/aicouncil/internal/storage/sqlite"
)

// P6 test harness: same shape as newEnv (project store over a temp file —
// no in-memory DSN dependency), plus the requirement repo and a fake
// ProviderInvoker wired in, and the *gorm.DB kept for ledger assertions.

type fakeProvider struct {
	mu    sync.Mutex
	calls int
	fn    func(call int, req InvokeRequest) (InvokeResult, error)
}

func (f *fakeProvider) Generate(_ context.Context, req InvokeRequest) (InvokeResult, error) {
	f.mu.Lock()
	f.calls++
	n := f.calls
	f.mu.Unlock()
	if f.fn != nil {
		return f.fn(n, req)
	}
	return InvokeResult{Content: validPlanJSON, InputTokens: 100, OutputTokens: 50}, nil
}

func (f *fakeProvider) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

type failingAIModelDirectory struct{ err error }

func (f failingAIModelDirectory) GetAIModel(context.Context, string, string) (AIModelInfo, error) {
	return AIModelInfo{}, f.err
}

func (f failingAIModelDirectory) FindAIModelByHandle(context.Context, string, string) (AIModelInfo, error) {
	return AIModelInfo{}, f.err
}

func (f failingAIModelDirectory) SearchAIModels(context.Context, string, int, string) ([]AIModelInfo, error) {
	return nil, f.err
}

const validPlanJSON = `{"version":1,"commands":[{"executable":"echo","args":["hi"],"timeout_seconds":60,"purpose":"demo"}]}`

type p6testEnv struct {
	svc   *Service
	prov  *fakeProvider
	clock *time.Time
	repo  *store.GroupRepo
	reqs  *store.RequirementRepo
}

func newP6Env(t *testing.T) *p6testEnv {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "group-p6-test.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		sqlDB, _ := db.DB()
		_ = sqlDB.Close()
	})
	ws := &fakeWS{archived: map[string]bool{}}
	audit := &fakeAudit{}
	models := fakeModels{
		"aim_1": {ID: "aim_1", Handle: "claude-x", DisplayName: "Claude X", Model: "claude-x-1", ProviderName: "anthropic", Status: "active", WorkspaceStatus: "ready"},
		"aim_2": {ID: "aim_2", Handle: "gpt-y", DisplayName: "GPT Y", Model: "gpt-y-1", ProviderName: "openai", Status: "active", WorkspaceStatus: "ready"},
		"aim_3": {ID: "aim_3", Handle: "off-z", DisplayName: "Off Z", Model: "off-z-1", Status: "disabled"},
	}
	users := fakeUsers{
		"u_alice": {ID: "u_alice", Username: "alice", DisplayName: "Alice"},
		"u_bob":   {ID: "u_bob", Username: "bob", DisplayName: "Bob"},
		"u_eve":   {ID: "u_eve", Username: "eve", DisplayName: "Eve"},
		"u_v":     {ID: "u_v", Username: "vera", DisplayName: "Vera"},
	}
	prov := &fakeProvider{}
	repo := store.NewGroupRepo(db)
	reqs := store.NewRequirementRepo(db)
	svc := NewService(repo, reqs, ws, models, prov, users, audit, NewHub(64))
	clock := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return clock }
	return &p6testEnv{svc: svc, prov: prov, clock: &clock, repo: repo, reqs: reqs}
}

func (e *p6testEnv) mkGroup(t *testing.T, budget map[string]any) *GroupDetail {
	t.Helper()
	g, err := e.svc.CreateGroup(context.Background(), alice, CreateGroupInput{
		Name: "Team", Budget: budget,
		Members: []AddMemberInput{
			{MemberType: MemberUser, UserID: "u_bob", GroupRole: RoleOperator},
			{MemberType: MemberAI, AIModelID: "aim_1"},
		}})
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// drain runs the worker synchronously until no job is claimable.
func (e *p6testEnv) drain(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	for i := 0; i < 50; i++ {
		job, err := e.svc.claimNext(ctx, "wtest")
		if err != nil {
			t.Fatal(err)
		}
		if job == nil {
			return
		}
		if err := e.svc.runProposalJob(ctx, "wtest", job); err != nil {
			t.Fatal(err)
		}
	}
	t.Fatal("drain did not quiesce")
}

func (e *p6testEnv) onlyRequirement(t *testing.T, gid string) RequirementView {
	t.Helper()
	page, err := e.svc.ListRequirements(context.Background(), alice, gid, ListRequirementsInput{})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 {
		t.Fatalf("requirements = %d, want 1", len(page.Items))
	}
	return page.Items[0]
}

var dispatchSeq int64

func dispatch(t *testing.T, e *p6testEnv, actor Actor, gid, body string) *PostMessageResult {
	t.Helper()
	n := atomic.AddInt64(&dispatchSeq, 1)
	res, err := e.svc.PostMessage(context.Background(), actor, gid, PostMessageInput{
		BodyMD: body, ClientMsgID: "cm-dispatch-" + strconv.FormatInt(n, 10), Intent: "dispatch",
	})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestDispatchCreatesRequirementCardAndProposal(t *testing.T) {
	e := newP6Env(t)
	ctx := context.Background()
	g := e.mkGroup(t, nil)

	res := dispatch(t, e, alice, g.ID, "@claude-x please plan the migration")
	req := e.onlyRequirement(t, g.ID)
	if req.State != ReqDispatched {
		t.Fatalf("state = %s, want dispatched", req.State)
	}
	if req.AssigneeAIModelID != "aim_1" || req.AssigneeHandle != "claude-x" {
		t.Fatalf("assignee = %s/%s", req.AssigneeAIModelID, req.AssigneeHandle)
	}
	if req.AnchorMessageID != res.Message.ID {
		t.Fatalf("anchor = %s, want %s", req.AnchorMessageID, res.Message.ID)
	}
	if req.Job == nil || req.Job.State != "queued" {
		t.Fatalf("job = %+v, want queued", req.Job)
	}
	// The dispatch card follows the anchor in the stream.
	msgs, err := e.svc.ListMessages(ctx, alice, g.ID, ListMessagesInput{RequirementID: req.ID, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	foundCard := false
	for _, m := range msgs.Items {
		if m.Kind == KindDispatchCard && m.RequirementID == req.ID {
			foundCard = true
		}
	}
	if !foundCard {
		t.Fatalf("no dispatch card in stream: %+v", msgs.Items)
	}

	e.drain(t)
	req = e.onlyRequirement(t, g.ID)
	if req.State != ReqProposed {
		t.Fatalf("state = %s, want proposed (failure: %s %s)", req.State, req.FailureCode, req.FailureDetail)
	}
	if req.Proposal == nil || len(req.Proposal.Plan.Commands) != 1 {
		t.Fatalf("proposal = %+v", req.Proposal)
	}
	if e.prov.callCount() != 1 {
		t.Fatalf("provider calls = %d, want 1", e.prov.callCount())
	}
}

func TestRequirementViewMissingJobIsOptionalButStorageErrorsFailClosed(t *testing.T) {
	ctx := context.Background()
	e := newP6Env(t)
	g := e.mkGroup(t, nil)
	dispatch(t, e, alice, g.ID, "@claude-x please plan the migration")
	reqs, _, err := e.reqs.ListRequirements(ctx, store.RequirementFilter{GroupID: g.ID})
	if err != nil || len(reqs) != 1 {
		t.Fatalf("requirements = %d, err = %v, want one requirement", len(reqs), err)
	}
	if err := e.repo.DB().Where("requirement_id = ?", reqs[0].ID).Delete(&store.GroupJobRecord{}).Error; err != nil {
		t.Fatal(err)
	}
	view, err := e.svc.GetRequirement(ctx, alice, g.ID, reqs[0].ID)
	if err != nil {
		t.Fatalf("missing optional job should not hide requirement: %v", err)
	}
	if view.Job != nil {
		t.Fatalf("job view = %+v, want nil for missing job", view.Job)
	}

	e2 := newP6Env(t)
	g2 := e2.mkGroup(t, nil)
	dispatch(t, e2, alice, g2.ID, "@claude-x please plan the migration")
	reqs2, _, err := e2.reqs.ListRequirements(ctx, store.RequirementFilter{GroupID: g2.ID})
	if err != nil || len(reqs2) != 1 {
		t.Fatalf("requirements = %d, err = %v, want one requirement", len(reqs2), err)
	}
	if err := e2.repo.DB().Migrator().DropTable(&store.GroupJobRecord{}); err != nil {
		t.Fatal(err)
	}
	if _, err := e2.svc.GetRequirement(ctx, alice, g2.ID, reqs2[0].ID); err == nil {
		t.Fatal("storage failure while loading optional job must not be swallowed")
	}
}

func TestDispatchFanOutTwoAIs(t *testing.T) {
	e := newP6Env(t)
	ctx := context.Background()
	g := e.mkGroup(t, nil)
	if _, err := e.svc.AddMember(ctx, alice, g.ID, AddMemberInput{MemberType: MemberAI, AIModelID: "aim_2"}); err != nil {
		t.Fatal(err)
	}
	dispatch(t, e, alice, g.ID, "@claude-x and @gpt-y both plan this")
	page, err := e.svc.ListRequirements(ctx, alice, g.ID, ListRequirementsInput{})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 2 {
		t.Fatalf("requirements = %d, want 2 (fan-out)", len(page.Items))
	}
	e.drain(t)
	page, _ = e.svc.ListRequirements(ctx, alice, g.ID, ListRequirementsInput{})
	for _, r := range page.Items {
		if r.State != ReqProposed {
			t.Fatalf("requirement %s state = %s, want proposed", r.ID, r.State)
		}
	}
}

func TestDispatchRequiresOneAIMention(t *testing.T) {
	e := newP6Env(t)
	g := e.mkGroup(t, nil)
	for _, body := range []string{"please plan this, no mentions", "@bob please plan this"} {
		_, err := e.svc.PostMessage(context.Background(), alice, g.ID, PostMessageInput{
			BodyMD: body, ClientMsgID: "cm-x-" + body[:4], Intent: "dispatch"})
		if code(err) != "no_ai_mention" {
			t.Fatalf("body %q: err = %v, want no_ai_mention", body, err)
		}
	}
}

func TestDispatchForbiddenForViewer(t *testing.T) {
	e := newP6Env(t)
	ctx := context.Background()
	g := e.mkGroup(t, nil)
	if _, err := e.svc.AddMember(ctx, alice, g.ID, AddMemberInput{MemberType: MemberUser, UserID: "u_v", GroupRole: RoleViewer}); err != nil {
		t.Fatal(err)
	}
	vera := Actor{UserID: "u_v"}
	if _, err := e.svc.PostMessage(ctx, vera, g.ID, PostMessageInput{BodyMD: "hello", ClientMsgID: "cm-v1"}); err != nil {
		t.Fatalf("viewer chat: %v", err)
	}
	_, err := e.svc.PostMessage(ctx, vera, g.ID, PostMessageInput{
		BodyMD: "@claude-x plan this", ClientMsgID: "cm-v2", Intent: "dispatch"})
	if code(err) != "dispatch_forbidden" {
		t.Fatalf("viewer dispatch err = %v, want dispatch_forbidden", err)
	}
	_, err = e.svc.PostMessage(ctx, eve, g.ID, PostMessageInput{
		BodyMD: "@claude-x plan this", ClientMsgID: "cm-e1", Intent: "dispatch"})
	if code(err) != "group_not_found" {
		t.Fatalf("non-member dispatch err = %v, want group_not_found", err)
	}
}

func TestProposalInvalidJSONRepairedOnce(t *testing.T) {
	e := newP6Env(t)
	g := e.mkGroup(t, nil)
	e.prov.fn = func(call int, req InvokeRequest) (InvokeResult, error) {
		if call == 1 {
			return InvokeResult{Content: "sure! here is the plan: ...", InputTokens: 10, OutputTokens: 5}, nil
		}
		return InvokeResult{Content: validPlanJSON, InputTokens: 10, OutputTokens: 5}, nil
	}
	dispatch(t, e, alice, g.ID, "@claude-x plan it")
	e.drain(t)
	req := e.onlyRequirement(t, g.ID)
	if req.State != ReqProposed {
		t.Fatalf("state = %s, want proposed after repair", req.State)
	}
	if e.prov.callCount() != 2 {
		t.Fatalf("provider calls = %d, want 2 (initial + one repair)", e.prov.callCount())
	}
	spend, err := e.reqs.GroupSpend(context.Background(), g.ID, req.ID)
	if err != nil {
		t.Fatal(err)
	}
	if spend.Invocations != 2 {
		t.Fatalf("ledger invocations = %d, want 2", spend.Invocations)
	}
}

func TestProposalInvalidPlanFailsWithoutRepair(t *testing.T) {
	e := newP6Env(t)
	g := e.mkGroup(t, nil)
	e.prov.fn = func(call int, req InvokeRequest) (InvokeResult, error) {
		return InvokeResult{Content: `{"version":1,"patches":[],"commands":[]}`, InputTokens: 10, OutputTokens: 5}, nil
	}
	dispatch(t, e, alice, g.ID, "@claude-x plan it")
	e.drain(t)
	req := e.onlyRequirement(t, g.ID)
	if req.State != ReqProposalFailed || req.FailureCode != FailInvalidPlan {
		t.Fatalf("state/code = %s/%s, want proposal_failed/invalid_plan", req.State, req.FailureCode)
	}
	if !strings.Contains(req.FailureDetail, "empty_plan") {
		t.Fatalf("detail = %q, want empty_plan issue", req.FailureDetail)
	}
	if e.prov.callCount() != 1 {
		t.Fatalf("provider calls = %d, want 1 (no repair for parseable-but-invalid plans)", e.prov.callCount())
	}
}

func TestProposalFailureEventsPublishBeforeConcurrentRetry(t *testing.T) {
	e := newP6Env(t)
	ctx := context.Background()
	g := e.mkGroup(t, nil)
	e.prov.fn = func(int, InvokeRequest) (InvokeResult, error) {
		return InvokeResult{Content: `{"version":1,"patches":[],"commands":[]}`}, nil
	}
	sub := e.svc.Hub().Subscribe(g.ID, alice.UserID)
	defer sub.Close()
	dispatch(t, e, alice, g.ID, "@claude-x fail then retry")
	view := e.onlyRequirement(t, g.ID)
	job, err := e.svc.claimNext(ctx, "wpublish")
	if err != nil || job == nil {
		t.Fatalf("claim proposal job = %v, %v", job, err)
	}

	committed := make(chan struct{})
	releasePublish := make(chan struct{})
	e.svc.beforeProposalEventsPublish = func() {
		close(committed)
		<-releasePublish
	}
	workerDone := make(chan error, 1)
	go func() { workerDone <- e.svc.runProposalJob(ctx, "wpublish", job) }()
	select {
	case <-committed:
	case <-time.After(5 * time.Second):
		t.Fatal("proposal failure transaction did not reach event publication")
	}

	retryStarted := make(chan struct{})
	retryDone := make(chan error, 1)
	go func() {
		close(retryStarted)
		_, err := e.svc.RetryRequirement(ctx, alice, g.ID, view.ID)
		retryDone <- err
	}()
	<-retryStarted
	select {
	case err := <-retryDone:
		t.Fatalf("retry completed before earlier failure events were published: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(releasePublish)
	if err := <-workerDone; err != nil {
		t.Fatal(err)
	}
	if err := <-retryDone; err != nil {
		t.Fatal(err)
	}

	lastSeq := int64(0)
	for {
		select {
		case ev := <-sub.C:
			if ev.Seq <= lastSeq {
				t.Fatalf("live events out of sequence: got %d after %d", ev.Seq, lastSeq)
			}
			lastSeq = ev.Seq
		default:
			return
		}
	}
}

func TestProposalProviderDownRetriesThenFails(t *testing.T) {
	e := newP6Env(t)
	ctx := context.Background()
	g := e.mkGroup(t, nil)
	e.prov.fn = func(call int, req InvokeRequest) (InvokeResult, error) {
		return InvokeResult{}, errors.New("connection refused")
	}
	dispatch(t, e, alice, g.ID, "@claude-x plan it")
	for i := 0; i < 12; i++ {
		e.drain(t)
		req := e.onlyRequirement(t, g.ID)
		if req.State == ReqFailed {
			if req.FailureCode != FailProviderError {
				t.Fatalf("failure code = %s, want provider_unavailable", req.FailureCode)
			}
			if e.prov.callCount() != 3 {
				t.Fatalf("provider calls = %d, want 3 (max attempts)", e.prov.callCount())
			}
			return
		}
		*e.clock = e.clock.Add(31 * time.Second) // outrun the retry backoff
		_ = e.svc.requeueExpired(ctx)
	}
	t.Fatal("requirement never failed after retries")
}

func TestDispatchOverBudgetFailsWithZeroCalls(t *testing.T) {
	e := newP6Env(t)
	g := e.mkGroup(t, map[string]any{"token_cap": 10})
	dispatch(t, e, alice, g.ID, "@claude-x plan the whole migration in detail")
	e.drain(t)
	req := e.onlyRequirement(t, g.ID)
	if req.State != ReqFailed || req.FailureCode != FailBudgetExhausted {
		t.Fatalf("state/code = %s/%s, want failed/budget_exhausted", req.State, req.FailureCode)
	}
	if e.prov.callCount() != 0 {
		t.Fatalf("provider calls = %d, want 0 (pre-flight must run first)", e.prov.callCount())
	}
}

func TestCancelThenRetryRules(t *testing.T) {
	e := newP6Env(t)
	ctx := context.Background()
	g := e.mkGroup(t, nil)
	dispatch(t, e, alice, g.ID, "@claude-x plan it")
	req := e.onlyRequirement(t, g.ID)

	cancelled, err := e.svc.CancelRequirement(ctx, alice, g.ID, req.ID, "no longer needed")
	if err != nil {
		t.Fatal(err)
	}
	if cancelled.State != ReqCancelled {
		t.Fatalf("state = %s, want cancelled", cancelled.State)
	}
	if _, err := e.svc.RetryRequirement(ctx, alice, g.ID, req.ID); code(err) != "requirement_state_conflict" {
		t.Fatalf("retry cancelled err = %v, want requirement_state_conflict", err)
	}
	// Bob did not request it and cannot manage: forbidden.
	dispatch(t, e, alice, g.ID, "@claude-x plan another thing")
	page, _ := e.svc.ListRequirements(ctx, alice, g.ID, ListRequirementsInput{})
	var other *RequirementView
	for i := range page.Items {
		if page.Items[i].ID != req.ID {
			other = &page.Items[i]
		}
	}
	if _, err := e.svc.CancelRequirement(ctx, bob, g.ID, other.ID, "not mine"); code(err) != "forbidden" {
		t.Fatalf("bob cancel err = %v, want forbidden", err)
	}
}

func TestRetryFailedRequirementReproposes(t *testing.T) {
	e := newP6Env(t)
	ctx := context.Background()
	g := e.mkGroup(t, nil)
	e.prov.fn = func(call int, req InvokeRequest) (InvokeResult, error) {
		if call == 1 {
			return InvokeResult{Content: `{"version":1,"patches":[],"commands":[]}`}, nil
		}
		return InvokeResult{Content: validPlanJSON}, nil
	}
	dispatch(t, e, alice, g.ID, "@claude-x plan it")
	e.drain(t)
	req := e.onlyRequirement(t, g.ID)
	if req.State != ReqProposalFailed {
		t.Fatalf("state = %s, want proposal_failed", req.State)
	}
	retried, err := e.svc.RetryRequirement(ctx, alice, g.ID, req.ID)
	if err != nil {
		t.Fatal(err)
	}
	if retried.State != ReqDispatched {
		t.Fatalf("state after retry = %s, want dispatched", retried.State)
	}
	e.drain(t)
	req = e.onlyRequirement(t, g.ID)
	if req.State != ReqProposed {
		t.Fatalf("state = %s, want proposed", req.State)
	}
}

func TestProposalFailureFromCancelledLeaseCannotRewriteRequirement(t *testing.T) {
	e := newP6Env(t)
	ctx := context.Background()
	g := e.mkGroup(t, nil)
	dispatch(t, e, alice, g.ID, "@claude-x cancel while the worker is active")
	view := e.onlyRequirement(t, g.ID)
	req, err := e.reqs.GetRequirement(ctx, view.ID)
	if err != nil {
		t.Fatal(err)
	}
	job, err := e.svc.claimNext(ctx, "worker-old")
	if err != nil || job == nil {
		t.Fatalf("claim = %v, %v", job, err)
	}

	if _, err := e.svc.CancelRequirement(ctx, alice, g.ID, req.ID, "cancelled by requester"); err != nil {
		t.Fatal(err)
	}
	err = e.svc.failAndComplete(ctx, "worker-old", job, req, FailInvalidPlan, "late invalid reply")
	if !errors.Is(err, store.ErrJobLeaseLost) {
		t.Fatalf("stale failure err = %v, want ErrJobLeaseLost", err)
	}
	current, err := e.reqs.GetRequirement(ctx, req.ID)
	if err != nil {
		t.Fatal(err)
	}
	if current.State != ReqCancelled || current.FailureCode != "" {
		t.Fatalf("stale worker changed cancelled requirement: state=%s code=%s", current.State, current.FailureCode)
	}
	storedJob, err := e.reqs.GetJob(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if storedJob.State != "cancelled" {
		t.Fatalf("job state = %s, want cancelled", storedJob.State)
	}
}

func TestProposalTransientLookupErrorsAreNotFinalized(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name   string
		before func(*testing.T, *p6testEnv)
	}{
		{
			name: "member query",
			before: func(t *testing.T, e *p6testEnv) {
				t.Helper()
				if err := e.repo.DB().Migrator().DropTable(&store.ChatGroupMemberRecord{}); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "model directory query",
			before: func(_ *testing.T, e *p6testEnv) {
				e.svc.models = failingAIModelDirectory{err: errors.New("temporary model directory failure")}
			},
		},
		{
			name: "message context query",
			before: func(t *testing.T, e *p6testEnv) {
				t.Helper()
				if err := e.repo.DB().Migrator().DropTable(&store.ChatMessageRecord{}); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "revision feedback query",
			before: func(t *testing.T, e *p6testEnv) {
				t.Helper()
				if err := e.repo.DB().Migrator().DropTable(&store.RequirementProposalRecord{}); err != nil {
					t.Fatal(err)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newP6Env(t)
			g := e.mkGroup(t, nil)
			dispatch(t, e, alice, g.ID, "@claude-x plan with context")
			view := e.onlyRequirement(t, g.ID)
			job, err := e.svc.claimNext(ctx, "wtransient")
			if err != nil || job == nil {
				t.Fatalf("claim = %v, %v", job, err)
			}
			tc.before(t, e)
			if err := e.svc.runProposalJob(ctx, "wtransient", job); err == nil {
				t.Fatal("proposal worker swallowed a transient lookup error")
			}
			current, err := e.reqs.GetRequirement(ctx, view.ID)
			if err != nil {
				t.Fatal(err)
			}
			if current.State != ReqProposing || current.FailureCode != "" {
				t.Fatalf("transient lookup error finalized requirement: state=%s failure=%s", current.State, current.FailureCode)
			}
			if calls := e.prov.callCount(); calls != 0 {
				t.Fatalf("provider calls = %d after lookup error, want 0", calls)
			}
		})
	}
}

func TestRequirementViewDoesNotSwallowJobQueryError(t *testing.T) {
	e := newP6Env(t)
	g := e.mkGroup(t, nil)
	dispatch(t, e, alice, g.ID, "@claude-x check durable job status")
	_ = e.onlyRequirement(t, g.ID) // confirm the view is readable before fault injection
	if err := e.repo.DB().Migrator().DropTable(&store.GroupJobRecord{}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.ListRequirements(context.Background(), alice, g.ID, ListRequirementsInput{}); err == nil {
		t.Fatal("requirement list returned a partial success after job query failure")
	}
}

func TestOldFailedProposalFinalizerCannotFailRetriedGenerationAndIsIdempotent(t *testing.T) {
	e := newP6Env(t)
	ctx := context.Background()
	g := e.mkGroup(t, nil)
	dispatch(t, e, alice, g.ID, "@claude-x retry after a failed proposal")
	view := e.onlyRequirement(t, g.ID)
	req, err := e.reqs.GetRequirement(ctx, view.ID)
	if err != nil {
		t.Fatal(err)
	}
	oldJob, err := e.reqs.GetJobForRequirement(ctx, req.ID)
	if err != nil {
		t.Fatal(err)
	}
	if oldJob.WorkflowGeneration != req.WorkflowGeneration {
		t.Fatalf("initial job generation=%d requirement generation=%d", oldJob.WorkflowGeneration, req.WorkflowGeneration)
	}
	if err := e.repo.DB().Model(&store.GroupJobRecord{}).Where("id = ?", oldJob.ID).Updates(map[string]any{
		"state": "failed", "lease_epoch": int64(1), "attempts": 3, "last_error": "provider exhausted", "finished_at": *e.clock,
	}).Error; err != nil {
		t.Fatal(err)
	}
	ok, err := e.reqs.UpdateRequirementState(ctx, req.ID, []string{ReqDispatched}, req.Version, map[string]any{
		"state": ReqFailed, "failure_code": FailProviderError, "failure_detail": "provider exhausted",
		"terminal_at": *e.clock, "state_changed_at": *e.clock, "updated_at": *e.clock,
	})
	if err != nil || !ok {
		t.Fatalf("prepare failed requirement: ok=%v err=%v", ok, err)
	}
	oldJob, err = e.reqs.GetJob(ctx, oldJob.ID)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := e.svc.RetryRequirement(ctx, alice, g.ID, req.ID); err != nil {
		t.Fatal(err)
	}
	retried, err := e.reqs.GetRequirement(ctx, req.ID)
	if err != nil {
		t.Fatal(err)
	}
	var newJob store.GroupJobRecord
	if err := e.repo.DB().Where("requirement_id = ? AND workflow_generation = ?", req.ID, retried.WorkflowGeneration).Take(&newJob).Error; err != nil {
		t.Fatal(err)
	}
	if retried.State != ReqDispatched || retried.WorkflowGeneration != req.WorkflowGeneration+1 || newJob.WorkflowGeneration != retried.WorkflowGeneration {
		t.Fatalf("retry generation mismatch: requirement=%+v job=%+v", retried, newJob)
	}

	for i := 0; i < 2; i++ { // first recovery, then replay after a simulated post-commit crash
		if err := e.svc.finalizeFailedProposalJob(ctx, oldJob, FailProviderError, "stale failure"); err != nil {
			t.Fatal(err)
		}
	}
	after, err := e.reqs.GetRequirement(ctx, req.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.State != ReqDispatched || after.WorkflowGeneration != retried.WorkflowGeneration || after.FailureCode != "" {
		t.Fatalf("old finalizer overwrote retried generation: state=%s generation=%d code=%s", after.State, after.WorkflowGeneration, after.FailureCode)
	}
	var failureCards int64
	if err := e.repo.DB().Model(&store.ChatMessageRecord{}).
		Where("requirement_id = ? AND kind = ? AND status = ?", req.ID, KindProposalCard, "final").Count(&failureCards).Error; err != nil {
		t.Fatal(err)
	}
	if failureCards != 0 {
		t.Fatalf("stale finalizer created %d proposal failure cards", failureCards)
	}
	finalized, err := e.reqs.GetJob(ctx, oldJob.ID)
	if err != nil {
		t.Fatal(err)
	}
	if finalized.FinalizedAt == nil {
		t.Fatal("stale failed job was not durably finalized")
	}
}

func TestJobSerializationPerAssignee(t *testing.T) {
	e := newP6Env(t)
	ctx := context.Background()
	g := e.mkGroup(t, nil)
	dispatch(t, e, alice, g.ID, "@claude-x first task")
	dispatch(t, e, alice, g.ID, "@claude-x second task")

	job1, err := e.svc.claimNext(ctx, "w1")
	if err != nil || job1 == nil {
		t.Fatalf("claim1 = %v, %v", job1, err)
	}
	job2, err := e.svc.claimNext(ctx, "w2")
	if err != nil {
		t.Fatal(err)
	}
	if job2 != nil {
		t.Fatalf("second claim = %+v, want nil (same assignee serializes)", job2)
	}
	if err := e.svc.completeJob(ctx, "w1", job1); err != nil {
		t.Fatal(err)
	}
	job3, err := e.svc.claimNext(ctx, "w2")
	if err != nil || job3 == nil {
		t.Fatalf("claim after completion = %v, %v", job3, err)
	}
}

func TestP6EventsGapless(t *testing.T) {
	e := newP6Env(t)
	ctx := context.Background()
	g := e.mkGroup(t, nil)
	dispatch(t, e, alice, g.ID, "@claude-x plan it")
	e.drain(t)
	events, err := e.repo.ListEventsAfter(ctx, g.ID, 0, 500)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) == 0 {
		t.Fatal("no events")
	}
	for i, ev := range events {
		if ev.Seq != int64(i+1) {
			t.Fatalf("event %d has seq %d, want gapless %d", i, ev.Seq, i+1)
		}
	}
}

func TestRunClaimedJobDrainsUnknownKindWithoutProposalEffects(t *testing.T) {
	e := newP6Env(t)
	ctx := context.Background()
	g := e.mkGroup(t, nil)
	dispatch(t, e, alice, g.ID, "@claude-x process future job")
	req := e.onlyRequirement(t, g.ID)

	var queued store.GroupJobRecord
	db := e.repo.DB()
	if err := db.WithContext(ctx).Where("requirement_id = ?", req.ID).Take(&queued).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.WithContext(ctx).Model(&store.GroupJobRecord{}).Where("id = ?", queued.ID).
		Update("kind", "future_kind").Error; err != nil {
		t.Fatal(err)
	}

	job, err := e.svc.claimNext(ctx, "wunknown")
	if err != nil || job == nil {
		t.Fatalf("claim unknown job = %v, %v", job, err)
	}
	if err := e.svc.runClaimedJob(ctx, "wunknown", job); err != nil {
		t.Fatal(err)
	}

	var persisted store.GroupJobRecord
	if err := db.WithContext(ctx).Where("id = ?", job.ID).Take(&persisted).Error; err != nil {
		t.Fatal(err)
	}
	if persisted.State != "done" {
		t.Fatalf("unknown job state = %q, want done", persisted.State)
	}
	if calls := e.prov.callCount(); calls != 0 {
		t.Fatalf("unknown job triggered %d provider calls, want 0", calls)
	}
	var invocations, proposals int64
	if err := db.WithContext(ctx).Model(&store.GroupModelInvocationRecord{}).Where("job_id = ?", job.ID).Count(&invocations).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.WithContext(ctx).Model(&store.RequirementProposalRecord{}).Where("requirement_id = ?", req.ID).Count(&proposals).Error; err != nil {
		t.Fatal(err)
	}
	if invocations != 0 || proposals != 0 {
		t.Fatalf("unknown job wrote invocations=%d proposals=%d, want both zero", invocations, proposals)
	}
	current, err := e.reqs.GetRequirement(ctx, req.ID)
	if err != nil {
		t.Fatal(err)
	}
	if current.State != ReqDispatched {
		t.Fatalf("unknown job changed requirement state to %q, want dispatched", current.State)
	}
}
