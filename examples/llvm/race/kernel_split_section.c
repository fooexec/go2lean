/* A split critical section (#474): set_mode() reads the mode under the
 * device lock, drops the lock to program the device (a bus transfer that
 * sleeps), retakes it and writes the mode computed from the value it read.
 * A second caller that sets another bit in between is undone: its bit is
 * lost although its call returned success. Every access is under the
 * lock, so there is no data race and no lock rule is broken.
 *
 * The property is the chain's: the value written equals what a fresh read
 * under the lock would give. main checks it as its consequence: both bits
 * are set after both calls. With FIXED the write re-reads the mode after
 * retaking the lock, the kernel's fix of this shape.
 */
#include <stdlib.h>
#include "lht_kernel.h"

struct dev {
  struct mutex lock;
  int mode;
  int hw; /* the device's register, behind its own bus lock */
  struct mutex bus;
};

static struct dev d;

static void bus_write(int v) {
  mutex_lock(&d.bus);
  d.hw = v;
  mutex_unlock(&d.bus);
  msleep(1); /* the transfer sleeps */
}

static int set_mode(int bit) {
  int old;
  mutex_lock(&d.lock);
  old = d.mode;
  mutex_unlock(&d.lock); /* dropped to program the device */
  bus_write(old | bit);
  mutex_lock(&d.lock);
#ifdef FIXED
  d.mode |= bit; /* re-read after retaking the lock */
#else
  d.mode = old | bit; /* stale: written from the read before the drop */
#endif
  mutex_unlock(&d.lock);
  return 0;
}

static void *other(void *arg) {
  (void)arg;
  set_mode(2);
  return 0;
}

int main(void) {
  lht_thread_t t;
  mutex_init(&d.lock);
  mutex_init(&d.bus);
  lht_thread_create(&t, other, 0);
  set_mode(1);
  lht_thread_join(&t);
  if (d.mode != 3)
    abort(); /* a set_mode() that returned 0 lost its bit */
  return 0;
}
