# The workspace contract

Each stage of leanhunter is a command that reads and writes records in a
workspace, a directory of JSON files (`-workspace`, default `out`). The
records are the interface between the stages, and between leanhunter and
whatever drives it: a person, a script, or an orchestrator (#479). This
page lists them as they are today (v0) and what is still missing before
they can be called a contract.

The Go types are in `internal/contract` (`contract.go`, `io.go`).

## Layout

| Path | Record | Written by | Read by |
|---|---|---|---|
| `models/<frontend>/<package>/report.json` | `ModelReport`: the package's Lean module and file, its parts and their SHA-256, one `ModelFunc` per function (modelled or not, and why), program-wide havoc sites | `compile` | `props`, `hunt`, `poc` |
| `models/…` (path in `Target.models`) | `ABI`: a function's Go signature mapped onto its model's parameters and results | `compile` | `hunt`, `poc`, `prove` |
| `targets/<id>.json` | `Target`: module, package, function, Go signature, the ABI path per frontend | `compile` | nearly every later command (`hunt`, `poc`, `prove`, `fuzz`, `calibrate`, `triage`, `agent`, `lockdom -spec`) |
| `properties/<id>.json` | `Property`: a claim about a target (kind, natural-language statement, precondition, the spec function it comes from, bounds, expected panic kind) | `props`, `agent`, built-in specs | `hunt`, `fuzz`, `calibrate`, `triage`, `summary` |
| `counterexamples/<id>.json` | `Counterexample`: the inputs, memory, objects and havoc values under which the model violates a property, the engine, the model's output and panic site, the schedule of a concurrent run | `hunt`, `llvm` | `poc`, `rank`, `summary` |
| `hunts/<property>.json` | `HuntRecord`: a property was searched, with a one-line summary and the counterexample if one was found | `hunt`, `llvm` | `run` (to resume), `calibrate`, `summary` |
| `mutations/<property>.json` | `MutationResult`: for a property that held, how many mutants of the code some input told apart | `hunt` | `agent` |
| `verdicts/<counterexample>.json` | `Verdict`: the replay's judgement (`confirmed`, `spurious`, `inconclusive`), how the PoC ran, what it observed, the probes it printed, the diagnosis, the rank tier | `poc`, `llvm`, `rank` | `run`, `rank`, `calibrate`, `summary` |
| `proofs/<property>.json` | `ProofResult`: a proof attempt's status, tactic, domain, assumptions and what the check trusts, with the judge's certificate | `hunt` (its prover engine; `prove` writes the file named by `-out`) | `summary` |
| `poc/<counterexample>/` | the PoC: the replay test or C harness, `bundle.json` with source hashes and `prepare.go` for a Go replay, `schedule.txt` and `serial.txt` for a C concurrent replay | `poc`, `llvm` | a person, the bundle's `prepare.go` |

Outside the workspace, the evidence and calibration commands write the
file named by `-o`:

| File | Written by | Read by |
|---|---|---|
| `evidence.json` | `mine` | `propose` |
| `candidates.json` | `propose` | `calibrate`, `triage` |
| `calibration.json` | `calibrate` | a person |
| `triage.json` | `triage` | a person |

The race-chain records (`catalog.json`, `instances.json`, read by `chain`)
are the only ones with a `schema_version` today (`internal/chain`).

## What is missing

These are the steps of #479 on the leanhunter side.

- **No version.** No workspace record carries a `schema_version`, so a
  reader cannot tell a record from an older build. Every record gets one,
  and a reader rejects a version it does not know.
- **The LLVM line writes part of the workspace.** `leanhunter llvm` writes
  counterexamples, hunt records, verdicts and PoCs, but no targets,
  properties or model reports: its property ids (`p_llvm_<key>_<func>_noub`
  and the like) name nothing on disk. Its concurrent results are free
  text: the exhaustive outcome (`exhaustive: no race on all N states`),
  the serial check (#472), the race pair and the consequence after a race
  (#430) are in the log and in `HuntRecord.summary`, not in fields; the
  stuck and out-of-fuel sites are only in the log.
- **One command for every stage on the LLVM line.** The Go line has
  `compile`, `props`, `hunt` and `poc`; the LLVM line runs them all in
  `llvm`, so a driver cannot rerun one stage.
- **`lockdom` writes no record.** Its verdicts (`-query`, `-spec`, `-infer`)
  are printed only.
- **`gaps/`.** The comment on `Workspace` names a `gaps/` directory for
  `ModelGap` records; nothing writes it. Model gaps are in
  `Verdict.diagnosis` and in the summary.
