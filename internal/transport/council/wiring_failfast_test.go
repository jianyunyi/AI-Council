package council

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/aicouncil/aicouncil/internal/app/group"
	"github.com/aicouncil/aicouncil/internal/council/roles"
	storage "github.com/aicouncil/aicouncil/internal/storage/sqlite"
	"github.com/stretchr/testify/require"
)

// P10.3: the P8/P9 group wiring is unconditional in production and the
// installers fail loudly — naming the missing dependency — instead of
// silently leaving the server in the P7/P8 behavior. These tests pin
// both directions at the wiring layer: all deps present installs and
// enables; each missing dep returns a locatable error.

// wiringFixture builds the minimal fully-wired API + group service the
// P8/P9 installers need: persistent store, AI model registry, groups,
// and a roles resolver.
func wiringFixture(t *testing.T) (*API, *group.Service, *roles.Resolver) {
	t.Helper()
	db, err := storage.Open(filepath.Join(t.TempDir(), "wiring.db"))
	require.NoError(t, err)
	pool, _ := db.DB()
	t.Cleanup(func() { _ = pool.Close() })
	api := NewPersistentAPI(db)
	require.NotNil(t, InstallAIModels(api))
	svc := InstallGroups(api)
	require.NotNil(t, svc)
	resolver := roles.NewResolver(storage.NewCouncilRolesRepository(db),
		func(context.Context, string) ([]roles.ProfileInfo, error) { return nil, nil })
	return api, svc, resolver
}

// persistentAPI opens a fresh persistent API with no installers run.
func persistentAPI(t *testing.T) *API {
	t.Helper()
	db, err := storage.Open(filepath.Join(t.TempDir(), "bare.db"))
	require.NoError(t, err)
	pool, _ := db.DB()
	t.Cleanup(func() { _ = pool.Close() })
	return NewPersistentAPI(db)
}

func groupErrCode(err error) string {
	var gerr *group.Error
	if errors.As(err, &gerr) {
		return gerr.Code
	}
	return ""
}

func TestInstallGroupWiringSucceedsAndEnables(t *testing.T) {
	api, svc, resolver := wiringFixture(t)
	require.NoError(t, InstallGroupPushdown(api, svc, resolver))
	require.NoError(t, InstallGroupResults(api, svc))

	// Probe the guards with bogus IDs: the disabled check is the first
	// statement of Approve/OpenArtifact, so any other error proves the
	// feature is installed.
	ctx := context.Background()
	actor := group.Actor{UserID: "u_none"}
	_, err := svc.Approve(ctx, actor, "g_none", "r_none", group.ApproveInput{})
	require.Error(t, err)
	require.NotEqual(t, "pushdown_unavailable", groupErrCode(err), "approve probe: %v", err)

	_, _, err = svc.OpenArtifact(ctx, actor, "g_none", "r_none", "a_none")
	require.Error(t, err)
	require.NotEqual(t, "results_unavailable", groupErrCode(err), "open artifact probe: %v", err)
}

func TestInstallGroupPushdownMissingDeps(t *testing.T) {
	api, svc, resolver := wiringFixture(t)
	bare := persistentAPI(t)
	cases := []struct {
		name string
		call func() error
		want string
	}{
		{"nil api", func() error { return InstallGroupPushdown(nil, svc, resolver) }, "api is nil"},
		{"nil group service", func() error { return InstallGroupPushdown(api, nil, resolver) }, "group service is nil"},
		{"nil resolver", func() error { return InstallGroupPushdown(api, svc, nil) }, "roles resolver is nil"},
		{"in-memory api", func() error { return InstallGroupPushdown(NewAPI(), svc, resolver) }, "db is nil"},
		{"no ai models", func() error { return InstallGroupPushdown(bare, svc, resolver) }, "AI model registry"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call()
			require.Error(t, err)
			require.ErrorIs(t, err, ErrInstallGroupPushdown)
			require.Contains(t, err.Error(), tc.want)
		})
	}
}

func TestInstallGroupResultsMissingDeps(t *testing.T) {
	api, svc, _ := wiringFixture(t)
	noStore := persistentAPI(t)
	noStore.artifactRepo = nil
	cases := []struct {
		name string
		call func() error
		want string
	}{
		{"nil api", func() error { return InstallGroupResults(nil, svc) }, "api is nil"},
		{"nil group service", func() error { return InstallGroupResults(api, nil) }, "group service is nil"},
		{"in-memory api", func() error { return InstallGroupResults(NewAPI(), svc) }, "db is nil"},
		{"no artifact store", func() error { return InstallGroupResults(noStore, svc) }, "artifact store"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call()
			require.Error(t, err)
			require.ErrorIs(t, err, ErrInstallGroupResults)
			require.Contains(t, err.Error(), tc.want)
		})
	}
}
