// leanhunter-llvm-flags: -engine exhaustive
/* A race two calls deep (#501). The device interrupt runs the handler
 * through the shim (lht_irq_fire), which calls a helper, which bumps the
 * statistics with no lock; the reader takes them, through a helper of its
 * own, under the driver's lock the handler does not take. Neither
 * handler nor helper synchronises, so each runs to its end within one
 * step of its thread, and the race's call chain still names every call
 * site: the bump's line, the helper's call in the handler, and the line
 * that fired the interrupt. The shim's own lines (lht_kernel.h) are left
 * out of it.
 */
#include <stdlib.h>

#include "lht_kernel.h"

struct dev {
  struct mutex lock;
  int irq;
  unsigned long rx_bytes;
};

static struct dev dev = { .irq = 1 };

static void account_rx(struct dev *d, int n) {
  d->rx_bytes += n; /* the handler does not hold d->lock */
}

static void handle_rx_done(struct dev *d) {
  account_rx(d, 64);
}

static irqreturn_t dev_isr(int irq, void *data) {
  (void)irq;
  handle_rx_done(data);
  return IRQ_HANDLED;
}

static unsigned long read_stats(struct dev *d) {
  unsigned long n;
  mutex_lock(&d->lock);
  n = d->rx_bytes;
  mutex_unlock(&d->lock);
  return n;
}

static void *device(void *arg) {
  (void)arg;
  lht_irq_fire(dev.irq);
  return 0;
}

int main(void) {
  lht_thread_t t;

  mutex_init(&dev.lock);
  if (request_irq(dev.irq, dev_isr, 0, "dev", &dev))
    return 1;
  lht_thread_create(&t, device, 0);
  if (read_stats(&dev) > 64)
    abort();
  lht_thread_join(&t);
  free_irq(dev.irq, &dev);
  return 0;
}
