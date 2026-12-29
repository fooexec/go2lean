// leanhunter-llvm-flags: -engine exhaustive
/* An interrupt enable written back between two register accesses (#502).
 * The handler acknowledges its event by reading the interrupt-enable
 * register and writing it back with the event bit cleared; the disable
 * path writes 0 to the register and then waits for the handler, as
 * synchronize_irq() does. The handler's read and write are two register
 * accesses, and the disable path's write can land between them: the
 * handler then writes the enable bit back, and the interrupt is enabled
 * after the device was disabled.
 *
 * lht_kernel.h's readl()/writel() are each a scheduling point, so the
 * search puts the disable path's write between the handler's read and
 * write, and main's check fails on that schedule in the replay too. With
 * LHT_MMIO_NO_PREEMPT (a thread's register accesses between two thread
 * operations in one step) the search certifies this code.
 */
#include <stdlib.h>

#include "lht_kernel.h"

#define IRQ_EN 0x1u
#define EVENT 0x2u

static unsigned int_enable = IRQ_EN | EVENT; /* the device's register */

static void *handler(void *a) {
  (void)a;
  unsigned v = readl(&int_enable);
  writel(v & ~EVENT, &int_enable); /* acknowledge, keep the rest */
  return 0;
}

int main(void) {
  lht_thread_t irq;
  lht_thread_create(&irq, handler, 0);
  writel(0, &int_enable); /* disable the device's interrupt */
  lht_thread_join(&irq);   /* synchronize_irq() */
  if (readl(&int_enable) & IRQ_EN)
    abort(); /* enabled after the disable */
  return 0;
}
