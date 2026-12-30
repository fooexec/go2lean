// leanhunter-llvm-flags: -engine exhaustive -conc-each-failure
/* Several failures, each on its own schedules (#503). A worker copies the
 * buffer pointer under the lock, drops the lock, and writes through the
 * copy; main detaches and frees the buffer, then checks that the worker
 * counted its write. Depending on the schedule, the worker's write races
 * with the free, lands after it (a use after free), or main checks the
 * count before the worker made it (an abort).
 *
 * By default the search stops at the first failure, and -conc-after-race
 * goes on only past races. -conc-each-failure goes on past every failure
 * and reports each distinct one once, with its own schedule and replay.
 */
#include <stdlib.h>

#include "lht.h"

static lht_mutex_t mu;
static int *buf;
static int count;

static void *worker(void *a) {
  (void)a;
  lht_mutex_lock(&mu);
  int *b = buf;
  lht_mutex_unlock(&mu);
  lht_preempt();
  if (b)
    b[0] = 1; /* buf may be freed by now */
  lht_mutex_lock(&mu);
  count++;
  lht_mutex_unlock(&mu);
  return 0;
}

int main(void) {
  lht_thread_t t;
  lht_mutex_init(&mu);
  buf = calloc(4, sizeof *buf);
  lht_thread_create(&t, worker, 0);
  lht_mutex_lock(&mu);
  int *b = buf;
  buf = 0;
  lht_mutex_unlock(&mu);
  free(b);
  lht_mutex_lock(&mu);
  int c = count; /* the worker may not have counted yet */
  lht_mutex_unlock(&mu);
  lht_thread_join(&t);
  if (c != 1)
    abort();
  return 0;
}
