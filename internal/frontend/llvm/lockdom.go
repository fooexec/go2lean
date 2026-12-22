//go:build llvm15 || llvm16 || llvm17 || llvm18 || llvm19 || llvm20 || llvm21 || llvm22 || llvm23

package llvm

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/fooexec/go2lean/internal/lockspec"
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
	// sroa then promotes what inlining left in memory: a callee's
	// struct-typed locals, above all the kernel's scope-based lock guard
	// (guard(spinlock_irq)(&pool->lock) keeps the lock pointer in a
	// one-field class_*_t on the stack, so at -O0 the lock and unlock
	// calls each reload it: neither the same lock to the dataflow nor
	// pool.lock to a discipline until it is a plain value).
	out := filepath.Join(dir, "inlined.dce.bc")
	if b, err := exec.Command("opt", "-passes=function(sroa),globaldce", inlined, "-o", out).CombinedOutput(); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("opt -passes=function(sroa),globaldce: %v\n%s", err, b)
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
	isLock, isUnlock := lockdomCallKind(callee.Name())
	if !isLock && !isUnlock {
		return lockEvent{}, false
	}
	raw := in.Operand(0)
	return lockEvent{key: canonLock(raw), raw: raw, lock: isLock}, true
}

// lockdomCallKind is lockCallKind and the other lock calls a kernel built
// from its own tree makes that the analysis can read the same way, held
// from the call to its unlock: the lockdep and interruptible mutex
// variants, rw_semaphores, rwlocks, nested spinlocks (#415), and the
// underscored entry points a CONFIG_DEBUG_LOCK_ALLOC build's mutex macros
// expand to. The model
// (kernelSyncCall) keeps lockCallKind's narrower table: these return a
// value, or do not exclude each other (two readers), which it does not
// model.
func lockdomCallKind(name string) (isLock, isUnlock bool) {
	if isLock, isUnlock = lockCallKind(name); isLock || isUnlock {
		return isLock, isUnlock
	}
	switch name {
	// include/linux/mutex.h under CONFIG_DEBUG_LOCK_ALLOC, which
	// LOCKDEP/PROVE_LOCKING (and so a debug kernel build) implies,
	// renames the entry points a driver's macro expands to:
	// mutex_lock_killable() calls _mutex_lock_killable() and
	// mutex_lock_nest_lock() calls _mutex_lock_nest_lock(), so a real
	// tree's own IR carries the underscored names, not the macros'.
	case "mutex_lock_nested", "mutex_lock_interruptible", "mutex_lock_interruptible_nested",
		"mutex_lock_killable", "mutex_lock_killable_nested", "mutex_lock_io", "mutex_lock_io_nested",
		"_mutex_lock_killable", "_mutex_lock_nest_lock",
		"down_read", "down_write", "down_read_nested", "down_write_nested",
		"down_read_killable", "down_read_interruptible", "down_write_killable",
		"_raw_spin_lock_nested", "_raw_spin_lock_irqsave_nested", "_raw_spin_lock_bh_nested",
		"_raw_read_lock", "_raw_read_lock_bh", "_raw_read_lock_irq", "_raw_read_lock_irqsave",
		"_raw_write_lock", "_raw_write_lock_bh", "_raw_write_lock_irq", "_raw_write_lock_irqsave",
		"_raw_write_lock_nested":
		return true, false
	case "up_read", "up_write",
		"_raw_read_unlock", "_raw_read_unlock_bh", "_raw_read_unlock_irq", "_raw_read_unlock_irqrestore",
		"_raw_write_unlock", "_raw_write_unlock_bh", "_raw_write_unlock_irq", "_raw_write_unlock_irqrestore":
		return false, true
	}
	return false, false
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
	blocks, index := funcBlocks(f)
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

	inSet, visited := flowOf(blocks, index)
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
		held := heldAt(blocks[h.blockIdx], inSet[h.blockIdx], h.instr)
		var names []string
		for _, v := range held {
			names = append(names, v.String())
		}
		results[h.rep] = append(results[h.rep], foundAt{fn: f.Name(), held: names})
	}
}

// funcBlocks lists f's basic blocks and their positions.
func funcBlocks(f llvm.Value) ([]llvm.BasicBlock, map[llvm.BasicBlock]int) {
	var blocks []llvm.BasicBlock
	index := map[llvm.BasicBlock]int{}
	for b := f.FirstBasicBlock(); !b.IsNil(); b = llvm.NextBasicBlock(b) {
		index[b] = len(blocks)
		blocks = append(blocks, b)
	}
	return blocks, index
}

// heldAt walks a block from the locks held at its start up to stop, in
// case the same block also holds the matching lock() call before it.
func heldAt(b llvm.BasicBlock, start heldSet, stop llvm.Value) heldSet {
	held := start.clone()
	for in := b.FirstInstruction(); in != stop && !in.IsNil(); in = llvm.NextInstruction(in) {
		if e, ok := asLockEvent(in); ok {
			if e.lock {
				held[e.key] = e.raw
			} else {
				delete(held, e.key)
			}
		}
	}
	return held
}

// flowOf runs the must-held dataflow over a function's blocks: the locks
// definitely held at the start of each block, and whether the block is
// reachable from the entry at all.
func flowOf(blocks []llvm.BasicBlock, index map[llvm.BasicBlock]int) ([]heldSet, []bool) {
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

	return inSet, visited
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

// CheckDisciplines answers lock-discipline rules (#410) on a compiled
// file: every access a rule covers, with the rule's own lock held there,
// another lock only, or none.
func CheckDisciplines(path string, rules []lockspec.Rule) ([]DisciplineReport, error) {
	fa, err := CollectAccesses(path)
	if err != nil {
		return nil, err
	}
	return JudgeDisciplines(rules, fa), nil
}

// CollectAccesses lists every load and store of a struct field in a
// compiled file, after inlining (so a lock taken by a caller is seen), with
// the locks the must-held dataflow says are held on every path to it.
// Path names the result; the caller may rename it to the source it
// compiled.
func CollectAccesses(path string) (*FileAccesses, error) {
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
	td := llvm.NewTargetData(m.DataLayout())
	defer td.Dispose()
	r := &resolver{di: parseDI(m.String()), td: td}
	fa := &FileAccesses{Path: path, structs: r.di.structNames(), pointees: map[FieldRef]string{}, lockFields: map[FieldRef]bool{}, components: r.di.components()}
	g := buildCallGraph(m)
	locks := map[llvm.Value]HeldLock{}
	lockOf := func(raw llvm.Value) HeldLock {
		h, ok := locks[raw]
		if !ok {
			h = r.heldLock(raw)
			locks[raw] = h
		}
		return h
	}
	entry := g.entryLocks(lockOf)
	params := g.paramKinds()
	param := func(p llvm.Value) string { return params[p] }
	for f := m.FirstFunction(); !f.IsNil(); f = llvm.NextFunction(f) {
		if f.IsDeclaration() {
			continue
		}
		fl := g.flows[f]
		exposed := !g.closed[f] || len(g.sites[f]) == 0
		for bi, b := range fl.blocks {
			var held heldSet
			for in := b.FirstInstruction(); !in.IsNil(); in = llvm.NextInstruction(in) {
				if e, ok := asLockEvent(in); ok {
					if held != nil {
						if e.lock {
							held[e.key] = e.raw
						} else {
							delete(held, e.key)
						}
					}
					continue
				}
				var ptr llvm.Value
				var width uint64
				write := false
				switch in.InstructionOpcode() {
				case llvm.Store:
					ptr, width, write = in.Operand(1), td.TypeAllocSize(in.Operand(0).Type()), true
				case llvm.Load:
					ptr, width = in.Operand(0), td.TypeAllocSize(in.Type())
				default:
					continue
				}
				refs, _ := r.refs(ptr, int64(width))
				if refs == nil {
					continue
				}
				for _, ref := range refs {
					if _, ok := fa.pointees[ref]; !ok {
						fa.pointees[ref] = r.di.memberPointee(ref)
						if r.di.memberLockish(ref) {
							fa.lockFields[ref] = true
						}
					}
				}
				file, line := instrLoc(in)
				if file == "" {
					continue
				}
				if held == nil {
					held = heldSet{}
					if fl.visited[bi] {
						held = heldAt(b, fl.inSet[bi], in)
					}
				}
				fn := r.di.funcAt(file, line)
				if fn == "" {
					fn = f.Name()
				}
				a := FieldAccess{Refs: refs, File: file, Line: line, Func: fn, Write: write, Reached: fl.visited[bi], Unshared: unsharedWith(ptr, param), Exposed: exposed}
				if f.Name() != fn {
					a.Via = f.Name()
				}
				ids := map[string]bool{}
				for _, raw := range held {
					h := lockOf(raw)
					if h.ID != "" {
						ids[h.ID] = true
					}
					a.Held = append(a.Held, h)
				}
				// The locks every caller holds (#415).
				for _, h := range entry[f] {
					if !ids[h.ID] {
						a.Held = append(a.Held, h)
					}
				}
				sort.Slice(a.Held, func(i, j int) bool { return a.Held[i].Name < a.Held[j].Name })
				fa.Accesses = append(fa.Accesses, a)
			}
		}
	}
	return fa, nil
}

// instrLoc is an instruction's source file and line, or "".
func instrLoc(in llvm.Value) (string, int) {
	src := instrSrc(in)
	i := strings.LastIndexByte(src, ':')
	if i < 0 {
		return "", 0
	}
	line, err := strconv.Atoi(src[i+1:])
	if err != nil {
		return "", 0
	}
	return src[:i], line
}

// resolver tells which struct fields an address lies in. With opaque
// pointers an address says little by itself, and the inliner folds a
// field-0 address into its base (&idev->mc_lock, mc_lock first, becomes
// @idev once idev is a global), so an address is read as frames: "off
// bytes into an object of struct s", from a typed getelementptr, a
// global's own type, or a pointer loaded from a member whose debug type
// points to a struct; the debug layout then names the fields at that
// offset.
type resolver struct {
	di *diInfo
	td llvm.TargetData
	// dbgVars caches, per function, the source variable each SSA value
	// is bound to by llvm.dbg.value (see usedAsFrames).
	dbgVars map[llvm.Value]*fnDbgVars
}

type frame struct {
	s   string
	off int64
}

// refs are the fields the bytes [v, v+width) lie in, outermost object
// first, and the global v is in, if any.
func (r *resolver) refs(v llvm.Value, width int64) ([]FieldRef, string) {
	frames, global := r.frames(v, 0)
	var out []FieldRef
	seen := map[FieldRef]bool{}
	for _, fr := range frames {
		for _, f := range r.di.fieldsAt(fr.s, fr.off, width) {
			if !seen[f] {
				seen[f] = true
				out = append(out, f)
			}
		}
	}
	return out, global
}

func (r *resolver) frames(v llvm.Value, depth int) ([]frame, string) {
	if depth > 16 || v.IsNil() {
		return nil, ""
	}
	if g := v.IsAGlobalVariable(); !g.IsNil() {
		var fs []frame
		if t := g.GlobalValueType(); t.TypeKind() == llvm.StructTypeKind {
			if s := r.di.structOf(t.StructName()); s != "" {
				fs = append(fs, frame{s, 0})
			}
		}
		return fs, g.Name()
	}
	op := v.InstructionOpcode()
	if ce := v.IsAConstantExpr(); !ce.IsNil() {
		op = ce.Opcode()
	}
	switch op {
	case llvm.BitCast:
		return r.frames(v.Operand(0), depth+1)
	case llvm.Load:
		addr, _ := r.frames(v.Operand(0), depth+1)
		for _, fr := range addr {
			if p := r.di.pointeeAt(fr.s, fr.off); p != "" {
				return []frame{{p, 0}}, ""
			}
		}
	case llvm.GetElementPtr:
		return r.gepFrames(v, depth)
	}
	return r.usedAsFrames(v), ""
}

// usedAsFrames names a pointer that carries no type of its own (loaded
// from a void * member, returned by a call) by what the code says it
// is: the struct its own getelementptrs index from offset 0, or the
// struct the source variable it is bound to (llvm.dbg.value) points to.
// A lock that is a struct's first member is locked through such a bare
// pointer (spin_lock(&priv->lock), with lock at offset 0, is
// spin_lock(priv)), and priv is often loaded from a void * member
// (netdev_priv, a driver's private data). Exactly one struct must come
// out, or nothing is named.
func (r *resolver) usedAsFrames(v llvm.Value) []frame {
	var fn llvm.Value
	switch {
	case !v.IsAInstruction().IsNil():
		fn = v.InstructionParent().Parent()
	case !v.IsAArgument().IsNil():
		fn = v.ParamParent()
	default:
		return nil
	}
	name := ""
	add := func(s string) bool {
		if s == "" {
			return true
		}
		if name != "" && name != s {
			return false
		}
		name = s
		return true
	}
	for u := v.FirstUse(); !u.IsNil(); u = u.NextUse() {
		user := u.User()
		if user.IsAInstruction().IsNil() || user.InstructionOpcode() != llvm.GetElementPtr || user.Operand(0) != v {
			continue
		}
		src := user.GEPSourceElementType()
		first := user.Operand(1).IsAConstantInt()
		if src.TypeKind() != llvm.StructTypeKind || first.IsNil() || first.SExtValue() != 0 {
			continue
		}
		if !add(r.di.structOf(src.StructName())) {
			return nil
		}
	}
	vars := r.dbgVarsOf(fn)
	for _, id := range vars.byValue[vars.slot[v]] {
		// A variable that points to the lock itself (the lock
		// parameter of an inlined spinlock_check) says nothing of
		// the object around it.
		if p := r.di.varPointee(id); p != "" && !lockish(p) && !add(p) {
			return nil
		}
	}
	if name == "" {
		return nil
	}
	return []frame{{name, 0}}
}

var (
	// dbgValueRE: an llvm.dbg.value binding a plain pointer (no
	// DIExpression that offsets it) to a variable.
	dbgValueRE = regexp.MustCompile(`@llvm\.dbg\.value\(metadata ptr (%[-\w.$]+), metadata (![0-9]+), metadata !DIExpression\(\)\)`)
)

// fnDbgVars is one function's slot names and the variables
// llvm.dbg.value binds each to.
type fnDbgVars struct {
	slot    map[llvm.Value]string
	byValue map[string][]string
}

// dbgVarsOf reads fn's llvm.dbg.value bindings. A debug intrinsic is no
// use of its value, so this reads the function's text once, and names
// its values the way the printer does (unnamed arguments, blocks and
// non-void instructions numbered in order).
func (r *resolver) dbgVarsOf(fn llvm.Value) *fnDbgVars {
	if m, ok := r.dbgVars[fn]; ok {
		return m
	}
	m := &fnDbgVars{slot: map[llvm.Value]string{}, byValue: map[string][]string{}}
	n := 0
	name := func(v llvm.Value) string {
		if nm := v.Name(); nm != "" {
			return "%" + nm
		}
		s := "%" + strconv.Itoa(n)
		n++
		return s
	}
	for _, p := range fn.Params() {
		m.slot[p] = name(p)
	}
	for b := fn.FirstBasicBlock(); !b.IsNil(); b = llvm.NextBasicBlock(b) {
		if b.AsValue().Name() == "" {
			n++
		}
		for in := b.FirstInstruction(); !in.IsNil(); in = llvm.NextInstruction(in) {
			if in.Type().TypeKind() != llvm.VoidTypeKind {
				m.slot[in] = name(in)
			}
		}
	}
	for _, mm := range dbgValueRE.FindAllStringSubmatch(fn.String(), -1) {
		m.byValue[mm[1]] = append(m.byValue[mm[1]], mm[2])
	}
	if r.dbgVars == nil {
		r.dbgVars = map[llvm.Value]*fnDbgVars{}
	}
	r.dbgVars[fn] = m
	return m
}

// gepFrames reads a getelementptr: relative to its own source type when
// that is a struct, and relative to its base's frames when the offset
// from the base is known. A variable array index counts as element 0:
// fieldsAt reads an array member's elements modulo their size, so the
// member, and the field inside the element, are named all the same.
func (r *resolver) gepFrames(v llvm.Value, depth int) ([]frame, string) {
	base, global := r.frames(v.Operand(0), depth+1)
	src := v.GEPSourceElementType()
	cur := src
	var intra int64
	known := true
indices:
	for i := 2; i < v.OperandsCount(); i++ {
		c := v.Operand(i).IsAConstantInt()
		switch cur.TypeKind() {
		case llvm.StructTypeKind:
			k := int(c.ZExtValue()) // a struct index is always constant
			intra += int64(r.td.ElementOffset(cur, k))
			cur = cur.StructElementTypes()[k]
		case llvm.ArrayTypeKind:
			elem := cur.ElementType()
			if !c.IsNil() {
				intra += c.SExtValue() * int64(r.td.TypeAllocSize(elem))
			}
			cur = elem
		default:
			known = false
			break indices
		}
	}
	var out []frame
	if first := v.Operand(1).IsAConstantInt(); known && !first.IsNil() {
		delta := first.SExtValue()*int64(r.td.TypeAllocSize(src)) + intra
		for _, b := range base {
			out = append(out, frame{b.s, b.off + delta})
		}
	}
	if src.TypeKind() == llvm.StructTypeKind {
		if s := r.di.structOf(src.StructName()); s != "" {
			out = append(out, frame{s, intra})
		}
	}
	return out, global
}

// allocRE: a function returning a new object (malloc, the kernel's
// kzalloc family as their noprof/__kmalloc bodies, kmem_cache_alloc,
// vmalloc, ...).
var allocRE = regexp.MustCompile(`(?i)alloc`)

// unshared says whether an address is in an object this function owns
// alone, as far as it shows: a stack object ("local"), or one an
// allocator call in it returned ("fresh"), before any publication the
// analysis does not track (#413). The address is followed through
// getelementptr and casts to the object it starts from.
func unshared(v llvm.Value) string { return unsharedWith(v, nil) }

// unsharedWith is unshared with what the callers pass (#415): a
// parameter every caller fills with an unshared object is "caller".
func unsharedWith(v llvm.Value, param func(llvm.Value) string) string {
	return unsharedRec(v, 0, map[llvm.Value]bool{}, param)
}

func unsharedRec(v llvm.Value, depth int, seen map[llvm.Value]bool, param func(llvm.Value) string) string {
	for ; depth < 32 && !v.IsNil(); depth++ {
		if !v.IsAAllocaInst().IsNil() {
			return "local"
		}
		if !v.IsAArgument().IsNil() {
			if param == nil {
				return ""
			}
			return param(v)
		}
		op := v.InstructionOpcode()
		if ce := v.IsAConstantExpr(); !ce.IsNil() {
			op = ce.Opcode()
		}
		switch op {
		case llvm.GetElementPtr, llvm.BitCast:
			v = v.Operand(0)
		case llvm.Call:
			if callee := v.CalledValue(); !callee.IsAFunction().IsNil() && allocRE.MatchString(callee.Name()) {
				return "fresh"
			}
			return ""
		case llvm.PHI, llvm.Select:
			// An inlined allocator returns along several paths
			// (kzalloc's constant-size and general cases): fresh when
			// every value merged is, a null failure aside.
			if seen[v] {
				return ""
			}
			seen[v] = true
			first := 0
			if op == llvm.Select {
				first = 1
			}
			kind := ""
			for i := first; i < v.OperandsCount(); i++ {
				in := v.Operand(i)
				if !in.IsAConstantPointerNull().IsNil() {
					continue
				}
				k := unsharedRec(in, depth+1, seen, param)
				if k == "" || kind != "" && k != kind {
					return ""
				}
				kind = k
			}
			return kind
		default:
			return ""
		}
	}
	return ""
}

// heldLock reads a held lock's address: the fields it lies in, the global,
// and its identity as a rule would name it.
func (r *resolver) heldLock(v llvm.Value) HeldLock {
	frames, global := r.frames(v, 0)
	h := HeldLock{Global: global}
	seen := map[FieldRef]bool{}
	for _, fr := range frames {
		for _, f := range r.di.fieldsAt(fr.s, fr.off, 1) {
			if !seen[f] {
				seen[f] = true
				h.Refs = append(h.Refs, f)
			}
		}
		// A frame that is the lock object itself (a global mutex, the
		// spinlock_t a field-0 address folded into) names no member.
		if h.ID == "" && !lockish(fr.s) {
			if l, ok := r.di.lockAt(fr.s, fr.off); ok {
				h.ID = l.String()
			}
		}
	}
	if h.ID == "" && global != "" {
		h.ID = global
	}
	switch {
	case len(h.Refs) > 0:
		h.Name = h.Refs[0].String()
	case global != "":
		h.Name = global
	default:
		h.Name = "?"
	}
	return h
}
