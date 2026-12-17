/* #404's callee-effects gap: f() locks and unlocks obj.mu only through
 * my_lock()/my_unlock(), names lockCallKind's fixed symbol table does
 * not recognise, so lockdom.go's per-function dataflow, run on f() as
 * it stands, sees no lock event at all and would report the store as
 * an unguarded race. CheckWrites' own inlining step merges my_lock()'s
 * and my_unlock()'s bodies -- each just one call to the real,
 * recognised pthread_mutex_lock()/unlock() -- into f()'s own basic
 * blocks, and the existing dataflow sees it protected.
 *
 * Not a concurrency example for scripts/llvm-regress.sh: this directory
 * is not in its examples/llvm/race/*.c glob, on purpose, since this file
 * only exercises lockdom.go's static analysis, not the concurrent model.
 */
#include <pthread.h>

struct s {
  pthread_mutex_t mu;
  int fld;
};
struct s obj;

static void my_lock(pthread_mutex_t *m) { pthread_mutex_lock(m); }
static void my_unlock(pthread_mutex_t *m) { pthread_mutex_unlock(m); }

void f(int v) {
  my_lock(&obj.mu);
  obj.fld = v; /* line 27: locked only through an unrecognised wrapper */
  my_unlock(&obj.mu);
}
