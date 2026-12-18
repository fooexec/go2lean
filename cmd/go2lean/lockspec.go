package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	llvmfe "github.com/fooexec/go2lean/internal/frontend/llvm"
	"github.com/fooexec/go2lean/internal/lockspec"
	"github.com/fooexec/go2lean/internal/mine"
)

// Lock-discipline specs (#410): a .locks file's rules, each checked on the
// files it names by lockdom's dataflow for the rule's own lock.

// lockSpecResult is one rule over all the files it names.
type lockSpecResult struct {
	Rule        lockspec.Rule
	Accesses    []llvmfe.DisciplineAccess
	Diagnostics []string
	// BuildErr: a file the rule names did not compile.
	BuildErr string
}

func (r lockSpecResult) violations() []llvmfe.DisciplineAccess {
	var v []llvmfe.DisciplineAccess
	for _, a := range r.Accesses {
		if a.Verdict != llvmfe.Guarded {
			v = append(v, a)
		}
	}
	return v
}

// checkLockSpecs compiles each file the spec names (relative to the spec
// file; through kbuild when tree is set) once, and checks the rules naming
// it. A file that does not build is reported on its rules, not as an error:
// calibration counts it as "no build" at that revision.
func checkLockSpecs(specPath, tree string, cflags []string) ([]lockSpecResult, error) {
	rules, err := lockspec.ParseFile(specPath)
	if err != nil {
		return nil, err
	}
	results := make([]lockSpecResult, len(rules))
	byFile := map[string][]int{}
	var files []string
	for i, r := range rules {
		results[i].Rule = r
		for _, f := range r.Files {
			if _, ok := byFile[f]; !ok {
				files = append(files, f)
			}
			byFile[f] = append(byFile[f], i)
		}
	}
	dir, err := os.MkdirTemp("", "go2lean-lockspec-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	for n, f := range files {
		src := filepath.Join(filepath.Dir(specPath), f)
		work := filepath.Join(dir, fmt.Sprint(n))
		if err := os.MkdirAll(work, 0o755); err != nil {
			return nil, err
		}
		var bc string
		if tree != "" {
			bc, _, _, err = kbuildCompile(src, tree, work)
		} else {
			bc, err = llvmfe.Compile(src, work, cflags...)
		}
		idx := byFile[f]
		if err != nil {
			for _, i := range idx {
				results[i].BuildErr = strings.TrimSpace(f + ": " + firstLines(err.Error(), 3))
			}
			continue
		}
		var rs []lockspec.Rule
		for _, i := range idx {
			rs = append(rs, rules[i])
		}
		reps, err := llvmfe.CheckDisciplines(bc, rs)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		for k, i := range idx {
			results[i].Accesses = append(results[i].Accesses, reps[k].Accesses...)
			if reps[k].Diagnostic != "" {
				results[i].Diagnostics = append(results[i].Diagnostics, reps[k].Diagnostic)
			}
		}
	}
	return results, nil
}

func firstLines(s string, n int) string {
	ls := strings.Split(strings.TrimSpace(s), "\n")
	if len(ls) > n {
		ls = ls[:n]
	}
	return strings.Join(ls, "\n")
}

// describe is one rule's verdict line and, for a violation, one line per
// access not under the lock.
func (r lockSpecResult) describe() (status string, lines []string) {
	rule := r.Rule
	switch v := r.violations(); {
	case r.BuildErr != "":
		return "no-build", []string{fmt.Sprintf("no-build %s: %s", rule.Name, r.BuildErr)}
	case len(r.Accesses) == 0:
		why := "no " + rule.Kind + " of " + rule.Target() + " found"
		if len(r.Diagnostics) > 0 {
			why += " (" + strings.Join(r.Diagnostics, "; ") + ")"
		}
		return "not-run", []string{fmt.Sprintf("not-run %s: %s", rule.Name, why)}
	case len(v) > 0:
		lines = append(lines, fmt.Sprintf("violated %s: %d of %d accesses to %s not under %s", rule.Name, len(v), len(r.Accesses), rule.Target(), rule.Lock))
		for _, a := range v {
			kind := "read"
			if a.Write {
				kind = "write"
			}
			where := a.Func
			if a.Via != "" {
				where += " via " + a.Via
			}
			held := "none"
			if len(a.Held) > 0 {
				held = strings.Join(a.Held, ",")
			}
			lines = append(lines, fmt.Sprintf("  %s %s %s:%d %s (held: %s)", a.Verdict, kind, a.File, a.Line, where, held))
		}
		return "violated", lines
	default:
		return "held", []string{fmt.Sprintf("held %s: %d accesses to %s, all under %s", rule.Name, len(r.Accesses), rule.Target(), rule.Lock)}
	}
}

// printLockSpecs writes each rule's verdict and returns how many are
// violated.
func printLockSpecs(results []lockSpecResult, out io.Writer) int {
	violated := 0
	for _, r := range results {
		status, lines := r.describe()
		if status == "violated" {
			violated++
		}
		for _, l := range lines {
			fmt.Fprintln(out, l)
		}
	}
	return violated
}

// lockSpecRunner runs a .locks spec in-process for calibrate: violated,
// held, not run (the rule found nothing to check: a vacuous hold is no
// hold) or no build. The verdict is static, the dataflow's; no replay.
func lockSpecRunner(tree string, cflags []string) mine.Runner {
	return func(dir, pkg, file string, specs []string) (map[string]mine.Result, error) {
		results, err := checkLockSpecs(filepath.Join(dir, pkg, file), tree, cflags)
		if err != nil {
			return nil, err
		}
		res := map[string]mine.Result{}
		for _, r := range results {
			status, lines := r.describe()
			out := map[string]string{"violated": mine.OutViolated, "held": mine.OutHeld, "not-run": mine.OutNotRun, "no-build": mine.OutNoBuild}[status]
			res[r.Rule.Name] = mine.Result{Outcome: out, Search: "lockdom: " + strings.Join(lines, "\n")}
		}
		for _, s := range specs {
			if _, ok := res[s]; !ok {
				res[s] = mine.Result{Outcome: mine.OutNotRun}
			}
		}
		return res, nil
	}
}
