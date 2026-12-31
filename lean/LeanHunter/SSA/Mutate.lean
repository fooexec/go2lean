import LeanHunter.SSA.Core

/-!
Mutants that drop a check (#338), over the SSA core, for every dialect.

A *guard* is a conditional branch with one side that leaves the function
at once: it returns or panics, through blocks that only jump or call
(the error value built, a lock released, `goto out`), with no branch of
their own. A loop's own condition is one too (its exit side goes on to a
return), and so is a check at the top of a `do { } while` body.
Two operators mutate a guard:

- **drop guard**: the branch always takes its other side, as if the check
  were not there; only when the function can still leave from there (a
  loop whose only exit was the guard would run forever, which no spec
  tells from a missing check);
- **relax bound**: the comparison the branch tests (defined in its block)
  lets one more value through, the off-by-one of a bound: when the guard
  leaves on a true comparison, its non-strict form becomes strict
  (`n ≥ max` → `n > max`, FRR's CVE-2026-37457); when it leaves on a false
  one, its strict form becomes non-strict (`i < len` → `i ≤ len`). The
  other direction makes the guard stricter, which drops no check.

A spec that tells a mutant from the code catches that missing check.
-/

namespace LeanHunter.SSA

/-- The blocks a terminator can go to. -/
def Term.succs : Term → List BlockId
  | .ret _ | .panic _ => []
  | .jump b _ => [b]
  | .br _ t _ f _ => [t, f]
  | .call _ _ _ next _ fb | .xcall _ _ _ _ next _ fb | .callv _ _ _ next _ fb => [next, fb]
  | .spawn _ _ next | .sync _ _ _ next => [next]
  | .catch t pb => t.succs ++ [pb]

/-- The block leaves the function: it returns or panics, through at most
`depth` blocks that only jump or call. -/
def exits (fn : Func Op) : BlockId → Nat → Bool
  | _, 0 => false
  | b, d + 1 => match fn.blocks[b]? with
    | none => false
    | some blk => match blk.term with
      | .ret _ | .panic _ => true
      | .jump n _ | .call _ _ _ n _ _ | .xcall _ _ _ _ n _ _ | .callv _ _ _ n _ _ => exits fn n d
      | _ => false

/-- Can the function leave (return or panic) from block `start`, with the
branch of block `cut` always going to `cut`'s successor `to`? -/
def leavesFrom (fn : Func Op) (start cut to : BlockId) : Bool := Id.run do
  let n := fn.blocks.size
  let mut seen : Array Bool := Array.replicate n false
  let mut todo := [start]
  for _ in [0:n + 1] do
    match todo with
    | [] => break
    | _ =>
      let mut next : List BlockId := []
      for b in todo do
        if seen[b]?.getD true then continue
        seen := seen.set! b true
        match fn.blocks[b]? with
        | none => pure ()
        | some blk =>
          match blk.term with
          | .ret _ | .panic _ => return true
          | t => next := (if b == cut then [to] else t.succs) ++ next
      todo := next
  return false

/-- One mutant that drops a check: `instr` none drops the guard of block
`blk`, some (i, o) puts `o` in instruction `i`, the guard's comparison. -/
structure GuardMutant (Op : Type) where
  fid : Nat
  blk : Nat
  instr : Option (Nat × Op)
  desc : String

/-- The guards of the functions `fids` and their mutants, in program order.
`strict` gives a non-strict comparison's strict form, `nonStrict` a strict
one's non-strict form; `name` names an operator. -/
def guardMutants (strict nonStrict : Op → Option Op) (name : Op → String) (p : Prog Op) (fids : List Nat) :
    List (GuardMutant Op) :=
  fids.flatMap fun fid =>
    match p.funcs[fid]? with
    | none => []
    | some fn =>
      (List.range fn.blocks.size).flatMap fun bi =>
        match (fn.blocks[bi]? : Option (Block Op)) with
        | none => []
        | some blk => match blk.term with
          | .br c t _ f _ =>
            let et := exits fn t 6
            let ef := exits fn f 6
            if et == ef then [] else
            let relax := if et then strict else nonStrict
            let stay := if et then f else t
            -- The guard's line: the last `loc` before the instruction that
            -- defines its condition (the C line marks each statement's),
            -- else the block's.
            let defIdx := (List.range blk.instrs.size).find? fun ii =>
              match (blk.instrs[ii]? : Option (Instr Op)) with
              | some (.op d _ _) => d == c
              | _ => false
            let lastLoc := ((List.range (defIdx.getD blk.instrs.size)).filterMap fun ii =>
              match (blk.instrs[ii]? : Option (Instr Op)) with
              | some (.loc s) => some s
              | _ => none).getLast?
            let at_ := match lastLoc <|> blk.src with
              | some s => s!" ({s})"
              | none => ""
            let drop : GuardMutant Op :=
              { fid, blk := bi, instr := none, desc := s!"{fn.name} block {bi}{at_}: guard dropped" }
            -- The comparison the branch tests, when its block defines it:
            -- the condition itself, or the one argument of the conversion
            -- that makes it (the LLVM line's `cond` of an `icmp`).
            let defOf : Var → Option (Nat × Op × List Var) := fun v =>
              (List.range blk.instrs.size).findSome? fun ii =>
                match (blk.instrs[ii]? : Option (Instr Op)) with
                | some (.op d o a) => if d == v then some (ii, o, a) else none
                | _ => none
            let cmp := match defOf c with
              | some (ii, o, a) => match relax o, a with
                | some _, _ => some (ii, o)
                | none, [x] => (defOf x).map fun (jj, o', _) => (jj, o')
                | none, _ => none
              | none => none
            let rel := match cmp with
              | some (ii, o) => match relax o with
                | some o' =>
                  let m : GuardMutant Op := { fid, blk := bi, instr := some (ii, o'),
                                              desc := s!"{fn.name} block {bi}{at_}: bound relaxed, {name o} → {name o'}" }
                  [m]
                | none => []
              | none => []
            (if leavesFrom fn stay bi stay then [drop] else []) ++ rel
          | _ => []

/-- The program with mutant `m` applied. -/
def GuardMutant.apply (m : GuardMutant Op) (p : Prog Op) : Prog Op :=
  { p with funcs := p.funcs.modify m.fid fun fn =>
    let exitT : BlockId → Bool := fun b => exits fn b 6
    { fn with blocks := fn.blocks.modify m.blk fun blk =>
      match m.instr with
      | none => match blk.term with
        | .br _ t ta f fa => { blk with term := if exitT t then .jump f fa else .jump t ta }
        | _ => blk
      | some (ii, o') => { blk with instrs := blk.instrs.modify ii fun
          | .op d _ a => .op d o' a
          | i => i } } }

/-- The function a terminator calls directly, if any. -/
def Term.callees : Term → List Nat
  | .call g .. => [g]
  | .catch t _ => t.callees
  | _ => []

/-- The functions `fid` calls, transitively, with `fid` itself. -/
def callClosure (p : Prog Op) (fid : Nat) : List Nat := Id.run do
  let mut seen : Array Bool := Array.replicate p.funcs.size false
  let mut todo := [fid]
  let mut out : List Nat := []
  for _ in [0:p.funcs.size + 1] do
    match todo with
    | [] => break
    | _ =>
      let mut next : List Nat := []
      for f in todo do
        if seen[f]?.getD true then continue
        seen := seen.set! f true
        out := f :: out
        if let some fn := p.funcs[f]? then
          for blk in fn.blocks do
            next := blk.term.callees ++ next
      todo := next
  return out.reverse

end LeanHunter.SSA
