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
 *   - cond_resched() and schedule() are g2l_preempt(), a scheduling point.
 *   - RCU's read side, guard()/scoped_guard() and threaded interrupts are
 *     at the end of the file, each with what it keeps of the kernel.
 *
 * This is for cut-down models, not for building the kernel: it defines the
 * lock, atomic, RCU, guard and interrupt types and operations, and nothing
 * else.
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

/* A scheduling point (#436): any thread may run next, and nothing is
 * ordered. Put one where the kernel can be preempted between two steps no
 * lock separates. cond_resched() and schedule() are the same point. */
#define cond_resched() g2l_preempt()
#define schedule() g2l_preempt()

/* RCU, read side (#436). A read-side section is counted, not locked:
 * readers do not exclude each other and nest. synchronize_rcu() waits,
 * at scheduling points, until no section is open; that is a grace period
 * for every reader that started before it (and, coarser than the kernel,
 * for those that started since). rcu_dereference() is an acquiring load
 * followed by a scheduling point, so an updater can run between a
 * reader's load and its use; rcu_assign_pointer() is a releasing store.
 *
 * The count is kept under a lock of its own, which orders each section's
 * start and end with synchronize_rcu(); an updater's write before
 * synchronize_rcu() is therefore ordered before a section that starts
 * after it, which the kernel does not promise: such a race is not
 * reported. call_rcu() and kfree_rcu() are not provided (they do not
 * wait in the kernel; a model frees after synchronize_rcu() instead).
 * One translation unit holds the count. */
static struct mutex __g2l_rcu_lock = G2L_MUTEX_INITIALIZER;
static int __g2l_rcu_readers;

static inline void rcu_read_lock(void) {
  mutex_lock(&__g2l_rcu_lock);
  __g2l_rcu_readers++;
  mutex_unlock(&__g2l_rcu_lock);
}
static inline void rcu_read_unlock(void) {
  mutex_lock(&__g2l_rcu_lock);
  __g2l_rcu_readers--;
  mutex_unlock(&__g2l_rcu_lock);
}
static inline void synchronize_rcu(void) {
  for (;;) {
    int open;
    mutex_lock(&__g2l_rcu_lock);
    open = __g2l_rcu_readers;
    mutex_unlock(&__g2l_rcu_lock);
    if (!open)
      return;
    g2l_preempt();
  }
}
#define rcu_read_lock_bh() rcu_read_lock()
#define rcu_read_unlock_bh() rcu_read_unlock()
#define rcu_read_lock_sched() rcu_read_lock()
#define rcu_read_unlock_sched() rcu_read_unlock()
#define synchronize_rcu_expedited() synchronize_rcu()
#define synchronize_net() synchronize_rcu()
#define rcu_dereference(p)                                           \
  ({                                                                 \
    __typeof__(p) __g2l_rcu_p = (__typeof__(p))g2l_atomic_load(&(p)); \
    g2l_preempt();                                                   \
    __g2l_rcu_p;                                                     \
  })
#define rcu_dereference_bh(p) rcu_dereference(p)
#define rcu_dereference_sched(p) rcu_dereference(p)
#define rcu_dereference_check(p, c) rcu_dereference(p)
/* Under the update-side lock: a plain read, as in the kernel. */
#define rcu_dereference_protected(p, c) (p)
#define rcu_access_pointer(p) ((__typeof__(p))g2l_atomic_load(&(p)))
#define rcu_assign_pointer(p, v) g2l_atomic_store(&(p), (v))
#define RCU_INIT_POINTER(p, v) g2l_atomic_store(&(p), (v))
#define __rcu

/* guard() and scoped_guard() (#436), on __attribute__((cleanup)) as in
 * the kernel's <linux/cleanup.h>: guard(mutex)(&lock) holds the lock to the
 * end of the scope, scoped_guard(mutex, &lock) { ... } for the block. A
 * guard class NAME is a type class_NAME_t, a constructor that takes the
 * lock and a destructor that frees it. scoped_guard is two nested loops on
 * an int flag (the kernel's loop flag is a pointer constant, which the
 * model also follows since #438); break and return leave it, freeing the
 * lock. */
#define __G2L_CAT2(a, b) a##b
#define __G2L_CAT(a, b) __G2L_CAT2(a, b)
#define __G2L_UNIQ(p) __G2L_CAT(p, __COUNTER__)
#define __G2L_GUARD_CLASS(name, type, lock, unlock)                       \
  typedef type *class_##name##_t;                                         \
  static inline class_##name##_t class_##name##_constructor(type *l) {    \
    lock;                                                                 \
    return l;                                                             \
  }                                                                       \
  static inline void class_##name##_destructor(class_##name##_t *p) {     \
    type *l = *p;                                                         \
    if (l)                                                                \
      unlock;                                                             \
  }
__G2L_GUARD_CLASS(mutex, struct mutex, mutex_lock(l), mutex_unlock(l))
__G2L_GUARD_CLASS(spinlock, spinlock_t, spin_lock(l), spin_unlock(l))
__G2L_GUARD_CLASS(spinlock_irq, spinlock_t, spin_lock_irq(l), spin_unlock_irq(l))
__G2L_GUARD_CLASS(spinlock_bh, spinlock_t, spin_lock_bh(l), spin_unlock_bh(l))
__G2L_GUARD_CLASS(spinlock_irqsave, spinlock_t, spin_lock(l), spin_unlock(l))
__G2L_GUARD_CLASS(raw_spinlock, spinlock_t, spin_lock(l), spin_unlock(l))
__G2L_GUARD_CLASS(raw_spinlock_irqsave, spinlock_t, spin_lock(l), spin_unlock(l))
__G2L_GUARD_CLASS(read_lock, rwlock_t, read_lock(l), read_unlock(l))
__G2L_GUARD_CLASS(write_lock, rwlock_t, write_lock(l), write_unlock(l))
__G2L_GUARD_CLASS(rwsem_read, struct rw_semaphore, down_read(l), up_read(l))
__G2L_GUARD_CLASS(rwsem_write, struct rw_semaphore, down_write(l), up_write(l))
typedef int class_rcu_t;
static inline class_rcu_t class_rcu_constructor(void) {
  rcu_read_lock();
  return 1;
}
static inline void class_rcu_destructor(class_rcu_t *p) {
  if (*p)
    rcu_read_unlock();
}
#define guard(name) \
  class_##name##_t __G2L_UNIQ(__g2l_guard_) __attribute__((cleanup(class_##name##_destructor), unused)) = class_##name##_constructor
#define __G2L_SCOPED_GUARD(name, id, once, ...)                                          \
  for (int once = 1; once; once = 0)                                                     \
    for (class_##name##_t id __attribute__((cleanup(class_##name##_destructor), unused)) = \
             class_##name##_constructor(__VA_ARGS__);                                    \
         once; once = 0)
#define __G2L_SCOPED_GUARD_N(name, n, ...) \
  __G2L_SCOPED_GUARD(name, __G2L_CAT(__g2l_scoped_, n), __G2L_CAT(__g2l_once_, n), __VA_ARGS__)
#define scoped_guard(name, ...) __G2L_SCOPED_GUARD_N(name, __COUNTER__, __VA_ARGS__)

/* Interrupts (#436). request_irq() and request_threaded_irq() register a
 * handler on an interrupt line (0 to G2L_NR_IRQS - 1); the device side of a
 * model, a thread of its own, raises the line with g2l_irq_fire(irq). A
 * fire runs every handler on the line in turn, as one interrupt does
 * (IRQF_SHARED co-sharers included), and each threaded handler whose hard
 * handler returned IRQ_WAKE_THREAD (a NULL hard handler always does) after
 * them, in the firing thread. The kernel's guarantees hold:
 *
 *   - hard handlers of a line never run concurrently with each other, and
 *     an action's threaded handler never with itself; a hard handler can
 *     run alongside the threaded handler of the previous interrupt, unless
 *     the line was requested IRQF_ONESHOT;
 *   - synchronize_irq() returns once no handler of the line, hard or
 *     threaded, is running, and a wake-up already given is run first;
 *   - disable_irq_nosync() stops new handlers (it nests, enable_irq()
 *     undoes one), disable_irq() also waits as synchronize_irq() does;
 *   - free_irq() and devm_free_irq() remove the action and wait.
 *
 * A fire on a line that is disabled or has no action does nothing: the
 * interrupt is lost, not kept pending. disable_irq() from a handler of its
 * own line never returns, as in the kernel. */
#ifndef G2L_NR_IRQS
#define G2L_NR_IRQS 4
#endif
#define G2L_IRQ_ACTIONS 2
typedef enum irqreturn { IRQ_NONE = 0, IRQ_HANDLED = 1, IRQ_WAKE_THREAD = 2 } irqreturn_t;
typedef irqreturn_t (*irq_handler_t)(int, void *);
#define IRQF_SHARED 0x80UL
#define IRQF_ONESHOT 0x2000UL
#define IRQF_TRIGGER_NONE 0UL
#define IRQF_TRIGGER_RISING 1UL
#define IRQF_TRIGGER_FALLING 2UL
#define IRQF_TRIGGER_HIGH 4UL
#define IRQF_TRIGGER_LOW 8UL
#define IRQ_RETVAL(x) ((x) ? IRQ_HANDLED : IRQ_NONE)
struct __g2l_irq_action {
  irq_handler_t handler, thread_fn;
  void *dev_id;
  int on;
  struct mutex thread; /* held while the threaded handler runs */
};
struct __g2l_irq_line {
  struct mutex hard; /* held while the hard handlers run */
  int depth;         /* disable_irq() nesting, read and written atomically */
  int oneshot;
  struct __g2l_irq_action act[G2L_IRQ_ACTIONS];
};
static struct __g2l_irq_line __g2l_irqs[G2L_NR_IRQS];

static inline int request_threaded_irq(unsigned irq, irq_handler_t handler, irq_handler_t thread_fn,
                                       unsigned long flags, const char *name, void *dev_id) {
  struct __g2l_irq_line *l = &__g2l_irqs[irq % G2L_NR_IRQS];
  int i, r = -16; /* -EBUSY */
  (void)name;
  mutex_lock(&l->hard);
  for (i = 0; i < G2L_IRQ_ACTIONS; i++)
    if (!l->act[i].on) {
      l->act[i].handler = handler;
      l->act[i].thread_fn = thread_fn;
      l->act[i].dev_id = dev_id;
      l->act[i].on = 1;
      if (flags & IRQF_ONESHOT)
        l->oneshot = 1;
      r = 0;
      break;
    }
  mutex_unlock(&l->hard);
  return r;
}
#define request_irq(irq, handler, flags, name, dev) request_threaded_irq((irq), (handler), NULL, (flags), (name), (dev))
#define devm_request_threaded_irq(d, irq, handler, thread_fn, flags, name, dev) \
  ((void)(d), request_threaded_irq((irq), (handler), (thread_fn), (flags), (name), (dev)))
#define devm_request_irq(d, irq, handler, flags, name, dev) \
  ((void)(d), request_threaded_irq((irq), (handler), NULL, (flags), (name), (dev)))

static inline void synchronize_hardirq(unsigned irq) {
  struct __g2l_irq_line *l = &__g2l_irqs[irq % G2L_NR_IRQS];
  mutex_lock(&l->hard);
  mutex_unlock(&l->hard);
}
static inline void synchronize_irq(unsigned irq) {
  struct __g2l_irq_line *l = &__g2l_irqs[irq % G2L_NR_IRQS];
  int i;
  /* A fire takes an action's thread lock before it frees the hard one, so
   * once the hard lock is passed no wake-up can slip between. */
  mutex_lock(&l->hard);
  mutex_unlock(&l->hard);
  for (i = 0; i < G2L_IRQ_ACTIONS; i++) {
    mutex_lock(&l->act[i].thread);
    mutex_unlock(&l->act[i].thread);
  }
}
static inline void disable_irq_nosync(unsigned irq) {
  struct __g2l_irq_line *l = &__g2l_irqs[irq % G2L_NR_IRQS];
  g2l_atomic_store(&l->depth, g2l_atomic_load(&l->depth) + 1);
}
static inline void disable_irq(unsigned irq) {
  disable_irq_nosync(irq);
  synchronize_irq(irq);
}
static inline void enable_irq(unsigned irq) {
  struct __g2l_irq_line *l = &__g2l_irqs[irq % G2L_NR_IRQS];
  g2l_atomic_store(&l->depth, g2l_atomic_load(&l->depth) - 1);
}
static inline void free_irq(unsigned irq, void *dev_id) {
  struct __g2l_irq_line *l = &__g2l_irqs[irq % G2L_NR_IRQS];
  int i;
  mutex_lock(&l->hard);
  for (i = 0; i < G2L_IRQ_ACTIONS; i++)
    if (l->act[i].on && l->act[i].dev_id == dev_id)
      l->act[i].on = 0;
  mutex_unlock(&l->hard);
  synchronize_irq(irq);
}
#define devm_free_irq(d, irq, dev_id) ((void)(d), free_irq((irq), (dev_id)))

/* The device raises line irq (from a thread of the model's own). */
static inline void g2l_irq_fire(unsigned irq) {
  struct __g2l_irq_line *l = &__g2l_irqs[irq % G2L_NR_IRQS];
  int i, wake[G2L_IRQ_ACTIONS] = { 0 };
  mutex_lock(&l->hard);
  if (g2l_atomic_load(&l->depth) > 0) {
    mutex_unlock(&l->hard);
    return;
  }
  for (i = 0; i < G2L_IRQ_ACTIONS; i++) {
    struct __g2l_irq_action *a = &l->act[i];
    if (a->on) {
      irqreturn_t r = a->handler ? a->handler((int)irq, a->dev_id) : IRQ_WAKE_THREAD;
      wake[i] = r == IRQ_WAKE_THREAD && a->thread_fn;
    }
  }
  for (i = 0; i < G2L_IRQ_ACTIONS; i++)
    if (wake[i])
      mutex_lock(&l->act[i].thread);
  if (!l->oneshot)
    mutex_unlock(&l->hard);
  for (i = 0; i < G2L_IRQ_ACTIONS; i++)
    if (wake[i]) {
      l->act[i].thread_fn((int)irq, l->act[i].dev_id);
      mutex_unlock(&l->act[i].thread);
    }
  if (l->oneshot)
    mutex_unlock(&l->hard);
}

#endif /* GO2LEAN_G2L_KERNEL_H */
