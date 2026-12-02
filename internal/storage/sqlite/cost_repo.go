package sqlite

import (
	"context"
	"time"

	"gorm.io/gorm"
)

// CostFilter is a half-open window [From, To), optionally restricted to one group.
type CostFilter struct {
	GroupID string
	From    time.Time
	To      time.Time
}

// CostAggRow is one aggregated line. K1/K2 are the grouping keys ("" when unused).
// PromptTokens/CompletionTokens map to the ledger's input_tokens/output_tokens
// columns; TotalTokens is their sum (the ledger has no total column).
type CostAggRow struct {
	K1               string `gorm:"column:k1"`
	K2               string `gorm:"column:k2"`
	Calls            int64  `gorm:"column:n_calls"`
	ErrorCalls       int64  `gorm:"column:n_errors"`
	PromptTokens     int64  `gorm:"column:s_prompt"`
	CompletionTokens int64  `gorm:"column:s_completion"`
	TotalTokens      int64  `gorm:"column:s_total"`
	CostUSDMicros    int64  `gorm:"column:s_cost"`
	PricedCalls      int64  `gorm:"column:n_priced"`
}

const costAggSelect = `COUNT(*) AS n_calls,
 COALESCE(SUM(CASE WHEN status <> 'ok' THEN 1 ELSE 0 END), 0) AS n_errors,
 COALESCE(SUM(input_tokens), 0) AS s_prompt,
 COALESCE(SUM(output_tokens), 0) AS s_completion,
 COALESCE(SUM(input_tokens + output_tokens), 0) AS s_total,
 COALESCE(SUM(estimated_cost_micros), 0) AS s_cost,
 COALESCE(SUM(CASE WHEN estimated_cost_micros > 0 THEN 1 ELSE 0 END), 0) AS n_priced`

// CostRepo runs read-only aggregates over group_model_invocations. Plain SELECTs, no tx.
type CostRepo struct{ db *gorm.DB }

func NewCostRepo(db *gorm.DB) *CostRepo { return &CostRepo{db: db} }

func (r *CostRepo) base(ctx context.Context, f CostFilter) *gorm.DB {
	q := r.db.WithContext(ctx).Model(&GroupModelInvocationRecord{}).
		Where("created_at >= ? AND created_at < ?", f.From.UTC(), f.To.UTC())
	if f.GroupID != "" {
		q = q.Where("group_id = ?", f.GroupID)
	}
	return q
}

func (r *CostRepo) Totals(ctx context.Context, f CostFilter) (CostAggRow, error) {
	var row CostAggRow
	err := r.base(ctx, f).Select("'' AS k1, '' AS k2, " + costAggSelect).Scan(&row).Error
	return row, err
}

// groupBy aggregates by k1 (and k2 when non-empty). limit <= 0 means no limit.
// k1/k2 are fixed column names from this file, never user input.
func (r *CostRepo) groupBy(ctx context.Context, f CostFilter, k1, k2 string, limit, offset int) ([]CostAggRow, error) {
	k2sel := "''"
	if k2 != "" {
		k2sel = k2
	}
	q := r.base(ctx, f).Select(k1 + " AS k1, " + k2sel + " AS k2, " + costAggSelect).Group(k1)
	if k2 != "" {
		q = q.Group(k2)
	}
	q = q.Order("s_total DESC, k1 ASC, k2 ASC")
	if limit > 0 {
		q = q.Limit(limit).Offset(offset)
	}
	var out []CostAggRow
	err := q.Scan(&out).Error
	return out, err
}

func (r *CostRepo) ByModel(ctx context.Context, f CostFilter) ([]CostAggRow, error) {
	return r.groupBy(ctx, f, "ai_model_id", "model", 0, 0)
}

func (r *CostRepo) ByRequirement(ctx context.Context, f CostFilter, limit int) ([]CostAggRow, error) {
	return r.groupBy(ctx, f, "requirement_id", "", limit, 0)
}

func (r *CostRepo) ByPurpose(ctx context.Context, f CostFilter) ([]CostAggRow, error) {
	return r.groupBy(ctx, f, "purpose", "", 0, 0)
}

// ByGroup is the admin cross-group aggregate (f.GroupID must be empty).
func (r *CostRepo) ByGroup(ctx context.Context, f CostFilter, limit, offset int) ([]CostAggRow, error) {
	return r.groupBy(ctx, f, "group_id", "", limit, offset)
}

func (r *CostRepo) CountGroups(ctx context.Context, f CostFilter) (int64, error) {
	var n int64
	err := r.base(ctx, f).Select("COUNT(DISTINCT group_id)").Scan(&n).Error
	return n, err
}
