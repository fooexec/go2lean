/* The same counter under a mutex: every access is ordered, no race. */
#include "lht.h"

static int counter;
static lht_mutex_t mu;

static void *worker(void *arg) {
  (void)arg;
  for (int i = 0; i < 4; i++) {
    lht_mutex_lock(&mu);
    counter = counter + 1;
    lht_mutex_unlock(&mu);
  }
  return 0;
}

int main(void) {
  lht_thread_t a, b;
  lht_mutex_init(&mu);
  lht_thread_create(&a, worker, 0);
  lht_thread_create(&b, worker, 0);
  lht_thread_join(&a);
  lht_thread_join(&b);
  return counter;
}
