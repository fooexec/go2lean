/* go2lean's shim for Linux kernel concurrency primitives.
 *
 * A model of a driver includes this header in place of the kernel's
 * <linux/mutex.h>, <linux/spinlock.h> and <linux/atomic.h>, and keeps the
 * kernel's call names: mutex_lock(), spin_lock_irqsave(), atomic_read(),
 * READ_ONCE(), smp_mb() and so on. The header lowers them onto g2l.h's
 * markers, so a function copied out of the kernel needs no edit to the
 * synchronisation it uses.
 *
 *   - Sleeping and spinning locks are both a g2l mutex. A spinlock's
 *     interrupt-disabling variants disable no interrupt in the replay: the
 *     model is a userspace program, and the locks only have to order
 *     accesses the way the kernel's do. Read-write locks and semaphores are
 *     mapped to the same exclusive mutex; that can only remove interleavings
 *     among readers, which never write, so a race between a writer and a
 *     locked access is still reported.
 *   - atomic_read()/atomic_set() and their relatives are the dialect's
 *     atomic load and store. An increment is a load and a store: both are
 *     atomic, so the race detector never reports them, but the model does
 *     not carry the lost-update guarantee through the pair.
 *   - READ_ONCE()/WRITE_ONCE() are plain accesses, as in the kernel: one
 *     access, no synchronisation.
 *   - smp_load_acquire()/smp_store_release() are an atomic load and store,
 *     and therefore acquire and release. smp_mb() and friends forward to
 *     g2l_fence(), which the model does not order accesses through: an
 *     ordering that a fence alone provides can be reported as a race, as
 *     with g2l_fence() itself.
 *   - msleep() and the delay helpers are no-ops in the model (they are not
 *     scheduling points there) and sleep in the replay.
 *
 * This is for cut-down models, not for building the kernel: it defines the
 * lock and atomic types and operations, and nothing else. RCU is not
 * modelled; a model that uses it can define rcu_read_lock() and friends
 * itself, but rcu_dereference() needs the acquisition this header's
 * smp_load_acquire() provides.
 */
#ifndef GO2LEAN_G2L_KERNEL_H
#define GO2LEAN_G2L_KERNEL_H

#include <stdbool.h>
#include <stddef.h>

#include "g2l.h"

#ifdef G2L_REPLAY
#include <unistd.h>
#endif

/* Sleeping locks. */

struct mutex {
  g2l_mutex_t g2l_mu;
};

#ifdef G2L_REPLAY
#define G2L_MUTEX_INITIALIZER { PTHREAD_MUTEX_INITIALIZER }
#else
#define G2L_MUTEX_INITIALIZER { { 0 } }
#endif

#define DEFINE_MUTEX(name) struct mutex name = G2L_MUTEX_INITIALIZER

#define mutex_init(m) g2l_mutex_init(&(m)->g2l_mu)
#define mutex_destroy(m) ((void)(m))
#define mutex_lock(m) g2l_mutex_lock(&(m)->g2l_mu)
#define mutex_unlock(m) g2l_mutex_unlock(&(m)->g2l_mu)
#define mutex_lock_interruptible(m) (g2l_mutex_lock(&(m)->g2l_mu), 0)
#define mutex_lock_killable(m) (g2l_mutex_lock(&(m)->g2l_mu), 0)

/* Spinning locks. */

typedef struct {
  g2l_mutex_t g2l_mu;
} spinlock_t;

#define DEFINE_SPINLOCK(name) spinlock_t name = G2L_MUTEX_INITIALIZER

#define spin_lock_init(l) g2l_mutex_init(&(l)->g2l_mu)
#define spin_lock(l) g2l_mutex_lock(&(l)->g2l_mu)
#define spin_unlock(l) g2l_mutex_unlock(&(l)->g2l_mu)
#define spin_lock_bh(l) g2l_mutex_lock(&(l)->g2l_mu)
#define spin_unlock_bh(l) g2l_mutex_unlock(&(l)->g2l_mu)
#define spin_lock_irq(l) g2l_mutex_lock(&(l)->g2l_mu)
#define spin_unlock_irq(l) g2l_mutex_unlock(&(l)->g2l_mu)
#define spin_lock_irqsave(l, flags) \
  do {                              \
    (flags) = 0;                    \
    g2l_mutex_lock(&(l)->g2l_mu);   \
  } while (0)
#define spin_unlock_irqrestore(l, flags) \
  do {                                   \
    (void)(flags);                       \
    g2l_mutex_unlock(&(l)->g2l_mu);      \
  } while (0)
#define raw_spin_lock(l) spin_lock(l)
#define raw_spin_unlock(l) spin_unlock(l)
#define raw_spin_lock_irqsave(l, flags) spin_lock_irqsave(l, flags)
#define raw_spin_unlock_irqrestore(l, flags) spin_unlock_irqrestore(l, flags)

/* Read-write locks and semaphores: an exclusive mutex (see the top). */

typedef struct {
  g2l_mutex_t g2l_mu;
} rwlock_t;

#define rwlock_init(l) g2l_mutex_init(&(l)->g2l_mu)
#define read_lock(l) g2l_mutex_lock(&(l)->g2l_mu)
#define read_unlock(l) g2l_mutex_unlock(&(l)->g2l_mu)
#define write_lock(l) g2l_mutex_lock(&(l)->g2l_mu)
#define write_unlock(l) g2l_mutex_unlock(&(l)->g2l_mu)

struct rw_semaphore {
  g2l_mutex_t g2l_mu;
};

#define init_rwsem(s) g2l_mutex_init(&(s)->g2l_mu)
#define down_read(s) g2l_mutex_lock(&(s)->g2l_mu)
#define up_read(s) g2l_mutex_unlock(&(s)->g2l_mu)
#define down_write(s) g2l_mutex_lock(&(s)->g2l_mu)
#define up_write(s) g2l_mutex_unlock(&(s)->g2l_mu)

struct semaphore {
  g2l_mutex_t g2l_mu;
};

#define sema_init(s, n) g2l_mutex_init(&(s)->g2l_mu)
#define down(s) g2l_mutex_lock(&(s)->g2l_mu)
#define up(s) g2l_mutex_unlock(&(s)->g2l_mu)

/* Atomics. */

typedef struct {
  int counter;
} atomic_t;
typedef struct {
  long counter;
} atomic_long_t;
typedef struct {
  long long counter;
} atomic64_t;

#define atomic_read(v) g2l_atomic_load(&(v)->counter)
#define atomic_set(v, i) g2l_atomic_store(&(v)->counter, (i))
#define atomic_add(i, v) \
  g2l_atomic_store(&(v)->counter, g2l_atomic_load(&(v)->counter) + (i))
#define atomic_sub(i, v) \
  g2l_atomic_store(&(v)->counter, g2l_atomic_load(&(v)->counter) - (i))
#define atomic_inc(v) atomic_add(1, v)
#define atomic_dec(v) atomic_sub(1, v)
#define atomic_inc_return(v) (atomic_inc(v), atomic_read(v))
#define atomic_dec_return(v) (atomic_dec(v), atomic_read(v))
#define atomic_dec_and_test(v) (atomic_dec_return(v) == 0)
#define atomic_inc_and_test(v) (atomic_inc_return(v) == 0)
#define atomic_sub_and_test(i, v) (atomic_sub((i), (v)), atomic_read(v) == 0)

#define atomic_long_read(v) g2l_atomic_load(&(v)->counter)
#define atomic_long_set(v, i) g2l_atomic_store(&(v)->counter, (i))
#define atomic_long_inc(v) atomic_long_set(v, atomic_long_read(v) + 1)
#define atomic_long_dec(v) atomic_long_set(v, atomic_long_read(v) - 1)

/* One plain access, as in the kernel. */
#define READ_ONCE(x) (*(const volatile __typeof__(x) *)&(x))
#define WRITE_ONCE(x, v) (*(volatile __typeof__(x) *)&(x) = (v))

/* Acquire and release: the dialect's atomic load and store. The pointee
 * must be int, long or a pointer (the shim's atomic ABI widths). */
#define smp_load_acquire(p) g2l_atomic_load(p)
#define smp_store_release(p, v) g2l_atomic_store(p, v)

#define smp_mb() g2l_fence()
#define smp_rmb() g2l_fence()
#define smp_wmb() g2l_fence()
#define barrier() g2l_fence()

/* Delays: real sleeps in the replay, no-ops in the model. */
#ifdef G2L_REPLAY
#define msleep(m) usleep((m) * 1000)
#define usleep_range(lo, hi) usleep((lo))
#define udelay(u) usleep((u))
#define fsleep(us) usleep((us))
#else
#define msleep(m) ((void)(m))
#define usleep_range(lo, hi) ((void)(lo), (void)(hi))
#define udelay(u) ((void)(u))
#define fsleep(us) ((void)(us))
#endif

#endif /* GO2LEAN_G2L_KERNEL_H */
