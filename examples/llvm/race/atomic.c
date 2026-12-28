/* An atomic store and load of the same int: two atomic accesses never
 * race, so this program is race-free. */
#include "lht.h"

static int flag;

static void *writer(void *arg) {
  (void)arg;
  lht_atomic_store(&flag, 1);
  return 0;
}

static void *reader(void *arg) {
  (void)arg;
  int seen = lht_atomic_load(&flag);
  (void)seen;
  return 0;
}

int main(void) {
  lht_thread_t a, b;
  lht_thread_create(&a, writer, 0);
  lht_thread_create(&b, reader, 0);
  lht_thread_join(&a);
  lht_thread_join(&b);
  return flag;
}
