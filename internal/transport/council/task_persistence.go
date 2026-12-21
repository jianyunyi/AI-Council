package council

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/aicouncil/aicouncil/internal/council/schema"
	runnerv1 "github.com/aicouncil/aicouncil/internal/runner/rpc/generated"
	"github.com/aicouncil/aicouncil/internal/storage/sqlite"
	"gorm.io/gorm"
)

func taskFromRecord(r sqlite.TaskRecord) *task {
	var acceptance []string
	_ = json.Unmarshal(r.AcceptanceJSON, &acceptance)
	state := r.State
	if state == "" {
		state = "DRAFT"
	}
	var plan schema.ExecutionPlan
	_ = json.Unmarshal(r.PlanJSON, &plan)
	var verification runnerv1.ExecuteApprovedPlanResponse
	_ = json.Unmarshal(r.VerificationJSON, &verification)
	t := &task{ID: r.ID, RowVersion: r.RowVersion, State: state, WorkspaceID: r.WorkspaceID, Title: r.Title, CreatedBy: createdByOf(r), Origin: originOf(r), Requirement: r.Requirement, Acceptance: acceptance, PlanVersion: r.PlanVersion, ApprovalHash: r.ApprovalHash, ApprovalSignature: r.ApprovalSignature, ApprovalExpiresAt: r.ApprovalExpiresAt, ApprovalNonce: r.ApprovalNonce, Approved: r.ApprovalGranted, Plan: plan, OwnerUserID: r.OwnerUserID, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, GroupRequirementID: r.GroupRequirementID}
	if verification.RequestId != "" {
		t.Verification = &verification
		t.VerificationArtifactID = verificationArtifactIDFor(r.ID, r.PlanVersion)
	}
	if r.ExternalKey != nil {
		t.ExternalKey = *r.ExternalKey
	}
	return t
}

// Mutators take detached snapshots. In particular a concurrent cancellation
// cannot advance the version held by an outstanding Council/Runner operation.
func cloneTask(t *task) *task {
	if t == nil {
		return nil
	}
	copy := *t
	copy.Acceptance = append([]string(nil), t.Acceptance...)
	copy.Events = append([]Event(nil), t.Events...)
	return &copy
}

func (a *API) taskForMutation(id string) *task {
	if a.db == nil {
		// The ephemeral API retains its existing mutex/shared-state behavior.
		return a.tasks[id]
	}
	return cloneTask(a.tasks[id])
}

// Called with a.mu held. A failed reload invalidates the cache, never retaining
// a speculative mutation or allowing it to become the next expected version.
func (a *API) refreshTask(id string) {
	if a.db == nil {
		return
	}
	var row sqlite.TaskRecord
	if err := a.db.First(&row, "id = ?", id).Error; err != nil {
		delete(a.tasks, id)
		return
	}
	loaded := taskFromRecord(row)
	if current := a.tasks[id]; current != nil {
		loaded.Events = append([]Event(nil), current.Events...)
	}
	a.tasks[id] = loaded
}

// An insert collision may come from another API allocating the same numeric
// ID. Refresh that allocation view so the next call does not repeat it.
func (a *API) refreshTaskAllocations() {
	var rows []sqlite.TaskRecord
	if a.db.Find(&rows).Error != nil {
		return
	}
	for _, row := range rows {
		if n, err := strconv.ParseInt(strings.TrimPrefix(row.ID, "task-"), 10, 64); err == nil && n > a.nextID {
			a.nextID = n
		}
		if a.tasks[row.ID] == nil {
			a.tasks[row.ID] = taskFromRecord(row)
		}
		if row.ExternalKey != nil && *row.ExternalKey != "" {
			a.taskExternalKeys[*row.ExternalKey] = row.ID
		}
	}
}

func taskPersistenceFailure(err error) *execFailure {
	if errors.Is(err, sqlite.ErrTaskVersionConflict) {
		return &execFailure{Status: http.StatusConflict, Code: "task_version_conflict", Msg: err.Error()}
	}
	return &execFailure{Status: http.StatusInternalServerError, Code: "task_persistence_failed", Msg: err.Error()}
}

func writeTaskPersistenceErr(w http.ResponseWriter, err error) {
	fail := taskPersistenceFailure(err)
	writeErr(w, fail.Status, fail.Code, fail.Msg)
}

func (a *API) persistTask(t *task) error { return a.persistTaskEvent(t, "", nil) }

func (a *API) persistNewTask(ctx context.Context, t *task, record *sqlite.TaskRecord) error {
	var event sqlite.Event
	err := a.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := sqlite.NewTaskRepository(tx).CreateTask(ctx, record); err != nil {
			return err
		}
		var err error
		event, err = sqlite.NewEventRepository(tx).Append(ctx, t.ID, "task.created", t)
		return err
	})
	if err != nil {
		return err
	}
	t.RowVersion = record.RowVersion
	t.Events = append(t.Events, Event{ID: event.Sequence, Type: event.Type, Data: t, CreatedAt: event.CreatedAt})
	return nil
}

// Persist state and its lifecycle event atomically. The in-memory version is
// advanced only after commit. This is stale-write containment, not HA fencing.
func (a *API) persistTaskEvent(t *task, typ string, data any) error {
	return a.persistTaskEventWithCouncilConfig(t, typ, data, nil)
}

func (a *API) persistTaskEventWithCouncilConfig(t *task, typ string, data any, councilConfig []byte) error {
	t.UpdatedAt = time.Now().UTC()
	if a.db == nil {
		a.tasks[t.ID] = t
		if typ != "" {
			return a.append(t, typ, data)
		}
		return nil
	}
	raw, _ := json.Marshal(t.Acceptance)
	plan, _ := json.Marshal(t.Plan)
	verification, _ := json.Marshal(t.Verification)
	var event sqlite.Event
	err := a.db.Transaction(func(tx *gorm.DB) error {
		if err := sqlite.UpdateTaskCAS(tx, t.ID, t.RowVersion, map[string]any{"state": t.State, "plan_version": t.PlanVersion, "approval_hash": t.ApprovalHash, "approval_granted": t.Approved, "approval_signature": t.ApprovalSignature, "approval_expires_at": t.ApprovalExpiresAt, "approval_nonce": t.ApprovalNonce, "acceptance_json": raw, "plan_json": plan, "verification_json": verification, "updated_at": t.UpdatedAt}); err != nil {
			return err
		}
		if typ != "" {
			var err error
			event, err = sqlite.NewEventRepository(tx).Append(context.Background(), t.ID, typ, data)
			if err != nil {
				return err
			}
		}
		if len(councilConfig) > 0 {
			if a.councilRoles == nil {
				return errors.New("council role repository is not configured")
			}
			return a.councilRoles.SaveCouncilConfigTx(tx, t.ID, t.State, councilConfig)
		}
		return nil
	})
	if err != nil {
		a.refreshTask(t.ID)
		return err
	}
	t.RowVersion++
	if typ != "" {
		t.Events = append(t.Events, Event{ID: event.Sequence, Type: event.Type, Data: data, CreatedAt: event.CreatedAt})
	}
	a.tasks[t.ID] = t
	return nil
}

func (a *API) transitionTask(t *task, state string) error {
	t.State = state
	return a.persistTaskEvent(t, "state.changed", map[string]string{"state": state})
}

func (a *API) transitionTaskWithCouncilConfig(t *task, state string, councilConfig []byte) error {
	t.State = state
	return a.persistTaskEventWithCouncilConfig(t, "state.changed", map[string]string{"state": state}, councilConfig)
}

// Approval repository transactions publish their own lifecycle events. Copy
// those committed events into this instance without persisting a second event.
func (a *API) rememberCommittedTask(t *task) {
	if a.eventRepo != nil {
		if events, err := a.eventRepo.After(context.Background(), t.ID, 0, 100000); err == nil {
			t.Events = nil
			for _, event := range events {
				t.Events = append(t.Events, Event{ID: event.Sequence, Type: event.Type, Data: event.Data, CreatedAt: event.CreatedAt})
			}
		}
	}
	a.tasks[t.ID] = t
}
