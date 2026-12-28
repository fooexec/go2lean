/* The shape of kernel/time/timer.c's base->running_timer race, in the
 * kernel's own names (fixed by upstream commit bb7262b29547).
 *
 * expire_timers()'s TIMER_IRQSAFE branch used to clear
 * base->running_timer only after the callback returned and before
 * base->lock was retaken; lock_timer_base() reads running_timer under
 * the same lock to tell whether a timer is currently executing. The fix
 * clears running_timer while still holding base->lock, before dropping
 * it to run the callback.
 *
 * #406's ground-truth corpus: a real upstream bug, not a
 * constructed shape. scripts/race-funnel.sh's stage 1 does not
 * flag this write as a candidate at all (its Coccinelle rule only
 * matches an unlock() followed by a write in the *same* function;
 * here the unguarded writer never locks anything, in a function of
 * its own -- tracked as #408), so this only exercises countersign
 * lockdom (stage 2) directly, not the end-to-end funnel. Not under
 * examples/llvm/race/*.c: this directory is outside
 * scripts/llvm-regress.sh's glob, on purpose, same as
 * examples/llvm/race/lockdom/ -- the concurrent model would need
 * its own golden entry for no benefit this static check doesn't
 * already give.
 */
#include "../csn_kernel.h"

struct timer_base {
  spinlock_t lock;
  void *running_timer;
};

static void expire_one_irqsafe(struct timer_base *base, void *timer) {
  (void)timer;
  /* ... callback ran here, with base->lock dropped ... */
  base->running_timer = NULL; /* unguarded (pre-fix) */
  spin_lock(&base->lock);
  spin_unlock(&base->lock);
}

static int lock_timer_base_check(struct timer_base *base, void *timer) {
  int running;

  spin_lock(&base->lock);
  running = (base->running_timer == timer);
  spin_unlock(&base->lock);
  return running;
}

static struct timer_base base;
static int dummy_timer;

static void *expirer(void *arg) {
  (void)arg;
  expire_one_irqsafe(&base, &dummy_timer);
  return NULL;
}

static void *checker(void *arg) {
  (void)arg;
  lock_timer_base_check(&base, &dummy_timer);
  return NULL;
}

int main(void) {
  csn_thread_t a, b;

  spin_lock_init(&base.lock);
  base.running_timer = &dummy_timer;
  csn_thread_create(&a, expirer, 0);
  csn_thread_create(&b, checker, 0);
  csn_thread_join(&a);
  csn_thread_join(&b);
  return base.running_timer != NULL;
}
