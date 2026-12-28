// Package pipeline composes the three modules into the steps the CLI and the
// agent both run: compile (M1), propose and hunt (M2), verify (M3).
package pipeline

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fooexec/countersign/internal/builtin"
	"github.com/fooexec/countersign/internal/constraint"
	"github.com/fooexec/countersign/internal/contract"
	"github.com/fooexec/countersign/internal/frontend/gossa"
	"github.com/fooexec/countersign/internal/fuzzimport"
	"github.com/fooexec/countersign/internal/geninst"
	"github.com/fooexec/countersign/internal/ir"
	"github.com/fooexec/countersign/internal/memgov"
	"github.com/fooexec/countersign/internal/poc"
	"github.com/fooexec/countersign/internal/repo"
	"github.com/fooexec/countersign/internal/ssaout"
)

// Env says where things are: Root is the default Go module directory,
// Module overrides it. The trusted Lean runtime is embedded in the binary.
type Env struct {
	// slots, when set, are the CPU slots every search and replay of the
	// run shares (#222): packages proceed side by side, and at most
	// cap(slots) properties are searched at once among all of them.
	slots  chan struct{}
	Root   string
	Module string
	// Deps models the dependency functions the compiled packages call
	// (see gossa.Options.Deps).
	Deps bool
	// Resume skips properties whose search is recorded in the workspace and
	// counterexamples that already have a verdict.
	Resume bool
	// FuzzSpecs reads the packages' Go fuzz targets as sequence specs
	// (internal/fuzzimport); their generated file joins Overlay.
	FuzzSpecs bool
	// Generics instantiates the packages' exported generic functions at
	// simple type arguments (internal/geninst); their wrappers' file joins
	// Overlay.
	Generics bool
	// instantiated: per package, the generic functions geninst wrapped.
	instantiated map[string][]string
	// Overlay adds files to the packages for compiling and replaying
	// (absolute path to contents), never written into them.
	Overlay map[string][]byte
	// Tests makes test functions targets (gossa.Options.Tests).
	Tests bool
	// Refine is how many rounds the refinement loop runs under Deps (#85):
	// after the replay stage, the dependency functions whose unmodelled
	// calls made a counterexample spurious or inconclusive are translated,
	// and their properties searched and replayed again. 0 turns it off.
	Refine int
	// Translate names dependency functions to translate whatever their
	// depth (gossa.Options.Translate); the refinement loop adds to it.
	Translate []string
	// Models is the directory of user models (gossa.Options.Models, #204).
	Models string
	// Quiet prints counts for the compile stage and the properties, and
	// in the hunt stage only the properties a counterexample was found
	// for (run's default; run -v prints every function and property).
	Quiet bool
	// Unexported also searches the no_panic and no_hang templates of
	// unexported functions and of methods of unexported types. Without it
	// they are skipped unless -run names them: what they find depends on
	// callers, and the exported functions that call them are searched
	// (#172).
	Unexported bool
	// SpecsOnly searches the packages' specs only, not the no_panic
	// templates: on a large package the templates otherwise take the
	// budget first.
	SpecsOnly bool
	// Run, when set, keeps the properties whose target function (or
	// method, as T.M) it matches, as go test -run selects tests.
	Run *regexp.Regexp
	// Changed, when set, is a git revision: a run searches first the
	// properties whose target reaches a function `git diff Changed` touches
	// (#45).
	Changed string
	// Subtest is the part of -run after the first slash (one level): test
	// targets run only the subtests it matches, in the model and in
	// replay (#48).
	Subtest string
	// RunBudget bounds the hunt stage of a run (#45): properties start in
	// order (huntOrder) until it is spent, and the ones not started are
	// listed. 0: no bound.
	RunBudget time.Duration
	// CompareOrder requires a static call-graph assessment of the supplied
	// canonical generated overlay before emitting a model. The field alone
	// does not activate a property; ConfigureCompareOrder additionally binds
	// source fingerprints and a dedicated persistent check workspace.
	CompareOrder   *builtin.Binding
	compareSources *builtin.SourceGraph
	compareRef     *contract.BuiltinRef
}

func (e Env) module() string {
	if e.Module != "" {
		return e.Module
	}
	return e.Root
}

// Compile runs M1 on one package and prints a summary to out.
func Compile(w contract.Workspace, env Env, pattern string, out io.Writer) (*contract.ModelReport, error) {
	all, err := CompileAll(w, env, out, pattern)
	if err != nil {
		return nil, err
	}
	// The dependencies -deps models come along; the pattern names one.
	var reports []*contract.ModelReport
	for _, r := range all {
		if !r.Dependency {
			reports = append(reports, r)
		}
	}
	if len(reports) != 1 {
		return nil, fmt.Errorf("pattern %s matched %d packages; expected exactly one", pattern, len(reports))
	}
	return reports[0], nil
}

// CompileLinked compiles the one package pattern names with the
// dependency functions it calls (-deps), and links them into a single
// model (ir.Link): the package's functions keep their ids, the
// dependencies' follow. A theorem about it is about the dependencies'
// models too, not havoc. Only the linked model is written.
func CompileLinked(w contract.Workspace, env Env, pattern string, out io.Writer) (*contract.ModelReport, error) {
	if err := refuseActiveCompile(w); err != nil {
		return nil, err
	}
	if env.compareSources != nil {
		return nil, fmt.Errorf("compare-order activation uses ordinary compilation, not proof linking")
	}
	if err := validateCompareOrderOverlay(env); err != nil {
		return nil, err
	}
	progs, modPath, err := gossa.TranslateAllOpts(env.module(), gossa.Options{Deps: true, Overlay: env.Overlay, Tests: env.Tests, Translate: env.Translate, Subtest: env.Subtest, Models: env.Models}, pattern)
	if err != nil {
		return nil, err
	}
	if err := assessCompareOrder(w, env, progs, out); err != nil {
		return nil, err
	}
	var main *ir.Prog
	deps := map[string]*ir.Prog{}
	for _, p := range progs {
		if p.Dependency {
			deps[p.Package] = p
		} else if main != nil {
			return nil, fmt.Errorf("pattern %s matched more than one package; expected exactly one", pattern)
		} else {
			main = p
		}
	}
	if main == nil {
		return nil, fmt.Errorf("pattern %s matched no package", pattern)
	}
	linked, err := ir.Link(main, deps, func(pkg string) string { return ssaout.RegistryKey(main.Frontend, pkg) })
	if err != nil {
		return nil, err
	}
	leanDir := repo.WorkspaceLeanDir(w.Root)
	core, err := repo.CoreDir(env.Root)
	if err != nil {
		return nil, err
	}
	if err := ssaout.EnsureProject(leanDir, core); err != nil {
		return nil, err
	}
	constraint.InvalidateDriver()
	report, err := ssaout.Emit(linked, leanDir, w, modPath)
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(out, "compiled %s with %d dependency packages linked -> %s\n", main.Package, len(deps), filepath.Join(w.Root, report.LeanFile))
	for i, f := range report.Funcs {
		if i >= len(main.Funcs) {
			break
		}
		fmt.Fprintf(out, "  %-12s %-9s %s\n", f.Name, f.Status, f.GoSig)
		for _, is := range f.Issues {
			fmt.Fprintf(out, "      - %s\n", is)
		}
	}
	return report, nil
}

// CompileAll runs M1 on every package matching the patterns (e.g. "./...")
// with a single load of the dependency graph.
func CompileAll(w contract.Workspace, env Env, out io.Writer, patterns ...string) ([]*contract.ModelReport, error) {
	if err := refuseActiveCompile(w); err != nil {
		return nil, err
	}
	if err := validateCompareOrderOverlay(env); err != nil {
		return nil, err
	}
	progs, modPath, err := gossa.TranslateAllOpts(env.module(), gossa.Options{Deps: env.Deps, Overlay: env.Overlay, Tests: env.Tests, Translate: env.Translate, Subtest: env.Subtest, Models: env.Models}, patterns...)
	if err != nil {
		return nil, err
	}
	if err := assessCompareOrder(w, env, progs, out); err != nil {
		return nil, err
	}
	var reports []*contract.ModelReport
	leanDir := repo.WorkspaceLeanDir(w.Root)
	core, err := repo.CoreDir(env.Root)
	if err != nil {
		return nil, err
	}
	if err := ssaout.EnsureProject(leanDir, core); err != nil {
		return nil, err
	}
	for _, prog := range progs {
		constraint.InvalidateDriver()
		report, err := ssaout.Emit(prog, leanDir, w, modPath)
		if err != nil {
			return nil, err
		}
		if env.Quiet {
			n := map[contract.ModelStatus]int{}
			for _, f := range report.Funcs {
				n[f.Status]++
			}
			fmt.Fprintf(out, "compiled %s: %d functions (%d complete, %d partial, %d rejected; -v lists them)\n",
				prog.Package, len(report.Funcs), n[contract.ModelComplete], n[contract.ModelPartial], n[contract.ModelRejected])
		}
		if !env.Quiet {
			fmt.Fprintf(out, "compiled %s -> %s\n", prog.Package, filepath.Join(w.Root, report.LeanFile))
		}
		for _, f := range report.Funcs {
			if env.Quiet {
				break
			}
			fmt.Fprintf(out, "  %-12s %-9s %s", f.Name, f.Status, f.GoSig)
			if f.SpecFor != "" {
				fmt.Fprintf(out, "  [spec for %s]", f.SpecFor)
			}
			fmt.Fprintln(out)
			for _, is := range f.Issues {
				fmt.Fprintf(out, "      - %s\n", is)
			}
		}
		if g := notInstantiated(prog.Generic, env.instantiated[report.Package]); len(g) > 0 {
			names := g
			if len(names) > 8 {
				names = append(names[:8:8], fmt.Sprintf("and %d more", len(g)-8))
			}
			fmt.Fprintf(out, "  %d generic functions and types not searched (methods of generic types, unexported functions, and functions whose constraints no simple type satisfies: a spec, or a test with -tests, that instantiates them gives them a model): %s\n", len(g), strings.Join(names, ", "))
		}
		reports = append(reports, report)
	}
	if env.compareSources != nil {
		ref, err := builtin.WriteSnapshot(w, env.module(), env.CompareOrder, env.compareSources, reports)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(out, "compiled builtin snapshot: %s (explicit ordering/purity/totality assumptions; not a passed check)\n", ref.SnapshotSHA256)
	}
	return reports, nil
}

// ModelsDir is the user-models directory a run uses (#204): dir when
// given, else the module's .countersign/models when it exists.
func (env Env) ModelsDir(dir string) string {
	if dir != "" {
		return dir
	}
	d := filepath.Join(env.module(), gossa.UserModelsDir)
	if fi, err := os.Stat(d); err == nil && fi.IsDir() {
		return d
	}
	return ""
}

// Propose runs M2's property templates and prints them.
func Propose(w contract.Workspace, report *contract.ModelReport, out io.Writer) ([]*contract.Property, error) {
	props, active, err := activeProperties(w, report)
	if err == nil && !active {
		props, err = constraint.Propose(w, report)
	}
	if err != nil {
		return nil, err
	}
	for _, p := range props {
		fmt.Fprintf(out, "  %-28s %-14s %s\n", p.ID, p.Kind, p.NL)
	}
	return props, nil
}

// Hunt runs the engines on one property and prints the outcome.
func Hunt(w contract.Workspace, env Env, p *contract.Property, opts constraint.SearchOptions, out io.Writer) (*contract.Counterexample, error) {
	if err := validateBuiltinHunt(w, env, p); err != nil {
		return nil, err
	}
	if env.Resume {
		if r := w.HuntRecord(p.ID); r != nil {
			if p.Builtin != nil && r.BuiltinSnapshotSHA256 != p.Builtin.SnapshotSHA256 {
				return nil, fmt.Errorf("builtin: cached hunt belongs to another compiled snapshot")
			}
			fmt.Fprintf(out, "  %-28s (resumed) %s\n", p.ID, r.Summary)
			if r.Counterexample == "" {
				return nil, nil
			}
			return w.Counterexample(r.Counterexample)
		}
	}
	memgov.SetLimit(opts.MemLimitMB)
	cx, summary, err := constraint.Hunt(w, env.Root, p, opts)
	if err != nil {
		return nil, fmt.Errorf("hunt %s: %w", p.ID, err)
	}
	if cx == nil && constraint.StoppedForMemory(summary) {
		// Not recorded: -resume searches it again (#45).
		fmt.Fprintf(out, "  %-28s %s\n", p.ID, summary)
		return nil, ErrStoppedForMemory
	}
	rec := &contract.HuntRecord{Property: p.ID, Summary: summary}
	if p.Builtin != nil {
		rec.BuiltinSnapshotSHA256 = p.Builtin.SnapshotSHA256
	}
	if cx != nil {
		rec.Counterexample = cx.ID
	}
	if err := w.WriteHuntRecord(rec); err != nil {
		return nil, err
	}
	if cx == nil {
		if !env.Quiet {
			fmt.Fprintf(out, "  %-28s %s\n", p.ID, summary)
		}
		return nil, nil
	}
	fmt.Fprintf(out, "  %-28s %s -> %s\n", p.ID, summary, cx.ID)
	fmt.Fprintf(out, "      inputs %v", cx.Inputs)
	if len(cx.Memory) > 0 {
		fmt.Fprintf(out, " memory %v", cx.Memory)
	}
	if cx.ModelOutput != nil {
		fmt.Fprintf(out, " model %s %s %s", cx.ModelOutput.Res, cx.ModelOutput.Value, cx.ModelOutput.Panic)
	}
	fmt.Fprintln(out)
	for _, pr := range cx.Probes {
		fmt.Fprintf(out, "      probe %s = %s\n", pr.Label, pr.Value)
	}
	return cx, nil
}

// ErrStoppedForMemory is Hunt's error for a property whose search the
// memory governor stopped (#45): it is reported in the property's line and
// not recorded, so -resume searches it again.
var ErrStoppedForMemory = errors.New("search stopped: out of memory")

// HuntAll runs Hunt on every property, opts.Jobs at a time, printing each
// property's lines together in the order given.
func HuntAll(w contract.Workspace, env Env, props []*contract.Property, opts constraint.SearchOptions, out io.Writer) ([]*contract.Counterexample, error) {
	jobs := opts.Jobs
	if jobs <= 0 {
		jobs = runtime.NumCPU()
	}
	type result struct {
		cx  *contract.Counterexample
		err error
		log bytes.Buffer
	}
	if len(props) > 0 && !env.Resume {
		// The search executable is linked against every model in the
		// workspace once; built here, its time is not charged to the
		// first search (#222). Packages in flight wait for the one build.
		t0 := time.Now()
		built, err := constraint.BuildDriver(w, env.Root)
		if err != nil {
			return nil, err
		}
		if d := time.Since(t0); built && d > time.Second {
			fmt.Fprintf(out, "  lean build of the search executable: %.1fs\n", d.Seconds())
		}
	}
	results := make([]result, len(props))
	took := make([]time.Duration, len(props))
	skipped := make([]bool, len(props))
	start := time.Now()
	queue := make(chan int, len(props))
	var changed map[string][]lineRange
	if env.Changed != "" {
		c, err := changedLines(env.module(), env.Changed)
		if err != nil {
			return nil, fmt.Errorf("-changed %s: %w", env.Changed, err)
		}
		changed = c
	}
	order, n := huntOrder(w, props, changed)
	if changed != nil {
		fmt.Fprintf(out, "  changed since %s: %d of %d properties reach a function the diff touches, searched first\n", env.Changed, n, len(props))
	}
	for _, i := range order {
		queue <- i
	}
	close(queue)
	var wg sync.WaitGroup
	for range min(jobs, len(props)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range queue {
				if env.RunBudget > 0 && time.Since(start) >= env.RunBudget {
					skipped[i] = true
					continue
				}
				if env.slots != nil {
					env.slots <- struct{}{}
				}
				t0 := time.Now()
				results[i].cx, results[i].err = Hunt(w, env, props[i], opts, &results[i].log)
				took[i] = time.Since(t0)
				if env.slots != nil {
					<-env.slots
				}
			}
		}()
	}
	wg.Wait()
	var notSearched, stopped []string
	for i, sk := range skipped {
		if sk {
			notSearched = append(notSearched, props[i].ID)
		}
		if errors.Is(results[i].err, ErrStoppedForMemory) {
			results[i].err = nil
			stopped = append(stopped, props[i].ID)
		}
	}
	if len(notSearched) > 0 {
		fmt.Fprintf(out, "  not searched: %d of %d properties, the run budget of %s spent (-resume searches them):\n", len(notSearched), len(props), env.RunBudget)
		for k, id := range notSearched {
			if k == 10 {
				fmt.Fprintf(out, "    ... and %d more\n", len(notSearched)-10)
				break
			}
			fmt.Fprintf(out, "    %s\n", id)
		}
	}
	if len(stopped) > 0 {
		fmt.Fprintf(out, "  stopped for memory: %d of %d properties, their searches over the run's limit of %s (fewer -jobs or a higher -mem-limit; -resume searches them again):\n", len(stopped), len(props), memgov.MB(memgov.Limit()))
		for k, id := range stopped {
			if k == 10 {
				fmt.Fprintf(out, "    ... and %d more\n", len(stopped)-10)
				break
			}
			fmt.Fprintf(out, "    %s\n", id)
		}
	}
	var cxs []*contract.Counterexample
	defer func() {
		// Where the search's time went (#222): its wall time and the
		// slowest properties, which decide it when there are few.
		if len(props) < 2 {
			return
		}
		idx := make([]int, len(props))
		for i := range idx {
			idx[i] = i
		}
		sort.SliceStable(idx, func(a, b int) bool { return took[idx[a]] > took[idx[b]] })
		var slow []string
		for _, i := range idx[:min(3, len(idx))] {
			slow = append(slow, fmt.Sprintf("%s %.1fs", props[i].ID, took[i].Seconds()))
		}
		fmt.Fprintf(out, "  search: %.1fs for %d properties on %d workers; slowest: %s\n", time.Since(start).Seconds(), len(props), min(jobs, len(props)), strings.Join(slow, ", "))
	}()
	for i := range results {
		io.Copy(out, &results[i].log)
		if results[i].err != nil {
			return cxs, results[i].err
		}
		if results[i].cx != nil {
			cxs = append(cxs, results[i].cx)
		}
	}
	return cxs, nil
}

// huntOrder is the order a run searches its properties in (#45): with
// changed lines (-changed), those whose target reaches a function they
// touch first, with how many there are; within that, specs (the agent's
// and the project's own) before any template, so a handful of specs is not
// searched behind hundreds of no_panic templates (#365, #361); within each
// group, those whose target synchronises (goroutines, channels, locks)
// first, then test functions, then the other templates; else the order given.
func huntOrder(w contract.Workspace, props []*contract.Property, changed map[string][]lineRange) ([]int, int) {
	reports := map[string]*contract.ModelReport{}
	touched := map[string]map[string]bool{}
	nTouched := 0
	rank := make([]int, len(props))
	for i, p := range props {
		kind := 2
		switch p.Kind {
		case contract.KindNoPanic, contract.KindNoHang:
		default:
			kind = 0
		}
		sync, change := 1, 1
		if t, err := w.Target(p.Target); err == nil {
			if kind == 2 && strings.HasPrefix(t.Func, "Test") && !strings.Contains(t.Func, ".") {
				kind = 1
			}
			key := p.Frontend + " " + t.Package
			r, ok := reports[key]
			if !ok {
				r, _ = w.ModelReport(p.Frontend, t.Package)
				reports[key] = r
			}
			if r != nil {
				for _, f := range r.Funcs {
					if f.Name == t.Func && f.Sync {
						sync = 0
						break
					}
				}
				if changed != nil {
					tf, ok := touched[key]
					if !ok {
						tf = touchedFuncs(r, changed)
						touched[key] = tf
					}
					if tf[t.Func] {
						change = 0
					}
				}
			}
		}
		spec := 1
		if kind == 0 {
			spec = 0
		}
		rank[i] = change*12 + spec*6 + sync*3 + kind
		if change == 0 {
			nTouched++
		}
	}
	order := make([]int, len(props))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return rank[order[a]] < rank[order[b]] })
	return order, nTouched
}

// Verify runs M3 on one counterexample and prints the verdict.
func Verify(w contract.Workspace, env Env, id string, out io.Writer) (*contract.Verdict, error) {
	vs, err := VerifyAll(w, env, []string{id}, out)
	if err != nil {
		return nil, err
	}
	return vs[0], nil
}

// VerifyAll runs M3 on several counterexamples (one go test per package).
func VerifyAll(w contract.Workspace, env Env, ids []string, out io.Writer) ([]*contract.Verdict, error) {
	var done []*contract.Verdict
	if env.Resume {
		var todo []string
		for _, id := range ids {
			if v := w.Verdict(id); v != nil {
				cx, err := w.Counterexample(id)
				if err != nil {
					return nil, err
				}
				p, err := w.Property(cx.Property)
				if err != nil {
					return nil, err
				}
				t, err := w.Target(p.Target)
				if err != nil {
					return nil, err
				}
				if builtin.IsGeneratedProperty(p, t) {
					if err := builtin.ValidateCachedVerdict(w, env.module(), cx, p, v); err != nil {
						return nil, err
					}
				}
				done = append(done, v)
			} else {
				todo = append(todo, id)
			}
		}
		ids = todo
	}
	var vs []*contract.Verdict
	if len(ids) > 0 {
		var err error
		vs, err = poc.VerifyAll(w, env.module(), ids, env.Overlay)
		if err != nil {
			return nil, fmt.Errorf("poc: %w", err)
		}
	}
	vs = append(done, vs...)
	for _, v := range vs {
		printVerdict(v, out)
	}
	return vs, nil
}

func printVerdict(v *contract.Verdict, out io.Writer) {
	id := v.Counterexample
	fmt.Fprintf(out, "  %-28s %-12s", id, v.Status)
	if v.Observed != nil {
		fmt.Fprintf(out, " real: %v", v.Observed)
	}
	if v.Diagnosis != nil {
		fmt.Fprintf(out, " (%s)", v.Diagnosis.Reason)
	}
	fmt.Fprintln(out)
	if v.Status == contract.VerdictSpurious && v.Diagnosis != nil {
		for _, n := range v.Diagnosis.Notes {
			fmt.Fprintf(out, "      %s\n", n)
		}
	}
	if v.Status == contract.VerdictConfirmed {
		if v.Evidence.PanicSite != "" {
			fmt.Fprintf(out, "      at %s\n", v.Evidence.PanicSite)
		}
		if v.Rank != nil {
			fmt.Fprintf(out, "      rank %d: %s\n", v.Rank.Tier, v.Rank.Reason)
			for _, s := range v.Rank.Sites {
				fmt.Fprintf(out, "        %s\n", s)
			}
		}
		fmt.Fprintf(out, "      PoC: %s\n", v.PocDir)
	}
	for _, pr := range v.Probes {
		fmt.Fprintf(out, "      real probe %s = %s\n", pr.Label, pr.Value)
	}
}

// Result is what one full pass over a package produced.
type Result struct {
	Report     *contract.ModelReport
	Properties []*contract.Property
	Verdicts   []*contract.Verdict
}

// Run executes all three modules on one package.
func Run(w contract.Workspace, env Env, pattern string, opts constraint.SearchOptions, out io.Writer) (*Result, error) {
	results, err := RunAll(w, env, opts, out, pattern)
	if err != nil {
		return nil, err
	}
	if len(results) != 1 {
		return nil, fmt.Errorf("pattern %s matched %d packages; expected exactly one", pattern, len(results))
	}
	return results[0], nil
}

// RunAll executes all three modules on every package matching the patterns
// with a single load of the module, skipping packages with nothing modelled.
func RunAll(w contract.Workspace, env Env, opts constraint.SearchOptions, out io.Writer, patterns ...string) ([]*Result, error) {
	if env.FuzzSpecs {
		overlay, skipped, err := fuzzimport.Specs(env.module(), patterns...)
		if err != nil {
			return nil, err
		}
		if len(overlay) > 0 || len(skipped) > 0 {
			fmt.Fprintln(out, "== fuzz targets as specs")
		}
		for path, src := range overlay {
			fmt.Fprintf(out, "  %s: %d specs\n", filepath.Dir(path), strings.Count(string(src), "countersign:sequence"))
		}
		for _, s := range skipped {
			fmt.Fprintf(out, "  %s.%s not read: %s\n", s.Package, s.Fuzz, s.Reason)
		}
		env.Overlay = maps.Clone(env.Overlay)
		if env.Overlay == nil {
			env.Overlay = map[string][]byte{}
		}
		maps.Copy(env.Overlay, overlay)
	}
	if env.Generics {
		overlay, done, err := geninst.Wrappers(env.module(), patterns...)
		if err != nil {
			return nil, err
		}
		if len(done) > 0 {
			fmt.Fprintln(out, "== generic functions at simple type arguments")
			var pkgs []string
			for p := range done {
				pkgs = append(pkgs, p)
			}
			sort.Strings(pkgs)
			for _, p := range pkgs {
				fmt.Fprintf(out, "  %s: %d\n", p, len(done[p]))
			}
		}
		env.instantiated = done
		env.Overlay = maps.Clone(env.Overlay)
		if env.Overlay == nil {
			env.Overlay = map[string][]byte{}
		}
		maps.Copy(env.Overlay, overlay)
	}
	fmt.Fprintln(out, "== Compile stage")
	var reports []*contract.ModelReport
	var err error
	if env.compareRef != nil {
		s, loadErr := builtin.LoadSnapshot(w, env.compareRef)
		if loadErr != nil {
			return nil, loadErr
		}
		r, loadErr := w.ModelReport("gossa", s.Binding.Package)
		if loadErr != nil {
			return nil, loadErr
		}
		reports = []*contract.ModelReport{r}
		fmt.Fprintln(out, "  resumed immutable compiled builtin snapshot")
	} else {
		reports, err = CompileAll(w, env, out, patterns...)
	}
	if err != nil {
		return nil, err
	}
	var targets []*contract.ModelReport
	for _, report := range reports {
		if report.Dependency {
			// Modelled for its callers (-deps); not a target of the run.
			continue
		}
		modelled := false
		for _, f := range report.Funcs {
			if f.Status != contract.ModelRejected {
				modelled = true
			}
		}
		if modelled {
			targets = append(targets, report)
		}
	}
	// The packages proceed side by side (#222): one package's last long
	// searches and its replay no longer leave the other CPUs idle. Every
	// search takes one of the run's CPU slots, so at most -jobs properties
	// run at once among all packages; a few packages are in flight, and
	// each one's output is printed whole, in the packages' order.
	jobs := opts.Jobs
	if jobs <= 0 {
		jobs = runtime.NumCPU()
	}
	if len(targets) > 1 && env.slots == nil {
		env.slots = make(chan struct{}, jobs)
	}
	type pkgRun struct {
		log  bytes.Buffer
		res  *Result
		err  error
		done chan struct{}
	}
	runs := make([]*pkgRun, len(targets))
	inFlight := make(chan struct{}, max(1, min(jobs, 4)))
	for i := range targets {
		runs[i] = &pkgRun{done: make(chan struct{})}
	}
	go func() {
		for i, report := range targets {
			inFlight <- struct{}{}
			go func(r *pkgRun, report *contract.ModelReport) {
				defer func() { <-inFlight; close(r.done) }()
				fmt.Fprintf(&r.log, "######## %s\n", report.Package)
				r.res, r.err = runReport(w, env, report, opts, &r.log)
			}(runs[i], report)
		}
	}()
	var results []*Result
	var failed []string
	for i, r := range runs {
		<-r.done
		io.Copy(out, &r.log)
		if r.err != nil {
			// One package's trouble (a Lean build failure, a harness that does
			// not compile) must not end a sweep, but the sweep reports it.
			fmt.Fprintf(out, "  error: %v\n", r.err)
			failed = append(failed, targets[i].Package)
			continue
		}
		results = append(results, r.res)
	}
	if env.Deps && env.Refine > 0 && len(results) > 0 {
		if err := refine(w, env, opts, out, results, patterns); err != nil {
			fmt.Fprintf(out, "  error: refinement: %v\n", err)
		}
	}
	if len(failed) > 0 {
		return results, fmt.Errorf("%d of %d packages failed: %s", len(failed), len(failed)+len(results), strings.Join(failed, ", "))
	}
	return results, nil
}

// refine is the refinement loop (#85). A spurious or inconclusive verdict
// whose counterexample read the result of a dependency function the model
// left unmodelled (past -deps' depth or limit) names that function; each
// round translates the new ones, recompiles, and searches and replays
// those properties again. A counterexample the refined model no longer has
// is dropped. The loop stops when no verdict names a function not yet
// translated, or after env.Refine rounds; the verdicts in results are
// updated in place.
func refine(w contract.Workspace, env Env, opts constraint.SearchOptions, out io.Writer, results []*Result, patterns []string) error {
	env.Resume = false
	for round := 1; round <= env.Refine; round++ {
		var add []string
		retry := map[string]*contract.Property{}
		for _, res := range results {
			for _, v := range res.Verdicts {
				if v.Status != contract.VerdictSpurious && v.Status != contract.VerdictInconclusive {
					continue
				}
				cx, err := w.Counterexample(v.Counterexample)
				if err != nil {
					return err
				}
				var fresh []string
				for _, c := range poc.RefinableCalls(w, cx) {
					if !slices.Contains(env.Translate, c) && !slices.Contains(add, c) {
						fresh = append(fresh, c)
					}
				}
				if len(fresh) == 0 {
					continue
				}
				add = append(add, fresh...)
				p, err := w.Property(cx.Property)
				if err != nil {
					return err
				}
				retry[p.ID] = p
			}
		}
		if len(add) == 0 {
			return nil
		}
		fmt.Fprintf(out, "== Refinement round %d: translating %s\n", round, strings.Join(add, ", "))
		env.Translate = append(env.Translate, add...)
		if _, err := CompileAll(w, env, io.Discard, patterns...); err != nil {
			return err
		}
		var props []*contract.Property
		for _, id := range slices.Sorted(maps.Keys(retry)) {
			props = append(props, retry[id])
		}
		// The old counterexamples go: a property the refined model holds
		// keeps none, and one it still refutes gets a new one.
		for _, res := range results {
			kept := res.Verdicts[:0]
			for _, v := range res.Verdicts {
				if cx, err := w.Counterexample(v.Counterexample); err == nil && retry[cx.Property] != nil {
					if err := w.RemoveCounterexample(v.Counterexample); err != nil {
						return err
					}
					continue
				}
				kept = append(kept, v)
			}
			res.Verdicts = kept
		}
		cxs, err := HuntAll(w, env, props, opts, out)
		if err != nil {
			return err
		}
		if len(cxs) == 0 {
			continue
		}
		var ids []string
		for _, cx := range cxs {
			ids = append(ids, cx.ID)
		}
		vs, err := VerifyAll(w, env, ids, out)
		if err != nil {
			return err
		}
		// Each new verdict joins its package's result.
		for _, v := range vs {
			cx, err := w.Counterexample(v.Counterexample)
			if err != nil {
				return err
			}
			p := retry[cx.Property]
			t, err := w.Target(p.Target)
			if err != nil {
				return err
			}
			for _, res := range results {
				if res.Report.Package == t.Package {
					res.Verdicts = append(res.Verdicts, v)
				}
			}
		}
	}
	return nil
}

func runReport(w contract.Workspace, env Env, report *contract.ModelReport, opts constraint.SearchOptions, out io.Writer) (*Result, error) {
	fmt.Fprintln(out, "== Spec & search stage: properties")
	propOut := out
	if env.Quiet {
		propOut = io.Discard
	}
	props, err := Propose(w, report, propOut)
	if err != nil {
		return nil, err
	}
	if env.SpecsOnly {
		props = specsOnly(props)
	}
	if env.Run != nil {
		props = matchingTargets(w, props, env.Run)
	} else if !env.Unexported {
		var skipped int
		props, skipped = apiTemplates(w, props)
		if skipped > 0 {
			fmt.Fprintf(out, "  %s of unexported functions not searched (-unexported searches them)\n", plural(skipped, "template property"))
		}
	} else {
		var skipped int
		props, skipped = handleTemplates(w, props)
		if skipped > 0 {
			fmt.Fprintf(out, "  %s of unexported functions not searched: an input holds a pointer to another package's struct (not the standard library's) that the test cannot fill in (#230)\n", plural(skipped, "template property"))
		}
	}
	if env.Subtest != "" {
		// The model runs only the selected subtests (#48); replay must too.
		for _, p := range props {
			if t, err := w.Target(p.Target); err == nil && isTestName(t.Func) {
				p.Subtest = env.Subtest
				if err := w.WriteProperty(p); err != nil {
					return nil, err
				}
			}
		}
	}
	if env.Quiet {
		fmt.Fprintf(out, "  %s to search (-v lists them)\n", plural(len(props), "property"))
	}
	fmt.Fprintln(out, "== Spec & search stage: hunt")
	cxs, err := HuntAll(w, env, props, opts, out)
	if err != nil {
		return nil, err
	}
	fmt.Fprintln(out, "== Replay stage: generate PoC and verify")
	res := &Result{Report: report, Properties: props}
	if len(cxs) == 0 {
		fmt.Fprintln(out, "  nothing to verify")
		return res, nil
	}
	var ids []string
	for _, cx := range cxs {
		ids = append(ids, cx.ID)
	}
	if env.slots != nil {
		// The replay's go test build and runs take one of the CPU slots.
		env.slots <- struct{}{}
	}
	vs, err := VerifyAll(w, env, ids, out)
	if env.slots != nil {
		<-env.slots
	}
	if err != nil {
		return nil, err
	}
	res.Verdicts = vs
	return res, nil
}

// specsOnly drops the spec-free templates (no_panic, no_hang). It goes by
// kind: properties derived from specs also carry Source "template".
func specsOnly(props []*contract.Property) []*contract.Property {
	var out []*contract.Property
	for _, p := range props {
		if p.Kind != contract.KindNoPanic && p.Kind != contract.KindNoHang {
			out = append(out, p)
		}
	}
	return out
}

// matchingTargets keeps the properties whose target's function matches re.
// isTestName says whether a target function is a test: TestX, or a
// suite's method T.TestX.
func isTestName(fn string) bool {
	_, m, ok := strings.Cut(fn, ".")
	if !ok {
		m = fn
	}
	return strings.HasPrefix(m, "Test")
}

func matchingTargets(w contract.Workspace, props []*contract.Property, re *regexp.Regexp) []*contract.Property {
	var out []*contract.Property
	for _, p := range props {
		if t, err := w.Target(p.Target); err == nil && re.MatchString(t.Func) {
			out = append(out, p)
		}
	}
	return out
}

// apiTemplates drops the template properties (no_panic, no_hang) of
// functions outside the package's API, and returns how many it dropped.
// Specs, sequences and tests are kept.
func apiTemplates(w contract.Workspace, props []*contract.Property) ([]*contract.Property, int) {
	var out []*contract.Property
	skipped := 0
	for _, p := range props {
		if p.Source == "template" && (p.Kind == contract.KindNoPanic || p.Kind == contract.KindNoHang) {
			if t, err := w.Target(p.Target); err == nil && !poc.APIFunc(t.Func) {
				skipped++
				continue
			}
		}
		out = append(out, p)
	}
	return out, skipped
}

// handleTemplates drops the template properties of unexported functions
// (searched under -unexported) whose inputs hold a pointer to an opaque
// struct of another package, at any depth. The test passes a pointer to
// its zero value, which no caller does: on grpc-go such a property was
// inconclusive or spurious in 353 of 433 cases, and the confirmed rest
// ranked tier 2 or below (#230). The API's templates are kept.
func handleTemplates(w contract.Workspace, props []*contract.Property) ([]*contract.Property, int) {
	var out []*contract.Property
	skipped := 0
	for _, p := range props {
		if p.Source == "template" && (p.Kind == contract.KindNoPanic || p.Kind == contract.KindNoHang) {
			if t, err := w.Target(p.Target); err == nil && !poc.APIFunc(t.Func) {
				if abi, err := w.ABI(t, "gossa"); err == nil && opaqueHandle(abi) {
					skipped++
					continue
				}
			}
		}
		out = append(out, p)
	}
	return out, skipped
}

// opaqueHandle reports whether an input of abi holds, at any depth, a
// pointer to an opaque non-nil-zero value of a package outside the
// standard library (another package's struct the test can only pass as
// new(T)).
func opaqueHandle(abi *contract.ABI) bool {
	types := map[string]*contract.ABIType{}
	for i := range abi.Types {
		types[abi.Types[i].GoType] = &abi.Types[i]
	}
	seen := map[string]bool{}
	var walk func(p *contract.ABIParam) bool
	walk = func(p *contract.ABIParam) bool {
		if p == nil {
			return false
		}
		if p.Kind == contract.ABIPtr && p.Pointee != nil && p.Pointee.Kind == contract.ABIOpaque && p.Pointee.Zero != "nil" {
			pkg := p.Pointee.TypePkg
			if pkg == "" {
				pkg = p.TypePkg
			}
			// The standard library's zero values are often ready to use
			// (bytes.Buffer, sync.Mutex), and a *regexp.Regexp the test
			// cannot build is a nil the replay judges on its own.
			if !stdPackage(pkg) {
				return true
			}
		}
		if p.TypeRef != "" && !seen[p.TypeRef] {
			seen[p.TypeRef] = true
			if t := types[p.TypeRef]; t != nil {
				for i := range t.Fields {
					if walk(&t.Fields[i]) {
						return true
					}
				}
			}
		}
		for i := range p.Fields {
			if walk(&p.Fields[i]) {
				return true
			}
		}
		return walk(p.Pointee) || walk(p.ElemParam)
	}
	for i := range abi.Params {
		if walk(&abi.Params[i]) {
			return true
		}
	}
	return false
}

// stdPackage says whether an import path is the standard library's (its
// first element has no dot).
func stdPackage(path string) bool {
	first, _, _ := strings.Cut(path, "/")
	return path != "" && !strings.Contains(first, ".")
}

// notInstantiated is generic, without the names geninst wrapped.
func notInstantiated(generic, wrapped []string) []string {
	var out []string
	for _, g := range generic {
		if !slices.Contains(wrapped, g) {
			out = append(out, g)
		}
	}
	return out
}
