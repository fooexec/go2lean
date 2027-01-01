package llvmhunt

import (
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/fooexec/leanhunter/internal/contract"
	llvmfe "github.com/fooexec/leanhunter/internal/frontend/llvm"
	"github.com/fooexec/leanhunter/internal/sandbox"
)

// libFuzzer on the LLVM line (#270): a function whose model search found
// nothing it could stand on (held without exhausting its domain, or with
// trials stuck in unmodelled code) is compiled into a libFuzzer target
// that decodes its parameters from the fuzzer's bytes and calls it; the
// target runs under ASan and UBSan for a time budget. The fuzzer runs the
// real program, so it reaches what the model cannot (unmodelled libc,
// values the search rarely draws); the model gives what the fuzzer cannot
// (exhaustion of a domain). A crash input is run again and recorded as a
// counterexample with its verdict.

// fuzzHarness is the C source of the libFuzzer target of fn, or why fn's
// parameters cannot be decoded.
func fuzzHarness(src string, fn llvmfe.Func) (string, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "// leanhunter libFuzzer target for %s\n#include <stdint.h>\n#include <stdio.h>\n#include <stdlib.h>\n#include <string.h>\n", fn.Name)
	fmt.Fprintf(&b, "#define main leanhunter_source_main\n#include %q\n#undef main\n\n", src)
	b.WriteString(`static const uint8_t *lht_d;
static size_t lht_n;

/* The next k bytes, little-endian; zero once the input runs out. */
static uint64_t lht_take(int k) {
  uint64_t v = 0;
  for (int i = 0; i < k; i++) {
    uint64_t c = 0;
    if (lht_n > 0) { c = *lht_d++; lht_n--; }
    v |= c << (8 * i);
  }
  return v;
}

/* A length for what follows: up to max, and no more than the bytes left
   (the model's small bound on inputs does not hold the fuzzer back). */
static size_t lht_len(size_t elem, size_t max) {
  size_t n = (size_t)lht_take(2);
  if (elem == 0) elem = 1;
  if (n > lht_n / elem) n = lht_n / elem;
  if (n > max) n = max;
  return n;
}

/* A C string of up to 4096 bytes. */
static char *lht_str(void) {
  size_t n = lht_len(1, 4096);
  char *s = malloc(n + 1);
  for (size_t i = 0; i < n; i++) s[i] = (char)lht_take(1);
  s[n] = 0;
  return s;
}

int LLVMFuzzerTestOneInput(const uint8_t *data, size_t size) {
  lht_d = data;
  lht_n = size;
`)
	var args, frees []string
	for i, g := range fn.Gens {
		v := fmt.Sprintf("a%d", i)
		switch g.K {
		case "int":
			switch {
			case g.W == 1:
				fmt.Fprintf(&b, "  int %s = (int)(lht_take(1) & 1);\n", v)
			case g.W == 8 || g.W == 16 || g.W == 32 || g.W == 64:
				fmt.Fprintf(&b, "  int%d_t %s = (int%d_t)lht_take(%d);\n", g.W, v, g.W, g.W/8)
			default:
				return "", fmt.Errorf("parameter %s: a %d-bit integer", g.Name, g.W)
			}
		case "fp":
			// A small integer, as the model draws it.
			fmt.Fprintf(&b, "  double %s = (double)(int16_t)lht_take(2);\n", v)
		case "buf":
			eb := max(g.EB, 1)
			// malloc of the exact size, so ASan sees a read past the end
			// (one byte for an empty buffer, which is still not NULL).
			fmt.Fprintf(&b, "  size_t %s_n = lht_len(%d, 4096);\n  uint8_t *%s = malloc(%s_n ? %s_n * %d : 1);\n", v, eb, v, v, v, eb)
			fmt.Fprintf(&b, "  for (size_t i = 0; i < %s_n * %d; i++) %s[i] = (uint8_t)lht_take(1);\n", v, eb, v)
			frees = append(frees, v)
		case "zbuf":
			eb := max(g.EB, 1)
			fmt.Fprintf(&b, "  size_t %s_n = lht_take(1) %% 257;\n  void *%s = calloc(%s_n ? %s_n : 1, %d);\n", v, v, v, v, eb)
			frees = append(frees, v)
		case "len":
			fmt.Fprintf(&b, "  long long %s = (long long)a%d_n;\n", v, g.Of)
		case "null":
			fmt.Fprintf(&b, "  void *%s = NULL;\n", v)
		case "typed":
			t, _ := g.Ty.(map[string]any)
			if t["k"] == "str" {
				fmt.Fprintf(&b, "  char *%s = lht_str();\n", v)
				frees = append(frees, v)
				break
			}
			// An out parameter: one object of its scalar type.
			if inner, _ := t["t"].(map[string]any); t["k"] == "ref" && inner != nil {
				n := int(num(inner["b"]))
				if n <= 0 {
					n = 1
				}
				fmt.Fprintf(&b, "  void *%s = calloc(1, %d);\n", v, n)
				if inner["k"] == "int" && (n == 1 || n == 2 || n == 4 || n == 8) {
					fmt.Fprintf(&b, "  *(int%d_t *)%s = (int%d_t)lht_take(%d);\n", n*8, v, n*8, n)
				}
				frees = append(frees, v)
				break
			}
			return "", fmt.Errorf("parameter %s: a pointer to a struct", g.Name)
		default:
			return "", fmt.Errorf("parameter %s: generator %s", g.Name, g.K)
		}
		args = append(args, v)
	}
	call := fmt.Sprintf("%s(%s)", cCallee(fn), strings.Join(args, ", "))
	if fn.Spec {
		fmt.Fprintf(&b, "  if (!%s) {\n    fputs(\"%s\\n\", stderr);\n    abort();\n  }\n", call, specViolated)
		// A spec does not take its arguments: free them, so a long run
		// does not grow.
		for _, f := range frees {
			fmt.Fprintf(&b, "  free(%s);\n", f)
		}
	} else {
		// A library function may keep or free what it is given.
		fmt.Fprintf(&b, "  (void)%s;\n", call)
	}
	b.WriteString("  return 0;\n}\n")
	return b.String(), nil
}

var execUnits = regexp.MustCompile(`stat::number_of_executed_units:\s*(\d+)`)

// fuzzResult is what one fuzzing run of a function gave.
type fuzzResult struct {
	Execs   string
	Verdict *contract.Verdict // nil when the fuzzer found nothing
	Skipped string            // why the function was not fuzzed
}

// fuzz builds fn's target and runs it for d; a crash is run again on its
// input and recorded.
func fuzz(ws contract.Workspace, src, key string, fn llvmfe.Func, opts Options) (*fuzzResult, error) {
	d, seed := opts.Fuzz, opts.Seed
	h, err := fuzzHarness(src, fn)
	if err != nil {
		return &fuzzResult{Skipped: err.Error()}, nil
	}
	dir := filepath.Join(ws.Root, "fuzz", key, fn.Name)
	if err := os.MkdirAll(filepath.Join(dir, "testdata", "corpus"), 0o755); err != nil {
		return nil, err
	}
	harness := filepath.Join(dir, "fuzz.c")
	if err := os.WriteFile(harness, []byte(h), 0o644); err != nil {
		return nil, err
	}
	bin := filepath.Join(dir, "fuzz")
	objs, err := opts.libObjects(filepath.Join(ws.Root, "llvm"), true)
	if err != nil {
		return &fuzzResult{Skipped: err.Error()}, nil
	}
	args := append(append(append([]string{"-g", "-O1", "-DLHT_REPLAY", "-fno-optimize-sibling-calls"}, opts.sanitizers(true)...), opts.CFlags...), "-w", harness)
	build := exec.Command("clang", append(append(append(args, objs...), "-o", bin, "-lm", "-lpthread"), opts.LDFlags...)...)
	if out, err := build.CombinedOutput(); err != nil {
		return &fuzzResult{Skipped: "build failed: " + firstLine(string(out))}, nil
	}
	recordBuild(build.Args[1:], "")
	env := []string{asanOptions, "UBSAN_OPTIONS=print_stacktrace=1"}
	secs := max(int(d.Seconds()), 1)
	lim := sandbox.Default
	lim.ReadOnly = opts.libDirs()
	lim.MemBytes, lim.Wall, lim.CPUSeconds = 0, d+time.Minute, int64(secs)+120
	_, stderr, _, files, err := sandbox.RunCollect(bin, dir,
		[]string{fmt.Sprintf("-max_total_time=%d", secs), fmt.Sprintf("-seed=%d", seed+1), fmt.Sprintf("-timeout=%d", int(fuzzerTimeout.Seconds())), "-print_final_stats=1",
			"-artifact_prefix=testdata/", "testdata/corpus"}, env, lim, "testdata")
	if err != nil {
		return nil, err
	}
	res := &fuzzResult{}
	if m := execUnits.FindStringSubmatch(stderr); m != nil {
		res.Execs = m[1]
	}
	var crashes []string
	for name := range files {
		base := filepath.Base(name)
		if strings.HasPrefix(base, "crash-") || strings.HasPrefix(base, "timeout-") || strings.HasPrefix(base, "oom-") {
			crashes = append(crashes, name)
		}
	}
	if len(crashes) == 0 {
		return res, nil
	}
	sort.Strings(crashes)
	name := crashes[0]
	input := files[name]
	if err := os.WriteFile(filepath.Join(dir, "testdata", filepath.Base(name)), input, 0o644); err != nil {
		return nil, err
	}
	cx := &contract.Counterexample{
		ID:       fmt.Sprintf("cx_llvm_%s_%s_noub_libfuzzer", key, fn.Name),
		Property: fmt.Sprintf("p_llvm_%s_%s_noub", key, fn.Name),
		Frontend: "llvm",
		Engine:   "libfuzzer",
		Inputs:   map[string]string{"bytes": hex.EncodeToString(input)},
	}
	if err := ws.WriteCounterexample(cx); err != nil {
		return nil, err
	}
	// The crash input, run once more on its own: the run is the replay.
	rlim := sandbox.Default
	rlim.ReadOnly = opts.libDirs()
	rlim.MemBytes, rlim.Wall = 0, 30*time.Second
	start := time.Now()
	stdout, rerr, exit, err := sandbox.Run(bin, dir, []string{filepath.Join("testdata", filepath.Base(name))}, env, rlim)
	elapsed := time.Since(start)
	if err != nil {
		return nil, err
	}
	v := &contract.Verdict{Counterexample: cx.ID, PocDir: dir,
		Evidence: contract.Evidence{Cmd: bin + " " + filepath.Join(dir, "testdata", filepath.Base(name)), Exit: exit, StdoutTail: tail(stdout), StderrTail: tail(rerr), Env: env}}
	report := sanitizerReport(rerr)
	if c := MemClass(rerr); c != "" {
		v.Observed = map[string]string{"mem_class": c}
	}
	if report == "" && fn.Spec && strings.Contains(rerr, specViolated) {
		report = specViolated
	}
	switch {
	case report != "" && fn.Spec && report != specViolated && ubFrame(rerr) == fn.Name:
		v.Status = contract.VerdictInconclusive
		v.Evidence.PanicMsg = report
		v.Diagnosis = &contract.Diagnosis{Reason: SpecUB}
	case report != "":
		v.Status = contract.VerdictConfirmed
		v.Evidence.PanicMsg = report
	case strings.HasPrefix(filepath.Base(name), "timeout-"), strings.HasPrefix(filepath.Base(name), "oom-"):
		v.Status, v.Diagnosis = resourceVerdict(filepath.Base(name), exit, elapsed)
	case exit == 0:
		v.Status = contract.VerdictSpurious
		v.Diagnosis = &contract.Diagnosis{Reason: "crash_did_not_reproduce"}
	default:
		v.Status = contract.VerdictInconclusive
		v.Diagnosis = &contract.Diagnosis{Reason: "crash_without_sanitizer_report"}
	}
	res.Verdict = v
	return res, writeVerdict(ws, v)
}

// fuzzerTimeout is the -timeout the fuzzer runs with.
const fuzzerTimeout = 10 * time.Second

// resourceVerdict judges a fuzzer timeout or out-of-memory input by its
// replay in a fresh process. libFuzzer runs every input in one process, so
// state the target keeps between runs (a cache that only a timer would
// expire) grows until a run is slow or memory runs out; an input that then
// runs cleanly and quickly on its own is that growth, not a hang or a
// blow-up of the input.
func resourceVerdict(base string, exit int, elapsed time.Duration) (contract.VerdictStatus, *contract.Diagnosis) {
	if exit == 0 && elapsed < fuzzerTimeout/2 {
		return contract.VerdictSpurious, &contract.Diagnosis{Reason: "fuzzer_resource_limit_not_reproduced: the input ran cleanly in " + elapsed.Round(time.Millisecond).String() + " in a fresh process (state kept between fuzzer runs?)"}
	}
	if strings.HasPrefix(base, "oom-") {
		return contract.VerdictInconclusive, &contract.Diagnosis{Reason: "fuzzer_out_of_memory"}
	}
	return contract.VerdictInconclusive, &contract.Diagnosis{Reason: "fuzzer_timeout"}
}
