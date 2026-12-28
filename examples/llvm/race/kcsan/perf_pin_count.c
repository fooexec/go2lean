/* The shape of kernel/events/core.c's ctx->pin_count race, in the
 * kernel's own names (fixed by upstream commit 6c605f837115).
 *
 * find_get_context()'s CPU-event branch used to do ++ctx->pin_count
 * with no lock; perf_unpin_context() decrements it under ctx->lock. The
 * fix wraps the increment in raw_spin_lock_irqsave(&ctx->lock,
 * flags)/unlock too.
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

struct perf_event_context {
  spinlock_t lock;
  int pin_count;
};

static struct perf_event_context *find_get_context_cpu(
    struct perf_event_context *ctx) {
  ++ctx->pin_count; /* unguarded (pre-fix) */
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
  csn_thread_t a, b;

  spin_lock_init(&ctx.lock);
  ctx.pin_count = 1;
  csn_thread_create(&a, opener, 0);
  csn_thread_create(&b, closer, 0);
  csn_thread_join(&a);
  csn_thread_join(&b);
  return ctx.pin_count;
}
