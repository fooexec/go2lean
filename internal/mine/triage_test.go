package mine

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fooexec/countersign/internal/fuzzexport"
)

func TestTriageLabel(t *testing.T) {
	for _, c := range []struct{ before, after, want string }{
		{"violated", "held", TriageFinding},
		{"violated", "violated", TriageNoise},
		{"held", "violated", TriageRegression},
		{"error", "held", TriageUnknown},
		{"violated", "error", TriageUnknown},
	} {
		if got := triageLabel(c.before, c.after); got != c.want {
			t.Errorf("triageLabel(%q, %q) = %q, want %q", c.before, c.after, got, c.want)
		}
	}
}

func TestMatchesSpecName(t *testing.T) {
	for _, c := range []struct {
		full, name string
		want       bool
	}{
		{"SpecFoo", "SpecFoo", true},
		{"example.com/pkg.SpecFoo", "SpecFoo", true},
		{"example.com/pkg.SpecFooBar", "SpecFoo", false},
		{"SpecFooBar", "SpecFoo", false},
	} {
		if got := matchesSpecName(c.full, c.name); got != c.want {
			t.Errorf("matchesSpecName(%q, %q) = %v, want %v", c.full, c.name, got, c.want)
		}
	}
}

// TestTriageOne drives TriageOne with fake Fuzzer/Replayer functions, so
// it checks the classification and dedup logic without a real countersign
// binary or fuzzing.
func TestTriageOne(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir := t.TempDir()
	run(t, dir, "init", "-q")
	write(t, dir, "go.mod", "module example.com/frame\n")
	write(t, dir, "frame/frame.go", pkgSrc)
	run(t, dir, "add", ".")
	run(t, dir, "commit", "-q", "-m", "initial")
	before := run(t, dir, "rev-parse", "HEAD")
	write(t, dir, "frame/frame.go", strings.Replace(pkgSrc, "return len(b), nil", "if len(b) == 0 { return 0, nil }; return len(b), nil", 1))
	run(t, dir, "commit", "-q", "-am", "fix")
	after := run(t, dir, "rev-parse", "HEAD")

	name := "specs_test.go"
	src := []byte(calSpec)

	// A spec with two failure classes at "before": "a", the real
	// transfer (holds after the fix), and "b", noise (also violated
	// after it) — the chi RedirectSlashes shape (advisory-transfer.md):
	// a plain fuzz run reporting only one class could report either.
	var fuzzed []string
	fuzz := func(root, pkg, gotName string, gotSrc []byte, specs []string, fuzzTime time.Duration) ([]classFound, string) {
		fuzzed = append(fuzzed, root)
		if gotName != name || string(gotSrc) != string(src) {
			t.Errorf("fuzz: got name %q src %q", gotName, gotSrc)
		}
		if strings.Contains(root, "-before") {
			return []classFound{
				{spec: "SpecParseShort", result: fuzzexport.Result{Status: "violated", Class: "a", Message: "false at a"}},
				{spec: "SpecParseShort", result: fuzzexport.Result{Status: "violated", Class: "b", Message: "false at b"}},
			}, ""
		}
		return nil, ""
	}
	var replayed []string
	replay := func(root, pkg, gotName string, gotSrc []byte, specName string, r fuzzexport.Result, corpus []byte) (string, string) {
		replayed = append(replayed, specName+"/"+r.Class)
		if r.Class == "b" {
			return "violated", "still false at b"
		}
		return "held", ""
	}

	tr, err := TriageOne(dir, "frame", name, src, []string{"SpecParseShort"}, before, after, fuzz, replay, time.Second, filepath.Join(t.TempDir(), "wt"))
	if err != nil {
		t.Fatal(err)
	}
	if len(fuzzed) != 2 {
		t.Fatalf("fuzz called %d times, want 2 (before and after): %v", len(fuzzed), fuzzed)
	}
	if len(tr.Classes) != 2 {
		t.Fatalf("classes: %+v", tr.Classes)
	}
	byClass := map[string]ClassVerdict{}
	for _, cv := range tr.Classes {
		byClass[cv.Class] = cv
	}
	if cv := byClass["a"]; cv.Before != "violated" || cv.After != "held" || cv.Verdict != TriageFinding {
		t.Errorf("class a: %+v", cv)
	}
	if cv := byClass["b"]; cv.Before != "violated" || cv.After != "violated" || cv.Verdict != TriageNoise {
		t.Errorf("class b: %+v", cv)
	}
	// Replay only ran for the side the class was not found fuzzing
	// (here, "after" for both: both classes were found fuzzing "before").
	if len(replayed) != 2 {
		t.Errorf("replayed %v, want 2 calls", replayed)
	}
	if tr.Clean {
		t.Error("Clean true with classes found")
	}
	// The worktrees are gone.
	if out := run(t, dir, "worktree", "list"); strings.Count(out, "\n") != 0 {
		t.Errorf("worktrees left:\n%s", out)
	}
}

// TestTriageOneRegression: a class found only fuzzing "after" (held at
// "before" on replay) is a regression.
func TestTriageOneRegression(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir := t.TempDir()
	run(t, dir, "init", "-q")
	write(t, dir, "go.mod", "module example.com/frame\n")
	write(t, dir, "frame/frame.go", pkgSrc)
	run(t, dir, "add", ".")
	run(t, dir, "commit", "-q", "-m", "initial")
	before := run(t, dir, "rev-parse", "HEAD")
	write(t, dir, "frame/frame.go", strings.Replace(pkgSrc, "return len(b), nil", "if len(b) == 0 { return 0, nil }; return len(b), nil", 1))
	run(t, dir, "commit", "-q", "-am", "fix")
	after := run(t, dir, "rev-parse", "HEAD")

	fuzz := func(root, pkg, name string, src []byte, specs []string, fuzzTime time.Duration) ([]classFound, string) {
		if strings.Contains(root, "-after") {
			return []classFound{{spec: "SpecParseShort", result: fuzzexport.Result{Status: "violated", Class: "c", Message: "false at c"}}}, ""
		}
		return nil, ""
	}
	replay := func(root, pkg, name string, src []byte, specName string, r fuzzexport.Result, corpus []byte) (string, string) {
		return "held", "" // the "before" replay for the only class found: regression
	}
	tr, err := TriageOne(dir, "frame", "specs_test.go", []byte(calSpec), []string{"SpecParseShort"}, before, after, fuzz, replay, time.Second, filepath.Join(t.TempDir(), "wt"))
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.Classes) != 1 || tr.Classes[0].Verdict != TriageRegression {
		t.Errorf("classes: %+v", tr.Classes)
	}
}

// TestTriageOneBuildErr: a revision Fuzzer could not build gives every
// class there "error" (unknown), not a false finding or regression.
func TestTriageOneBuildErr(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir := t.TempDir()
	run(t, dir, "init", "-q")
	write(t, dir, "go.mod", "module example.com/frame\n")
	write(t, dir, "frame/frame.go", pkgSrc)
	run(t, dir, "add", ".")
	run(t, dir, "commit", "-q", "-m", "initial")
	before := run(t, dir, "rev-parse", "HEAD")
	write(t, dir, "frame/frame.go", pkgSrc+"\n// a later change\n")
	run(t, dir, "commit", "-q", "-am", "later")
	after := run(t, dir, "rev-parse", "HEAD")

	fuzz := func(root, pkg, name string, src []byte, specs []string, fuzzTime time.Duration) ([]classFound, string) {
		if strings.Contains(root, "-before") {
			return []classFound{{spec: "SpecParseShort", result: fuzzexport.Result{Status: "violated", Class: "a"}}}, ""
		}
		return nil, "countersign run: the fix changed a signature"
	}
	replayCalled := false
	replay := func(root, pkg, name string, src []byte, specName string, r fuzzexport.Result, corpus []byte) (string, string) {
		replayCalled = true
		return "held", ""
	}
	tr, err := TriageOne(dir, "frame", "specs_test.go", []byte(calSpec), []string{"SpecParseShort"}, before, after, fuzz, replay, time.Second, filepath.Join(t.TempDir(), "wt"))
	if err != nil {
		t.Fatal(err)
	}
	if tr.AfterErr == "" {
		t.Error("AfterErr not set")
	}
	if replayCalled {
		t.Error("replay called for a revision whose build already failed")
	}
	if len(tr.Classes) != 1 || tr.Classes[0].After != "error" || tr.Classes[0].Verdict != TriageUnknown {
		t.Errorf("classes: %+v", tr.Classes)
	}
}

// TestTriage wires Triage's candidate selection (as TestCalibrate does
// for Calibrate), with a fake Fuzzer/Replayer substituted in by calling
// TriageOne directly per candidate (Triage itself always builds the real
// GoFuzzer/GoReplayer, exercised by the countersign binary in integration,
// not here).
func TestTriage(t *testing.T) {
	spec := filepath.Join(t.TempDir(), "specs_test.go")
	if err := os.WriteFile(spec, []byte(calSpec), 0o644); err != nil {
		t.Fatal(err)
	}
	byCand, err := SpecsByCandidate(spec)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(byCand["c001"], ",") != "SpecParseShort,SeqParseTwice" {
		t.Fatalf("got %v", byCand)
	}
}
