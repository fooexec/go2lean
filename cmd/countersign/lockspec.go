package main

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	llvmfe "github.com/fooexec/countersign/internal/frontend/llvm"
	"github.com/fooexec/countersign/internal/lockspec"
	"github.com/fooexec/countersign/internal/mine"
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
	// Scanned is how many files beyond the rule's own were checked
	// (-scope).
	Scanned int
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
//
// With scope set (#411), each rule is also checked on every .c file under
// scope that names its struct: the same discipline, wider, for the second
// writer a fix missed. An access found only there is marked Beyond; a scope
// file that does not build is skipped, and counted in the diagnostics.
func checkLockSpecs(specPath, tree string, cflags []string, scope string) ([]lockSpecResult, error) {
	rules, err := lockspec.ParseFile(specPath)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "countersign-lockspec-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	c := &accessCache{tree: tree, cflags: cflags, dir: dir, done: map[string]*compiled{}}
	var scoped []string
	if scope != "" {
		if scoped, err = cFiles(scope); err != nil {
			return nil, err
		}
	}
	results := make([]lockSpecResult, len(rules))
	for i, r := range rules {
		res := &results[i]
		res.Rule = r
		var own []*llvmfe.FileAccesses
		ownPath := map[string]bool{}
		for _, f := range r.Files {
			src := f
			if !filepath.IsAbs(src) {
				src = filepath.Join(filepath.Dir(specPath), f)
			}
			ownPath[realPath(absPath(src))] = true
			cp, err := c.get(src, f)
			if err != nil {
				return nil, err
			}
			if cp.err != nil {
				res.BuildErr = strings.TrimSpace(f + ": " + firstLines(cp.err.Error(), 3))
				continue
			}
			own = append(own, cp.fa)
		}
		if res.BuildErr != "" {
			continue
		}
		rep := llvmfe.JudgeDisciplines([]lockspec.Rule{r}, own...)[0]
		if scope == "" {
			res.Accesses = rep.Accesses
			if rep.Diagnostic != "" {
				res.Diagnostics = append(res.Diagnostics, rep.Diagnostic)
			}
			continue
		}
		ownSites := map[string]bool{}
		for _, a := range rep.Accesses {
			ownSites[siteOf(a)] = true
		}
		all := append([]*llvmfe.FileAccesses(nil), own...)
		names := structRE(r.Struct)
		skipped := 0
		for _, src := range scoped {
			if ownPath[realPath(absPath(src))] || !fileMatches(src, names) {
				continue
			}
			cp, err := c.get(src, src)
			if err != nil {
				return nil, err
			}
			if cp.err != nil {
				skipped++
				continue
			}
			all = append(all, cp.fa)
		}
		wide := llvmfe.JudgeDisciplines([]lockspec.Rule{r}, all...)[0]
		for k := range wide.Accesses {
			wide.Accesses[k].Beyond = !ownSites[siteOf(wide.Accesses[k])]
		}
		res.Accesses = wide.Accesses
		res.Scanned = len(all) - len(own)
		if wide.Diagnostic != "" && len(wide.Accesses) == 0 {
			res.Diagnostics = append(res.Diagnostics, wide.Diagnostic)
		}
		if skipped > 0 {
			res.Diagnostics = append(res.Diagnostics, fmt.Sprintf("%d files in scope naming %s did not build", skipped, r.Struct))
		}
	}
	return results, nil
}

func siteOf(a llvmfe.DisciplineAccess) string {
	return fmt.Sprintf("%s:%d:%v", a.File, a.Line, a.Write)
}

// accessCache compiles each source once and keeps its accesses.
type accessCache struct {
	tree   string
	cflags []string
	dir    string
	done   map[string]*compiled
}

type compiled struct {
	fa  *llvmfe.FileAccesses
	err error // the file did not build
}

// get compiles src (through kbuild when the cache has a tree) and collects
// its accesses, naming them name. A build failure is kept, not returned;
// the error returned is the analysis's own.
func (c *accessCache) get(src, name string) (*compiled, error) {
	key := realPath(absPath(src))
	if cp, ok := c.done[key]; ok {
		return cp, nil
	}
	work := filepath.Join(c.dir, fmt.Sprint(len(c.done)))
	if err := os.MkdirAll(work, 0o755); err != nil {
		return nil, err
	}
	var bc string
	var err error
	if c.tree != "" {
		bc, _, _, err = kbuildCompile(src, c.tree, work)
	} else {
		bc, err = llvmfe.Compile(src, work, c.cflags...)
	}
	cp := &compiled{err: err}
	if err == nil {
		if cp.fa, err = llvmfe.CollectAccesses(bc); err != nil {
			return nil, fmt.Errorf("%s: %w", src, err)
		}
		cp.fa.Path = name
	}
	c.done[key] = cp
	return cp, nil
}

func absPath(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		return a
	}
	return p
}

// cFiles lists the .c files under root (root itself, if it is one).
func cFiles(root string) ([]string, error) {
	st, err := os.Stat(root)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		return []string{root}, nil
	}
	var out []string
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && p != root && strings.HasPrefix(d.Name(), ".") {
			return filepath.SkipDir
		}
		if !d.IsDir() && strings.HasSuffix(p, ".c") {
			out = append(out, p)
		}
		return nil
	})
	sort.Strings(out)
	return out, err
}

// structRE matches a source that names a struct, as a word (struct S, or
// S alone for a typedef name): a cheap filter before compiling.
func structRE(s string) *regexp.Regexp {
	return regexp.MustCompile(`\b` + regexp.QuoteMeta(s) + `\b`)
}

func fileMatches(path string, re *regexp.Regexp) bool {
	b, err := os.ReadFile(path)
	return err == nil && re.Match(b)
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
		head := fmt.Sprintf("violated %s: %d of %d accesses to %s not under %s", rule.Name, len(v), len(r.Accesses), rule.Target(), rule.Lock)
		if r.Scanned > 0 {
			beyond := 0
			for _, a := range v {
				if a.Beyond {
					beyond++
				}
			}
			head += fmt.Sprintf(" (%d beyond the rule's files, %d more files scanned)", beyond, r.Scanned)
		}
		lines = append(lines, head)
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
			mark := ""
			if a.Beyond {
				mark = " [beyond]"
			}
			lines = append(lines, fmt.Sprintf("  %s %s %s:%d %s (held: %s)%s", a.Verdict, kind, a.File, a.Line, where, held, mark))
		}
		return "violated", lines
	default:
		head := fmt.Sprintf("held %s: %d accesses to %s, all under %s", rule.Name, len(r.Accesses), rule.Target(), rule.Lock)
		if r.Scanned > 0 {
			head += fmt.Sprintf(" (%d more files scanned)", r.Scanned)
		}
		return "held", []string{head}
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
		results, err := checkLockSpecs(filepath.Join(dir, pkg, file), tree, cflags, "")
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

// inferLockSpecs compiles each .c file under the paths given (through
// kbuild when tree is set) and reads lock disciplines off the code (#411):
// a field most paths reach holding a lock, and some write (or, with reads,
// some access) without it. The rules come out as a .locks file whose files
// are relative to outDir, so `lockdom -spec` checks them as written.
func inferLockSpecs(paths []string, tree string, cflags []string, opts llvmfe.InferOptions, outDir string) ([]llvmfe.Inference, int, []string, error) {
	dir, err := os.MkdirTemp("", "countersign-lockinfer-*")
	if err != nil {
		return nil, 0, nil, err
	}
	defer os.RemoveAll(dir)
	c := &accessCache{tree: tree, cflags: cflags, dir: dir, done: map[string]*compiled{}}
	var fas []*llvmfe.FileAccesses
	var failed []string
	seen := map[string]bool{}
	for _, p := range paths {
		srcs, err := cFiles(p)
		if err != nil {
			return nil, 0, nil, err
		}
		for _, src := range srcs {
			if k := realPath(absPath(src)); seen[k] {
				continue
			} else {
				seen[k] = true
			}
			name := src
			if rel, err := filepath.Rel(absPath(outDir), absPath(src)); err == nil {
				name = filepath.ToSlash(rel)
			}
			cp, err := c.get(src, name)
			if err != nil {
				return nil, 0, nil, err
			}
			if cp.err != nil {
				failed = append(failed, src+": "+firstLines(cp.err.Error(), 1))
				continue
			}
			fas = append(fas, cp.fa)
		}
	}
	return llvmfe.InferDisciplines(fas, opts), len(fas), failed, nil
}
