// Package llvmhunt runs leanhunter on C and LLVM IR: the LLVM frontend writes a
// model of every defined function (M1), lean-llvm's search driver looks for
// inputs on which a function has undefined behaviour (M2), and each
// counterexample is replayed as a C program built with AddressSanitizer and
// UndefinedBehaviorSanitizer (M3). The property is the C analogue of the Go
// line's no_panic: no undefined behaviour for callers that pass a buffer
// together with its real length.
package llvmhunt

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/fooexec/leanhunter/internal/contract"
	llvmfe "github.com/fooexec/leanhunter/internal/frontend/llvm"
	"github.com/fooexec/leanhunter/internal/sandbox"
)

// Options configure the search.
type Options struct {
	Trials int
	Seed   int
	// Fuel bounds one run of the interpreter, in block entries and calls:
	// a trial of the per-function search, a thread's step between two
	// thread operations in the concurrent search. 0 is the engine's
	// default (seqFuel, concStepFuel).
	Fuel   int
	Engine string // random, exhaustive, pct or all (pct: the concurrent search only)
	// EachFailure keeps main's concurrent search going past every failure
	// and reports each distinct one with its own schedule and replay
	// (-conc-each-failure, #503). It implies AfterRace.
	EachFailure bool
	// AfterRace keeps main's concurrent search going after a data race
	// (#430): the race is recorded, and the search looks on for a
	// schedule that breaks an assertion, reporting both.
	AfterRace bool
	// AcceptRace lists races accepted as known (#488): "a.c:10,b.c:20"
	// waives a race between those two lines, "a.c:10" any race with an
	// access there. The search goes on past them, to a certificate.
	AcceptRace []string
	ExhaustLen int
	// Init is the model index of the function run before each trial (a Go
	// package's initialisation), or -1.
	Init int
	// Strs are string constants of the program, tried as byte buffers.
	Strs []string
	// Internal also searches the functions only their own file can call
	// (static in C); by default only the externally visible ones, the
	// library's API, are searched.
	Internal bool
	// SpecsOnly searches only the spec functions (#270): the agent's
	// spec file includes the library, whose own functions it does not
	// mean to search.
	SpecsOnly bool
	// EachFunc also searches, one by one, the functions of a program
	// whose main runs threads (#441). By default the concurrent search of
	// main stands for them: called alone on arbitrary inputs, a handler
	// meets states its callers never make (a NULL device, say).
	EachFunc bool
	// NoMutate skips the mutation check of a spec function that held
	// (#338): whether it catches the code's checks dropped or relaxed.
	NoMutate bool
	// Fuzz runs libFuzzer for this long on each function the model
	// search found no confirmed violation in (#270): it held, its domain
	// was exhausted (which covers small inputs only), its violation did
	// not reproduce, or the search failed. 0 does not fuzz.
	Fuzz time.Duration
	// FuzzConfirmed also fuzzes a function whose violation the replay
	// confirmed, to compare what the fuzzer finds with the model's finding.
	FuzzConfirmed bool
	// Memory looks for memory errors only (CVE-class: out-of-bounds
	// reads and writes, use after free, double free): signed arithmetic
	// wraps (-fwrapv) in the model, the replay and the fuzzer, and they
	// run AddressSanitizer and the bounds checks, not the rest of UBSan,
	// so undefined behaviour without a memory error neither stops a
	// search nor counts as a finding.
	Memory bool
	// Lib are more C files of the library, linked with the source: the
	// model holds all of them, and the replay and the fuzzer link them
	// (each its own translation unit). The source is then a spec file
	// that includes the library's headers.
	Lib []string
	// CFlags go to every compilation (-I, -D).
	CFlags []string
	// LDFlags go to the links of the replay and the fuzzer, after the
	// objects (-L, -l, -Wl,-rpath): the libraries the code calls into
	// that are not given as C files.
	LDFlags []string
	// MaxLen bounds the elements of a generated buffer (0: the
	// frontend's 8).
	MaxLen int
}

// libObjects compiles the library's files once per sanitizer set and
// returns the objects to link.
func (o Options) libObjects(work string, fuzzer bool) ([]string, error) {
	if len(o.Lib) == 0 {
		return nil, nil
	}
	tag := "replay"
	san := o.sanitizers(false)
	if fuzzer {
		tag = "fuzz"
		san = o.sanitizers(true)
		san[0] = strings.Replace(san[0], "fuzzer,", "fuzzer-no-link,", 1)
	}
	dir := filepath.Join(work, "obj-"+tag)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	var objs []string
	for i, src := range o.Lib {
		obj := filepath.Join(dir, fmt.Sprintf("%03d_%s.o", i, strings.TrimSuffix(filepath.Base(src), filepath.Ext(src))))
		args := append(append(append(append([]string{"-O1", "-c"}, replayCFlags...), san...), o.CFlags...), src, "-o", obj)
		if _, err := os.Stat(obj); err != nil {
			if out, err := exec.Command("clang", args...).CombinedOutput(); err != nil {
				return nil, fmt.Errorf("clang %s: %v\n%s", src, err, firstLine(string(out)))
			}
		}
		if _, ok := builds.Load(obj); !ok {
			recordBuild(args, "")
		}
		objs = append(objs, obj)
	}
	return objs, nil
}

// The engines' default fuel (#437). A thread's step in the concurrent
// search can be long: the code after the last thread operation (a check
// loop after the joins) is one step, and device models poll a register
// per access.
const (
	seqFuel      = 5000
	concStepFuel = 100000
	// concSchedSteps bounds the scheduling steps of one concurrent run.
	concSchedSteps = 100000
)

func (o Options) fuelOr(def int) int {
	if o.Fuel > 0 {
		return o.Fuel
	}
	return def
}

// fuelLine says, when trials ran out of fuel, where, and how to give them
// more: a property behind the bound is otherwise never reached (#437).
func fuelLine(out, trials int, sites map[string]int, fuel int) string {
	if out == 0 {
		return ""
	}
	where := ""
	if len(sites) > 0 {
		keys := make([]string, 0, len(sites))
		for k := range sites {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			return sites[keys[i]] > sites[keys[j]] || sites[keys[i]] == sites[keys[j]] && keys[i] < keys[j]
		})
		where = " (" + keys[0] + ")"
	}
	return fmt.Sprintf("%d of %d ran out of fuel before the end%s: raise -fuel (now %d)", out, trials, where, fuel)
}

// sanitizers are the clang flags of the replay and the fuzzer.
func (o Options) sanitizers(fuzzer bool) []string {
	s := "address,undefined"
	if o.Memory {
		s = "address,bounds"
	}
	if fuzzer {
		s = "fuzzer," + s
	}
	flags := []string{"-fsanitize=" + s, "-fno-sanitize-recover=all"}
	if o.Memory {
		flags = append(flags, "-fwrapv")
	}
	return flags
}

func (o Options) compileFlags() []string {
	flags := append([]string{}, o.CFlags...)
	if o.Memory {
		flags = append(flags, "-fwrapv")
	}
	return flags
}

// searchResult is the JSON line the search driver prints.
type searchResult struct {
	Found       bool                  `json:"found"`
	Engine      string                `json:"engine"`
	Trial       int                   `json:"trial"`
	Inputs      map[string]string     `json:"inputs"`
	Memory      map[string][]string   `json:"memory"`
	ModelOutput *contract.ModelOutput `json:"model_output"`
	PanicAt     string                `json:"panic_at"`
	Havoc       []json.RawMessage     `json:"havoc"`
	Trials      int                   `json:"trials"`
	Stuck       int                   `json:"stuck"`
	OutOfFuel   int                   `json:"out_of_fuel"`
	Domain      float64               `json:"domain"`
	Exhausted   bool                  `json:"exhausted"`
	Assumptions []string              `json:"assumptions"`
	// HavocDependent: every counterexample found went through havoc or an
	// assumption; this is the first.
	HavocDependent bool           `json:"havoc_dependent"`
	StuckSites     map[string]int `json:"stuck_sites"`

	// The mutation check's report (#338).
	Mutation       bool                  `json:"mutation"`
	GuardsTotal    int                   `json:"guards_total"`
	GuardsTried    int                   `json:"guards_tried"`
	GuardsKilled   int                   `json:"guards_killed"`
	GuardsKilledBy []contract.MutantKill `json:"guards_killed_by"`
	GuardsSurvived []string              `json:"guards_survived"`
}

var nonIdent = regexp.MustCompile(`[^A-Za-z0-9_]`)

// Key is the model name of a source file.
func Key(src string) string {
	base := strings.TrimSuffix(filepath.Base(src), filepath.Ext(src))
	return "m_" + nonIdent.ReplaceAllString(base, "_")
}

// Run analyses one source file and reports per function.
func Run(root string, ws contract.Workspace, src string, opts Options, log io.Writer) error {
	if err := ws.Init(); err != nil {
		return err
	}
	src, err := filepath.Abs(src)
	if err != nil {
		return err
	}
	work := filepath.Join(ws.Root, "llvm")
	if err := os.MkdirAll(work, 0o755); err != nil {
		return err
	}
	bc, err := llvmfe.CompileAll(append([]string{src}, opts.Lib...), work, opts.compileFlags()...)
	if err != nil {
		return err
	}
	// The parameters' C types, so that a pointer to a struct is generated
	// as that struct (#269); without them the IR's generators stay.
	var types map[string][]any
	if filepath.Ext(src) == ".c" {
		if types, err = llvmfe.ParamTypes(src, work, opts.CFlags...); err != nil {
			fmt.Fprintf(log, "  (no debug types: %s)\n", firstLine(err.Error()))
			types = nil
		}
		// The library's own functions, from each of its files.
		for _, lib := range opts.Lib {
			ts, err := llvmfe.ParamTypes(lib, work, opts.CFlags...)
			if err != nil {
				continue
			}
			if types == nil {
				types = map[string][]any{}
			}
			for k, v := range ts {
				if _, ok := types[k]; !ok {
					types[k] = v
				}
			}
		}
	}
	// C compiled here, at -O0: arithmetic on null is undefined (#506).
	nullArith := filepath.Ext(src) == ".c"
	model, err := llvmfe.Load(bc, llvmfe.Options{Types: types, MaxBuf: opts.MaxLen, NullArith: nullArith})
	if err != nil {
		return err
	}
	leanDir := filepath.Join(ws.Root, "lean-llvm")
	key := Key(src)
	if err := llvmfe.WriteModule(model, leanDir, key); err != nil {
		return err
	}
	if err := ensureProject(leanDir, filepath.Join(root, "lean-llvm")); err != nil {
		return err
	}
	fmt.Fprintf(log, "compiled %s -> %s (%d functions)\n", src, key, len(model.Funcs))
	// lean-llvm's own dependencies first: building the models project from
	// a fresh checkout reads lean-llvm's manifest, which names VeIR's
	// ExArray and lean-ctrees by their path inside VeIR's checkout, before
	// lake has fetched VeIR ("ExArray: package directory not found").
	llvmRoot := filepath.Join(root, "lean-llvm")
	if _, err := os.Stat(filepath.Join(llvmRoot, ".lake", "packages", "VeIR", "ExArray")); err != nil {
		if out, err := lake(llvmRoot, "build"); err != nil {
			return fmt.Errorf("lake build (lean-llvm): %v\n%s", err, out)
		}
	}
	if out, err := lake(leanDir, "build", "leanhunter-llvm-search"); err != nil {
		return fmt.Errorf("lake build: %v\n%s", err, out)
	}
	// A concurrent program (it calls the concurrency shim) first runs in
	// the concurrent machine: schedules of its threads are searched for a
	// data race, and a race replays under ThreadSanitizer.
	hasMain := false
	for _, fn := range model.Funcs {
		if fn.Name == "main" {
			hasMain = true
			break
		}
	}
	if model.Concurrent {
		if err := raceSearch(ws, src, key, leanDir, model, opts, log); err != nil {
			return err
		}
	}
	skipped, threaded := 0, 0
	for _, fn := range model.Funcs {
		if fn.Builtin || opts.SpecsOnly && !fn.Spec {
			continue
		}
		if model.Concurrent && hasMain && fn.Name != "main" && !fn.Spec && !opts.EachFunc {
			// main runs the program's threads: its concurrent search
			// above stands for the functions they call (#441).
			threaded++
			continue
		}
		if fn.Internal && !opts.Internal && !fn.Spec {
			skipped++
			continue
		}
		if model.Concurrent && fn.Name == "main" {
			// The concurrent search above already ran main's threads.
			continue
		}
		if model.Concurrent && fn.Concurrent {
			if hasMain {
				// The concurrent search above ran main's threads; a
				// function that synchronises itself has no sequential
				// behaviour, it only stops at its first thread operation.
				continue
			}
			// A function recognised as self-synchronising (#395), but
			// with no main to run it as a thread (#396): no sequential
			// search can run it either, so say so instead of silently
			// dropping it from the report.
			fmt.Fprintf(log, "  %s\n", fn.Name)
			fmt.Fprintf(log, "    synchronises itself; not searched (no main spawns it as a thread, #396)\n")
			continue
		}
		fmt.Fprintf(log, "  %s\n", fn.Name)
		for _, is := range fn.Issues {
			fmt.Fprintf(log, "      - %s\n", is)
		}
		res, err := search(leanDir, key, fn, opts)
		if err != nil {
			// One function the search cannot run must not end the run over
			// the others (a library has a hundred).
			fmt.Fprintf(log, "    error: %s\n", firstLine(err.Error()))
			if _, err := fuzzLog(ws, src, key, fn, opts, log); err != nil {
				return err
			}
			continue
		}
		if !res.Found {
			certificate := ""
			if res.Exhausted {
				certificate = fmt.Sprintf("; exhaustive: no UB on all %.0f inputs", res.Domain)
			}
			fmt.Fprintf(log, "    no UB in %d trials (%d stuck, %d out of fuel)%s\n", res.Trials, res.Stuck, res.OutOfFuel, certificate)
			if l := fuelLine(res.OutOfFuel, res.Trials, nil, opts.fuelOr(seqFuel)); l != "" {
				fmt.Fprintf(log, "      %s\n", l)
			}
			// The record of a search that found nothing, as the Go line
			// writes one: calibration reads it (#315).
			ws.WriteHuntRecord(&contract.HuntRecord{
				Property: fmt.Sprintf("p_llvm_%s_%s_noub", key, fn.Name),
				Summary:  fmt.Sprintf("no UB in %d trials (%d stuck, %d out of fuel)%s", res.Trials, res.Stuck, res.OutOfFuel, certificate),
			})
			// Where the trials got stuck: what to model next.
			sites := make([]string, 0, len(res.StuckSites))
			for site := range res.StuckSites {
				sites = append(sites, site)
			}
			sort.Slice(sites, func(i, j int) bool { return res.StuckSites[sites[i]] > res.StuckSites[sites[j]] })
			for _, site := range sites {
				fmt.Fprintf(log, "      stuck %d× at %s\n", res.StuckSites[site], site)
			}
			// The exhaustive engine covers small buffers (up to
			// ExhaustLen) and a few values of each integer, not the whole
			// input space: the fuzzer goes on where it stops.
			crashed, err := fuzzLog(ws, src, key, fn, opts, log)
			if err != nil {
				return err
			}
			// A spec that held, model and fuzzer alike: does it catch a
			// missing check (#338)?
			if fn.Spec && !opts.NoMutate && !crashed {
				if err := mutationCheck(ws, leanDir, key, fn, opts, log); err != nil {
					return err
				}
			}
			continue
		}
		cx := &contract.Counterexample{
			ID:                fmt.Sprintf("cx_llvm_%s_%s_noub_%s_s%d", key, fn.Name, res.Engine, opts.Seed),
			Property:          fmt.Sprintf("p_llvm_%s_%s_noub", key, fn.Name),
			Frontend:          "llvm",
			Engine:            res.Engine,
			Fuel:              opts.fuelOr(seqFuel),
			Inputs:            res.Inputs,
			Memory:            res.Memory,
			ModelOutput:       res.ModelOutput,
			RevalidatedInLean: true,
			PanicAt:           res.PanicAt,
		}
		if err := ws.WriteCounterexample(cx); err != nil {
			return err
		}
		fmt.Fprintf(log, "    %s: model %s at %s, inputs %v %v\n", res.Engine, res.ModelOutput.Panic, res.PanicAt, res.Inputs, res.Memory)
		// What the model's run rests on (an unmodelled call, a stuck
		// callee whose result was guessed): a violation that needs it is
		// the model's, not yet the code's, until the replay says so.
		for _, a := range res.Assumptions {
			fmt.Fprintf(log, "      rests on: %s\n", a)
		}
		if len(res.Havoc) > 0 {
			fmt.Fprintf(log, "      rests on: %d value(s) of unmodelled calls\n", len(res.Havoc))
		}
		v, err := replay(ws, src, fn, cx, opts)
		if err != nil {
			return err
		}
		fmt.Fprintf(log, "    -> %s %s%s\n", v.Status, memTag(v), verdictMsg(v))
		if v.Diagnosis != nil && v.Diagnosis.Reason == SpecUB {
			fmt.Fprintf(log, "      %s: undefined behaviour in the spec itself, not in the code it checks\n", SpecUB)
		}
		// The model's violation did not hold in the real program (it
		// rested on unmodelled code): the fuzzer looks on the real one.
		if v.Status != contract.VerdictConfirmed || opts.FuzzConfirmed {
			if _, err := fuzzLog(ws, src, key, fn, opts, log); err != nil {
				return err
			}
		}
	}
	if threaded > 0 {
		fmt.Fprintf(log, "  %d functions not searched one by one: main runs the threads (-each-func searches them)\n", threaded)
	}
	if skipped > 0 {
		fmt.Fprintf(log, "  %d static functions not searched (-internal searches them)\n", skipped)
	}
	return nil
}

// fuzzLog fuzzes fn when opts asks for it and logs the outcome; crashed
// reports that the fuzzer found a crash.
func fuzzLog(ws contract.Workspace, src, key string, fn llvmfe.Func, opts Options, log io.Writer) (crashed bool, err error) {
	if opts.Fuzz <= 0 {
		return false, nil
	}
	r, err := fuzz(ws, src, key, fn, opts)
	if err != nil {
		return false, err
	}
	switch {
	case r.Skipped != "":
		fmt.Fprintf(log, "    libfuzzer: not fuzzed (%s)\n", r.Skipped)
	case r.Verdict == nil:
		fmt.Fprintf(log, "    libfuzzer: no crash in %s runs (%s)\n", r.Execs, opts.Fuzz)
		// The fuzzer checked the real program: a hold calibration counts
		// even where the model got stuck on every trial.
		prop := fmt.Sprintf("p_llvm_%s_%s_noub", key, fn.Name)
		h := ws.HuntRecord(prop)
		if h == nil {
			h = &contract.HuntRecord{Property: prop}
		}
		h.Summary = strings.TrimPrefix(h.Summary+"; libfuzzer: no crash in "+r.Execs+" runs ("+opts.Fuzz.String()+")", "; ")
		ws.WriteHuntRecord(h)
	default:
		fmt.Fprintf(log, "    libfuzzer: crash after %s runs, input %s\n", r.Execs, r.Verdict.Evidence.Cmd)
		fmt.Fprintf(log, "    -> %s %s%s\n", r.Verdict.Status, memTag(r.Verdict), verdictMsg(r.Verdict))
		return true, nil
	}
	return false, nil
}

// concResult is the JSON line the concurrent search driver prints.
type concResult struct {
	Found  bool   `json:"found"`
	Engine string `json:"engine"`
	// Policy: the scheduler of the trial that found it ("uniform" or "pct
	// depth D"), or of the search ("mixed", "uniform", "pct", #435).
	Policy      string `json:"policy"`
	Distinct    int    `json:"distinct"`
	ThreadSteps []int  `json:"thread_steps"`
	Trial       int    `json:"trial"`
	Seed        int    `json:"seed"`
	PanicAt     string `json:"panic_at"`
	ModelOutput struct {
		Panic contract.PanicKind `json:"panic"`
	} `json:"model_output"`
	Schedule    []RaceOp `json:"schedule"`
	Assumptions []string `json:"assumptions"`
	// HavocDependent: the race needs an unmodelled call's value.
	HavocDependent bool `json:"havoc_dependent"`
	Trials         int  `json:"trials"`
	// BlockedAtExit: runs that ended with main returned and a thread
	// still blocked; the exit ends it, so it is no failure in C (#498). A
	// deadlock (main blocked too) is a failure the search reports.
	BlockedAtExit int            `json:"blocked_at_exit"`
	Stuck         int            `json:"stuck"`
	OutOfFuel     int            `json:"out_of_fuel"`
	FuelSites     map[string]int `json:"fuel_sites"`
	StuckSites    map[string]int `json:"stuck_sites"`
	// Race: with -conc-after-race, the first data race of the search, when
	// the result itself is a later failure (#430).
	Race *concResult `json:"race"`
	// Exhaust: what the exhaustive schedule search did (#471), when it ran.
	Exhaust *concExhaust `json:"exhaust"`
	// Serial: the outcomes of the threads run one at a time in every order,
	// when the model marks values with lht_serial_result (#472); SerialOff
	// why it marks values but has no oracle (too many threads to order).
	Serial    []string `json:"serial"`
	SerialOff string   `json:"serial_off"`
	// More: with -conc-each-failure, the other distinct failures, each
	// with its own schedule (#503).
	More []concResult `json:"more"`
	// idSuffix tells apart the counterexamples of one search's failures.
	idSuffix string
}

// concExhaust is the exhaustive schedule search's account (#471): its runs,
// the distinct states it reached, whether it explored every schedule, and
// why a search that finished is still no certificate (a havoc value, a
// stuck run, a run out of fuel).
type concExhaust struct {
	Runs     int    `json:"runs"`
	States   int    `json:"states"`
	Complete bool   `json:"complete"`
	Caveat   string `json:"caveat"`
	// HavocSite is the first havoc site a run read (#500), and HavocWhat
	// what the frontend says it stands for.
	HavocSite *int   `json:"havoc_site"`
	HavocWhat string `json:"-"`
}

// RaceOp is one step of the schedule that led to the race: the thread that
// ran, and the operation it stopped at.
type RaceOp struct {
	Thread int    `json:"thread"`
	Op     string `json:"op"`
}

// raceSearch searches schedules of a concurrent model's threads for a data
// race, and replays the schedule under ThreadSanitizer.
func raceSearch(ws contract.Workspace, src, key, leanDir string, model *llvmfe.Model, opts Options, log io.Writer) error {
	mainIdx := -1
	for _, fn := range model.Funcs {
		if fn.Name == "main" {
			mainIdx = fn.Index
			break
		}
	}
	if mainIdx < 0 {
		fmt.Fprintf(log, "  concurrent program without main: no race search\n")
		return nil
	}
	trials, fuel := opts.Trials, opts.fuelOr(concStepFuel)
	if trials == 0 {
		trials = 200
	}
	// -fuel bounds a thread's step, the bound a long step meets; the
	// scheduling steps of a run have their own (#437).
	spec := map[string]any{
		"model": key, "conc": true, "func": mainIdx,
		"trials": trials, "seed": opts.Seed, "fuel": concSchedSteps, "stepFuel": fuel,
		"policy": concPolicy(opts.Engine), "afterRace": opts.AfterRace || opts.EachFailure,
		"eachFailure": opts.EachFailure,
	}
	if len(opts.AcceptRace) > 0 {
		acc, err := resolveAcceptRace(opts.AcceptRace, model.Spans)
		if err != nil {
			return err
		}
		spec["acceptRace"] = acc
	}
	b, err := json.Marshal(spec)
	if err != nil {
		return err
	}
	specFile := filepath.Join(leanDir, "Search", key+"_race.json")
	if err := os.MkdirAll(filepath.Dir(specFile), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(specFile, b, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(log, "  main (concurrent)\n")
	out, err := exec.Command(filepath.Join(leanDir, ".lake", "build", "bin", "leanhunter-llvm-search"), specFile).CombinedOutput()
	if err != nil {
		return fmt.Errorf("race search: %v\n%s", err, tail(string(out)))
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	var res concResult
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &res); err != nil {
		return fmt.Errorf("race search: %v\n%s", err, tail(string(out)))
	}
	if e := res.Exhaust; e != nil && e.HavocSite != nil && *e.HavocSite < len(model.Havocs) {
		e.HavocWhat = model.Havocs[*e.HavocSite]
	}
	prop := fmt.Sprintf("p_llvm_%s_race", key)
	if !res.Found {
		summary := concNoRaceSummary(res)
		if res.HavocDependent {
			fmt.Fprintf(log, "    no race or deadlock in %d schedules, but every candidate rests on unmodelled code\n", res.Trials)
		} else {
			fmt.Fprintf(log, "    %s\n", summary)
		}
		if len(opts.AcceptRace) > 0 {
			fmt.Fprintf(log, "      with races accepted as known (-conc-accept-race): %s\n", strings.Join(opts.AcceptRace, "; "))
		}
		if l := coverageLine(res); l != "" {
			fmt.Fprintf(log, "      %s\n", l)
		}
		if res.BlockedAtExit > 0 {
			fmt.Fprintf(log, "      %d runs ended with main returned and a thread still blocked (the exit ends it)\n", res.BlockedAtExit)
		}
		if l := exhaustLine(res); l != "" {
			fmt.Fprintf(log, "      %s\n", l)
		}
		if l := serialLine(res); l != "" {
			fmt.Fprintf(log, "      %s\n", l)
		}
		sites := make([]string, 0, len(res.StuckSites))
		for site := range res.StuckSites {
			sites = append(sites, site)
		}
		sort.Slice(sites, func(i, j int) bool { return res.StuckSites[sites[i]] > res.StuckSites[sites[j]] })
		for _, site := range sites {
			fmt.Fprintf(log, "      stuck %d× at %s\n", res.StuckSites[site], site)
		}
		if l := fuelLine(res.OutOfFuel, res.Trials, res.FuelSites, fuel); l != "" {
			fmt.Fprintf(log, "      %s\n", l)
		}
		ws.WriteHuntRecord(&contract.HuntRecord{
			Property: prop,
			Summary:  summary,
		})
		return nil
	}
	if k := res.ModelOutput.Panic; k != "" && k != contract.PanicDataRace {
		// With -conc-after-race, the race first, then the failure the
		// search found after it (#430).
		if res.Race != nil {
			if err := reportRace(ws, src, key, prop, fuel, *res.Race, opts, log); err != nil {
				return err
			}
		}
		if err := scheduleFailure(ws, src, key, prop, fuel, res, scheduleTrace(res.Schedule), opts, log); err != nil {
			return err
		}
		return reportMore(ws, src, key, prop, fuel, res, opts, log)
	}
	if err := reportRace(ws, src, key, prop, fuel, res, opts, log); err != nil {
		return err
	}
	if opts.EachFailure {
		return reportMore(ws, src, key, prop, fuel, res, opts, log)
	}
	if opts.AfterRace {
		fmt.Fprintf(log, "    %s\n", afterRaceLine(res))
	}
	return nil
}

// reportMore reports, with -conc-each-failure, the search's other distinct
// failures, each with its own schedule and replay (#503), and how many it
// found in all.
func reportMore(ws contract.Workspace, src, key, prop string, fuel int, res concResult, opts Options, log io.Writer) error {
	if !opts.EachFailure {
		return nil
	}
	n := 1 + len(res.More)
	if res.Race != nil {
		n++
	}
	for i, m := range res.More {
		m.idSuffix = fmt.Sprintf("_f%d", i+2)
		fmt.Fprintf(log, "    another failure (-conc-each-failure):\n")
		var err error
		if m.ModelOutput.Panic == contract.PanicDataRace {
			err = reportRace(ws, src, key, prop, fuel, m, opts, log)
		} else {
			err = scheduleFailure(ws, src, key, prop, fuel, m, scheduleTrace(m.Schedule), opts, log)
		}
		if err != nil {
			return err
		}
	}
	line := fmt.Sprintf("%d distinct failures in %d schedules", n, res.Trials)
	if l := exhaustLine(res); l != "" {
		line += "; " + l
	} else if e := res.Exhaust; e != nil && e.Complete {
		line += fmt.Sprintf("; exhaustive: on all %d states", e.States)
	}
	fmt.Fprintf(log, "    %s\n", line)
	return nil
}

// scheduleTrace is a schedule as a counterexample's input: one "tN op"
// line per step.
func scheduleTrace(sched []RaceOp) []string {
	var trace []string
	for _, st := range sched {
		trace = append(trace, fmt.Sprintf("t%d %s", st.Thread, st.Op))
	}
	return trace
}

// reportRace records a data race the concurrent search found and replays
// it under ThreadSanitizer.
func reportRace(ws contract.Workspace, src, key, prop string, fuel int, res concResult, opts Options, log io.Writer) error {
	// The schedule as the counterexample's input: the replay cannot
	// reproduce it (a real execution runs one interleaving), so what it
	// says is whether the program races at all, which is the property.
	trace := scheduleTrace(res.Schedule)
	cx := &contract.Counterexample{
		ID:                fmt.Sprintf("cx_llvm_%s_race_conc_s%d%s", key, res.Seed, res.idSuffix),
		Property:          prop,
		Frontend:          "llvm",
		Engine:            "conc",
		Fuel:              fuel,
		Inputs:            map[string]string{"schedule": strings.Join(trace, "\n")},
		ModelOutput:       &contract.ModelOutput{Res: "panic", Panic: contract.PanicDataRace},
		RevalidatedInLean: true,
		PanicAt:           res.PanicAt,
	}
	if err := ws.WriteCounterexample(cx); err != nil {
		return err
	}
	fmt.Fprintf(log, "    conc: model data race at trial %d%s, %s\n", res.Trial, policyNote(res.Policy), res.PanicAt)
	for _, a := range res.Assumptions {
		fmt.Fprintf(log, "      rests on: %s\n", a)
	}
	if res.HavocDependent {
		fmt.Fprintf(log, "      rests on: unmodelled code (every candidate did)\n")
	}
	v, err := replayRace(ws, src, cx, scheduleThreads(res.Schedule), opts)
	if err != nil {
		return err
	}
	fmt.Fprintf(log, "    -> %s %s\n", v.Status, verdictMsg(v))
	return nil
}

// scheduleThreads is a schedule as LHT_SCHEDULE takes it: the thread of
// each step.
func scheduleThreads(sched []RaceOp) string {
	threads := make([]string, len(sched))
	for i, st := range sched {
		threads[i] = fmt.Sprint(st.Thread)
	}
	return strings.Join(threads, " ")
}

// scheduleFailure reports a schedule on which the program panics without a
// data race (#427): an abort or failed assertion after the joins, or a
// memory error, that only this interleaving reaches. Its replay makes the
// real program take the model's schedule (the shim's LHT_SCHEDULE).
func scheduleFailure(ws contract.Workspace, src, key, prop string, fuel int, res concResult, trace []string, opts Options, log io.Writer) error {
	k := res.ModelOutput.Panic
	cx := &contract.Counterexample{
		ID:                fmt.Sprintf("cx_llvm_%s_sched_conc_s%d%s", key, res.Seed, res.idSuffix),
		Property:          prop,
		Frontend:          "llvm",
		Engine:            "conc",
		Fuel:              fuel,
		Inputs:            map[string]string{"schedule": strings.Join(trace, "\n")},
		ModelOutput:       &contract.ModelOutput{Res: "panic", Panic: k},
		RevalidatedInLean: true,
		PanicAt:           res.PanicAt,
	}
	if k == panicNotLinearizable {
		cx.Inputs["serial"] = serialEnv(res.Serial)
	}
	if err := ws.WriteCounterexample(cx); err != nil {
		return err
	}
	at := ""
	if res.PanicAt != "" {
		at = ", at " + res.PanicAt
	}
	fmt.Fprintf(log, "    conc: model %s on a schedule at trial %d%s (%d steps)%s\n", k, res.Trial, policyNote(res.Policy), len(res.Schedule), at)
	for _, a := range res.Assumptions {
		fmt.Fprintf(log, "      rests on: %s\n", a)
	}
	if res.HavocDependent {
		fmt.Fprintf(log, "      rests on: unmodelled code (every candidate did)\n")
	}
	v, err := replaySchedule(ws, src, cx, scheduleThreads(res.Schedule), opts)
	if err != nil {
		return err
	}
	fmt.Fprintf(log, "    -> %s %s\n", v.Status, verdictMsg(v))
	return nil
}

// replaySchedule builds the real program (-DLHT_REPLAY) under ASan and
// UBSan and runs it on the model's schedule: LHT_SCHEDULE lists the thread
// of each step, and the shim lets a thread run only on its turns. The
// failure the model reached on that schedule must show in the real run.
func replaySchedule(ws contract.Workspace, src string, cx *contract.Counterexample, schedule string, opts Options) (*contract.Verdict, error) {
	dir := ws.PocDir(cx.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	v := &contract.Verdict{Counterexample: cx.ID, PocDir: dir}
	// A use after return needs the dead frame to be a frame of its own: at
	// -O1 the callee is inlined and ASan names the access
	// stack-use-after-scope (#499).
	olevel, san := "-O1", opts.sanitizers(false)
	if cx.ModelOutput.Panic == panicUseAfterReturn {
		olevel, san = "-O0", append(san, "-fsanitize-address-use-after-return=always")
	}
	bin, failed := buildReplayAt(dir, "poc", src, olevel, san, opts)
	if failed != nil {
		v.Status = contract.VerdictInconclusive
		v.Evidence = *failed
		v.Diagnosis = &contract.Diagnosis{Reason: "poc_build_failed"}
		return v, writeVerdict(ws, v)
	}
	if err := os.WriteFile(filepath.Join(dir, "schedule.txt"), []byte(schedule+"\n"), 0o644); err != nil {
		return nil, err
	}
	var extra []string
	if serial, ok := cx.Inputs["serial"]; ok {
		// The serial outcomes the shim compares the run's with at exit (#472).
		extra = append(extra, "LHT_SERIAL="+serial)
		if err := os.WriteFile(filepath.Join(dir, "serial.txt"), []byte(serial+"\n"), 0o644); err != nil {
			return nil, err
		}
	}
	ev, stderr, err := runOnSchedule(bin, schedule, extra, opts)
	if err != nil {
		return nil, err
	}
	v.Evidence = ev
	exit := ev.Exit
	report := sanitizerReport(stderr)
	if report == "" && undefBranch(cx) && scheduleStuck(stderr) == "" && !strings.Contains(stderr, "wall-clock limit") {
		// The schedule's undefined behaviour is a branch on an undefined
		// value: MemorySanitizer on the same schedule (#439).
		if mev, msan := msanRun(dir, append([]string{src}, opts.Lib...), []string{"LHT_SCHEDULE=" + schedule}, opts); msan != "" {
			v.Evidence = mev
			v.Observed = map[string]string{"sanitizer": "memory"}
			report = msan
		}
	}
	switch {
	case cx.ModelOutput.Panic == panicDeadlock && report == "" && deadlockLine(stderr) != "":
		// The shim saw every thread blocked once the schedule was used
		// up (#498): the deadlock the model reached at its end.
		v.Status = contract.VerdictConfirmed
		v.Evidence.PanicMsg = deadlockLine(stderr)
	case report == "" && deadlockLine(stderr) != "":
		// A deadlock the model did not report on this schedule: another
		// failure than the model's.
		v.Status = contract.VerdictInconclusive
		v.Diagnosis = &contract.Diagnosis{Reason: "poc_deadlock"}
		v.Evidence.PanicMsg = deadlockLine(stderr)
	case report != "" && !reportMatches(cx, report, stderr):
		// A sanitizer report of another kind and at another line than the
		// model's failure (#499): the run failed, but not as the model
		// said, so it does not confirm it (a deadlock's schedule included:
		// the report came before the threads blocked).
		v.Status = contract.VerdictInconclusive
		v.Diagnosis = &contract.Diagnosis{Reason: "poc_other_failure"}
		v.Evidence.PanicMsg = report
		if site := reportSite(stderr); site != "" {
			v.Evidence.PanicMsg += " (at " + site + ")"
		}
	case report != "":
		v.Status = contract.VerdictConfirmed
		v.Evidence.PanicMsg = report
	case scheduleStuck(stderr) != "":
		// The shim found the schedule cannot go on (#440): the thread
		// with the turn waits for what only another thread can do.
		v.Status = contract.VerdictInconclusive
		v.Diagnosis = &contract.Diagnosis{Reason: "schedule_not_followed"}
		v.Evidence.PanicMsg = scheduleStuck(stderr)
	case strings.Contains(stderr, "wall-clock limit"):
		// The real program did not follow the schedule to its end: a
		// thread operation the shim does not see, or a model step the
		// real code does not take.
		v.Status = contract.VerdictInconclusive
		v.Diagnosis = &contract.Diagnosis{Reason: "poc_timeout"}
		v.Evidence.PanicMsg = firstLine(stderr)
	case exit == 0:
		v.Status = contract.VerdictSpurious
		v.Diagnosis = &contract.Diagnosis{Reason: "no_failure_on_schedule"}
	case cx.ModelOutput.Panic == panicNotLinearizable && strings.Contains(stderr, serialMismatch):
		// The shim found the run's marked values in no serial order (#472).
		v.Status = contract.VerdictConfirmed
		v.Evidence.PanicMsg = firstLine(stderr[strings.Index(stderr, serialMismatch):])
	case cx.ModelOutput.Panic == contract.PanicKind("explicit"):
		// abort() kills the process with SIGABRT, which no sanitizer
		// reports: the schedule reached the program's own check.
		v.Status = contract.VerdictConfirmed
		v.Evidence.PanicMsg = fmt.Sprintf("aborted on the model's schedule (exit %d)", exit)
		// The program's own last line before the abort, labelled as such:
		// its first line is often a progress note, not the failure (#499).
		if l := lastLine(stderr); l != "" {
			v.Evidence.PanicMsg += "; its last output: " + l
		}
	default:
		v.Status = contract.VerdictInconclusive
		v.Diagnosis = &contract.Diagnosis{Reason: "crash_without_sanitizer_report"}
	}
	return v, writeVerdict(ws, v)
}

// panicNotLinearizable: a concurrent run whose marked values no serial
// order of its threads gives (#472).
const panicNotLinearizable = contract.PanicKind("not_linearizable")

// panicUseAfterReturn: an access to a local of a function that has
// returned (#484).
const panicUseAfterReturn = contract.PanicKind("use_after_return")

// reportKinds: the words of a sanitizer report that name each panic kind
// of the model's (#499). A report with none of its kind's words, and not
// at the model's failure line, is another failure than the model's.
var reportKinds = map[contract.PanicKind][]string{
	"use_after_free":       {"heap-use-after-free"},
	"double_free":          {"double-free"},
	"use_after_return":     {"stack-use-after-return", "stack-use-after-scope"},
	"index_out_of_range":   {"buffer-overflow", "out of bounds", "out-of-bounds"},
	"slice_bounds":         {"buffer-overflow", "out of bounds", "out-of-bounds"},
	"nil_dereference":      {"SEGV", "null pointer"},
	"divide_by_zero":       {"division by zero", "FPE"},
	"negative_shift":       {"shift"},
	"undefined_behavior":   {"runtime error:", msanReport, "Joining already joined thread"},
	"explicit":             {"Assertion", "assertion"},
	panicNotLinearizable:   {},
	contract.PanicDeadlock: {},
}

// reportMatches: the sanitizer report is the failure the model found, by
// its kind or by its line. A kind the table does not know matches any
// report, as before.
func reportMatches(cx *contract.Counterexample, report, stderr string) bool {
	words, known := reportKinds[cx.ModelOutput.Panic]
	if !known {
		return true
	}
	for _, w := range words {
		if strings.Contains(report, w) {
			return true
		}
	}
	model := modelSite(cx.PanicAt)
	return model != "" && model == reportSite(stderr)
}

// modelSite is the file name and line of the model's failure, from its
// panic_at ("@f#3 (dir/a.c:26): ..."), as "a.c:26"; "" when it has none.
func modelSite(panicAt string) string {
	m := modelSiteRe.FindStringSubmatch(panicAt)
	if m == nil {
		return ""
	}
	return filepath.Base(m[1]) + ":" + m[2]
}

var modelSiteRe = regexp.MustCompile(`\(([^():\s]+\.[ch]):(\d+)\)`)

// reportSite is the file name and line where a sanitizer report puts the
// error: UBSan's "a.c:12:3: runtime error", else the first frame of ASan's
// stack ("#0 0x... in f /dir/a.c:12:3"); "" when neither is there.
func reportSite(stderr string) string {
	if m := ubsanSiteRe.FindStringSubmatch(stderr); m != nil {
		return filepath.Base(m[1]) + ":" + m[2]
	}
	if m := asanSiteRe.FindStringSubmatch(stderr); m != nil {
		return filepath.Base(m[1]) + ":" + m[2]
	}
	return ""
}

var (
	ubsanSiteRe = regexp.MustCompile(`(?m)^(\S+\.[ch]):(\d+):\d+: runtime error:`)
	asanSiteRe  = regexp.MustCompile(`(?m)^\s*#0 0x[0-9a-f]+ in \S+ (\S+\.[ch]):(\d+)`)
)

// lastLine is the last line of s that is not empty.
func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// panicDeadlock: every thread blocked with main still running (#498).
const panicDeadlock = contract.PanicDeadlock

// deadlockLine is the shim's line when every thread of a run on a
// schedule is blocked after the schedule (lht.h's __lht_deadlock_locked),
// or "".
func deadlockLine(stderr string) string {
	if i := strings.Index(stderr, "LHT_DEADLOCK: "); i >= 0 {
		return firstLine(stderr[i:])
	}
	return ""
}

// serialMismatch starts the shim's line when the outcome of a run on a
// schedule matches none of LHT_SERIAL's (lht.h's __lht_serial_check).
const serialMismatch = "LHT_SERIAL: outcome "

// serialEnv is the serial outcomes as LHT_SERIAL takes them.
func serialEnv(outcomes []string) string { return strings.Join(outcomes, " | ") }

// serialLine says what the linearizability oracle compared the runs with,
// or why a model that marks values has none (#472).
func serialLine(res concResult) string {
	switch {
	case res.SerialOff != "":
		return "serial oracle off: " + res.SerialOff
	case len(res.Serial) == 1:
		return "every run that ended matched the serial outcome " + res.Serial[0]
	case len(res.Serial) > 1:
		return fmt.Sprintf("every run that ended matched one of %d serial outcomes", len(res.Serial))
	}
	return ""
}

// asanOptions: leaks are not findings; a stack object used after its
// function returned is (#484), which ASan reports only when asked.
const asanOptions = "ASAN_OPTIONS=detect_leaks=0:detect_stack_use_after_return=1"

// tsanReport is the line ThreadSanitizer prints when it finds a race.
const tsanReport = "WARNING: ThreadSanitizer: data race"

// tsanUseAfterFree is the line ThreadSanitizer prints for an access to
// freed memory.
const tsanUseAfterFree = "WARNING: ThreadSanitizer: heap-use-after-free"

// raceIn is where stderr has a ThreadSanitizer report of the model's
// race, or -1. A race with a free (the model's "frees it", #509) is the
// same pair of accesses whichever comes first: TSan reports a data race
// when the access comes first, and a heap-use-after-free when the free
// does.
func raceIn(stderr string, cx *contract.Counterexample) int {
	if i := strings.Index(stderr, tsanReport); i >= 0 {
		return i
	}
	if strings.Contains(cx.PanicAt, " frees it") {
		return strings.Index(stderr, tsanUseAfterFree)
	}
	return -1
}

// scheduleStuck is the shim's line when the real program cannot follow
// the schedule (#440; lht.h's __lht_stuck_locked), or "".
func scheduleStuck(stderr string) string {
	if i := strings.Index(stderr, "LHT_SCHEDULE: step "); i >= 0 {
		return firstLine(stderr[i:])
	}
	return ""
}

// notFollowed: the run on the schedule stopped (the shim's message) or
// hung before the program got through it; another run would do the same.
// The race is then not refuted, only untried on the schedule: the verdict
// is inconclusive, not spurious (#484: a real program can hang where the
// model goes on, such as a late complete() on a lock in a dead frame).
func notFollowed(v *contract.Verdict, stderr string) bool {
	why, reason := scheduleStuck(stderr), "schedule_not_followed"
	if why == "" && strings.Contains(stderr, "wall-clock limit") {
		why, reason = "the run on the schedule timed out", "poc_timeout"
	}
	if why == "" {
		return false
	}
	if v.Observed == nil {
		v.Observed = map[string]string{}
	}
	v.Observed["schedule_not_followed"] = why
	v.Status = contract.VerdictInconclusive
	v.Diagnosis = &contract.Diagnosis{Reason: reason}
	return true
}

// Race replay budget (#434): a race the model found in a window of a few
// instructions is rarely hit by one free-running execution, so the replay
// runs the program up to raceRuns times (and at most raceBudget) under
// ThreadSanitizer, and on the model's schedule as often if none reports.
const (
	raceRuns   = 20
	raceBudget = 60 * time.Second
)

// replayRace builds the program as the real one (the shim forwards to
// pthreads and C11 atomics, -DLHT_REPLAY) under ThreadSanitizer and runs
// it freely, up to raceRuns times, until a run reports the race. If none
// does, the race may still be real and only narrow: the same build runs on
// the model's schedule (LHT_SCHEDULE), which takes the real program through
// the racing accesses; the shim hides its turn hand-off from TSan, so a
// report there is the race itself. Failing that, the program is built under
// ASan and UBSan and run on the schedule; a sanitizer report or a crash
// there confirms the race by its consequence.
func replayRace(ws contract.Workspace, src string, cx *contract.Counterexample, schedule string, opts Options) (*contract.Verdict, error) {
	dir := ws.PocDir(cx.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	v := &contract.Verdict{Counterexample: cx.ID, PocDir: dir}
	bin, failed := buildReplay(dir, "poc", src, []string{"-fsanitize=thread"}, opts)
	if failed != nil {
		v.Status = contract.VerdictInconclusive
		v.Evidence = *failed
		v.Diagnosis = &contract.Diagnosis{Reason: "poc_build_failed"}
		return v, writeVerdict(ws, v)
	}
	lim := sandbox.Default
	lim.ReadOnly = opts.libDirs()
	lim.MemBytes, lim.Wall = 0, 30*time.Second
	start := time.Now()
	runs := 0
	var crash *contract.Evidence
	for runs < raceRuns && (runs == 0 || time.Since(start) < raceBudget) {
		runs++
		env := []string{"TSAN_OPTIONS=halt_on_error=0"}
		stdout, stderr, exit, err := sandbox.Run(bin, "", nil, env, lim)
		if err != nil {
			return nil, err
		}
		v.Evidence = contract.Evidence{Cmd: bin, Exit: exit, StdoutTail: tail(stdout), StderrTail: tail(stderr), Env: env}
		v.Observed = map[string]string{"tsan_runs": fmt.Sprint(runs)}
		switch at := raceIn(stderr, cx); {
		case at >= 0:
			// The line with the two accesses follows the warning; the first
			// is enough to identify what and where.
			v.Status = contract.VerdictConfirmed
			v.Evidence.PanicMsg = firstLine(stderr[at:])
			if runs > 1 {
				v.Evidence.PanicMsg += fmt.Sprintf(" (free run %d)", runs)
			}
			v.Observed["race"] = "data"
		case strings.Contains(stderr, "ThreadSanitizer: failed to"):
			v.Status = contract.VerdictInconclusive
			v.Diagnosis = &contract.Diagnosis{Reason: "tsan_unavailable"}
			v.Evidence.PanicMsg = firstLine(stderr)
		case strings.Contains(stderr, "WARNING: ThreadSanitizer:"):
			// A report that is not a data race (a lock-order inversion, say):
			// it does not confirm the race the model reported.
			i := strings.Index(stderr, "WARNING: ThreadSanitizer:")
			v.Status = contract.VerdictInconclusive
			v.Diagnosis = &contract.Diagnosis{Reason: "poc_other_tsan_warning"}
			v.Evidence.PanicMsg = firstLine(stderr[i:])
		case strings.Contains(stderr, "wall-clock limit"):
			// The real run did not finish: a program that deadlocks on some
			// interleaving (say, a lock-order inversion) can hang before it
			// reaches the race.
			v.Status = contract.VerdictInconclusive
			v.Diagnosis = &contract.Diagnosis{Reason: "poc_timeout"}
			v.Evidence.PanicMsg = firstLine(stderr)
		case abnormalExit(exit):
			// A crash with no report: another run may still show the race.
			if crash == nil {
				ev := v.Evidence
				crash = &ev
			}
			continue
		default:
			// The program's own exit status, whatever it is (a race
			// example may return what it read): no race on this run.
			continue
		}
		return v, writeVerdict(ws, v)
	}
	if crash != nil {
		// A free run crashed with no TSan report: inconclusive, unless the
		// model's schedule shows the race or its consequence below (#500:
		// the schedule is tried, and saved, here too).
		v.Status = contract.VerdictInconclusive
		v.Evidence = *crash
		v.Evidence.PanicMsg = fmt.Sprintf("exit %d in a free run, with no TSan report", crash.Exit)
		v.Diagnosis = &contract.Diagnosis{Reason: "crash_without_tsan_report"}
	} else {
		// No free run reported the race, and none crashed.
		v.Status = contract.VerdictSpurious
		v.Diagnosis = &contract.Diagnosis{Reason: "no_race_in_real_run"}
	}
	if schedule == "" {
		return v, writeVerdict(ws, v)
	}
	if err := os.WriteFile(filepath.Join(dir, "schedule.txt"), []byte(schedule+"\n"), 0o644); err != nil {
		return nil, err
	}
	// The race itself, on the model's schedule: the shim hides its turn
	// hand-off from TSan, so only the program's own synchronisation orders
	// the two accesses.
	start = time.Now()
	for i := 1; i <= raceRuns && (i == 1 || time.Since(start) < raceBudget); i++ {
		ev, stderr, err := runOnSchedule(bin, schedule, []string{"TSAN_OPTIONS=halt_on_error=0"}, opts)
		if err != nil {
			return nil, err
		}
		// A report printed before the run stopped is still the race.
		at := raceIn(stderr, cx)
		if at < 0 {
			if notFollowed(v, stderr) {
				// Then the consequence run cannot follow it either.
				return v, writeVerdict(ws, v)
			}
			continue
		}
		v.Status = contract.VerdictConfirmed
		v.Diagnosis = nil
		v.Evidence = ev
		v.Evidence.PanicMsg = fmt.Sprintf("on the model's schedule: %s (none in %d free runs)", firstLine(stderr[at:]), runs)
		v.Observed = map[string]string{"race": "data", "on": "schedule", "tsan_runs": fmt.Sprint(runs), "schedule_runs": fmt.Sprint(i)}
		return v, writeVerdict(ws, v)
	}
	// Its consequence: a memory error or a crash on the schedule.
	sbin, failed := buildReplay(dir, "poc-schedule", src, opts.sanitizers(false), opts)
	if failed != nil {
		// The free runs' verdict stands; the schedule could not be tried.
		return v, writeVerdict(ws, v)
	}
	start = time.Now()
	for i := 1; i <= raceRuns && (i == 1 || time.Since(start) < raceBudget); i++ {
		ev, stderr, err := runOnSchedule(sbin, schedule, nil, opts)
		if err != nil {
			return nil, err
		}
		report := sanitizerReport(stderr)
		if report == "" && notFollowed(v, stderr) {
			break
		}
		if report == "" && !abnormalExit(ev.Exit) {
			continue
		}
		// No free run crashed; on the model's schedule the program reports
		// a memory error or is killed (an abort, a fault): the race's
		// consequence.
		if report == "" {
			report = fmt.Sprintf("exit %d", ev.Exit)
			if l := firstLine(stderr); l != "" {
				report += ": " + l
			}
		}
		v.Status = contract.VerdictConfirmed
		v.Diagnosis = nil
		v.Evidence = ev
		v.Evidence.PanicMsg = fmt.Sprintf("on the model's schedule: %s (no TSan report in %d free runs)", report, runs)
		v.Observed = map[string]string{"race": "consequence", "on": "schedule", "tsan_runs": fmt.Sprint(runs), "schedule_runs": fmt.Sprint(i)}
		break
	}
	return v, writeVerdict(ws, v)
}

// undefBranch: the model's undefined behaviour is a branch on an
// undefined value (Op.cond on poison), what an uninitialised variable
// gives. Signed overflow is reported at its own operation first.
func undefBranch(cx *contract.Counterexample) bool {
	return cx.ModelOutput.Panic == contract.PanicUndefined && strings.Contains(cx.PanicAt, "Op.cond")
}

// msanReport is MemorySanitizer's line for a use of an uninitialised
// value.
const msanReport = "WARNING: MemorySanitizer: use-of-uninitialized-value"

// msanRun builds srcs under MemorySanitizer (which ASan excludes) as
// poc-msan in dir and runs it with env; it returns the run's evidence and
// MemorySanitizer's report with the line of the use, or "" when the build
// fails or the run reports nothing.
func msanRun(dir string, srcs, env []string, opts Options) (contract.Evidence, string) {
	bin := filepath.Join(dir, "poc-msan")
	args := append(append([]string{"-g", "-O0", "-DLHT_REPLAY", "-fsanitize=memory", "-fsanitize-memory-track-origins=2", "-fno-omit-frame-pointer", "-w"}, opts.CFlags...), srcs...)
	args = append(append(args, "-o", bin, "-lm", "-lpthread"), opts.LDFlags...)
	if err := exec.Command("clang", args...).Run(); err != nil {
		return contract.Evidence{}, ""
	}
	recordBuild(args, "")
	lim := sandbox.Default
	lim.ReadOnly = opts.libDirs()
	lim.MemBytes, lim.Wall = 0, 30*time.Second
	stdout, stderr, exit, err := sandbox.Run(bin, "", nil, env, lim)
	if err != nil {
		return contract.Evidence{}, ""
	}
	i := strings.Index(stderr, msanReport)
	if i < 0 {
		return contract.Evidence{}, ""
	}
	report := msanReport
	// The first frame names where the value was used.
	if m := msanFrame.FindStringSubmatch(stderr[i:]); m != nil {
		report += " in " + m[1]
	}
	return contract.Evidence{Cmd: bin, Exit: exit, StdoutTail: tail(stdout), StderrTail: tail(stderr), PanicMsg: report, Env: env}, report
}

var msanFrame = regexp.MustCompile(`#0 0x[0-9a-f]+ in (\S+ \S+)`)

// concPolicy is the concurrent search's scheduler for -engine (#435):
// random is the uniform scheduler alone, pct the PCT one alone, anything
// else alternates them.
func concPolicy(engine string) string {
	switch engine {
	case "random":
		return "uniform"
	case "pct":
		return "pct"
	case "exhaustive":
		return "exhaustive"
	}
	return "mixed"
}

// seqEngine is the sequential search's engine for -engine: pct names a
// scheduler, so a sequential function runs all its engines.
func seqEngine(engine string) string {
	if engine == "pct" {
		return "all"
	}
	return engine
}

// policyNote names the scheduler of a finding's trial when it was PCT.
func policyNote(p string) string {
	if strings.HasPrefix(p, "pct") || p == "exhaustive" {
		return " (" + p + ")"
	}
	return ""
}

// coverageLine says what a search that found nothing covered: how many of
// its schedules were distinct, and the most steps each thread took in one
// (a thread that never got far was not tried late, #435).
func coverageLine(res concResult) string {
	if res.Distinct == 0 {
		return ""
	}
	steps := make([]string, len(res.ThreadSteps))
	for i, n := range res.ThreadSteps {
		steps[i] = fmt.Sprintf("t%d %d", i, n)
	}
	sched := res.Policy
	if sched == "mixed" {
		sched = "uniform and PCT"
	}
	return fmt.Sprintf("%d distinct (%s); most steps per thread: %s", res.Distinct, sched, strings.Join(steps, ", "))
}

// abnormalExit: the run was killed by a signal (an abort, a fault), not a
// status the program returned. Go reports a signal as -1; a sandbox that
// runs the program as a child reports 128 plus the signal.
func abnormalExit(exit int) bool {
	return exit < 0 || exit >= 128
}

// buildReplay builds the real program (-DLHT_REPLAY: the shim forwards to
// pthreads) with the given sanitizer flags as dir/name. On failure it
// returns the build's evidence.
func buildReplay(dir, name, src string, sanitize []string, opts Options) (string, *contract.Evidence) {
	return buildReplayAt(dir, name, src, "-O1", sanitize, opts)
}

// replayCFlags keep every frame in a sanitizer's stacks: no frame pointer
// omitted, and no sibling call, which would drop the frame of a function
// whose last act is a free (a work function's kfree(), #499).
var replayCFlags = []string{"-g", "-DLHT_REPLAY", "-fno-omit-frame-pointer", "-fno-optimize-sibling-calls", "-w"}

// buildReplayAt is buildReplay at an optimisation level of its own.
func buildReplayAt(dir, name, src, olevel string, sanitize []string, opts Options) (string, *contract.Evidence) {
	bin := filepath.Join(dir, name)
	args := append(append([]string{olevel}, replayCFlags...), sanitize...)
	args = append(args, opts.CFlags...)
	args = append(args, src)
	args = append(args, opts.Lib...)
	args = append(args, "-o", bin, "-lm", "-lpthread")
	args = append(args, opts.LDFlags...)
	build := exec.Command("clang", args...)
	if out, err := build.CombinedOutput(); err != nil {
		return "", &contract.Evidence{Cmd: strings.Join(build.Args, " "), Exit: -1, StderrTail: tail(string(out))}
	}
	recordBuild(args, "")
	return bin, nil
}

// runOnSchedule runs a replay build on the model's schedule, with extra
// environment. It returns the run's evidence and its whole stderr (the
// evidence keeps the tail, which can lose the first line of a long
// sanitizer report).
func runOnSchedule(bin, schedule string, extra []string, opts Options) (contract.Evidence, string, error) {
	lim := sandbox.Default
	lim.ReadOnly = opts.libDirs()
	lim.MemBytes, lim.Wall = 0, 30*time.Second
	env := append([]string{"LHT_SCHEDULE=" + schedule, asanOptions, "UBSAN_OPTIONS=print_stacktrace=1"}, extra...)
	stdout, stderr, exit, err := sandbox.Run(bin, "", nil, env, lim)
	if err != nil {
		return contract.Evidence{}, "", err
	}
	return contract.Evidence{Cmd: "LHT_SCHEDULE=\"" + schedule + "\" " + bin, Exit: exit, StdoutTail: tail(stdout), StderrTail: tail(stderr), Env: env}, stderr, nil
}

// verdictMsg is what the verdict line says after the status: the
// evidence's message, or, when the replay saw nothing to quote, why the
// verdict is what it is (#500: a spurious or inconclusive verdict always
// says what the real run did).
func verdictMsg(v *contract.Verdict) string {
	if m := firstLine(v.Evidence.PanicMsg); m != "" {
		return m
	}
	reason := ""
	if v.Diagnosis != nil {
		reason = v.Diagnosis.Reason
	}
	exit := v.Evidence.Exit
	switch reason {
	case "no_failure_on_schedule":
		return fmt.Sprintf("the program ran the model's schedule to its end and exited %d, with no sanitizer report", exit)
	case "no_race_in_real_run":
		msg := fmt.Sprintf("no TSan report in %s free runs", orThe(v.Observed["tsan_runs"]))
		if v.Observed["schedule_not_followed"] == "" {
			msg += ", nor on the model's schedule, and no failure there"
		}
		return msg
	case "no_ub_in_real_run":
		return fmt.Sprintf("the program ran the model's input and exited %d, with no sanitizer report", exit)
	case "crash_without_sanitizer_report", "crash_without_tsan_report":
		return fmt.Sprintf("exit %d with no sanitizer report", exit)
	case "poc_build_failed":
		if l := firstLine(v.Evidence.StderrTail); l != "" {
			return "the PoC did not build: " + l
		}
		return "the PoC did not build"
	case "":
		return fmt.Sprintf("exit %d", exit)
	}
	return fmt.Sprintf("%s (exit %d)", reason, exit)
}

func orThe(s string) string {
	if s == "" {
		return "the"
	}
	return s
}

// memTag labels a confirmed verdict with its memory error class.
func memTag(v *contract.Verdict) string {
	if v.Status != contract.VerdictConfirmed {
		return ""
	}
	if c := v.Observed["mem_class"]; c != "" {
		return "[" + c + "] "
	}
	return ""
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return s
}

// mutationCheck asks whether a spec function that held catches a missing
// check (#338): for each guard of the code it calls that leaves the
// function early, dropped, or its comparison relaxed by one, the search
// looks for an input on which the mutant violates the spec and the code
// does not. It prints and records the score.
func mutationCheck(ws contract.Workspace, leanDir, key string, fn llvmfe.Func, opts Options, log io.Writer) error {
	res, err := search(leanDir, key, fn, opts, map[string]any{"mutate": true, "maxGuards": 8, "trials": min(opts.Trials, 2000)})
	if err != nil {
		fmt.Fprintf(log, "    mutation: error: %s\n", firstLine(err.Error()))
		return nil
	}
	if !res.Mutation || res.GuardsTried == 0 {
		fmt.Fprintf(log, "    mutation: no check of the code it calls to drop\n")
		return nil
	}
	fmt.Fprintf(log, "    mutation: catches %d of %d missing checks (a guard dropped, a bound relaxed)\n", res.GuardsKilled, res.GuardsTried)
	for _, m := range res.GuardsSurvived {
		fmt.Fprintf(log, "      survives: %s\n", m)
	}
	return ws.WriteMutation(&contract.MutationResult{Property: fmt.Sprintf("p_llvm_%s_%s_noub", key, fn.Name),
		GuardsTotal: res.GuardsTotal, GuardsTried: res.GuardsTried, GuardsKilled: res.GuardsKilled,
		GuardsKilledBy: res.GuardsKilledBy, GuardsSurvived: res.GuardsSurvived})
}

func search(leanDir, key string, fn llvmfe.Func, opts Options, more ...map[string]any) (*searchResult, error) {
	// A function with no parameters (cJSON_GetErrorPtr) has no generators,
	// and one without constants no extras: both are empty arrays for the
	// search, not JSON null.
	gens, consts := fn.Gens, fn.Consts
	if gens == nil {
		gens = []llvmfe.Gen{}
	}
	if consts == nil {
		consts = []int64{}
	}
	spec := map[string]any{
		"model": key, "func": fn.Index, "gens": gens,
		"trials": opts.Trials, "seed": opts.Seed, "fuel": opts.fuelOr(seqFuel),
		"engine": seqEngine(opts.Engine), "exhaustLen": opts.ExhaustLen, "extra": consts,
	}
	if opts.Init >= 0 {
		spec["init"] = opts.Init
	}
	if fn.Spec {
		spec["spec"] = true
	}
	if len(opts.Strs) > 0 {
		spec["strs"] = opts.Strs
	}
	name := key + "_" + fn.Name
	for _, m := range more {
		for k, v := range m {
			spec[k] = v
		}
		name += "_mutate"
	}
	b, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	specFile := filepath.Join(leanDir, "Search", name+".json")
	if err := os.MkdirAll(filepath.Dir(specFile), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(specFile, b, 0o644); err != nil {
		return nil, err
	}
	out, err := exec.Command(filepath.Join(leanDir, ".lake", "build", "bin", "leanhunter-llvm-search"), specFile).CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("search %s: %v\n%s", fn.Name, err, out)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	var res searchResult
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &res); err != nil {
		return nil, fmt.Errorf("search %s: %v\n%s", fn.Name, err, out)
	}
	return &res, nil
}

// ensureProject makes leanDir the workspace's lake project for LLVM
// models: it requires lean-llvm by path and links the search driver over a
// registry of every model written there.
func ensureProject(leanDir, pkgDir string) error {
	pkg, err := filepath.Abs(pkgDir)
	if err != nil {
		return err
	}
	toolchain, err := os.ReadFile(filepath.Join(pkg, "lean-toolchain"))
	if err != nil {
		return err
	}
	modDir := filepath.Join(leanDir, "LeanHunter", "Generated", "llvm")
	entries, err := os.ReadDir(modDir)
	if err != nil {
		return err
	}
	var imports, regs []string
	for _, e := range entries {
		if k, ok := strings.CutSuffix(e.Name(), ".lean"); ok {
			imports = append(imports, "import LeanHunter.Generated.llvm."+k)
			regs = append(regs, fmt.Sprintf("(%q, LeanHunter.Generated.llvm.%s.prog, LeanHunter.Generated.llvm.%s.globals)", k, k, k))
		}
	}
	files := map[string]string{
		"lakefile.toml": fmt.Sprintf(`# Written by leanhunter: this workspace's LLVM models and their search driver.
name = "leanhunter-llvm-models"
defaultTargets = ["leanhunter-llvm-search"]

[[require]]
name = "leanhunter-llvm"
path = %q

[[lean_lib]]
name = "LeanHunterLLVMModels"
globs = ["LeanHunter.Generated.+"]

[[lean_exe]]
name = "leanhunter-llvm-search"
root = "Main"
`, pkg),
		"lean-toolchain": string(toolchain),
		filepath.Join("LeanHunter", "Generated", "Registry.lean"): fmt.Sprintf(
			"-- Generated by leanhunter: every LLVM model of this workspace. Do not edit.\n%s\n\nnamespace LeanHunter.Generated\n\ndef llvmRegistry : List (String × LeanHunter.LLVM.Prog × List LeanHunter.LLVM.GlobalInit) := [%s]\n\nend LeanHunter.Generated\n",
			strings.Join(imports, "\n"), strings.Join(regs, ", ")),
		"Main.lean": `-- Written by leanhunter: the search driver over this workspace's LLVM models.
import LeanHunterLLVM.Search
import LeanHunter.Generated.Registry

def main (args : List String) : IO UInt32 :=
  LeanHunter.LLVM.Search.driverMain LeanHunter.Generated.llvmRegistry args
`,
	}
	for name, content := range files {
		path := filepath.Join(leanDir, name)
		if old, err := os.ReadFile(path); err == nil && string(old) == content {
			continue
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			return err
		}
		if name == "lakefile.toml" {
			// lake keeps resolving path dependencies from its manifest.
			if err := os.Remove(filepath.Join(leanDir, "lake-manifest.json")); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}
	return nil
}

func lake(dir string, args ...string) (string, error) {
	bin, err := exec.LookPath("lake")
	if err != nil {
		home, _ := os.UserHomeDir()
		bin = filepath.Join(home, ".elan", "bin", "lake")
	}
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// cCallee is the name a harness that includes the source calls fn by: the
// source's main is renamed leanhunter_source_main there, and main is the
// harness's own (#453).
func cCallee(fn llvmfe.Func) string {
	if fn.Name == "main" {
		return "leanhunter_source_main"
	}
	return fn.Name
}

// replay builds the counterexample as a C program that includes the source
// and calls the function on the same inputs, with buffers from malloc of
// exactly their size, under ASan and UBSan.
func replay(ws contract.Workspace, src string, fn llvmfe.Func, cx *contract.Counterexample, opts Options) (*contract.Verdict, error) {
	dir := ws.PocDir(cx.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "// leanhunter PoC for %s: %s\n#include <stdint.h>\n#include <stdio.h>\n#include <stdlib.h>\n#include <string.h>\n", cx.ID, cx.Property)
	fmt.Fprintf(&b, "#define main leanhunter_source_main\n#include %q\n#undef main\n\nint main(void) {\n", src)
	var args []string
	// The objects of all typed parameters are numbered together, so two
	// pointer parameters do not both declare o0.
	objs := 0
	for i, g := range fn.Gens {
		v := fmt.Sprintf("a%d", i)
		switch g.K {
		case "buf":
			elems := cx.Memory[g.Name]
			ctype := map[int]string{1: "int8_t", 2: "int16_t", 4: "int32_t", 8: "int64_t"}[g.EB]
			if ctype == "" {
				ctype = "int8_t"
			}
			fmt.Fprintf(&b, "  void *%s = malloc(%d);\n", v, len(elems)*g.EB)
			if len(elems) > 0 {
				lits := make([]string, len(elems))
				for k, e := range elems {
					lits[k] = "(" + ctype + ")" + cInt(e)
				}
				fmt.Fprintf(&b, "  %s %s_init[] = {%s};\n  memcpy(%s, %s_init, sizeof %s_init);\n", ctype, v, strings.Join(lits, ", "), v, v, v)
			}
			args = append(args, v)
		case "typed":
			var tv map[string]any
			if err := json.Unmarshal([]byte(cx.Inputs[g.Name]), &tv); err != nil {
				return nil, fmt.Errorf("typed input %s: %v", g.Name, err)
			}
			fmt.Fprintf(&b, "  void *%s = %s;\n", v, cTVal(&b, tv, &objs))
			args = append(args, v)
		default:
			fmt.Fprintf(&b, "  long long %s = %s;\n", v, cInt(cx.Inputs[g.Name]))
			args = append(args, v)
		}
	}
	if fn.Spec {
		// A spec's 0 is its violation (#270): the run says so and aborts.
		fmt.Fprintf(&b, "  if (!%s(%s)) {\n    fputs(\"%s\\n\", stderr);\n    abort();\n  }\n  return 0;\n}\n", cCallee(fn), strings.Join(args, ", "), specViolated)
	} else {
		fmt.Fprintf(&b, "  (void)%s(%s);\n  return 0;\n}\n", cCallee(fn), strings.Join(args, ", "))
	}
	harness := filepath.Join(dir, "poc.c")
	if err := os.WriteFile(harness, []byte(b.String()), 0o644); err != nil {
		return nil, err
	}
	bin := filepath.Join(dir, "poc")
	v := &contract.Verdict{Counterexample: cx.ID, PocDir: dir}
	libObjs, err := opts.libObjects(filepath.Join(ws.Root, "llvm"), false)
	if err != nil {
		return nil, err
	}
	// -DLHT_REPLAY and -lpthread as the other replays: a function that
	// reaches the concurrency shim links against pthreads (#441).
	buildArgs := append(append(append([]string{"-g", "-O0", "-DLHT_REPLAY"}, opts.sanitizers(false)...), opts.CFlags...), "-fno-omit-frame-pointer", "-w", harness)
	build := exec.Command("clang", append(append(append(buildArgs, libObjs...), "-o", bin, "-lm", "-lpthread"), opts.LDFlags...)...)
	if out, err := build.CombinedOutput(); err != nil {
		v.Status = contract.VerdictInconclusive
		v.Evidence = contract.Evidence{Cmd: strings.Join(build.Args, " "), Exit: -1, StderrTail: tail(string(out))}
		v.Diagnosis = &contract.Diagnosis{Reason: "poc_build_failed"}
		return v, writeVerdict(ws, v)
	}
	recordBuild(build.Args[1:], "")
	lim := sandbox.Default
	lim.ReadOnly = opts.libDirs()
	lim.MemBytes, lim.Wall = 0, 20*time.Second
	var stdout, stderr string
	var exit int
	runEnv := []string{asanOptions, "UBSAN_OPTIONS=print_stacktrace=1"}
	// The harness runs one deterministic input in one process: a kill by
	// the sandbox's wall clock, which happens on a loaded machine, is not
	// the program's outcome. Run it once more, with a longer limit, before
	// reporting that it did not finish.
	for attempt := 0; ; attempt++ {
		var err error
		stdout, stderr, exit, err = sandbox.Run(bin, "", nil, runEnv, lim)
		if err != nil {
			return nil, err
		}
		if attempt == 0 && strings.Contains(stderr, "wall-clock limit") {
			lim.Wall = 60 * time.Second
			continue
		}
		break
	}
	v.Evidence = contract.Evidence{Cmd: bin, Exit: exit, StdoutTail: tail(stdout), StderrTail: tail(stderr), Env: runEnv}
	report := sanitizerReport(stderr)
	if report == "" && fn.Spec && strings.Contains(stderr, specViolated) {
		report = specViolated
	}
	if c := MemClass(stderr); c != "" {
		v.Observed = map[string]string{"mem_class": c}
	}
	if report == "" && undefBranch(cx) && !strings.Contains(stderr, "wall-clock limit") {
		// A branch on an undefined value (a variable a failed read left
		// unset) is invisible to ASan and UBSan: MemorySanitizer sees it
		// (#439).
		if ev, msan := msanRun(dir, append([]string{harness}, opts.Lib...), nil, opts); msan != "" {
			v.Evidence = ev
			v.Observed = map[string]string{"sanitizer": "memory"}
			report = msan
		}
	}
	switch {
	case report != "" && fn.Spec && report != specViolated && ubFrame(stderr) == fn.Name:
		// The undefined behaviour is in the spec's own body (its
		// arithmetic on its parameters), not in the code it checks.
		v.Status = contract.VerdictInconclusive
		v.Evidence.PanicMsg = report
		v.Diagnosis = &contract.Diagnosis{Reason: SpecUB}
	case report != "":
		v.Status = contract.VerdictConfirmed
		v.Evidence.PanicMsg = report
	case exit == 0:
		v.Status = contract.VerdictSpurious
		v.Diagnosis = &contract.Diagnosis{Reason: "no_ub_in_real_run"}
	case strings.Contains(stderr, "wall-clock limit"):
		// A second run did not finish either: the input hangs the real
		// program (a loop the model did not reach), so it says nothing
		// about the modelled violation.
		v.Status = contract.VerdictInconclusive
		v.Evidence.PanicMsg = firstLine(stderr)
		v.Diagnosis = &contract.Diagnosis{Reason: "poc_timeout"}
	case cx.ModelOutput != nil && cx.ModelOutput.Panic == contract.PanicExplicit && abnormalExit(exit):
		// abort() kills the process with SIGABRT, which no sanitizer
		// reports: the input reached the program's own check, as in the
		// model and as the schedule replay counts it (#453).
		v.Status = contract.VerdictConfirmed
		v.Evidence.PanicMsg = fmt.Sprintf("aborted on the model's input (exit %d)", exit)
		if l := firstLine(stderr); l != "" {
			v.Evidence.PanicMsg += ": " + l
		}
	default:
		v.Status = contract.VerdictInconclusive
		v.Diagnosis = &contract.Diagnosis{Reason: "crash_without_sanitizer_report"}
	}
	return v, writeVerdict(ws, v)
}

var (
	asanKind   = regexp.MustCompile(`ERROR: AddressSanitizer: ([a-z-]+)`)
	asanAccess = regexp.MustCompile(`(?m)^(READ|WRITE) of size (\d+)`)
)

// MemClass names the memory error a sanitizer report shows, most severe
// first in Severity: a write out of bounds, a use after free or double
// free, a read out of bounds, an index out of an array's bounds inside an
// object, a null dereference; "" for a report that is no memory error
// (signed overflow and the rest of UBSan).
func MemClass(stderr string) string {
	if m := asanKind.FindStringSubmatch(stderr); m != nil {
		kind := m[1]
		if kind == "attempting" { // "attempting double-free", "attempting free on address ..."
			kind = "bad-free"
			if strings.Contains(stderr, "double-free") {
				kind = "double-free"
			}
			return kind
		}
		if kind == "SEGV" {
			if strings.Contains(stderr, "address 0x000000000") || strings.Contains(stderr, "zero page") {
				return "null dereference"
			}
			return "SEGV"
		}
		if a := asanAccess.FindStringSubmatch(stderr); a != nil {
			return kind + " " + a[1] + " " + a[2]
		}
		return kind
	}
	if strings.Contains(stderr, "runtime error: index ") && strings.Contains(stderr, "out of bounds") {
		return "index out of bounds"
	}
	if strings.Contains(stderr, "runtime error: member access within null pointer") ||
		strings.Contains(stderr, "runtime error: load of null pointer") || strings.Contains(stderr, "runtime error: store to null pointer") {
		return "null dereference"
	}
	return ""
}

// Severity ranks a MemClass: 4 a write out of bounds, 3 a use after free
// or double free, 2 a read out of bounds, 1 the rest of the memory
// errors, 0 none.
func Severity(class string) int {
	switch {
	case class == "":
		return 0
	case strings.Contains(class, "WRITE"):
		return 4
	case strings.Contains(class, "use-after-free") || strings.Contains(class, "double-free") || strings.Contains(class, "bad-free"):
		return 3
	case strings.Contains(class, "READ") || class == "index out of bounds":
		return 2
	}
	return 1
}

// SpecUB is the diagnosis of undefined behaviour in a spec's own body.
const SpecUB = "ub_in_spec"

var frame0 = regexp.MustCompile(`(?m)^\s*#0 0x[0-9a-f]+ in (\S+)`)

// ubFrame is the function the sanitizer's report starts in (frame #0
// after the error line), or "".
func ubFrame(stderr string) string {
	i := strings.Index(stderr, "runtime error:")
	if j := strings.Index(stderr, "ERROR: AddressSanitizer"); i < 0 || j >= 0 && j < i {
		i = j
	}
	if i < 0 {
		return ""
	}
	if m := frame0.FindStringSubmatch(stderr[i:]); m != nil {
		return m[1]
	}
	return ""
}

// specViolated is what a replayed spec prints when it returns 0.
const specViolated = "leanhunter: spec violated"

// cInt is a decimal as a C long long literal (the minimum has no literal
// of its own).
// The typed inputs (#269) as C: each object a fresh calloc of the struct's
// size, each member written at its offset, so the replay sees the same
// objects as the model.

// tvSize is the bytes a typed value takes where it is stored.
func tvSize(v map[string]any) int {
	switch v["k"] {
	case "int", "zero":
		return int(num(v["b"]))
	case "struct":
		return int(num(v["size"]))
	default:
		return 8
	}
}

func num(x any) float64 {
	switch y := x.(type) {
	case float64:
		return y
	case string:
		var f float64
		fmt.Sscan(y, &f)
		return f
	}
	return 0
}

// cTVal emits the objects a pointer-typed value needs and returns the C
// expression of the pointer.
func cTVal(b *strings.Builder, v map[string]any, n *int) string {
	switch v["k"] {
	case "ptr":
		inner, _ := v["v"].(map[string]any)
		name := fmt.Sprintf("o%d", *n)
		*n++
		size := tvSize(inner)
		if size == 0 {
			size = 1
		}
		fmt.Fprintf(b, "  unsigned char *%s = calloc(1, %d);\n", name, size)
		cWrite(b, name, 0, inner, n)
		return name
	case "str":
		bs, _ := v["v"].([]any)
		name := fmt.Sprintf("o%d", *n)
		*n++
		lits := make([]string, 0, len(bs)+1)
		for _, x := range bs {
			lits = append(lits, fmt.Sprint(int(num(x))))
		}
		lits = append(lits, "0")
		fmt.Fprintf(b, "  static const unsigned char %s_init[] = {%s};\n  char *%s = malloc(sizeof %s_init);\n  memcpy(%s, %s_init, sizeof %s_init);\n",
			name, strings.Join(lits, ", "), name, name, name, name, name)
		return name
	default:
		return "NULL"
	}
}

// cWrite emits the writes of v at base+off.
func cWrite(b *strings.Builder, base string, off int, v map[string]any, n *int) {
	switch v["k"] {
	case "int":
		w := int(num(v["b"])) * 8
		fmt.Fprintf(b, "  *(int%d_t *)(%s + %d) = (int%d_t)%s;\n", w, base, off, w, cInt(fmt.Sprint(v["v"])))
	case "null":
		fmt.Fprintf(b, "  *(void **)(%s + %d) = NULL;\n", base, off)
	case "ptr", "str":
		p := cTVal(b, v, n)
		fmt.Fprintf(b, "  *(void **)(%s + %d) = %s;\n", base, off, p)
	case "struct":
		fs, _ := v["fields"].([]any)
		for _, f := range fs {
			fm, _ := f.(map[string]any)
			fv, _ := fm["v"].(map[string]any)
			cWrite(b, base, off+int(num(fm["off"])), fv, n)
		}
	}
}

func cInt(s string) string {
	if s == "-9223372036854775808" {
		return "(-9223372036854775807LL - 1)"
	}
	return s + "LL"
}

// sanitizerReport is the line where ASan or UBSan named the error.
func sanitizerReport(stderr string) string {
	assertion := ""
	for _, line := range strings.Split(stderr, "\n") {
		if strings.Contains(line, "ERROR: AddressSanitizer") || strings.Contains(line, "runtime error:") {
			return strings.TrimSpace(line)
		}
		if assertion == "" && assertFailed.MatchString(line) {
			assertion = strings.TrimSpace(line)
		}
	}
	return assertion
}

// assertFailed: the program stopped itself on a failed assertion (assert(3)
// or a project's own, like FRR's "assertion (0) failed"). Reached from a
// spec's input, it is a crash a peer can cause, as a sanitizer report is.
var assertFailed = regexp.MustCompile(`(?i)\bassertion\b.*\bfailed\b`)

func tail(s string) string {
	if len(s) > 2000 {
		return s[len(s)-2000:]
	}
	return s
}

// libDirs are the directories LDFlags names (-L, an rpath): the replay and
// the fuzzer run in a sandbox that hides /tmp and the home, and must see
// the shared libraries they link.
func (o Options) libDirs() []string {
	var ds []string
	for _, f := range o.LDFlags {
		switch {
		case strings.HasPrefix(f, "-L") && len(f) > 2:
			ds = append(ds, f[2:])
		case strings.HasPrefix(f, "-Wl,"):
			parts := strings.Split(strings.TrimPrefix(f, "-Wl,"), ",")
			for i, p := range parts {
				if v, ok := strings.CutPrefix(p, "-rpath="); ok {
					ds = append(ds, v)
				} else if (p == "-rpath" || p == "-R") && i+1 < len(parts) {
					ds = append(ds, parts[i+1])
				}
			}
		}
	}
	return ds
}

// concNoRaceSummary is the headline of a concurrent search that found no
// failing schedule. When no schedule ran to the end (every one got stuck
// on an op the model does not support, or ran out of fuel), nothing was
// checked past that point, so the search is inconclusive, not clean
// (#456); so is one where some schedules got stuck (#485). The lines after
// it say where.
func concNoRaceSummary(res concResult) string {
	if res.Trials > 0 && res.Stuck+res.OutOfFuel >= res.Trials {
		return fmt.Sprintf("inconclusive: none of %d schedules ran to the end (%d stuck, %d out of fuel)",
			res.Trials, res.Stuck, res.OutOfFuel)
	}
	if res.Stuck > 0 {
		// A schedule stuck on an unsupported op was not checked past it,
		// and it may be just the one that fails (a model that prints
		// before it aborts, #485): the stuck share is unexplored, and the
		// search is no pass.
		return fmt.Sprintf("inconclusive: %d of %d schedules stuck on an op the model does not support (below); no race or deadlock in the %d that ran to the end (%d out of fuel)",
			res.Stuck, res.Trials, res.Trials-res.Stuck-res.OutOfFuel, res.OutOfFuel)
	}
	// A deadlock is a failure the search reports with its schedule (#498),
	// so a headline with none is also a claim that no schedule deadlocks.
	sum := fmt.Sprintf("no race or deadlock in %d schedules (%d stuck, %d out of fuel)",
		res.Trials, res.Stuck, res.OutOfFuel)
	if e := res.Exhaust; e != nil && e.Complete {
		// Every schedule was explored (#471): a certificate within the
		// model's bounds. With no point where two threads could both
		// move, there was one interleaving only.
		if e.States == 0 {
			return fmt.Sprintf("no race or deadlock in %d schedules; exhaustive: one interleaving only (no two threads could run at once)", e.Runs)
		}
		sum = fmt.Sprintf("no race or deadlock in %d schedules; exhaustive: no race or deadlock on all %d states", e.Runs, e.States)
	}
	return sum
}

// afterRaceLine is what a search that went on after a race found past it
// (#430): with a complete exhaustive search, a certificate that nothing
// else fails on any schedule (#488).
func afterRaceLine(res concResult) string {
	if e := res.Exhaust; e != nil && e.Complete {
		return fmt.Sprintf("no other failure after the race; exhaustive: on all %d states", e.States)
	}
	line := fmt.Sprintf("no other failure in %d schedules after the race", res.Trials)
	// The exhaustive part of -engine all that did not finish (#503): the
	// sampling trials are no certificate either.
	if l := exhaustLine(res); l != "" {
		line += "; " + l
	}
	return line
}

// exhaustLine says why the exhaustive schedule search is no certificate
// when it ran and did not finish, or finished with a caveat (#471).
func exhaustLine(res concResult) string {
	e := res.Exhaust
	if e == nil || e.Complete {
		return ""
	}
	if e.Caveat != "" {
		line := fmt.Sprintf("exhaustive search: %d runs, %d states, not a certificate: %s", e.Runs, e.States, e.Caveat)
		if e.HavocWhat != "" {
			line += "; the first read: " + e.HavocWhat
		}
		return line
	}
	return fmt.Sprintf("exhaustive search: stopped after %d runs (%d states); -engine exhaustive raises the budget", e.Runs, e.States)
}

// resolveAcceptRace turns -conc-accept-race's places into the search's
// (#503): "file.c:N" and a range "file.c:LO-HI" stay as they are, and
// "file.c:func" becomes the function's lines, from the frontend's spans.
func resolveAcceptRace(entries []string, spans map[string]llvmfe.Span) ([]string, error) {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		parts := strings.Split(e, ",")
		for i, p := range parts {
			c := strings.LastIndex(p, ":")
			if c < 0 {
				return nil, fmt.Errorf("-conc-accept-race %s: want file.c:LINE, file.c:LO-HI or file.c:func", p)
			}
			file, at := p[:c], p[c+1:]
			if lineOrRange(at) {
				continue
			}
			sn, ok := spans[at]
			if !ok {
				return nil, fmt.Errorf("-conc-accept-race %s: no function %s in the model", p, at)
			}
			if sn.File != file && !strings.HasSuffix(sn.File, "/"+file) {
				return nil, fmt.Errorf("-conc-accept-race %s: %s is in %s", p, at, sn.File)
			}
			parts[i] = fmt.Sprintf("%s:%d-%d", file, sn.Lo, sn.Hi)
		}
		out = append(out, strings.Join(parts, ","))
	}
	return out, nil
}

// lineOrRange: "N" or "LO-HI".
func lineOrRange(s string) bool {
	isNum := func(x string) bool {
		_, err := strconv.Atoi(x)
		return err == nil
	}
	if lo, hi, ok := strings.Cut(s, "-"); ok {
		return isNum(lo) && isNum(hi)
	}
	return isNum(s)
}
