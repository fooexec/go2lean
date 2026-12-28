package llvmhunt

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fooexec/countersign/internal/contract"
	llvmfe "github.com/fooexec/countersign/internal/frontend/llvm"
)

// A counterexample of the program's own main replays the source's main,
// not the harness's (#453): a main that aborts on its check is confirmed
// as an abort, and a main that returns is not confirmed at all (it was
// confirmed as a stack overflow when the harness called itself).
func TestReplayMain(t *testing.T) {
	if _, err := exec.LookPath("clang"); err != nil {
		t.Skip("clang not found")
	}
	cases := []struct {
		name, body string
		want       contract.VerdictStatus
		msg        string
	}{
		{"aborts", "if (stale != 0) abort();\n  return 0;", contract.VerdictConfirmed, "aborted on the model's input"},
		{"returns", "return stale != 0 ? 0 : 1;", contract.VerdictSpurious, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			src := filepath.Join(dir, "prog.c")
			prog := "#include <stdlib.h>\nstatic int stale = 32;\nint main(void) {\n  " + c.body + "\n}\n"
			if err := os.WriteFile(src, []byte(prog), 0o644); err != nil {
				t.Fatal(err)
			}
			ws := contract.Workspace{Root: filepath.Join(dir, "ws")}
			if err := ws.Init(); err != nil {
				t.Fatal(err)
			}
			cx := &contract.Counterexample{
				ID:          "cx_main_" + c.name,
				Property:    "p_main_noub",
				ModelOutput: &contract.ModelOutput{Res: "panic", Panic: contract.PanicExplicit},
			}
			v, err := replay(ws, src, llvmfe.Func{Name: "main"}, cx, Options{})
			if err != nil {
				t.Fatal(err)
			}
			if v.Status != c.want {
				t.Fatalf("status %s (%s), want %s; evidence: %+v", v.Status, v.Evidence.PanicMsg, c.want, v.Evidence)
			}
			if !strings.HasPrefix(v.Evidence.PanicMsg, c.msg) {
				t.Errorf("panic message %q, want it to start with %q", v.Evidence.PanicMsg, c.msg)
			}
			if strings.Contains(v.Evidence.StderrTail, "stack-overflow") {
				t.Errorf("the harness recursed: %s", v.Evidence.StderrTail)
			}
		})
	}
}

// The fuzz target calls the source's main by its new name.
func TestFuzzHarnessMain(t *testing.T) {
	h, err := fuzzHarness("/src/prog.c", llvmfe.Func{Name: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h, "countersign_source_main()") {
		t.Errorf("the fuzz target does not call countersign_source_main:\n%s", h)
	}
}
