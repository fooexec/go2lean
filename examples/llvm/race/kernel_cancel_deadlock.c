// leanhunter-llvm-flags: -engine exhaustive
/* A deadlock (#498): main holds the lock and cancels a work item whose
 * function takes the same lock. cancel_work_sync() waits for a running
 * work, which waits for the lock: every thread is blocked. leanhunter
 * reports the deadlock with its schedule, and the replay stops where the
 * shim sees every thread blocked. With FIXED the cancel comes before the
 * lock, and the exhaustive search shows no schedule deadlocks.
 */
#include "lht_kernel.h"

static DEFINE_MUTEX(lock);
static struct work_struct work;
static int count;

static void work_fn(struct work_struct *w) {
  (void)w;
  mutex_lock(&lock);
  count++;
  mutex_unlock(&lock);
}

int main(void) {
  INIT_WORK(&work, work_fn);
  queue_work(system_wq, &work);
#ifdef FIXED
  cancel_work_sync(&work);
  mutex_lock(&lock);
#else
  mutex_lock(&lock);
  cancel_work_sync(&work);
#endif
  count = 0;
  mutex_unlock(&lock);
  lht_work_drain();
  return 0;
}
