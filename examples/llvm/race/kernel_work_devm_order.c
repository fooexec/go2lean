/* A devm cancel registered after the interrupt (#465). The chip has no
 * .remove(): devm_work_autocancel() is meant to cancel the work on unbind,
 * but it is registered after the managed interrupt, so devres, which
 * releases in reverse order, cancels the work first and frees the
 * interrupt only after. An interrupt between the two queues the work
 * again, and it runs on the freed chip: countersign reports a use after free
 * in chip_work. Registering the cancel before the interrupt fixes it.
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
  if (devm_request_threaded_irq(NULL, chip->irq, NULL, chip_thread, IRQF_ONESHOT, "chip", chip))
    return -16;
  return devm_work_autocancel(NULL, &chip->w, chip_work);
}

/* Unbind: no .remove(), devres only. */
static void *unbind(void *arg) {
  (void)arg;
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
