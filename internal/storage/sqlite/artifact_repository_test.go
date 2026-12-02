package sqlite

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/aicouncil/aicouncil/internal/core/artifact"
	"github.com/aicouncil/aicouncil/internal/council/schema"
	"github.com/stretchr/testify/require"
)

func TestArtifactRepositoryRoundTripAndDetectsTampering(t *testing.T) {
	root := t.TempDir()
	db, err := Open(filepath.Join(root, "council.db"))
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	repo := NewArtifactRepository(db, filepath.Join(root, "artifacts"))
	env, err := artifact.New("proposal", "artifact-1", "", schema.Proposal{ID: "p1", Summary: "safe"})
	require.NoError(t, err)
	require.NoError(t, repo.Save(context.Background(), "run-1", env))
	loaded, err := repo.Load(context.Background(), env.ID)
	require.NoError(t, err)
	require.Equal(t, env.ContentHash, loaded.ContentHash)
	require.JSONEq(t, string(env.Content), string(loaded.Content))

	path := filepath.Join(root, "artifacts", "run-1", "artifact-1.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"tampered":true}`), 0o600))
	_, err = repo.Load(context.Background(), env.ID)
	require.Error(t, err)
}

func TestArtifactRepositoryRecoversExistingFileAndRefusesDifferentContent(t *testing.T) {
	root := t.TempDir()
	db, err := Open(filepath.Join(root, "council.db"))
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	repo := NewArtifactRepository(db, filepath.Join(root, "artifacts"))
	env, err := artifact.New("runner.verification", "artifact-recovery", "run-1", map[string]string{"status": "SUCCEEDED"})
	require.NoError(t, err)
	raw, err := json.Marshal(env)
	require.NoError(t, err)
	dir := filepath.Join(root, "artifacts", "run-1")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "artifact-recovery.json"), raw, 0o600), "simulate crash after file publication but before DB index")

	// The first save reconstructs the missing index; the second is the crash
	// window after both file and index were saved but before task SUCCEEDED.
	require.NoError(t, repo.Save(context.Background(), "run-1", env))
	require.NoError(t, repo.Save(context.Background(), "run-1", env))
	loaded, err := repo.LoadForRun(context.Background(), env.ID, "run-1", "")
	require.NoError(t, err)
	require.Equal(t, env.ContentHash, loaded.ContentHash)

	conflicting, err := artifact.New("runner.verification", env.ID, "run-1", map[string]string{"status": "FAILED"})
	require.NoError(t, err)
	require.Error(t, repo.Save(context.Background(), "run-1", conflicting), "an existing stable artifact ID must not be overwritten with different content")
	loaded, err = repo.LoadForRun(context.Background(), env.ID, "run-1", "")
	require.NoError(t, err)
	require.Equal(t, env.ContentHash, loaded.ContentHash)
}
