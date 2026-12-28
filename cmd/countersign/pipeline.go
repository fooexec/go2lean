package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/fooexec/countersign/internal/constraint"
	"github.com/fooexec/countersign/internal/contract"
	"github.com/fooexec/countersign/internal/pipeline"
	"github.com/fooexec/countersign/internal/poc"
)

// engineOptions defers reading the -engine flag until after Parse.
type engineOptions struct {
	*constraint.SearchOptions
	engine *string
}

func (e *engineOptions) get() constraint.SearchOptions {
	e.Engine = constraint.Engine(*e.engine)
	o := *e.SearchOptions
	if o.BudgetSeconds == 0 {
		o.BudgetSeconds = -1 // -budget 0: unlimited (0 in SearchOptions is the default)
	}
	return o
}

// searchFlags declares the search options; budget is the default -budget:
// short for sweeps over many properties, longer where there are few.
func searchFlags(fs *flag.FlagSet, budget int) *engineOptions {
	o := &constraint.SearchOptions{}
	engine := fs.String("engine", "all", "engine: random, exhaustive or all")
	fs.IntVar(&o.Seed, "seed", 42, "random seed")
	fs.IntVar(&o.Trials, "trials", 2000, "random trials per property")
	fs.IntVar(&o.Fuel, "fuel", 1000, "interpreter fuel (block entries + calls) to start from; raised up to 256x when a quarter of the random trials run out")
	fs.IntVar(&o.MaxLen, "maxlen", 8, "maximum generated slice length")
	fs.IntVar(&o.ExhaustLen, "exhaust-len", 3, "maximum slice length in the exhaustive engine")
	fs.IntVar(&o.ExhaustLimit, "exhaust-limit", 300000, "maximum domain size the exhaustive engine attempts")
	fs.BoolVar(&o.NilInputs, "nil-inputs", false, "let top-level pointer arguments and receivers be nil")
	fs.IntVar(&o.Jobs, "jobs", 0, "properties searched in parallel (default: number of CPUs)")
	fs.IntVar(&o.BudgetSeconds, "budget", budget, "seconds each engine may spend on one property (0: unlimited)")
	fs.BoolVar(&o.Prove, "prove", true, "after an exhaustive pass on integer and bool parameters, try a Lean proof for every input")
	fs.BoolVar(&o.Mutate, "mutate", true, "for a spec that held, check that mutants of the code under test (a branch negated, a comparison or +/- swapped) fail it")
	fs.IntVar(&o.MaxMutants, "max-mutants", 24, "mutants tried per spec")
	fs.IntVar(&o.MemLimitMB, "mem-limit", 0, "megabytes the parallel searches may use together; over it the largest is stopped and its property reported as out of memory (0: 4/5 of the container's memory; negative: no limit)")
	return &engineOptions{o, engine}
}

func cmdProps(args []string) error {
	fs := flag.NewFlagSet("props", flag.ExitOnError)
	ws := workspaceFlag(fs)
	frontend := fs.String("frontend", "gossa", "frontend whose model report to use")
	pkg := fs.String("package", "", "import path of the compiled package")
	fs.Parse(args)
	if *pkg == "" {
		return fmt.Errorf("props: -package is required")
	}
	w, _, err := openWorkspace(ws)
	if err != nil {
		return err
	}
	report, err := w.ModelReport(*frontend, *pkg)
	if err != nil {
		return err
	}
	_, err = pipeline.Propose(w, report, os.Stdout)
	return err
}

func cmdHunt(args []string) error {
	fs := flag.NewFlagSet("hunt", flag.ExitOnError)
	ws := workspaceFlag(fs)
	id := fs.String("property", "", "property id (default: all)")
	opts := searchFlags(fs, 10)
	fs.Parse(args)
	w, env, err := openWorkspace(ws)
	if err != nil {
		return err
	}
	props, err := selectProps(w, *id)
	if err != nil {
		return err
	}
	_, err = pipeline.HuntAll(w, env, props, opts.get(), os.Stdout)
	return err
}

func selectProps(w contract.Workspace, id string) ([]*contract.Property, error) {
	if id != "" {
		p, err := w.Property(id)
		return []*contract.Property{p}, err
	}
	return w.Properties()
}

func cmdPoc(args []string) error {
	fs := flag.NewFlagSet("poc", flag.ExitOnError)
	ws := workspaceFlag(fs)
	id := fs.String("counterexample", "", "counterexample id (more ids may follow as arguments)")
	fs.Parse(args)
	ids := fs.Args()
	if *id != "" {
		ids = append([]string{*id}, ids...)
	}
	if len(ids) == 0 {
		return fmt.Errorf("poc: at least one counterexample id is required")
	}
	w, env, err := openWorkspace(ws)
	if err != nil {
		return err
	}
	_, err = pipeline.VerifyAll(w, env, ids, os.Stdout)
	return err
}

func cmdRank(args []string) error {
	fs := flag.NewFlagSet("rank", flag.ExitOnError)
	ws := workspaceFlag(fs)
	fs.Parse(args)
	w, env, err := openWorkspace(ws)
	if err != nil {
		return err
	}
	root := env.Module
	if root == "" {
		root = env.Root
	}
	vs, err := poc.RankAll(w, root)
	if err != nil {
		return err
	}
	count := map[int]int{}
	for _, v := range vs {
		count[v.Rank.Tier]++
		fmt.Printf("%d  %s\n   %s\n", v.Rank.Tier, v.Counterexample, v.Rank.Reason)
		for _, s := range v.Rank.Sites {
			fmt.Printf("     %s\n", s)
		}
	}
	fmt.Printf("\n%d confirmed: tier 1 %d, tier 2 %d, tier 3 %d, tier 4 %d\n", len(vs), count[1], count[2], count[3], count[4])
	return nil
}

func cmdRun(args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	ws := workspaceFlag(fs)
	opts := searchFlags(fs, 10)
	deps := fs.Bool("deps", true, "also model the functions of dependency packages the compiled packages call, and the standard-library code the model translates from source (-deps=false: only the compiled packages; dependency calls are havoc)")
	resume := fs.Bool("resume", false, "skip properties already searched and counterexamples already verified in the workspace")
	fuzzSpecs := fs.Bool("fuzz-specs", true, "read the packages' Go fuzz targets (FuzzXxx) as specs")
	generics := fs.Bool("generics", true, "search the packages' exported generic functions at simple type arguments (int, string, float64, bool: the first their constraints accept)")
	tests := fs.Bool("tests", false, "make the packages' test functions (TestXxx(t *testing.T)) targets")
	models := fs.String("models", "", "a directory of user models: Go functions marked //countersign:model pkg/path.Func (or pkg/path.(*T).Method) that the model uses in place of the functions they name (default: the module's .countersign/models, if any)")
	verbose := fs.Bool("v", false, "list every compiled function, every property, and every property's search, not only counts and what was found")
	unexported := fs.Bool("unexported", false, "also search the no_panic and no_hang properties of unexported functions and of methods of unexported types (without it, only those -run names)")
	specsOnly := fs.Bool("specs-only", false, "search the packages' specs only, not the no_panic and no_hang templates")
	runBudget := fs.Int("run-budget", 0, "seconds the hunt stage may take in all: properties start in order (synchronising targets, specs, tests first) until it is spent, and the rest are listed (0: unlimited)")
	changed := fs.String("changed", "", "a git revision: search first the properties whose target reaches a function `git diff REV` touches (the working tree against REV, untracked files included)")
	runRe := fs.String("run", "", "search only the properties of target functions matching this regexp (as go test -run; methods as T.M; TestX/sub also selects TestX's subtests matching sub, one level)")
	compareOrder := fs.String("compare-order", "", "explicitly select a pure, deterministic, total func(string,string) int ordering comparator (experimental; one package)")
	refineRounds := fs.Int("refine", 2, "with -deps, rounds of the refinement loop: translate the dependency functions whose unmodelled calls made a counterexample spurious or inconclusive, then search and replay again (0: off)")
	fs.Parse(args)
	if fs.NArg() < 1 {
		return fmt.Errorf("run: at least one package pattern expected (e.g. ./...)")
	}
	w, env, err := openWorkspace(ws)
	if err != nil {
		return err
	}
	if err := requireModule(env); err != nil {
		return err
	}
	env.Deps, env.Resume, env.FuzzSpecs, env.Tests, env.SpecsOnly = *deps, *resume, *fuzzSpecs, *tests, *specsOnly
	env.Generics, env.Unexported, env.Quiet = *generics, *unexported, !*verbose
	env.Models = env.ModelsDir(*models)
	if env.Models != "" {
		fmt.Printf("using the user models in %s\n", env.Models)
	}
	env.RunBudget = time.Duration(*runBudget) * time.Second
	env.Changed = *changed
	env.Refine = *refineRounds
	if *runRe != "" {
		// As go test -run: the part before the first slash selects the
		// test, the part after it the subtests (one level, #48).
		top, sub, _ := strings.Cut(*runRe, "/")
		re, err := regexp.Compile(top)
		if err != nil {
			return fmt.Errorf("run: -run: %v", err)
		}
		if strings.Contains(sub, "/") {
			return fmt.Errorf("run: -run %q: one subtest level can be selected (TestX/sub), not nested ones", *runRe)
		}
		if _, err := regexp.Compile(sub); err != nil {
			return fmt.Errorf("run: -run: subtest pattern: %v", err)
		}
		env.Run, env.Subtest = re, sub
	}
	if *compareOrder != "" {
		env, err = pipeline.ConfigureCompareOrder(w, env, *compareOrder, fs.Args()...)
		if err != nil {
			return err
		}
		fmt.Fprintln(os.Stdout, "compare-order opt-in: asserting a pure, deterministic, total three-way ordering over all byte strings")
	}
	_, err = pipeline.RunAll(w, env, opts.get(), os.Stdout, fs.Args()...)
	if err != nil {
		return err
	}
	// The findings of every package at the end: a run over ./... prints a
	// section per package, and the last one is not the run's result.
	return writeSummary(w, os.Stdout)
}

// writeSummary writes the workspace's summary.md and its brief to out.
func writeSummary(w contract.Workspace, out io.Writer) error {
	s, err := pipeline.Summarize(w)
	if err != nil {
		return err
	}
	path := filepath.Join(w.Root, "summary.md")
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	s.WriteMarkdown(f)
	s.WriteBrief(out, path)
	return nil
}
