package chain

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// sinkSite is one sink reached by a function parameter, or by a caller's
// argument, in the interprocedural pass.
type sinkSite struct {
	Function string `json:"function"`
	Line     int    `json:"line"`
	Sink     string `json:"sink"`
	Class    string `json:"class"`
	Effect   string `json:"effect"`
	Role     string `json:"role"`
	Arg      string `json:"arg,omitempty"`
	// Guarded and Compared are the callee's signals on the parameter path:
	// a named guard in the callee, and a comparison the parameter value
	// fed. They travel with the summary to the caller's call site.
	Guarded  bool `json:"guarded,omitempty"`
	Compared bool `json:"compared,omitempty"`
}

// funcSummary is what a function does with its parameters and return:
// which parameters reach which sinks, and where the return value comes
// from. It is the unit the interprocedural fixed point propagates.
type funcSummary struct {
	ParamSinks map[int][]sinkSite
	Return     *srcHit
}

func (s *funcSummary) addParamSink(param int, site sinkSite) bool {
	if s.ParamSinks == nil {
		s.ParamSinks = map[int][]sinkSite{}
	}
	for i := range s.ParamSinks[param] {
		x := &s.ParamSinks[param][i]
		if x.Function == site.Function && x.Line == site.Line &&
			x.Sink == site.Sink && x.Class == site.Class && x.Role == site.Role {
			changed := false
			if site.Guarded && !x.Guarded {
				x.Guarded, changed = true, true
			}
			if site.Compared && !x.Compared {
				x.Compared, changed = true, true
			}
			return changed
		}
	}
	s.ParamSinks[param] = append(s.ParamSinks[param], site)
	return true
}

func mergeSummary(dst, src *funcSummary) bool {
	changed := false
	for p, sites := range src.ParamSinks {
		for _, site := range sites {
			if dst.addParamSink(p, site) {
				changed = true
			}
		}
	}
	if dst.Return == nil && src.Return != nil {
		r := *src.Return
		dst.Return = &r
		changed = true
	}
	return changed
}

// candidateFromSite reports a call site whose argument carries a named
// source into a callee parameter that reaches the recorded sink.
func candidateFromSite(fn *irFunc, line int, h srcHit, site sinkSite, cat *Catalog, only map[string]bool, guarded bool) Candidate {
	sf := SinkFeature{Class: site.Class, Effect: site.Effect}
	c := mkCandidate(fn, line, h, site.Sink, sf, site.Role, site.Arg, cat, only, guarded)
	c.SinkFunction = site.Function
	c.SinkLine = site.Line
	c.Guarded = c.Guarded || site.Guarded
	c.Compared = c.Compared || site.Compared
	c.Note = "callee " + site.Function
	return c
}

// scanInterprocedural runs the per-function scans to a fixed point over the
// call graph. Summaries only grow, so the loop terminates; the final pass
// uses the stable summaries.
func scanInterprocedural(fns []*irFunc, b *Binding, cat *Catalog, only map[string]bool) []Candidate {
	if len(fns) == 0 {
		return nil
	}
	summaries := make(map[string]*funcSummary, len(fns))
	for _, fn := range fns {
		summaries[fn.name] = &funcSummary{ParamSinks: map[int][]sinkSite{}}
	}
	for iter := 0; iter < 200; iter++ {
		changed := false
		for _, fn := range fns {
			_, sum := scanFunction(fn, b, cat, only, summaries)
			if mergeSummary(summaries[fn.name], sum) {
				changed = true
			}
		}
		if !changed {
			break
		}
	}
	var out []Candidate
	for _, fn := range fns {
		cs, _ := scanFunction(fn, b, cat, only, summaries)
		out = append(out, cs...)
	}
	return dedupe(out)
}

// ScanIR scans an LLVM IR file. sourcePath is used for diagnostics when the
// IR carries no debug file. With Interprocedural set, all functions are
// scanned to a fixed point over the call graph.
func ScanIR(irPath, sourcePath string, opts ScanOptions) (ScanResult, error) {
	if opts.Binding == nil {
		return ScanResult{}, fmt.Errorf("chain: no binding")
	}
	res := ScanResult{File: sourcePath}
	data, err := os.ReadFile(irPath)
	if err != nil {
		return res, err
	}
	fns := parseIR(string(data), sourcePath)
	res.Functions = len(fns)
	only := chainSet(opts.Chains)
	if opts.Interprocedural {
		res.Candidates = scanInterprocedural(fns, opts.Binding, opts.Catalog, only)
	} else {
		for _, fn := range fns {
			cs, _ := scanFunction(fn, opts.Binding, opts.Catalog, only, nil)
			res.Candidates = append(res.Candidates, cs...)
		}
	}
	if opts.Catalog != nil {
		kept := res.Candidates[:0]
		for _, c := range res.Candidates {
			if len(c.Chains) > 0 {
				kept = append(kept, c)
			}
		}
		res.Candidates = kept
	}
	res.Candidates = dedupe(res.Candidates)
	sortCandidates(res.Candidates)
	return res, nil
}

// ScanFiles compiles and links the sources into one LLVM module and scans
// it interprocedurally. The first path is the reported target.
func ScanFiles(paths []string, opts ScanOptions) (ScanResult, error) {
	if len(paths) == 0 {
		return ScanResult{}, fmt.Errorf("chain: no source files")
	}
	if len(paths) == 1 {
		opts.Interprocedural = true
		return ScanFile(paths[0], opts)
	}
	var inputs []string
	var temps []string
	cleanup := func() {
		for _, t := range temps {
			os.Remove(t)
		}
	}
	defer cleanup()
	for _, p := range paths {
		ir, err := compileIR(p, opts)
		if err != nil {
			return ScanResult{File: paths[0]}, err
		}
		temps = append(temps, ir)
		inputs = append(inputs, ir)
	}
	linked, err := os.CreateTemp("", "countersign-chain-link-*.ll")
	if err != nil {
		return ScanResult{File: paths[0]}, err
	}
	linked.Close()
	defer os.Remove(linked.Name())
	linker := opts.LLVMLink
	if linker == "" {
		linker = "llvm-link"
	}
	args := append([]string{"-S", "-o", linked.Name()}, inputs...)
	cmd := exec.Command(linker, args...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		return ScanResult{File: paths[0]}, fmt.Errorf("llvm-link: %s: %s", strings.Join(args, " "), clip(out.String(), 4000))
	}
	opts.Interprocedural = true
	return ScanIR(linked.Name(), paths[0], opts)
}
