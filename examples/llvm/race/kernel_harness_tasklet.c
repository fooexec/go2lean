// leanhunter-llvm-flags: -harness
/* A driver with no main() of its own (#396): `leanhunter llvm -harness`
 * generates one from the driver's tables (`leanhunter harness` writes the
 * same file). It probes the device, reads the sysfs attribute on a thread
 * of its own, fires the requested interrupt line from another and unbinds
 * the device from a third. The interrupt handler schedules a tasklet that
 * counts events into the driver's state. remove() kills the tasklet
 * before it frees the interrupt, so a handler that runs between the two
 * schedules the tasklet again, and it runs after remove() freed the state:
 * a use after free. kernel_harness_tasklet_fixed.c frees the interrupt
 * first, as the kernel's drivers do.
 */
#include <stdlib.h>
#include "lht_kernel.h"

struct device {
  void *drvdata;
};
struct platform_device {
  struct device dev;
  int irq;
};
struct platform_driver {
  int (*probe)(struct platform_device *);
  void (*remove)(struct platform_device *);
};
struct device_attribute {
  long (*show)(struct device *, struct device_attribute *, char *);
};

struct foo {
  struct mutex lock;
  struct tasklet_struct tl;
  int irq;
  int events;
};

static void foo_tasklet(struct tasklet_struct *t) {
  struct foo *f = from_tasklet(f, t, tl);
  mutex_lock(&f->lock);
  f->events++;
  mutex_unlock(&f->lock);
}

static irqreturn_t foo_irq(int irq, void *data) {
  struct foo *f = data;
  (void)irq;
  tasklet_schedule(&f->tl);
  return IRQ_HANDLED;
}

static long events_show(struct device *dev, struct device_attribute *attr, char *buf) {
  struct foo *f = dev->drvdata;
  int n;
  (void)attr;
  mutex_lock(&f->lock);
  n = f->events;
  mutex_unlock(&f->lock);
  buf[0] = (char)('0' + n % 10);
  return 1;
}

static struct device_attribute dev_attr_events = { .show = events_show };

static int foo_probe(struct platform_device *pdev) {
  struct foo *f = calloc(1, sizeof(*f));
  if (!f)
    return -12;
  mutex_init(&f->lock);
  tasklet_setup(&f->tl, foo_tasklet);
  f->irq = pdev->irq;
  pdev->dev.drvdata = f;
  return request_irq(f->irq, foo_irq, 0, "foo", f);
}

static void foo_remove(struct platform_device *pdev) {
  struct foo *f = pdev->dev.drvdata;
#ifdef FIXED
  free_irq(f->irq, f);
  tasklet_kill(&f->tl);
#else
  tasklet_kill(&f->tl);
  free_irq(f->irq, f);
#endif
  free(f);
}

static struct platform_driver foo_driver = {
  .probe = foo_probe,
  .remove = foo_remove,
};
