import LeanHunterLLVM.Dialect

/-!
# The concurrent machine for C programs

A C program's threads are goroutines of a scheduling machine, as in the Go
line (`LeanHunter.GoConc`): a thread runs from one synchronisation point to
the next in one step, the schedule picks which thread moves, and a race
detector checks the heap accesses of each step against happens-before.

The concurrency is the `lht` shim's (`examples/llvm/race/lht.h`): thread
creation and join, mutexes, and sequentially consistent atomic loads and
stores. The frontend lowers them to `threadCreate`/`threadJoin`/`lock`/
`unlock` sync operations and to the dialect's atomic ops; plain loads and
stores are race candidates.

Differences from the Go machine, because C's primitives have different
semantics:

* a mutex lock is an acquire and an unlock a release (the Go machine's
  rendezvous also publishes on a lock, which would miss C races), and a
  mutex another thread holds makes a lock block (mutual exclusion);
* `threadJoin` blocks until the thread it names has ended, and the joiner
  acquires everything the joined thread did (`pthread_join`'s order);
* there are no channels, selects, sleeps or daemons.

Locations are byte-granular: an access to `counter` writes its four bytes,
and an atomic access to the first byte orders the whole variable's accesses
(the shim's atomics are whole variables).
-/

namespace LeanHunter.LLVMConc

open LeanHunter.SSA LeanHunter.LLVM

abbrev Func := LeanHunter.SSA.Func Op
abbrev Prog := LeanHunter.SSA.Prog Op

/-- A call frame. `atTerm`: the block's instructions ran and its terminator
(a `spawn` or `sync`) waits. `dst`, `next`, `nargs`: where the caller
continues with this frame's result. -/
structure Frame where
  fn : Func
  bid : BlockId
  env : Env Val
  atTerm : Bool := false
  dst : Var := 0
  next : BlockId := 0
  nargs : List Var := []
  /-- The call sites this frame was reached through (`ConcState.via`,
  #490). -/
  via : String := ""

instance : Inhabited Frame :=
  ⟨{ fn := { name := "", params := [], nvals := 0, entry := 0, blocks := #[] }, bid := 0, env := #[] }⟩

/-- `@fn#bid (file.c:LINE)` of a frame: where in the source the thread
stopped, when the model has debug information. -/
def frameName (fr : Frame) : String :=
  let src := match fr.fn.blocks[fr.bid]? >>= (·.src) with
    | some x => s!" ({x})"
    | none => ""
  s!"@{fr.fn.name}#{fr.bid}{src}"

structure Gor where
  frames : List Frame
  done : Bool := false
  result : Val := .unit
  /-- Its vector clock, for the race detector. -/
  vc : Array Nat := #[]
  /-- The `threadCreate` handle it is registered under, for `threadJoin`. -/
  handle : Option (Nat × List Nat) := none
  /-- A `threadJoin` has returned for it (#497): a second join of the same
  thread is undefined in C (`pthread_join`), and glibc and ASan abort. -/
  joined : Bool := false

instance : Inhabited Gor := ⟨{ frames := [] }⟩

/-- The thread each `threadCreate` handle names. -/
abbrev Threads := Std.HashMap (Nat × List Nat) Nat

/-- The call sites a callee is reached through, from the call's line
`site` and the caller's own (#490). Three are enough to reach the code
under test from a scaffold's helpers; a callee that a function run to its
end in one step calls in turn adds none (its accesses name their own
line, then this chain). -/
def viaCall (site : Option String) (via : String) : String :=
  match site with
  | some c => if (via.splitOn ", called from ").length > 3 then via else s!", called from {c}{via}"
  | none => via

/-- `site` (`@fn#b (f.c:N): what`) with the call sites `via` after its
location (#490). -/
def insertVia (site via : String) : String :=
  if via.isEmpty then site else
  match site.splitOn "): " with
  | a :: b :: rest => a ++ ")" ++ via ++ ": " ++ "): ".intercalate (b :: rest)
  | _ => site ++ via

/-- The frame a call of `fn` on `args` starts in. -/
def entryFrame (fn : Func) (args : List Val) : Frame :=
  { fn, bid := fn.entry, env := bindParams (Array.replicate fn.nvals default) fn.params args }

/-! ## One thread, up to its next scheduling point -/

inductive Stop where
  | atSync (frames : List Frame)
  | returned (v : Val)
  | panicked (k : PanicKind)
  | outOfFuel

/-- The frames after the top one returned `v`: the caller continues. -/
def returnTo (fr : Frame) (v : Val) : List Frame → Option (List Frame)
  | c :: rest =>
    let env := enter c.fn fr.next (c.env.set! fr.dst v) fr.nargs
    some ({ c with env := env, bid := fr.next, atTerm := false } :: rest)
  | [] => none

/-- Run the top frame's blocks until the thread reaches a `spawn` or
`sync`, returns from its first frame, or panics. Every heap access of the
run is recorded for the race detector (`track`). -/
def advance (p : Prog) (h : Havoc Val) : List Frame → HState Val → Nat → Stop × HState Val
  | [], s, _ => (.panicked .modelStuck, s)
  | _, s, 0 => (.outOfFuel, s)
  | fr :: rest, s, fuel + 1 =>
    if fr.atTerm then (.atSync (fr :: rest), s) else
    match fr.fn.blocks[fr.bid]? with
    | none => (.panicked .modelStuck, s)
    | some blk =>
      match execInstrs (Op := Op) () h true blk.instrs.toList fr.env { s with conc.curSrc := blk.src, conc.via := fr.via } with
      | (.panic k, s) =>
        -- Name the function and block (once: the innermost site).
        -- At the op's own line, with where a poison operand came from (#462).
        let s := match s.panicAt with
          | some site => if site.startsWith "@" then s
            else { s with panicAt := some (insertVia s!"{opSite fr.fn fr.bid k s.panicVar s.panicEnv}: {site}" fr.via), panicVar := none, panicEnv := #[] }
          | none => { s with panicAt := some (frameName fr ++ fr.via) }
        (.panicked k, s)
      | (.outOfFuel, s) => (.outOfFuel, s)
      | (.ok env, s) =>
        let goto := fun (b : BlockId) (env : Env Val) (args : List Var) =>
          { fr with bid := b, env := enter fr.fn b env args, atTerm := false } :: rest
        -- A call: a frame of its own for a function that can synchronise,
        -- else run to its end in this step.
        -- The callee's accesses also name this call's line (#490): the
        -- line in effect after the block's instructions is the call's.
        let via := viaCall s.conc.curSrc fr.via
        let call := fun (f : FuncId) (vals : List Val) (dst next : BlockId) (nargs : List Var) (fb : BlockId) =>
          match p.funcs[f]? with
          | none => (.panicked .modelStuck, s)
          | some callee =>
            if callee.sync then
              advance p h ({ entryFrame callee vals with dst, next, nargs, via } :: { fr with env } :: rest) s fuel
            else
              match runFunc (Op := Op) p () h true f vals { s with conc.via := via } fuel with
              | (.ok v, s') => advance p h (goto next (env.set! dst v) nargs) s' fuel
              | (.panic k, s') =>
                if k.isStuck then
                  -- Forget where the callee got stuck too: a later stuck
                  -- site would be reported at the callee's place.
                  let s'' := { s' with heap := s.heap, stuck := s.stuck, panicAt := s.panicAt }
                  advance p h (goto fb env []) (s''.assume (stuckCallNote p f)) fuel
                else (.panicked k, { s' with panicAt := s'.panicAt.map (insertVia · via) })
              | (.outOfFuel, s') => (.outOfFuel, s')
        match blk.term with
        | .ret v =>
          match returnTo fr env[v]! rest with
          | some frames => advance p h frames { s with exit := some (fr.fn.name, fr.bid) } fuel
          | none => (.returned env[v]!, { s with exit := some (fr.fn.name, fr.bid) })
        | .jump b args => advance p h (goto b env args) s fuel
        | .br c t ta f fa =>
          match Dialect.toBool (Op := Op) env[c]! with
          | some true => advance p h (goto t env ta) s fuel
          | some false => advance p h (goto f env fa) s fuel
          | none => (.panicked .modelStuck, s)
        | .panic k => (.panicked k, { s with panicAt := s.panicAt <|> some (frameName fr ++ fr.via) })
        | .call f args dst next nargs fb => call f (args.map (env[·]!)) dst next nargs fb
        | .callv fv args dst next nargs fb =>
          match Dialect.callee (Op := Op) env[fv]! with
          | .nil => (.panicked .nilDereference, s)
          | .unknown => advance p h (goto fb env [])
              (s.assume "a call through a function value the model does not know: its effects are not modelled") fuel
          | .known f bound => call f (bound ++ args.map (env[·]!)) dst next nargs fb
        | .xcall _ _ _ _ _ _ fb =>
          advance p h (goto fb env [])
            (s.assume "a call into a package not linked into the model: its effects are not modelled") fuel
        | .spawn .. | .sync .. => (.atSync ({ fr with env, atTerm := true } :: rest), s)
        | .catch _ _ =>
          -- C has no exceptions and the LLVM frontend emits no catch: a
          -- model that reaches one is malformed.
          (.panicked .modelStuck, s)

/-! ## Pending operations -/

/-- The `sync` terminator thread `g` waits at, with its argument values. -/
def pendingSync (g : Gor) : Option (SyncOp × List Val) :=
  match g.frames with
  | f :: _ =>
    if !f.atTerm then none else
    match f.fn.blocks[f.bid]? with
    | some blk =>
      match blk.term with
      | .sync op args _ _ => some (op, args.map (f.env[·]!))
      | _ => none
    | none => none
  | [] => none

/-- Complete the `spawn` or `sync` thread `g` waits at, with result `r`. -/
def complete (g : Gor) (r : Val) : Gor :=
  match g.frames with
  | f :: rest =>
    match f.fn.blocks[f.bid]? with
    | some blk =>
      match blk.term with
      | .sync _ _ dst next =>
        { g with frames := { f with env := enter f.fn next (f.env.set! dst r) [], bid := next, atTerm := false } :: rest }
      | .spawn _ _ next =>
        { g with frames := { f with env := enter f.fn next f.env [], bid := next, atTerm := false } :: rest }
      | _ => g
    | none => g
  | [] => g

inductive Fire where
  | done (gs : Array Gor) (heap : Heap Val)
  | blocked (heap : Heap Val)
  | panic (k : PanicKind) (heap : Heap Val)

/-- The UB of a sync operation on the memory at `a` (#463): a lock, unlock
or join reads the object its address names, so one on a freed object is a
use after free and one outside its object out of bounds, as a load there
would be. `none` when the address is live, or not a pointer into memory. -/
def syncAddrUB (heap : Heap Val) (a : Val) : Option PanicKind :=
  match a, memOf heap with
  | .ptr p, some m =>
    match checkAccess m p 1 with
    | .panic k => some k
    | _ => none
  | _, _ => none

/-- The UB of thread `i`'s pending lock, unlock or join, if its address is
not live memory. -/
def pendingUB (heap : Heap Val) (gs : Array Gor) (i : Nat) : Option PanicKind :=
  match gs[i]? >>= pendingSync with
  | some (.lock, a :: _) | some (.unlock, a :: _) | some (.threadJoin, a :: _)
  | some (.await, a :: _) => syncAddrUB heap a
  | _ => none

/-- Fire thread `i`'s pending operation. The model's mutexes only appear in
`wouldBlock` and in `stepGor`, which takes and frees them: `fire` itself
runs the operation, after checking that its address is live (#463). -/
def fire (heap : Heap Val) (gs : Array Gor) (i : Nat) : Fire :=
  match pendingUB heap gs i with
  | some k => .panic k heap
  | none =>
  match gs[i]? >>= pendingSync with
  | some (.lock, _) | some (.unlock, _) | some (.threadJoin, _) | some (.yield, _)
  | some (.await, _) =>
    .done gs heap
  | _ => .panic .modelStuck heap

/-- The location a pointer names. C memory is byte-addressed: a location is
an object and a byte offset. -/
def locKeyOf : Val → Option (Nat × List Nat)
  | .ptr (.val q) => if q.object == 0 then none else some (q.object, [q.address.toNat])
  | _ => none

/-- Whether thread `i`'s pending operation is blocked: a lock whose mutex
another thread holds, a join whose thread has not ended yet, or an await
whose word still holds the value it waits to see change. One on
memory that is not live never blocks: it fires, and `fire` reports it. -/
def wouldBlock (s : HState Val) (th : Threads) (gs : Array Gor) (i : Nat) : Bool :=
  if (pendingUB s.heap gs i).isSome then false else
  match gs[i]? >>= pendingSync with
  | some (.threadJoin, h :: _) =>
    match locKeyOf h with
    | some k => match th.get? k with
      | some j => !((gs[j]?.map (·.done)).getD true)
      | none => false
    | none => false
  | some (.lock, a :: _) =>
    match locKeyOf a with
    | some k => match s.conc.mutex.get? k with
      | some j => j != i
      | none => false
    | none => false
  | some (.await, .ptr p :: .int 32 v :: _) =>
    -- Blocked while the word still holds `v` (#487).
    match loadIntAt s.heap 32 p with
    | .ok (.int 32 w, _) => w == v
    | _ => false
  | _ => false

/-- Can thread `i` move? -/
def ready (s : HState Val) (th : Threads) (gs : Array Gor) (i : Nat) : Bool :=
  match gs[i]? with
  | none => false
  | some g =>
    if g.done then false else
    match g.frames with
    | f :: _ =>
      if !f.atTerm then true else
      match f.fn.blocks[f.bid]? with
      | some blk =>
        match blk.term with
        | .spawn .. => true
        | .sync .. => !wouldBlock s th gs i
        | _ => false
      | none => false
    | [] => false

/-- The threads that can move now. -/
def movable (s : HState Val) (th : Threads) (gs : Array Gor) : List Nat :=
  (List.range gs.size).filter (ready s th gs)

/-- The location a fired operation synchronises on: its first argument. -/
def syncObj (g : Gor) : Option (Nat × List Nat) :=
  match pendingSync g with
  | some (.yield, _) | some (.await, _) => none
  | some (_, a :: _) => locKeyOf a
  | _ => none

/-- The operation thread `g` waits at, named for the schedule trace ("" when
it is not at one). -/
def pendingName (g : Gor) : String :=
  match g.frames with
  | f :: _ =>
    if !f.atTerm then "" else
    match f.fn.blocks[f.bid]? with
    | some blk =>
      match blk.term with
      | .spawn .. => "spawn"
      | .sync op _ _ _ => (s!"{repr op}".replace "LeanHunter.SSA.SyncOp." "").takeWhile (· != ' ') |>.toString
      | _ => ""
    | none => ""
  | [] => ""

def describeBlocked (gs : Array Gor) : String :=
  let parts := (gs.toList.zipIdx).filterMap fun (g, i) =>
    let src := match g.frames.head? with
      | some fr => match fr.fn.blocks[fr.bid]? >>= (·.src) with
        | some x => s!" ({x})"
        | none => ""
      | none => ""
    if g.done then none else some s!"thread {i} at {pendingName g}{src}"
  "all threads are blocked: " ++ ", ".intercalate parts

/-! ## The race detector -/

def vcGet (v : Array Nat) (i : Nat) : Nat := v.getD i 0

def vcJoin (a b : Array Nat) : Array Nat :=
  (Array.range (max a.size b.size)).map fun i => max (vcGet a i) (vcGet b i)

def vcTick (v : Array Nat) (i : Nat) : Array Nat :=
  let v := if i < v.size then v else v ++ Array.replicate (i + 1 - v.size) 0
  v.set! i (v[i]! + 1)

def syncGet (s : HState Val) (k : Nat × List Nat) : Array Nat :=
  s.conc.syncVC.getD k #[]

def syncSet (s : HState Val) (k : Nat × List Nat) (v : Array Nat) : HState Val :=
  { s with conc.syncVC := s.conc.syncVC.insert k v }

/-- A location `file.c:N` split into its file and line. -/
def splitLoc (l : String) : Option (String × Nat) :=
  match l.splitOn ":" |>.reverse with
  | n :: rest => n.toNat?.map fun k => (":".intercalate rest.reverse, k)
  | [] => none

/-- Whether `l` (`dir/file.c:N`) is at `pat`: `file.c:LINE`, or a line
range `file.c:LO-HI` (#503; the frontend turns `file.c:func` into its
lines). The file matches as itself or as the end of a path. -/
def locMatch (pat l : String) : Bool :=
  if l == pat || l.endsWith ("/" ++ pat) then true else
  match pat.splitOn ":" |>.reverse with
  | r :: rest =>
    match r.splitOn "-" with
    | [a, b] =>
      match a.toNat?, b.toNat?, splitLoc l with
      | some lo, some hi, some (f, n) =>
        let pf := ":".intercalate rest.reverse
        (f == pf || f.endsWith ("/" ++ pf)) && lo ≤ n && n ≤ hi
      | _, _, _ => false
    | _ => false
  | [] => false

/-- Whether `src` is at location `pat` (`locMatch`): the access's own
location or a call site it was reached through. -/
def locIs (pat : String) : Option String → Bool
  | some x => (x.splitOn ", called from ").any (locMatch pat)
  | none => false

/-- Whether a race between accesses at `a` and `b` is accepted as known
(`ConcState.acceptRace`, #488). -/
def raceAccepted (acc : List String) (a b : Option String) : Bool :=
  acc.any fun e => match e.splitOn "," with
    | [x, y] => (locIs x a && locIs y b) || (locIs x b && locIs y a)
    | [x] => locIs x a || locIs x b
    | _ => false

/-- Thread `g` with clock `vc` reads or writes `k` (atomically or not): the
race it makes, or the shadow state with the access added. Two atomic
accesses never race. `src` is where the access happened (none without
debug information). -/
def checkAccess (s : HState Val) (vc : Array Nat) (g : Nat) (k : Nat × List Nat) (write atomic : Bool)
    (src : Option String) (verb : String := if write then "writes" else "reads") :
    Option String × HState Val :=
  let unordered := fun (h c : Nat) (a : Bool) (hsrc : Option String) =>
    h != g && c > vcGet vc h && !(atomic && a) && !raceAccepted s.conc.acceptRace src hsrc
  let check := fun (e : Option (Nat × Nat × Bool × Option String) × List (Nat × Nat × Bool × Option String)) =>
    let byWrite := match e.1 with
      | some (h, c, a, wsrc) => if unordered h c a wsrc then some (h, "wrote", wsrc) else none
      | none => none
    let byRead := if write then e.2.findSome? fun (h, c, a, rsrc) => if unordered h c a rsrc then some (h, "read", rsrc) else none else none
    byWrite <|> byRead
  let shadow := s.conc.shadow
  let s := { s with conc.shadow := {} }
  let (depth, paths) := shadow.getD k.1 (0, {})
  let shadow := shadow.erase k.1
  let race := ((List.range (k.2.length + 1)).findSome? fun n => (paths.get? (k.2.take n)).bind check) <|>
    (if depth > k.2.length then
      paths.fold (fun r q e => r <|> (if q.length > k.2.length && k.2.isPrefixOf q then check e else none)) none
    else none)
  -- The access is recorded either way: a run that goes on after the race
  -- (#430) checks later accesses against it.
  let clk := vcGet vc g
  let (w, rs) := paths.getD k.2 (none, [])
  let entry := if write then (some (g, clk, atomic, src), []) else (w, (g, clk, atomic, src) :: rs.filter (·.1 != g))
  let s := { s with conc.shadow := shadow.insert k.1 (max depth k.2.length, paths.insert k.2 entry) }
  match race with
  | some (h, what, hsrc) =>
    (some s!"data race on object {k.1} at {k.2}: thread {g} {verb} it{srcNote src}, thread {h} {what} it{srcNote hsrc}, neither ordered before the other", s)
  | none => (none, s)

/-- An access's place without a first call site that is the place itself
(a libc call the model runs as a callee, such as `free`, at its own
line). -/
def dropSelfVia : Option String → Option String
  | some x => match x.splitOn ", called from " with
    | a :: b :: rest => if a == b then some (String.intercalate ", called from " (a :: rest)) else some x
    | _ => some x
  | none => none

/-- After thread `i` stepped from `gs` to `gs'`, firing `name`: its
synchronisation, then its accesses, in order. -/
def raceStep (gs gs' : Array Gor) (i : Nat) (name : String) (s : HState Val) :
    Except String (Array Gor) × HState Val :=
  let vcOf := fun (gs : Array Gor) (j : Nat) => (gs[j]?.map (·.vc)).getD #[]
  -- A created thread starts after everything the creator did; the join
  -- handle is released when the thread ends.
  let (gs', s) :=
    if name == "threadCreate" then
      let child := gs.size
      -- The child starts after the creator's accesses of this step, which
      -- carry the step's clock (accVc below): tick the creator's clock for
      -- the child too, not just once for the creator's own step.
      let gs' := gs'.modify child fun g => { g with vc := vcTick (vcTick (vcOf gs i) i) child }
      (gs'.modify i fun g => { g with vc := vcTick (vcOf gs i) i }, s)
    else (gs', s)
  let (gs', s) := match gs'[i]? with
    | some g => match g.handle with
      | some k => (gs', syncSet s k (vcJoin (syncGet s k) g.vc))
      | none => (gs', s)
    | none => (gs', s)
  -- The pending operation: `lock` and `threadJoin` acquire, `unlock`
  -- releases. (A `threadCreate` synchronises as the spawn above.)
  let (gs', s) :=
    if name == "" || name == "threadCreate" then (gs', s) else
    match gs[i]? >>= syncObj with
    | none => (gs', s)
    | some k =>
      let vc := vcOf gs' i
      if name == "unlock" then
        let vc := vcTick vc i
        (gs'.modify i fun g => { g with vc }, syncSet s k (vcJoin (syncGet s k) vc))
      else
        (gs'.modify i fun g => { g with vc := vcTick (vcJoin vc (syncGet s k)) i }, s)
  let rec go : List (Val × Nat × Option String) → Array Nat → HState Val → Except String (Array Nat) × HState Val
    | [], vc, s => (.ok vc, s)
    | (p, kind, src) :: rest, vc, s =>
      let src := dropSelfVia src
      match locKeyOf p with
      | none => go rest vc s
      | some k =>
        match kind with
        | 2 => go rest (vcJoin vc (syncGet s k)) s
        | 3 => go rest (vcTick vc i) (syncSet s k (vcJoin (syncGet s k) vc))
        | _ =>
          -- A free (6) writes the whole object: the key with no offset,
          -- which `checkAccess` checks against every byte's entry, and
          -- every later access to a byte against it.
          let (k, verb) := if kind == 6 then ((k.1, []), "frees") else (k, if kind == 1 || kind == 5 then "writes" else "reads")
          match checkAccess s vc i k (kind == 1 || kind == 5 || kind == 6) (kind == 4 || kind == 5) src verb with
          | (none, s) => go rest vc s
          | (some e, s) =>
            if s.conc.afterRace then
              go rest vc { s with conc.race := s.conc.race <|> some (e, s.conc.sched.size) }
            else (.error e, s)
  -- The thread's clock for this step's accesses. A release publishes the
  -- clock of the step it is in, and an access after that release (in the
  -- thread's program order) is not ordered by it: ticking here gives the
  -- next step's accesses a strictly greater clock, so `unlock; x = 1`
  -- still races with a read under the lock, as it does in the real
  -- program (and as ThreadSanitizer reports).
  let accVc := vcTick (vcOf gs' i) i
  match go (s.conc.acc.toList) accVc s with
  | (.ok vc, s) =>
    let gs' := gs'.modify i fun g => { g with vc }
    -- Release the join handle again with the step's final clock: an access
    -- in the thread's last step carries accVc (above), so a join that waits
    -- for the thread must acquire at least that clock to be ordered after
    -- the access (a plain read after a join races with nothing the thread
    -- wrote before its end).
    let s := match gs'[i]? with
      | some g => match g.handle with
        | some k => syncSet s k (vcJoin (syncGet s k) vc)
        | none => s
      | none => s
    (.ok gs', { s with conc.acc := #[] })
  | (.error e, s) => (.error e, s)

/-! ## The machine -/

/-- The bound on threads one run starts (as the Go machine's). -/
def goroutineBound : Nat := 128

/-- Run thread `i` (now able to move) to its next scheduling point. -/
def stepGor (p : Prog) (h : Havoc Val) (th : Threads) (gs : Array Gor) (i : Nat) (s : HState Val)
    (fuel : Nat) : Except PanicKind (Array Gor × Threads) × HState Val :=
  let started : Except PanicKind (Array Gor × Threads) × HState Val :=
    match gs[i]? with
    | none => (.error .modelStuck, s)
    | some g =>
      match g.frames with
      | f :: _ =>
        if !f.atTerm then (.ok (gs, th), s) else
        match f.fn.blocks[f.bid]? with
        | some blk =>
          match blk.term with
          | .spawn fv args _ =>
            let gs := gs.modify i (complete · .unit)
            match Dialect.callee (Op := Op) f.env[fv]! with
            | .nil => (.error .nilDereference, s)
            | .unknown => (.ok (gs, th), s.assume "a thread running a function value the model does not know is not modelled")
            | .known fid bound =>
              match p.funcs[fid]? with
              | some callee =>
                if gs.size ≥ goroutineBound then (.error .other, s) else
                (.ok (gs.push { frames := [entryFrame callee (bound ++ args.map (f.env[·]!))] }, th), s)
              | none => (.error .modelStuck, s)
          | .sync .threadCreate (fv :: handle :: rest) _ _ =>
            let gs := gs.modify i (complete · .unit)
            let key := locKeyOf f.env[handle]!
            match Dialect.callee (Op := Op) f.env[fv]! with
            | .nil => (.error .nilDereference, s)
            | .unknown => (.ok (gs, th), s.assume "a thread running a function value the model does not know is not modelled")
            | .known fid bound =>
              match p.funcs[fid]? with
              | some callee =>
                if gs.size ≥ goroutineBound then (.error .other, s) else
                let child := gs.size
                let th := match key with
                  | some k => th.insert k child
                  | none => th
                (.ok (gs.push { frames := [entryFrame callee (bound ++ rest.map (f.env[·]!))], handle := key }, th), s)
              | none => (.error .modelStuck, s)
          | .sync .. =>
            let pend := pendingSync g
            -- A join names a thread that was created and not joined yet
            -- (#497). A second join of one thread is undefined in C (glibc
            -- and ASan abort). A join of a handle no thread was created
            -- under is a copy of the handle, which the model cannot follow
            -- (it names a thread by its lht_thread_t's address), or an
            -- uninitialised one: the model is stuck there, not certified.
            let joinOf : Option (Except Bool Nat) := match pend with
              | some (.threadJoin, h :: _) =>
                if (pendingUB s.heap gs i).isSome then none else
                match locKeyOf h with
                | some k => match th.get? k with
                  | some j => if (gs[j]?.map (·.joined)).getD false then some (.error true) else some (.ok j)
                  | none => some (.error false)
                | none => none
              | _ => none
            if let some (.error twice) := joinOf then
              if twice then
                (.error .undefinedBehavior, { s with panicAt := s.panicAt <|> some s!"{frameName f}: threadJoin of a thread that was joined already" })
              else (.error .modelStuck, { s with stuck := s.stuck <|> some "threadJoin of a handle no thread was created under (the model names a thread by the address of its lht_thread_t: join through that variable)" })
            else
            let gs := match joinOf with
              | some (.ok j) => gs.modify j fun g => { g with joined := true }
              | _ => gs
            match fire s.heap gs i with
            | .done gs heap =>
              -- A lock takes its mutex and an unlock frees it. A thread that
              -- ends holding one leaves it held, so the others block forever
              -- (a real deadlock, reported as one).
              let s := { s with heap }
              let s := match pend with
                | some (.lock, a :: _) =>
                  match locKeyOf a with
                  | some k => { s with conc.mutex := s.conc.mutex.insert k i }
                  | none => s
                | some (.unlock, a :: _) =>
                  match locKeyOf a with
                  | some k => { s with conc.mutex := s.conc.mutex.erase k }
                  | none => s
                | _ => s
              (.ok (gs.modify i (complete · .unit), th), s)
            | .blocked heap => (.error .modelStuck, { s with heap })
            | .panic k heap =>
              let op := match pend with
                | some (o, _) => (s!"{repr o}".replace "LeanHunter.SSA.SyncOp." "").takeWhile (· != ' ') |>.toString
                | none => "sync"
              (.error k, { s with heap, panicAt := s.panicAt <|> some s!"{frameName f}: {op}" })
          | _ => (.error .modelStuck, s)
        | none => (.error .modelStuck, s)
      | [] => (.error .modelStuck, s)
  match started with
  | (.error .modelStuck, s) =>
    let note := match gs[i]? >>= pendingSync with
      | some (op, args) => (s!"{repr op} on {repr args}".take 200).toString
      | none => "a thread start"
    let place := match gs[i]? >>= (·.frames.head?) with
      | some fr => some (frameName fr)
      | none => none
    let s := if s.stuck.isNone then { s with panicAt := place <|> s.panicAt } else s
    (.error .modelStuck, { s with stuck := s.stuck <|> some note })
  | (.error .other, s) =>
    (.error .other, { s with stuck := s.stuck <|> some s!"more than {goroutineBound} threads (the model's bound)" })
  | (.error k, s) => (.error k, s)
  | (.ok (gs, th), s) =>
    match gs[i]? with
    | none => (.error .modelStuck, s)
    | some g =>
      match advance p h g.frames s fuel with
      | (.atSync frames, s) => (.ok (gs.set! i { g with frames }, th), s)
      | (.returned v, s) => (.ok (gs.set! i { g with frames := [], done := true, result := v }, th), s)
      | (.panicked k, s) => (.error k, s)
      | (.outOfFuel, s) =>
        let place := match g.frames.head? with
          | some fr => s!" step from {frameName fr}"
          | none => ""
        (.error .other, { s with stuck := s.stuck <|> some s!"out of fuel in a thread{place}" })

/-- Draw the schedule: `pick` takes the draw's number and how many threads
can move, and the draw is recorded for the engines. -/
def schedChoice (pick : Nat → Nat → Nat) (s : HState Val) (arity : Nat) : Nat × HState Val :=
  let draw := s.conc.arity.size
  let c := pick draw arity
  (c, { s with conc.arity := s.conc.arity.push arity })

/-- The probe label of the linearizability marker (#472). -/
def serialLabel : String := "lht_serial"

/-! ## State fingerprints (#471)

The exhaustive search prunes a run that reaches a state it saw before, so
it needs a fingerprint of everything that decides what can happen next:
each thread's frames, clock and handle, the thread table, the heap (the
memory's objects byte by byte), havoc counts, and the race detector's and
mutexes' state. The schedule log and the draws are not part of it: two
schedules that reach the same state continue the same way. A collision
of two 64-bit fingerprints would prune a state not seen; maps are hashed
order-independently (a sum). -/

def memHash (m : Veir.MemoryState) : UInt64 :=
  let objs := (List.range m.objects.size).foldl (fun a i =>
    let o := m.objects[i]?.getD ⟨0, 0⟩
    let bytes := (List.range o.size).foldl (fun b j =>
      let x := m.byte (o.base + j.toUInt64)
      mixHash b (mixHash (hash x.value) (hash x.poison))) 0
    mixHash a (mixHash (hash i) (mixHash (hash o.base) (mixHash (hash o.size) bytes)))) 23
  mixHash objs (m.globals.fold (fun a k v => a + mixHash (hash k) (hash v)) 0)

partial def valHash : Val → UInt64
  | .int w (.val b) => mixHash (mixHash 1 (hash w)) (hash b.toNat)
  | .int w .poison => mixHash 2 (hash w)
  | .ptr (.val p) => mixHash 3 (hash p)
  | .ptr .poison => 4
  | .mem m => mixHash 5 (memHash m)
  | .agg fs => fs.foldl (fun a v => mixHash a (valHash v)) 6
  | .fn f => mixHash 7 (hash f)
  | .unit => 8

def envHash (env : Env Val) : UInt64 := env.foldl (fun a v => mixHash a (valHash v)) 9

def frameHash (fr : Frame) : UInt64 :=
  mixHash (hash fr.fn.name) (mixHash (hash fr.bid) (mixHash (envHash fr.env)
    (mixHash (hash fr.atTerm) (mixHash (hash fr.dst) (mixHash (hash fr.next) (hash fr.nargs))))))

/-- Clock values by their rank (#489). A clock component `i` is only ever
ticked by thread `i` on its own clock, which holds the component's
largest value, joined (a max) and compared; so two states whose values of
each component have the same order behave the same from then on, and the
fingerprint hashes each value's rank among its component's values (0
stays 0, as a missing entry). Without it a polling loop (lock, check,
unlock, sleep) reached a new state every round, its clocks one tick
further, and the exhaustive search never ended. -/
abbrev ClockRanks := Std.HashMap (Nat × Nat) Nat

def clockRanks (gs : Array Gor) (s : HState Val) : ClockRanks := Id.run do
  let mut vals : Std.HashMap Nat (Array Nat) := {}
  let add := fun (m : Std.HashMap Nat (Array Nat)) (i c : Nat) => m.insert i ((m.getD i #[]).push c)
  for g in gs do
    for i in [0:g.vc.size] do vals := add vals i g.vc[i]!
  for (_, v) in s.conc.syncVC.toList do
    for i in [0:v.size] do vals := add vals i v[i]!
  for (_, dp) in s.conc.shadow.toList do
    for (_, e) in dp.2.toList do
      if let some (h, c, _, _) := e.1 then vals := add vals h c
      for (h, c, _, _) in e.2 do vals := add vals h c
  let mut r : ClockRanks := {}
  for (i, cs) in vals.toList do
    let sorted := (cs.push 0).qsort (· < ·)
    let mut k := 0
    let mut prev := 0
    for c in sorted do
      if c != prev then
        k := k + 1
        prev := c
      r := r.insert (i, c) k
  return r

def rankOf (r : ClockRanks) (i c : Nat) : Nat := if c == 0 then 0 else r.getD (i, c) c

/-- A vector clock by ranks, without trailing zeros. -/
def vcRanked (r : ClockRanks) (v : Array Nat) : List Nat :=
  let l := (List.range v.size).map fun i => rankOf r i v[i]!
  (l.reverse.dropWhile (· == 0)).reverse

def gorHash (r : ClockRanks) (g : Gor) : UInt64 :=
  mixHash (g.frames.foldl (fun a fr => mixHash a (frameHash fr)) 11)
    (mixHash (hash g.done) (mixHash (valHash g.result) (mixHash (hash (vcRanked r g.vc)) (mixHash (hash g.handle) (hash g.joined)))))

/-- The fingerprint of a scheduling point: threads, thread table and run
state, without the schedule log; clocks by rank (#489). -/
def stateHash (gs : Array Gor) (th : Threads) (s : HState Val) : UInt64 :=
  let r := clockRanks gs s
  let entry := fun (e : Nat × Nat × Bool × Option String) =>
    let (h, c, atomic, src) := e
    hash (h, rankOf r h c, atomic, src)
  let a := gs.foldl (fun a g => mixHash a (gorHash r g)) 13
  let a := mixHash a (th.fold (fun x k v => x + mixHash (hash k) (hash v)) 0)
  let a := mixHash a (s.heap.foldl (fun x v => mixHash x (valHash v)) 17)
  let a := mixHash a (hash s.counts.toList)
  let a := mixHash a (s.conc.syncVC.fold (fun x k v => x + mixHash (hash k) (hash (vcRanked r v))) 0)
  let a := mixHash a (s.conc.mutex.fold (fun x k v => x + mixHash (hash k) (hash v)) 0)
  let a := mixHash a (s.conc.shadow.fold (fun x k dp =>
    x + mixHash (hash k) (mixHash (hash dp.1) (dp.2.fold (fun y q e =>
      y + mixHash (hash q) (mixHash (hash (e.1.map entry)) (hash (e.2.map entry)))) 0))) 0)
  let a := mixHash a (hash s.conc.serial.toList)
  mixHash a (hash s.conc.race.isSome)

/-- How the next thread is chosen (#435). -/
inductive Policy where
  /-- Each draw is `pick draw arity` over the threads that can move: every
  interleaving can come up, but a thread with few steps almost always
  finishes before the deep steps of a long one. -/
  | uniform (pick : Nat → Nat → Nat)
  /-- The exhaustive search's run (#471): draw `i` takes `pre[i]`, and
  every draw past `pre` takes the first thread; a state seen before at a
  draw past `pre` ends the run (`conc.pruned`). -/
  | enumerate (pre : Array Nat)
  /-- One thread at a time (#472): the thread that ran last goes on while
  it can, then the main thread, then the first of `order` that can move,
  so each thread `main` starts runs alone to its end, in `order`. -/
  | serial (order : List Nat)
  /-- PCT, probabilistic concurrency testing (Burckhardt et al., ASPLOS
  2010): thread `i` starts at priority `base i`, and the movable thread of
  the highest priority runs. After the step numbered by the `j`-th change
  point, the thread that ran it drops to priority `changes.length - j`,
  below every starting priority and below the earlier change points'
  threads. With `d - 1` change points among `n` steps, a bug that needs
  `d` orderings is hit with probability at least `1 / (k * n ^ (d - 1))`
  for `k` threads: a short thread runs late when a long one is demoted at
  the right step. `changes` is ascending. -/
  | pct (base : Nat → Nat) (changes : List Nat)

/-- Thread `i`'s PCT priority once the steps in `sched` have run. -/
def pctPrio (sched : Array (Nat × String × List Nat × String)) (base : Nat → Nat)
    (changes : List Nat) (i : Nat) : Nat :=
  let rec go : List Nat → Nat → Nat → Nat
    | [], _, p => p
    | c :: cs, j, p =>
      let p := match sched[c]? with
        | some e => if e.1 == i then changes.length - j else p
        | none => p
      go cs (j + 1) p
  go changes 0 (base i)

/-- The thread to run among `cands` (at least two), under `pol`. -/
def choose (pol : Policy) (s : HState Val) (cands : List Nat) : Nat × HState Val :=
  match pol with
  | .uniform pick =>
    let (c, s) := schedChoice pick s cands.length
    (cands[c % cands.length]!, s)
  | .enumerate pre =>
    let c := pre[s.conc.arity.size]?.getD 0
    (cands[c % cands.length]!, { s with conc.arity := s.conc.arity.push cands.length })
  | .serial order =>
    let last := s.conc.sched.back?.map (·.1)
    let i := match last with
      | some j => if j != 0 && cands.contains j then j
        else if cands.contains 0 then 0
        else (order.find? cands.contains).getD cands[0]!
      | none => if cands.contains 0 then 0 else (order.find? cands.contains).getD cands[0]!
    (i, { s with conc.arity := s.conc.arity.push cands.length })
  | .pct base changes =>
    let prio := pctPrio s.conc.sched base changes
    let best := cands.foldl (fun b i => if prio i > prio b then i else b) cands[0]!
    (best, { s with conc.arity := s.conc.arity.push cands.length })

/-- Schedule until no thread can move. `outOfFuel` when the steps run out
(an unfair schedule spinning one thread ends here, not as a finding). -/
def scheduleS (p : Prog) (h : Havoc Val) (pol : Policy) (stepFuel : Nat) :
    Array Gor → Threads → HState Val → Nat → Res Val × HState Val
  | _, _, s, 0 => (.outOfFuel, s)
  | gs, th, s, n + 1 =>
    let cands := movable s th gs
    if cands.isEmpty then
      match gs[0]? with
      | some g0 =>
        if g0.done then
          if gs.all (·.done) then (.ok g0.result, s)
          else (.panic .goroutineLeak, { s with panicAt := some (describeBlocked gs) })
        else (.panic .deadlock, { s with panicAt := some (describeBlocked gs) })
      | none => (.panic .modelStuck, s)
    else
      -- The exhaustive search stops at a state it saw before (#471).
      let (prune, s) := match pol with
        | .enumerate pre =>
          if cands.length ≤ 1 || s.conc.arity.size < pre.size then (false, s)
          else
            let k := stateHash gs th s
            if s.conc.seen.contains k then (true, s)
            else (false, { s with conc.seen := s.conc.seen.insert k })
        | _ => (false, s)
      if prune then (.ok .unit, { s with conc.pruned := true }) else
      let (i, s) := if cands.length ≤ 1 then (cands[0]!, s) else choose pol s cands
      let name := pendingName gs[i]!
      match stepGor p h th gs i { s with conc.acc := #[] } stepFuel with
      | (.ok (gs', th'), s) =>
        -- `threadCreate` and `threadJoin` are C calls, part of the trace.
        let s := { s with conc.sched := s.conc.sched.push (i, name, [], "") }
        -- The linearizability marker's values are this thread's (#472).
        let s := if s.probes.any (·.1 == serialLabel) then
            { s with probes := s.probes.filter (·.1 != serialLabel),
                     conc.serial := s.probes.foldl (fun a (l, v) =>
                       if l == serialLabel then a.push (i, v.str) else a) s.conc.serial }
          else s
        match raceStep gs gs' i name s with
        | (.ok gs', s) => scheduleS p h pol stepFuel gs' th' s n
        | (.error e, s) => (.panic .dataRace, { s with panicAt := some e })
      | (.error .other, s) => (.outOfFuel, s)
      | (.error k, s) =>
        -- The step that panicked ends the schedule: a replay that follows
        -- the schedule (#427) runs that thread last.
        (.panic k, { s with conc.sched := s.conc.sched.push (i, name, [], "") })

/-- Run function `fid` on `args` in the concurrent machine: the main thread
and every thread it starts. `stepFuel` bounds one thread's run between two
scheduling points; `fuel` bounds the scheduling steps of the run. -/
def runConc (p : Prog) (h : Havoc Val) (pol : Policy) (fid : FuncId) (args : List Val)
    (stepFuel fuel : Nat) (heap : Heap Val := #[]) (afterRace : Bool := false)
    (seen : Std.HashSet UInt64 := {}) (acceptRace : List String := []) : Res Val × HState Val :=
  match p.funcs[fid]? with
  | none => (.panic .modelStuck, { heap })
  | some fn => scheduleS p h pol stepFuel #[{ frames := [entryFrame fn args], vc := #[1] }] {}
      { heap, conc.afterRace := afterRace, conc.seen := seen, conc.acceptRace := acceptRace } fuel

end LeanHunter.LLVMConc
