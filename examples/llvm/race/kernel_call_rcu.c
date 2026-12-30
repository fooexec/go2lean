// leanhunter-llvm-flags: -engine exhaustive
/* kfree_rcu() frees after a grace period (#504). The updater swaps in a
 * new config and hands the old one to kfree_rcu(); the reader reads the
 * config inside rcu_read_lock(), so the old one stays until it is done,
 * and the search certifies every schedule. A reader that kept the pointer
 * and used it after rcu_read_unlock() could find it freed.
 */
#include <stdlib.h>

#include "lht_kernel.h"

struct cfg {
  int rate;
  struct rcu_head rcu;
};

static struct cfg *cur;

static void *reader(void *a) {
  struct cfg *c;
  int r = 0;
  (void)a;
  rcu_read_lock();
  c = rcu_dereference(cur);
  if (c)
    r = c->rate;
  rcu_read_unlock();
  if (r != 1 && r != 2)
    abort();
  return 0;
}

static void update(int rate) {
  struct cfg *n = calloc(1, sizeof *n), *old;
  n->rate = rate;
  old = cur;
  rcu_assign_pointer(cur, n);
  if (old)
    kfree_rcu(old, rcu);
}

int main(void) {
  lht_thread_t t;

  update(1);
  lht_thread_create(&t, reader, 0);
  update(2);
  lht_thread_join(&t);
  rcu_barrier();
  lht_work_drain();
  free(cur);
  return 0;
}
