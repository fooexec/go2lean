/* Two threads increment a non-atomic counter: a data race. */
#include "lht.h"

static int counter;

static void *worker(void *arg) {
  (void)arg;
  for (int i = 0; i < 8; i++) {
    counter = counter + 1;
  }
  return 0;
}

int main(void) {
  lht_thread_t a, b;
  lht_thread_create(&a, worker, 0);
  lht_thread_create(&b, worker, 0);
  lht_thread_join(&a);
  lht_thread_join(&b);
  return counter;
}
