/* A lock on freed memory (#463). main frees the object while the thread
 * may not have started yet; the thread's first touch of the object is the
 * lock of the mutex inside it. leanhunter reports the use after free at the
 * lock (line 19), as ASan does, not at the next load.
 */
#include <stdlib.h>

#include "lht.h"

struct obj {
  lht_mutex_t m;
  int v;
};

static struct obj *o;

static void *user(void *a) {
  (void)a;
  lht_mutex_lock(&o->m);
  o->v++;
  lht_mutex_unlock(&o->m);
  return 0;
}

int main(void) {
  lht_thread_t t;

  o = malloc(sizeof *o);
  if (!o)
    return 1;
  lht_mutex_init(&o->m);
  o->v = 0;
  lht_thread_create(&t, user, 0);
  free(o);
  lht_thread_join(&t);
  return 0;
}
