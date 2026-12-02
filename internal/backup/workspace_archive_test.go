package backup

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/aicouncil/aicouncil/internal/storage/sqlite"
)

func TestEncryptedBackupRestoreIncludesWorkspace(t *testing.T) {
	root := t.TempDir()
	databasePath := filepath.Join(root, "council.db")
	database, err := sqlite.Open(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	pool, _ := database.DB()
	pool.Close()
	artifacts := filepath.Join(root, "artifacts")
	if err = os.Mkdir(artifacts, 0700); err != nil {
		t.Fatal(err)
	}
	workspace := filepath.Join(root, "workspace")
	if err = os.MkdirAll(filepath.Join(workspace, "nested"), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(workspace, "README.md"), []byte("snapshot"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(workspace, "nested", "state.json"), []byte("state"), 0600); err != nil {
		t.Fatal(err)
	}
	runnerDatabasePath := filepath.Join(root, "runner.db")
	runnerDatabase, err := sqlite.Open(runnerDatabasePath)
	if err != nil {
		t.Fatal(err)
	}
	if err = runnerDatabase.Exec("CREATE TABLE probe(value TEXT)").Error; err != nil {
		t.Fatal(err)
	}
	if err = runnerDatabase.Exec("INSERT INTO probe(value) VALUES (?)", "runner state").Error; err != nil {
		t.Fatal(err)
	}
	runnerPool, _ := runnerDatabase.DB()
	runnerPool.Close()
	key := make([]byte, 32)
	archive := filepath.Join(root, "workspace-backup.aicb")
	if err = CreateWithWorkspaceAndRunnerDB(databasePath, artifacts, workspace, runnerDatabasePath, archive, key); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(root, "restored")
	if err = Restore(archive, destination, key, true, true); err != nil {
		t.Fatal(err)
	}
	for relativePath, want := range map[string]string{
		"README.md":                           "snapshot",
		filepath.Join("nested", "state.json"): "state",
	} {
		got, readErr := os.ReadFile(filepath.Join(destination, "workspace", relativePath))
		if readErr != nil || string(got) != want {
			t.Fatalf("restored workspace file %q = %q, %v; want %q", relativePath, got, readErr, want)
		}
	}
	restoredRunner, err := sqlite.Open(filepath.Join(destination, "runner.db"))
	if err != nil {
		t.Fatal(err)
	}
	var runnerState string
	if err = restoredRunner.Raw("SELECT value FROM probe").Scan(&runnerState).Error; err != nil {
		t.Fatal(err)
	}
	restoredRunnerPool, _ := restoredRunner.DB()
	restoredRunnerPool.Close()
	if runnerState != "runner state" {
		t.Fatalf("restored Runner state = %q", runnerState)
	}
}
