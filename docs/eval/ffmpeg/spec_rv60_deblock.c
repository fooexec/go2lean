#include <stdint.h>
#include <stdlib.h>
#include <string.h>

/* The decoder's own translation unit, so the static deblock functions and
   RV60Context are visible. The spec is compiled with the tree's cflags. */
#include "libavcodec/rv60dec.c"

#define SPEC __attribute__((annotate("go2lean:spec")))

/* The candidate: deblock_set_strength writes into top_str/left_str at an
   index computed from xpos, ypos and size, with no check of its own. The
   caller (deblock_cu_r) guarantees that a non-split coding unit fits the
   aligned frame: xpos + size <= awidth and ypos + size <= aheight, with
   size 8 or 16 and awidth/aheight aligned to 16.
   The property: under that caller contract, the function writes only
   inside the arrays rv60_decode_init allocated, of
   dblk_stride * (aheight >> 2) bytes each. */
SPEC int spec_rv60_deblock_caller_contract(int awidth, int aheight,
                                           int xpos, int ypos, int tsize) {
    if (awidth < 16 || awidth > 256 || (awidth & 15)) return 1;
    if (aheight < 16 || aheight > 256 || (aheight & 15)) return 1;
    if (tsize < 3 || tsize > 4) return 1;
    int size = 1 << tsize;
    if (xpos < 0 || ypos < 0) return 1;
    if (xpos + size > awidth || ypos + size > aheight) return 1;

    /* Only these four fields are read by deblock_set_strength; not zeroing
       the whole context avoids the unmodelled __memset_chk. */
    RV60Context s;
    s.awidth = awidth;
    s.aheight = aheight;
    s.dblk_stride = awidth >> 2;

    size_t n = (size_t)s.dblk_stride * (aheight >> 2);
    uint8_t *top = malloc(n);
    uint8_t *left = malloc(n);
    if (!top || !left) return 1;
    s.top_str = top;
    s.left_str = left;

    deblock_set_strength(&s, xpos, ypos, size, 0, 1);

    free(top);
    free(left);
    return 1;
}

/* Negative control: the same allocation and call, but only the entry check
   xpos < awidth / ypos < aheight — no CU-fit invariant. A call near the
   right or bottom edge must write outside the arrays; if the model does
   not report it, the positive spec above proves nothing. */
SPEC int spec_rv60_deblock_outside_contract(void) {
    const int awidth = 16, aheight = 16, xpos = 4, ypos = 12, tsize = 4;

    RV60Context s;
    s.awidth = awidth;
    s.aheight = aheight;
    s.dblk_stride = awidth >> 2;

    size_t n = (size_t)s.dblk_stride * (aheight >> 2);
    uint8_t *top = malloc(n);
    uint8_t *left = malloc(n);
    if (!top || !left) return 1;
    s.top_str = top;
    s.left_str = left;

    deblock_set_strength(&s, xpos, ypos, 1 << tsize, 0, 1);

    free(top);
    free(left);
    return 1;
}
