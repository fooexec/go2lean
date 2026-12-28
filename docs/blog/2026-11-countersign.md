# countersign: Lean finds the inputs, `go test` is the judge

*Draft, not published · [countersign](../../README.md)*

> **Draft.** Not linked from the README yet. It waits for the upstream
> reports of the defects below that are not yet in their projects'
> trackers; those reports are drafted, with their status, in
> [upstream-reports.md](upstream-reports.md).

Most Go bugs that reach users are not exotic. A slice is indexed with
an offset nobody checked. A nil slips through an API. An integer wraps
around. A goroutine waits on a channel nobody will ever write to. Fuzzers
find some of them, static analysers flag some others, and code review
catches the rest when the reviewer happens to look in the right place.

countersign takes a different route. It translates a Go package into an
executable model written in [Lean 4](https://lean-lang.org/), searches
that model for an input that breaks a property, and then hands the input
back to Go: every candidate is replayed as a real `go test`, and only a
failure Go itself reproduces is reported as a finding. Lean finds the
inputs; `go test` is the judge.

Pointed at code it had never seen, with no spec and the default flags,
it found two goroutine leaks nobody had reported, in magiconair/properties
(now its issue #101) and in raymond, the Handlebars engine for Go, and a
crash in govaluate that its tracker lists, still open. This post shows those
findings, explains how countersign works and why it is built this way, and
says what it does not find. With specs written by an LLM agent, it found
seven more defects in libraries with thousands of users. Five of them are
not in their trackers: in panjf2000/ants, hashicorp/go-retryablehttp and
avast/retry-go.

## What a finding looks like

You run one command in a Go module:

```sh
go install github.com/fooexec/countersign/cmd/countersign@latest
countersign run ./...
```

No spec is needed to start. For every exported function and method,
countersign generates a `no_panic` property: *no input makes this panic*. A
function with a loop also gets `no_hang`: *no run comes back to a state it
was in*. The run ends with a summary that leads with what matters, the
panics a caller can reach, each with a runnable test:

```text
## Confirmed, tier 1: a caller can pass this input

### cx_github_com_google_btree_newfreelist_nopanic
- property: NewFreeList does not panic on any input
- inputs: size = -1
- real: panic: runtime error: makeslice: cap out of range
- PoC: out/poc/cx_github_com_google_btree_newfreelist_nopanic/
```

The PoC directory is a `go test` you can run, read and paste into a bug
report. Each finding is also ranked:
- **tier 1**: a caller can pass this input;
- **tier 2**: it depends on what callers do;
- **tier 3**: it rests on a value the API never builds itself;
- **tier 4**: it rests on an input the test had to forge.

You read the top of the list first.

Panics are only the start. A business rule is an ordinary Go function:

```go
// countersign:spec Sum
func SpecSum(xs []int, ret int) bool {
    for _, x := range xs {
        if x < 0 {
            return true // only constrains non-negative inputs
        }
    }
    return ret >= 0
}
```

countersign compiles the spec into the model with the target and searches
for inputs that make it false: here, an overflow, which never panics and
so no panic check would see. The same Go function is then the oracle when
the input is replayed in Go. For concurrent code, the properties are
deadlocks, goroutine leaks and data races, with the model's schedule
replayed in Go when Go's own scheduler does not take it.

## Two leaks nobody had reported, and a known crash

**magiconair/properties.** `properties.LoadString("=")` returns an error,
as it should. It also leaves a goroutine behind, for good:

```text
## Confirmed, tier 1: a caller can pass this input

### cx_github_com_magiconair_properties_loadstring_nopanic
- property: LoadString does not panic on any input
- inputs: s = "="
- real: leaked: goroutine 9 [chan send]:
    github.com/magiconair/properties.(*lexer).emit(...)
```

The lexer runs in its own goroutine and hands each token to the parser
over an unbuffered channel, the design of Go's old `text/template`
lexer. When the parser stops at an error, nothing stops the lexer, and
it waits forever on its next send. A hundred malformed property files
leave a hundred goroutines. The `no_panic` template caught it because
countersign's replay looks, after every call, for a goroutine of the module
left blocked on a channel or a lock.

**raymond.** Other libraries copied that lexer, so we looked for them
among template engines. soy and jet have it and drain it on an error.
raymond does not: every template
with a syntax error, `{{/bar}}`, `{{else`, `{{> }}`, leaks one goroutine,
in the original repository and in the mailgun fork most projects import
(both now archived, so nobody will fix it).
`countersign run ./...` reports it through `raymond.Parse` at tier 1, on the
input `{{~\nelse\n~}}`, and through `Render` and `Template.Exec`.

Getting there took five fixes to countersign, and they say something about
the tool. raymond's lexer matches 23 regular expressions through one
helper, builds some of them with `regexp.QuoteMeta`, and its parser
recovers its own `fmt.Errorf` panics with a type switch. Each of those
was a place where the model and Go parted, and each showed up as a
spurious verdict that named its cause. None was raymond-specific: a
regexp passed to a helper, a constant built by a pure function, an error
value in a type switch, a leak in a sub-package.

**govaluate.** A plain run on Knetic/govaluate ranked this first:
`govaluate.NewEvaluableExpression("cc\\")` panics, index out of range,
on any expression that ends in a backslash. It is the project's issue
#162, left open when the repository was archived in 2025. countersign found it in under three minutes, from the
constructor's `no_panic` template.

## How it works

![The countersign pipeline](../images/how-it-works.svg)

The pipeline has three stages.

**1. The compile stage: Go to a Lean model.** countersign lowers the package
with `golang.org/x/tools/go/ssa` and translates each SSA function into a
term of a small Lean language: blocks, one operation per instruction, a
heap, goroutines and channels. A total interpreter written in Lean, with
fuel, runs it. The dependencies the code calls are translated the same
way. So is most of the standard library that is plain Go: `strings`,
`strconv`, `math/big`, `slices`, `compress/*`, the encodings and more.
What the model cannot follow is not guessed. A call into the OS, an
unmodelled `reflect` method or an assembly routine becomes **havoc**, an
explicit unknown, and every run records which havoc it read.

**2. The spec & search stage: looking for a counterexample.** Lean
evaluates the model directly; nothing is symbolic. Two engines search it:
- a **random engine**, seeded and steered by the constants in the code
  (the `"\r\n"` a parser compares against, the `16` a buffer is sized
  by), runs thousands of trials;
- an **exhaustive engine** enumerates small domains completely. When it
  finds nothing, the property holds for that bounded domain, and the
  summary says so.

For concurrent harnesses, the search also explores schedules.

**3. The replay stage: the real Go toolchain decides.** Each
counterexample becomes a Go test that builds the same inputs, calls the
real function and checks the same property. It runs under `go test` in a
sandbox, with `-race` for concurrent code. There are three verdicts:
- **confirmed**: Go fails the same way;
- **spurious**: Go does not fail. The summary names the havoc or
  assumption the model's run rested on, which is the gap to close;
- **inconclusive**: the replay could not decide.

When a spurious verdict comes from a dependency call the model skipped,
countersign translates that call and searches again.

## Why it is built this way

**Why a model at all, and not just a fuzzer?** The model sees everything.
It knows the constants the code compares against, it can enumerate a small
domain exhaustively, and it can pick the schedule of every goroutine. A
fuzzer is blind to all three. A model also opens the second half of the
loop: when no counterexample exists, the same model is what `countersign prove`
proves properties of, for every input, and Lean's kernel checks the proof.

**Why Lean?** It is one language for three jobs:
- an executable semantics, fast enough to run millions of steps in a
  search;
- the place the properties are stated;
- a proof checker trusted by mathematicians.

The model's semantics is written down once, in Lean, and tested against
Go on Goose's semantics corpus and our own: 292 programs, each run in both
and compared.

**Why replay everything?** Because a model is never the program. Every
gap in the translation is a place where the model can do something Go
never would. countersign's rule is that the model may over-approximate (havoc
instead of a guess) but a finding must be reproduced by Go. You never read
a "bug" that only exists in the model. A spurious verdict is still useful:
it names its cause, and it is how we find what to model next.

**Why say what was not checked?** A bounded search is not a proof, and
countersign says so. A property is reported as:
- **exhausted** when the search covered its domain with nothing assumed;
- **exhausted_assuming** when it rested on havoc or an assumption;
- **proved** only when Lean's comparator accepted a proof against
  countersign's own statement of the property.

## Specs written by an agent

A `no_panic` template finds what crashes. It cannot find a parser that
accepts what its grammar forbids, a matcher that says no where it should
say yes, or an error message that names the wrong problem. Nothing
crashes there, so neither a panic check nor `-race` sees it. For that
you need an oracle: a statement of what the right answer is. That is
what a spec is, and writing specs is a job an LLM agent does well.

`countersign agent` runs that loop:

1. **Propose.** The agent reads the package, its documentation and
   countersign's model report, and writes specs as ordinary Go:
   - a `countersign:spec` for one function's result;
   - a `countersign:sequence` for what must hold over a series of calls.
2. **Repair.** countersign compiles the specs into the model. A spec that does
   not compile, or that fails on the package's own examples, goes back to
   the agent with the error.
3. **Search.** countersign searches every spec, then hands each one to
   `go test -fuzz` as well. A spec is a Go function, so both tools can run
   it.
4. **Report.** Each violation is replayed, and the agent reads the
   confirmed ones against the documentation: a bug, a design choice, or a
   wrong spec. Its report can revise the specs, which starts another
   round.

This is one of the specs the agent wrote for
[gobwas/glob](../eval/glob.md)'s lexer, taken from the documentation of
its error tokens:

```go
// countersign:sequence Lexer.Next
// SeqInvalidUTF8IsReported: a pattern whose only problem is an invalid
// UTF-8 byte yields the Error "invalid UTF-8 sequence", not a later
// follow-on error.
func SeqInvalidUTF8IsReported(events []byte, inClass bool) bool {
	// ... build a pattern from events with one invalid byte at the end ...
	l := NewLexer(string(p))
	for i := 0; i <= len(p)+1; i++ {
		if t := l.Next(); t.Type == Error {
			return t.Data == "invalid UTF-8 sequence"
		}
	}
	return true
}
```

countersign's search found a counterexample, and `go test` confirmed it.
`"\\\xff"` reports "trailing backslash", and `"[\xff"` reports
"unexpected end of input": the lexer overwrites its first error with a
later one.

Over two rounds on glob's two packages, with four LLM calls and about
eleven minutes, the agent's specs led to **6 new bugs and 1 known one**.
The templates alone found none. The spec found each bug; the searches
split the work:
- **Go's fuzzer, on the agent's specs:** an escaped `-` in a class that
  does not compile, and an invalid separator rune handled two ways.
- **countersign's search:** a stray `}` the grammar forbids, compiled as a
  literal.
- **The agent, reading the source:** a wrong match (`*{abc,b}*c??` does
  not match `abcXc`) and the error overwrite above. Its specs then
  pinned each one down.

For a concurrent program, a spec states what a `-race` run cannot check:
that a cache never returns an evicted value, or that a counter ends at
the number of increments.

In Claude Code, the repository's
[countersign-spec skill](../../.claude/skills/countersign-spec/SKILL.md) gives an
agent the same method:
- which functions to check, and with which oracle (a documented contract,
  a reference implementation, a round trip, an invariant);
- how to write the spec;
- how to read each verdict.

## The agent on libraries everyone uses

The runs above were on code few projects depend on. So we pointed the
agent, with Claude Opus 5.5 writing the specs, at maintained libraries
with thousands of stars, the kind a Go service pulls in without a second
look:
- goroutine pools ([twelfth run](../eval/twelfth-run.md));
- retry and backoff libraries ([thirteenth run](../eval/thirteenth-run.md)).

Each run took 12 to 60 minutes. Every finding below was reproduced again
by hand, outside the agent.

| library | stars | what the agent's spec found | in the tracker? |
|---|---|---|---|
| panjf2000/ants | 14.5k | `PoolWithFunc.Invoke(nil)` returns nil, but the task is dropped: the worker takes `nil` for its stop signal | no |
| panjf2000/ants | 14.5k | a size above `MaxInt32` wraps: after `Tune(1<<32-2)` the capacity is -2 and `Submit` blocks forever | no |
| alitto/pond | 2.2k | a subpool of a full parent with no queue accepts a task, never runs it, and `StopAndWait` hangs | yes, open (#152) |
| hashicorp/go-retryablehttp | 2.4k | `Request.WriteTo` panics on a request with no body, `NewRequest("GET", url, nil)` | no |
| hashicorp/go-retryablehttp | 2.4k | a huge `Retry-After` overflows into a negative wait: the client retries five times in a millisecond | an open PR (#297) |
| avast/retry-go | 3.0k | with a custom `RetryIf`, `Unrecoverable` stops `Attempts(0)` but not `Attempts(3)` | no |
| avast/retry-go | 3.0k | `MaxJitter(-1)` panics on the first retry | no |

A hand-written spec of the same kind found one more in ants: `Tune` to a
smaller size does not limit concurrency, so after `Tune(1)` four tasks
still run at once ([eleventh run](../eval/eleventh-run.md)).

The specs that found these are short sequences a reviewer would ask for:
- tasks that block on a gate, so the number running is known;
- a reference counter of what should have run;
- the documented meaning of an option (`Unrecoverable`, `MaxJitter`).

The model matters as much as the tool. MiniMax-M3, given the same prompt
and package, wrote sixty shallow one-function specs that did not build.

The runs also cost noise. Each library's run gave a handful of spurious
verdicts, most from the standard library's random numbers and
`NewRequestWithContext`, which the model guessed. The agent's reports
classified every one of them correctly, and we have since modelled the
random draws (#256).

## What it has found

countersign is developed by running it on code it has never seen, with the
tool frozen during each run. Everything below is in the repository with
its data.

- **49 open-source projects, in eight runs**
  ([first](../eval/first-run.md) to [eighth](../eval/eighth-run.md)), and
  [grpc-go](../eval/grpc.md). The bugs a maintainer would fix: the two
  leaks and the govaluate crash above, and, with specs, the grpc-go and
  gobwas/glob bugs below. The rest of the confirmed findings are what a
  strict reader of the API would expect: documented `Must*` panics,
  indices taken from the caller, `sort.Interface` methods with any index.
  They are ranked below the top tier when the input is one the package
  never builds itself.
- **False alarms are rare and explained.** Across the last 14 projects,
  after the fixes their runs led to, 8 verdicts are spurious, 5 of them
  from one gap (the model has no file system, so `os.ReadFile` is a
  guess). Each spurious verdict names the havoc it rested on.
- **Concurrency, on [GoKer](../concurrency.md#goker)**: 103 small kernels
  of real concurrency bugs from Kubernetes, etcd, gRPC, Docker and others.
  countersign confirms the bug in **60 of the 68 blocking kernels** and **27 of
  the 35 non-blocking ones**, with 4 spurious results across all 103.
- **Concurrency, on [25 recent bugs](../eval/conc-recent.md)** fixed since
  2023 in grpc-go, sarama, prometheus, nats and containerd: countersign finds
  12, Go's fuzzer under `-race` 22, and countersign found none the fuzzer
  missed.
- **The standard library**: countersign
  [translates 74% of its functions completely](../eval/std-audit.md);
  1.8% are held back by Go constructs the model does not cover yet.

We publish the misses too. On [29 wrong-result bugs](../eval/search-vs-fuzz.md)
taken from fix commits, with the same specs for both, countersign's search
found 7 and Go's fuzzer 11. On three libraries where countersign found no bug
(dateparse, gomarkdown, regexp2) we fuzzed the same entry points for two
minutes as a baseline; the fuzzer found nothing either.

## grpc-go

We ran countersign on [grpc-go](https://github.com/grpc/grpc-go) the way a
user would, with the tool frozen. The full report is
[docs/eval/grpc.md](../eval/grpc.md).

**Templates only: no bug.** `countersign run` over 209 packages checked 2,860
properties. 153 panics were confirmed in Go, and none is a bug:
- documented panics: `metadata.Pairs` with an odd count;
- misuse: a negative size to a buffer pool;
- inputs the package never builds itself;
- nil arguments, and goroutines that run until their context ends.

For a library with grpc-go's tests and fuzzing, that is the expected
answer. A `-race` run would have told you as much about its concurrency.
The run was still worth it for countersign: it found four problems in the
tool, among them a panic in a test file's `init` that was reported as the
target's. All four are fixed.

**Specs from an agent: one real bug.** We gave `countersign agent` six
packages whose documentation states results. In `internal/transport` it
found this:

```go
func getJitter(v time.Duration) time.Duration {
	if v == infinity {
		return 0
	}
	r := int64(v / 10)
	j := rand.Int64N(2*r) - r // panics when r <= 0
	return time.Duration(j)
}
```

The server calls it on `MaxConnectionAge` from `grpc.KeepaliveParams`,
which does not check that value. A server built with
`keepalive.ServerParameters{MaxConnectionAge: 5 * time.Nanosecond}`, or
any negative age, crashes the whole process on its first connection. We
reproduced that with a real server and client.

The division of labour is the interesting part:
- **countersign's `no_panic` template found the panic**, at its first random
  trial, and Go confirmed it.
- **The agent found the path to it.** It read the call site and named the
  public option that reaches it.
- That step is now countersign's own: `countersign run -unexported
  ./internal/transport` ranks the panic at tier 1 and names the path,
  `grpc.KeepaliveParams(kp.MaxConnectionAge) → serverOptions.keepaliveParams
  → ServerConfig.KeepaliveParams → transport.getJitter(v)`, with no agent
  and no spec.

The rest of the agent's 96 specs found no other bug. Mutation testing
showed which specs checked nothing: guards that skipped every input the
engine could build, such as an opaque `context.Context` or a non-message
`any`. The agent then rewrote them. The specs that stayed hold over
their whole domain and fail most mutants of the code. That is not a
bug count. It is a package whose documented behaviour is now checked.

## What it does not do

- It is a **bounded search, not a verifier**. "No counterexample" is not
  "correct", except where a property is proved.
- **Havoc is honest but blunt.** Code that leans on `reflect`, `unsafe`, the
  OS or the network reaches calls the model does not follow. The search then
  rests on assumptions, and those runs give the spurious verdicts. The
  standard-library audit measures exactly how much of this remains.
- **Replay runs real code.** countersign replays in a sandbox
  ([bubblewrap](https://github.com/containers/bubblewrap) on Linux), but
  builds run outside it. Use it on code you trust to build.

## Try it

```sh
go install github.com/fooexec/countersign/cmd/countersign@latest
cd your/module
countersign doctor
countersign run ./...
```

You need Go 1.26 and [elan](https://github.com/leanprover/elan). The Lean
toolchain is fetched on the first run. No API key is needed; the
spec-writing agent is optional. The README, the
[usage guide](../usage.md) and the [pipeline](../pipeline.md) explain
the rest. The [roadmap](https://github.com/fooexec/countersign/issues/53) says
what comes next.
