/* late_store.c's shape, but with no lht_kernel.h: mutex_lock/mutex_unlock
 * keep the kernel's own names and types, declared here as the frontend
 * would see them from a real tree's own headers, with no source edit and
 * no header swap. The frontend recognises these names directly
 * (kernelSyncCall, internal/frontend/llvm/llvm.go, #395) -- this is the
 * gap that lht_kernel.h's kernel_late_store.c does not exercise, since
 * that file is still built against the shim.
 */
#include "lht.h"

struct mutex {
  lht_mutex_t lht_mu;
};

#ifdef LHT_REPLAY
static inline void mutex_lock(struct mutex *m) {
  pthread_mutex_lock(&m->lht_mu);
}
static inline void mutex_unlock(struct mutex *m) {
  pthread_mutex_unlock(&m->lht_mu);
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
  lht_thread_t a, b;

  lht_mutex_init(&mu.lht_mu);
  lht_thread_create(&a, setter, 0);
  lht_thread_create(&b, reader, 0);
  lht_thread_join(&a);
  lht_thread_join(&b);
  return state + reg;
}
