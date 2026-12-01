//go:build !linux && !darwin && !windows

package sqlite

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestInstanceLockUnsupportedPlatform(t *testing.T) {
	lock, err := AcquireInstanceLock(filepath.Join(t.TempDir(), "state.db"))
	if lock != nil {
		_ = lock.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "unsupported") {
		t.Fatalf("file lock error = %v, want unsupported platform", err)
	}
	memory, err := AcquireInstanceLock(":memory:")
	if err != nil {
		t.Fatalf("memory lock: %v", err)
	}
	if err := memory.Close(); err != nil {
		t.Fatal(err)
	}
}
