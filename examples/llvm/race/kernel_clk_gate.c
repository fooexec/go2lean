/* Clock gating (#514): a device is frozen while its clock is off. The
 * device's job was still running when runtime suspend gated the clock;
 * its interrupt (lht_clk_irq_fire) waits until the clock runs again, so it
 * lands after the next clk_prepare_enable(). Suspend frees the handler's
 * buffer without a lock, which is safe only because the gated device
 * cannot interrupt. Resume here enables the clock before it gives the
 * handler a new buffer, and the late interrupt of the old job reads the
 * buffer pointer while resume writes it: a data race (confirmed). With
 * FIXED resume sets the buffer up before it enables the clock, and the
 * search exhausts. A model whose device fires at any point (lht_irq_fire)
 * would report FIXED too: the handler between the free and the next
 * allocation, which the hardware cannot do.
 */
#include <stdlib.h>
#include "lht_kernel.h"

#define IRQ 1

static struct clk clk;
static int *buf;

static irqreturn_t xfer_irq(int irq, void *data) {
  (void)irq;
  (void)data;
  buf[0]++; /* the job's result */
  return IRQ_HANDLED;
}

static void *device(void *arg) {
  (void)arg;
  lht_clk_irq_fire(&clk, IRQ); /* the job ends while the clock runs */
  return 0;
}

static void runtime_suspend(void) {
  clk_disable_unprepare(&clk);
  free(buf); /* the device is frozen: no interrupt can use it */
  buf = NULL;
}

static void runtime_resume(void) {
#ifdef FIXED
  buf = calloc(1, sizeof *buf);
  clk_prepare_enable(&clk);
#else
  clk_prepare_enable(&clk); /* the frozen job resumes here */
  buf = calloc(1, sizeof *buf);
#endif
}

int main(void) {
  lht_thread_t dev;

  buf = calloc(1, sizeof *buf);
  if (request_irq(IRQ, xfer_irq, 0, "xfer", NULL))
    return 1;
  clk_prepare_enable(&clk);
  lht_thread_create(&dev, device, 0); /* the job starts */
  runtime_suspend();
  runtime_resume();
  lht_thread_join(&dev);
  clk_disable_unprepare(&clk);
  free_irq(IRQ, NULL);
  free(buf);
  return 0;
}
