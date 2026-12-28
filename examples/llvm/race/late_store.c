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
#include "lht.h"

static lht_mutex_t mu;
static int state = 1;
static int reg;

static void *setter(void *arg) {
  (void)arg;

  lht_mutex_lock(&mu);
  reg = 1;
  lht_mutex_unlock(&mu);

  state = 0; /* after the release: races with the locked read below */

  return 0;
}

static void *reader(void *arg) {
  (void)arg;

  lht_mutex_lock(&mu);
  if (state)
    reg = 2; /* under the lock: races with the store above */
  lht_mutex_unlock(&mu);

  return 0;
}

int main(void) {
  lht_thread_t a, b;

  lht_mutex_init(&mu);
  lht_thread_create(&a, setter, 0);
  lht_thread_create(&b, reader, 0);
  lht_thread_join(&a);
  lht_thread_join(&b);
  return state + reg;
}
