/* The shape of saa6588's data_available_for_read, in the driver's own
 * names.
 *
 * saa6588_i2c_poll() (run from a delayed work item) takes s->lock to
 * update the ring buffer, unlocks, and only then stores
 * s->data_available_for_read; read_from_buf() (run from an ioctl) reads
 * and rewrites the same flag under the same lock. The unlocked store is
 * not ordered by any lock the reader takes, so it races the locked
 * write. Same shape as ov8865's state->streaming, with a spinlock
 * instead of a mutex.
 */
#include "g2l_kernel.h"

struct saa6588 {
  spinlock_t lock;
  unsigned int block_count;
  int data_available_for_read;
};

static void block_to_buf(struct saa6588 *s) { s->block_count++; }

static void saa6588_i2c_poll(struct saa6588 *s) {
  unsigned long flags;

  spin_lock_irqsave(&s->lock, flags);
  block_to_buf(s);
  spin_unlock_irqrestore(&s->lock, flags);
  s->data_available_for_read = 1; /* outside the lock */
}

static void read_from_buf(struct saa6588 *s) {
  unsigned long flags;

  spin_lock_irqsave(&s->lock, flags);
  s->data_available_for_read = (s->block_count > 0);
  spin_unlock_irqrestore(&s->lock, flags);
}

static struct saa6588 dev;

static void *poll_thread(void *arg) {
  (void)arg;
  saa6588_i2c_poll(&dev);
  return 0;
}

static void *read_thread(void *arg) {
  (void)arg;
  read_from_buf(&dev);
  return 0;
}

int main(void) {
  g2l_thread_t a, b;

  spin_lock_init(&dev.lock);
  g2l_thread_create(&a, poll_thread, 0);
  g2l_thread_create(&b, read_thread, 0);
  g2l_thread_join(&a);
  g2l_thread_join(&b);
  return dev.data_available_for_read;
}
