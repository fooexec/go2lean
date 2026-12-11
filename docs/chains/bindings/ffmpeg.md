# FFmpeg binding

[`ffmpeg.json`](ffmpeg.json) maps the catalog's slot classes to FFmpeg's
own features. It is deliberately small: a feature is listed only if the
scanner can see it in LLVM IR and a person has read the call site.

## What is instantiated

| class | FFmpeg features |
|---|---|
| `declared-length`, `declared-count`, `declared-dimension` | `avio_r8`, `avio_rl16/24/32/64`, `avio_rb16/24/32/64`, `bytestream2_get_*`, `bytestream_get_*`, `get_bits`, `get_bits1`, `get_bits_long`, `show_bits`, `get_ue_golomb*`, `get_se_golomb*`, `get_vlc2`, `get_symbol` |
| `bitstream-index` | the bit readers above; an id or selector they return |
| `packet-bytes` | **kind** `pointer-param`: every pointer parameter is a view of attacker memory |
| `side-data-field` | `av_packet_get_side_data`, `av_frame_get_side_data` |
| `helper-size-return` | `av_image_get_buffer_size`, `av_samples_get_buffer_size` |
| `copy-length` | `memcpy`, `memmove`, `memset`, `__memcpy_chk`, `__memmove_chk`, `__memset_chk` (and the `llvm.*` intrinsics) size argument; `avio_read` size argument; `init_get_bits8`/`init_get_bits` byte size; `av_image_copy_plane` byte width |
| `allocation-size` | `av_malloc`, `av_mallocz`, `av_realloc`, `av_fast_malloc`, `av_fast_realloc`, `av_fast_padded_malloc`, `av_fast_padded_mallocz`, `av_fast_mallocz`, `av_buffer_alloc`, `av_buffer_realloc`, `ff_get_encode_buffer`, `av_new_packet`, `av_packet_new_side_data` |
| `array-store`, `array-load` | **kind** `store`/`load`: a store or load through a `getelementptr` whose index is tainted |
| `string-read` | `strlen`, `strdup`, `av_strdup`, `strchr`, `strcpy`, `strcat` |
| `free` | `free`, `av_free`, `av_freep` |
| `remaining-bytes-check` | `bytestream2_get_bytes_left`, `get_bits_left`, `avio_feof`, `avio_size` |
| `overflow-safe-multiply` | `av_size_mult`, `av_malloc_array`, `av_calloc` |
| `dimension-check` | `av_image_check_size`, `av_image_check_size2`, `ff_set_dimensions`, `ff_set_dimensions_no_setting` |
| `range-check` | `av_clip*` |
| `reset-state` | `av_frame_unref`, `av_buffer_unref`, `av_packet_unref` |
| `terminator-check` | `av_strnlen`, `strnlen` |

Two choices are worth explaining.

**Pointer parameters are the fallback source.** Most of FFmpeg's bit
readers are `static inline` or macros. At `-O0` with
`-Xclang -disable-O0-optnone`, `av_always_inline` is still inlined, so a
called `get_bits` may not exist in the IR at all. The scanner therefore
seeds taint at every pointer parameter and propagates it through loads,
`getelementptr` and casts. A struct pointer such as `AVCodecContext *s` is
treated as attacker-influenced; that is over-tainting by design, and the
named guards and comparisons are what lower the score.

**`init_get_bits8` and `avio_read` are sinks, not just helpers.** The
classic FFmpeg bug initializes a bit reader or issues a read with a length
that the packet does not have. Treating the size argument of these calls as
a `copy-length` sink is what makes `media.declared-length-beyond-payload`
visible in the IR.

## Preparing the tree

The scanner compiles each file to IR; it does not build the library. It
needs the configured headers:

```sh
./configure --cc=clang --disable-everything --disable-asm \
  --enable-decoder=exr --enable-decoder=vvc --enable-demuxer=image2 \
  --enable-parser=mjpeg
```

`-I.` is in the binding's `cflags`, and `config.h`/`config_components.h`
come from `configure`. A file that needs another include root gets it on
the command line with `-cflags`.

Calibration on the EXR instance:

```sh
go run ./cmd/go2lean chain -repo /src/FFmpeg -at 26d3c81^ -cflags -I. libavcodec/exr.c
go run ./cmd/go2lean chain -repo /src/FFmpeg -at 26d3c81  -cflags -I. libavcodec/exr.c
```

The first run must report the `dc_count` source-to-store site; the second
must not. Both write to `out/chains`; use `-out` to keep the two runs
apart.

## Instances in this binding

| instance | chain | fix | what it was |
|---|---|---|---|
| `ffmpeg.exr-dc-count` | count-vs-destination-capacity | `26d3c81` | `dc_count` bounded by a loose maximum, not `dc_w*dc_h*3` |
| `ffmpeg.dhav-ref-point` | index-from-stream | `33ae6cda` | an `end_pos` derived from a trailing marker reads before the tail buffer |
| `ffmpeg.rv60-slice-size` | declared-length-beyond-payload | `4d4d171a` | slice offsets advance past the packet; the unvalidated size reaches `init_get_bits8` |
| `ffmpeg.gif-parser-boundary` | declared-length-beyond-payload | `8f66d46c` | a raw-stream parser walks past its bytes |
| `ffmpeg.tta-index-entry` | index-from-stream | `6a0cd529` | a seek table built from the header without a count check |
| `ffmpeg.hevc-thread-context` | stale-state-across-packets | `880dbe43` | frame-thread context reused across a change |
| `ffmpeg.dv-frame-offset` | dimension-vs-buffer | `2139e584` | profile lookup by logical dimensions |
| `ffmpeg.png-sub-filter` | leading-overread | `57ec555e` | `src - bpp` on the first row |
| `ffmpeg.buffersink-realloc` | unchecked-size-return | `041a6c36` | a reallocated pointer never published, then memset through null |
| `ffmpeg.openjpeg-component-count` | dimension-vs-buffer | `60ccb3fe` | component count changes after the frame is sized |

The fix hashes are the upstream commits the case's pre-fix checkout was
taken from (`git fetch --depth 2 origin <fix>; git checkout FETCH_HEAD^`).
For `ffmpeg.openjpeg-component-count`, the fix removed the affected
decoder; the vulnerable revision is its parent, `35b8b4f2`.

## Limits

- One function at a time. A source decoded in a header parser and consumed
  in a decode worker is two functions and needs the call graph (next).
- Pointer aliasing is not tracked. Two pointers to the same object are two
  SSA values; the taint follows the value, not the object.
- Function pointers are opaque. A sink reached through a dispatch table is
  not seen until the table is resolved (the property catalog's `llvm.md`
  has the same boundary).
- Assembly is not modelled. FFmpeg's x86 paths are outside the IR that C
  produces.
- The scanner reports a site, not a trigger. The trigger is the Lean
  model's job, and the replay's.
