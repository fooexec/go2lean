/* timer_running_timer.c after upstream commit bb7262b29547: running_timer is cleared while base->lock is held. The
 * lock-discipline specs in kcsan.locks hold here and are violated in
 * timer_running_timer.c (#410).
 */
#include "../g2l_kernel.h"

struct timer_base {
  spinlock_t lock;
  void *running_timer;
};

static void expire_one_irqsafe(struct timer_base *base, void *timer) {
  (void)timer;
  /* ... callback ran here, with base->lock dropped ... */
  spin_lock(&base->lock);
  base->running_timer = NULL;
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
  g2l_thread_t a, b;

  spin_lock_init(&base.lock);
  base.running_timer = &dummy_timer;
  g2l_thread_create(&a, expirer, 0);
  g2l_thread_create(&b, checker, 0);
  g2l_thread_join(&a);
  g2l_thread_join(&b);
  return base.running_timer != NULL;
}
