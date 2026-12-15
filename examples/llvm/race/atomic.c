/* An atomic store and load of the same int: two atomic accesses never
 * race, so this program is race-free. */
#include "g2l.h"

static int flag;

static void *writer(void *arg) {
  (void)arg;
  g2l_atomic_store(&flag, 1);
  return 0;
}

static void *reader(void *arg) {
  (void)arg;
  int seen = g2l_atomic_load(&flag);
  (void)seen;
  return 0;
}

int main(void) {
  g2l_thread_t a, b;
  g2l_thread_create(&a, writer, 0);
  g2l_thread_create(&b, reader, 0);
  g2l_thread_join(&a);
  g2l_thread_join(&b);
  return flag;
}
