package llvmhunt

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fooexec/leanhunter/internal/contract"
)

func writeFile(t *testing.T, path, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func copyTree(t *testing.T, from, to string) {
	t.Helper()
	if out, err := exec.Command("cp", "-r", from, to).CombinedOutput(); err != nil {
		t.Fatalf("cp: %s", out)
	}
}

// A verdict records the build of the binary its evidence ran (#521), and
// -rebuild redoes the replay from that record in a fresh copy of the
// sources and of the workspace.
func TestRecordedBuildRebuilds(t *testing.T) {
	if _, err := exec.LookPath("clang"); err != nil {
		t.Skip("clang not found")
	}
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	writeFile(t, filepath.Join(src, "inc.h"), "#define CODE 3\n")
	writeFile(t, filepath.Join(src, "prog.c"), "#include <stdlib.h>\n#include \"inc.h\"\nint main(void) { return getenv(\"X\") ? CODE : 0; }\n")
	ws := contract.Workspace{Root: filepath.Join(tmp, "ws")}
	dir := ws.PocDir("cx1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	bin, failed := buildReplay(dir, "poc", filepath.Join(src, "prog.c"), nil, Options{})
	if failed != nil {
		t.Fatalf("build: %s", failed.StderrTail)
	}
	v := &contract.Verdict{Counterexample: "cx1", Status: contract.VerdictConfirmed, PocDir: dir,
		Evidence: contract.Evidence{Cmd: bin, Exit: 3, Env: []string{"X=1"}}}
	if err := writeVerdict(ws, v); err != nil {
		t.Fatal(err)
	}
	b := ws.Verdict("cx1").Build
	if b == nil || len(b.Steps) != 1 {
		t.Fatalf("build recorded: %+v", b)
	}
	var paths []string
	for _, s := range b.Sources {
		paths = append(paths, filepath.Base(s.Path))
	}
	if got := strings.Join(paths, ","); got != "inc.h,prog.c" {
		t.Fatalf("sources %s, want inc.h,prog.c (the header too, no system header)", got)
	}

	// A fresh checkout of the sources elsewhere, and a copy of the
	// workspace: the rebuild reads only those.
	fresh, ws2 := filepath.Join(tmp, "fresh"), contract.Workspace{Root: filepath.Join(tmp, "ws2")}
	copyTree(t, src, fresh)
	copyTree(t, ws.Root, ws2.Root)
	os.RemoveAll(src)
	maps := [][2]string{{src, fresh}}
	got, err := Rebuild(ws2, "cx1", maps)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != contract.VerdictConfirmed || !strings.HasPrefix(got.Build.Steps[0].Output, ws2.Root+"/rebuild/cx1/") {
		t.Fatalf("rebuild: %s %+v %s", got.Status, got.Build.Steps[0], got.Evidence.StderrTail)
	}
	if ws2.Verdict("cx1").Status != contract.VerdictConfirmed {
		t.Fatal("the rebuild's verdict was not written")
	}
	if ws.Verdict("cx1").Build.Steps[0].Output != bin {
		t.Fatal("the rebuild changed the original workspace")
	}

	// The recorded exit differs: not confirmed.
	old := ws.Verdict("cx1")
	old.Evidence.Exit = 4
	ws2.WriteVerdict(old)
	if got, _ := Rebuild(ws2, "cx1", maps); got.Status != contract.VerdictInconclusive || got.Diagnosis.Reason != "rebuild_differs" {
		t.Fatalf("other exit: %s %+v", got.Status, got.Diagnosis)
	}
	// A source changed since: refused before building.
	ws2.WriteVerdict(ws.Verdict("cx1"))
	writeFile(t, filepath.Join(fresh, "inc.h"), "#define CODE 0\n")
	if got, _ := Rebuild(ws2, "cx1", maps); got.Status != contract.VerdictInconclusive || got.Diagnosis.Reason != "rebuild_source_changed" {
		t.Fatalf("changed source: %s %+v", got.Status, got.Diagnosis)
	}
	// No build recorded.
	ws2.WriteVerdict(&contract.Verdict{Counterexample: "cx2", Status: contract.VerdictConfirmed})
	if _, err := Rebuild(ws2, "cx2", nil); err == nil {
		t.Fatal("a verdict without a build was rebuilt")
	}
}
