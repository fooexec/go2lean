# Chains, defects and versions

The question this model answers: *I am on revision `X`; which attack chains
still exist there, and where?* A chain alone is a pattern; it becomes
useful for a version only when it is tied to a known defect, that defect's
fix, and the history between them.

The model has three records:

| record | lives in | what it says |
|---|---|---|
| **chain** | `docs/chains/catalog.json` | a repository-free pattern: source, transform, guard, sink |
| **binding** | `docs/chains/bindings/<target>.json` | how one target spells those classes (function names, argument roles) |
| **instance** | `docs/chains/instances/<target>.json` | a known defect as a chain, with the commits/versions that introduced and fixed it |

An instance is not the chain. Several instances can be the same chain, and a
chain can be checked on a target that has no instance at all (a sibling
project, or a function a fix did not reach).

## Saving a chain

A chain record is JSON, not prose in a database, for three reasons:

- it is reviewed like code, and a schema check catches a typo before a run;
- it diffs cleanly when a slot or an impact changes;
- the scanner reads it directly; there is no second source of truth.

The prose form is `docs/chains/README.md`, and the scanner's report names
the chain id. A chain carries no project name and no function name; the
slots name *classes*, and the binding is the only place a target's API
appears. That keeps one chain usable across FFmpeg, GStreamer, libheif or a
Go decoder without rewriting it.

A slot class is a small controlled vocabulary:

```text
source     declared-length, declared-count, declared-dimension,
           bitstream-index, packet-bytes, side-data-field,
           helper-size-return
transform  multiply, add-offset, subtract-header, shift, sign-convert,
           width-convert, unit-convert, round-up, round-down,
           advance-pointer, element-index
guard      remaining-bytes-check, range-check, overflow-safe-multiply,
           dimension-check, null-check, reset-state, return-value-check,
           terminator-check, alignment-check
sink       copy-length, allocation-size, array-store, array-load,
           string-read, index-deref, loop-bound, free
```

The binding maps a class to features. A source feature is a function name
whose result carries attacker data, or a kind (`pointer-param`: a pointer
parameter points into attacker-controlled memory). A sink feature is a
function name plus the argument role that is dangerous (`size_arg`), or a
kind (`store`: an indexed store). Guards are names the scanner treats as a
signal that the function checks something; they lower a candidate's score,
they do not prove the check covers the sink.

## Saving a defect

An instance's `defect` is the identity, not the evidence body:

```json
"defect": {
  "ids": ["CVE-2021-33815"],
  "kind": "advisory",
  "cwe": ["CWE-787"],
  "impact": ["oob-write"],
  "summary": "...",
  "references": ["https://github.com/FFmpeg/FFmpeg/commit/26d3c81..."]
}
```

`ids` may be a CVE, a GHSA, an OSV id, a project ticket (`FFmpeg trac
11289`), or a commit. The `bindings` object records how the defect
instantiated the chain in that project; it is prose, because it is read by
a person and by an LLM, not by the scanner. `verification` records the
revisions on which the chain must be present and fixed; `provenance` says
where the record came from and when.

## Saving versions

An instance's `ranges` use OSV's model unchanged: type `GIT`, `SEMVER` or
`ECOSYSTEM`, and events `introduced`, `fixed`, `last_affected`, `limit`.
For a C project that OSV records as a GIT range, the values are commit
hashes and `"0"` means the beginning of history. Reusing OSV's model means
an advisory can be converted without inventing a second semantics, and
`internal/advisory` already parses it.

The liveness of an instance at a target revision is answered from the
**commit graph**, not from a version string:

```text
target = git rev-parse <at>^{commit}
for each GIT range:
  introduced: "0"          -> affected
              <hash>       -> affected iff <hash> is an ancestor of target
  fixed:      <hash>       -> not affected iff <hash> is an ancestor of target
  last_affected: <hash>    -> affected iff target == <hash> or target precedes it
  limit:      <hash>       -> affected iff target strictly precedes <hash>
```

`git merge-base --is-ancestor` is the whole test. It handles a fix on the
release branch as well as one on master, because each fix is an event: a
backport is another `fixed` commit, and any one of them that is an ancestor
of the target marks the range fixed. It also handles a target that is a
commit, a tag (`n7.1`, `n7.1.1`) or a branch, and it does not care whether
the project uses semver, date versions or release names.

`SEMVER` and `ECOSYSTEM` ranges are answered only when the caller supplies
the target's version string (`-version`) and the instance lists it in
`versions`. A checkout has no semver order, and guessing one would be
worse than saying `unknown`.

There are three states, and the third one is the important one:

- `affected`: an affected range applies and no fix is in the target;
- `fixed`: every range is closed by a fix that is in the target;
- `unknown`: a commit named by a range is not in the checkout, or a version
  range needs a version string that was not given. **Unknown is not safe.**

A shallow checkout is the usual cause of `unknown`. `-fetch` brings the
missing fix commits (and their parents) into the checkout; it is the only
operation that writes to the target's repository. The report names the
missing commit, so a run never silently reports `fixed` because it could
not see the fix.

## The query, end to end

```sh
# Which known defects are still present at n7.1?
go2lean chain -repo /src/FFmpeg -at n7.1 -live -list

# One row per instance, one column per release line.
go2lean chain -repo /src/FFmpeg -matrix -tags n6.1,n7.1,n8.0

# Find memory-write candidates for every live-in-history chain at n7.1,
# then rank the sites in the source.
go2lean chain -repo /src/FFmpeg -at n7.1 -impact rce \
  -cflags -I. libavcodec/exr.c libavcodec/vvc/vvc_ps.c
```

`-matrix` uses the same `LiveAt` for each tag, so a column is `affected`,
`fixed` or `unknown` for the same ancestor reason as a single query. The
default columns are the `n<major>.<minor>` tags; a project with another
naming scheme names its tags with `-tags`. The matrix is the view for "I am
on version X": pick X's column, read the rows that say `affected`, and scan
those chains' sites in that checkout.

The run does four things:

1. resolves the target revision and prints the liveness table;
2. selects the chains (all matching `-impact`/`-chain`, or only live ones
   with `-live`);
3. instantiates each selected chain through the binding and scans the
   given files' LLVM IR for a source-to-sink site;
4. writes `out/chains/candidates.json` and `out/chains/summary.md`, ranked.

History liveness and code presence are deliberately separate. A fix commit
being absent from the target says the defect *may* be present; a rewrite
can have removed the code without that commit. The scan is what says the
instantiated source and sink still meet in the target. If the two disagree,
the report says so, and a person reads the site.

`-impact rce` selects chains whose harm is a memory write. A confirmed
write is a **precondition** for code execution, not proof of it; the report
labels it that way and never upgrades a crash to an RCE.

## Adding an instance

1. Pick the fix commit and, when known, the introducing commit.
2. Choose the chain that describes the mechanism, not the file.
3. Fill `bindings` with what the source and sink were in that project.
4. Set `verification.before` to the parent of the fix and `after` to the
   fix.
5. Run the chain on both revisions. The candidate must be present before
   and gone after. If it is not, the instance or the binding is wrong, and
   `calibrate` would reject it.

That last step is the same gate the property catalog uses: a spec (or here,
a candidate) that does not distinguish the vulnerable revision from the
fixed one is not evidence.
