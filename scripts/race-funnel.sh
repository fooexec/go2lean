#!/bin/bash
# Stage 1 of the race-candidate funnel (#397): a cheap, whole-tree,
# no-compilation scan that narrows a C tree to a handful of race
# candidates, each a struct-member field stored unlocked somewhere and
# accessed under a lock elsewhere -- the shape ov8865's state->streaming
# and saa6588's data_available_for_read both have (#395, #398,
# examples/llvm/race/kernel_late_store.c, kernel_saa6588.c).
# Stage 2 (#397) checks a candidate with IR-level lock-dominance,
# confirming it only when no lock is held on every path reaching the
# write -- the precise step that drops this stage's false positives. The
# analysis itself is internal/frontend/llvm.CheckWrites
# (internal/frontend/llvm/lockdom.go), reachable as `countersign lockdom`
# (cmd/countersign/lockdom.go). RACE_FUNNEL_CONFIRM=1 runs it on each
# CANDIDATE here. By default the flagged file is compiled alone with
# plain clang, which confirms a candidate whose file compiles standalone
# (every example under examples/llvm/race, or a driver copied out under
# #line directives as kernel_late_store.c/kernel_saa6588.c are). Set
# RACE_FUNNEL_KBUILD to a configured kernel build tree (in-tree, or an
# O= directory prepared with `make O=<dir> LLVM=1 defconfig
# modules_prepare`, with clang 17+ and opt on PATH) to compile a real
# kernel file the way #395 established instead: name the file's own .o
# target
# to make -- bypassing the obj-$(CONFIG) gating but still using the
# tree's generated headers and config -- then re-run the exact command
# kbuild recorded with -emit-llvm at -O0 -g (`countersign lockdom -kbuild`).
# A file that fails to compile either way is reported unconfirmed, not
# dropped: stage 1's own candidate still stands.
# COUNTERSIGN_LLVM_TAGS overrides the countersign build tags used by
# RACE_FUNNEL_CONFIRM (llvm18), as in scripts/llvm-regress.sh: set it to
# "byollvm llvm18" with CGO flags for a static LLVM install that is not
# found through llvm-config.
# A directory argument is handed to spatch's own --dir, which walks it
# in one process instead of one per file: Coccinelle's OCaml scripting
# is recompiled on every invocation (about 0.4s of fixed overhead), so a
# whole tree -- the point of this funnel -- needs few invocations, not
# one per file.
# spatch also has its own -j/--jobs worker pool (spatch --help's
# "concurrency" section): on a real kernel tree (gregkh/linux v7.3.9,
# 37,389 .c files) -j4 ran the unguarded-write rule over the whole tree,
# not just one subdirectory, in 16m43s wall-clock (42m31s of CPU time,
# so the workers do run in parallel, not just thread-serialised OCaml)
# -- against single-threaded's implied several hours. Default to the
# machine's core count; override with RACE_FUNNEL_JOBS for a shared box.
# Needs Coccinelle's spatch, with OCaml scripting (spatch's own Python
# scripting was found broken in the environment this was built in).
# usage: scripts/race-funnel.sh <dir-or-file>...
set -euo pipefail
cd "$(dirname "$0")/.."
command -v spatch >/dev/null || { echo "race-funnel: spatch (Coccinelle) not found" >&2; exit 1; }

JOBS=${RACE_FUNNEL_JOBS:-$(nproc 2>/dev/null || echo 1)}
WRITE_RULE=scripts/race-funnel-unguarded-write.cocci
LOCKED_RULE=scripts/race-funnel-locked-field.cocci

COUNTERSIGN_BIN=""
if [ -n "${RACE_FUNNEL_CONFIRM:-}" ]; then
  command -v go >/dev/null || { echo "race-funnel: RACE_FUNNEL_CONFIRM needs Go to build countersign" >&2; exit 1; }
  COUNTERSIGN_TMP=$(mktemp -d)
  trap 'rm -rf "$COUNTERSIGN_TMP"' EXIT
  COUNTERSIGN_BIN="$COUNTERSIGN_TMP/countersign"
  go build -tags "${COUNTERSIGN_LLVM_TAGS:-llvm18}" -o "$COUNTERSIGN_BIN" ./cmd/countersign \
    || { echo "race-funnel: building countersign -tags ${COUNTERSIGN_LLVM_TAGS:-llvm18} failed" >&2; exit 1; }
fi

targets=()
for arg in "$@"; do
  if [ -d "$arg" ]; then
    targets+=(--dir "$arg")
  else
    targets+=("$arg")
  fi
done
[ ${#targets[@]} -gt 0 ] || { echo "usage: $0 <dir-or-file>..." >&2; exit 1; }

writes=$(spatch --sp-file "$WRITE_RULE" -j "$JOBS" "${targets[@]}" 2>/dev/null | grep '^WRITE' || true)
[ -z "$writes" ] && { echo "race-funnel: no unguarded-write candidates" >&2; exit 1; }

# locked-field.cocci prints two flat, cheap-to-match streams instead of
# one combined "lock(E); <... X->fld ...> unlock(E);" pattern: that
# span search, with E unconstrained, explores every struct access at
# every nesting depth between lock and unlock, and on lock-heavy files
# (net/netfilter's shape) took 30s+ per file against this rule's ~0.2s
# median. LOCKRANGE gives each lock/unlock pair's two lines, FIELD every
# struct access; folded into the old "LOCKED file:line field=name" shape
# here, by line-range containment, in the time awk takes to do it.
locked=$(spatch --sp-file "$LOCKED_RULE" -j "$JOBS" "${targets[@]}" 2>/dev/null \
  | grep -E '^LOCKRANGE|^FIELD' \
  | awk '
    $1 == "LOCKRANGE" {
      split($2, parts, ":")
      file = parts[1]
      i = ++count[file]
      rstart[file, i] = parts[2] + 0
      rend[file, i] = parts[3] + 0
      next
    }
    $1 == "FIELD" {
      split($2, parts, ":")
      file = parts[1]
      line = parts[2] + 0
      split($0, fparts, " field=")
      field = fparts[2]
      for (i = 1; i <= count[file]; i++) {
        if (line >= rstart[file, i] && line <= rend[file, i]) {
          print "LOCKED " file ":" line " field=" field
          break
        }
      }
    }
  ' || true)
[ -z "$locked" ] && { echo "race-funnel: no locked-field candidates" >&2; exit 1; }

found=0
while IFS= read -r line; do
  loc=$(echo "$line" | awk '{print $2}')
  wfile=${loc%:*}
  field=${line#*field=}
  # Same file and same field name: a write in one file never pairs with
  # a lock in another just because a field of the same name exists there.
  matches=$(echo "$locked" | grep -F "LOCKED $wfile:" | grep "field=${field}\$" || true)
  [ -z "$matches" ] && continue
  found=1
  echo "CANDIDATE: unguarded write at $loc (field=$field)"
  echo "$matches" | sed 's/^LOCKED /  racing locked access at /'
  if [ -n "$COUNTERSIGN_BIN" ]; then
    wline=${loc##*:}
    lockdom_args=(lockdom -query "$wfile:$wline:$field")
    # A real kernel file needs kbuild's generated headers; #395's path
    # asks make for the file's own .o target and re-runs the recorded
    # command with -emit-llvm (countersign lockdom -kbuild).
    [ -n "${RACE_FUNNEL_KBUILD:-}" ] && lockdom_args+=(-kbuild "$RACE_FUNNEL_KBUILD")
    lockdom_args+=("$wfile")
    if verdict=$("$COUNTERSIGN_BIN" "${lockdom_args[@]}" 2>&1); then
      echo "  stage 2: $verdict"
    else
      echo "  stage 2: unconfirmed ($(echo "$verdict" | tail -1))"
    fi
  fi
done <<<"$writes"
[ "$found" = 1 ]
