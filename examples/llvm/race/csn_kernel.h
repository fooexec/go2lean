/* countersign's shim for Linux kernel concurrency primitives.
 *
 * A model of a driver includes this header in place of the kernel's
 * <linux/mutex.h>, <linux/spinlock.h> and <linux/atomic.h>, and keeps the
 * kernel's call names: mutex_lock(), spin_lock_irqsave(), atomic_read(),
 * READ_ONCE(), smp_mb() and so on. The header lowers them onto csn.h's
 * markers, so a function copied out of the kernel needs no edit to the
 * synchronisation it uses.
 *
 *   - Sleeping and spinning locks are both a csn mutex. A spinlock's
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
 *     csn_fence(), which the model does not order accesses through: an
 *     ordering that a fence alone provides can be reported as a race, as
 *     with csn_fence() itself.
 *   - A sleep is a scheduling point (#473): msleep(), msleep_interruptible(),
 *     ssleep(), usleep_range(), fsleep() above 10 us, schedule_timeout*()
 *     and might_sleep() are csn_preempt() in the model, and sleep (then
 *     yield) in the replay. In the kernel another thread, or the device's
 *     interrupt, runs during every sleep, so a register write, a sleep for
 *     the device and a read of the result are three steps another thread
 *     can come between. udelay(), ndelay() and mdelay() busy-wait in the
 *     kernel and stay inside the step. A scaffold's stub for a transfer
 *     that sleeps (I2C, SPI, regmap on a sleeping bus, a firmware call)
 *     should end with csn_preempt() too. Define CSN_SLEEP_NO_PREEMPT before
 *     including this header for the old behaviour (sleeps inside the step).
 *
 *   - cond_resched() and schedule() are csn_preempt(), a scheduling point.
 *     So is a doorbell or other MMIO write that starts a device in a model
 *     of it: follow it with csn_preempt(), or the device can never run
 *     between the start and the next statement (lost_wakeup.c, #430).
 *   - RCU's read side, guard()/scoped_guard(), threaded interrupts,
 *     workqueues and devres are at the end of the file, each with what it
 *     keeps of the kernel.
 *
 * This is for cut-down models, not for building the kernel: it defines the
 * lock, atomic, RCU, guard, interrupt, workqueue and devres types and
 * operations, and nothing else.
 */
#ifndef COUNTERSIGN_CSN_KERNEL_H
#define COUNTERSIGN_CSN_KERNEL_H

#include <stdbool.h>
#include <stddef.h>
#include <stdlib.h>

#include "csn.h"

#ifdef CSN_REPLAY
#include <unistd.h>
#endif

/* Sleeping locks. */

struct mutex {
  csn_mutex_t csn_mu;
};

#ifdef CSN_REPLAY
#define CSN_MUTEX_INITIALIZER { PTHREAD_MUTEX_INITIALIZER }
#else
#define CSN_MUTEX_INITIALIZER { { 0 } }
#endif

#define DEFINE_MUTEX(name) struct mutex name = CSN_MUTEX_INITIALIZER

#define mutex_init(m) csn_mutex_init(&(m)->csn_mu)
#define mutex_destroy(m) ((void)(m))
#define mutex_lock(m) csn_mutex_lock(&(m)->csn_mu)
#define mutex_unlock(m) csn_mutex_unlock(&(m)->csn_mu)
#define mutex_lock_interruptible(m) (csn_mutex_lock(&(m)->csn_mu), 0)
#define mutex_lock_killable(m) (csn_mutex_lock(&(m)->csn_mu), 0)

/* Spinning locks. */

typedef struct {
  csn_mutex_t csn_mu;
} spinlock_t;

#define DEFINE_SPINLOCK(name) spinlock_t name = CSN_MUTEX_INITIALIZER

#define spin_lock_init(l) csn_mutex_init(&(l)->csn_mu)
#define spin_lock(l) csn_mutex_lock(&(l)->csn_mu)
#define spin_unlock(l) csn_mutex_unlock(&(l)->csn_mu)
#define spin_lock_bh(l) csn_mutex_lock(&(l)->csn_mu)
#define spin_unlock_bh(l) csn_mutex_unlock(&(l)->csn_mu)
#define spin_lock_irq(l) csn_mutex_lock(&(l)->csn_mu)
#define spin_unlock_irq(l) csn_mutex_unlock(&(l)->csn_mu)
#define spin_lock_irqsave(l, flags) \
  do {                              \
    (flags) = 0;                    \
    csn_mutex_lock(&(l)->csn_mu);   \
  } while (0)
#define spin_unlock_irqrestore(l, flags) \
  do {                                   \
    (void)(flags);                       \
    csn_mutex_unlock(&(l)->csn_mu);      \
  } while (0)
#define raw_spin_lock(l) spin_lock(l)
#define raw_spin_unlock(l) spin_unlock(l)
#define raw_spin_lock_irqsave(l, flags) spin_lock_irqsave(l, flags)
#define raw_spin_unlock_irqrestore(l, flags) spin_unlock_irqrestore(l, flags)

/* Read-write locks and semaphores: an exclusive mutex (see the top). */

typedef struct {
  csn_mutex_t csn_mu;
} rwlock_t;

#define rwlock_init(l) csn_mutex_init(&(l)->csn_mu)
#define read_lock(l) csn_mutex_lock(&(l)->csn_mu)
#define read_unlock(l) csn_mutex_unlock(&(l)->csn_mu)
#define write_lock(l) csn_mutex_lock(&(l)->csn_mu)
#define write_unlock(l) csn_mutex_unlock(&(l)->csn_mu)

struct rw_semaphore {
  csn_mutex_t csn_mu;
};

#define init_rwsem(s) csn_mutex_init(&(s)->csn_mu)
#define down_read(s) csn_mutex_lock(&(s)->csn_mu)
#define up_read(s) csn_mutex_unlock(&(s)->csn_mu)
#define down_write(s) csn_mutex_lock(&(s)->csn_mu)
#define up_write(s) csn_mutex_unlock(&(s)->csn_mu)

struct semaphore {
  csn_mutex_t csn_mu;
};

#define sema_init(s, n) csn_mutex_init(&(s)->csn_mu)
#define down(s) csn_mutex_lock(&(s)->csn_mu)
#define up(s) csn_mutex_unlock(&(s)->csn_mu)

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

#define atomic_read(v) csn_atomic_load(&(v)->counter)
#define atomic_set(v, i) csn_atomic_store(&(v)->counter, (i))
#define atomic_add(i, v) \
  csn_atomic_store(&(v)->counter, csn_atomic_load(&(v)->counter) + (i))
#define atomic_sub(i, v) \
  csn_atomic_store(&(v)->counter, csn_atomic_load(&(v)->counter) - (i))
#define atomic_inc(v) atomic_add(1, v)
#define atomic_dec(v) atomic_sub(1, v)
#define atomic_inc_return(v) (atomic_inc(v), atomic_read(v))
#define atomic_dec_return(v) (atomic_dec(v), atomic_read(v))
#define atomic_dec_and_test(v) (atomic_dec_return(v) == 0)
#define atomic_inc_and_test(v) (atomic_inc_return(v) == 0)
#define atomic_sub_and_test(i, v) (atomic_sub((i), (v)), atomic_read(v) == 0)

#define atomic_long_read(v) csn_atomic_load(&(v)->counter)
#define atomic_long_set(v, i) csn_atomic_store(&(v)->counter, (i))
#define atomic_long_inc(v) atomic_long_set(v, atomic_long_read(v) + 1)
#define atomic_long_dec(v) atomic_long_set(v, atomic_long_read(v) - 1)

/* One plain access, as in the kernel. */
#define READ_ONCE(x) (*(const volatile __typeof__(x) *)&(x))
#define WRITE_ONCE(x, v) (*(volatile __typeof__(x) *)&(x) = (v))

/* Acquire and release: the dialect's atomic load and store. The pointee
 * must be int, long or a pointer (the shim's atomic ABI widths). */
#define smp_load_acquire(p) csn_atomic_load(p)
#define smp_store_release(p, v) csn_atomic_store(p, v)

#define smp_mb() csn_fence()
#define smp_rmb() csn_fence()
#define smp_wmb() csn_fence()
#define barrier() csn_fence()

/* Sleeps and delays (#473). A sleep is a scheduling point, as in the
 * kernel, where another thread or the device's interrupt runs during it:
 * csn_preempt() in the model, a real sleep and then the same scheduling
 * point in the replay (which CSN_SCHEDULE counts as a step boundary, so a
 * model's schedule still applies). A delay busy-waits in the kernel and
 * is no scheduling point: a no-op in the model, a real wait in the replay.
 * CSN_SLEEP_NO_PREEMPT makes a sleep a delay again. */
#ifdef CSN_REPLAY
#define __csn_wait_us(us) ((void)usleep((us)))
#else
#define __csn_wait_us(us) ((void)(us))
#endif
#ifdef CSN_SLEEP_NO_PREEMPT
#define __csn_sleep_point() ((void)0)
#else
#define __csn_sleep_point() csn_preempt()
#endif
#define __csn_sleep_us(us) (__csn_wait_us(us), __csn_sleep_point())

#define msleep(m) __csn_sleep_us((m) * 1000)
#define msleep_interruptible(m) (__csn_sleep_us((m) * 1000), 0UL)
#define ssleep(s) __csn_sleep_us((s) * 1000000)
#define usleep_range(lo, hi) ((void)(hi), __csn_sleep_us((lo)))
#define usleep_range_state(lo, hi, st) ((void)(st), usleep_range((lo), (hi)))
/* fsleep() busy-waits up to 10 us, as the kernel's does. */
#define fsleep(us) ((us) <= 10 ? __csn_wait_us((us)) : __csn_sleep_us((us)))
/* A timed wait that nothing wakes: the scheduling point, then a timeout
 * (0 jiffies left). */
#define schedule_timeout(t) ((void)(t), __csn_sleep_point(), 0L)
#define schedule_timeout_interruptible(t) schedule_timeout((t))
#define schedule_timeout_uninterruptible(t) schedule_timeout((t))
#define schedule_timeout_killable(t) schedule_timeout((t))
#define schedule_timeout_idle(t) schedule_timeout((t))
/* With voluntary preemption, might_sleep() is also might_resched(). */
#define might_sleep() __csn_sleep_point()

#define udelay(u) __csn_wait_us((u))
#define ndelay(n) __csn_wait_us(((n) + 999) / 1000)
#define mdelay(m) __csn_wait_us((m) * 1000)

/* A scheduling point (#436): any thread may run next, and nothing is
 * ordered. Put one where the kernel can be preempted between two steps no
 * lock separates. cond_resched() and schedule() are the same point. */
#define cond_resched() csn_preempt()
#define schedule() csn_preempt()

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
static struct mutex __csn_rcu_lock = CSN_MUTEX_INITIALIZER;
static int __csn_rcu_readers;

static inline void rcu_read_lock(void) {
  mutex_lock(&__csn_rcu_lock);
  __csn_rcu_readers++;
  mutex_unlock(&__csn_rcu_lock);
}
static inline void rcu_read_unlock(void) {
  mutex_lock(&__csn_rcu_lock);
  __csn_rcu_readers--;
  mutex_unlock(&__csn_rcu_lock);
}
static inline void synchronize_rcu(void) {
  for (;;) {
    int open;
    mutex_lock(&__csn_rcu_lock);
    open = __csn_rcu_readers;
    mutex_unlock(&__csn_rcu_lock);
    if (!open)
      return;
    csn_preempt();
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
    __typeof__(p) __csn_rcu_p = (__typeof__(p))csn_atomic_load(&(p)); \
    csn_preempt();                                                   \
    __csn_rcu_p;                                                     \
  })
#define rcu_dereference_bh(p) rcu_dereference(p)
#define rcu_dereference_sched(p) rcu_dereference(p)
#define rcu_dereference_check(p, c) rcu_dereference(p)
/* Under the update-side lock: a plain read, as in the kernel. */
#define rcu_dereference_protected(p, c) (p)
#define rcu_access_pointer(p) ((__typeof__(p))csn_atomic_load(&(p)))
#define rcu_assign_pointer(p, v) csn_atomic_store(&(p), (v))
#define RCU_INIT_POINTER(p, v) csn_atomic_store(&(p), (v))
#define __rcu

/* guard() and scoped_guard() (#436), on __attribute__((cleanup)) as in
 * the kernel's <linux/cleanup.h>: guard(mutex)(&lock) holds the lock to the
 * end of the scope, scoped_guard(mutex, &lock) { ... } for the block. A
 * guard class NAME is a type class_NAME_t, a constructor that takes the
 * lock and a destructor that frees it. scoped_guard is two nested loops on
 * an int flag (the kernel's loop flag is a pointer constant, which the
 * model also follows since #438); break and return leave it, freeing the
 * lock. */
#define __CSN_CAT2(a, b) a##b
#define __CSN_CAT(a, b) __CSN_CAT2(a, b)
#define __CSN_UNIQ(p) __CSN_CAT(p, __COUNTER__)
#define __CSN_GUARD_CLASS(name, type, lock, unlock)                       \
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
__CSN_GUARD_CLASS(mutex, struct mutex, mutex_lock(l), mutex_unlock(l))
__CSN_GUARD_CLASS(spinlock, spinlock_t, spin_lock(l), spin_unlock(l))
__CSN_GUARD_CLASS(spinlock_irq, spinlock_t, spin_lock_irq(l), spin_unlock_irq(l))
__CSN_GUARD_CLASS(spinlock_bh, spinlock_t, spin_lock_bh(l), spin_unlock_bh(l))
__CSN_GUARD_CLASS(spinlock_irqsave, spinlock_t, spin_lock(l), spin_unlock(l))
__CSN_GUARD_CLASS(raw_spinlock, spinlock_t, spin_lock(l), spin_unlock(l))
__CSN_GUARD_CLASS(raw_spinlock_irqsave, spinlock_t, spin_lock(l), spin_unlock(l))
__CSN_GUARD_CLASS(read_lock, rwlock_t, read_lock(l), read_unlock(l))
__CSN_GUARD_CLASS(write_lock, rwlock_t, write_lock(l), write_unlock(l))
__CSN_GUARD_CLASS(rwsem_read, struct rw_semaphore, down_read(l), up_read(l))
__CSN_GUARD_CLASS(rwsem_write, struct rw_semaphore, down_write(l), up_write(l))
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
  class_##name##_t __CSN_UNIQ(__csn_guard_) __attribute__((cleanup(class_##name##_destructor), unused)) = class_##name##_constructor
#define __CSN_SCOPED_GUARD(name, id, once, ...)                                          \
  for (int once = 1; once; once = 0)                                                     \
    for (class_##name##_t id __attribute__((cleanup(class_##name##_destructor), unused)) = \
             class_##name##_constructor(__VA_ARGS__);                                    \
         once; once = 0)
#define __CSN_SCOPED_GUARD_N(name, n, ...) \
  __CSN_SCOPED_GUARD(name, __CSN_CAT(__csn_scoped_, n), __CSN_CAT(__csn_once_, n), __VA_ARGS__)
#define scoped_guard(name, ...) __CSN_SCOPED_GUARD_N(name, __COUNTER__, __VA_ARGS__)

/* Interrupts (#436). request_irq() and request_threaded_irq() register a
 * handler on an interrupt line (0 to CSN_NR_IRQS - 1); the device side of a
 * model, a thread of its own, raises the line with csn_irq_fire(irq). A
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
#ifndef CSN_NR_IRQS
#define CSN_NR_IRQS 4
#endif
#define CSN_IRQ_ACTIONS 2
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
struct __csn_irq_action {
  irq_handler_t handler, thread_fn;
  void *dev_id;
  int on;
  struct mutex thread; /* held while the threaded handler runs */
};
struct __csn_irq_line {
  struct mutex hard; /* held while the hard handlers run */
  int depth;         /* disable_irq() nesting, read and written atomically */
  int oneshot;
  struct __csn_irq_action act[CSN_IRQ_ACTIONS];
};
static struct __csn_irq_line __csn_irqs[CSN_NR_IRQS];

static inline int request_threaded_irq(unsigned irq, irq_handler_t handler, irq_handler_t thread_fn,
                                       unsigned long flags, const char *name, void *dev_id) {
  struct __csn_irq_line *l = &__csn_irqs[irq % CSN_NR_IRQS];
  int i, r = -16; /* -EBUSY */
  (void)name;
  mutex_lock(&l->hard);
  for (i = 0; i < CSN_IRQ_ACTIONS; i++)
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
/* The devm_ forms also register the free with the shim's devres (below). */
#define devm_request_threaded_irq(d, irq, handler, thread_fn, flags, name, dev) \
  ((void)(d), __csn_devm_irq(request_threaded_irq((irq), (handler), (thread_fn), (flags), (name), (dev)), (irq), (dev)))
#define devm_request_irq(d, irq, handler, flags, name, dev) \
  ((void)(d), __csn_devm_irq(request_threaded_irq((irq), (handler), NULL, (flags), (name), (dev)), (irq), (dev)))

static inline void synchronize_hardirq(unsigned irq) {
  struct __csn_irq_line *l = &__csn_irqs[irq % CSN_NR_IRQS];
  mutex_lock(&l->hard);
  mutex_unlock(&l->hard);
}
static inline void synchronize_irq(unsigned irq) {
  struct __csn_irq_line *l = &__csn_irqs[irq % CSN_NR_IRQS];
  int i;
  /* A fire takes an action's thread lock before it frees the hard one, so
   * once the hard lock is passed no wake-up can slip between. */
  mutex_lock(&l->hard);
  mutex_unlock(&l->hard);
  for (i = 0; i < CSN_IRQ_ACTIONS; i++) {
    mutex_lock(&l->act[i].thread);
    mutex_unlock(&l->act[i].thread);
  }
}
static inline void disable_irq_nosync(unsigned irq) {
  struct __csn_irq_line *l = &__csn_irqs[irq % CSN_NR_IRQS];
  csn_atomic_store(&l->depth, csn_atomic_load(&l->depth) + 1);
}
static inline void disable_irq(unsigned irq) {
  disable_irq_nosync(irq);
  synchronize_irq(irq);
}
static inline void enable_irq(unsigned irq) {
  struct __csn_irq_line *l = &__csn_irqs[irq % CSN_NR_IRQS];
  csn_atomic_store(&l->depth, csn_atomic_load(&l->depth) - 1);
}
static inline void free_irq(unsigned irq, void *dev_id) {
  struct __csn_irq_line *l = &__csn_irqs[irq % CSN_NR_IRQS];
  int i;
  mutex_lock(&l->hard);
  for (i = 0; i < CSN_IRQ_ACTIONS; i++)
    if (l->act[i].on && l->act[i].dev_id == dev_id)
      l->act[i].on = 0;
  mutex_unlock(&l->hard);
  synchronize_irq(irq);
}
#define devm_free_irq(d, irq, dev_id) ((void)(d), free_irq((irq), (dev_id)))

/* The device raises line irq (from a thread of the model's own). */
static inline void csn_irq_fire(unsigned irq) {
  struct __csn_irq_line *l = &__csn_irqs[irq % CSN_NR_IRQS];
  int i, wake[CSN_IRQ_ACTIONS] = { 0 };
  mutex_lock(&l->hard);
  if (csn_atomic_load(&l->depth) > 0) {
    mutex_unlock(&l->hard);
    return;
  }
  for (i = 0; i < CSN_IRQ_ACTIONS; i++) {
    struct __csn_irq_action *a = &l->act[i];
    if (a->on) {
      irqreturn_t r = a->handler ? a->handler((int)irq, a->dev_id) : IRQ_WAKE_THREAD;
      wake[i] = r == IRQ_WAKE_THREAD && a->thread_fn;
    }
  }
  for (i = 0; i < CSN_IRQ_ACTIONS; i++)
    if (wake[i])
      mutex_lock(&l->act[i].thread);
  if (!l->oneshot)
    mutex_unlock(&l->hard);
  for (i = 0; i < CSN_IRQ_ACTIONS; i++)
    if (wake[i]) {
      l->act[i].thread_fn((int)irq, l->act[i].dev_id);
      mutex_unlock(&l->act[i].thread);
    }
  if (l->oneshot)
    mutex_unlock(&l->hard);
}

/* Workqueues (#465). INIT_WORK() names a work's function; queue_work()
 * and its relatives queue it, and each queued instance runs on a kworker
 * of its own: a thread the shim creates at queue time, from whichever
 * thread queues (an interrupt handler, a work, the driver). The kernel's
 * guarantees hold:
 *
 *   - a work already pending is not queued twice, and the call says so
 *     (false); a work queued while it runs runs once more afterwards, and
 *     never alongside itself;
 *   - cancel_work_sync() drops a pending instance and waits for a running
 *     one; the work can be queued again afterwards (the race this models
 *     most often: a live interrupt queues it again after the cancel);
 *   - disable_work_sync() also makes every later queue fail until
 *     enable_work(); cancel_work() and disable_work() do not wait;
 *   - flush_work() waits until the instance pending or running when it is
 *     called has finished;
 *   - the shim touches a work only while the kernel would: never after a
 *     cancel or disable has returned, and never after the work function
 *     starts, so a work may free its own container.
 *
 * A delayed work is a work whose delay is not modelled: it may run at any
 * point after it is queued, and mod_delayed_work() queues it if it is not
 * pending. The workqueue argument is ignored: every queue behaves like
 * system_wq, which runs works concurrently; an ordered or single-threaded
 * workqueue's serialisation of different works is not kept, which can
 * only add interleavings. flush_workqueue() and destroy_workqueue() wait
 * for every work instance, of any queue. devm_work_autocancel() and
 * devm_delayed_work_autocancel() initialise the work and register its
 * cancel_work_sync() with the shim's devres (below).
 *
 * A model that wants every queued instance to have run before it returns
 * calls csn_work_drain(), which waits for them all (main's last step, as
 * a rule). At most CSN_NR_WORK_RUNS instances are queued per run of the
 * model; a queue beyond that is dropped (it returns false). */
#ifndef CSN_NR_WORK_RUNS
#define CSN_NR_WORK_RUNS 8
#endif
struct work_struct;
typedef void (*work_func_t)(struct work_struct *);
struct work_struct {
  work_func_t func;
  int csn_disable; /* disable_work() nesting, under the shim's lock */
};
struct delayed_work {
  struct work_struct work;
};
struct workqueue_struct {
  int csn_unused;
};
enum { __CSN_WK_FREE, __CSN_WK_QUEUED, __CSN_WK_STARTING, __CSN_WK_RUNNING, __CSN_WK_DONE, __CSN_WK_CANCELLED };
struct __csn_work_run {
  struct work_struct *w;
  work_func_t fn;
  int state;
  int prev;      /* an earlier instance of the same work this one waits for, or -1 */
  int joined;    /* a waiter has claimed the join */
  struct mutex joining; /* held by that waiter while it joins */
  csn_thread_t t;
};
static struct mutex __csn_wq = CSN_MUTEX_INITIALIZER;
static struct __csn_work_run __csn_wruns[CSN_NR_WORK_RUNS];
static int __csn_nwruns;
static struct workqueue_struct __csn_system_wq;
#define system_wq (&__csn_system_wq)
#define system_highpri_wq (&__csn_system_wq)
#define system_long_wq (&__csn_system_wq)
#define system_unbound_wq (&__csn_system_wq)
#define system_freezable_wq (&__csn_system_wq)
#define system_power_efficient_wq (&__csn_system_wq)
#define system_freezable_power_efficient_wq (&__csn_system_wq)
#define system_bh_wq (&__csn_system_wq)
#define system_percpu_wq (&__csn_system_wq)
#define system_dfl_wq (&__csn_system_wq)

#define INIT_WORK(w, f) ((void)((w)->func = (f), (w)->csn_disable = 0))
#define INIT_DELAYED_WORK(dw, f) INIT_WORK(&(dw)->work, (f))
#define INIT_DEFERRABLE_WORK(dw, f) INIT_DELAYED_WORK((dw), (f))
#define to_delayed_work(w) ((struct delayed_work *)(void *)(w))
#define devm_work_autocancel(dev, w, f) ((void)(dev), INIT_WORK((w), (f)), __csn_devm_cancel((w)))
#define devm_delayed_work_autocancel(dev, dw, f) \
  ((void)(dev), INIT_DELAYED_WORK((dw), (f)), __csn_devm_cancel(&(dw)->work))

/* An instance waiting for the work (queued, or behind an earlier one). */
static inline int __csn_work_pending_locked(struct work_struct *w) {
  int i;
  for (i = 0; i < __csn_nwruns; i++)
    if (__csn_wruns[i].w == w &&
        (__csn_wruns[i].state == __CSN_WK_QUEUED || __csn_wruns[i].state == __CSN_WK_STARTING))
      return 1;
  return 0;
}

/* Wait until run i's kworker has exited. Called without the lock. */
static inline void __csn_work_wait(int i) {
  struct __csn_work_run *r = &__csn_wruns[i];
  mutex_lock(&__csn_wq);
  if (!r->joined) {
    r->joined = 1;
    mutex_lock(&r->joining);
    mutex_unlock(&__csn_wq);
    csn_thread_join(&r->t);
    mutex_unlock(&r->joining);
    return;
  }
  mutex_unlock(&__csn_wq);
  mutex_lock(&r->joining); /* the claimer holds it until the join is done */
  mutex_unlock(&r->joining);
}

static inline void *__csn_kworker(void *arg) {
  struct __csn_work_run *r = (struct __csn_work_run *)arg;
  int prev;
  mutex_lock(&__csn_wq);
  if (r->state == __CSN_WK_CANCELLED) {
    r->state = __CSN_WK_DONE;
    mutex_unlock(&__csn_wq);
    return 0;
  }
  r->state = __CSN_WK_STARTING;
  prev = r->prev;
  mutex_unlock(&__csn_wq);
  if (prev >= 0)
    __csn_work_wait(prev); /* never alongside itself */
  mutex_lock(&__csn_wq);
  if (r->state == __CSN_WK_CANCELLED) {
    r->state = __CSN_WK_DONE;
    mutex_unlock(&__csn_wq);
    return 0;
  }
  r->state = __CSN_WK_RUNNING; /* no longer pending: it may be queued again */
  mutex_unlock(&__csn_wq);
  r->fn(r->w);
  mutex_lock(&__csn_wq);
  r->state = __CSN_WK_DONE;
  mutex_unlock(&__csn_wq);
  return 0;
}

static inline bool queue_work(struct workqueue_struct *wq, struct work_struct *w) {
  struct __csn_work_run *r;
  int i, prev = -1;
  (void)wq;
  mutex_lock(&__csn_wq);
  if (w->csn_disable > 0 || __csn_work_pending_locked(w) || __csn_nwruns >= CSN_NR_WORK_RUNS) {
    mutex_unlock(&__csn_wq);
    return false;
  }
  for (i = 0; i < __csn_nwruns; i++)
    if (__csn_wruns[i].w == w && __csn_wruns[i].state == __CSN_WK_RUNNING)
      prev = i;
  r = &__csn_wruns[__csn_nwruns++];
  r->w = w;
  r->fn = w->func;
  r->state = __CSN_WK_QUEUED;
  r->prev = prev;
  r->joined = 0;
  /* created under the lock, so that a waiter never joins a thread not yet
   * created; the kworker's first step takes the lock */
  csn_thread_create(&r->t, __csn_kworker, r);
  mutex_unlock(&__csn_wq);
  return true;
}
#define queue_work_on(cpu, wq, w) ((void)(cpu), queue_work((wq), (w)))
#define schedule_work(w) queue_work(system_wq, (w))
#define schedule_work_on(cpu, w) ((void)(cpu), queue_work(system_wq, (w)))
#define queue_delayed_work(wq, dw, delay) ((void)(delay), queue_work((wq), &(dw)->work))
#define queue_delayed_work_on(cpu, wq, dw, delay) ((void)(cpu), queue_delayed_work((wq), (dw), (delay)))
#define schedule_delayed_work(dw, delay) queue_delayed_work(system_wq, (dw), (delay))
#define schedule_delayed_work_on(cpu, dw, delay) ((void)(cpu), queue_delayed_work(system_wq, (dw), (delay)))
/* mod_delayed_work(): true if the work was pending (its timer is reset,
 * which the shim does not model), false if it was idle and is now queued. */
static inline bool mod_delayed_work(struct workqueue_struct *wq, struct delayed_work *dw, unsigned long delay) {
  (void)delay;
  return !queue_work(wq, &dw->work);
}
#define mod_delayed_work_on(cpu, wq, dw, delay) ((void)(cpu), mod_delayed_work((wq), (dw), (delay)))

static inline bool work_pending(struct work_struct *w) {
  bool p;
  mutex_lock(&__csn_wq);
  p = __csn_work_pending_locked(w);
  mutex_unlock(&__csn_wq);
  return p;
}
#define delayed_work_pending(dw) work_pending(&(dw)->work)

/* Drop the pending instances of w (and with disable, stop later queues);
 * with sync, also wait for the running ones. Returns whether one was
 * pending. */
static inline bool __csn_work_cancel(struct work_struct *w, int sync, int disable) {
  int i, n = 0, wait[CSN_NR_WORK_RUNS];
  bool was = false;
  mutex_lock(&__csn_wq);
  if (disable)
    w->csn_disable++;
  for (i = 0; i < __csn_nwruns; i++) {
    struct __csn_work_run *r = &__csn_wruns[i];
    if (r->w != w)
      continue;
    if (r->state == __CSN_WK_QUEUED || r->state == __CSN_WK_STARTING) {
      r->state = __CSN_WK_CANCELLED; /* its kworker exits without touching w */
      was = true;
    } else if (r->state == __CSN_WK_RUNNING && sync) {
      wait[n++] = i;
    }
  }
  mutex_unlock(&__csn_wq);
  for (i = 0; i < n; i++)
    __csn_work_wait(wait[i]);
  return was;
}
#define cancel_work(w) __csn_work_cancel((w), 0, 0)
#define cancel_work_sync(w) __csn_work_cancel((w), 1, 0)
#define disable_work(w) __csn_work_cancel((w), 0, 1)
#define disable_work_sync(w) __csn_work_cancel((w), 1, 1)
#define cancel_delayed_work(dw) cancel_work(&(dw)->work)
#define cancel_delayed_work_sync(dw) cancel_work_sync(&(dw)->work)
#define disable_delayed_work(dw) disable_work(&(dw)->work)
#define disable_delayed_work_sync(dw) disable_work_sync(&(dw)->work)
static inline bool enable_work(struct work_struct *w) {
  bool on;
  mutex_lock(&__csn_wq);
  if (w->csn_disable > 0)
    w->csn_disable--;
  on = w->csn_disable == 0;
  mutex_unlock(&__csn_wq);
  return on;
}
#define enable_delayed_work(dw) enable_work(&(dw)->work)

/* Wait for the instances of w (all instances, with w NULL) pending or
 * running now. Returns whether there was one. */
static inline bool __csn_work_flush(struct work_struct *w) {
  int i, n = 0, wait[CSN_NR_WORK_RUNS];
  mutex_lock(&__csn_wq);
  for (i = 0; i < __csn_nwruns; i++) {
    int st = __csn_wruns[i].state;
    if ((!w || __csn_wruns[i].w == w) &&
        (st == __CSN_WK_QUEUED || st == __CSN_WK_STARTING || st == __CSN_WK_RUNNING))
      wait[n++] = i;
  }
  mutex_unlock(&__csn_wq);
  for (i = 0; i < n; i++)
    __csn_work_wait(wait[i]);
  return n > 0;
}
#define flush_work(w) __csn_work_flush((w))
#define flush_delayed_work(dw) __csn_work_flush(&(dw)->work)
#define flush_workqueue(wq) ((void)(wq), (void)__csn_work_flush(NULL))
#define drain_workqueue(wq) flush_workqueue((wq))
#define flush_scheduled_work() flush_workqueue(system_wq)
static inline struct workqueue_struct *__csn_alloc_workqueue(void) { return &__csn_system_wq; }
#define alloc_workqueue(fmt, ...) __csn_alloc_workqueue()
#define alloc_ordered_workqueue(fmt, ...) __csn_alloc_workqueue()
#define create_workqueue(name) __csn_alloc_workqueue()
#define create_singlethread_workqueue(name) __csn_alloc_workqueue()
#define destroy_workqueue(wq) flush_workqueue((wq))

/* Wait for every work instance queued so far, and for those they queue. */
static inline void csn_work_drain(void) {
  int i, n;
  for (i = 0;; i++) {
    mutex_lock(&__csn_wq);
    n = __csn_nwruns;
    mutex_unlock(&__csn_wq);
    if (i >= n)
      break;
    __csn_work_wait(i);
  }
}

/* Devres (#465). The driver core releases a device's managed resources
 * after .remove() returns (or when probe fails), in the reverse order of
 * their registration; a race between a callback and that order (an
 * interrupt freed after the memory its handler reads, a devm cancel run
 * before the interrupt that queues the work is freed) needs the order
 * itself. The shim keeps one device's list:
 *
 *   - devm_add_action() and devm_add_action_or_reset() register an
 *     action, devm_kzalloc()/devm_kmalloc()/devm_kcalloc() a zeroed
 *     allocation freed on release, devm_request_irq() and
 *     devm_request_threaded_irq() a free_irq() (above), and
 *     devm_work_autocancel() a cancel_work_sync();
 *   - csn_devres_release() runs them, last registered first, as the
 *     driver core does: an unbind model calls it after its .remove().
 *
 * The device argument is ignored and there is one list (CSN_NR_DEVRES
 * entries; a registration beyond fails with -ENOMEM). Register and
 * release from one thread at a time, as probe and unbind are: the list
 * takes no lock, so that it adds no scheduling point. devm_free_irq()
 * frees at once and leaves the entry, whose second free_irq() finds no
 * action and only waits. */
#ifndef CSN_NR_DEVRES
#define CSN_NR_DEVRES 16
#endif
enum { __CSN_DR_ACTION, __CSN_DR_FREE, __CSN_DR_IRQ, __CSN_DR_CANCEL };
struct __csn_devres {
  int kind;
  void (*fn)(void *);
  void *arg;
  unsigned irq;
};
static struct __csn_devres __csn_devres_list[CSN_NR_DEVRES];
static int __csn_ndevres;

static inline int __csn_devres_add(int kind, void (*fn)(void *), void *arg, unsigned irq) {
  struct __csn_devres *d;
  if (__csn_ndevres >= CSN_NR_DEVRES)
    return -12; /* -ENOMEM */
  d = &__csn_devres_list[__csn_ndevres++];
  d->kind = kind;
  d->fn = fn;
  d->arg = arg;
  d->irq = irq;
  return 0;
}
static inline int __csn_devm_irq(int r, unsigned irq, void *dev_id) {
  if (r == 0 && __csn_devres_add(__CSN_DR_IRQ, NULL, dev_id, irq)) {
    free_irq(irq, dev_id);
    return -12;
  }
  return r;
}
static inline int __csn_devm_cancel(struct work_struct *w) { return __csn_devres_add(__CSN_DR_CANCEL, NULL, w, 0); }
#define devm_add_action(dev, fn, data) ((void)(dev), __csn_devres_add(__CSN_DR_ACTION, (fn), (data), 0))
static inline int __csn_devm_add_action_or_reset(void (*fn)(void *), void *data) {
  int r = __csn_devres_add(__CSN_DR_ACTION, fn, data, 0);
  if (r)
    fn(data);
  return r;
}
#define devm_add_action_or_reset(dev, fn, data) ((void)(dev), __csn_devm_add_action_or_reset((fn), (data)))
static inline void *__csn_devm_alloc(size_t n) {
  void *p = calloc(1, n);
  if (p && __csn_devres_add(__CSN_DR_FREE, NULL, p, 0)) {
    free(p);
    return NULL;
  }
  return p;
}
#define devm_kzalloc(dev, size, gfp) ((void)(dev), (void)(gfp), __csn_devm_alloc((size)))
#define devm_kmalloc(dev, size, gfp) devm_kzalloc((dev), (size), (gfp))
#define devm_kcalloc(dev, n, size, gfp) devm_kzalloc((dev), (size_t)(n) * (size), (gfp))

/* Release the device's managed resources, last registered first. */
static inline void csn_devres_release(void) {
  while (__csn_ndevres > 0) {
    struct __csn_devres *d = &__csn_devres_list[--__csn_ndevres];
    switch (d->kind) {
    case __CSN_DR_ACTION:
      d->fn(d->arg);
      break;
    case __CSN_DR_FREE:
      free(d->arg);
      break;
    case __CSN_DR_IRQ:
      free_irq(d->irq, d->arg);
      break;
    case __CSN_DR_CANCEL:
      cancel_work_sync((struct work_struct *)d->arg);
      break;
    }
  }
}

#endif /* COUNTERSIGN_CSN_KERNEL_H */
