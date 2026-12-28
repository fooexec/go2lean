// leanhunter-llvm-flags: -engine exhaustive
/* A polling wait (#489): main waits for the last reference to drop by
 * taking the lock, checking, dropping it and sleeping, then frees what the
 * reference guarded. Every round ticks the clocks, so the exhaustive
 * search used to reach a new state each round and never end; it hashes
 * clocks by rank now and the loop's states repeat. The putter uses the
 * buffer once more after dropping its reference: a use after free on some
 * schedule. With FIXED the last use comes first, and the search exhausts.
 */
#include <stdlib.h>
#include "lht_kernel.h"

static struct mutex m;
static int refs = 1;
static int *buf;

static void *put(void *a) {
  (void)a;
  mutex_lock(&m);
#ifdef FIXED
  buf[0]++; /* the last use, under the reference */
#endif
  refs--;
  mutex_unlock(&m);
#ifndef FIXED
  lht_preempt(); /* the kernel can be preempted after the unlock */
  buf[0]++;      /* the reference is gone: main may have freed it */
#endif
  return 0;
}

int main(void) {
  lht_thread_t t;
  mutex_init(&m);
  buf = calloc(1, sizeof *buf);
  lht_thread_create(&t, put, 0);
  for (;;) { /* wait for the last reference */
    int done;
    mutex_lock(&m);
    done = refs == 0;
    mutex_unlock(&m);
    if (done)
      break;
    msleep(1);
  }
  free(buf);
  lht_thread_join(&t);
  return 0;
}
