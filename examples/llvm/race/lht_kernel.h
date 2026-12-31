/* leanhunter's shim for Linux kernel concurrency primitives.
 *
 * A model of a driver includes this header in place of the kernel's
 * <linux/mutex.h>, <linux/spinlock.h> and <linux/atomic.h>, and keeps the
 * kernel's call names: mutex_lock(), spin_lock_irqsave(), atomic_read(),
 * READ_ONCE(), smp_mb() and so on. The header lowers them onto lht.h's
 * markers, so a function copied out of the kernel needs no edit to the
 * synchronisation it uses.
 *
 *   - Sleeping and spinning locks are both a lht mutex. A spinlock's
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
 *     lht_fence(), which the model does not order accesses through: an
 *     ordering that a fence alone provides can be reported as a race, as
 *     with lht_fence() itself.
 *   - A sleep is a scheduling point (#473): msleep(), msleep_interruptible(),
 *     ssleep(), usleep_range(), fsleep() above 10 us, schedule_timeout*()
 *     and might_sleep() are lht_preempt() in the model, and sleep (then
 *     yield) in the replay. In the kernel another thread, or the device's
 *     interrupt, runs during every sleep, so a register write, a sleep for
 *     the device and a read of the result are three steps another thread
 *     can come between. udelay(), ndelay() and mdelay() busy-wait in the
 *     kernel and stay inside the step. A scaffold's stub for a transfer
 *     that sleeps (I2C, SPI, regmap on a sleeping bus, a firmware call)
 *     should end with lht_preempt() too. Define LHT_SLEEP_NO_PREEMPT before
 *     including this header for the old behaviour (sleeps inside the step).
 *
 *   - cond_resched() and schedule() are lht_preempt(), a scheduling point.
 *     So is a doorbell or other MMIO write that starts a device in a model
 *     of it: follow it with lht_preempt(), or the device can never run
 *     between the start and the next statement (lost_wakeup.c, #430).
 *   - Sequence locks and preemption and interrupt disabling (with a
 *     one-CPU mode, LHT_UP) follow the locks, each with what it keeps of
 *     the kernel (#398).
 *   - RCU's read side, guard()/scoped_guard(), threaded interrupts,
 *     clock gating, workqueues, timers, tasklets, devres, completions,
 *     wait queues, lists and the xarray
 *     are at the end of the file, each with what it keeps of the kernel.
 *
 * This is for cut-down models, not for building the kernel: it defines the
 * lock, seqlock, atomic, preemption, RCU, guard, interrupt, clock,
 * workqueue, timer, tasklet, devres, completion, wait queue, list and
 * xarray types and operations, and nothing else.
 */
#ifndef LEANHUNTER_LHT_KERNEL_H
#define LEANHUNTER_LHT_KERNEL_H

#include <stdbool.h>
#include <stddef.h>
#include <stdlib.h>

#include "lht.h"

#ifdef LHT_REPLAY
#include <unistd.h>
#endif

/* Sleeping locks. */

struct mutex {
  lht_mutex_t lht_mu;
};

#ifdef LHT_REPLAY
#define LHT_MUTEX_INITIALIZER { PTHREAD_MUTEX_INITIALIZER }
#else
#define LHT_MUTEX_INITIALIZER { { 0 } }
#endif

#define DEFINE_MUTEX(name) struct mutex name = LHT_MUTEX_INITIALIZER

#define mutex_init(m) lht_mutex_init(&(m)->lht_mu)
#define mutex_destroy(m) ((void)(m))
#define mutex_lock(m) lht_mutex_lock(&(m)->lht_mu)
#define mutex_unlock(m) lht_mutex_unlock(&(m)->lht_mu)
#define mutex_lock_interruptible(m) (lht_mutex_lock(&(m)->lht_mu), 0)
#define mutex_lock_killable(m) (lht_mutex_lock(&(m)->lht_mu), 0)

/* Preemption and interrupt disabling (#398). Without LHT_UP the model is
 * SMP, as the kernel is in general: preempt_disable(), local_irq_disable()
 * and their relatives protect nothing against another thread or an
 * interrupt handler (which may run on another CPU), so code that relies on
 * them alone is reported; the enables are scheduling points (a pending
 * interrupt or a preemption happens there). Define LHT_UP before including
 * this header for one CPU, the model of per-CPU data: every thread and
 * handler runs on it, so
 *
 *   - an interrupt-disabled section (local_irq_disable()/_save(),
 *     spin_lock_irq()/_irqsave()) excludes the hard handlers lht_irq_fire()
 *     runs and the other threads' disabled sections, and a hard handler
 *     runs as one (a handler's own local_irq_save() nests);
 *   - a preemption-disabled section (preempt_disable(), get_cpu(),
 *     local_bh_disable()) excludes the other threads' disabled sections,
 *     but not a hard handler, which interrupts it.
 *
 * Both nest, keyed on lht_self(), and an enable that matches no disable is
 * ignored. A disabled section that sleeps or waits (a mutex, a
 * synchronize_irq()) can deadlock the model where the kernel would warn
 * about sleeping in atomic context. Softirqs are not separate: bh-disabled
 * is preemption-disabled. smp_processor_id() and get_cpu() are 0, and the
 * per-CPU accessors (DEFINE_PER_CPU, this_cpu_*, per_cpu_ptr) name the one
 * instance, which on SMP is shared by every thread: a per-CPU model wants
 * LHT_UP.
 */
#define smp_processor_id() 0
#define raw_smp_processor_id() 0
#define DEFINE_PER_CPU(type, name) __typeof__(type) name
#define DEFINE_STATIC_PER_CPU(type, name) static __typeof__(type) name
#define DECLARE_PER_CPU(type, name) extern __typeof__(type) name
#define this_cpu_ptr(p) (p)
#define raw_cpu_ptr(p) (p)
#define per_cpu_ptr(p, cpu) ((void)(cpu), (p))
#define per_cpu(var, cpu) (*((void)(cpu), &(var)))
#define this_cpu_read(var) (var)
#define __this_cpu_read(var) (var)
#define this_cpu_write(var, v) ((var) = (v))
#define __this_cpu_write(var, v) ((var) = (v))
#define this_cpu_add(var, v) ((var) += (v))
#define __this_cpu_add(var, v) ((var) += (v))
#define this_cpu_inc(var) ((var)++)
#define __this_cpu_inc(var) ((var)++)
#define this_cpu_dec(var) ((var)--)
#define __this_cpu_dec(var) ((var)--)
#ifdef LHT_UP
/* A disabled section of one kind: who holds it (lht_self() + 1, 0 for
 * none) and how deep. Only the holder touches depth. */
struct __lht_cpu_section {
  struct mutex mu;
  int owner;
  int depth;
};
static struct __lht_cpu_section __lht_irqoff = { LHT_MUTEX_INITIALIZER, 0, 0 };
static struct __lht_cpu_section __lht_nopreempt = { LHT_MUTEX_INITIALIZER, 0, 0 };
static inline bool __lht_cpu_held(struct __lht_cpu_section *c) {
  return lht_atomic_load(&c->owner) == lht_self() + 1;
}
static inline void __lht_cpu_enter(struct __lht_cpu_section *c) {
  int me = lht_self() + 1;
  if (lht_atomic_load(&c->owner) == me) {
    c->depth++;
    return;
  }
  mutex_lock(&c->mu);
  lht_atomic_store(&c->owner, me);
  c->depth = 1;
}
/* Leave one level; true when the section ended. */
static inline bool __lht_cpu_exit(struct __lht_cpu_section *c) {
  if (lht_atomic_load(&c->owner) != lht_self() + 1)
    return false;
  if (--c->depth > 0)
    return false;
  lht_atomic_store(&c->owner, 0);
  mutex_unlock(&c->mu);
  return true;
}
static inline void preempt_disable(void) {
  if (!__lht_cpu_held(&__lht_irqoff)) /* a handler, or interrupts off */
    __lht_cpu_enter(&__lht_nopreempt);
}
static inline void preempt_enable(void) {
  if (__lht_cpu_exit(&__lht_nopreempt))
    lht_preempt();
}
/* Interrupts off: preemption off too, unless already off here. */
static inline void local_irq_disable(void) {
  if (__lht_cpu_held(&__lht_irqoff)) {
    __lht_cpu_enter(&__lht_irqoff);
    return;
  }
  __lht_cpu_enter(&__lht_nopreempt);
  __lht_cpu_enter(&__lht_irqoff);
}
static inline void local_irq_enable(void) {
  if (__lht_cpu_exit(&__lht_irqoff))
    preempt_enable();
}
static inline bool irqs_disabled(void) { return __lht_cpu_held(&__lht_irqoff); }
/* The hard-interrupt side, for lht_irq_fire(). */
static inline void __lht_hardirq_enter(void) { __lht_cpu_enter(&__lht_irqoff); }
static inline void __lht_hardirq_exit(void) { __lht_cpu_exit(&__lht_irqoff); }
#else
#define preempt_disable() ((void)0)
#define preempt_enable() lht_preempt()
#define local_irq_disable() ((void)0)
#define local_irq_enable() lht_preempt()
#define irqs_disabled() 0
#define __lht_hardirq_enter() ((void)0)
#define __lht_hardirq_exit() ((void)0)
#endif
#define preempt_enable_no_resched() preempt_enable()
#define preempt_disable_notrace() preempt_disable()
#define preempt_enable_notrace() preempt_enable()
#define migrate_disable() preempt_disable()
#define migrate_enable() preempt_enable()
#define get_cpu() (preempt_disable(), 0)
#define put_cpu() preempt_enable()
#define local_bh_disable() preempt_disable()
#define local_bh_enable() preempt_enable()
#define local_irq_save(flags) ((flags) = 0, local_irq_disable())
#define local_irq_restore(flags) ((void)(flags), local_irq_enable())

/* Spinning locks. */

typedef struct {
  lht_mutex_t lht_mu;
} spinlock_t;

#define DEFINE_SPINLOCK(name) spinlock_t name = LHT_MUTEX_INITIALIZER

#define spin_lock_init(l) lht_mutex_init(&(l)->lht_mu)
#define spin_lock(l) lht_mutex_lock(&(l)->lht_mu)
#define spin_unlock(l) lht_mutex_unlock(&(l)->lht_mu)
#define spin_lock_bh(l) lht_mutex_lock(&(l)->lht_mu)
#define spin_unlock_bh(l) lht_mutex_unlock(&(l)->lht_mu)
#ifdef LHT_UP
/* One CPU (#398): the interrupt-disabling forms disable interrupts too. */
#define spin_lock_irq(l) (local_irq_disable(), lht_mutex_lock(&(l)->lht_mu))
#define spin_unlock_irq(l) (lht_mutex_unlock(&(l)->lht_mu), local_irq_enable())
#define spin_lock_irqsave(l, flags) \
  do {                              \
    (flags) = 0;                    \
    local_irq_disable();            \
    lht_mutex_lock(&(l)->lht_mu);   \
  } while (0)
#define spin_unlock_irqrestore(l, flags) \
  do {                                   \
    (void)(flags);                       \
    lht_mutex_unlock(&(l)->lht_mu);      \
    local_irq_enable();                  \
  } while (0)
#else
#define spin_lock_irq(l) lht_mutex_lock(&(l)->lht_mu)
#define spin_unlock_irq(l) lht_mutex_unlock(&(l)->lht_mu)
#define spin_lock_irqsave(l, flags) \
  do {                              \
    (flags) = 0;                    \
    lht_mutex_lock(&(l)->lht_mu);   \
  } while (0)
#define spin_unlock_irqrestore(l, flags) \
  do {                                   \
    (void)(flags);                       \
    lht_mutex_unlock(&(l)->lht_mu);      \
  } while (0)
#endif
#define raw_spin_lock(l) spin_lock(l)
#define raw_spin_unlock(l) spin_unlock(l)
#define raw_spin_lock_irqsave(l, flags) spin_lock_irqsave(l, flags)
#define raw_spin_unlock_irqrestore(l, flags) spin_unlock_irqrestore(l, flags)

/* Read-write locks and semaphores: an exclusive mutex (see the top). */

typedef struct {
  lht_mutex_t lht_mu;
} rwlock_t;

#define rwlock_init(l) lht_mutex_init(&(l)->lht_mu)
#define read_lock(l) lht_mutex_lock(&(l)->lht_mu)
#define read_unlock(l) lht_mutex_unlock(&(l)->lht_mu)
#define write_lock(l) lht_mutex_lock(&(l)->lht_mu)
#define write_unlock(l) lht_mutex_unlock(&(l)->lht_mu)

struct rw_semaphore {
  lht_mutex_t lht_mu;
};

#define init_rwsem(s) lht_mutex_init(&(s)->lht_mu)
#define down_read(s) lht_mutex_lock(&(s)->lht_mu)
#define up_read(s) lht_mutex_unlock(&(s)->lht_mu)
#define down_write(s) lht_mutex_lock(&(s)->lht_mu)
#define up_write(s) lht_mutex_unlock(&(s)->lht_mu)

struct semaphore {
  lht_mutex_t lht_mu;
};

#define sema_init(s, n) lht_mutex_init(&(s)->lht_mu)
#define down(s) lht_mutex_lock(&(s)->lht_mu)
#define up(s) lht_mutex_unlock(&(s)->lht_mu)

/* Sequence locks (#398). A seqlock reader does not lock: it reads, and
 * read_seqretry() makes it start over when a writer ran meanwhile, so only
 * an attempt that no writer overlapped counts. The shim keeps that
 * attempt alone: a read section (read_seqbegin() to read_seqretry(),
 * read_seqcount_begin() to read_seqcount_retry()) waits while a writer is
 * inside its section and holds writers off until it ends, the retry
 * returns 0, and the loop runs once. A reader's plain reads are therefore
 * ordered with the writes, as the retry check makes them in the kernel,
 * and what it computes is what a successful attempt computes. Readers do
 * not exclude each other, and a seqcount_t's writers do not exclude each
 * other either: the kernel requires their own lock (seqlock_t's, or the
 * one a seqcount_LOCKNAME_t names), and two writers that skip it race, as
 * the model reports. Not modelled: what a failed attempt does before its
 * retry (a pointer it follows into freed memory), a reader that spins
 * because it interrupted a writer on its own CPU, and a write section
 * entered from inside a read section of the same lock (the model
 * deadlocks).
 */
typedef struct {
  int lht_seq;     /* the sequence, even outside write sections */
  int lht_readers; /* read sections open */
  int lht_writers; /* write sections open */
  struct mutex lht_mu;
} seqcount_t;
typedef seqcount_t seqcount_spinlock_t, seqcount_raw_spinlock_t, seqcount_rwlock_t, seqcount_mutex_t,
    seqcount_ww_mutex_t, seqcount_latch_t;
#define SEQCNT_ZERO(name) { 0, 0, 0, LHT_MUTEX_INITIALIZER }
#define SEQCNT_SPINLOCK_ZERO(name, lock) SEQCNT_ZERO(name)
#define SEQCNT_RAW_SPINLOCK_ZERO(name, lock) SEQCNT_ZERO(name)
#define SEQCNT_MUTEX_ZERO(name, lock) SEQCNT_ZERO(name)
static inline void seqcount_init(seqcount_t *s) {
  mutex_init(&s->lht_mu);
  s->lht_seq = s->lht_readers = s->lht_writers = 0;
}
#define seqcount_spinlock_init(s, lock) seqcount_init(s)
#define seqcount_raw_spinlock_init(s, lock) seqcount_init(s)
#define seqcount_rwlock_init(s, lock) seqcount_init(s)
#define seqcount_mutex_init(s, lock) seqcount_init(s)
#define seqcount_ww_mutex_init(s, lock) seqcount_init(s)
static inline unsigned __lht_seq_read_begin(seqcount_t *s) {
  for (;;) {
    int w;
    mutex_lock(&s->lht_mu);
    w = lht_atomic_load(&s->lht_writers);
    if (w == 0) {
      lht_atomic_store(&s->lht_readers, lht_atomic_load(&s->lht_readers) + 1);
      mutex_unlock(&s->lht_mu);
      return (unsigned)lht_atomic_load(&s->lht_seq);
    }
    mutex_unlock(&s->lht_mu);
    lht_await(&s->lht_writers, w);
  }
}
static inline int __lht_seq_read_retry(seqcount_t *s, unsigned start) {
  (void)start;
  mutex_lock(&s->lht_mu);
  lht_atomic_store(&s->lht_readers, lht_atomic_load(&s->lht_readers) - 1);
  mutex_unlock(&s->lht_mu);
  return 0;
}
static inline void __lht_seq_write_begin(seqcount_t *s) {
  for (;;) {
    int r;
    mutex_lock(&s->lht_mu);
    r = lht_atomic_load(&s->lht_readers);
    if (r == 0) {
      lht_atomic_store(&s->lht_writers, lht_atomic_load(&s->lht_writers) + 1);
      lht_atomic_store(&s->lht_seq, lht_atomic_load(&s->lht_seq) + 1);
      mutex_unlock(&s->lht_mu);
      return;
    }
    mutex_unlock(&s->lht_mu);
    lht_await(&s->lht_readers, r);
  }
}
static inline void __lht_seq_write_end(seqcount_t *s) {
  mutex_lock(&s->lht_mu);
  lht_atomic_store(&s->lht_seq, lht_atomic_load(&s->lht_seq) + 1);
  lht_atomic_store(&s->lht_writers, lht_atomic_load(&s->lht_writers) - 1);
  mutex_unlock(&s->lht_mu);
}
#define read_seqcount_begin(s) __lht_seq_read_begin(s)
#define raw_read_seqcount_begin(s) __lht_seq_read_begin(s)
#define __read_seqcount_begin(s) __lht_seq_read_begin(s)
#define read_seqcount_retry(s, start) __lht_seq_read_retry((s), (start))
#define __read_seqcount_retry(s, start) __lht_seq_read_retry((s), (start))
#define write_seqcount_begin(s) __lht_seq_write_begin(s)
#define raw_write_seqcount_begin(s) __lht_seq_write_begin(s)
#define write_seqcount_begin_nested(s, sub) __lht_seq_write_begin(s)
#define write_seqcount_end(s) __lht_seq_write_end(s)
#define raw_write_seqcount_end(s) __lht_seq_write_end(s)

typedef struct {
  seqcount_t seqcount;
  spinlock_t lock;
} seqlock_t;
#define __SEQLOCK_UNLOCKED(name) { SEQCNT_ZERO(name), LHT_MUTEX_INITIALIZER }
#define DEFINE_SEQLOCK(name) seqlock_t name = __SEQLOCK_UNLOCKED(name)
#define seqlock_init(sl) (seqcount_init(&(sl)->seqcount), spin_lock_init(&(sl)->lock))
#define read_seqbegin(sl) __lht_seq_read_begin(&(sl)->seqcount)
#define read_seqretry(sl, start) __lht_seq_read_retry(&(sl)->seqcount, (start))
#define write_seqlock(sl) (spin_lock(&(sl)->lock), __lht_seq_write_begin(&(sl)->seqcount))
#define write_sequnlock(sl) (__lht_seq_write_end(&(sl)->seqcount), spin_unlock(&(sl)->lock))
#define write_seqlock_bh(sl) (spin_lock_bh(&(sl)->lock), __lht_seq_write_begin(&(sl)->seqcount))
#define write_sequnlock_bh(sl) (__lht_seq_write_end(&(sl)->seqcount), spin_unlock_bh(&(sl)->lock))
#define write_seqlock_irq(sl) (spin_lock_irq(&(sl)->lock), __lht_seq_write_begin(&(sl)->seqcount))
#define write_sequnlock_irq(sl) (__lht_seq_write_end(&(sl)->seqcount), spin_unlock_irq(&(sl)->lock))
#define write_seqlock_irqsave(sl, flags)          \
  do {                                            \
    spin_lock_irqsave(&(sl)->lock, flags);        \
    __lht_seq_write_begin(&(sl)->seqcount);       \
  } while (0)
#define write_sequnlock_irqrestore(sl, flags)     \
  do {                                            \
    __lht_seq_write_end(&(sl)->seqcount);         \
    spin_unlock_irqrestore(&(sl)->lock, flags);   \
  } while (0)
/* Locking readers: the writers' lock. */
#define read_seqlock_excl(sl) spin_lock(&(sl)->lock)
#define read_sequnlock_excl(sl) spin_unlock(&(sl)->lock)
#define read_seqlock_excl_bh(sl) spin_lock_bh(&(sl)->lock)
#define read_sequnlock_excl_bh(sl) spin_unlock_bh(&(sl)->lock)
#define read_seqlock_excl_irq(sl) spin_lock_irq(&(sl)->lock)
#define read_sequnlock_excl_irq(sl) spin_unlock_irq(&(sl)->lock)
#define read_seqlock_excl_irqsave(sl, flags) spin_lock_irqsave(&(sl)->lock, flags)
#define read_sequnlock_excl_irqrestore(sl, flags) spin_unlock_irqrestore(&(sl)->lock, flags)
/* The lockless attempt first (an even seq), the locked one after a failed
 * one (odd); here the first never fails. */
static inline void read_seqbegin_or_lock(seqlock_t *sl, int *seq) {
  if (!(*seq & 1))
    *seq = (int)read_seqbegin(sl);
  else
    read_seqlock_excl(sl);
}
static inline int need_seqretry(seqlock_t *sl, int seq) { return !(seq & 1) && read_seqretry(sl, (unsigned)seq); }
static inline void done_seqretry(seqlock_t *sl, int seq) {
  if (seq & 1)
    read_sequnlock_excl(sl);
}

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

/* A read-modify-write is one scheduling point, then its load and its
 * store in one step, so no other thread runs between them (#504): with a
 * point before each, as lht_atomic_load() and lht_atomic_store() have, two
 * atomic_inc() could lose one. __lht_atomic_op() gives the new value,
 * __lht_atomic_fetch_op() the old one. */
#define __lht_atomic_op(p, op, i)                       \
  ({                                                    \
    __typeof__(*(p)) *__lht_p = (p);                    \
    __typeof__(*(p)) __lht_n;                           \
    __lht_atomic_point();                               \
    __lht_n = __lht_atomic_load_raw(__lht_p) op (i);    \
    __lht_atomic_store_raw(__lht_p, __lht_n);           \
    __lht_n;                                            \
  })
#define __lht_atomic_fetch_op(p, op, i)                 \
  ({                                                    \
    __typeof__(*(p)) *__lht_p = (p);                    \
    __typeof__(*(p)) __lht_o;                           \
    __lht_atomic_point();                               \
    __lht_o = __lht_atomic_load_raw(__lht_p);           \
    __lht_atomic_store_raw(__lht_p, __lht_o op (i));    \
    __lht_o;                                            \
  })
#define __lht_atomic_xchg(p, v)                         \
  ({                                                    \
    __typeof__(*(p)) *__lht_p = (p);                    \
    __typeof__(*(p)) __lht_o;                           \
    __lht_atomic_point();                               \
    __lht_o = __lht_atomic_load_raw(__lht_p);           \
    __lht_atomic_store_raw(__lht_p, (v));               \
    __lht_o;                                            \
  })
#define __lht_atomic_cmpxchg(p, old, v)                 \
  ({                                                    \
    __typeof__(*(p)) *__lht_p = (p);                    \
    __typeof__(*(p)) __lht_o;                           \
    __lht_atomic_point();                               \
    __lht_o = __lht_atomic_load_raw(__lht_p);           \
    if (__lht_o == (old))                               \
      __lht_atomic_store_raw(__lht_p, (v));             \
    __lht_o;                                            \
  })

#define atomic_read(v) lht_atomic_load(&(v)->counter)
#define atomic_set(v, i) lht_atomic_store(&(v)->counter, (i))
#define atomic_add(i, v) ((void)__lht_atomic_op(&(v)->counter, +, (i)))
#define atomic_sub(i, v) ((void)__lht_atomic_op(&(v)->counter, -, (i)))
#define atomic_inc(v) atomic_add(1, v)
#define atomic_dec(v) atomic_sub(1, v)
#define atomic_add_return(i, v) __lht_atomic_op(&(v)->counter, +, (i))
#define atomic_sub_return(i, v) __lht_atomic_op(&(v)->counter, -, (i))
#define atomic_inc_return(v) atomic_add_return(1, v)
#define atomic_dec_return(v) atomic_sub_return(1, v)
#define atomic_fetch_add(i, v) __lht_atomic_fetch_op(&(v)->counter, +, (i))
#define atomic_fetch_sub(i, v) __lht_atomic_fetch_op(&(v)->counter, -, (i))
#define atomic_fetch_inc(v) atomic_fetch_add(1, v)
#define atomic_fetch_dec(v) atomic_fetch_sub(1, v)
#define atomic_dec_and_test(v) (atomic_dec_return(v) == 0)
#define atomic_inc_and_test(v) (atomic_inc_return(v) == 0)
#define atomic_sub_and_test(i, v) (atomic_sub_return((i), (v)) == 0)
#define atomic_xchg(v, i) __lht_atomic_xchg(&(v)->counter, (i))
#define atomic_cmpxchg(v, old, i) __lht_atomic_cmpxchg(&(v)->counter, (old), (i))

#define atomic_long_read(v) lht_atomic_load(&(v)->counter)
#define atomic_long_set(v, i) lht_atomic_store(&(v)->counter, (i))
#define atomic_long_add(i, v) ((void)__lht_atomic_op(&(v)->counter, +, (i)))
#define atomic_long_sub(i, v) ((void)__lht_atomic_op(&(v)->counter, -, (i)))
#define atomic_long_inc(v) atomic_long_add(1, v)
#define atomic_long_dec(v) atomic_long_sub(1, v)
#define atomic_long_inc_return(v) __lht_atomic_op(&(v)->counter, +, 1)
#define atomic_long_dec_return(v) __lht_atomic_op(&(v)->counter, -, 1)
#define atomic_long_xchg(v, i) __lht_atomic_xchg(&(v)->counter, (i))
#define atomic_long_cmpxchg(v, old, i) __lht_atomic_cmpxchg(&(v)->counter, (old), (i))

/* Bit operations (#504), on an array of unsigned long as in the kernel.
 * set_bit() and its relatives are atomic read-modify-writes (above),
 * test_bit() an atomic load; the __ forms are plain accesses, racy as
 * the kernel's are. The _lock and _unlock forms are the atomic ones. */
#define BITS_PER_LONG ((int)(8 * sizeof(long)))
#ifndef BIT
#define BIT(nr) (1UL << (nr))
#endif
#define BIT_MASK(nr) (1UL << ((nr) % BITS_PER_LONG))
#define BIT_WORD(nr) ((nr) / BITS_PER_LONG)
#define __lht_bitw(nr, addr) ((unsigned long *)(addr) + BIT_WORD(nr))
#define set_bit(nr, addr) ((void)__lht_atomic_fetch_op(__lht_bitw((nr), (addr)), |, BIT_MASK(nr)))
#define clear_bit(nr, addr) ((void)__lht_atomic_fetch_op(__lht_bitw((nr), (addr)), &~, BIT_MASK(nr)))
#define change_bit(nr, addr) ((void)__lht_atomic_fetch_op(__lht_bitw((nr), (addr)), ^, BIT_MASK(nr)))
#define test_and_set_bit(nr, addr) ((__lht_atomic_fetch_op(__lht_bitw((nr), (addr)), |, BIT_MASK(nr)) & BIT_MASK(nr)) != 0)
#define test_and_clear_bit(nr, addr) ((__lht_atomic_fetch_op(__lht_bitw((nr), (addr)), &~, BIT_MASK(nr)) & BIT_MASK(nr)) != 0)
#define test_and_change_bit(nr, addr) ((__lht_atomic_fetch_op(__lht_bitw((nr), (addr)), ^, BIT_MASK(nr)) & BIT_MASK(nr)) != 0)
#define test_bit(nr, addr) ((lht_atomic_load(__lht_bitw((nr), (addr))) & BIT_MASK(nr)) != 0)
#define test_and_set_bit_lock(nr, addr) test_and_set_bit((nr), (addr))
#define clear_bit_unlock(nr, addr) clear_bit((nr), (addr))
#define __set_bit(nr, addr) ((void)(*__lht_bitw((nr), (addr)) |= BIT_MASK(nr)))
#define __clear_bit(nr, addr) ((void)(*__lht_bitw((nr), (addr)) &= ~BIT_MASK(nr)))
#define __change_bit(nr, addr) ((void)(*__lht_bitw((nr), (addr)) ^= BIT_MASK(nr)))
#define __test_and_set_bit(nr, addr) \
  ({ unsigned long *__lht_w = __lht_bitw((nr), (addr)); unsigned long __lht_o = *__lht_w; *__lht_w = __lht_o | BIT_MASK(nr); (__lht_o & BIT_MASK(nr)) != 0; })
#define __test_and_clear_bit(nr, addr) \
  ({ unsigned long *__lht_w = __lht_bitw((nr), (addr)); unsigned long __lht_o = *__lht_w; *__lht_w = __lht_o & ~BIT_MASK(nr); (__lht_o & BIT_MASK(nr)) != 0; })
#define DECLARE_BITMAP(name, bits) unsigned long name[((bits) + BITS_PER_LONG - 1) / BITS_PER_LONG]

/* One plain access, as in the kernel. */
#define READ_ONCE(x) (*(const volatile __typeof__(x) *)&(x))
#define WRITE_ONCE(x, v) (*(volatile __typeof__(x) *)&(x) = (v))

/* Device registers (#502). readl()/writel() and their 64-bit and
 * ioread32()/iowrite32() forms are one atomic access each: a register
 * access is a single access, not a data race, so two threads that touch a
 * register are not reported for it, and what the device sees is ordered
 * by the program alone. readb/readw/writeb/writew are one plain volatile
 * access (the shim's atomics are 32 and 64 bits wide). The address is an
 * ordinary variable standing for the register.
 *
 * Each register access is preceded by a scheduling point, as another
 * thread or an interrupt can run between any two of them: a handler that
 * writes an enable bit back between a disable path's write and its
 * synchronize_irq() is found (kernel_mmio_window.c). Being atomic, the
 * accesses are never a race, so without the points a conflict between two
 * of them in one step would go unseen. Define LHT_MMIO_NO_PREEMPT before
 * including this header to keep a thread's register accesses between two
 * thread operations in one step (fewer states). */
#define __iomem
#ifdef LHT_MMIO_NO_PREEMPT
#define __lht_mmio() ((void)0)
#else
#define __lht_mmio() lht_preempt()
#endif
#define readl(a) (__lht_mmio(), (unsigned)__lht_atomic_load_raw((unsigned *)(a)))
#define writel(v, a) (__lht_mmio(), __lht_atomic_store_raw((unsigned *)(a), (unsigned)(v)))
#define readq(a) (__lht_mmio(), (unsigned long)__lht_atomic_load_raw((unsigned long *)(a)))
#define writeq(v, a) (__lht_mmio(), __lht_atomic_store_raw((unsigned long *)(a), (unsigned long)(v)))
#define readl_relaxed(a) readl(a)
#define writel_relaxed(v, a) writel(v, a)
#define ioread32(a) readl(a)
#define iowrite32(v, a) writel(v, a)
#define readb(a) (__lht_mmio(), *(volatile unsigned char *)(a))
#define writeb(v, a) (__lht_mmio(), (void)(*(volatile unsigned char *)(a) = (unsigned char)(v)))
#define readw(a) (__lht_mmio(), *(volatile unsigned short *)(a))
#define writew(v, a) (__lht_mmio(), (void)(*(volatile unsigned short *)(a) = (unsigned short)(v)))

/* Acquire and release: the dialect's atomic load and store. The pointee
 * must be int, long or a pointer (the shim's atomic ABI widths). */
#define smp_load_acquire(p) lht_atomic_load(p)
#define smp_store_release(p, v) lht_atomic_store(p, v)

#define smp_mb() lht_fence()
#define smp_rmb() lht_fence()
#define smp_wmb() lht_fence()
#define barrier() lht_fence()

/* Sleeps and delays (#473). A sleep is a scheduling point, as in the
 * kernel, where another thread or the device's interrupt runs during it:
 * lht_preempt() in the model, a real sleep and then the same scheduling
 * point in the replay (which LHT_SCHEDULE counts as a step boundary, so a
 * model's schedule still applies). A delay busy-waits in the kernel and
 * is no scheduling point: a no-op in the model, a real wait in the replay.
 * LHT_SLEEP_NO_PREEMPT makes a sleep a delay again. */
#ifdef LHT_REPLAY
#define __lht_wait_us(us) ((void)usleep((us)))
#else
#define __lht_wait_us(us) ((void)(us))
#endif
#ifdef LHT_SLEEP_NO_PREEMPT
#define __lht_sleep_point() ((void)0)
#else
#define __lht_sleep_point() lht_preempt()
#endif
#define __lht_sleep_us(us) (__lht_wait_us(us), __lht_sleep_point())

#define msleep(m) __lht_sleep_us((m) * 1000)
#define msleep_interruptible(m) (__lht_sleep_us((m) * 1000), 0UL)
#define ssleep(s) __lht_sleep_us((s) * 1000000)
#define usleep_range(lo, hi) ((void)(hi), __lht_sleep_us((lo)))
#define usleep_range_state(lo, hi, st) ((void)(st), usleep_range((lo), (hi)))
/* fsleep() busy-waits up to 10 us, as the kernel's does. */
#define fsleep(us) ((us) <= 10 ? __lht_wait_us((us)) : __lht_sleep_us((us)))
/* A timed wait that nothing wakes: the scheduling point, then a timeout
 * (0 jiffies left). */
#define schedule_timeout(t) ((void)(t), __lht_sleep_point(), 0L)
#define schedule_timeout_interruptible(t) schedule_timeout((t))
#define schedule_timeout_uninterruptible(t) schedule_timeout((t))
#define schedule_timeout_killable(t) schedule_timeout((t))
#define schedule_timeout_idle(t) schedule_timeout((t))
/* With voluntary preemption, might_sleep() is also might_resched(). */
#define might_sleep() __lht_sleep_point()

#define udelay(u) __lht_wait_us((u))
#define ndelay(n) __lht_wait_us(((n) + 999) / 1000)
#define mdelay(m) __lht_wait_us((m) * 1000)

/* A scheduling point (#436): any thread may run next, and nothing is
 * ordered. Put one where the kernel can be preempted between two steps no
 * lock separates. cond_resched() and schedule() are the same point. */
#define cond_resched() lht_preempt()
#define schedule() lht_preempt()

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
 * reported. call_rcu() and kfree_rcu() are below, with the workqueues.
 * One translation unit holds the count. */
static struct mutex __lht_rcu_lock = LHT_MUTEX_INITIALIZER;
static int __lht_rcu_readers;

static inline void rcu_read_lock(void) {
  mutex_lock(&__lht_rcu_lock);
  __lht_rcu_readers++;
  mutex_unlock(&__lht_rcu_lock);
}
static inline void rcu_read_unlock(void) {
  mutex_lock(&__lht_rcu_lock);
  __lht_rcu_readers--;
  mutex_unlock(&__lht_rcu_lock);
}
static inline void synchronize_rcu(void) {
  for (;;) {
    int open;
    mutex_lock(&__lht_rcu_lock);
    open = __lht_rcu_readers;
    mutex_unlock(&__lht_rcu_lock);
    if (!open)
      return;
    lht_preempt();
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
    __typeof__(p) __lht_rcu_p = (__typeof__(p))lht_atomic_load(&(p)); \
    lht_preempt();                                                   \
    __lht_rcu_p;                                                     \
  })
#define rcu_dereference_bh(p) rcu_dereference(p)
#define rcu_dereference_sched(p) rcu_dereference(p)
#define rcu_dereference_check(p, c) rcu_dereference(p)
/* Under the update-side lock: a plain read, as in the kernel. */
#define rcu_dereference_protected(p, c) (p)
#define rcu_access_pointer(p) ((__typeof__(p))lht_atomic_load(&(p)))
#define rcu_assign_pointer(p, v) lht_atomic_store(&(p), (v))
#define RCU_INIT_POINTER(p, v) lht_atomic_store(&(p), (v))
#define __rcu

/* guard() and scoped_guard() (#436), on __attribute__((cleanup)) as in
 * the kernel's <linux/cleanup.h>: guard(mutex)(&lock) holds the lock to the
 * end of the scope, scoped_guard(mutex, &lock) { ... } for the block. A
 * guard class NAME is a type class_NAME_t, a constructor that takes the
 * lock and a destructor that frees it. scoped_guard is two nested loops on
 * an int flag (the kernel's loop flag is a pointer constant, which the
 * model also follows since #438); break and return leave it, freeing the
 * lock. */
#define __LHT_CAT2(a, b) a##b
#define __LHT_CAT(a, b) __LHT_CAT2(a, b)
#define __LHT_UNIQ(p) __LHT_CAT(p, __COUNTER__)
#define __LHT_GUARD_CLASS(name, type, lock, unlock)                       \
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
__LHT_GUARD_CLASS(mutex, struct mutex, mutex_lock(l), mutex_unlock(l))
__LHT_GUARD_CLASS(spinlock, spinlock_t, spin_lock(l), spin_unlock(l))
__LHT_GUARD_CLASS(spinlock_irq, spinlock_t, spin_lock_irq(l), spin_unlock_irq(l))
__LHT_GUARD_CLASS(spinlock_bh, spinlock_t, spin_lock_bh(l), spin_unlock_bh(l))
__LHT_GUARD_CLASS(spinlock_irqsave, spinlock_t, spin_lock(l), spin_unlock(l))
__LHT_GUARD_CLASS(raw_spinlock, spinlock_t, spin_lock(l), spin_unlock(l))
__LHT_GUARD_CLASS(raw_spinlock_irqsave, spinlock_t, spin_lock(l), spin_unlock(l))
__LHT_GUARD_CLASS(read_lock, rwlock_t, read_lock(l), read_unlock(l))
__LHT_GUARD_CLASS(write_lock, rwlock_t, write_lock(l), write_unlock(l))
__LHT_GUARD_CLASS(rwsem_read, struct rw_semaphore, down_read(l), up_read(l))
__LHT_GUARD_CLASS(rwsem_write, struct rw_semaphore, down_write(l), up_write(l))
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
  class_##name##_t __LHT_UNIQ(__lht_guard_) __attribute__((cleanup(class_##name##_destructor), unused)) = class_##name##_constructor
#define __LHT_SCOPED_GUARD(name, id, once, ...)                                          \
  for (int once = 1; once; once = 0)                                                     \
    for (class_##name##_t id __attribute__((cleanup(class_##name##_destructor), unused)) = \
             class_##name##_constructor(__VA_ARGS__);                                    \
         once; once = 0)
#define __LHT_SCOPED_GUARD_N(name, n, ...) \
  __LHT_SCOPED_GUARD(name, __LHT_CAT(__lht_scoped_, n), __LHT_CAT(__lht_once_, n), __VA_ARGS__)
#define scoped_guard(name, ...) __LHT_SCOPED_GUARD_N(name, __COUNTER__, __VA_ARGS__)

/* Interrupts (#436). request_irq() and request_threaded_irq() register a
 * handler on an interrupt line (0 to LHT_NR_IRQS - 1); the device side of a
 * model, a thread of its own, raises the line with lht_irq_fire(irq). A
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
 * own line never returns, as in the kernel. A line requested with
 * IRQF_NO_AUTOEN starts disabled. lht_irq_fire_all() raises every line
 * that has an action at that point, one after the other: the interrupt
 * source of a generated harness (`leanhunter harness`, #396). */
#ifndef LHT_NR_IRQS
#define LHT_NR_IRQS 4
#endif
#define LHT_IRQ_ACTIONS 2
typedef enum irqreturn { IRQ_NONE = 0, IRQ_HANDLED = 1, IRQ_WAKE_THREAD = 2 } irqreturn_t;
typedef irqreturn_t (*irq_handler_t)(int, void *);
#define IRQF_SHARED 0x80UL
#define IRQF_ONESHOT 0x2000UL
#define IRQF_NO_AUTOEN 0x80000UL
#define IRQF_TRIGGER_NONE 0UL
#define IRQF_TRIGGER_RISING 1UL
#define IRQF_TRIGGER_FALLING 2UL
#define IRQF_TRIGGER_HIGH 4UL
#define IRQF_TRIGGER_LOW 8UL
#define IRQ_RETVAL(x) ((x) ? IRQ_HANDLED : IRQ_NONE)
struct __lht_irq_action {
  irq_handler_t handler, thread_fn;
  void *dev_id;
  int on;
  struct mutex thread; /* held while the threaded handler runs */
};
struct __lht_irq_line {
  struct mutex hard; /* held while the hard handlers run */
  int depth;         /* disable_irq() nesting, read and written atomically */
  int oneshot;
  struct __lht_irq_action act[LHT_IRQ_ACTIONS];
};
static struct __lht_irq_line __lht_irqs[LHT_NR_IRQS];

static inline int request_threaded_irq(unsigned irq, irq_handler_t handler, irq_handler_t thread_fn,
                                       unsigned long flags, const char *name, void *dev_id) {
  struct __lht_irq_line *l = &__lht_irqs[irq % LHT_NR_IRQS];
  int i, r = -16; /* -EBUSY */
  (void)name;
  mutex_lock(&l->hard);
  for (i = 0; i < LHT_IRQ_ACTIONS; i++)
    if (!l->act[i].on) {
      l->act[i].handler = handler;
      l->act[i].thread_fn = thread_fn;
      l->act[i].dev_id = dev_id;
      l->act[i].on = 1;
      if (flags & IRQF_ONESHOT)
        l->oneshot = 1;
      if (flags & IRQF_NO_AUTOEN) /* off until enable_irq() */
        lht_atomic_store(&l->depth, lht_atomic_load(&l->depth) + 1);
      r = 0;
      break;
    }
  mutex_unlock(&l->hard);
  return r;
}
#define request_irq(irq, handler, flags, name, dev) request_threaded_irq((irq), (handler), NULL, (flags), (name), (dev))
/* The devm_ forms also register the free with the shim's devres (below). */
#define devm_request_threaded_irq(d, irq, handler, thread_fn, flags, name, dev) \
  ((void)(d), __lht_devm_irq(request_threaded_irq((irq), (handler), (thread_fn), (flags), (name), (dev)), (irq), (dev)))
#define devm_request_irq(d, irq, handler, flags, name, dev) \
  ((void)(d), __lht_devm_irq(request_threaded_irq((irq), (handler), NULL, (flags), (name), (dev)), (irq), (dev)))

static inline void synchronize_hardirq(unsigned irq) {
  struct __lht_irq_line *l = &__lht_irqs[irq % LHT_NR_IRQS];
  mutex_lock(&l->hard);
  mutex_unlock(&l->hard);
}
static inline void synchronize_irq(unsigned irq) {
  struct __lht_irq_line *l = &__lht_irqs[irq % LHT_NR_IRQS];
  int i;
  /* A fire takes an action's thread lock before it frees the hard one, so
   * once the hard lock is passed no wake-up can slip between. */
  mutex_lock(&l->hard);
  mutex_unlock(&l->hard);
  for (i = 0; i < LHT_IRQ_ACTIONS; i++) {
    mutex_lock(&l->act[i].thread);
    mutex_unlock(&l->act[i].thread);
  }
}
static inline void disable_irq_nosync(unsigned irq) {
  struct __lht_irq_line *l = &__lht_irqs[irq % LHT_NR_IRQS];
  lht_atomic_store(&l->depth, lht_atomic_load(&l->depth) + 1);
}
static inline void disable_irq(unsigned irq) {
  disable_irq_nosync(irq);
  synchronize_irq(irq);
}
static inline void enable_irq(unsigned irq) {
  struct __lht_irq_line *l = &__lht_irqs[irq % LHT_NR_IRQS];
  lht_atomic_store(&l->depth, lht_atomic_load(&l->depth) - 1);
}
static inline void free_irq(unsigned irq, void *dev_id) {
  struct __lht_irq_line *l = &__lht_irqs[irq % LHT_NR_IRQS];
  int i;
  mutex_lock(&l->hard);
  for (i = 0; i < LHT_IRQ_ACTIONS; i++)
    if (l->act[i].on && l->act[i].dev_id == dev_id)
      l->act[i].on = 0;
  mutex_unlock(&l->hard);
  synchronize_irq(irq);
}
#define devm_free_irq(d, irq, dev_id) ((void)(d), free_irq((irq), (dev_id)))

/* The device raises line irq (from a thread of the model's own). */
static inline void lht_irq_fire(unsigned irq) {
  struct __lht_irq_line *l = &__lht_irqs[irq % LHT_NR_IRQS];
  int i, wake[LHT_IRQ_ACTIONS] = { 0 };
  __lht_hardirq_enter(); /* LHT_UP: interrupts are off in a hard handler */
  mutex_lock(&l->hard);
  if (lht_atomic_load(&l->depth) > 0) {
    mutex_unlock(&l->hard);
    __lht_hardirq_exit();
    return;
  }
  for (i = 0; i < LHT_IRQ_ACTIONS; i++) {
    struct __lht_irq_action *a = &l->act[i];
    if (a->on) {
      irqreturn_t r = a->handler ? a->handler((int)irq, a->dev_id) : IRQ_WAKE_THREAD;
      wake[i] = r == IRQ_WAKE_THREAD && a->thread_fn;
    }
  }
  for (i = 0; i < LHT_IRQ_ACTIONS; i++)
    if (wake[i])
      mutex_lock(&l->act[i].thread);
  if (!l->oneshot)
    mutex_unlock(&l->hard);
  __lht_hardirq_exit(); /* threaded handlers run with interrupts on */
  for (i = 0; i < LHT_IRQ_ACTIONS; i++)
    if (wake[i]) {
      l->act[i].thread_fn((int)irq, l->act[i].dev_id);
      mutex_unlock(&l->act[i].thread);
    }
  if (l->oneshot)
    mutex_unlock(&l->hard);
}

/* Raise every line that has an action now, one after the other. */
static inline void lht_irq_fire_all(void) {
  unsigned irq;
  int i, on;
  for (irq = 0; irq < LHT_NR_IRQS; irq++) {
    struct __lht_irq_line *l = &__lht_irqs[irq];
    on = 0;
    mutex_lock(&l->hard);
    for (i = 0; i < LHT_IRQ_ACTIONS; i++)
      on |= l->act[i].on;
    mutex_unlock(&l->hard);
    if (on)
      lht_irq_fire(irq);
  }
}

/* Clocks (#514): a peripheral is frozen while its clock is gated. A
 * struct clk counts prepares and enables, as the common clock framework
 * does; clk_prepare_enable() and clk_disable_unprepare() (and the
 * separate prepare and enable calls) change the counts under the clock's
 * lock. The device side of a model calls lht_clk_irq_fire(clk, irq) in
 * place of lht_irq_fire(irq): it waits until the clock runs and keeps it
 * running while the line's handlers run, so an event the device had
 * pending when the driver gated the clock lands after the next enable,
 * possibly in the next transfer, and never while the clock is off. A
 * device that changes its registers on its own does the same between
 * lht_clk_gate_wait(clk) and lht_clk_gate_done(clk). A clock disable waits
 * for such a section to end, as a suspend path that synchronises its
 * interrupt does; a handler run from lht_clk_irq_fire() must not gate its
 * own clock (it would wait for itself). Rates, parents and an unbalanced
 * disable (which the kernel warns about) are not modelled; a disable
 * below zero stays at zero. clk_get_rate() returns what clk_set_rate()
 * stored, LHT_CLK_RATE (100 MHz) before that. A scaffold with clock stubs
 * of its own defines LHT_NO_CLK before including this header.
 */
#ifndef LHT_NO_CLK
#ifndef LHT_CLK_RATE
#define LHT_CLK_RATE 100000000UL
#endif
struct clk {
  int lht_on;      /* enable count, read and written atomically */
  int lht_prep;    /* prepare count */
  unsigned long lht_rate;
  struct mutex lht_mu;
};
static inline unsigned long clk_get_rate(struct clk *c) { return c->lht_rate ? c->lht_rate : LHT_CLK_RATE; }
static inline int clk_set_rate(struct clk *c, unsigned long rate) {
  c->lht_rate = rate;
  return 0;
}
static inline int clk_prepare(struct clk *c) {
  mutex_lock(&c->lht_mu);
  lht_atomic_store(&c->lht_prep, lht_atomic_load(&c->lht_prep) + 1);
  mutex_unlock(&c->lht_mu);
  return 0;
}
static inline void clk_unprepare(struct clk *c) {
  int n;
  mutex_lock(&c->lht_mu);
  n = lht_atomic_load(&c->lht_prep);
  if (n > 0)
    lht_atomic_store(&c->lht_prep, n - 1);
  mutex_unlock(&c->lht_mu);
}
static inline int clk_enable(struct clk *c) {
  mutex_lock(&c->lht_mu);
  lht_atomic_store(&c->lht_on, lht_atomic_load(&c->lht_on) + 1);
  mutex_unlock(&c->lht_mu);
  return 0;
}
static inline void clk_disable(struct clk *c) {
  int n;
  mutex_lock(&c->lht_mu);
  n = lht_atomic_load(&c->lht_on);
  if (n > 0)
    lht_atomic_store(&c->lht_on, n - 1);
  mutex_unlock(&c->lht_mu);
}
static inline int clk_prepare_enable(struct clk *c) {
  clk_prepare(c);
  return clk_enable(c);
}
static inline void clk_disable_unprepare(struct clk *c) {
  clk_disable(c);
  clk_unprepare(c);
}
static inline bool __clk_is_enabled(struct clk *c) { return lht_atomic_load(&c->lht_on) > 0; }
/* Device side: wait until the clock runs, and keep it running until
 * lht_clk_gate_done(). */
static inline void lht_clk_gate_wait(struct clk *c) {
  for (;;) {
    lht_await(&c->lht_on, 0);
    mutex_lock(&c->lht_mu);
    if (lht_atomic_load(&c->lht_on) > 0)
      return;
    mutex_unlock(&c->lht_mu);
  }
}
static inline void lht_clk_gate_done(struct clk *c) { mutex_unlock(&c->lht_mu); }
static inline void lht_clk_irq_fire(struct clk *c, unsigned irq) {
  lht_clk_gate_wait(c);
  lht_irq_fire(irq);
  lht_clk_gate_done(c);
}
#endif /* LHT_NO_CLK */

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
 * pending. system_wq and the queues alloc_workqueue() makes run works
 * concurrently. An ordered queue (alloc_ordered_workqueue(),
 * create_singlethread_workqueue()) runs one work at a time, in the order
 * they were queued (#504): each instance waits for the one queued on the
 * queue before it. At most LHT_NR_WQS (4) ordered queues per run of the
 * model; one beyond that behaves like system_wq. flush_workqueue() and
 * destroy_workqueue() wait for every work instance, of any queue. devm_work_autocancel() and
 * devm_delayed_work_autocancel() initialise the work and register its
 * cancel_work_sync() with the shim's devres (below).
 *
 * A model that wants every queued instance to have run before it returns
 * calls lht_work_drain(), which waits for them all (main's last step, as
 * a rule). At most LHT_NR_WORK_RUNS instances are queued per run of the
 * model; a queue beyond that is dropped (it returns false). */
#ifndef LHT_NR_WORK_RUNS
#define LHT_NR_WORK_RUNS 8
#endif
struct work_struct;
typedef void (*work_func_t)(struct work_struct *);
struct work_struct {
  work_func_t func;
  int lht_disable; /* disable_work() nesting, under the shim's lock */
};
struct delayed_work {
  struct work_struct work;
};
struct workqueue_struct {
  int ordered;
  int last; /* the instance last queued on an ordered queue, or -1 */
};
enum { __LHT_WK_FREE, __LHT_WK_QUEUED, __LHT_WK_STARTING, __LHT_WK_RUNNING, __LHT_WK_DONE, __LHT_WK_CANCELLED };
struct __lht_work_run {
  struct work_struct *w;
  work_func_t fn;
  int state;
  int prev;      /* an earlier instance of the same work this one waits for, or -1 */
  int qprev;     /* the instance queued before it on its ordered queue, or -1 */
  int joined;    /* a waiter has claimed the join */
  struct mutex joining; /* held by that waiter while it joins */
  lht_thread_t t;
};
static struct mutex __lht_wq = LHT_MUTEX_INITIALIZER;
static struct __lht_work_run __lht_wruns[LHT_NR_WORK_RUNS];
static int __lht_nwruns;
static struct workqueue_struct __lht_system_wq = { 0, -1 };
#ifndef LHT_NR_WQS
#define LHT_NR_WQS 4
#endif
static struct workqueue_struct __lht_wqs[LHT_NR_WQS];
static int __lht_nwqs;
#define system_wq (&__lht_system_wq)
#define system_highpri_wq (&__lht_system_wq)
#define system_long_wq (&__lht_system_wq)
#define system_unbound_wq (&__lht_system_wq)
#define system_freezable_wq (&__lht_system_wq)
#define system_power_efficient_wq (&__lht_system_wq)
#define system_freezable_power_efficient_wq (&__lht_system_wq)
#define system_bh_wq (&__lht_system_wq)
#define system_percpu_wq (&__lht_system_wq)
#define system_dfl_wq (&__lht_system_wq)

#define INIT_WORK(w, f) ((void)((w)->func = (f), (w)->lht_disable = 0))
#define INIT_DELAYED_WORK(dw, f) INIT_WORK(&(dw)->work, (f))
#define INIT_DEFERRABLE_WORK(dw, f) INIT_DELAYED_WORK((dw), (f))
#define to_delayed_work(w) ((struct delayed_work *)(void *)(w))
#define devm_work_autocancel(dev, w, f) ((void)(dev), INIT_WORK((w), (f)), __lht_devm_cancel((w)))
#define devm_delayed_work_autocancel(dev, dw, f) \
  ((void)(dev), INIT_DELAYED_WORK((dw), (f)), __lht_devm_cancel(&(dw)->work))

/* An instance waiting for the work (queued, or behind an earlier one). */
static inline int __lht_work_pending_locked(struct work_struct *w) {
  int i;
  for (i = 0; i < __lht_nwruns; i++)
    if (__lht_wruns[i].w == w &&
        (__lht_wruns[i].state == __LHT_WK_QUEUED || __lht_wruns[i].state == __LHT_WK_STARTING))
      return 1;
  return 0;
}

/* Wait until run i's kworker has exited. Called without the lock. */
static inline void __lht_work_wait(int i) {
  struct __lht_work_run *r = &__lht_wruns[i];
  mutex_lock(&__lht_wq);
  if (!r->joined) {
    r->joined = 1;
    mutex_lock(&r->joining);
    mutex_unlock(&__lht_wq);
    lht_thread_join(&r->t);
    mutex_unlock(&r->joining);
    return;
  }
  mutex_unlock(&__lht_wq);
  mutex_lock(&r->joining); /* the claimer holds it until the join is done */
  mutex_unlock(&r->joining);
}

static inline void *__lht_kworker(void *arg) {
  struct __lht_work_run *r = (struct __lht_work_run *)arg;
  int prev, qprev, gone;
  mutex_lock(&__lht_wq);
  gone = r->state == __LHT_WK_CANCELLED;
  if (!gone)
    r->state = __LHT_WK_STARTING;
  prev = r->prev;
  qprev = r->qprev;
  mutex_unlock(&__lht_wq);
  /* An ordered queue's instances run in turn; a cancelled one still waits
   * for the one before it, so that the next waits for both. */
  if (qprev >= 0)
    __lht_work_wait(qprev);
  if (gone) {
    mutex_lock(&__lht_wq);
    r->state = __LHT_WK_DONE;
    mutex_unlock(&__lht_wq);
    return 0;
  }
  if (prev >= 0 && prev != qprev)
    __lht_work_wait(prev); /* never alongside itself */
  mutex_lock(&__lht_wq);
  if (r->state == __LHT_WK_CANCELLED) {
    r->state = __LHT_WK_DONE;
    mutex_unlock(&__lht_wq);
    return 0;
  }
  r->state = __LHT_WK_RUNNING; /* no longer pending: it may be queued again */
  mutex_unlock(&__lht_wq);
  r->fn(r->w);
  mutex_lock(&__lht_wq);
  r->state = __LHT_WK_DONE;
  mutex_unlock(&__lht_wq);
  return 0;
}

static inline bool queue_work(struct workqueue_struct *wq, struct work_struct *w) {
  struct __lht_work_run *r;
  int i, prev = -1;
  mutex_lock(&__lht_wq);
  if (w->lht_disable > 0 || __lht_work_pending_locked(w) || __lht_nwruns >= LHT_NR_WORK_RUNS) {
    mutex_unlock(&__lht_wq);
    return false;
  }
  for (i = 0; i < __lht_nwruns; i++)
    if (__lht_wruns[i].w == w && __lht_wruns[i].state == __LHT_WK_RUNNING)
      prev = i;
  r = &__lht_wruns[__lht_nwruns];
  r->w = w;
  r->fn = w->func;
  r->state = __LHT_WK_QUEUED;
  r->prev = prev;
  r->qprev = -1;
  if (wq && wq->ordered) {
    r->qprev = wq->last;
    wq->last = __lht_nwruns;
  }
  __lht_nwruns++;
  r->joined = 0;
  /* created under the lock, so that a waiter never joins a thread not yet
   * created; the kworker's first step takes the lock */
  lht_thread_create(&r->t, __lht_kworker, r);
  mutex_unlock(&__lht_wq);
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
  mutex_lock(&__lht_wq);
  p = __lht_work_pending_locked(w);
  mutex_unlock(&__lht_wq);
  return p;
}
#define delayed_work_pending(dw) work_pending(&(dw)->work)

/* Drop the pending instances of w (and with disable, stop later queues);
 * with sync, also wait for the running ones. Returns whether one was
 * pending. */
static inline bool __lht_work_cancel(struct work_struct *w, int sync, int disable) {
  int i, n = 0, wait[LHT_NR_WORK_RUNS];
  bool was = false;
  mutex_lock(&__lht_wq);
  if (disable)
    w->lht_disable++;
  for (i = 0; i < __lht_nwruns; i++) {
    struct __lht_work_run *r = &__lht_wruns[i];
    if (r->w != w)
      continue;
    if (r->state == __LHT_WK_QUEUED || r->state == __LHT_WK_STARTING) {
      r->state = __LHT_WK_CANCELLED; /* its kworker exits without touching w */
      was = true;
    } else if (r->state == __LHT_WK_RUNNING && sync) {
      wait[n++] = i;
    }
  }
  mutex_unlock(&__lht_wq);
  for (i = 0; i < n; i++)
    __lht_work_wait(wait[i]);
  return was;
}
#define cancel_work(w) __lht_work_cancel((w), 0, 0)
#define cancel_work_sync(w) __lht_work_cancel((w), 1, 0)
#define disable_work(w) __lht_work_cancel((w), 0, 1)
#define disable_work_sync(w) __lht_work_cancel((w), 1, 1)
#define cancel_delayed_work(dw) cancel_work(&(dw)->work)
#define cancel_delayed_work_sync(dw) cancel_work_sync(&(dw)->work)
#define disable_delayed_work(dw) disable_work(&(dw)->work)
#define disable_delayed_work_sync(dw) disable_work_sync(&(dw)->work)
static inline bool enable_work(struct work_struct *w) {
  bool on;
  mutex_lock(&__lht_wq);
  if (w->lht_disable > 0)
    w->lht_disable--;
  on = w->lht_disable == 0;
  mutex_unlock(&__lht_wq);
  return on;
}
#define enable_delayed_work(dw) enable_work(&(dw)->work)

/* Wait for the instances of w (all instances, with w NULL) pending or
 * running now. Returns whether there was one. */
static inline bool __lht_work_flush(struct work_struct *w) {
  int i, n = 0, wait[LHT_NR_WORK_RUNS];
  mutex_lock(&__lht_wq);
  for (i = 0; i < __lht_nwruns; i++) {
    int st = __lht_wruns[i].state;
    if ((!w || __lht_wruns[i].w == w) &&
        (st == __LHT_WK_QUEUED || st == __LHT_WK_STARTING || st == __LHT_WK_RUNNING))
      wait[n++] = i;
  }
  mutex_unlock(&__lht_wq);
  for (i = 0; i < n; i++)
    __lht_work_wait(wait[i]);
  return n > 0;
}
#define flush_work(w) __lht_work_flush((w))
#define flush_delayed_work(dw) __lht_work_flush(&(dw)->work)
#define flush_workqueue(wq) ((void)(wq), (void)__lht_work_flush(NULL))
#define drain_workqueue(wq) flush_workqueue((wq))
#define flush_scheduled_work() flush_workqueue(system_wq)
static inline struct workqueue_struct *__lht_alloc_workqueue(int ordered) {
  struct workqueue_struct *wq = &__lht_system_wq;
  if (!ordered)
    return wq;
  mutex_lock(&__lht_wq);
  if (__lht_nwqs < LHT_NR_WQS) {
    wq = &__lht_wqs[__lht_nwqs++];
    wq->ordered = 1;
    wq->last = -1;
  }
  mutex_unlock(&__lht_wq);
  return wq;
}
#define WQ_UNBOUND 0x2
#define WQ_FREEZABLE 0x4
#define WQ_MEM_RECLAIM 0x8
#define WQ_HIGHPRI 0x10
#define WQ_CPU_INTENSIVE 0x20
#define WQ_SYSFS 0x40
#define WQ_POWER_EFFICIENT 0x80
#define WQ_BH 0x1
#define alloc_workqueue(fmt, ...) __lht_alloc_workqueue(0)
#define alloc_ordered_workqueue(fmt, ...) __lht_alloc_workqueue(1)
#define create_workqueue(name) __lht_alloc_workqueue(0)
#define create_freezable_workqueue(name) __lht_alloc_workqueue(1)
#define create_singlethread_workqueue(name) __lht_alloc_workqueue(1)
#define destroy_workqueue(wq) flush_workqueue((wq))

/* Wait for every work instance queued so far, and for those they queue. */
static inline void lht_work_drain(void) {
  int i, n;
  for (i = 0;; i++) {
    mutex_lock(&__lht_wq);
    n = __lht_nwruns;
    mutex_unlock(&__lht_wq);
    if (i >= n)
      break;
    __lht_work_wait(i);
  }
}

#ifndef container_of
#define container_of(ptr, type, member) ((type *)((char *)(ptr) - offsetof(type, member)))
#endif

/* Wait for the instances pending or running now whose function is fn. */
static inline void __lht_work_flush_fn(work_func_t fn) {
  int i, n = 0, wait[LHT_NR_WORK_RUNS];
  mutex_lock(&__lht_wq);
  for (i = 0; i < __lht_nwruns; i++) {
    int st = __lht_wruns[i].state;
    if (__lht_wruns[i].fn == fn && (st == __LHT_WK_QUEUED || st == __LHT_WK_STARTING || st == __LHT_WK_RUNNING))
      wait[n++] = i;
  }
  mutex_unlock(&__lht_wq);
  for (i = 0; i < n; i++)
    __lht_work_wait(wait[i]);
}

/* Timers (#504). A timer is a work (above) whose callback runs on a thread
 * of its own at any point after it is started: its expiry time is not
 * modelled, so a callback can fire before or after anything that follows
 * the start. The kernel's guarantees hold as for works: a timer pending is
 * not queued twice (mod_timer() and hrtimer_start() on a pending timer only
 * move its expiry), its callback never runs alongside itself, the _sync
 * deletes and hrtimer_cancel() wait for a running callback, and the plain
 * deletes and hrtimer_try_to_cancel() do not. hrtimer_try_to_cancel()
 * returns -1 while the callback runs (and cancels nothing), 1 if it
 * cancelled a pending timer, 0 otherwise. A callback that returns
 * HRTIMER_RESTART runs again (within LHT_NR_WORK_RUNS runs).
 * timer_shutdown_sync() also makes later starts do nothing. Timers share
 * the workqueues' bound of LHT_NR_WORK_RUNS callbacks per run. */
typedef long long ktime_t;
#define NSEC_PER_USEC 1000LL
#define NSEC_PER_MSEC 1000000LL
#define NSEC_PER_SEC 1000000000LL
#define ktime_set(s, ns) ((ktime_t)(s) * NSEC_PER_SEC + (ktime_t)(ns))
#define ns_to_ktime(ns) ((ktime_t)(ns))
#define us_to_ktime(us) ((ktime_t)(us) * NSEC_PER_USEC)
#define ms_to_ktime(ms) ((ktime_t)(ms) * NSEC_PER_MSEC)
#ifndef CLOCK_REALTIME
#define CLOCK_REALTIME 0
#endif
#ifndef CLOCK_MONOTONIC
#define CLOCK_MONOTONIC 1
#endif
#ifndef CLOCK_BOOTTIME
#define CLOCK_BOOTTIME 7
#endif
enum hrtimer_mode {
  HRTIMER_MODE_ABS = 0x00,
  HRTIMER_MODE_REL = 0x01,
  HRTIMER_MODE_PINNED = 0x02,
  HRTIMER_MODE_SOFT = 0x04,
  HRTIMER_MODE_HARD = 0x08,
  HRTIMER_MODE_ABS_PINNED = 0x02,
  HRTIMER_MODE_REL_PINNED = 0x03,
  HRTIMER_MODE_ABS_SOFT = 0x04,
  HRTIMER_MODE_REL_SOFT = 0x05,
  HRTIMER_MODE_ABS_HARD = 0x08,
  HRTIMER_MODE_REL_HARD = 0x09,
};
enum hrtimer_restart { HRTIMER_NORESTART, HRTIMER_RESTART };
struct hrtimer {
  enum hrtimer_restart (*function)(struct hrtimer *);
  struct work_struct lht_work;
};
static inline void __lht_hrtimer_run(struct work_struct *w) {
  struct hrtimer *t = container_of(w, struct hrtimer, lht_work);
  if (t->function(t) == HRTIMER_RESTART)
    queue_work(system_wq, w);
}
#define hrtimer_init(t, clock, mode) \
  ((void)(clock), (void)(mode), INIT_WORK(&(t)->lht_work, __lht_hrtimer_run), (void)((t)->function = NULL))
#define hrtimer_setup(t, fn, clock, mode) \
  ((void)(clock), (void)(mode), INIT_WORK(&(t)->lht_work, __lht_hrtimer_run), (void)((t)->function = (fn)))
#define hrtimer_start(t, tim, mode) ((void)(tim), (void)(mode), (void)queue_work(system_wq, &(t)->lht_work))
#define hrtimer_start_range_ns(t, tim, delta, mode) ((void)(delta), hrtimer_start((t), (tim), (mode)))
#define hrtimer_cancel(t) ((int)cancel_work_sync(&(t)->lht_work))
static inline int __lht_work_running(struct work_struct *w) {
  int i, on = 0;
  mutex_lock(&__lht_wq);
  for (i = 0; i < __lht_nwruns; i++)
    if (__lht_wruns[i].w == w && __lht_wruns[i].state == __LHT_WK_RUNNING)
      on = 1;
  mutex_unlock(&__lht_wq);
  return on;
}
static inline int hrtimer_try_to_cancel(struct hrtimer *t) {
  if (__lht_work_running(&t->lht_work))
    return -1;
  return cancel_work(&t->lht_work) ? 1 : 0;
}
#define hrtimer_is_queued(t) work_pending(&(t)->lht_work)
#define hrtimer_callback_running(t) __lht_work_running(&(t)->lht_work)
#define hrtimer_active(t) (hrtimer_is_queued(t) || hrtimer_callback_running(t))
#define hrtimer_forward_now(t, interval) ((void)(t), (void)(interval), 1ULL)
#define hrtimer_forward(t, now, interval) ((void)(t), (void)(now), (void)(interval), 1ULL)

struct timer_list {
  void (*function)(struct timer_list *);
  unsigned long expires;
  struct work_struct lht_work;
};
static inline void __lht_timer_run(struct work_struct *w) {
  struct timer_list *t = container_of(w, struct timer_list, lht_work);
  t->function(t);
}
#define from_timer(var, t, field) container_of((t), __typeof__(*(var)), field)
#define timer_container_of(var, t, field) from_timer(var, t, field)
#define timer_setup(t, fn, flags) \
  ((void)(flags), INIT_WORK(&(t)->lht_work, __lht_timer_run), (void)((t)->function = (fn)), (void)((t)->expires = 0))
#define add_timer(t) ((void)queue_work(system_wq, &(t)->lht_work))
/* mod_timer(): whether the timer was pending (its expiry moves, which the
 * shim does not model); if it was not, it is started. */
#define mod_timer(t, exp) ((void)(exp), !queue_work(system_wq, &(t)->lht_work))
#define timer_reduce(t, exp) mod_timer((t), (exp))
#define timer_pending(t) work_pending(&(t)->lht_work)
#define del_timer(t) ((int)cancel_work(&(t)->lht_work))
#define del_timer_sync(t) ((int)cancel_work_sync(&(t)->lht_work))
#define timer_delete(t) del_timer(t)
#define timer_delete_sync(t) del_timer_sync(t)
#define timer_shutdown(t) ((int)disable_work(&(t)->lht_work))
#define timer_shutdown_sync(t) ((int)disable_work_sync(&(t)->lht_work))

/* Tasklets (#396): a tasklet is a work (above) whose callback runs on a
 * thread of its own at any point after tasklet_schedule(), as a timer's
 * does. The kernel's guarantees hold: a tasklet scheduled again before it
 * runs runs once, one scheduled while it runs runs again after, and its
 * callback never runs alongside itself. tasklet_disable() (it nests,
 * tasklet_enable() undoes one) waits for a running callback; a tasklet
 * scheduled while disabled runs after the enable that ends the disabling,
 * not before. tasklet_disable_nosync() does not wait. tasklet_kill()
 * waits for a scheduled or running callback (a disabled one is not run:
 * the kernel's tasklet_kill() would wait for it forever). Tasklets share
 * the workqueues' bound of LHT_NR_WORK_RUNS callbacks per run. */
struct tasklet_struct {
  void (*func)(unsigned long);
  void (*callback)(struct tasklet_struct *);
  unsigned long data;
  int use_callback;
  int lht_count;  /* tasklet_disable() nesting, under the shim's lock */
  int lht_missed; /* scheduled while disabled: queued at the enable */
  struct work_struct lht_work;
};
static inline void __lht_tasklet_run(struct work_struct *w) {
  struct tasklet_struct *t = container_of(w, struct tasklet_struct, lht_work);
  mutex_lock(&__lht_wq);
  if (t->lht_count > 0) {
    t->lht_missed = 1;
    mutex_unlock(&__lht_wq);
    return;
  }
  mutex_unlock(&__lht_wq);
  if (t->use_callback)
    t->callback(t);
  else
    t->func(t->data);
}
#define from_tasklet(var, t, field) container_of((t), __typeof__(*(var)), field)
#define DECLARE_TASKLET(name, cb) \
  struct tasklet_struct name = { NULL, (cb), 0, 1, 0, 0, { __lht_tasklet_run, 0 } }
#define DECLARE_TASKLET_DISABLED(name, cb) \
  struct tasklet_struct name = { NULL, (cb), 0, 1, 1, 0, { __lht_tasklet_run, 0 } }
#define DECLARE_TASKLET_OLD(name, fn) \
  struct tasklet_struct name = { (fn), NULL, 0, 0, 0, 0, { __lht_tasklet_run, 0 } }
static inline void tasklet_init(struct tasklet_struct *t, void (*func)(unsigned long), unsigned long data) {
  t->func = func;
  t->callback = NULL;
  t->data = data;
  t->use_callback = 0;
  t->lht_count = 0;
  t->lht_missed = 0;
  INIT_WORK(&t->lht_work, __lht_tasklet_run);
}
static inline void tasklet_setup(struct tasklet_struct *t, void (*cb)(struct tasklet_struct *)) {
  tasklet_init(t, NULL, 0);
  t->callback = cb;
  t->use_callback = 1;
}
#define tasklet_schedule(t) ((void)queue_work(system_wq, &(t)->lht_work))
#define tasklet_hi_schedule(t) tasklet_schedule(t)
static inline void tasklet_disable_nosync(struct tasklet_struct *t) {
  mutex_lock(&__lht_wq);
  t->lht_count++;
  mutex_unlock(&__lht_wq);
}
static inline void tasklet_disable(struct tasklet_struct *t) {
  tasklet_disable_nosync(t);
  __lht_work_flush(&t->lht_work);
}
#define tasklet_disable_in_atomic(t) tasklet_disable(t)
static inline void tasklet_enable(struct tasklet_struct *t) {
  int run = 0;
  mutex_lock(&__lht_wq);
  if (t->lht_count > 0 && --t->lht_count == 0 && t->lht_missed) {
    t->lht_missed = 0;
    run = 1;
  }
  mutex_unlock(&__lht_wq);
  if (run)
    tasklet_schedule(t);
}
#define tasklet_kill(t) ((void)__lht_work_flush(&(t)->lht_work))
#define tasklet_unlock_wait(t) tasklet_kill(t)

/* call_rcu() and kfree_rcu() (#504): the callback, or the free, runs on a
 * thread of its own after a grace period (synchronize_rcu(), above), so
 * a reader inside rcu_read_lock() keeps the object, and one that uses it
 * after rcu_read_unlock() can find it freed. rcu_barrier() waits for the
 * callbacks queued so far. They share the workqueues' bound. */
struct rcu_head {
  void (*func)(struct rcu_head *);
  size_t lht_off; /* kfree_rcu(): the head's offset in what it frees */
  struct work_struct lht_work;
};
#define callback_head rcu_head
static inline void __lht_rcu_cb(struct work_struct *w) {
  struct rcu_head *h = container_of(w, struct rcu_head, lht_work);
  synchronize_rcu();
  if (h->func)
    h->func(h);
  else
    free((char *)h - h->lht_off);
}
static inline void __lht_call_rcu(struct rcu_head *h, void (*f)(struct rcu_head *), size_t off) {
  h->func = f;
  h->lht_off = off;
  INIT_WORK(&h->lht_work, __lht_rcu_cb);
  (void)queue_work(system_wq, &h->lht_work);
}
#define call_rcu(h, f) __lht_call_rcu((h), (f), 0)
#define call_rcu_hurry(h, f) call_rcu((h), (f))
#define kfree_rcu(p, field) __lht_call_rcu(&(p)->field, NULL, offsetof(__typeof__(*(p)), field))
#define kvfree_rcu(p, field) kfree_rcu((p), field)
#define kfree_rcu_mightsleep(p) (synchronize_rcu(), free((p)))
#define rcu_barrier() __lht_work_flush_fn(__lht_rcu_cb)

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
 *   - lht_devres_release() runs them, last registered first, as the
 *     driver core does: an unbind model calls it after its .remove().
 *
 * The device argument is ignored and there is one list (LHT_NR_DEVRES
 * entries; a registration beyond fails with -ENOMEM). Register and
 * release from one thread at a time, as probe and unbind are: the list
 * takes no lock, so that it adds no scheduling point. devm_free_irq()
 * frees at once and leaves the entry, whose second free_irq() finds no
 * action and only waits. */
#ifndef LHT_NR_DEVRES
#define LHT_NR_DEVRES 16
#endif
enum { __LHT_DR_ACTION, __LHT_DR_FREE, __LHT_DR_IRQ, __LHT_DR_CANCEL };
struct __lht_devres {
  int kind;
  void (*fn)(void *);
  void *arg;
  unsigned irq;
};
static struct __lht_devres __lht_devres_list[LHT_NR_DEVRES];
static int __lht_ndevres;

static inline int __lht_devres_add(int kind, void (*fn)(void *), void *arg, unsigned irq) {
  struct __lht_devres *d;
  if (__lht_ndevres >= LHT_NR_DEVRES)
    return -12; /* -ENOMEM */
  d = &__lht_devres_list[__lht_ndevres++];
  d->kind = kind;
  d->fn = fn;
  d->arg = arg;
  d->irq = irq;
  return 0;
}
static inline int __lht_devm_irq(int r, unsigned irq, void *dev_id) {
  if (r == 0 && __lht_devres_add(__LHT_DR_IRQ, NULL, dev_id, irq)) {
    free_irq(irq, dev_id);
    return -12;
  }
  return r;
}
static inline int __lht_devm_cancel(struct work_struct *w) { return __lht_devres_add(__LHT_DR_CANCEL, NULL, w, 0); }
#define devm_add_action(dev, fn, data) ((void)(dev), __lht_devres_add(__LHT_DR_ACTION, (fn), (data), 0))
static inline int __lht_devm_add_action_or_reset(void (*fn)(void *), void *data) {
  int r = __lht_devres_add(__LHT_DR_ACTION, fn, data, 0);
  if (r)
    fn(data);
  return r;
}
#define devm_add_action_or_reset(dev, fn, data) ((void)(dev), __lht_devm_add_action_or_reset((fn), (data)))
static inline void *__lht_devm_alloc(size_t n) {
  void *p = calloc(1, n);
  if (p && __lht_devres_add(__LHT_DR_FREE, NULL, p, 0)) {
    free(p);
    return NULL;
  }
  return p;
}
#define devm_kzalloc(dev, size, gfp) ((void)(dev), (void)(gfp), __lht_devm_alloc((size)))
#define devm_kmalloc(dev, size, gfp) devm_kzalloc((dev), (size), (gfp))
#define devm_kcalloc(dev, n, size, gfp) devm_kzalloc((dev), (size_t)(n) * (size), (gfp))

/* Release the device's managed resources, last registered first. */
static inline void lht_devres_release(void) {
  while (__lht_ndevres > 0) {
    struct __lht_devres *d = &__lht_devres_list[--__lht_ndevres];
    switch (d->kind) {
    case __LHT_DR_ACTION:
      d->fn(d->arg);
      break;
    case __LHT_DR_FREE:
      free(d->arg);
      break;
    case __LHT_DR_IRQ:
      free_irq(d->irq, d->arg);
      break;
    case __LHT_DR_CANCEL:
      cancel_work_sync((struct work_struct *)d->arg);
      break;
    }
  }
}

/* Completions, wait queues, lists and a small xarray (#487), so that a
 * model of a waiter that gives up, a late reply or a list walk resumed
 * after dropping its lock needs no primitives of its own.
 *
 * Completions keep the kernel's count: complete() adds one under the
 * completion's lock, complete_all() makes every wait return, and a wait
 * takes one. wait_for_completion() blocks until there is one to take
 * (lht_await on the count, then the lock). The timeout of
 * wait_for_completion_timeout() is the schedule's choice: when nothing is
 * there at the first look, the wait is a scheduling point, and if still
 * nothing is there at the second look it reports the timeout (0);
 * otherwise it returns the jiffies it was given (at least 1). A waiter
 * that gave up and the late complete() that follows are then on some
 * schedule, the stale-generation chain (#474). In the replay a
 * free-running wait polls for up to LHT_TIMEOUT_US microseconds (1000)
 * before its second look.
 *
 * Wait queues: wake_up() changes the queue's generation; wait_event(wq,
 * cond) reads the generation, then cond, and while cond is false waits for
 * the generation to change, so a wake-up between the check and the wait
 * is not lost. wait_event_timeout(wq, cond, t) looks again after a
 * scheduling point and returns 0 if cond is still false. cond is read as
 * written: the caller's locking orders it, as in the kernel.
 *
 * Lists: struct list_head with the kernel's operations. list_del()
 * poisons the entry (LIST_POISON1/2), and the checks of CONFIG_DEBUG_LIST
 * run: a list_add() whose neighbours do not point at each other, or of an
 * entry already next to where it goes (a double add), and a list_del() of
 * an entry already deleted or whose neighbours do not point at it, call
 * lht_list_corrupt(), which prints in the replay and aborts. So does an
 * iteration that advances from an entry list_del()ed meanwhile (a walk
 * resumed after its lock was dropped), where the kernel would follow
 * LIST_POISON1; an entry freed meanwhile is a use after free.
 *
 * xarray: up to LHT_XA_SIZE (8) entries per array, changed under xa_lock
 * (a spinlock). xa_load() reads without it, atomically, as the kernel's
 * RCU lookup does, and ends with a scheduling point, so a caller that uses
 * an entry another thread erased and freed meanwhile is a use after free
 * (the kernel needs RCU or a reference there; the model has no
 * kfree_rcu()).
 */
#ifdef LHT_REPLAY
#include <stdio.h>
#endif
#ifndef container_of
#define container_of(ptr, type, member) ((type *)((char *)(ptr) - offsetof(type, member)))
#endif

#ifndef LHT_TIMEOUT_US
#define LHT_TIMEOUT_US 1000
#endif
/* The timeout's scheduling point; the replay first waits for *word to
 * change from v for up to LHT_TIMEOUT_US when no schedule drives it. */
static inline void __lht_timeout_point(int *word, int v) {
#ifdef LHT_REPLAY
  if (!__lht_sched_on()) {
    long us = LHT_TIMEOUT_US;
    while (us > 0 && __atomic_load_n(word, __ATOMIC_SEQ_CST) == v) {
      usleep(10);
      us -= 10;
    }
  }
#else
  (void)word;
  (void)v;
#endif
  lht_preempt();
}

#define __LHT_DONE_ALL 0x3fffffff
struct completion {
  int done;
  struct mutex lock;
};
#define COMPLETION_INITIALIZER(c) { 0, LHT_MUTEX_INITIALIZER }
#define DECLARE_COMPLETION(c) struct completion c = COMPLETION_INITIALIZER(c)
#define DECLARE_COMPLETION_ONSTACK(c) DECLARE_COMPLETION(c)
static inline void init_completion(struct completion *c) {
  mutex_init(&c->lock);
  lht_atomic_store(&c->done, 0);
}
static inline void reinit_completion(struct completion *c) { lht_atomic_store(&c->done, 0); }
static inline void complete(struct completion *c) {
  int d;
  mutex_lock(&c->lock);
  d = lht_atomic_load(&c->done);
  if (d != __LHT_DONE_ALL)
    lht_atomic_store(&c->done, d + 1);
  mutex_unlock(&c->lock);
}
static inline void complete_all(struct completion *c) {
  mutex_lock(&c->lock);
  lht_atomic_store(&c->done, __LHT_DONE_ALL);
  mutex_unlock(&c->lock);
}
static inline bool try_wait_for_completion(struct completion *c) {
  int d;
  bool ok;
  mutex_lock(&c->lock);
  d = lht_atomic_load(&c->done);
  ok = d > 0;
  if (ok && d != __LHT_DONE_ALL)
    lht_atomic_store(&c->done, d - 1);
  mutex_unlock(&c->lock);
  return ok;
}
static inline bool completion_done(struct completion *c) { return lht_atomic_load(&c->done) > 0; }
static inline void wait_for_completion(struct completion *c) {
  while (!try_wait_for_completion(c))
    lht_await(&c->done, 0);
}
static inline unsigned long wait_for_completion_timeout(struct completion *c, unsigned long t) {
  if (try_wait_for_completion(c))
    return t ? t : 1;
  __lht_timeout_point(&c->done, 0);
  return try_wait_for_completion(c) ? (t ? t : 1) : 0;
}
#define wait_for_completion_interruptible(c) (wait_for_completion((c)), 0)
#define wait_for_completion_killable(c) (wait_for_completion((c)), 0)
#define wait_for_completion_io(c) wait_for_completion((c))
#define wait_for_completion_interruptible_timeout(c, t) ((long)wait_for_completion_timeout((c), (t)))
#define wait_for_completion_killable_timeout(c, t) ((long)wait_for_completion_timeout((c), (t)))
#define wait_for_completion_io_timeout(c, t) wait_for_completion_timeout((c), (t))

typedef struct wait_queue_head {
  int gen;
} wait_queue_head_t;
#define DECLARE_WAIT_QUEUE_HEAD(name) wait_queue_head_t name = { 0 }
#define init_waitqueue_head(wq) lht_atomic_store(&(wq)->gen, 0)
static inline void wake_up(wait_queue_head_t *wq) { lht_atomic_store(&wq->gen, lht_atomic_load(&wq->gen) + 1); }
#define wake_up_all(wq) wake_up((wq))
#define wake_up_interruptible(wq) wake_up((wq))
#define wake_up_interruptible_all(wq) wake_up((wq))
#define wait_event(wq, cond)                    \
  do {                                          \
    for (;;) {                                  \
      int __lht_g = lht_atomic_load(&(wq).gen); \
      if (cond)                                 \
        break;                                  \
      lht_await(&(wq).gen, __lht_g);            \
    }                                           \
  } while (0)
#define wait_event_timeout(wq, cond, t)                                  \
  ({                                                                     \
    long __lht_r = (long)(t) ? (long)(t) : 1;                            \
    if (!(cond)) {                                                       \
      __lht_timeout_point(&(wq).gen, lht_atomic_load(&(wq).gen));        \
      if (!(cond))                                                       \
        __lht_r = 0;                                                     \
    }                                                                    \
    __lht_r;                                                             \
  })
#define wait_event_interruptible(wq, cond) ({ wait_event(wq, cond); 0; })
#define wait_event_killable(wq, cond) ({ wait_event(wq, cond); 0; })
#define wait_event_interruptible_timeout(wq, cond, t) wait_event_timeout(wq, cond, t)
#define wait_event_killable_timeout(wq, cond, t) wait_event_timeout(wq, cond, t)

struct list_head {
  struct list_head *next, *prev;
};
#define LIST_POISON1 ((void *)0x100)
#define LIST_POISON2 ((void *)0x122)
#define LIST_HEAD_INIT(name) { &(name), &(name) }
#define LIST_HEAD(name) struct list_head name = LIST_HEAD_INIT(name)
static inline void lht_list_corrupt(const char *what) {
#ifdef LHT_REPLAY
  fprintf(stderr, "list corruption: %s\n", what);
#endif
  (void)what;
  abort();
}
static inline void INIT_LIST_HEAD(struct list_head *l) {
  l->next = l;
  l->prev = l;
}
static inline void __list_add(struct list_head *n, struct list_head *prev, struct list_head *next) {
  if (next->prev != prev || prev->next != next)
    lht_list_corrupt("list_add: the neighbours do not point at each other");
  if (n == prev || n == next)
    lht_list_corrupt("list_add double add");
  next->prev = n;
  n->next = next;
  n->prev = prev;
  prev->next = n;
}
static inline void list_add(struct list_head *n, struct list_head *head) { __list_add(n, head, head->next); }
static inline void list_add_tail(struct list_head *n, struct list_head *head) { __list_add(n, head->prev, head); }
static inline void __list_del_entry(struct list_head *e) {
  if (e->next == LIST_POISON1 || e->prev == LIST_POISON2)
    lht_list_corrupt("list_del of an entry already deleted");
  if (e->prev->next != e || e->next->prev != e)
    lht_list_corrupt("list_del: the neighbours do not point at the entry");
  e->next->prev = e->prev;
  e->prev->next = e->next;
}
static inline void list_del(struct list_head *e) {
  __list_del_entry(e);
  e->next = (struct list_head *)LIST_POISON1;
  e->prev = (struct list_head *)LIST_POISON2;
}
static inline void list_del_init(struct list_head *e) {
  __list_del_entry(e);
  INIT_LIST_HEAD(e);
}
static inline void list_move(struct list_head *e, struct list_head *head) {
  __list_del_entry(e);
  list_add(e, head);
}
static inline void list_move_tail(struct list_head *e, struct list_head *head) {
  __list_del_entry(e);
  list_add_tail(e, head);
}
static inline int list_empty(const struct list_head *head) { return head->next == head; }
static inline int list_is_singular(const struct list_head *head) { return !list_empty(head) && head->next == head->prev; }
/* The next entry, checked: an entry list_del()ed meanwhile has no next. */
static inline struct list_head *__lht_list_next(struct list_head *pos) {
  struct list_head *n = pos->next;
  if (n == LIST_POISON1)
    lht_list_corrupt("walk resumed from an entry that was list_del()ed");
  return n;
}
#define list_entry(ptr, type, member) container_of(ptr, type, member)
#define list_first_entry(head, type, member) list_entry((head)->next, type, member)
#define list_last_entry(head, type, member) list_entry((head)->prev, type, member)
#define list_first_entry_or_null(head, type, member) (list_empty(head) ? NULL : list_first_entry(head, type, member))
#define list_next_entry(pos, member) list_entry(__lht_list_next(&(pos)->member), __typeof__(*(pos)), member)
#define list_entry_is_head(pos, head, member) (&(pos)->member == (head))
#define list_for_each(pos, head) for (pos = (head)->next; pos != (head); pos = __lht_list_next(pos))
#define list_for_each_safe(pos, n, head) \
  for (pos = (head)->next, n = __lht_list_next(pos); pos != (head); pos = n, n = __lht_list_next(pos))
#define list_for_each_entry(pos, head, member)                                         \
  for (pos = list_first_entry(head, __typeof__(*pos), member); !list_entry_is_head(pos, head, member); \
       pos = list_next_entry(pos, member))
#define list_for_each_entry_safe(pos, n, head, member)                                                     \
  for (pos = list_first_entry(head, __typeof__(*pos), member), n = list_next_entry(pos, member);           \
       !list_entry_is_head(pos, head, member); pos = n, n = list_next_entry(n, member))
/* Backwards (#504), checked as forwards: an entry list_del()ed meanwhile
 * has no prev. */
static inline struct list_head *__lht_list_prev(struct list_head *pos) {
  struct list_head *p = pos->prev;
  if (p == LIST_POISON2)
    lht_list_corrupt("walk resumed from an entry that was list_del()ed");
  return p;
}
#define list_prev_entry(pos, member) list_entry(__lht_list_prev(&(pos)->member), __typeof__(*(pos)), member)
#define list_last_entry_or_null(head, type, member) (list_empty(head) ? NULL : list_last_entry(head, type, member))
#define list_is_first(e, head) ((e)->prev == (head))
#define list_is_last(e, head) ((e)->next == (head))
#define list_for_each_prev(pos, head) for (pos = (head)->prev; pos != (head); pos = __lht_list_prev(pos))
#define list_for_each_prev_safe(pos, n, head) \
  for (pos = (head)->prev, n = __lht_list_prev(pos); pos != (head); pos = n, n = __lht_list_prev(pos))
#define list_for_each_entry_reverse(pos, head, member)                                \
  for (pos = list_last_entry(head, __typeof__(*pos), member); !list_entry_is_head(pos, head, member); \
       pos = list_prev_entry(pos, member))
#define list_for_each_entry_safe_reverse(pos, n, head, member)                                            \
  for (pos = list_last_entry(head, __typeof__(*pos), member), n = list_prev_entry(pos, member);           \
       !list_entry_is_head(pos, head, member); pos = n, n = list_prev_entry(n, member))
#define list_for_each_entry_continue(pos, head, member) \
  for (pos = list_next_entry(pos, member); !list_entry_is_head(pos, head, member); pos = list_next_entry(pos, member))
#define list_for_each_entry_continue_reverse(pos, head, member) \
  for (pos = list_prev_entry(pos, member); !list_entry_is_head(pos, head, member); pos = list_prev_entry(pos, member))
#define list_for_each_entry_from(pos, head, member) \
  for (; !list_entry_is_head(pos, head, member); pos = list_next_entry(pos, member))
#define list_for_each_entry_from_reverse(pos, head, member) \
  for (; !list_entry_is_head(pos, head, member); pos = list_prev_entry(pos, member))
#define list_for_each_entry_safe_from(pos, n, head, member) \
  for (n = list_next_entry(pos, member); !list_entry_is_head(pos, head, member); pos = n, n = list_next_entry(n, member))
#define list_prepare_entry(pos, head, member) ((pos) ? (pos) : list_entry(head, __typeof__(*pos), member))
static inline size_t list_count_nodes(struct list_head *head) {
  struct list_head *pos;
  size_t n = 0;
  list_for_each(pos, head)
    n++;
  return n;
}

#ifndef LHT_XA_SIZE
#define LHT_XA_SIZE 8
#endif
struct xarray {
  spinlock_t xa_lock;
  unsigned long idx[LHT_XA_SIZE];
  void *ent[LHT_XA_SIZE];
};
#define DEFINE_XARRAY(name) struct xarray name
#define xa_lock(xa) spin_lock(&(xa)->xa_lock)
#define xa_unlock(xa) spin_unlock(&(xa)->xa_lock)
#define xa_lock_irq(xa) spin_lock(&(xa)->xa_lock)
#define xa_unlock_irq(xa) spin_unlock(&(xa)->xa_lock)
#define xa_lock_bh(xa) spin_lock(&(xa)->xa_lock)
#define xa_unlock_bh(xa) spin_unlock(&(xa)->xa_lock)
#define xa_lock_irqsave(xa, flags) ((void)(flags), spin_lock(&(xa)->xa_lock))
#define xa_unlock_irqrestore(xa, flags) ((void)(flags), spin_unlock(&(xa)->xa_lock))
#define xa_err(entry) 0
#define xa_is_err(entry) 0
static inline void xa_init(struct xarray *xa) {
  int i;
  spin_lock_init(&xa->xa_lock);
  for (i = 0; i < LHT_XA_SIZE; i++) {
    lht_atomic_store(&xa->idx[i], 0);
    lht_atomic_store(&xa->ent[i], 0);
  }
}
#define xa_init_flags(xa, flags) ((void)(flags), xa_init((xa)))
#define xa_destroy(xa) ((void)(xa))
/* The lookup, then a scheduling point (as rcu_dereference()): another
 * CPU can erase the entry between the lookup and the caller's use. */
static inline void *__lht_xa_find(struct xarray *xa, unsigned long index) {
  int i;
  for (i = 0; i < LHT_XA_SIZE; i++) {
    void *e = (void *)lht_atomic_load(&xa->ent[i]);
    if (e && lht_atomic_load(&xa->idx[i]) == index)
      return e;
  }
  return NULL;
}
static inline void *xa_load(struct xarray *xa, unsigned long index) {
  void *e = __lht_xa_find(xa, index);
  lht_preempt();
  return e;
}
/* With xa_lock held: entry for index (NULL erases); the old entry. */
static inline void *__xa_store(struct xarray *xa, unsigned long index, void *entry, int gfp) {
  int i, free_slot = -1;
  (void)gfp;
  for (i = 0; i < LHT_XA_SIZE; i++) {
    void *e = (void *)lht_atomic_load(&xa->ent[i]);
    if (e && lht_atomic_load(&xa->idx[i]) == index) {
      lht_atomic_store(&xa->ent[i], entry);
      return e;
    }
    if (!e && free_slot < 0)
      free_slot = i;
  }
  if (entry && free_slot >= 0) {
    lht_atomic_store(&xa->idx[free_slot], index);
    lht_atomic_store(&xa->ent[free_slot], entry);
  }
  return NULL;
}
static inline void *__xa_erase(struct xarray *xa, unsigned long index) { return __xa_store(xa, index, NULL, 0); }
static inline void *__xa_cmpxchg(struct xarray *xa, unsigned long index, void *old, void *entry, int gfp) {
  void *cur = __lht_xa_find(xa, index);
  if (cur == old)
    __xa_store(xa, index, entry, gfp);
  return cur;
}
static inline void *xa_store(struct xarray *xa, unsigned long index, void *entry, int gfp) {
  void *old;
  xa_lock(xa);
  old = __xa_store(xa, index, entry, gfp);
  xa_unlock(xa);
  return old;
}
static inline void *xa_erase(struct xarray *xa, unsigned long index) { return xa_store(xa, index, NULL, 0); }
static inline void *xa_cmpxchg(struct xarray *xa, unsigned long index, void *old, void *entry, int gfp) {
  void *cur;
  xa_lock(xa);
  cur = __xa_cmpxchg(xa, index, old, entry, gfp);
  xa_unlock(xa);
  return cur;
}
static inline int xa_insert(struct xarray *xa, unsigned long index, void *entry, int gfp) {
  int r = 0;
  xa_lock(xa);
  if (__lht_xa_find(xa, index))
    r = -16; /* -EBUSY */
  else
    __xa_store(xa, index, entry, gfp);
  xa_unlock(xa);
  return r;
}
static inline bool xa_empty(struct xarray *xa) {
  int i;
  for (i = 0; i < LHT_XA_SIZE; i++)
    if (lht_atomic_load(&xa->ent[i]))
      return false;
  return true;
}

#endif /* LEANHUNTER_LHT_KERNEL_H */
