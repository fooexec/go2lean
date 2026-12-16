#!/bin/bash
# Stage 1 of the race-candidate funnel (#397): a cheap, whole-tree,
# no-compilation scan that narrows a C tree to a handful of race
# candidates, each a struct-member field stored unlocked somewhere and
# accessed under a lock elsewhere -- the shape ov8865's state->streaming
# and saa6588's data_available_for_read both have (#395, #398,
# examples/llvm/race/kernel_late_store.c, kernel_saa6588.c).
# Stage 2 (not implemented yet, #397) takes each candidate this prints,
# compiles the flagged file's own .o target to bitcode the way #395
# showed is feasible, and checks with IR-level lock-dominance whether
# every access is really covered -- the precise step that drops this
# stage's false positives.
# Needs Coccinelle's spatch, with OCaml scripting (spatch's own Python
# scripting was found broken in the environment this was built in).
# usage: scripts/race-funnel.sh <file-or-dir>...
set -euo pipefail
cd "$(dirname "$0")/.."
command -v spatch >/dev/null || { echo "race-funnel: spatch (Coccinelle) not found" >&2; exit 1; }

WRITE_RULE=scripts/race-funnel-unguarded-write.cocci
LOCKED_RULE=scripts/race-funnel-locked-field.cocci

files=()
for arg in "$@"; do
  if [ -d "$arg" ]; then
    while IFS= read -r -d '' f; do files+=("$f"); done < <(find "$arg" -name '*.c' -print0)
  else
    files+=("$arg")
  fi
done
[ ${#files[@]} -gt 0 ] || { echo "usage: $0 <file-or-dir>..." >&2; exit 1; }

found=0
for f in "${files[@]}"; do
  writes=$(spatch --sp-file "$WRITE_RULE" "$f" 2>/dev/null | grep '^WRITE' || true)
  [ -z "$writes" ] && continue
  locked=$(spatch --sp-file "$LOCKED_RULE" "$f" 2>/dev/null | grep '^LOCKED' || true)
  [ -z "$locked" ] && continue
  while IFS= read -r line; do
    loc=$(echo "$line" | awk '{print $2}')
    field=${line#*field=}
    matches=$(echo "$locked" | grep "field=${field}\$" || true)
    [ -z "$matches" ] && continue
    found=1
    echo "CANDIDATE: unguarded write at $loc (field=$field)"
    echo "$matches" | sed 's/^LOCKED /  racing locked access at /'
  done <<<"$writes"
done
[ "$found" = 1 ]
