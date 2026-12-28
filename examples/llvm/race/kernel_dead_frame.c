/* A dead frame (#484): a waiter publishes a reply slot on its stack, gives
 * up after its timeout and returns, and the late reply is written through
 * the pointer it left behind. The model ends a function's stack objects
 * when it returns, so the late write is a use after return, the harm of
 * the stale-generation chain (#474) when the request lives on the stack.
 * Every access is under the lock: no data race. With FIXED the waiter
 * withdraws the slot under the lock on every exit, and a reply that comes
 * later finds none.
 */
#include <stdlib.h>
#include "lht_kernel.h"

struct msg {
  int status;
  int data;
};

static struct mutex lock;
static struct msg *slot; /* where the reply goes */

static void *device(void *arg) {
  msleep(1); /* the device answers, late or not */
  mutex_lock(&lock);
  if (slot) {
    slot->data = 7;
    slot->status = 1;
  }
  mutex_unlock(&lock);
  return 0;
}

static int call(void) {
  struct msg m = {0, 0};
  int ok;
  mutex_lock(&lock);
  slot = &m;
  mutex_unlock(&lock);
  msleep(1); /* wait for the reply, with a timeout */
  mutex_lock(&lock);
  ok = m.status;
#ifdef FIXED
  slot = NULL;
#endif
  mutex_unlock(&lock);
  return ok ? m.data : -110; /* -ETIMEDOUT leaves the slot published */
}

int main(void) {
  lht_thread_t t;
  mutex_init(&lock);
  lht_thread_create(&t, device, 0);
  call();
  lht_thread_join(&t);
  return 0;
}
