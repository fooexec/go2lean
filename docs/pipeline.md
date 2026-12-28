# Pipeline and specifications

[← Back to README](../README.md)

[How it works](#how-it-works) · [Writing a spec](#writing-a-spec)

## How it works

![The leanhunter pipeline: human- or agent-written Go specs compile with the source; built-in specs also guide Lean search; candidate inputs are replayed with go test.](../docs/images/how-it-works.svg)

**Specs enter in two ways:** built-in properties such as `no_panic` are
generated for eligible targets; business specs are Go functions written by
a human or the optional agent. Go specs pass through the compile stage alongside
the target source, then both kinds of properties guide the spec & search stage.
A model counterexample is only a candidate until the replay stage checks it
with the real Go toolchain.

The stages hand over through JSON records in the workspace (targets,
properties, counterexamples, verdicts, proofs); [the workspace
contract](contract.md) lists them and which command writes and reads each.

### Compile stage

`golang.org/x/tools/go/ssa` lowers the package; the
frontend turns it into a frontend-independent IR (blocks with parameters,
one dialect op per instruction) and prints it as a Lean term over the `GoSSA`
dialect. The Lean side is a small SSA core in the spirit of
[lean-mlir](https://github.com/opencompl/lean-mlir): a dialect-parametric
program representation with a fuel-bounded, total interpreter. Slice contents
come from a read-only memory oracle fixed per run; values the frontend cannot
model are explicit havoc inputs. The model may over-approximate; it never
silently guesses. Lean core only — no Mathlib.

A package of the patterns that does not load (a type error in it, or in
what it imports, as easyjson's `tests/` without its generated code) is left
out: the run names it with its first error and compiles the others. A test
variant that does not load falls back to the package without its tests.

### Spec & search stage

Three property shapes:

- **`no_panic`**, generated for every modelled function.
- **`postcondition`**, for every **spec-in-Go** function: a Go function with
  a `// leanhunter:spec Target` doc comment and signature
  `func Spec(<Target params>..., ret <result>) bool`, compiled into the
  model with the same pipeline as the target, so the Lean property and the
  Go oracle agree by construction.
- **`leanhunter:sequence`**: what must hold over a sequence of calls (an
  invariant after every event, a condition at the end of the stream),
  checked by bounded model checking over short sequences (design doc §5.2).

Two engines run per property:

- **Seeded random search**, with per-trial value profiles and the target's
  own integer literals, so magic-constant branches are reachable.
- **Exhaustive enumeration** of a small domain (narrow signatures only).
  When it passes, it records an `exhausted` certificate:
  - `exhausted_havoc` when some inputs ran through values the model does
    not know, of which it tried only a few;
  - `exhausted_assuming`, with the list, when some runs took an
    under-approximation such as a dropped store to a global.

A spec whose verdict depended on a havoc value (it looked inside an opaque
value, or called something unmodelled) is reported as unknown, never as a
counterexample or a certificate.

Both engines run in `leanhunter-search`, a native executable built by lake
from the Lean engines and every generated model, driven by a JSON
description of the search. Properties are searched in parallel, and each
engine stops at a wall-clock budget (10 s by default, 120 s under `agent`),
so one function with expensive inputs cannot stall a sweep. A package whose model Lean cannot build
(a compiler timeout on a huge function) is set aside: the run says so,
with Lean's error, and searches the other packages (#232). leanhunter keeps
its own memory under a third of physical memory (a soft limit; `GOMEMLIMIT`
overrides it); `LEANHUNTER_MEMPROFILE=<file>` writes a heap profile near a
run's peak.

The agent sits on top:

1. it reads the source and the model report;
2. writes specs into `<pkg>/leanhunter_specs_test.go` and repairs the ones the
   frontend rejects;
3. runs the pipeline;
4. writes a report from the verdicts.

An answer with no Go code block where specs were asked for, or no
Markdown heading where the report was, is asked for once more. A model
sometimes answers with a tool call it cannot make.

### Proofs

An `exhausted` certificate covers a finite domain. Where it can, the spec &
search stage then tries a theorem over every input, recorded `proved`:

| Route | Functions | The theorem | Checked by |
|---|---|---|---|
| bounded | `no_panic` of integer and bool parameters | every input, one fixed oracle, runs within a fuel that read no havoc value and take no under-approximation (`simp`, `split`, `bv_decide`) | `#print axioms`: trust `kernel`, or `compiler` when `Lean.ofReduceBool` appears |
| weakest precondition | `no_panic` and specs of loop-free functions (integers, bools, strings, integer slices) | the function's contract for every input, every value the model does not know, every run that ends, with no under-approximation (`wp_auto`) | Lean's comparator against leanhunter's statement, with a certificate |

`leanhunter prove` states the same contract from a postcondition you give
(in Lean, or one of your Go specs), loops included. A loop needs an
invariant, written by the optional proof agent or by hand. What a `proved`
record asserts, and what it rests on, is in [trust](trust.md); the
commands are in the [usage guide](usage.md).

### Replay stage

A counterexample becomes a Go test in the target package,
which executes the real function with the generated inputs: run leanhunter on
a scratch clone, since a function that writes files will write them. The
test never fails by itself; it prints what happened and the `poc` package
judges: `confirmed` (the real run violates the oracle the way the property
says), `spurious` (it does not — with a diagnosis of what the model got
wrong), or `inconclusive`. This is the only source of trust: a bug is
reported only with a verdict from here. A package's tests are built once,
and each counterexample's test runs in a process of its own, so state one
leaves in the package (a registry, a flag set) does not decide the next
one's verdict. Each runs under Go's test timeout, 10 s (3 min for a
concurrent harness): a call that has not returned by then is
`inconclusive` (`real_run_timeout`), since a real run that never ends
neither shows nor refutes the panic the model found. A run that uses up
the sandbox's memory is `inconclusive` too (`real_run_out_of_memory`).

For a deadlock or goroutine leak the call runs up to 200 times under a
watchdog. After each run, a goroutine of any package of the target's
module still blocked on a channel or a lock is a leak (raymond's `Parse`
leaks its lexer's goroutine, in `raymond/lexer`). When Go's scheduler never takes the model's interleaving, the
replay stage replays the model's schedule: the package is rewritten
through an overlay so that each channel, lock and `select` operation waits
for its turn, and the real runtime then shows the deadlock or leak. The
PoC carries the overlay ([concurrency.md](concurrency.md)).

### Refinement loop

With `-deps`, a `spurious` or `inconclusive` verdict can name the
dependency function whose unmodelled call it read, for example one past
the four calls `-deps` translates. Only the reads the violation depends
on count (`relevant_havoc`). The loop then translates that function
(`gossa.Options.Translate`, whatever its depth) with its own callees two
calls deep, recompiles, and searches and replays that property again
(#85):

```
== Refinement round 1: translating github.com/fooexec/leanhunter/testdata/refinedeep.Level5
  refine_digit_nopanic random: none in 2000 trials (0 out of fuel, 0 moot/stuck); ...
```

The old counterexample is dropped. A property the refined model still
refutes gets a new one, which is replayed in turn. The loop stops when no
verdict names a function not yet translated, or after `-refine` rounds
(default 2; `-refine 0` turns it off).

Some calls cannot be translated this way: standard-library calls,
interface methods, sockets, `reflect`. They stay as they are, so their
verdicts stay. Those sites need a contract (#89) or a stub.
`examples/refine` is the ground truth: a digit the dependency computes
seven calls deep, which one round translates.

### Generated support sources

When replay uses package-local generated Go helpers (including imported fuzz
oracles), the delivered artifact includes them rather than only a test that
references absent functions. Schedule-rewritten sources take precedence over
general overlays, matching the actual replay.

Such artifacts contain `bundle.json`, source SHA-256 hashes, `support/` and/or
`replay/` sources, and a standalone standard-library-only `prepare.go`. From
the bundle directory, use it to rebase an overlay onto a disposable clone of
the same target revision:

```sh
GOWORK=off go run prepare.go -bundle . \
  -module /absolute/scratch-clone \
  -output /absolute/new-replay-overlay.json
```

The preparer validates the source inventory, hashes, package-relative paths
and absence of symlinks within the bundle/clone. It creates only the requested
new JSON file; it does not build or execute target code, replace target source,
or overwrite an existing output. The bundle's README gives the subsequent
local `go test -overlay ...` command, including `-race` when needed. That manual
command is **not sandboxed**, unlike pipeline replay: trust the artifact,
source and dependencies and use a disposable isolated environment. Tests
print observations; exit zero alone does not confirm a finding.

The bundle includes generated/replaced Go sources, not the target repository
or its dependencies. Current replay applies overlays only to the target
package; arbitrary dependency-package overlays and non-Go support overlays
are not supported by this portable delivery path. The target package must be
inside the selected module directory. Hashes detect inconsistent files, not
an untrusted producer or changes to the underlying target revision. These
bundles are not persisted builtin bindings or resume authorizations.
Artifacts requiring no support sources retain the single-test instructions.
If a package already contains copied `zz_leanhunter_poc_*_test.go` observations,
replay refuses with cleanup instructions rather than deleting source files.

## Writing a spec

You do not need to write Lean. There are two different ways to state a claim:

| Claim | How it is represented | What violates it |
|---|---|---|
| The function must not panic | Auto-generated `no_panic` property; no spec function required | A panic during the target call, confirmed by real Go replay |
| The result must satisfy a business rule | A Go function marked `// leanhunter:spec Target` | The spec returns `false`, confirmed by real Go replay |

For example, the included [`Sum` spec](../examples/overflow/overflow.go) says
that adding non-negative integers should produce a non-negative result:

```go
// leanhunter:spec Sum
func SpecSum(xs []int, ret int) bool {
    for _, x := range xs {
        if x < 0 {
            return true // This rule does not constrain inputs with negative elements.
        }
    }
    return ret >= 0
}
```

The annotation associates the spec with `Sum`. Its arguments are the target's
inputs followed by its result; `true` means the rule holds for that execution.
Place the spec in the target package; the agent writes its specs to
`leanhunter_specs_test.go`. The package is loaded with its test files for the
specs, but only the functions of a test file holding a `leanhunter:`
directive, and what they call in the test files, enter the model. The
tests' own helpers do not, nor do the packages only they use. The compile stage translates the spec alongside the
target; the spec & search stage looks for inputs that make it return `false`;
the replay stage checks the same oracle in Go.

**Why not just use `no_panic`?** Go integer overflow wraps without panicking.
The business spec detects a wrong result that a panic check cannot catch.
Conversely, a target panic is checked by `no_panic`, not by pretending the
postcondition returned `false`.

**A claim is not a proof.** Finding no counterexample in a bounded search
is not a guarantee for all inputs. See [limitations](../docs/limitations.md)
for model boundaries and the restricted cases supporting all-input proofs.
