package group

import (
	"context"
	"testing"
	"time"

	store "github.com/aicouncil/aicouncil/internal/storage/sqlite"
)

func costInv(gid, rid, aimID, model, purpose string, tokens int, costMicros int64, status string, at time.Time) *store.GroupModelInvocationRecord {
	return &store.GroupModelInvocationRecord{ID: newID("inv_"), GroupID: gid, RequirementID: rid, AIModelID: aimID,
		Purpose: purpose, Model: model, InputTokens: int64(tokens * 2 / 3), OutputTokens: int64(tokens - tokens*2/3),
		EstimatedCostMicros: costMicros, Status: status, CreatedAt: at.UTC()}
}

func TestGroupCostsAggregation(t *testing.T) {
	e := newLoadEnv(t, ldOpts{groups: 2, ais: 1, aiPool: 1, ops: 1, hubBuffer: 64}) // C9
	ctx := context.Background()
	g0, g1 := e.groups[0], e.groups[1]
	e.dispatch(t, g0, g0.owner, g0.aiHandles[0], "c1")
	rid := e.requirements(t, g0)[0].ID
	now := e.svc.now()
	rows := []*store.GroupModelInvocationRecord{
		costInv(g0.id, rid, "aim_ld_0", "m-0", "propose", 300, 0, "ok", now.Add(-time.Hour)),
		costInv(g0.id, rid, "aim_ld_0", "m-0", "review", 100, 0, "error", now.Add(-time.Hour)),
		costInv(g0.id, rid, "", "m-redteam", "redteam", 60, 0, "ok", now.Add(-time.Hour)),
		costInv(g0.id, rid, "aim_ld_0", "m-0", "propose", 999, 0, "ok", now.Add(-40*24*time.Hour)), // outside default window
		costInv(g1.id, "", "aim_ld_0", "m-0", "propose", 50, 2500, "ok", now.Add(-time.Hour)),       // priced, other group
	}
	for _, r := range rows {
		if err := e.svc.reqRepo.CreateInvocation(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	rep, err := e.svc.GroupCosts(ctx, g0.owner, g0.id, CostWindowInput{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Totals.TotalTokens != 460 || rep.Totals.Calls != 3 || rep.Totals.ErrorCalls != 1 || rep.Totals.USD != nil {
		t.Fatalf("totals=%+v", rep.Totals)
	}
	if len(rep.ByModel) != 2 || rep.ByModel[0].Label != "@ld-ai-0" || rep.ByModel[0].TotalTokens != 400 {
		t.Fatalf("by model=%+v", rep.ByModel)
	}
	if rep.ByModel[1].Detail != "红队席位" || rep.ByModel[1].Label != "m-redteam" {
		t.Fatalf("red-team line=%+v", rep.ByModel[1])
	}
	if len(rep.ByRequirement) != 1 || rep.ByRequirement[0].Key != rid || rep.ByRequirement[0].Label == "" {
		t.Fatalf("by requirement=%+v", rep.ByRequirement)
	}
	purposes := map[string]int64{}
	for _, p := range rep.ByPurpose {
		purposes[p.Key] = p.TotalTokens
	}
	if purposes["propose"] != 300 || purposes["review"] != 100 || purposes["redteam"] != 60 {
		t.Fatalf("by purpose=%v", purposes)
	}

	// A window reaching back 60 days includes the old row.
	wide, err := e.svc.GroupCosts(ctx, g0.owner, g0.id, CostWindowInput{From: now.Add(-60 * 24 * time.Hour).Format(time.RFC3339)})
	if err != nil || wide.Totals.TotalTokens != 1459 {
		t.Fatalf("wide=%+v err=%v", wide, err)
	}

	// USD appears only for priced lines, and data from the other group never mixes in.
	rep1, err := e.svc.GroupCosts(ctx, g1.owner, g1.id, CostWindowInput{})
	if err != nil || rep1.Totals.USD == nil || *rep1.Totals.USD != 0.0025 || rep1.Totals.TotalTokens != 50 {
		t.Fatalf("g1=%+v err=%v", rep1, err)
	}
	if len(rep1.ByRequirement) != 1 || rep1.ByRequirement[0].Label != "（无需求）" {
		t.Fatalf("g1 requirements=%+v", rep1.ByRequirement)
	}
}

func TestGroupCostsAccess(t *testing.T) {
	e := newLoadEnv(t, ldOpts{groups: 2, ais: 1, aiPool: 1, ops: 1, hubBuffer: 64})
	ctx := context.Background()
	g0, g1 := e.groups[0], e.groups[1]
	if _, err := e.svc.GroupCosts(ctx, g0.ops[0], g0.id, CostWindowInput{}); err != nil {
		t.Fatalf("operator member: %v", err)
	}
	if _, err := e.svc.GroupCosts(ctx, g1.owner, g0.id, CostWindowInput{}); code(err) != "group_not_found" {
		t.Fatalf("non-member: %v", err)
	}
	readAny := Actor{UserID: g1.owner.UserID, ReadAny: true}
	if _, err := e.svc.GroupCosts(ctx, readAny, g0.id, CostWindowInput{}); code(err) != "group_not_found" {
		t.Fatalf("read:any non-member must still get 404 (C5): %v", err)
	}
	if _, err := e.svc.GroupCosts(ctx, g0.owner, g0.id, CostWindowInput{From: "yesterday"}); code(err) != "invalid_window" {
		t.Fatalf("bad window: %v", err)
	}
	now := e.svc.now()
	if _, err := e.svc.GroupCosts(ctx, g0.owner, g0.id, CostWindowInput{
		From: now.Add(-400 * 24 * time.Hour).Format(time.RFC3339)}); code(err) != "invalid_window" {
		t.Fatalf("window too wide: %v", err)
	}
}

func TestAdminGroupCosts(t *testing.T) {
	e := newLoadEnv(t, ldOpts{groups: 3, ais: 1, aiPool: 1, ops: 1, hubBuffer: 64})
	ctx := context.Background()
	now := e.svc.now()
	for i, tokens := range []int{10, 500, 90} {
		if err := e.svc.reqRepo.CreateInvocation(ctx, costInv(e.groups[i].id, "", "aim_ld_0", "m-0", "propose", tokens, 0, "ok", now.Add(-time.Minute))); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.svc.ListGroupCosts(ctx, e.groups[0].owner, CostWindowInput{}, 0, 0); code(err) != "forbidden" {
		t.Fatalf("no read:any: %v", err)
	}
	admin := Actor{UserID: "u_admin", ReadAny: true}
	page, err := e.svc.ListGroupCosts(ctx, admin, CostWindowInput{}, 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 3 || len(page.Items) != 2 || page.Items[0].GroupID != e.groups[1].id || page.Totals.TotalTokens != 600 {
		t.Fatalf("page=%+v", page)
	}
	if page.Items[0].Name != "load-1" || page.Items[0].USD != nil {
		t.Fatalf("row=%+v", page.Items[0])
	}
	next, err := e.svc.ListGroupCosts(ctx, admin, CostWindowInput{}, 2, 2)
	if err != nil || len(next.Items) != 1 || next.Items[0].GroupID != e.groups[0].id {
		t.Fatalf("second page=%+v err=%v", next, err)
	}
}

func TestResolveCostWindowDefaults(t *testing.T) {
	now := time.Date(2026, 11, 25, 5, 0, 0, 0, time.UTC)
	from, to, err := resolveCostWindow(CostWindowInput{}, now)
	if err != nil || !to.Equal(now) || !from.Equal(now.Add(-defaultCostWindow)) {
		t.Fatalf("from=%v to=%v err=%v", from, to, err)
	}
	if _, _, err := resolveCostWindow(CostWindowInput{From: now.Format(time.RFC3339), To: now.Format(time.RFC3339)}, now); err == nil {
		t.Fatal("empty window must be rejected")
	}
}
