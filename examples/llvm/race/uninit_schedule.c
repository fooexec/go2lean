/* An uninitialised value on one schedule (#439): main reads a status
 * register that only exists once the device is powered on. On a schedule
 * where the read runs first it fails, leaves v unset, and main, which
 * ignores the error, branches on v after the join. No access races (both
 * go through the lock), so the finding is the schedule's undefined
 * behaviour; MemorySanitizer confirms it on the model's schedule.
 */
#include "g2l.h"

static g2l_mutex_t mu;
static int powered, status = 5;

static int read_status(int *v) {
  int ok;
  g2l_mutex_lock(&mu);
  ok = powered;
  if (ok)
    *v = status;
  g2l_mutex_unlock(&mu);
  return ok ? 0 : -1;
}

static void *power_on(void *arg) {
  (void)arg;
  g2l_mutex_lock(&mu);
  powered = 1;
  g2l_mutex_unlock(&mu);
  return 0;
}

int main(void) {
  g2l_thread_t t;
  int v;

  g2l_mutex_init(&mu);
  g2l_thread_create(&t, power_on, 0);
  read_status(&v); /* the error is ignored */
  g2l_thread_join(&t);
  if (v & 1)
    return 1;
  return 0;
}
