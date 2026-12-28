package fuzzexport

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/fooexec/countersign/internal/contract"
	"github.com/fooexec/countersign/internal/sandbox"
)

// Options of a fuzzing run.
type Options struct {
	// FuzzTime is how long each target is fuzzed (default 30s).
	FuzzTime time.Duration
	// Property limits the run to one property ("" for all specs).
	Property string
	// Overlay adds files to the package directory for the build (base name
	// to contents), e.g. the agent's spec file.
	Overlay map[string][]byte
}

// Result is what fuzzing one target found.
type Result struct {
	Property string `json:"property"`
	Fuzz     string `json:"fuzz"`
	// Status: "violated" (the fuzzer found a failing input), "held" (none
	// within the time), "error" (the target did not run).
	Status  string  `json:"status"`
	Seconds float64 `json:"seconds"`
	Execs   string  `json:"execs,omitempty"`
	// Message is the failure the target reported (the spec false, a panic).
	Message string `json:"message,omitempty"`
	// Input is the failing input in Go's corpus format; Corpus is the path
	// of its copy in the workspace, under testdata/fuzz/<target>/.
	Input  string `json:"input,omitempty"`
	Corpus string `json:"corpus,omitempty"`
	// Reproduce says how to rerun it in the package.
	Reproduce string `json:"reproduce,omitempty"`
	// Class says where the spec failed: "false@<line>" (the line of the
	// spec's return that gave false), "panic@<function>:<line>". A run
	// goes on after a failure and reports each class once (#355).
	Class string `json:"class,omitempty"`
	// Seed is the seed corpus entry that failed ("seed#3"), when the spec
	// was false before the fuzzer mutated anything; Input is then that
	// entry's f.Add arguments. seed#0 is all zeros.
	Seed string `json:"seed,omitempty"`
}

var (
	failingRe = regexp.MustCompile(`Failing input written to (testdata/fuzz/\S+)`)
	seedRe    = regexp.MustCompile(`failure while testing seed corpus entry: \S+/(seed#(\d+))`)
	reportRe  = regexp.MustCompile(`(countersign: \S+ is false|panic: .*)`)
	execsRe   = regexp.MustCompile(`execs: (\d+)`)
	classRe   = regexp.MustCompile(`\[class ([^\]]+)\]`)
)

// Run exports the spec properties of pkg in the workspace as fuzz targets,
// builds them with coverage instrumentation (through an overlay: nothing
// is written into the package) and fuzzes each in the sandbox. Results go
// to <workspace>/fuzz/, with the generated test file and the failing
// inputs, so a finding can be replayed with `go test` in the package.
func Run(ws contract.Workspace, root, pkg string, opts Options) ([]Result, []Skipped, error) {
	if opts.FuzzTime == 0 {
		opts.FuzzTime = 30 * time.Second
	}
	props, err := ws.Properties()
	if err != nil {
		return nil, nil, err
	}
	var specs []Spec
	for _, p := range props {
		if opts.Property != "" && p.ID != opts.Property {
			continue
		}
		t, err := ws.Target(p.Target)
		if err != nil || t.Package != pkg {
			continue
		}
		switch {
		case p.Kind == contract.KindPostcondition && p.Spec != nil:
			specs = append(specs, Spec{Property: p.ID, Kind: p.Kind, Spec: p.Spec.GoFunc, Target: t.Func})
		case p.Kind == contract.KindSequence:
			// A sequence spec is its own target.
			specs = append(specs, Spec{Property: p.ID, Kind: p.Kind, Spec: t.Func})
		}
	}
	if len(specs) == 0 {
		return nil, nil, fmt.Errorf("fuzz: no spec properties of %s in the workspace", pkg)
	}
	dir, err := pkgDir(root, pkg)
	if err != nil {
		return nil, nil, err
	}
	overlay := map[string][]byte{}
	files := map[string][]byte{}
	for name, b := range opts.Overlay {
		overlay[filepath.Join(dir, name)] = b
		files[name] = b
	}
	src, instrumented, targets, skipped, err := ExportAll(root, pkg, overlay, specs)
	if err != nil || len(targets) == 0 {
		return nil, skipped, err
	}
	files[FileName] = []byte(src)
	for name, b := range instrumented {
		files[name] = b
	}
	outDir := filepath.Join(ws.Root, "fuzz")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, skipped, err
	}
	if err := os.WriteFile(filepath.Join(outDir, FileName), []byte(src), 0o644); err != nil {
		return nil, skipped, err
	}
	bin := filepath.Join(outDir, "fuzz.test")
	// -fuzz at build time instruments the package for coverage guidance.
	stderr, exit, err := sandbox.BuildTest(root, pkg, dir, files, bin, "-fuzz=^FuzzCountersign_")
	if err != nil {
		return nil, skipped, err
	}
	if exit != 0 {
		return nil, skipped, fmt.Errorf("fuzz: the generated targets do not build:\n%s", stderr)
	}
	lim := sandbox.Default
	lim.Wall = opts.FuzzTime + 2*time.Minute
	lim.CPUSeconds = int64(opts.FuzzTime.Seconds())*int64(runtime.NumCPU()+1) + 120
	var results []Result
	for _, t := range targets {
		// After a failure the target is fuzzed again for the time left,
		// with the classes found so far passing, so that one class does not
		// hide the others (#355).
		var seen []string
		left := opts.FuzzTime
		for round := 0; round < maxClasses; round++ {
			r := fuzzOnce(bin, dir, ws, src, pkg, t, left, seen, lim)
			left -= time.Duration(r.Seconds * float64(time.Second))
			if r.Status != "violated" || r.Class == "" || slices.Contains(seen, r.Class) {
				if round == 0 || r.Status == "error" {
					if err := writeResult(outDir, t.Property, round, r); err != nil {
						return results, skipped, err
					}
					results = append(results, r)
				}
				break
			}
			if err := writeResult(outDir, t.Property, round, r); err != nil {
				return results, skipped, err
			}
			results = append(results, r)
			seen = append(seen, r.Class)
			if left < time.Second {
				break
			}
		}
	}
	return results, skipped, nil
}

// maxClasses bounds the failure classes reported per spec.
const maxClasses = 8

func writeResult(outDir, prop string, round int, r Result) error {
	name := prop + ".json"
	if round > 0 {
		name = fmt.Sprintf("%s.%d.json", prop, round+1)
	}
	b, _ := json.MarshalIndent(r, "", "  ")
	return os.WriteFile(filepath.Join(outDir, name), b, 0o644)
}

// fuzzOnce fuzzes target t for d, the classes seen passing.
func fuzzOnce(bin, dir string, ws contract.Workspace, src, pkg string, t Target, d time.Duration, seen []string, lim sandbox.Limits) Result {
	start := time.Now()
	var env []string
	if len(seen) > 0 {
		env = []string{"COUNTERSIGN_FUZZ_SEEN=" + strings.Join(seen, "\n")}
	}
	stdout, stderr, exit, got, err := sandbox.RunCollect(bin, dir, []string{
		"-test.run=^$", "-test.fuzz=^" + t.Fuzz + "$", "-test.fuzztime=" + d.String(),
		"-test.fuzzcachedir=countersign-fuzzcache"}, env, lim, "testdata/fuzz")
	r := Result{Property: t.Property, Fuzz: t.Fuzz, Seconds: time.Since(start).Seconds()}
	out := stdout + stderr
	if m := execsRe.FindAllStringSubmatch(out, -1); len(m) > 0 {
		r.Execs = m[len(m)-1][1]
	}
	if m := classRe.FindStringSubmatch(out); m != nil {
		r.Class = m[1]
	}
	seenEnv := ""
	if len(seen) > 0 {
		seenEnv = fmt.Sprintf("COUNTERSIGN_FUZZ_SEEN=%q ", strings.Join(seen, "\n"))
	}
	sm := seedRe.FindStringSubmatch(out)
	switch m := failingRe.FindStringSubmatch(out); {
	case err != nil:
		r.Status, r.Message = "error", err.Error()
	case m == nil && sm != nil && reportRe.MatchString(out):
		// A seed corpus entry (#290) made the spec false: Go reports
		// it without writing a corpus file.
		r.Status, r.Seed = "violated", sm[1]
		n, _ := strconv.Atoi(sm[2])
		r.Input = seedArgs(src, t.Fuzz, n)
		r.Message = failureMessage(out)
		r.Reproduce = fmt.Sprintf("copy %s into %s, then: %sgo test -run='%s/%s' %s",
			filepath.Join(ws.Root, "fuzz", FileName), dir, seenEnv, t.Fuzz, sm[1], pkg)
	case m != nil:
		r.Status = "violated"
		rel := strings.TrimPrefix(m[1], "testdata/fuzz/")
		r.Input = string(got[rel])
		r.Corpus = filepath.Join("fuzz", "testdata", "fuzz", rel)
		if err := os.MkdirAll(filepath.Dir(filepath.Join(ws.Root, r.Corpus)), 0o755); err == nil {
			os.WriteFile(filepath.Join(ws.Root, r.Corpus), got[rel], 0o644)
		}
		r.Message = failureMessage(out)
		r.Reproduce = fmt.Sprintf("copy %s and %s into %s, then: go test -run='%s/%s' %s",
			filepath.Join(ws.Root, "fuzz", FileName), filepath.Join(ws.Root, r.Corpus), filepath.Join(dir, "testdata", "fuzz", t.Fuzz)+"/", t.Fuzz, filepath.Base(rel), pkg)
	case exit == 0 || timedOut(out):
		r.Status = "held"
	default:
		r.Status, r.Message = "error", lastLines(out, 6)
	}
	return r
}

// timedOut says whether a run without a failing input ended with Go's
// "context deadline exceeded" when -fuzztime ran out (a quirk of the
// fuzzer, not a finding).
func timedOut(out string) bool {
	return strings.Contains(out, "context deadline exceeded") && !strings.Contains(out, "Failing input")
}

// failureMessage is what the failing target reported: its t.Fatalf line or
// the panic.
func failureMessage(out string) string {
	if m := reportRe.FindString(out); m != "" {
		return m
	}
	return lastLines(out, 4)
}

func lastLines(s string, n int) string {
	ls := strings.Split(strings.TrimSpace(s), "\n")
	if len(ls) > n {
		ls = ls[len(ls)-n:]
	}
	return strings.Join(ls, "\n")
}

func pkgDir(root, pkg string) (string, error) {
	cmd := exec.Command("go", "list", "-f", "{{.Dir}}", pkg)
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("go list %s: %v", pkg, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// seedArgs is the argument list of the n-th f.Add of target fuzz in the
// generated source.
func seedArgs(src, fuzz string, n int) string {
	i := strings.Index(src, "func "+fuzz+"(f *testing.F) {")
	if i < 0 {
		return ""
	}
	k := 0
	for _, l := range strings.Split(src[i:], "\n")[1:] {
		l = strings.TrimSpace(l)
		if !strings.HasPrefix(l, "f.Add(") {
			break
		}
		if k == n {
			return strings.TrimSuffix(strings.TrimPrefix(l, "f.Add("), ")")
		}
		k++
	}
	return ""
}
