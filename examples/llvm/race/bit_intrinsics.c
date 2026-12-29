// leanhunter-llvm-flags: -engine exhaustive
/* Bit intrinsics in a concurrent model (#500): a driver swaps the bytes
 * of a big-endian register value, reverses bits and rotates. Before,
 * llvm.bswap, llvm.bitreverse and llvm.fshr were unmodelled calls, read
 * as havoc, so main's check failed on a draw the real program never
 * makes, and the replay called it spurious with no reason. Each is now an
 * op of the model, and the search certifies the program.
 */
#include <stdint.h>
#include <stdlib.h>

#include "lht.h"

static lht_mutex_t mu;
static uint32_t reg = 0x11223344u;
static uint64_t wide = 0x0102030405060708ull;
static uint32_t seen32, rev, rot;
static uint64_t seen64;
static uint16_t seen16;

static void *reader(void *a) {
  (void)a;
  lht_mutex_lock(&mu);
  seen32 = __builtin_bswap32(reg);
  seen64 = __builtin_bswap64(wide);
  seen16 = __builtin_bswap16((uint16_t)reg);
  rev = __builtin_bitreverse32(reg);
  rot = __builtin_rotateright32(reg, 8);
  lht_mutex_unlock(&mu);
  return 0;
}

int main(void) {
  lht_thread_t t;
  lht_mutex_init(&mu);
  lht_thread_create(&t, reader, 0);
  lht_thread_join(&t);
  if (seen32 != 0x44332211u || seen64 != 0x0807060504030201ull || seen16 != 0x4433u)
    abort();
  if (rev != 0x22cc4488u || rot != 0x44112233u)
    abort();
  if (__builtin_popcount(reg) != 10 || __builtin_clz(reg) != 3 || __builtin_ctz(reg) != 2)
    abort();
  return 0;
}
