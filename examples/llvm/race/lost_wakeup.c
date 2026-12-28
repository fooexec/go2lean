// countersign-llvm-flags: -conc-after-race
/* A lost wakeup (#430). A transfer starts the device, then re-arms the
 * completion the device signals, then waits for it: if the device
 * completes between the start and the re-arm, the re-arm clears the
 * completion and the wait times out on a transfer the device finished.
 *
 * The re-arm is also a data race with the device's complete() (a plain
 * store against a store under the completion's lock). The search would
 * stop there; with -conc-after-race it records the race and goes on to the
 * schedule that breaks main's check, an abort, which the replay follows
 * (CSN_SCHEDULE). lost_wakeup_fixed.c re-arms before the start, as the
 * kernel fix for this shape does: no race, no timeout.
 *
 * The completion is a counter under a mutex. Starting the device is a
 * doorbell write, after which the kernel can be preempted (or the device
 * interrupt the CPU) before the next statement: csn_preempt() marks that
 * point, without it the start and the re-arm are one step of the model.
 */
#include <stdlib.h>
#include "csn.h"

struct completion {
  csn_mutex_t lock;
  int done;
};

static struct completion xfer;
static csn_thread_t dev;

static void complete(struct completion *c) {
  csn_mutex_lock(&c->lock);
  c->done++;
  csn_mutex_unlock(&c->lock);
}

static void reinit_completion(struct completion *c) { c->done = 0; }

/* 0 on completion, -1 on timeout. The timeout runs out only once the
 * device is done (the wait joins it), so whether it fires does not depend
 * on how long a schedule lets main wait. */
static int wait_for_completion_timeout(struct completion *c) {
  int ret;
  csn_thread_join(&dev);
  csn_mutex_lock(&c->lock);
  ret = c->done ? 0 : -1;
  if (c->done)
    c->done--;
  csn_mutex_unlock(&c->lock);
  return ret;
}

static void *device(void *arg) {
  (void)arg;
  complete(&xfer); /* the transfer's interrupt */
  return 0;
}

static void start_transfer(void) {
  csn_thread_create(&dev, device, 0); /* the doorbell write */
  csn_preempt();
}

int main(void) {
  int ret;
  csn_mutex_init(&xfer.lock);
  start_transfer();
  reinit_completion(&xfer); /* too late: the device may be done */
  ret = wait_for_completion_timeout(&xfer);
  if (ret != 0)
    abort(); /* a completed transfer reported as timed out */
  return 0;
}
