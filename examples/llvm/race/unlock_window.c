// leanhunter-llvm-flags: -engine exhaustive -conc-preempt unlock
/* A use after an unlock (#502). get_value() finds the current entry under
 * the lock, drops the lock, and then reads the entry; remove() unlinks
 * and frees it under the same lock. The read is no data race on the
 * list, but the entry can be freed between the unlock and the read.
 *
 * A step runs from one thread operation to the next, so by default the
 * read is in the unlock's step and remove() can never run in between: the
 * exhaustive search certifies this broken code. With -conc-preempt unlock
 * every unlock is followed by a scheduling point, and the search finds
 * the use after free, which ASan confirms on the model's schedule.
 */
#include <stdlib.h>

#include "lht.h"

struct entry {
  int val;
};

static lht_mutex_t mu;
static struct entry *cur;

static void *remover(void *a) {
  (void)a;
  lht_mutex_lock(&mu);
  struct entry *e = cur;
  cur = 0;
  lht_mutex_unlock(&mu);
  free(e);
  return 0;
}

static int get_value(void) {
  lht_mutex_lock(&mu);
  struct entry *e = cur;
  lht_mutex_unlock(&mu);
  return e ? e->val : -1; /* the entry may be freed by now */
}

int main(void) {
  lht_thread_t t;
  lht_mutex_init(&mu);
  cur = malloc(sizeof *cur);
  cur->val = 7;
  lht_thread_create(&t, remover, 0);
  int v = get_value();
  lht_thread_join(&t);
  return v == 7 || v == -1 ? 0 : 1;
}
