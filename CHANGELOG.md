# Changelog

One entry a week, every Sunday ([how](docs/releases/README.md)). The full
notes of each release are in [docs/releases/](docs/releases/).

## Unreleased

`-conc-accept-race` waives known races in main's concurrent search, so a
property past a pre-existing race can be certified, and a complete
exhaustive search after `-conc-after-race` says that nothing else fails
on any schedule (#488).

The exhaustive search of the C concurrent machine hashes clocks by rank,
so a polling wait (lock, check, unlock, sleep) repeats its state and the
search ends; it ran on without end before (#489). `kernel_rcu.c`,
whose reader spins on the published pointer, is now exhausted (30
states) where it was only held.

A data race or panic in a callee of the C concurrent machine names the
call sites it was reached through (`helper.c:11, called from
drivers/demo/demo.c:402`), so a race in a scaffold's helper also points
at the code under test (#490).

The LLVM model takes stdio output as a no-op (`printf`, `fprintf`,
`puts`, ... and `stdin`/`stdout`/`stderr`), so a model that prints before
it aborts reaches the abort, and a concurrent search with any schedule
stuck on an unsupported op says `inconclusive`, no longer `no race`
(#485). `inttoptr` of an address in no object is a pointer that carries
it, so `(void *)(long)i` as a thread's argument round-trips (#486).

`lht_kernel.h` models completions (a timeout the schedule chooses), wait
queues, `list_head` with `CONFIG_DEBUG_LIST`'s checks and a poisoned
`list_del`, and a small xarray, over a new blocking primitive,
`lht_await` (#487, [usage](docs/usage.md)).

A function's locals end when it returns in the LLVM model: an access
through a pointer to one afterwards is `use_after_return`, confirmed by
ASan with `detect_stack_use_after_return=1`. A waiter that publishes a
reply slot on its stack and returns on a timeout is caught when the late
reply writes it (`kernel_dead_frame.c`); before, the model let the write
through. A race replay whose run on the model's schedule hangs or cannot
follow it is inconclusive, no longer spurious (#484).

Workspace records carry `"schema_version": "1"`, and the workspace a
`workspace.json` with it; a command refuses another version. Records
without one, from earlier builds, still read (#479,
[contract](docs/contract.md#version)).

Renamed from go2lean to leanhunter (#480, which named it countersign, and #481): the repository, the Go module
(`github.com/fooexec/leanhunter`), the command, the Lean packages
(`LeanHunter`, `LeanHunterLLVM`), the spec directives (`leanhunter:spec`,
`leanhunter:sequence`, ...), the environment variables (`LEANHUNTER_*`)
and the C shims (`lht.h`, `lht_kernel.h`, `LHT_*`, `lht_*`). The old names
are not accepted: a spec directive spelled with one (`go2lean:spec`,
`countersign:sequence`, ...) is an error naming its new spelling, and a
`GO2LEAN_*` or `COUNTERSIGN_*` variable a warning. Entries below keep the name of their time.

## v0.1.3 (2026-11-22)

The LLVM line finds defects in real C libraries (specs in C, typed inputs,
memory mode, libFuzzer, multi-file libraries; floats, `ctype`, `strtod`
modelled); the Go line's property catalog gains path normalization.
`go2lean symexec`, a bounded symbolic executor with Z3 that finds panics
fuzzing and the search reach with difficulty ([benchmark](docs/eval/symexec.md)),
and `go2lean zorya run|replay` for compiled programs. A QUIC conformance
harness (96 RFC 9000 rules against quic-go), specs written from an RFC's
complete rule set, and advisories of other QUIC and HTTP/3 implementations
turned into properties ([quic-go](docs/eval/quic-go.md)). The frontend no
longer treats a pointer the model built as an opaque handle. The proof judge
accepts a proof when only nanoda is killed for memory ([trust](docs/trust.md)).
73 defects in 30 projects, 44 new. [Notes](docs/releases/v0.1.3.md).

## v0.1.2 (2026-11-12)

The first installable release. [Notes](https://github.com/fooexec/go2lean/releases/tag/v0.1.2).
