/* RCU's read side (#436), correct. The reader loads the published pointer
 * with rcu_dereference() inside rcu_read_lock() and uses it; the updater
 * unpublishes it with rcu_assign_pointer() and frees the object only after
 * synchronize_rcu(), so no reader can still hold it. rcu_dereference() is
 * a scheduling point, so the search tries the updater between the
 * reader's load and its use; synchronize_rcu() makes it wait. Compare
 * kernel_rcu_early_free.c.
 */
#include <stdlib.h>

#include "g2l_kernel.h"

struct cfg {
  int val;
};

static struct cfg __rcu *gp;

static void *update(void *arg) {
  struct cfg *old = rcu_dereference_protected(gp, 1);
  (void)arg;
  rcu_assign_pointer(gp, NULL);
  synchronize_rcu();
  free(old);
  return 0;
}

int main(void) {
  g2l_thread_t t;
  struct cfg *c, *p;
  int v = 0;

  c = malloc(sizeof *c);
  c->val = 7;
  RCU_INIT_POINTER(gp, c);
  g2l_thread_create(&t, update, 0);
  rcu_read_lock();
  p = rcu_dereference(gp);
  if (p)
    v = p->val;
  rcu_read_unlock();
  g2l_thread_join(&t);
  return v == 7 ? 0 : v;
}
