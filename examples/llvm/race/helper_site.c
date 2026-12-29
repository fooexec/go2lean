/* A race inside a scaffold's helper (#490): the model's own helper bump()
 * makes the access, and the code under test (here under a #line, as a
 * kernel model's driver code is) calls it from two threads with no lock.
 * The report names the helper's line and, after it, the line of the code
 * under test that called it ("called from drivers/demo/demo.c:N").
 */
#include "lht.h"

static int counter;

static void bump(int *p) { (*p)++; }

#line 400 "drivers/demo/demo.c"
static void *worker(void *a) {
  (void)a;
  bump(&counter);
  return 0;
}

int main(void) {
  lht_thread_t t1, t2;
  lht_thread_create(&t1, worker, 0);
  lht_thread_create(&t2, worker, 0);
  lht_thread_join(&t1);
  lht_thread_join(&t2);
  return 0;
}
