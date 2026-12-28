# Third run on unseen projects (2026-11-11)

Same protocol as the [first](first-run.md) and [second](second-run.md)
runs: `countersign run ./...` with the default flags and a one-hour cap, Go
1.26.6, in a clone of a project countersign had not been tried on. The tool was
`main` at `e1e6850` (#180). The two fixes below were made during the run,
and uuid was rerun after them.

| project | kind | time | properties | confirmed (listed) | spurious | inconclusive |
|---|---|---|---|---|---|---|
| [google/uuid](https://github.com/google/uuid) `2d3c2a9` | parsing, `crypto/rand`, time | 66 s | 80 | 7 (2) | 23 | 0 |
| [samber/lo](https://github.com/samber/lo) `6f5a63a` | generics, `x/text`, callbacks | 257 s | 99 | 18 (4) | 16 | 1 |
| [mattn/go-runewidth](https://github.com/mattn/go-runewidth) `99da427` | Unicode width tables | 357 s | 55 | 3 (0) | 6 | 0 |
| [blang/semver](https://github.com/blang/semver) `4487282` | version parsing | 152 s | 66 | 5 (4) | 0 | 0 |
| [robfig/cron](https://github.com/robfig/cron) `bc59245` | schedule parsing, goroutines | 37 s | 64 | 15 (7) | 2 | 7 |
| [oklog/ulid](https://github.com/oklog/ulid) `75921a7` | encoding, time, entropy | 91 s | 46 | 10 (2) | 1 | 1 |
| [mitchellh/go-wordwrap](https://github.com/mitchellh/go-wordwrap) `ecf0936` | text | 16 s | 2 | 0 | 0 | 0 |

Every run finished, well inside the cap. "Listed" counts the confirmed
findings the summary shows: a caller can reach them, or a spec fails.

## Fixed during the run

- **uuid did not load.** countersign writes a file that turns the package's fuzz
  targets into specs, and that file declared `countersignSink(...any)`. uuid's
  `go.mod` has no `go` line, so its language version is Go 1.16, where `any`
  does not exist, and the whole run failed. The helper now takes
  `...interface{}`.
- **A variable that tests swap was unknown.** uuid's `TestClockSeq` replaces
  `timeNow`, so the model did not know the value of `var timeNow = time.Now`.
  Without `-tests` no property runs a Test function, so such writes no longer
  count.

## What the findings are

- **semver.** `Versions.Less` and `Versions.Swap` index with arbitrary
  indices. `MustParse` and `MustParseRange` raise their documented panics.
- **cron.** `ParseStandard` slices to `[:-1]` (`parser.go:99`), and
  `NewParser` panics on an invalid option set. `Cron.Entries`, `Entry`,
  `Remove` and `Stop` are listed too, but they are not real findings. Each
  blocks on a `Cron` the test built field by field: running is true and the
  channels are nil. A caller gets a `Cron` from `cron.New`, which countersign
  does not take for its constructor, since it looks for `NewCron` or
  `newCron` (#186).
- **lo.** `Range` with a huge count fails in `makeslice`. `IntN`,
  `RandomString` and `Synchronize` panic on bad arguments, as they check.
- **uuid, ulid.** The `Must` functions raise their documented panics.

## Open

- **`recover`** (fixed, [#181](https://github.com/fooexec/countersign/issues/181):
  lo with `-generics` goes from 28 spurious findings to 12, all `x/text`).
  `lo.Try` calls its callback under a `recover`. In the model, `recover()`
  is always nil and a panic ends the run, so a nil callback gives 4
  spurious findings.
- **Interface-typed package variables** (fixed,
  [#182](https://github.com/fooexec/countersign/issues/182): uuid now has 0
  spurious findings). In uuid,
  `var rander = rand.Reader` starts as an unknown non-nil reader. The model
  never builds an initializer cell of interface type (#55), so
  `io.ReadFull(rander, …)` may fail there and `Must` panic: 23 spurious
  findings.
- **`golang.org/x/text`** ([#183](https://github.com/fooexec/countersign/issues/183)).
  lo's case conversions go through `cases` and `language`, where the model
  gets stuck (`Tag.Tag`) or guesses (`InheritanceMatcher.Match`): 10
  spurious findings.
- **Tables an init function fills, and very large arrays** (fixed,
  [#184](https://github.com/fooexec/countersign/issues/184): go-runewidth now
  has 0 spurious findings; `unicode.IsLetter` is exact, and lo's
  `SnakeCase` then stops in `x/text`, #183). go-runewidth's
  `joinerBits` is filled by `fillJoinerBits`, called from `init`, and its
  `strictWidthLUT` is 2.2 MB. lo's `unicode.Letter` is a `RangeTable` the
  model does not build. Together: 8 spurious findings.
- **The reason for a spurious finding.** Its diagnosis names the unmodelled
  calls the model chose results for, but not an assumption or a callee the
  model got stuck in. 47 of this run's 48 spurious findings came with no
  stated reason ([#185](https://github.com/fooexec/countersign/issues/185);
  fixed: such a verdict now lists the run's assumptions, in `run`'s output
  and in `summary.md`).
- **A constructor named `New`** (fixed,
  [#186](https://github.com/fooexec/countersign/issues/186): `cron.New` was
  recognised but skipped as variadic; it is now called with no options, and
  cron's 4 false findings and 7 inconclusive ones go). A package's `New`
  that returns its main type (`cron.New() *Cron`) is not taken for that
  type's constructor, so the type's methods run on receivers that no caller
  can build.

## Generic functions (`-generics`)

lo is almost all generic: 429 generic functions and types went unsearched,
and the first run checked 99 properties. `run` now instantiates each exported
generic function at simple type arguments (`int`, `string`, `float64`,
`bool`: the first its constraints accept) through a test-file wrapper, and
searches the wrapper.

| lo | before | with `-generics` |
|---|---|---|
| generic functions searched | 0 | 454 (lo 296, lo/it 155, lo/parallel 3) |
| properties | 99 | 554 |
| confirmed (listed) | 18 (4) | 261 (14, in 13 places) |
| spurious | 16 | 28 |
| time | 257 s | 335 s |

The new listed findings, all in generic functions:
- `DispatchingStrategyRoundRobin[int]` divides by zero on no channels.
- `FanIn[int]` and `SliceToChannel[int]` fail in `makechan` on a negative
  buffer size.
- `RangeFrom[int]` and `RangeWithSteps[int]` fail in `makeslice`.
- `ChunkEntries` and `ChunkString` raise their documented panics.

233 of the other confirmed findings call a nil callback. They are ranked
below tier 1 and only counted. The 28 spurious findings are `recover` (#181:
`Try` and `TryOr` and their instances, 16) and `x/text` (#183, 12).

