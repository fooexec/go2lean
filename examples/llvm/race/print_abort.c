/* A model that prints before it aborts (#485): main checks that the
 * thread has run before it, prints and aborts if not. The print used to
 * leave every failing schedule stuck at stderr, and the search said
 * "no race"; stdio is a no-op in the model now, so the search reaches the
 * abort (confirmed on the schedule).
 */
#include <stdio.h>
#include <stdlib.h>
#include "lht.h"

static int x;

static void *t1(void *a) {
  (void)a;
  lht_atomic_store(&x, 1);
  return 0;
}

int main(void) {
  lht_thread_t t;
  lht_thread_create(&t, t1, 0);
  if (lht_atomic_load(&x) == 0) {
    fprintf(stderr, "property broken: t1 has not run\n");
    abort();
  }
  lht_thread_join(&t);
  printf("ok\n");
  return 0;
}
