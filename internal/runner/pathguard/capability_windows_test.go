//go:build windows

package pathguard

import (
	"errors"
	"testing"
)

func TestWindowsCapabilitiesFailClosedUntilNativeAliasFiltering(t *testing.T) {
	if !errors.Is(Supported(), ErrUnsupportedOS) {
		t.Fatal("Windows workspace access must refuse unverified short-name aliases")
	}
	if _, err := New(t.TempDir(), 100); !errors.Is(err, ErrUnsupportedOS) {
		t.Fatalf("New must fail closed on Windows: %v", err)
	}
}
