/* ipv6_mc_ifc.c after upstream commit 2e7ef287f07c: ipv6_mc_down() takes idev->mc_lock around the call. The
 * lock-discipline specs in kcsan.locks hold here and are violated in
 * ipv6_mc_ifc.c (#410).
 */
#include "../g2l_kernel.h"

struct inet6_dev {
  struct mutex mc_lock;
  int mc_ifc_count;
};

/* Caller must hold idev->mc_lock. */
static void mld_ifc_stop_work(struct inet6_dev *idev) {
  idev->mc_ifc_count = 0;
}

static void ipv6_mc_down(struct inet6_dev *idev) {
  mutex_lock(&idev->mc_lock);
  mld_ifc_stop_work(idev);
  mutex_unlock(&idev->mc_lock);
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
  g2l_thread_t a, b;

  mutex_init(&idev.mc_lock);
  g2l_thread_create(&a, down_thread, 0);
  g2l_thread_create(&b, work_thread, 0);
  g2l_thread_join(&a);
  g2l_thread_join(&b);
  return idev.mc_ifc_count;
}
