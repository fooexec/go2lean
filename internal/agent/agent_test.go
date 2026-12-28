package agent

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fooexec/countersign/internal/contract"
	"github.com/fooexec/countersign/internal/fuzzexport"
	"github.com/fooexec/countersign/internal/pipeline"
)

func TestExtractGo(t *testing.T) {
	resp := "some words\n```go\npackage p\n\nfunc F() {}\n```\ntrailing"
	got := extractGo(resp)
	if !strings.HasPrefix(got, "package p") || !strings.HasSuffix(got, "func F() {}\n") {
		t.Fatalf("unexpected block %q", got)
	}
	if extractGo("no code here") != "" {
		t.Fatal("expected empty result without a block")
	}
	// A block without a countersign:spec marker is a fix snippet and stays in the report.
	if strings.Contains(stripGo(resp), "(revised spec file") || !strings.Contains(stripGo(resp), "func F() {}") {
		t.Fatalf("stripGo removed a non-spec block: %q", stripGo(resp))
	}
	spec := "```go\npackage p\n// countersign:spec F\nfunc SpecF(ret int) bool { return true }\n```\n"
	if got := stripGo(spec); !strings.Contains(got, "(revised spec file") || strings.Contains(got, "SpecF") {
		t.Fatalf("stripGo kept the spec block: %q", got)
	}
}

func TestExtractGoPrefersSpecBlock(t *testing.T) {
	resp := "fix:\n```go\nfunc Last(xs []int) int { return xs[len(xs)-1] }\n```\nspecs:\n```go\npackage p\n\n// countersign:spec Last\nfunc SpecLast(xs []int, ret int) bool { return true }\n```\n"
	got := extractGo(resp)
	if !strings.Contains(got, "countersign:spec") || strings.Contains(got, "func Last(") {
		t.Fatalf("picked the wrong block: %q", got)
	}
	if !hasSpecBlock(resp) || hasSpecBlock("```go\nfunc F() {}\n```") {
		t.Fatal("hasSpecBlock misclassified")
	}
}

func TestExtractGoIndentedFence(t *testing.T) {
	resp := "- fix:\n  ```go\n  func Last(xs []int) int { return xs[len(xs)-1] }\n  ```\n\n```go\npackage p\n\n// countersign:spec Last\nfunc SpecLast(xs []int, ret int) bool { return true }\n```\n"
	got := extractGo(resp)
	if !strings.HasPrefix(got, "package p") || strings.Contains(got, "func Last(") {
		t.Fatalf("indented fence swallowed the spec block: %q", got)
	}
}

func TestExtractGoTruncated(t *testing.T) {
	resp := "fix:\n```go\nfunc Last() {}\n```\nspecs:\n```go\npackage p\n\n// countersign:spec F\nfunc SpecF(ret int) bool {\n\treturn true\n}\n\n// countersign:spec G\nfunc SpecG(ret int) bool {\n\tif ret"
	got := extractGo(resp)
	if !strings.HasSuffix(got, "func SpecF(ret int) bool {\n\treturn true\n}\n") || strings.Contains(got, "SpecG") {
		t.Fatalf("truncated block not cut at the last declaration: %q", got)
	}
	closed := "```go\npackage p\n\n// countersign:spec F\nfunc SpecF(ret int) bool { return true }\n```\n"
	if got := extractGo(closed); !strings.Contains(got, "SpecF") {
		t.Fatalf("closed block lost: %q", got)
	}
}

func TestNormalizeSpec(t *testing.T) {
	got := normalizeSpec("// header\npackage yourpkg\n\nfunc F() {}\n", "oob")
	if !strings.Contains(got, "package oob\n") || strings.Contains(got, "yourpkg") {
		t.Fatalf("package clause not normalised: %q", got)
	}
	if got := normalizeSpec("func F() {}\n", "oob"); !strings.HasPrefix(got, "package oob\n") {
		t.Fatalf("missing clause not added: %q", got)
	}
}

func TestEntryPoints(t *testing.T) {
	r := &contract.ModelReport{Funcs: []contract.ModelFunc{
		{ID: 0, Name: "Convert", Calls: []int{1, 2}},
		{ID: 1, Name: "helper"},
		{ID: 2, Name: "Exported"},                   // called by Convert: not an entry point
		{ID: 3, Name: "conv.Next", Calls: []int{3}}, // reached through an interface
		{ID: 4, Name: "SpecConvertOK", SpecFor: "Convert"},
		{ID: 5, Name: "Broken", Status: "rejected"},
	}}
	got := entryPoints(r)
	if strings.Join(got, ",") != "Convert,conv.Next" {
		t.Errorf("entry points %v, want [Convert conv.Next]", got)
	}
}

func TestExtractGoSequenceOnly(t *testing.T) {
	resp := "```go\npackage p\n\n// countersign:sequence C.Process\nfunc SeqC(xs []int) bool { return true }\n```\n"
	if got := extractGo(resp); !strings.Contains(got, "countersign:sequence") {
		t.Errorf("a file of sequence specs only is the spec file, got %q", got)
	}
}

func TestProposeRetriesWithoutCode(t *testing.T) {
	answers := []string{"<invoke name=\"Bash\">ls</invoke>", "```go\npackage p\n```"}
	var prompts []string
	ask := func(_, user string) (string, error) {
		prompts = append(prompts, user)
		a := answers[0]
		answers = answers[1:]
		return a, nil
	}
	spec, err := propose(ask, "PROMPT")
	if err != nil || !strings.Contains(spec, "package p") {
		t.Fatalf("propose = %q, %v", spec, err)
	}
	if len(prompts) != 2 || !strings.HasPrefix(prompts[1], noCodeRetryPrompt) {
		t.Fatalf("prompts = %q", prompts)
	}
	answers = []string{"no code", "still none"}
	if _, err := propose(ask, "PROMPT"); err == nil {
		t.Fatal("two answers without code: want an error")
	}
}

func TestAskReportRetriesNonReport(t *testing.T) {
	answers := []string{"I'll ground the report first.\n```bash\ncat proto.go\n```", "# report\n\nnone"}
	n := 0
	ask := func(_, user string) (string, error) {
		n++
		a := answers[0]
		answers = answers[1:]
		if n == 2 && !strings.HasPrefix(user, noToolsReportPrompt) {
			t.Errorf("second prompt lacks the note: %q", user)
		}
		return a, nil
	}
	got, err := askReport(ask, "P")
	if err != nil || !strings.HasPrefix(got, "# report") || n != 2 {
		t.Fatalf("askReport = %q, %v after %d calls", got, err, n)
	}
}

// goTestBuild reports a spec file that does not build as go test builds
// it, which the compile stage tolerates (a variadic parameter before the
// result, as an agent wrote for panjf2000/ants).
func TestGoTestBuildReportsBadSpec(t *testing.T) {
	dir := t.TempDir()
	write := func(name, src string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/m\n\ngo 1.22\n")
	write("m.go", "package m\n\nfunc F(xs ...int) int { return len(xs) }\n")
	if errs := goTestBuild(dir, "."); errs != nil {
		t.Fatalf("a package with no spec: %v", errs)
	}
	write("countersign_specs_test.go", "package m\n\nfunc SpecF(xs ...int, ret int) bool { return ret == len(xs) }\n")
	errs := goTestBuild(dir, ".")
	if len(errs) == 0 || !strings.Contains(strings.Join(errs, "\n"), "final parameter") {
		t.Fatalf("want the compiler's error, got %v", errs)
	}
}

type flakyLLM struct{ fails, calls int }

func (f *flakyLLM) Name() string { return "flaky" }

func (f *flakyLLM) Complete(context.Context, string, string) (string, error) {
	f.calls++
	if f.calls <= f.fails {
		return "", errors.New("read: connection reset by peer")
	}
	return "ok", nil
}

// completeRetrying survives a dropped connection (a proxy reset ended an
// agent run on alitto/pond) and gives up after llmAttempts tries.
func TestCompleteRetrying(t *testing.T) {
	defer func(w time.Duration) { llmRetryWait = w }(llmRetryWait)
	llmRetryWait = time.Millisecond
	f := &flakyLLM{fails: 1}
	if resp, err := completeRetrying(context.Background(), f, "s", "u", io.Discard); err != nil || resp != "ok" || f.calls != 2 {
		t.Fatalf("one failure: %q, %v after %d calls", resp, err, f.calls)
	}
	f = &flakyLLM{fails: llmAttempts}
	if _, err := completeRetrying(context.Background(), f, "s", "u", io.Discard); err == nil || f.calls != llmAttempts {
		t.Fatalf("every attempt fails: %v after %d calls", err, f.calls)
	}
}

func TestSeedFailures(t *testing.T) {
	// Only the all-zero seed makes a spec suspect; a boundary or random
	// seed's failure (seed#11) is a finding, as one the fuzzer mutates to.
	rs := []fuzzexport.Result{
		{Fuzz: "FuzzCountersign_A", Status: "violated", Seed: "seed#0", Message: "countersign: A is false"},
		{Fuzz: "FuzzCountersign_B", Status: "violated", Execs: "154"},
		{Fuzz: "FuzzCountersign_C", Status: "held"},
		{Fuzz: "FuzzCountersign_D", Status: "violated", Seed: "seed#0"},
		{Fuzz: "FuzzCountersign_E", Status: "violated", Seed: "seed#11"},
	}
	bad := seedFailures(rs)
	if len(bad) != 2 || bad[0].Fuzz != "FuzzCountersign_A" || bad[1].Fuzz != "FuzzCountersign_D" {
		t.Fatalf("seed failures %+v", bad)
	}
	p := seedRepairPrompt(bad[:1], "package x\n")
	if !strings.Contains(p, "FuzzCountersign_A") || !strings.Contains(p, "Do not weaken the property") {
		t.Fatalf("prompt %q", p)
	}
}

func TestWeakSpecs(t *testing.T) {
	w := contract.Workspace{Root: t.TempDir()}
	if err := w.Init(); err != nil {
		t.Fatal(err)
	}
	for _, m := range []*contract.MutationResult{
		{Property: "strong", Tried: 11, Killed: 9},
		{Property: "weak", Tried: 11, Killed: 4},
		{Property: "template", Tried: 10, Killed: 0},
	} {
		if err := w.WriteMutation(m); err != nil {
			t.Fatal(err)
		}
	}
	res := &pipeline.Result{Properties: []*contract.Property{
		{ID: "strong", Source: "agent"}, {ID: "weak", Source: "agent"}, {ID: "template", Source: "template"}, {ID: "unmutated", Source: "agent"},
	}}
	var b strings.Builder
	weakSpecs(w, res, &b)
	got := b.String()
	if !strings.Contains(got, "weak") || !strings.Contains(got, "4 of 11") || strings.Contains(got, "strong") || strings.Contains(got, "template") || strings.Contains(got, "unmutated") {
		t.Errorf("weakSpecs:\n%s", got)
	}
}
