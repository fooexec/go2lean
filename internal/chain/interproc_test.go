package chain

import (
	"os"
	"path/filepath"
	"testing"
)

func interprocIR(t *testing.T, text string) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "linked.ll")
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func scanInterproc(t *testing.T, ir string) []Candidate {
	t.Helper()
	res, err := ScanFile("target.c", ScanOptions{
		Binding:         testBinding(),
		Catalog:         testCatalog(),
		IR:              ir,
		Interprocedural: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return res.Candidates
}

const callerToCalleeIR = `
define i32 @inner(i32 %n) {
entry:
  %sz = sext i32 %n to i64
  %p = call ptr @av_malloc(i64 %sz)
  ret i32 %n
}
define i32 @outer(ptr %s) {
entry:
  %n = call i32 @avio_rl32(ptr %s)
  %r = call i32 @inner(i32 %n)
  ret i32 %r
}
`

func TestInterprocCallerSourceCalleeSink(t *testing.T) {
	cs := scanInterproc(t, interprocIR(t, callerToCalleeIR))
	if len(cs) != 1 {
		t.Fatalf("candidates = %+v, want one", cs)
	}
	c := cs[0]
	if c.Function != "outer" || c.Sink != "av_malloc" || c.SinkFunction != "inner" ||
		c.Source != "avio_rl32" || c.SourceClass != "declared-length" {
		t.Errorf("candidate = %+v", c)
	}
	if len(c.Chains) == 0 {
		t.Errorf("no chain: %+v", c)
	}
}

func TestInterprocTwoLevels(t *testing.T) {
	ir := `
define i32 @inner(i32 %n) {
entry:
  %sz = sext i32 %n to i64
  %p = call ptr @av_malloc(i64 %sz)
  ret i32 %n
}
define i32 @mid(i32 %n) {
entry:
  %r = call i32 @inner(i32 %n)
  ret i32 %r
}
define i32 @outer(ptr %s) {
entry:
  %n = call i32 @avio_rl32(ptr %s)
  %r = call i32 @mid(i32 %n)
  ret i32 %r
}
`
	cs := scanInterproc(t, interprocIR(t, ir))
	if len(cs) != 1 {
		t.Fatalf("candidates = %+v, want one", cs)
	}
	c := cs[0]
	if c.Function != "outer" || c.SinkFunction != "inner" || c.Sink != "av_malloc" || c.Source != "avio_rl32" {
		t.Errorf("candidate = %+v", c)
	}
}

func TestInterprocCalleeReturnToCallerSink(t *testing.T) {
	ir := `
define i32 @get(ptr %s) {
entry:
  %n = call i32 @avio_rl32(ptr %s)
  ret i32 %n
}
define i32 @outer(ptr %s) {
entry:
  %n = call i32 @get(ptr %s)
  %sz = sext i32 %n to i64
  %p = call ptr @av_malloc(i64 %sz)
  ret i32 %n
}
`
	cs := scanInterproc(t, interprocIR(t, ir))
	if len(cs) != 1 {
		t.Fatalf("candidates = %+v, want one", cs)
	}
	c := cs[0]
	if c.Function != "outer" || c.Sink != "av_malloc" || c.Source != "avio_rl32" || c.SinkFunction != "" {
		t.Errorf("candidate = %+v", c)
	}
}

func TestInterprocCallerGuard(t *testing.T) {
	ir := `
define i32 @inner(i32 %n) {
entry:
  %sz = sext i32 %n to i64
  %p = call ptr @av_malloc(i64 %sz)
  ret i32 %n
}
define i32 @outer(ptr %s) {
entry:
  %n = call i32 @avio_rl32(ptr %s)
  %ok = call i32 @av_image_check_size(i32 %n, i32 1)
  %cmp = icmp slt i32 %n, 10
  %r = call i32 @inner(i32 %n)
  ret i32 %r
}
`
	cs := scanInterproc(t, interprocIR(t, ir))
	if len(cs) != 1 {
		t.Fatalf("candidates = %+v, want one", cs)
	}
	if !cs[0].Guarded {
		t.Errorf("candidate should be guarded: %+v", cs[0])
	}
	if !cs[0].Compared {
		t.Errorf("candidate should be compared: %+v", cs[0])
	}
}

func TestIntraproceduralDoesNotCrossCalls(t *testing.T) {
	ir := interprocIR(t, callerToCalleeIR)
	res, err := ScanFile("target.c", ScanOptions{
		Binding: testBinding(), Catalog: testCatalog(), IR: ir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Candidates) != 0 {
		t.Errorf("intraprocedural scan crossed a call: %+v", res.Candidates)
	}
}

func TestInterprocCalleeGuardPropagates(t *testing.T) {
	ir := `
define i32 @inner(i32 %n) {
entry:
  %ok = call i32 @av_image_check_size(i32 %n, i32 1)
  %sz = sext i32 %n to i64
  %p = call ptr @av_malloc(i64 %sz)
  ret i32 %n
}
define i32 @outer(ptr %s) {
entry:
  %n = call i32 @avio_rl32(ptr %s)
  %r = call i32 @inner(i32 %n)
  ret i32 %r
}
`
	cs := scanInterproc(t, interprocIR(t, ir))
	if len(cs) != 1 {
		t.Fatalf("candidates = %+v, want one", cs)
	}
	if !cs[0].Guarded {
		t.Errorf("callee guard did not reach the call site: %+v", cs[0])
	}
}

func TestInterprocCalleeComparisonPropagates(t *testing.T) {
	ir := `
define i32 @inner(i32 %n) {
entry:
  %cmp = icmp slt i32 %n, 10
  %sz = sext i32 %n to i64
  %p = call ptr @av_malloc(i64 %sz)
  ret i32 %n
}
define i32 @outer(ptr %s) {
entry:
  %n = call i32 @avio_rl32(ptr %s)
  %r = call i32 @inner(i32 %n)
  ret i32 %r
}
`
	cs := scanInterproc(t, interprocIR(t, ir))
	if len(cs) != 1 {
		t.Fatalf("candidates = %+v, want one", cs)
	}
	if !cs[0].Compared {
		t.Errorf("callee comparison did not reach the call site: %+v", cs[0])
	}
}

func TestInterprocMultiOrigin(t *testing.T) {
	// The sink size is mixed from both parameters. The caller's source is
	// the second one, so a single-origin taint (the first operand) would
	// miss the call site.
	ir := `
define i32 @inner(i32 %a, i32 %b) {
entry:
  %sz = add i32 %a, %b
  %c = sext i32 %sz to i64
  %p = call ptr @av_malloc(i64 %c)
  ret i32 %a
}
define i32 @outer(ptr %s) {
entry:
  %n = call i32 @avio_rl32(ptr %s)
  %r = call i32 @inner(i32 1, i32 %n)
  ret i32 %r
}
`
	cs := scanInterproc(t, interprocIR(t, ir))
	if len(cs) != 1 {
		t.Fatalf("candidates = %+v, want one", cs)
	}
	c := cs[0]
	if c.Function != "outer" || c.SinkFunction != "inner" || c.Sink != "av_malloc" || c.Source != "avio_rl32" {
		t.Errorf("candidate = %+v", c)
	}
}
