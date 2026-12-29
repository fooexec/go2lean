// leanhunter-llvm-flags: -engine exhaustive
/* A thread joined twice (#497): a helper thread joins the worker, and
 * main joins it again. A second pthread_join of one thread is undefined;
 * glibc and ASan abort ("Joining already joined thread"). leanhunter
 * reports undefined behaviour at main's join (line 26), not a certificate.
 */
#include "lht.h"

static lht_thread_t worker, reaper;

static void *work(void *a) {
  (void)a;
  return 0;
}

static void *reap(void *a) {
  (void)a;
  lht_thread_join(&worker);
  return 0;
}

int main(void) {
  lht_thread_create(&worker, work, 0);
  lht_thread_create(&reaper, reap, 0);
  lht_thread_join(&reaper);
  lht_thread_join(&worker);
  return 0;
}
