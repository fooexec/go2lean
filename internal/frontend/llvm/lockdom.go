//go:build llvm15 || llvm16 || llvm17 || llvm18 || llvm19 || llvm20 || llvm21 || llvm22 || llvm23

package llvm

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"tinygo.org/x/go-llvm"
)

// Stage 2 of the race-candidate funnel (#397): given a stage-1 candidate
// -- an "unguarded" write at file:line, found by scripts/race-funnel.sh's
// purely textual "is there an unlock call anywhere before it" guess --
// decide with the real control-flow graph whether some lock is actually
// held on every path reaching it. Stage 1 is high-recall, high-false-
// positive by design (a write downstream of an unlock in *source order*
// is not necessarily reachable without first re-acquiring a lock: an
// early return, a branch back into a locked region, or simply a second,
// unrelated lock/unlock pair in between all defeat the textual guess).
// This is the precise step scripts/race-funnel.sh's own header comment
// promised and docs/concurrency.md's #397 entry describes.
//
// The analysis is a standard forward "must" dataflow over the function's
// basic blocks: the set of locks definitely held is the empty set at
// function entry, a lock() call adds its operand, an unlock() removes it,
// and a block with more than one predecessor takes the intersection of
// their held-sets (MUST, not MAY: a lock held on only some incoming paths
// is not definitely held here). Fixed-point iteration over this
// monotonically shrinking lattice always terminates on a finite CFG,
// loops included.
//
// Before any of that, CheckWrites runs path through LLVM's own inliner
// (inlineForAnalysis): the dataflow above is intraprocedural only, so
// without this a helper function's write looks unguarded whenever the
// lock is only ever taken by its callers (caller-context), and a caller
// that locks through a wrapper function lockCallKind's fixed name table
// does not recognise looks unguarded too (callee-effects) -- #404's two
// false-"race" gaps. Inlining a small, non-recursive helper or wrapper
// into its caller merges its blocks (and any lock()/unlock() call it
// makes) into the same function the dataflow already walks, with no
// call graph of our own to build or maintain. It does not reach a
// recursive helper or an indirect (function-pointer) call: LLVM's own
// inliner does not inline those either, so they keep today's
// conservative "opaque callee" treatment, undiagnosed, not silently
// wrong. Inlining can also duplicate one source write into several
// basic blocks (once per call site that gets inlined, plus the original
// function if some use keeps it alive); CheckWrites merges those back
// into one verdict per query -- a race if any instance is unguarded,
// since that instance is still a real reachable path, held locks
// (the union of every instance's) only if none is.
//
// A lock's identity is canonLock's canonical key, not the raw LLVM SSA
// value passed to lock()/unlock(): clang recomputes an address expression
// like &sensor->mutex afresh at every call site (mem2reg promotes
// allocas but never does CSE), so lock(&sensor->mutex)'s operand and the
// matching unlock(&sensor->mutex)'s operand are, in the common case, two
// different getelementptr instructions -- same address, different SSA
// values. Keying the held-set on the raw value would then never remove
// a lock on unlock, reporting every write downstream as still "locked".
// canonLock recurses through constant-index getelementptr and bitcast
// chains down to a base value (an argument, a global, a load result,
// ...) and keys on that base plus the constant index trail, so the two
// recomputed GEPs above collapse to one key. A non-constant index
// (computed, data-dependent addressing) stops the recursion and falls
// back to the instruction's own SSA identity, a known, documented
// limitation: two dynamically-indexed accesses to "the same" lock are
// not unified.

// WriteQuery is one stage-1 WRITE candidate to re-check: the file:line
// race-funnel.sh printed and the field name, carried through only to
// label the result.
type WriteQuery struct {
	File  string
	Line  int
	Field string
}

// LockDomReport is stage 2's verdict for one WriteQuery found in path.
type LockDomReport struct {
	WriteQuery
	// Func is the enclosing function's name.
	Func string
	// Found says a store instruction at File:Line was actually located;
	// false means path's debug information never names this line as a
	// store (a stage-1 line race-funnel.sh or the build disagree about,
	// or a write stage 1 matched that is not literally a store, such as
	// one folded into a different instruction by an isomorphism this
	// package's own instruction lowering does not need to care about).
	Found bool
	// HeldLocks, non-empty, names (by their LLVM text) each lock value
	// the dataflow found definitely held on every path reaching the
	// write: stage 1's "unguarded" call was a false positive, since the
	// write is not actually reachable while unlocked. Empty (with Found
	// true) confirms stage 1: no lock dominates this write.
	HeldLocks []string
}

// CheckWrites loads path (a .ll/.bc file, exactly as Load reads one) and
// answers each of queries by the real control-flow graph. Queries whose
// file:line is not found in path are reported with Found false, not
// dropped, so a caller can tell "not protected" from "not located".
func CheckWrites(path string, queries []WriteQuery) ([]LockDomReport, error) {
	inlined, cleanup, err := inlineForAnalysis(path)
	if err != nil {
		return nil, err
	}
	defer cleanup()

	ctx := llvm.NewContext()
	buf, err := llvm.NewMemoryBufferFromFile(inlined)
	if err != nil {
		return nil, err
	}
	m, err := ctx.ParseIR(buf)
	if err != nil {
		return nil, err
	}

	byLoc := map[string][]*LockDomReport{}
	reports := make([]LockDomReport, len(queries))
	for i, q := range queries {
		reports[i] = LockDomReport{WriteQuery: q}
		loc := fmt.Sprintf("%s:%d", q.File, q.Line)
		byLoc[loc] = append(byLoc[loc], &reports[i])
	}

	hits := map[*LockDomReport][]foundAt{}
	for f := m.FirstFunction(); !f.IsNil(); f = llvm.NextFunction(f) {
		if !f.IsDeclaration() {
			checkFunc(f, byLoc, hits)
		}
	}

	// Inlining can give one query several instances (once per call site
	// merged into its caller, plus the original function if something
	// else still calls it): merge them into one verdict per the package
	// comment above CheckWrites's doc, so a caller only sees one report
	// per WriteQuery as before.
	for i := range reports {
		instances := hits[&reports[i]]
		if len(instances) == 0 {
			continue
		}
		reports[i].Found = true
		fn := instances[0].fn
		seen := map[string]bool{}
		var held []string
		raced := false
		for _, inst := range instances {
			if len(inst.held) == 0 {
				if !raced {
					fn = inst.fn
				}
				raced = true
				continue
			}
			for _, l := range inst.held {
				if !seen[l] {
					seen[l] = true
					held = append(held, l)
				}
			}
		}
		reports[i].Func = fn
		if !raced {
			reports[i].HeldLocks = held
		}
	}
	return reports, nil
}

// inlineForAnalysis runs opt's own inliner (then globaldce, to drop a
// now-fully-inlined static helper so it is not also analysed on its
// own) on path, producing the module checkFunc's dataflow actually
// walks. See the package comment above for why: it gives the
// intraprocedural analysis below most of what a call graph (#404) would,
// for a small, non-recursive, direct-call helper or wrapper, at no cost
// beyond one more opt invocation already in this package's own compile
// pipeline (Compile already runs mem2reg this way). The caller's path
// itself is never modified; the returned cleanup removes only the
// temporary copy.
func inlineForAnalysis(path string) (string, func(), error) {
	dir, err := os.MkdirTemp("", "go2lean-lockdom-inline-*")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { os.RemoveAll(dir) }
	// Three separate opt invocations, not one pipeline string: opt's
	// new-pass-manager text syntax nests whatever follows a CGSCC pass
	// like inline inside that same CGSCC pipeline, and forceattrs and
	// globaldce (module passes) are not valid members of one.
	//
	// clang at -O0 (Compile's own compile line) tags every function
	// noinline -- -disable-O0-optnone only lifts optnone, not that --
	// so the inliner below would otherwise leave every call exactly as
	// it found it. forceattrs' -force-remove-attribute lifts it first.
	noattr := filepath.Join(dir, "noattr.bc")
	if b, err := exec.Command("opt", "-passes=forceattrs", "-force-remove-attribute=noinline", path, "-o", noattr).CombinedOutput(); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("opt -passes=forceattrs: %v\n%s", err, b)
	}
	inlined := filepath.Join(dir, "inlined.bc")
	if b, err := exec.Command("opt", "-passes=inline", noattr, "-o", inlined).CombinedOutput(); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("opt -passes=inline: %v\n%s", err, b)
	}
	out := filepath.Join(dir, "inlined.dce.bc")
	if b, err := exec.Command("opt", "-passes=globaldce", inlined, "-o", out).CombinedOutput(); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("opt -passes=globaldce: %v\n%s", err, b)
	}
	return out, cleanup, nil
}

// foundAt is one function's own instance of a query's write: fn names
// the function checkFunc found it in (the original, or a caller it got
// inlined into), held the locks that function's dataflow found definitely
// held there (empty means this instance is unguarded).
type foundAt struct {
	fn   string
	held []string
}

// lockEvent is one lock()/unlock() call: the lock passed, identified by
// canonLock's canonical key (raw kept only for display), and whether
// this is the lock call (true) or the unlock (false).
type lockEvent struct {
	key  string
	raw  llvm.Value
	lock bool
}

// asLockEvent reports in's lock event, if in is a call to a name
// lockCallKind recognises.
func asLockEvent(in llvm.Value) (lockEvent, bool) {
	if in.InstructionOpcode() != llvm.Call {
		return lockEvent{}, false
	}
	callee := in.CalledValue()
	if callee.IsAFunction().IsNil() || in.OperandsCount() < 1 {
		return lockEvent{}, false
	}
	isLock, isUnlock := lockCallKind(callee.Name())
	if !isLock && !isUnlock {
		return lockEvent{}, false
	}
	raw := in.Operand(0)
	return lockEvent{key: canonLock(raw), raw: raw, lock: isLock}, true
}

// canonLock gives v's canonical lock-identity key: see the package
// comment above for why raw SSA identity is not enough.
func canonLock(v llvm.Value) string {
	return canonLockRec(v, 0)
}

func canonLockRec(v llvm.Value, depth int) string {
	if depth < 32 {
		switch v.InstructionOpcode() {
		case llvm.BitCast:
			return canonLockRec(v.Operand(0), depth+1)
		case llvm.GetElementPtr:
			var idx strings.Builder
			constIdx := true
			for i := 1; i < v.OperandsCount(); i++ {
				c := v.Operand(i)
				if c.IsAConstantInt().IsNil() {
					constIdx = false
					break
				}
				fmt.Fprintf(&idx, ",%d", c.SExtValue())
			}
			if constIdx {
				return "gep(" + canonLockRec(v.Operand(0), depth+1) + idx.String() + ")"
			}
		}
	}
	return fmt.Sprintf("v%p", v.C)
}

// checkFunc runs the dataflow once per function and records this
// function's own instance of every query whose line matches one of its
// store instructions into results (CheckWrites merges instances across
// functions once every function has run).
func checkFunc(f llvm.Value, byLoc map[string][]*LockDomReport, results map[*LockDomReport][]foundAt) {
	var blocks []llvm.BasicBlock
	index := map[llvm.BasicBlock]int{}
	for b := f.FirstBasicBlock(); !b.IsNil(); b = llvm.NextBasicBlock(b) {
		index[b] = len(blocks)
		blocks = append(blocks, b)
	}
	if len(blocks) == 0 {
		return
	}

	// Does this function even have a store at one of the wanted lines?
	// Most don't; skip the CFG work for them.
	type hit struct {
		rep      *LockDomReport
		blockIdx int
		instr    llvm.Value
	}
	var hits []hit
	for bi, b := range blocks {
		for in := b.FirstInstruction(); !in.IsNil(); in = llvm.NextInstruction(in) {
			if in.InstructionOpcode() != llvm.Store {
				continue
			}
			src := instrSrc(in)
			if src == "" {
				continue
			}
			for _, rep := range byLoc[src] {
				hits = append(hits, hit{rep: rep, blockIdx: bi, instr: in})
			}
		}
	}
	if len(hits) == 0 {
		return
	}

	preds := make([][]int, len(blocks))
	for bi, b := range blocks {
		term := b.LastInstruction()
		if term.IsNil() {
			continue
		}
		for i := 0; i < term.SuccessorsCount(); i++ {
			si, ok := index[term.Successor(i)]
			if ok {
				preds[si] = append(preds[si], bi)
			}
		}
	}

	// Each block's lock()/unlock() calls, in program order, as the
	// dataflow's transfer function.
	blockOps := make([][]lockEvent, len(blocks))
	for bi, b := range blocks {
		for in := b.FirstInstruction(); !in.IsNil(); in = llvm.NextInstruction(in) {
			if e, ok := asLockEvent(in); ok {
				blockOps[bi] = append(blockOps[bi], e)
			}
		}
	}
	transfer := func(bi int, in heldSet) heldSet {
		out := in.clone()
		for _, e := range blockOps[bi] {
			if e.lock {
				out[e.key] = e.raw
			} else {
				delete(out, e.key)
			}
		}
		return out
	}

	const entry = 0
	inSet := make([]heldSet, len(blocks))
	outSet := make([]heldSet, len(blocks))
	visited := make([]bool, len(blocks))
	inSet[entry] = heldSet{}
	outSet[entry] = transfer(entry, inSet[entry])
	visited[entry] = true

	for changed := true; changed; {
		changed = false
		for bi := range blocks {
			if bi == entry || len(preds[bi]) == 0 {
				continue
			}
			var merged heldSet
			for _, p := range preds[bi] {
				if !visited[p] {
					continue
				}
				if merged == nil {
					merged = outSet[p].clone()
				} else {
					merged = merged.intersect(outSet[p])
				}
			}
			if merged == nil {
				continue // no visited predecessor yet
			}
			if !visited[bi] || !merged.equal(inSet[bi]) {
				inSet[bi] = merged
				outSet[bi] = transfer(bi, merged)
				visited[bi] = true
				changed = true
			}
		}
	}

	for _, h := range hits {
		if !visited[h.blockIdx] {
			// Unreachable block; nothing meaningful about what's held,
			// but still a real instance of the write (dead code is not
			// this analysis's problem to flag or clear), so it counts as
			// an unguarded instance, same as before this function grew
			// several instances of one query.
			results[h.rep] = append(results[h.rep], foundAt{fn: f.Name()})
			continue
		}
		// The dataflow gives the block's state at its start; walk forward
		// to the write's own position, in case the same block also holds
		// the matching lock() call before the write.
		held := inSet[h.blockIdx].clone()
		for in := blocks[h.blockIdx].FirstInstruction(); in != h.instr && !in.IsNil(); in = llvm.NextInstruction(in) {
			if e, ok := asLockEvent(in); ok {
				if e.lock {
					held[e.key] = e.raw
				} else {
					delete(held, e.key)
				}
			}
		}
		var names []string
		for _, v := range held {
			names = append(names, v.String())
		}
		results[h.rep] = append(results[h.rep], foundAt{fn: f.Name(), held: names})
	}
}

// heldSet is the set of locks, keyed by canonLock, a dataflow point
// definitely holds; the value is a representative raw LLVM value kept
// only so a report can show something readable for the lock.
type heldSet map[string]llvm.Value

func (s heldSet) clone() heldSet {
	c := make(heldSet, len(s))
	for k, v := range s {
		c[k] = v
	}
	return c
}

func (s heldSet) intersect(o heldSet) heldSet {
	r := heldSet{}
	for k, v := range s {
		if _, ok := o[k]; ok {
			r[k] = v
		}
	}
	return r
}

func (s heldSet) equal(o heldSet) bool {
	if len(s) != len(o) {
		return false
	}
	for k := range s {
		if _, ok := o[k]; !ok {
			return false
		}
	}
	return true
}
