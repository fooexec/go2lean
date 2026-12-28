/* A window during a sleep (#473). The device has one channel-select and
 * result register: read_channel() selects the channel, sleeps for the
 * conversion, and reads the result back. Each access is one bus
 * transaction (atomic), so nothing races, but a second reader that selects
 * its own channel during the sleep makes the first read the other
 * channel's result. In the kernel another thread runs during every sleep;
 * msleep() is therefore a scheduling point in the model (csn_kernel.h),
 * and the search finds the schedule on which main's check fails. The fix
 * holds the driver's lock across the select, the sleep and the read
 * (kernel_sleep_window_fixed.c). With CSN_SLEEP_NO_PREEMPT the sleep is
 * inside the step and the model cannot see the window.
 */
#include <stdlib.h>

#include "csn_kernel.h"

static atomic_t reg; /* the selected channel; the result reads ch * 100 */
static DEFINE_MUTEX(lock);
static int other;
static csn_thread_t t;

static int read_channel(int ch) {
  int v;
#ifdef FIXED
  mutex_lock(&lock);
#endif
  atomic_set(&reg, ch);
  msleep(10); /* the conversion */
  v = atomic_read(&reg) * 100;
#ifdef FIXED
  mutex_unlock(&lock);
#endif
  return v;
}

static void *reader(void *arg) {
  (void)arg;
  other = read_channel(2);
  return 0;
}

int main(void) {
  int v;
  csn_thread_create(&t, reader, 0);
  v = read_channel(1);
  csn_thread_join(&t);
  if (v != 100 || other != 200)
    abort(); /* a reading of the other channel */
  return 0;
}
