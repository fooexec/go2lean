/* #404's caller-context gap: write_fld()'s store has no lock()/unlock()
 * call of its own, so lockdom.go's per-function dataflow, run on this
 * function alone, cannot tell that its only caller, f(), always holds
 * obj.mu around the call -- it would report the store as an unguarded
 * race. CheckWrites' own inlining step (inlineForAnalysis) merges
 * write_fld() into f() first, so the store ends up in the same basic
 * blocks as f()'s lock()/unlock() calls, and the existing dataflow sees
 * it protected.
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

static void write_fld(int v) {
  obj.fld = v; /* line 23: no lock() call in this function at all */
}

void f(int v) {
  pthread_mutex_lock(&obj.mu);
  write_fld(v);
  pthread_mutex_unlock(&obj.mu);
}
