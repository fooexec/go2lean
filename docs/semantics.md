# Go semantics in countersign

What part of Go the `gossa` frontend and the `GoSSA` Lean dialect model,
and how faithfully. The layout follows how lean-mlir documents a dialect:
the value domain first, then which operations touch state, how failure is
represented, and the operations by group, each with its status. Section 9
maps lean-mlir's concepts to countersign's.

Snapshot of countersign `7f9e10b` (2026-10-20). `docs/design.md` §4.3–4.3b
gives the design, [history.md](history.md) §9b–9c the history of each change.

## Status legend

| status | meaning | effect on results |
|---|---|---|
| **exact** | the model computes what Go computes | counterexamples and certificates are sound for it |
| **havoc** | the result is an unconstrained value of the right type, drawn by the engines (over-approximation) | can produce counterexamples Go does not have; the replay stage (`go test`) rejects them as spurious |
| **assumption** | the model fixes one behaviour among Go's possible ones and records it in the run (`assume`; under-approximation) | can hide a bug; a spec verdict that read an assumed value is not counted as decided, and an exhaustive pass through one is `exhausted_assuming` with the list |
| **stuck** | the model has no value to give (`modelStuck`); the trial is moot | lowers coverage, never produces a wrong verdict |
| **rejected** | the function is not modelled (listed in the model report with the reason) | no properties for it; callers see an unmodelled call (havoc) |

## 1. Value domain

A Go value is one `GoSSA.Val`; the model computes on these, never on Go
memory images.

| Go type | `Val` | status |
|---|---|---|
| `int`, `int8`…`int64`, `uint`…`uint64`, `uintptr`, `byte`, `rune` | `.int w (BitVec w)` | exact (bit-precise, every width) |
| `bool` | `.bool` | exact |
| `string` | `.str ref off len`: a window on an immutable byte array in the heap | exact |
| `error` | `.err nonNil` | nil-ness exact; the message is not modelled; two non-nil errors compare equal (havoc-like) |
| pointer | `.ptr ref path` (heap object + field/element path; `ref 0` is nil) | exact |
| struct | `.structv fields` | exact |
| array `[N]T` | `.arr elems` (a value; `N > 64` is opaque in the ABI) | exact |
| slice | `.slice ref off len cap` over a heap `.arr` | exact |
| slice of an array inside another object (`d.mem[2:]` for a field `mem [8]byte`) | `.slice` over a `.view ref path` heap object: loads and stores through it go to the array at `path` in object `ref` (`normPtr`), and `copy` and `append` within the capacity write there (`objAt`, `setObj`), so the slice aliases the field as in Go. Was stuck (`cespare/xxhash`'s `Digest.Write`, evaluation 7's k009 and k042). Checked by `countersign_fieldslice.go` | exact |
| a heap array of more than 256 elements (`make([]T, n)` and `append` up to 2^20; `new([N]T)` up to 16384, the longest array type whose zero value the model writes out) | `.arrA elems`, an `Array` the interpreter updates in place (#71): a `List` costs O(i) per element read or write, so a loop over a large slice was quadratic. Stores and allocations own the heap (`denoteH`, the same results as `denote` by `denoteH_spec`) | exact |
| map | `.boxed 1 p`, `p` → heap `.arr` of `(key, value)` in insertion order; nil is `.opaqueNil` | exact for maps the program built or the generator made; see §5 |
| interface (incl. `any`) | `.boxed tag v` (`tag` = hash of the dynamic type's name), nil is `.opaqueNil` | exact for values the program boxed or the generator made; `.unit` (unknown) for others. The exhaustive engine puts nil and up to 8 values of each dynamic type in an input interface, drawn from lists of at most one element and the first 8 pool strings |
| func | `.boxed 0 (tuple [fid, captured…])`, nil `.opaqueNil` | exact for functions and closures of the program |
| tuple (multiple results) | `.tuple vs` | exact |
| `float64`, `float32` | `.int 64 bits`, `.int 32 bits`: the IEEE 754 encoding (#148); a float64 decoded from JSON may also be the decimal bytes `json.Marshal` writes for it | exact (§4.9); a float the model does not know (an opaque input, an unknown JSON number) makes what it reaches havoc |
| `complex64/128` | `.structv [re, im]`, each part a float's bits (32-bit parts for `complex64`, #207) | exact (below); a complex number the search would have to generate (an input) is unknown, and what it reaches havoc |
| `chan T` | `.ptr r []` to a heap object `.structv [cap, .arr buffer, .bool closed, zero]`; nil is `.ptr 0 []` or `.opaqueNil` | exact (§6) |
| `unsafe.Pointer` | opaque | havoc |
| `unsafe.String(unsafe.SliceData(b), len(b))`, `unsafe.Slice(unsafe.StringData(s), len(s))` (zero-copy views, prometheus' `yoloString`) | `string(b)`, `[]byte(s)` | exact: package `unsafe` forbids writing the bytes while the view is in use (#87) |
| `*(*string)(unsafe.Pointer(&b))`, `*(*[]byte)(unsafe.Pointer(&s))`, and casts to and from a string or slice header (`reflect.StringHeader`, `reflect.SliceHeader`, or a package's own struct of a data word and one or two ints: tidwall/gjson's and sjson's `stringHeader`, `sliceHeader`) | a view of the same bytes (the model's strings and byte slices share one representation); a header is an object whose data field holds the string or slice, with its length and capacity | exact for a valid program (as above); other casts through `unsafe.Pointer`: havoc |

Integers are bitvectors of the Go width, not mathematical integers: the
`int` of a 64-bit target is 64 bits, overflow wraps.

## 2. Effects

As lean-mlir splits ops into pure and impure (`EffectKind`), countersign's
dialect has `denotePure : Op → List Val → Res Val` for ops that only read
their operands and `denote : Oracle → Heap → Op → List Val → Res (Val ×
Heap)` for those that read or write the heap (allocation, loads, stores,
strings, maps, slices). The heap is threaded by the interpreter (memory
SSA, lean-mlir's "pure form" of memory ops); objects are never freed
(Go's GC makes that sound).

## 3. Failure

Go has no undefined behaviour in the fragment modelled; where lean-mlir
yields UB or poison, Go panics. A run ends in one of:

| outcome | Go | kinds |
|---|---|---|
| `ok v` | returned | — |
| `panic k` | runtime panic or `panic(...)` | `index_out_of_range`, `slice_bounds`, `nil_dereference`, `divide_by_zero`, `negative_shift`, `make_slice_len`, `type_assertion`, `nil_map_write`, `explicit` (a `panic` call), `closed_channel` (send on or close of a closed channel, close of nil), `sync_fatal` (unlock of an unlocked mutex: a fatal error in Go), `deadlock`, `goroutine_leak`, `data_race` (§6), `other` |
| `panic modelStuck` | — | the model cannot continue (stuck); not a Go panic, never reported as one |
| `outOfFuel` | — | the step budget ran out (loops, recursion), a slice would exceed the model's size bound (`sliceBound`, 2^20 elements), or a run would start more than 128 goroutines (`goroutineBound`); moot |

A panic ends the run, unless it happens in a function whose `defer` recovers (#181). That is a function that defers a function (a closure, or one of the program's) calling `recover()` itself. In such a function, the panic of a call it makes (a callee's panic, a nil func value) or its own `panic(...)` goes to a recovery block. The block runs the deferred calls whose `defer` statement ran. If one of them calls `recover()`, it gets the panic's value (#209: `panic(v)` stores `v`; a runtime error gives a value of no type the program names, so asserting it to one of the program's types fails, as on Go's `runtime.Error`; a value of an unmodelled call asserted to `runtime.Error` with comma-ok is not one, since only the runtime's errors are), and the function returns its named results as they are then; otherwise the panic goes on. The interpreter's `catch` term carries the call's recovery block. A panic of the function's own operations (an index out of range in its body) goes there too (#209): the function's `catchIn` blocks run their instructions one at a time and, on a panic, go on at the recovery block in the environment of the failing instruction; the recovery path and the deferred calls of a normal return are not in `catchIn`, so a panic there goes on, as in Go. In the concurrent machine, a frame a `catch` call pushed carries it, and a panic above it unwinds to it. Not recovered yet: a panic of a frame's own operations in the concurrent machine, and a panic in a synchronisation operation. `recover()` is nil everywhere else: at a normal return and outside deferred functions (#46).

**Loops that never end (#86).** The engines rerun up to 20 of a
property's out-of-fuel runs in a copy of the sequential interpreter
(`Countersign/Hang.lean`) that watches the state at each back edge: the
block, the environment, the heap and the havoc counters. A run that
comes back to a state it was in loops forever on that input, since the
run from there is deterministic. Brent's cycle detection keeps one saved
state per call, so a back edge costs one comparison. The hunt summary
counts these runs and names the loop (`@Words#1`). A run that had taken
an under-approximation by then is marked `(under assumptions)`, since
the loop may be the model's.

Every function with a loop of its own also gets a `no_hang` property. A
run that comes back to a state violates it: the input and the loop
(`panic_at`) become a counterexample. The replay runs the call once
under a 2s watchdog. The finding is confirmed if the call does not
return, and spurious if it does (`returned_in_real_run`). A domain the
exhaustive engine covers with no run out of fuel is a certificate that
every input in it ends.

Some hangs are not caught:
- **Changing state.** A loop that changes a counter it never reads
  never repeats its state.
- **Long cycles.** A cycle longer than about half the fuel closes too
  late.

A concurrent run draws a schedule choice at every step. Its state is
therefore compared without the schedule's counter, and without the race
detector's clocks, which only grow: the goroutines' frames, the heap and
the other havoc counters. A state that comes back means the choices made
in between can be made again forever. It is reported as a livelock
(`@Relay#3 (livelock: 2 goroutines cycle)`) only if three things hold:
- **the schedule is fair:** every goroutine that could move during the
  cycle moved in it;
- **the call has not returned;**
- **the cycle spans scheduling points:** a goroutine spinning inside one
  step (no channel, lock or other scheduling point) ends out of fuel in
  that step and is not checked.

A spin-wait for another goroutine (`for !ready {}` under a lock) under a
schedule that never runs that goroutine is unfair and is not reported.

The hunt summary also says how many out-of-fuel runs ran out inside one
goroutine step, and where the most common such step started. A step is
a goroutine's code between two scheduling points. Example:
`100 of them inside one goroutine step (most from
@SeqConcOOOCompactionHead#8)`. Such a run either spins without
synchronising or does more sequential work than the fuel allows, such as
an expensive setup.

`examples/hang` holds two such bugs, a scan that stops advancing on a
tab and a chain of links with a cycle. Both are found and confirmed in
Go. It also holds a long loop that does end, which gives no
counterexample. Two concurrent cases are there too. `Relay` is two
goroutines passing a value back and forth while the caller waits, and is
reported as a livelock. `Handoff` is a spin-wait that only loops under an
unfair schedule; checked under a schedule that always runs the first
goroutine that can move, it is not reported.

## 4. Operations by group

### 4.1 Integers and booleans

| Go | model | status |
|---|---|---|
| `+ - * & \| ^ &^` | `add sub mul and or xor andNot` | exact, wrapping |
| `/ %` | `sdiv udiv srem urem` | exact; zero divisor panics; `MinInt / -1` wraps |
| `<< >>` | `shl shr` (signed/unsigned count) | exact; count ≥ width gives 0 or the sign fill; negative signed count panics |
| `== != < <= > >=` | `eq ne slt sle … ult ule …` | exact (signedness from the type) |
| unary `- ^ !` | `neg bnot not` | exact |
| integer conversions | `conv w signExtend` | exact |
| slice to array, `[N]T(s)` (a `(*[N]T)(s)` only loaded through) | the slice's first `N` elements read one by one into a fresh array (`indexAddr`, `loadPath`, `mkArr`), after indexing element `N-1`, so a slice shorter than `N` panics before any read, as in Go; `N` up to 64 | exact: the pointer is only loaded, so the copy is not observable (net/netip's `AddrFromSlice`, which the UDP model's address strings go through). A `(*[N]T)(s)` stored through or passed on aliases the slice and is not supported. Checked by `countersign_slicetoarray.go` |
| constants | `const` (mined into the engines' value pools) | exact |

### 4.2 Strings

| Go | model | status |
|---|---|---|
| literal, `len(s)`, `s[i]`, `s[lo:hi]`, `s + t`, `s == t`, `s != t`, `s < t` (and `<=`, `>`, `>=`: byte-wise) | `strConst strLen strIndex strSlice strConcat eq ne ult ule ugt uge` | exact (bounds panics as Go) |
| `for i, r := range s` | `strNext` (UTF-8 decoding, invalid bytes → U+FFFD) | exact |
| `for i := range n` (integer) | an ordinary loop | exact |
| `[]byte(s)`, `string(b)`, `[]rune(s)`, `string(rs)`, `string(r)` | `strToBytes bytesToStr strToRunes runesToStr runeToStr` | exact |
| `s[lo:hi:max]` | — | rejected (Go forbids it too) |

### 4.3 Pointers, structs, arrays, slices

| Go | model | status |
|---|---|---|
| `new(T)`, `&T{…}`, escaping locals | `alloc zero` | exact |
| `*p`, `*p = v`, `&x.f`, `&xs[i]`, `x.f`, `a[i]` | `loadPath storePath fieldAddr indexAddr field arrIndex` | exact; nil dereference panics |
| `xs[i]`, `xs[lo:hi]`, `xs[lo:hi:max]` | `indexCheck load reslice reslice3` | exact, bounds panics |
| `make([]T, n, c)` | `makeSlice` | exact; a negative length, or one above the capacity, panics; above 2^20 elements: out of fuel |
| `append` | `appendSlice` | exact while capacity allows; growth doubles the capacity (Go's growth is implementation-defined); growth above 2^20 elements: out of fuel (16384 until #315's calibration found a queue bug, quic-go's control frames, just past it) |
| `slices.overlaps` (the aliasing check of `slices.Insert` and `Replace`, through `unsafe`) | `sliceOverlap` | exact: the two slices share a backing array and their index ranges intersect; zero-size elements never overlap |
| `copy` | `copySlice` | exact |
| `min`, `max` on integers | a comparison and `ite` per argument | exact (on strings and floats: havoc) |
| `len`, `cap` of slices, arrays, pointers to arrays | `len cap` | exact |
| `==` on arrays and structs | `eq` / `eqDeep` (strings compared by bytes) | exact for comparable fields; floats inside are havoc |
| struct/array literals | `mkStruct`, `.arr` | exact |

### 4.4 Maps

| Go | model | status |
|---|---|---|
| `make(map…)`, `m[k] = v`, `m[k]`, `v, ok := m[k]`, `delete`, `len` | `makeMap mapUpdate mapLookup mapDelete mapLen` | exact on known maps; nil map write panics, nil read gives zero |
| `for k, v := range m` | `mapRange mapNext` | assumption: insertion order (Go randomises; order-dependent bugs can be missed) |
| a map the model knows nothing about (result of an unmodelled call) | — | lookups havoc, updates ignored (assumption), `range` runs zero times (assumption), `len` havoc below 16 (assumption) |
| keys | string, integer, bool, and comparable values | exact (`keyEq`) |

Whether a map (or an interface or func value) is known is decided at run
time, per value. The model report lists the unknown case as an issue only
where it can happen: not for values known by construction (made or boxed
in the function, inputs, which the search generates concretely, and what
the function reads out of those without writing anything unknown into
memory).

### 4.5 Interfaces and type switches

| Go | model | status |
|---|---|---|
| storing a value in an interface | `box tag` | exact |
| `x.(T)` for a concrete `T`, comma-ok and panicking | `unbox` | exact on boxed values; havoc on unknown ones |
| `x.(I)` for an interface `I` | `assertIface` (the boxed types implementing `I`) | exact on boxed values |
| method call on an interface value | `dispatch` over the implementing boxed types (at most 256: miekg/dns's `RR` has some 90, #353; for `*T`, a method declared on `T` through a helper that loads the receiver, #61; a method promoted from an embedded field through a helper that walks the fields, a nil embedded pointer panicking as in Go, #234), then `callv` | exact; a nil interface panics, also on a method the model does not follow (no implementing type in the program, a result or not; `examples/iface`'s `Restart`, #174); an unknown value takes the call's fallback (havoc) |
| `==`, `!=` on interface values | `ifaceEqKnown`, then `ifaceEq` on the dynamic types' tags and values (a type alias has the tag of the type it stands for) | exact when both are values the model built, or nil; havoc when either is not (#60) |
| `reflect.ValueOf(x)`, `.IsZero()`, `.Interface()` | `reflectOf reflectIsZero` | exact on boxed values (a `reflect.Value` is the boxed value; `Interface` gives it back); other `reflect` calls havoc, except `Kind`, `IsNil`, `Call(nil)` and the `reflect.Type` calls below |

### 4.6 Functions and calls

| Go | model | status |
|---|---|---|
| static call in the package | `call` | exact |
| call into another package compiled together (`-deps`) | `xcall` (the driver links the models) | exact; a dependency's functions are translated up to 4 calls deep from the package under test, except its small helpers (a few blocks: `xxhash`'s `round`, `rol1`), which come with their caller at any depth (#71); deeper ones on request of the refinement loop (#85) |
| closures, function values, method values, method expressions (`(*T).M`, `T.M`: the method itself, the receiver its first argument; `(*T).M` of a value method, which dereferences first, is an unknown func) | `funcRef`/`xfuncRef` + `callv` (captured values first) | exact; nil func call panics; an unknown func takes the fallback |
| generic functions | modelled per instance (`Must[int]`, concrete types); the generic function itself is not in the model; instances of package `slices` under `-deps`. `run` instantiates each exported generic function at simple type arguments through a test-file wrapper (`-generics`, `internal/geninst`), which is a target | partial: one instance per function |
| call into a logging package (logrus, log, slog, zap) | results opaque, calls without results ignored | exact for the code under test |
| `apijson.UnmarshalRoot` (the SDKs' `UnmarshalJSON`, unions' `As*` methods) | `jsonDecode` with the target type's description | as JSON decoding above |
| call to an unmodelled function with a result | `havocInto`: scalars havoc; structs havoc field by field (an array field of up to 16 scalars element by element; another field the model cannot vary is its zero value, recorded as an assumption, #68); pointers to a fresh struct of havoc fields; slices of 0–3 zero elements (assumption); interfaces/maps/funcs unknown | havoc / assumption |
| an unmodelled call with a documented contract (#85) | the havoc result kept within it: `Read`/`Write` counts 0..len(p) (`io.Reader`, `io.Writer`); a `hash.Hash`'s `Write`/`WriteString` takes all of p and returns nil; `Len()`/`Cap()` 0..16384; `runtime.Callers` 0..len(pc); `rand.Perm(n)` the identity permutation (assumption) | havoc within the contract |
| call to an unmodelled function without a result | ignored | assumption (its effects are lost) |
| a modelled callee that gets stuck | the call's fallback binds a havoc result | havoc |
| recursion, loops | fuel-bounded | exact up to fuel (`outOfFuel` beyond) |
| `defer f()` of an unmodelled function | ignored | assumption |
| `defer f(args)` of a modelled function | the arguments are evaluated at the `defer` statement; at each return the calls whose `defer` statement ran are made, last first (go/ssa's `RunDefers`; a panic in one ends the run with it). In a function with a `defer` in a loop, every defer pushes its call onto a defer stack of the frame, which each return pops (#62; checked by `testdata/goosesem/countersign_defer.go`) | exact for returns; on the way out of a panic no deferred call is made (the run ends with the panic, as a panic does here anyway) |
| `panic(v)` | `panic explicit` | exact |
| `recover()` | the panic's value in a deferred call a recovery block makes after a panic (and the panic stops), nil elsewhere (#181, #209) | exact for the panics a recovery block catches (above, §panics), its own operations' included (outside the concurrent machine). Elsewhere nil, as Go's at a normal return (`bytes.growSlice`'s `if recover() != nil`, #46). Checked by `countersign_recover.go` and `countersign_recovervalue.go` |

### 4.7 Package-level variables

| Go | model | status |
|---|---|---|
| a variable nothing writes after init, initialised to a constant or a function | its value | exact (writes from `…ForTest` helpers, benchmarks, fuzz targets and examples ignored: countersign runs none of them) |
| an array its initializer sets to a literal of constants, arrays and struct literals of constants (`var table = [256]encoding{...}`, a stringer's `_X_index`, utf8's `acceptRanges`), or fills element by element with constants, and nothing else writes; read whole, by element or by field of an element | the constant array; `table[i]` indexes it (out of range panics, as in Go), `table[i].f` reads the field | exact |
| a slice its initializer sets to a slice literal of such constants, or to an `append` of such slices (`var inTermsBreakers = append(inTextBreakers, '}', ',')`), and no code writes an element of | a fresh slice holding the constants at each load | exact while nothing writes it; a callee that writes into the slice it was passed is not seen by the next load: assumption |
| a map its initializer sets to a literal whose keys are constants, or arrays or structs of integer and bool constants (`var grandfatheredMap = map[[10]byte]int16{...}`), and whose values are constants or package functions, and nothing else writes | a fresh map holding the entries at each load | exact while no code writes into it; keys of other composite types (strings or floats inside): havoc |
| a variable initialised to a constant expression over constants and such variables (`var mb = kb * 1024`) | its value, folded at compile time | exact (an expression that would wrap or divide by zero is not folded: havoc) |
| a zero-valued variable no function writes | the zero value | exact |
| a variable its initializer sets to a struct or array literal of constants (`var float64info = floatInfo{52, 11, -1023}`), whose address the code takes (`flt = &float64info`), when no code stores directly to it or through a pointer to its type | loads give the literal; its address is a fresh object holding it | exact for every load; two addresses of the variable compare unequal |
| a variable whose part of the package initializer is over 2,000 instructions, in an initializer over 20,000 (regexp2's 12,000 lines of Unicode tables, #232) | read as if the initializer did not set it: from its constants where the rows above apply, else havoc | as those rows |
| any other load | havoc (a confirmed panic whose run read one carries the verdict note `reads_unknown_state`, naming it: the program may initialise it first) | havoc |
| stores to globals | ignored | assumption |
| a package variable its initializer sets to a call with constant arguments whose result is a plain value (numbers, strings, bools, and arrays and structs of them: `var V0_11_0_0 = newKafkaVersion(0, 11, 0, 0)`), or an alias of one (`var MinVersion = V0_8_2_0`), and nothing else writes | the call again at each load (a plain value has no identity to keep) | exact as the call is (#55) |
| `init` functions | not run as code; a store an `init` function makes on every path through it (its block dominates every return), to a variable no initializer sets and nothing else writes, counts as that variable's initializer (a constant, a function, a constant `regexp.MustCompile`, a table of constants or functions) | exact for those stores; any other effect of an `init` function: assumption |

### 4.8 Conversions

| Go | model | status |
|---|---|---|
| integer ↔ integer | `conv` | exact |
| named ↔ underlying type, `json.RawMessage` ↔ `[]byte` | no-op | exact |
| string ↔ bytes / runes | §4.2 | exact |
| integer → float, float32 ↔ float64 | `itof`, `fconv` | exact (rounded to nearest even, once) |
| float → integer | `ftoi`, `ftoiAmd64` | exact when the truncation fits the type. NaN, infinities and values out of range, whose result Go leaves to the machine, are converted as Go does on amd64 when the replay runs there (#207: the most negative value through CVTTSD2SQ/SL; `int16`, `int8`, `uint16`, `uint8` through the 32-bit conversion, `uint32` through the 64-bit one, `uint64` with the 2^63 split), havoc on other machines. Checked by `countersign_ftoi.go` |
| complex `+ - * /`, `==`, `complex`, `real`, `imag`, `complex64` ↔ `complex128` | `cbin`, `ceq`, `cmake`, `field`, `cconv` | exact (#207): `+ -` part by part, `*` as Go's SSA expands it (no fused multiply-add), `/` as `runtime.complex128div` (Smith's algorithm with C99's corrections of a NaN result; `complex64` widened and rounded back). Checked by `countersign_complex.go` |
| others | — | rejected |

### 4.9 Floats (#148)

| Go | Model | Status |
|---|---|---|
| `+ - * /` on float64, float32 | `fbin`: Lean's `Float` / `Float32` on the bits, round to nearest even | exact (IEEE 754; float32 rounds once, in single precision) |
| `== != < <= > >=` | `fcmp`: IEEE comparisons (false with a NaN operand, `!=` true; `-0 == +0`) | exact |
| `-x` | `fneg`: the sign bit flipped (also of a NaN) | exact |
| float literals | their bits, rounded as Go rounds a typed constant | exact |
| `math.Float64bits`, `Float64frombits`, `Float32bits`, `Float32frombits` | no-ops: the bits are the float | exact |
| `math.Sqrt` | `fsqrt`: the IEEE square root, correctly rounded | exact |
| the rest of `math` (`Mod`, `Pow`, `Frexp`, `Ldexp`, `Sin`, `Atan2`, `Cbrt`, …) | translated from Go's portable source under `-deps` | exact for the machines that run that code |
| `Floor`, `Ceil`, `Trunc`, `Modf`, `Max`, `Min`, `Hypot` (assembly on amd64) | their portable version (`portableMath`) | exact: the same bits as amd64's assembly on 3 million inputs (`docs/eval/floats/archdiff`) |
| `Exp`, `Log` (assembly on amd64 and arm64) | their portable version, with an assumption | assumed: on amd64, `Exp` differs by 1 ulp on 8% of inputs and overflows from about 709.78 where the portable result is finite; `Log` differs on subnormal inputs (#150) |
| a map keyed by floats | keys compared by their bits | approximate: `-0` and `+0` are two keys and a NaN key finds itself, unlike Go (before #148 every float key was the same unknown value) |

The float ops are Lean's `Float` and `Float32`, which compile to C `double`
and `float`: the kernel cannot evaluate them, so a result that depends on
one rests on the compiled search, not on a kernel check. Checked against
Go by `testdata/goosesem/countersign_float.go`.

## 5. Standard library and SDK models

Calls not listed here are unmodelled (§4.6).

| function | status |
|---|---|
| `strings.HasPrefix HasSuffix Contains Index IndexByte LastIndex Count TrimPrefix TrimSuffix Trim TrimLeft TrimRight ReplaceAll Split Fields Join Repeat` | exact |
| `strings.TrimSpace ToLower ToUpper EqualFold` | exact for ASCII; Unicode spaces and case folding are not modelled |
| `strings.Builder` (`WriteString Write WriteByte WriteRune String Len Reset`) | exact (a string cell); `Grow` (also `bytes.Buffer`'s) panics for a negative argument and is otherwise a no-op |
| `strconv.Atoi` | exact for decimal `int64` (sign, range error) |
| `strconv.Itoa` | exact |
| `sync.Pool.Get` on a package variable whose initializer sets `New` (`var ppFree = sync.Pool{New: func() any { return new(pp) }}`); `Put` | `Get` calls `New`, which Go may do at any `Get` (an empty pool); `Put` is a no-op. An object `Put` back is never returned: assumption (#105). `Get` on a pool in a struct field or behind a pointer (logrus's `logger.entryPool`): the pool's `New` field is called when set, and `Get` gives nil when it is not, as Go does on an empty pool (same assumption). Another package variable's `Get`: unmodelled |
| `sync/atomic` `Bool Int32 Int64 Uint32 Uint64`: `Load Store Add Swap CompareAndSwap And Or` (#67); the functions `Load Store Add Swap CompareAndSwap` on `*int32 *int64 *uint32 *uint64` | exact: plain reads and writes (a goroutine's instructions between two scheduling points run atomically, §6); `Pointer[T]` `Load Store Swap CompareAndSwap`: the `*T` it holds, nil at first (#192); `Uintptr`, `Value`: havoc |
| `sync.Map` `Load Store LoadOrStore LoadAndDelete Delete Swap Clear` (#193) | a map from interface keys to interface values, empty at first; keys compare by dynamic type and value (strings by their bytes), and a key the model cannot compare (a `reflect.Type`) matches none, as in an empty map; each method acquires and releases the map, as `sync.Map` orders its callers. `Range`, `CompareAndSwap`, `CompareAndDelete`: unmodelled |
| `strconv.ParseInt ParseUint` | exact: bases 0 (prefixes `0b 0o 0x 0`, underscores) and 2–36, bit sizes 0–64, syntax, range (the bound, as soon as the value overflows), base and bit size errors; checked against Go by `PKG=testdata/convdiff scripts/json-diff.sh` |
| `strconv.ParseBool FormatInt FormatUint` | exact (an illegal base panics, as in Go) |
| `math/rand` and `math/rand/v2` `Intn Int31n Int63n IntN Int32N Int64N UintN Uint32N Uint64N` (functions and `*Rand` methods) | any value in `[0, n)` (havoc); Go's panic for `n <= 0` |
| `math/rand` and `math/rand/v2`: `Float64`, `Float32`; `Int63`, `Int31`, `Int`, v2's `Int64`, `Int32`; `Uint32`, `Uint64`, `Uint` (functions and `*Rand` methods); `New`, `NewSource`, `NewPCG`, `NewChaCha8`; `Seed` (#256) | a value in the range Go documents (havoc of reason `random`): floats in `[0, 1)`, the signed draws non-negative, the unsigned any value; a constructor gives a fresh generator, whose state no draw reads; `Seed` does nothing. The range is exact; the value is the search's choice, so a property of one particular draw does not replay (Go draws another) |
| `regexp.MustCompile` of a constant pattern (a constant expression, `fmt.Sprintf` of a constant format and constant string, integer or bool arguments, folded at compile time, or a package variable such a string initializes, concatenations included, #46); `MatchString FindString FindStringIndex FindStringSubmatch FindAllString FindAllStringSubmatch FindAllStringIndex` on it, and `Match FindIndex FindAllIndex` (the string method on `string(b)`) (the FindAll methods: Go's `allMatches` loop over the same search, started at each position; an empty match where the previous one ended is skipped), `regexp.MatchString` with a constant pattern | exact: the frontend compiles the pattern with `regexp/syntax` (Perl syntax, simplified, as `regexp.Compile` does) and the model runs Go's backtracking algorithm on that program (leftmost-first, each (instruction, position) tried once, so linear; empty-width assertions, case folding, UTF-8); `MustCompile` of a valid pattern does not panic. A regexp passed around (a helper's parameter) is one of the package's constant patterns, picked at run time (at most 32; raymond's lexer has 23). A constant pattern may be built with `regexp.QuoteMeta`, `strings.ToLower`, `strings.ToUpper` or `strings.TrimSpace` of a constant, evaluated at compile time. `regexp.MustCompile` and `regexp.Compile` of a pattern built at run time (#46, #173): the model's own compiler parses it (Perl syntax: literals, escapes, `.`, classes with ranges, negation and `\d \w \s`, groups, named groups `(?P<name>re)` and `(?<name>re)`, `| * + ? {n,m}` and their lazy forms, `^ $ \b`) into the same program, and the same methods run on it; a pattern Go rejects panics in `MustCompile` and gives `(nil, error)` from `Compile`, as in Go; one the compiler does not take (flags, Unicode classes, over 4000 instructions): havoc. A call through a variable whose only value is `regexp.Compile` (gorilla/mux's `RegexpCompileFunc`) is one of `Compile`. `NumSubexp`: the count of a constant pattern, or the compiler's of a run-time one. `regexp.QuoteMeta`: exact. The compiler is checked against Go by `scripts/recompile-diff.sh`. Strings each pattern matches (its shortest match, and one taking every optional part once) join the search's string pool. Checked against Go by `PKG=testdata/rediff scripts/json-diff.sh`. Other methods (`ReplaceAllString`, `Split`, the `[]byte` ones returning bytes): unmodelled |
| `fmt.Sprintf` with `%s %d %v %t %x %X %%` on strings, integers, bools and byte slices, with the flags `0` (integers only, after the sign) and `-` and a decimal width (`%02x`, `%5d`, `%-4s`, #46); `%v` and `%s` of a `time.Duration` (#256); `fmt.Sprintln` (one `%v` per operand, spaces between them, a newline; operands it cannot format give a havoc string that still ends in the newline); `fmt.Sprint` (one `%v` per operand, a space between two operands when neither is a string, a named string type counting as one); `fmt.Fprintf` into a `*strings.Builder` or a `*bytes.Buffer` (the same text, written with the writer's `WriteString`) | exact (an integer of an unsigned type prints unsigned: the frontend passes the type tags of the unsigned types the program boxes; a `time.Duration`'s `%v`/`%s` calls its `String`, as Go calls a Stringer for those verbs, the same algorithm reimplemented in the dialect: units below a second, `s`/`m`/`h` at or above it, stopping at hours; `%d`/`%x`/`%X` of it still print its plain number, which bypasses a Stringer); any other format or argument: havoc string; `Fprintf` to another writer: unmodelled. `fmt` itself is not translated (it formats through `reflect`); `%s`/`%v` of an error keeps this havoc (its text is not modelled, above) |
| `fmt.Errorf` without `%w`, `errors.New` | a fresh `*errors.errorString` (Go's `fmt.Errorf` is `errors.New(fmt.Sprintf(...))` then): distinct from every other error, `case error` in a type switch takes it and `case runtime.Error` does not; its message is not modelled (`Error()` is havoc). With `%w`: a non-nil error the model does not know |
| sentinel errors: a package variable initialised (or set by an `init` function on every path) to `errors.New` of a constant or `fmt.Errorf` of a constant format and constant arguments without `%w` (`io.EOF`, `context.Canceled`, `ErrNotFound`), assumed not reassigned | a value of its own (`*errors.errorString` boxed with the variable's identity); `err == S`, `err != S` and `errors.Is(err, S)` exact when `err` is nil or a sentinel (for `==` also a value of an error type), havoc when it is an error the standard library made or the model knows nothing about (it may be, or wrap, `S`) |
| `errors.Is(err, target)`, `errors.As(err, &v)`, `errors.Unwrap(err)` | exact on the errors the model built (#69): the walk along `Unwrap() error` as Go's, `==` when the target's type is comparable, `Is` methods, `As`'s match on the dynamic type (or interface) and its store; checked by `testdata/goosesem/countersign_errors.go`. An error the standard library made or the model knows nothing about met on the way: havoc (`As`: a havoc value of the target's type when it holds). An `As` method or an `Unwrap() []error` (`errors.Join`) on the way: havoc for `As`, havoc for `Is` at `Unwrap() []error` |
| `encoding/json.Unmarshal` into `*string`, `*bool`, `*interface{}`, `*map[string]interface{}`, `*[]interface{}` | exact (Go's rules for null, type errors, merging into a non-nil map; numbers are opaque floats; invalid UTF-8 → U+FFFD) |
| JSON numbers decoded into `float64` or an interface | the bytes `json.Marshal` writes for them when the model knows them: a number of at most 15 significant digits with 1e-6 <= abs < 1e21 (Go then writes it in plain decimal, without trailing zeros), and 0 when the document has no `-0`. A number outside that (more digits, or out of range) still has its exact, correctly-rounded float64 bits (#251), so `==` and `reflect.DeepEqual` on it are exact too; only encoding it gets stuck, since its text is unknown. Checked against Go by `PKG=testdata/numdiff scripts/json-diff.sh`, and the bits by `testdata/goosesem/countersign_deepequal_json.go` |
| `encoding/json.Valid` | exact (the JSON parser the decoding model uses; checked against Go by `PKG=testdata/jsonvalid scripts/json-diff.sh`, 60 same, 0 different over a corpus of edge cases and raw bytes) |
| `encoding/json.Marshal` | exact for strings (Go's HTML-safe escaping, invalid UTF-8 → `\ufffd`), bools, integers, `[]byte` (base64), `json.RawMessage` (compacted and HTML-escaped, as Go does to a Marshaler's output), slices, arrays, pointers, maps with string or integer keys (sorted), interfaces holding a type the package boxes, structs (json tags, `omitempty`, `omitzero` by the type's zero value, `-`, embedded and `,inline` fields); SDK param objects (`default:` constants, `param.Opt`: an omitted Opt is zero, also when its value is a float the model does not know), SDK param unions (one present variant by `param.IsOmitted`; none → null, several → error); floats, `omitzero` on a value of unknown zero-ness, SDK metadata that is set (`SetExtraFields`, overrides, typed `ExtraFields`), `,string` fields, non-empty interfaces, `MarshalText` / `json.Number` and other custom marshalers: stuck. Unexported embedded structs promote their exported fields; `\b` and `\f` are escaped as such (Go 1.22) |
| `encoding/json.Unmarshal` into structs and the types above | exact for the same types (exact key then case-insensitive match, unknown keys ignored, type errors reported while decoding goes on, maps merged, nil pointers allocated); `json.RawMessage` and all raw text are the input's own bytes (a byte-level scan gives each value's source); integers take Go's literal syntax only (`1e2`, `1.0` are errors); duplicate keys: stuck. SDK types decode by the SDKs' apijson rules: exact keys only, null leaves a member unchanged (an Opt becomes null), pointers and maps decoded afresh, metadata with raw text, per-member `respjson.Field` (null or valid) and `ExtraFields` (invalid unless null, as apijson has no decoder for them); a member that does not decode (apijson would coerce or mark it invalid), an SDK struct from a non-object, and union variants decoded from the whole value, members no field reads in an SDK type with metadata or typed `ExtraFields`: stuck |
| `encoding/asn1.Unmarshal`, `UnmarshalWithParams` (#356) | under `-deps`, each package that calls them on a pointer of a static type gets a generated decoder per type (`asn1model.go`): encoding/asn1's `parseField` with the type's reflection resolved when the decoder is generated, over the package's own reflection-free helpers copied from Go (tag and length, integers, `*big.Int`, bit strings, OIDs, the string types, UTCTime and GeneralizedTime). The file joins the package as an overlay, and the package's calls go to its dispatcher. Exact: checked against Go by `TestASN1Model` (accept, reject, value and rest agree on mutated DER; only the text of some errors differs). A pointer type the package cannot name, or parameters that are not a constant, keep the unmodelled call. `ObjectIdentifier.Equal`, `String`, `BitString.At`, `RightAlign` are translated from source. `Marshal`: unmodelled |
| `crypto/x509` parsing (#356) | `crypto/x509`, `crypto/x509/pkix` and the vendored `cryptobyte` are translated from source: `ParseCertificate`, `ParseRevocationList` and the CSR parser run as Go runs them. The public keys' constructors (`crypto/ecdsa`, `crypto/rsa`) and `cryptobyte`'s `ReadASN1Integer` into a `*big.Int` through `reflect` stay unmodelled |
| `encoding/hex.EncodeToString` | exact |
| `reflect.ValueOf`, `(reflect.Value).IsZero` | §4.5 |
| `(reflect.Value).Interface`, `IsValid`, `Int`, `Uint`, `Bool`, `String`, `Len`, `Elem` (#215) | exact on a Value of a value the program built: `Int` and `Uint` of the integer kinds widened to 64 bits, `String` of a string, `Len` of a string, slice or array, `Elem` of a pointer (the value it points to; the zero Value for nil). The zero `reflect.Value` is `reflect.ValueOf(nil)`, invalid. A Value the model did not build, or a kind Go panics on or formats (`Int` of a string, `String` of an int): havoc, as an unmodelled call |
| `proto.CompactTextString`, `proto.MarshalTextString`, `prototext.Format` (#215) | some string, no panic: what protobuf's text rendering gives any message. Its runtime reads messages through `unsafe` and `reflect`, which the model does not follow |
| `(reflect.Value).Kind`, `IsNil` | exact for the types modelled code boxes and the ones the search and the JSON model put in an `any` (the frontend lists each tag's kind); `IsNil` panics for kinds that cannot be nil, as Go does; any other type: stuck. Checked by `PKG=testdata/miscdiff` |
| `clear(m)`, `clear(s)`; `print`, `println` | exact: every entry of the map deleted (a write of the map for the race checker), or the slice's elements set to their zero value; `print` and `println` write to standard error only, which the program does not read |
| the standard library's debug switches: `runtime.KeepAlive`, `internal/race`'s annotations, `(*godebug.Setting).IncNonDefault`, `Value`, `fips140only.Enforced` | as in a default environment (no GODEBUG, FIPS mode off, no race detector): no-ops, `""`, `false` (#207) |
| `reflect.TypeOf`, `(reflect.Value).Type`, `reflect.PtrTo`/`PointerTo`, `(reflect.Type).Kind`, `Elem`, `Implements` (#200) | a `reflect.Type` is the dynamic type's tag, boxed, so `==` and map keys (a `sync.Map` of encoders) compare types; the frontend lists each known type's kind, element and pointer, and which of the interfaces among them it implements: the types modelled code boxes (package initializers included), their elements, and pointers to them. `TypeOf` of a nil interface or a nil error is the nil Type; of a non-nil error the model keeps untyped, or of a type outside the tables: stuck (the run is moot, not spurious). Other `reflect.Type` methods: unmodelled |
| `(reflect.Value).Call(nil)` on a func value | the func of the value's dynamic type among the boxed func types without parameters, called; its results in a fresh `[]reflect.Value`, each boxed with its type's tag (go-metrics' `GetOrRegister`, #128). When the model gets stuck in the func, its results are havoc but as many as the signature has; another value is havoc |
| `reflect.DeepEqual(x, y)` | deep equality on values the program built, within 32 levels (#46): a nil slice or map is not deeply equal to a non-nil empty one; pointers are equal when the same or pointing to deeply equal values; slices when they share start and length or hold deeply equal elements; maps when they have the same keys with deeply equal values; non-nil funcs never; values of different dynamic types never. A float64 `encoding/json` decoded (kept as its decimal text) is compared with `==` as a float. On a value the model does not know (an input's opaque value, an opaque error): havoc |
| `unicode/utf16.Encode` | exact (surrogate pairs; invalid runes and surrogates become U+FFFD); checked by `PKG=testdata/miscdiff` |
| `strings.Cut`, `strings.LastIndexByte` | exact |
| `strings.NewReplacer` with literal pairs, `Replace` | exact (first matching old string, left to right) |
| `strconv.ParseFloat(s, 64)` | exact for decimal syntax away from the float64 limit (value as JSON encodes it, syntax and range errors); infinities, NaN and hex floats havoc; checked by `scripts/json-diff.sh` |
| `json.NewEncoder(&b)` on a `strings.Builder`, `SetEscapeHTML` with a constant before every `Encode`, `Encode` | exact (`Marshal`, without HTML escaping when the encoder says so, and a newline); checked by `scripts/json-diff.sh` |
| `strings`, `bytes`, `strconv`, `unicode/utf8`, `unicode/utf16`, `encoding/binary`, `encoding/base32`, `encoding/base64`, `encoding/hex`, `slices`, `cmp`, `container/list`, `bufio`, `io` | translated from their Go source under `-deps` (`strconv.FormatFloat` and `AppendFloat` through `internal/strconv`'s `genericFtoa`, whose `float64bits` are the dialect's, checked by `countersign_ftoa.go`; the encodings checked by `countersign_encoding.go`; `slices`' generic sorts and searches, pdqsort with its helpers, by `countersign_slicessort.go`) (as `net/url`; `container/list` and `bufio` checked by `testdata/goosesem/countersign_stdlib.go`, #69, #71; `io.ReadFull`, `ReadAtLeast` and `ReadAll` over the program's readers and `strings.Reader` by `countersign_io.go`, #69, #47; for `encoding/binary`, the functions a package calls, such as `Uvarint`, `Varint` and `PutUvarint`, checked by `testdata/stdaudit`), except the functions with a model of their own in the rows above, which keep it; the assembly primitives of `internal/bytealg` (`IndexByte`, `IndexByteString`, `Index`, `IndexString`, `Count`, `CountString`) are leaf operations of the model (the rest of `internal/bytealg`, `internal/stringslite`, `internal/strconv`, `math/bits` and `unicode` are translated too; `bytealg.MaxLen` is 63, an AVX2 machine's value, which picks an algorithm, not a result), `unsafe` conversions inside them are havoc, `defer`/`recover` (`bytes.growSlice`) exact (`recover()` is nil, above). The hand-written models of `strings` and `strconv` functions and the translation of their source are both checked against Go by `PKG=testdata/stdaudit DEPS=1 scripts/json-diff.sh` (the second with `COUNTERSIGN_NO_STDLIB_OPS=strings,strconv`; with `unicode/utf8` decoding, 444 same, 0 different); the hand-written ones stay, because the translation alone leaves `strings.Builder` (`unsafe`) and `strconv.Atoi`'s callers with havoc (the regression gate: 3 spurious, 4 certificates weakened) |
| pointer sentinels: a package variable its initializer sets to `&T{...}` of constants, array fields included (sjson's `errNoChange`; grpc's `bdpPing`, `&ping{data: [8]byte{...}}`, #71) | boxed as an error it compares by identity like `errors.New` sentinels; its fields read as the constants |
| `math/big` | translated from its portable Go under `-deps`: the model is translated with the `math_big_pure_go` tag, so the arithmetic kernels (`addVV`, `mulAddVWW`, …) are their Go versions, while replay builds the real program with the assembly (#171). `Int` arithmetic, comparison, `Exp`, division and the decimal form are the library's own code. A `big.Int` input (another package's struct) is its zero value in the model, as the test passes `new(big.Int)`. Checked by `countersign_bigint.go` | exact for the machines that run that code |
| `net/url` | translated from its Go source under `-deps` (the standard-library packages listed in `modelledStdlib`), like a dependency: `url.Parse`, `Hostname`, `Port`, `Query` and the rest are the library's own code. IPv6 literals go through `net/netip`, translated too. Not modelled inside it: the `urlstrictcolons` GODEBUG setting (a host with two colons), havoc. Checked by `DEPS=1 PKG=testdata/urldiff` (90 same, 0 different) |
| `net/netip` | translated from its Go source under `-deps` (#256): `ParseAddr`, `ParseAddrPort`, `ParsePrefix`, `Unmap`, `WithZone`, `Prefix.Contains`, comparison and formatting are the library's own code over its `uint128`. An address keeps its family and zone in a `unique.Handle`: `unique.Make` interns its value (deeply equal values get the same handle, as in Go), `Handle.Value` reads it back, and a package variable initialized with `unique.Make` of a constant (`z4`, `z6noz`) is made again at each load, which interning makes the same handle. Checked by `countersign_netip.go` |
| `github.com/google/uuid.New` | a fresh value distinct from every other in the run (real UUIDs collide with negligible probability) |
| `net.Pipe`, `net.SplitHostPort`, `net.JoinHostPort` | translated from source under `-deps` (`modelledNet`, #122): a pipe is two unbuffered channels with a mutex per direction, its deadlines `time.AfterFunc` (virtual time); `os.ErrDeadlineExceeded` is `poll.ErrDeadlineExceeded`'s sentinel. Checked by `countersign_net.go`; a pipe's reads and writes have more schedules than the exhaustive engine runs, so it samples them. `(*time.Timer).Stop` in a deadline reset is havoc |
| `sort.Search`, `SearchInts`, `SearchStrings`, `Find`; `sort.Ints`, `Strings`, `Float64s` and their `AreSorted` checks (they call `slices.Sort` and `slices.IsSorted`, translated) | translated from source under `-deps` (`modelledSort`, #46): a binary search calling the program's predicate. Was havoc, and an index past the slice it searched made a spurious panic (`golang.org/x/text/language`). Checked by `countersign_stdlib.go` |
| `net.Listen`, `net.Dial`, and `Accept`, `Close`, `Addr` on the listener | loopback in the model (#126): calls of `net.Listen` and `net.Dial` call a small Go package (`internal/frontend/gossa/netloop`) translated with the program. `Listen` registers the listener in a table under its address (port 0 gets a fresh port, from 40001); `Dial` makes a `net.Pipe` pair, puts one end in the listener's backlog of 16 and returns the other, or fails as refused when nothing listens there; `Accept` takes the next end, and fails with `net.ErrClosed` once the listener is closed. Both ends are then the program's code over channels. Differences from a socket: a conn's addresses are the pipe's (`"pipe"`), and a write blocks until the peer reads (no kernel buffer). `net.Dialer`, `DialTimeout`, `ListenConfig` and `ListenTCP` stay unmodelled |
| `net.ListenPacket` and `net.Dial` of a `udp`, `udp4` or `udp6` network; `ReadFrom`, `WriteTo`, `Read`, `Write`, `Close`, `LocalAddr`, `RemoteAddr` and the deadlines on the socket | UDP on loopback in the model, in the same package (`netloop`): a socket is a queue of datagrams in a table of ports; every address is the local machine, so a datagram goes to the socket bound to its destination port. `ListenPacket` binds a socket (port 0 gets a fresh port; a bound port is "address already in use"); `Dial` binds a fresh port and connects it to the peer (a UDP connect checks nothing). Datagrams keep their boundaries and their order; a read into a shorter buffer gets the start and the rest is discarded; a socket holds 64 datagrams and one sent to a full queue, or to a port nothing is bound to, is lost while the send succeeds; a connected socket takes datagrams from its peer only; more than 65507 bytes is "message too long". The sender is the loopback address of the destination's family. Addresses are `*net.UDPAddr`, and their strings (`(*net.UDPAddr).String`, `(net.IP).String`) are translated from source through `net/netip`. Read deadlines run on the model's clock, and one set while a read waits ends that read (`os.ErrDeadlineExceeded`); `Close` ends it with `net.ErrClosed`; a write deadline changes nothing, as a send never blocks. Checked against Go on real loopback sockets by `countersign_net.go` (10 tests); the ground-truth case is `examples/udp`. Differences from a socket: no ICMP errors (a connected socket whose peer is gone reads nothing, where Linux reports `ECONNREFUSED`), and a `Dial`ed socket is not a `*net.UDPConn`. `net.ListenUDP`, `DialUDP`, the `*net.UDPConn` methods (`ReadFromUDP`, `ReadMsgUDP`, ...) and other packet networks (`ip`, `unixgram`) stay unmodelled |
| sentinels behind a getter, an alias, or of an empty struct: `var B = get()` where `get` only returns package variable `A` (`os.ErrDeadlineExceeded`), `var E error = &T{}` (`poll.ErrDeadlineExceeded`), `var E error = V` where `V` is, through aliases, a value of a struct type without fields (`net.ErrClosed`, `poll.ErrNetClosing = errNetClosing{}`) | `B` is `A`, the same identity; `E = &T{}` is a sentinel tagged with `*T`; a fieldless struct value is that type's only value, tagged with the type |
| `os.Getenv`, `LookupEnv`, `Setenv`, `Unsetenv`, `Clearenv`, `os.MkdirTemp` | under `-deps`, calls go to a small Go package (`internal/frontend/gossa/osmodel`) translated with the program, as `netloop`'s: the environment is a table, so a variable the program set reads back as set (and an unset one as unset); one it never set reads the real environment, havoc. `Setenv` rejects an empty key or one holding `=` or NUL, as Go does. `MkdirTemp` returns a fresh path under `dir` (`/tmp` when empty), the pattern's last `*` replaced by a number, and no error; a pattern holding `/` is an error. Checked by `countersign_osenv.go` (evaluation 7's k009, k023, k042) |
| `os.ReadFile`, `WriteFile`, `Remove`, `RemoveAll`, `Mkdir`, `MkdirAll`, `Stat`, `Lstat`, `IsNotExist`, `IsExist` | under `-deps`, the same package holds a file system: a file the program wrote reads back (a copy), `Remove` deletes a file or an empty directory, `RemoveAll` a tree, `Mkdir` fails on an existing path, `MkdirAll` makes the parents, `Stat` gives the name, size and kind of what the program made; errors are `*os.PathError`s, and `IsNotExist`/`IsExist` (and `errors.Is` with `fs.ErrNotExist` in Go) recognise them. A path the program never wrote or made is assumed not to exist, as in the replay's sandbox, and the run records the assumption, except inside a directory `MkdirTemp` made (empty when made) or a path the program removed, which are known. `*os.File` (`Open`, `Create`) is not modelled. Checked by `countersign_fs.go` (magiconair/properties' loaders gave 5 spurious verdicts without it) |
| `crypto/rand.Read`, `crypto/rand.Reader` | under `-deps`, calls of `Read` and reads of `Reader` go to `internal/frontend/gossa/randmodel`: a read never fails and fills the buffer, as Go documents from 1.24 on; the bytes are a xorshift sequence, so two reads differ. A load of `Reader` is the boxed `*reader` itself, so that `io.ReadFull(rand.Reader, ...)` dispatches to it (evaluation 7's k023: nkeys draws a server's seed so). `rand.Int`, `rand.Prime` stay unmodelled. Checked by `countersign_rand.go` |
| `net/http.NewRequest`, `NewRequestWithContext` (#256) | under `-deps`, calls go to `internal/frontend/gossa/httpmodel`: a real `*http.Request` built with `net/url`'s own `Parse` and Go's own method validation (RFC 2616 token characters), so a caller's reads of `Method`, `URL`, `Header`, `Body` and `Host` (as go-retryablehttp, `cenkalti/backoff` and `avast/retry-go` read them before resending) see what Go builds, instead of a havoc result (even a nil `*Request` on success). An empty method means `"GET"`; a body already an `io.ReadCloser` is kept as is, another wrapped in `io.NopCloser`. Not modelled: the request's `Context` (an unexported field no other package can set; reads as `context.Background()`, as a nil context would), and `ContentLength`/`GetBody` from the body's type. Checked by `countersign_http.go`; the ground-truth case is `examples/httpreq` |
| `time.Now` and other clocks, `os.Environ`, `os.TempDir`, I/O, the rest of `net` (real sockets, the resolver) | havoc |

On native builds whose `bytealg.CompareString` calls the bodyless
`internal/bytealg.abigen_runtime_cmpstring` assembly bridge, that bridge is
lowered to the existing unsigned byte-string comparisons and conditional
selection of -1, 0 or 1. It does not decode Unicode. This narrow lowering does
not cover arbitrary assembly or generic `cmp.Compare`. Run
`DEPS=1 PKG=testdata/stringcmpdiff scripts/json-diff.sh <workspace> 6`
for generated-pair and fixed byte-edge matrix comparisons against real Go.

## 6. Concurrency

A function that can reach a synchronisation operation (directly, or through
a call, a closure or a deferred call) runs in a small-step machine
(`Countersign.GoConc`, design in [concurrency.md](concurrency.md)); the others
keep the big-step interpreter. A goroutine runs from one scheduling point
(a `go` statement or a synchronisation operation) to the next in one step;
which goroutine moves next is the next value of a havoc site (`schedule`),
so the engines vary schedules as they vary inputs and a counterexample
records its schedule.

| Go | model |
|---|---|
| `go f(x)`, `go func(){...}()`, `go` of a method | a new goroutine; arguments evaluated by the spawning goroutine |
| `make(chan T, n)` | a channel object (capacity, buffer, closed flag, zero value of `T`) |
| `ch <- v`, `<-ch`, `v, ok := <-ch`, `for v := range ch` | exact: unbuffered is a rendezvous, buffered blocks when full / empty, a receive on a closed channel gets the zero value and `ok == false` once the buffer is drained, a nil channel blocks forever, a send on a closed channel panics |
| `close(ch)`, `defer close(ch)` | exact: a closed or nil channel panics; blocked receivers wake, blocked senders panic |
| `len(ch)`, `cap(ch)` | exact |
| `select` (send and receive cases, with or without `default`) | any enabled case, chosen by the schedule; blocks when none is enabled and there is no `default` |
| `sync.Mutex` `Lock Unlock TryLock` | a lock word in place of the field; `Unlock` of an unlocked mutex: `sync_fatal` |
| `sync.RWMutex` `Lock Unlock RLock RUnlock` | readers count and writer flag; writer preference: a blocked `Lock` stops new `RLock`s, as Go does (read–write–read deadlock) |
| `sync.WaitGroup` `Add Done Wait` | a counter; negative: `explicit` (Go's `sync: negative WaitGroup counter` panic); `Wait` blocks until zero |
| `sync.Once` `Do` | not started / running / done; a `Do` while another runs blocks; `f` runs once. A package-level `Once` used only as `once.Do(f)`, with one static `f` taking no argument that reads no package variable anything but the initializer and `f` writes (`hash/crc32`'s tables): `f` runs once with the package initializer, before the trials, and `Do` is a no-op (#210). Its result is the same in every trial, and the trials no longer pay for it |
| `time.Sleep(d)` | virtual time (#59): the goroutine wakes once every other sleeper due before it has; waking moves the other sleepers and the clock on as far. A sleep may end while other code could still run, as on a loaded machine: the run then takes the assumption that this code is slower than the sleep. The engines prefer counterexamples without it, and the replay stage reports a panic that needs it as `needs_slow_code` (inconclusive), never confirmed; a data race on such a schedule is confirmed by Go's race detector as any other |
| `runtime.Gosched` | a scheduling point |
| deferred `Unlock`, `RUnlock`, `Done`, `close`, calls through a func value (`defer cancel()`), and interface method calls (`defer conn.Close()`, #123) | run at the function's returns, as other deferred calls; an interface method is the one of the value's dynamic type, chosen at the `defer` statement |
| `go x.M()` on an interface value, `go close(ch)` | the method of the dynamic type (as a call through the interface); a goroutine closing `ch` |
| `context.Background`, `TODO` | a context that never ends (`Done()` is a nil channel) |
| `context.WithCancel`, `WithTimeout`, `WithDeadline` | a child context: its own done channel, registered with the parent (cancelling the parent cancels it, a cancelled parent makes it cancelled); the cancel func closes the done channel; for a timeout, a goroutine cancels it once the timeout has passed in virtual time (`time.Sleep`); for a deadline, after a havoc duration |
| `ctx.Done()`, `ctx.Err()`, `context.Cause` | the done channel; nil, or, once cancelled, the program's `context.Canceled` (by its cancel func) or `context.DeadlineExceeded` (by a timeout or deadline), the values a load of those variables gives, so `==` and `errors.Is` compare them (#256); `context.Cause` is `ctx.Err()` (no `WithCancelCause`); a context the model did not make (an input) never ends, as `context.Background()` the harness passes |
| `context.WithValue`, `ctx.Value(key)` | a value context: `Done` and `Err` are its parent's, and a child made with `WithCancel` under it is cancelled with the parent and finds its values; `Value` returns the nearest `WithValue` whose key is `==` to `key`, the nil interface past the chain (the `context.Background()` the harness passes for an input included), and an unknown value for a context the model did not make or keys it cannot compare. A context type of the program's own is looked up the same way, not through its `Value` method |
| `time.After(d)`, `time.NewTimer(d)` | a channel of one buffered value and a goroutine that sleeps `d` (virtual time), then sends on it without blocking when the buffer is full; `Timer.Reset(d)` sends once more after `d`, `Timer.Stop` returns any bool and stops nothing (its late send cannot block anyone) |
| `time.NewTicker(d)` | a daemon goroutine that sends every `d`, forever: a run ends when only daemons can move and two steps each wake nobody; `Stop` changes nothing |
| `time.AfterFunc(d, f)` | a goroutine that sleeps `d`, then starts `f` |
| `sync.NewCond`, `Cond.Wait`, `Signal`, `Broadcast` | a ticket queue in the cond's `notify` field: `Wait` takes a ticket, unlocks `L`, blocks until `Signal` (the oldest ticket) or `Broadcast` (all) releases it, then locks `L` again; a `Signal` with no waiter is lost, as in Go |
| `Lock`, `Unlock` through a `sync.Locker` | the writer side of a `*RWMutex`, else a `*Mutex` (by the boxed value's type) |
| `time.Now`, `Since`, `Until` | translated from source over the model's clock (#59): one cell per run, read atomically, that only virtual time moves on (a sleep or a timer that ends); code runs in no time, so readings never go back and two with no sleep between them are equal, as Go's monotonic clock may give; the wall clock moves with it from a fixed start |
| `Time` `Add`, `Sub`, `After`, `Before`, `Equal`, `Compare`, `IsZero` | translated from source, so they agree with the clock as Go's do |
| `Duration` `Nanoseconds`, `Microseconds`, `Milliseconds`, `Seconds`, `Minutes`, `Hours`, `Truncate`, `Round`, `Abs` | translated from source: a `Duration` is an `int64` of nanoseconds, so these compute exactly on the value (the seconds/minutes/hours float results through the `float64` arithmetic of §4). quic-go's RTT estimator (RFC 9002 §5, §6.2) stores every reading through `Nanoseconds`; left unmodelled its smoothed RTT was havoc, and the RFC-9002 sequence spec's counterexample spurious |
| `time.Date`, `Unix`, `Time.In`, `Format`, `AppendFormat`, `Parse` | translated from source (#262; `Parse`, `Year`, `AddDate` and `FixedZone` since #356, for encoding/asn1's times), with the calendar helpers and the layout scanner: in UTC they give what Go gives (fasthttp formats its server date). `Parse` of a numeric zone offset other than `Z` looks up the local zone. `utcLoc` and `localLoc` are cells, so `time.UTC` and the location comparisons are exact; the local zone is loaded by `initLocal`, which stays unmodelled, so a run that formats in `time.Local` takes an assumption |
| `context.WithValue`, `ctx.Deadline`, `ctx.Value` | havoc |

The end of a run, when no goroutine can move: all goroutines done, the main
goroutine's result; the main goroutine blocked, `deadlock` (Go's "all
goroutines are asleep", also when Go would not detect it because other
goroutines of the process are running); the main goroutine returned and
another one blocked forever, `goroutine_leak`, unless it waits on a channel
the main goroutine returns (the caller may still use it). The report names
where each blocked goroutine waits. Fuel counts every goroutine's steps; an
unfair schedule that spins runs out of fuel and is moot.

What a certificate means for a concurrent function: the exhaustive engine
enumerates inputs and, for each, every schedule (C3): the choices at each
synchronisation point (which ready goroutine moves, which ready `select`
case fires). A goroutine runs atomically between two such points, and the
race detector below checks the accesses in between, so `exhausted` means
no deadlock, leak, misuse panic or data race under any interleaving of
the inputs tried. Past 2000 schedules for an input (10,000 for a
property) or when a schedule runs out of fuel, the schedules were
sampled and the certificate is `exhausted_havoc`.

Data races (C2): the machine keeps a vector clock per goroutine and per
synchronisation object. Every synchronisation operation joins the clocks
of the goroutines taking part with the object's, both ways; a spawn
orders the parent's past with the child; `sync/atomic` operations acquire
and release their location, and are accesses too: an atomic access never
races with another atomic one, but does with an unordered plain one (an
atomic add against a plain copy of the struct). A `WaitGroup` carries Go's
own race annotations: an `Add` that raises the counter from zero reads a
location of the group, a `Wait` that finds it above zero writes it, so an
`Add` concurrent with a `Wait` races (`Add` called inside the goroutine it
counts). This over-approximates Go's happens-before (a
buffered send is ordered with every receive on its channel, two readers of
a `RWMutex` with each other), so a race the model reports is one Go's
memory model has, and some are missed. Each step's heap accesses (loads
and stores through pointers, map reads and writes, `append`/`copy` on a
backing array; a map or slice is one location, a field or element through
a pointer its own) are checked against the location's last write and the
reads since (FastTrack); two accesses, one a write, neither ordered before
the other, end the run with `data_race`. Within a step the machine is
sequentially consistent: no weak-memory reorderings. In every package
of the program (since #176; before, only in packages that start goroutines
and their dependencies), the package variables that the functions of any
linked package write are shared cells, so their races are seen. A store into
an element or field of the variable counts as a write (go-runewidth's
`joinerBits[i] = …`, #184), and a variable holding a `sync/atomic` value
(`atomic.Int32`) is a cell like one holding a mutex. Which
variables are cells is decided once for the whole program, so every
package reads and writes a variable the same way (#55). A cell starts at the variable's zero
value, at the one constant its initializer stores, or, for an interface
its initializer builds through a call (a function that returns one), at
an opaque non-nil value whose method calls are havoc (#55). An interface
whose initializer boxes a value it builds (`var logger Logger = &std{}`)
or copies a shim's variable (google/uuid's `var rander = rand.Reader`,
the crypto/rand shim's reader) is built by the initializer's slice like
the cells below, so calls on it dispatch to its dynamic type (#182). A
variable that linked functions use and that the package initializer sets once to a value
it builds (a new object, map, slice or channel, made in place or by a call
of a function of the package, or of a function literal called where it is
written (decimal's `var pow10Table = func() []*big.Int {...}()`, #176), or of a
standard-library package translated from source (nkeys' `var b32Enc = base32.StdEncoding.WithPadding(...)`,
whose callees are then translated too): `var reg = &registry{m: map[string]int{}}`;
or a conversion of one to a named type (x/crypto/ocsp's `var idPKIXOCSPBasic =
asn1.ObjectIdentifier([]int{...})`, #356),
or a struct literal, whose fields may then be locked and written:
go-metrics' `var arbiter = meterArbiter{meters: make(...)}`, #129),
or an alias of such a variable of the package (unicode's `var Letter = _L`,
`var _L = &RangeTable{...}`, #184),
is a cell too: the compile stage keeps the slice of the package
initializer that builds it (the store, what it depends on, and what writes
into the object built), and the search runs that slice once, before the
trials, so every trial starts with the object the initializer built and the
goroutines share it (the functions of its package the slice calls, a
generic constructor's instance included, are translated with it, and so
are the function literals it stores: miekg/dns's `var TypeToRR =
map[uint16]func() RR{TypeA: func() RR { return new(A) }, ...}`, whose
entries a call then runs, #353). A
call in a `func init()` of a package function that writes such a variable
is in the slice too (go-runewidth's `init` calls `fillJoinerBits`, #184). A
variable whose part of the slice the model cannot translate (grpc's
`make([]byte, 131070)`, beyond the slice bound) is not such a cell, and
the slice is kept without it, so the package's other cells are still
built (#120). The packages' slices run in Go's order, a package's
imports first: a depth-first post-order of the calls between the models
(`examples/initorder`; fiber's initializer reads its `utils` status
table). Havoc
the slice reads is the same in every trial; a slice that panics, gets
stuck or runs out of fuel is skipped, its variables left at their zero
values, and the hunt summary names it. Either makes an exhaustive
certificate one with an assumption. Goroutines a slice starts (a ticker:
go-metrics' `arbiter`) are not kept for the trials; so a goroutine left
waiting at the end to receive on a channel the initializers built is not
a leak, under an assumption that names it (#129). The slice runs under
the machine's first schedule; its schedule draws are not havoc reads. A `func init()` that sets such a variable is part of the slice too
(`reg = make(map[string]int); reg["x"] = 1`), with what it then does with
the variable, run after the variable initializers in Go's order. A
variable with any other initializer is not a cell: its stores are ignored
and its loads are havoc.

The replay stage for `data_race` builds the test with `-race` and runs the
call 20 times: Go's race detector reports a race whenever both accesses
happen, whatever the timing. A report whose accesses are both in the
program (not in the replay controller or the harness) confirms it. When
none comes, the model's schedule is replayed (below) under `-race`, with
the controller invisible to the detector (`//go:norace`, its lock's
events off), so it neither orders the program's accesses nor reports its
own.

The replay stage for `deadlock` and `goroutine_leak` runs the call up to 200 times with a
2-second watchdog per run, and for a leak scans the goroutine dump for a
goroutine of the package blocked on a channel or a lock that was not there
before the first run. When none of the runs shows it, the replay stage
replays the model's schedule: the package is rewritten (an overlay, the
package itself untouched) so that every synchronisation operation waits
for its turn in the schedule, the model's synthetic goroutines (timers,
deadlines) are played by the replay controller, and once the schedule is
done the goroutines still held are released, writers waiting for an
`RWMutex` first and then in the order they arrived (#446): Go's own
runtime then decides whether they block. A run that leaves the
schedule (an operation the model does not have, a goroutine that does not
arrive) proves nothing: `inconclusive`, with the step it left at.

## 7. Inputs (what the engines generate)

The search engines build each parameter from its Go type; the replay stage harness
writes the same value as a Go literal.

| Go type | generated |
|---|---|
| integers | boundary values, small values, literals mined from the call tree (± 1), per-trial profiles |
| bool, error | both values / nil and non-nil |
| string | the literal pool and its neighbours, digits, random bytes; named string types and fields documented `// Any of "a", "b".` (Stainless SDKs) draw from their constants; length up to `-maxlen` or `countersign:maxlen N` |
| slices, arrays | up to `maxlen` elements, halved per nesting level but at least one; a byte slice (`[]byte`, `json.RawMessage`) is a pool string a third of the time |
| structs | field by field; an SDK union (`Of<Variant>` fields) gets one variant, three times in four one the call tree reads; the live variant's pointer costs no depth |
| pointers | non-nil by default (nil with `-nil-inputs`); recursive types through a bounded type table |
| maps | nil (with `-nil-inputs`) or up to `maxlen` entries, keys mostly from the strings the call tree uses as map keys |
| `interface{}` | nil, string, bool, int, `map[string]interface{}`, `[]interface{}`, and (at the top level) up to six concrete types the function's call tree asserts empty interfaces to (`x.(int64)`, a type switch's cases), so that every case can be taken; for an assertion to an interface with methods (`v.(protoadapt.MessageV2)`), types that implement it; the PoC writes them typed (`uint8(0)`) |
| float64, float32 | their IEEE bits (#148): four draws in ten a special value (±0, ±1, 0.5, 2, 0.1, 100, -3.5, the largest finite, the smallest subnormal, ±Inf, NaN), two the program's float literals and integers, two a number from -50 to 50 in halves, two any bits; the exhaustive engine takes the special values and a few literals. The PoC writes `math.Float64frombits(0x…)`, the exact bits |
| interfaces with methods (not `error` or `context.Context`) | a value of one of up to three types of the module that the program boxes, that implement the interface and a test can build (the package's own first), generated as that type; nil only with `-nil-inputs`, as for a pointer. With no such type, nil |
| funcs, channels | a func with no results (a callback): a function that does nothing, which the PoC writes as a literal (`func(_ []byte, _ ValueType, _ int, _ error) {}`), so the search gets past the call (jsonparser's `ArrayEach` callback was always nil); other funcs and channels: their zero value (nil). A slice of nil-only values (functional options, `opts ...Option`) is empty, since every element would be a nil no caller passes |
| two parameters of one kind (integers of one width and sign, strings) | one trial in four, one takes the other's value: equal arguments are an edge case independent draws almost never reach for strings (two appends of one label set, #87) |
| `context.Context` | `context.Background()` |
| unexported fields of another package's struct | their zero value (a test cannot set them) |
| SDK response types (with JSON metadata) | generated field by field plus a raw JSON object of one or two members keyed by strings the call tree compares with `==`, then written as the JSON document the harness builds for the value and decoded by the JSON model: typed fields, `RawJSON()`, per-member `respjson.Field` and `ExtraFields` agree as decoding makes them; the harness decodes the same document |
| documented enums (`// Any of ...`) | one of the values three times in four; the values the call tree compares make half of the choices |
| pointers to another package's struct with an unexported field, whose package exports a function returning one (a handle) | opaque non-nil (the PoC passes a zero one: a panic through it is inconclusive); a field read through it is havoc, a store into it ignored, unless the model built the object itself (an allocation, the result of a function the model compiled, such as a pool's getter or a constructor of the module, a pointer loaded from a field of an object the model owns, or one result of a call returning several); a struct of exported fields is generated field by field |
| receiver of a method whose type has a constructor (`NewT`, `newT`; for an unexported `t` also `NewT`/`newT` with its first letter capitalised; `New`/`new` for the type named like its package, as `retrier.New` makes a `*Retrier`; with none of these, the package's one exported function returning `*T` or `(*T, error)`, `Must` forms aside, or among several the one with an error, as `regexp2.Compile` makes a `*Regexp`, #237) | built by it (`T.M~NewT`); a variadic constructor is called with no variadic argument, the default object (`cron.New()`, #186); when no wrapper can be built (parameters the model cannot generate), the method of an unexported type is no target: only its constructor makes one |

## 8. Not modelled (rejected functions)

string orderings (`<` on strings);
`unsafe` conversions; parameters of type `*testing.T` (test helpers; with
`-tests` the test functions themselves, `TestXxx(t *testing.T)`, and a
suite's methods, `func (s) TestY(t *testing.T)` as grpc-go's
`grpctest.RunSubTests` runs them, are targets, `t` the harness's own;
`t.Run(name, f)` calls `f(t)` and returns true (under `-run TestX/sub`, on
the test's own `t`, only when `sub` matches the name), and the subtest's closure
is translated with its test's `t`, #48; calls on `t` itself are ignored);
generic functions as targets, except through `run`'s wrappers at simple
type arguments (`-generics`); other instances are not targets: a harness
cannot name them.

Not rejected but worth knowing: `range` over an integer (Go 1.22) is an
ordinary loop in go/ssa and exact; `range` over a function iterator (Go
1.23) is lowered by go/ssa to closures and modelled as such (not yet
covered by an example).

## 9. Correspondence with lean-mlir

| lean-mlir | countersign | note |
|---|---|---|
| `Ctxt`/SSA core with regions, generic over dialects | `Countersign.SSA` core: blocks with parameters, terminators `jump br ret call xcall callv`, generic over `Dialect` | no regions: Go's control flow is flattened by go/ssa |
| dialect = op set + `denote` | `GoSSA` dialect: `Op`, `denotePure`, `denote` | an `LLVM` dialect is designed (§4.4 of the design) but not built |
| types as bitvectors of width `w` | `Val.int w (BitVec w)` | Go's fixed widths, no arbitrary-width integers |
| `EffectKind` pure / impure | `denotePure` / `denote` (heap) | the split is by function, not yet a per-op tag |
| memory: block id → block, pointer `(block, offset)` | heap: `ref` → object, pointer `(ref, path)` | Go has no pointer arithmetic, so a typed path replaces a byte offset |
| pure memory ops (memory SSA) | the heap threaded through `denote` | the explicit-`mem` form is the representation to switch to for proofs |
| UB / `PoisonOr` | Go panics (`Res.panic k`) and `modelStuck` | Go defines the behaviour the C/LLVM world leaves undefined |
| refinement proofs between programs | properties of one program: `no_panic` and spec-in-Go postconditions; counterexamples checked by `go test`, small-domain certificates, `bv_decide` proofs (§5.3) | countersign finds bugs rather than verifying rewrites |
| `simp`/`bv_decide` over unfolded programs | random and exhaustive engines; proofs where the domain is small or the model is loop-free | |
