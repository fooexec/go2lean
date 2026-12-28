// leanhunter-llvm-flags: -engine exhaustive
/* An index passed as a thread's argument (#486): (void *)(long)i and back
 * is a pointer in no object that carries the integer, so the round trip
 * is exact. Each thread counts into its own element: no race on any
 * schedule.
 */
#include "lht.h"

static int v[2];

static void *w(void *a) {
  long i = (long)a;
  v[i]++;
  return 0;
}

int main(void) {
  lht_thread_t t[2];
  for (long i = 0; i < 2; i++)
    lht_thread_create(&t[i], w, (void *)i);
  for (int i = 0; i < 2; i++)
    lht_thread_join(&t[i]);
  return v[0] + v[1] == 2 ? 0 : 1;
}
