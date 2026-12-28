/* countersign's concurrency shim for C.
 *
 * A C program includes this header for the concurrency countersign reasons
 * about: thread creation and join, mutexes, and sequentially consistent
 * atomic loads and stores. The source is compiled twice:
 *
 *   - the model build (no CSN_REPLAY) sees calls into a small ABI that
 *     countersign's LLVM frontend lowers to thread spawn, mutex lock/unlock and
 *     atomic operations, and a concurrent Lean machine searches schedules;
 *   - the replay build (-DCSN_REPLAY) forwards the same calls to pthreads
 *     and the atomic builtins, so ThreadSanitizer judges the real program.
 *
 * The atomics take plain int or long objects: their atomicity is the call's
 * (the replay uses __atomic builtins, the model an atomic access). An
 * _Atomic type works too in the replay but is not needed. A fence forwards
 * to the replay only: the model does not order accesses through it, so an
 * ordering that a fence alone provides can be reported as a race.
 *
 * csn_preempt() is a scheduling point and nothing else (#436): any thread
 * may run next, and it orders no access. A model puts one where the
 * kernel can be preempted between two steps that no lock separates (after
 * an unlock, between an unlocked load and its use); a dummy lock and
 * unlock there would also order the two sides.
 *
 * csn_serial_result(x) names a value for the linearizability oracle
 * (#472): what a thread's entry point returns or observes, and in main,
 * after the joins, the state it reads. The search runs the threads one at
 * a time in every order and fails a concurrent schedule whose values
 * match none of those orders'. In the replay it records the values, and
 * on a schedule run with CSN_SERIAL (the serial outcomes, separated by
 * " | ") it aborts at exit when the outcome is not one of them.
 *
 * A thread handle is the address of a csn_thread_t variable, so that the
 * model can identify the thread a join waits for; a create into the same
 * variable twice would reuse that identity.
 */
#ifndef COUNTERSIGN_CSN_H
#define COUNTERSIGN_CSN_H

#include <stdint.h>

#ifdef CSN_REPLAY

#include <pthread.h>
#include <sched.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>
#include <unistd.h>

typedef pthread_t csn_thread_t;
typedef pthread_mutex_t csn_mutex_t;

/* Following a schedule (#427). With CSN_SCHEDULE set to the model's
 * schedule, the thread numbers of its steps ("0 0 1 2 1 ..."; main is 0,
 * the others are numbered in creation order), each thread runs only on
 * its turns: a step starts at a thread operation (thread start, create,
 * join, lock, unlock, csn_preempt) and runs to the next one, as a step of the model
 * does, so the real program takes the model's interleaving. Once the
 * schedule is used up, or without CSN_SCHEDULE, threads run freely. One
 * translation unit holds the scheduler (its state is per unit). Under
 * ThreadSanitizer the hand-off is hidden (below), so a race on the
 * schedule is reported.
 *
 * A schedule the program cannot follow (another build's, or one that
 * diverged) stops the run instead of hanging it (#440): while the schedule
 * lasts only the thread with the turn runs, so if it waits for a lock that
 * is held, or joins a thread that has not finished, no other thread can
 * ever take the turn. The run prints why on stderr and exits with
 * CSN_SCHEDULE_STUCK; so does a turn that reaches no thread operation in
 * CSN_SCHEDULE_GRACE seconds (default 10), blocked somewhere else. */
#define CSN_SCHEDULE_STUCK 86
#define __CSN_MAX_THREADS 1024
struct __csn_sched {
  pthread_mutex_t mu;
  pthread_cond_t cv;
  int order[4096];
  int n, step, next_id, on, grace;
  pthread_t tid[__CSN_MAX_THREADS];
  char done[__CSN_MAX_THREADS];
};
static struct __csn_sched __csn_s = { PTHREAD_MUTEX_INITIALIZER, PTHREAD_COND_INITIALIZER, { 0 }, 0, 0, 1, -1, 10, { 0 }, { 0 } };
static __thread int __csn_me;

static inline int __csn_sched_on(void) {
  if (__csn_s.on < 0) {
    const char *e = getenv("CSN_SCHEDULE");
    char *end;
    __csn_s.on = 0;
    while (e && *e && __csn_s.n < 4096) {
      long v = strtol(e, &end, 10);
      if (end == e)
        break;
      __csn_s.order[__csn_s.n++] = (int)v;
      e = end;
    }
    __csn_s.on = __csn_s.n > 0;
    e = getenv("CSN_SCHEDULE_GRACE");
    if (e && atoi(e) > 0)
      __csn_s.grace = atoi(e);
  }
  return __csn_s.on;
}

/* Under ThreadSanitizer the turn hand-off must not order the program's
 * accesses (#434): its mutex and condition variable would make every step
 * happen before the next, so a race the model found on this schedule could
 * never be reported. TSan's annotations keep the real synchronisation and
 * drop the happens-before edges it would derive from it. */
#if defined(__has_feature)
#if __has_feature(thread_sanitizer)
#define __CSN_TSAN 1
#endif
#endif
#if !defined(__CSN_TSAN) && defined(__SANITIZE_THREAD__)
#define __CSN_TSAN 1
#endif
#ifdef __CSN_TSAN
void AnnotateIgnoreSyncBegin(const char *file, int line);
void AnnotateIgnoreSyncEnd(const char *file, int line);
void AnnotateIgnoreReadsBegin(const char *file, int line);
void AnnotateIgnoreReadsEnd(const char *file, int line);
void AnnotateIgnoreWritesBegin(const char *file, int line);
void AnnotateIgnoreWritesEnd(const char *file, int line);
/* The scheduler's own state is then unordered too: hide its accesses. */
#define __CSN_SYNC_HIDDEN_BEGIN() \
  (AnnotateIgnoreSyncBegin(__FILE__, __LINE__), AnnotateIgnoreReadsBegin(__FILE__, __LINE__), \
   AnnotateIgnoreWritesBegin(__FILE__, __LINE__))
#define __CSN_SYNC_HIDDEN_END() \
  (AnnotateIgnoreWritesEnd(__FILE__, __LINE__), AnnotateIgnoreReadsEnd(__FILE__, __LINE__), \
   AnnotateIgnoreSyncEnd(__FILE__, __LINE__))
#else
#define __CSN_SYNC_HIDDEN_BEGIN() ((void)0)
#define __CSN_SYNC_HIDDEN_END() ((void)0)
#endif

/* The schedule cannot go on: say why, as the thread that has the turn,
 * and stop the run. Called with __csn_s.mu held. */
static inline void __csn_stuck_locked(int who, const char *why, int arg) {
  fprintf(stderr, "CSN_SCHEDULE: step %d: thread %d ", __csn_s.step, who);
  fprintf(stderr, why, arg);
  fprintf(stderr, "; the schedule does not apply to this program\n");
  fflush(stderr);
  __CSN_SYNC_HIDDEN_END(); /* TSan checks the ignores at exit */
  _exit(CSN_SCHEDULE_STUCK);
}

/* Wait for this thread's next turn. */
static inline void __csn_turn(void) {
  int seen;
  struct timespec idle;
  __CSN_SYNC_HIDDEN_BEGIN();
  pthread_mutex_lock(&__csn_s.mu);
  seen = __csn_s.step;
  clock_gettime(CLOCK_MONOTONIC, &idle);
  while (__csn_s.step < __csn_s.n && __csn_s.order[__csn_s.step] != __csn_me) {
    struct timespec now, until;
    int next = __csn_s.order[__csn_s.step];
    /* Only a running thread creates one or takes a turn: a turn for a
     * thread that does not exist (yet) or has returned is never taken. */
    if (next < 0 || next >= __csn_s.next_id)
      __csn_stuck_locked(next, "has the turn but was not created", 0);
    if (next > 0 && next < __CSN_MAX_THREADS && __csn_s.done[next])
      __csn_stuck_locked(next, "has the turn but has returned", 0);
    clock_gettime(CLOCK_REALTIME, &until);
    until.tv_sec += 1;
    pthread_cond_timedwait(&__csn_s.cv, &__csn_s.mu, &until);
    clock_gettime(CLOCK_MONOTONIC, &now);
    if (__csn_s.step != seen) {
      seen = __csn_s.step;
      idle = now;
    } else if (__csn_s.step < __csn_s.n && now.tv_sec - idle.tv_sec >= __csn_s.grace) {
      __csn_stuck_locked(__csn_s.order[__csn_s.step], "reached no thread operation in %d s", __csn_s.grace);
    }
  }
  pthread_mutex_unlock(&__csn_s.mu);
  __CSN_SYNC_HIDDEN_END();
}

/* End this thread's step; a thread that returns is done. */
static inline void __csn_step_end_as(int finished) {
  __CSN_SYNC_HIDDEN_BEGIN();
  pthread_mutex_lock(&__csn_s.mu);
  if (finished && __csn_me > 0 && __csn_me < __CSN_MAX_THREADS)
    __csn_s.done[__csn_me] = 1;
  if (__csn_s.step < __csn_s.n)
    __csn_s.step++;
  pthread_cond_broadcast(&__csn_s.cv);
  pthread_mutex_unlock(&__csn_s.mu);
  __CSN_SYNC_HIDDEN_END();
}
static inline void __csn_step_end(void) { __csn_step_end_as(0); }

/* With the turn held and the schedule not used up, a wait that the
 * running thread cannot satisfy by itself never ends: stop the run.
 * blocked: 1 for a lock that is held, 2 for a join of thread arg. */
static inline void __csn_check_wait(int blocked, int arg) {
  __CSN_SYNC_HIDDEN_BEGIN();
  pthread_mutex_lock(&__csn_s.mu);
  if (__csn_s.step < __csn_s.n) {
    if (blocked == 1)
      __csn_stuck_locked(__csn_me, "waits for a lock that is held", 0);
    if (blocked == 2 && !__csn_s.done[arg])
      __csn_stuck_locked(__csn_me, "joins thread %d, which has not finished", arg);
  }
  pthread_mutex_unlock(&__csn_s.mu);
  __CSN_SYNC_HIDDEN_END();
}

/* The schedule's number of a thread, 0 if it has none. */
static inline int __csn_id_of(pthread_t t) {
  int id = 0, i;
  __CSN_SYNC_HIDDEN_BEGIN();
  pthread_mutex_lock(&__csn_s.mu);
  for (i = 1; i < __csn_s.next_id && i < __CSN_MAX_THREADS; i++)
    if (pthread_equal(__csn_s.tid[i], t))
      id = i;
  pthread_mutex_unlock(&__csn_s.mu);
  __CSN_SYNC_HIDDEN_END();
  return id;
}

/* A thread operation: the end of one step and the start of the next. */
static inline void __csn_op(void) {
  if (__csn_sched_on()) {
    __csn_step_end();
    __csn_turn();
  }
}

struct __csn_start {
  void *(*fn)(void *);
  void *arg;
  int id;
};

static inline void *__csn_thread_main(void *p) {
  struct __csn_start st = *(struct __csn_start *)p;
  void *r;
  free(p);
  __csn_me = st.id;
  __csn_turn();
  r = st.fn(st.arg);
  __csn_step_end_as(1);
  return r;
}

static inline void __csn_thread_create(csn_thread_t *t, void *(*fn)(void *), void *arg) {
  struct __csn_start *st;
  int id;
  __csn_op();
  if (!__csn_sched_on()) {
    pthread_create(t, NULL, fn, arg);
    return;
  }
  st = (struct __csn_start *)malloc(sizeof *st);
  st->fn = fn;
  st->arg = arg;
  __CSN_SYNC_HIDDEN_BEGIN();
  pthread_mutex_lock(&__csn_s.mu);
  st->id = id = __csn_s.next_id++;
  pthread_mutex_unlock(&__csn_s.mu);
  __CSN_SYNC_HIDDEN_END();
  pthread_create(t, NULL, __csn_thread_main, st); /* the thread frees st */
  if (id < __CSN_MAX_THREADS) {
    __CSN_SYNC_HIDDEN_BEGIN();
    pthread_mutex_lock(&__csn_s.mu);
    __csn_s.tid[id] = *t;
    pthread_mutex_unlock(&__csn_s.mu);
    __CSN_SYNC_HIDDEN_END();
  }
}
/* A lock, unlock or join on freed memory is a use after free (#463), but
 * libc's own accesses to the object are not instrumented: under ASan, the
 * shim reads a byte of it first, so the report names the operation. */
#if defined(__has_feature)
#if __has_feature(address_sanitizer)
#define __CSN_ASAN 1
#endif
#endif
#if defined(__SANITIZE_ADDRESS__) || defined(__CSN_ASAN)
#define __CSN_TOUCH(p) ((void)*(volatile const unsigned char *)(p))
#else
#define __CSN_TOUCH(p) ((void)0)
#endif
static inline void __csn_thread_join(csn_thread_t *t) {
  int id;
  __csn_op();
  __CSN_TOUCH(t);
  if (__csn_sched_on() && (id = __csn_id_of(*t)) > 0)
    __csn_check_wait(2, id);
  pthread_join(*t, NULL);
}
static inline void __csn_mutex_init(csn_mutex_t *m) { pthread_mutex_init(m, NULL); }
static inline void __csn_mutex_lock(csn_mutex_t *m) {
  __csn_op();
  __CSN_TOUCH(m);
  if (__csn_sched_on()) {
    if (pthread_mutex_trylock(m) == 0)
      return;
    __csn_check_wait(1, 0);
  }
  pthread_mutex_lock(m);
}
static inline void __csn_mutex_unlock(csn_mutex_t *m) {
  __csn_op();
  __CSN_TOUCH(m);
  pthread_mutex_unlock(m);
}
static inline void __csn_fence(void) { __atomic_thread_fence(__ATOMIC_SEQ_CST); }
static inline void __csn_yield(void) {
  __csn_op();
  if (!__csn_sched_on())
    sched_yield();
}

/* The linearizability marker (#472): values by thread, checked at exit
 * against CSN_SERIAL on a schedule run. Its lock is hidden from TSan, so
 * marking a value orders nothing. */
#define __CSN_SERIAL_MAX 4096
static struct {
  pthread_mutex_t mu;
  int n, hooked;
  int who[__CSN_SERIAL_MAX];
  long long v[__CSN_SERIAL_MAX];
} __csn_ser = { PTHREAD_MUTEX_INITIALIZER, 0, 0, { 0 }, { 0 } };
static inline void __csn_serial_check(void) {
  const char *want = getenv("CSN_SERIAL");
  static char out[65536];
  size_t len = 0;
  int t, i, top = -1, first = 1;
  if (!want || !*want || !__csn_sched_on())
    return;
  for (i = 0; i < __csn_ser.n; i++)
    if (__csn_ser.who[i] > top)
      top = __csn_ser.who[i];
  out[0] = 0;
  /* The model's format: "t0=[i64 3]; t1=[i64 1, i64 2]". */
  for (t = 0; t <= top; t++) {
    int any = 0;
    for (i = 0; i < __csn_ser.n && len + 64 < sizeof out; i++) {
      if (__csn_ser.who[i] != t)
        continue;
      if (!any)
        len += (size_t)snprintf(out + len, sizeof out - len, "%st%d=[", first ? "" : "; ", t);
      len += (size_t)snprintf(out + len, sizeof out - len, "%si64 %lld", any ? ", " : "", __csn_ser.v[i]);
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
  fprintf(stderr, "CSN_SERIAL: outcome %s matches no serial order\n", out);
  fflush(stderr);
  abort();
}
static inline void __csn_serial(long long v) {
  __CSN_SYNC_HIDDEN_BEGIN();
  pthread_mutex_lock(&__csn_ser.mu);
  if (!__csn_ser.hooked) {
    __csn_ser.hooked = 1;
    atexit(__csn_serial_check);
  }
  if (__csn_ser.n < __CSN_SERIAL_MAX) {
    __csn_ser.who[__csn_ser.n] = __csn_me;
    __csn_ser.v[__csn_ser.n++] = v;
  }
  pthread_mutex_unlock(&__csn_ser.mu);
  __CSN_SYNC_HIDDEN_END();
}

#else /* the model build: markers the frontend lowers */

typedef unsigned long csn_thread_t;
typedef struct { unsigned char private_[40]; } csn_mutex_t;

void __csn_thread_create(csn_thread_t *t, void *(*fn)(void *), void *arg);
void __csn_thread_join(csn_thread_t *t);
void __csn_mutex_init(csn_mutex_t *m);
void __csn_mutex_lock(csn_mutex_t *m);
void __csn_mutex_unlock(csn_mutex_t *m);
void __csn_fence(void);
void __csn_yield(void);
void __csn_serial(long long v);
int32_t __csn_atomic_load4(const void *p);
int64_t __csn_atomic_load8(const void *p);
void __csn_atomic_store4(void *p, int32_t v);
void __csn_atomic_store8(void *p, int64_t v);

#endif

#define csn_thread_create(t, fn, arg) __csn_thread_create((t), (fn), (arg))
#define csn_thread_join(t) __csn_thread_join((t))
#define csn_mutex_init(m) __csn_mutex_init((m))
#define csn_mutex_lock(m) __csn_mutex_lock((m))
#define csn_mutex_unlock(m) __csn_mutex_unlock((m))
#define csn_fence() __csn_fence()
#define csn_preempt() __csn_yield()
#define csn_serial_result(x) __csn_serial((long long)(x))

#ifdef CSN_REPLAY

#define csn_atomic_load(p) __atomic_load_n((p), __ATOMIC_SEQ_CST)
#define csn_atomic_store(p, v) __atomic_store_n((p), (v), __ATOMIC_SEQ_CST)

#else

/* The access width is part of the modelled ABI: int and unsigned use the
 * 4-byte call, long, unsigned long and pointers the 8-byte one. */
#define csn_atomic_load(p)                                                   \
  _Generic((p),                                                              \
      int *: __csn_atomic_load4, unsigned *: __csn_atomic_load4,             \
      long *: __csn_atomic_load8, unsigned long *: __csn_atomic_load8,       \
      long long *: __csn_atomic_load8,                                       \
      unsigned long long *: __csn_atomic_load8,                              \
      default: __csn_atomic_load8)((const void *)(p))
#define csn_atomic_store(p, v)                                               \
  _Generic((p),                                                              \
      int *: __csn_atomic_store4, unsigned *: __csn_atomic_store4,           \
      long *: __csn_atomic_store8, unsigned long *: __csn_atomic_store8,     \
      long long *: __csn_atomic_store8,                                      \
      unsigned long long *: __csn_atomic_store8,                             \
      default: __csn_atomic_store8)((void *)(p), (int64_t)(v))

#endif

#endif /* COUNTERSIGN_CSN_H */
