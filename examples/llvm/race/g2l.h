/* go2lean's concurrency shim for C.
 *
 * A C program includes this header for the concurrency go2lean reasons
 * about: thread creation and join, mutexes, and sequentially consistent
 * atomic loads and stores. The source is compiled twice:
 *
 *   - the model build (no G2L_REPLAY) sees calls into a small ABI that
 *     go2lean's LLVM frontend lowers to thread spawn, mutex lock/unlock and
 *     atomic operations, and a concurrent Lean machine searches schedules;
 *   - the replay build (-DG2L_REPLAY) forwards the same calls to pthreads
 *     and the atomic builtins, so ThreadSanitizer judges the real program.
 *
 * The atomics take plain int or long objects: their atomicity is the call's
 * (the replay uses __atomic builtins, the model an atomic access). An
 * _Atomic type works too in the replay but is not needed. A fence forwards
 * to the replay only: the model does not order accesses through it, so an
 * ordering that a fence alone provides can be reported as a race.
 *
 * A thread handle is the address of a g2l_thread_t variable, so that the
 * model can identify the thread a join waits for; a create into the same
 * variable twice would reuse that identity.
 */
#ifndef GO2LEAN_G2L_H
#define GO2LEAN_G2L_H

#include <stdint.h>

#ifdef G2L_REPLAY

#include <pthread.h>
#include <stdlib.h>

typedef pthread_t g2l_thread_t;
typedef pthread_mutex_t g2l_mutex_t;

/* Following a schedule (#427). With G2L_SCHEDULE set to the model's
 * schedule, the thread numbers of its steps ("0 0 1 2 1 ..."; main is 0,
 * the others are numbered in creation order), each thread runs only on
 * its turns: a step starts at a thread operation (thread start, create,
 * join, lock, unlock) and runs to the next one, as a step of the model
 * does, so the real program takes the model's interleaving. Once the
 * schedule is used up, or without G2L_SCHEDULE, threads run freely. One
 * translation unit holds the scheduler (its state is per unit). Under
 * ThreadSanitizer the hand-off is hidden (below), so a race on the
 * schedule is reported. */
struct __g2l_sched {
  pthread_mutex_t mu;
  pthread_cond_t cv;
  int order[4096];
  int n, step, next_id, on;
};
static struct __g2l_sched __g2l_s = { PTHREAD_MUTEX_INITIALIZER, PTHREAD_COND_INITIALIZER, { 0 }, 0, 0, 1, -1 };
static __thread int __g2l_me;

static inline int __g2l_sched_on(void) {
  if (__g2l_s.on < 0) {
    const char *e = getenv("G2L_SCHEDULE");
    char *end;
    __g2l_s.on = 0;
    while (e && *e && __g2l_s.n < 4096) {
      long v = strtol(e, &end, 10);
      if (end == e)
        break;
      __g2l_s.order[__g2l_s.n++] = (int)v;
      e = end;
    }
    __g2l_s.on = __g2l_s.n > 0;
  }
  return __g2l_s.on;
}

/* Under ThreadSanitizer the turn hand-off must not order the program's
 * accesses (#434): its mutex and condition variable would make every step
 * happen before the next, so a race the model found on this schedule could
 * never be reported. TSan's annotations keep the real synchronisation and
 * drop the happens-before edges it would derive from it. */
#if defined(__has_feature)
#if __has_feature(thread_sanitizer)
#define __G2L_TSAN 1
#endif
#endif
#if !defined(__G2L_TSAN) && defined(__SANITIZE_THREAD__)
#define __G2L_TSAN 1
#endif
#ifdef __G2L_TSAN
void AnnotateIgnoreSyncBegin(const char *file, int line);
void AnnotateIgnoreSyncEnd(const char *file, int line);
void AnnotateIgnoreReadsBegin(const char *file, int line);
void AnnotateIgnoreReadsEnd(const char *file, int line);
void AnnotateIgnoreWritesBegin(const char *file, int line);
void AnnotateIgnoreWritesEnd(const char *file, int line);
/* The scheduler's own state is then unordered too: hide its accesses. */
#define __G2L_SYNC_HIDDEN_BEGIN() \
  (AnnotateIgnoreSyncBegin(__FILE__, __LINE__), AnnotateIgnoreReadsBegin(__FILE__, __LINE__), \
   AnnotateIgnoreWritesBegin(__FILE__, __LINE__))
#define __G2L_SYNC_HIDDEN_END() \
  (AnnotateIgnoreWritesEnd(__FILE__, __LINE__), AnnotateIgnoreReadsEnd(__FILE__, __LINE__), \
   AnnotateIgnoreSyncEnd(__FILE__, __LINE__))
#else
#define __G2L_SYNC_HIDDEN_BEGIN() ((void)0)
#define __G2L_SYNC_HIDDEN_END() ((void)0)
#endif

/* Wait for this thread's next turn. */
static inline void __g2l_turn(void) {
  __G2L_SYNC_HIDDEN_BEGIN();
  pthread_mutex_lock(&__g2l_s.mu);
  while (__g2l_s.step < __g2l_s.n && __g2l_s.order[__g2l_s.step] != __g2l_me)
    pthread_cond_wait(&__g2l_s.cv, &__g2l_s.mu);
  pthread_mutex_unlock(&__g2l_s.mu);
  __G2L_SYNC_HIDDEN_END();
}

/* End this thread's step. */
static inline void __g2l_step_end(void) {
  __G2L_SYNC_HIDDEN_BEGIN();
  pthread_mutex_lock(&__g2l_s.mu);
  if (__g2l_s.step < __g2l_s.n)
    __g2l_s.step++;
  pthread_cond_broadcast(&__g2l_s.cv);
  pthread_mutex_unlock(&__g2l_s.mu);
  __G2L_SYNC_HIDDEN_END();
}

/* A thread operation: the end of one step and the start of the next. */
static inline void __g2l_op(void) {
  if (__g2l_sched_on()) {
    __g2l_step_end();
    __g2l_turn();
  }
}

struct __g2l_start {
  void *(*fn)(void *);
  void *arg;
  int id;
};

static inline void *__g2l_thread_main(void *p) {
  struct __g2l_start st = *(struct __g2l_start *)p;
  void *r;
  free(p);
  __g2l_me = st.id;
  __g2l_turn();
  r = st.fn(st.arg);
  __g2l_step_end();
  return r;
}

static inline void __g2l_thread_create(g2l_thread_t *t, void *(*fn)(void *), void *arg) {
  struct __g2l_start *st;
  __g2l_op();
  if (!__g2l_sched_on()) {
    pthread_create(t, NULL, fn, arg);
    return;
  }
  st = (struct __g2l_start *)malloc(sizeof *st);
  st->fn = fn;
  st->arg = arg;
  st->id = __g2l_s.next_id++;
  pthread_create(t, NULL, __g2l_thread_main, st);
}
static inline void __g2l_thread_join(g2l_thread_t *t) { __g2l_op(); pthread_join(*t, NULL); }
static inline void __g2l_mutex_init(g2l_mutex_t *m) { pthread_mutex_init(m, NULL); }
static inline void __g2l_mutex_lock(g2l_mutex_t *m) { __g2l_op(); pthread_mutex_lock(m); }
static inline void __g2l_mutex_unlock(g2l_mutex_t *m) { __g2l_op(); pthread_mutex_unlock(m); }
static inline void __g2l_fence(void) { __atomic_thread_fence(__ATOMIC_SEQ_CST); }

#else /* the model build: markers the frontend lowers */

typedef unsigned long g2l_thread_t;
typedef struct { unsigned char private_[40]; } g2l_mutex_t;

void __g2l_thread_create(g2l_thread_t *t, void *(*fn)(void *), void *arg);
void __g2l_thread_join(g2l_thread_t *t);
void __g2l_mutex_init(g2l_mutex_t *m);
void __g2l_mutex_lock(g2l_mutex_t *m);
void __g2l_mutex_unlock(g2l_mutex_t *m);
void __g2l_fence(void);
int32_t __g2l_atomic_load4(const void *p);
int64_t __g2l_atomic_load8(const void *p);
void __g2l_atomic_store4(void *p, int32_t v);
void __g2l_atomic_store8(void *p, int64_t v);

#endif

#define g2l_thread_create(t, fn, arg) __g2l_thread_create((t), (fn), (arg))
#define g2l_thread_join(t) __g2l_thread_join((t))
#define g2l_mutex_init(m) __g2l_mutex_init((m))
#define g2l_mutex_lock(m) __g2l_mutex_lock((m))
#define g2l_mutex_unlock(m) __g2l_mutex_unlock((m))
#define g2l_fence() __g2l_fence()

#ifdef G2L_REPLAY

#define g2l_atomic_load(p) __atomic_load_n((p), __ATOMIC_SEQ_CST)
#define g2l_atomic_store(p, v) __atomic_store_n((p), (v), __ATOMIC_SEQ_CST)

#else

/* The access width is part of the modelled ABI: int and unsigned use the
 * 4-byte call, long, unsigned long and pointers the 8-byte one. */
#define g2l_atomic_load(p)                                                   \
  _Generic((p),                                                              \
      int *: __g2l_atomic_load4, unsigned *: __g2l_atomic_load4,             \
      long *: __g2l_atomic_load8, unsigned long *: __g2l_atomic_load8,       \
      long long *: __g2l_atomic_load8,                                       \
      unsigned long long *: __g2l_atomic_load8,                              \
      default: __g2l_atomic_load8)((const void *)(p))
#define g2l_atomic_store(p, v)                                               \
  _Generic((p),                                                              \
      int *: __g2l_atomic_store4, unsigned *: __g2l_atomic_store4,           \
      long *: __g2l_atomic_store8, unsigned long *: __g2l_atomic_store8,     \
      long long *: __g2l_atomic_store8,                                      \
      unsigned long long *: __g2l_atomic_store8,                             \
      default: __g2l_atomic_store8)((void *)(p), (int64_t)(v))

#endif

#endif /* GO2LEAN_G2L_H */
