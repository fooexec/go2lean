/* Spinlocks, atomics and READ_ONCE in the kernel's names: the plain access
 * and the locked access are ordered by the spinlock, and two atomic
 * accesses never race, so this program is race-free. */
#include "g2l_kernel.h"

struct device {
  spinlock_t lock;
  int value;
  int last;
  atomic_t count;
};

static struct device dev;

static void *writer(void *arg) {
  unsigned long flags;

  (void)arg;
  spin_lock_irqsave(&dev.lock, flags);
  WRITE_ONCE(dev.value, 1);
  spin_unlock_irqrestore(&dev.lock, flags);

  atomic_inc(&dev.count);

  return 0;
}

static void *reader(void *arg) {
  unsigned long flags;
  int seen;

  (void)arg;
  spin_lock_irqsave(&dev.lock, flags);
  seen = READ_ONCE(dev.value);
  dev.last = seen + atomic_read(&dev.count);
  spin_unlock_irqrestore(&dev.lock, flags);

  return 0;
}

int main(void) {
  g2l_thread_t a, b;

  spin_lock_init(&dev.lock);
  atomic_set(&dev.count, 0);
  g2l_thread_create(&a, writer, 0);
  g2l_thread_create(&b, reader, 0);
  g2l_thread_join(&a);
  g2l_thread_join(&b);
  return dev.value;
}
