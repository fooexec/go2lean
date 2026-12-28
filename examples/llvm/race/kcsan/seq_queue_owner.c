/* The shape of sound/core/seq/seq_queue.c's queue-owner race, in the
 * kernel's own names (fixed by upstream commit bb51e669fa49).
 *
 * snd_seq_queue_set_owner() used to write q->locked/q->owner with no
 * lock; snd_seq_info_queues_read() reads them under q->owner_lock. The
 * fix adds the same spin_lock_irqsave(&q->owner_lock, flags) to the
 * setter.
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

struct snd_seq_queue {
  spinlock_t owner_lock;
  int locked;
  int owner;
};

static void snd_seq_queue_set_owner(struct snd_seq_queue *q, int client,
                                     int locked) {
  q->locked = locked ? 1 : 0; /* unguarded (pre-fix) */
  q->owner = client;
}

static void snd_seq_info_queues_read(struct snd_seq_queue *q,
                                      int *locked_out, int *owner_out) {
  spin_lock_irq(&q->owner_lock);
  *locked_out = q->locked;
  *owner_out = q->owner;
  spin_unlock_irq(&q->owner_lock);
}

static struct snd_seq_queue q;

static void *setter(void *arg) {
  (void)arg;
  snd_seq_queue_set_owner(&q, 1, 1);
  return NULL;
}

static void *reader(void *arg) {
  int locked, owner;
  (void)arg;
  snd_seq_info_queues_read(&q, &locked, &owner);
  return NULL;
}

int main(void) {
  csn_thread_t a, b;

  spin_lock_init(&q.owner_lock);
  csn_thread_create(&a, setter, 0);
  csn_thread_create(&b, reader, 0);
  csn_thread_join(&a);
  csn_thread_join(&b);
  return q.owner;
}
