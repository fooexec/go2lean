//go:build llvm15 || llvm16 || llvm17 || llvm18 || llvm19 || llvm20 || llvm21 || llvm22 || llvm23

package llvm

import (
	"os/exec"
	"testing"
)

// kernel_late_store.c and kernel_saa6588.c are real races (examples/llvm/race):
// stage 1's "unguarded" call is correct, and lockdom.go's real
// control-flow analysis should confirm it (no lock dominates the write).
func TestLockDominanceConfirmsRace(t *testing.T) {
	for _, tool := range []string{"clang", "opt"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not found", tool)
		}
	}
	cases := []struct {
		file  string
		line  int
		field string
	}{
		{"../../../examples/llvm/race/kernel_late_store.c", 45, "streaming"},
		{"../../../examples/llvm/race/kernel_saa6588.c", 28, "data_available_for_read"},
	}
	for _, c := range cases {
		bc, err := Compile(c.file, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		reports, err := CheckWrites(bc, []WriteQuery{{File: c.file, Line: c.line, Field: c.field}})
		if err != nil {
			t.Fatal(err)
		}
		if len(reports) != 1 {
			t.Fatalf("%s: got %d reports, want 1", c.file, len(reports))
		}
		r := reports[0]
		if !r.Found {
			t.Errorf("%s:%d: no store found there", c.file, c.line)
		}
		if len(r.HeldLocks) != 0 {
			t.Errorf("%s:%d: dataflow says %v is held, want none (this is a real race)", c.file, c.line, r.HeldLocks)
		}
	}
}

// lockdom_falsepos.c's store is exactly the shape stage 1's textual scan
// flags as unguarded, but a lock() the same `if` holds really protects
// it: lockdom.go's real control-flow analysis should say so.
func TestLockDominanceCatchesFalsePositive(t *testing.T) {
	for _, tool := range []string{"clang", "opt"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not found", tool)
		}
	}
	file := "../../../examples/llvm/race/lockdom_falsepos.c"
	bc, err := Compile(file, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	reports, err := CheckWrites(bc, []WriteQuery{{File: file, Line: 25, Field: "fld"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(reports) != 1 {
		t.Fatalf("got %d reports, want 1", len(reports))
	}
	r := reports[0]
	if !r.Found {
		t.Fatal("no store found at line 25")
	}
	if len(r.HeldLocks) == 0 {
		t.Error("dataflow found no lock held, want the real lock() this if-block takes")
	}
}
