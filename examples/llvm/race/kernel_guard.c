/* guard() and scoped_guard() (#436). set_mode() programs the device in a
 * scoped_guard() block and stores the new mode after it, outside the
 * lock; get_mode() reads the mode under guard(mutex), which holds the lock
 * to the end of the function. The late store races with the guarded read
 * (kernel_late_store.c is the same with mutex_lock()/mutex_unlock()). Both
 * guards free the lock on every exit, so the run ends: a guard that kept
 * it would deadlock the second call.
 */
#include "g2l_kernel.h"

struct dev {
  struct mutex lock;
  int reg, mode;
};

static struct dev d;

static void set_mode(struct dev *s, int m) {
  scoped_guard(mutex, &s->lock) {
    if (s->reg < 0)
      break;
    s->reg = m;
  }
  s->mode = m; /* after the lock */
}

static int get_mode(struct dev *s) {
  guard(mutex)(&s->lock);
  if (s->reg < 0)
    return -1;
  return s->mode;
}

static void *writer(void *arg) {
  (void)arg;
  set_mode(&d, 2);
  return 0;
}

int main(void) {
  g2l_thread_t t;
  int m;

  mutex_init(&d.lock);
  g2l_thread_create(&t, writer, 0);
  m = get_mode(&d);
  m += get_mode(&d);
  g2l_thread_join(&t);
  return m;
}
