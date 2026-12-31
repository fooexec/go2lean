#!/bin/bash
# Ground-truth regression for the LLVM line (#268): runs `leanhunter llvm` on
# every C example in examples/llvm (a library is its directory's spec.c,
# a concurrency example a program of its own under race/) and compares each
# function's outcome
# with testdata/regress/llvm.golden. An outcome is the replay's verdict
# (confirmed, spurious, ...) for a function where the search found
# undefined behaviour, "exhausted" when the exhaustive engine found none
# on its whole domain (for main's concurrent search: on every schedule,
# #471), and "held" when only the random search ran.
# Needs LLVM 18's development files and sanitizer runtime (llvm-18-dev,
# libclang-rt-18-dev) and the Lean toolchain.
# usage: scripts/llvm-regress.sh <workspace> [-update]
# LEANHUNTER_LLVM_TAGS overrides the build tags of leanhunter (llvm18): set it to
# "byollvm llvm18" with CGO flags for a static LLVM install that is not
# /usr/lib/llvm-18.
# LLVM_SHARD=i/n runs only every n-th example from the i-th (0-based) and
# checks their lines of the golden: CI splits the examples over two jobs
# (#495). -update needs the whole run.
set -euo pipefail
cd "$(dirname "$0")/.."
WS=${1:?workspace}
shard=${LLVM_SHARD:-0/1}
si=${shard%/*} sn=${shard#*/}
if [ "$sn" != 1 ] && [ "${2:-}" = -update ]; then
  echo "llvm-regress: -update needs the whole run, not LLVM_SHARD=$shard" >&2
  exit 2
fi
rm -rf "$WS"; mkdir -p "$WS"
go build -tags "${LEANHUNTER_LLVM_TAGS:-llvm18}" -o "$WS/lht" ./cmd/leanhunter
idx=-1
: > "$WS/names.txt"
for src in examples/llvm/*.c examples/llvm/race/*.c examples/llvm/*/spec.c; do
  idx=$((idx + 1))
  [ $((idx % sn)) = "$si" ] || continue
  name=$(basename "$src" .c)
  # A library of several files is a directory with a spec.c: name it after
  # the directory. A concurrency example under race/ keeps its file name.
  [ "$(basename "$src")" = spec.c ] && name=$(basename "$(dirname "$src")")
  echo "$name" >> "$WS/names.txt"
  # An example may ask for flags on its first line (the fuzzer's budget).
  flags=$(sed -n '1s|^// leanhunter-llvm-flags: ||p' "$src")
  start=$(date +%s)
  # shellcheck disable=SC2086
  "$WS/lht" llvm $flags -workspace "$WS/ws-$name" "$src" > "$WS/$name.log" 2>&1 || {
    echo "llvm-regress: leanhunter llvm failed on $src; log: $WS/$name.log"
    tail -20 "$WS/$name.log"
    exit 1
  }
  # Each example's time as it ends, so a run cut off by the job's time
  # limit still shows where the time went.
  echo "llvm-regress: $(( $(date +%s) - start ))s $name"
done
python3 - "$WS" > "$WS/outcomes.txt" <<'PY'
import glob, os, re, sys
ws = sys.argv[1]
out = []
for log in sorted(glob.glob(os.path.join(ws, "*.log"))):
    name = os.path.basename(log)[:-4]
    fn, seen, kind, guard = None, None, None, ""
    def flush():
        if fn is not None:
            # A confirmed finding carries the model's panic kind (#460):
            # the line holds the model's classification, not only the replay's.
            k = f" {kind}" if seen == "confirmed" and kind else ""
            out.append(f"{seen or 'none'} {name}.{fn}{k}{guard}")
    for line in open(log):
        m = re.match(r"^  (\S+)( \(concurrent\))?$", line.rstrip("\n"))
        if m:
            flush()
            fn, seen, kind, guard = m.group(1), None, None, ""
            continue
        # A spec's score on the mutants that drop a check (#338).
        m = re.match(r"^    mutation: catches (\d+) of (\d+) missing checks", line)
        if m and fn is not None:
            guard = f" guard={m.group(1)}/{m.group(2)}"
            continue
        m = re.match(r"^    (?!conc:)\S+: model (\S+) at ", line)
        if m and fn is not None and kind is None:
            kind = m.group(1)
            continue
        m = re.match(r"^    -> (\S+)", line)
        if m and fn is not None:
            seen = m.group(1)
            continue
        m = re.match(r"^    libfuzzer: no crash", line)
        if m and fn is not None and seen in (None, "held"):
            seen = "fuzzed"
            continue
        if line.startswith("    no UB in ") and fn is not None and seen is None:
            seen = "exhausted" if "exhaustive: no UB on all" in line else "held"
        if line.startswith("    no race or deadlock in ") and fn is not None and seen is None:
            seen = "exhausted" if "; exhaustive: " in line else "held"
        if line.startswith("    inconclusive: ") and fn is not None and seen is None:
            seen = "inconclusive"
    flush()
print("\n".join(out))
PY
golden=testdata/regress/llvm.golden
if [ "${2:-}" = -update ]; then
  cp "$WS/outcomes.txt" "$golden"
  echo "llvm-regress: $golden updated ($(grep -c . "$golden") functions)"
  exit 0
fi
# A shard checks the golden's lines for the examples it ran, in the
# golden's order; the whole run checks every line, so a line left for a
# removed example fails it.
if [ "$sn" = 1 ]; then
  cp "$golden" "$WS/expected.txt"
else
  python3 - "$golden" "$WS/names.txt" > "$WS/expected.txt" <<'PY'
import sys
names = set(open(sys.argv[2]).read().split())
for line in open(sys.argv[1]):
    if line.split()[1].split(".", 1)[0] in names:
        sys.stdout.write(line)
PY
fi
if diff -u "$WS/expected.txt" "$WS/outcomes.txt"; then
  echo "llvm-regress: $(grep -c . "$WS/expected.txt") functions as expected${LLVM_SHARD:+ (shard $shard)}"
else
  echo "llvm-regress: outcomes differ from $golden (- expected, + now)"
  exit 1
fi
