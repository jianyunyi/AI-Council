//go:build linux || darwin || windows

package sqlite

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestInstanceLockExcludesSecondOwnerAndReacquires(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "state.db")
	first, err := AcquireInstanceLock(path)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	assertInstanceLocked(t, path)
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	second, err := AcquireInstanceLock(path)
	if err != nil {
		t.Fatalf("reacquire after release: %v", err)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestInstanceLockAllowsSQLiteOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	lock, err := AcquireInstanceLock(path)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	db, err := Open(path)
	if err != nil {
		t.Fatalf("Open while instance lock is held: %v", err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if !db.Migrator().HasTable(&RunRecord{}) {
		t.Fatal("database was not migrated while instance lock was held")
	}
	if err := pool.Ping(); err != nil {
		t.Fatalf("database access while instance lock is held: %v", err)
	}
	assertInstanceLocked(t, path)
	if err := pool.Close(); err != nil {
		t.Fatal(err)
	}
	assertInstanceLocked(t, path)
}

func TestInstanceLockSameInodeAliases(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.db")
	lock, err := AcquireInstanceLock(path)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	t.Run("relative", func(t *testing.T) {
		cwd, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		relative, err := filepath.Rel(cwd, path)
		if err != nil {
			t.Fatal(err)
		}
		assertInstanceLocked(t, relative)
	})
	for _, alias := range []struct {
		name string
		link func(string, string) error
	}{
		{name: "symlink", link: os.Symlink},
		{name: "hardlink", link: os.Link},
	} {
		t.Run(alias.name, func(t *testing.T) {
			aliasPath := filepath.Join(dir, alias.name+".db")
			if err := alias.link(path, aliasPath); err != nil {
				t.Skipf("%s unavailable: %v", alias.name, err)
			}
			assertInstanceLocked(t, aliasPath)
		})
	}
}

func TestInstanceLockSubprocess(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	lock, err := AcquireInstanceLock(path)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	run := func(want string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestInstanceLockSubprocessHelper$", "-test.v")
		command.Env = append(os.Environ(), "AICOUNCIL_TEST_INSTANCE_LOCK_PATH="+path, "AICOUNCIL_TEST_INSTANCE_LOCK_WANT="+want)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("child expecting %s: %v\n%s", want, err, output)
		}
	}
	run("busy")
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	run("acquired")
}

func TestInstanceLockSubprocessHelper(t *testing.T) {
	path := os.Getenv("AICOUNCIL_TEST_INSTANCE_LOCK_PATH")
	if path == "" {
		return
	}
	lock, err := AcquireInstanceLock(path)
	if os.Getenv("AICOUNCIL_TEST_INSTANCE_LOCK_WANT") == "busy" {
		if lock != nil {
			_ = lock.Close()
		}
		if !errors.Is(err, ErrInstanceActive) {
			t.Fatalf("child lock error = %v, want ErrInstanceActive", err)
		}
		return
	}
	if err != nil {
		t.Fatalf("child acquire: %v", err)
	}
	if err := lock.Close(); err != nil {
		t.Fatalf("child release: %v", err)
	}
}

func TestInstanceLockMemoryAndNilClose(t *testing.T) {
	for i := 0; i < 2; i++ {
		lock, err := AcquireInstanceLock(":memory:")
		if err != nil {
			t.Fatal(err)
		}
		if lock.file != nil || lock.unlock != nil {
			t.Fatal("memory instance lock is not a no-op")
		}
		if err := lock.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err := (*InstanceLock)(nil).Close(); err != nil {
		t.Fatal(err)
	}
}

func TestInstanceLockRejectsAmbiguousPathsBeforeFilesystemChanges(t *testing.T) {
	for _, path := range []string{"", " ", "file:state.db", "FILE:state.db", "FiLe::memory:", "state.db?mode=memory", ":memory:?cache=shared", ":memory:extra", ":temporary:", "invalid\x00.db"} {
		t.Run(strings.ReplaceAll(path, "\x00", "NUL"), func(t *testing.T) {
			lock, err := AcquireInstanceLock(path)
			if lock != nil {
				_ = lock.Close()
			}
			if err == nil {
				t.Fatalf("accepted ambiguous path %q", path)
			}
		})
	}
	parent := filepath.Join(t.TempDir(), "not-created")
	if lock, err := AcquireInstanceLock(filepath.Join(parent, "state.db") + "?mode=memory"); err == nil {
		_ = lock.Close()
		t.Fatal("accepted query-bearing path")
	}
	if _, err := os.Stat(parent); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("query rejection changed filesystem: %v", err)
	}
}

func TestInstanceLockRejectsInvalidFilePaths(t *testing.T) {
	dir := t.TempDir()
	parentFile := filepath.Join(dir, "parent-file")
	if err := os.WriteFile(parentFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{dir, filepath.Join(parentFile, "state.db")} {
		lock, err := AcquireInstanceLock(path)
		if lock != nil {
			_ = lock.Close()
		}
		if err == nil || errors.Is(err, ErrInstanceActive) {
			t.Fatalf("invalid path %q: lock error = %v", path, err)
		}
	}
	t.Run("nonregular", func(t *testing.T) {
		info, err := os.Stat("/dev/null")
		if err != nil || info.Mode().IsRegular() {
			t.Skip("nonregular device path unavailable")
		}
		lock, err := AcquireInstanceLock("/dev/null")
		if lock != nil {
			_ = lock.Close()
		}
		if err == nil || !strings.Contains(err.Error(), "regular") {
			t.Fatalf("nonregular path error = %v", err)
		}
	})
}

func assertInstanceLocked(t *testing.T, path string) {
	t.Helper()
	lock, err := AcquireInstanceLock(path)
	if lock != nil {
		_ = lock.Close()
	}
	if !errors.Is(err, ErrInstanceActive) {
		t.Fatalf("second lock of %q: error = %v, want ErrInstanceActive", path, err)
	}
}
