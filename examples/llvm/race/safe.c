/* The same counter under a mutex: every access is ordered, no race. */
#include "g2l.h"

static int counter;
static g2l_mutex_t mu;

static void *worker(void *arg) {
  (void)arg;
  for (int i = 0; i < 4; i++) {
    g2l_mutex_lock(&mu);
    counter = counter + 1;
    g2l_mutex_unlock(&mu);
  }
  return 0;
}

int main(void) {
  g2l_thread_t a, b;
  g2l_mutex_init(&mu);
  g2l_thread_create(&a, worker, 0);
  g2l_thread_create(&b, worker, 0);
  g2l_thread_join(&a);
  g2l_thread_join(&b);
  return counter;
}
