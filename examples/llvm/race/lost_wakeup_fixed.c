// go2lean-llvm-flags: -conc-after-race
/* lost_wakeup.c with the fix (#430): the completion is re-armed before
 * the device is started, so the device's complete() is ordered after the
 * re-arm by the thread start. No data race, and the wait never times out
 * on a finished transfer: the search, going on after races, finds
 * neither.
 */
#include <stdlib.h>
#include "g2l.h"

struct completion {
  g2l_mutex_t lock;
  int done;
};

static struct completion xfer;
static g2l_thread_t dev;

static void complete(struct completion *c) {
  g2l_mutex_lock(&c->lock);
  c->done++;
  g2l_mutex_unlock(&c->lock);
}

static void reinit_completion(struct completion *c) { c->done = 0; }

/* 0 on completion, -1 on timeout. The timeout runs out only once the
 * device is done (the wait joins it), so whether it fires does not depend
 * on how long a schedule lets main wait. */
static int wait_for_completion_timeout(struct completion *c) {
  int ret;
  g2l_thread_join(&dev);
  g2l_mutex_lock(&c->lock);
  ret = c->done ? 0 : -1;
  if (c->done)
    c->done--;
  g2l_mutex_unlock(&c->lock);
  return ret;
}

static void *device(void *arg) {
  (void)arg;
  complete(&xfer); /* the transfer's interrupt */
  return 0;
}

static void start_transfer(void) {
  g2l_thread_create(&dev, device, 0); /* the doorbell write */
  g2l_preempt();
}

int main(void) {
  int ret;
  g2l_mutex_init(&xfer.lock);
  reinit_completion(&xfer); /* re-arm first */
  start_transfer();         /* then start the transfer */
  ret = wait_for_completion_timeout(&xfer);
  if (ret != 0)
    abort(); /* a completed transfer reported as timed out */
  return 0;
}
