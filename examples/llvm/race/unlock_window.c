// leanhunter-llvm-flags: -engine exhaustive
/* A use after an unlock (#502, #509). get_value() finds the current entry
 * under the lock, drops the lock, and then reads the entry; remove()
 * unlinks and frees it under the same lock. The entry can be freed between
 * the unlock and the read.
 *
 * A free writes the whole object for the race detector (#509), as for
 * ThreadSanitizer: the read after the unlock is not ordered before the
 * free, so the search reports the race on the free, and TSan confirms it
 * on the model's schedule. Before, the read was in the unlock's step and
 * nothing reported it. With -conc-preempt unlock -conc-after-race the
 * search also finds the use after free behind the race: every unlock is
 * followed by a scheduling point, so remove() runs between the unlock and
 * the read, and ASan confirms it on that schedule.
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
