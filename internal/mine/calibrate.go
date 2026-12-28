package mine

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/fooexec/countersign/internal/contract"
	"github.com/fooexec/countersign/internal/lockspec"
)

// Calibration (#315 P3): a spec written for a candidate drafted from a fix
// must be violated on the code before the fix and hold after it. Run on
// both revisions of the project, a spec that holds before checks nothing
// the fix changed, and one violated after is wrong or has found something
// the fix left.

// Spec outcomes on one revision.
const (
	OutViolated = "violated" // a counterexample the replay confirmed
	OutSpurious = "spurious" // counterexamples, none confirmed
	OutHeld     = "held"     // no counterexample
	OutNoBuild  = "no build" // the spec file does not build at this revision
	OutNotRun   = "not run"  // no property of the spec at this revision
	OutUnknown  = "unknown"  // no counterexample, but no input checked to the end (out of fuel)
)

// Calibration is the result for one candidate.
type Calibration struct {
	Candidate string            `json:"candidate"`
	Specs     []string          `json:"specs"`
	Before    string            `json:"before_rev"`
	After     string            `json:"after_rev"`
	AtBefore  map[string]Result `json:"at_before"` // by spec
	AtAfter   map[string]Result `json:"at_after"`
	// Passed: some spec is violated before and every spec holds after.
	Passed bool   `json:"passed"`
	Why    string `json:"why"`
}

// Result is a spec's outcome on one revision, with what the search
// covered (the hunt summary) or why the run stopped.
type Result struct {
	Outcome string `json:"outcome"`
	Search  string `json:"search,omitempty"`
}

// Runner runs the specs of the spec file installed in package pkg of the
// module checked out in dir, and gives each spec's result.
type Runner func(dir, pkg, file string, specs []string) (map[string]Result, error)

// candidateMark is how a spec names the candidate it was written for.
var candidateMark = regexp.MustCompile(`\bcandidate (c\d{3,})\b`)

// SpecsByCandidate reads a spec file: the specs (functions named Spec* or
// Seq*, or a lock-discipline file's rules) each candidate's doc comments
// name.
func SpecsByCandidate(specFile string) (map[string][]string, error) {
	if strings.HasSuffix(specFile, ".locks") {
		rules, err := lockspec.ParseFile(specFile)
		if err != nil {
			return nil, err
		}
		out := map[string][]string{}
		for _, r := range rules {
			for _, m := range candidateMark.FindAllStringSubmatch(r.Doc, -1) {
				if !contains(out[m[1]], r.Name) {
					out[m[1]] = append(out[m[1]], r.Name)
				}
			}
		}
		return out, nil
	}
	if strings.HasSuffix(specFile, ".c") {
		src, err := os.ReadFile(specFile)
		if err != nil {
			return nil, err
		}
		return cSpecsByCandidate(src), nil
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, specFile, nil, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Recv != nil || fd.Doc == nil || !(strings.HasPrefix(fd.Name.Name, "Spec") || strings.HasPrefix(fd.Name.Name, "Seq")) {
			continue
		}
		for _, m := range candidateMark.FindAllStringSubmatch(fd.Doc.Text(), -1) {
			if !contains(out[m[1]], fd.Name.Name) {
				out[m[1]] = append(out[m[1]], fd.Name.Name)
			}
		}
	}
	return out, nil
}

// Calibrate checks the specs of specFile written for the candidates that
// record a fix, on worktrees of module at the revisions before and after
// it; pkg is the package directory relative to the module. beforeFile, if
// not empty, is the spec file for the revision before the fix: the same
// specs, written against the code as it was there, for a fix that changed
// the signature of a function the specs call. It is installed under
// specFile's name.
func Calibrate(module, pkg, specFile, beforeFile string, cs []Candidate, run Runner, scratch string) ([]Calibration, error) {
	byCand, err := SpecsByCandidate(specFile)
	if err != nil {
		return nil, err
	}
	src, err := os.ReadFile(specFile)
	if err != nil {
		return nil, err
	}
	beforeSrc := src
	if beforeFile != "" {
		byCandBefore, err := SpecsByCandidate(beforeFile)
		if err != nil {
			return nil, err
		}
		for id, specs := range byCand {
			if !sameSet(specs, byCandBefore[id]) {
				return nil, fmt.Errorf("%s names specs %v for candidate %s, %s names %v: the two files must have the same specs", specFile, specs, id, beforeFile, byCandBefore[id])
			}
		}
		if beforeSrc, err = os.ReadFile(beforeFile); err != nil {
			return nil, err
		}
	}
	var out []Calibration
	for _, c := range cs {
		specs := byCand[c.ID]
		if c.After == "" || len(specs) == 0 {
			continue
		}
		sort.Strings(specs)
		cal := Calibration{Candidate: c.ID, Specs: specs, Before: c.Before, After: c.After}
		before := c.Before
		if before == "" {
			before = c.After + "^"
		}
		for i, rev := range []string{before, c.After} {
			code := src
			if i == 0 {
				code = beforeSrc
			}
			res, err := runAt(module, pkg, filepath.Base(specFile), code, rev, specs, run, filepath.Join(scratch, fmt.Sprintf("%s-%d", c.ID, i)))
			if err != nil {
				return out, fmt.Errorf("calibrate %s at %s: %w", c.ID, rev, err)
			}
			if i == 0 {
				cal.AtBefore = res
			} else {
				cal.AtAfter = res
			}
		}
		cal.Passed, cal.Why = judge(specs, cal.AtBefore, cal.AtAfter)
		out = append(out, cal)
	}
	return out, nil
}

// sameSet: a and b hold the same names.
func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for _, x := range a {
		if !contains(b, x) {
			return false
		}
	}
	return true
}

// judge: passed when some spec is violated before the fix and every spec
// holds after it.
func judge(specs []string, before, after map[string]Result) (bool, string) {
	var bad []string
	caught := false
	for _, s := range specs {
		switch after[s].Outcome {
		case OutHeld:
		case "":
			bad = append(bad, s+" not run after the fix")
		default:
			bad = append(bad, s+" "+after[s].Outcome+" after the fix")
		}
		if before[s].Outcome == OutViolated {
			caught = true
		}
	}
	if len(bad) > 0 {
		return false, strings.Join(bad, "; ")
	}
	if !caught {
		var bs []string
		for _, s := range specs {
			bs = append(bs, s+": "+before[s].Outcome)
		}
		return false, "no spec violated before the fix (" + strings.Join(bs, ", ") + ")"
	}
	return true, "violated before the fix, holds after"
}

// runAt checks rev out in a fresh worktree, installs the spec file in pkg
// and runs the specs.
func runAt(module, pkg, name string, src []byte, rev string, specs []string, run Runner, wt string) (map[string]Result, error) {
	os.RemoveAll(wt)
	if out, err := exec.Command("git", "-C", module, "worktree", "add", "--detach", "--force", wt, rev).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("git worktree add %s: %v: %s", rev, err, strings.TrimSpace(string(out)))
	}
	defer func() {
		exec.Command("git", "-C", module, "worktree", "remove", "--force", wt).Run()
		os.RemoveAll(wt)
	}()
	dir := filepath.Join(wt, pkg)
	if _, err := os.Stat(dir); err != nil {
		res := map[string]Result{}
		for _, s := range specs {
			res[s] = Result{OutNoBuild, "no package " + pkg + " at " + rev}
		}
		return res, nil
	}
	if err := os.WriteFile(filepath.Join(dir, name), src, 0o644); err != nil {
		return nil, err
	}
	return run(wt, pkg, name, specs)
}

// GoRunner runs countersign (the binary at bin) on the package, specs only,
// with the extra run flags (a larger search budget, say), and reads each
// spec's result from the workspace.
func GoRunner(bin string, extra ...string) Runner {
	return func(dir, pkg, _ string, specs []string) (map[string]Result, error) {
		ws, err := os.MkdirTemp("", "countersign-calibrate-")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(ws)
		// -specs-only keeps the package's specs; -run would select by the
		// function under test, so the specs are picked out of the results.
		args := append([]string{"run", "-prove=false", "-specs-only", "-workspace", ws}, extra...)
		args = append(args, "./"+strings.TrimPrefix(pkg, "./"))
		cmd := exec.Command(bin, args...)
		cmd.Dir = dir
		out, runErr := cmd.CombinedOutput()
		res := Outcomes(contract.Workspace{Root: ws}, specs)
		for s, r := range res {
			if r.Outcome == OutNotRun && runErr != nil {
				// A spec the run did not reach: the spec file, or the
				// package, does not build at this revision.
				res[s] = Result{OutNoBuild, lastLines(string(out), 5)}
			}
		}
		return res, nil
	}
}

func lastLines(s string, n int) string {
	ls := strings.Split(strings.TrimSpace(s), "\n")
	if len(ls) > n {
		ls = ls[len(ls)-n:]
	}
	return strings.Join(ls, "\n")
}

// checked: a search summary that saw the spec through on some input. A
// search all of whose runs ran out of fuel checked nothing: no hold.
var checked = regexp.MustCompile(`spec checked [1-9]|exhaustive: holds|proved`)

// Outcomes reads the result of each spec from a workspace a run wrote.
func Outcomes(ws contract.Workspace, specs []string) map[string]Result {
	props, _ := ws.Properties()
	ofProp := map[string]string{} // property id -> spec
	res := map[string]Result{}
	for _, p := range props {
		// A spec property names its spec; a sequence spec is the target.
		name := ""
		if p.Spec != nil {
			name = p.Spec.GoFunc
		} else if p.Kind == contract.KindSequence {
			if t, _ := ws.Target(p.Target); t != nil {
				name = t.Func
			}
		}
		if name == "" {
			continue
		}
		for _, s := range specs {
			if name == s || strings.HasSuffix(name, "."+s) {
				ofProp[p.ID] = s
				r := Result{Outcome: OutHeld}
				if h := ws.HuntRecord(p.ID); h != nil {
					r.Search = h.Summary
					if !checked.MatchString(h.Summary) {
						r.Outcome = OutUnknown
					}
				}
				res[s] = r
			}
		}
	}
	vs, _ := filepath.Glob(filepath.Join(ws.Root, "verdicts", "*.json"))
	for _, f := range vs {
		cxID := strings.TrimSuffix(filepath.Base(f), ".json")
		v := ws.Verdict(cxID)
		cx, _ := ws.Counterexample(cxID) // read, even if incomplete
		if v == nil || cx == nil {
			continue
		}
		s, ok := ofProp[cx.Property]
		if !ok {
			continue
		}
		r := res[s]
		switch {
		case v.Status == contract.VerdictConfirmed:
			r.Outcome = OutViolated
		case r.Outcome != OutViolated:
			r.Outcome = OutSpurious
		}
		res[s] = r
	}
	for _, s := range specs {
		if _, ok := res[s]; !ok {
			res[s] = Result{Outcome: OutNotRun}
		}
	}
	return res
}

// LLVMRunner runs countersign's C line (the binary at bin, from the countersign
// checkout root) on the spec file, memory errors only, with the extra
// flags (-cflags, -ldflags, -maxlen, -fuzz), and reads each spec's result.
func LLVMRunner(bin, root string, extra ...string) Runner {
	return func(dir, pkg, file string, specs []string) (map[string]Result, error) {
		ws, err := os.MkdirTemp("", "countersign-calibrate-")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(ws)
		args := append([]string{"llvm", "-memory", "-specs-only", "-workspace", ws, "-countersign-root", root}, extra...)
		args = append(args, filepath.Join(dir, pkg, file))
		cmd := exec.Command(bin, args...)
		out, runErr := cmd.CombinedOutput()
		res := LLVMOutcomes(contract.Workspace{Root: ws}, specs)
		for s, r := range res {
			if r.Outcome == OutNotRun && runErr != nil {
				res[s] = Result{OutNoBuild, lastLines(string(out), 5)}
			}
		}
		return res, nil
	}
}

// fuzzedClean: libFuzzer ran the real program and found nothing.
var fuzzedClean = regexp.MustCompile(`libfuzzer: no crash in [1-9]\d* runs`)

var llvmSummary = regexp.MustCompile(`no UB in (\d+) trials \((\d+) stuck, (\d+) out of fuel\)`)

// LLVMOutcomes reads the result of each spec function from a workspace the
// C line wrote: its property is p_llvm_<module>_<spec>_noub.
func LLVMOutcomes(ws contract.Workspace, specs []string) map[string]Result {
	res := map[string]Result{}
	ofProp := func(prop string) string {
		for _, s := range specs {
			if strings.HasPrefix(prop, "p_llvm_") && strings.HasSuffix(prop, "_"+s+"_noub") {
				return s
			}
		}
		return ""
	}
	hs, _ := filepath.Glob(filepath.Join(ws.Root, "hunts", "*.json"))
	for _, f := range hs {
		h := ws.HuntRecord(strings.TrimSuffix(filepath.Base(f), ".json"))
		if h == nil {
			continue
		}
		if s := ofProp(h.Property); s != "" {
			r := Result{Outcome: OutUnknown, Search: h.Summary}
			if fuzzedClean.MatchString(h.Summary) {
				r.Outcome = OutHeld
			}
			if m := llvmSummary.FindStringSubmatch(h.Summary); m != nil {
				trials, _ := strconv.Atoi(m[1])
				stuck, _ := strconv.Atoi(m[2])
				oof, _ := strconv.Atoi(m[3])
				if trials-stuck-oof > 0 {
					r.Outcome = OutHeld
				}
			}
			res[s] = r
		}
	}
	vs, _ := filepath.Glob(filepath.Join(ws.Root, "verdicts", "*.json"))
	for _, f := range vs {
		cxID := strings.TrimSuffix(filepath.Base(f), ".json")
		v := ws.Verdict(cxID)
		cx, _ := ws.Counterexample(cxID)
		if v == nil || cx == nil {
			continue
		}
		s := ofProp(cx.Property)
		if s == "" {
			continue
		}
		r := res[s]
		switch {
		case v.Status == contract.VerdictConfirmed:
			r.Outcome = OutViolated
		case r.Outcome == OutViolated:
		case v.Status == contract.VerdictSpurious && r.Outcome == OutHeld && fuzzedClean.MatchString(r.Search):
			// The model's counterexample did not reproduce, and the fuzzer
			// ran the real code clean: the spec holds there; the model was
			// wrong about it.
			r.Search += "; a model counterexample did not reproduce"
		case v.Status == contract.VerdictSpurious:
			r.Outcome = OutSpurious
		default:
			// Inconclusive: a crash the replay could not judge, a spec's
			// own undefined behaviour, a PoC that did not build.
			r.Outcome = OutUnknown
			if v.Diagnosis != nil {
				r.Search = strings.TrimPrefix(r.Search+"; replay inconclusive: "+v.Diagnosis.Reason, "; ")
			}
		}
		res[s] = r
	}
	for _, s := range specs {
		if _, ok := res[s]; !ok {
			res[s] = Result{Outcome: OutNotRun}
		}
	}
	return res
}

// CalibrateInTree is Calibrate in module's own checkout, for a project whose
// build generates files a fresh worktree lacks (a C project's config.h):
// for each revision it checks out only the files the fix changes, installs
// the spec file, runs, and puts every file back as it was.
func CalibrateInTree(module, pkg, specFile, beforeFile string, cs []Candidate, run Runner) ([]Calibration, error) {
	byCand, err := SpecsByCandidate(specFile)
	if err != nil {
		return nil, err
	}
	src, err := os.ReadFile(specFile)
	if err != nil {
		return nil, err
	}
	beforeSrc := src
	if beforeFile != "" {
		if beforeSrc, err = os.ReadFile(beforeFile); err != nil {
			return nil, err
		}
	}
	name := filepath.Base(specFile)
	var out []Calibration
	for _, c := range cs {
		specs := byCand[c.ID]
		if c.After == "" || len(specs) == 0 {
			continue
		}
		sort.Strings(specs)
		before := c.Before
		if before == "" {
			before = c.After + "^"
		}
		files, err := gitLines(module, "diff", "--name-only", before, c.After)
		if err != nil {
			return out, err
		}
		cal := Calibration{Candidate: c.ID, Specs: specs, Before: before, After: c.After}
		for i, rev := range []string{before, c.After} {
			code := src
			if i == 0 {
				code = beforeSrc
			}
			res, err := runInTree(module, pkg, name, code, rev, files, specs, run)
			if err != nil {
				return out, fmt.Errorf("calibrate %s at %s: %w", c.ID, rev, err)
			}
			if i == 0 {
				cal.AtBefore = res
			} else {
				cal.AtAfter = res
			}
		}
		cal.Passed, cal.Why = judge(specs, cal.AtBefore, cal.AtAfter)
		out = append(out, cal)
	}
	// The spec file as it was given.
	return out, os.WriteFile(specFile, src, 0o644)
}

// runInTree puts files at rev in module's tree, with the spec file, runs,
// and restores the files.
func runInTree(module, pkg, name string, code []byte, rev string, files, specs []string, run Runner) (map[string]Result, error) {
	saved := map[string][]byte{}
	for _, f := range files {
		p := filepath.Join(module, f)
		if b, err := os.ReadFile(p); err == nil {
			saved[f] = b
		}
	}
	defer func() {
		for _, f := range files {
			p := filepath.Join(module, f)
			if b, ok := saved[f]; ok {
				os.WriteFile(p, b, 0o644)
			} else {
				os.Remove(p)
			}
		}
	}()
	for _, f := range files {
		p := filepath.Join(module, f)
		b, err := exec.Command("git", "-C", module, "show", rev+":"+f).Output()
		if err != nil {
			os.Remove(p) // not in rev
			continue
		}
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, b, 0o644); err != nil {
			return nil, err
		}
	}
	if err := os.WriteFile(filepath.Join(module, pkg, name), code, 0o644); err != nil {
		return nil, err
	}
	return run(module, pkg, name, specs)
}

func gitLines(dir string, args ...string) ([]string, error) {
	out, err := git(dir, args...)
	if err != nil {
		return nil, err
	}
	var ls []string
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if l != "" {
			ls = append(ls, l)
		}
	}
	return ls, nil
}

// CalibrateAtHead calibrates on the project's current code: after the fix
// is the tree as it is; before it is the tree with the fix's change to the
// source reversed (git apply -R). It is the defect put back into today's
// code, for a fix whose own revision no longer builds against the rest of
// the tree (a C project whose headers moved on since). A fix that no
// longer reverses cleanly is reported as such.
func CalibrateAtHead(module, pkg, specFile string, cs []Candidate, run Runner) ([]Calibration, error) {
	byCand, err := SpecsByCandidate(specFile)
	if err != nil {
		return nil, err
	}
	name := filepath.Base(specFile)
	var out []Calibration
	for _, c := range cs {
		specs := byCand[c.ID]
		if c.After == "" || len(specs) == 0 {
			continue
		}
		sort.Strings(specs)
		before := c.Before
		if before == "" {
			before = c.After + "^"
		}
		cal := Calibration{Candidate: c.ID, Specs: specs, Before: "HEAD with " + c.After + " reverted", After: "HEAD"}
		res, err := runReverted(module, pkg, name, before, c.After, specs, run)
		if err != nil {
			return out, fmt.Errorf("calibrate %s: %w", c.ID, err)
		}
		cal.AtBefore = res
		if cal.AtAfter, err = run(module, pkg, name, specs); err != nil {
			return out, fmt.Errorf("calibrate %s at HEAD: %w", c.ID, err)
		}
		cal.Passed, cal.Why = judge(specs, cal.AtBefore, cal.AtAfter)
		out = append(out, cal)
	}
	return out, nil
}

// runReverted reverses the source part of before..after in module's tree,
// runs, and restores the files.
func runReverted(module, pkg, name, before, after string, specs []string, run Runner) (map[string]Result, error) {
	files, err := gitLines(module, "diff", "--name-only", before, after)
	if err != nil {
		return nil, err
	}
	var src []string
	for _, f := range files {
		if (strings.HasSuffix(f, ".go") && !strings.HasSuffix(f, "_test.go")) || (isCSource(f) && !cTestPath(f)) {
			src = append(src, f)
		}
	}
	noBuild := func(why string) map[string]Result {
		res := map[string]Result{}
		for _, s := range specs {
			res[s] = Result{OutNoBuild, why}
		}
		return res
	}
	if len(src) == 0 {
		return noBuild("the fix changes no source file"), nil
	}
	patch, err := git(module, append([]string{"diff", before, after, "--"}, src...)...)
	if err != nil {
		return nil, err
	}
	pf, err := os.CreateTemp("", "countersign-revert-*.patch")
	if err != nil {
		return nil, err
	}
	defer os.Remove(pf.Name())
	pf.Write(patch)
	pf.Close()
	saved := map[string][]byte{}
	for _, f := range src {
		if b, err := os.ReadFile(filepath.Join(module, f)); err == nil {
			saved[f] = b
		}
	}
	// Less context first lets a later edit near the fix through.
	var applyArgs []string
	for _, ctx := range [][]string{nil, {"-C1"}} {
		args := append([]string{"-C", module, "apply", "-R"}, ctx...)
		if exec.Command("git", append(append(args, "--check"), pf.Name())...).Run() == nil {
			applyArgs = append(args, pf.Name())
			break
		}
	}
	if applyArgs == nil {
		out, _ := exec.Command("git", "-C", module, "apply", "-R", "--check", pf.Name()).CombinedOutput()
		return noBuild("the fix does not revert on the current code: " + lastLines(string(out), 3)), nil
	}
	defer func() {
		for _, f := range src {
			p := filepath.Join(module, f)
			if b, ok := saved[f]; ok {
				os.WriteFile(p, b, 0o644)
			} else {
				os.Remove(p)
			}
		}
	}()
	if out, err := exec.Command("git", applyArgs...).CombinedOutput(); err != nil {
		return noBuild("git apply -R: " + lastLines(string(out), 3)), nil
	}
	return run(module, pkg, name, specs)
}
