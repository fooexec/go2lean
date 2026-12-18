/* workqueue_pwq_stats.c after upstream commit 70e1683ca3a6: the increment moves back under pool->lock. The
 * lock-discipline specs in kcsan.locks hold here and are violated in
 * workqueue_pwq_stats.c (#410).
 */
#include "../g2l_kernel.h"

#define PWQ_STAT_COMPLETED 0
#define PWQ_NR_STATS 1

struct pool {
  spinlock_t lock;
};

struct pool_workqueue {
  struct pool *pool;
  int stats[PWQ_NR_STATS];
};

static void process_one_work_unlocked(struct pool_workqueue *pwq) {
  spin_lock_irq(&pwq->pool->lock);
  pwq->stats[PWQ_STAT_COMPLETED]++;
  spin_unlock_irq(&pwq->pool->lock);
}

static void process_one_work_locked(struct pool_workqueue *pwq) {
  spin_lock_irq(&pwq->pool->lock);
  pwq->stats[PWQ_STAT_COMPLETED]++;
  spin_unlock_irq(&pwq->pool->lock);
}

static struct pool pool;
static struct pool_workqueue pwq;

static void *worker_a(void *arg) {
  (void)arg;
  process_one_work_unlocked(&pwq);
  return NULL;
}

static void *worker_b(void *arg) {
  (void)arg;
  process_one_work_locked(&pwq);
  return NULL;
}

int main(void) {
  g2l_thread_t a, b;

  spin_lock_init(&pool.lock);
  pwq.pool = &pool;
  g2l_thread_create(&a, worker_a, 0);
  g2l_thread_create(&b, worker_b, 0);
  g2l_thread_join(&a);
  g2l_thread_join(&b);
  return pwq.stats[PWQ_STAT_COMPLETED];
}
