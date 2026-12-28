/* What the linearizability oracle compares is what the model marks (#472).
 * Two submitters each queue a request under the queue lock and bump a
 * statistics counter with an atomic load and store, which can lose an
 * increment (an approximate count no caller relies on; the atomic accesses
 * do not race). main marks only the queue length, so every schedule
 * matches the serial orders and the search holds, although the counter
 * ends at 1 on some schedules. */
#include "lht.h"

static lht_mutex_t qlock;
static int queued;
static int submitted; /* statistics: approximate */

static void *submit(void *arg) {
  (void)arg;
  lht_mutex_lock(&qlock);
  queued++;
  lht_mutex_unlock(&qlock);
  lht_atomic_store(&submitted, lht_atomic_load(&submitted) + 1);
  return 0;
}

int main(void) {
  lht_thread_t a, b;
  int n;

  lht_mutex_init(&qlock);
  lht_thread_create(&a, submit, 0);
  lht_thread_create(&b, submit, 0);
  lht_thread_join(&a);
  lht_thread_join(&b);
  lht_mutex_lock(&qlock);
  n = queued;
  lht_mutex_unlock(&qlock);
  lht_serial_result(n);
  return 0;
}
