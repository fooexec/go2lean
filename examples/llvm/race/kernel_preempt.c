/* A window after an unlock (#436). main copies a pointer to an ops table
 * under the lock, unlocks, and calls through the copy; unbind() clears the
 * pointer under the same lock and frees the table. In the kernel main can
 * be preempted between the unlock and the call, and the call then reads
 * freed memory. In the model a step runs from one thread operation to the
 * next, so without a scheduling point the unlock and the call are one
 * step and unbind() can never run between them: cond_resched() (which is
 * g2l_preempt()) marks where the kernel can preempt.
 */
#include <stdlib.h>

#include "g2l_kernel.h"

struct ops {
  int (*get)(void);
};

static int get_one(void) { return 1; }

static DEFINE_MUTEX(lock);
static struct ops *cur;

static void *unbind(void *arg) {
  struct ops *old;
  (void)arg;
  mutex_lock(&lock);
  old = cur;
  cur = NULL;
  mutex_unlock(&lock);
  free(old);
  return 0;
}

int main(void) {
  g2l_thread_t t;
  struct ops *o;
  int r = 0;

  cur = malloc(sizeof *cur);
  cur->get = get_one;
  g2l_thread_create(&t, unbind, 0);
  mutex_lock(&lock);
  o = cur;
  mutex_unlock(&lock);
  cond_resched(); /* the kernel can preempt here */
  if (o)
    r = o->get();
  g2l_thread_join(&t);
  return r;
}
