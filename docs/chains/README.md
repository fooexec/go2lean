# Attack-chain catalog

An attack chain is a vulnerability pattern that does not belong to one
repository: attacker-controlled data enters at a **source**, the code
transforms it, a **guard** is supposed to stop it, and a **sink** consumes
it. The catalog states the pattern; a binding instantiates it for one
target; an instance ties it to a known defect and to the revisions where
that defect was introduced and fixed.

This is the data-flow counterpart of [the property catalog](../specs/README.md).
A property says what a function must guarantee; a chain says how data
reaches the operation that breaks the guarantee. The scanner ranks the
sites; the Lean model ([`go2lean llvm`](../usage.md#c-and-llvm-ir)) checks
whether the source and the sink are actually connected on some input.

## Files

| file | role |
|---|---|
| [`catalog.json`](catalog.json) | the chains, with no project or function names |
| [`bindings/ffmpeg.json`](bindings/ffmpeg.json) | FFmpeg's sources, sinks and guards |
| [`bindings/ffmpeg.md`](bindings/ffmpeg.md) | how the binding was chosen and run |
| [`instances/ffmpeg.json`](instances/ffmpeg.json) | known FFmpeg defects as chains, with fix revisions |
| [`versioning.md`](versioning.md) | the version-liveness model and the query |

A record is JSON so the scanner and the report read one source of truth; the
prose pages are for the person reviewing it. See
[versioning.md](versioning.md#saving-a-chain) for the slot vocabulary and the
rules an entry follows.

## Chains

| id | harm | source → sink |
|---|---|---|
| `media.declared-length-beyond-payload` | reads at or past the input's end | declared length → copy or indexed read |
| `media.count-times-stride-overflow` | an undersized allocation or a huge copy | count → multiplication → allocation/copy |
| `media.dimension-vs-buffer` | rows or planes cross the allocation | dimensions → frame/buffer write |
| `media.rounding-mismatch` | an off-by-one row, block or plane | dimensions → rounding → store |
| `media.signed-length-underflow` | a negative length becomes a huge size | length → subtraction → copy/allocation |
| `media.index-from-stream` | an unchecked or null table slot | stream index → array access |
| `media.stale-state-across-packets` | a reused buffer or freed object | new packet → old state → write/free |
| `media.unterminated-buffer-as-string` | a read past a length-delimited buffer | packet bytes → string function |
| `media.unit-confusion` | a check and its operation cover different extents | length in one unit → copy/index in another |
| `media.unchecked-size-return` | an error size used as a size | helper return → copy/allocation |
| `media.count-vs-destination-capacity` | a count passes a loose maximum | declared count → store into a smaller destination |
| `media.leading-overread` | a read before the buffer's start | offset → subtraction → read |

Each chain file has its threat model, a spec sketch, and the pitfalls that
made previous attempts wrong. The slots use a controlled vocabulary
(`declared-length`, `range-check`, `array-store`, ...), never a project's
function names; a binding is the only place those appear.

## Running it

```sh
# List the chains this binding can check.
go run ./cmd/go2lean chain -list

# Calibrate one instance: the candidate must be present before its fix and
# gone after it.
go run ./cmd/go2lean chain -repo /src/FFmpeg -at 26d3c81^ -cflags -I. libavcodec/exr.c
go run ./cmd/go2lean chain -repo /src/FFmpeg -at 26d3c81  -cflags -I. libavcodec/exr.c

# Query a release: which chains' known instances are still there, and where
# do the instantiated source and sink meet in the code?
go run ./cmd/go2lean chain -repo /src/FFmpeg -at n7.1 -live -impact rce \
  -cflags -I. libavcodec/exr.c libavcodec/vvc/vvc_ps.c
```

The run writes `out/chains/candidates.json` and `out/chains/summary.md`.
A score is a ranking aid, not a verdict. The next step for a candidate is a
C spec over the same entry point, run through `go2lean llvm`, which searches
the model for an input that reaches the sink with the source's value and
lets AddressSanitizer judge the replay.

## Runs

- **FFmpeg** (2026-12-11): the EXR `dc_count` chain calibrated before and
  after `26d3c81`, with the Lean model finding `(1,1,6)` under the old
  guard; ten instances' liveness across n4.4 to n8.0.4; a 16-file HEAD scan
  with its triage. [Evaluation](../eval/ffmpeg.md).

## Scope and honesty

- The scanner is intraprocedural in this version: it follows SSA values,
  arithmetic, casts, loads and GEPs inside one function. A source read in a
  helper and consumed in a caller is a later step, not a current promise.
- Pointer parameters are tainted (`packet-bytes`), so a load through a
  struct pointer is a source; that is what catches macros and `static
  inline` readers that were inlined out of the IR. It also over-taints, and
  the guard and comparison signals are what keep the ranking usable.
- A named guard lowers a score; it does not prove that the guard covers the
  sink. Only reading the site, and then the Lean model, can say that.
- `-impact rce` means "a memory write, a precondition for code execution".
  The tool does not claim code execution from a crash.
- The catalog is evidence-driven: every instance names a fix commit and a
  pre-fix revision. An entry without that calibration is a hypothesis, not
  an instance.
