/* Integer constants as pointers (#438), as kernel code writes them: the
 * driver core's "bound" mark is a sentinel pointer, and a scoped guard
 * (the kernel's scoped_guard(mutex, ...)) runs its body once under a loop
 * flag that is a pointer sentinel. The model used to get stuck on both
 * (an inttoptr constant had no pointer value), so the race below was
 * never reached: probe marks the device bound after its guard ends,
 * racing with main's read under the lock.
 */
#include "g2l.h"

#define BOUND ((void *)1)

/* A guard as scoped_guard expands: lock, run the body once, unlock. */
#define scoped_lock(m) \
  for (void *g2l_guard = (g2l_mutex_lock(m), BOUND); g2l_guard; g2l_guard = 0, g2l_mutex_unlock(m))

struct device {
  g2l_mutex_t mu;
  void *driver;
  int probed;
};

static struct device dev;

static void *probe(void *arg) {
  (void)arg;
  scoped_lock(&dev.mu) {
    dev.probed = 1;
  }
  dev.driver = BOUND; /* after the guard: races with the read below */
  return 0;
}

int main(void) {
  g2l_thread_t t;
  int bound = 0;

  g2l_mutex_init(&dev.mu);
  g2l_thread_create(&t, probe, 0);
  scoped_lock(&dev.mu) {
    bound = dev.driver == BOUND;
  }
  g2l_thread_join(&t);
  return bound && !dev.probed;
}
