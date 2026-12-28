// countersign-llvm-flags: -trials 50
/* A long step after the joins (#437): main checks a 128 x 16 register
 * file (2048 entries) against a snapshot once both threads are done, the shape
 * of a device model whose property reads back every register. That check
 * runs as one step of main, with no thread operation in it, so it meets
 * the bound on one thread's step (-fuel), not the bound on scheduling
 * steps: with the old step bound of 5000 every schedule ran out of fuel
 * and the property was never reached, whatever -fuel said (-fuel 5000
 * shows it now, and says where). The threads write under the lock, so the
 * program holds. 50 schedules: each runs some 10,000 blocks.
 */
#include "csn.h"

#define NR_UNITS 128
#define NR_REGS 16

/* Runtime bounds, as a driver reads them from the device: the loops are
 * not unrolled. */
static int nr_units = NR_UNITS, nr_regs = NR_REGS;
static csn_mutex_t mu;
static unsigned short regs[NR_UNITS][NR_REGS], before[NR_UNITS][NR_REGS];

static void *irq(void *arg) {
  (void)arg;
  csn_mutex_lock(&mu);
  regs[1][5] = 0x1000;
  csn_mutex_unlock(&mu);
  return 0;
}

int main(void) {
  csn_thread_t t;
  int u, r, bad = 0;

  csn_mutex_init(&mu);
  for (u = 0; u < nr_units; u++)
    for (r = 0; r < nr_regs; r++)
      regs[u][r] = before[u][r] = (unsigned short)(0x100 * u + r);
  csn_thread_create(&t, irq, 0);
  csn_mutex_lock(&mu);
  regs[0][5] = 0x0f00;
  csn_mutex_unlock(&mu);
  csn_thread_join(&t);

  /* Nothing but unit 0 and 1 register 5 changed. */
  for (u = 0; u < nr_units; u++)
    for (r = 0; r < nr_regs; r++)
      if (r != 5 || u > 1)
        if (regs[u][r] != before[u][r])
          bad |= 1;
  if (bad)
    __builtin_trap();
  return 0;
}
