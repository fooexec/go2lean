/* The interrupt outlives the cancel (#465). As kernel_work.c, but remove()
 * only cancels the work, as many drivers whose interrupt is a devm one do:
 * devres frees the interrupt after remove() returns, so the device can
 * raise the line between the cancel and that, the handler queues the work
 * again, and the work runs after devres has freed the chip. countersign
 * reports a use after free in chip_work.
 */
#include "csn_kernel.h"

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
  csn_irq_fire(1);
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
  cancel_work_sync(&c->w);
}

/* Unbind: .remove(), then devres. */
static void *unbind(void *arg) {
  (void)arg;
  chip_remove(chip);
  csn_devres_release();
  return 0;
}

int main(void) {
  csn_thread_t dev, rm;

  if (chip_probe())
    return 1;
  csn_thread_create(&dev, device, 0);
  csn_thread_create(&rm, unbind, 0);
  csn_thread_join(&dev);
  csn_thread_join(&rm);
  csn_work_drain();
  return 0;
}
