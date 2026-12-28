/* Two threads increment a non-atomic counter: a data race. */
#include "csn.h"

static int counter;

static void *worker(void *arg) {
  (void)arg;
  for (int i = 0; i < 8; i++) {
    counter = counter + 1;
  }
  return 0;
}

int main(void) {
  csn_thread_t a, b;
  csn_thread_create(&a, worker, 0);
  csn_thread_create(&b, worker, 0);
  csn_thread_join(&a);
  csn_thread_join(&b);
  return counter;
}
