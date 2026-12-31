/* Interrupt-disabled sections (#398). A thread and the device's interrupt
 * handler both count events in one variable; the thread relies on
 * local_irq_save() alone. On SMP, the shim's default, the handler can run
 * on another CPU while the thread's interrupts are off: a data race
 * (confirmed). kernel_irqoff_up.c is the same code on one CPU (LHT_UP),
 * where it is correct, the per-CPU-data use of interrupt disabling: the
 * handler cannot run inside the section and the search exhausts.
 * kernel_preempt_up.c disables only preemption, which a hard handler
 * interrupts even on one CPU: the race again.
 */
#include <stdlib.h>
#include "lht_kernel.h"

#define IRQ 1

static unsigned long events;

static irqreturn_t ev_irq(int irq, void *data) {
  (void)irq;
  (void)data;
  events++;
  return IRQ_HANDLED;
}

static void *device(void *arg) {
  (void)arg;
  lht_irq_fire(IRQ);
  return 0;
}

static void *counter(void *arg) {
  (void)arg;
#ifdef PREEMPT_ONLY
  preempt_disable();
  events++;
  preempt_enable();
#else
  unsigned long flags;
  local_irq_save(flags);
  events++;
  local_irq_restore(flags);
#endif
  return 0;
}

int main(void) {
  lht_thread_t dev, cnt;

  if (request_irq(IRQ, ev_irq, 0, "ev", NULL))
    return 1;
  lht_thread_create(&dev, device, 0);
  lht_thread_create(&cnt, counter, 0);
  lht_thread_join(&dev);
  lht_thread_join(&cnt);
  free_irq(IRQ, NULL);
  if (events != 2)
    abort();
  return 0;
}
