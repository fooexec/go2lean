// leanhunter-llvm-flags: -engine exhaustive
/* Bit operations and atomic read-modify-writes are atomic (#504). Two
 * threads claim a one-time flag with test_and_set_bit(): exactly one wins.
 * Each sets a bit of its own in a shared word with set_bit() and takes a
 * ticket with atomic_inc_return(): no bit and no ticket is lost. The
 * winner also walks a list backwards (list_for_each_entry_reverse()).
 * The search certifies every schedule; with a load and a store each its
 * own step, as atomic_inc_return() once was, two threads could take the
 * same ticket.
 */
#include <stdlib.h>

#include "lht_kernel.h"

struct item {
  int v;
  struct list_head node;
};

static DECLARE_BITMAP(flags, 8);
static atomic_t tickets;
static int ticket[2], won[2];
static LIST_HEAD(items);
static struct item it[3];

static void *worker(void *a) {
  long i = (long)a;
  if (!test_and_set_bit(0, flags)) {
    struct item *pos;
    int want = 2;
    won[i] = 1;
    list_for_each_entry_reverse(pos, &items, node) {
      if (pos->v != want--)
        abort();
    }
  }
  set_bit(1 + i, flags);
  ticket[i] = atomic_inc_return(&tickets);
  return 0;
}

int main(void) {
  lht_thread_t t0, t1;
  int k;

  for (k = 0; k < 3; k++) {
    it[k].v = k;
    list_add_tail(&it[k].node, &items);
  }
  lht_thread_create(&t0, worker, (void *)0);
  lht_thread_create(&t1, worker, (void *)1);
  lht_thread_join(&t0);
  lht_thread_join(&t1);
  if (won[0] + won[1] != 1 || !test_bit(1, flags) || !test_bit(2, flags))
    abort();
  if (ticket[0] == ticket[1] || atomic_read(&tickets) != 2)
    abort();
  return 0;
}
