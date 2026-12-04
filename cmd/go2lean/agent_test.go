package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSaveGuidance(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "out")
	if err := saveGuidance(dir, "  \n"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Errorf("empty guidance created %s", dir)
	}
	if err := saveGuidance(dir, "### c001\nProperty: P\n"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "agent-guidance.md"))
	if err != nil || !strings.Contains(string(b), "### c001") {
		t.Errorf("agent-guidance.md = %q, %v", b, err)
	}
}
