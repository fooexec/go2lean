/* A stage-1 false positive for scripts/race-funnel.sh's unguarded-write
 * rule (#397): f()'s store to obj.fld sits right after an `if` that
 * follows an *unrelated* unlock, the exact shape
 * race-funnel-unguarded-write.cocci's third branch flags ("unlock(E);
 * ... if (...) X->fld@p = ...;"). But a second lock() of the same mutex
 * sits between that unlock and the store, inside the same `if`, so the
 * store is actually protected -- stage 1's textual scan cannot see that,
 * internal/frontend/llvm's lock-dominance analysis (lockdom.go) can.
 */
#include "g2l.h"

struct s {
  g2l_mutex_t mu;
  int fld;
};
struct s obj;

void f(int cond) {
  g2l_mutex_lock(&obj.mu);
  int x = obj.fld;
  (void)x;
  g2l_mutex_unlock(&obj.mu);
  if (cond) {
    g2l_mutex_lock(&obj.mu);
    obj.fld = 1; /* looks unguarded to stage 1; really locked */
    g2l_mutex_unlock(&obj.mu);
  }
}

static void *worker(void *arg) {
  f(*(int *)arg);
  return 0;
}

int main(void) {
  g2l_thread_t a, b;
  int yes = 1;
  g2l_mutex_init(&obj.mu);
  g2l_thread_create(&a, worker, &yes);
  g2l_thread_create(&b, worker, &yes);
  g2l_thread_join(&a);
  g2l_thread_join(&b);
  return obj.fld;
}
