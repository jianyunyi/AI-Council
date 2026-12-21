package council

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	pathpkg "path"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/aicouncil/aicouncil/internal/core/artifact"
	"github.com/aicouncil/aicouncil/internal/council/schema"
	"github.com/aicouncil/aicouncil/internal/provider"
)

var ErrInvalidArtifact = errors.New("invalid council artifact")

const (
	maxWorkspaceFiles      = 200
	maxWorkspaceFileBytes  = 64 << 10
	maxWorkspaceTotalBytes = 2 << 20
)

type Seat struct{ ID, Provider, Model, Role, ProposalAlias string }
type Generated[T any] struct {
	Seat  Seat
	Value T
	Usage provider.Usage
}
type ArtifactStore interface {
	Save(context.Context, string, artifact.Envelope) error
}

type Engine struct {
	registry *provider.Registry
	store    ArtifactStore
	limits   Limits
}

func NewEngine(registry *provider.Registry, store ArtifactStore, limits Limits) *Engine {
	return &Engine{registry: registry, store: store, limits: limits}
}

func invalidArtifact(stage string, err error) error {
	var typeError *json.UnmarshalTypeError
	if errors.As(err, &typeError) {
		return fmt.Errorf("%w: %s response JSON decode: field %s requires %s at offset %d", ErrInvalidArtifact, stage, typeError.Field, typeError.Type, typeError.Offset)
	}
	return fmt.Errorf(`%w: %s response JSON decode: %v`, ErrInvalidArtifact, stage, err)
}

func (e *Engine) Propose(ctx context.Context, brief schema.TaskBrief, seats []Seat) ([]Generated[schema.Proposal], error) {
	if e.registry == nil {
		return nil, errors.New("provider registry is required")
	}
	if len(seats) == 0 {
		return nil, errors.New("at least one proposer seat is required")
	}
	if err := validateWorkspaceFiles(brief.WorkspaceFiles); err != nil {
		return nil, err
	}
	ctx, cancel := withTimeout(e.withBudget(ctx), e.limits.Timeout)
	defer cancel()
	briefJSON, _ := json.Marshal(brief)
	schemaJSON, _ := json.Marshal(schema.Proposal{
		ID:       "proposal-id",
		Summary:  "summary",
		Approach: []string{"step"},
		Files:    []schema.FileChange{{Path: "path/to/file", Operation: "modify", Rationale: "reason"}},
		Risks:    []string{"risk"},
		Tests:    []string{"test"},
		Evidence: []schema.Evidence{{Path: "path/to/file", Line: 1, Claim: "evidence"}},
	})
	results := make([]Generated[schema.Proposal], len(seats))
	errs := make([]error, len(seats))
	var wg sync.WaitGroup
	for i := range seats {
		i := i
		seat := seats[i]
		seat.ProposalAlias = proposalAlias(i)
		results[i].Seat = seat
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, ok := e.registry.Get(seat.Provider)
			if !ok {
				errs[i] = fmt.Errorf("provider %q not found", seat.Provider)
				return
			}
			resp, err := e.generate(ctx, p, provider.Request{Model: seat.Model, Messages: []provider.Message{{Role: "user", Content: fmt.Sprintf("Task brief JSON:\n%s\nReturn only JSON matching this schema. Array-valued fields must remain JSON arrays; do not replace arrays with objects or strings:\n%s", briefJSON, schemaJSON)}}})
			if err != nil {
				errs[i] = err
				return
			}
			var proposal schema.Proposal
			if err := json.Unmarshal(resp.Content, &proposal); err != nil {
				errs[i] = invalidArtifact(`proposal`, err)
				return
			}
			results[i].Value = proposal
			results[i].Usage = resp.Usage
		}()
	}
	wg.Wait()
	successes := make([]Generated[schema.Proposal], 0, len(results))
	for i, err := range errs {
		if errors.Is(err, ErrBudgetExceeded) {
			return nil, err
		}
		if err == nil {
			successes = append(successes, results[i])
		}
	}
	required := e.limits.Quorum
	if required <= 0 {
		required = len(seats)
	}
	if len(successes) < required {
		return nil, errors.Join(fmt.Errorf("%w: %d of %d required seats succeeded", ErrQuorumNotMet, len(successes), required), errors.Join(errs...))
	}
	return successes, nil
}

func (e *Engine) Review(ctx context.Context, proposals []Generated[schema.Proposal], reviewers []Seat) ([]Generated[schema.PeerReview], error) {
	if len(proposals) == 0 || len(reviewers) == 0 {
		return nil, errors.New("proposals and reviewers are required")
	}
	ctx, cancel := withTimeout(e.withBudget(ctx), e.limits.Timeout)
	defer cancel()
	results := make([]Generated[schema.PeerReview], 0, len(reviewers)*len(proposals))
	var mu sync.Mutex
	var wg sync.WaitGroup
	var firstErr error
	for ri, reviewer := range reviewers {
		ri, reviewer := ri, reviewer
		wg.Add(1)
		go func() {
			defer wg.Done()
			model, ok := e.registry.Get(reviewer.Provider)
			if !ok {
				mu.Lock()
				if firstErr == nil {
					firstErr = fmt.Errorf("provider %q not found", reviewer.Provider)
				}
				mu.Unlock()
				return
			}
			for offset := 1; offset <= len(proposals); offset++ {
				pi := (ri + offset) % len(proposals)
				target := proposals[pi]
				if target.Seat.ID == reviewer.ID {
					continue
				}
				alias := target.Seat.ProposalAlias
				if alias == "" {
					alias = proposalAlias(pi)
				}
				anonymous := map[string]any{"alias": alias, "proposal": target.Value}
				payload, _ := json.Marshal(anonymous)
				schemaJSON, _ := json.Marshal(schema.PeerReview{
					ReviewerSeatID: "reviewer-seat-id",
					ProposalAlias:  "Proposal A",
					Correctness:    []string{"correctness finding"},
					Risks:          []string{"risk"},
					Missing:        []string{"missing item"},
					Verdict:        "accept",
				})
				resp, err := e.generate(ctx, model, provider.Request{Model: reviewer.Model, Messages: []provider.Message{{Role: "user", Content: fmt.Sprintf("Review the anonymous proposal JSON below. Do not infer vendor or model identity.\n%s\nReturn only JSON matching this schema:\n%s", payload, schemaJSON)}}})
				if err != nil {
					mu.Lock()
					if firstErr == nil || errors.Is(err, ErrBudgetExceeded) {
						firstErr = err
					}
					mu.Unlock()
					return
				}
				var value schema.PeerReview
				if err := json.Unmarshal(resp.Content, &value); err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = invalidArtifact(`peer review`, err)
					}
					mu.Unlock()
					return
				}
				value.ReviewerSeatID, value.ProposalAlias = reviewer.ID, alias
				mu.Lock()
				results = append(results, Generated[schema.PeerReview]{Seat: reviewer, Value: value, Usage: resp.Usage})
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	if len(results) == 0 {
		return nil, errors.New("no peer reviews: reviewers cannot review their own proposals")
	}
	return results, nil
}

func (e *Engine) Judge(ctx context.Context, proposals []Generated[schema.Proposal], reviews []Generated[schema.PeerReview], judge Seat) (Generated[schema.CouncilDecision], error) {
	for _, p := range proposals {
		if p.Seat.ID == judge.ID {
			return Generated[schema.CouncilDecision]{}, errors.New("judge seat must not be a proposer")
		}
	}
	p, ok := e.registry.Get(judge.Provider)
	if !ok {
		return Generated[schema.CouncilDecision]{}, fmt.Errorf("provider %q not found", judge.Provider)
	}
	ctx, cancel := withTimeout(e.withBudget(ctx), e.limits.Timeout)
	defer cancel()
	payload, _ := json.Marshal(map[string]any{"proposals": proposals, "reviews": reviews})
	schemaJSON, _ := json.Marshal(schema.CouncilDecision{
		SelectedAliases: []string{"Proposal A"},
		Reasons:         []string{"reason"},
		Rejected:        map[string][]string{"Proposal B": {"reason"}},
		PlanSummary:     []string{"plan summary"},
		Plan: schema.ExecutionPlan{
			Version:              1,
			Patches:              []schema.Patch{{Path: "path/to/file", UnifiedDiff: "diff", BeforeHash: "hash"}},
			Commands:             []schema.Command{{Executable: "tool", Args: []string{"arg"}, WorkDir: ".", TimeoutSeconds: 1, Purpose: "purpose"}},
			VerificationCommands: []schema.Command{{Executable: "tool", Args: []string{"arg"}, WorkDir: ".", TimeoutSeconds: 1, Purpose: "verify"}},
			Acceptance:           []string{"acceptance condition"},
			Recovery:             []string{"recovery step"},
		},
	})
	messages := []provider.Message{{Role: "user", Content: fmt.Sprintf("Select the best proposals from this council record:\n%s\nReturn one valid JSON object only, without Markdown fences or surrounding text, matching this schema:\n%s", payload, schemaJSON)}}
	resp, err := e.generate(ctx, p, provider.Request{Model: judge.Model, Messages: messages})
	if err != nil {
		return Generated[schema.CouncilDecision]{}, err
	}
	var decision schema.CouncilDecision
	if err := json.Unmarshal(resp.Content, &decision); err != nil {
		repairMessages := append(messages,
			provider.Message{Role: "assistant", Content: string(resp.Content)},
			provider.Message{Role: "user", Content: fmt.Sprintf("Repair the previous response for the CouncilDecision schema. Return one valid JSON object only, without Markdown fences or surrounding text, matching this schema:\n%s", schemaJSON)},
		)
		resp, err = e.generate(ctx, p, provider.Request{Model: judge.Model, Messages: repairMessages})
		if err != nil {
			if errors.Is(err, ErrBudgetExceeded) {
				return Generated[schema.CouncilDecision]{}, err
			}
			return Generated[schema.CouncilDecision]{}, fmt.Errorf(`%w: judge response repair request failed: %v`, ErrInvalidArtifact, err)
		}
		// A type error can leave fields populated; the repaired response replaces them.
		decision = schema.CouncilDecision{}
		if decodeErr := json.Unmarshal(resp.Content, &decision); decodeErr != nil {
			return Generated[schema.CouncilDecision]{}, invalidArtifact(`judge repair`, decodeErr)
		}
	}
	return Generated[schema.CouncilDecision]{Seat: judge, Value: decision, Usage: resp.Usage}, nil
}

func (e *Engine) RedTeam(ctx context.Context, decision schema.CouncilDecision, redTeam Seat) (Generated[schema.RedTeamReport], error) {
	p, ok := e.registry.Get(redTeam.Provider)
	if !ok {
		return Generated[schema.RedTeamReport]{}, fmt.Errorf("provider %q not found", redTeam.Provider)
	}
	ctx, cancel := withTimeout(e.withBudget(ctx), e.limits.Timeout)
	defer cancel()
	payload, _ := json.Marshal(decision)
	schemaJSON, _ := json.Marshal(schema.RedTeamReport{
		Blocking:       []string{},
		NonBlocking:    []string{},
		Recommendation: "recommendation",
	})
	message := fmt.Sprintf("Find blocking risks in this decision. Execution semantics: Runner checks each nonempty before_hash against the current file bytes before writing any patch and rejects mismatches without applying the patches. verification_commands run after patches and commands, not before patches. Empty commands or verification_commands alone are not blocking findings; assess whether this specific change needs additional verification beyond native integrity checks. Report concrete remaining risks, and use empty arrays when there are no findings.\nDecision JSON:\n%s\nReturn only JSON matching this schema:\n%s", payload, schemaJSON)
	resp, err := e.generate(ctx, p, provider.Request{Model: redTeam.Model, Messages: []provider.Message{{Role: "user", Content: message}}})
	if err != nil {
		return Generated[schema.RedTeamReport]{}, err
	}
	var report schema.RedTeamReport
	if err := json.Unmarshal(resp.Content, &report); err != nil {
		return Generated[schema.RedTeamReport]{}, invalidArtifact(`red-team`, err)
	}
	if report.Blocking == nil || report.NonBlocking == nil || strings.TrimSpace(report.Recommendation) == "" {
		return Generated[schema.RedTeamReport]{}, fmt.Errorf("%w: red-team response requires findings arrays and a nonempty recommendation", ErrInvalidArtifact)
	}
	return Generated[schema.RedTeamReport]{Seat: redTeam, Value: report, Usage: resp.Usage}, nil
}

func BuildExecutionPlan(decision schema.CouncilDecision, report schema.RedTeamReport, acceptance []string) (schema.ExecutionPlan, error) {
	if len(report.Blocking) > 0 {
		return schema.ExecutionPlan{}, errors.New("red-team report contains blocking findings")
	}
	plan := decision.Plan
	if len(plan.Patches) == 0 && len(plan.Commands) == 0 {
		return schema.ExecutionPlan{}, errors.New("execution plan must include patches or commands")
	}
	if plan.Version <= 0 {
		return schema.ExecutionPlan{}, errors.New("execution plan version must be positive")
	}
	for _, patch := range plan.Patches {
		if !isSafeRelativePath(patch.Path) {
			return schema.ExecutionPlan{}, errors.New("execution plan patch path must be a nonempty relative path")
		}
	}
	for _, command := range append(append([]schema.Command(nil), plan.Commands...), plan.VerificationCommands...) {
		if strings.TrimSpace(command.Executable) == "" || command.TimeoutSeconds <= 0 {
			return schema.ExecutionPlan{}, errors.New("execution plan commands require an executable and positive timeout")
		}
		if !isSafeWorkDir(command.WorkDir) {
			return schema.ExecutionPlan{}, errors.New("execution plan command work directory must be empty, dot, or a relative path")
		}
	}
	plan.Acceptance = append([]string(nil), acceptance...)
	return plan, nil
}

func validateWorkspaceFiles(files []schema.WorkspaceFile) error {
	if len(files) > maxWorkspaceFiles {
		return errors.New("workspace context exceeds maximum file count")
	}
	var total int64
	for _, file := range files {
		if !isSafeRelativePath(file.Path) {
			return errors.New("workspace context file path must be a nonempty relative path")
		}
		if !utf8.ValidString(file.Content) {
			return errors.New("workspace context file content must be valid UTF-8")
		}
		contentBytes := int64(len(file.Content))
		if contentBytes > maxWorkspaceFileBytes {
			return errors.New("workspace context contains a file that exceeds the maximum size")
		}
		total += contentBytes
		if total > maxWorkspaceTotalBytes {
			return errors.New("workspace context exceeds the maximum total size")
		}
	}
	return nil
}

func isSafeRelativePath(value string) bool {
	value = strings.TrimSpace(value)
	return value != "" && !filepath.IsAbs(value) && !pathpkg.IsAbs(value) && !hasWindowsVolume(value) && filepath.VolumeName(value) == "" && !hasTraversalComponent(value)
}

func hasWindowsVolume(value string) bool {
	if len(value) >= 2 && ((value[0] >= 'A' && value[0] <= 'Z') || (value[0] >= 'a' && value[0] <= 'z')) && value[1] == ':' {
		return true
	}
	return strings.HasPrefix(value, `\\`)
}

func isSafeWorkDir(value string) bool {
	value = strings.TrimSpace(value)
	return value == "" || value == "." || isSafeRelativePath(value)
}

func hasTraversalComponent(path string) bool {
	for _, component := range strings.FieldsFunc(path, func(r rune) bool { return r == '/' || r == '\\' }) {
		if component == ".." {
			return true
		}
	}
	return false
}

func withTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout <= 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, timeout)
}
