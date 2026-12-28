/* A stale completion (#487, the stale-generation chain of #474): one
 * completion serves every request, and a request that timed out leaves
 * its reply in flight. The next request's wait takes that late complete()
 * and reads a reply that belongs to the request before it. The model uses
 * the shim's completions: wait_for_completion_timeout() gives up at a
 * point the schedule chooses. Every access is under a lock or atomic: no
 * data race; the property is the oracle. With FIXED each request
 * re-arms the completion under the lock, and a reply for another request
 * neither completes nor writes it, the kernel's fix of this shape. (The
 * device completes under the lock: a complete() after the check, outside
 * it, would still reach the next request, which the search also finds.)
 */
#include <stdlib.h>
#include "lht_kernel.h"

static struct mutex lock;
static struct completion done;
static int cur;   /* the request in flight */
static int reply; /* the id of the request the reply answers */

static void *device(void *arg) {
  (void)arg;
  for (int k = 1; k <= 2; k++) {
    msleep(1); /* the device answers request k, late or not */
    mutex_lock(&lock);
#ifdef FIXED
    if (cur != k) {
      mutex_unlock(&lock);
      continue; /* a reply for a request that gave up */
    }
#endif
    reply = k;
    complete(&done); /* under the lock, after the check */
    mutex_unlock(&lock);
  }
  return 0;
}

static int request(int k) {
  int r;
  mutex_lock(&lock);
  cur = k;
#ifdef FIXED
  reinit_completion(&done);
#endif
  mutex_unlock(&lock);
  if (!wait_for_completion_timeout(&done, 100))
    return -110;
  mutex_lock(&lock);
  r = reply;
  mutex_unlock(&lock);
  return r;
}

int main(void) {
  lht_thread_t t;
  int r;
  mutex_init(&lock);
  init_completion(&done);
  lht_thread_create(&t, device, 0);
  request(1);
  r = request(2);
  lht_thread_join(&t);
  if (r > 0 && r != 2)
    abort(); /* request 2 returned request 1's reply */
  return 0;
}
