# countersign: working rules

countersign turns Go packages into a Lean model, searches it for bugs, and
replays each candidate as a real `go test`. Keep the name countersign
(called go2lean until 2026-12-28; the private findings archive keeps its
name, `go2lean_findings`).

## Workflow

- Work on a feature branch and open a pull request into `main`; never push
  to `main` directly. Once CI is green and the PR mergeable, merge it and
  carry on with the next item; no need to wait for a go-ahead between PRs.
- Plans live in GitHub issues. The roadmap, its milestones and the periodic
  reviews are in fooexec/countersign#53. Every problem a run or an
  evaluation turns up becomes an issue under a milestone there.
- Evaluations find problems; development fixes them. They run at the same
  time: an evaluation uses a frozen build of the tool, so work on `main`
  does not change a run in progress, and after a fix the same cases are
  rerun to check it.
- Every PR updates the docs it affects, the README above all. Keep the
  README short (what it is, quick start, how it works, links); details go
  to the docs it links: `docs/usage.md`, `docs/pipeline.md`,
  `docs/validation.md` (ground-truth table, evaluations),
  `docs/reference.md` (supported Go, roadmap, counts), `docs/concurrency.md`.
- CI minutes are limited. Before pushing, run what CI runs and push once:
  `go vet ./...`, `go test ./internal/... ./cmd/countersign`,
  `PROVE=0 scripts/regress.sh <ws>` (update
  `testdata/regress/examples.golden` only for new or intended outcome
  changes), `scripts/sem-diff.sh <ws>` (the model against Go on Goose's
  semantics tests; `testdata/goosesem/expected.txt` lists the known
  disagreements), the `json-diff.sh` checks of the `models` job, and,
  when the LLVM line or the core changes, `scripts/llvm-regress.sh <ws>`
  (needs `llvm-18-dev`, `libclang-rt-18-dev`). The
  Lean proofs (`scripts/proofs.sh`, the `proofs` workflow) run on demand.
- Do not post to other projects' trackers (issues, PRs, comments) without
  the user's consent.

- Pick influential targets: widely imported libraries and tools (many
  dependents or stars, used by well-known projects), since a finding in
  a little-used one carries little weight.
- Evaluate only maintained projects: before picking a repository, check
  that it, and the fork a finding would be reported to, is not archived
  (a fork's status needs `fork:true` in a repository search).
- Verify a finding in an external project on its default branch (main or
  master, at HEAD); other branches need no check.

## Words

- The pipeline has three stages: the **compile stage** (Go to the Lean
  model), the **spec & search stage** (properties and the engines), the
  **replay stage** (counterexamples replayed as `go test`, with a PoC).
- Code, docs, commits and PRs are in English.

## Layout

- `internal/frontend/gossa` (compile stage), `internal/constraint`
  (spec & search stage), `internal/poc` and `internal/replay` (replay
  stage), `lean/Countersign` (the model's semantics and the engines).
- Design notes: `docs/design.md`, `docs/semantics.md`,
  `docs/concurrency.md`, `docs/limitations.md`, `docs/related-work.md`.
- Ground truth: `examples/`; GoKer evaluation: `scripts/goker.sh`.
