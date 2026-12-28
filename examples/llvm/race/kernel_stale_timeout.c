/* A stale generation (#474): a timeout that belongs to an earlier request
 * fails the next one. transfer() marks the device busy, arms its timeout
 * work and waits for the device, which completes the request; it returns
 * without cancelling the timeout, so the instance armed for request 1 can
 * still be pending when request 2 starts. Request 2's arm is then a no-op
 * (a pending work is not queued twice), and when the old instance runs it
 * sees the device busy and fails request 2. Every access is under the
 * device lock: no data race, and no lock rule broken.
 *
 * The property is the chain's: a step that belongs to request k never
 * changes the outcome of request k+1. The model records which request the
 * pending timeout was armed for (owner, a ghost) and main checks, after
 * the requests and their works, that no timeout failed a request it was
 * not armed for. With FIXED the device keeps the generation of its armed
 * timeout and the work checks it before failing the request in flight,
 * the kernel's fix of this shape.
 */
#include <stdlib.h>
#include "csn_kernel.h"

enum { IDLE, BUSY, DONE, TIMEDOUT };

struct dev {
  struct mutex lock;
  int state;
  int cur;         /* the request in flight */
  int timeout_gen; /* FIXED: the request its timeout was armed for */
  struct delayed_work timeout;
};

static struct dev d;
static int owner;  /* ghost: the request the pending timeout belongs to */
static int stale;  /* ghost: a timeout failed a request it was not armed for */

static void timeout_work(struct work_struct *w) {
  struct dev *dv = (struct dev *)((char *)w - offsetof(struct dev, timeout.work));
  mutex_lock(&dv->lock);
#ifdef FIXED
  if (dv->state == BUSY && dv->timeout_gen == dv->cur) {
#else
  if (dv->state == BUSY) {
#endif
    if (owner != dv->cur)
      stale = 1;
    dv->state = TIMEDOUT; /* fails the request in flight */
  }
  mutex_unlock(&dv->lock);
}

static int transfer(int k) {
  int ret;
  mutex_lock(&d.lock);
  d.state = BUSY;
  d.cur = k;
  if (schedule_delayed_work(&d.timeout, 100)) {
    owner = k;
    d.timeout_gen = k;
  }
  mutex_unlock(&d.lock);
  msleep(1); /* the device works; the timeout may fire meanwhile */
  mutex_lock(&d.lock);
  if (d.state == BUSY)
    d.state = DONE; /* the device completed the request */
  ret = d.state == DONE ? 0 : -110;
  d.state = IDLE;
  mutex_unlock(&d.lock);
  return ret; /* no cancel: an armed timeout stays pending */
}

int main(void) {
  mutex_init(&d.lock);
  INIT_DELAYED_WORK(&d.timeout, timeout_work);
  transfer(1);
  transfer(2);
  csn_work_drain();
  if (stale)
    abort(); /* request 1's timeout failed request 2 */
  return 0;
}
