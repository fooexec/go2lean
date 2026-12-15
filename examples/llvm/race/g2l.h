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

typedef pthread_t g2l_thread_t;
typedef pthread_mutex_t g2l_mutex_t;

static inline void __g2l_thread_create(g2l_thread_t *t, void *(*fn)(void *), void *arg) {
  pthread_create(t, NULL, fn, arg);
}
static inline void __g2l_thread_join(g2l_thread_t *t) { pthread_join(*t, NULL); }
static inline void __g2l_mutex_init(g2l_mutex_t *m) { pthread_mutex_init(m, NULL); }
static inline void __g2l_mutex_lock(g2l_mutex_t *m) { pthread_mutex_lock(m); }
static inline void __g2l_mutex_unlock(g2l_mutex_t *m) { pthread_mutex_unlock(m); }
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
