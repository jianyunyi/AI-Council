package group

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/aicouncil/aicouncil/internal/storage/sqlite"
)

// Dispatch fan-out, requirement queries, retry and cancel (P6 §3 of the
// plan, adapted to the landed P5 service):
//
//   - Mentions arrive as []sqlite.ChatMentionRecord from resolveMentions;
//     P5 records every mention with intent "reference", so a "call" is
//     derived here: a resolved mention whose target member is an AI member.
//   - PostMessage is human-only in the landed service (the author is the
//     caller's own member row), so AI-authored dispatch is inert by
//     construction — an AI member can never reach this code path.
//   - Card messages are authored by the system (AuthorType "system", no
//     member row), which the UI renders as 系统.

type dispatchTarget struct {
	MemberID  string
	AIModelID string
	Handle    string
}

// extractCallSpecs returns the distinct AI members a dispatch message
// calls: resolved mentions targeting AI members, first-mention order.
func extractCallSpecs(mentions []sqlite.ChatMentionRecord, authors map[string]MemberView) []dispatchTarget {
	seen := map[string]bool{}
	var out []dispatchTarget
	for _, mn := range mentions {
		if mn.Resolution != MentionResolved || mn.TargetMemberID == "" {
			continue
		}
		view, ok := authors[mn.TargetMemberID]
		if !ok || view.MemberType != MemberAI || view.AIModelID == "" {
			continue
		}
		if seen[mn.TargetMemberID] {
			continue
		}
		seen[mn.TargetMemberID] = true
		out = append(out, dispatchTarget{MemberID: mn.TargetMemberID, AIModelID: view.AIModelID, Handle: view.Handle})
	}
	return out
}

// validateAssignee checks a dispatch target can actually be invoked: the
// member is a live AI member, the model is active, and its dedicated
// workspace finished provisioning (P4 states).
func (s *Service) validateAssignee(ctx context.Context, gid, memberID string, authors map[string]MemberView) (MemberView, AIModelInfo, error) {
	view, ok := authors[memberID]
	if !ok || view.MemberType != MemberAI || view.RemovedAt != nil {
		return MemberView{}, AIModelInfo{}, errAssigneeNotActive
	}
	info, err := s.groupAIModel(ctx, gid, view.AIModelID)
	if err != nil {
		if errors.Is(err, ErrDirectoryNotFound) {
			return MemberView{}, AIModelInfo{}, errAIModelNotFound
		}
		return MemberView{}, AIModelInfo{}, err
	}
	if info.Status != "active" {
		return MemberView{}, AIModelInfo{}, errAssigneeNotActive
	}
	if info.WorkspaceStatus != "ready" {
		return MemberView{}, AIModelInfo{}, errAssigneeWorkspace
	}
	return view, info, nil
}

// dispatchFanout creates one requirement + job + dispatch card per target,
// inside the caller's transaction (the anchor message is already written).
// Returns the requirement IDs and the card events in creation order.
func (s *Service) dispatchFanout(ctx context.Context, tx *sqlite.GroupRepo, g *sqlite.ChatGroupRecord, author *sqlite.ChatGroupMemberRecord, anchorMsgID, body string, specs []dispatchTarget, authors map[string]MemberView, at time.Time) ([]string, []Event, error) {
	txReq := sqlite.NewRequirementRepo(tx.DB())
	ids := make([]string, 0, len(specs))
	evs := make([]Event, 0, len(specs))
	for _, spec := range specs {
		id, ev, err := s.createRequirementTx(ctx, tx, txReq, g, author, anchorMsgID, spec, body, authors, at)
		if err != nil {
			return nil, nil, err
		}
		ids = append(ids, id)
		evs = append(evs, ev)
	}
	return ids, evs, nil
}

func (s *Service) createRequirementTx(ctx context.Context, tx *sqlite.GroupRepo, txReq *sqlite.RequirementRepo, g *sqlite.ChatGroupRecord, author *sqlite.ChatGroupMemberRecord, anchorMsgID string, spec dispatchTarget, body string, authors map[string]MemberView, at time.Time) (string, Event, error) {
	reqID := newID("req_")
	title := truncateRunes(firstLine(body), 120)
	rec := &sqlite.GroupRequirementRecord{
		ID: reqID, GroupID: g.ID, AnchorMessageID: anchorMsgID,
		RequestedByUserID: author.UserID, RequestedByMemberID: author.ID,
		AssigneeMemberID: spec.MemberID, AssigneeAIModelID: spec.AIModelID, AssigneeHandle: spec.Handle,
		Title: title, BodyMD: body, State: ReqDispatched, Version: 1,
		Cycle: 1, CycleStartAttempt: 1, WorkflowGeneration: 1,
		CreatedAt: at, UpdatedAt: at, StateChangedAt: at,
	}
	if err := txReq.CreateRequirement(ctx, rec); err != nil {
		return "", Event{}, err
	}
	job := &sqlite.GroupJobRecord{
		ID: newID("job_"), GroupID: g.ID, RequirementID: reqID, Kind: JobKindPropose,
		State: "queued", SerialKey: g.ID + ":" + spec.MemberID, MaxAttempts: 3,
		WorkflowGeneration: rec.WorkflowGeneration,
		AvailableAt:        at, CreatedAt: at, UpdatedAt: at,
	}
	if err := txReq.EnqueueJob(ctx, job); err != nil {
		return "", Event{}, err
	}
	// Dispatch card: a system message in the anchor's stream position,
	// carrying the requirement id; the UI renders the live card from the
	// requirement endpoints + requirement.state_changed events.
	payload, _ := json.Marshal(map[string]any{
		"requirement_id": reqID, "assignee_member_id": spec.MemberID,
		"assignee_ai_model_id": spec.AIModelID, "state": ReqDispatched,
	})
	msgSeq, evSeq, err := tx.NextSeqs(ctx, g.ID, true, at)
	if err != nil {
		return "", Event{}, err
	}
	card := &sqlite.ChatMessageRecord{
		ID: newID("msg_"), GroupID: g.ID, Seq: msgSeq, AuthorType: AuthorSystem,
		Kind: KindDispatchCard, BodyMD: fmt.Sprintf("Requirement dispatched to @%s: %s", spec.Handle, title),
		Payload: payload, RequirementID: reqID, ReplyToMessageID: anchorMsgID,
		Status: "final", CreatedAt: at,
	}
	if err := tx.CreateMessage(ctx, card); err != nil {
		return "", Event{}, err
	}
	view := messageView(*card, nil, authors)
	evRec, ev, err := buildEvent(g.ID, evSeq, "message.created", view, at)
	if err != nil {
		return "", Event{}, err
	}
	if err := tx.AppendEvent(ctx, evRec); err != nil {
		return "", Event{}, err
	}
	return reqID, ev, nil
}

// ---- views ----

func (s *Service) requirementView(ctx context.Context, rec *sqlite.GroupRequirementRecord) (RequirementView, error) {
	v := RequirementView{
		ID: rec.ID, GroupID: rec.GroupID, AnchorMessageID: rec.AnchorMessageID,
		RequestedBy: rec.RequestedByUserID, RequestedByMember: rec.RequestedByMemberID,
		AssigneeMemberID: rec.AssigneeMemberID, AssigneeAIModelID: rec.AssigneeAIModelID,
		AssigneeHandle: rec.AssigneeHandle, Title: rec.Title, BodyMD: rec.BodyMD,
		State: rec.State, FailureCode: rec.FailureCode, FailureDetail: rec.FailureDetail,
		Version: rec.Version, CreatedAt: rec.CreatedAt, UpdatedAt: rec.UpdatedAt,
		StateChangedAt: rec.StateChangedAt, ProposedAt: rec.ProposedAt, TerminalAt: rec.TerminalAt,
	}
	if len(rec.AcceptanceJSON) > 0 {
		if err := json.Unmarshal(rec.AcceptanceJSON, &v.Acceptance); err != nil {
			return v, err
		}
	}
	if rec.CurrentProposalID != "" {
		p, err := s.reqRepo.GetProposal(ctx, rec.CurrentProposalID)
		if err != nil {
			return v, err
		}
		pv := &ProposalView{ID: p.ID, Attempt: p.Attempt, Summary: p.Summary, CreatedAt: p.CreatedAt}
		if err := json.Unmarshal(p.PlanJSON, &pv.Plan); err != nil {
			return v, err
		}
		v.Proposal = pv
	}
	job, err := s.reqRepo.GetJobForRequirement(ctx, rec.ID)
	if err != nil && !errors.Is(err, sqlite.ErrRequirementNotFound) {
		return v, err
	}
	if err == nil {
		v.Job = &JobView{State: job.State, Attempts: job.Attempts}
	}
	if s.pushdownEnabled() {
		if v.Proposal != nil {
			c, err := s.pd().LatestCheck(ctx, rec.ID, v.Proposal.Attempt)
			if err != nil {
				return v, err
			}
			if c != nil {
				v.RedTeam = redTeamView(c)
			}
		}
		rec2, err := s.pd().LatestPushdown(ctx, rec.ID)
		if err != nil {
			return v, err
		}
		if rec2 != nil {
			v.Pushdown = pushdownView(rec2)
		}
	}
	// P9: cycle bookkeeping + latest result submission.
	v.Cycle = rec.Cycle
	if v.Cycle < 1 {
		v.Cycle = 1
	}
	v.RevisionSource = rec.RevisionSource
	v.CompletionOutcome = rec.CompletionOutcome
	policy := DefaultPolicy()
	g, err := s.repo.GetGroup(ctx, rec.GroupID)
	if err != nil {
		return v, err
	}
	policy = decodePolicy(g.Policy)
	v.MaxCycles = maxCycles(policy)
	if s.resultsEnabled() {
		sub, err := s.results().LatestSubmission(ctx, rec.ID)
		if err != nil {
			return v, err
		}
		if sub != nil {
			sv, err := s.submissionView(ctx, sub)
			if err != nil {
				return v, err
			}
			v.Result = sv
		}
	}
	return v, nil
}

// ---- queries ----

func encodeReqCursor(rec sqlite.GroupRequirementRecord) string {
	raw := strconv.FormatInt(rec.CreatedAt.UnixNano(), 10) + "|" + rec.ID
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func decodeReqCursor(cursor string) (time.Time, string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return time.Time{}, "", errInvalidCursor
	}
	parts := strings.SplitN(string(raw), "|", 2)
	if len(parts) != 2 {
		return time.Time{}, "", errInvalidCursor
	}
	ns, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || parts[1] == "" {
		return time.Time{}, "", errInvalidCursor
	}
	return time.Unix(0, ns).UTC(), parts[1], nil
}

func (s *Service) ListRequirements(ctx context.Context, a Actor, gid string, in ListRequirementsInput) (*RequirementPage, error) {
	_, me, err := s.access(ctx, a, gid)
	if err != nil {
		return nil, err
	}
	if s.reqRepo == nil {
		return nil, errIntentUnavailable
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	f := sqlite.RequirementFilter{GroupID: gid, State: in.State, AssigneeMemberID: in.AssigneeMemberID, Limit: limit}
	if in.Cursor != "" {
		ct, cid, err := decodeReqCursor(in.Cursor)
		if err != nil {
			return nil, err
		}
		f.CursorCreatedAt, f.CursorID = ct, cid
	}
	recs, more, err := s.reqRepo.ListRequirements(ctx, f)
	if err != nil {
		return nil, err
	}
	page := &RequirementPage{Items: make([]RequirementView, 0, len(recs))}
	for i := range recs {
		v, err := s.requirementView(ctx, &recs[i])
		if err != nil {
			return nil, err
		}
		v.AllowedActions = s.allowedActions(ctx, a, me, &recs[i])
		v.CanApprove, v.ApproveBlockedReason = s.approvalFlags(ctx, a, me, &recs[i], &v)
		page.Items = append(page.Items, v)
	}
	if more && len(recs) > 0 {
		page.NextCursor = encodeReqCursor(recs[len(recs)-1])
	}
	return page, nil
}

func (s *Service) GetRequirement(ctx context.Context, a Actor, gid, rid string) (*RequirementView, error) {
	_, me, err := s.access(ctx, a, gid)
	if err != nil {
		return nil, err
	}
	if s.reqRepo == nil {
		return nil, errIntentUnavailable
	}
	rec, err := s.reqRepo.GetRequirementInGroup(ctx, gid, rid)
	if err != nil {
		if errors.Is(err, sqlite.ErrRequirementNotFound) {
			return nil, errRequirementMissing
		}
		return nil, err
	}
	v, err := s.requirementView(ctx, rec)
	if err != nil {
		return nil, err
	}
	v.AllowedActions = s.allowedActions(ctx, a, me, rec)
	v.CanApprove, v.ApproveBlockedReason = s.approvalFlags(ctx, a, me, rec, &v)
	return &v, nil
}

// ---- retry / cancel ----

func (s *Service) RetryRequirement(ctx context.Context, a Actor, gid, rid string) (*RequirementView, error) {
	_, m, err := s.access(ctx, a, gid)
	if err != nil {
		return nil, err
	}
	if s.reqRepo == nil {
		return nil, errIntentUnavailable
	}
	rec, err := s.reqRepo.GetRequirementInGroup(ctx, gid, rid)
	if err != nil {
		if errors.Is(err, sqlite.ErrRequirementNotFound) {
			return nil, errRequirementMissing
		}
		return nil, err
	}
	if rec.RequestedByUserID != a.UserID && !canManage(a, m) {
		return nil, errForbidden
	}
	if rec.State != ReqProposalFailed && rec.State != ReqFailed {
		return nil, errRequirementState
	}
	now := s.now()
	_, err = s.mutate(ctx, gid, "requirement.state_changed", func(tx *sqlite.GroupRepo, at time.Time) (any, error) {
		txReq := sqlite.NewRequirementRepo(tx.DB())
		ok, err := txReq.UpdateRequirementState(ctx, rid,
			[]string{ReqProposalFailed, ReqFailed}, rec.Version, map[string]any{
				"state": ReqDispatched, "failure_code": "", "failure_detail": "",
				"current_proposal_id": "", "terminal_at": nil,
				"workflow_generation": rec.WorkflowGeneration + 1,
				"state_changed_at":    now, "updated_at": now,
			})
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, errRequirementGone
		}
		job := &sqlite.GroupJobRecord{
			ID: newID("job_"), GroupID: gid, RequirementID: rid, Kind: JobKindPropose,
			State: "queued", SerialKey: gid + ":" + rec.AssigneeMemberID, MaxAttempts: 3,
			WorkflowGeneration: rec.WorkflowGeneration + 1,
			AvailableAt:        now, CreatedAt: now, UpdatedAt: now,
		}
		if err := txReq.EnqueueJob(ctx, job); err != nil {
			return nil, err
		}
		return RequirementEventData{RequirementID: rid, State: ReqDispatched, Version: rec.Version + 1}, nil
	})
	if err != nil {
		return nil, err
	}
	s.record(ctx, a.UserID, "group.requirement_retried", gid, "group_requirement", rid, nil)
	return s.GetRequirement(ctx, a, gid, rid)
}

// cancelMaxAttempts bounds the internal re-read/retry when a concurrent writer moves the
// requirement between cancel's read and its CAS (Finding 2). Each attempt is one CAS.
const cancelMaxAttempts = 5

// cancelBeforeCAS is a test seam: when set, it runs after the state read and before
// the CAS, so tests can force the lost-race path deterministically.
var cancelBeforeCAS func(rid string)

// CancelRequirement cancels a requirement in any non-terminal state. If its CAS loses
// to a concurrent transition, it re-reads and retries instead of reporting the race
// to the caller. It never returns requirement_gone because of a race.
// Side effects run once, for the state the winning attempt actually cancelled from.
//
// CONTRACT (idempotent, owner-decided 2026-11-25): cancelling an already-terminal
// requirement succeeds and returns the requirement as it stands — a second
// cancel is a no-op, not a 409. (The P10 fix landing kept the old 409 because
// two tests pinned it; the owner has since decided idempotent, and those tests
// were updated with it.)
func (s *Service) CancelRequirement(ctx context.Context, a Actor, gid, rid, reason string) (*RequirementView, error) {
	_, m, err := s.access(ctx, a, gid)
	if err != nil {
		return nil, err
	}
	if s.reqRepo == nil {
		return nil, errIntentUnavailable
	}
	for attempt := 0; attempt < cancelMaxAttempts; attempt++ {
		rec, err := s.reqRepo.GetRequirementInGroup(ctx, gid, rid)
		if err != nil {
			if errors.Is(err, sqlite.ErrRequirementNotFound) {
				return nil, errRequirementMissing
			}
			return nil, err
		}
		if rec.RequestedByUserID != a.UserID && !canManage(a, m) {
			return nil, errForbidden
		}
		switch rec.State {
		case ReqDispatched, ReqProposing, ReqProposed, ReqInReview, ReqChangesRequested, ReqReviewPassed,
			ReqAwaitingApproval, ReqApproved, ReqExecuting,
			// P9: cancelling during result collection/submission/review is
			// allowed; the result job observes the state and stops, and an
			// open result round is superseded like a proposal round.
			ReqExecuted, ReqExecutionFailed, ReqResultSubmitted, ReqResultInReview:
		default:
			// Idempotent cancel: already terminal — return the
			// requirement as it stands. The case list above is exactly
			// the non-terminal states, so default fires only for the
			// five terminal states (cancelled, failed,
			// proposal_failed, rejected, completed).
			return s.GetRequirement(ctx, a, gid, rid)
		}
		if cancelBeforeCAS != nil {
			cancelBeforeCAS(rid)
		}
		from := rec.State
		_, err = s.mutate(ctx, gid, "requirement.state_changed", func(tx *sqlite.GroupRepo, at time.Time) (any, error) {
			txReq := sqlite.NewRequirementRepo(tx.DB())
			ok, err := txReq.UpdateRequirementState(ctx, rid,
				[]string{from}, rec.Version, map[string]any{
					"state": ReqCancelled, "cancelled_by_user_id": a.UserID,
					"cancelled_by_member_id": memberIDOf(m), "cancel_reason": truncate(reason, 2000),
					"terminal_at": at, "state_changed_at": at, "updated_at": at,
				})
			if err != nil {
				return nil, err
			}
			if !ok {
				return nil, errRequirementGone // lost the race: retry with a fresh read
			}
			if err := txReq.CancelQueuedJobsForRequirement(ctx, rid, at); err != nil {
				return nil, err
			}
			// P8: a queued/running red-team check for a cancelled
			// requirement must never finish it later.
			if rec.State == ReqReviewPassed && s.pushdownEnabled() {
				if err := sqlite.NewPushdownRepo(tx.DB()).SupersedeOpenChecks(ctx, rid, at); err != nil {
					return nil, err
				}
			}
			return RequirementEventData{RequirementID: rid, State: ReqCancelled, Version: rec.Version + 1}, nil
		})
		if err != nil {
			if errors.Is(err, errRequirementGone) {
				continue
			}
			return nil, err
		}
		// P7: cancelling mid-review closes the open round as superseded —
		// outstanding decisions are withdrawn and verdicts stay hidden.
		if err := s.CloseOpenReviewAfterCancel(ctx, gid, rid); err != nil {
			return nil, err
		}
		// P8: cancelling an approved/executing requirement also cancels
		// its pushed-down task (best-effort; see cancelPushdown).
		if from == ReqApproved || from == ReqExecuting {
			s.cancelPushdown(ctx, a.UserID, rid)
		}
		s.record(ctx, a.UserID, "group.requirement_cancelled", gid, "group_requirement", rid, map[string]any{"reason": truncate(reason, 200)})
		return s.GetRequirement(ctx, a, gid, rid)
	}
	return nil, errVersionConflict // only after 5 consecutive lost races; never requirement_gone
}

func memberIDOf(m *sqlite.ChatGroupMemberRecord) string {
	if m == nil {
		return ""
	}
	return m.ID
}
