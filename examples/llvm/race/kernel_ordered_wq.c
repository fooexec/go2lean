// leanhunter-llvm-flags: -engine exhaustive
/* An ordered workqueue runs one work at a time (#504). The driver queues
 * a transfer work and its timeout work on one ordered queue, as drivers
 * do to keep the two apart; both update the transfer's state with no lock
 * of their own. On alloc_workqueue() (or system_wq) the two could run at
 * once and race; on alloc_ordered_workqueue() they cannot, and the search
 * certifies it on every schedule.
 */
#include <stdlib.h>

#include "lht_kernel.h"

struct xfer {
  struct workqueue_struct *wq;
  struct work_struct run, timeout;
  int state; /* 0 idle, 1 running, 2 done, 3 timed out */
};

static struct xfer x;

static void xfer_run(struct work_struct *w) {
  struct xfer *t = container_of(w, struct xfer, run);
  if (t->state == 0)
    t->state = 1;
  if (t->state == 1)
    t->state = 2;
}

static void xfer_timeout(struct work_struct *w) {
  struct xfer *t = container_of(w, struct xfer, timeout);
  if (t->state != 2)
    t->state = 3;
}

static void *irq(void *a) {
  (void)a;
  queue_work(x.wq, &x.timeout);
  return 0;
}

int main(void) {
  lht_thread_t t;

  x.wq = alloc_ordered_workqueue("xfer", 0);
  INIT_WORK(&x.run, xfer_run);
  INIT_WORK(&x.timeout, xfer_timeout);
  lht_thread_create(&t, irq, 0);
  queue_work(x.wq, &x.run);
  lht_thread_join(&t);
  destroy_workqueue(x.wq);
  lht_work_drain();
  if (x.state != 2 && x.state != 3)
    abort();
  return 0;
}
