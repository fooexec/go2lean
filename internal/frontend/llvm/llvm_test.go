//go:build llvm15 || llvm16 || llvm17 || llvm18 || llvm19 || llvm20 || llvm21 || llvm22 || llvm23

package llvm

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// A heap access whose line is not its block's first carries its own line
// (an Instr.loc before it), so that a data race names the access (#451):
// in access_line.c, the racing store and load follow a call, whose
// continuation block starts on the call's line.
func TestAccessSource(t *testing.T) {
	for _, tool := range []string{"clang", "opt"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not found", tool)
		}
	}
	const src = "../../../examples/llvm/race/access_line.c"
	text, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	line := func(marker string) int {
		for i, l := range strings.Split(string(text), "\n") {
			if strings.Contains(l, marker) {
				return i + 1
			}
		}
		t.Fatalf("no %q in %s", marker, src)
		return 0
	}
	bc, err := Compile(src, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m, err := Load(bc, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{"the racing store", "the racing load"} {
		want := fmt.Sprintf(`.loc "%s:%d"`, src, line(marker))
		if !strings.Contains(m.Lean, want) {
			t.Errorf("model has no %s before %s", want, marker)
		}
	}
	bc, err = Compile(src, t.TempDir(), "-g0")
	if err != nil {
		t.Fatal(err)
	}
	m, err = Load(bc, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(m.Lean, ".loc ") {
		t.Error("model built without debug information has access locations")
	}
}

// The model's blocks carry the source location the debug information gives
// them, which the concurrent machine reports an access at; a module built
// without debug information (a caller's -g0) lowers the same blocks with
// none, as before.
func TestBlockSource(t *testing.T) {
	for _, tool := range []string{"clang", "opt"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not found", tool)
		}
	}
	bc, err := Compile("../../../examples/llvm/race/race.c", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m, err := Load(bc, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(m.Lean, `src := some "`) || !strings.Contains(m.Lean, "race.c:") {
		t.Error("model has no block source locations from the debug information")
	}
	bc, err = Compile("../../../examples/llvm/race/race.c", t.TempDir(), "-g0")
	if err != nil {
		t.Fatal(err)
	}
	m, err = Load(bc, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(m.Lean, "src := some") {
		t.Error("model built without debug information has block source locations")
	}
}

func TestLowerOOB(t *testing.T) {
	for _, tool := range []string{"clang", "opt"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not found", tool)
		}
	}
	bc, err := Compile("../../../examples/llvm/oob.c", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m, err := Load(bc, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Funcs) != 3 {
		t.Fatalf("got %d functions, want sum, avg, max_of", len(m.Funcs))
	}
	sum := m.Funcs[0]
	if sum.Name != "sum" || len(sum.Gens) != 2 || sum.Gens[0].K != "buf" || sum.Gens[0].EB != 8 ||
		sum.Gens[1].K != "len" || sum.Gens[1].Of != 0 {
		t.Errorf("sum: gens %+v, want an 8-byte buffer and its length", sum.Gens)
	}
	avg := m.Funcs[1]
	if avg.Name != "avg" || len(avg.Gens) != 2 || avg.Gens[0].K != "int" || avg.Gens[0].W != 32 {
		t.Errorf("avg: gens %+v, want two i32", avg.Gens)
	}
	for _, f := range m.Funcs {
		if len(f.Issues) != 0 {
			t.Errorf("%s: issues %v", f.Name, f.Issues)
		}
	}
	for _, want := range []string{"(.add true false true)", "(.load 64)", "(.gep 0 [8])", ".cond"} {
		if !strings.Contains(m.Lean, want) {
			t.Errorf("model lacks %s", want)
		}
	}
}

// Floats (#269) lower to bit patterns with no unmodelled instruction.
func TestLowerFloat(t *testing.T) {
	for _, tool := range []string{"clang", "opt"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not found", tool)
		}
	}
	bc, err := Compile("../../../examples/llvm/float.c", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m, err := Load(bc, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range m.Funcs {
		if len(f.Issues) != 0 {
			t.Errorf("%s: issues %v", f.Name, f.Issues)
		}
		if f.Name == "scaled" && (len(f.Gens) != 1 || f.Gens[0].K != "fp" || f.Gens[0].W != 64) {
			t.Errorf("scaled: gens %+v, want one double", f.Gens)
		}
		if f.Name == "bucket" && (len(f.Gens) != 1 || f.Gens[0].K != "fp" || f.Gens[0].W != 32) {
			t.Errorf("bucket: gens %+v, want one float", f.Gens)
		}
	}
	// 0.5 as a double's bits; the conversions and the comparison.
	for _, want := range []string{"(.const 64 4602678819172646912)", `(.fbin "fmul")`, `(.fconv "fptosi" 32)`, `(.fconv "sitofp" 64)`, `(.fcmp "oge")`, `(.fbin "fdiv")`} {
		if !strings.Contains(m.Lean, want) {
			t.Errorf("model lacks %s", want)
		}
	}
}

// offsetof(T, f), and offsetof(T, a) + offsetof(U, b), fold to concrete
// byte offsets instead of an unmodelled operand (#350).
func TestLowerOffsetof(t *testing.T) {
	for _, tool := range []string{"clang", "opt"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not found", tool)
		}
	}
	bc, err := Compile("../../../examples/llvm/offsetof.c", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m, err := Load(bc, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range m.Funcs {
		if len(f.Issues) != 0 {
			t.Errorf("%s: issues %v", f.Name, f.Issues)
		}
	}
	// offsetof(struct hdr, len) is 4 (1 byte, then 3 of padding); the sum
	// offsetof(struct outer, part) + offsetof(struct inner, y) is 4 + 2,
	// folded in Go from a constant add of two ptrtoint(gep(null, ...)).
	for _, want := range []string{"(.const 64 4)", "(.const 64 6)"} {
		if !strings.Contains(m.Lean, want) {
			t.Errorf("model lacks %s", want)
		}
	}
}

// C11 atomics are the dialect's atomic ops (#455): c11_atomic.c's _Atomic
// stores and loads, and atomic_fetch_add as an atomic load, an add and an
// atomic store. static_offset.c's address of a static object is a
// ptrtoint of the global (#456). Neither leaves an issue.
func TestLowerAtomicAndPtrToInt(t *testing.T) {
	for _, tool := range []string{"clang", "opt"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not found", tool)
		}
	}
	for file, wants := range map[string][]string{
		"c11_atomic.c":    {"(.atomicLoad 32)", "(.atomicStore 32)", "(.add false false false)"},
		"static_offset.c": {"(.ptrtoint 64)"},
	} {
		bc, err := Compile("../../../examples/llvm/race/"+file, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		m, err := Load(bc, Options{})
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range m.Funcs {
			for _, is := range f.Issues {
				if !strings.HasPrefix(is, "call abort does not return") {
					t.Errorf("%s: %s: issue %s", file, f.Name, is)
				}
			}
		}
		for _, want := range wants {
			if !strings.Contains(m.Lean, want) {
				t.Errorf("%s: model lacks %s", file, want)
			}
		}
		if strings.Contains(m.Lean, "unsupported") {
			t.Errorf("%s: model has an unsupported op", file)
		}
	}
}

// A function that reaches the concurrency shim only through a callee is
// sync too (#425): directly (2 calls 1, which calls 0, the shim caller),
// or through a function value while an address-taken function synchronises
// (3). A function with neither (4), or a call through a value when no
// address-taken function synchronises, stays a big step.
func TestSyncClosure(t *testing.T) {
	funcs := []Func{{Concurrent: true}, {}, {}, {}, {}}
	calls := map[int][]int{1: {0}, 2: {1, 4}}
	indirect := map[int]bool{3: true}
	got := syncClosure(calls, indirect, [][2]int{{7, 0}}, funcs)
	for i, want := range []bool{false, true, true, true, false} {
		if got[i] != want {
			t.Errorf("function %d: sync %v, want %v", i, got[i], want)
		}
	}
	got = syncClosure(calls, indirect, [][2]int{{7, 4}}, funcs)
	if got[3] {
		t.Error("a call through a value is sync with no synchronising function address-taken")
	}
}

// The kernel shim's workqueue (#465) has helpers named __g2l_ with a body
// (__g2l_work_cancel and others): they are ordinary calls, not shim markers
// the model does not know, so kernel_work.c lowers with no "not modelled"
// issue and the helpers are functions of the model.
func TestShimHelpersAreCalls(t *testing.T) {
	for _, tool := range []string{"clang", "opt"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not found", tool)
		}
	}
	bc, err := Compile("../../../examples/llvm/race/kernel_work.c", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m, err := Load(bc, Options{})
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, f := range m.Funcs {
		have[f.Name] = true
		for _, is := range f.Issues {
			if strings.Contains(is, "not modelled") {
				t.Errorf("%s: issue %s", f.Name, is)
			}
		}
	}
	for _, want := range []string{"__g2l_work_cancel", "__g2l_kworker", "__g2l_work_wait"} {
		if !have[want] {
			t.Errorf("model lacks function %s", want)
		}
	}
}
