# Usage guide

[← Back to README](../README.md)

[Quick start](#quick-start) · [The agent](#the-agent) · [Commands](#commands) · [On a real module](#on-a-real-module) · [C and LLVM IR](#c-and-llvm-ir)

## Quick start

### 1. Prerequisites

Requirements: Git, Go 1.26 and [elan](https://github.com/leanprover/elan). The Lean
toolchain pinned in `lean/lean-toolchain` is fetched on the first build.
Required for isolated replay on Linux: [bubblewrap](https://github.com/containers/bubblewrap)
(`apt install bubblewrap`, plus `prlimit` from util-linux), which isolates tests
during the replay stage. Missing isolation refuses replay by default. For
**trusted code only**, `LEANHUNTER_SANDBOX=rlimits` explicitly permits resource
limits without isolation, and `LEANHUNTER_SANDBOX=off` permits unconfined execution.
Neither weak mode is safe for arbitrary code. A replay runs in a copy of
the package's directory: its files, `testdata`, and the subdirectories of
data its tests read by relative path (no Go file or `go.mod`, 64 MB at
most). Build steps still run outside
confinement (including cgo), so a scratch clone is not a complete security boundary.

Run `leanhunter doctor` to check local tools, Go 1.26 or newer (with automatic
toolchain downloads disabled for the version probe), the bundled Lean toolchain pin, and usable
isolation, including the `--clearenv` capability required by Lean's comparator
(older bubblewrap may support replay but not proof judging).
`COMPARATOR_BWRAP` selects the comparator sandbox executable, as in Lake. It returns nonzero when prerequisites are missing or isolation is
unavailable. It does not download tools, load target packages or execute target
code by default. Add `-deps` to inspect target package and test dependencies:

```sh
leanhunter doctor -deps ./...
```

This runs offline `go list` metadata loading with the local toolchain, module
proxy/checksum/VCS downloads disabled, host GOFLAGS/GOENV overrides ignored,
and `-mod=readonly`. Workspace resolution is preserved through a disposable
copy of `go.work` (with absolute local paths) and its sums, since Go may update
workspace sums even in readonly mode. Target module/workspace files are not
rewritten. Missing dependencies, package-loading errors and empty matches fail
the check; use trusted tooling to prepare dependencies separately. It does not
compile or run target code, check types, install dependencies, inspect every
build-tag configuration, or establish model support. Cache metadata may be
written. The metadata command has a 30-second timeout and a 16 MiB output
limit; use narrower package patterns if either limit is reached.
It is not a clean-machine installation test.

### 2. Install, or clone and run the included example

For an explicitly selected pure/total string ordering comparator, the
[experimental ordering mode](builtins.md#experimental-usage) supplies a
non-panic law without handwritten spec code. It requires a dedicated workspace
and default native build configuration; it is not automatic contract inference
or a completed real-project release evaluation.

```sh
go install github.com/fooexec/leanhunter/cmd/leanhunter@latest
cd /path/to/your/go/module
leanhunter compile ./...
```

The binary embeds the trusted Lean core sources. It materializes them in
`$LEANHUNTER_CACHE` (default: the user cache directory's `leanhunter/`) and builds
there; no leanhunter checkout is required. Changes to embedded sources require
rebuilding the binary. The target module's `lean/` directory is never used
as the trusted runtime. Compilation alone does not run the search or replay.
Lean/Lake must still be installed for search and proof commands.
[Standalone packaging evaluation](eval/install.md) records the isolated
external-module compile check and its limits.

Relative `-workspace` paths are resolved from the invoking directory.
Without `-module`, package loading uses the enclosing Go module. With
`-module /path/to/module`, commands can also be invoked outside any Go module.
The latter flag does not change how workspace paths are resolved.

To run the included example instead:

```sh
git clone https://github.com/fooexec/leanhunter.git
cd leanhunter
go run ./cmd/leanhunter run ./examples/overflow
```

No LLM API key is needed. This example includes a Go spec: when all inputs
are non-negative, the sum should be non-negative. Integer overflow can
violate that rule without panicking.

### 3. Inspect the result

Illustrative output (search details may vary):

```
== Compile stage
compiled github.com/fooexec/leanhunter/examples/overflow: 2 functions (2 complete, 0 partial, 0 rejected; -v lists them)
== Spec & search stage: properties
  2 properties to search (-v lists them)
== Spec & search stage: hunt
  p_overflow_sum_specsum       random: found at trial 12 -> cx_overflow_sum_specsum_random_s42
      inputs map[xs_len:5 ...] memory map[xs:[1 0 0 0 9223372036854775807]] model ok -9223372036854775808
== Replay stage: generate PoC and verify
  cx_overflow_sum_specsum_random_s42  confirmed    real: map[ret:-9223372036854775808]
      PoC: out/poc/cx_overflow_sum_specsum_random_s42
== Summary
  2 properties checked
  1 confirmed finding a caller can reach or that violate a spec, 1 place:
  confirmed: Sum
    spec violated: Sum satisfies the spec-in-Go oracle SpecSum
    real: map[ret:-9223372036854775808]
    PoC: out/poc/cx_overflow_sum_specsum_random_s42
  0 spurious, 0 inconclusive
  full summary: out/summary.md
```

Read the summary at the end first. It lists every
violated spec, and the confirmed findings a caller of the package's API can
reach, one entry per line where the program fails, with runtime errors before the package's own
`panic` calls. The other confirmed findings are only counted. They are in
unexported functions, need a nil no caller passes, or rest on package state
the test forged. `out/summary.md` ranks every finding by how plausible its
input is.

`run -v` lists every compiled function with its status (and why one is
`partial`: the calls and values the model does not know), every property,
and every property's search.

### Reading the results

Every counterexample the model finds is run as a real `go test` (the
PoC), and gets one of three verdicts:

| verdict | meaning | what to do |
|---|---|---|
| **confirmed** | Go fails the same way on the same input | a real finding: read its rank (below) and the PoC |
| **spurious** | Go does not fail on that input: the model was wrong | ignore it for the code. Its `why` lines name what the model guessed (an unmodelled call, an assumption). Please report it with `out/summary.md` attached: it is a model gap to close |
| **inconclusive** | the real run neither confirmed nor refuted it (a timeout, out of memory, a race not observed) | look at its `why` lines; rerunning may settle it |

A confirmed finding's **rank** says how plausible its input is for real callers:

| tier | the input | listed in the run's summary |
|---|---|---|
| 1 | any caller of the package's API can pass it, or a caller in the module passes the same nil, or (in an unexported function) it comes from a parameter of the public API through no check that may stop it, the path named (`grpc.KeepaliveParams(kp.MaxConnectionAge) → ... → transport.getJitter(v)`) | yes |
| 2 | depends on the callers (an unexported function's arguments, a nil a caller may pass, a receiver built field by field where the package has a constructor for its type, an argument of the package's own struct type, or an interface argument holding one, whose unexported fields the test set, as regexp2's `FindNextMatch(m *Match)` on a forged match or blackfriday's `Markdown` on a forged `*Html` renderer) | counted |
| 3 | no caller in the module passes it | counted |
| 4 | the test forged it (an opaque value left nil, package state set up first) | counted |

A violated spec is always listed. `out/summary.md` has every finding with
its rank, input, real output and PoC.

A finding raised by the package's own explicit `panic` says "check whether
its documentation says it panics there": many APIs panic on bad arguments
by design (`MustParse`, a negative size).

No counterexample does **not** mean correct: the search is bounded, and
the summary says which properties were proved, exhausted (every input in
a small domain) or only searched.

### User models

A spurious verdict whose `why` names calls the model does not look into
(an SDK client, a cgo binding, an operating-system call) can be fixed
without changing leanhunter. Write what the call should return, in Go, in
the module's `.leanhunter/models` directory (or one given with
`run -models dir`), and mark it with the function it stands for:

```go
package models

import "example.com/acme/sdk"

//leanhunter:model example.com/acme/sdk.(*Client).Get
func ClientGet(c *sdk.Client, key string) (string, error) {
	if key == "" {
		return "", sdk.ErrNotFound
	}
	return "value", nil
}
```

- **Targets.** A function is `pkg/path.Func`, and a method is
  `pkg/path.(*T).Method` or `pkg/path.T.Method`. A method's receiver is
  the model's first parameter, and the signatures must otherwise match.
  The run stops with an error naming both signatures if they don't.
- **Effect.** Every static call of the target goes to the model, which is
  translated like the package's own code. A model can keep state in
  package variables, and can call the function it stands for: calls made
  inside the models are not redirected.
- **The models only shape the search.** Replay runs the real code, so a
  wrong model can cost spurious or missed findings, but a confirmed finding
  is still a real `go test` failure.
- **Limits.**
  - A call through an interface has no static target to replace.
  - A model cannot reach another package's unexported fields.
  - User models need `-deps`, which is on by default.

### Time and memory

The first run on a machine builds leanhunter's Lean runtime once: a few
minutes, which it announces. After that, the trials on 28 unseen
projects took from 7 seconds to 12 minutes each (`docs/eval/`), with the
default 10 s search budget per property and a 10 s timeout per PoC.
`-run-budget s` caps the whole search stage, and `-run regexp` searches
only the functions it names.

`run ./...` takes several packages side by side: at most `-jobs`
searches and replays run at once (default: one per CPU), and each
package's output is printed whole, in order. Before any search, the
workspace's search executable is built against every package's model
once, and the run prints how long that took. On a large module such as
grpc-go, that build is the largest part of the run: 198 s of 317 s on
its 24 balancer packages.

The PoC directory holds a ready-to-run Go test and a README with the
reproduction command. Everything the modules exchange is a JSON record under
`out/` (types in `internal/contract`).

## The agent

```sh
export ANTHROPIC_API_KEY=...        # or `ant auth login`
go run ./cmd/leanhunter agent ./examples/oob
go run ./cmd/leanhunter agent -llm mock:internal/agent/testdata/oob ./examples/oob   # offline replay
```

The LLM (Claude Opus 5.5 through the Anthropic SDK by default) is behind a
one-method interface. `-model` and `-base-url` point the same client at any
Anthropic-compatible endpoint (`-thinking=false` if the provider rejects the
parameter); `mock:<dir>` replays scripted responses (`round-1.md`,
`round-2.md`, …) for tests and offline runs. Replace `model_name` below with
a model ID supported by your chosen endpoint.

```sh
go run ./cmd/leanhunter agent -model model_name -base-url https://api.minimaxi.com/anthropic ./examples/oob
```

Each spec file the agent writes is first built as `go test` builds the
package's tests (`go test -c`), since the compile stage tolerates type
errors; the compiler's errors and the specs the frontend rejects go back to
the agent, for up to `-repairs` rounds. A call to the LLM that fails (a
dropped connection) is tried twice more. Every prompt and response is
written to `out/agent/<package>/`, and the report lands in `out/agent/<package>/report.md`. A
revised spec file in the report round triggers one more pass.

## Mining the evidence

`leanhunter mine` collects what a project records about itself, and what similar
projects published, as the evidence its properties are drafted from (#315).
It is the first step of the mined-properties pipeline: an LLM step reads the
evidence next, drafts properties and specs, and calibrates each spec on the
revisions before and after the fix it came from. Collecting is
deterministic and uses no LLM.

```sh
leanhunter mine -o evidence.json -similar crates.io:quiche,crates.io:quinn-proto,crates.io:s2n-quic ../quic-go
```

It writes `evidence.json`. Each item has a kind, a reference, a title, a
bounded text, the project's files it concerns, and, when it records a fix,
the revisions without and with it (`before`, `after`). The kinds:

| kind | where from | before / after |
|---|---|---|
| `advisory` | OSV, for the module and each `-similar` project (a Go module path, or `ecosystem:name`). One item per advisory: the GHSA id, with its CVE, `GO-` and `RUSTSEC-` ids as aliases | the fix commit named in its references, else the first fixed version (the target's own advisories only) |
| `commit` | the git history: commits whose message names a fix, a crash, a bound, a protocol rule or a security issue, and which change non-test Go code; not those that fix the build, the tests, the docs, the logs or the interop runner. With the start of the diff | the parent, and the commit |
| `pr` | the project's merged pull requests on GitHub that fix something (by their words or a bug label), with the text of the issues they close. A pull request whose commit is also a `commit` item is folded into it (the commit gains its words and the alias `#N`) | the parent of its commit, and the commit (a squash merge's `(#N)`) |
| `issue` | the project's open issues that report a bug (a bug or security label, or a title that names a crash, a bound or a fix): a defect the code may still have | none |
| `rfc` | every RFC section the code's comments cite ("RFC 9000, Section 13.2", "Section 13.2 of RFC 9000"), with the places that cite it and the section's text from rfc-editor.org (kept in `-rfc-cache`) | none |
| `doc` | the normative sentences (must, never, at most, returns an error if, panics if, ...) of the package and exported declaration doc comments, and the README's (must, shall, never, rejected) | none |

The issues and pull requests come from GitHub's search API, for the
origin remote's repository or `-github-repo owner/name` (`GITHUB_TOKEN`
raises the rate limit; `-max-issues` bounds each search), or from a file of
its results (`-github-json`, as `gh api --paginate search/issues -f q='repo:R
is:pr is:merged'` writes them). On quic-go, 300 merged pull requests and
146 open issues gave 166 `pr` items (162 matched to their commit, 51 folded
into `commit` items) and 24 `issue` items.

A C project (no `go.mod`) is mined too: the history's commits that change
`.c` or `.h` files (not under `tests/`), the RFC sections its comments
cite, and its function definitions for the targets `propose` chooses from.
OSV lists a C project's advisories under a distribution's package, given
with `-osv-package` (`Debian:frr`); each entry is followed to the CVE
record it tracks, whose GIT range names the fix commit. On FRR (46290
commits) the run took 4.5 minutes: 55 advisories (19 with their fix
commit), 693 commits, 377 RFC sections, 69 pull requests and 18 issues.

The fix of a project's own advisory is the first of these that changes
source files: a commit its references name, the merge (or squash) of a
pull request they name, and the commit of the CVE record's GIT range,
which often names the release that shipped the fix (a version bump) and
then is no fix at all. On FRR this gives 30 of the 55 advisories their
fix.

`-offline` skips OSV, the RFC texts and the GitHub search; the citations
are still listed, and a `-github-json` file is still read. On
quic-go (7489 commits) the run takes about 6 seconds and gives 30 advisories
(8 of quic-go's own, 22 of quiche, quinn and s2n-quic), 323 commits, 53 RFC
sections (40 with their text) and 66 doc sentences.

## Drafting candidate properties

`leanhunter propose` reads the evidence and asks an LLM for candidate
properties (#315 P2): each one is a sentence a reader can check, stated as
the harm (with the mechanism the evidence names as one of the input classes
a search should combine), with an oracle independent of the code, a kind
(security, correctness or conformance), a priority, and the project
functions a spec for it drives.

```sh
leanhunter propose -llm claude-code -evidence evidence.json -o candidates.json ../quic-go
leanhunter propose -kinds advisory,commit -limit 50 ...   # a part of the evidence
leanhunter propose -siblings ...                           # code a fix did not reach
```

By default a fix's property targets the functions the fix changed, which
calibration needs. With `-siblings` it targets the other functions that
read the same kind of input (the same option, TLV or length field in
another message type, address family or code path) and may lack the fix's
rule: the search for a defect the fix did not reach. On FRR's pimd, its
parser fixes of 2026 (mtrace lengths, AutoRP, BSM, the PIM header length)
gave 43 candidates over IGMP, MLD, MSDP, AutoRP, BSM and Join/Prune.

The evidence goes ten items to a call. Each call lists the functions of the
packages the items concern, and the package index for items that name no
file (another project's advisory). A target that does not exist is
dropped; a candidate none of whose targets exist, but whose packages do,
gets one more call with those packages' functions listed, since a name
guessed from another implementation's advisory is usually close
(`connection` for `Conn`). A candidate keeps the revisions of the first
evidence item that records a fix, for the calibration step. Duplicates are
merged; the list is sorted by priority, security first, then a candidate
tied to an open, unfixed issue (#371: a gap the project's own tracker
already names but nobody has closed, over one that only rediscovers an
old, fixed one — calibration already covers rediscovery), then one tied
to a fix at all. `candidates.json` also lists what was dropped and why.
A candidate kept, but whose target sits outside the paths its own
evidence (a commit or pull request) names, gets a note instead (#371): a
mechanical version of the Vero paper's "cross-check the formalization
against its Source pointer" — an agent repair, or a bad guess at an
unfamiliar project's layout, can drift a target away from the file the
harm was actually about. The check does not apply with `-siblings`, whose
targets are deliberately away from the fix's own files.

On quic-go's 30 advisories (three calls and their repairs, about 3 minutes
with `-llm claude-code`) it gave 22 candidates; for example, that the stream
reassembly buffer stays bounded however a peer fragments its data (from a
quinn advisory, on `frameSorter.Push`), or that a frame cannot implicitly
open a stream past the advertised limit (from s2n-quic, on
`streamsMap.AcceptStream`).

## Writing and calibrating the specs

`leanhunter agent -candidates candidates.json [-candidate-ids c001,c004]
<package>` gives the agent the candidates that target the package as
guidance: each with its harm, oracle and input classes. A candidate drafted from a fix carries the fix's diff, which the agent
reads for the real formats and bounds instead of guessing them. The agent is asked
to name the candidate a spec checks in its doc comment (`candidate c001`).
The guidance a run was given (the candidates, with property, oracle and
inputs) is kept in `<workspace>/agent-guidance.md`, next to the run's other
output, so an evaluation can quote it without rerunning `propose`.
A spec of the agent's that held but fails under fewer than half of the
mutants of the code under test is listed in the run's summary under "weak
specs". The mutants that drop a check, a guard that returns early dropped
or its bound relaxed by one, are scored apart (#338): the note reads
"k of n mutants fail the spec; catches m of g missing checks", and the
regression golden shows both (`mut=4/4 guard=1/2`).

`leanhunter calibrate` checks a spec written for a candidate drafted from a
fix (#315 P3): it must be violated before the fix and hold after it. A
spec that holds before the fix checks nothing the fix changed; one
violated after it is wrong, or the fix left something.

```sh
leanhunter calibrate -candidates candidates.json -spec internal/ackhandler/zz_specs_test.go ../quic-go
```

For each candidate the spec file names that records a fix, it checks the
two revisions out in git worktrees, copies the spec file into the package,
runs `leanhunter run -specs-only` and reads each spec's result: violated
(a counterexample the replay confirmed), spurious, held (with the hunt
summary: what the search covered), unknown (no counterexample, but every
run ran out of fuel, so nothing was checked), no build, not run. A bug a fix
removed is often rare, so the run's search is larger than `run`'s
default (`-run-flags`, by default `-trials 50000 -budget 600
-mutate=false`). The results go to `calibration.json`.

A C spec (`-spec x.c`) runs on the LLVM line, in the project's own
configured tree: a fresh worktree lacks what the build generates
(`config.h`, generated headers). For each revision, calibrate checks out
only the files the fix changes, installs the spec file, runs `leanhunter
llvm -memory -specs-only` with `-cflags`, `-ldflags`, `-maxlen` (32) and
`-fuzz` (60s), and puts every file back. A C spec names its candidate in
the comment above it. It runs from the leanhunter checkout, with the spec
and the module given as absolute paths; `calibrate` finds the checkout
the same way `llvm` does (below), and `-leanhunter-root` overrides it the
same way.

A C spec's outcome counts libFuzzer's clean run as a hold: a spec that
needs the project's own set-up (FRR's bgpd globals, its event loop) gets
stuck in the model on every trial, and the fuzzer is what checks it. So
does a model counterexample the real run does not reproduce when the
fuzzer then runs clean: the model was wrong, not the spec. A crash the
replay cannot judge is unknown, not spurious. A failed assertion of the
project's own (FRR's `stream_get` aborting on a read past the end) counts
as a crash, as a sanitizer report does.
`-lib` links more of the project's C files into the model, the replay and
the fuzzer, as on `leanhunter llvm`.

A lock-discipline spec (`-spec x.locks`, #410, [below](#lock-disciplines-a-race-fix-as-a-spec-410))
is the spec of a race fix. It runs in-process through `lockdom`, in the
project's own tree as a C spec does (`-cflags`, or `-kbuild <tree>` for a
kernel file): with the fix reversed a rule is violated when some access
to its field is not under its lock, and at the fix it holds when every
access is; a rule that finds no access is not run, not held. On
#406's five write-side KCSAN bugs (one commit per upstream fix in a test
repository) all five candidates calibrate.

A spec has to build on both revisions. When the fix changed the signature
of a function the spec calls (quic-go's QPACK header limit added a
parameter to `requestFromHeaders`), `-spec-before <file>` gives the spec
file for the revision before the fix: the same specs, by name, written
against the code as it was. It is installed under `-spec`'s name there.

On quic-go's probe-packet panic (GHSA-j972-j939-p2v3, fixed in
`b90058ab`), a sequence spec over sent packets, path probes, ACKs and loss
detection timeouts calibrates: the model finds the nil dereference at
random trial 5215 before the fix and the replay confirms it; after the fix
the spec holds over 50000 trials. With run's default 2000 trials it held
before the fix too, which is what calibration is for.

`leanhunter triage` is the version sweep calibrate's single verdict cannot
give (#287, #363): `go test -fuzz` stops at the first failing input, and
on chi's `RedirectSlashes` (docs/eval/advisory-transfer.md) that input was
noise (a carriage return the spec read one way and `net/http` writes
another) that also failed on the fix, hiding the backslash input that was
the real transfer. `leanhunter fuzz` now goes past a failure and reports one
input per failure class (#355); `triage` replays each class at the
revision before a candidate's fix and at the revision after it — the same
two git worktrees `calibrate` uses, with `leanhunter run -specs-only` run on
each so the class can be re-exported there — and labels it:

- **finding**: violated before the fix, holds after it — the transfer a
  plain fuzz run can hide behind another class;
- **noise**: violated at both revisions (the spec's own noise, or a
  defect still present, for a person to read);
- **regression**: holds before the fix, violated after it;
- **unknown**: the replay could not be judged at one of the revisions
  (most often a build failure: a signature the fix changed).

```sh
leanhunter triage -candidates candidates.json -spec ./http2/zz_specs_test.go .
```

The results go to `triage.json`, one entry per candidate with every
class it found at either revision. A spec triage found nothing to triage
for (no failure class at either revision) is `"clean": true`; that is not
the same as `calibrate`'s `Passed`, which also wants a spec violated
before the fix. Like `calibrate`, triage assumes the same spec file
builds, unchanged, at both revisions (no `-spec-before`); a spec whose
target no longer exists or whose signature the fix changed replays as
unknown there.

## Commands

```text
leanhunter version                                   the release tag, or the commit it was built from
leanhunter compile [-workspace out] <package>        Go -> Lean model, ABI, targets
leanhunter props   [-workspace out] -package <path>  template properties from the model report
leanhunter hunt    [-workspace out] [-property id] [-engine random|exhaustive|all] [-jobs n] [-budget s]
                [-seed n] [-trials n] [-fuel n] [-maxlen n] [-exhaust-len n] [-exhaust-limit n]
leanhunter poc     [-workspace out] -counterexample id [more ids...]   one build per package, one process per counterexample
leanhunter run     [-workspace out] [-v] [-nil-inputs] [-deps=false] [-generics=false] [-unexported] [-specs-only] [-run regexp] [-run-budget s] [-changed rev] [-mem-limit mb] <packages...>   compile, props, hunt, poc (./... allowed)
leanhunter agent   [-workspace out] [-llm claude|mock:<path>] [-model id] [-base-url url] [-thinking] [-candidates candidates.json] [-candidate-ids ids]
                [-repairs n] [-report] <package>
leanhunter advisory [-o file] [-llm ...] <GHSA-id|CVE-id>   draft a catalog property (docs/specs) from a published advisory (OSV)
leanhunter mine    [-o evidence.json] [-osv-package eco:name] [-similar p,...] [-github-repo o/n] [-github-json f] [-offline] [-max-commits n] [dir]   collect the evidence properties are drafted from (below)
leanhunter propose [-evidence evidence.json] [-o candidates.json] [-llm ...] [-kinds k,...] [-limit n] [-siblings] [dir]   candidate properties from the evidence (below)
leanhunter calibrate -spec <file> [-spec-before <file>] [-candidates candidates.json] [-o calibration.json] [-run-flags "..."] [-kbuild tree] [module]   each spec (Go, C or .locks) violated before its candidate's fix, held after (above)
leanhunter triage  -spec <file> [-candidates candidates.json] [-fuzztime 30s] [-o triage.json] [module]   fuzz each candidate's specs before and after its fix; label every failure class finding, noise or regression (below)
leanhunter chain   [-repo <checkout>] [-at <rev>] [-live] [-matrix] [-tags t,...] [-impact <kind>] [-chain id] [-fetch] [-cflags ...] [-lib globs] [-interproc] [-llvm-link prog] [-out dir] <files...>   attack-chain liveness, version matrix and source-to-sink scan (below)
leanhunter fuzz    [-workspace out] [-fuzztime 30s] [-property id] [-spec-file f] <package>   the package's specs as go test -fuzz targets (below)
leanhunter symexec [-module dir] [-func names] [-unexported] [-replay=false] [-maxlen n] [-loop n] [-depth n] <package>   bounded symbolic execution (needs z3)
leanhunter zorya  run|replay [-dir zorya] [-ghidra dir] [-seed aaaa] [-results f.json] <binary>   concolic execution of a compiled program, reports replayed
leanhunter prove   [-workspace out] -goals goals.json | -func F -post P  [-llm claude-code|claude|mock:<path>]
                [-rounds n] [-lean-tools] [-paranoid] [-deps] [-out proofs.json] <package>
```

`run` and `compile` model the dependencies the packages call by default
(`-deps`): the dependency packages' functions, and the standard-library
code the model translates from source: every standard-library package
that imports no boundary package (the runtime, `unsafe`, `reflect`, `os`,
`syscall`, `net`) and has no semantics of its own in the model, such as
`strings`, `strconv`, `math`'s portable code, `slices`, the encodings,
`compress/*` and `text/tabwriter`
([std-translation.md](eval/std-translation.md)). `LEANHUNTER_STD_ALL=0`
keeps to the shorter list used before. `-deps=false` models only the compiled packages; their
calls into anything else are then unmodelled, and their results havoc,
which gives more spurious counterexamples.

`run` searches the packages' exported generic functions too (`-generics`,
on by default). A generic function has no model until something
instantiates it, so `run` writes, into a test-file overlay
(`zz_leanhunter_generics_test.go`, never written into the package), a wrapper
that calls each one at the first simple type arguments its constraints
accept (`int`, `string`, `float64`, `bool`), and searches the wrapper. A
finding names the instance: `Last[int]`, `Map[int, string]`. Methods of
generic types, unexported generic functions and functions whose
constraints none of those types satisfies are listed as not searched.
A method of a generic type is modelled per instance, named with its type
arguments (`LRU[int, int].Keys`), for its callers (#196).

`run` searches the `no_panic` and `no_hang` templates of the package's API
only: exported functions, and exported methods of exported types. An
unexported function's finding depends on what its callers pass, and the
exported functions that call it are searched, so its own templates are
skipped, and the hunt stage says how many. `-unexported` searches them
too, except those with an input that holds a pointer to a struct the
test cannot fill in, of a package outside the standard library (a
receiver whose field is a `*grpc.ClientConn`): the test can only pass `new(T)`, which no caller
does, and the hunt stage says how many it skipped (#230). `-run` searches
the functions it names, exported or not. On grpc-go, `-unexported` over
the whole module took 58% longer and tripled the findings below tier 1
for one more tier-1 finding ([evaluation](eval/grpc.md)); run it on the
packages that hold the logic. Specs,
fuzz targets and test functions are always searched (#172).

`-run` selects targets as `go test -run` selects tests, and a suite's
method is a target of its own (`-run 'TestY'`). `-run 'TestX/sub'` selects
`TestX` and, within it, the subtests whose name `sub` matches (spaces in
the name read as `_`, as in Go), in the search and in replay; one subtest
level only. Only the `t.Run` calls the test makes on its own `t` are
filtered: a helper's or a nested subtest's run as before (#48).

`run` searches specs first (the agent's and the project's own, so a few
specs are not searched behind hundreds of `no_panic` templates, #365),
then the other properties; in each group, the ones whose target
synchronises (goroutines, channels, locks) come first, then test
functions and the other templates. With `-run-budget s`, no property starts once the
hunt stage has taken `s` seconds; the ones not searched are listed, and
`-resume` searches them later (#45).
With `-changed REV`, the properties whose target reaches (through the
package's calls) a function `git diff REV` touches come before all others:
the working tree against `REV`, untracked files included, so
`-changed origin/main` searches what a branch changed first. The hunt
stage says how many properties that is.

The searches a run starts in parallel share a memory limit, `-mem-limit`
megabytes (default: four fifths of the container's memory, the smaller of
its cgroup limit and the machine's; negative: none). leanhunter samples
their memory: a new search waits while three quarters of the limit are in
use, and over the limit the largest one is stopped. Its property reads
`stopped, out of memory (...)`, is listed at the end of the hunt stage and
is not recorded, so `-resume` (with fewer `-jobs` or a higher limit)
searches it again; the rest of the run goes on (#45).

`-fuel` is where a hunt starts: when a quarter of the random trials run
out of fuel and none of them loops forever (the runs are long, not hung),
the hunt searches again with four times the fuel, up to 256 times the
first, and the exhaustive engine, the counterexample and the certificate
use the raised fuel; the hunt summary says so (#45). While the fuel can
still be raised, a search stops as soon as its trials show the fuel
short (a quarter of at least 20), so the budget goes to the search at the
raised fuel (#71). The reruns that look for a loop in out-of-fuel trials
stop at the budget too.

`prove` states, for each goal, the function's contract as a Lean theorem
(for every input, every value the model does not know, and every run that
ends: no panic, no under-approximation, a final state satisfying the
postcondition) and proves it. A proof counts only when Lean's comparator
accepts it in a project of its own against leanhunter's statement, with
Lean's standard axioms only, replayed by Lean's kernel and (`-paranoid`,
the default) every independent checker bundled with Lean; each proved
goal gets a certificate (`<workspace>/judge/.../results.json`). What a
proof asserts, and what it rests on: [trust](trust.md). A goal is a
function and a postcondition: in Lean over the parameters, `ret` and `s'`
(`"post"`), or one of the function's `leanhunter:spec` functions (`"spec"`),
which is then run in the model on the arguments and the result, so the
theorem is about the same property the search checks
(`examples/proofs/goals.json`, `examples/loops/goals.json`). Goals are
proved in order, each with the earlier ones as contracts at its calls; a
goal's `"name"` names its theorem. Parameters may be integers, bools,
strings and slices of integers; a string or slice is quantified by its
contents (a `List (BitVec w)` under the parameter's name, with `x_len`
and `x_ref`), and leanhunter adds a companion theorem per goal for the nil
slice or empty string, with `"empty_post"` as its postcondition when the
goal's speaks of what a nil slice lacks (its backing array). A parameter
named `s`, `ret` or like a Lean keyword is `s_` in the postcondition.
With `-deps` (the default) the model is linked with the packages it
calls, as `run -deps` translates them, so their functions are modelled,
not havoc. A value the model does not know is any value of its type
(`h_hv` in the theorem). Each goal is checked on its own, the earlier ones
assumed; an open goal lists the issues in the model of its function and
callees that may keep it open, and a companion is not attempted while its
main goal is open. Loop-free functions are proved
with no proof text; a function with loops needs an invariant per loop.
With `-llm`, an agent writes them: it answers with invariants and a proof,
Lean checks, and its errors go back for up to `-rounds` attempts
(`claude-code` runs the `claude` CLI on its own login; with
[lean-lsp-mcp](https://github.com/oOo0oOo/lean-lsp-mcp) on `PATH`, e.g.
`uv tool install lean-lsp-mcp`, it also checks its answers in Lean itself
before giving them, `-lean-tools`, on by default). Lean text an agent
writes runs only in [bubblewrap](https://github.com/containers/bubblewrap)
(no network, nothing writable outside a scratch copy), so `prove` needs
`bwrap`; `LEANHUNTER_LEAN_SANDBOX=off` runs it unconfined, and the
certificates say so. `-out` saves the
proofs that worked, which `prove -goals` checks again without the agent
([results](eval/proof-agent.md)).

`fuzz` runs each spec of the package as a `go test -fuzz` target, on the
real code. A failure does not end the spec's run (#355): it is reported
with its class, and the target is fuzzed again for the time left with
that class passing, up to 8 classes. The class is where the spec failed:
`false@<line>`, the line of the spec's `return` that gave false (the spec
file is built with each return wrapped, on the same line), or
`panic@<function>:<line>`. A spec with one return can split its failures
further with a `// leanhunter:class <expr>` line in its doc comment, an
expression of its variables whose value at the failing return joins the
class (`false@12/46` for an RRSIG record):

```go
// leanhunter:sequence Msg.Len
// leanhunter:class t
func SeqLenTyped(sel uint8, rdata []byte) bool { t := types[int(sel)%len(types)]; ... }
```

Each class's input is in `<workspace>/fuzz/<property>.json`, then
`<property>.2.json` and on. To rerun one of a later class, set
`LEANHUNTER_FUZZ_SEEN` to the classes before it, one per line, as the
reproduce line shows.

## Symbolic execution

`leanhunter symexec <package>` explores functions of integers, booleans and
slices of integers with a bounded symbolic executor over `go/ssa` and Z3: it
collects the path condition of every path (loops up to `-loop` visits of a
block, default `-maxlen`+2; calls inlined to `-depth`; slice parameters up to
`-maxlen` elements), asks Z3 whether an index, division, slice-bound or
explicit panic is reachable on it, and runs the inputs of each answer on the
real function (`-replay`, a generated test in the package). It needs `z3` on
`PATH` (`apt install z3`). Anything the executor does not model (a call
without a body, a struct, a map, an allocation) becomes an unconstrained
value, so a path marked `[approximate path]` can give a candidate that does
not reproduce; the replay is the judge. Only exported functions are explored (`-unexported` adds the others: a panic there
often breaks a precondition that the callers keep), and only panics in files
of the module are reported. It finds inputs that fuzzing reaches with difficulty (a hash
that must match, linear equations over two fields): see
[symbolic execution](eval/symexec.md) for the benchmark and for what it does
not do.

## On a real module

```sh
go run ./cmd/leanhunter compile -workspace out-tingly -module ../tingly-box ./...   # 156 packages, 15 s
go run ./cmd/leanhunter agent -workspace out-tingly -module ../tingly-box -model model_name \
    -base-url https://api.minimaxi.com/anthropic github.com/tingly-dev/tingly-box/remote/scenario/builtin/claudecode
```

On tingly-box (7539 functions and methods) the model covers 7112; a full
pass over its 156 packages (7095 properties) takes about three hours at
four jobs and ends with 140 confirmed findings (80 of them not involving an
input the test could only pass as nil), 152 spurious counterexamples and
2779 exhaustive certificates (see docs/history.md, §9b): `truncate(s, n)`
helpers that panic on a negative `n`, `strings.Repeat` with a negative
count, writes to nil maps, slices of short hashes, and many nil
dereferences of fields a caller is expected to set. The agent on
`internal/typ` wrote 63 specs and found `pickWithinTier` indexing an
empty slice.

A package's model is one Lean module, which Lean elaborates and compiles
in one process. A model over 4 MB is written as part modules of about
2 MB that the package's module imports, so lake builds them in parallel
in bounded memory. nats-server's `server` package (35 MB of model) built
as one module was killed at 13 GB. As 17 parts it builds in 11 minutes,
using at most 4.8 GB in one Lean process and 9.3 GB across the four jobs
(#45).

The tingly-box case study (hand-written specs, the rounds of hunting,
PoCs, full-pass history and one page per finding) lives in its own
repository, [fooexec/leanhunter-tingly-box](https://github.com/fooexec/leanhunter-tingly-box).
Its first finding: a hand-written postcondition on
`ConvertAnthropicBetaToOpenAIRequest` is refuted by the search and confirmed by the replay stage:
tool_use ids of 43 to 51 characters reach the assistant `tool_calls[].id`
untruncated while the tool-result side is truncated to 40 (tingly-box
issue #1924).

## Attack chains

An attack chain is the data-flow counterpart of a catalog property: attacker
data enters at a **source**, is transformed, meets a **guard**, and reaches
a **sink**. The catalog is repository-free
([attack-chains corpus](https://github.com/fooexec/go2lean_findings/tree/main/attack-chains/media));
a binding names one target's sources, sinks and guards
([FFmpeg](chains/bindings/ffmpeg.md)); an instance ties a known defect to a
chain and to OSV-style ranges
([versioning](https://github.com/fooexec/go2lean_findings/blob/main/attack-chains/media/versioning.md)).
The records live in the `go2lean_findings` repository; set
`LEANHUNTER_CHAINS` to its `attack-chains/media` checkout (the `-catalog`,
`-binding` and `-instances` flags override it).

```sh
export LEANHUNTER_CHAINS=/src/go2lean_findings/attack-chains/media
F=/src/FFmpeg
# Which known defects are still present at n7.1? (-fetch brings the fix
# commits a shallow checkout does not have; it is the only write.)
leanhunter chain -repo "$F" -at n7.1 -live -impact rce -fetch -list

# The same answer for every release line, one column per n<major>.<minor>.
leanhunter chain -repo "$F" -matrix -tags n6.1,n7.1,n8.0

# Rank the source-to-sink sites of the selected chains in these files.
leanhunter chain -repo "$F" -at n7.1 -impact rce \
  -cflags "-I$F,-DHAVE_AV_CONFIG_H" \
  "$F/libavcodec/exr.c" "$F/libavcodec/vvc/ps.c"

# A source and a sink can be in different functions. -lib compiles and
# links more C files into one module; the summary pass then reports a
# caller's argument that reaches a callee's sink at the call site.
leanhunter chain -cflags "-Isrc/include,-Isrc" \
  -lib "src/read.c,src/obu.c,src/avif.c" src/stream.c
```

The run resolves the revision, evaluates each instance over the commit
graph (`git merge-base --is-ancestor`: a fix is in when it is an ancestor
of the target; `unknown` means a commit is missing, not that the target is
safe), selects chains, compiles each file to LLVM IR, and writes
`out/chains/candidates.json` and `out/chains/summary.md`. A candidate is a
function, a source site, a sink site and a score; `-impact rce` selects
memory writes, which are a precondition for code execution, not proof of
it. The next step is a C spec over the same entry point and
`leanhunter llvm`, which searches the model for an input that connects the two.

`-live` restricts the scan to chains whose instances are still in the
target. Without it, every chain matching `-impact` is scanned, which is how
a fix's pattern is turned onto the functions it did not reach (a sibling).

`-lib` links the named files with the target (`llvm-link`, override with
`-llvm-link`), and the interprocedural pass summarizes each function's
parameters and return. A caller's argument that reaches a callee's sink is
reported at the call site, with the `site` column showing
`caller:line → callee:line`; `-interproc` runs the same pass within one
file. The summary carries the callee's direct named guard and the
comparisons its parameters feed, so the guard column can come from the
callee. A value mixed from several parameters carries every origin, so a
guard on that value one call deeper reaches the caller too (libavif's
`makeRoom` `offset + size` is the worked example). A guard that does not
feed the value is still not carried. Without it, the scan stays one function at a time; see
[the limits](chains/bindings/ffmpeg.md#limits).

Within one function a comparison on a field load guards a later load of the
same location: the location is the base provenance plus the member name, or
the normalized GEP when the member is unknown, and a store to it clears the
comparison. This is what turns the usual
`if (chan->num_subframes >= MAX) return; ...; chan->subframe_len[chan->num_subframes] = ...`
from unguarded to `compared`, where the check and the use are two separate
loads. It is a ranking signal, not a proof: a call between the check and
the use is not treated as a store, and two objects of the same type reached
through the same provenance name share a location.

A load of an integer through a pointer parameter is a field read, and the
compiler's `-g` metadata names the member: the source column reads
`field extradata_size of parameter %0.fc.codecpar` rather than
`field from parameter %0`. The name is resolved from the debug
`DICompositeType` member list only when its length matches the LLVM struct
field count; a bitfield storage unit or a type without debug info keeps
the older `field from parameter` label. The label is provenance, not a
verdict: a field such as `nb_streams` often reaches a sink only through an
index that the surrounding code has already checked.

## C and LLVM IR

The LLVM line runs C (or any LLVM IR) through the same SSA core, with
LLVM's integer and memory semantics taken from
[VeIR](https://github.com/opencompl/veir): integers that can be poison,
byte-addressed objects, and undefined behaviour where LLVM (and, for
signed overflow, C) says so. It needs LLVM's development files and the
sanitizer runtime (`llvm-18-dev`, `libclang-rt-18-dev` on Ubuntu) and a
build with the LLVM tag:

```
go build -tags llvm18 -o leanhunter ./cmd/leanhunter
./leanhunter llvm -workspace out examples/llvm/oob.c
```

```
  sum      random: model index_out_of_range ... -> confirmed ERROR: AddressSanitizer: heap-buffer-overflow
  avg      random: model undefined_behavior ...  -> confirmed runtime error: signed integer overflow: 2147483647 + 7 ...
  max_of   no UB in 2000 trials; exhaustive: no UB on all 40 inputs
```

Each externally visible function is searched for inputs with undefined
behaviour (`-internal` adds the `static` ones, whose callers' invariants
are not in their parameters). In a program whose `main` runs threads,
the concurrent search of `main` stands for the functions it calls, and
the others are not searched one by one: a driver's exported helper,
called alone on a NULL device its callers never pass, would only add
noise beside the concurrent verdict. The run says how many it left
(`-each-func` searches them; #441, `examples/llvm/race/exported_helper.c`). Parameters are generated from their C types,
read from the debug information of a `-g` build:
- a pointer to a struct is that struct, member by member, its pointer
  members null or a further object, to depth 2;
- a `char *` with no length after it is a NUL-terminated string;
- a `T **` is a slot holding a null or a pointer to a `T`;
- a pointer to one scalar (`int *`, `size_t *`, `double *`) with no
  length after it is an out parameter: one object of its type, never null;
- any other pointer followed by an integer is a buffer and its length.

glibc's `ctype` classifiers (`isdigit`, `isalpha`, `isspace`, `tolower`
and the rest, through `__ctype_b_loc` / `__ctype_tolower_loc` /
`__ctype_toupper_loc`) are modelled as the real C-locale tables, so a
parser that uses them runs in the model instead of getting stuck
(`examples/llvm/ctype.c`).

`strtod` runs over the model's memory too (digits, sign, fraction, exponent;
`endptr` set to the first unparsed byte), and `errno` is a zero global, so a
number parser as in parson or cJSON runs in the model (`examples/llvm/strtod.c`).
`sprintf` and `sscanf` are not modelled yet; they sit on the print paths.

`malloc`, `calloc`, `realloc` and `free` are modelled (unless the file
defines them): a freed object holds no bytes, so a later access is a use
after free (`use_after_free`), and a second `free` is a double free
(`double_free`; `examples/llvm/heap.c`),
also when they are reached through a table of function pointers
(`hooks.c`). `strlen`, `strcmp`, `strncmp`, `memcmp`, `strchr`, `strcpy`,
`strncpy`, `tolower` and `toupper` run byte by byte over the model's
memory, so a string without its terminator is read out of bounds
(`cstr.c`). `strncpy` copies up to `n` bytes, stops at the terminator and
zeroes the rest of the `n`; the race detector sees its `n` writes, not its
reads (#464; `race/kernel_strncpy.c` finds a race past one).

`inttoptr` gives back a pointer into the live object that holds the
address, so a buffer aligned by arithmetic on its address keeps its bounds
(`align.c`); 0 is null. A nonzero integer constant as a pointer, a
sentinel such as the kernel's `(void *)1` for "bound" or a scoped guard's
loop flag, points into no object at that address: it compares, stores
and is passed as a pointer, and only an access through it is an error, a
null-page dereference (#438, `examples/llvm/race/sentinel.c`). So is a
computed address in no object (#486): an index passed as a thread's
argument, `(void *)(long)i`, comes back exact
(`examples/llvm/race/thread_index.c`). Where trials get stuck, the log names the site, so
the next thing to model is visible.

Arithmetic on the null pointer is undefined behaviour at the arithmetic
(#506), as C and UBSan's pointer-overflow check have it: `&base->ids`
with `base` null fails where the address is computed, even when nothing
is accessed through it (a stubbed `writel`), and the replay confirms it
with UBSan (`null_arith.c`). An offset of 0 (`&base->pad[0]`) is not. This
holds for C that leanhunter compiled, at `-O0`; a `.ll` or `.bc` module
given as it is may be optimised, and an optimiser may compute an address
ahead of the null check that guards its use, which LLVM allows, so there
the address only fails when it is used, as before. A scaffold that
stubs `readl`/`writel` over a small array of registers must point the
driver's `__iomem` base at that array rather than at 0 and decode the
offset from it: a base of 0 plus a register offset is this undefined
behaviour, and UBSan reports it in the replay too.

Output is a no-op (#485): `printf`, `fprintf`, `puts`, `fputs`, `fputc`,
`putc`, `putchar`, `fwrite`, `fflush`, `perror` and friends consume their
arguments and return success, and `stdin`, `stdout` and `stderr` are null
`FILE` pointers. So a model that prints before it calls `abort()` reaches
the abort (`examples/llvm/race/print_abort.c`); what it prints is not
read, so a race on the printed data is not seen.

A counterexample is replayed as a C program that builds the same objects,
under AddressSanitizer and UndefinedBehaviorSanitizer. The program's own
`main` is searched too, and its replay calls it under another name, so
a program that checks a property in `main` and calls `abort()` is
confirmed when the real run aborts, as the model did (#453,
`examples/llvm/main_check.c`). No sanitizer reports a SIGABRT: such a
finding reads `confirmed aborted on the model's input (exit 134)`. A branch on an
undefined value (a variable a failed read left unset, the error ignored)
is invisible to both. When that is the model's finding (`Op.cond`), the
program is built once more under MemorySanitizer, which confirms it with
the line of the use (#439, `examples/llvm/uninit.c`; on a schedule,
`examples/llvm/race/uninit_schedule.c`):

```
  poll_status
    random: model undefined_behavior at @poll_status#4: LeanHunter.LLVM.Op.cond, inputs map[arg0:0] map[]
    -> confirmed WARNING: MemorySanitizer: use-of-uninitialized-value in poll_status examples/llvm/uninit.c:17:7
```

`-fuzz 60s` adds libFuzzer. It runs on each function the model search did
not settle:
- it held without exhausting its domain;
- trials were stuck, or it read results of unmodelled calls;
- its violation did not reproduce in the real program.

A target decodes the parameters from the fuzzer's bytes and calls the
function under ASan and UBSan; it is written to
`out/fuzz/<key>/<function>/`. A crash input is run once more and recorded
as a counterexample with its verdict. A timeout or out-of-memory input
that then runs cleanly within half the fuzzer's 10 s timeout, in a fresh
process, is `spurious`: libFuzzer runs every input in one process, so
state the target keeps between runs (a cache only a timer would expire)
grew until a run was slow, and the input alone does not hang:

```
  weight_of
    random: model index_out_of_range ...
      rests on: 1 value(s) of unmodelled calls
    -> spurious
    libfuzzer: crash after 19772 runs, input .../fuzz/m_fuzz/weight_of/testdata/crash-...
    -> confirmed fuzz.c:15:12: runtime error: index -4 out of bounds
```

`-memory` looks for memory errors only: out-of-bounds reads and writes,
use after free, double free. Signed arithmetic wraps (`-fwrapv`) in the
model, the replay and the fuzzer, and they run AddressSanitizer and the
bounds checks without the rest of UBSan. So an overflow without a memory
error neither stops a search nor counts as a finding. Each confirmed
finding is tagged with its class, most severe first: a write out of
bounds, a use after free or double free, a read out of bounds. The model
names the kind itself (#460): an access to an object a `free` ended is
`use_after_free`, a second `free` `double_free`, an access to a local of
a function that has returned `use_after_return` (#484: a return ends the
frame's stack objects, except `main`'s, so a reply slot a waiter
published and gave up on is caught when the late reply writes it; the
replay runs ASan with `detect_stack_use_after_return=1`, and a schedule
replay of one is built at `-O0` with
`-fsanitize-address-use-after-return=always`, so the dead frame is not
inlined and ASan names it `stack-use-after-return`, #499;
`examples/llvm/race/kernel_dead_frame.c`), an access outside a live
object `index_out_of_range`; its location carries the source line of the
faulting op itself, not of its block's first instruction (#462), as in
`model use_after_free at @uaf#4 (heap.c:13): ...`. Undefined behaviour on
a poison value (a branch on the result of a shift by a negative amount)
also names the op in the same function that made the poison:
`model undefined_behavior at @scale#2 (poison_site.c:11), poison from
poison_site.c:10: ...`, line 10 being where UBSan's replay stops. In the concurrent
search a lock, unlock or join on an object a `free` ended is a use after
free at that operation, not at the next load (#463;
`race/lock_after_free.c`); the ASan replay reads a byte of the object
there first, since libc's own accesses are not instrumented. The agent
on a C file uses this mode by default.

`-cflags` takes a list of compiler flags separated by commas or white
space: `-cflags -DSEQ,-DTRANS` and `-cflags "-DSEQ -DTRANS"` are the same
two flags, so a flag cannot itself contain a comma or a space (#458).

Code whose build defines signed overflow passes the same flag: the
kernel builds with `-fno-strict-overflow`, so for a kernel model give
`-cflags -fno-strict-overflow` (or `-fwrapv`). clang then emits no `nsw`,
the model treats the overflow as a wrapped value rather than undefined
behaviour, and the replay is built the same way (#439).

A library of several files is checked through a spec file that includes
its headers:

```bash
leanhunter llvm -memory -specs-only -fuzz 60s -lib 'src/*.c' -cflags -Iinclude specs.c
```

The model links all the files (`llvm-link`); the replay and the fuzzer
link them as separate translation units (`examples/llvm/multi/`).

A spec of a project's own file includes that file (its static functions
are then visible) with the project's compile flags, and links the
project's libraries: `-ldflags` goes to the links of the replay and the
fuzzer, as on a command line (`"-Lbuild -lfrr -Wl,-rpath,build"`); the
sandbox they run in binds the directories it names read-only. Generated
buffers have at most 8 elements; `-maxlen` raises that for a parser whose
defect needs a longer message ([FRR](eval/frr.md)). `leanhunter llvm` runs
from the leanhunter checkout, where it finds its Lean project (unlike the Go
line, it is not bundled into the binary: `lean-llvm`'s own dependencies
are fetched over git). Run from outside the checkout, such as a C
project's own source tree, with `-leanhunter-root <path>`; `leanhunter agent`
on a C file takes the same flag.

A verdict records how its PoC was built (#521): `build` lists the clang
commands in order (a library's objects, then the link), each with its
directory and output, and every file they read (clang's own dependency
list, system headers aside, and any object linked but not built here)
with its SHA-256; `evidence.env` is the run's environment (sanitizer
options, `LHT_SCHEDULE`). `-rebuild` redoes one replay from that record,
without the Lean model:

```
cp -r out out2
leanhunter llvm -workspace out2 -rebuild cx_llvm_m_abba_sched_conc_s42 -map /src/old=/src/fresh
```

Each source must still hash as recorded after its path is moved (the
recorded workspace to `-workspace` by itself, and each `-map OLD=NEW`,
longest prefix first: a fresh checkout of the project, or of leanhunter
for its shim headers). The commands run again into
`out2/rebuild/<id>/` and the binary runs as recorded, a run without a
schedule repeated (up to 20 times, as the race replay is) until it exits
as recorded. The new verdict, written over the old one, is confirmed
when the run exits with the recorded nonzero status, spurious when it
exits 0, and otherwise inconclusive (`rebuild_source_changed` names the
files that differ, before anything is built; `rebuild_differs` another
exit); a verdict that is not confirmed makes the command exit 1.

The model's search is the one that can exhaust a domain. The fuzzer runs
the real program, so it reaches what the model does not run (here
`strtol`) and values the search rarely draws (`examples/llvm/fuzz.c`).
Parameters a target cannot decode yet (a pointer to a struct) are listed
as not fuzzed.

### Threads and data races

A concurrent C program includes `examples/llvm/race/lht.h` and creates
threads, joins them, takes mutexes and touches atomics through it:

```c
lht_thread_t a, b;
lht_mutex_t mu;
lht_thread_create(&a, worker, 0);
lht_thread_create(&b, worker, 0);
lht_thread_join(&a);
lht_thread_join(&b);
```

The header is compiled twice. The model build sees `__lht_*` declarations,
which the LLVM frontend lowers to the core's thread start (`threadCreate`)
and `threadJoin`, the lock and unlock of the concurrent machine, and the
dialect's atomic load and store; only a declaration is a marker, so a
helper the shim defines under the same prefix (`lht_kernel.h`'s
workqueue, devres and timeouts) is an ordinary call; `__lht_await` lowers
to the concurrent machine's `await`. A thread handle is the address of a
`lht_thread_t` variable, so a join names the thread that a create
registered under that address. The replay build (`-DLHT_REPLAY`) forwards
the same calls to pthreads and `__atomic_*`, so it runs the program as
written.

A concurrent model runs `main` in a concurrent machine
(`lean-llvm/LeanHunterLLVM/Conc.lean`) instead of the per-function search:
a thread runs to its next thread operation (a big step), `-trials` random
schedules are drawn from `-seed`, and vector clocks with a FastTrack
shadow decide whether two unsynchronised accesses by different threads
touch the same bytes. A mutex lock acquires the writes the previous unlock
released and blocks while another thread holds the mutex, so the critical
sections of a correctly locked program never interleave; a join acquires
the joined thread's; an atomic store releases and an atomic load acquires,
and two atomic accesses never race. Lock and unlock are acquire and
release, not Go's both-way rendezvous: in C an unlock does not wait for the
next lock.

```
  main (concurrent)
    conc: model data race at trial 0, data race on object 2 at [65552]: thread 2 reads it (examples/llvm/race/race.c:9), thread 1 wrote it (examples/llvm/race/race.c:9), neither ordered before the other
    -> confirmed WARNING: ThreadSanitizer: data race (pid=2)
```

The locations come from standard debug information: the frontend
compiles with clang's `-g`, and each load, store and call carries the
source line its debug metadata names, so a report points into the C
source (here both accesses are `counter = counter + 1;` at line 9). The
frontend gives a model block the line of its first instruction (compiler
debug intrinsics aside) and an access its own line when it differs
(#451): an access that follows a call (`mutex_lock()`, or a helper that
takes a lock) is reported at its own line rather than the call's, and so
is an access made in a callee that does not synchronise, which runs
inside its caller's step (`examples/llvm/race/access_line.c`).
An access in a callee also names the call sites it was reached through,
innermost first, up to six (#490): a race in a scaffold's helper reads
`helper.c:11, called from drivers/demo/demo.c:402`, so a model whose
driver code sits under a `#line` names the driver's line as well as the
helper's (`examples/llvm/race/helper_site.c`). A panic site carries the
same chain. Each call adds its site, a call made inside a step (a
callee run to its end, and the calls it makes in turn) as much as one
between steps (#501). Call sites in the shim's headers (`lht.h`,
`lht_kernel.h`) are left out: an interrupt handler's race reads
`call_chain.c:25, called from call_chain.c:29, called from
call_chain.c:34, called from call_chain.c:48`, the access, the helper's
call, the handler's call, and the `lht_irq_fire()` that raised it, as
the replay's stack has them (`examples/llvm/race/call_chain.c`).
A function synchronises when it calls the shim or calls, directly or
through a function value, a function that does (#425): an interrupt
handler that reads a register through a locked accessor, checks the
result and then stores to a shared field gets a frame of its own, so the
store is reached and reported at its own line. Before, such a function
ran as one big step, the accessor's lock got stuck inside it, and the
register value was havoc: the store after the check was never reached
(`examples/llvm/race/helper_lock.c`).
A model built without debug information (a caller's `-g0`) has no
locations and reports as before; nothing in the source changes.

The finding replays as the real program under ThreadSanitizer
(`-fsanitize=thread` with `-DLHT_REPLAY`). A real execution runs one
interleaving, not the model's schedule: the free runs do not follow the
schedule, they run the same program and ask whether it races at all, which
is the property. A race in a window of a few instructions is rarely hit
that way, so the replay runs the program up to 20 times (at most a
minute); the verdict names the run that reported it (`(free run 7)`).
When no run reports the race, the same build runs on the model's schedule
(`LHT_SCHEDULE`, below), which takes the real code through the racing
accesses. The shim hides its own turn hand-off from ThreadSanitizer
(`AnnotateIgnoreSyncBegin` and the read and write annotations), so only
the program's synchronisation orders the two accesses and a report there
is the race itself (#434):

```
  main (concurrent)
    conc: model data race at trial 0, data race on object 1 at [65536]: thread 1 writes it (examples/llvm/race/narrow_window.c:30), thread 0 read it (examples/llvm/race/narrow_window.c:49), neither ordered before the other
    -> confirmed on the model's schedule: WARNING: ThreadSanitizer: data race (pid=2) (none in 20 free runs)
```

Failing that (a model built against an older `lht.h`, say), the program
is built under ASan and UBSan and run on the schedule, and a memory error
or a crash there confirms the race by its consequence. Only when none of
these shows anything is the race spurious (`no_race_in_real_run`). A run
on the schedule that hangs or that the program cannot follow leaves it
inconclusive (`poc_timeout`, `schedule_not_followed`; #484): a real
program can hang where the model goes on, such as a late `complete()` on
a lock in a frame that has returned.
`examples/llvm/race/narrow_window.c` is the shape (TSan sees its race in
about 1 of 200 free runs): a teardown clears and frees a clock under a
lock while a handler loads it after its own unlock and uses it later.
`examples/llvm/race/race.c` is two threads incrementing a
shared counter; `safe.c` is the same under a mutex and reports
`no race or deadlock in 2000 schedules`; `atomic.c` stores and loads an int atomically
and is race-free too, and so is `c11_atomic.c`, which does the same with
C11 `_Atomic` accesses and counts with `atomic_fetch_add` (an atomic load,
store or `atomicrmw` add/sub/and/or/xor/xchg on an integer is an atomic op
of the model, #455; an atomic pointer access is still a plain one);
`static_offset.c` subtracts the address of a static object, as
`container_of` on one does, which the model computes (#456); `late_store.c` writes after unlocking the mutex and
still races with a read under it (an unlock does not order accesses that
come after it), the shape of ov5648's `state->streaming` fix in the kernel.

The search first explores the schedules exhaustively (#471). It re-runs
the program depth first, a draw of the scheduler at a time: each run
follows a prefix of choices and takes the first thread after it, and the
next run advances the last draw with a choice left. A run stops at a
scheduling point whose state (threads, memory, clocks, the race
detector's shadow, locks) an earlier run reached, so interleavings of
independent steps that meet again are explored once. Clocks count by
their order, not their value (#489), so a polling wait (lock, check,
unlock, sleep) meets its own state again a round later and the search
ends (`examples/llvm/race/kernel_poll_wait.c`); before, every round was a
new state and the search did not end. When every schedule
is explored, and no run got stuck, ran out of fuel or read a havoc value,
the summary is a certificate within the model's bounds, and
`scripts/llvm-regress.sh` records `exhausted`. A search that read a havoc
value says which call or op it stands for and where (#500:
`not a certificate: a run read a havoc value (one draw of it was
explored); the first read: call getpid at hv.c:6`). A replay verdict
with nothing to quote says why it is what it is, such as `-> spurious
the program ran the model's schedule to its end and exited 0, with no
sanitizer report`. A certificate reads:

```
$ leanhunter llvm examples/llvm/race/lost_wakeup_fixed.c
    no race or deadlock in 4 schedules; exhaustive: no race or deadlock on all 3 states
```

The default `-engine all` gives it a quarter of `-trials` runs (500) and
stops at the first failure; when it does not finish, the sampling trials
below run, and the summary says how far it got, as for
`examples/llvm/race/kernel_work.c`, whose four threads have more
schedules than that (`exhaustive search: stopped after 500 runs (394
states)`). `-engine exhaustive` runs it alone
with up to 100000 runs and keeps the shortest failing schedule it meets.
A fingerprint is 64 bits, so a collision could prune a state not seen.

A model need not write its property by hand (#472). With
`lht_serial_result(x)` (in `lht.h`) it names the values the threads'
entry points return or observe and, in `main` after the joins, the state
it reads. The search first runs the threads one at a time, in every
order of the threads `main` starts (up to 6), and keeps each order's
outcome: the marked values by thread. A schedule that runs to its end
with an outcome no order gives fails as `not_linearizable`. The replay
runs the real program on that schedule with the serial outcomes in
`LHT_SERIAL`, and the shim aborts at exit when its outcome is none of
them. `examples/llvm/race/serial_lost_update.c` is `lost_update.c`
without its check; `serial_lost_update_fixed.c` holds, and so does
`serial_stats.c`, whose lossy statistics counter is not marked:

```
$ leanhunter llvm examples/llvm/race/serial_lost_update.c
    conc: model not_linearizable on a schedule at trial 11 (exhaustive) (17 steps), at outcome t0=[i64 0]; t2=[i64 0] matches no serial order (t0=[i64 2]; t2=[i64 0])
    -> confirmed LHT_SERIAL: outcome t0=[i64 0]; t2=[i64 0] matches no serial order
$ leanhunter llvm examples/llvm/race/serial_lost_update_fixed.c
    no race or deadlock in 25 schedules; exhaustive: no race or deadlock on all 24 states
      every run that ended matched the serial outcome t0=[i64 2]; t2=[i64 0]
```

Only what is marked is compared, so a value the entry points do not
promise (an approximate counter) stays out of the marks. Threads are
numbered in creation order, as in a schedule, so the check assumes `main`
starts them in a fixed order. A data race still ends its run unless
`-conc-after-race` is given.

Trials alternate two schedulers (#435). A uniform trial picks the next
thread at random among those that can move, so a short thread almost
never runs after a long one's 60th step. A PCT trial gives each thread a
random priority and demotes the running thread at up to two random
steps, so the short thread runs late when the long one is demoted there.
`-engine random` keeps the uniform scheduler alone, `-engine pct` the
PCT one alone. A search that finds nothing says what it covered:
`examples/llvm/race/late_short.c` is a 90-write refresh against a
one-step watchdog that spoils it only during the last third (the
exhaustive search of `-engine all` finds it at its 4th run).

```
$ leanhunter llvm -engine random examples/llvm/race/late_short.c
    no race or deadlock in 2000 schedules (0 stuck, 0 out of fuel)
      61 distinct (uniform); most steps per thread: t0 185, t1 3
$ leanhunter llvm -engine pct examples/llvm/race/late_short.c
    conc: model explicit on a schedule at trial 11 (pct depth 3) (188 steps), at @main#6 (examples/llvm/race/late_short.c:52)
    -> confirmed poc: examples/llvm/race/late_short.c:52: int main(void): Assertion `!spoiled' failed.
```

The concurrent search has two bounds. `-fuel` bounds one thread's step,
the blocks it runs between two thread operations (default 100000). The
code after a program's last thread operation is one step: a check of a
whole register file after the joins, or a driver polling a status
register. The scheduling steps of a run have a bound of their own,
100000. When trials run out of fuel before the end, the summary says how
many, where, and what to raise; the property behind the bound was never
checked there (#437, `examples/llvm/race/long_tail.c`):

```
$ leanhunter llvm -fuel 5000 examples/llvm/race/long_tail.c
    inconclusive: none of 2000 schedules ran to the end (0 stuck, 2000 out of fuel)
      2000 of 2000 ran out of fuel before the end (out of fuel in a thread step from @main#0 (examples/llvm/race/long_tail.c:35)): raise -fuel (now 5000)
```

When no schedule ran to the end, because every one ran out of fuel or got
stuck on an operation the model does not support, the headline says
`inconclusive`, not `no race or deadlock` (#456): nothing was checked past that
point. So does a search where only some schedules got stuck (#485),
since those may be just the ones that fail: `inconclusive: 503 of 2000
schedules stuck on an op the model does not support (below); no race or
deadlock in the 1497 that ran to the end`. The `stuck` lines after it name the
operation.

The per-function search keeps 5000 as `-fuel`'s default, and prints the
same line when its trials run out.

A deadlock is a failure like any other (#498): when every thread is
blocked and `main` has not returned, the search reports it with the
schedule that led there and what each thread waits for. A run where
`main` returned with a thread still blocked is not one: the exit ends
that thread, and the summary only counts such runs. The replay runs the
real program on the schedule, and the shim keeps watching once the
schedule is used up. Then a lock, join or `lht_await` polls, and when
every thread that has not returned waits in one and none ends for
200 ms, the run prints `LHT_DEADLOCK:` with each thread's wait and exits
with 87, which confirms the deadlock. A deadlock on another failure's
schedule leaves that replay inconclusive (`poc_deadlock`).
`examples/llvm/race/kernel_cancel_deadlock.c` holds a lock across
`cancel_work_sync()` of a work that takes it, and `abba.c` takes two
locks in opposite orders:

```
$ leanhunter llvm examples/llvm/race/kernel_cancel_deadlock.c
    conc: model deadlock on a schedule at trial 19 (exhaustive) (15 steps), at all threads are blocked: thread 0 at threadJoin (examples/llvm/race/lht_kernel.h:598), thread 1 at lock (examples/llvm/race/kernel_cancel_deadlock.c:17)
    -> confirmed LHT_DEADLOCK: every thread is blocked after the schedule: thread 0 joins thread 1; thread 1 waits for a lock;
```

Before, the search only counted deadlocks, and its headline (`no race in
30 schedules (3 deadlocks); exhaustive: no race on all 29 states`) read
as a certificate. A thread joined twice is undefined behaviour at the
second join (#497, `double_join.c`): glibc and ASan abort there. A join
of a handle no thread was created under (a copy of the `lht_thread_t`,
say) gets the run stuck rather than certified, since the model names a
thread by the address of its handle. A program where no two threads
can ever run at once says `exhaustive: one interleaving only`, not
`no race on all 0 states`.

A schedule on which the program fails without a data race is a finding
too (#427): an `abort()` or failed assertion in `main` after the joins,
or a memory error, that only that interleaving reaches. This is how an
atomicity violation shows. Each access to a device register behind a bus
lock is atomic, so nothing races, but a read-modify-write of the register
outside the subsystem's lock can drop a bit an op set under it. The
property is the program's own: `main` checks the final state and aborts
when it is wrong.

```
  main (concurrent)
    conc: model explicit on a schedule at trial 19 (15 steps), at @main#2 (examples/llvm/race/lost_update.c:74)
    -> confirmed aborted on the model's schedule (exit 134)
```

Its replay follows the model's schedule. The real program
(`-DLHT_REPLAY`, under ASan and UBSan) runs with `LHT_SCHEDULE` set to
the thread of each step, and the shim lets a thread run only on its
turns. A step starts at a thread operation (thread start, create, join,
lock, unlock) and runs to the next, as a step of the model does. The
schedule is saved as `schedule.txt` in the PoC directory, so
`LHT_SCHEDULE="$(cat schedule.txt)" ./poc` reruns it. The run confirms the
finding when it fails the same way, and is spurious when it does not.
"The same way" is checked (#499): a sanitizer report confirms only when
it names the model's kind (`heap-use-after-free` for `use_after_free`,
a failed assertion for `explicit`, a UBSan `runtime error` for
`undefined_behavior`, and so on) or puts the error on the model's
failure line. A report of another kind at another line, such as UBSan
in one thread while the model failed at an `abort()` in `main`, leaves
the verdict inconclusive (`poc_other_failure`), with the report and its
line quoted. An abort with no report quotes the program's last line
before it, labelled as its output (`aborted on the model's schedule
(exit 134); its last output: ...`). The replay builds keep every frame
(`-fno-optimize-sibling-calls`), so a work function whose last act is a
`free` stays in ASan's "freed by" stack.
A schedule the program cannot follow (another build's, such as the plain
build's schedule on a fixed one, or a model step the real code does not
take) stops the run instead of hanging it (#440). While the schedule
lasts only the thread with the turn runs, so when it waits for a lock
that is held, joins a thread that has not finished, or the turn falls to
a thread not yet created or already returned, nothing can go on. The
shim then prints why and exits with status 86, and the verdict is
inconclusive (`schedule_not_followed`):

```
LHT_SCHEDULE: step 4: thread 1 waits for a lock that is held; the schedule does not apply to this program
```

A turn that reaches no thread operation in `LHT_SCHEDULE_GRACE` seconds
(10 by default; a thread operation the shim does not see, such as a raw
`pthread_mutex_lock`) stops the same way.
`examples/llvm/race/lost_update.c` is that shape: an interrupt path
writes a control register back from a stale read while an op sets its
enable bit under the subsystem lock.

The search stops at the first data race, so a failure that the race
itself leads to is not looked for. `-conc-after-race` (#430) records the
first race and keeps searching. The search then ends at the first
schedule that fails some other way and reports both, each with its own
schedule and replay: the race under ThreadSanitizer, the failure on
`LHT_SCHEDULE`. A lost wakeup is the shape: a transfer starts the device,
then re-arms the completion the device signals, then waits. The re-arm
races with `complete()`, and if the device completes in between, the
wait times out on a finished transfer:

```
  main (concurrent)
    conc: model data race at trial 0, data race on object 1 at [65576]: thread 1 reads it (lost_wakeup.c:32), thread 0 wrote it (lost_wakeup.c:36), neither ordered before the other
    -> confirmed WARNING: ThreadSanitizer: data race
    conc: model explicit on a schedule at trial 1 (pct depth 1) (9 steps), at @main#1 (lost_wakeup.c:70)
    -> confirmed aborted on the model's schedule (exit 134)
```

With `-engine exhaustive`, a search that went on after a race and found
nothing else says so for every schedule (#488): `no other failure after
the race; exhaustive: on all 12 states`. Under `-engine all` the
exhaustive part has a quarter of the trials; when it stops there with a
race and nothing else, the sampling trials still look for what follows
the race, and a search that finds nothing more says the exhaustive part
was cut short (#503): `no other failure in 12 schedules after the race;
exhaustive search: stopped after 3 runs (3 states); -engine exhaustive
raises the budget`.

`-conc-each-failure` (#503) goes further: the search goes on past every
failure, a race, an assertion, a memory error or a deadlock, and
reports each distinct one once (its kind and the places its message
names), with the shortest schedule met for it and its own replay. A
search that stops at the first failure can report the rarer of two:
`examples/llvm/race/each_failure.c` frees a buffer a worker writes
through after dropping the lock, and checks a count the worker may not
have made yet:

```
$ leanhunter llvm -engine exhaustive -conc-each-failure examples/llvm/race/each_failure.c
    conc: model data race at trial 13 (exhaustive), data race on object 6 at []: thread 0 frees it (each_failure.c:44), thread 1 wrote it (each_failure.c:28), neither ordered before the other
    -> confirmed WARNING: ThreadSanitizer: data race
    conc: model explicit on a schedule at trial 1 (exhaustive) (13 steps), at @main#1 (each_failure.c:50)
    -> confirmed aborted on the model's schedule (exit 134)
    another failure (-conc-each-failure):
    conc: model use_after_free on a schedule at trial 12 (exhaustive) (8 steps), at @worker#1 (each_failure.c:28): LeanHunter.LLVM.Op.store
    -> confirmed ==2==ERROR: AddressSanitizer: heap-use-after-free
    3 distinct failures in 16 schedules; exhaustive: on all 15 states
```

The default search reports the use after free alone.

A race the code has always had and that is not under test (an unlocked
statistics counter) still stops the search before the property is
checked. `-conc-accept-race` names such races, separated by `;`:
`a.c:10,b.c:20` waives a race between those two lines (either way
round), `a.c:10` any race with an access at that line (a location
matches the access's own line or a call site it was reached through,
#490). A place can also be a line range, `a.c:10-14`, or a function,
`a.c:fill`, which stands for its lines (#503): `a.c:fill,a.c:30`
waives every race between the writes in `fill` and the `memcpy` at line
30 in one entry. The search goes on past them, so the property can be certified,
and the summary names what was accepted
(`examples/llvm/race/accept_race.c`):

```
$ leanhunter llvm -engine exhaustive -conc-accept-race accept_race.c:21 examples/llvm/race/accept_race.c
    no race or deadlock in 13 schedules; exhaustive: no race or deadlock on all 12 states
      with races accepted as known (-conc-accept-race): accept_race.c:21
```

With no such schedule, the race is reported alone, followed by `no other
failure in N schedules after the race`. `examples/llvm/race/lost_wakeup.c`
and `lost_wakeup_fixed.c` (re-armed before the start) are the pair. The
device's start is followed by `lht_preempt()`. A step runs from one
thread operation to the next, so without that call the start and the
re-arm are one step, and the device can never run between them. A doorbell
or other MMIO write that starts a device is such a point in the kernel.

Kernel code keeps the kernel's names: `examples/llvm/race/lht_kernel.h`
defines `mutex_*`, the spinlock forms (`spin_lock`, `_bh`, `_irq`,
`spin_lock_irqsave`, and the `raw_*` aliases), read-write locks and
semaphores, `atomic_t`/`atomic_long_t` with `atomic_read`, `atomic_set`,
`atomic_add`/`_sub`/`_inc`/`_dec` and their `_return`/`_and_test` forms,
`atomic_fetch_*`, `atomic_xchg` and `atomic_cmpxchg`, the bit operations
(`set_bit`, `clear_bit`, `change_bit`, `test_bit`, their `test_and_`
forms, the non-atomic `__` forms and `DECLARE_BITMAP`),
`READ_ONCE`/`WRITE_ONCE`, `smp_load_acquire`/`smp_store_release` and the
fences, on top of the same markers, so a function copied out of a driver
needs no edit to its synchronisation. Sleeping and spinning locks are
both the shim's exclusive mutex (interrupt context is not modelled);
read-write locks are the same mutex, which only removes interleavings
among readers. An atomic read-modify-write (`atomic_inc_return`,
`test_and_set_bit`) is one scheduling point and then its load and store
in one step, so no update is lost (#504; `kernel_bitops.c` takes a
one-time flag and tickets from two threads and holds). `kernel_late_store.c` is `late_store.c` in those names, a
store after `mutex_unlock` racing a read under `mutex_lock`, and
`kernel_spin.c` keeps a `WRITE_ONCE` and a `READ_ONCE` under
`spin_lock_irqsave` and shares an `atomic_t`; it is race-free. A driver
function can be copied verbatim under `#line` directives, so the report
names the driver's own `file.c:LINE`; a model of ov8865's post-unlock
`state->streaming` store against its suspend and resume readers, copied
under `#line` directives, lives in the Linux checkout's `race-lab/`.
`kernel_saa6588.c` is the same shape with a spinlock instead of a mutex:
`saa6588_i2c_poll()` stores `data_available_for_read` after
`spin_unlock_irqrestore`, racing `read_from_buf()`'s write to the same
field under `spin_lock_irqsave`; both the Linux driver's own names.
Build a kernel model with `-cflags -fno-strict-overflow` as the kernel
is built, so a signed overflow is a wrong value, not undefined behaviour
(above).

The header also has the primitives kernel models used to hand-roll, each
in the model and the replay build (#436). The header's comments say what
each keeps of the kernel.
- **A scheduling point**: `lht_preempt()` (in `lht.h`; `cond_resched()`
  and `schedule()` here). A thread's code between two thread operations
  is one step of the model, so a window the kernel can be preempted in
  (after an unlock, between an unlocked load and its use) needs one.
  `kernel_preempt.c` calls through an ops pointer copied under a lock
  after the unlock, while another thread frees the table: found only with
  the `cond_resched()` there, and confirmed by ASan on the schedule.
- **A point after every unlock** (#502): `-conc-preempt unlock` puts a
  scheduling point right after each unlock, in the model and the replay
  (it compiles both with `-DLHT_PREEMPT_UNLOCK`), so a fix check does not
  depend on remembering `lht_preempt()` after each unlock.
  `unlock_window.c` reads an entry after dropping the lock that guards
  it while another thread unlinks and frees it. The default search
  reports the race on the free (a free writes the whole object, #509);
  with `-conc-preempt unlock -conc-after-race` it also finds the use
  after free behind it, which ASan confirms on the schedule. The option multiplies the states of a
  search, so it is not the default: the 26 examples the exhaustive
  search certifies stay certified with it, with 1x to 6.5x the states
  (median about 2.5x; 36 to 186 for `kernel_cancel_deadlock_fixed.c`,
  5587 to 36222 for `kernel_stale_timeout_fixed.c`). Use it for a fix
  check.
- **A point before every atomic access** (#509): atomic accesses never
  race, so with two of them in one step the conflict would be neither
  interleaved nor reported: a store after a thread create would always
  come before the new thread runs. Every `lht_atomic_load`/
  `lht_atomic_store`, and so `lht_kernel.h`'s `atomic_t` operations and
  `smp_load_acquire`/`smp_store_release`, is preceded by a scheduling
  point, in the model and the replay. `atomic_window.c` resets a word
  with an atomic store right after starting a worker that stores to it:
  the search finds the schedule on which the worker runs first, confirmed
  in the replay. The 26 certified examples stay certified, with 1x to
  5.3x the states (median 1x; 3 to 16 for `kernel_waitqueue_fixed.c`).
  C11 atomics (`atomic_load`, `_Atomic`) get no point, as the replay has
  no hook there. `-cflags -DLHT_ATOMIC_NO_PREEMPT` keeps an atomic access
  inside the step, as before.
- **A free is a write** (#509): `free` and `realloc` write the whole
  object for the race detector, as for ThreadSanitizer, so an access not
  ordered before the free races with it. Before, a read after an unlock
  and a free in another thread were reported by neither the race detector
  nor, without a scheduling point between them, the search. The replay
  confirms such a race by ThreadSanitizer's `data race` (the access came
  first) or its `heap-use-after-free` (the free came first, as on a
  loaded or one-CPU machine).
- **Device registers** (#502): `readl`/`writel`, `readq`/`writeq`,
  their `_relaxed` forms and `ioread32`/`iowrite32` are one atomic access
  each, so two threads touching a register are not reported as a race;
  `readb`/`readw`/`writeb`/`writew` are one plain volatile access. Each
  register access is a scheduling point, since another thread or an
  interrupt can run between any two of them. `kernel_mmio_window.c`
  acknowledges an event in its handler by reading the enable register and
  writing it back, while the disable path writes 0 and waits for the
  handler: the search puts the write between the handler's read and write,
  and main's check fails on that schedule in the replay too.
  `-cflags -DLHT_MMIO_NO_PREEMPT` keeps a thread's register accesses
  between two thread operations in one step; the same model is then
  certified.
- **Sleeps** (#473): `msleep`, `msleep_interruptible`, `ssleep`,
  `usleep_range`, `fsleep` above 10 us, `schedule_timeout*` and
  `might_sleep` are that scheduling point. The replay really sleeps and
  then yields at the same point, so a model's schedule still applies. In
  the kernel another thread, or the device's interrupt, runs during every
  sleep: a register write, a sleep for the device and a read of the
  result are three steps, and another thread can come between them.
  `udelay`, `ndelay` and `mdelay` busy-wait and stay inside the step. A
  scaffold's stub for a transfer that sleeps (I2C, SPI, regmap on a
  sleeping bus, a firmware call) should end with `lht_preempt()` too.
  `kernel_sleep_window.c` selects a channel, sleeps and reads the result
  while a second reader selects its own: every access is one bus
  transaction, so nothing races, and the search finds the schedule on
  which main reads the other channel (confirmed on the schedule).
  `kernel_sleep_window_fixed.c` holds the lock across the three steps and
  holds. `-cflags -DLHT_SLEEP_NO_PREEMPT` makes a sleep a delay again, as
  it was before; the same model then cannot see the window.
- **Races with every access locked** (#474): two shapes that neither
  ThreadSanitizer nor a lock rule reports, found by the search through
  the property `main` checks. A *stale generation*:
  `kernel_stale_timeout.c` arms a timeout work per request and returns
  without cancelling it, so the instance armed for request 1 can still be
  pending when request 2 starts (the second arm is a no-op) and fails
  request 2. The property is that a step of request k never changes the
  outcome of request k+1; the fix keeps the generation of the armed
  timeout and checks it in the work (`kernel_stale_timeout_fixed.c`,
  exhausted with `-engine exhaustive`). A *split critical section*:
  `kernel_split_section.c` reads a mode under the lock, drops it for a
  bus transfer that sleeps, retakes it and writes the mode from its
  earlier read, losing a bit another caller set meanwhile. The property
  is that the value written equals a fresh read under the lock; the fix
  re-reads after retaking it (`kernel_split_section_fixed.c`).
- **Sequence locks** (#398): `seqlock_t` (`read_seqbegin`/
  `read_seqretry`, `write_seqlock` and its `_bh`, `_irq`, `_irqsave`
  forms, `read_seqlock_excl`, `read_seqbegin_or_lock`) and `seqcount_t`
  with the `seqcount_LOCKNAME_t` types (`read_seqcount_begin`/`_retry`,
  `write_seqcount_begin`/`_end`). The shim keeps the read attempt no
  writer overlapped, the one whose result the kernel uses: a read section
  waits for the writers and holds them off, and its retry returns 0, so a
  reader's plain reads are ordered with the writes instead of reported.
  Readers do not exclude each other, nor do a bare seqcount's writers,
  which need their own lock. `kernel_seqlock.c` (two writers, a reader
  that checks for a torn pair) exhausts; `kernel_seqcount_writers.c`,
  whose writers skip the lock, races. What a failed attempt does before
  its retry is not modelled.
- **Preemption and interrupt disabling** (#398): `preempt_disable`/
  `enable`, `local_irq_disable`/`enable`/`save`/`restore`,
  `local_bh_disable`/`enable`, `get_cpu`/`put_cpu`, `irqs_disabled` and
  the per-CPU accessors (`DEFINE_PER_CPU`, `this_cpu_*`, `per_cpu_ptr`,
  one instance). By default the model is SMP: these protect nothing
  against another thread or an interrupt handler, so code that relies on
  them alone is reported (`kernel_irqoff.c`, confirmed), and the enables
  are scheduling points. `#define LHT_UP` before the include gives one
  CPU, the model of per-CPU data: an interrupt-disabled section (also
  `spin_lock_irq`/`_irqsave`) excludes hard handlers and the other
  threads' disabled sections, and a preemption-disabled one excludes the
  other threads' but not a hard handler. Both nest, keyed on `lht_self()`
  (the running thread's number). `kernel_irqoff_up.c` exhausts;
  `kernel_preempt_up.c`, preemption only, races with the handler.
- **RCU's read side**: `rcu_read_lock`/`unlock` (and `_bh`, `_sched`)
  count open sections, `synchronize_rcu` waits until none is open,
  `rcu_dereference` is an acquiring load and then a scheduling point,
  `rcu_assign_pointer` a releasing store. `kernel_rcu.c` frees after
  `synchronize_rcu()` and holds over 2000 schedules;
  `kernel_rcu_early_free.c` frees at once and is a confirmed
  use-after-free. `call_rcu`, `kfree_rcu` and `rcu_barrier` (#504) run
  the callback, or the free, on a thread of its own after
  `synchronize_rcu()`: `kernel_call_rcu.c` reads inside the read-side
  section while the updater hands the old object to `kfree_rcu`, and
  holds; a read after `rcu_read_unlock()` races with the free.
- **`guard()` and `scoped_guard()`**: on `__attribute__((cleanup))`, for
  `mutex`, the spinlock forms, `read_lock`/`write_lock`,
  `rwsem_read`/`rwsem_write` and `rcu`. `kernel_guard.c` stores a field
  after a `scoped_guard` block and reads it under `guard(mutex)`: a
  confirmed race.
- **Interrupts**: `request_irq`, `request_threaded_irq` and their `devm_`
  forms register handlers on lines 0 to `LHT_NR_IRQS - 1` (4 by default,
  with up to 2 `IRQF_SHARED` actions a line). The model's device thread
  raises a line with `lht_irq_fire(irq)`, which runs the hard handlers and
  then each threaded handler that was woken. `synchronize_irq`,
  `disable_irq`, `disable_irq_nosync`, `enable_irq`, `free_irq` and
  `devm_free_irq` wait as the kernel's do, and `IRQF_ONESHOT` keeps the
  line masked until the threaded handler returns; a line requested with
  `IRQF_NO_AUTOEN` starts disabled. An interrupt fired while
  the line is disabled is lost, not kept pending. `lht_irq_fire_all()`
  raises every line that has an action at that point (a generated
  harness's interrupt source, #396). `kernel_irq.c` tears
  down with `disable_irq()` and holds; `kernel_irq_nosync.c` uses
  `disable_irq_nosync()` and frees the buffer the threaded handler counts
  into, a confirmed race. Run the remove path in a thread of its own, as
  these do: `main`'s code between creating the device thread and joining
  it is one step, which no handler can split.
- **Clocks** (#514): `struct clk` with `clk_prepare_enable`,
  `clk_disable_unprepare`, `clk_prepare`/`clk_unprepare`,
  `clk_enable`/`clk_disable`, `__clk_is_enabled` and
  `clk_get_rate`/`clk_set_rate`, counting enables (a scaffold with clock
  stubs of its own defines `LHT_NO_CLK` before the include). A
  device frozen while its clock is gated raises its line with
  `lht_clk_irq_fire(clk, irq)`: it waits until the clock runs and keeps it
  running while the handlers run, so an event pending when the driver
  gated the clock lands after the next enable, and never while the clock
  is off. A device that changes registers on its own brackets that with
  `lht_clk_gate_wait(clk)` and `lht_clk_gate_done(clk)`. A handler fired
  this way must not gate its own clock. In `kernel_clk_gate.c` runtime
  suspend gates the clock and frees the handler's buffer, and resume
  enables the clock before it allocates a new one: the old job's late
  interrupt races with resume (confirmed). Allocating first holds, which a
  device firing at any point (`lht_irq_fire`) could not show.
- **Workqueues** (#465): `INIT_WORK`, `queue_work`, `schedule_work`,
  `mod_delayed_work` and the delayed forms run each queued instance on a
  kworker thread of its own, created at queue time. A pending work is not
  queued twice; one queued while it runs runs once more afterwards, never
  alongside itself. `cancel_work_sync` drops a pending instance and waits
  for a running one, after which the work can be queued again;
  `disable_work_sync` also refuses later queues until `enable_work`;
  `flush_work` and `flush_workqueue` wait. The shim never touches a work
  after a cancel returns or after its function starts, so a work may free
  its own container. A delay is not modelled (the work may run at any
  point after it is queued). `system_wq` and `alloc_workqueue` queues run
  works concurrently; an ordered queue (`alloc_ordered_workqueue`,
  `create_singlethread_workqueue`) runs one at a time in queue order
  (#504): `kernel_ordered_wq.c` puts a transfer work and its timeout work
  on one ordered queue, and holds; on `alloc_workqueue` the two race.
  End `main` with `lht_work_drain()`, which waits for every instance (a
  kworker never joined is a thread leak to ThreadSanitizer).
- **Timers** (#504): `hrtimer_setup`/`hrtimer_init`, `hrtimer_start`,
  `hrtimer_cancel`, `hrtimer_try_to_cancel`, and `timer_setup`,
  `mod_timer`, `add_timer`, `del_timer`(`_sync`), `timer_delete`(`_sync`)
  and `timer_shutdown`(`_sync`). A timer is a work whose callback may run
  at any point after it is started (the expiry is not modelled); the
  `_sync` deletes and `hrtimer_cancel` wait for a running callback, the
  others do not, and `hrtimer_try_to_cancel` returns -1 while it runs.
  `kernel_hrtimer.c` frees a buffer after `hrtimer_try_to_cancel()`, a
  confirmed race with the callback; with `hrtimer_cancel()` it holds.
- **Tasklets** (#396): `tasklet_setup`, `tasklet_init`,
  `DECLARE_TASKLET`(`_DISABLED`, `_OLD`), `tasklet_schedule`
  (`tasklet_hi_schedule`), `tasklet_disable`(`_nosync`), `tasklet_enable`,
  `tasklet_kill` and `from_tasklet`. A tasklet is a work whose callback
  runs at any point after it is scheduled, never alongside itself; one
  scheduled while disabled runs after the enable that ends the disabling,
  and `tasklet_disable` and `tasklet_kill` wait for a running callback.
  `kernel_harness_tasklet.c` kills its tasklet before it frees the
  interrupt that schedules it, a confirmed use after free.
- **Devres** (#465): `devm_kzalloc` (and `devm_kmalloc`, `devm_kcalloc`),
  `devm_add_action`, `devm_add_action_or_reset`, `devm_request_irq`,
  `devm_request_threaded_irq` and `devm_work_autocancel` register their
  release on one device's list; `lht_devres_release()` runs it last
  registered first, as the driver core does after `.remove()`. An unbind
  thread calls `.remove()` and then `lht_devres_release()`.
  `kernel_work.c` disables the interrupt and cancels the work in
  `.remove()`, and holds; `kernel_work_requeue.c` only cancels, so an
  interrupt before devres frees the line queues the work again and it
  runs on the freed chip, a confirmed use after free;
  `kernel_work_devm_order.c` registers `devm_work_autocancel` after the
  interrupt, so devres cancels first, the same use after free;
  `kernel_work_self_free.c` frees the container from the work and holds.
- **Completions** (#487): `init_completion`, `complete`, `complete_all`,
  `reinit_completion`, `try_wait_for_completion`, `completion_done`,
  `wait_for_completion` and its `_timeout`, `_interruptible`, `_killable`
  and `_io` forms. `wait_for_completion` blocks on the count through
  `lht_await` (below). The timeout of `wait_for_completion_timeout` is the
  schedule's choice: when nothing is there at the first look, the wait is
  a scheduling point, and if still nothing is there after it the wait
  reports the timeout. So a waiter that gives up and the late
  `complete()` that follows are on some schedule. `kernel_completion_stale.c`
  shares one completion between requests: request 1 times out, its late
  reply completes it, and request 2 takes that completion and reads
  request 1's reply (confirmed on the schedule).
  `kernel_completion_stale_fixed.c` re-arms the completion per request and
  drops a reply for another request, and is exhausted.
- **Wait queues** (#487): `wake_up` (and `_all`, `_interruptible`) change
  the queue's generation; `wait_event(wq, cond)` waits for it to change
  while `cond` is false, so no wake-up is lost between the check and the
  wait, and `wait_event_timeout` gives up at a point the schedule chooses.
  `cond` is read as written: the caller orders it with a lock, as in the
  kernel. `kernel_waitqueue.c` writes the data after the wake-up, a
  confirmed race; `kernel_waitqueue_fixed.c` writes it first and holds.
- **Lists** (#487): `struct list_head` and the kernel's operations and
  iterators, the reverse, `_continue` and `_from` ones included (#504). `list_del` poisons the entry, and the checks of
  `CONFIG_DEBUG_LIST` run: a corrupt `list_add` or a double add, a
  `list_del` of a deleted entry, and an iteration that advances from an
  entry `list_del`ed meanwhile (where the kernel follows `LIST_POISON1`)
  call `lht_list_corrupt()`, which aborts. `kernel_list_unlinked.c` pins
  an entry, drops the lock to sleep and advances after retaking it, while
  a remover unlinks the entry: confirmed on the schedule.
  `kernel_list_unlinked_fixed.c` marks a pinned entry dead instead and
  holds.
- **xarray** (#487): up to `LHT_XA_SIZE` (8) entries per array, with
  `xa_store`, `xa_erase`, `xa_insert`, `xa_cmpxchg`, the `__xa_` forms
  under `xa_lock`, and `xa_load`, which reads without the lock as the
  kernel's RCU lookup does and ends with a scheduling point.
  `kernel_xarray_lookup.c` uses a looked-up entry while another thread
  erases and frees it, a confirmed use after free;
  `kernel_xarray_lookup_fixed.c` looks up and uses it under `xa_lock`.
- **`lht_await(p, v)`** (in `lht.h`, #487): waits while the `int` at `p`
  equals `v`, the one blocking primitive besides a lock and a join, under
  the completions and wait queues. The model reads the word without
  making an access, so a waiter that sees it change still needs a lock or
  an atomic to be ordered after the writer; a wait nothing can end is a
  deadlock. In the replay a free-running timeout polls for up to
  `LHT_TIMEOUT_US` microseconds (1000) before giving up.

A real kbuild build never calls `lht_kernel.h`'s names: `mutex_lock` and
the `spin_lock`/`spin_unlock` family stay real, out-of-line, exported
calls all the way to the kernel's own `kernel/locking/{mutex,spinlock}.c`
(confirmed against bitcode compiled straight from `ov8865.c` and
`saa6588.c` by naming their `.o` target to `make` directly and re-running
its final `-c -o x.o` as `-emit-llvm -c -o x.bc`, with no source edit;
`leanhunter lockdom -kbuild` now does exactly this). So the LLVM
frontend also recognises `mutex_lock`/`mutex_unlock`,
`pthread_mutex_lock`/`pthread_mutex_unlock`, and the whole
`_raw_spin_lock*`/`_raw_spin_unlock*` family by name, the same way it
recognises the shim's `__lht_*` markers, without a header swap or an edit
to the driver's own source (#395); `_raw_spin_unlock_irqrestore`'s flags
argument is read but not passed on, since the model has no IRQ state to
restore. `kernel_symbol_mutex.c` and `kernel_symbol_spin.c` are
`kernel_late_store.c`/`kernel_spin.c`'s races with no shim at all,
declaring `mutex_lock`/`mutex_unlock` and
`_raw_spin_lock_irqsave`/`_raw_spin_unlock_irqrestore` themselves. Two
things this does not cover, both checked against the real kernel source
rather than assumed: `atomic_t` on x86-64 (`arch_atomic_read`/`_set`/...)
is `static __always_inline` and compiles to a plain volatile load or
store with no call left to recognise; and `pthread_create`/`pthread_join`
can't share the shim's handle-is-an-address scheme, because `pthread_t`
is passed to `join` by value, not by address. A function this
recognition makes `Concurrent` with no `main` in the same model prints
that it synchronises itself and is not searched, rather than vanishing
from the report. For a C source, `leanhunter harness` (below, #396)
writes the `main` that runs it on a thread; for bitcode alone there is no
such generator yet.

Not modelled yet: condition variables, fences (`lht_fence` forwards to the
replay only; accesses ordered by a fence alone can be reported as a race),
and thread identity beyond a handle's address. A thread may lock a mutex it
already holds: recursive and plain mutexes are not distinguished.

#### A harness from the driver's tables (#396)

A driver model without a `main` of its own gets one from
`leanhunter harness <driver.c>` (`-o out.c` writes it to a file that
`#include`s the source), or from `leanhunter llvm -harness <driver.c>`,
which writes it into the workspace and searches it. The generator reads
the source through clang's AST, with `-cflags` as for `llvm`, and finds
the entry points the kernel calls in other execution contexts:

- the driver's `probe` and `remove` (`remove_new`, `disconnect`), members
  of a `struct *_driver`;
- the members of its `file_operations` (`read`, `write`,
  `unlocked_ioctl`, `poll`, ...), its `dev_pm_ops`, and of any other
  table of callbacks it initialises (`device_attribute` `show`/`store`,
  `iio_info`, `rtc_class_ops`, ...);
- the callbacks it registers at run time: interrupt handlers
  (`request_irq` and its forms), works and timers (`INIT_WORK`,
  `timer_setup`, `hrtimer_setup`) and tasklets.

The `main` it writes probes the device, with one thread firing every
requested interrupt line (`lht_irq_fire_all()`) from before the probe,
so a handler can run as soon as its line is requested. After a probe
that succeeds, each ops-table member runs on a thread of its own, the PM
callbacks on one thread (each suspend, then its resume), and each file
operation on a thread of its own against one file that `open` opened.
Another thread unbinds the device: `remove()`, then
`lht_devres_release()`. The file operations race with the unbind (a
character device outlives it until the last close, which the harness
runs at the end); the ops-table, sysfs and PM threads end before it, as
the driver core and most subsystems drain them (`-race-teardown` races
them too, `-no-teardown` leaves the unbind out). Works, timers and
tasklets run when the code queues them, and `lht_work_drain()` runs those
still queued at the end, after the unbind. The callbacks of
`rtc_class_ops`, `v4l2_ctrl_ops`, `watchdog_ops`, `hwmon_ops`,
`regulator_ops`, `pwm_ops` and `iio_buffer_ops`, which their subsystem
serialises, run under a lock of the harness's per table.

A parameter gets a value by its type: the probe's device for its own
type (and its `struct device` member for a `struct device *`), the
table's entry for a parameter of the table's type (a `show`'s
`attr`), a zeroed object per other struct type, a buffer holding `"1"`
for a `char *` and 1 for the length after it, 0 for other numbers. These
are a starting point: an `ioctl` gets command 0, so edit the harness for
the case at hand (`-entries f,g` keeps only those entries). A source that
includes only `lht.h`, with kernel stubs of its own, gets the same
threads without interrupts, devres or the drain.
`kernel_harness_tasklet.c` is a driver with no `main`: the generated
harness confirms its use after free, and `kernel_harness_tasklet_fixed.c`
holds on all 8059 states. Over the private kernel models, the generator
writes a harness that compiles for each of the 169 (with their own `main`
renamed away for the check).

#### Finding races in a whole tree (#397)

A tree the size of the kernel is too big to compile, model and search
function by function, so finding candidates there is a two-stage funnel
instead. Stage 1, `scripts/race-funnel.sh <dir-or-file>...`, is a cheap,
whole-tree, no-compilation scan (Coccinelle): it flags a struct field
written with no lock held after an `unlock()` earlier in the *same*
function, and accessed elsewhere under one -- the "drops the lock and
keeps writing" shape, high recall and high false positives on it by
design, since it cannot see the real control flow (on a real kernel
tree, 37,389 `.c` files, `-j4` runs it in 16m43s). It does not flag a
writer that never takes any lock at all in its own function (the lock
lives in a different caller or sibling function instead, the far more
common real-world shape per #406's eval -- 0 of 5 real write-side
KCSAN bugs there have an unlock-then-write in one function) or a
`++`/`--`/compound-assignment write (only `X->fld = ...;` is matched);
both are tracked as #408. Stage 2 re-checks each flagged write with
the real control-flow graph: a forward "must" dataflow over basic blocks
decides whether some lock is actually held on every path reaching it
(`internal/frontend/llvm.CheckWrites`, `internal/frontend/llvm/lockdom.go`;
reachable as `leanhunter lockdom -query file:line[:field] <file.c|.ll|.bc>`,
which prints `race` when no lock dominates the write, `held` naming the
locks that do, or `not-found` when the line is not a store -- a read
can't be queried at all yet, #408). The dataflow
is intraprocedural, so before running it `CheckWrites` runs the file
through LLVM's own inliner (#404): a write in a small, non-recursive
helper always called under its caller's lock, or a caller that locks
only through a wrapper function the dataflow's fixed symbol table does
not recognise, is merged into the same function the dataflow walks, and
reported protected instead of a false `race`. SROA then promotes the
locals inlining leaves in memory, the kernel's scope-based
`guard(spinlock_irq)(&pool->lock)` above all: it keeps the lock pointer
in a one-field struct on the stack, which at -O0 hid the lock from the
dataflow (#411). A recursive helper or an
indirect (function-pointer) call is not inlined either, and keeps
today's conservative, undiagnosed treatment. Setting
`RACE_FUNNEL_CONFIRM=1` runs stage 2 automatically on each of stage 1's
candidates. By default it compiles the flagged file alone with plain
clang: this confirms a candidate whose file compiles standalone (an
example under `examples/llvm/race`, or a driver copied out under `#line`
directives as `kernel_late_store.c`/`kernel_saa6588.c` are), and prints
`unconfirmed` for one that needs its real build's generated headers
instead of aborting the scan; stage 1's candidate stands either way.
`RACE_FUNNEL_KBUILD=<tree>` (equivalently, `leanhunter lockdom -kbuild
<tree>`) closes that gap the way #395 showed: it names the file's own
`.o` target to `make`, which supplies the tree's generated headers and
configuration (and bypasses the `obj-$(CONFIG)` gating), then re-runs
the exact command kbuild recorded in its `.cmd` file with the final
`-c -o x.o` turned into `-emit-llvm -c -o x.bc`, at `-O0 -g`, so stage 2
reads the driver's own `file:line` from real kbuild flags (`make` is run
with `LLVM=1`, so the tree needs a clang 17+ and `opt` on `PATH`; `opt`
then runs `mem2reg` so a lock and its matching unlock see the same SSA
pointer). `<tree>` is a
configured kernel build tree -- in-tree, or an `O=` directory prepared
once with `make O=<tree> LLVM=1 defconfig modules_prepare`. A file that
still fails to compile is reported `unconfirmed`. On the v7.3.9 tree,
this path confirms `ov8865.c:2643` (the post-`mutex_unlock`
`state->streaming` store) and `saa6588.c:312` (the post-
`spin_unlock_irqrestore` `data_available_for_read` store) while calling
`saa6588.c:214`, the same field under the lock, `held`.

#### Lock disciplines: a race fix as a spec (#410)

Stage 2 answers one line at a time, and counts any lock as protection.
The property a race fix restores is wider and more precise: every access
to a field holds the one lock that guards it. A `.locks` file writes that
down, one rule per line, with the comment lines above a rule as its doc:

```
# SpecMcIfcCount: candidate c001. mc_ifc_count changes only under mc_lock.
SpecMcIfcCount: write inet6_dev.mc_ifc_count guarded_by inet6_dev.mc_lock in ipv6_mc_ifc.c
SpecPinCount: write perf_event_context.pin_count guarded_by perf_event_context.lock in perf_pin_count.c except main
```

`write`, `read` or `access` (both) says which accesses count; the field
is named by its struct, the lock by a field of a struct (of the same
struct or another, as `pool.lock` guards `pool_workqueue.stats`) or by a
global's name; `in` names the files, relative to the `.locks` file;
`except` names functions whose accesses do not count (initialisation
before any thread starts). `leanhunter lockdom -spec x.locks [-kbuild
<tree>] [-cflags ...]` compiles each file once, inlines as above, finds
every load and store whose address lies in the field, and runs the same
dataflow asking for the rule's own lock: `guarded`, `wrong-lock` (other
locks are held) or `unguarded`. It prints each rule `violated` (with each
access not under the lock, the function it is written in and the one it
was inlined into, the path that reaches it unlocked), `held`, `not-run`
(nothing to check: a struct the file's debug information does not
describe is reported, not taken as a hold) or `no-build`, and exits
non-zero when a rule is violated. An address is matched through the
debug layout: the struct and byte offset it lies at (from a typed
`getelementptr`, a global's type, or a pointer loaded from a member
whose type points to a struct) name the fields, so a field-0 lock the
inliner folded into its base, a lock reached through another struct's
pointer, a bitfield or a union member all resolve. `examples/llvm/race/kcsan/kcsan.locks`
holds a rule for each of #406's five write-side KCSAN bugs; each is
violated in the pre-fix file at the line the upstream fix changed and
holds in its `.fixed.c` twin.

The verdict is static: nothing replays it yet (a concurrent entry point,
#396, would let the model and ThreadSanitizer confirm it). Marked
(`READ_ONCE`/`WRITE_ONCE`) accesses and writes before an object is
published are not told apart yet (#413).

#### From a discipline to new races (#411)

A calibrated rule says what one fix restored, in its own files. Two ways
take it further.

**The same rule, wider.** `leanhunter lockdom -spec x.locks -scope <dir>`
also checks each rule on every `.c` file under `dir` that names its
struct (a word match, then the debug information decides), compiling
each once (through kbuild with `-kbuild`). This finds the classic
variant, the second writer the fix missed: an access found only in such
a file is marked `[beyond]`, and the summary counts them (`1 of 2
accesses ... not under ... (1 beyond the rule's files, 1 more files
scanned)`). A scope file that does not build is skipped and counted.

**Rules read off the code.** `leanhunter lockdom -infer [-reads] [-min n]
[-o out.locks] [-kbuild <tree>] <file.c|dir>...` asks the code itself
which lock guards a field, with no fix and no spec, in the manner of
Engler et al.'s "bugs as deviant behavior": it collects every field
access of every file with the locks held on every path to it, and for
each field takes the lock held on the most paths, counting each inlined
copy as one path (a helper written once and called with and without the
lock is the commonest real shape). A field gets a rule when some write
(with `-reads`, some access) is not under that lock; any access under it
counts as evidence, so a reader that locks says the setter should too.
A field with a lock held on every path, readers' included, gets none:
that lock already orders them, whichever is held most.
Fields are joined by struct type across all the files given, not by
name within one file as stage 1 does (#408). The output is a `.locks`
file, each rule with its evidence and its deviant paths as its doc,
ranked by the share of paths under the lock, with files relative to the
output file:

```
# inferred: inet6_dev.mc_ifc_count under inet6_dev.mc_lock on 1 of 2 paths; not at ipv6_mc_ifc.c:32 (write, mld_ifc_stop_work via down_thread)
InferInet6DevMcIfcCount: write inet6_dev.mc_ifc_count guarded_by inet6_dev.mc_lock in ipv6_mc_ifc.c
```

so `lockdom -spec` (with `-scope`) checks the candidates as written. On
#406's five pre-fix files, inference finds every discipline of
`kcsan.locks`, each with the racing line among its deviant paths; in the
fixed twins, the only deviant paths left are `main`'s initialisation,
before any thread starts. Not taken as a field: a lock's own bytes, a
field whose type is a lock or an atomic (or a struct that is one), and
a pointer field that leads to the lock; not taken as a path: an access
to a stack object, or to one an allocator call in the same function
returned (written before it is published; a rule checked with `-spec`
still covers both) (`pwq->pool` read to reach `pool.lock`).

A function the inliner leaves alone (recursive, too big, or called
through a pointer) is a path of its own, and its locks at entry are
those every caller holds at every call the file shows (#415): a greatest
fixpoint over the file's call graph, which covers recursion. A call
through a pointer counts as a call of every function of that type whose
address goes only into direct calls or into a read-only table internal
to the file, the shape of an ioctl handler table; a pointer parameter
into which every such call passes a stack object or a fresh one is
unshared too (the output struct a handler fills). A function that is
exported, or whose address escapes (to a registration call, say), has
callers the file does not show: its body is still a path, with no locks
at entry, and is marked `callers not seen`; a line also reached from a
caller the file does show takes that caller's locks only, and a rule
with a deviant from a seen entry ranks first. A struct embedded by value
in another (a `list_head`, an event carried in a cell) is no unit of
locking of its own, named as it is through many owners, and gets no
rule, unless it has a lock of its own: a port in a device's array of
ports, with its own mutex, keeps its rules (#421). Lock calls take
the kernel's sleeping-lock variants too (`mutex_lock_nested`,
`_interruptible`, `_killable`, `down_read`, `down_write`, the
`_raw_read`/`_raw_write` lock calls). A lock that is its struct's
first member is locked through the bare struct pointer
(`spin_lock(&priv->lock)` is `spin_lock(priv)`), often one loaded
from a `void *` member such as `netdev_priv()`'s; such a pointer is
named by the struct its own field accesses index, or by the source
variable `llvm.dbg.value` binds it to (#422), so the lock keeps its
name and carries from callers into the helpers they call under it.
The other known noise is #413's.

On a real tree, through kbuild, `lockdom -infer -kbuild <tree>
sound/core/seq` reads 26 files of a current kernel in about ten minutes
and ranks 29 candidate rules (71 before #415's callers and components,
116 before #411's unshared filters). Read by hand, the thirteen
rules with a deviant from a seen entry, ranked first, hold one
inconsistent locking: `snd_midi_event_decode` checks and sets
`dev->lastcmd` under `dev->lock`, but the two decoders it reaches
through its `extra_event` table (`extra_decode_ctrl14`,
`extra_decode_xrpn`) set it with no lock. The rest are a port filled
out of `snd_seq_create_port` before `snd_seq_insert_port` publishes it
(#413's case), a union member written before its client is published,
writes another lock orders (`pool->size`/`room` under
`client->ioctl_mutex`, `preferred_resolution` under `q->timer_mutex`),
rules from a single locked path (`seq_oss_chinfo`, `midi_version`), and
handlers whose other caller, `call_seq_client_ctl`, serves kernel
clients only, objects the user ioctl path never reaches. Below them,
every deviant has callers not seen: event cells handed from one owner's
list to another's, functions called from another file
(`snd_seq_timer_open`, under `q->timer_mutex` in `seq_queue.c`).
On six files of `sound/core` (`timer.c`, `control.c`, `pcm*.c`,
`init.c`), two minutes and 47 rules, the first ranked are a lock taken
only when a slave timer is linked to a master, an instance fresh from
`snd_timer_instance_new` (#413), writes another lock orders, rules
from two paths, and a lockless flag (`snd_ctl_file.subscribed`) read
under `read_lock`: no bug among them. Nothing here was reported
upstream.

### Specs in C

A spec is a C function that returns an `int`, non-zero when its property
holds, marked with clang's `annotate` attribute:

```c
#define SPEC __attribute__((annotate("leanhunter:spec")))

SPEC int spec_round_trip(uint8_t n) {
    char buf[4];
    format_u8(n, buf);
    return parse_u8(buf) == n;
}
```

The search treats a spec's 0 as a violation, as it treats undefined
behaviour. The replayed program prints `leanhunter: spec violated` and aborts
when the spec returns 0, which confirms it (`examples/llvm/spec.c`). A spec
says how the code is meant to be called, so it avoids the inputs that the
direct search of a function has to guess: `format_u8(n, out)` searched on
its own gets a one-byte `out` and overflows it, which the spec never does.

A spec that held (and, with `-fuzz`, that the fuzzer did not crash) is then
asked whether it catches a missing check (#338).
Each guard of the code it calls that leaves a function early (an error
`return`, a bound check) is dropped, and its comparison relaxed by one
(`n >= MAX` → `n > MAX`, `i < len` → `i <= len`); a mutant is caught when
an input makes it violate the spec (undefined behaviour, or a 0) and the
code itself holds on that input. The score is printed under the spec,
with the checks it misses (`-mutate=false` skips it):

```
  spec_decode_in_bounds
    no UB in 2000 trials (0 stuck, 0 out of fuel); exhaustive: no UB on all 40 inputs
    mutation: catches 4 of 5 missing checks (a guard dropped, a bound relaxed)
      survives: decode block 4 (examples/llvm/guard_mutants.c:27): guard dropped
```

In `examples/llvm/guard_mutants.c` the spec catches the array bound of a
decoder dropped or relaxed (CVE-2026-37457's shape) and the loop's bound
on the buffer dropped or relaxed, and not the end-of-list guard dropped,
whose absence only reads further within the buffer. A loop's own
condition counts as a guard; it is dropped only when the loop has another
way out. The score goes to `mutations/<property>.json` and to the
regression golden (`guard=4/5`).

`leanhunter agent` writes such specs when its target is a C file:

```bash
leanhunter agent -guidance docs/specs/cors.md -workspace out lib.c
```

It writes `leanhunter_specs.c` next to `lib.c`, prepending `#include "lib.c"`
so the specs see its static functions and types.

For a library of several files, give its public header and the
implementation files:

```bash
leanhunter agent -guidance prop.md -lib 'src/*.c' -cflags -Iinclude include/lib.h
```

The model reads the header, not the implementation. The specs include only
the header and call only the public API, which is what a caller can do. The
implementation is linked (`-lib`) into the model, the replay and the
fuzzer; `-cflags` are passed to every compilation. A violation whose
undefined behaviour is in a spec's own body (its arithmetic on its
parameters) is the spec's error, `ub_in_spec`, not a finding; the agent
gets those reports and one round to fix the specs. `-fuzztime` also runs
libFuzzer on the specs the model search did not settle. `-trials`,
`-seed`, `-engine` and `-exhaust-len` set the model search as on the Go
line (defaults 2000, 42, `all`, 3). When the specs need a daemon's own
set-up that the model cannot run (every trial "stuck" in the set-up
helper), the fuzzer is what checks them, and `-trials 20 -engine random`
saves the search's time and memory. It repairs the file until
clang accepts it, searches only the specs (`leanhunter llvm -specs-only`), and
writes its report to `out/agent/<key>/report.md`. It needs a build with the
LLVM tag. `scripts/llvm-regress.sh <ws>` runs every C
example and compares each function's outcome with
`testdata/regress/llvm.golden` (a confirmed finding with the model's panic kind, such as `use_after_free`), as CI's `llvm` job does (CI splits the examples over three jobs; `LLVM_SHARD=i/n` runs the `i`-th of `n` parts and checks only their lines, #495). The first build of `lean-llvm/` fetches VeIR and
compiles the part of it the dialect imports (under two minutes); later runs
reuse it. What is modelled so far is in
[docs/design.md §4.4](../docs/design.md).
