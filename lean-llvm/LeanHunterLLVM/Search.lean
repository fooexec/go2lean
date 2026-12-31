import Lean.Data.Json
import LeanHunterLLVM.Dialect
import LeanHunterLLVM.Conc
import LeanHunter.SSA.Mutate

/-!
# Search over LLVM models

The engines of the Go line, for functions of an LLVM model: seeded random
trials and, when the domain is small enough, exhaustive enumeration. The
property is that the function runs without undefined behaviour. A pointer
parameter points to a fresh object (a buffer of elements); an integer
parameter the frontend paired with it is its element count, so a caller
that passes the buffer's real length is all the search tries.
-/

namespace LeanHunter.LLVM.Search

open LeanHunter.SSA LeanHunter.LLVM Lean

/-- The C type of an object a pointer parameter points to, from the debug
information (#269): a struct is its size and members at their offsets; a
member pointer points to another typed object, unrolled to a fixed depth
(past it, `null`); `zero` is a member the search leaves at zero bytes
(floats, unions, bit-fields, function pointers). -/
inductive CTy where
  | int (bytes : Nat)
  /-- A NUL-terminated string (`char *`). -/
  | str
  | ptr (t : CTy)
  /-- A pointer that is never null: an out parameter (`int *x`). -/
  | ref (t : CTy)
  | null
  | struct (size : Nat) (fields : List (Nat × CTy))
  | zero (bytes : Nat)
  deriving Repr, Inhabited

/-- A drawn typed object: the value of a `CTy`. -/
inductive TVal where
  | int (bytes : Nat) (v : Int)
  | str (bytes : List Nat)
  | null
  /-- A pointer to a fresh object holding `v`. -/
  | ptr (v : TVal)
  | struct (size : Nat) (fields : List (Nat × TVal))
  | zero (bytes : Nat)
  deriving Repr, Inhabited

/-- How to generate one parameter. Mirrors the frontend's ABI. -/
inductive Gen where
  | int (name : String) (w : Nat)
  /-- A pointer to a fresh object of `n ≤ maxLen` elements of `elemBytes`
  bytes each. -/
  | buf (name : String) (elemBytes : Nat) (maxLen : Nat)
  /-- The element count of buffer parameter `of` (an index into the
  generators), as a `w`-bit integer. -/
  | len (name : String) (w : Nat) (of : Nat)
  /-- A null pointer (TinyGo's closure context of a plain function). -/
  | null (name : String)
  /-- A pointer to one fresh object of `size` bytes: random bytes when
  `random`, else zero (an object holding pointers). -/
  | obj (name : String) (size : Nat) (random : Bool)
  /-- An aggregate passed by value (a Go array or struct): random
  integers, null pointers. -/
  | agg (name : String) (t : Ty)
  /-- A buffer whose elements are zero (they hold pointers, or have a size
  that is not an integer width). -/
  | zbuf (name : String) (elemBytes : Nat) (maxLen : Nat)
  /-- A value of a C type from the debug information (a pointer to a
  struct, built member by member). -/
  | typed (name : String) (t : CTy)
  /-- A `w`-bit float (32 or 64) holding a drawn integer, so the C harness
  can pass the same integer. -/
  | fp (name : String) (w : Nat)
  deriving Repr, Inhabited

def Gen.name : Gen → String
  | .int n _ | .buf n _ _ | .len n _ _ | .null n | .obj n _ _ | .agg n _ | .zbuf n _ _ | .typed n _ | .fp n _ => n

/-- A generated argument before it is placed in memory. -/
inductive Arg where
  | int (w : Nat) (v : Int)
  | buf (elemBytes : Nat) (elems : List Int)
  | null
  | obj (bytes : List Nat)
  | val (v : Val)
  /-- `n` zero elements of `elemBytes` bytes. -/
  | zbuf (elemBytes n : Nat)
  | tree (v : TVal)
  /-- A `w`-bit float of the integer `v`. -/
  | fp (w : Nat) (v : Int)
  deriving Repr, Inhabited

/-- The bit pattern of the `w`-bit float nearest to `v`. -/
def fpBits (w : Nat) (v : Int) : Val :=
  if w == 32 then .int w (.val (BitVec.ofNat w (Float32.ofInt v).toBits.toNat))
  else .int w (.val (BitVec.ofNat w (Float.ofInt v).toBits.toNat))

/-- Interesting values of a `w`-bit integer. -/
def specials (w : Nat) : List Int :=
  let lim := (2 : Int) ^ (w - 1)
  [0, 1, -1, 2, lim - 1, -lim, lim / 2, 7, 255, 256, 65535, 1024]

def randInt (g : StdGen) (w : Nat) (extra : List Int := []) : Int × StdGen :=
  let (k, g) := randNat g 0 9
  if k < 2 && !extra.isEmpty then
    let (i, g) := randNat g 0 (extra.length - 1)
    ((BitVec.ofInt w extra[i]!).toInt, g)
  else if k < 4 then
    let sp := specials w
    let (i, g) := randNat g 0 (sp.length - 1)
    (sp[i]!, g)
  else if k < 8 then
    let (v, g) := randNat g 0 16
    let (s, g) := randNat g 0 1
    (if s == 0 then v else -(v : Int), g)
  else
    let (v, g) := randNat g 0 (2 ^ w - 1)
    ((BitVec.ofNat w v).toInt, g)

/-- Draw a value of a C type: a pointer is null a third of the time, a
string one of the program's string constants half the time. -/
partial def genTVal (g : StdGen) (extra : List Int) (strs : List (List Nat)) : CTy → TVal × StdGen
  | .int b =>
    let (v, g) := randInt g (b * 8) extra
    (.int b v, g)
  | .str =>
    let (k, g) := randNat g 0 1
    if k == 0 && !strs.isEmpty then
      let (i, g) := randNat g 0 (strs.length - 1)
      (.str strs[i]!, g)
    else
      let (n, g) := randNat g 0 4
      let (bs, g) := (List.range n).foldl (fun (acc, g) _ =>
        let (b, g) := randNat g 1 127; (acc ++ [b], g)) ([], g)
      (.str bs, g)
  | .null => (.null, g)
  | .zero b => (.zero b, g)
  | .ptr t =>
    let (k, g) := randNat g 0 2
    if k == 0 then (.null, g) else
    let (v, g) := genTVal g extra strs t
    (.ptr v, g)
  | .ref t =>
    let (v, g) := genTVal g extra strs t
    (.ptr v, g)
  | .struct size fs =>
    let (vs, g) := fs.foldl (fun (acc, g) (off, t) =>
      let (v, g) := genTVal g extra strs t; (acc ++ [(off, v)], g)) ([], g)
    (.struct size vs, g)

/-- The smallest values of a C type, for the exhaustive engine: a null
pointer, and a pointer to an object of zeros and null pointers. -/
partial def CTy.zeroVal : CTy → TVal
  | .int b => .int b 0
  | .str => .str []
  | .null | .ptr _ => .null
  | .ref t => .ptr t.zeroVal
  | .zero b => .zero b
  | .struct size fs => .struct size (fs.map fun (off, t) => (off, t.zeroVal))

def CTy.choices : CTy → List TVal
  | .ptr t => [.null, .ptr t.zeroVal]
  | t => [t.zeroVal]

/-- A typed value as JSON, for the counterexample (the C harness rebuilds
it). -/
partial def TVal.toJson : TVal → Json
  | .int b v => Json.mkObj [("k", "int"), ("b", b), ("v", toString v)]
  | .str bs => Json.mkObj [("k", "str"), ("v", Json.arr (bs.map fun (b : Nat) => (b : Json)).toArray)]
  | .null => Json.mkObj [("k", "null")]
  | .ptr v => Json.mkObj [("k", "ptr"), ("v", v.toJson)]
  | .struct size fs => Json.mkObj [("k", "struct"), ("size", size),
      ("fields", Json.arr (fs.map fun (off, v) => Json.mkObj [("off", off), ("v", v.toJson)]).toArray)]
  | .zero b => Json.mkObj [("k", "zero"), ("b", b)]

/-- Random arguments: buffers first (their lengths feed `len`). -/
def genArgs (gens : List Gen) (g : StdGen) (extra : List Int := []) (strs : List (List Nat) := []) :
    List Arg × StdGen := Id.run do
  let mut g := g
  let mut out : Array Arg := #[]
  for gen in gens do
    match gen with
    | .int _ w =>
      let (v, g') := randInt g w extra
      g := g'; out := out.push (.int w v)
    | .buf _ eb maxLen =>
      -- A byte buffer (a string): half the time one of the program's own
      -- string constants, so that comparisons against them can succeed.
      let pool := strs.filter (·.length ≤ maxLen)
      let (k, g') := randNat g 0 1
      g := g'
      if eb == 1 && k == 0 && !pool.isEmpty then
        let (i, g') := randNat g 0 (pool.length - 1)
        g := g'; out := out.push (.buf 1 (pool[i]!.map Int.ofNat))
        continue
      let (n, g') := randNat g 0 maxLen
      g := g'
      let mut es : Array Int := #[]
      for _ in [0:n] do
        let (v, g') := randInt g (eb * 8) extra
        g := g'; es := es.push v
      out := out.push (.buf eb es.toList)
    | .len _ w _ => out := out.push (.int w 0)
    | .null _ => out := out.push .null
    | .agg _ t =>
      let rec genTy (g : StdGen) : Ty → Val × StdGen
        | .int w =>
          let (v, g) := randInt g w extra
          (.int w (.val (BitVec.ofInt w v)), g)
        | .ptr => (.ptr Veir.Data.LLVM.Ptr.null, g)
        | .agg fs =>
          let (vs, g) := fs.foldl (fun (acc, g) f => let (v, g) := genTy g f; (acc ++ [v], g)) ([], g)
          (.agg vs, g)
      let (v, g') := genTy g t
      g := g'; out := out.push (.val v)
    | .zbuf _ eb maxLen =>
      let (n, g') := randNat g 0 maxLen
      g := g'; out := out.push (.zbuf eb n)
    | .obj _ size random =>
      let mut bs : Array Nat := #[]
      for _ in [0:size] do
        if random then
          let (b, g') := randNat g 0 255
          g := g'; bs := bs.push b
        else bs := bs.push 0
      out := out.push (.obj bs.toList)
    | .typed _ t =>
      let (v, g') := genTVal g extra strs t
      g := g'; out := out.push (.tree v)
    | .fp _ w =>
      let (v, g') := randInt g 16 extra
      g := g'; out := out.push (.fp w v)
  -- Each length is its buffer's element count.
  let fixed := (gens.zip out.toList).map fun (gen, a) =>
    match gen with
    | .len _ w of => match out[of]? with
      | some (.buf _ es) => Arg.int w es.length
      | some (.zbuf _ n) => Arg.int w n
      | _ => a
    | _ => a
  return (fixed, g)

/-- Allocate the globals and write their initial bytes and pointers. -/
def initGlobals (globals : List GlobalInit) : Option (Veir.MemoryState × Array Val) := do
  let mut m := Veir.MemoryState.empty
  let mut ptrs : Array Veir.Data.Pointer := #[]
  for g in globals do
    let (m', p) ← (match m.alloc g.size.toUInt64 with | .ok r => some r | _ => none)
    m := m'
    let bs := g.bytes ++ List.replicate (g.size - g.bytes.length) 0
    if g.size > 0 then
      m ← (match m.store p (ByteArray.mk (bs.map (·.toUInt8)).toArray) with | .ok m => some m | _ => none)
    ptrs := ptrs.push p
  for (g, p) in globals.zip ptrs.toList do
    for (off, j, addend) in g.relocs do
      let t ← ptrs[j]?
      let q : Veir.Data.LLVM.Ptr := .val ⟨t.object, UInt64.ofInt (t.address.toNat + addend)⟩
      m ← (match m.storeByte64 ⟨p.object, p.address + off.toUInt64⟩ q.toByte with | .ok m => some m | _ => none)
  return (m, ptrs.map fun p => .ptr (.val p))

/-- The bytes a typed value takes where it is stored: a pointer, a
string's pointer included, is 8. -/
def TVal.size : TVal → Nat
  | .int b _ | .zero b => b
  | .str _ | .null | .ptr _ => 8
  | .struct size _ => size

mutual
/-- Write a typed value at `addr` (the object is zero already). -/
partial def writeTVal (m : Veir.MemoryState) (addr : Veir.Data.Pointer) : TVal → Option Veir.MemoryState
  | .int b v =>
    match m.llvmStore addr (.int (b * 8) (.val (BitVec.ofInt (b * 8) v))) with
    | .ok m => some m | _ => none
  | .zero _ => some m
  | .null =>
    match m.storeByte64 addr (Veir.Data.LLVM.Ptr.null).toByte with
    | .ok m => some m | _ => none
  | .ptr v => do
    let (m, q) ← allocTVal m v
    let q' : Veir.Data.LLVM.Ptr := .val q
    match m.storeByte64 addr q'.toByte with | .ok m => some m | _ => none
  | .str bs => do
    let (m, q) ← (match m.alloc (bs.length + 1).toUInt64 with | .ok r => some r | _ => none)
    let m ← (match m.store q (ByteArray.mk ((bs ++ [0]).map (fun (b : Nat) => b.toUInt8)).toArray) with | .ok m => some m | _ => none)
    let q' : Veir.Data.LLVM.Ptr := .val q
    match m.storeByte64 addr q'.toByte with | .ok m => some m | _ => none
  | .struct _ fs => fs.foldlM (fun m (off, v) =>
      writeTVal m ⟨addr.object, addr.address + off.toUInt64⟩ v) m

/-- A fresh zeroed object holding a typed value; its address. -/
partial def allocTVal (m : Veir.MemoryState) (v : TVal) : Option (Veir.MemoryState × Veir.Data.Pointer) := do
  let n := v.size
  let (m, p) ← (match m.alloc n.toUInt64 with | .ok r => some r | _ => none)
  let m ← if n > 0 then
      (match m.store p (ByteArray.mk (Array.replicate n 0)) with | .ok m => some m | _ => none)
    else some m
  let m ← writeTVal m p v
  return (m, p)
end

/-- Place the arguments: buffers become fresh objects in memory, after the
globals. -/
def materialise (args : List Arg) (globals : List GlobalInit := []) : Option (List Val × Heap Val) := do
  let (m0, gptrs) ← initGlobals globals
  let mut m := m0
  let mut vals : Array Val := #[]
  for a in args do
    match a with
    | .int w v => vals := vals.push (.int w (.val (BitVec.ofInt w v)))
    | .fp w v => vals := vals.push (fpBits w v)
    | .buf eb es =>
      let (m', p) ← (match m.alloc (eb * es.length).toUInt64 with | .ok r => some r | _ => none)
      m := m'
      let mut i := 0
      for e in es do
        let q : Veir.Data.Pointer := ⟨p.object, p.address + (i * eb).toUInt64⟩
        m ← (match m.llvmStore q (.int (eb * 8) (.val (BitVec.ofInt (eb * 8) e))) with
          | .ok m => some m | _ => none)
        i := i + 1
      vals := vals.push (.ptr (.val p))
    | .null => vals := vals.push (.ptr Veir.Data.LLVM.Ptr.null)
    | .val v => vals := vals.push v
    | .zbuf eb n =>
      let (m', p) ← (match m.alloc (eb * n).toUInt64 with | .ok r => some r | _ => none)
      m := m'
      if eb * n > 0 then
        m ← (match m.store p (ByteArray.mk (Array.replicate (eb * n) 0)) with | .ok m => some m | _ => none)
      vals := vals.push (.ptr (.val p))
    | .obj bs =>
      let (m', p) ← (match m.alloc bs.length.toUInt64 with | .ok r => some r | _ => none)
      m := m'
      if !bs.isEmpty then
        m ← (match m.store p (ByteArray.mk (bs.map (·.toUInt8)).toArray) with | .ok m => some m | _ => none)
      vals := vals.push (.ptr (.val p))
    | .tree .null => vals := vals.push (.ptr Veir.Data.LLVM.Ptr.null)
    | .tree (.ptr v) =>
      let (m', p) ← allocTVal m v
      m := m'
      vals := vals.push (.ptr (.val p))
    | .tree (.str bs) =>
      let (m', p) ← (match m.alloc (bs.length + 1).toUInt64 with | .ok r => some r | _ => none)
      m := m'
      m ← (match m.store p (ByteArray.mk ((bs ++ [0]).map (fun (b : Nat) => b.toUInt8)).toArray) with
        | .ok m => some m | _ => none)
      vals := vals.push (.ptr (.val p))
    | .tree (.int b v) => vals := vals.push (.int (b * 8) (.val (BitVec.ofInt (b * 8) v)))
    | .tree _ => vals := vals.push (.ptr Veir.Data.LLVM.Ptr.null)
  return (vals.toList, #[.unit, .mem m] ++ gptrs)

/-- Havoc values for unmodelled calls: `w`-bit integers from the seed. -/
def havocOf (seed : Nat) (widths : Array Nat) : Havoc Val := fun site iter =>
  let w := widths[site]?.getD 64
  let g := mkStdGen (seed * 1000003 + site * 7919 + iter)
  .int w (.val (BitVec.ofInt w (randInt g w).1))

inductive Outcome where
  | holds
  | ub (k : PanicKind)
  | stuck
  | outOfFuel

def runOnce (p : Prog) (globals : List GlobalInit) (fid : FuncId) (args : List Arg) (seed fuel : Nat)
    (init : Option FuncId := none) (spec : Bool := false) : Outcome × HState Val :=
  match materialise args globals with
  | none => (.stuck, {})
  | some (vals, heap) =>
    let h := havocOf seed p.havocWidths
    let s : HState Val := { heap := heap }
    -- The package's initialisation first (TinyGo's `pkg.init(context)`):
    -- package variables set at run time hold their values.
    let s := match init with
      | some i => match runFunc p () h false i [.ptr Veir.Data.LLVM.Ptr.null] s fuel with
        | (.ok _, s') => some s'
        | _ => none
      | none => some s
    match s with
    | none => (.stuck, {})
    | some s =>
    match runFunc p () h false fid vals s fuel with
    -- A spec (#270) that returns 0: its property is violated.
    | (.ok (.int _ (.val v)), s) => if spec && v.toNat == 0 then (.ub .explicit, s) else (.holds, s)
    | (.ok _, s) => (.holds, s)
    | (.panic k, s) => (if k.isStuck then .stuck else .ub k, s)
    | (.outOfFuel, s) => (.outOfFuel, s)

def argJson (gen : Gen) (a : Arg) : List (String × Json) × List (String × Json) :=
  match gen, a with
  | _, .int _ v | _, .fp _ v => ([(gen.name, Json.str (toString v))], [])
  | _, .buf _ es => ([], [(gen.name, Json.arr (es.map (Json.str ∘ toString)).toArray)])
  | _, .null => ([], [])
  | _, .obj bs => ([], [(gen.name, Json.arr (bs.map (Json.str ∘ toString)).toArray)])
  | _, .val v => ([(gen.name, Json.str v.str)], [])
  | _, .zbuf _ n => ([], [(gen.name, Json.arr (List.replicate n (Json.str "0")).toArray)])
  | _, .tree v => ([(gen.name, Json.str v.toJson.compress)], [])

def report (gens : List Gen) (args : List Arg) (k : PanicKind) (s : HState Val)
    (trial seed : Nat) (engine : String) : Json :=
  let parts := (gens.zip args).map fun (g, a) => argJson g a
  Json.mkObj [("found", true), ("engine", engine), ("trial", trial), ("seed", seed),
    ("inputs", Json.mkObj (parts.flatMap (·.1))), ("memory", Json.mkObj (parts.flatMap (·.2))),
    ("model_output", Json.mkObj [("res", "panic"), ("panic", k.tag)]),
    ("panic_at", (s.panicAt.map Json.str).getD Json.null),
    ("havoc", Json.arr (s.log.map fun (site, iter, v) =>
      Json.mkObj [("idx", site), ("iter", iter), ("value", (repr v).pretty)])),
    ("assumptions", Json.arr (s.assumed.map Json.str))]

/-- A run that read no havoc value and took no under-approximation: its
counterexample is the model's own, not a guess about unmodelled code. -/
def clean (s : HState Val) : Bool := s.log.isEmpty && s.assumed.isEmpty

/-- Small values for exhaustive enumeration. -/
def smallInts (w : Nat) (extra : List Int := []) : List Int :=
  let lim := (2 : Int) ^ (w - 1)
  if w ≤ 2 then (List.range (2 ^ w)).map (fun n => (BitVec.ofNat w n).toInt)
  else
    let base := [0, 1, -1, 2, lim - 1, -lim]
    base ++ ((extra.map fun e => (BitVec.ofInt w e).toInt).filter (!base.contains ·)).eraseDups

def tuples (xs : List α) : Nat → List (List α)
  | 0 => [[]]
  | n + 1 => xs.flatMap fun x => (tuples xs n).map (x :: ·)

def genChoices (exLen : Nat) (extra : List Int := []) (strs : List (List Nat) := []) : Gen → List Arg
  | .int _ w => (smallInts w extra).map (.int w)
  | .buf _ eb maxLen =>
    (List.range (min exLen maxLen + 1)).flatMap (fun n =>
      (tuples [0, 1, -1] n).map (.buf eb)) ++
    (if eb == 1 then (strs.filter (·.length ≤ maxLen)).map fun s => .buf 1 (s.map Int.ofNat) else [])
  | .len _ w _ => [.int w 0]
  | .null _ => [.null]
  | .obj _ size _ => [.obj (List.replicate size 0)]
  | .agg _ t => [.val t.zero]
  | .zbuf _ eb maxLen => (List.range (min exLen maxLen + 1)).map (.zbuf eb)
  | .typed _ t => t.choices.map .tree
  | .fp _ w => (smallInts 16 extra).map (.fp w)

def domainSize (exLen : Nat) (gens : List Gen) (extra : List Int := []) (strs : List (List Nat) := []) : Nat :=
  gens.foldl (fun acc g => acc * (genChoices exLen extra strs g).length) 1

def enumArgs (exLen : Nat) (gens : List Gen) (extra : List Int := []) (strs : List (List Nat) := []) :
    List (List Arg) :=
  let raw := gens.foldr (fun g acc => (genChoices exLen extra strs g).flatMap fun a => acc.map (a :: ·)) [[]]
  raw.map fun args => (gens.zip args).map fun (gen, a) =>
    match gen with
    | .len _ w of => match args[of]? with
      | some (.buf _ es) => Arg.int w es.length
      | some (.zbuf _ n) => Arg.int w n
      | _ => a
    | _ => a

structure Spec where
  func : FuncId
  gens : List Gen
  trials : Nat := 2000
  seed : Nat := 42
  fuel : Nat := 5000
  engine : String := "all"
  exhaustLen : Nat := 3
  exhaustLimit : Nat := 300000
  /-- Constants of the program, tried as integer values. -/
  extra : List Int := []
  /-- String constants of the program (bytes), tried as byte buffers. -/
  strs : List (List Nat) := []
  /-- A spec function (#270): a run that returns 0 is a violation. -/
  spec : Bool := false
  /-- The package's initialisation function, run before each trial. -/
  init : Option FuncId := none

def search (p : Prog) (globals : List GlobalInit) (sp : Spec) : Json := Id.run do
  let mut stuck := 0
  let mut fuelOut := 0
  let mut sites : List (String × Nat) := []
  -- The first counterexample that went through havoc or an assumption is
  -- kept while the search looks for one that did not (as the Go line's
  -- engines do), and reported, marked, only if none turns up.
  let mut fallback : Option Json := none
  if sp.engine != "exhaustive" then
    let mut g := mkStdGen sp.seed
    for t in [0:sp.trials] do
      let (args, g') := genArgs sp.gens g sp.extra sp.strs
      g := g'
      match runOnce p globals sp.func args (sp.seed + t) sp.fuel sp.init sp.spec with
      | (.ub k, s) =>
        let j := report sp.gens args k s t sp.seed "random"
        if clean s then return j
        if fallback.isNone then fallback := some j
      | (.stuck, s) =>
        stuck := stuck + 1
        let site := (s.stuck.getD "argument setup").take 120 |>.toString
        sites := match sites.lookup site with
          | some n => sites.map fun (k, c) => if k == site then (k, n + 1) else (k, c)
          | none => if sites.length < 20 then (site, 1) :: sites else sites
      | (.outOfFuel, _) => fuelOut := fuelOut + 1
      | _ => pure ()
  let dom := domainSize sp.exhaustLen sp.gens sp.extra sp.strs
  let mut exhausted := false
  -- Under-approximations the exhaustive runs took (a callee the model got
  -- stuck in, whose effects are dropped).
  let mut assumed : Array String := #[]
  if sp.engine != "random" && dom ≤ sp.exhaustLimit then
    let mut i := 0
    let mut clean' := true
    for args in enumArgs sp.exhaustLen sp.gens sp.extra sp.strs do
      match runOnce p globals sp.func args 0 sp.fuel sp.init sp.spec with
      | (.ub k, s) =>
        let j := report sp.gens args k s i 0 "exhaustive"
        if clean s then return j
        if fallback.isNone then fallback := some j
        clean' := false
      | (.holds, s) =>
        -- A run that read the result of an unmodelled call held for the
        -- values guessed, not for every value: no exhaustion.
        if !s.log.isEmpty then
          clean' := false
          if assumed.size < 32 && !assumed.contains "values of unmodelled calls" then
            assumed := assumed.push "values of unmodelled calls"
        for a in s.assumed do
          if !assumed.contains a && assumed.size < 32 then assumed := assumed.push a
      | _ => clean' := false
      i := i + 1
    exhausted := clean'
  if let some j := fallback then
    return j.setObjVal! "havoc_dependent" true
  let top := (sites.toArray.qsort (fun a b => a.2 > b.2)).toList.take 3
  return Json.mkObj [("found", false), ("trials", sp.trials), ("stuck", stuck),
    ("out_of_fuel", fuelOut), ("domain", dom), ("exhausted", exhausted),
    ("assumptions", Json.arr (assumed.map Json.str)),
    ("stuck_sites", Json.mkObj (top.map fun (k, n) => (k, Json.num n)))]

-- Mutants that drop a check (#338) ------------------------------------------

/-- A non-strict comparison's strict form, and a strict one's non-strict
form: the off-by-one of a bound. -/
def strictPred : IntPred → Option IntPred
  | .sle => some .slt | .sge => some .sgt | .ule => some .ult | .uge => some .ugt
  | _ => none

def nonStrictPred : IntPred → Option IntPred
  | .slt => some .sle | .sgt => some .sge | .ult => some .ule | .ugt => some .uge
  | _ => none

def mapPred (f : IntPred → Option IntPred) : Op → Option Op
  | .icmp p => (f p).map .icmp
  | .icmpPtr p => (f p).map .icmpPtr
  | _ => none

def opName : Op → String
  | .icmp p | .icmpPtr p => (toString (repr p)).replace "Veir.Data.LLVM.IntPred." ""
  | _ => "op"

/-- At most `n` of `xs`, spread evenly over it. -/
def spread (xs : List α) (n : Nat) : List α :=
  if xs.length ≤ n || n == 0 then xs
  else (List.range n).filterMap fun i => xs[i * xs.length / n]?

/-- Does a spec that held catch a missing check? Each mutant of the code
it calls (not the spec itself) that drops a guard or relaxes its bound
(at most `maxGuards`) gets the random search's trials: one whose run
violates the spec (undefined behaviour, or the spec returning 0) while
the code's own run on the same input holds kills it. -/
def mutateSpec (p : Prog) (globals : List GlobalInit) (sp : Spec) (maxGuards : Nat) : Json := Id.run do
  let fids := (callClosure p sp.func).filter (· != sp.func)
  let guards := guardMutants (mapPred strictPred) (mapPred nonStrictPred) opName p fids
  let mut killed : Array Json := #[]
  let mut survived : Array Json := #[]
  for m in spread guards maxGuards do
    let pm := m.apply p
    let mut g := mkStdGen sp.seed
    let mut hit : Option Nat := none
    for t in [0:sp.trials] do
      let (args, g') := genArgs sp.gens g sp.extra sp.strs
      g := g'
      match runOnce pm globals sp.func args (sp.seed + t) sp.fuel sp.init sp.spec with
      | (.ub _, s) =>
        if clean s then
          match runOnce p globals sp.func args (sp.seed + t) sp.fuel sp.init sp.spec with
          | (.holds, _) => hit := some t; break
          | _ => pure ()
      | _ => pure ()
    match hit with
    | some t => killed := killed.push (Json.mkObj [("mutant", m.desc), ("trial", t)])
    | none => survived := survived.push (Json.str m.desc)
  return Json.mkObj [("mutation", true), ("guards_total", guards.length),
    ("guards_tried", killed.size + survived.size), ("guards_killed", killed.size),
    ("guards_killed_by", Json.arr killed), ("guards_survived", Json.arr survived)]

partial def tyOfJson (j : Json) : Except String Ty := do
  match ← j.getObjValAs? String "k" with
  | "int" => return .int (← j.getObjValAs? Nat "w")
  | "ptr" => return .ptr
  | "agg" => return .agg (← (← j.getObjValAs? (Array Json) "fields").toList.mapM tyOfJson)
  | k => throw s!"unknown type {k}"

partial def ctyOfJson (j : Json) : Except String CTy := do
  match ← j.getObjValAs? String "k" with
  | "int" => return .int (← j.getObjValAs? Nat "b")
  | "str" => return .str
  | "null" => return .null
  | "zero" => return .zero (← j.getObjValAs? Nat "b")
  | "ptr" => return .ptr (← ctyOfJson (← j.getObjVal? "t"))
  | "ref" => return .ref (← ctyOfJson (← j.getObjVal? "t"))
  | "struct" =>
    let fs ← (← j.getObjValAs? (Array Json) "fields").toList.mapM fun f => do
      return ((← f.getObjValAs? Nat "off"), (← ctyOfJson (← f.getObjVal? "t")))
    return .struct (← j.getObjValAs? Nat "size") fs
  | k => throw s!"unknown C type {k}"

/-- Decode a generator; the shape mirrors the frontend's ABI. -/
def genOfJson (j : Json) : Except String Gen := do
  let name ← j.getObjValAs? String "name"
  match ← j.getObjValAs? String "k" with
  | "int" => return .int name (← j.getObjValAs? Nat "w")
  | "buf" => return .buf name (← j.getObjValAs? Nat "eb") (← j.getObjValAs? Nat "maxLen")
  | "len" => return .len name (← j.getObjValAs? Nat "w") (← j.getObjValAs? Nat "of")
  | "null" => return .null name
  | "obj" => return .obj name (← j.getObjValAs? Nat "eb") ((j.getObjValAs? Bool "random").toOption.getD false)
  | "zbuf" => return .zbuf name (← j.getObjValAs? Nat "eb") (← j.getObjValAs? Nat "maxLen")
  | "agg" => return .agg name (← tyOfJson (← j.getObjVal? "ty"))
  | "typed" => return .typed name (← ctyOfJson (← j.getObjVal? "ty"))
  | "fp" => return .fp name (← j.getObjValAs? Nat "w")
  | k => throw s!"unknown generator {k}"

def specOfJson (j : Json) : Except String Spec := do
  let gens ← (← j.getObjValAs? (Array Json) "gens").toList.mapM genOfJson
  let opt (k : String) (d : Nat) : Nat := (j.getObjValAs? Nat k).toOption.getD d
  return { func := ← j.getObjValAs? Nat "func", gens,
           trials := opt "trials" 2000, seed := opt "seed" 42, fuel := opt "fuel" 5000,
           engine := (j.getObjValAs? String "engine").toOption.getD "all",
           exhaustLen := opt "exhaustLen" 3, exhaustLimit := opt "exhaustLimit" 300000,
           extra := ((j.getObjValAs? (Array Int) "extra").toOption.getD #[]).toList,
           strs := ((j.getObjValAs? (Array String) "strs").toOption.getD #[]).toList.map
             fun s => s.toUTF8.toList.map (·.toNat),
           init := (j.getObjValAs? Nat "init").toOption,
           spec := (j.getObjValAs? Bool "spec").toOption.getD false }

/-- A 64-bit mix (SplitMix64's finaliser): nearby inputs spread over the
whole range, so consecutive draws of a trial pick differently. -/
def mix64 (x : Nat) : Nat :=
  let x := (x ^^^ (x >>> 30)) * 0xbf58476d1ce4e5b9 % 18446744073709551616
  let x := (x ^^^ (x >>> 27)) * 0x94d049bb133111eb % 18446744073709551616
  x ^^^ (x >>> 31)

/-- A trial's schedule: a pseudo-random choice per draw, seeded by the
trial. The draw's number orders the choices the trial made. -/
def pickOf (seed trial : Nat) : Nat → Nat → Nat := fun draw arity =>
  if arity == 0 then 0 else
  mix64 (seed * 1000003 + trial * 7919 + draw * 104729 + 0x9e3779b97f4a7c15) % arity

structure ConcSpec where
  /-- The function the main thread runs (`main`). -/
  func : FuncId
  /-- How many interleavings to try. -/
  trials : Nat := 200
  seed : Nat := 42
  /-- Scheduling steps per trial. -/
  fuel : Nat := 100000
  /-- Blocks a thread may run between two scheduling points (the frontend
  passes `-fuel`, #437): code after the last thread operation, such as a
  check loop after the joins, runs in one step. -/
  stepFuel : Nat := 100000
  /-- Which schedulers the trials use (#435): `mixed` alternates a uniform
  trial and a PCT one, `uniform` and `pct` use one only. -/
  policy : String := "mixed"
  /-- Search on after a data race (#430): a race no longer ends its trial,
  and the trials go on until one breaks an assertion (or another check),
  which is reported with the first race. -/
  afterRace : Bool := false
  /-- Search on past every failure (`-conc-each-failure`, #503): each
  distinct failure (its kind and the places its message names) is kept
  with the shortest schedule met for it, and all are reported, the first
  as the result and the others under `more`. Implies `afterRace`. -/
  eachFailure : Bool := false
  /-- Races accepted as known (`-conc-accept-race`, #488;
  `ConcState.acceptRace`). -/
  acceptRace : List String := []
  /-- Runs the exhaustive schedule search may take (#471): with the
  `exhaustive` policy its own budget; with `mixed` it runs first with a
  quarter of the trials, and the sampling trials follow when it did not
  finish. -/
  exhaustRuns : Nat := 100000

/-- Trial `t`'s scheduler. A uniform trial keeps its seed's draws (trial 0
is the same under every policy). A PCT trial gives each thread a random
priority and takes 0, 1 or 2 change points in turn (bug depth 1 to 3)
among the `len` steps the longest trial so far took. -/
def policyOf (sp : ConcSpec) (t len : Nat) : LeanHunter.LLVMConc.Policy × Nat :=
  let pctTrial := match sp.policy with
    | "uniform" => false
    | "pct" => true
    | _ => t % 2 == 1
  if !pctTrial then (.uniform (pickOf sp.seed t), 0) else
  let k := if sp.policy == "pct" then t else t / 2
  let d := k % 3
  let h (x : Nat) := mix64 (sp.seed * 1000003 + t * 7919 + x * 104729 + 0x632be59bd9b4e019)
  -- Distinct starting priorities above every demoted one (at most d).
  let base (i : Nat) := (h (1000 + i) % 1048576) * 4096 + i % 4096 + d + 1
  let changes := ((List.range d).map fun j => h j % (max len 1)).mergeSort (· ≤ ·)
  (.pct base changes, d + 1)

/-! ## Linearizability (#472)

With the marker `lht_serial_result(x)` a model names the values its
threads return or observe (main, after the joins, the state it reads).
Every concurrent run that ends must give an outcome that some
one-at-a-time order of the threads gives too. -/

/-- A run's outcome: each thread's marked values, in thread order. -/
def serialOutcome (s : HState Val) : String :=
  let n := s.conc.serial.foldl (fun m (i, _) => max m (i + 1)) 0
  "; ".intercalate ((List.range n).filterMap fun i =>
    match s.conc.serial.filter (·.1 == i) with
    | #[] => none
    | vs => some s!"t{i}=[{", ".intercalate (vs.toList.map (·.2))}]")

/-- Every order of `xs`. -/
def permutations : List Nat → List (List Nat)
  | [] => [[]]
  | x :: xs => (permutations xs).flatMap fun p =>
    (List.range (p.length + 1)).map fun k => p.take k ++ [x] ++ p.drop k

/-- The most threads the serial orders are enumerated for (6! = 720). -/
def serialMaxThreads : Nat := 6

/-- The outcomes of the threads run one at a time in every order, when
the model marks values and starts at most `serialMaxThreads` threads; or
why there is no oracle. Orders whose run does not end are left out. -/
def serialSet (p : Prog) (heap : Heap Val) (sp : ConcSpec) : Except String (Array String) := Id.run do
  let h := havocOf sp.seed p.havocWidths
  let run (order : List Nat) :=
    LeanHunter.LLVMConc.runConc p h (.serial order) sp.func [] sp.stepFuel sp.fuel heap sp.afterRace (acceptRace := sp.acceptRace)
  let (_, s0) := run []
  if s0.conc.serial.isEmpty then return .error "no lht_serial_result marker ran"
  let n := s0.conc.sched.foldl (fun m e => max m e.1) 0
  if n > serialMaxThreads then
    return .error s!"{n} threads: more than {serialMaxThreads} to order"
  let mut outs : Array String := #[]
  for order in permutations ((List.range n).map (· + 1)) do
    let (r, s) := run order
    if let .ok _ := r then
      let o := serialOutcome s
      if !outs.contains o then outs := outs.push o
  if outs.isEmpty then return .error "no serial order ran to its end"
  return .ok outs

/-- Where a run that matches no serial order says so. -/
def serialMsg (serial : Array String) (s : HState Val) : String :=
  s!"outcome {serialOutcome s} matches no serial order ({" | ".intercalate serial.toList})"

/-- A schedule the concurrent search reports, as the frontend reads it. -/
def concHit (t seed : Nat) (policyName tag : String) (s : HState Val) (assumed : Array String) : Json :=
  Json.mkObj [("found", true), ("engine", "conc"), ("trial", t), ("seed", seed),
    ("policy", Json.str policyName),
    ("model_output", Json.mkObj [("res", "panic"), ("panic", tag)]),
    ("panic_at", (s.panicAt.map Json.str).getD Json.null),
    ("schedule", Json.arr (s.conc.sched.map fun (i, name, _, _) =>
      Json.mkObj [("thread", Json.num i), ("op", Json.str name)])),
    ("assumptions", Json.arr (assumed.map Json.str))]

/-- A failure's identity for `eachFailure` (#503): its kind and the
places its message names (each `(...)`, sorted, so a race is the same
whichever thread's access came first). -/
def failKey (j : Json) : String :=
  let tag := ((j.getObjVal? "model_output").toOption.bind (fun m => (m.getObjValAs? String "panic").toOption)).getD ""
  let msg := (j.getObjValAs? String "panic_at").toOption.getD ""
  let places := ((msg.splitOn "(").drop 1).map fun x => (x.splitOn ")").headD ""
  tag ++ "|" ++ "|".intercalate (places.toArray.qsort (· < ·)).toList

/-- Keep failure `j` (its schedule `n` steps long, `clean` when it took no
under-approximation) in `all`: a new one is added (up to 32), a known one
replaced by a shorter or cleaner schedule. -/
def addFail (all : Array (String × Json × Nat × Bool)) (j : Json) (n : Nat) (clean : Bool) :
    Array (String × Json × Nat × Bool) :=
  let k := failKey j
  match all.findIdx? (·.1 == k) with
  | some i =>
    let (_, _, m, c) := all[i]!
    if (clean && !c) || (clean == c && n < m) then all.set! i (k, j, n, clean) else all
  | none => if all.size < 32 then all.push (k, j, n, clean) else all

/-- What the exhaustive schedule search found (#471). -/
structure Exhaust where
  /-- The shortest failing schedule it met (fewest steps), preferring one
  that took no under-approximation, and that schedule's length. -/
  hit : Option (Json × Nat × Bool) := none
  /-- With `afterRace`, the shortest data race met, cut to its step: the
  run went on past it, so `hit` holds its consequence. -/
  race : Option (Json × Nat × Bool) := none
  /-- Every schedule was explored: no draw left, no run stuck, out of fuel
  or reading a havoc value. -/
  complete : Bool := false
  runs : Nat := 0
  states : Nat := 0
  /-- Runs that ended with `main` returned and a thread still blocked: the
  process exit ends it, so it is no failure in C; counted only. -/
  blockedAtExit : Nat := 0
  /-- Why it is not a certificate, when it finished but is not one. -/
  caveat : Option String := none
  /-- The first havoc site a run read (#500): the frontend says what it
  stands for. -/
  havocSite : Option Nat := none
  /-- With `eachFailure`, every distinct failure met (#503). -/
  all : Array (String × Json × Nat × Bool) := #[]

/-- Explore every schedule of `main` (#471), depth first by re-running the
program on a prefix of choices: draw `i` of a run takes `pre[i]`, and the
next prefix is the last draw that has a choice left, advanced. A run stops
at a state an earlier run reached (`stateHash`), so interleavings of
independent steps that meet again are explored once. Stops after `limit`
runs. Races and other failures are kept, not returned at once, so the
reported schedule is the shortest the search met; with `firstHit` it stops
at the first failure that took no under-approximation instead. -/
def concExhaust (p : Prog) (heap : Heap Val) (sp : ConcSpec) (limit : Nat)
    (firstHit : Bool := false) (serial : Array String := #[]) : Exhaust := Id.run do
  let h := havocOf sp.seed p.havocWidths
  let mut seen : Std.HashSet UInt64 := {}
  let mut pre : Array Nat := #[]
  let mut e : Exhaust := {}
  let mut caveat : Option String := none
  let mut more := true
  while more && e.runs < limit do
    let (r, s) := LeanHunter.LLVMConc.runConc p h (.enumerate pre) sp.func [] sp.stepFuel sp.fuel heap sp.afterRace seen sp.acceptRace
    seen := s.conc.seen
    e := { e with runs := e.runs + 1 }
    if s.counts.any (· > 0) then
      caveat := caveat <|> some "a run read a havoc value (one draw of it was explored)"
      if e.havocSite.isNone then
        e := { e with havocSite := (List.range s.counts.size).find? (fun i => s.counts[i]! > 0) }
    -- A run that ends with an outcome no serial order gives (#472).
    let nonSerial := match r with
      | .ok _ => !s.conc.pruned && !serial.isEmpty && !serial.contains (serialOutcome s)
      | _ => false
    let s := if nonSerial then { s with panicAt := some (serialMsg serial s) } else s
    let tag : Option String := if nonSerial then some "not_linearizable" else match r with
      | .panic .dataRace => some "data_race"
      -- Every thread blocked with `main` still running is a hang of the
      -- real program, a failure like any other (#498).
      | .panic .goroutineLeak => none
      | .panic .modelStuck => none
      | .panic k => some k.tag
      | _ => none
    match r with
    | .panic .goroutineLeak => e := { e with blockedAtExit := e.blockedAtExit + 1 }
    | .panic .modelStuck => caveat := caveat <|> some "a run got stuck"
    | .outOfFuel => caveat := caveat <|> some "a run ran out of fuel"
    | _ => pure ()
    -- With afterRace a race does not end its run: kept as a race hit, cut
    -- to its step.
    let raceHit : Option (Json × Nat) := match s.conc.race with
      | some (msg, n) =>
        let s' := { s with panicAt := some msg, conc.sched := s.conc.sched.extract 0 n }
        some (concHit e.runs sp.seed "exhaustive" "data_race" s' s.assumed, n)
      | none => none
    let better (old : Option (Json × Nat × Bool)) (n : Nat) (clean : Bool) : Bool :=
      match old with
      | none => true
      | some (_, m, c) => (clean && !c) || (clean == c && n < m)
    let clean := s.assumed.isEmpty
    if let some t := tag then
      let j := concHit e.runs sp.seed "exhaustive" t s s.assumed
      if better e.hit s.conc.sched.size clean then
        e := { e with hit := some (j, s.conc.sched.size, clean) }
      if sp.eachFailure then e := { e with all := addFail e.all j s.conc.sched.size clean }
    if let some (j, n) := raceHit then
      if better e.race n clean then e := { e with race := some (j, n, clean) }
      if sp.eachFailure then e := { e with all := addFail e.all j n clean }
    -- Before the sampling trials, the first failure that took no
    -- under-approximation is enough.
    if firstHit && !sp.eachFailure && (e.hit.any (·.2.2)) then
      return { e with states := seen.size, caveat := some "stopped at the first failure" }
    -- The next prefix: advance the last draw with a choice left.
    let ar := s.conc.arity
    let cs := (List.range ar.size).map fun i => pre[i]?.getD 0
    match ((List.range ar.size).reverse.find? fun k => cs[k]! + 1 < ar[k]!) with
    | some k => pre := (cs.take k ++ [cs[k]! + 1]).toArray
    | none => more := false
  return { e with complete := !more && caveat.isNone, states := seen.size, caveat }

/-- Search the schedules of a C program for a data race. Each trial is an
interleaving drawn by its scheduler (`policyOf`), seeded by the trial's
number; a race ends its trial and is reported with the schedule that led
to it. With `afterRace` a race is recorded and the trial goes on: the
search stops at the first other failure, which carries the first race
under `race`, or reports the race alone once the trials are done (#430). -/
def concSearch (p : Prog) (globals : List GlobalInit) (sp : ConcSpec) : Json := Id.run do
  let heap0 := match initGlobals globals with
    | some (m, gptrs) => #[.unit, .mem m] ++ gptrs
    | none => #[]
  -- The serial outcomes, when the model marks values (#472).
  let serialRes := serialSet p heap0 sp
  let serial := match serialRes with | .ok o => o | .error _ => #[]
  let serialInfo : List (String × Json) := match serialRes with
    | .ok o => [("serial", Json.arr (o.map Json.str))]
    | .error e => if e.startsWith "no lht_serial_result" then [] else [("serial_off", Json.str e)]
  let withSerial (j : Json) : Json := serialInfo.foldl (fun j (k, v) => j.setObjVal! k v) j
  -- The exhaustive search first (#471): with `exhaustive` alone, with
  -- `mixed` on a quarter of the trials' budget before them.
  let exhaust : Option Exhaust :=
    match sp.policy with
    | "exhaustive" => some (concExhaust p heap0 sp sp.exhaustRuns (serial := serial))
    | "mixed" => some (concExhaust p heap0 sp (max 1 (sp.trials / 4)) (firstHit := true) (serial := serial))
    | _ => none
  let exhaustInfo : List (String × Json) := match exhaust with
    | some e => [("exhaust", Json.mkObj [("runs", Json.num e.runs), ("states", Json.num e.states),
        ("complete", Json.bool e.complete), ("caveat", (e.caveat.map Json.str).getD Json.null),
        ("havoc_site", (e.havocSite.map fun (n : Nat) => toJson n).getD Json.null)])]
    | none => []
  let withExhaust (j : Json) : Json := withSerial (exhaustInfo.foldl (fun j (k, v) => j.setObjVal! k v) j)
  -- With `eachFailure` (#503): the distinct failures, the first as the
  -- result (a failure other than a race, on a clean schedule first,
  -- carrying the first race), the others under `more`.
  let eachOut (all : Array (String × Json × Nat × Bool)) (runs : Nat) : Option Json :=
    let isRace := fun (x : String × Json × Nat × Bool) => x.1.startsWith "data_race|"
    let pick := (all.find? fun x => !isRace x && x.2.2.2) <|> (all.find? fun x => !isRace x) <|> all[0]?
    match pick with
    | none => none
    | some (k, j, _, c) =>
      let race := if k.startsWith "data_race|" then none else all.find? isRace
      let j := match race with
        | some (_, r, _, _) => j.setObjVal! "race" r
        | none => j
      let rk := (race.map (·.1)).getD ""
      let more := (all.filter fun x => x.1 != k && x.1 != rk).map (·.2.1)
      let j := (j.setObjVal! "more" (Json.arr more)).setObjVal! "trials" (Json.num runs)
      some (withExhaust (if c then j else j.setObjVal! "havoc_dependent" true))
  let mut all : Array (String × Json × Nat × Bool) := #[]
  let mut firstRace : Option Json := none
  if let some e := exhaust then
    if sp.eachFailure then
      if e.complete || sp.policy == "exhaustive" then
        if let some j := eachOut e.all e.runs then return j
      all := e.all
    else
      -- The consequence of a race with `afterRace`, carrying the race; else
      -- the race alone.
      let res := match e.hit, e.race with
        | some (j, _, c), some (r, _, _) => some (j.setObjVal! "race" r, c)
        | some (j, _, c), none => some (j, c)
        | none, some (r, _, c) => some (r.setObjVal! "trials" (Json.num e.runs), c)
        | none, none => none
      -- A race alone from an exhaustive pass that did not finish (`mixed`,
      -- with `afterRace`): the sampling trials still look for what follows
      -- it, carrying it (#503); before, the search ended there.
      if e.hit.isNone && e.race.isSome && sp.afterRace && !e.complete && sp.policy == "mixed" then
        firstRace := e.race.map (·.1)
      else if let some (j, clean) := res then
        let j := withExhaust j
        return if clean then j else j.setObjVal! "havoc_dependent" true
    if e.complete || sp.policy == "exhaustive" then
      return Json.mkObj (([("found", Json.bool false), ("trials", Json.num e.runs),
        ("policy", Json.str "exhaustive"), ("distinct", Json.num 0),
        ("thread_steps", Json.arr #[]),
        ("blocked_at_exit", Json.num e.blockedAtExit), ("stuck", Json.num 0),
        ("out_of_fuel", Json.num 0), ("assumptions", Json.arr #[]),
        ("stuck_sites", Json.mkObj []), ("fuel_sites", Json.mkObj [])] : List (String × Json)) ++ exhaustInfo ++ serialInfo)
  let mut found : Option Json := none
  let mut blockedAtExit := 0
  let mut stuck := 0
  let mut fuelOut := 0
  let mut sites : List (String × Nat) := []
  let mut fuelSites : List (String × Nat) := []
  let mut assumed : Array String := #[]
  -- What the trials covered: the longest run (PCT's change points fall
  -- within it), the distinct schedules, each thread's most steps.
  let mut longest := 0
  let mut seen : Std.HashSet UInt64 := {}
  let mut depth : Array Nat := #[]
  let heap := match initGlobals globals with
    | some (m, gptrs) => #[.unit, .mem m] ++ gptrs
    | none => #[]
  for t in [0:sp.trials] do
    let h := havocOf (sp.seed + t) p.havocWidths
    let (pol, bugDepth) := policyOf sp t longest
    let (r, s) := LeanHunter.LLVMConc.runConc p h pol sp.func [] sp.stepFuel sp.fuel heap sp.afterRace (acceptRace := sp.acceptRace)
    longest := max longest s.conc.sched.size
    seen := seen.insert (s.conc.sched.foldl (fun a e => mixHash a (hash e.1)) 7)
    let mut per : Array Nat := #[]
    for e in s.conc.sched do
      while per.size ≤ e.1 do per := per.push 0
      per := per.modify e.1 (· + 1)
    for i in [0:per.size] do
      if depth.size ≤ i then depth := depth.push 0
      depth := depth.set! i (max depth[i]! per[i]!)
    let policyName := if bugDepth == 0 then "uniform" else s!"pct depth {bugDepth}"
    for a in s.assumed do
      if !assumed.contains a && assumed.size < 32 then assumed := assumed.push a
    let hit (tag : String) : Json :=
      Json.mkObj [("found", true), ("engine", "conc"), ("trial", t), ("seed", sp.seed),
        ("policy", Json.str policyName),
        ("model_output", Json.mkObj [("res", "panic"), ("panic", tag)]),
        ("panic_at", (s.panicAt.map Json.str).getD Json.null),
        ("schedule", Json.arr (s.conc.sched.map fun (i, name, _, _) =>
          Json.mkObj [("thread", Json.num i), ("op", Json.str name)])),
        ("assumptions", Json.arr (assumed.map Json.str))]
    -- The race of an `afterRace` trial, with the schedule up to its step
    -- (a race on a schedule that took no under-approximation first).
    if let some (e, n) := s.conc.race then
      if firstRace.isNone || (s.assumed.isEmpty && (firstRace.bind (·.getObjVal? "assumptions" |>.toOption)) != some (Json.arr #[])) then
        let j := Json.mkObj [("found", true), ("engine", "conc"), ("trial", t), ("seed", sp.seed),
          ("policy", Json.str policyName),
          ("model_output", Json.mkObj [("res", "panic"), ("panic", "data_race")]),
          ("panic_at", Json.str e),
          ("schedule", Json.arr ((s.conc.sched.extract 0 n).map fun (i, name, _, _) =>
            Json.mkObj [("thread", Json.num i), ("op", Json.str name)])),
          ("assumptions", Json.arr (s.assumed.map Json.str))]
        firstRace := some j
      if sp.eachFailure then
        let j := Json.mkObj [("found", true), ("engine", "conc"), ("trial", t), ("seed", sp.seed),
          ("policy", Json.str policyName),
          ("model_output", Json.mkObj [("res", "panic"), ("panic", "data_race")]),
          ("panic_at", Json.str e),
          ("schedule", Json.arr ((s.conc.sched.extract 0 n).map fun (i, name, _, _) =>
            Json.mkObj [("thread", Json.num i), ("op", Json.str name)])),
          ("assumptions", Json.arr (s.assumed.map Json.str))]
        all := addFail all j n s.assumed.isEmpty
    let withRace (j : Json) : Json := withExhaust (match firstRace with
      | some r => j.setObjVal! "race" r
      | none => j)
    match r with
    | .panic .dataRace =>
      -- A race on a schedule that took no under-approximation is the
      -- model's own; one that did is reported only if no other turned up.
      if s.assumed.isEmpty then return withExhaust (hit "data_race")
      if found.isNone then found := some (hit "data_race")
    | .panic .goroutineLeak => blockedAtExit := blockedAtExit + 1
    | .panic .modelStuck =>
      stuck := stuck + 1
      let site := (s.stuck.getD (s.panicAt.getD "a thread step")).take 120 |>.toString
      sites := match sites.lookup site with
        | some n => sites.map fun (k, c) => if k == site then (k, n + 1) else (k, c)
        | none => if sites.length < 20 then (site, 1) :: sites else sites
    | .panic k =>
      -- Any other panic on a schedule (an abort or failed assertion after
      -- the joins, a memory error) is the program's on that interleaving:
      -- an atomicity violation that no data race shows, as when each
      -- access to a device register is atomic behind a bus lock but a
      -- read-modify-write of it is not (#427). A deadlock (every thread
      -- blocked, `main` among them) is one too (#498).
      if sp.eachFailure then
        all := addFail all (hit k.tag) s.conc.sched.size s.assumed.isEmpty
      else
        if s.assumed.isEmpty then return withRace (hit k.tag)
        if found.isNone then found := some (hit k.tag)
    | .outOfFuel =>
      fuelOut := fuelOut + 1
      -- Where it ran out: a thread's step (stepGor names it), else the
      -- run's scheduling steps.
      let site := (s.stuck.getD s!"the run's {sp.fuel} scheduling steps").take 120 |>.toString
      fuelSites := match fuelSites.lookup site with
        | some n => fuelSites.map fun (k, c) => if k == site then (k, n + 1) else (k, c)
        | none => if fuelSites.length < 20 then (site, 1) :: fuelSites else fuelSites
    | .ok _ =>
      -- A run that ends with an outcome no serial order gives (#472).
      if !serial.isEmpty && !serial.contains (serialOutcome s) then
        let j := withSerial (concHit t sp.seed policyName "not_linearizable"
          { s with panicAt := some (serialMsg serial s) } s.assumed)
        if sp.eachFailure then
          all := addFail all j s.conc.sched.size s.assumed.isEmpty
        else
          if s.assumed.isEmpty then return withRace j
          if found.isNone then found := some j
  if sp.eachFailure then
    if let some j := eachOut all sp.trials then return j
  if let some j := found then
    let j := match firstRace with
      | some r => j.setObjVal! "race" r
      | none => j
    return withExhaust (j.setObjVal! "havoc_dependent" true)
  -- Races but no other failure: the first race, as without `afterRace`.
  if let some r := firstRace then
    let r := withExhaust (r.setObjVal! "trials" (Json.num sp.trials))
    let assumedRace := (r.getObjVal? "assumptions" |>.toOption) != some (Json.arr #[])
    return if assumedRace then r.setObjVal! "havoc_dependent" true else r
  let top := (sites.toArray.qsort (fun a b => a.2 > b.2)).toList.take 3
  let topFuel := (fuelSites.toArray.qsort (fun a b => a.2 > b.2)).toList.take 3
  return Json.mkObj (([("found", Json.bool false), ("trials", Json.num sp.trials),
    ("policy", Json.str sp.policy), ("distinct", Json.num seen.size),
    ("thread_steps", Json.arr (depth.map fun (n : Nat) => toJson n)),
    ("blocked_at_exit", Json.num blockedAtExit), ("stuck", Json.num stuck),
    ("out_of_fuel", Json.num fuelOut), ("assumptions", Json.arr (assumed.map Json.str)),
    ("stuck_sites", Json.mkObj (top.map fun (k, n) => (k, Json.num n))),
    ("fuel_sites", Json.mkObj (topFuel.map fun (k, n) => (k, Json.num n)))] : List (String × Json)) ++ exhaustInfo ++ serialInfo)

/-- The concurrent search's spec from the JSON the frontend writes. -/
def concSpecOfJson (j : Json) : Except String ConcSpec := do
  let func ← j.getObjValAs? Nat "func"
  let opt (k : String) (d : Nat) : Nat := (j.getObjValAs? Nat k).toOption.getD d
  return { func := func, trials := opt "trials" 200, seed := opt "seed" 42,
           fuel := opt "fuel" 100000, stepFuel := opt "stepFuel" 100000,
           policy := (j.getObjValAs? String "policy").toOption.getD "mixed",
           afterRace := (j.getObjValAs? Bool "afterRace").toOption.getD false ||
             (j.getObjValAs? Bool "eachFailure").toOption.getD false,
           eachFailure := (j.getObjValAs? Bool "eachFailure").toOption.getD false,
           acceptRace := (j.getObjValAs? (List String) "acceptRace").toOption.getD [],
           exhaustRuns := opt "exhaustRuns" 100000 }

/-- The driver: `leanhunter-llvm-search <spec.json>` with the spec naming a
model of the registry. -/
def driverMain (registry : List (String × Prog × List GlobalInit)) (args : List String) : IO UInt32 := do
  let [path] := args | IO.eprintln "usage: leanhunter-llvm-search <spec.json>"; return 2
  let j ← IO.ofExcept (Json.parse (← IO.FS.readFile path))
  let model ← IO.ofExcept (j.getObjValAs? String "model")
  let some (p, globals) := registry.lookup model | IO.eprintln s!"no model {model}"; return 2
  if (j.getObjValAs? Bool "conc").toOption.getD false then
    let sp ← IO.ofExcept (concSpecOfJson j)
    IO.println (concSearch p globals sp).compress
    return 0
  let sp ← IO.ofExcept (specOfJson j)
  if (j.getObjValAs? Bool "mutate").toOption.getD false then
    let n := (j.getObjValAs? Nat "maxGuards").toOption.getD 8
    IO.println (mutateSpec p globals sp n).compress
    return 0
  IO.println (search p globals sp).compress
  return 0

end LeanHunter.LLVM.Search
