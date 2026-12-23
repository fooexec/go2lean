/* A threaded interrupt, torn down correctly (#436). The driver requests a
 * threaded IRQ whose handler counts into a buffer; the device thread
 * raises the line while the unbind thread removes the device. remove()
 * calls disable_irq(), which waits for a running handler, before it frees
 * the buffer, so no handler can touch it afterwards. kernel_irq_nosync.c
 * is the same with disable_irq_nosync(), which does not wait.
 */
#include <stdlib.h>

#include "g2l_kernel.h"

struct chip {
  int irq;
  int *buf;
};

static struct chip chip = { 1, NULL };

static irqreturn_t chip_hard(int irq, void *data) {
  (void)irq;
  (void)data;
  return IRQ_WAKE_THREAD;
}

static irqreturn_t chip_thread(int irq, void *data) {
  struct chip *c = data;
  (void)irq;
  c->buf[0]++;
  return IRQ_HANDLED;
}

static void *device(void *arg) {
  (void)arg;
  g2l_irq_fire(chip.irq);
  return 0;
}

static void chip_remove(struct chip *c) {
  disable_irq(c->irq);
  free(c->buf);
  c->buf = NULL;
}

static void *unbind(void *arg) {
  (void)arg;
  chip_remove(&chip);
  return 0;
}

int main(void) {
  g2l_thread_t dev, rm;

  chip.buf = calloc(1, sizeof *chip.buf);
  if (request_threaded_irq(chip.irq, chip_hard, chip_thread, IRQF_ONESHOT, "chip", &chip))
    return 1;
  g2l_thread_create(&dev, device, 0);
  g2l_thread_create(&rm, unbind, 0);
  g2l_thread_join(&dev);
  g2l_thread_join(&rm);
  free_irq(chip.irq, &chip);
  return 0;
}
