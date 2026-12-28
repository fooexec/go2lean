/* A race whose window is a few instructions (#434). A teardown thread
 * clears and frees a clock under `mu`; a handler (main here) takes and
 * releases `mu`, then loads the clock and, after a scheduling point (a
 * second lock), uses it.
 *
 * Run freely, the new thread almost always takes `mu` before main does,
 * so the mutex orders the teardown's store before the handler's load: the
 * handler sees NULL, does nothing, and ThreadSanitizer sees no race. Only
 * the rare order where main takes `mu` first races, because the load is
 * after main's unlock. The model finds that interleaving; replaying its
 * schedule makes the handler use the freed clock.
 *
 * This is the shape of PTP teardown races in network drivers: the clock
 * is unregistered and its pointer cleared while the interrupt that
 * schedules its worker is still live (CVE-2026-80991, ravb).
 */
#include <stdlib.h>
#include "lht.h"

struct clock { int events; };

static lht_mutex_t mu, irq_mu;
static struct clock *clk;

static void *teardown(void *arg) {
  (void)arg;
  struct clock *c;

  lht_mutex_lock(&mu);
  c = clk;
  clk = NULL; /* clear under mu, then free */
  lht_mutex_unlock(&mu);
  free(c);
  return 0;
}

int main(void) {
  lht_thread_t t;
  struct clock *c;

  lht_mutex_init(&mu);
  lht_mutex_init(&irq_mu);
  clk = calloc(1, sizeof *clk);
  lht_thread_create(&t, teardown, 0);

  /* the handler */
  lht_mutex_lock(&mu);
  lht_mutex_unlock(&mu);
  c = clk; /* after the unlock: races with the teardown's store */
  lht_mutex_lock(&irq_mu); /* the handler can be preempted here */
  lht_mutex_unlock(&irq_mu);
  if (c)
    c->events++; /* a freed clock on the model's schedule */

  lht_thread_join(&t);
  return 0;
}
