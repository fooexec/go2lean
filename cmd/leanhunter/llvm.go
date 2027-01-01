package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/fooexec/leanhunter/internal/contract"
	llvmfe "github.com/fooexec/leanhunter/internal/frontend/llvm"
	"github.com/fooexec/leanhunter/internal/kharness"
	"github.com/fooexec/leanhunter/internal/llvmhunt"
	"github.com/fooexec/leanhunter/internal/repo"
)

// cmdLLVM runs the LLVM line on C or LLVM IR files.
func cmdLLVM(args []string) error {
	fs := flag.NewFlagSet("llvm", flag.ExitOnError)
	workspace := fs.String("workspace", "out", "workspace directory for JSON records")
	trials := fs.Int("trials", 2000, "random trials per function")
	seed := fs.Int("seed", 42, "random seed")
	fuel := fs.Int("fuel", 0, "interpreter fuel (block entries + calls) of a trial, or of a thread's step between two thread operations in the concurrent search (default 5000, concurrent 100000)")
	engine := fs.String("engine", "all", "engine: random, exhaustive or all; for main's concurrent search, random is the uniform scheduler, pct the PCT one, exhaustive explores every schedule (up to 100000 runs), and all tries exhaustive on a quarter of -trials before alternating uniform and PCT")
	exhaustLen := fs.Int("exhaust-len", 3, "maximum buffer length in the exhaustive engine")
	internal := fs.Bool("internal", false, "also search static functions (by default only the externally visible ones)")
	specsOnly := fs.Bool("specs-only", false, "search only the functions marked annotate(\"leanhunter:spec\")")
	afterRace := fs.Bool("conc-after-race", false, "main's concurrent search goes on after a data race, for a schedule that breaks an assertion (a lost wakeup's timeout), and reports both")
	eachFailure := fs.Bool("conc-each-failure", false, "main's concurrent search goes on past every failure (a race, an assertion, a memory error) and reports each distinct one with its own schedule and replay; implies -conc-after-race")
	acceptRace := fs.String("conc-accept-race", "", "races main's concurrent search accepts as known and goes on past, separated by ';': \"a.c:10,b.c:20\" a race between those lines, \"a.c:10\" any race with an access there")
	preempt := fs.String("conc-preempt", "", "more scheduling points for main's concurrent search: \"unlock\", one after every unlock, so another thread can run between an unlock and the accesses after it; the model and the replay both get it (#502)")
	mutate := fs.Bool("mutate", true, "for a spec function that held, check that it catches the code's checks dropped or their bounds relaxed by one (#338)")
	eachFunc := fs.Bool("each-func", false, "when main runs threads, also search each function on its own (by default main's concurrent search stands for them)")
	memory := fs.Bool("memory", false, "memory errors only (out of bounds, use after free, double free): signed arithmetic wraps and the rest of UBSan is off")
	lib := fs.String("lib", "", "more C files of the library, comma-separated globs, linked with the source (a spec file that includes the library's headers)")
	cflags := fs.String("cflags", "", "flags for every compilation, comma- or space-separated (-Iinclude,-DX=1)")
	ldflags := fs.String("ldflags", "", "flags for the links of the replay and the fuzzer, space-separated as on a command line (\"-Lbuild -lfoo -Wl,-rpath,build\"): libraries the code calls that are not given as C files")
	maxLen := fs.Int("maxlen", 0, "maximum elements of a generated buffer (0: 8); a protocol message needs more")
	fuzzFor := fs.Duration("fuzz", 0, "run libFuzzer this long on each function the model search did not settle (e.g. 60s)")
	fuzzConfirmed := fs.Bool("fuzz-confirmed", false, "with -fuzz: also fuzz the functions whose violation the model search confirmed (to compare the two)")
	harness := fs.Bool("harness", false, "the source is a kernel driver model without a main(): generate one (as `leanhunter harness` does, #396) into the workspace and search it")
	goRoot := fs.String("leanhunter-root", "", "the leanhunter checkout to run from (default: found by walking up from the working directory); needed when that directory is outside it, such as a C project's own source tree (#335)")
	rebuild := fs.String("rebuild", "", "redo counterexample ID's replay from its verdict's recorded build (#521): check each source's hash, rebuild into WORKSPACE/rebuild/ID and run as recorded; writes the new verdict over ID's (run it on a copy of the workspace to keep the old one)")
	moves := fs.String("map", "", "with -rebuild: path prefixes to move, OLD=NEW, comma-separated (a fresh checkout of the sources elsewhere); the recorded workspace moves to -workspace by itself")
	fs.Parse(args)
	if *rebuild != "" {
		return rebuildLLVM(contract.Workspace{Root: *workspace}, *rebuild, *moves)
	}
	if !llvmfe.Available {
		return errors.New("this leanhunter was built without the LLVM frontend: rebuild with -tags llvm18 (or your LLVM version's tag)")
	}
	if fs.NArg() == 0 {
		return errors.New("llvm: want a .c, .ll or .bc file")
	}
	root, err := repo.RootOrOverride(*goRoot)
	if err != nil {
		return err
	}
	ws := contract.Workspace{Root: *workspace}
	opts := llvmhunt.Options{FuzzConfirmed: *fuzzConfirmed, Trials: *trials, Seed: *seed, Fuel: *fuel, Engine: *engine, ExhaustLen: *exhaustLen, Init: -1, Internal: *internal, SpecsOnly: *specsOnly, EachFunc: *eachFunc, NoMutate: !*mutate, AfterRace: *afterRace, EachFailure: *eachFailure, AcceptRace: acceptRaces(*acceptRace), Fuzz: *fuzzFor, Memory: *memory, CFlags: splitFlags(*cflags), LDFlags: strings.Fields(*ldflags), MaxLen: *maxLen}
	defs, err := preemptDefines(*preempt)
	if err != nil {
		return err
	}
	opts.CFlags = append(opts.CFlags, defs...)
	for _, pat := range splitList(*lib) {
		ms, err := filepath.Glob(pat)
		if err != nil || len(ms) == 0 {
			return fmt.Errorf("llvm: -lib %s matches no file", pat)
		}
		for _, m := range ms {
			abs, _ := filepath.Abs(m)
			opts.Lib = append(opts.Lib, abs)
		}
	}
	for _, src := range fs.Args() {
		if *harness {
			dir := filepath.Join(ws.Root, "harness")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err
			}
			out := filepath.Join(dir, filepath.Base(src))
			if _, err := writeHarness(src, out, kharness.Options{CFlags: opts.CFlags}, false); err != nil {
				return err
			}
			fmt.Printf("llvm: %s: harness %s\n", src, out)
			src = out
		}
		if err := llvmhunt.Run(root, ws, src, opts, os.Stdout); err != nil {
			return err
		}
	}
	return nil
}

// splitList splits a comma-separated flag value, dropping empty items.
// splitFlags splits a -cflags value into compiler flags. Commas and
// white space both separate flags, so "-DA,-DB" and "-DA -DB" are the
// same two flags; a space-separated list used to reach clang as one
// argument ("-DA -DB" defines the macro "A -DB") and silently check
// another build (#458). A flag cannot contain a comma or a space.
func splitFlags(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
}

// acceptRaces splits -conc-accept-race at ';', each entry one location or
// a pair "a.c:10,b.c:20" with the spaces around its parts dropped.
func acceptRaces(s string) []string {
	var out []string
	for _, e := range strings.Split(s, ";") {
		if parts := splitList(e); len(parts) > 0 {
			out = append(out, strings.Join(parts, ","))
		}
	}
	return out
}

func splitList(s string) []string {
	var out []string
	for _, x := range strings.Split(s, ",") {
		if x = strings.TrimSpace(x); x != "" {
			out = append(out, x)
		}
	}
	return out
}

// preemptDefines turns -conc-preempt's list into the shim's defines
// (examples/llvm/race/lht.h, lht_kernel.h), which every compilation gets:
// the model's and the replay's scheduling points stay the same.
func preemptDefines(list string) ([]string, error) {
	var defs []string
	for _, p := range splitList(list) {
		switch p {
		case "unlock":
			defs = append(defs, "-DLHT_PREEMPT_UNLOCK")
		default:
			return nil, fmt.Errorf("llvm: -conc-preempt %s: want unlock (atomic and register accesses are scheduling points already)", p)
		}
	}
	return defs, nil
}

// rebuildLLVM redoes a replay from its recorded build and prints the new
// verdict; a verdict that is not confirmed is an error (exit 1).
func rebuildLLVM(ws contract.Workspace, cx, moves string) error {
	var maps [][2]string
	for _, m := range splitList(moves) {
		old, new, ok := strings.Cut(m, "=")
		if !ok || !filepath.IsAbs(old) {
			return fmt.Errorf("llvm -map: want OLD=NEW with an absolute OLD, got %q", m)
		}
		if abs, err := filepath.Abs(new); err == nil {
			new = abs
		}
		maps = append(maps, [2]string{filepath.Clean(old), filepath.Clean(new)})
	}
	v, err := llvmhunt.Rebuild(ws, cx, maps)
	if err != nil {
		return err
	}
	fmt.Printf("%s %s (rebuilt from the recorded build; exit %d, recorded %s)\n", cx, v.Status, v.Evidence.Exit, v.Observed["recorded_exit"])
	if v.Diagnosis != nil {
		fmt.Printf("  %s %s\n", v.Diagnosis.Reason, strings.Join(v.Diagnosis.Notes, ", "))
	}
	if v.Status != contract.VerdictConfirmed {
		return fmt.Errorf("%s not confirmed by the rebuild", cx)
	}
	return nil
}
