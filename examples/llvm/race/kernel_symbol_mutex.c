/* late_store.c's shape, but with no g2l_kernel.h: mutex_lock/mutex_unlock
 * keep the kernel's own names and types, declared here as the frontend
 * would see them from a real tree's own headers, with no source edit and
 * no header swap. The frontend recognises these names directly
 * (kernelSyncCall, internal/frontend/llvm/llvm.go, #395) -- this is the
 * gap that g2l_kernel.h's kernel_late_store.c does not exercise, since
 * that file is still built against the shim.
 */
#include "g2l.h"

struct mutex {
  g2l_mutex_t g2l_mu;
};

#ifdef G2L_REPLAY
static inline void mutex_lock(struct mutex *m) {
  pthread_mutex_lock(&m->g2l_mu);
}
static inline void mutex_unlock(struct mutex *m) {
  pthread_mutex_unlock(&m->g2l_mu);
}
#else
void mutex_lock(struct mutex *m);
void mutex_unlock(struct mutex *m);
#endif

static struct mutex mu;
static int state = 1;
static int reg;

static void *setter(void *arg) {
  (void)arg;

  mutex_lock(&mu);
  reg = 1;
  mutex_unlock(&mu);

  state = 0; /* after the release: races with the locked read below */

  return 0;
}

static void *reader(void *arg) {
  (void)arg;

  mutex_lock(&mu);
  if (state)
    reg = 2; /* under the lock: races with the store above */
  mutex_unlock(&mu);

  return 0;
}

int main(void) {
  g2l_thread_t a, b;

  g2l_mutex_init(&mu.g2l_mu);
  g2l_thread_create(&a, setter, 0);
  g2l_thread_create(&b, reader, 0);
  g2l_thread_join(&a);
  g2l_thread_join(&b);
  return state + reg;
}
