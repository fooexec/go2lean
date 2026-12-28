/* The shape of kernel/workqueue.c's wq->stats race, in the kernel's own
 * names (fixed by upstream commit 70e1683ca3a6).
 *
 * process_one_work() used to do pwq->stats[PWQ_STAT_COMPLETED]++ after
 * pool->lock had already been dropped; a second worker's own completion
 * increment, done under its own raw_spin_lock_irq(&pool->lock), races
 * with it. The fix moved the increment back under pool->lock.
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
  pwq->stats[PWQ_STAT_COMPLETED]++; /* outside pool->lock (pre-fix) */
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
  csn_thread_t a, b;

  spin_lock_init(&pool.lock);
  pwq.pool = &pool;
  csn_thread_create(&a, worker_a, 0);
  csn_thread_create(&b, worker_b, 0);
  csn_thread_join(&a);
  csn_thread_join(&b);
  return pwq.stats[PWQ_STAT_COMPLETED];
}
