package pipeline

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fooexec/countersign/internal/contract"
)

// The end of a run: tier-1 findings with their PoC, the rest counted.
func TestWriteBrief(t *testing.T) {
	v := func(id string, tier int) Finding {
		return Finding{
			Verdict: &contract.Verdict{Counterexample: id, PocDir: "out/poc/" + id,
				Observed: map[string]string{"panic": "index out of range"},
				Evidence: contract.Evidence{PanicSite: "a.go:3"},
				Rank:     &contract.Rank{Tier: tier}},
			Property: &contract.Property{Target: id, NL: id + " does not panic on any input"},
		}
	}
	s := &Summary{Properties: 9, Confirmed: []Finding{v("F", 1), v("g", 2), v("h", 2)}, Spurious: []Finding{v("s", 0)}}
	var out bytes.Buffer
	s.WriteBrief(&out, "out/summary.md")
	got := out.String()
	for _, want := range []string{
		"9 properties checked",
		"1 confirmed finding a caller can reach or that violate a spec, 1 place:",
		"1 spurious, 0 inconclusive",
		"confirmed: F",
		"at a.go:3: map[panic:index out of range]",
		"PoC: out/poc/F",
		"2 more confirmed that depend on what callers pass or on package state",
		"full summary: out/summary.md",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("brief misses %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "confirmed: g") {
		t.Errorf("a tier-2 finding is listed:\n%s", got)
	}
}

// Findings that panic at the same line are one entry.
func TestWriteBriefGroupsBySite(t *testing.T) {
	f := func(id string) Finding {
		return Finding{Verdict: &contract.Verdict{Counterexample: id, Evidence: contract.Evidence{PanicSite: "flag.go:950"},
			Rank: &contract.Rank{Tier: 1}}, Property: &contract.Property{Target: "t_" + id, NL: id + " does not panic on any input"}}
	}
	s := &Summary{Confirmed: []Finding{f("BoolP"), f("IntP"), f("StringP")}}
	var out bytes.Buffer
	s.WriteBrief(&out, "summary.md")
	if got := out.String(); strings.Count(got, "confirmed: ") != 1 || !strings.Contains(got, "confirmed: BoolP, IntP, StringP") {
		t.Errorf("not grouped by site:\n%s", got)
	}
}

// A runtime error comes before an explicit panic, which is labelled.
func TestWriteBriefRuntimeErrorsFirst(t *testing.T) {
	f := func(id, site, panic, kind string) Finding {
		return Finding{
			Verdict: &contract.Verdict{Counterexample: id, Observed: map[string]string{"panic": panic},
				Evidence: contract.Evidence{PanicSite: site}, Rank: &contract.Rank{Tier: 1}},
			Counterexample: &contract.Counterexample{ModelOutput: &contract.ModelOutput{Res: "panic", Panic: contract.PanicKind(kind)}},
			Property:       &contract.Property{NL: id + " does not panic on any input"},
		}
	}
	s := &Summary{Confirmed: []Finding{
		f("BoolP", "flag.go:969", "shorthand is more than one ASCII character", "explicit"),
		f("Error", "errors.go:70", "runtime error: index out of range [0] with length 0", "index_out_of_range"),
	}}
	var out bytes.Buffer
	s.WriteBrief(&out, "summary.md")
	got := out.String()
	if strings.Index(got, "confirmed: Error") > strings.Index(got, "confirmed: BoolP") {
		t.Errorf("the runtime error is not first:\n%s", got)
	}
	if strings.Count(got, "an explicit panic of the package") != 1 {
		t.Errorf("the explicit panic is not labelled once:\n%s", got)
	}
}

// writeFuzzResult drops a countersign-fuzz round-0 result file where
// internal/fuzzexport.Run would, so Summarize can read it back.
func writeFuzzResult(t *testing.T, root, property, status, message string) {
	t.Helper()
	dir := filepath.Join(root, "fuzz")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(map[string]string{"property": property, "status": status, "message": message})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, property+".json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// A model-confirmed violation that countersign fuzz holds on is exactly the
// case #317 lost in a hand-written write-up: Summarize must flag it
// itself, from each engine's own record.
func TestSummarizeFlagsConfirmedButFuzzHeld(t *testing.T) {
	w := contract.Workspace{Root: t.TempDir()}
	if err := w.WriteProperty(&contract.Property{ID: "p1", Target: "t1", Kind: contract.KindNoPanic, Frontend: "gossa"}); err != nil {
		t.Fatal(err)
	}
	if err := w.WriteCounterexample(&contract.Counterexample{ID: "cx1", Property: "p1", Frontend: "gossa", Engine: "random", Inputs: map[string]string{}}); err != nil {
		t.Fatal(err)
	}
	if err := w.WriteVerdict(&contract.Verdict{Counterexample: "cx1", Status: contract.VerdictConfirmed}); err != nil {
		t.Fatal(err)
	}
	writeFuzzResult(t, w.Root, "p1", "held", "")

	s, err := Summarize(w)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Disagreements) != 1 || s.Disagreements[0].Property != "p1" || s.Disagreements[0].Model != "confirmed" || s.Disagreements[0].Fuzz != "held" {
		t.Fatalf("want one confirmed/held disagreement on p1, got %+v", s.Disagreements)
	}
	var out bytes.Buffer
	s.WriteMarkdown(&out)
	if got := out.String(); !strings.Contains(got, "Engine disagreements (1)") || !strings.Contains(got, "`p1`") {
		t.Errorf("markdown does not report the disagreement:\n%s", got)
	}
	out.Reset()
	s.WriteBrief(&out, "out/summary.md")
	if got := out.String(); !strings.Contains(got, "1 disagreement between the model and countersign fuzz") {
		t.Errorf("brief does not report the disagreement:\n%s", got)
	}
}

// countersign fuzz violating a property the model searched but never confirmed
// is the symmetric case (it could equally be a spurious model verdict, or
// a real bug the model's own search missed): also flagged.
func TestSummarizeFlagsFuzzViolatedButModelDidNot(t *testing.T) {
	w := contract.Workspace{Root: t.TempDir()}
	if err := w.WriteProperty(&contract.Property{ID: "p2", Target: "t2", Kind: contract.KindNoPanic, Frontend: "gossa"}); err != nil {
		t.Fatal(err)
	}
	if err := w.WriteHuntRecord(&contract.HuntRecord{Property: "p2", Summary: "held"}); err != nil {
		t.Fatal(err)
	}
	writeFuzzResult(t, w.Root, "p2", "violated", "countersign: SpecP2 is false")

	s, err := Summarize(w)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Disagreements) != 1 || s.Disagreements[0].Property != "p2" || s.Disagreements[0].Model != "no counterexample" || s.Disagreements[0].Fuzz != "violated" {
		t.Fatalf("want one no-counterexample/violated disagreement on p2, got %+v", s.Disagreements)
	}

	// A property the model never even searched is not a disagreement.
	w2 := contract.Workspace{Root: t.TempDir()}
	if err := w2.WriteProperty(&contract.Property{ID: "p3", Target: "t3", Kind: contract.KindNoPanic, Frontend: "gossa"}); err != nil {
		t.Fatal(err)
	}
	writeFuzzResult(t, w2.Root, "p3", "violated", "countersign: SpecP3 is false")
	s2, err := Summarize(w2)
	if err != nil {
		t.Fatal(err)
	}
	if len(s2.Disagreements) != 0 {
		t.Errorf("an unsearched property should not be a disagreement, got %+v", s2.Disagreements)
	}
}

// A violated spec is listed whatever its rank: it is the finding the user
// asked for (examples/overflow's SpecSum ranks tier 2).
func TestWriteBriefListsSpecViolations(t *testing.T) {
	s := &Summary{Properties: 2, Confirmed: []Finding{{
		Verdict:  &contract.Verdict{Counterexample: "cx", Observed: map[string]string{"ret": "-9"}, Rank: &contract.Rank{Tier: 2}},
		Property: &contract.Property{Kind: contract.KindPostcondition, Target: "Sum", NL: "Sum satisfies the spec-in-Go oracle SpecSum"},
	}}}
	var out bytes.Buffer
	s.WriteBrief(&out, "summary.md")
	got := out.String()
	for _, want := range []string{"1 confirmed finding a caller can reach or that violate a spec, 1 place:", "confirmed: Sum", "spec violated: Sum satisfies the spec-in-Go oracle SpecSum"} {
		if !strings.Contains(got, want) {
			t.Errorf("brief misses %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "more confirmed") {
		t.Errorf("the spec violation is also counted as another finding:\n%s", got)
	}
}
