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
