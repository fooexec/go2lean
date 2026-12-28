/* A walk resumed from an unlinked entry (#487, the split-critical-section
 * chain of #474): the walker pins the entry it stands on, drops the lock
 * to do work that sleeps, retakes it and advances. A remover that unlinks
 * the entry without looking at the pin leaves the walker on a list_del()ed
 * entry, and the advance follows LIST_POISON1 in the kernel; the shim's
 * checked advance aborts there. Every access is under the lock: no data
 * race. With FIXED the remover marks a pinned entry dead instead, and the
 * walker unlinks it when it lets go, after taking the next entry.
 */
#include <stdlib.h>
#include "lht_kernel.h"

struct item {
  int ref;  /* pinned by a walk */
  int dead; /* FIXED: to be unlinked when the last pin goes */
  struct list_head node;
};

static struct mutex lock;
static LIST_HEAD(items);
static struct item a, b, c;

static void *walker(void *arg) {
  struct item *it, *n;
  (void)arg;
  mutex_lock(&lock);
  it = list_first_entry(&items, struct item, node);
  while (!list_entry_is_head(it, &items, node)) {
    it->ref++;
    mutex_unlock(&lock);
    msleep(1); /* work that sleeps, with the entry pinned */
    mutex_lock(&lock);
    it->ref--;
    n = list_next_entry(it, node);
#ifdef FIXED
    if (it->dead && !it->ref)
      list_del(&it->node);
#endif
    it = n;
  }
  mutex_unlock(&lock);
  return 0;
}

static void *remover(void *arg) {
  (void)arg;
  mutex_lock(&lock);
#ifdef FIXED
  if (b.ref)
    b.dead = 1;
  else
#endif
    list_del(&b.node);
  mutex_unlock(&lock);
  return 0;
}

int main(void) {
  lht_thread_t t1, t2;
  mutex_init(&lock);
  list_add_tail(&a.node, &items);
  list_add_tail(&b.node, &items);
  list_add_tail(&c.node, &items);
  lht_thread_create(&t1, walker, 0);
  lht_thread_create(&t2, remover, 0);
  lht_thread_join(&t1);
  lht_thread_join(&t2);
  return 0;
}
