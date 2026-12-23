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
#include "g2l.h"

struct clock { int events; };

static g2l_mutex_t mu, irq_mu;
static struct clock *clk;

static void *teardown(void *arg) {
  (void)arg;
  struct clock *c;

  g2l_mutex_lock(&mu);
  c = clk;
  clk = NULL; /* clear under mu, then free */
  g2l_mutex_unlock(&mu);
  free(c);
  return 0;
}

int main(void) {
  g2l_thread_t t;
  struct clock *c;

  g2l_mutex_init(&mu);
  g2l_mutex_init(&irq_mu);
  clk = calloc(1, sizeof *clk);
  g2l_thread_create(&t, teardown, 0);

  /* the handler */
  g2l_mutex_lock(&mu);
  g2l_mutex_unlock(&mu);
  c = clk; /* after the unlock: races with the teardown's store */
  g2l_mutex_lock(&irq_mu); /* the handler can be preempted here */
  g2l_mutex_unlock(&irq_mu);
  if (c)
    c->events++; /* a freed clock on the model's schedule */

  g2l_thread_join(&t);
  return 0;
}
