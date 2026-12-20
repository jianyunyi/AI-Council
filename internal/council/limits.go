package council

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/aicouncil/aicouncil/internal/provider"
)

var (
	ErrBudgetExceeded = errors.New("council budget exceeded")
	ErrQuorumNotMet   = errors.New("council proposal quorum not met")
)

type Limits struct {
	Quorum          int
	MaxRounds       int
	MaxInputTokens  int64
	MaxOutputTokens int64
	MaxCostMicros   int64
	Timeout         time.Duration
}

type Meter struct{ InputTokens, OutputTokens, CostMicros int64 }

func (m Meter) Allows(next provider.Usage, l Limits) bool {
	total, ok := m.add(next)
	return ok && !total.exceeds(l)
}

func (m Meter) add(next provider.Usage) (Meter, bool) {
	if m.InputTokens < 0 || m.OutputTokens < 0 || m.CostMicros < 0 ||
		next.InputTokens < 0 || next.OutputTokens < 0 || next.EstimatedCostMicros < 0 ||
		m.InputTokens > math.MaxInt64-next.InputTokens || m.OutputTokens > math.MaxInt64-next.OutputTokens || m.CostMicros > math.MaxInt64-next.EstimatedCostMicros {
		return Meter{}, false
	}
	return Meter{m.InputTokens + next.InputTokens, m.OutputTokens + next.OutputTokens, m.CostMicros + next.EstimatedCostMicros}, true
}

func (m Meter) exceeds(l Limits) bool {
	return (l.MaxInputTokens > 0 && m.InputTokens > l.MaxInputTokens) ||
		(l.MaxOutputTokens > 0 && m.OutputTokens > l.MaxOutputTokens) ||
		(l.MaxCostMicros > 0 && m.CostMicros > l.MaxCostMicros)
}

type budgetContextKey struct{}

// A budget belongs to one deliberation, never the shared Engine or Workflow.
type runBudget struct {
	mu     sync.Mutex
	limits Limits
	meter  Meter
	err    error
}

func newBudgetContext(ctx context.Context, limits Limits) context.Context {
	return context.WithValue(ctx, budgetContextKey{}, &runBudget{limits: limits})
}

// Standalone stage calls receive a local budget; workflow stages share the run's.
func (e *Engine) withBudget(ctx context.Context) context.Context {
	if _, ok := ctx.Value(budgetContextKey{}).(*runBudget); ok {
		return ctx
	}
	return newBudgetContext(ctx, e.limits)
}

func (b *runBudget) admit() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return b.err
	}
	if (b.limits.MaxInputTokens > 0 && b.meter.InputTokens >= b.limits.MaxInputTokens) ||
		(b.limits.MaxOutputTokens > 0 && b.meter.OutputTokens >= b.limits.MaxOutputTokens) ||
		(b.limits.MaxCostMicros > 0 && b.meter.CostMicros >= b.limits.MaxCostMicros) {
		return ErrBudgetExceeded
	}
	return nil
}

func (b *runBudget) record(usage provider.Usage) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	total, ok := b.meter.add(usage)
	if !ok {
		b.err = fmt.Errorf("%w: negative or overflowing provider usage", ErrBudgetExceeded)
		return b.err
	}
	b.meter = total
	if total.exceeds(b.limits) {
		b.err = ErrBudgetExceeded
	}
	return b.err
}

func (e *Engine) generate(ctx context.Context, model provider.ModelProvider, request provider.Request) (provider.Response, error) {
	budget := ctx.Value(budgetContextKey{}).(*runBudget)
	if err := budget.admit(); err != nil {
		return provider.Response{}, err
	}
	// Calls admitted concurrently may finish; never hold the lock across network IO.
	response, err := model.Generate(ctx, request)
	if budgetErr := budget.record(response.Usage); budgetErr != nil {
		return response, budgetErr
	}
	return response, err
}
