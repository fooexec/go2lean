/* A wait queue (#487): the producer publishes `ready` under the lock and
 * wakes the queue, the consumer sleeps in wait_event() until it sees
 * `ready`, then reads the data. The bug writes the data after waking the
 * consumer: a data race with the consumer's read. With FIXED the data is
 * written before `ready`, under the lock, and the search also shows that
 * wait_event() loses no wake-up (no deadlock on any schedule).
 */
#include <stdlib.h>
#include "lht_kernel.h"

static DECLARE_WAIT_QUEUE_HEAD(wq);
static struct mutex lock;
static int ready, data;

static int is_ready(void) {
  int r;
  mutex_lock(&lock);
  r = ready;
  mutex_unlock(&lock);
  return r;
}

static void *producer(void *arg) {
  (void)arg;
  mutex_lock(&lock);
#ifdef FIXED
  data = 42;
#endif
  ready = 1;
  mutex_unlock(&lock);
  wake_up(&wq);
#ifndef FIXED
  data = 42; /* written after the consumer may have read it */
#endif
  return 0;
}

int main(void) {
  lht_thread_t t;
  int d;
  mutex_init(&lock);
  lht_thread_create(&t, producer, 0);
  wait_event(wq, is_ready());
  mutex_lock(&lock);
  d = data;
  mutex_unlock(&lock);
  lht_thread_join(&t);
  if (d != 42)
    abort();
  return 0;
}
