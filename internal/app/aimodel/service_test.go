package aimodel

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	store "github.com/aicouncil/aicouncil/internal/storage/sqlite"
)

type fakeProfiles map[string]ProfileInfo

func (f fakeProfiles) GetProfile(_ context.Context, id string, _ AccessScope) (ProfileInfo, error) {
	p, ok := f[id]
	if !ok {
		return ProfileInfo{}, ErrProfileNotFound
	}
	return p, nil
}

type fakeModels map[string][]string

func (f fakeModels) ListModels(_ context.Context, id string, _ AccessScope) ([]string, error) {
	return f[id], nil
}

type fakeWS struct {
	mu       sync.Mutex
	n        int
	archived map[string]bool
}

func (f *fakeWS) CreateModelWorkspace(_ context.Context, _, _ string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.n++
	return "ws_" + string(rune('a'+f.n)), nil
}
func (f *fakeWS) ArchiveWorkspace(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.archived[id] = true
	return nil
}
func (f *fakeWS) UnarchiveWorkspace(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.archived, id)
	return nil
}

type fakeRunner struct {
	calls atomic.Int32
	fail  atomic.Bool
}

func (f *fakeRunner) EnsureRunnerWorkspace(_ context.Context, wsID string) (string, error) {
	f.calls.Add(1)
	if f.fail.Load() {
		return "", errors.New("runner unavailable")
	}
	return "rw_" + wsID, nil
}

func newTestService(t *testing.T) (*Service, *fakeRunner, *fakeWS, *store.AIModelRepo) {
	t.Helper()
	// Codebase test style: a real store opened on a temp file (AutoMigrate
	// in store.Open creates the ai_models / model_workspaces tables).
	db, err := store.Open(filepath.Join(t.TempDir(), "db.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		sqlDB, _ := db.DB()
		_ = sqlDB.Close()
	})
	repo := store.NewAIModelRepo(db)
	r := &fakeRunner{}
	ws := &fakeWS{archived: map[string]bool{}}
	svc := NewService(repo,
		fakeProfiles{"pp_1": {ID: "pp_1", Name: "Anthropic prod", ProviderType: "anthropic", Enabled: true, HasKey: true},
			"pp_off": {ID: "pp_off", Enabled: false, HasKey: true}},
		fakeModels{"pp_1": {"claude-sonnet-x"}}, ws, r)
	svc.spawn = func(f func()) { f() } // synchronous for determinism
	return svc, r, ws, repo
}

func TestCreateProvisionsReady(t *testing.T) {
	svc, r, _, _ := newTestService(t)
	v, err := svc.Create(context.Background(), "u_admin", CreateInput{ProviderProfileID: "pp_1", Model: "claude-sonnet-x", Handle: "Claude-Sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	if v.Handle != "claude-sonnet" || v.Workspace == nil || v.Workspace.Status != WSReady || !v.Workspace.RunnerReady {
		t.Fatalf("unexpected view: %+v ws=%+v", v, v.Workspace)
	}
	if r.calls.Load() != 1 {
		t.Fatalf("want 1 runner call, got %d", r.calls.Load())
	}
}

func TestCreateValidation(t *testing.T) {
	svc, _, _, _ := newTestService(t)
	ctx := context.Background()
	cases := []struct {
		in   CreateInput
		code string
	}{
		{CreateInput{ProviderProfileID: "pp_1", Model: "claude-sonnet-x", Handle: "x"}, "invalid_handle"},
		{CreateInput{ProviderProfileID: "pp_nope", Model: "m", Handle: "ok-handle"}, "profile_not_found"},
		{CreateInput{ProviderProfileID: "pp_off", Model: "m", Handle: "ok-handle"}, "profile_disabled"},
		{CreateInput{ProviderProfileID: "pp_1", Model: "gpt-unknown", Handle: "ok-handle"}, "model_not_offered"},
		{CreateInput{ProviderProfileID: "pp_1", Model: "claude-sonnet-x", Handle: "ok-handle",
			DefaultParams: map[string]any{"temperature": 5.0}}, "params_out_of_range"},
	}
	for _, c := range cases {
		_, err := svc.Create(ctx, "u", c.in)
		var se *Error
		if !errors.As(err, &se) || se.Code != c.code {
			t.Fatalf("input %+v: want %s, got %v", c.in, c.code, err)
		}
	}
}

func TestCreateConflictArchivesOrphan(t *testing.T) {
	svc, _, ws, _ := newTestService(t)
	ctx := context.Background()
	if _, err := svc.Create(ctx, "u", CreateInput{ProviderProfileID: "pp_1", Model: "claude-sonnet-x", Handle: "a1"}); err != nil {
		t.Fatal(err)
	}
	_, err := svc.Create(ctx, "u", CreateInput{ProviderProfileID: "pp_1", Model: "claude-sonnet-x", Handle: "a2"})
	var se *Error
	if !errors.As(err, &se) || se.Code != "conflict" {
		t.Fatalf("want conflict, got %v", err)
	}
	if len(ws.archived) != 1 {
		t.Fatalf("orphan workspace must be archived, archived=%v", ws.archived)
	}
}

func TestProvisionIdempotentConcurrent(t *testing.T) {
	svc, r, _, repo := newTestService(t)
	ctx := context.Background()
	r.fail.Store(true)
	v, err := svc.Create(ctx, "u", CreateInput{ProviderProfileID: "pp_1", Model: "claude-sonnet-x", Handle: "c1"})
	if err != nil {
		t.Fatal(err)
	}
	if v.Workspace.Status != WSError {
		t.Fatalf("want error status, got %s", v.Workspace.Status)
	}
	r.fail.Store(false)
	r.calls.Store(0)
	if _, err := repo.RequeueWorkspace(ctx, v.ID); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); svc.Provision(ctx, v.ID) }()
	}
	wg.Wait()
	if r.calls.Load() != 1 {
		t.Fatalf("want exactly 1 registration, got %d", r.calls.Load())
	}
	got, _ := svc.Get(ctx, v.ID, OwnerScope("u"))
	if got.Workspace.Status != WSReady || got.Workspace.Attempts != 2 {
		t.Fatalf("unexpected workspace: %+v", got.Workspace)
	}
	svc.Provision(ctx, v.ID) // ready: no-op
	if r.calls.Load() != 1 {
		t.Fatal("provision on ready workspace must be a no-op")
	}
}

func TestRetryOnlyFromError(t *testing.T) {
	svc, r, _, _ := newTestService(t)
	ctx := context.Background()
	v, _ := svc.Create(ctx, "u", CreateInput{ProviderProfileID: "pp_1", Model: "claude-sonnet-x", Handle: "r1"})
	if _, err := svc.RetryWorkspace(ctx, v.ID, OwnerScope("u")); err == nil {
		t.Fatal("retry on ready must fail")
	}
	_, _ = svc.Disable(ctx, v.ID, OwnerScope("u"))
	r.fail.Store(true)
	st := StatusActive
	got, _ := svc.Update(ctx, v.ID, UpdateInput{Status: &st}, OwnerScope("u"))
	if got.Workspace.Status != WSError {
		t.Fatalf("want error, got %s", got.Workspace.Status)
	}
	r.fail.Store(false)
	got, err := svc.RetryWorkspace(ctx, v.ID, OwnerScope("u"))
	if err != nil || got.Workspace.Status != WSReady {
		t.Fatalf("retry failed: %v %+v", err, got)
	}
}

func TestDisableArchivesAndIsIdempotent(t *testing.T) {
	svc, _, ws, _ := newTestService(t)
	ctx := context.Background()
	v, _ := svc.Create(ctx, "u", CreateInput{ProviderProfileID: "pp_1", Model: "claude-sonnet-x", Handle: "d1"})
	for i := 0; i < 2; i++ {
		got, err := svc.Disable(ctx, v.ID, OwnerScope("u"))
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != StatusDisabled || got.Workspace.Status != WSArchived {
			t.Fatalf("unexpected: %+v %+v", got, got.Workspace)
		}
	}
	if !ws.archived[v.Workspace.WorkspaceID] {
		t.Fatal("workspace must be archived via provisioner")
	}
	// Reactivation unarchives and re-provisions.
	st := StatusActive
	got, err := svc.Update(ctx, v.ID, UpdateInput{Status: &st}, OwnerScope("u"))
	if err != nil {
		t.Fatal(err)
	}
	if got.Workspace.Status != WSReady || ws.archived[v.Workspace.WorkspaceID] {
		t.Fatalf("reactivation failed: %+v", got.Workspace)
	}
}

func TestResponsesHaveNoKeyFields(t *testing.T) {
	svc, _, _, _ := newTestService(t)
	v, _ := svc.Create(context.Background(), "u", CreateInput{ProviderProfileID: "pp_1", Model: "claude-sonnet-x", Handle: "k1"})
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"api_key", "apiKey", "secret", "ciphertext"} {
		if strings.Contains(string(b), bad) {
			t.Fatalf("response leaks %q: %s", bad, b)
		}
	}
}

// ownedProfiles exercises the same explicit ownership contract as the real
// profile adapters, including exact matching for ownerless legacy records.
type ownedProfiles struct {
	owners map[string]string
	infos  map[string]ProfileInfo
}

func (p ownedProfiles) GetProfile(_ context.Context, id string, scope AccessScope) (ProfileInfo, error) {
	owner, ok := p.owners[id]
	if !ok || (!scope.IsGlobalAdmin() && owner != scope.OwnerID()) {
		return ProfileInfo{}, ErrProfileNotFound
	}
	return p.infos[id], nil
}

func TestServiceOwnershipBoundaries(t *testing.T) {
	svc, runner, ws, repo := newTestService(t)
	ctx := context.Background()
	svc.profiles = ownedProfiles{
		owners: map[string]string{"pp_alice": "alice", "pp_bob": "bob", "pp_legacy": ""},
		infos: map[string]ProfileInfo{
			"pp_alice":  {ID: "pp_alice", Name: "Alice provider", Enabled: true, HasKey: true},
			"pp_bob":    {ID: "pp_bob", Name: "Bob private provider", Enabled: true, HasKey: true},
			"pp_legacy": {ID: "pp_legacy", Name: "Legacy provider", Enabled: true, HasKey: true},
		},
	}
	svc.models = nil
	input := func(profile, handle string) CreateInput {
		return CreateInput{ProviderProfileID: profile, Model: "test-model", Handle: handle}
	}
	assertCode := func(err error, code string) {
		t.Helper()
		var se *Error
		if !errors.As(err, &se) || se.Code != code {
			t.Fatalf("want %s, got %v", code, err)
		}
	}

	_, err := svc.Create(ctx, "alice", input("pp_bob", "stolen-model"))
	assertCode(err, "profile_not_found")
	if ws.n != 0 || runner.calls.Load() != 0 {
		t.Fatal("foreign profile must not create or provision a workspace")
	}
	_, err = svc.Create(ctx, "", input("pp_bob", "empty-owner"))
	assertCode(err, "profile_not_found")

	runner.fail.Store(true)
	bob, err := svc.Create(ctx, "bob", input("pp_bob", "bob-model"))
	if err != nil {
		t.Fatal(err)
	}
	alice, err := svc.Create(ctx, "alice", input("pp_alice", "alice-model"))
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := svc.Create(ctx, "", input("pp_legacy", "legacy-model"))
	if err != nil {
		t.Fatal(err)
	}
	for _, scope := range []AccessScope{OwnerScope("alice"), OwnerScope(""), {}} {
		_, err = svc.Get(ctx, bob.ID, scope)
		assertCode(err, "not_found")
		_, err = svc.GetWorkspace(ctx, bob.ID, scope)
		assertCode(err, "not_found")
		name := "changed by foreign actor"
		_, err = svc.Update(ctx, bob.ID, UpdateInput{DisplayName: &name}, scope)
		assertCode(err, "not_found")
		_, err = svc.Disable(ctx, bob.ID, scope)
		assertCode(err, "not_found")
		_, err = svc.RetryWorkspace(ctx, bob.ID, scope)
		assertCode(err, "not_found")
	}
	for _, tc := range []struct {
		scope AccessScope
		want  string
	}{{OwnerScope("alice"), alice.ID}, {OwnerScope("bob"), bob.ID}, {OwnerScope(""), legacy.ID}, {AccessScope{}, legacy.ID}} {
		items, err := svc.List(ctx, store.AIModelFilter{}, tc.scope)
		if err != nil || len(items) != 1 || items[0].ID != tc.want {
			t.Fatalf("ownership list: want %s, got %+v, err=%v", tc.want, items, err)
		}
	}
	items, err := svc.List(ctx, store.AIModelFilter{ProviderProfileID: "pp_bob"}, OwnerScope("alice"))
	if err != nil || len(items) != 0 {
		t.Fatalf("foreign provider filter must stay scoped: %+v %v", items, err)
	}
	unchanged, err := repo.Get(ctx, bob.ID)
	if err != nil || unchanged.DisplayName != "bob-model" || unchanged.Status != StatusActive {
		t.Fatalf("foreign write changed Bob's model: %+v %v", unchanged, err)
	}
	workspace, err := repo.GetWorkspace(ctx, bob.ID)
	if err != nil || workspace.Status != WSError || workspace.Attempts != 1 || ws.archived[bob.Workspace.WorkspaceID] {
		t.Fatalf("foreign write changed Bob's workspace: %+v %v", workspace, err)
	}
	if runner.calls.Load() != 3 {
		t.Fatalf("foreign retry invoked runner: %d calls", runner.calls.Load())
	}

	// Explicit administrator access is independent from an empty owner.
	items, err = svc.List(ctx, store.AIModelFilter{}, GlobalAdminScope())
	if err != nil || len(items) != 3 {
		t.Fatalf("explicit administrator list: %+v %v", items, err)
	}
	got, err := svc.Get(ctx, bob.ID, GlobalAdminScope())
	if err != nil || got.ProviderName != "Bob private provider" {
		t.Fatalf("explicit administrator get: %+v %v", got, err)
	}
	runner.fail.Store(false)
	got, err = svc.RetryWorkspace(ctx, bob.ID, OwnerScope("bob"))
	if err != nil || got.Workspace.Status != WSReady {
		t.Fatalf("owner retry failed: %+v %v", got, err)
	}
	got, err = svc.Disable(ctx, bob.ID, GlobalAdminScope())
	if err != nil || got.Status != StatusDisabled || got.Workspace.Status != WSArchived {
		t.Fatalf("explicit administrator disable failed: %+v %v", got, err)
	}
}

func TestCreateGlobalAdminRejectsForeignProfile(t *testing.T) {
	svc, _, ws, _ := newTestService(t)
	svc.profiles = ownedProfiles{
		owners: map[string]string{"pp_bob": "bob"},
		infos:  map[string]ProfileInfo{"pp_bob": {ID: "pp_bob", OwnerUserID: "bob", Name: "Bob provider", Enabled: true, HasKey: true}},
	}
	svc.models = nil
	_, err := svc.CreateGlobalAdmin(context.Background(), "admin", CreateInput{ProviderProfileID: "pp_bob", Model: "model", Handle: "admin-enabled"})
	var serviceErr *Error
	if !errors.As(err, &serviceErr) || serviceErr.Code != "profile_owner_mismatch" {
		t.Fatalf("cross-owner model creation error = %v, want profile_owner_mismatch", err)
	}
	if ws.n != 0 {
		t.Fatal("cross-owner profile must be rejected before creating a model workspace")
	}
}
