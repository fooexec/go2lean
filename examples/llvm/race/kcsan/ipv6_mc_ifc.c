/* The shape of net/ipv6/mcast.c's idev->mc_ifc_count race, in the
 * kernel's own names (fixed by upstream commit 2e7ef287f07c).
 *
 * mld_ifc_stop_work() writes idev->mc_ifc_count and documents that its
 * caller must hold idev->mc_lock; mld_ifc_work() already calls it that
 * way, but ipv6_mc_down() used to call it with no lock at all. The fix
 * wraps ipv6_mc_down()'s call in mutex_lock(&idev->mc_lock)/unlock, to
 * match mld_ifc_work()'s own locking.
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

struct inet6_dev {
  struct mutex mc_lock;
  int mc_ifc_count;
};

/* Caller must hold idev->mc_lock. */
static void mld_ifc_stop_work(struct inet6_dev *idev) {
  idev->mc_ifc_count = 0;
}

static void ipv6_mc_down(struct inet6_dev *idev) {
  mld_ifc_stop_work(idev); /* unguarded (pre-fix) */
}

static void mld_ifc_work(struct inet6_dev *idev) {
  mutex_lock(&idev->mc_lock);
  mld_ifc_stop_work(idev);
  mutex_unlock(&idev->mc_lock);
}

static struct inet6_dev idev;

static void *down_thread(void *arg) {
  (void)arg;
  ipv6_mc_down(&idev);
  return NULL;
}

static void *work_thread(void *arg) {
  (void)arg;
  mld_ifc_work(&idev);
  return NULL;
}

int main(void) {
  csn_thread_t a, b;

  mutex_init(&idev.mc_lock);
  csn_thread_create(&a, down_thread, 0);
  csn_thread_create(&b, work_thread, 0);
  csn_thread_join(&a);
  csn_thread_join(&b);
  return idev.mc_ifc_count;
}
