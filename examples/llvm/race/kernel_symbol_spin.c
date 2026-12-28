/* The same shape as kernel_symbol_mutex.c, but for the spinlock family
 * (#395): _raw_spin_lock_irqsave/_raw_spin_unlock_irqrestore are the
 * real, out-of-line names a driver's spin_lock_irqsave(l, flags) calls
 * through to on an SMP, non-debug kernel (verified by hand against
 * kernel/locking/spinlock.c and include/linux/spinlock_api_smp.h, and
 * against real bitcode from drivers/media/i2c/saa6588.c). The lock call
 * returns the flags value the unlock call is handed back; the model has
 * no IRQ state to restore, so it allocates that result but never reads
 * it (syncPrep, internal/frontend/llvm/llvm.go).
 */
#include "lht.h"

struct raw_spinlock {
  lht_mutex_t lht_mu;
};

#ifdef LHT_REPLAY
static inline unsigned long _raw_spin_lock_irqsave(struct raw_spinlock *l) {
  pthread_mutex_lock(&l->lht_mu);
  return 0;
}
static inline void _raw_spin_unlock_irqrestore(struct raw_spinlock *l,
                                                unsigned long flags) {
  (void)flags;
  pthread_mutex_unlock(&l->lht_mu);
}
#else
unsigned long _raw_spin_lock_irqsave(struct raw_spinlock *l);
void _raw_spin_unlock_irqrestore(struct raw_spinlock *l, unsigned long flags);
#endif

static struct raw_spinlock lock;
static int state = 1;
static int reg;

static void *setter(void *arg) {
  unsigned long flags;
  (void)arg;

  flags = _raw_spin_lock_irqsave(&lock);
  reg = 1;
  _raw_spin_unlock_irqrestore(&lock, flags);

  state = 0; /* after the release: races with the locked read below */

  return 0;
}

static void *reader(void *arg) {
  unsigned long flags;
  (void)arg;

  flags = _raw_spin_lock_irqsave(&lock);
  if (state)
    reg = 2; /* under the lock: races with the store above */
  _raw_spin_unlock_irqrestore(&lock, flags);

  return 0;
}

int main(void) {
  lht_thread_t a, b;

  lht_mutex_init(&lock.lht_mu);
  lht_thread_create(&a, setter, 0);
  lht_thread_create(&b, reader, 0);
  lht_thread_join(&a);
  lht_thread_join(&b);
  return state + reg;
}
