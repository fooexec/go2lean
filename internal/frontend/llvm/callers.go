//go:build llvm15 || llvm16 || llvm17 || llvm18 || llvm19 || llvm20 || llvm21 || llvm22 || llvm23

package llvm

import (
	"sort"

	"tinygo.org/x/go-llvm"
)

// Callers a file shows (#415). Inlining merges a small helper into each
// caller, but a function it does not inline (too large, recursive, or
// called through a pointer) is analysed on its own, from an entry where
// nothing is known held: an ioctl handler called under its dispatcher's
// mutex, through the handler table, looks unlocked. When every caller of
// a function is in the file, what all of them hold at the call is held at
// its entry, and what all of them pass for an argument is what it gets: a
// handler whose dispatcher passes a stack buffer fills an object no other
// thread sees.
//
// A function's callers are all seen ("closed") when it is internal
// (static) and its address goes nowhere but into the callee position of
// calls in the module, or into the initializer of an internal global
// that is itself only read: a table of handlers. The indirect calls of
// its type are then call sites too (an over-approximation, which a must
// analysis can afford: an extra site only removes locks). A function
// whose address escapes (passed to a registration call, stored, or in a
// table that escapes) or that is external has callers the file may not
// show: its entry stays unknown, as before.

type callSite struct {
	caller llvm.Value
	block  int
	instr  llvm.Value
}

// funcFlow is one function's own dataflow.
type funcFlow struct {
	blocks  []llvm.BasicBlock
	index   map[llvm.BasicBlock]int
	inSet   []heldSet
	visited []bool
}

type callGraph struct {
	flows  map[llvm.Value]*funcFlow
	sites  map[llvm.Value][]callSite
	closed map[llvm.Value]bool
}

func buildCallGraph(m llvm.Module) *callGraph {
	g := &callGraph{flows: map[llvm.Value]*funcFlow{}, sites: map[llvm.Value][]callSite{}, closed: map[llvm.Value]bool{}}
	var defined []llvm.Value
	for f := m.FirstFunction(); !f.IsNil(); f = llvm.NextFunction(f) {
		if f.IsDeclaration() {
			continue
		}
		defined = append(defined, f)
		blocks, index := funcBlocks(f)
		in, vis := flowOf(blocks, index)
		g.flows[f] = &funcFlow{blocks, index, in, vis}
	}
	// Which functions have every caller in the module, and which of
	// those are reached through a table.
	tabled := map[llvm.Type][]llvm.Value{}
	for _, f := range defined {
		if l := f.Linkage(); l != llvm.InternalLinkage && l != llvm.PrivateLinkage {
			continue
		}
		closed, inTable := addressStaysLocal(f)
		g.closed[f] = closed
		if closed && inTable {
			tabled[f.GlobalValueType()] = append(tabled[f.GlobalValueType()], f)
		}
	}
	for _, f := range defined {
		fl := g.flows[f]
		for bi, b := range fl.blocks {
			for in := b.FirstInstruction(); !in.IsNil(); in = llvm.NextInstruction(in) {
				if in.InstructionOpcode() != llvm.Call {
					continue
				}
				callee := in.CalledValue()
				site := callSite{f, bi, in}
				if fn := callee.IsAFunction(); !fn.IsNil() {
					if !fn.IsDeclaration() {
						g.sites[fn] = append(g.sites[fn], site)
					}
					continue
				}
				if !callee.IsAInlineAsm().IsNil() {
					continue
				}
				for _, t := range tabled[in.CalledFunctionType()] {
					g.sites[t] = append(g.sites[t], site)
				}
			}
		}
	}
	return g
}

// addressStaysLocal says whether every use of f is a direct call or a
// non-escaping internal table (and whether some use is such a table).
func addressStaysLocal(f llvm.Value) (closed, inTable bool) {
	for u := f.FirstUse(); !u.IsNil(); u = u.NextUse() {
		user := u.User()
		if user.IsAInstruction().IsNil() {
			// A constant: an initializer (of a table) or a constant
			// expression over f.
			if !constantStaysLocal(user, 0) {
				return false, false
			}
			inTable = true
			continue
		}
		if user.InstructionOpcode() != llvm.Call || user.CalledValue() != f {
			return false, false
		}
		for i := 0; i < user.OperandsCount()-1; i++ {
			if user.Operand(i) == f {
				return false, false // passed as an argument too
			}
		}
	}
	return true, inTable
}

// constantStaysLocal follows a constant that contains a function's
// address up to the globals it initializes: each must be internal and
// only read.
func constantStaysLocal(c llvm.Value, depth int) bool {
	if depth > 8 {
		return false
	}
	if gv := c.IsAGlobalVariable(); !gv.IsNil() {
		if l := gv.Linkage(); l != llvm.InternalLinkage && l != llvm.PrivateLinkage {
			return false
		}
		return onlyRead(gv, map[llvm.Value]bool{}, 0)
	}
	if c.FirstUse().IsNil() {
		return false
	}
	for u := c.FirstUse(); !u.IsNil(); u = u.NextUse() {
		user := u.User()
		if !user.IsAInstruction().IsNil() {
			return false // the function used through a cast, in code
		}
		if !constantStaysLocal(user, depth+1) {
			return false
		}
	}
	return true
}

// onlyRead says whether a pointer is only loaded from, compared, or used
// to compute addresses that are.
func onlyRead(v llvm.Value, seen map[llvm.Value]bool, depth int) bool {
	if seen[v] || depth > 32 {
		return true
	}
	seen[v] = true
	for u := v.FirstUse(); !u.IsNil(); u = u.NextUse() {
		user := u.User()
		op := user.InstructionOpcode()
		if ce := user.IsAConstantExpr(); !ce.IsNil() {
			op = ce.Opcode()
		} else if user.IsAInstruction().IsNil() {
			return false
		}
		switch op {
		case llvm.Load, llvm.ICmp:
		case llvm.GetElementPtr, llvm.BitCast, llvm.PHI, llvm.Select:
			if !onlyRead(user, seen, depth+1) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// lockSet is a set of locks by ID; top is "every lock", the start of a
// must analysis.
type lockSet struct {
	top   bool
	locks map[string]HeldLock
}

func (s lockSet) meet(o lockSet) lockSet {
	switch {
	case s.top:
		return o
	case o.top:
		return s
	}
	r := lockSet{locks: map[string]HeldLock{}}
	for id, h := range s.locks {
		if _, ok := o.locks[id]; ok {
			r.locks[id] = h
		}
	}
	return r
}

func (s lockSet) equal(o lockSet) bool {
	if s.top != o.top || len(s.locks) != len(o.locks) {
		return false
	}
	for id := range s.locks {
		if _, ok := o.locks[id]; !ok {
			return false
		}
	}
	return true
}

// entryLocks is, for each function whose callers are all seen, the locks
// every one of its call sites holds: its own locks there and those held
// at its caller's entry, to a fixpoint. Only locks with an identity (a
// struct member, a global) carry across functions.
func (g *callGraph) entryLocks(lockOf func(llvm.Value) HeldLock) map[llvm.Value][]HeldLock {
	local := map[llvm.Value]map[string]HeldLock{} // per call instruction
	for _, sites := range g.sites {
		for _, s := range sites {
			if _, ok := local[s.instr]; ok {
				continue
			}
			ids := map[string]HeldLock{}
			fl := g.flows[s.caller]
			if fl.visited[s.block] {
				for _, raw := range heldAt(fl.blocks[s.block], fl.inSet[s.block], s.instr) {
					if h := lockOf(raw); h.ID != "" {
						ids[h.ID] = h
					}
				}
			}
			local[s.instr] = ids
		}
	}
	entry := map[llvm.Value]lockSet{}
	for f := range g.flows {
		if g.closed[f] && len(g.sites[f]) > 0 {
			entry[f] = lockSet{top: true}
		} else {
			entry[f] = lockSet{locks: map[string]HeldLock{}}
		}
	}
	for changed := true; changed; {
		changed = false
		for f, sites := range g.sites {
			if !g.closed[f] {
				continue
			}
			acc := lockSet{top: true}
			for _, s := range sites {
				if !g.flows[s.caller].visited[s.block] {
					continue
				}
				at := entry[s.caller]
				if !at.top {
					merged := lockSet{locks: map[string]HeldLock{}}
					for id, h := range at.locks {
						merged.locks[id] = h
					}
					for id, h := range local[s.instr] {
						merged.locks[id] = h
					}
					at = merged
				}
				acc = acc.meet(at)
			}
			if acc.top {
				continue // every site unreachable, or reached only from unknown entries still at top
			}
			if !acc.equal(entry[f]) {
				entry[f] = acc
				changed = true
			}
		}
	}
	out := map[llvm.Value][]HeldLock{}
	for f, s := range entry {
		if s.top || len(s.locks) == 0 {
			continue
		}
		var hs []HeldLock
		for _, h := range s.locks {
			hs = append(hs, h)
		}
		sort.Slice(hs, func(i, j int) bool { return hs[i].ID < hs[j].ID })
		out[f] = hs
	}
	return out
}

// paramKinds is, for each parameter of a function whose callers are all
// seen, "caller" when every call passes an object not yet shared (a stack
// object, a fresh one, or such a parameter of its own), to a fixpoint.
func (g *callGraph) paramKinds() map[llvm.Value]string {
	const top, caller = "\x00", "caller"
	kinds := map[llvm.Value]string{}
	for f := range g.flows {
		if !g.closed[f] || len(g.sites[f]) == 0 {
			continue
		}
		for i := 0; i < f.ParamsCount(); i++ {
			if f.Param(i).Type().TypeKind() == llvm.PointerTypeKind {
				kinds[f.Param(i)] = top
			}
		}
	}
	lookup := func(p llvm.Value) string {
		switch kinds[p] {
		case top, caller:
			return caller // top is optimistic, for the fixpoint
		}
		return ""
	}
	for changed := true; changed; {
		changed = false
		for f, sites := range g.sites {
			if !g.closed[f] {
				continue
			}
			for i := 0; i < f.ParamsCount(); i++ {
				p := f.Param(i)
				if k, ok := kinds[p]; !ok || k == "" {
					continue
				}
				k := caller
				for _, s := range sites {
					if !g.flows[s.caller].visited[s.block] {
						continue
					}
					if i >= s.instr.OperandsCount()-1 || unsharedWith(s.instr.Operand(i), lookup) == "" {
						k = ""
						break
					}
				}
				if k != kinds[p] {
					kinds[p] = k
					changed = true
				}
			}
		}
	}
	for p, k := range kinds {
		if k != caller {
			delete(kinds, p)
		}
	}
	return kinds
}
