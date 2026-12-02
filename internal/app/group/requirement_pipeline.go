package group

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/aicouncil/aicouncil/internal/council/schema"
	"github.com/aicouncil/aicouncil/internal/storage/sqlite"
)

// The proposal pipeline (P6 §3 of the plan): a worker claims a "propose"
// job, transitions its requirement dispatched -> proposing, asks the
// assignee's model for a plan (budget pre-flight first), validates it with
// council.ValidatePlan, and commits proposal + proposal card +
// requirement.state_changed in one transaction. Every failure path lands
// the requirement in a terminal state with a stable failure code and a
// system card in the stream — a requirement never strands in "proposing"
// once its job is done.
//
// Corrections vs the Quick draft, found against the landed code:
//   - Event sequence numbers must be gapless (P5's SSE replay test
//     asserts it). The draft allocated a message seq via NextSeqs(true),
//     discarded its event seq, then allocated ANOTHER event seq for the
//     card's message.created event — leaving holes. Here the evSeq that
//     comes WITH the message seq is the card event's seq.
//   - The draft's retry path was dead: after a provider failure the
//     requirement sits in "proposing", and its startRequirement treated
//     any non-"dispatched" state as done, so a re-queued job never called
//     the provider again. "proposing" is a resumable state here (a fresh
//     job after a crash or a retry re-enters generation).

// runJob dispatches one claimed job by kind (propose in P6, review in
// P7). Unknown kinds drain quietly so a stale binary never wedges the
// queue.
func (s *Service) runJob(ctx context.Context, workerID string, job *sqlite.GroupJobRecord) error {
	jobCtx, cancel := context.WithCancel(ctx)
	stopRenew := make(chan struct{})
	renewDone := make(chan struct{})
	leaseLost := make(chan struct{})
	var lostOnce sync.Once
	renewEvery := s.jobLeaseRenewEvery
	if renewEvery <= 0 {
		renewEvery = jobLeaseDuration / 3
	}
	go func() {
		defer close(renewDone)
		ticker := time.NewTicker(renewEvery)
		defer ticker.Stop()
		for {
			select {
			case <-stopRenew:
				return
			case <-jobCtx.Done():
				return
			case <-ticker.C:
				now := s.now()
				err := s.reqRepo.RenewJobLease(ctx, job.ID, workerID, job.LeaseEpoch, now, now.Add(jobLeaseDuration))
				if errors.Is(err, sqlite.ErrJobLeaseLost) {
					lostOnce.Do(func() { close(leaseLost) })
					cancel()
					return
				}
				if err != nil && ctx.Err() == nil {
					log.Printf("group worker: renew lease for job %s: %v", job.ID, err)
				}
			}
		}
	}()
	err := s.runClaimedJob(jobCtx, workerID, job)
	close(stopRenew)
	cancel()
	<-renewDone
	select {
	case <-leaseLost:
		current, getErr := s.reqRepo.GetJob(ctx, job.ID)
		if getErr == nil && current.State == "done" {
			return err
		}
		if err != nil {
			return err
		}
		return sqlite.ErrJobLeaseLost
	default:
		return err
	}
}

func (s *Service) runClaimedJob(ctx context.Context, workerID string, job *sqlite.GroupJobRecord) error {
	switch job.Kind {
	case JobKindPropose:
		return s.runProposalJob(ctx, workerID, job)
	case JobKindReview:
		return s.runReviewJob(ctx, workerID, job)
	case JobKindRedTeam:
		return s.runRedTeamJob(ctx, workerID, job)
	case JobKindResult:
		return s.runResultJob(ctx, workerID, job)
	default:
		// Never infer a job's semantics from its kind. A future or corrupted
		// kind must not trigger proposal provider calls or mutate a requirement.
		return s.completeJob(ctx, workerID, job)
	}
}

// runProposalJob executes one claimed job to completion (or requeue).
func (s *Service) runProposalJob(ctx context.Context, workerID string, job *sqlite.GroupJobRecord) error {
	req, err := s.reqRepo.GetRequirement(ctx, job.RequirementID)
	if err != nil {
		return err
	}
	if req.WorkflowGeneration != job.WorkflowGeneration {
		return s.completeJob(ctx, workerID, job)
	}
	switch req.State {
	case ReqCancelled, ReqProposed, ReqProposalFailed, ReqFailed:
		// Terminal or already satisfied (e.g. a duplicate job after a
		// crash between commit and job completion): drain quietly.
		return s.completeJob(ctx, workerID, job)
	}
	stale, err := s.startRequirement(ctx, workerID, job)
	if err != nil {
		return err
	}
	if stale {
		return s.completeJob(ctx, workerID, job)
	}
	req, err = s.reqRepo.GetRequirement(ctx, job.RequirementID)
	if err != nil {
		return err
	}
	if req.WorkflowGeneration != job.WorkflowGeneration || req.State != ReqProposing {
		// Cancelled concurrently, or the CAS was lost to another worker.
		return s.completeJob(ctx, workerID, job)
	}
	return s.generateProposal(ctx, workerID, job, req)
}

// startRequirement fences the dispatched -> proposing transition with both
// the live job lease and the generation the job was created for. A retry or
// revision must not be advanced by a delayed worker from an older generation.
func (s *Service) startRequirement(ctx context.Context, workerID string, job *sqlite.GroupJobRecord) (bool, error) {
	mu := s.lock(job.GroupID)
	mu.Lock()
	defer mu.Unlock()
	stale := false
	var published *Event
	err := s.repo.Tx(ctx, func(tx *sqlite.GroupRepo) error {
		txReq := sqlite.NewRequirementRepo(tx.DB())
		at := s.now()
		if err := txReq.AssertJobLease(ctx, job.ID, workerID, job.LeaseEpoch, at); err != nil {
			return err
		}
		cur, err := txReq.GetRequirement(ctx, job.RequirementID)
		if err != nil {
			return err
		}
		if cur.WorkflowGeneration != job.WorkflowGeneration {
			stale = true
			return nil
		}
		if cur.State == ReqProposing {
			return nil
		}
		if cur.State != ReqDispatched {
			stale = true
			return nil
		}
		ok, err := txReq.UpdateRequirementState(ctx, cur.ID, []string{ReqDispatched}, cur.Version, map[string]any{
			"state": ReqProposing, "state_changed_at": at, "updated_at": at,
		})
		if err != nil {
			return err
		}
		if !ok {
			stale = true
			return nil
		}
		_, evSeq, err := tx.NextSeqs(ctx, cur.GroupID, false, at)
		if err != nil {
			return err
		}
		evRec, ev, err := buildEvent(cur.GroupID, evSeq, "requirement.state_changed",
			RequirementEventData{RequirementID: cur.ID, State: ReqProposing, Version: cur.Version + 1}, at)
		if err != nil {
			return err
		}
		if err := tx.AppendEvent(ctx, evRec); err != nil {
			return err
		}
		published = &ev
		return nil
	})
	if err != nil {
		return false, err
	}
	if published != nil {
		s.hub.Publish(job.GroupID, *published)
	}
	return stale, nil
}

// generateProposal runs the budget check, the invocation (with one repair
// round-trip for unparseable replies) and the commit.
func (s *Service) generateProposal(ctx context.Context, workerID string, job *sqlite.GroupJobRecord, req *sqlite.GroupRequirementRecord) error {
	assignee, err := s.repo.GetMember(ctx, req.GroupID, req.AssigneeMemberID)
	if errors.Is(err, sqlite.ErrGroupMemberNotFound) {
		return s.failAndComplete(ctx, workerID, job, req, FailAssigneeGone, "assignee is no longer a group member")
	}
	if err != nil {
		return err
	}
	if assignee.RemovedAt != nil {
		return s.failAndComplete(ctx, workerID, job, req, FailAssigneeGone, "assignee is no longer a group member")
	}
	info, err := s.groupAIModel(ctx, req.GroupID, req.AssigneeAIModelID)
	if errors.Is(err, ErrDirectoryNotFound) {
		return s.failAndComplete(ctx, workerID, job, req, FailAssigneeGone, "assignee AI model is not active")
	}
	if err != nil {
		return err
	}
	if info.Status != "active" {
		return s.failAndComplete(ctx, workerID, job, req, FailAssigneeGone, "assignee AI model is not active")
	}
	g, err := s.repo.GetGroup(ctx, req.GroupID)
	if err != nil {
		return err
	}
	policy := decodePolicy(g.Policy)
	contextLines, err := s.buildContext(ctx, g, req, policy.ContextMessages)
	if err != nil {
		return err
	}
	var acceptance []string
	if len(req.AcceptanceJSON) > 0 {
		_ = json.Unmarshal(req.AcceptanceJSON, &acceptance)
	}

	priorFeedback, err := s.priorFeedback(ctx, req)
	if err != nil {
		return err
	}
	var repair *repairContext
	for attempt := 0; attempt < 2; attempt++ {
		msgs := buildProposalMessages(req.Title, req.BodyMD, acceptance, contextLines, repair, priorFeedback)
		estInput := estimateTokens(msgs)
		if err := s.checkBudget(ctx, g, req.ID, info.Model, estInput); err != nil {
			if strings.HasPrefix(err.Error(), FailBudgetExhausted) {
				// Zero additional spend: the check runs before the call.
				return s.failAndComplete(ctx, workerID, job, req, FailBudgetExhausted, err.Error())
			}
			return err
		}
		if err := s.assertProposalJobCurrent(ctx, workerID, job); err != nil {
			return err
		}
		purpose := PurposePropose
		if attempt > 0 {
			purpose = PurposeProposeRepair
		}
		res, invID, invErr := s.invoke(ctx, job, req, info, msgs, purpose)
		if invErr != nil {
			return s.providerFailure(ctx, workerID, job, req, invErr)
		}
		plan, issues, perr := parsePlan(res.Content)
		if perr != nil {
			if attempt == 0 {
				repair = &repairContext{badReply: truncateRunes(res.Content, 4000), problem: perr.Error()}
				continue
			}
			return s.failAndComplete(ctx, workerID, job, req, FailInvalidPlan,
				"model did not return a valid plan after one repair attempt: "+perr.Error())
		}
		if len(issues) > 0 {
			return s.failAndComplete(ctx, workerID, job, req, FailInvalidPlan, summarizeIssues(issues))
		}
		return s.commitProposal(ctx, workerID, job, req, plan, res, invID)
	}
	return nil // unreachable: the loop always returns
}

// assertProposalJobCurrent fences provider calls that have not started yet.
// The external call itself cannot be part of a SQLite transaction; if a lease
// is revoked after this check, the periodic renewer cancels its context and all
// subsequent business writes still require the same live token.
func (s *Service) assertProposalJobCurrent(ctx context.Context, workerID string, job *sqlite.GroupJobRecord) error {
	return s.repo.Tx(ctx, func(tx *sqlite.GroupRepo) error {
		txReq := sqlite.NewRequirementRepo(tx.DB())
		if err := txReq.AssertJobLease(ctx, job.ID, workerID, job.LeaseEpoch, s.now()); err != nil {
			return err
		}
		req, err := txReq.GetRequirement(ctx, job.RequirementID)
		if err != nil {
			return err
		}
		if req.WorkflowGeneration != job.WorkflowGeneration || req.State != ReqProposing {
			return sqlite.ErrJobLeaseLost
		}
		return nil
	})
}

// invoke performs one provider call and writes its ledger row either way.
// The call is attributed to the requirement's assignee model.
func (s *Service) invoke(ctx context.Context, job *sqlite.GroupJobRecord, req *sqlite.GroupRequirementRecord, info AIModelInfo, msgs []InvokeMessage, purpose string) (InvokeResult, string, error) {
	return s.invokeAs(ctx, job, req, req.AssigneeAIModelID, info, msgs, purpose)
}

// invokeAs is invoke with an explicit calling model — P7 review jobs
// invoke the REVIEWER's model, not the requirement assignee's.
func (s *Service) invokeAs(ctx context.Context, job *sqlite.GroupJobRecord, req *sqlite.GroupRequirementRecord, aiModelID string, info AIModelInfo, msgs []InvokeMessage, purpose string) (InvokeResult, string, error) {
	g, err := s.repo.GetGroup(ctx, req.GroupID)
	if err != nil {
		return InvokeResult{}, "", err
	}
	start := s.now()
	res, err := s.provider.Generate(ctx, InvokeRequest{
		OwnerID: g.OwnerID, AIModelID: aiModelID, Model: info.Model, Purpose: purpose,
		Messages: msgs, JSONMode: true, Temperature: 0.2,
	})
	latency := s.now().Sub(start).Milliseconds()
	inv := &sqlite.GroupModelInvocationRecord{
		ID: newID("inv_"), GroupID: req.GroupID, RequirementID: req.ID, JobID: job.ID,
		AIModelID: aiModelID, Model: info.Model, Purpose: purpose,
		Status: "ok", LatencyMS: latency, CreatedAt: s.now(),
	}
	if err != nil {
		inv.Status = "error"
		inv.Error = truncate(err.Error(), 2000)
	} else {
		inv.InputTokens = res.InputTokens
		inv.OutputTokens = res.OutputTokens
		inv.EstimatedCostMicros = costMicros(info.Model, res.InputTokens, res.OutputTokens)
	}
	if lerr := s.reqRepo.CreateInvocation(ctx, inv); lerr != nil {
		// The ledger is the budget source of truth; failing to write it is
		// an internal error, surfaced instead of the provider result.
		return InvokeResult{}, "", lerr
	}
	if err != nil {
		return InvokeResult{}, inv.ID, err
	}
	return res, inv.ID, nil
}

// providerFailure requeues the job with backoff, or — attempts exhausted —
// fails the requirement as provider_unavailable.
func (s *Service) providerFailure(ctx context.Context, workerID string, job *sqlite.GroupJobRecord, req *sqlite.GroupRequirementRecord, cause error) error {
	state, err := s.reqRepo.FailOrRetryJob(ctx, job.ID, workerID, job.LeaseEpoch, s.now(), jobBackoff(job.Attempts), cause)
	if err != nil {
		if errors.Is(err, sqlite.ErrJobLeaseLost) {
			return nil // job was cancelled underneath us; nothing to do
		}
		return err
	}
	if state == "failed" {
		return s.finalizeFailedProposalJob(ctx, job, FailProviderError, truncate(cause.Error(), 2000))
	}
	return nil // re-queued; the requirement stays in "proposing"
}

func jobBackoff(attempts int) time.Duration {
	if attempts <= 1 {
		return 5 * time.Second
	}
	return 30 * time.Second
}

// commitProposal writes the proposal, transitions the requirement to
// "proposed", posts the proposal card and emits state_changed — one
// transaction, events published after commit in seq order.
func (s *Service) commitProposal(ctx context.Context, workerID string, job *sqlite.GroupJobRecord, req *sqlite.GroupRequirementRecord, plan schema.ExecutionPlan, res InvokeResult, invocationID string) error {
	planJSON, err := json.Marshal(plan)
	if err != nil {
		return err
	}
	rawJSON, _ := json.Marshal(res.Content)
	summary := planSummary(plan)
	now := s.now()
	aborted := false
	var published []Event

	mu := s.lock(req.GroupID)
	mu.Lock()
	defer mu.Unlock()
	err = s.repo.Tx(ctx, func(tx *sqlite.GroupRepo) error {
		txReq := sqlite.NewRequirementRepo(tx.DB())
		if err := txReq.AssertJobLease(ctx, job.ID, workerID, job.LeaseEpoch, now); err != nil {
			return err
		}
		cur, err := txReq.GetRequirement(ctx, req.ID)
		if err != nil {
			return err
		}
		if cur.WorkflowGeneration != job.WorkflowGeneration {
			aborted = true
			return txReq.CompleteJob(ctx, job.ID, workerID, job.LeaseEpoch, now)
		}
		if cur.State != ReqProposing {
			aborted = true // cancelled while the model was thinking
			return txReq.CompleteJob(ctx, job.ID, workerID, job.LeaseEpoch, now)
		}
		count, err := txReq.CountProposals(ctx, req.ID)
		if err != nil {
			return err
		}
		prop := &sqlite.RequirementProposalRecord{
			ID: newID("prop_"), RequirementID: req.ID, GroupID: req.GroupID,
			Attempt: int(count) + 1, PlanJSON: planJSON, Summary: summary,
			RawResponseJSON: rawJSON, ModelInvocationID: invocationID,
			CreatedByMemberID: req.AssigneeMemberID, CreatedAt: now,
		}
		if err := txReq.CreateProposal(ctx, prop); err != nil {
			return err
		}
		ok, err := txReq.UpdateRequirementState(ctx, req.ID, []string{ReqProposing}, cur.Version, map[string]any{
			"state": ReqProposed, "current_proposal_id": prop.ID,
			"proposed_at": now, "state_changed_at": now, "updated_at": now,
		})
		if err != nil {
			return err
		}
		if !ok {
			aborted = true
			return txReq.CompleteJob(ctx, job.ID, workerID, job.LeaseEpoch, now)
		}
		// Proposal card (system message) + its message.created event. The
		// evSeq allocated WITH the message seq is the event's seq — event
		// seqs must stay gapless for SSE replay.
		payload, _ := json.Marshal(map[string]any{
			"requirement_id": req.ID, "proposal_id": prop.ID, "state": ReqProposed,
			"summary": summary, "issues": []string{},
		})
		msgSeq, evSeq, err := tx.NextSeqs(ctx, req.GroupID, true, now)
		if err != nil {
			return err
		}
		card := &sqlite.ChatMessageRecord{
			ID: newID("msg_"), GroupID: req.GroupID, Seq: msgSeq, AuthorType: AuthorSystem,
			Kind: KindProposalCard, BodyMD: fmt.Sprintf("Proposal from @%s: %s", req.AssigneeHandle, summary),
			Payload: payload, RequirementID: req.ID, Status: "final", CreatedAt: now,
		}
		if err := tx.CreateMessage(ctx, card); err != nil {
			return err
		}
		authors, _, err := s.authorMap(ctx, req.GroupID)
		if err != nil {
			return err
		}
		view := messageView(*card, nil, authors)
		evRec, ev, err := buildEvent(req.GroupID, evSeq, "message.created", view, now)
		if err != nil {
			return err
		}
		if err := tx.AppendEvent(ctx, evRec); err != nil {
			return err
		}
		published = append(published, ev)
		// State event.
		_, evSeq2, err := tx.NextSeqs(ctx, req.GroupID, false, now)
		if err != nil {
			return err
		}
		evRec2, ev2, err := buildEvent(req.GroupID, evSeq2, "requirement.state_changed",
			RequirementEventData{RequirementID: req.ID, State: ReqProposed, Version: cur.Version + 1}, now)
		if err != nil {
			return err
		}
		if err := tx.AppendEvent(ctx, evRec2); err != nil {
			return err
		}
		published = append(published, ev2)
		return txReq.CompleteJob(ctx, job.ID, workerID, job.LeaseEpoch, now)
	})
	if err != nil {
		return err
	}
	s.publishProposalEvents(req.GroupID, published)
	if !aborted {
		s.record(ctx, req.AssigneeAIModelID, "group.requirement_proposed", req.GroupID, "group_requirement", req.ID,
			map[string]any{"summary": truncate(summary, 200)})
	}
	job.State = "done"
	return nil
}

func (s *Service) publishProposalEvents(groupID string, events []Event) {
	if s.beforeProposalEventsPublish != nil {
		s.beforeProposalEventsPublish()
	}
	for _, ev := range events {
		s.hub.Publish(groupID, ev)
	}
}

// failAndComplete fails the requirement (terminal) and completes the job.
func (s *Service) failAndComplete(ctx context.Context, workerID string, job *sqlite.GroupJobRecord, req *sqlite.GroupRequirementRecord, code, detail string) error {
	return s.finishProposalFailure(ctx, workerID, job, code, detail, false)
}

// finishProposalFailure couples the proposal job fence, generation check,
// requirement transition, event/card writes, and job finalization in one
// SQLite transaction. Failed-job recovery uses the same path, so a stale
// finalizer cannot fail a requirement after a retry or revision.
func (s *Service) finishProposalFailure(ctx context.Context, workerID string, job *sqlite.GroupJobRecord, code, detail string, failedFinalizer bool) error {
	if job == nil {
		return errors.New("group worker: missing proposal job token")
	}
	toState := ReqFailed
	if code == FailInvalidPlan {
		toState = ReqProposalFailed
	}
	mu := s.lock(job.GroupID)
	mu.Lock()
	defer mu.Unlock()
	var published []Event
	err := s.repo.Tx(ctx, func(tx *sqlite.GroupRepo) error {
		txReq := sqlite.NewRequirementRepo(tx.DB())
		at := s.now()
		if failedFinalizer {
			claimed, err := txReq.BeginFailedJobFinalization(ctx, job.ID, job.LeaseEpoch, at)
			if err != nil || !claimed {
				return err
			}
		} else if err := txReq.AssertJobLease(ctx, job.ID, workerID, job.LeaseEpoch, at); err != nil {
			return err
		}
		req, err := txReq.GetRequirement(ctx, job.RequirementID)
		if errors.Is(err, sqlite.ErrRequirementNotFound) {
			if failedFinalizer {
				return nil
			}
			return txReq.CompleteJob(ctx, job.ID, workerID, job.LeaseEpoch, at)
		}
		if err != nil {
			return err
		}
		if req.WorkflowGeneration == job.WorkflowGeneration && (req.State == ReqDispatched || req.State == ReqProposing) {
			ok, err := txReq.UpdateRequirementState(ctx, req.ID, []string{ReqDispatched, ReqProposing}, req.Version, map[string]any{
				"state": toState, "failure_code": code, "failure_detail": truncate(detail, 2000),
				"terminal_at": at, "state_changed_at": at, "updated_at": at,
			})
			if err != nil {
				return err
			}
			if ok {
				_, evSeq, err := tx.NextSeqs(ctx, req.GroupID, false, at)
				if err != nil {
					return err
				}
				evRec, ev, err := buildEvent(req.GroupID, evSeq, "requirement.state_changed",
					RequirementEventData{RequirementID: req.ID, State: toState, Version: req.Version + 1, FailureCode: code}, at)
				if err != nil {
					return err
				}
				if err := tx.AppendEvent(ctx, evRec); err != nil {
					return err
				}
				published = append(published, ev)

				payload, _ := json.Marshal(map[string]any{
					"requirement_id": req.ID, "state": toState, "failure_code": code,
				})
				msgSeq, cardEvSeq, err := tx.NextSeqs(ctx, req.GroupID, true, at)
				if err != nil {
					return err
				}
				card := &sqlite.ChatMessageRecord{
					ID: newID("msg_"), GroupID: req.GroupID, Seq: msgSeq, AuthorType: AuthorSystem,
					Kind: KindProposalCard, BodyMD: fmt.Sprintf("Requirement failed (%s): %s", code, truncateRunes(detail, 300)),
					Payload: payload, RequirementID: req.ID, Status: "final", CreatedAt: at,
				}
				if err := tx.CreateMessage(ctx, card); err != nil {
					return err
				}
				authors, _, err := s.authorMap(ctx, req.GroupID)
				if err != nil {
					return err
				}
				view := messageView(*card, nil, authors)
				cardEvent, cardEv, err := buildEvent(req.GroupID, cardEvSeq, "message.created", view, at)
				if err != nil {
					return err
				}
				if err := tx.AppendEvent(ctx, cardEvent); err != nil {
					return err
				}
				published = append(published, cardEv)
			}
		}
		if failedFinalizer {
			return nil
		}
		return txReq.CompleteJob(ctx, job.ID, workerID, job.LeaseEpoch, at)
	})
	if err != nil {
		return err
	}
	s.publishProposalEvents(job.GroupID, published)
	if !failedFinalizer {
		job.State = "done"
	}
	return nil
}

// transitionState CASes a requirement into toState and appends the
// requirement.state_changed event in the same transaction, publishing
// while holding the group lock (live order = seq order, as in mutate).
func (s *Service) transitionState(ctx context.Context, req *sqlite.GroupRequirementRecord, toState string, fields map[string]any) (bool, error) {
	now := s.now()
	updates := make(map[string]any, len(fields)+3)
	for k, v := range fields {
		updates[k] = v
	}
	updates["state"] = toState
	updates["state_changed_at"] = now
	updates["updated_at"] = now
	if toState == ReqFailed || toState == ReqProposalFailed || toState == ReqCancelled {
		updates["terminal_at"] = now
	}
	mu := s.lock(req.GroupID)
	mu.Lock()
	defer mu.Unlock()
	var ev Event
	ok := false
	err := s.repo.Tx(ctx, func(tx *sqlite.GroupRepo) error {
		txReq := sqlite.NewRequirementRepo(tx.DB())
		cur, err := txReq.GetRequirement(ctx, req.ID)
		if err != nil {
			return err
		}
		applied, err := txReq.UpdateRequirementState(ctx, req.ID, []string{cur.State}, cur.Version, updates)
		if err != nil {
			return err
		}
		if !applied {
			return nil
		}
		ok = true
		_, evSeq, err := tx.NextSeqs(ctx, req.GroupID, false, now)
		if err != nil {
			return err
		}
		failureCode, _ := fields["failure_code"].(string)
		evRec, e, err := buildEvent(req.GroupID, evSeq, "requirement.state_changed",
			RequirementEventData{RequirementID: req.ID, State: toState, Version: cur.Version + 1, FailureCode: failureCode}, now)
		if err != nil {
			return err
		}
		if err := tx.AppendEvent(ctx, evRec); err != nil {
			return err
		}
		ev = e
		return nil
	})
	if err != nil {
		return false, err
	}
	if ok {
		s.hub.Publish(req.GroupID, ev)
	}
	return ok, nil
}

// postSystemCard appends a system card message for a requirement and
// publishes its message.created event (evSeq from the same NextSeqs call
// that allocated the message seq — gapless event seqs).
func (s *Service) postSystemCard(ctx context.Context, req *sqlite.GroupRequirementRecord, kind, body string, payloadMap map[string]any) error {
	now := s.now()
	payload, _ := json.Marshal(payloadMap)
	mu := s.lock(req.GroupID)
	mu.Lock()
	defer mu.Unlock()
	var ev Event
	err := s.repo.Tx(ctx, func(tx *sqlite.GroupRepo) error {
		msgSeq, evSeq, err := tx.NextSeqs(ctx, req.GroupID, true, now)
		if err != nil {
			return err
		}
		card := &sqlite.ChatMessageRecord{
			ID: newID("msg_"), GroupID: req.GroupID, Seq: msgSeq, AuthorType: AuthorSystem,
			Kind: kind, BodyMD: body, Payload: payload, RequirementID: req.ID,
			Status: "final", CreatedAt: now,
		}
		if err := tx.CreateMessage(ctx, card); err != nil {
			return err
		}
		authors, _, err := s.authorMap(ctx, req.GroupID)
		if err != nil {
			return err
		}
		view := messageView(*card, nil, authors)
		evRec, e, err := buildEvent(req.GroupID, evSeq, "message.created", view, now)
		if err != nil {
			return err
		}
		if err := tx.AppendEvent(ctx, evRec); err != nil {
			return err
		}
		ev = e
		return nil
	})
	if err != nil {
		return err
	}
	s.hub.Publish(req.GroupID, ev)
	return nil
}

// buildContext renders the most recent text messages (oldest first) as
// "@handle: body" lines, bounded by count and the policy token budget.
func (s *Service) buildContext(ctx context.Context, g *sqlite.ChatGroupRecord, req *sqlite.GroupRequirementRecord, maxMessages int) ([]string, error) {
	if maxMessages <= 0 {
		maxMessages = 20
	}
	recs, _, err := s.repo.ListMessages(ctx, sqlite.MessageListFilter{GroupID: g.ID, Limit: maxMessages})
	if err != nil {
		return nil, err
	}
	authors, _, err := s.authorMap(ctx, g.ID)
	if err != nil {
		return nil, err
	}
	policy := decodePolicy(g.Policy)
	maxChars := 16000
	if policy.ContextTokenBudget > 0 {
		maxChars = policy.ContextTokenBudget * 4 // ~4 chars per token
	}
	lines := make([]string, 0, len(recs))
	used := 0
	for _, rec := range recs {
		if rec.ID == req.AnchorMessageID || rec.Kind != KindText {
			continue
		}
		handle := "system"
		if a, ok := authors[rec.AuthorMemberID]; ok && a.Handle != "" {
			handle = a.Handle
		}
		line := "@" + handle + ": " + truncateRunes(rec.BodyMD, 500)
		used += len(line)
		if used > maxChars {
			break
		}
		lines = append(lines, line)
	}
	return lines, nil
}

func estimateTokens(msgs []InvokeMessage) int64 {
	var chars int
	for _, m := range msgs {
		chars += len(m.Content)
	}
	return int64(chars/4) + 256
}

func (s *Service) completeJob(ctx context.Context, workerID string, job *sqlite.GroupJobRecord) error {
	if err := s.reqRepo.CompleteJob(ctx, job.ID, workerID, job.LeaseEpoch, s.now()); err != nil {
		if errors.Is(err, sqlite.ErrJobLeaseLost) {
			return nil // cancelled underneath us
		}
		return err
	}
	return nil
}

func (s *Service) markFailedJobFinalized(ctx context.Context, job *sqlite.GroupJobRecord) error {
	if job == nil {
		return errors.New("group worker: missing failed job token")
	}
	return s.repo.Tx(ctx, func(tx *sqlite.GroupRepo) error {
		at := s.now()
		return sqlite.NewRequirementRepo(tx.DB()).MarkFailedJobFinalized(ctx, job.ID, job.LeaseEpoch, at)
	})
}

func (s *Service) finalizeFailedProposalJob(ctx context.Context, job *sqlite.GroupJobRecord, code, detail string) error {
	return s.finishProposalFailure(ctx, "", job, code, detail, true)
}

// claimNext claims the head queued job for workerID. Returns (nil, nil)
// when nothing is claimable right now (empty queue or the head job is
// serial-blocked by a running sibling).
func (s *Service) claimNext(ctx context.Context, workerID string) (*sqlite.GroupJobRecord, error) {
	now := s.now()
	job, err := s.reqRepo.NextQueuedJob(ctx, now)
	if err != nil {
		if errors.Is(err, sqlite.ErrRequirementNotFound) {
			return nil, nil
		}
		return nil, err
	}
	claimed, err := s.reqRepo.ClaimJob(ctx, job.ID, workerID, now, now.Add(jobLeaseDuration))
	if err != nil {
		return nil, err
	}
	if !claimed {
		return nil, nil
	}
	job.State = "running"
	job.Attempts++
	job.LeaseEpoch++
	leaseUntil := now.Add(jobLeaseDuration)
	job.LeaseExpiresAt = &leaseUntil
	return job, nil
}

// requeueExpired returns lapsed-lease jobs to the queue; jobs that
// exhausted their attempts while running fail their requirement as
// provider_unavailable (the worker holding them is gone).
func (s *Service) requeueExpired(ctx context.Context) error {
	_, err := s.reqRepo.RequeueExpiredLeases(ctx, s.now())
	if err != nil {
		return err
	}
	jobs, err := s.reqRepo.UnfinalizedFailedJobs(ctx, []string{JobKindPropose, JobKindReview, JobKindRedTeam, JobKindResult})
	if err != nil {
		return err
	}
	for i := range jobs {
		job := &jobs[i]
		switch job.Kind {
		case JobKindPropose:
			err = s.finalizeFailedProposalJob(ctx, job, FailProviderError, job.LastError)
		case JobKindReview:
			// P7: failed review jobs error their decision so the round can close.
			err = s.expireReviewJob(ctx, job)
		case JobKindRedTeam:
			// P8: failed red-team jobs error their check so a manager can retry.
			err = s.expireRedTeamJob(ctx, job)
		case JobKindResult:
			// P9: failed result jobs commit a facts-only submission.
			err = s.expireResultJob(ctx, job)
		}
		if err != nil {
			return fmt.Errorf("recover failed job %s (%s): %w", job.ID, job.Kind, err)
		}
	}
	return nil
}
