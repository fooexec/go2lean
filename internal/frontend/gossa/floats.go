package gossa

import (
	"fmt"
	"go/token"
	"go/types"
	"os"
	"runtime"
	"strings"

	"github.com/fooexec/countersign/internal/ir"
	"golang.org/x/tools/go/ssa"
)

// Floats (#148): a w-bit float is `.int w bits`, its IEEE 754 encoding, and
// the dialect's float ops compute with Lean's Float and Float32. A float the
// model does not know (an opaque input, a float64 a JSON decoder holds as
// decimal bytes it cannot read) makes the op's result havoc, as before.

var floatBinKinds = map[token.Token]int{token.ADD: 0, token.SUB: 1, token.MUL: 2, token.QUO: 3}

var floatCmpKinds = map[token.Token]int{
	token.EQL: 0, token.NEQ: 1, token.LSS: 2, token.LEQ: 3, token.GTR: 4, token.GEQ: 5,
}

// floatBinOp lowers x op y on w-bit floats: + - * / and the comparisons.
func (t *fnState) floatBinOp(x *ssa.BinOp, w int) error {
	var op ir.Op
	if k, ok := floatBinKinds[x.Op]; ok {
		op = ir.Raw(fmt.Sprintf("(.fbin %d %d)", k, w))
	} else if k, ok := floatCmpKinds[x.Op]; ok {
		op = ir.Raw(fmt.Sprintf("(.fcmp %d %d)", k, w))
	} else {
		return fmt.Errorf("float operator %s not supported", x.Op)
	}
	a, err := t.val(x.X)
	if err != nil {
		return err
	}
	b, err := t.val(x.Y)
	if err != nil {
		return err
	}
	return t.floatGuarded(x, w, op, []ir.Var{a, b}, fmt.Sprintf("%s on %s", x.Op, x.X.Type()))
}

// floatGuarded binds x to op(args) when every argument is a w-bit float the
// model knows (fknown), and to a havoc value of x's type otherwise.
func (t *fnState) floatGuarded(x ssa.Value, w int, op ir.Op, args []ir.Var, what string) error {
	dst := t.def(x)
	if fromConstants(x, 8) {
		// Known whatever the run: no guard.
		t.emit(ir.Instr{Dst: dst, Op: op, Args: args})
		return nil
	}
	known := t.fresh()
	t.emit(ir.Instr{Dst: known, Op: ir.Raw(fmt.Sprintf("(.fknown %d)", w)), Args: args})
	return t.guarded(known, func() error {
		t.emit(ir.Instr{Dst: dst, Op: op, Args: args})
		return nil
	}, func() error {
		if !fromConstants(x, 8) {
			t.issue("%s on a float the model does not know is havoc", what)
		}
		return t.havocInto(dst, x.Type(), t.f.Name()+": "+what, "opaque-op", "")
	})
}

// guarded branches on cond: known() in one block, unknown() in the other,
// both joining after.
func (t *fnState) guarded(cond ir.Var, known, unknown func() error) error {
	yes := len(t.out.Blocks)
	no, join := yes+1, yes+2
	t.cur.Term = ir.Term{Kind: ir.TermBr, Cond: cond, T: yes, F: no}
	name := t.cur.Name
	t.out.Blocks = append(t.out.Blocks, ir.Block{Name: name + ".float"}, ir.Block{Name: name + ".float-unknown"}, ir.Block{Name: name + ".float-join"})
	t.cur = &t.out.Blocks[yes]
	if err := known(); err != nil {
		return err
	}
	t.cur.Term = ir.Term{Kind: ir.TermJump, B: join}
	t.cur = &t.out.Blocks[no]
	if err := unknown(); err != nil {
		return err
	}
	t.cur.Term = ir.Term{Kind: ir.TermJump, B: join}
	t.cur = &t.out.Blocks[join]
	return nil
}

// floatConv lowers a conversion with a float on either side: integer to
// float (rounded to nearest even), float to integer (truncated; out of range
// or NaN, which Go leaves to the machine, havoc), and float32 <-> float64.
func (t *fnState) floatConv(dst, src ssa.Value) (bool, error) {
	dw, dstFloat := floatWidth(dst.Type())
	sw, srcFloat := floatWidth(src.Type())
	if !dstFloat && !srcFloat {
		return false, nil
	}
	what := fmt.Sprintf("conversion %s -> %s", src.Type(), dst.Type())
	switch {
	case dstFloat && srcFloat:
		a, err := t.val(src)
		if err != nil {
			return true, err
		}
		return true, t.floatGuarded(dst, sw, ir.Raw(fmt.Sprintf("(.fconv %d %d)", sw, dw)), []ir.Var{a}, what)
	case dstFloat:
		_, signed, ok := intWidth(src.Type())
		if !ok {
			return false, nil
		}
		a, err := t.val(src)
		if err != nil {
			return true, err
		}
		t.emit(ir.Instr{Dst: t.def(dst), Op: ir.Raw(fmt.Sprintf("(.itof %d %v)", dw, signed)), Args: []ir.Var{a}})
		return true, nil
	default:
		iw, signed, ok := intWidth(dst.Type())
		if !ok {
			return false, nil
		}
		a, err := t.val(src)
		if err != nil {
			return true, err
		}
		if replayArch() == "amd64" {
			// Out of range and NaN as the machine the replay runs on
			// converts them (#207): exact for every float the model knows.
			return true, t.floatGuarded(dst, sw, ir.Raw(fmt.Sprintf("(.ftoiAmd64 %d %d %v)", sw, iw, signed)), []ir.Var{a}, what)
		}
		inRange := t.fresh()
		t.emit(ir.Instr{Dst: inRange, Op: ir.Raw(fmt.Sprintf("(.ftoiOk %d %d %v)", sw, iw, signed)), Args: []ir.Var{a}})
		res := t.def(dst)
		return true, t.guarded(inRange, func() error {
			t.emit(ir.Instr{Dst: res, Op: ir.Raw(fmt.Sprintf("(.ftoi %d %d %v)", sw, iw, signed)), Args: []ir.Var{a}})
			return nil
		}, func() error {
			t.issue("%s out of range, NaN or unknown is havoc", what)
			return t.havocInto(res, dst.Type(), t.f.Name()+": "+what, "opaque-op", "")
		})
	}
}

// replayArch is the architecture the replay's go test runs on: GOARCH
// when set, else the machine's. Go leaves a float-to-integer conversion out
// of range to the machine, so the model converts as that one does.
func replayArch() string {
	if a := os.Getenv("GOARCH"); a != "" {
		return a
	}
	return runtime.GOARCH
}

// floatMathCall lowers math.Float64bits, Float64frombits, Float32bits and
// Float32frombits: a float is its bits in the model, so they convert
// nothing; Float64bits of a float64 decoded from JSON reads its decimal
// bytes (fconv to the same width). math.Sqrt is the dialect's fsqrt (IEEE
// square root, correctly rounded, as Go's).
func (t *fnState) floatMathCall(x *ssa.Call, callee *ssa.Function) (bool, error) {
	var w int
	toBits := false
	switch name := callee.String(); name {
	case "math.Sqrt", "math.sqrt":
		if len(x.Call.Args) != 1 {
			return false, nil
		}
		a, err := t.val(x.Call.Args[0])
		if err != nil {
			return true, err
		}
		return true, t.floatGuarded(x, 64, ir.Raw("(.fsqrt 64)"), []ir.Var{a}, name)
	case "math.exp", "math.log":
		if t.f.Pkg != nil && t.f.Pkg.Pkg.Path() == "math" && t.f.Name() != callee.Name() {
			if exact, arch := portableArch[t.f.Name()]; arch && !exact {
				t.assume("math.%s: Go's portable %s (exact where Go runs it); amd64 and arm64 run assembly instead, whose result differs: %s",
					t.f.Name(), callee.Name(), portableDiff[t.f.Name()])
			}
		}
		return false, nil
	// internal/strconv's own copies, which reinterpret the float through
	// unsafe so as not to import math (FormatFloat's genericFtoa).
	case "math.Float64bits", "internal/strconv.float64bits":
		w, toBits = 64, true
	case "math.Float32bits", "internal/strconv.float32bits":
		w, toBits = 32, true
	case "math.Float64frombits", "internal/strconv.float64frombits":
		w = 64
	case "math.Float32frombits", "internal/strconv.float32frombits":
		w = 32
	default:
		return false, nil
	}
	if len(x.Call.Args) != 1 {
		return false, nil
	}
	a, err := t.val(x.Call.Args[0])
	if err != nil {
		return true, err
	}
	if !toBits {
		// The bits are the float.
		t.vars[x] = a
		return true, nil
	}
	return true, t.floatGuarded(x, w, ir.Raw(fmt.Sprintf("(.fconv %d %d)", w, w)), []ir.Var{a}, callee.Name())
}

// portableArch are math's functions with an amd64 assembly version, and
// whether the portable Go version gives the assembly's bits: on 3 million
// inputs (special values, random bits, typical ranges) Floor, Ceil, Trunc,
// Modf, Max, Min and Hypot agree on every one; Exp and Log do not
// (portableDiff). Measured by docs/eval/floats/archdiff.
var portableArch = map[string]bool{
	"Floor": true, "Ceil": true, "Trunc": true, "Max": true, "Min": true, "Modf": true, "Hypot": true,
	"Exp": false, "Log": false,
}

var portableDiff = map[string]string{
	"Exp": "1 ulp on 8% of inputs, and +Inf from about 709.78 where the portable result is finite",
	"Log": "on subnormal inputs (Log(5e-324): -709.09 against -744.44)",
}

// portableMath makes math's calls of its assembly functions (archFloor,
// archExp, ...: declared without a body) call the portable Go version
// instead (floor, exp, ...), the one Go runs where there is no assembly.
func portableMath(sprog *ssa.Program) {
	m := sprog.ImportedPackage("math")
	if m == nil {
		return
	}
	for _, mem := range m.Members {
		f, ok := mem.(*ssa.Function)
		if !ok {
			continue
		}
		for _, b := range f.Blocks {
			for _, in := range b.Instrs {
				c, ok := in.(ssa.CallInstruction)
				if !ok {
					continue
				}
				callee, ok := c.Common().Value.(*ssa.Function)
				if !ok || callee.Pkg != m || len(callee.Blocks) > 0 || !strings.HasPrefix(callee.Name(), "arch") || len(callee.Name()) < 5 {
					continue
				}
				rest := callee.Name()[4:]
				if portable := m.Func(strings.ToLower(rest[:1]) + rest[1:]); portable != nil && len(portable.Blocks) > 0 {
					c.Common().Value = portable
				}
			}
		}
	}
}

// complexWidth is the width of a complex type's parts: 64 for complex128
// (and untyped complex constants), 32 for complex64. A complex number is
// the struct of its parts' bits in the model (#207).
func complexWidth(t types.Type) (int, bool) {
	b, ok := t.Underlying().(*types.Basic)
	if !ok {
		return 0, false
	}
	switch b.Kind() {
	case types.Complex64:
		return 32, true
	case types.Complex128, types.UntypedComplex:
		return 64, true
	}
	return 0, false
}

var complexBinKinds = map[token.Token]int{token.ADD: 0, token.SUB: 1, token.MUL: 2, token.QUO: 3}

// complexBinOp lowers x op y on complex numbers with w-bit parts: + - * /
// (as Go computes them, cbin) and == !=.
func (t *fnState) complexBinOp(x *ssa.BinOp, w int) error {
	a, err := t.val(x.X)
	if err != nil {
		return err
	}
	b, err := t.val(x.Y)
	if err != nil {
		return err
	}
	what := fmt.Sprintf("%s on %s", x.Op, x.X.Type())
	if k, ok := complexBinKinds[x.Op]; ok {
		return t.complexGuarded(x, w, ir.Raw(fmt.Sprintf("(.cbin %d %d)", k, w)), []ir.Var{a, b}, what)
	}
	switch x.Op {
	case token.EQL:
		return t.complexGuarded(x, w, ir.Raw(fmt.Sprintf("(.ceq %d)", w)), []ir.Var{a, b}, what)
	case token.NEQ:
		eq := t.fresh()
		dst := t.def(x)
		known := t.fresh()
		t.emit(ir.Instr{Dst: known, Op: ir.Raw(fmt.Sprintf("(.cknown %d)", w)), Args: []ir.Var{a, b}})
		return t.guarded(known, func() error {
			t.emit(ir.Instr{Dst: eq, Op: ir.Raw(fmt.Sprintf("(.ceq %d)", w)), Args: []ir.Var{a, b}})
			t.emit(ir.Instr{Dst: dst, Op: ir.Simple("not"), Args: []ir.Var{eq}})
			return nil
		}, func() error {
			if !fromConstants(x, 8) {
				t.issue("%s on a complex number the model does not know is havoc", what)
			}
			return t.havocInto(dst, x.Type(), t.f.Name()+": "+what, "opaque-op", "")
		})
	}
	return fmt.Errorf("complex operator %s not supported", x.Op)
}

// complexGuarded binds x to op(args) when every argument is a complex
// number with known w-bit parts, and to a havoc value otherwise (an input's
// complex number, which the search does not generate).
func (t *fnState) complexGuarded(x ssa.Value, w int, op ir.Op, args []ir.Var, what string) error {
	dst := t.def(x)
	if fromConstants(x, 8) {
		// Known whatever the run: no guard.
		t.emit(ir.Instr{Dst: dst, Op: op, Args: args})
		return nil
	}
	known := t.fresh()
	t.emit(ir.Instr{Dst: known, Op: ir.Raw(fmt.Sprintf("(.cknown %d)", w)), Args: args})
	return t.guarded(known, func() error {
		t.emit(ir.Instr{Dst: dst, Op: op, Args: args})
		return nil
	}, func() error {
		if !fromConstants(x, 8) {
			t.issue("%s on a complex number the model does not know is havoc", what)
		}
		return t.havocInto(dst, x.Type(), t.f.Name()+": "+what, "opaque-op", "")
	})
}

// fromConstants says whether v is computed from constants only (within
// depth steps): a constant, or a conversion, arithmetic or complex/real/
// imag of such values. The guard's unknown branch is then never taken, and
// is not a gap of the function's model.
func fromConstants(v ssa.Value, depth int) bool {
	if depth == 0 {
		return false
	}
	switch v := v.(type) {
	case *ssa.Const:
		return true
	case *ssa.Convert:
		return fromConstants(v.X, depth-1)
	case *ssa.ChangeType:
		return fromConstants(v.X, depth-1)
	case *ssa.UnOp:
		return v.Op == token.SUB && fromConstants(v.X, depth-1)
	case *ssa.BinOp:
		return fromConstants(v.X, depth-1) && fromConstants(v.Y, depth-1)
	case *ssa.Call:
		if bi, ok := v.Call.Value.(*ssa.Builtin); ok {
			switch bi.Name() {
			case "complex", "real", "imag":
				for _, a := range v.Call.Args {
					if !fromConstants(a, depth-1) {
						return false
					}
				}
				return true
			}
		}
	}
	return false
}

// complexBuiltin lowers complex(r, i), real(c) and imag(c).
func (t *fnState) complexBuiltin(x *ssa.Call, name string) (bool, error) {
	switch name {
	case "complex":
		if _, ok := complexWidth(x.Type()); !ok {
			return false, nil
		}
		r, err := t.val(x.Call.Args[0])
		if err != nil {
			return true, err
		}
		i, err := t.val(x.Call.Args[1])
		if err != nil {
			return true, err
		}
		t.emit(ir.Instr{Dst: t.def(x), Op: ir.Raw("(.cmake 0)"), Args: []ir.Var{r, i}})
		return true, nil
	case "real", "imag":
		w, ok := complexWidth(x.Call.Args[0].Type())
		if !ok {
			return false, nil
		}
		c, err := t.val(x.Call.Args[0])
		if err != nil {
			return true, err
		}
		i := 0
		if name == "imag" {
			i = 1
		}
		return true, t.complexGuarded(x, w, ir.Field{I: i}, []ir.Var{c}, name)
	}
	return false, nil
}
