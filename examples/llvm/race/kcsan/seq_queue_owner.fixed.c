/* seq_queue_owner.c after upstream commit bb51e669fa49: the setter takes q->owner_lock. The
 * lock-discipline specs in kcsan.locks hold here and are violated in
 * seq_queue_owner.c (#410).
 */
#include "../g2l_kernel.h"

struct snd_seq_queue {
  spinlock_t owner_lock;
  int locked;
  int owner;
};

static void snd_seq_queue_set_owner(struct snd_seq_queue *q, int client,
                                     int locked) {
  unsigned long flags;

  spin_lock_irqsave(&q->owner_lock, flags);
  q->locked = locked ? 1 : 0;
  q->owner = client;
  spin_unlock_irqrestore(&q->owner_lock, flags);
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
  g2l_thread_t a, b;

  spin_lock_init(&q.owner_lock);
  g2l_thread_create(&a, setter, 0);
  g2l_thread_create(&b, reader, 0);
  g2l_thread_join(&a);
  g2l_thread_join(&b);
  return q.owner;
}
