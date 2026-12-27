/* What the linearizability oracle compares is what the model marks (#472).
 * Two submitters each queue a request under the queue lock and bump a
 * statistics counter with an atomic load and store, which can lose an
 * increment (an approximate count no caller relies on; the atomic accesses
 * do not race). main marks only the queue length, so every schedule
 * matches the serial orders and the search holds, although the counter
 * ends at 1 on some schedules. */
#include "g2l.h"

static g2l_mutex_t qlock;
static int queued;
static int submitted; /* statistics: approximate */

static void *submit(void *arg) {
  (void)arg;
  g2l_mutex_lock(&qlock);
  queued++;
  g2l_mutex_unlock(&qlock);
  g2l_atomic_store(&submitted, g2l_atomic_load(&submitted) + 1);
  return 0;
}

int main(void) {
  g2l_thread_t a, b;
  int n;

  g2l_mutex_init(&qlock);
  g2l_thread_create(&a, submit, 0);
  g2l_thread_create(&b, submit, 0);
  g2l_thread_join(&a);
  g2l_thread_join(&b);
  g2l_mutex_lock(&qlock);
  n = queued;
  g2l_mutex_unlock(&qlock);
  g2l_serial_result(n);
  return 0;
}
