/* A function that synchronises only through a callee: snapshot() reads a
 * device register through reg_read(), which takes the register file's own
 * lock (as regmap and i2c helpers do), and stores what it read in a field
 * that show() reads with no lock at all. The race is on that field.
 *
 * The concurrent machine gives a function a frame of its own when it can
 * synchronise. snapshot() reaches the lock only through reg_read(); when
 * that did not count, snapshot() ran to its end in one step, the lock in
 * reg_read() got stuck there, the register value was havoc and the store
 * after the check was never reached: no race in any schedule (#425). This
 * is the shape of an interrupt thread that reads a timestamp register over
 * a locked bus and publishes it to an unlocked sysfs show.
 */
#include "g2l.h"

struct regs {
  g2l_mutex_t lock;
  int reg[4];
};

static struct regs dev;
static int ts;
static int ts_valid;

static int reg_read(struct regs *r, int n, int *val) {
  g2l_mutex_lock(&r->lock);
  *val = r->reg[n];
  g2l_mutex_unlock(&r->lock);
  return 0;
}

static void snapshot(void) {
  int v;

  if (reg_read(&dev, 2, &v))
    return;
  if (v != 0x1234)
    return; /* an invalid timestamp */
  ts = v;
  ts_valid = 1; /* no lock: races with the read in show() */
}

static void *irq_thread(void *arg) {
  (void)arg;
  snapshot();
  return 0;
}

static void *show(void *arg) {
  (void)arg;
  return ts_valid ? &ts : 0;
}

int main(void) {
  g2l_thread_t a, b;

  g2l_mutex_init(&dev.lock);
  dev.reg[2] = 0x1234;
  g2l_thread_create(&a, irq_thread, 0);
  g2l_thread_create(&b, show, 0);
  g2l_thread_join(&a);
  g2l_thread_join(&b);
  return 0;
}
