// leanhunter-llvm-flags: -engine exhaustive
/* An hrtimer stopped with hrtimer_try_to_cancel() (#504). The driver's
 * timer callback polls a buffer; remove() tries to cancel the timer and
 * frees the buffer. hrtimer_try_to_cancel() does not wait for a callback
 * already running (it returns -1 then), so the callback can read the
 * buffer as it is freed. hrtimer_cancel() waits, and with it the search
 * certifies every schedule.
 */
#include <stdlib.h>

#include "lht_kernel.h"

struct poller {
  struct hrtimer timer;
  int *buf;
  int seen;
};

static struct poller p;

static enum hrtimer_restart poll_fn(struct hrtimer *t) {
  struct poller *q = container_of(t, struct poller, timer);
  q->seen = q->buf[0]; /* the buffer may be freed by now */
  return HRTIMER_NORESTART;
}

static void poller_remove(struct poller *q) {
  hrtimer_try_to_cancel(&q->timer); /* does not wait for poll_fn */
  free(q->buf);
  q->buf = NULL;
}

static void *unbind(void *a) {
  (void)a;
  poller_remove(&p);
  return 0;
}

int main(void) {
  lht_thread_t t;

  p.buf = calloc(4, sizeof *p.buf);
  hrtimer_setup(&p.timer, poll_fn, CLOCK_MONOTONIC, HRTIMER_MODE_REL);
  hrtimer_start(&p.timer, ms_to_ktime(10), HRTIMER_MODE_REL);
  lht_thread_create(&t, unbind, 0);
  lht_thread_join(&t);
  lht_work_drain();
  return 0;
}
