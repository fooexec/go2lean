# FFmpeg: attack chains, a calibrated CVE, and a HEAD scan (2026-12-11)

The first target of the attack-chain line: does a repository-free chain,
instantiated for FFmpeg, find a known defect at the revision before its
fix, and what does the same instantiation report on today's master? The
catalog and the version model are in [docs/chains](../chains/README.md)
and [versioning](../chains/versioning.md).

## Targets

| target | revision | how it was obtained |
|---|---|---|
| pre-fix EXR | `48342aa0750f` (parent of `26d3c81`) | `codeload.github.com/FFmpeg/FFmpeg/tar.gz/48342aa0...` |
| post-fix EXR | FFmpeg 4.4.git with the fix, and the same tree with the guard reverted | a local case checkout |
| master | `af226e21` (`9.1.git`) | `codeload.github.com/FFmpeg/FFmpeg/tar.gz/refs/heads/master` |

Each tree was configured with clang 20 and no assembly:

```sh
./configure --cc=/opt/homebrew/opt/llvm@20/bin/clang \
  --disable-everything --disable-asm --disable-doc --disable-programs \
  --enable-decoder=exr --enable-demuxer=image2
```

The scanner compiles one file at a time; it does not build the library:

```sh
go2lean chain -repo "$F" -at 48342aa -instances '' \
  -cflags "-I$F,-DHAVE_AV_CONFIG_H" -clang /opt/homebrew/opt/llvm@20/bin/clang \
  "$F/libavcodec/exr.c"
```

## Calibration: CVE-2021-33815 (EXR `dc_count`)

The fix (`26d3c81`, `avcodec/exr: More strictly check dc_count`) changed
the guard in `dwa_uncompress`:

```c
- if (dc_size > 0) {
-     if (dc_count > (6LL * td->xsize * td->ysize + 63) / 64)
+ {
+     if (dc_count != dc_w * dc_h * 3)
          return AVERROR_INVALIDDATA;
      av_fast_padded_malloc(&td->dc_data, &td->dc_size, FFALIGN(dest_len, 64) * 2);
```

`dc_w * dc_h * 3` is the destination's capacity. The old bound is
`6 * xsize * ysize / 64`, twice the capacity when `xsize = 8 * dc_w` and
`ysize = 8 * dc_h`, so a `dc_count` between the capacity and the old bound
passes the guard and overflows the allocation.

The scanner finds the source and the sink at both revisions, which is what
it is for; it does not claim the guard is sufficient:

| revision | candidate | source | sink |
|---|---|---|---|
| `48342aa` | `dwa_uncompress` at `exr.c:1069` | `dc_count`, the `AV_RL64(src + 72)` at line 1014 | `av_fast_padded_malloc` |
| `26d3c81` | the same site | the same | the same |

The difference is the guard, so it is checked by a spec and the Lean model,
not by the scanner. [`spec_exr_dc_count.c`](ffmpeg/spec_exr_dc_count.c)
states the property twice: once with the old guard, once with the fix.

```sh
go2lean llvm -workspace /tmp/exrws -specs-only -trials 500 -engine all \
  docs/eval/ffmpeg/spec_exr_dc_count.c
```

```text
spec_exr_prefix_guard
  exhaustive: model explicit at , inputs map[arg0:1 arg1:1 arg2:6]
```

With `dc_w = 1`, `dc_h = 1`, the destination holds `3`, the old guard
accepts `dc_count = 6`, and the property is false. The fixed spec
(`dc_count != dc_w * dc_h * 3`) holds: no input in the domain is reported.
So the chain, the binding and the guard model together reproduce the CVE's
mechanism.

**What is not confirmed.** The replay stage refused: macOS has no working
`bubblewrap`/`prlimit`, so the model's counterexample was not run under
AddressSanitizer. The verdict is the model's, not an ASan-confirmed one.
The spec is also a reduced statement of the guard arithmetic, not a spec
that calls `dwa_uncompress` on a crafted EXR context; the full-function
spec is the next step (it needs `av_fast_padded_malloc`, zlib and the DSP
function pointers modelled or linked).

## Version liveness

The tool answers liveness from the commit graph with
`git merge-base --is-ancestor`. This run had tarballs, not a full clone, so
the same ancestor question was asked through GitHub's compare API
(`GET /repos/FFmpeg/FFmpeg/compare/<fix>...<tag>`); `ahead`/`identical`
means the fix is in the tag, `behind`/`diverged` means it is not.

| instance | n4.4 | n5.0 | n6.1.7 | n7.1.6 | n8.0.4 |
|---|---|---|---|---|---|
| `exr-dc-count` (CVE-2021-33815) | affected | fixed | fixed | fixed | fixed |
| `dhav-ref-point` (CVE-2025-59729) | affected | affected | affected | affected | fixed |
| `rv60-slice-size` (trac 11289) | affected | affected | affected | affected | fixed |
| `buffersink-realloc` (trac 11392) | affected | affected | affected | affected | fixed |

At master `af226e21`, all ten instances' fix commits are ancestors
(`compare/<fix>...master` is `ahead` with `behind_by: 0`), so no known
instance is live. The scan below is therefore about siblings: the same
chain classes in code the known fixes did not reach.

A `diverged` result is only an approximation of "not fixed": the local
model also accepts a backport as another `fixed` event, which a single
compare cannot see. That is why the tool's answer over a real checkout is
the one the report prints, with `unknown` when a commit is missing.

## HEAD scan

Sixteen files across the decoders and demuxers that the chain catalog's
instances and the mined corpus name: fifteen in one batch, plus
`libavcodec/vvc/ps.c` separately (the `vvc_ps.c` path the older cases use
no longer exists in 9.1). Nine chains matched `-impact rce`
(memory-write), and the scan produced 123 candidates. The top of the
ranking, with what reading the site says:

| score | function | site | source → sink | reading |
|---|---|---|---|---|
| 93 | `pnm_encode_frame` | `pnmenc.c:49` | `av_image_get_buffer_size` → `ff_get_encode_buffer` | **guarded**: `if (size < 0) return size;` at HEAD; a false lead |
| 87 | `ac_uncompress` | `exr.c:905` | a header field → indexed store | the EXR block decoder; the caller checks block sizes; needs a spec |
| 87 | `b44_uncompress` | `exr.c:867`, `880` | a header field → store / `memcpy` | the destination is sized by the image, the source by `stay_to_uncompress`; needs a spec |
| 87 | `deblock_set_strength` | `rv60dec.c:1945` | a context field → indexed store | **spec held** under the caller's CU-fit invariant; the negative control is caught (below) |
| 87 | `decode_cu_r` | `rv60dec.c:1684` | a context field → indexed store | same; the recursive split bounds the coordinates |
| 87 | `progress_init` | `rv60dec.c:240` | a context field → `memset` size | a progress array sized from the frame; needs a spec |
| 87 | `decode_pps`, `decode_sps` | `vvc/ps.c:744`, `307` | a PPS/SPS field → indexed store | VVC parameter sets parsed from the bitstream; the unguarded index needs a spec |
| 72 | `tiff_unpack_strip` | `tiff.c:429` | a TIFF field → `init_get_bits8` size | a decoder read bound; a named guard is present |
| 67 | `demux_audio` | `ty.c:539`–`628` | a record field → `memcpy` / `av_new_packet` size | the TY demuxer of CVE-2026-65704; at HEAD the guards the fix added are present |
| 67 | `shorten_decode_frame` | `shorten.c:546`–`722` | a bitstream field → `memmove` / store | the decoder side of the same chain; a named guard is present |
| 62 | `rv60_decode_frame` | `rv60dec.c:2331` | a slice size → `init_get_bits8` | the sibling of trac 11289; a named guard is present |

The remaining candidates are the same few shapes in `pngenc`, `buffersink`,
`pnmenc`, `wavarc`, `dvbsub_parser`, and `tiff.c`. Most are encoder or
filter paths (a user-supplied output size, not a file), or carry a named
guard or a comparison near the source.

**No new vulnerability is confirmed by this run.** The unguarded decoder
candidates in `rv60dec`, `tiff` and `ty` are the next specs to write: each
needs a property over the array bound or the read length, then
`go2lean llvm` on the function with its context. The scanner's ranking is
not a verdict; the `pnmenc` false lead is the example of why the site has
to be read.

### Spec check: rv60 `deblock_set_strength`

The highest unguarded decoder candidate is an indexed store in
`deblock_set_strength` (`rv60dec.c:1945`). The function itself checks
nothing; the caller `deblock_cu_r` only enters a non-split coding unit
when it fits the aligned frame (`xpos + size <= awidth`,
`ypos + size <= aheight`), and `rv60_decode_init` allocates each array as
`dblk_stride * (aheight >> 2)` bytes. The scanner cannot see that
interprocedural invariant, so it reports the store as unguarded.

[`spec_rv60_deblock.c`](ffmpeg/spec_rv60_deblock.c) encodes the contract
and calls the real function with a real-sized allocation:

```sh
go2lean llvm -specs-only -memory -trials 5000 -engine random \
  -cflags "-I$F,-DHAVE_AV_CONFIG_H" docs/eval/ffmpeg/spec_rv60_deblock.c
```

```text
spec_rv60_deblock_caller_contract
  no UB in 5000 trials (0 stuck, 0 out of fuel)
```

The negative control in the same file drops the CU-fit invariant and calls
the function at `awidth = aheight = 16, xpos = 4, ypos = 12, size = 16`:

```text
spec_rv60_deblock_outside_contract
  random: model index_out_of_range at @deblock_set_strength#2: Go2Lean.LLVM.Op.store
  -> inconclusive
```

The model finds the out-of-bounds store when the contract is removed, so
the hold above is not vacuous; the replay is refused on macOS, so the
negative control is inconclusive rather than ASan-confirmed. The
conclusion for this candidate is **not a bug under the caller's
contract**. The next question is the caller: whether `deblock_cu_r`'s split
logic can violate the fit invariant, which is a spec over `deblock_cu_r`
and the CU tree, not over this store.

## Limits

- One function at a time. A source read in a demuxer and a sink in a
  decoder is two functions; the TY → Shorten chain is visible only as two
  separate sites.
- Pointer parameters are the fallback source, so a struct field that is a
  trusted internal dimension is indistinguishable from a parsed one. The
  ranking and the guard signals are what make the list readable.
- The replay stage needs Linux (bubblewrap, prlimit). On macOS the model
  runs and reports, but no counterexample is ASan-confirmed.
