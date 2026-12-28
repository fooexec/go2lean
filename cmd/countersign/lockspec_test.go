package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fooexec/countersign/internal/lockspec"
	"github.com/fooexec/countersign/internal/mine"
)

// countersign lockdom -spec on #406's pre-fix files: every rule violated, each
// at the line its upstream fix changed.
func TestCmdLockdomSpec(t *testing.T) {
	lockdomSkipUnlessToolsPresent(t)
	var out bytes.Buffer
	err := cmdLockdom([]string{"-spec", "../../examples/llvm/race/kcsan/kcsan.locks"}, &out)
	if err == nil || !strings.Contains(err.Error(), "6 of 6 specs violated") {
		t.Fatalf("cmdLockdom: %v (output: %s)", err, out.String())
	}
	for _, want := range []string{
		"violated SpecMcIfcCount: 1 of 1 accesses",
		"unguarded write ../../examples/llvm/race/kcsan/ipv6_mc_ifc.c:32 mld_ifc_stop_work via down_thread",
		"violated SpecPwqStats: 1 of 2 accesses to pool_workqueue.stats not under pool.lock",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output missing %q:\n%s", want, out.String())
		}
	}
}

// lockdom -spec -scope (#411): the rule written from the fixed file alone
// holds there; checked over the directory, it finds the unfixed writer in
// another file, marked beyond the rule's own files.
func TestCmdLockdomScope(t *testing.T) {
	lockdomSkipUnlessToolsPresent(t)
	kcsan, err := filepath.Abs("../../examples/llvm/race/kcsan")
	if err != nil {
		t.Fatal(err)
	}
	spec := filepath.Join(t.TempDir(), "one.locks")
	rule := "SpecMcIfcCount: write inet6_dev.mc_ifc_count guarded_by inet6_dev.mc_lock in " + filepath.Join(kcsan, "ipv6_mc_ifc.fixed.c") + "\n"
	if err := os.WriteFile(spec, []byte(rule), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := cmdLockdom([]string{"-spec", spec}, &out); err != nil || !strings.Contains(out.String(), "held SpecMcIfcCount") {
		t.Fatalf("without -scope: %v\n%s", err, out.String())
	}
	out.Reset()
	err = cmdLockdom([]string{"-spec", spec, "-scope", kcsan}, &out)
	if err == nil || !strings.Contains(err.Error(), "1 of 1 specs violated") {
		t.Fatalf("with -scope: %v\n%s", err, out.String())
	}
	for _, want := range []string{
		"(1 beyond the rule's files, 1 more files scanned)",
		"ipv6_mc_ifc.c:32 mld_ifc_stop_work via down_thread (held: none) [beyond]",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output missing %q:\n%s", want, out.String())
		}
	}
}

// lockdom -infer (#411) reads every discipline of kcsan.locks off the
// pre-fix files, with no fix and no spec, and its output is a spec:
// lockdom -spec finds each racing line again.
func TestCmdLockdomInfer(t *testing.T) {
	lockdomSkipUnlessToolsPresent(t)
	dir := "../../examples/llvm/race/kcsan"
	want, err := lockspec.ParseFile(filepath.Join(dir, "kcsan.locks"))
	if err != nil {
		t.Fatal(err)
	}
	var srcs []string
	for _, r := range want {
		srcs = append(srcs, filepath.Join(dir, r.Files[0]))
	}
	outFile := filepath.Join(t.TempDir(), "inferred.locks")
	var out bytes.Buffer
	if err := cmdLockdom(append([]string{"-infer", "-o", outFile}, srcs...), &out); err != nil {
		t.Fatalf("-infer: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "6 disciplines inferred from 5 files (0 did not build)") {
		t.Errorf("summary: %s", out.String())
	}
	got, err := lockspec.ParseFile(outFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range want {
		found := false
		for _, g := range got {
			found = found || g.Target() == w.Target() && g.Lock == w.Lock
		}
		if !found {
			t.Errorf("%s guarded_by %s not inferred", w.Target(), w.Lock)
		}
	}
	out.Reset()
	err = cmdLockdom([]string{"-spec", outFile}, &out)
	if err == nil || !strings.Contains(err.Error(), "6 of 6 specs violated") {
		t.Fatalf("-spec on the inferred file: %v\n%s", err, out.String())
	}
	for _, line := range []string{"ipv6_mc_ifc.c:32", "perf_pin_count.c:31", "seq_queue_owner.c:32", "seq_queue_owner.c:33", "timer_running_timer.c:34", "workqueue_pwq_stats.c:37"} {
		if !strings.Contains(out.String(), line+" ") {
			t.Errorf("racing line %s not reported:\n%s", line, out.String())
		}
	}
}

// countersign calibrate on a .locks spec: a repository holding #406's five
// pre-fix files, one commit per upstream fix (the .fixed.c twin over its
// file); each candidate's rules are violated with its fix reverted and
// hold at HEAD.
func TestCalibrateLockSpec(t *testing.T) {
	lockdomSkipUnlessToolsPresent(t)
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	src := "../../examples/llvm/race"
	repo := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	cp := func(from, to string) {
		t.Helper()
		b, err := os.ReadFile(from)
		if err != nil {
			t.Fatal(err)
		}
		os.MkdirAll(filepath.Dir(to), 0o755)
		if err := os.WriteFile(to, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	cp(filepath.Join(src, "csn_kernel.h"), filepath.Join(repo, "csn_kernel.h"))
	cp(filepath.Join(src, "csn.h"), filepath.Join(repo, "csn.h"))
	cp(filepath.Join(src, "kcsan", "kcsan.locks"), filepath.Join(repo, "kcsan", "kcsan.locks"))
	names := []string{"ipv6_mc_ifc", "perf_pin_count", "seq_queue_owner", "timer_running_timer", "workqueue_pwq_stats"}
	for _, n := range names {
		cp(filepath.Join(src, "kcsan", n+".c"), filepath.Join(repo, "kcsan", n+".c"))
	}
	git("add", ".")
	git("commit", "-q", "-m", "initial")
	var p mine.Proposal
	for i, n := range names {
		cp(filepath.Join(src, "kcsan", n+".fixed.c"), filepath.Join(repo, "kcsan", n+".c"))
		git("commit", "-q", "-am", "fix "+n)
		p.Candidates = append(p.Candidates, mine.Candidate{ID: "c00" + string(rune('1'+i)), Before: git("rev-parse", "HEAD^"), After: git("rev-parse", "HEAD")})
	}
	b, _ := json.Marshal(p)
	cands := filepath.Join(t.TempDir(), "candidates.json")
	if err := os.WriteFile(cands, b, 0o644); err != nil {
		t.Fatal(err)
	}
	outFile := filepath.Join(t.TempDir(), "calibration.json")
	if err := cmdCalibrate([]string{"-candidates", cands, "-spec", filepath.Join(repo, "kcsan", "kcsan.locks"), "-o", outFile, repo}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatal(err)
	}
	var cals []mine.Calibration
	if err := json.Unmarshal(b, &cals); err != nil {
		t.Fatal(err)
	}
	if len(cals) != 5 {
		t.Fatalf("%d calibrations: %s", len(cals), b)
	}
	for _, c := range cals {
		if !c.Passed {
			t.Errorf("%s %v: %s\nbefore %+v\nafter %+v", c.Candidate, c.Specs, c.Why, c.AtBefore, c.AtAfter)
		}
	}
	if s := strings.Join(cals[2].Specs, ","); s != "SpecQueueLocked,SpecQueueOwner" {
		t.Errorf("c003 specs %s", s)
	}
	// The tree is back as it was: HEAD, no reverted fix left behind.
	if st := git("status", "--porcelain"); st != "" {
		t.Errorf("tree changed: %s", st)
	}
}
