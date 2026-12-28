// leanhunter-llvm-flags: -engine exhaustive -conc-accept-race accept_race.c:21
/* A known race accepted (#488): the statistics counter is bumped with no
 * lock, a race the code has always had and that is not under test. The
 * search accepts it (-conc-accept-race accept_race.c:21, the line of the
 * bump, which both accesses are at) and goes on to certify the property
 * that is: the queue's count under the lock ends at 2 on every schedule.
 * Without the flag the search stops at the counter's race.
 */
#include <stdlib.h>
#include "lht.h"

static lht_mutex_t lock;
static int queued;
static int stats;

static void *producer(void *a) {
  (void)a;
  lht_mutex_lock(&lock);
  queued++;
  lht_mutex_unlock(&lock);
  stats++; /* unlocked statistics: a known race */
  return 0;
}

int main(void) {
  lht_thread_t t1, t2;
  int n;
  lht_mutex_init(&lock);
  lht_thread_create(&t1, producer, 0);
  lht_thread_create(&t2, producer, 0);
  lht_thread_join(&t1);
  lht_thread_join(&t2);
  lht_mutex_lock(&lock);
  n = queued;
  lht_mutex_unlock(&lock);
  if (n != 2)
    abort();
  return 0;
}
