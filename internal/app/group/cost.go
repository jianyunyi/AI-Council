package group

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/aicouncil/aicouncil/internal/storage/sqlite"
)

const (
	defaultCostWindow    = 30 * 24 * time.Hour
	maxCostWindow        = 366 * 24 * time.Hour
	costRequirementLimit = 50
	maxAdminCostPage     = 200
)

var errInvalidCostWindow = newErr(http.StatusBadRequest, "invalid_window",
	"from/to must be RFC3339, from < to, and the window at most 366 days")

type CostWindowInput struct {
	From string
	To   string
}

// resolveCostWindow defaults to the last 30 days ending now (UTC).
func resolveCostWindow(in CostWindowInput, now time.Time) (time.Time, time.Time, error) {
	to := now.UTC()
	if in.To != "" {
		t, err := time.Parse(time.RFC3339, in.To)
		if err != nil {
			return time.Time{}, time.Time{}, errInvalidCostWindow
		}
		to = t.UTC()
	}
	from := to.Add(-defaultCostWindow)
	if in.From != "" {
		f, err := time.Parse(time.RFC3339, in.From)
		if err != nil {
			return time.Time{}, time.Time{}, errInvalidCostWindow
		}
		from = f.UTC()
	}
	if !from.Before(to) || to.Sub(from) > maxCostWindow {
		return time.Time{}, time.Time{}, errInvalidCostWindow
	}
	return from, to, nil
}

// CostFigures: tokens are the primary figure; USD is present only when priced (C4).
type CostFigures struct {
	Calls            int64    `json:"calls"`
	ErrorCalls       int64    `json:"error_calls"`
	PromptTokens     int64    `json:"prompt_tokens"`
	CompletionTokens int64    `json:"completion_tokens"`
	TotalTokens      int64    `json:"total_tokens"`
	PricedCalls      int64    `json:"priced_calls"`
	USD              *float64 `json:"usd,omitempty"`
}

func figuresOf(r sqlite.CostAggRow) CostFigures {
	f := CostFigures{Calls: r.Calls, ErrorCalls: r.ErrorCalls, PromptTokens: r.PromptTokens,
		CompletionTokens: r.CompletionTokens, TotalTokens: r.TotalTokens, PricedCalls: r.PricedCalls}
	if r.PricedCalls > 0 {
		v := float64(r.CostUSDMicros) / 1_000_000.0
		f.USD = &v
	}
	return f
}

type CostLine struct {
	Key    string `json:"key"`
	Label  string `json:"label"`
	Detail string `json:"detail,omitempty"`
	CostFigures
}

type CostBudgetView struct {
	TokenCap       int64 `json:"token_cap"`       // 0 = no cap
	LifetimeTokens int64 `json:"lifetime_tokens"` // what the cap is checked against (all-time)
}

type GroupCostReport struct {
	GroupID               string         `json:"group_id"`
	GroupName             string         `json:"group_name"`
	From                  time.Time      `json:"from"`
	To                    time.Time      `json:"to"`
	Totals                CostFigures    `json:"totals"`
	ByModel               []CostLine     `json:"by_model"`
	ByRequirement         []CostLine     `json:"by_requirement"`
	RequirementsTruncated bool           `json:"requirements_truncated"`
	ByPurpose             []CostLine     `json:"by_purpose"`
	Budget                CostBudgetView `json:"budget"`
}

type AdminGroupCostRow struct {
	GroupID string `json:"group_id"`
	Name    string `json:"name"`
	Status  string `json:"status"`
	CostFigures
}

type AdminGroupCostPage struct {
	From   time.Time           `json:"from"`
	To     time.Time           `json:"to"`
	Totals CostFigures         `json:"totals"`
	Total  int64               `json:"total_groups"`
	Items  []AdminGroupCostRow `json:"items"`
}

func (s *Service) costs() *sqlite.CostRepo { return sqlite.NewCostRepo(s.repo.DB()) }

// GroupCosts is for active members only; everyone else gets 404 (C5).
func (s *Service) GroupCosts(ctx context.Context, a Actor, gid string, in CostWindowInput) (*GroupCostReport, error) {
	g, m, err := s.access(ctx, a, gid)
	if err != nil {
		return nil, err
	}
	if m == nil {
		return nil, errNotFound
	}
	from, to, err := resolveCostWindow(in, s.now())
	if err != nil {
		return nil, err
	}
	f := sqlite.CostFilter{GroupID: gid, From: from, To: to}
	cr := s.costs()

	tot, err := cr.Totals(ctx, f)
	if err != nil {
		return nil, err
	}
	out := &GroupCostReport{GroupID: gid, GroupName: g.Name, From: from, To: to, Totals: figuresOf(tot),
		ByModel: []CostLine{}, ByRequirement: []CostLine{}, ByPurpose: []CostLine{}}

	models, err := cr.ByModel(ctx, f)
	if err != nil {
		return nil, err
	}
	for _, r := range models {
		line := CostLine{Key: r.K1, Detail: r.K2, CostFigures: figuresOf(r)}
		if r.K1 == "" { // C3: red-team seats carry no ai_model_id
			line.Key, line.Label, line.Detail = "model:"+r.K2, r.K2, "红队席位"
		} else if info, merr := s.models.GetAIModel(ctx, r.K1, g.OwnerID); merr == nil {
			line.Label = "@" + info.Handle
		} else if errors.Is(merr, ErrDirectoryNotFound) {
			line.Label = r.K2
		} else {
			return nil, merr
		}
		out.ByModel = append(out.ByModel, line)
	}

	reqs, err := cr.ByRequirement(ctx, f, costRequirementLimit+1)
	if err != nil {
		return nil, err
	}
	if len(reqs) > costRequirementLimit {
		reqs, out.RequirementsTruncated = reqs[:costRequirementLimit], true
	}
	for _, r := range reqs {
		line := CostLine{Key: r.K1, Label: "（无需求）", CostFigures: figuresOf(r)}
		if r.K1 != "" {
			req, rerr := s.reqRepo.GetRequirement(ctx, r.K1)
			if rerr != nil || req.GroupID != gid {
				continue // defense in depth: never label a foreign requirement
			}
			line.Label, line.Detail = req.Title, req.State
		}
		out.ByRequirement = append(out.ByRequirement, line)
	}

	purposes, err := cr.ByPurpose(ctx, f)
	if err != nil {
		return nil, err
	}
	for _, r := range purposes {
		out.ByPurpose = append(out.ByPurpose, CostLine{Key: r.K1, Label: r.K1, CostFigures: figuresOf(r)})
	}

	spend, err := s.reqRepo.GroupSpend(ctx, gid, "")
	if err != nil {
		return nil, err
	}
	out.Budget = CostBudgetView{TokenCap: decodeBudget(g.Budget).TokenCap,
		LifetimeTokens: spend.InputTokens + spend.OutputTokens}
	return out, nil
}

// ListGroupCosts is the admin cross-group view; requires group:read:any (C6).
func (s *Service) ListGroupCosts(ctx context.Context, a Actor, in CostWindowInput, limit, offset int) (*AdminGroupCostPage, error) {
	if !a.ReadAny {
		return nil, errForbidden
	}
	if limit <= 0 || limit > maxAdminCostPage {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	from, to, err := resolveCostWindow(in, s.now())
	if err != nil {
		return nil, err
	}
	f := sqlite.CostFilter{From: from, To: to}
	cr := s.costs()
	tot, err := cr.Totals(ctx, f)
	if err != nil {
		return nil, err
	}
	n, err := cr.CountGroups(ctx, f)
	if err != nil {
		return nil, err
	}
	rows, err := cr.ByGroup(ctx, f, limit, offset)
	if err != nil {
		return nil, err
	}
	page := &AdminGroupCostPage{From: from, To: to, Totals: figuresOf(tot), Total: n,
		Items: make([]AdminGroupCostRow, 0, len(rows))}
	for _, r := range rows {
		item := AdminGroupCostRow{GroupID: r.K1, Name: "（已删除）", CostFigures: figuresOf(r)}
		if g, gerr := s.repo.GetGroup(ctx, r.K1); gerr == nil {
			item.Name, item.Status = g.Name, g.Status
		} else if !errors.Is(gerr, sqlite.ErrGroupNotFound) {
			return nil, gerr
		}
		page.Items = append(page.Items, item)
	}
	return page, nil
}
