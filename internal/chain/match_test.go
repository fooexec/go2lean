package chain

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestNameMatches(t *testing.T) {
	cases := []struct {
		name, feature string
		want          bool
	}{
		{"memcpy", "memcpy", true},
		{"llvm.memcpy.p0.p0.i64", "llvm.memcpy", true},
		{"llvm.memcpy.p0.p0.i64", "memcpy", false},
		{"__memcpy_chk", "memcpy", false},
		{"get_bits", "get_bits1", false},
	}
	for _, c := range cases {
		if got := NameMatches(c.name, c.feature); got != c.want {
			t.Errorf("NameMatches(%q, %q) = %v, want %v", c.name, c.feature, got, c.want)
		}
	}
}

func TestImpactMatches(t *testing.T) {
	if !ImpactMatches([]string{"oob-write"}, "rce") {
		t.Error("rce should select a memory write")
	}
	if !ImpactMatches([]string{"memory-write"}, "rce") {
		t.Error("rce should select memory-write")
	}
	if ImpactMatches([]string{"oob-read", "crash"}, "rce") {
		t.Error("rce must not select a mere read or crash")
	}
	if !ImpactMatches([]string{"oob-read"}, "oob-read") {
		t.Error("exact impact")
	}
}

func TestReportJSONIsValid(t *testing.T) {
	r := Report{
		Project: "p", Revision: "abc", At: "HEAD",
		Chains: []string{"a"},
		Live:   []LivenessRow{{Instance: "i", Chain: "a", Defect: "C1", State: StateAffected, Reason: "r"}},
		Files:  []ScanResult{{File: "f.c", Functions: 1, Candidates: []Candidate{{File: "f.c", Function: "f", Line: 2, Chains: []string{"a"}, Source: "s", Sink: "t", Score: 50}}}},
	}
	dir := t.TempDir()
	if err := r.Write(dir); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "candidates.json"))
	if err != nil {
		t.Fatal(err)
	}
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, b)
	}
}

func TestLiveAtMultipleRanges(t *testing.T) {
	dir, shas := testRepo(t)
	g := NewGit(dir)
	// One range is fixed, the other is still open: any affected range wins.
	inst := Instance{ID: "m", Chain: "c", Ranges: []Range{
		{Type: "GIT", Events: []Event{{Introduced: "0"}, {Fixed: shas[1]}}},
		{Type: "GIT", Events: []Event{{Introduced: "0"}, {Fixed: shas[3]}}},
	}}
	if got := LiveAt(g, shas[2], inst, ""); got.State != StateAffected {
		t.Fatalf("state = %s, want affected", got.State)
	}
}
