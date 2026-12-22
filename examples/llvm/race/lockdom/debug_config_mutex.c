/* Under CONFIG_DEBUG_LOCK_ALLOC -- LOCKDEP/PROVE_LOCKING, so a debug
 * kernel build -- include/linux/mutex.h renames two entry points at the
 * macro level: mutex_lock_killable() expands to _mutex_lock_killable()
 * and mutex_lock_nest_lock() to _mutex_lock_nest_lock(). The IR of a
 * real tree therefore carries the underscored names, and lockdom.go's
 * lockCallKind table has to know them, or every function whose only
 * lock is one of these two reads as unlocked: f() and g() below are
 * that shape, one store each under one of the two calls, and both must
 * report the lock held.
 *
 * Not a concurrency example for scripts/llvm-regress.sh: this directory
 * is not in its examples/llvm/race/*.c glob, on purpose, since this file
 * only exercises lockdom.go's static analysis, not the concurrent model.
 */
struct lockdep_map {
  int dep_map;
};
struct mutex {
  int owner;
};

extern int _mutex_lock_killable(struct mutex *lock, unsigned int subclass,
                                struct lockdep_map *nest_lock);
extern void _mutex_lock_nest_lock(struct mutex *lock,
                                  struct lockdep_map *nest_lock);
extern void mutex_unlock(struct mutex *lock);

static struct mutex m1, m2;
static struct lockdep_map nest;

int f(int v) {
  if (_mutex_lock_killable(&m1, 0, 0))
    return -1;
  m1.owner = v; /* line 34: locked by _mutex_lock_killable() */
  mutex_unlock(&m1);
  return 0;
}

void g(int v) {
  _mutex_lock_nest_lock(&m2, &nest);
  m2.owner = v; /* line 41: locked by _mutex_lock_nest_lock() */
  mutex_unlock(&m2);
}
