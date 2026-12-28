/* What the linearizability oracle compares is what the model marks (#472).
 * Two submitters each queue a request under the queue lock and bump a
 * statistics counter with an atomic load and store, which can lose an
 * increment (an approximate count no caller relies on; the atomic accesses
 * do not race). main marks only the queue length, so every schedule
 * matches the serial orders and the search holds, although the counter
 * ends at 1 on some schedules. */
#include "csn.h"

static csn_mutex_t qlock;
static int queued;
static int submitted; /* statistics: approximate */

static void *submit(void *arg) {
  (void)arg;
  csn_mutex_lock(&qlock);
  queued++;
  csn_mutex_unlock(&qlock);
  csn_atomic_store(&submitted, csn_atomic_load(&submitted) + 1);
  return 0;
}

int main(void) {
  csn_thread_t a, b;
  int n;

  csn_mutex_init(&qlock);
  csn_thread_create(&a, submit, 0);
  csn_thread_create(&b, submit, 0);
  csn_thread_join(&a);
  csn_thread_join(&b);
  csn_mutex_lock(&qlock);
  n = queued;
  csn_mutex_unlock(&qlock);
  csn_serial_result(n);
  return 0;
}
