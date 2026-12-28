package chain

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// ScanOptions configure one source file's scan.
type ScanOptions struct {
	Binding *Binding
	Catalog *Catalog
	// Chains limits the report to candidates that instantiate one of these
	// chains. Empty means every chain the binding can instantiate.
	Chains []string
	CFlags []string
	Clang  string
	// IR reads this LLVM IR file instead of compiling the source. Tests
	// use it; a caller can keep the IR of a costly build.
	IR string
	// Interprocedural runs the summary/fixed-point pass over all functions
	// in the IR (and over Lib, when set). The default is the one-function
	// scan that has been the v1 behavior.
	Interprocedural bool
	// Lib are more C files linked into one LLVM module before the scan.
	Lib []string
	// LLVMLink is the llvm-link program (default "llvm-link").
	LLVMLink string
}

// ScanResult is one file's scan.
type ScanResult struct {
	File       string      `json:"file"`
	Functions  int         `json:"functions"`
	Candidates []Candidate `json:"candidates"`
	Diagnostic string      `json:"diagnostic,omitempty"`
}

// Candidate is one source-to-sink site the instantiated features matched.
type Candidate struct {
	File        string   `json:"file"`
	Function    string   `json:"function"`
	Line        int      `json:"line"`
	Chains      []string `json:"chains"`
	Source      string   `json:"source"`
	SourceClass string   `json:"source_class"`
	// SourceNamed is true when the source is a configured reader function;
	// a field or a parameter is not named.
	SourceNamed bool   `json:"source_named"`
	SourceLine  int    `json:"source_line,omitempty"`
	Sink        string `json:"sink"`
	SinkClass   string `json:"sink_class"`
	// SinkFunction and SinkLine are set for an interprocedural candidate:
	// Function/Line are then the caller's call site, and the sink is in
	// SinkFunction.
	SinkFunction string `json:"sink_function,omitempty"`
	SinkLine     int    `json:"sink_line,omitempty"`
	Effect       string `json:"effect"`
	Role         string `json:"role"`
	Arg          string `json:"arg,omitempty"`
	Score        int    `json:"score"`
	Guarded      bool   `json:"guarded"`
	Compared     bool   `json:"compared"`
	Note         string `json:"note,omitempty"`
	// loc is the source location key used to carry a comparison to later
	// loads of the same field; it is internal and not reported.
	loc string
}

// CompileError is a source that did not reach LLVM IR.
type CompileError struct {
	Cmd    []string
	Output string
}

func (e *CompileError) Error() string {
	return "clang: " + strings.Join(e.Cmd, " ") + ": " + e.Output
}

// ScanFile compiles a C file to LLVM IR (unless opts.IR is set) and looks
// for instantiated source-to-sink paths in every function.
func ScanFile(path string, opts ScanOptions) (ScanResult, error) {
	if opts.Binding == nil {
		return ScanResult{}, fmt.Errorf("chain: no binding")
	}
	ir := opts.IR
	if ir == "" {
		var err error
		ir, err = compileIR(path, opts)
		if err != nil {
			return ScanResult{File: path}, err
		}
		defer os.Remove(ir)
	}
	return ScanIR(ir, path, opts)
}

func chainSet(ids []string) map[string]bool {
	if len(ids) == 0 {
		return nil
	}
	m := map[string]bool{}
	for _, id := range ids {
		m[id] = true
	}
	return m
}

func compileIR(path string, opts ScanOptions) (string, error) {
	clang := opts.Clang
	if clang == "" {
		clang = "clang"
	}
	tmp, err := os.CreateTemp("", "countersign-chain-*.ll")
	if err != nil {
		return "", err
	}
	tmp.Close()
	args := []string{"-S", "-emit-llvm", "-O0", "-g", "-Xclang", "-disable-O0-optnone"}
	args = append(args, opts.CFlags...)
	args = append(args, "-o", tmp.Name(), path)
	cmd := exec.Command(clang, args...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		os.Remove(tmp.Name())
		return "", &CompileError{Cmd: append([]string{clang}, args...), Output: clip(out.String(), 4000)}
	}
	return tmp.Name(), nil
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "\n[... cut]"
}

// ---- IR model ----

type irFunc struct {
	name       string
	file       string
	line       int
	params     map[string]string // SSA name -> LLVM type (ptr, i32, ...)
	paramOrder []string          // parameter SSA names in call order
	insts      []irInst
}

type irInst struct {
	op     string
	result string
	rhs    string
	line   int
	file   string
	// field is the struct or union member a getelementptr addresses, resolved
	// from the debug metadata when the field count matches the LLVM type.
	field string
}

// srcHit is what an SSA value carries: the source classes and the site
// that produced it.
type srcHit struct {
	classes  []string
	name     string
	line     int
	named    bool // a named reader; a field loaded through a pointer is not
	compared bool // the value, or a value it came from, fed a comparison
	// params are the function parameters the value came from, in order.
	// Such a value is a summary input, not a candidate source; the caller's
	// argument is what decides whether it becomes a candidate. A value
	// mixed from several parameters (offset + size) carries all of them.
	params []int
	// loc identifies the memory location a field read came from: the base
	// provenance and the member name (or the normalized GEP when the name
	// is unknown). A comparison on one load guards a later load of the same
	// location unless a store cleared it.
	loc string
}

// mergeHits combines two taint origins. The name and line stay the first
// one; classes and parameters are unioned; named and compared are ORed.
func mergeHits(a, b srcHit) srcHit {
	out := a
	if out.name == "" {
		out.name = b.name
	}
	if out.line == 0 {
		out.line = b.line
	}
	if out.loc == "" {
		out.loc = b.loc
	}
	out.named = out.named || b.named
	out.compared = out.compared || b.compared
	for _, c := range b.classes {
		out.classes = appendUnique(out.classes, c)
	}
	for _, p := range b.params {
		out.params = appendUniqueInt(out.params, p)
	}
	return out
}

func appendUniqueInt(xs []int, x int) []int {
	for _, y := range xs {
		if y == x {
			return xs
		}
	}
	return append(xs, x)
}

// gepKey normalizes a getelementptr's text so two GEPs of the same type
// and member share a location key even when they are loaded through
// different SSA base names.
func gepKey(rhs string) string {
	if i := strings.Index(rhs, ", !dbg"); i >= 0 {
		rhs = rhs[:i]
	}
	rhs = strings.Join(strings.Fields(rhs), " ")
	if i := strings.Index(rhs, ", ptr "); i >= 0 {
		rest := rhs[i+len(", ptr "):]
		end := 0
		for end < len(rest) && rest[end] != ',' && rest[end] != ' ' {
			end++
		}
		rhs = rhs[:i+len(", ptr ")] + "%base" + rest[end:]
	}
	return rhs
}

func parseIR(text, sourcePath string) []*irFunc {
	md := parseMetadata(text)
	llvmFields := llvmStructFieldCounts(text)
	var fns []*irFunc
	var cur *irFunc
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimRight(stripComment(raw), " \t\r")
		if cur == nil {
			m := defineRE.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			cur = &irFunc{name: m[2], params: map[string]string{}}
			if m[4] != "" {
				cur.line, cur.file = md.loc(m[4])
			}
			if cur.file == "" {
				cur.file = sourcePath
			}
			for _, p := range splitTop(m[3]) {
				name, typ := parseParam(p)
				if name != "" {
					cur.params[name] = typ
					cur.paramOrder = append(cur.paramOrder, name)
				}
			}
			continue
		}
		if strings.HasPrefix(line, "}") {
			fns = append(fns, cur)
			cur = nil
			continue
		}
		line = strings.TrimSpace(line)
		if line == "" || strings.HasSuffix(line, ":") {
			continue
		}
		result, rhs := "", line
		if strings.HasPrefix(line, "%") {
			if i := strings.Index(line, " = "); i > 0 {
				result, rhs = strings.TrimSpace(line[:i]), strings.TrimSpace(line[i+3:])
			}
		}
		op := firstWord(rhs)
		for _, p := range []string{"tail", "musttail", "notail"} {
			if op == p {
				rhs = strings.TrimSpace(rhs[len(p):])
				op = firstWord(rhs)
				break
			}
		}
		ln, file := cur.line, cur.file
		if id := dbgID(line); id != "" {
			if l, f := md.loc(id); l != 0 {
				ln = l
				if f != "" {
					file = f
				}
			}
		}
		cur.insts = append(cur.insts, irInst{op: op, result: result, rhs: rhs, line: ln, file: file, field: md.gepField(rhs, llvmFields)})
	}
	if cur != nil {
		fns = append(fns, cur)
	}
	return fns
}

var defineRE = regexp.MustCompile(`^define\s+(.+?)\s+@([\w.$]+)\((.*?)\)\s*(?:#\d+\s*)?(?:!dbg\s+!(\d+))?\s*\{`)

func parseParam(p string) (name, typ string) {
	p = strings.TrimSpace(p)
	i := strings.Index(p, "%")
	if i < 0 {
		return "", ""
	}
	name = ssaRE.FindString(p[i:])
	head := strings.Fields(strings.TrimSpace(p[:i]))
	// The type is the first token; the rest are attributes (noundef,
	// signext, ptr, ...).
	if len(head) > 0 {
		typ = head[0]
	}
	if typ == "noundef" || typ == "signext" || typ == "zeroext" {
		typ = head[len(head)-1]
	}
	return
}

var ssaRE = regexp.MustCompile(`%[A-Za-z0-9_.$-]+`)

// loadType returns the loaded type in "load <ty>, ptr %p": "ptr", "i32",
// or the first token of an aggregate.
func loadType(rhs string) string {
	rest := strings.TrimSpace(strings.TrimPrefix(rhs, "load"))
	rest = strings.TrimSpace(strings.TrimPrefix(rest, "volatile"))
	if i := strings.Index(rest, ","); i >= 0 {
		rest = strings.TrimSpace(rest[:i])
	}
	return firstWord(rest)
}

func firstWord(s string) string {
	if i := strings.IndexAny(s, " \t"); i >= 0 {
		return s[:i]
	}
	return s
}

// ---- scan ----

func scanFunction(fn *irFunc, b *Binding, cat *Catalog, only map[string]bool, callees map[string]*funcSummary) ([]Candidate, *funcSummary) {
	sum := &funcSummary{ParamSinks: map[int][]sinkSite{}}
	taint := map[string]srcHit{}
	gepIdx := map[string]srcHit{}
	gepField := map[string]string{}
	gepText := map[string]string{}
	cmp := map[string]bool{}
	// At -O0 a local is an alloca with a store and a load. Without opt's
	// mem2reg, the scanner keeps a tiny memory model for allocas so a
	// value carried through a local does not lose its taint.
	allocas := map[string]bool{}
	ptrBase := map[string]string{}
	mem := map[string]srcHit{}
	loadedFrom := map[string]string{}
	// comparedOrigins records that some value with a source origin fed a
	// comparison. The guard may come after the size was computed (the
	// usual C order: dest_len = count * 2; if (count != expected) ...), so
	// a forward flag alone would miss it.
	comparedOrigins := map[string]bool{}
	root := func(ptr string) string {
		for i := 0; i < 8; i++ {
			b, ok := ptrBase[ptr]
			if !ok || b == ptr {
				return ptr
			}
			ptr = b
		}
		return ptr
	}
	for i, name := range fn.paramOrder {
		if fn.params[name] == "ptr" {
			// A pointer parameter is still a source in its own right
			// (attacker memory), as in the intraprocedural scan.
			taint[name] = srcHit{classes: []string{"packet-bytes", "parameter-pointer"}, name: "parameter " + name, line: fn.line}
			continue
		}
		// An integer parameter is a summary input: only a caller's
		// argument decides whether it carries a source.
		taint[name] = srcHit{classes: []string{"parameter"}, name: "parameter " + name, line: fn.line, params: []int{i}}
	}
	srcReg := b.SourceRegistry()
	sinkReg := b.SinkRegistry()
	guardReg := b.GuardRegistry()
	guarded := false
	var out []Candidate
	for _, in := range fn.insts {
		switch in.op {
		case "call", "invoke":
			callee, args, ok := parseCall(in.rhs)
			if !ok {
				continue
			}
			if len(lookupName(guardReg, callee)) > 0 {
				guarded = true
			}
			named := false
			if in.result != "" {
				if classes := lookupName(srcReg, callee); len(classes) > 0 {
					taint[in.result] = srcHit{classes: classes, name: callee, line: in.line, named: true}
					named = true
				}
			}
			if cs := callees[callee]; cs != nil {
				// A caller argument that reaches a callee parameter which
				// reaches a sink is a candidate at this call site, or a
				// sink of one of our own parameters when the argument is
				// one of them.
				for i, arg := range args {
					h, ok := argTaint(arg, taint)
					if !ok {
						continue
					}
					for _, site := range cs.ParamSinks[i] {
						// A named source (or a pointer-param field) is
						// a concrete candidate; every parameter origin
						// is also a summary input.
						if h.named || len(h.params) == 0 {
							out = append(out, candidateFromSite(fn, in.line, h, site, cat, only, guarded))
						}
						for _, p := range h.params {
							sum.addParamSink(p, site)
						}
					}
				}
				// The callee's return carries a named source, or the
				// argument that feeds the returned parameter.
				if in.result != "" && !named && cs.Return != nil {
					var h srcHit
					found := false
					if cs.Return.named || len(cs.Return.params) == 0 {
						h, found = *cs.Return, true
					}
					for _, p := range cs.Return.params {
						if p < 0 || p >= len(args) {
							continue
						}
						if t, ok := argTaint(args[p], taint); ok {
							if !found {
								h, found = t, true
							} else {
								h = mergeHits(h, t)
							}
						}
					}
					if found {
						taint[in.result] = h
					}
				}
			}
			for _, sf := range lookupName(sinkReg, callee) {
				if hit, role, arg, ok := sinkArg(sf, args, taint); ok {
					site := sinkSite{Function: fn.name, Line: in.line, Sink: callee, Class: sf.Class, Effect: sf.Effect, Role: role, Arg: arg, Guarded: guarded, Compared: hit.compared}
					if hit.named || len(hit.params) == 0 {
						out = append(out, mkCandidate(fn, in.line, hit, callee, sf, role, arg, cat, only, guarded))
					}
					for _, p := range hit.params {
						sum.addParamSink(p, site)
					}
				}
			}
		case "alloca":
			if in.result != "" {
				allocas[in.result] = true
			}
		case "load":
			refs := ssaRE.FindAllString(in.rhs, -1)
			if len(refs) == 0 || in.result == "" {
				continue
			}
			ref := refs[len(refs)-1]
			if r := root(ref); allocas[r] {
				loadedFrom[in.result] = r
				if h, ok := mem[r]; ok {
					taint[in.result] = h
				}
				continue
			}
			if h, ok := taint[ref]; ok {
				// A load of an integer through attacker memory is a field
				// read: a length, count, dimension or index. A pointer
				// load keeps the pointer classes so it can be followed.
				typ := loadType(in.rhs)
				fld := gepField[ref]
				loc := ""
				if h.name != "" {
					switch {
					case fld != "":
						loc = h.name + "|" + fld
					case gepText[ref] != "":
						loc = h.name + "|raw:" + gepText[ref]
					}
				}
				if typ != "ptr" {
					name := h.name
					if fld != "" {
						name = "field " + fld + " of " + name
					} else if !strings.HasPrefix(name, "field from ") {
						name = "field from " + name
					}
					h = srcHit{classes: []string{"declared-length", "declared-count", "declared-dimension", "bitstream-index"}, name: name, line: in.line, loc: loc}
					if loc != "" && comparedOrigins["loc|"+loc] {
						h.compared = true
					}
				} else {
					if fld != "" {
						h.name += "." + fld
					}
					h.line = in.line
					h.loc = loc
					if loc != "" && comparedOrigins["loc|"+loc] {
						h.compared = true
					}
				}
				taint[in.result] = h
			}
		case "getelementptr":
			refs := ssaRE.FindAllString(in.rhs, -1)
			if len(refs) == 0 || in.result == "" {
				continue
			}
			base := refs[0]
			tainted := false
			for _, r := range refs[1:] {
				if h, ok := taint[r]; ok {
					taint[in.result] = h
					gepIdx[in.result] = h
					tainted = true
					break
				}
			}
			br := root(base)
			ptrBase[in.result] = br
			if in.field != "" {
				gepField[in.result] = in.field
			}
			gepText[in.result] = gepKey(in.rhs)
			if !tainted {
				allocas[in.result] = allocas[br]
				if h, ok := taint[base]; ok {
					taint[in.result] = h
				}
			}
		case "icmp", "fcmp":
			for _, r := range ssaRE.FindAllString(in.rhs, -1) {
				if h, ok := taint[r]; ok {
					h.compared = true
					if h.loc != "" {
						comparedOrigins["loc|"+h.loc] = true
					} else {
						comparedOrigins[originKey(h.name, h.line)] = true
					}
					taint[r] = h
					if root, ok := loadedFrom[r]; ok {
						if mh, ok := mem[root]; ok {
							mh.compared = true
							mem[root] = mh
						}
					}
					if in.result != "" {
						cmp[in.result] = true
					}
				}
			}
		case "store":
			val, ptr, ok := parseStore(in.rhs)
			if !ok {
				continue
			}
			if r := root(ptr); allocas[r] {
				if val != "" {
					if h, ok := taint[val]; ok {
						mem[r] = h
						continue
					}
				}
				delete(mem, r)
				continue
			}
			// A store to a field invalidates a comparison on an earlier load
			// of that location.
			if bh, ok := taint[ptr]; ok && bh.name != "" {
				loc := ""
				if fld := gepField[ptr]; fld != "" {
					loc = bh.name + "|" + fld
				} else if t := gepText[ptr]; t != "" {
					loc = bh.name + "|raw:" + t
				}
				if loc != "" {
					delete(comparedOrigins, "loc|"+loc)
				}
			}
			// A store through an index read from the stream is the
			// array-store sink; storing a tainted value into a local is
			// not.
			if h, ok := gepIdx[ptr]; ok {
				sf := SinkFeature{Class: "array-store", Kind: "store", Effect: "write"}
				site := sinkSite{Function: fn.name, Line: in.line, Sink: "store", Class: sf.Class, Effect: sf.Effect, Role: "index", Arg: ptr, Guarded: guarded, Compared: h.compared}
				if h.named || len(h.params) == 0 {
					out = append(out, mkCandidate(fn, in.line, h, "store", sf, "index", ptr, cat, only, guarded))
				}
				for _, p := range h.params {
					sum.addParamSink(p, site)
				}
			}
		case "ret":
			if refs := ssaRE.FindAllString(in.rhs, -1); len(refs) > 0 {
				if h, ok := taint[refs[len(refs)-1]]; ok {
					hc := h
					sum.Return = &hc
				}
			}
		default:
			if in.result == "" {
				continue
			}
			var h srcHit
			found := false
			for _, r := range ssaRE.FindAllString(in.rhs, -1) {
				if t, ok := taint[r]; ok {
					if !found {
						h, found = t, true
					} else {
						h = mergeHits(h, t)
					}
				}
			}
			if found {
				taint[in.result] = h
			}
		}
	}
	for i := range out {
		out[i].Guarded = out[i].Guarded || guarded
		if comparedOrigins[originKey(out[i].Source, out[i].SourceLine)] ||
			(out[i].loc != "" && comparedOrigins["loc|"+out[i].loc]) {
			out[i].Compared = true
		}
		out[i].Score = score(out[i])
	}
	return out, sum
}

// sinkArg picks the configured argument and returns the taint reaching it.
func sinkArg(sf SinkFeature, args []string, taint map[string]srcHit) (srcHit, string, string, bool) {
	roles := []string{"size", "arg"}
	for _, role := range roles {
		idx, ok := sf.ArgIndex(role)
		if !ok || idx < 0 || idx >= len(args) {
			continue
		}
		if h, ok := argTaint(args[idx], taint); ok {
			return h, role, args[idx], true
		}
	}
	return srcHit{}, "", "", false
}

func argTaint(arg string, taint map[string]srcHit) (srcHit, bool) {
	var h srcHit
	found := false
	for _, r := range ssaRE.FindAllString(arg, -1) {
		if t, ok := taint[r]; ok {
			if !found {
				h, found = t, true
			} else {
				h = mergeHits(h, t)
			}
		}
	}
	return h, found
}

func mkCandidate(fn *irFunc, line int, h srcHit, sink string, sf SinkFeature, role, arg string, cat *Catalog, only map[string]bool, guarded bool) Candidate {
	classes := h.classes
	srcClass := pickClass(classes, role)
	c := Candidate{
		File:        fn.file,
		Function:    fn.name,
		Line:        line,
		Source:      h.name,
		SourceClass: srcClass,
		SourceNamed: h.named,
		SourceLine:  h.line,
		Sink:        sink,
		SinkClass:   sf.Class,
		Effect:      sf.Effect,
		Role:        role,
		Arg:         arg,
		Guarded:     guarded,
		Compared:    h.compared,
		loc:         h.loc,
	}
	if cat != nil {
		c.Chains = matchingChains(cat, classes, sf.Class, only)
		if len(c.Chains) == 0 {
			return c
		}
	}
	c.Score = score(c)
	return c
}

// pickClass names the source class the way the sink's role reads it: a
// size is a length, an index is a bitstream index, a string argument is
// packet bytes.
func pickClass(classes []string, role string) string {
	prefs := map[string][]string{
		"size":    {"declared-length", "declared-count", "helper-size-return", "declared-dimension"},
		"index":   {"bitstream-index", "declared-count", "declared-dimension"},
		"pointer": {"packet-bytes", "side-data-field"},
		"value":   {"packet-bytes"},
	}
	for _, p := range prefs[role] {
		if contains(classes, p) {
			return p
		}
	}
	if len(classes) > 0 {
		return classes[0]
	}
	return ""
}

func matchingChains(cat *Catalog, srcClasses []string, sinkClass string, only map[string]bool) []string {
	var ids []string
	for _, ch := range cat.Chains {
		if only != nil && !only[ch.ID] {
			continue
		}
		if !intersects(ch.Slots.Source, srcClasses) {
			continue
		}
		if !contains(ch.Slots.Sink, sinkClass) {
			continue
		}
		ids = append(ids, ch.ID)
	}
	sort.Strings(ids)
	return ids
}

func intersects(a, b []string) bool {
	for _, x := range a {
		for _, y := range b {
			if x == y {
				return true
			}
		}
	}
	return false
}

func contains(a []string, x string) bool {
	for _, y := range a {
		if y == x {
			return true
		}
	}
	return false
}

// originKey identifies a source site: the reader (or field) and its line.
func originKey(name string, line int) string {
	return name + "|" + strconv.Itoa(line)
}

func score(c Candidate) int {
	s := 35
	switch c.Role {
	case "size", "index":
		s += 30
	case "pointer":
		s += 10
	case "value":
		s += 3
	}
	switch c.Effect {
	case "write":
		s += 15
	case "free":
		s += 12
	case "alloc":
		s += 10
	case "read":
		s += 5
	}
	switch c.SourceClass {
	case "declared-length", "declared-count", "declared-dimension", "bitstream-index", "helper-size-return":
		s += 15
	case "packet-bytes":
		s += 5
	}
	if c.SourceNamed {
		s += 8 // a named reader is the stronger evidence
	} else {
		s -= 8
	}
	if c.Guarded {
		s -= 15
	}
	if c.Compared {
		s -= 5
	}
	if s < 0 {
		s = 0
	}
	if s > 100 {
		s = 100
	}
	return s
}

func dedupe(cs []Candidate) []Candidate {
	seen := map[string]bool{}
	out := cs[:0]
	for _, c := range cs {
		key := fmt.Sprintf("%s|%s|%s|%d|%s|%s|%s", c.File, c.Function, c.Sink, c.Line, c.SourceClass, c.SinkClass, c.Role)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, c)
	}
	return out
}

func sortCandidates(cs []Candidate) {
	sort.SliceStable(cs, func(i, j int) bool {
		if cs[i].Score != cs[j].Score {
			return cs[i].Score > cs[j].Score
		}
		if cs[i].File != cs[j].File {
			return cs[i].File < cs[j].File
		}
		if cs[i].Function != cs[j].Function {
			return cs[i].Function < cs[j].Function
		}
		return cs[i].Line < cs[j].Line
	})
}

// lookupName is the generic feature lookup, by exact name and then by the
// dot prefix LLVM puts on intrinsics.
func lookupName[T any](m map[string][]T, name string) []T {
	if v, ok := m[name]; ok {
		return v
	}
	var out []T
	for k, v := range m {
		if NameMatches(name, k) {
			out = append(out, v...)
		}
	}
	return out
}

// ---- metadata ----

type mdNode struct {
	kind      string
	tag       string
	name      string
	elements  string
	line      int
	scope     string
	file      string
	filename  string
	directory string
}

type metadata struct {
	nodes map[string]mdNode
	lists map[string][]string
	// members maps a DWARF composite type name to its member names in
	// declaration order, the order LLVM's struct field indices follow.
	members map[string][]string
}

var mdLineRE = regexp.MustCompile(`^!(\d+)\s*=\s*(?:distinct\s+)?!([A-Za-z0-9_]+)\((.*)\)\s*$`)
var mdListRE = regexp.MustCompile(`^!(\d+)\s*=\s*!\{([^}]*)\}\s*$`)
var numFieldRE = regexp.MustCompile(`(?:^|,\s*)(line|scope|file):\s*!?(\d+)`)
var strFieldRE = regexp.MustCompile(`(?:^|,\s*)(filename|directory|name):\s*"([^"]*)"`)
var tagFieldRE = regexp.MustCompile(`(?:^|,\s*)tag:\s*(DW_TAG_\w+)`)
var elementsFieldRE = regexp.MustCompile(`(?:^|,\s*)elements:\s*!(\d+)`)
var gepIndexRE = regexp.MustCompile(`i32 (\d+)`)

func parseMetadata(text string) *metadata {
	m := &metadata{nodes: map[string]mdNode{}, lists: map[string][]string{}, members: map[string][]string{}}
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if lm := mdListRE.FindStringSubmatch(line); lm != nil {
			var ids []string
			for _, part := range strings.Split(lm[2], ",") {
				part = strings.TrimSpace(part)
				if part == "" {
					continue
				}
				ids = append(ids, strings.TrimPrefix(part, "!"))
			}
			m.lists[lm[1]] = ids
			continue
		}
		mm := mdLineRE.FindStringSubmatch(line)
		if mm == nil {
			continue
		}
		n := mdNode{kind: mm[2]}
		for _, f := range numFieldRE.FindAllStringSubmatch(mm[3], -1) {
			v, _ := strconv.Atoi(f[2])
			switch f[1] {
			case "line":
				n.line = v
			case "scope":
				n.scope = f[2]
			case "file":
				n.file = f[2]
			}
		}
		for _, f := range strFieldRE.FindAllStringSubmatch(mm[3], -1) {
			switch f[1] {
			case "filename":
				n.filename = f[2]
			case "directory":
				n.directory = f[2]
			case "name":
				n.name = f[2]
			case "tag":
				n.tag = f[2]
			}
		}
		if f := tagFieldRE.FindStringSubmatch(mm[3]); f != nil {
			n.tag = f[1]
		}
		if f := elementsFieldRE.FindStringSubmatch(mm[3]); f != nil {
			n.elements = f[1]
		}
		m.nodes[mm[1]] = n
	}
	for _, n := range m.nodes {
		if n.kind != "DICompositeType" || n.name == "" {
			continue
		}
		if n.tag != "DW_TAG_structure_type" && n.tag != "DW_TAG_union_type" &&
			n.tag != "DW_TAG_class_type" {
			continue
		}
		var names []string
		for _, id := range m.lists[n.elements] {
			e, ok := m.nodes[id]
			if !ok {
				names = append(names, "")
				continue
			}
			if e.kind == "DIDerivedType" && e.tag == "DW_TAG_member" {
				names = append(names, e.name)
			} else {
				// Keep positions aligned with the LLVM struct fields even
				// when an element is not a plain member.
				names = append(names, "")
			}
		}
		if len(names) > 0 {
			m.members[n.name] = names
		}
	}
	return m
}

var typeDefRE = regexp.MustCompile(`^%([\w.$]+)\s*=\s*type\s+(.*)$`)
var metaRefRE = regexp.MustCompile(`%((?:struct|union)\.[\w.$]+)`)

// llvmStructFieldCounts counts the fields of every literal struct type. A
// debug composite that does not line up with the LLVM field count (a
// bitfield storage unit, for example) cannot be resolved by index.
func llvmStructFieldCounts(text string) map[string]int {
	out := map[string]int{}
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimRight(stripComment(raw), " \t\r")
		m := typeDefRE.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		body := strings.TrimSpace(m[2])
		switch {
		case strings.HasPrefix(body, "<{"):
			body = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(body, "<{"), "}>"))
		case strings.HasPrefix(body, "{"):
			body = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(body, "{"), "}"))
		default:
			continue // opaque type
		}
		n := 0
		if body != "" {
			n = len(splitTop(body))
		}
		out["%"+m[1]] = n
	}
	return out
}

// gepField resolves the member a getelementptr addresses. The base type is
// the %struct or %union token before ", ptr", and the member is the second
// constant index (the first is the zero offset into the pointer).
func (m *metadata) gepField(rhs string, llvmFields map[string]int) string {
	if !strings.HasPrefix(rhs, "getelementptr") {
		return ""
	}
	ptr := strings.Index(rhs, ", ptr ")
	if ptr < 0 {
		return ""
	}
	tm := metaRefRE.FindStringSubmatch(rhs[:ptr])
	if tm == nil {
		return ""
	}
	typ := "%" + tm[1]
	name := strings.TrimPrefix(strings.TrimPrefix(tm[1], "struct."), "union.")
	names, ok := m.members[name]
	if !ok {
		return ""
	}
	if cnt, ok := llvmFields[typ]; !ok || cnt != len(names) {
		return ""
	}
	var idxs []int
	for _, im := range gepIndexRE.FindAllStringSubmatch(rhs[ptr:], -1) {
		v, _ := strconv.Atoi(im[1])
		idxs = append(idxs, v)
	}
	if len(idxs) < 2 || idxs[1] < 0 || idxs[1] >= len(names) {
		return ""
	}
	return names[idxs[1]]
}

// loc resolves a DILocation id to a line and a file.
func (m *metadata) loc(id string) (int, string) {
	n, ok := m.nodes[id]
	if !ok {
		return 0, ""
	}
	return n.line, m.fileOf(n.scope)
}

func (m *metadata) fileOf(scope string) string {
	for i := 0; i < 12 && scope != ""; i++ {
		n, ok := m.nodes[scope]
		if !ok {
			return ""
		}
		if n.kind == "DIFile" {
			return filepath.Join(n.directory, n.filename)
		}
		if n.file != "" {
			if f, ok := m.nodes[n.file]; ok && f.kind == "DIFile" {
				return filepath.Join(f.directory, f.filename)
			}
		}
		scope = n.scope
	}
	return ""
}

func dbgID(line string) string {
	i := strings.Index(line, "!dbg !")
	if i < 0 {
		return ""
	}
	j := i + len("!dbg !")
	k := j
	for k < len(line) && line[k] >= '0' && line[k] <= '9' {
		k++
	}
	return line[j:k]
}

// ---- text helpers ----

func stripComment(s string) string {
	inStr := false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"':
			inStr = !inStr
		case ';':
			if !inStr {
				return s[:i]
			}
		}
	}
	return s
}

func splitTop(s string) []string {
	var out []string
	depth, start := 0, 0
	inStr := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '"':
			inStr = !inStr
		case '(', '[', '{', '<':
			if !inStr {
				depth++
			}
		case ')', ']', '}', '>':
			if !inStr {
				depth--
			}
		case ',':
			if !inStr && depth == 0 {
				out = append(out, strings.TrimSpace(s[start:i]))
				start = i + 1
			}
		}
	}
	if rest := strings.TrimSpace(s[start:]); rest != "" {
		out = append(out, rest)
	}
	return out
}

func parseCall(rhs string) (callee string, args []string, ok bool) {
	s := rhs
	switch {
	case strings.HasPrefix(s, "invoke"):
		s = strings.TrimSpace(s[len("invoke"):])
	case strings.HasPrefix(s, "call"):
		s = strings.TrimSpace(s[len("call"):])
	default:
		return "", nil, false
	}
	at := strings.Index(s, "@")
	if at < 0 {
		return "", nil, false
	}
	j := at + 1
	if j < len(s) && s[j] == '"' {
		k := strings.Index(s[j+1:], `"`)
		if k < 0 {
			return "", nil, false
		}
		callee = s[j+1 : j+1+k]
		j = j + 1 + k + 1
	} else {
		start := j
		for j < len(s) && isNameChar(s[j]) {
			j++
		}
		callee = s[start:j]
	}
	if j >= len(s) || s[j] != '(' {
		return "", nil, false
	}
	end := matching(s, j)
	if end < 0 {
		return "", nil, false
	}
	return callee, splitTop(s[j+1 : end]), true
}

// parseStore splits "store <ty> <val>, ptr <ptr>" into the value (empty for
// a constant) and the destination.
func parseStore(rhs string) (val, ptr string, ok bool) {
	i := strings.LastIndex(rhs, ", ptr ")
	if i < 0 {
		return "", "", false
	}
	if refs := ssaRE.FindAllString(rhs[:i], -1); len(refs) > 0 {
		val = refs[len(refs)-1]
	}
	refs := ssaRE.FindAllString(rhs[i:], -1)
	if len(refs) == 0 {
		return "", "", false
	}
	return val, refs[0], true
}

func isNameChar(c byte) bool {
	return c == '.' || c == '$' || c == '-' || c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func matching(s string, open int) int {
	depth := 0
	inStr := false
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '"':
			inStr = !inStr
		case '(':
			if !inStr {
				depth++
			}
		case ')':
			if !inStr {
				depth--
				if depth == 0 {
					return i
				}
			}
		}
	}
	return -1
}
