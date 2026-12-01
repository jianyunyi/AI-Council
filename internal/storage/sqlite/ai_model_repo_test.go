package sqlite

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAIModelRepoOwnedOperations(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "owned-models.db"))
	require.NoError(t, err)
	repo := NewAIModelRepo(db)
	ctx := context.Background()
	for _, owner := range []string{"alice", "bob", ""} {
		id := "model-" + owner
		require.NoError(t, repo.CreateWithWorkspace(ctx, &AIModelRecord{
			ID: id, ProviderProfileID: "profile-" + owner, Model: "model", Handle: id,
			DisplayName: owner, Status: "active", CreatedBy: owner,
		}, &ModelWorkspaceRecord{WorkspaceID: "workspace-" + owner, Status: "error"}))
	}
	for _, owner := range []string{"alice", ""} {
		_, err := repo.GetOwned(ctx, "model-bob", owner)
		require.ErrorIs(t, err, ErrAIModelNotFound)
		_, err = repo.GetWorkspaceOwned(ctx, "model-bob", owner)
		require.ErrorIs(t, err, ErrAIModelNotFound)
		err = repo.UpdateFieldsOwned(ctx, "model-bob", owner, map[string]any{"status": "disabled"})
		require.ErrorIs(t, err, ErrAIModelNotFound)
		changed, err := repo.RequeueWorkspaceOwned(ctx, "model-bob", owner)
		require.NoError(t, err)
		require.False(t, changed)
		changed, err = repo.ArchiveWorkspaceOwned(ctx, "model-bob", owner)
		require.NoError(t, err)
		require.False(t, changed)
	}
	for _, owner := range []string{"alice", "bob", ""} {
		items, err := repo.ListOwned(ctx, AIModelFilter{}, owner)
		require.NoError(t, err)
		require.Len(t, items, 1)
		require.Equal(t, owner, items[0].CreatedBy)
	}
	items, err := repo.ListOwned(ctx, AIModelFilter{ProviderProfileID: "profile-bob"}, "alice")
	require.NoError(t, err)
	require.Empty(t, items)
	model, err := repo.Get(ctx, "model-bob")
	require.NoError(t, err)
	require.Equal(t, "active", model.Status)
	workspace, err := repo.GetWorkspace(ctx, "model-bob")
	require.NoError(t, err)
	require.Equal(t, "error", workspace.Status)
	changed, err := repo.RequeueWorkspaceOwned(ctx, "model-bob", "bob")
	require.NoError(t, err)
	require.True(t, changed)
	changed, err = repo.ArchiveWorkspaceOwned(ctx, "model-bob", "bob")
	require.NoError(t, err)
	require.True(t, changed)
	require.NoError(t, repo.UpdateFieldsOwned(ctx, "model-bob", "bob", map[string]any{"status": "disabled"}))
}
