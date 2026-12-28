/* An xarray lookup used after the entry was erased and freed (#487): the
 * lookup reads without the lock, as the kernel's RCU lookup does, and the
 * eraser frees the entry as soon as xa_erase() returns. Without RCU or a
 * reference that holds the object, the user's access can come after the
 * free: a use after free. With FIXED the user looks up and uses the entry
 * under xa_lock, which xa_erase() takes too.
 */
#include <stdlib.h>
#include "lht_kernel.h"

struct obj {
  int v;
};

static struct xarray xa;

static void *user(void *arg) {
  struct obj *o;
  (void)arg;
#ifdef FIXED
  xa_lock(&xa);
#endif
  o = xa_load(&xa, 7);
  if (o)
    o->v++;
#ifdef FIXED
  xa_unlock(&xa);
#endif
  return 0;
}

static void *eraser(void *arg) {
  (void)arg;
  free(xa_erase(&xa, 7));
  return 0;
}

int main(void) {
  lht_thread_t t1, t2;
  struct obj *o = malloc(sizeof *o);
  o->v = 0;
  xa_init(&xa);
  xa_store(&xa, 7, o, 0);
  lht_thread_create(&t1, user, 0);
  lht_thread_create(&t2, eraser, 0);
  lht_thread_join(&t1);
  lht_thread_join(&t2);
  return 0;
}
