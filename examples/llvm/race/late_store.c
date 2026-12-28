/* A store after unlock is not ordered by that unlock: a reader that takes
 * the mutex afterwards can still race with it. The store falls in the
 * thread's next big step, whose clock must be strictly greater than the
 * clock the unlock released; an access with the same clock would look
 * ordered.
 *
 * This is the shape of a real kernel bug: ov5648_s_stream() set
 * state->streaming outside sensor->mutex while ov5648_resume() read it
 * under that mutex (fixed upstream in 76c8ffbe1b9b).
 */
#include "csn.h"

static csn_mutex_t mu;
static int state = 1;
static int reg;

static void *setter(void *arg) {
  (void)arg;

  csn_mutex_lock(&mu);
  reg = 1;
  csn_mutex_unlock(&mu);

  state = 0; /* after the release: races with the locked read below */

  return 0;
}

static void *reader(void *arg) {
  (void)arg;

  csn_mutex_lock(&mu);
  if (state)
    reg = 2; /* under the lock: races with the store above */
  csn_mutex_unlock(&mu);

  return 0;
}

int main(void) {
  csn_thread_t a, b;

  csn_mutex_init(&mu);
  csn_thread_create(&a, setter, 0);
  csn_thread_create(&b, reader, 0);
  csn_thread_join(&a);
  csn_thread_join(&b);
  return state + reg;
}
