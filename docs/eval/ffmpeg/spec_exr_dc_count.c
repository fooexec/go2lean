#include <stdint.h>

#define SPEC __attribute__((annotate("go2lean:spec")))

/* The destination holds dc_w * dc_h * 3 elements.
   The pre-fix guard in dwa_uncompress was:
       if (dc_count > (6LL * xsize * ysize + 63) / 64) reject;
   with xsize = 8 * dc_w and ysize = 8 * dc_h.
   The spec returns 1 when the property holds: a count that passes the
   guard fits the destination. Its 0 is the counterexample. */
SPEC int spec_exr_prefix_guard(int64_t dc_w, int64_t dc_h, int64_t dc_count) {
    if (dc_w < 1 || dc_w > 8 || dc_h < 1 || dc_h > 8) return 1;
    if (dc_count < 0 || dc_count > 200) return 1;
    if (dc_count > (6LL * (8 * dc_w) * (8 * dc_h) + 63) / 64) return 1;
    return dc_count <= dc_w * dc_h * 3;
}

/* The fix: the guard requires the exact capacity, so every accepted count
   fits. This spec must hold. */
SPEC int spec_exr_fixed_guard(int64_t dc_w, int64_t dc_h, int64_t dc_count) {
    if (dc_w < 1 || dc_w > 8 || dc_h < 1 || dc_h > 8) return 1;
    if (dc_count < 0 || dc_count > 200) return 1;
    if (dc_count != dc_w * dc_h * 3) return 1;
    return dc_count <= dc_w * dc_h * 3;
}
