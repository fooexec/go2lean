//go:build llvm15 || llvm16 || llvm17 || llvm18 || llvm19 || llvm20 || llvm21 || llvm22 || llvm23

// Package llvm is leanhunter's LLVM frontend: it reads LLVM IR (bitcode or
// text, as clang emits it at -O0 with mem2reg applied) with go-llvm and
// prints each defined function as a Lean model over the LLVM dialect of
// lean-llvm/, whose instruction semantics are VeIR's.
//
// It is built only with one of go-llvm's version tags (-tags llvm18), since
// it links libLLVM through cgo; without one, Available is false.
package llvm

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"tinygo.org/x/go-llvm"

	"github.com/fooexec/leanhunter/internal/oldname"
)

// Available says whether this binary was built with the LLVM frontend.
const Available = true

// Gen is how the search generates one parameter; the shape mirrors
// LeanHunter.LLVM.Search.Gen.
type Gen struct {
	K      string `json:"k"`
	Name   string `json:"name"`
	W      int    `json:"w,omitempty"`
	EB     int    `json:"eb,omitempty"`
	MaxLen int    `json:"maxLen,omitempty"`
	Of     int    `json:"of"`
	// Random: an object's bytes are random (it holds no pointers).
	Random bool `json:"random,omitempty"`
	// Ty is the type of an aggregate passed by value (k "agg").
	Ty any `json:"ty,omitempty"`
}

// Func is one lowered function: its index in the model, how its
// parameters are generated, and what the lowering did not model.
type Func struct {
	Name   string
	Index  int
	Gens   []Gen
	Issues []string
	// Internal is a function only its own file can call (C's static,
	// internal or private linkage): the search's default leaves it out,
	// as the Go line leaves out unexported functions, since its callers'
	// invariants are not in its parameters.
	Internal bool
	// Builtin is a model function leanhunter supplies (C's malloc and free),
	// never a search target.
	Builtin bool
	// Spec is a spec function (#270): marked
	// __attribute__((annotate("leanhunter:spec"))), it returns an int that
	// is non-zero when the property holds; a run where it returns 0 is a
	// violation, as undefined behaviour is.
	Spec bool
	// Consts are the integer constants of the function, which the search
	// tries as values (a magic number guarding a branch).
	Consts []int64
	// Concurrent: the function reaches the concurrency shim (a thread
	// start, a join, a mutex, an atomic), so it runs in the concurrent
	// machine.
	Concurrent bool
}

// Model is a lowered module: its functions and the Lean definitions.
type Model struct {
	Funcs []Func
	// Lean is the body of the model's module: one definition per function
	// and `prog`.
	Lean string
	// Concurrent: the module reaches the concurrency shim, so the search
	// runs the concurrent machine (LeanHunterLLVM.Conc) on main.
	Concurrent bool
	// Havocs say what each havoc site of the model stands for and where
	// ("call foo at a.c:12"), by site index (#500).
	Havocs []string
	// Spans: each defined function's source lines, by name (#503), for
	// -conc-accept-race's "file.c:func".
	Spans map[string]Span
}

// Span is a function's source lines: its file (as debug information names
// it), from its declaration line to its last line of code of its own.
type Span struct {
	File   string
	Lo, Hi int
}

// funcSpan is f's Span: from its subprogram's line to the last line of an
// instruction of its own (not one inlined from another function).
func funcSpan(f llvm.Value) (Span, bool) {
	sp := f.Subprogram()
	if sp.C == nil {
		return Span{}, false
	}
	file := sp.ScopeFile()
	if file.C == nil {
		return Span{}, false
	}
	sn := Span{File: file.FileFilename(), Lo: int(sp.SubprogramLine())}
	sn.Hi = sn.Lo
	for b := f.FirstBasicBlock(); !b.IsNil(); b = llvm.NextBasicBlock(b) {
		for in := b.FirstInstruction(); !in.IsNil(); in = llvm.NextInstruction(in) {
			md := in.InstructionDebugLoc()
			if md.C == nil || md.LocationInlinedAt().C != nil {
				continue
			}
			if line := int(md.LocationLine()); line > sn.Hi {
				sn.Hi = line
			}
		}
	}
	return sn, sn.File != "" && sn.Lo > 0
}

// maxBuf bounds the elements of a generated buffer, unless
// Options.MaxBuf says otherwise.
const maxBuf = 8

// Options say what to lower and how parameters are passed.
type Options struct {
	// MaxBuf bounds the elements of a generated buffer (0: 8). A protocol
	// message needs more: a parser's defect may need several fields.
	MaxBuf int
	// Keep selects the functions to model (all defined functions when nil);
	// a call to any other function is havoc.
	Keep func(name string) bool
	// GoABI reads parameters as TinyGo passes Go values: `x.data`, `x.len`,
	// `x.cap` are a slice (a string has no cap), and the trailing `context`
	// pointer is nil for a plain function.
	GoABI bool
	// NullArith: a nonzero offset applied to the null pointer is undefined
	// behaviour, as in C (#506). Set it only for C that Compile built
	// (at -O0, mem2reg alone), where no getelementptr is hoisted over a
	// null check; an optimised module may compute such an address
	// speculatively, which LLVM allows.
	NullArith bool
	// Callees also lowers the functions the kept ones call or take the
	// address of, transitively (up to maxCallees), so a call into the
	// standard library or TinyGo's runtime runs its code instead of being
	// havoc.
	Callees bool
	// Types are the C types of each function's parameters, from the debug
	// information (ParamTypes): a parameter that is a pointer to a struct
	// is generated as that struct (#269). Used only where the function's
	// parameter count is the IR's.
	Types map[string][]any
}

// specFuncs are the functions llvm.global.annotations marks
// "leanhunter:spec" (clang's __attribute__((annotate(...)))): each entry is
// { ptr @f, ptr @.str, ptr @file, i32 line, ptr args }.
func specFuncs(m llvm.Module, oldErr *error) map[string]bool {
	out := map[string]bool{}
	g := m.NamedGlobal("llvm.global.annotations")
	if g.IsNil() {
		return out
	}
	arr := g.Initializer()
	if arr.IsNil() {
		return out
	}
	for i := 0; i < arr.OperandsCount(); i++ {
		e := arr.Operand(i)
		if e.OperandsCount() < 2 {
			continue
		}
		fn, str := e.Operand(0), e.Operand(1)
		if fn.IsAFunction().IsNil() || str.IsAGlobalVariable().IsNil() {
			continue
		}
		init := str.Initializer()
		if init.IsNil() || !init.IsConstantString() {
			continue
		}
		a := strings.TrimRight(init.ConstGetAsString(), "\x00")
		if a == "leanhunter:spec" || strings.HasPrefix(a, "leanhunter:spec ") {
			out[fn.Name()] = true
		} else if old, now, ok := oldname.Directive(a); ok && *oldErr == nil {
			*oldErr = oldname.DirectiveError(fn.Name(), old, now)
		}
	}
	return out
}

// heapModels are the bodies of the model functions for C's heap, after
// their names: the ops the direct calls lower to (see call).
var heapModels = map[string]string{
	"malloc":  "params := [0], nvals := 2, entry := 0,\n  blocks := #[{ params := [], instrs := #[.op 1 .goAlloc [0]], term := .ret 1 }]",
	"calloc":  "params := [0, 1], nvals := 4, entry := 0,\n  blocks := #[{ params := [], instrs := #[.op 2 (.mul false false false) [0, 1], .op 3 .goAlloc [2]], term := .ret 3 }]",
	"realloc": "params := [0, 1], nvals := 3, entry := 0,\n  blocks := #[{ params := [], instrs := #[.op 2 .realloc [0, 1]], term := .ret 2 }]",
	"free":    "params := [0], nvals := 2, entry := 0,\n  blocks := #[{ params := [], instrs := #[.op 1 .cfree [0]], term := .ret 1 }]",
}

// maxCallees bounds the functions Options.Callees adds.
const maxCallees = 400

// panics are TinyGo's runtime panic helpers, by the core panic they raise.
var panics = map[string]string{
	"runtime.lookupPanic":              "indexOutOfRange",
	"runtime.slicePanic":               "sliceBounds",
	"runtime.sliceToArrayPointerPanic": "sliceBounds",
	"runtime.unsafeSlicePanic":         "sliceBounds",
	"runtime.nilPanic":                 "nilDereference",
	"runtime.nilMapPanic":              "nilMapWrite",
	"runtime.divideByZeroPanic":        "divideByZero",
	"runtime.negativeShiftPanic":       "negativeShift",
	"runtime._panic":                   "explicit",
	"runtime.runtimePanic":             "explicit",
}

// Compile turns a C file into the bitcode the frontend reads: clang at -O0
// without optnone, then mem2reg, so values are SSA registers and memory is
// what the source addresses. A .ll or .bc file is used as it is.
//
// clang keeps debug information (-g): the frontend gives each block its
// source location, so the concurrent machine reports an access at
// `file.c:LINE` (the debug intrinsics themselves are dropped, and a model
// built from a module without debug information reports as before).
//
// flags go to clang: -fwrapv (signed arithmetic wraps, so the IR has no
// nsw and its overflow is no undefined behaviour) for the memory mode.
func Compile(src, dir string, flags ...string) (string, error) {
	switch filepath.Ext(src) {
	case ".ll", ".bc":
		return src, nil
	case ".c":
	default:
		return "", fmt.Errorf("%s: want a .c, .ll or .bc file", src)
	}
	base := filepath.Join(dir, strings.TrimSuffix(filepath.Base(src), ".c"))
	run := func(name string, args ...string) error {
		out, err := exec.Command(name, args...).CombinedOutput()
		if err != nil {
			return fmt.Errorf("%s: %v\n%s", name, err, out)
		}
		return nil
	}
	args := append([]string{"-O0", "-Xclang", "-disable-O0-optnone", "-g", "-emit-llvm", "-c"}, flags...)
	if err := run("clang", append(args, src, "-o", base+".O0.bc")...); err != nil {
		return "", err
	}
	if err := run("opt", "-passes=mem2reg", base+".O0.bc", "-o", base+".bc"); err != nil {
		return "", err
	}
	return base + ".bc", nil
}

// CompileAll compiles several C files with the same flags and links them
// into one module (a library of many files, with the spec file first), so
// a call from one file into another runs the callee's code. Each file's
// static functions stay its own (llvm-link renames clashing ones).
func CompileAll(srcs []string, dir string, flags ...string) (string, error) {
	if len(srcs) == 1 {
		return Compile(srcs[0], dir, flags...)
	}
	var parts []string
	for i, src := range srcs {
		if filepath.Ext(src) != ".c" {
			return "", fmt.Errorf("%s: want a .c file", src)
		}
		out := filepath.Join(dir, fmt.Sprintf("part%03d_%s.O0.bc", i, strings.TrimSuffix(filepath.Base(src), ".c")))
		args := append([]string{"-O0", "-Xclang", "-disable-O0-optnone", "-g", "-emit-llvm", "-c"}, flags...)
		if b, err := exec.Command("clang", append(args, src, "-o", out)...).CombinedOutput(); err != nil {
			return "", fmt.Errorf("clang %s: %v\n%s", src, err, b)
		}
		parts = append(parts, out)
	}
	base := filepath.Join(dir, strings.TrimSuffix(filepath.Base(srcs[0]), ".c"))
	if b, err := exec.Command("llvm-link", append(parts, "-o", base+".linked.bc")...).CombinedOutput(); err != nil {
		return "", fmt.Errorf("llvm-link: %v\n%s", err, b)
	}
	if b, err := exec.Command("opt", "-passes=mem2reg", base+".linked.bc", "-o", base+".bc").CombinedOutput(); err != nil {
		return "", fmt.Errorf("opt: %v\n%s", err, b)
	}
	return base + ".bc", nil
}

// Load reads bitcode or IR text and lowers the defined functions opts keeps.
func Load(path string, opts Options) (*Model, error) {
	ctx := llvm.NewContext()
	buf, err := llvm.NewMemoryBufferFromFile(path)
	if err != nil {
		return nil, err
	}
	m, err := ctx.ParseIR(buf)
	if err != nil {
		return nil, err
	}
	l := &lowerer{td: llvm.NewTargetData(m.DataLayout()), fids: map[string]int{}, opts: opts, globalIdx: map[string]int{},
		calls: map[int][]int{}, indirect: map[int]bool{}}
	var defs []llvm.Value
	spans := map[string]Span{}
	for f := m.FirstFunction(); !f.IsNil(); f = llvm.NextFunction(f) {
		if !f.IsDeclaration() {
			if sn, ok := funcSpan(f); ok {
				spans[f.Name()] = sn
			}
		}
		if !f.IsDeclaration() && (opts.Keep == nil || opts.Keep(f.Name())) {
			l.fids[f.Name()] = len(defs)
			defs = append(defs, f)
		}
	}
	// C's heap functions the module declares get a model function each
	// (heapModels, #269), so that a pointer to one, as cJSON's hooks table
	// holds (global_hooks = { malloc, free, realloc }), resolves to it.
	var synth []string
	for f := m.FirstFunction(); !f.IsNil(); f = llvm.NextFunction(f) {
		if _, ok := heapModels[f.Name()]; ok && f.IsDeclaration() {
			if _, defined := l.fids[f.Name()]; !defined {
				synth = append(synth, f.Name())
			}
		}
	}
	if opts.Callees {
		// Breadth first, so the functions closest to the kept ones come
		// first when the bound cuts.
		roots := len(defs)
		for i := 0; i < len(defs) && len(defs)-roots < maxCallees; i++ {
			for _, g := range referenced(defs[i]) {
				name := g.Name()
				if _, ok := l.fids[name]; ok || g.IsDeclaration() || len(defs)-roots >= maxCallees {
					continue
				}
				if _, ok := panics[name]; ok || name == "runtime.alloc" || strings.HasPrefix(name, "llvm.") {
					continue
				}
				l.fids[name] = len(defs)
				defs = append(defs, g)
			}
		}
	}
	for k, name := range synth {
		l.fids[name] = len(defs) + k
	}
	var oldErr error
	specs := specFuncs(m, &oldErr)
	if oldErr != nil {
		return nil, oldErr
	}
	model := &Model{}
	var b strings.Builder
	var names []string
	texts := make([]string, len(defs))
	for i, f := range defs {
		text, fn := l.function(f, i)
		fn.Spec = specs[f.Name()]
		model.Funcs = append(model.Funcs, fn)
		texts[i] = text
		names = append(names, fmt.Sprintf("f%d", i))
	}
	for i := range syncClosure(l.calls, l.indirect, l.fnTable, model.Funcs[:len(defs)]) {
		texts[i] = strings.Replace(texts[i], "sync := false,", "sync := true,", 1)
	}
	for _, text := range texts {
		b.WriteString(text)
	}
	for k, name := range synth {
		i := len(defs) + k
		fmt.Fprintf(&b, "def f%d : LeanHunter.LLVM.Func := {\n  name := %q, %s }\n\n", i, name, heapModels[name])
		model.Funcs = append(model.Funcs, Func{Name: name, Index: i, Builtin: true})
		names = append(names, fmt.Sprintf("f%d", i))
	}
	tbl := make([]string, len(l.fnTable))
	for i, e := range l.fnTable {
		tbl[i] = fmt.Sprintf("(%d, %d)", e[0], e[1])
	}
	model.Lean = fmt.Sprintf("def fnTable : List (Nat × Nat) := [%s]\n\n", strings.Join(tbl, ", ")) + b.String()
	b.Reset()
	widths := make([]string, len(l.havoc))
	for i, w := range l.havoc {
		widths[i] = fmt.Sprint(w)
	}
	fmt.Fprintf(&b, "def prog : LeanHunter.LLVM.Prog := { funcs := #[%s], havocWidths := #[%s] }\n\n",
		strings.Join(names, ", "), strings.Join(widths, ", "))
	// One definition per global, its bytes as hex: the module of a
	// package that pulls in the standard library has hundreds.
	var gs []string
	for i, g := range l.globals {
		end := len(g.bytes)
		for end > 0 && g.bytes[end-1] == 0 {
			end-- // trailing zeros are implied by the size
		}
		rs := make([]string, len(g.relocs))
		for k, r := range g.relocs {
			rs[k] = fmt.Sprintf("(%d, %d, %s)", r[0], r[1], lint(r[2]))
		}
		fmt.Fprintf(&b, "def g%d : LeanHunter.LLVM.GlobalInit := { size := %d, bytes := LeanHunter.LLVM.hexBytes %q, relocs := [%s] }\n",
			i, g.size, hex.EncodeToString(g.bytes[:end]), strings.Join(rs, ", "))
		gs = append(gs, fmt.Sprintf("g%d", i))
	}
	fmt.Fprintf(&b, "\ndef globals : List LeanHunter.LLVM.GlobalInit := #[%s].toList\n", strings.Join(gs, ", "))
	model.Lean += b.String()
	model.Concurrent = l.concurrent
	model.Havocs = l.havocWhat
	model.Spans = spans
	return model, nil
}

// WriteModule writes the model as module `LeanHunter.Generated.llvm.<key>`.
func WriteModule(model *Model, leanDir, key string) error {
	dir := filepath.Join(leanDir, "LeanHunter", "Generated", "llvm")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	mod := "LeanHunter.Generated.llvm." + key
	// Functions of the standard library and the runtime are long array
	// literals: raise the elaborator's depth and step limits for them.
	src := fmt.Sprintf("import LeanHunterLLVM.Dialect\n\nnamespace %s\n\nopen LeanHunter.SSA LeanHunter.LLVM\n\nset_option maxRecDepth 100000\nset_option maxHeartbeats 2000000\n\n%s\nend %s\n", mod, model.Lean, mod)
	return os.WriteFile(filepath.Join(dir, key+".lean"), []byte(src), 0o644)
}

type lowerer struct {
	td        llvm.TargetData
	fids      map[string]int
	opts      Options
	havoc     []int    // width of each havoc site
	havocWhat []string // what each stands for, and where (#500)
	// globals are the module's global variables the lowered code uses, in
	// the order of their indices; globalIdx maps a name to its index, or
	// -1 when its initializer is not modelled.
	globals   []*globalInit
	globalIdx map[string]int
	// ctypeIdx maps a glibc ctype locator (__ctype_b_loc, ...) to the
	// synthetic global cell that points into its table.
	ctypeIdx map[string]int
	// partial are the globals whose initial value is modelled only in part.
	partial []string
	// fnTable pairs the heap slot of each modelled function's object with
	// the function.
	fnTable [][2]int
	// concurrent: some function reached the concurrency shim, so the
	// program runs in the concurrent machine.
	concurrent bool
	// calls are the modelled functions each function calls directly, and
	// indirect the functions that call through a function value: the call
	// graph syncClosure walks.
	calls    map[int][]int
	indirect map[int]bool
}

// syncClosure is the set of functions that synchronise only through a
// callee: they call, directly or through a function value, a function that
// reaches the concurrency shim, without reaching it themselves. Each gets
// the model's Func.sync too, so that the concurrent machine gives it a
// frame of its own; otherwise it runs to its end in one step, the lock or
// join in its callee gets stuck there, and the call's result is havoc with
// its effects dropped (a register read behind a regmap lock, and every
// access after the caller's `if (ret) return` that it guards, #425).
// A call through a function value counts when any function whose address
// is taken synchronises: which one the value names is not known here.
func syncClosure(calls map[int][]int, indirect map[int]bool, fnTable [][2]int, funcs []Func) map[int]bool {
	sync := func(i int, extra map[int]bool) bool { return funcs[i].Concurrent || extra[i] }
	extra := map[int]bool{}
	for changed := true; changed; {
		changed = false
		taken := false
		for _, e := range fnTable {
			if e[1] < len(funcs) && sync(e[1], extra) {
				taken = true
				break
			}
		}
		for i := range funcs {
			if sync(i, extra) {
				continue
			}
			hit := indirect[i] && taken
			for _, c := range calls[i] {
				if c < len(funcs) && sync(c, extra) {
					hit = true
					break
				}
			}
			if hit {
				extra[i] = true
				changed = true
			}
		}
	}
	return extra
}

// globalInit is a global variable's initial memory: its bytes and the
// pointers among them (offset, target global, addend).
type globalInit struct {
	size   int
	bytes  []byte
	relocs [][3]int64
}

type block struct {
	params []int
	instrs []string
	term   string
	// src is the source location (`file.c:LINE`) of the LLVM block this
	// block lowers, or of the first located instruction of one the
	// lowering added (a call's continuation), from the module's debug
	// information.
	src string
	// loc is the location of the last `.loc` emitted in the block, or "".
	loc string
}

type fnState struct {
	l       *lowerer
	index   int
	vars    map[llvm.Value]int
	next    int
	blocks  []*block
	bbIndex map[llvm.BasicBlock]int
	cur     *block
	curBB   llvm.BasicBlock
	// curSrc is the source location of the LLVM block being lowered: a
	// block the lowering adds (a call's continuation) takes it.
	curSrc string
	issues []string
	consts []int64
	// dead: the rest of the LLVM block follows a call that never returns
	// (a runtime panic).
	dead bool
	// conc: the function reaches a concurrency shim call (a thread start,
	// a join, a mutex, an atomic): the model's Func.sync, so that callers
	// give it a frame of its own in the concurrent machine.
	conc bool
	// allocas are the function's stack objects and rets the blocks that
	// return: each return ends the frame (#484), so a pointer to a local
	// that outlives the call is a use after return.
	allocas []int
	rets    []*block
}

func (t *fnState) fresh() int { t.next++; return t.next - 1 }

func (t *fnState) emit(dst int, op string, args ...int) {
	t.cur.instrs = append(t.cur.instrs, fmt.Sprintf(".op %d %s %s", dst, op, list(args)))
}

// locate gives the heap accesses of in the line of in: a `.loc` when that
// line is not the block's last `.loc`, so that a data race names the
// access's line, not the block's first (#451), and a panic its op's (#462;
// the ops that can panic or make poison are located too). The first access of a block
// gets one even on the block's own line: a function that does not
// synchronise runs inside its caller's step, where the line in effect is
// the caller's, and its accesses name their own lines all the same. Only
// loads, stores and calls access the heap.
func (t *fnState) locate(in llvm.Value) {
	src := instrSrc(in)
	if src == "" || src == t.cur.loc {
		return
	}
	t.cur.instrs = append(t.cur.instrs, fmt.Sprintf(".loc %q", src))
	t.cur.loc = src
}

// havocSite adds a havoc site of width w for what the call in stands for,
// and returns its index.
func (t *fnState) havocSite(w int, what string, in llvm.Value) int {
	if src := instrSrc(in); src != "" {
		what += " at " + src
	}
	t.l.havoc = append(t.l.havoc, w)
	t.l.havocWhat = append(t.l.havocWhat, what)
	return len(t.l.havoc) - 1
}

func (t *fnState) issue(format string, args ...any) {
	t.issues = append(t.issues, fmt.Sprintf(format, args...))
}

func list(vs []int) string {
	s := make([]string, len(vs))
	for i, v := range vs {
		s[i] = fmt.Sprint(v)
	}
	return "[" + strings.Join(s, ", ") + "]"
}

func lint(v int64) string {
	if v < 0 {
		return fmt.Sprintf("(%d)", v)
	}
	return fmt.Sprint(v)
}

func (t *fnState) newBlock() int {
	t.blocks = append(t.blocks, &block{src: t.curSrc})
	return len(t.blocks) - 1
}

// val is the variable holding operand v, materialising constants.
func (t *fnState) val(v llvm.Value) int {
	if id, ok := t.vars[v]; ok {
		return id
	}
	d := t.fresh()
	ty := v.Type()
	switch {
	case !v.IsAConstantInt().IsNil() && ty.IntTypeWidth() <= 64:
		c := v.SExtValue()
		t.emit(d, fmt.Sprintf("(.const %d %s)", ty.IntTypeWidth(), lint(c)))
		if (c < -2 || c > 2) && len(t.consts) < 32 && !slices.Contains(t.consts, c) {
			t.consts = append(t.consts, c, c-1, c+1)
		}
	case !v.IsAConstantFP().IsNil():
		f, _ := v.DoubleValue()
		bits := int64(math.Float64bits(f))
		if ty.TypeKind() == llvm.FloatTypeKind {
			bits = int64(math.Float32bits(float32(f)))
		}
		t.emit(d, fmt.Sprintf("(.const %d %s)", bitWidth(ty), lint(bits)))
	case isFloat(ty) && !v.IsAUndefValue().IsNil():
		t.emit(d, fmt.Sprintf("(.poison %d)", bitWidth(ty)))
	case ty.TypeKind() == llvm.PointerTypeKind && (v.IsNull() || !v.IsAUndefValue().IsNil()):
		// undef may be any pointer; null is one of its values.
		t.emit(d, ".null")
	case !v.IsAConstantExpr().IsNil() && v.Opcode() == llvm.IntToPtr:
		// An integer constant as a pointer. A C sentinel such as the
		// kernel's (void *)1 for "bound" is a pointer at that address in
		// no object, which compares and stores as one (#438); TinyGo's GC
		// layout tags are the same constants, never dereferenced. A
		// constant that is not a plain integer stays opaque.
		if c := v.Operand(0); !c.IsAConstantInt().IsNil() && c.Type().IntTypeWidth() <= 64 {
			if a := c.ZExtValue(); a == 0 {
				t.emit(d, ".null")
			} else {
				t.emit(d, fmt.Sprintf("(.addr %d)", a))
			}
			break
		}
		t.emit(d, ".opaque")
	case !v.IsAUndefValue().IsNil() && ty.TypeKind() == llvm.IntegerTypeKind:
		t.emit(d, fmt.Sprintf("(.poison %d)", ty.IntTypeWidth()))
	case !v.IsAFunction().IsNil():
		// A function pointer points to the function's object.
		t.emit(d, fmt.Sprintf("(.global %d)", t.l.global(v)))
	case !v.IsAGlobalVariable().IsNil():
		if i := t.l.global(v); i >= 0 {
			if slices.Contains(t.l.partial, v.Name()) {
				t.issue("global %s: initial value modelled in part (the rest is zero)", v.Name())
				t.cur.instrs = append(t.cur.instrs, fmt.Sprintf(".assume %q", "global "+v.Name()+": initial value modelled in part (the rest is zero)"))
			}
			t.emit(d, fmt.Sprintf("(.global %d)", i))
		} else {
			t.issue("global %s: initializer not modelled", v.Name())
			t.emit(d, fmt.Sprintf("(.unsupported %q)", "global "+v.Name()))
		}
	case !v.IsAConstantExpr().IsNil() && v.Opcode() == llvm.GetElementPtr:
		base, off, ok := t.l.constPtr(v)
		i := -1
		if ok {
			i = t.l.global(base)
		}
		if !ok || i < 0 {
			t.issue("constant %s not modelled", strings.TrimSpace(v.String()))
			t.emit(d, `(.unsupported "constant getelementptr")`)
			break
		}
		g := t.fresh()
		t.emit(g, fmt.Sprintf("(.global %d)", i))
		t.emit(d, fmt.Sprintf("(.gep %s [])", lint(off)), g)
	case !v.IsAConstantExpr().IsNil() && (v.Opcode() == llvm.PtrToInt || v.Opcode() == llvm.Add):
		// offsetof(T, f), and offsetof(T, a) + offsetof(U, b): a constant
		// getelementptr on a null base, the shape Clang emits for a
		// hand-written offsetof macro (#350). gep(null, idxs) is pointer
		// arithmetic from address 0, so ptrtoint folds it to the byte
		// offset outright.
		if off, ok := t.l.constOffsetOf(v); ok {
			t.emit(d, fmt.Sprintf("(.const %d %s)", ty.IntTypeWidth(), lint(off)))
			break
		}
		// The address of a global (or a constant getelementptr into one)
		// as an integer, and sums of such values: pointer arithmetic
		// against a static object, as container_of on one compiles to
		// (#456). The ptrtoint op gives the pointer's address, the same as
		// the instruction does.
		if v.Opcode() == llvm.PtrToInt && ty.IntTypeWidth() <= 64 {
			t.emit(d, fmt.Sprintf("(.ptrtoint %d)", ty.IntTypeWidth()), t.val(v.Operand(0)))
			break
		}
		if v.Opcode() == llvm.Add && ty.IntTypeWidth() <= 64 {
			t.emit(d, "(.add false false false)", t.val(v.Operand(0)), t.val(v.Operand(1)))
			break
		}
		what := strings.TrimSpace(v.String())
		t.issue("operand %s not modelled", what)
		t.emit(d, fmt.Sprintf("(.unsupported %q)", "operand "+what))
	case isAgg(ty) && (v.IsNull() || !v.IsAUndefValue().IsNil()):
		// zeroinitializer; undef is the base of insertvalue chains.
		t.emit(d, fmt.Sprintf("(.zero %s)", tyLean(ty)))
	case isAgg(ty) && v.IsConstant() && aggLen(ty) <= 64:
		// A constant struct or array (TinyGo's interface constants: a
		// typecode and a pointer): zero, then each element inserted.
		acc := t.fresh()
		t.emit(acc, fmt.Sprintf("(.zero %s)", tyLean(ty)))
		n := aggLen(ty)
		for i := 0; i < n; i++ {
			e := t.val(aggElem(v, i))
			next := d
			if i < n-1 {
				next = t.fresh()
			}
			t.emit(next, fmt.Sprintf("(.insert %s)", path([]uint32{uint32(i)})), acc, e)
			acc = next
		}
		if n == 0 {
			t.emit(d, fmt.Sprintf("(.zero %s)", tyLean(ty)))
		}
	default:
		what := strings.TrimSpace(v.String())
		t.issue("operand %s not modelled", what)
		t.emit(d, fmt.Sprintf("(.unsupported %q)", "operand "+what))
	}
	return d
}

// aggLen is the number of elements of a struct or array type.
func aggLen(ty llvm.Type) int {
	if ty.TypeKind() == llvm.StructTypeKind {
		return ty.StructElementTypesCount()
	}
	return ty.ArrayLength()
}

// inbounds: the getelementptr's text carries the inbounds flag (go-llvm
// has no accessor for it).
func inbounds(in llvm.Value) bool {
	s := in.String()
	if i := strings.Index(s, "="); i >= 0 {
		s = s[i+1:]
	}
	fs := strings.Fields(s)
	return len(fs) > 1 && fs[0] == "getelementptr" && fs[1] == "inbounds"
}

// flags reads nsw, nuw and exact from the instruction's text (go-llvm has
// no accessors for them).
func flags(in llvm.Value) (nsw, nuw, exact bool) {
	s := in.String()
	if i := strings.Index(s, "="); i >= 0 {
		s = s[i+1:]
	}
	fs := strings.Fields(s)
	for _, f := range fs[1:] {
		switch f {
		case "nsw":
			nsw = true
		case "nuw":
			nuw = true
		case "exact":
			exact = true
		default:
			return
		}
	}
	return
}

func bool2(b bool) string { return fmt.Sprint(b) }

// instrSrc is the source location (`file.c:LINE`) the instruction's debug
// information names, or "" when it has none.
func instrSrc(in llvm.Value) string {
	md := in.InstructionDebugLoc()
	if md.C == nil {
		return ""
	}
	line := md.LocationLine()
	if line == 0 {
		return ""
	}
	file := md.LocationScope().ScopeFile()
	if file.C == nil {
		return ""
	}
	if name := file.FileFilename(); name != "" {
		return fmt.Sprintf("%s:%d", name, line)
	}
	return ""
}

// blockSrc is the source location of the block's first instruction that
// does something. The llvm.dbg.* calls clang places at a block's start
// carry the declaration lines of the variables in it, not the block's
// work, so they are skipped.
func blockSrc(b llvm.BasicBlock) string {
	for in := b.FirstInstruction(); !in.IsNil(); in = llvm.NextInstruction(in) {
		if isDebugIntrinsic(in) {
			continue
		}
		if s := instrSrc(in); s != "" {
			return s
		}
	}
	return ""
}

// isDebugIntrinsic reports whether in is one of clang's llvm.dbg.* calls,
// which carry a debug location but no work.
func isDebugIntrinsic(in llvm.Value) bool {
	if in.InstructionOpcode() != llvm.Call {
		return false
	}
	fn := in.CalledValue()
	if fn.IsAFunction().IsNil() {
		return false
	}
	return strings.HasPrefix(fn.Name(), "llvm.dbg.")
}

// referenced are the functions f calls directly or takes the address of.
func referenced(f llvm.Value) []llvm.Value {
	var out []llvm.Value
	seen := map[llvm.Value]bool{}
	for b := f.FirstBasicBlock(); !b.IsNil(); b = llvm.NextBasicBlock(b) {
		for in := b.FirstInstruction(); !in.IsNil(); in = llvm.NextInstruction(in) {
			for i := 0; i < in.OperandsCount(); i++ {
				out = constFuncs(in.Operand(i), seen, out)
			}
		}
	}
	return out
}

// constFuncs adds the functions a constant names: itself, the elements of
// a constant aggregate or expression, and what a global's initializer holds
// (a map TinyGo builds at compile time keeps its key-equality function
// there).
func constFuncs(v llvm.Value, seen map[llvm.Value]bool, out []llvm.Value) []llvm.Value {
	if v.IsNil() || seen[v] || !v.IsConstant() {
		return out
	}
	seen[v] = true
	switch {
	case !v.IsAFunction().IsNil():
		return append(out, v)
	case !v.IsAGlobalVariable().IsNil():
		if init := v.Initializer(); !init.IsNil() {
			out = constFuncs(init, seen, out)
		}
	case !v.IsAConstantExpr().IsNil():
		for i := 0; i < v.OperandsCount(); i++ {
			out = constFuncs(v.Operand(i), seen, out)
		}
	case isAgg(v.Type()) && !v.IsNull() && v.IsAUndefValue().IsNil():
		if n := aggLen(v.Type()); n <= 4096 {
			for i := 0; i < n; i++ {
				out = constFuncs(aggElem(v, i), seen, out)
			}
		}
	}
	return out
}

// tyJSON is the dialect's Ty of a register type, as the search decodes it.
func tyJSON(t llvm.Type) any {
	switch t.TypeKind() {
	case llvm.IntegerTypeKind:
		return map[string]any{"k": "int", "w": t.IntTypeWidth()}
	case llvm.FloatTypeKind, llvm.DoubleTypeKind:
		return map[string]any{"k": "int", "w": bitWidth(t)}
	case llvm.StructTypeKind:
		var fs []any
		for _, f := range t.StructElementTypes() {
			fs = append(fs, tyJSON(f))
		}
		return map[string]any{"k": "agg", "fields": fs}
	case llvm.ArrayTypeKind:
		fs := make([]any, t.ArrayLength())
		for i := range fs {
			fs[i] = tyJSON(t.ElementType())
		}
		return map[string]any{"k": "agg", "fields": fs}
	}
	return map[string]any{"k": "ptr"}
}

// typeName names a type for messages (go-llvm's Type.String recurses
// without end on some of TinyGo's struct types).
func typeName(t llvm.Type) string {
	switch t.TypeKind() {
	case llvm.IntegerTypeKind:
		return fmt.Sprintf("i%d", t.IntTypeWidth())
	case llvm.PointerTypeKind:
		return "ptr"
	case llvm.StructTypeKind:
		if n := t.StructName(); n != "" {
			return "%" + n
		}
		return "struct"
	case llvm.ArrayTypeKind:
		return fmt.Sprintf("[%d x %s]", t.ArrayLength(), typeName(t.ElementType()))
	case llvm.VoidTypeKind:
		return "void"
	case llvm.FloatTypeKind:
		return "float"
	case llvm.DoubleTypeKind:
		return "double"
	}
	return fmt.Sprintf("type kind %d", t.TypeKind())
}

// ctypeMask is the glibc classification of byte c in the C locale, the
// value isalpha/isdigit/isspace and their kin read from the ctype table.
func ctypeMask(c int) uint16 {
	const (
		cUpper = 0x0100
		cLower = 0x0200
		cAlpha = 0x0400
		cDigit = 0x0800
		cXdig  = 0x1000
		cSpace = 0x2000
		cPrint = 0x4000
		cGraph = 0x8000
		cBlank = 0x0001
		cCntrl = 0x0002
		cPunct = 0x0004
		cAlnum = 0x0008
	)
	if c < 0 || c > 127 {
		return 0
	}
	var m uint16
	up := c >= 'A' && c <= 'Z'
	lo := c >= 'a' && c <= 'z'
	dig := c >= '0' && c <= '9'
	xd := dig || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
	if up {
		m |= cUpper
	}
	if lo {
		m |= cLower
	}
	if up || lo {
		m |= cAlpha | cAlnum
	}
	if dig {
		m |= cDigit | cAlnum
	}
	if xd {
		m |= cXdig
	}
	switch c {
	case ' ':
		m |= cSpace | cBlank
	case '\t':
		m |= cSpace | cBlank | cCntrl
	case '\n', '\v', '\f', '\r':
		m |= cSpace | cCntrl
	}
	if c < 32 || c == 127 {
		m |= cCntrl
	}
	if c >= 33 && c <= 126 && !up && !lo && !dig {
		m |= cPunct
	}
	if c >= 32 && c <= 126 {
		m |= cPrint
	}
	if c >= 33 && c <= 126 {
		m |= cGraph
	}
	return m
}

// errnoGlobal is a 4-byte zero global standing for errno; __errno_location
// returns a pointer to it.
// stdStreams are the stdio globals the model holds as null FILE pointers.
var stdStreams = map[string]bool{"stdin": true, "stdout": true, "stderr": true}

func (l *lowerer) errnoGlobal() int {
	if l.ctypeIdx == nil {
		l.ctypeIdx = map[string]int{}
	}
	if i, ok := l.ctypeIdx["errno"]; ok {
		return i
	}
	i := len(l.globals)
	l.globals = append(l.globals, &globalInit{size: 4, bytes: make([]byte, 4)})
	l.ctypeIdx["errno"] = i
	return i
}

// ctypeLoc synthesises the table and the cell for a glibc ctype locator
// (the table covers char indices -128..255; the cell holds a pointer to
// its element 0, as glibc does) and returns the cell's global index.
func (l *lowerer) ctypeLoc(name string) int {
	if l.ctypeIdx == nil {
		l.ctypeIdx = map[string]int{}
	}
	if i, ok := l.ctypeIdx[name]; ok {
		return i
	}
	elem := 4
	if name == "__ctype_b_loc" {
		elem = 2
	}
	tbl := &globalInit{size: 384 * elem}
	tbl.bytes = make([]byte, tbl.size)
	for k := 0; k < 384; k++ {
		c := k - 128
		if name == "__ctype_b_loc" {
			var m uint16
			if c >= 0 {
				m = ctypeMask(c)
			}
			binary.LittleEndian.PutUint16(tbl.bytes[k*2:], m)
		} else {
			v := int32(c)
			if c >= 0 && c <= 255 {
				if name == "__ctype_tolower_loc" {
					if c >= 'A' && c <= 'Z' {
						v = int32(c + 32)
					}
				} else if c >= 'a' && c <= 'z' {
					v = int32(c - 32)
				}
			}
			binary.LittleEndian.PutUint32(tbl.bytes[k*4:], uint32(v))
		}
	}
	ti := len(l.globals)
	l.globals = append(l.globals, tbl)
	cell := &globalInit{size: 8, bytes: make([]byte, 8)}
	cell.relocs = append(cell.relocs, [3]int64{0, int64(ti), int64(128 * elem)})
	ci := len(l.globals)
	l.globals = append(l.globals, cell)
	l.ctypeIdx[name] = ci
	return ci
}

// global is the index of global variable v, adding it (and the globals its
// initializer points to); -1 when its initializer is not modelled.
func (l *lowerer) global(v llvm.Value) int {
	if i, ok := l.globalIdx[v.Name()]; ok {
		return i
	}
	if !v.IsAFunction().IsNil() {
		// A function's object: one byte, and an entry of the table that
		// resolves pointers to it (a function not modelled resolves to
		// nothing: calls through it take their fallback).
		i := len(l.globals)
		l.globalIdx[v.Name()] = i
		l.globals = append(l.globals, &globalInit{size: 1, bytes: []byte{0}})
		if fid, ok := l.fids[v.Name()]; ok {
			l.fnTable = append(l.fnTable, [2]int{2 + i, fid})
		}
		return i
	}
	init := v.Initializer()
	if init.IsNil() {
		if stdStreams[v.Name()] {
			// stdin, stdout and stderr (#485): a cell holding a null FILE
			// pointer, enough for the stdio calls the model takes as no-ops
			// (below), so that a path that prints before it aborts goes on
			// to the abort instead of getting stuck.
			i := len(l.globals)
			l.globalIdx[v.Name()] = i
			l.globals = append(l.globals, &globalInit{size: 8, bytes: make([]byte, 8)})
			return i
		}
		l.globalIdx[v.Name()] = -1
		return -1
	}
	ty := v.GlobalValueType()
	g := &globalInit{size: int(l.td.TypeAllocSize(ty))}
	g.bytes = make([]byte, g.size)
	i := len(l.globals)
	l.globalIdx[v.Name()] = i
	l.globals = append(l.globals, g)
	if !l.constBytes(init, ty, g, 0) {
		// Its identity is what matters most often (a type descriptor);
		// what could not be written stays zero.
		l.partial = append(l.partial, v.Name())
	}
	return i
}

// constBytes writes constant c of type ty at offset off of g; false when
// some of it could not be written (it stays zero).
func (l *lowerer) constBytes(c llvm.Value, ty llvm.Type, g *globalInit, off int64) bool {
	switch {
	case c.IsNull() || !c.IsAUndefValue().IsNil():
		return true // zero
	case !c.IsAConstantInt().IsNil():
		n := int(l.td.TypeAllocSize(ty))
		x := c.ZExtValue()
		for k := 0; k < n && k < 8; k++ {
			g.bytes[off+int64(k)] = byte(x >> (8 * k))
		}
		return true
	case !c.IsAGlobalVariable().IsNil():
		j := l.global(c)
		if j < 0 {
			return false
		}
		g.relocs = append(g.relocs, [3]int64{off, int64(j), 0})
		return true
	case !c.IsAFunction().IsNil():
		g.relocs = append(g.relocs, [3]int64{off, int64(l.global(c)), 0})
		return true
	}
	switch ty.TypeKind() {
	case llvm.StructTypeKind:
		ok := true
		for k, f := range ty.StructElementTypes() {
			ok = l.constBytes(aggElem(c, k), f, g, off+int64(l.td.ElementOffset(ty, k))) && ok
		}
		return ok
	case llvm.ArrayTypeKind:
		ok := true
		stride := int64(l.td.TypeAllocSize(ty.ElementType()))
		for k := 0; k < ty.ArrayLength(); k++ {
			ok = l.constBytes(aggElem(c, k), ty.ElementType(), g, off+int64(k)*stride) && ok
		}
		return ok
	}
	if !c.IsAConstantExpr().IsNil() && c.Opcode() == llvm.GetElementPtr {
		// A pointer into a global: base global plus constant offset.
		base, addend, ok := l.constPtr(c)
		if !ok {
			return false
		}
		j := l.global(base)
		if j < 0 {
			return false
		}
		g.relocs = append(g.relocs, [3]int64{off, int64(j), addend})
		return true
	}
	return false
}

// constPtr resolves a constant pointer to the global it points into and
// the byte offset, through nested constant getelementptrs (TinyGo writes a
// type code as gep(gep(@type, -8), 8)).
func (l *lowerer) constPtr(c llvm.Value) (llvm.Value, int64, bool) {
	if !c.IsAGlobalVariable().IsNil() {
		return c, 0, true
	}
	if c.IsAConstantExpr().IsNil() || c.Opcode() != llvm.GetElementPtr {
		return llvm.Value{}, 0, false
	}
	base, off0, ok := l.constPtr(c.Operand(0))
	if !ok {
		return llvm.Value{}, 0, false
	}
	off, ok := l.constGEPOffset(c)
	return base, off0 + off, ok
}

// constOffsetOf evaluates an integer constant built from offsetof-style
// constant getelementptrs on a null base, int constants, and their sums —
// the shape Clang emits for offsetof(T, f) and offsetof(T, a) + offsetof(U,
// b) (#350): ptrtoint(gep(null, ...)), possibly added to another such
// value or to a plain integer constant.
func (l *lowerer) constOffsetOf(c llvm.Value) (int64, bool) {
	if !c.IsAConstantInt().IsNil() {
		return c.SExtValue(), true
	}
	if c.IsAConstantExpr().IsNil() {
		return 0, false
	}
	switch c.Opcode() {
	case llvm.Add:
		a, ok := l.constOffsetOf(c.Operand(0))
		if !ok {
			return 0, false
		}
		b, ok := l.constOffsetOf(c.Operand(1))
		if !ok {
			return 0, false
		}
		return a + b, true
	case llvm.PtrToInt:
		return l.constNullGEPOffset(c.Operand(0))
	default:
		return 0, false
	}
}

// constNullGEPOffset is the byte offset of a constant getelementptr whose
// base, through any nesting, is a null pointer: the address a struct field
// would sit at from address 0, i.e. offsetof.
func (l *lowerer) constNullGEPOffset(c llvm.Value) (int64, bool) {
	if c.IsAConstantExpr().IsNil() || c.Opcode() != llvm.GetElementPtr {
		return 0, false
	}
	base := c.Operand(0)
	var baseOff int64
	if !base.IsNull() {
		var ok bool
		if baseOff, ok = l.constNullGEPOffset(base); !ok {
			return 0, false
		}
	}
	off, ok := l.constGEPOffset(c)
	if !ok {
		return 0, false
	}
	return baseOff + off, true
}

// constGEPOffset is the byte offset of a constant getelementptr.
func (l *lowerer) constGEPOffset(c llvm.Value) (int64, bool) {
	cur := c.GEPSourceElementType()
	var offset int64
	for i := 1; i < c.OperandsCount(); i++ {
		idx := c.Operand(i)
		if idx.IsAConstantInt().IsNil() {
			return 0, false
		}
		if i == 1 {
			offset += idx.SExtValue() * int64(l.td.TypeAllocSize(cur))
			continue
		}
		switch cur.TypeKind() {
		case llvm.StructTypeKind:
			k := int(idx.ZExtValue())
			offset += int64(l.td.ElementOffset(cur, k))
			cur = cur.StructElementTypes()[k]
		case llvm.ArrayTypeKind:
			cur = cur.ElementType()
			offset += idx.SExtValue() * int64(l.td.TypeAllocSize(cur))
		default:
			return 0, false
		}
	}
	return offset, true
}

// isFloat is a float or double, which the model holds as its IEEE bit
// pattern (an i32 or i64).
func isFloat(t llvm.Type) bool {
	k := t.TypeKind()
	return k == llvm.FloatTypeKind || k == llvm.DoubleTypeKind
}

// bitWidth is the width of an integer type, or of a float's bit pattern.
func bitWidth(t llvm.Type) int {
	switch t.TypeKind() {
	case llvm.FloatTypeKind:
		return 32
	case llvm.DoubleTypeKind:
		return 64
	}
	return t.IntTypeWidth()
}

func isAgg(t llvm.Type) bool {
	k := t.TypeKind()
	return k == llvm.StructTypeKind || k == llvm.ArrayTypeKind
}

// tyLean is the dialect's Ty of a register type.
func tyLean(t llvm.Type) string {
	switch t.TypeKind() {
	case llvm.IntegerTypeKind:
		return fmt.Sprintf("(.int %d)", t.IntTypeWidth())
	case llvm.FloatTypeKind, llvm.DoubleTypeKind:
		return fmt.Sprintf("(.int %d)", bitWidth(t))
	case llvm.PointerTypeKind:
		return ".ptr"
	case llvm.StructTypeKind:
		var fs []string
		for _, f := range t.StructElementTypes() {
			fs = append(fs, tyLean(f))
		}
		return "(.agg [" + strings.Join(fs, ", ") + "])"
	case llvm.ArrayTypeKind:
		fs := make([]string, t.ArrayLength())
		for i := range fs {
			fs[i] = tyLean(t.ElementType())
		}
		return "(.agg [" + strings.Join(fs, ", ") + "])"
	}
	return "(.agg [])"
}

func path(idx []uint32) string {
	s := make([]string, len(idx))
	for i, v := range idx {
		s[i] = fmt.Sprint(v)
	}
	return "[" + strings.Join(s, ", ") + "]"
}

// opFNeg is LLVMFNeg, which go-llvm does not name.
const opFNeg llvm.Opcode = 66

var fpreds = map[llvm.FloatPredicate]string{
	llvm.FloatPredicateFalse: "false", llvm.FloatOEQ: "oeq", llvm.FloatOGT: "ogt", llvm.FloatOGE: "oge",
	llvm.FloatOLT: "olt", llvm.FloatOLE: "ole", llvm.FloatONE: "one", llvm.FloatORD: "ord",
	llvm.FloatUNO: "uno", llvm.FloatUEQ: "ueq", llvm.FloatUGT: "ugt", llvm.FloatUGE: "uge",
	llvm.FloatULT: "ult", llvm.FloatULE: "ule", llvm.FloatUNE: "une", llvm.FloatPredicateTrue: "true",
}

var preds = map[llvm.IntPredicate]string{
	llvm.IntEQ: "eq", llvm.IntNE: "ne", llvm.IntUGT: "ugt", llvm.IntUGE: "uge", llvm.IntULT: "ult",
	llvm.IntULE: "ule", llvm.IntSGT: "sgt", llvm.IntSGE: "sge", llvm.IntSLT: "slt", llvm.IntSLE: "sle",
}

// edgeArgs are the values block succ's phis take on the edge from pred.
func (t *fnState) edgeArgs(pred, succ llvm.BasicBlock) []int {
	var args []int
	for in := succ.FirstInstruction(); !in.IsNil() && in.InstructionOpcode() == llvm.PHI; in = llvm.NextInstruction(in) {
		for i := 0; i < in.IncomingCount(); i++ {
			if in.IncomingBlock(i) == pred {
				args = append(args, t.val(in.IncomingValue(i)))
				break
			}
		}
	}
	return args
}

func (t *fnState) jumpTo(succ llvm.BasicBlock) string {
	return fmt.Sprintf(".jump %d %s", t.bbIndex[succ], list(t.edgeArgs(t.curBB, succ)))
}

// goParam reads parameter i as TinyGo passes Go values: `x.data` is a
// buffer whose `x.len` (and a slice's `x.cap`) follow it, and the trailing
// `context` pointer is nil.
func goParam(ps []llvm.Value, i int, gens []Gen) (Gen, bool) {
	name := ps[i].Name()
	switch {
	case name == "context" && i == len(ps)-1 && ps[i].Type().TypeKind() == llvm.PointerTypeKind:
		return Gen{K: "null", Name: name}, true
	case strings.HasSuffix(name, ".len") || strings.HasSuffix(name, ".cap"):
		base := strings.TrimSuffix(strings.TrimSuffix(name, ".len"), ".cap")
		for j := i - 1; j >= 0 && j >= i-2; j-- {
			if gens[j].K == "buf" && gens[j].Name == base {
				return Gen{K: "len", Name: name, W: ps[i].Type().IntTypeWidth(), Of: j}, true
			}
		}
	}
	return Gen{}, false
}

// elemBytes guesses the element size of what pointer parameter p points
// to: the stride of the first getelementptr on it, else the width of the
// first load or store through it, else 1.
func (l *lowerer) elemBytes(f, p llvm.Value) int {
	for b := f.FirstBasicBlock(); !b.IsNil(); b = llvm.NextBasicBlock(b) {
		for in := b.FirstInstruction(); !in.IsNil(); in = llvm.NextInstruction(in) {
			switch in.InstructionOpcode() {
			case llvm.GetElementPtr:
				if in.Operand(0) == p {
					return int(l.td.TypeAllocSize(in.GEPSourceElementType()))
				}
			case llvm.Load:
				if in.Operand(0) == p && in.Type().TypeKind() == llvm.IntegerTypeKind {
					return max(1, in.Type().IntTypeWidth()/8)
				}
			case llvm.Store:
				if in.Operand(1) == p && in.Operand(0).Type().TypeKind() == llvm.IntegerTypeKind {
					return max(1, in.Operand(0).Type().IntTypeWidth()/8)
				}
			}
		}
	}
	return 1
}

func (l *lowerer) function(f llvm.Value, index int) (string, Func) {
	t := &fnState{l: l, index: index, vars: map[llvm.Value]int{}, bbIndex: map[llvm.BasicBlock]int{}}
	fn := Func{Name: f.Name(), Index: index, Internal: f.Linkage() == llvm.InternalLinkage || f.Linkage() == llvm.PrivateLinkage}
	var params []int
	ps := f.Params()
	for i, p := range ps {
		t.vars[p] = t.fresh()
		params = append(params, t.vars[p])
		name := p.Name()
		if name == "" {
			name = fmt.Sprintf("arg%d", i)
		}
		if l.opts.GoABI {
			if g, ok := goParam(ps, i, fn.Gens); ok {
				fn.Gens = append(fn.Gens, g)
				continue
			}
		}
		switch ty := p.Type(); ty.TypeKind() {
		case llvm.IntegerTypeKind:
			g := Gen{K: "int", Name: name, W: ty.IntTypeWidth()}
			// An integer right after a pointer is that buffer's length.
			if i > 0 && len(fn.Gens) == i && fn.Gens[i-1].K == "buf" {
				g = Gen{K: "len", Name: name, W: ty.IntTypeWidth(), Of: i - 1}
			}
			fn.Gens = append(fn.Gens, g)
		case llvm.PointerTypeKind:
			if l.opts.GoABI {
				name = strings.TrimSuffix(name, ".data")
			}
			if ts := l.opts.Types[f.Name()]; len(ts) == len(ps) && ts[i] != nil {
				fn.Gens = append(fn.Gens, Gen{K: "typed", Name: name, Ty: ts[i]})
				continue
			}
			mb := maxBuf
			if l.opts.MaxBuf > 0 {
				mb = l.opts.MaxBuf
			}
			g := Gen{K: "buf", Name: name, EB: l.elemBytes(f, p), MaxLen: mb}
			if g.EB != 1 && g.EB != 2 && g.EB != 4 && g.EB != 8 {
				g.K = "zbuf"
			}
			fn.Gens = append(fn.Gens, g)
		case llvm.FloatTypeKind, llvm.DoubleTypeKind:
			// A small integer as a float: the C harness passes the same
			// integer, which the prototype converts.
			fn.Gens = append(fn.Gens, Gen{K: "fp", Name: name, W: bitWidth(ty)})
		case llvm.StructTypeKind, llvm.ArrayTypeKind:
			fn.Gens = append(fn.Gens, Gen{K: "agg", Name: name, Ty: tyJSON(ty)})
		default:
			t.issue("parameter %d of type %s not modelled", i, typeName(ty))
		}
	}
	// Every LLVM block gets its block now, so branches can name it; calls
	// and switches add blocks after them. Each block takes the source
	// location of its first instruction with debug information.
	for b := f.FirstBasicBlock(); !b.IsNil(); b = llvm.NextBasicBlock(b) {
		t.curSrc = blockSrc(b)
		t.bbIndex[b] = t.newBlock()
		for in := b.FirstInstruction(); !in.IsNil() && in.InstructionOpcode() == llvm.PHI; in = llvm.NextInstruction(in) {
			t.vars[in] = t.fresh()
			t.blocks[t.bbIndex[b]].params = append(t.blocks[t.bbIndex[b]].params, t.vars[in])
		}
	}
	for b := f.FirstBasicBlock(); !b.IsNil(); b = llvm.NextBasicBlock(b) {
		t.curBB = b
		t.cur = t.blocks[t.bbIndex[b]]
		t.curSrc = t.cur.src
		t.dead = false
		for in := b.FirstInstruction(); !in.IsNil() && !t.dead; in = llvm.NextInstruction(in) {
			t.instr(in)
		}
	}
	// A return ends the frame (#484): its stack objects hold no bytes
	// after it, so a late access through a pointer that escaped (a reply
	// slot a waiter published and gave up on) is a use after return.
	// main's frame lives until the process exits, and Go's stack objects
	// never escape (TinyGo moves those to the heap).
	if len(t.allocas) > 0 && f.Name() != "main" && !l.opts.GoABI {
		for _, b := range t.rets {
			b.instrs = append(b.instrs, fmt.Sprintf(".op %d .endFrame %s", t.fresh(), list(t.allocas)))
		}
	}
	fn.Issues = t.issues
	fn.Consts = t.consts
	fn.Concurrent = t.conc
	if t.conc {
		l.concurrent = true
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "def f%d : LeanHunter.LLVM.Func := {\n  name := %q, params := %s, nvals := %d, entry := 0, sync := %t,\n  blocks := #[\n", index, f.Name(), list(params), t.next, t.conc)
	for i, blk := range t.blocks {
		sep := ","
		if i == len(t.blocks)-1 {
			sep = ""
		}
		term := blk.term
		if term == "" {
			term = ".panic .modelStuck"
		}
		src := ""
		if blk.src != "" {
			src = fmt.Sprintf(", src := some %q", blk.src)
		}
		fmt.Fprintf(&sb, "    { params := %s, instrs := #[%s], term := %s%s }%s\n", list(blk.params), strings.Join(blk.instrs, ", "), term, src, sep)
	}
	sb.WriteString("  ] }\n\n")
	return sb.String(), fn
}

// fields are the scalar fields of an aggregate type: their path and
// byte offset.
func (t *fnState) fields(ty llvm.Type, base int64, pre []uint32, out *[]aggField) {
	switch ty.TypeKind() {
	case llvm.StructTypeKind:
		for i, f := range ty.StructElementTypes() {
			t.fields(f, base+int64(t.l.td.ElementOffset(ty, i)), append(append([]uint32{}, pre...), uint32(i)), out)
		}
	case llvm.ArrayTypeKind:
		stride := int64(t.l.td.TypeAllocSize(ty.ElementType()))
		for i := 0; i < ty.ArrayLength(); i++ {
			t.fields(ty.ElementType(), base+int64(i)*stride, append(append([]uint32{}, pre...), uint32(i)), out)
		}
	default:
		*out = append(*out, aggField{path: pre, offset: base, ty: ty})
	}
}

type aggField struct {
	path   []uint32
	offset int64
	ty     llvm.Type
}

// loadAgg loads an aggregate field by field.
func (t *fnState) loadAgg(p int, ty llvm.Type) int {
	var fs []aggField
	t.fields(ty, 0, nil, &fs)
	acc := t.fresh()
	t.emit(acc, fmt.Sprintf("(.zero %s)", tyLean(ty)))
	for _, f := range fs {
		a, v, next := t.fresh(), t.fresh(), t.fresh()
		t.emit(a, fmt.Sprintf("(.gep %s [])", lint(f.offset)), p)
		if f.ty.TypeKind() == llvm.PointerTypeKind {
			t.emit(v, ".loadPtr", a)
		} else {
			t.emit(v, fmt.Sprintf("(.load %d)", bitWidth(f.ty)), a)
		}
		t.emit(next, fmt.Sprintf("(.insert %s)", path(f.path)), acc, v)
		acc = next
	}
	return acc
}

// storeAgg stores an aggregate field by field.
func (t *fnState) storeAgg(v, p int, ty llvm.Type) {
	var fs []aggField
	t.fields(ty, 0, nil, &fs)
	for _, f := range fs {
		a, x := t.fresh(), t.fresh()
		t.emit(x, fmt.Sprintf("(.extract %s)", path(f.path)), v)
		t.emit(a, fmt.Sprintf("(.gep %s [])", lint(f.offset)), p)
		t.emit(t.fresh(), ".store", x, a)
	}
}

func (t *fnState) instr(in llvm.Value) {
	// A block the lowering added (a sync's continuation, say) starts with
	// no location of its own: take the first one its instructions name.
	if t.cur.src == "" && !isDebugIntrinsic(in) {
		t.cur.src = instrSrc(in)
	}
	op := in.InstructionOpcode()
	ty := in.Type()
	switch op {
	case llvm.Load, llvm.Store, llvm.Call, opAtomicRMW,
		// Ops that can panic or make poison (#462): a panic names their
		// line, and undefined behaviour on poison the line that made it.
		llvm.UDiv, llvm.SDiv, llvm.URem, llvm.SRem, llvm.Shl, llvm.LShr, llvm.AShr,
		llvm.Add, llvm.Sub, llvm.Mul, llvm.GetElementPtr, llvm.Br, llvm.Switch:
		t.locate(in)
	}
	switch op {
	case llvm.PHI:
		return // block parameters
	case llvm.Add, llvm.Sub, llvm.Mul:
		nsw, nuw, _ := flags(in)
		name := map[llvm.Opcode]string{llvm.Add: "add", llvm.Sub: "sub", llvm.Mul: "mul"}[op]
		// From C, nsw and nuw come from signed / unsigned arithmetic whose
		// overflow C makes undefined (nuw only for pointer arithmetic).
		a, b := t.val(in.Operand(0)), t.val(in.Operand(1))
		t.vars[in] = t.fresh()
		t.emit(t.vars[in], fmt.Sprintf("(.%s %s %s %s)", name, bool2(nsw), bool2(nuw), bool2(nsw)), a, b)
	case llvm.UDiv, llvm.SDiv, llvm.LShr, llvm.AShr:
		_, _, exact := flags(in)
		name := map[llvm.Opcode]string{llvm.UDiv: "udiv", llvm.SDiv: "sdiv", llvm.LShr: "lshr", llvm.AShr: "ashr"}[op]
		a, b := t.val(in.Operand(0)), t.val(in.Operand(1))
		t.vars[in] = t.fresh()
		t.emit(t.vars[in], fmt.Sprintf("(.%s %s)", name, bool2(exact)), a, b)
	case llvm.Shl:
		nsw, nuw, _ := flags(in)
		a, b := t.val(in.Operand(0)), t.val(in.Operand(1))
		t.vars[in] = t.fresh()
		t.emit(t.vars[in], fmt.Sprintf("(.shl %s %s)", bool2(nsw), bool2(nuw)), a, b)
	case llvm.URem, llvm.SRem, llvm.And, llvm.Or, llvm.Xor:
		name := map[llvm.Opcode]string{llvm.URem: "urem", llvm.SRem: "srem", llvm.And: "and", llvm.Or: "or", llvm.Xor: "xor"}[op]
		a, b := t.val(in.Operand(0)), t.val(in.Operand(1))
		t.vars[in] = t.fresh()
		t.emit(t.vars[in], "."+name, a, b)
	case llvm.ICmp:
		a, b := t.val(in.Operand(0)), t.val(in.Operand(1))
		t.vars[in] = t.fresh()
		name := "icmp"
		if in.Operand(0).Type().TypeKind() == llvm.PointerTypeKind {
			name = "icmpPtr"
		}
		t.emit(t.vars[in], fmt.Sprintf("(.%s .%s)", name, preds[in.IntPredicate()]), a, b)
	case llvm.Select:
		c, a, b := t.val(in.Operand(0)), t.val(in.Operand(1)), t.val(in.Operand(2))
		t.vars[in] = t.fresh()
		t.emit(t.vars[in], ".select", c, a, b)
	case llvm.PtrToInt:
		// The pointer's address (#269): C's pointer difference, at -O0
		// two ptrtoint and a sub (cJSON's input_end - input_pointer).
		a := t.val(in.Operand(0))
		t.vars[in] = t.fresh()
		t.emit(t.vars[in], fmt.Sprintf("(.ptrtoint %d)", ty.IntTypeWidth()), a)
	case llvm.IntToPtr:
		// The address back to a pointer (#269): null, into the object
		// that holds it, or a pointer in no object carrying it (#486).
		a := t.val(in.Operand(0))
		t.vars[in] = t.fresh()
		t.emit(t.vars[in], ".inttoptr", a)
	case llvm.Trunc, llvm.ZExt, llvm.SExt:
		name := map[llvm.Opcode]string{llvm.Trunc: "trunc", llvm.ZExt: "zext", llvm.SExt: "sext"}[op]
		a := t.val(in.Operand(0))
		t.vars[in] = t.fresh()
		t.emit(t.vars[in], fmt.Sprintf("(.%s %d)", name, ty.IntTypeWidth()), a)
	case llvm.FAdd, llvm.FSub, llvm.FMul, llvm.FDiv, llvm.FRem:
		name := map[llvm.Opcode]string{llvm.FAdd: "fadd", llvm.FSub: "fsub", llvm.FMul: "fmul", llvm.FDiv: "fdiv", llvm.FRem: "frem"}[op]
		a, b := t.val(in.Operand(0)), t.val(in.Operand(1))
		t.vars[in] = t.fresh()
		t.emit(t.vars[in], fmt.Sprintf("(.fbin %q)", name), a, b)
	case opFNeg:
		a := t.val(in.Operand(0))
		t.vars[in] = t.fresh()
		t.emit(t.vars[in], ".fneg", a)
	case llvm.FCmp:
		a, b := t.val(in.Operand(0)), t.val(in.Operand(1))
		t.vars[in] = t.fresh()
		t.emit(t.vars[in], fmt.Sprintf("(.fcmp %q)", fpreds[in.FloatPredicate()]), a, b)
	case llvm.SIToFP, llvm.UIToFP, llvm.FPToSI, llvm.FPToUI, llvm.FPExt, llvm.FPTrunc:
		name := map[llvm.Opcode]string{llvm.SIToFP: "sitofp", llvm.UIToFP: "uitofp", llvm.FPToSI: "fptosi", llvm.FPToUI: "fptoui", llvm.FPExt: "fpext", llvm.FPTrunc: "fptrunc"}[op]
		a := t.val(in.Operand(0))
		t.vars[in] = t.fresh()
		t.emit(t.vars[in], fmt.Sprintf("(.fconv %q %d)", name, bitWidth(ty)), a)
	case llvm.BitCast:
		// Between a float and an integer of its width the bit pattern is
		// the value already; so it is between two pointers, whose pointee
		// the dialect's values do not carry. Clang emits the latter for a
		// source-level cast even with opaque pointers, as in void * to
		// struct device *.
		from := in.Operand(0).Type()
		if from.TypeKind() == llvm.PointerTypeKind && ty.TypeKind() == llvm.PointerTypeKind {
			t.vars[in] = t.val(in.Operand(0))
			return
		}
		if from.TypeKind() != llvm.PointerTypeKind && ty.TypeKind() != llvm.PointerTypeKind &&
			!isAgg(from) && !isAgg(ty) && bitWidth(from) == bitWidth(ty) {
			t.vars[in] = t.val(in.Operand(0))
			return
		}
		t.issue("instruction %s not modelled", strings.TrimSpace(in.String()))
		t.vars[in] = t.fresh()
		t.emit(t.vars[in], `(.unsupported "bitcast")`)
	case llvm.Alloca:
		n := t.l.td.TypeAllocSize(in.AllocatedType())
		if c := in.Operand(0); !c.IsAConstantInt().IsNil() {
			n *= c.ZExtValue()
		} else {
			t.issue("alloca of a dynamic count not modelled")
			t.vars[in] = t.fresh()
			t.emit(t.vars[in], `(.unsupported "dynamic alloca")`)
			return
		}
		t.vars[in] = t.fresh()
		t.emit(t.vars[in], fmt.Sprintf("(.alloca %d)", n))
		t.allocas = append(t.allocas, t.vars[in])
	case llvm.ExtractValue:
		a := t.val(in.Operand(0))
		t.vars[in] = t.fresh()
		t.emit(t.vars[in], fmt.Sprintf("(.extract %s)", path(in.Indices())), a)
	case llvm.InsertValue:
		a, v := t.val(in.Operand(0)), t.val(in.Operand(1))
		t.vars[in] = t.fresh()
		t.emit(t.vars[in], fmt.Sprintf("(.insert %s)", path(in.Indices())), a, v)
	case llvm.Load:
		p := t.val(in.Operand(0))
		if isAgg(ty) {
			t.vars[in] = t.loadAgg(p, ty)
			return
		}
		t.vars[in] = t.fresh()
		if atomic(in) && ty.TypeKind() == llvm.IntegerTypeKind {
			// A C11 atomic load (_Atomic, atomic_load, __atomic_load_n):
			// the dialect's atomic load, as lht_atomic_load's, so it is
			// no race candidate (#455).
			t.emit(t.vars[in], fmt.Sprintf("(.atomicLoad %d)", bitWidth(ty)), p)
			return
		}
		if atomic(in) {
			t.issue("atomic load of %s modelled as a plain load", typeName(ty))
		}
		switch ty.TypeKind() {
		case llvm.IntegerTypeKind, llvm.FloatTypeKind, llvm.DoubleTypeKind:
			t.emit(t.vars[in], fmt.Sprintf("(.load %d)", bitWidth(ty)), p)
		case llvm.PointerTypeKind:
			t.emit(t.vars[in], ".loadPtr", p)
		default:
			t.issue("load of %s not modelled", typeName(ty))
			t.emit(t.vars[in], fmt.Sprintf("(.unsupported %q)", "load "+typeName(ty)), p)
		}
	case llvm.Store:
		v, p := t.val(in.Operand(0)), t.val(in.Operand(1))
		if ty := in.Operand(0).Type(); isAgg(ty) {
			t.storeAgg(v, p, ty)
			return
		}
		if vt := in.Operand(0).Type(); atomic(in) && vt.TypeKind() == llvm.IntegerTypeKind {
			// A C11 atomic store (#455).
			t.emit(t.fresh(), fmt.Sprintf("(.atomicStore %d)", bitWidth(vt)), v, p)
			return
		} else if atomic(in) {
			t.issue("atomic store of %s modelled as a plain store", typeName(vt))
		}
		t.emit(t.fresh(), ".store", v, p)
	case opAtomicRMW:
		t.atomicRMW(in)
	case llvm.GetElementPtr:
		t.gep(in)
	case llvm.Call:
		t.call(in)
	case llvm.Ret:
		t.rets = append(t.rets, t.cur)
		if in.OperandsCount() == 0 {
			u := t.fresh()
			t.emit(u, "(.const 1 0)")
			t.cur.term = fmt.Sprintf(".ret %d", u)
			return
		}
		t.cur.term = fmt.Sprintf(".ret %d", t.val(in.Operand(0)))
	case llvm.Br:
		if in.OperandsCount() == 1 {
			t.cur.term = t.jumpTo(in.Successor(0))
			return
		}
		c := t.fresh()
		t.emit(c, ".cond", t.val(in.Operand(0)))
		tb, fb := in.Successor(0), in.Successor(1)
		t.cur.term = fmt.Sprintf(".br %d %d %s %d %s", c, t.bbIndex[tb], list(t.edgeArgs(t.curBB, tb)), t.bbIndex[fb], list(t.edgeArgs(t.curBB, fb)))
	case llvm.Switch:
		t.switchInstr(in)
	case llvm.Unreachable:
		u := t.fresh()
		t.emit(u, ".unreachable")
		t.cur.term = fmt.Sprintf(".ret %d", u)
	default:
		what := strings.TrimSpace(in.String())
		t.issue("instruction %s not modelled", what)
		d := t.fresh()
		t.vars[in] = d
		t.emit(d, fmt.Sprintf("(.unsupported %q)", what))
	}
}

// gep folds constant indices into an offset and passes the others with
// their strides.
func (t *fnState) gep(in llvm.Value) {
	p := t.val(in.Operand(0))
	cur := in.GEPSourceElementType()
	var offset int64
	var idxs []int
	var strides []string
	for i := 1; i < in.OperandsCount(); i++ {
		idx := in.Operand(i)
		var stride int64
		if i == 1 {
			stride = int64(t.l.td.TypeAllocSize(cur))
		} else {
			switch cur.TypeKind() {
			case llvm.StructTypeKind:
				k := int(idx.ZExtValue())
				offset += int64(t.l.td.ElementOffset(cur, k))
				cur = cur.StructElementTypes()[k]
				continue
			case llvm.ArrayTypeKind:
				cur = cur.ElementType()
				stride = int64(t.l.td.TypeAllocSize(cur))
			default:
				t.issue("getelementptr into %s not modelled", typeName(cur))
				t.vars[in] = t.fresh()
				t.emit(t.vars[in], `(.unsupported "getelementptr")`)
				return
			}
		}
		if !idx.IsAConstantInt().IsNil() {
			offset += idx.SExtValue() * stride
			continue
		}
		idxs = append(idxs, t.val(idx))
		strides = append(strides, lint(stride))
	}
	t.vars[in] = t.fresh()
	nullUB := ""
	if t.l.opts.NullArith && inbounds(in) {
		nullUB = " true"
	}
	t.emit(t.vars[in], fmt.Sprintf("(.gep %s [%s]%s)", lint(offset), strings.Join(strides, ", "), nullUB), append([]int{p}, idxs...)...)
}

// syncPrep allocates the result register of a call that may end its
// block in a sync terminator -- a thread create/join or a lock/unlock,
// the concurrent machine's scheduling points -- and binds it to the
// call's SSA value when the call is not void (so a call like
// _raw_spin_lock_irqsave, which returns the flags its matching unlock
// is handed back, still has a value to give that argument, even though
// the model does not represent IRQ state and never reads it).
func (t *fnState) syncPrep(in llvm.Value) (d int, sync func(op string, args ...int)) {
	ty := in.Type()
	d = t.fresh()
	if ty.TypeKind() != llvm.VoidTypeKind {
		t.vars[in] = d
	}
	sync = func(op string, args ...int) {
		next := t.newBlock()
		// The continuation is a block of its own; its source is the first
		// instruction after the sync, not the block the sync is in.
		t.blocks[next].src = ""
		t.cur.term = fmt.Sprintf(".sync %s %s %d %d", op, list(args), d, next)
		t.cur = t.blocks[next]
		t.conc = true
	}
	return d, sync
}

// opAtomicRMW is LLVMAtomicRMW (llvm-c/Core.h), which the Go binding
// names no constant for.
const opAtomicRMW llvm.Opcode = 57

// atomic reports whether a load or store is atomic (C11 _Atomic,
// atomic_load/atomic_store, the __atomic builtins), of any ordering.
func atomic(in llvm.Value) bool {
	return in.Ordering() != llvm.AtomicOrderingNotAtomic
}

// atomicRMW lowers an atomicrmw on an integer (#455): an atomic load of
// the old value, the operation, and an atomic store of the new value. The
// three are ops of one block with no scheduling point between them, so
// no other thread runs in between, and the old value is the result. The
// binary operation is read from the instruction's text, which the C API
// does not otherwise give; nand, min/max and the float operations stay
// unmodelled.
func (t *fnState) atomicRMW(in llvm.Value) {
	ty := in.Type()
	fields := strings.Fields(strings.TrimSpace(in.String()))
	op := ""
	for i, f := range fields {
		if f == "atomicrmw" && i+1 < len(fields) {
			op = fields[i+1]
			if op == "volatile" && i+2 < len(fields) {
				op = fields[i+2]
			}
			break
		}
	}
	bin := map[string]string{
		"xchg": "", "add": "(.add false false false)", "sub": "(.sub false false false)",
		"and": ".and", "or": ".or", "xor": ".xor",
	}
	ins, ok := bin[op]
	t.vars[in] = t.fresh()
	if !ok || ty.TypeKind() != llvm.IntegerTypeKind {
		t.issue("instruction %s not modelled", strings.TrimSpace(in.String()))
		t.emit(t.vars[in], `(.unsupported "atomicrmw")`)
		return
	}
	p, v := t.val(in.Operand(0)), t.val(in.Operand(1))
	w := bitWidth(ty)
	t.emit(t.vars[in], fmt.Sprintf("(.atomicLoad %d)", w), p)
	nv := v
	if ins != "" {
		nv = t.fresh()
		t.emit(nv, ins, t.vars[in], v)
	}
	t.emit(t.fresh(), fmt.Sprintf("(.atomicStore %d)", w), nv, p)
}

// lhtCall lowers the concurrency shim's calls (examples/llvm/race/lht.h).
// A thread start, a join, a mutex lock/unlock and lht_preempt() end the
// block in a sync terminator; an atomic load or store is the dialect's atomic op; the
// mutex initialiser and the fence leave no state in the model.
func (t *fnState) lhtCall(in llvm.Value, name string) {
	d, sync := t.syncPrep(in)
	switch name {
	case "__lht_thread_create":
		fv := t.fresh()
		t.emit(fv, "(.resolveFn fnTable)", t.val(in.Operand(1)))
		sync(".threadCreate", fv, t.val(in.Operand(0)), t.val(in.Operand(2)))
	case "__lht_thread_join":
		sync(".threadJoin", t.val(in.Operand(0)))
	case "__lht_mutex_lock":
		sync(".lock", t.val(in.Operand(0)))
	case "__lht_mutex_unlock":
		sync(".unlock", t.val(in.Operand(0)))
	case "__lht_mutex_init":
		// A fresh mutex is unheld: the machine's holder map starts empty.
	case "__lht_fence":
		// Not modelled: the model orders nothing through a fence.
	case "__lht_yield":
		// lht_preempt(): a scheduling point that orders nothing (#436).
		sync(".yield")
	case "__lht_await":
		// lht_await(p, v): wait while *p == v (#487), the shim's
		// completions and wait queues.
		sync(".await", t.val(in.Operand(0)), t.val(in.Operand(1)))
	case "__lht_self":
		// lht_self(): the running thread's number (#398), for the shim's
		// one-CPU model of interrupt and preemption disabling.
		sync(".self")
	case "__lht_serial":
		// lht_serial_result(x): a value the linearizability oracle
		// compares with the serial orders' (#472); the concurrent machine
		// files it under the thread that ran it.
		t.cur.instrs = append(t.cur.instrs, fmt.Sprintf(".probe %q %d", "lht_serial", t.val(in.Operand(0))))
	case "__lht_atomic_load4", "__lht_atomic_load8":
		w := 32
		if name == "__lht_atomic_load8" {
			w = 64
		}
		t.emit(d, fmt.Sprintf("(.atomicLoad %d)", w), t.val(in.Operand(0)))
	case "__lht_atomic_store4", "__lht_atomic_store8":
		w := 32
		if name == "__lht_atomic_store8" {
			w = 64
		}
		t.emit(t.fresh(), fmt.Sprintf("(.atomicStore %d)", w),
			t.val(in.Operand(1)), t.val(in.Operand(0)))
	default:
		// A call the shim declares that this model does not know: its
		// result is havoc, its effects are not modelled.
		t.issue("call %s: not modelled", name)
		if ty := in.Type(); ty.TypeKind() == llvm.IntegerTypeKind {
			t.cur.instrs = append(t.cur.instrs, fmt.Sprintf(".havoc %d %d", d, t.havocSite(bitWidth(ty), "call "+name, in)))
		}
	}
}

// kernelSyncCall recognises a handful of real kernel and pthread
// synchronisation symbols, lowering them the same way lhtCall lowers
// lht.h's shim (examples/llvm/race/lht_kernel.h is the same table as C
// macros, for a model built against the shim instead of a real tree).
// A module built straight from a real tree's own build system, with no
// source edits and no header swap, keeps the kernel's own names
// (mutex_lock, _raw_spin_lock_irqsave, ...; #395), so without this table
// its concurrency goes unmodelled: model.Concurrent stays false and the
// race search never runs.
//
// Only mutex_lock/_unlock, pthread_mutex_lock/_unlock and the
// _raw_spin_* family are here, verified by hand against a real tree's
// own build (kernel/locking/{mutex,spinlock}.c, include/linux/spinlock_api_smp.h)
// on x86-64 SMP, a non-debug, non-realtime config: all compile to real,
// out-of-line, exported calls under exactly these names (a driver's own
// mutex_lock(m)/spin_lock_irqsave(l, f) calls the macro/inline wrapper
// that calls these). Two items on #395's own list are not, for reasons
// this build showed rather than assumed:
//   - a kernel atomic_t operation is not here: arch_atomic_read and
//     the rest of arch/x86/include/asm/atomic.h are declared
//     __always_inline, so on x86-64 they compile down to a plain
//     volatile load or store with no call left to recognise. The model
//     already treats a plain access as plain, which is right for
//     READ_ONCE/WRITE_ONCE but silently drops the atomicity of a real
//     atomic_t increment on this architecture; another architecture, or
//     a debug config that keeps these out of line, may differ.
//   - pthread_create/pthread_join are not here: pthread_create's handle
//     argument is a pointer, matching lht.h's "the handle is the
//     address of the variable" identity scheme, but pthread_join takes
//     the pthread_t by value, not its address, so the join side has no
//     address left to match the create side's identity by. Threads in
//     a kernel model come from #396's synthesised entry points instead,
//     not from a real thread-creation call in driver code.
func (t *fnState) kernelSyncCall(in llvm.Value, name string) bool {
	isLock, isUnlock := lockCallKind(name)
	switch {
	case isLock:
		_, sync := t.syncPrep(in)
		sync(".lock", t.val(in.Operand(0)))
		return true
	case isUnlock:
		// _raw_spin_unlock_irqrestore's second argument is the flags
		// _raw_spin_lock_irqsave returned; the model has no IRQ state to
		// restore, so it is dropped rather than passed to the lock op.
		_, sync := t.syncPrep(in)
		sync(".unlock", t.val(in.Operand(0)))
		return true
	}
	return false
}

// lockCallKind names the lock/unlock calls kernelSyncCall recognises
// (#395's kernel/pthread family) plus the concurrency shim's own names
// (examples/llvm/race/lht.h's __lht_mutex_lock/_unlock): lockdom.go's
// stage-2 analysis (#397) needs the shim names too, to run against this
// repo's own shim-based ground truth, but call()'s __lht_ prefix check
// dispatches those to lhtCall before kernelSyncCall ever sees them, so
// listing them here does not change kernelSyncCall's own behaviour.
func lockCallKind(name string) (isLock, isUnlock bool) {
	switch name {
	case "mutex_lock", "pthread_mutex_lock", "__lht_mutex_lock",
		"_raw_spin_lock", "_raw_spin_lock_bh", "_raw_spin_lock_irq", "_raw_spin_lock_irqsave":
		return true, false
	case "mutex_unlock", "pthread_mutex_unlock", "__lht_mutex_unlock",
		"_raw_spin_unlock", "_raw_spin_unlock_bh", "_raw_spin_unlock_irq", "_raw_spin_unlock_irqrestore":
		return false, true
	}
	return false, false
}

// call: a call to a function of the module is the core's call terminator
// (the block ends there; a fallback block havocs the result if the callee
// gets stuck); a call to a declaration is havoc, its effects unmodelled;
// debug and lifetime intrinsics are dropped.
func (t *fnState) call(in llvm.Value) {
	callee := in.CalledValue()
	if callee.IsAFunction().IsNil() {
		t.indirectCall(in, callee)
		return
	}
	name := callee.Name()
	if strings.HasPrefix(name, "llvm.dbg.") || strings.HasPrefix(name, "llvm.lifetime.") {
		return
	}
	switch {
	case strings.HasPrefix(name, "llvm.memcpy.") || strings.HasPrefix(name, "llvm.memmove."):
		dst, src, n := t.val(in.Operand(0)), t.val(in.Operand(1)), t.val(in.Operand(2))
		t.emit(t.fresh(), fmt.Sprintf("(.memcpy %v)", strings.HasPrefix(name, "llvm.memmove.")), dst, src, n)
		return
	case strings.HasPrefix(name, "llvm.smin.") || strings.HasPrefix(name, "llvm.smax.") ||
		strings.HasPrefix(name, "llvm.umin.") || strings.HasPrefix(name, "llvm.umax."):
		which := map[string]int{"smin": 0, "smax": 1, "umin": 2, "umax": 3}[strings.Split(name, ".")[1]]
		a, b := t.val(in.Operand(0)), t.val(in.Operand(1))
		t.vars[in] = t.fresh()
		t.emit(t.vars[in], fmt.Sprintf("(.minmax %d)", which), a, b)
		return
	case strings.HasPrefix(name, "llvm.abs."):
		a, p := t.val(in.Operand(0)), t.val(in.Operand(1))
		t.vars[in] = t.fresh()
		t.emit(t.vars[in], ".abs", a, p)
		return
	case strings.HasPrefix(name, "llvm.ctlz.") || strings.HasPrefix(name, "llvm.cttz.") || strings.HasPrefix(name, "llvm.ctpop.") ||
		(strings.HasPrefix(name, "llvm.bswap.") || strings.HasPrefix(name, "llvm.bitreverse.")) && in.Type().TypeKind() == llvm.IntegerTypeKind:
		which := map[string]int{"ctlz": 0, "cttz": 1, "ctpop": 2, "bswap": 3, "bitreverse": 4}[strings.Split(name, ".")[1]]
		args := []int{t.val(in.Operand(0))}
		if which < 2 {
			args = append(args, t.val(in.Operand(1)))
		}
		t.vars[in] = t.fresh()
		t.emit(t.vars[in], fmt.Sprintf("(.bitCount %d)", which), args...)
		return
	case strings.HasPrefix(name, "llvm.fshl.") || (strings.HasPrefix(name, "llvm.fshr.") && in.Type().TypeKind() == llvm.IntegerTypeKind):
		a, b, c := t.val(in.Operand(0)), t.val(in.Operand(1)), t.val(in.Operand(2))
		t.vars[in] = t.fresh()
		t.emit(t.vars[in], "."+strings.Split(name, ".")[1], a, b, c)
		return
	case strings.HasPrefix(name, "llvm.fabs.") || strings.HasPrefix(name, "llvm.sqrt.") ||
		strings.HasPrefix(name, "llvm.floor.") || strings.HasPrefix(name, "llvm.ceil.") ||
		strings.HasPrefix(name, "llvm.trunc.") || strings.HasPrefix(name, "llvm.round."):
		a := t.val(in.Operand(0))
		t.vars[in] = t.fresh()
		t.emit(t.vars[in], fmt.Sprintf("(.fun1 %q)", strings.Split(name, ".")[1]), a)
		return
	case strings.HasPrefix(name, "llvm.fmuladd.") || strings.HasPrefix(name, "llvm.fma."):
		a, b, c := t.val(in.Operand(0)), t.val(in.Operand(1)), t.val(in.Operand(2))
		t.vars[in] = t.fresh()
		t.emit(t.vars[in], ".fma", a, b, c)
		return
	case strings.HasPrefix(name, "llvm.memset."):
		dst, b, n := t.val(in.Operand(0)), t.val(in.Operand(1)), t.val(in.Operand(2))
		t.emit(t.fresh(), ".memset", dst, b, n)
		return
	}
	// Only the shim's markers, which have no body in the model build; a
	// helper the shim defines under the same prefix is an ordinary call.
	if strings.HasPrefix(name, "__lht_") && callee.IsDeclaration() {
		t.lhtCall(in, name)
		return
	}
	if t.kernelSyncCall(in, name) {
		return
	}
	if k, ok := panics[name]; ok {
		// The call never returns: the block ends in the panic.
		t.cur.term = ".panic ." + k
		t.dead = true
		return
	}
	ty := in.Type()
	if name == "runtime.alloc" {
		t.vars[in] = t.fresh()
		t.emit(t.vars[in], ".goAlloc", t.val(in.Operand(0)))
		return
	}
	// C's heap (#269), unless the module defines a function of the name:
	// malloc and calloc are fresh zeroed objects (malloc's bytes are left
	// zero, not uninitialised, so that a read of them is not undefined
	// behaviour the replay cannot see); free ends an object's lifetime;
	// realloc copies into a fresh object and frees the old one.
	if _, defined := t.l.fids[name]; !defined {
		switch name {
		case "malloc":
			t.vars[in] = t.fresh()
			t.emit(t.vars[in], ".goAlloc", t.val(in.Operand(0)))
			return
		case "calloc":
			n := t.fresh()
			t.emit(n, "(.mul false false false)", t.val(in.Operand(0)), t.val(in.Operand(1)))
			t.vars[in] = t.fresh()
			t.emit(t.vars[in], ".goAlloc", n)
			return
		case "free":
			t.emit(t.fresh(), ".cfree", t.val(in.Operand(0)))
			return
		case "realloc":
			t.vars[in] = t.fresh()
			t.emit(t.vars[in], ".realloc", t.val(in.Operand(0)), t.val(in.Operand(1)))
			return
		case "__errno_location":
			// errno: a thread-local int the model holds as a synthetic
			// zero global (#271). strtod and friends do not set it, so a
			// caller's errno==ERANGE check is simply false.
			t.vars[in] = t.fresh()
			t.emit(t.vars[in], fmt.Sprintf("(.global %d)", t.l.errnoGlobal()))
			return
		case "__ctype_b_loc", "__ctype_tolower_loc", "__ctype_toupper_loc":
			// glibc's ctype tables (isdigit, isspace, tolower, ...): the
			// call returns a pointer to a cell holding a pointer into the
			// table, which the model holds as a synthetic global (#271).
			t.vars[in] = t.fresh()
			t.emit(t.vars[in], fmt.Sprintf("(.global %d)", t.l.ctypeLoc(name)))
			return
		case "strtod", "strtof", "__strtod_internal":
			// strtod(nptr, endptr): parse a decimal float from memory and
			// set endptr (#271). endptr may be null (one operand short).
			nptr := t.val(in.Operand(0))
			var endptr int
			if in.OperandsCount() >= 3 {
				endptr = t.val(in.Operand(1))
			} else {
				e := t.fresh()
				t.emit(e, ".null")
				endptr = e
			}
			t.vars[in] = t.fresh()
			t.emit(t.vars[in], ".strtod", nptr, endptr)
			return
		case "printf", "fprintf", "dprintf", "vprintf", "vfprintf", "__printf_chk", "__fprintf_chk",
			"puts", "fputs", "fputc", "putc", "putchar", "fflush", "fwrite", "perror", "setbuf", "setvbuf":
			// Output (#485): a no-op that consumes its arguments, so that a
			// model that prints before it aborts reaches the abort. What is
			// printed is not read (a race on it is not seen). A character
			// call returns its character, fwrite its count, the others 0.
			t.issue("call %s: output not modelled (a no-op)", name)
			if ty.TypeKind() == llvm.IntegerTypeKind {
				switch name {
				case "fputc", "putc", "putchar":
					t.vars[in] = t.val(in.Operand(0))
				case "fwrite":
					t.vars[in] = t.val(in.Operand(2))
				default:
					t.vars[in] = t.fresh()
					t.emit(t.vars[in], fmt.Sprintf("(.const %d 0)", ty.IntTypeWidth()))
				}
			}
			return
		case "strlen", "strcmp", "strncmp", "memcmp", "strchr", "strcpy", "strncpy", "tolower", "toupper":
			// string.h and ctype.h, byte by byte over the model's memory.
			args := make([]int, in.OperandsCount()-1)
			for k := range args {
				args[k] = t.val(in.Operand(k))
			}
			t.vars[in] = t.fresh()
			t.emit(t.vars[in], fmt.Sprintf("(.cstr %q)", name), args...)
			return
		}
	}
	d := t.fresh()
	if ty.TypeKind() != llvm.VoidTypeKind {
		t.vars[in] = d
	}
	fid, known := t.l.fids[name]
	if !known && llvm.NextInstruction(in).InstructionOpcode() == llvm.Unreachable {
		// A call that does not return (an unmodelled panic or exit).
		t.issue("call %s does not return: taken as a panic", name)
		t.cur.term = ".panic .explicit"
		t.dead = true
		return
	}
	if !known {
		if ty.TypeKind() == llvm.IntegerTypeKind || isFloat(ty) {
			t.issue("call %s: result is havoc, effects not modelled", name)
			t.cur.instrs = append(t.cur.instrs, fmt.Sprintf(".havoc %d %d", d, t.havocSite(bitWidth(ty), "call "+name, in)))
		} else if ty.TypeKind() == llvm.VoidTypeKind {
			t.issue("call %s: effects not modelled", name)
		} else {
			t.issue("call %s returning %s not modelled", name, typeName(ty))
			t.emit(d, fmt.Sprintf("(.unsupported %q)", "call "+name))
		}
		return
	}
	var args []int
	for i := 0; i < in.OperandsCount()-1; i++ {
		args = append(args, t.val(in.Operand(i)))
	}
	next, fb := t.newBlock(), t.newBlock()
	t.blocks[fb].instrs = []string{t.fallback(d, ty, name, in)}
	t.blocks[fb].term = fmt.Sprintf(".jump %d []", next)
	t.cur.term = fmt.Sprintf(".call %d %s %d %d [] %d", fid, list(args), d, next, fb)
	t.l.calls[t.index] = append(t.l.calls[t.index], fid)
	t.cur = t.blocks[next]
}

// fallback is what a call's result is when the callee gets stuck: havoc for
// an integer (or no result), stuck for anything else (an aggregate or
// pointer of havoc would be a value the callee cannot return).
func (t *fnState) fallback(d int, ty llvm.Type, what string, in llvm.Value) string {
	if ty.TypeKind() == llvm.IntegerTypeKind || isFloat(ty) || ty.TypeKind() == llvm.VoidTypeKind {
		w := 64
		if ty.TypeKind() != llvm.VoidTypeKind {
			w = bitWidth(ty)
		}
		return fmt.Sprintf(".havoc %d %d", d, t.havocSite(w, "the result of "+what+" when it got stuck", in))
	}
	return fmt.Sprintf(".op %d (.unsupported %q) []", d, "stuck callee "+what)
}

// indirectCall calls through a function value: the core's callv, whose
// fallback havocs the result when the value is not a modelled function.
func (t *fnState) indirectCall(in, callee llvm.Value) {
	fv := t.fresh()
	t.emit(fv, "(.resolveFn fnTable)", t.val(callee))
	var args []int
	for i := 0; i < in.OperandsCount()-1; i++ {
		args = append(args, t.val(in.Operand(i)))
	}
	d := t.fresh()
	ty := in.Type()
	if ty.TypeKind() != llvm.VoidTypeKind {
		t.vars[in] = d
	}
	next, fb := t.newBlock(), t.newBlock()
	t.blocks[fb].instrs = []string{t.fallback(d, ty, "a call through a function value", in)}
	t.blocks[fb].term = fmt.Sprintf(".jump %d []", next)
	t.cur.term = fmt.Sprintf(".callv %d %s %d %d [] %d", fv, list(args), d, next, fb)
	t.l.indirect[t.index] = true
	t.cur = t.blocks[next]
}

// switchInstr is a chain of equality tests.
func (t *fnState) switchInstr(in llvm.Value) {
	v := t.val(in.Operand(0))
	w := in.Operand(0).Type().IntTypeWidth()
	n := in.SuccessorsCount()
	for i := 1; i < n; i++ {
		k := in.Operand(2 * i)
		kv := t.fresh()
		t.emit(kv, fmt.Sprintf("(.const %d %s)", w, lint(k.SExtValue())))
		e, c := t.fresh(), t.fresh()
		t.emit(e, "(.icmp .eq)", v, kv)
		t.emit(c, ".cond", e)
		dest := in.Successor(i)
		rest := t.newBlock()
		t.cur.term = fmt.Sprintf(".br %d %d %s %d []", c, t.bbIndex[dest], list(t.edgeArgs(t.curBB, dest)), rest)
		t.cur = t.blocks[rest]
	}
	t.cur.term = t.jumpTo(in.Successor(0))
}
