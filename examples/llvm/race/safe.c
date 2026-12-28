/* The same counter under a mutex: every access is ordered, no race. */
#include "csn.h"

static int counter;
static csn_mutex_t mu;

static void *worker(void *arg) {
  (void)arg;
  for (int i = 0; i < 4; i++) {
    csn_mutex_lock(&mu);
    counter = counter + 1;
    csn_mutex_unlock(&mu);
  }
  return 0;
}

int main(void) {
  csn_thread_t a, b;
  csn_mutex_init(&mu);
  csn_thread_create(&a, worker, 0);
  csn_thread_create(&b, worker, 0);
  csn_thread_join(&a);
  csn_thread_join(&b);
  return counter;
}
