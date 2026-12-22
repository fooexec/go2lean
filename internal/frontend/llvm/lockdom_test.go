//go:build llvm15 || llvm16 || llvm17 || llvm18 || llvm19 || llvm20 || llvm21 || llvm22 || llvm23

package llvm

import (
	"os/exec"
	"testing"
)

// kernel_late_store.c and kernel_saa6588.c are real races (examples/llvm/race):
// stage 1's "unguarded" call is correct, and lockdom.go's real
// control-flow analysis should confirm it (no lock dominates the write).
//
// The five examples/llvm/race/kcsan/*.c cases are #406's ground-truth
// corpus: real, already-fixed upstream Linux lock bugs (not constructed
// shapes). lockdom (stage 2) alone confirms all five; scripts/race-funnel.sh
// (stage 1) does not flag any of them as a candidate at all -- a gap in
// stage 1's own Coccinelle rule, not this package (#408).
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
		{"../../../examples/llvm/race/kcsan/ipv6_mc_ifc.c", 32, "mc_ifc_count"},
		{"../../../examples/llvm/race/kcsan/perf_pin_count.c", 31, "pin_count"},
		{"../../../examples/llvm/race/kcsan/seq_queue_owner.c", 32, "locked"},
		{"../../../examples/llvm/race/kcsan/timer_running_timer.c", 34, "running_timer"},
		{"../../../examples/llvm/race/kcsan/workqueue_pwq_stats.c", 37, "stats"},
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

// callgraph_caller_context.c's write has no lock()/unlock() call in its
// own function, but its only caller always holds the lock around the
// call (#404's caller-context gap): inlineForAnalysis should merge the
// two, so lockdom.go reports it protected, not racing.
func TestLockDominanceInlinesCallerContext(t *testing.T) {
	for _, tool := range []string{"clang", "opt"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not found", tool)
		}
	}
	file := "../../../examples/llvm/race/lockdom/callgraph_caller_context.c"
	bc, err := Compile(file, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	reports, err := CheckWrites(bc, []WriteQuery{{File: file, Line: 23, Field: "fld"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(reports) != 1 {
		t.Fatalf("got %d reports, want 1", len(reports))
	}
	r := reports[0]
	if !r.Found {
		t.Fatal("no store found at line 23")
	}
	if len(r.HeldLocks) == 0 {
		t.Error("dataflow found no lock held, want the caller's lock, merged in by inlining")
	}
}

// callgraph_wrapper_lock.c's write is locked only through my_lock()/
// my_unlock(), names lockCallKind's fixed table does not recognise
// (#404's callee-effects gap): inlineForAnalysis should merge their
// bodies -- a call each to the real, recognised pthread_mutex_lock/
// unlock -- into f(), so lockdom.go reports it protected, not racing.
func TestLockDominanceInlinesWrapperLock(t *testing.T) {
	for _, tool := range []string{"clang", "opt"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not found", tool)
		}
	}
	file := "../../../examples/llvm/race/lockdom/callgraph_wrapper_lock.c"
	bc, err := Compile(file, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	reports, err := CheckWrites(bc, []WriteQuery{{File: file, Line: 27, Field: "fld"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(reports) != 1 {
		t.Fatalf("got %d reports, want 1", len(reports))
	}
	r := reports[0]
	if !r.Found {
		t.Fatal("no store found at line 27")
	}
	if len(r.HeldLocks) == 0 {
		t.Error("dataflow found no lock held, want the wrapper's own lock, merged in by inlining")
	}
}

// debug_config_mutex.c exercises the two entry points include/linux/mutex.h
// renames under CONFIG_DEBUG_LOCK_ALLOC (LOCKDEP/PROVE_LOCKING, so a debug
// kernel build): mutex_lock_killable() expands to _mutex_lock_killable()
// and mutex_lock_nest_lock() to _mutex_lock_nest_lock(), and the IR of a
// real tree carries those names. A store under either call must report the
// lock held, or dense kernel files whose mutexes appear only through these
// macros read as unsynchronised in a stage-2 sweep.
func TestLockDominanceTracksDebugConfigMutex(t *testing.T) {
	for _, tool := range []string{"clang", "opt"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not found", tool)
		}
	}
	file := "../../../examples/llvm/race/lockdom/debug_config_mutex.c"
	bc, err := Compile(file, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	reports, err := CheckWrites(bc, []WriteQuery{
		{File: file, Line: 34, Field: "owner"}, // after _mutex_lock_killable()
		{File: file, Line: 41, Field: "owner"}, // after _mutex_lock_nest_lock()
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(reports) != 2 {
		t.Fatalf("got %d reports, want 2", len(reports))
	}
	for _, r := range reports {
		if !r.Found {
			t.Errorf("%s:%d: no store found there", file, r.Line)
			continue
		}
		if len(r.HeldLocks) == 0 {
			t.Errorf("%s:%d: dataflow found no lock held, want the underscored entry point's lock", file, r.Line)
		}
	}
}
