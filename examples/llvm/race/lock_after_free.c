/* A lock on freed memory (#463). main frees the object while the thread
 * may not have started yet; the thread's first touch of the object is the
 * lock of the mutex inside it. go2lean reports the use after free at the
 * lock (line 19), as ASan does, not at the next load.
 */
#include <stdlib.h>

#include "g2l.h"

struct obj {
  g2l_mutex_t m;
  int v;
};

static struct obj *o;

static void *user(void *a) {
  (void)a;
  g2l_mutex_lock(&o->m);
  o->v++;
  g2l_mutex_unlock(&o->m);
  return 0;
}

int main(void) {
  g2l_thread_t t;

  o = malloc(sizeof *o);
  if (!o)
    return 1;
  g2l_mutex_init(&o->m);
  o->v = 0;
  g2l_thread_create(&t, user, 0);
  free(o);
  g2l_thread_join(&t);
  return 0;
}
