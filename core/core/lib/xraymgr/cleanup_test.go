package xraymgr

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCleanupOldRuntimesKeepsCurrentAndPrev(t *testing.T) {
	base := t.TempDir()
	for _, name := range []string{"v0.9.0", "v1.0.0", "v2.0.0", "not-a-version"} {
		if err := os.MkdirAll(filepath.Join(base, name), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(base, "v0.1.0"), []byte("file"), 0644); err != nil {
		t.Fatal(err)
	}
	cleanupOldRuntimesIn(base, "v2.0.0")
	for _, want := range []string{"v2.0.0", "v1.0.0", "not-a-version", "v0.1.0"} {
		if _, err := os.Stat(filepath.Join(base, want)); err != nil {
			t.Errorf("expected %s to be kept: %v", want, err)
		}
	}
	if _, err := os.Stat(filepath.Join(base, "v0.9.0")); !os.IsNotExist(err) {
		t.Errorf("v0.9.0 should have been removed, stat err=%v", err)
	}
	if compareVersions("v26.11.9", "v26.9.0") <= 0 {
		t.Error("v26.11.9 must sort after v26.9.0 (numeric, not lexicographic)")
	}
}
