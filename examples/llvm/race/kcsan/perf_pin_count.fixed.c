/* perf_pin_count.c after upstream commit 6c605f837115: the increment takes ctx->lock. The
 * lock-discipline specs in kcsan.locks hold here and are violated in
 * perf_pin_count.c (#410).
 */
#include "../g2l_kernel.h"

struct perf_event_context {
  spinlock_t lock;
  int pin_count;
};

static struct perf_event_context *find_get_context_cpu(
    struct perf_event_context *ctx) {
  unsigned long flags;

  spin_lock_irqsave(&ctx->lock, flags);
  ++ctx->pin_count;
  spin_unlock_irqrestore(&ctx->lock, flags);
  return ctx;
}

static void perf_unpin_context(struct perf_event_context *ctx) {
  unsigned long flags;

  spin_lock_irqsave(&ctx->lock, flags);
  --ctx->pin_count;
  spin_unlock_irqrestore(&ctx->lock, flags);
}

static struct perf_event_context ctx;

static void *opener(void *arg) {
  (void)arg;
  find_get_context_cpu(&ctx);
  return NULL;
}

static void *closer(void *arg) {
  (void)arg;
  perf_unpin_context(&ctx);
  return NULL;
}

int main(void) {
  g2l_thread_t a, b;

  spin_lock_init(&ctx.lock);
  ctx.pin_count = 1;
  g2l_thread_create(&a, opener, 0);
  g2l_thread_create(&b, closer, 0);
  g2l_thread_join(&a);
  g2l_thread_join(&b);
  return ctx.pin_count;
}
