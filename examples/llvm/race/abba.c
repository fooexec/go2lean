/* A lock-order inversion (#498): main takes a then b, the thread b then
 * a. On the schedule where each holds its first lock, both block on the
 * second: a deadlock, which the search reports with that schedule, and
 * the replay stops where the shim sees every thread blocked.
 */
#include "lht.h"

static lht_mutex_t a, b;
static lht_thread_t t;

static void *other(void *x) {
  (void)x;
  lht_mutex_lock(&b);
  lht_mutex_lock(&a);
  lht_mutex_unlock(&a);
  lht_mutex_unlock(&b);
  return 0;
}

int main(void) {
  lht_mutex_init(&a);
  lht_mutex_init(&b);
  lht_thread_create(&t, other, 0);
  lht_mutex_lock(&a);
  lht_mutex_lock(&b);
  lht_mutex_unlock(&b);
  lht_mutex_unlock(&a);
  lht_thread_join(&t);
  return 0;
}
