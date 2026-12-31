/* leanhunter's concurrency shim for C.
 *
 * A C program includes this header for the concurrency leanhunter reasons
 * about: thread creation and join, mutexes, and sequentially consistent
 * atomic loads and stores. The source is compiled twice:
 *
 *   - the model build (no LHT_REPLAY) sees calls into a small ABI that
 *     leanhunter's LLVM frontend lowers to thread spawn, mutex lock/unlock and
 *     atomic operations, and a concurrent Lean machine searches schedules;
 *   - the replay build (-DLHT_REPLAY) forwards the same calls to pthreads
 *     and the atomic builtins, so ThreadSanitizer judges the real program.
 *
 * The atomics take plain int or long objects: their atomicity is the call's
 * (the replay uses __atomic builtins, the model an atomic access). An
 * _Atomic type works too in the replay but is not needed. A fence forwards
 * to the replay only: the model does not order accesses through it, so an
 * ordering that a fence alone provides can be reported as a race.
 *
 * lht_preempt() is a scheduling point and nothing else (#436): any thread
 * may run next, and it orders no access. A model puts one where the
 * kernel can be preempted between two steps that no lock separates (after
 * an unlock, between an unlocked load and its use); a dummy lock and
 * unlock there would also order the two sides.
 *
 * lht_await(p, v) waits while the int at p equals v (#487): the one
 * blocking primitive besides a lock and a join, under lht_kernel.h's
 * completions and wait queues. The model reads the word without making an
 * access, so a waiter that sees it change still needs a lock (or an
 * atomic) to be ordered after the writer; a wait that nothing can end is
 * a deadlock.
 *
 * lht_self() is the running thread's number (#398), a scheduling point
 * like the other thread operations: what lht_kernel.h's one-CPU mode
 * (LHT_UP) keys its interrupt- and preemption-disabled sections on, so
 * that they nest. Nothing but equality between two numbers means
 * anything.
 *
 * lht_serial_result(x) names a value for the linearizability oracle
 * (#472): what a thread's entry point returns or observes, and in main,
 * after the joins, the state it reads. The search runs the threads one at
 * a time in every order and fails a concurrent schedule whose values
 * match none of those orders'. In the replay it records the values, and
 * on a schedule run with LHT_SERIAL (the serial outcomes, separated by
 * " | ") it aborts at exit when the outcome is not one of them.
 *
 * A thread handle is the address of a lht_thread_t variable, so that the
 * model can identify the thread a join waits for; a create into the same
 * variable twice would reuse that identity.
 */
#ifndef LEANHUNTER_LHT_H
#define LEANHUNTER_LHT_H

#include <stdint.h>

#ifdef LHT_REPLAY

#include <pthread.h>
#include <sched.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>
#include <unistd.h>

typedef pthread_t lht_thread_t;
typedef pthread_mutex_t lht_mutex_t;

/* Following a schedule (#427). With LHT_SCHEDULE set to the model's
 * schedule, the thread numbers of its steps ("0 0 1 2 1 ..."; main is 0,
 * the others are numbered in creation order), each thread runs only on
 * its turns: a step starts at a thread operation (thread start, create,
 * join, lock, unlock, lht_preempt) and runs to the next one, as a step of the model
 * does, so the real program takes the model's interleaving. Once the
 * schedule is used up, or without LHT_SCHEDULE, threads run freely. One
 * translation unit holds the scheduler (its state is per unit). Under
 * ThreadSanitizer the hand-off is hidden (below), so a race on the
 * schedule is reported.
 *
 * A schedule the program cannot follow (another build's, or one that
 * diverged) stops the run instead of hanging it (#440): while the schedule
 * lasts only the thread with the turn runs, so if it waits for a lock that
 * is held, or joins a thread that has not finished, no other thread can
 * ever take the turn. The run prints why on stderr and exits with
 * LHT_SCHEDULE_STUCK; so does a turn that reaches no thread operation in
 * LHT_SCHEDULE_GRACE seconds (default 10), blocked somewhere else.
 *
 * Once the schedule is used up, a run that was given one still watches
 * its threads' waits (#498): a lock, join or await polls, and when every
 * thread that has not returned (main among them) waits in one and none
 * ends for 200 ms, the run prints "LHT_DEADLOCK: ..." with what each
 * waits for and exits with LHT_DEADLOCK_EXIT. The model's deadlock
 * schedules end where every thread is blocked, so their replay stops
 * there instead of hanging. A wait outside the shim (a sleep, a spin) is
 * not one of them, and such a run still hangs. */
#define LHT_SCHEDULE_STUCK 86
#define LHT_DEADLOCK_EXIT 87
#define __LHT_MAX_THREADS 1024
struct __lht_sched {
  pthread_mutex_t mu;
  pthread_cond_t cv;
  int order[4096];
  int n, step, next_id, on, grace;
  pthread_t tid[__LHT_MAX_THREADS];
  char done[__LHT_MAX_THREADS];
  /* After the schedule (#498): what each thread waits for (0: running),
   * and a count of the waits that ended, for the deadlock check. */
  char waits[__LHT_MAX_THREADS];
  int waitarg[__LHT_MAX_THREADS];
  unsigned long progress;
};
static struct __lht_sched __lht_s = { PTHREAD_MUTEX_INITIALIZER, PTHREAD_COND_INITIALIZER, { 0 }, 0, 0, 1, -1, 10, { 0 }, { 0 }, { 0 }, { 0 }, 0 };
static __thread int __lht_me;

static inline int __lht_sched_on(void) {
  if (__lht_s.on < 0) {
    const char *e = getenv("LHT_SCHEDULE");
    char *end;
    __lht_s.on = 0;
    while (e && *e && __lht_s.n < 4096) {
      long v = strtol(e, &end, 10);
      if (end == e)
        break;
      __lht_s.order[__lht_s.n++] = (int)v;
      e = end;
    }
    __lht_s.on = __lht_s.n > 0;
    e = getenv("LHT_SCHEDULE_GRACE");
    if (e && atoi(e) > 0)
      __lht_s.grace = atoi(e);
  }
  return __lht_s.on;
}

/* Under ThreadSanitizer the turn hand-off must not order the program's
 * accesses (#434): its mutex and condition variable would make every step
 * happen before the next, so a race the model found on this schedule could
 * never be reported. TSan's annotations keep the real synchronisation and
 * drop the happens-before edges it would derive from it. */
#if defined(__has_feature)
#if __has_feature(thread_sanitizer)
#define __LHT_TSAN 1
#endif
#endif
#if !defined(__LHT_TSAN) && defined(__SANITIZE_THREAD__)
#define __LHT_TSAN 1
#endif
#ifdef __LHT_TSAN
void AnnotateIgnoreSyncBegin(const char *file, int line);
void AnnotateIgnoreSyncEnd(const char *file, int line);
void AnnotateIgnoreReadsBegin(const char *file, int line);
void AnnotateIgnoreReadsEnd(const char *file, int line);
void AnnotateIgnoreWritesBegin(const char *file, int line);
void AnnotateIgnoreWritesEnd(const char *file, int line);
/* The scheduler's own state is then unordered too: hide its accesses. */
#define __LHT_SYNC_HIDDEN_BEGIN() \
  (AnnotateIgnoreSyncBegin(__FILE__, __LINE__), AnnotateIgnoreReadsBegin(__FILE__, __LINE__), \
   AnnotateIgnoreWritesBegin(__FILE__, __LINE__))
#define __LHT_SYNC_HIDDEN_END() \
  (AnnotateIgnoreWritesEnd(__FILE__, __LINE__), AnnotateIgnoreReadsEnd(__FILE__, __LINE__), \
   AnnotateIgnoreSyncEnd(__FILE__, __LINE__))
#else
#define __LHT_SYNC_HIDDEN_BEGIN() ((void)0)
#define __LHT_SYNC_HIDDEN_END() ((void)0)
#endif

/* The schedule cannot go on: say why, as the thread that has the turn,
 * and stop the run. Called with __lht_s.mu held. */
static inline void __lht_stuck_locked(int who, const char *why, int arg) {
  fprintf(stderr, "LHT_SCHEDULE: step %d: thread %d ", __lht_s.step, who);
  fprintf(stderr, why, arg);
  fprintf(stderr, "; the schedule does not apply to this program\n");
  fflush(stderr);
  __LHT_SYNC_HIDDEN_END(); /* TSan checks the ignores at exit */
  _exit(LHT_SCHEDULE_STUCK);
}

/* Wait for this thread's next turn. */
static inline void __lht_turn(void) {
  int seen;
  struct timespec idle;
  __LHT_SYNC_HIDDEN_BEGIN();
  pthread_mutex_lock(&__lht_s.mu);
  seen = __lht_s.step;
  clock_gettime(CLOCK_MONOTONIC, &idle);
  while (__lht_s.step < __lht_s.n && __lht_s.order[__lht_s.step] != __lht_me) {
    struct timespec now, until;
    int next = __lht_s.order[__lht_s.step];
    /* Only a running thread creates one or takes a turn: a turn for a
     * thread that does not exist (yet) or has returned is never taken. */
    if (next < 0 || next >= __lht_s.next_id)
      __lht_stuck_locked(next, "has the turn but was not created", 0);
    if (next > 0 && next < __LHT_MAX_THREADS && __lht_s.done[next])
      __lht_stuck_locked(next, "has the turn but has returned", 0);
    clock_gettime(CLOCK_REALTIME, &until);
    until.tv_sec += 1;
    pthread_cond_timedwait(&__lht_s.cv, &__lht_s.mu, &until);
    clock_gettime(CLOCK_MONOTONIC, &now);
    if (__lht_s.step != seen) {
      seen = __lht_s.step;
      idle = now;
    } else if (__lht_s.step < __lht_s.n && now.tv_sec - idle.tv_sec >= __lht_s.grace) {
      __lht_stuck_locked(__lht_s.order[__lht_s.step], "reached no thread operation in %d s", __lht_s.grace);
    }
  }
  pthread_mutex_unlock(&__lht_s.mu);
  __LHT_SYNC_HIDDEN_END();
}

/* End this thread's step; a thread that returns is done. */
static inline void __lht_step_end_as(int finished) {
  __LHT_SYNC_HIDDEN_BEGIN();
  pthread_mutex_lock(&__lht_s.mu);
  if (finished && __lht_me > 0 && __lht_me < __LHT_MAX_THREADS)
    __lht_s.done[__lht_me] = 1;
  if (__lht_s.step < __lht_s.n)
    __lht_s.step++;
  pthread_cond_broadcast(&__lht_s.cv);
  pthread_mutex_unlock(&__lht_s.mu);
  __LHT_SYNC_HIDDEN_END();
}
static inline void __lht_step_end(void) { __lht_step_end_as(0); }

/* With the turn held and the schedule not used up, a wait that the
 * running thread cannot satisfy by itself never ends: stop the run.
 * blocked: 1 for a lock that is held, 2 for a join of thread arg, 3 for
 * an await whose word has not changed. */
static inline void __lht_check_wait(int blocked, int arg) {
  __LHT_SYNC_HIDDEN_BEGIN();
  pthread_mutex_lock(&__lht_s.mu);
  if (__lht_s.step < __lht_s.n) {
    if (blocked == 1)
      __lht_stuck_locked(__lht_me, "waits for a lock that is held", 0);
    if (blocked == 2 && !__lht_s.done[arg])
      __lht_stuck_locked(__lht_me, "joins thread %d, which has not finished", arg);
    if (blocked == 3)
      __lht_stuck_locked(__lht_me, "waits for a word no thread has changed", 0);
  }
  pthread_mutex_unlock(&__lht_s.mu);
  __LHT_SYNC_HIDDEN_END();
}

/* After the schedule, wait polling `ready` (#498): kind 1 a lock, 2 a
 * join of thread arg, 3 an await. When every thread that has not returned
 * waits here and no wait ends for 200 ms, the program is deadlocked. */
static inline const char *__lht_wait_name(int kind) {
  return kind == 1 ? "waits for a lock" : kind == 2 ? "joins thread" : "waits for a word to change";
}
static inline void __lht_deadlock_locked(void) {
  int i;
  fprintf(stderr, "LHT_DEADLOCK: every thread is blocked after the schedule:");
  for (i = 0; i < __lht_s.next_id && i < __LHT_MAX_THREADS; i++) {
    if (__lht_s.done[i] || !__lht_s.waits[i])
      continue;
    fprintf(stderr, " thread %d %s", i, __lht_wait_name(__lht_s.waits[i]));
    if (__lht_s.waits[i] == 2)
      fprintf(stderr, " %d", __lht_s.waitarg[i]);
    fprintf(stderr, ";");
  }
  fprintf(stderr, "\n");
  fflush(stderr);
  __LHT_SYNC_HIDDEN_END();
  _exit(LHT_DEADLOCK_EXIT);
}
static inline int __lht_all_waiting_locked(void) {
  int i;
  for (i = 0; i < __lht_s.next_id && i < __LHT_MAX_THREADS; i++)
    if (!__lht_s.done[i] && !__lht_s.waits[i])
      return 0;
  return 1;
}
static inline void __lht_wait_poll(int kind, int arg, int (*ready)(void *, int), void *obj, int v) {
  unsigned long seen;
  int calm = 0;
  struct timespec nap = { 0, 1000000 };
  if (__lht_me >= __LHT_MAX_THREADS) {
    while (!ready(obj, v))
      sched_yield();
    return;
  }
  __LHT_SYNC_HIDDEN_BEGIN();
  pthread_mutex_lock(&__lht_s.mu);
  __lht_s.waits[__lht_me] = (char)kind;
  __lht_s.waitarg[__lht_me] = arg;
  seen = __lht_s.progress;
  pthread_mutex_unlock(&__lht_s.mu);
  __LHT_SYNC_HIDDEN_END();
  for (;;) {
    if (ready(obj, v))
      break;
    __LHT_SYNC_HIDDEN_BEGIN();
    pthread_mutex_lock(&__lht_s.mu);
    if (__lht_s.progress == seen && __lht_all_waiting_locked()) {
      if (++calm >= 200)
        __lht_deadlock_locked();
    } else {
      calm = 0;
      seen = __lht_s.progress;
    }
    pthread_mutex_unlock(&__lht_s.mu);
    __LHT_SYNC_HIDDEN_END();
    nanosleep(&nap, NULL);
  }
  __LHT_SYNC_HIDDEN_BEGIN();
  pthread_mutex_lock(&__lht_s.mu);
  __lht_s.waits[__lht_me] = 0;
  __lht_s.progress++;
  pthread_mutex_unlock(&__lht_s.mu);
  __LHT_SYNC_HIDDEN_END();
}
static inline int __lht_ready_lock(void *m, int v) {
  (void)v;
  return pthread_mutex_trylock((pthread_mutex_t *)m) == 0;
}
static inline int __lht_ready_join(void *unused, int id) {
  int d;
  (void)unused;
  __LHT_SYNC_HIDDEN_BEGIN();
  pthread_mutex_lock(&__lht_s.mu);
  d = __lht_s.done[id];
  pthread_mutex_unlock(&__lht_s.mu);
  __LHT_SYNC_HIDDEN_END();
  return d;
}
static inline int __lht_ready_await(void *p, int v) { return __atomic_load_n((int *)p, __ATOMIC_SEQ_CST) != v; }

/* The schedule's number of a thread, 0 if it has none. */
static inline int __lht_id_of(pthread_t t) {
  int id = 0, i;
  __LHT_SYNC_HIDDEN_BEGIN();
  pthread_mutex_lock(&__lht_s.mu);
  for (i = 1; i < __lht_s.next_id && i < __LHT_MAX_THREADS; i++)
    if (pthread_equal(__lht_s.tid[i], t))
      id = i;
  pthread_mutex_unlock(&__lht_s.mu);
  __LHT_SYNC_HIDDEN_END();
  return id;
}

/* A thread operation: the end of one step and the start of the next. */
static inline void __lht_op(void) {
  if (__lht_sched_on()) {
    __lht_step_end();
    __lht_turn();
  }
}

struct __lht_start {
  void *(*fn)(void *);
  void *arg;
  int id;
};

static inline void *__lht_thread_main(void *p) {
  struct __lht_start st = *(struct __lht_start *)p;
  void *r;
  free(p);
  __lht_me = st.id;
  __lht_turn();
  r = st.fn(st.arg);
  __lht_step_end_as(1);
  return r;
}

static inline void __lht_thread_create(lht_thread_t *t, void *(*fn)(void *), void *arg) {
  struct __lht_start *st;
  int id;
  __lht_op();
  if (!__lht_sched_on()) {
    pthread_create(t, NULL, fn, arg);
    return;
  }
  st = (struct __lht_start *)malloc(sizeof *st);
  st->fn = fn;
  st->arg = arg;
  __LHT_SYNC_HIDDEN_BEGIN();
  pthread_mutex_lock(&__lht_s.mu);
  st->id = id = __lht_s.next_id++;
  pthread_mutex_unlock(&__lht_s.mu);
  __LHT_SYNC_HIDDEN_END();
  pthread_create(t, NULL, __lht_thread_main, st); /* the thread frees st */
  if (id < __LHT_MAX_THREADS) {
    __LHT_SYNC_HIDDEN_BEGIN();
    pthread_mutex_lock(&__lht_s.mu);
    __lht_s.tid[id] = *t;
    pthread_mutex_unlock(&__lht_s.mu);
    __LHT_SYNC_HIDDEN_END();
  }
}
/* A lock, unlock or join on freed memory is a use after free (#463), but
 * libc's own accesses to the object are not instrumented: under ASan, the
 * shim reads a byte of it first, so the report names the operation. */
#if defined(__has_feature)
#if __has_feature(address_sanitizer)
#define __LHT_ASAN 1
#endif
#endif
#if defined(__SANITIZE_ADDRESS__) || defined(__LHT_ASAN)
#define __LHT_TOUCH(p) ((void)*(volatile const unsigned char *)(p))
#else
#define __LHT_TOUCH(p) ((void)0)
#endif
static inline void __lht_thread_join(lht_thread_t *t) {
  int id;
  __lht_op();
  __LHT_TOUCH(t);
  if (__lht_sched_on() && (id = __lht_id_of(*t)) > 0) {
    __lht_check_wait(2, id);
    if (id < __LHT_MAX_THREADS)
      __lht_wait_poll(2, id, __lht_ready_join, NULL, id);
  }
  pthread_join(*t, NULL);
}
static inline void __lht_mutex_init(lht_mutex_t *m) { pthread_mutex_init(m, NULL); }
static inline void __lht_mutex_lock(lht_mutex_t *m) {
  __lht_op();
  __LHT_TOUCH(m);
  if (__lht_sched_on()) {
    if (pthread_mutex_trylock(m) == 0)
      return;
    __lht_check_wait(1, 0);
    __lht_wait_poll(1, 0, __lht_ready_lock, m, 0);
    return;
  }
  pthread_mutex_lock(m);
}
static inline void __lht_mutex_unlock(lht_mutex_t *m) {
  __lht_op();
  __LHT_TOUCH(m);
  pthread_mutex_unlock(m);
}
static inline void __lht_fence(void) { __atomic_thread_fence(__ATOMIC_SEQ_CST); }
static inline void __lht_yield(void) {
  __lht_op();
  if (!__lht_sched_on())
    sched_yield();
}
/* lht_await(p, v) (#487): wait while the int at p equals v. The word is
 * read atomically; the wait orders nothing by itself (the shim's
 * completions and wait queues take their lock after it). On a schedule,
 * a thread whose turn comes while the word still holds v cannot go on. */
static inline void __lht_await(int *p, int v) {
  __lht_op();
  __LHT_TOUCH(p);
  if (__lht_sched_on()) {
    if (__atomic_load_n(p, __ATOMIC_SEQ_CST) != v)
      return;
    __lht_check_wait(3, 0);
    __lht_wait_poll(3, 0, __lht_ready_await, p, v);
    return;
  }
  while (__atomic_load_n(p, __ATOMIC_SEQ_CST) == v)
    sched_yield();
}

/* lht_self() (#398): the thread's number, the schedule's when one drives
 * the run (main is 0), else one handed out on first use. A thread
 * operation, as in the model. */
static inline int __lht_self(void) {
  static int next;
  static __thread int mine;
  __lht_op();
  if (__lht_sched_on())
    return __lht_me;
  if (!mine)
    mine = __atomic_add_fetch(&next, 1, __ATOMIC_SEQ_CST);
  return mine;
}

/* The linearizability marker (#472): values by thread, checked at exit
 * against LHT_SERIAL on a schedule run. Its lock is hidden from TSan, so
 * marking a value orders nothing. */
#define __LHT_SERIAL_MAX 4096
static struct {
  pthread_mutex_t mu;
  int n, hooked;
  int who[__LHT_SERIAL_MAX];
  long long v[__LHT_SERIAL_MAX];
} __lht_ser = { PTHREAD_MUTEX_INITIALIZER, 0, 0, { 0 }, { 0 } };
static inline void __lht_serial_check(void) {
  const char *want = getenv("LHT_SERIAL");
  static char out[65536];
  size_t len = 0;
  int t, i, top = -1, first = 1;
  if (!want || !*want || !__lht_sched_on())
    return;
  for (i = 0; i < __lht_ser.n; i++)
    if (__lht_ser.who[i] > top)
      top = __lht_ser.who[i];
  out[0] = 0;
  /* The model's format: "t0=[i64 3]; t1=[i64 1, i64 2]". */
  for (t = 0; t <= top; t++) {
    int any = 0;
    for (i = 0; i < __lht_ser.n && len + 64 < sizeof out; i++) {
      if (__lht_ser.who[i] != t)
        continue;
      if (!any)
        len += (size_t)snprintf(out + len, sizeof out - len, "%st%d=[", first ? "" : "; ", t);
      len += (size_t)snprintf(out + len, sizeof out - len, "%si64 %lld", any ? ", " : "", __lht_ser.v[i]);
      any = 1;
    }
    if (any) {
      len += (size_t)snprintf(out + len, sizeof out - len, "]");
      first = 0;
    }
  }
  {
    size_t ol = strlen(out);
    const char *p = want;
    while (*p) {
      const char *e = strstr(p, " | ");
      size_t pl = e ? (size_t)(e - p) : strlen(p);
      if (pl == ol && strncmp(p, out, ol) == 0)
        return;
      if (!e)
        break;
      p = e + 3;
    }
  }
  fprintf(stderr, "LHT_SERIAL: outcome %s matches no serial order\n", out);
  fflush(stderr);
  abort();
}
static inline void __lht_serial(long long v) {
  __LHT_SYNC_HIDDEN_BEGIN();
  pthread_mutex_lock(&__lht_ser.mu);
  if (!__lht_ser.hooked) {
    __lht_ser.hooked = 1;
    atexit(__lht_serial_check);
  }
  if (__lht_ser.n < __LHT_SERIAL_MAX) {
    __lht_ser.who[__lht_ser.n] = __lht_me;
    __lht_ser.v[__lht_ser.n++] = v;
  }
  pthread_mutex_unlock(&__lht_ser.mu);
  __LHT_SYNC_HIDDEN_END();
}

#else /* the model build: markers the frontend lowers */

typedef unsigned long lht_thread_t;
typedef struct { unsigned char private_[40]; } lht_mutex_t;

void __lht_thread_create(lht_thread_t *t, void *(*fn)(void *), void *arg);
void __lht_thread_join(lht_thread_t *t);
void __lht_mutex_init(lht_mutex_t *m);
void __lht_mutex_lock(lht_mutex_t *m);
void __lht_mutex_unlock(lht_mutex_t *m);
void __lht_fence(void);
void __lht_yield(void);
void __lht_await(int *p, int v);
int __lht_self(void);
void __lht_serial(long long v);
int32_t __lht_atomic_load4(const void *p);
int64_t __lht_atomic_load8(const void *p);
void __lht_atomic_store4(void *p, int32_t v);
void __lht_atomic_store8(void *p, int64_t v);

#endif

#define lht_thread_create(t, fn, arg) __lht_thread_create((t), (fn), (arg))
#define lht_thread_join(t) __lht_thread_join((t))
#define lht_mutex_init(m) __lht_mutex_init((m))
#define lht_mutex_lock(m) __lht_mutex_lock((m))
/* LHT_PREEMPT_UNLOCK (#502; `leanhunter llvm -conc-preempt unlock`): a
 * scheduling point right after every unlock, in the model and in the
 * replay alike. A step runs from one thread operation to the next, so
 * without it the accesses after an unlock are in the unlock's step, and
 * no other thread runs between the unlock and them: a fix that drops a
 * lock and then uses what it guarded can pass. lht_preempt() after the
 * unlock is the same point by hand. */
#ifdef LHT_PREEMPT_UNLOCK
#define lht_mutex_unlock(m) (__lht_mutex_unlock((m)), __lht_yield())
#else
#define lht_mutex_unlock(m) __lht_mutex_unlock((m))
#endif
#define lht_fence() __lht_fence()
#define lht_preempt() __lht_yield()
#define lht_await(p, v) __lht_await((p), (v))
#define lht_self() __lht_self()
#define lht_serial_result(x) __lht_serial((long long)(x))

#ifdef LHT_REPLAY

#define __lht_atomic_load_raw(p) __atomic_load_n((p), __ATOMIC_SEQ_CST)
#define __lht_atomic_store_raw(p, v) __atomic_store_n((p), (v), __ATOMIC_SEQ_CST)

#else

/* The access width is part of the modelled ABI: int and unsigned use the
 * 4-byte call, long, unsigned long and pointers the 8-byte one. */
#define __lht_atomic_load_raw(p)                                             \
  _Generic((p),                                                              \
      int *: __lht_atomic_load4, unsigned *: __lht_atomic_load4,             \
      long *: __lht_atomic_load8, unsigned long *: __lht_atomic_load8,       \
      long long *: __lht_atomic_load8,                                       \
      unsigned long long *: __lht_atomic_load8,                              \
      default: __lht_atomic_load8)((const void *)(p))
#define __lht_atomic_store_raw(p, v)                                         \
  _Generic((p),                                                              \
      int *: __lht_atomic_store4, unsigned *: __lht_atomic_store4,           \
      long *: __lht_atomic_store8, unsigned long *: __lht_atomic_store8,     \
      long long *: __lht_atomic_store8,                                      \
      unsigned long long *: __lht_atomic_store8,                             \
      default: __lht_atomic_store8)((void *)(p), (int64_t)(v))

#endif

/* A scheduling point before every lht_atomic_load/lht_atomic_store (and
 * so before lht_kernel.h's atomic_t operations and smp_load_acquire/
 * smp_store_release), in the model and in the replay alike (#509).
 * Atomic accesses never race, so without the point two of them in one
 * step are neither interleaved nor reported: a store after a thread
 * create would always come before the new thread runs. C11 atomics
 * (atomic_load, _Atomic) get no point: the replay has no hook to put one
 * there. Define LHT_ATOMIC_NO_PREEMPT for the old behaviour (an atomic
 * access inside the step; fewer states). */
#ifdef LHT_ATOMIC_NO_PREEMPT
#define __lht_atomic_point() ((void)0)
#else
#define __lht_atomic_point() __lht_yield()
#endif
#define lht_atomic_load(p) (__lht_atomic_point(), __lht_atomic_load_raw(p))
#define lht_atomic_store(p, v) (__lht_atomic_point(), __lht_atomic_store_raw((p), (v)))

#endif /* LEANHUNTER_LHT_H */
