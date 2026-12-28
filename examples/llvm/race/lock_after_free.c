/* A lock on freed memory (#463). main frees the object while the thread
 * may not have started yet; the thread's first touch of the object is the
 * lock of the mutex inside it. countersign reports the use after free at the
 * lock (line 19), as ASan does, not at the next load.
 */
#include <stdlib.h>

#include "csn.h"

struct obj {
  csn_mutex_t m;
  int v;
};

static struct obj *o;

static void *user(void *a) {
  (void)a;
  csn_mutex_lock(&o->m);
  o->v++;
  csn_mutex_unlock(&o->m);
  return 0;
}

int main(void) {
  csn_thread_t t;

  o = malloc(sizeof *o);
  if (!o)
    return 1;
  csn_mutex_init(&o->m);
  o->v = 0;
  csn_thread_create(&t, user, 0);
  free(o);
  csn_thread_join(&t);
  return 0;
}
