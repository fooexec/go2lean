package main

import (
	"bytes"
	"os/exec"
	"strings"
	"testing"

	llvmfe "github.com/fooexec/go2lean/internal/frontend/llvm"
)

func lockdomSkipUnlessToolsPresent(t *testing.T) {
	t.Helper()
	if !llvmfe.Available {
		t.Skip("built without the LLVM frontend (-tags llvm18)")
	}
	for _, tool := range []string{"clang", "opt"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not found", tool)
		}
	}
}

// kernel_late_store.c is a real race (examples/llvm/race): no lock
// dominates the write, so lockdom confirms it.
func TestCmdLockdomConfirmsRace(t *testing.T) {
	lockdomSkipUnlessToolsPresent(t)
	file := "../../examples/llvm/race/kernel_late_store.c"
	var out bytes.Buffer
	err := cmdLockdom([]string{"-query", file + ":45:streaming", file}, &out)
	if err != nil {
		t.Fatalf("cmdLockdom: %v (output: %s)", err, out.String())
	}
	if want := "race " + file + ":45"; !strings.Contains(out.String(), want) {
		t.Errorf("output %q missing %q", out.String(), want)
	}
}

// lockdom_falsepos.c's write is the shape stage 1's textual scan flags as
// unguarded, but a lock() really protects it: lockdom should say "held",
// not "race", and the command should fail since nothing confirmed a race.
func TestCmdLockdomCatchesFalsePositive(t *testing.T) {
	lockdomSkipUnlessToolsPresent(t)
	file := "../../examples/llvm/race/lockdom_falsepos.c"
	var out bytes.Buffer
	err := cmdLockdom([]string{"-query", file + ":25:fld", file}, &out)
	if err == nil {
		t.Fatalf("cmdLockdom accepted a held lock as a race (output: %s)", out.String())
	}
	if want := "held " + file + ":25"; !strings.Contains(out.String(), want) {
		t.Errorf("output %q missing %q", out.String(), want)
	}
}

// callgraph_caller_context.c's write has no lock()/unlock() call of its
// own, but its only caller always holds the lock around the call
// (#404's caller-context gap): lockdom's inlining step should merge the
// two, so the command reports it "held", not "race".
func TestCmdLockdomInlinesCallerContext(t *testing.T) {
	lockdomSkipUnlessToolsPresent(t)
	file := "../../examples/llvm/race/lockdom/callgraph_caller_context.c"
	var out bytes.Buffer
	err := cmdLockdom([]string{"-query", file + ":23:fld", file}, &out)
	if err == nil {
		t.Fatalf("cmdLockdom accepted a held lock as a race (output: %s)", out.String())
	}
	if want := "held " + file + ":23"; !strings.Contains(out.String(), want) {
		t.Errorf("output %q missing %q", out.String(), want)
	}
}

// callgraph_wrapper_lock.c's write is locked only through my_lock()/
// my_unlock(), names lockCallKind's fixed table does not recognise
// (#404's callee-effects gap): lockdom's inlining step should merge
// their bodies -- a real, recognised lock call each -- into f(), so the
// command reports it "held", not "race".
func TestCmdLockdomInlinesWrapperLock(t *testing.T) {
	lockdomSkipUnlessToolsPresent(t)
	file := "../../examples/llvm/race/lockdom/callgraph_wrapper_lock.c"
	var out bytes.Buffer
	err := cmdLockdom([]string{"-query", file + ":27:fld", file}, &out)
	if err == nil {
		t.Fatalf("cmdLockdom accepted a held lock as a race (output: %s)", out.String())
	}
	if want := "held " + file + ":27"; !strings.Contains(out.String(), want) {
		t.Errorf("output %q missing %q", out.String(), want)
	}
}

// debug_config_mutex.c's two writes are each under one of the entry points
// include/linux/mutex.h renames under CONFIG_DEBUG_LOCK_ALLOC
// (_mutex_lock_killable and _mutex_lock_nest_lock), which lockdom's table
// must recognise: the command should report both "held", not "race".
func TestCmdLockdomTracksDebugConfigMutex(t *testing.T) {
	lockdomSkipUnlessToolsPresent(t)
	file := "../../examples/llvm/race/lockdom/debug_config_mutex.c"
	var out bytes.Buffer
	err := cmdLockdom([]string{"-query", file + ":34:owner," + file + ":41:owner", file}, &out)
	if err == nil {
		t.Fatalf("cmdLockdom accepted held locks as races (output: %s)", out.String())
	}
	for _, want := range []string{"held " + file + ":34", "held " + file + ":41"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output %q missing %q", out.String(), want)
		}
	}
}

func TestCmdLockdomBadQuery(t *testing.T) {
	lockdomSkipUnlessToolsPresent(t)
	var out bytes.Buffer
	if err := cmdLockdom([]string{"-query", "not-a-query", "x.c"}, &out); err == nil {
		t.Fatal("bad -query accepted")
	}
}

func TestCmdLockdomNoQuery(t *testing.T) {
	lockdomSkipUnlessToolsPresent(t)
	var out bytes.Buffer
	if err := cmdLockdom([]string{"x.c"}, &out); err == nil {
		t.Fatal("missing -query accepted")
	}
}
