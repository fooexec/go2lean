/* A work that frees its own container (#465). The kernel lets a work
 * function free the memory its work_struct lives in: the workqueue does
 * not touch the work once the function has started. The shim keeps to
 * that, and the work queues itself once more before it frees (a work
 * queued while it runs runs again afterwards; here the second run is
 * cancelled before it starts, by the first). No access to freed memory.
 */
#include <stdlib.h>

#include "g2l_kernel.h"

struct req {
  int n;
  struct work_struct w;
};

static void req_work(struct work_struct *w) {
  struct req *r = (struct req *)((char *)w - offsetof(struct req, w));
  r->n++;
  schedule_work(&r->w);
  cancel_work(&r->w);
  free(r);
}

static void *submit(void *arg) {
  struct req *r = arg;
  schedule_work(&r->w);
  return 0;
}

int main(void) {
  g2l_thread_t t;
  struct req *r = calloc(1, sizeof *r);

  INIT_WORK(&r->w, req_work);
  g2l_thread_create(&t, submit, r);
  g2l_thread_join(&t);
  g2l_work_drain();
  return 0;
}
