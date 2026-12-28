/* A short thread that has to run late (#435). main refreshes a sensor in
 * 90 register writes, each under the sensor's lock; from the 60th on it is
 * calibrating. A watchdog reset (one locked step on its own thread) that
 * lands during calibration spoils it, and the refresh's final check
 * fails. Each write is correctly locked, so no access races: the failure
 * is the interleaving's.
 *
 * The uniform scheduler gives the watchdog a turn at every step with
 * probability one half, so it almost never waits past main's 60th write:
 * `-engine random` finds nothing in 2000 schedules. A PCT trial gives main
 * the higher priority and demotes it at a random step; when that step
 * falls in the last third, the watchdog runs there.
 */
#include <assert.h>

#include "lht.h"

struct sensor {
  lht_mutex_t lock;
  int reg, calibrating, spoiled;
};

static struct sensor s;

static void *watchdog(void *arg) {
  (void)arg;
  lht_mutex_lock(&s.lock);
  if (s.calibrating)
    s.spoiled = 1;
  s.reg = 0;
  lht_mutex_unlock(&s.lock);
  return 0;
}

int main(void) {
  lht_thread_t t;
  int i, spoiled;

  lht_mutex_init(&s.lock);
  lht_thread_create(&t, watchdog, 0);
  for (i = 0; i < 90; i++) {
    lht_mutex_lock(&s.lock);
    s.reg = i;
    s.calibrating = i >= 60;
    lht_mutex_unlock(&s.lock);
  }
  lht_mutex_lock(&s.lock);
  s.calibrating = 0;
  spoiled = s.spoiled;
  lht_mutex_unlock(&s.lock);
  lht_thread_join(&t);
  assert(!spoiled);
  return 0;
}
