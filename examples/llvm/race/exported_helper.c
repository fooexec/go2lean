/* A threaded program with an exported helper (#441). dev_count takes a
 * device pointer and is not static, as a driver's helpers often are: the
 * per-function search would call it alone, on a NULL device its callers
 * never pass, and report that as a defect beside the concurrent verdict.
 * When main runs the threads, its concurrent search stands for the
 * functions they call, and the run says how many it did not search one by
 * one (-each-func searches them). Their PoC is built with -DCSN_REPLAY and
 * -lpthread, as the race replay is: the translation unit calls the shim.
 */
#include "csn.h"

struct dev {
  csn_mutex_t mu;
  int count;
};

static struct dev d;

int dev_count(const struct dev *p) {
  return p->count;
}

static void *worker(void *arg) {
  (void)arg;
  csn_mutex_lock(&d.mu);
  d.count++;
  csn_mutex_unlock(&d.mu);
  return 0;
}

int main(void) {
  csn_thread_t t;
  csn_mutex_init(&d.mu);
  csn_thread_create(&t, worker, 0);
  csn_mutex_lock(&d.mu);
  d.count++;
  csn_mutex_unlock(&d.mu);
  csn_thread_join(&t);
  return dev_count(&d) == 2 ? 0 : 1;
}
