// leanhunter-llvm-flags: -engine exhaustive
/* Two atomic stores in one step (#509). main starts a worker that
 * publishes its state, then resets the state itself and expects the
 * worker's value to win. Every access is atomic, so nothing races, but
 * the worker can run before main's reset, and then main's check fails.
 *
 * A step runs from one thread operation to the next, and each lht.h
 * atomic access is such a point (#509), so the search finds the schedule
 * on which the worker runs first; the check fails on it in the replay
 * too. With LHT_ATOMIC_NO_PREEMPT main's reset is in the create's step
 * and always comes first, and the search certifies this code.
 */
#include <stdlib.h>

#include "lht.h"

static int state;

static void *worker(void *a) {
  (void)a;
  lht_atomic_store(&state, 5);
  return 0;
}

int main(void) {
  lht_thread_t t;
  lht_thread_create(&t, worker, 0);
  lht_atomic_store(&state, 0); /* reset: may come after the worker's store */
  lht_thread_join(&t);
  if (lht_atomic_load(&state) != 5)
    abort();
  return 0;
}
