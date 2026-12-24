/* A data race names the lines of its two accesses (#451).
 *
 * Each thread calls a helper that takes and releases a mutex, then
 * accesses x with no lock:
 *   - the reader loads x itself. The call is a scheduling point, so the
 *     load falls in the block that continues after the call, and that
 *     block starts on the call's line;
 *   - the writer stores through set_x(), which does not synchronise and
 *     so runs inside the writer's step, where the line in effect is the
 *     writer's call.
 * The report must name the store's and the load's own lines: the
 * frontend puts an Instr.loc before an access whose line is not its
 * block's last one.
 */
#include "g2l.h"

static g2l_mutex_t mu;
static int x;

static void op(void) {
  g2l_mutex_lock(&mu);
  g2l_mutex_unlock(&mu);
}

static void set_x(int v) {
  x = v; /* the racing store */
}

static void *writer(void *arg) {
  op();
  set_x(1);
  return arg;
}

static void *reader(void *arg) {
  op();
  (void)arg;
  return (void *)(long)x; /* the racing load */
}

int main(void) {
  g2l_thread_t a, b;

  g2l_mutex_init(&mu);
  g2l_thread_create(&a, writer, 0);
  g2l_thread_create(&b, reader, 0);
  g2l_thread_join(&a);
  g2l_thread_join(&b);
  return 0;
}
