/* A work queued by an interrupt, torn down correctly (#465). The chip's
 * threaded handler queues a work that counts into the chip's buffer; the
 * device thread raises the line while the unbind thread removes the chip.
 * remove() disables the interrupt first (disable_irq() waits for a running
 * handler), so nothing can queue the work again, then cancels it
 * (cancel_work_sync() drops a pending instance and waits for a running
 * one); devres then frees the interrupt, the buffer and the chip. A
 * cancelled instance's kworker must not touch the freed work, which this
 * example also checks of the shim. kernel_work_requeue.c leaves the
 * interrupt on.
 */
#include "g2l_kernel.h"

struct chip {
  int irq;
  int *buf;
  struct work_struct w;
};

static struct chip *chip;

static void chip_work(struct work_struct *w) {
  struct chip *c = (struct chip *)((char *)w - offsetof(struct chip, w));
  c->buf[0]++;
}

static irqreturn_t chip_thread(int irq, void *data) {
  struct chip *c = data;
  (void)irq;
  schedule_work(&c->w);
  return IRQ_HANDLED;
}

static void *device(void *arg) {
  (void)arg;
  g2l_irq_fire(1);
  return 0;
}

/* Probe: the chip and its buffer are managed allocations, the interrupt a
 * managed request; devres frees them in reverse order. */
static int chip_probe(void) {
  chip = devm_kzalloc(NULL, sizeof *chip, 0);
  if (!chip)
    return -12;
  chip->irq = 1;
  chip->buf = devm_kzalloc(NULL, sizeof *chip->buf, 0);
  if (!chip->buf)
    return -12;
  INIT_WORK(&chip->w, chip_work);
  return devm_request_threaded_irq(NULL, chip->irq, NULL, chip_thread, IRQF_ONESHOT, "chip", chip);
}

static void chip_remove(struct chip *c) {
  disable_irq(c->irq);
  cancel_work_sync(&c->w);
}

/* Unbind: .remove(), then devres. */
static void *unbind(void *arg) {
  (void)arg;
  chip_remove(chip);
  g2l_devres_release();
  return 0;
}

int main(void) {
  g2l_thread_t dev, rm;

  if (chip_probe())
    return 1;
  g2l_thread_create(&dev, device, 0);
  g2l_thread_create(&rm, unbind, 0);
  g2l_thread_join(&dev);
  g2l_thread_join(&rm);
  g2l_work_drain();
  return 0;
}
