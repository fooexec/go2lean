/* lost_update.c without its hand-written check (#472): the property is
 * linearizability. The op marks what it returns and main, after the joins,
 * the register it reads (csn_serial_result). Run one at a time, either
 * order ends with the alarm-enable bit set (the interrupt path clears its
 * flag, the op sets its bit); the schedule on which the interrupt path
 * writes back the value it read before the op's update ends with the bit
 * clear, an outcome no order gives, and countersign reports it as
 * not_linearizable. The replay runs the real program on that schedule with
 * the serial outcomes in CSN_SERIAL, and the shim sees the same mismatch.
 * serial_lost_update_fixed.c takes the ops lock in the interrupt path.
 */
#include "csn.h"

#define FLAG 0x08 /* the event's flag, cleared by writing 0 */
#define AIE 0x02  /* alarm interrupt enable */

static csn_mutex_t bus; /* one transaction at a time */
static csn_mutex_t ops; /* the subsystem's lock around ops */
static int ctrl = FLAG; /* the event has fired */

static int reg_read(void) {
  int v;
  csn_mutex_lock(&bus);
  v = ctrl;
  csn_mutex_unlock(&bus);
  return v;
}

static void reg_write(int v) {
  csn_mutex_lock(&bus);
  ctrl = v;
  csn_mutex_unlock(&bus);
}

static void reg_update(int mask, int v) {
  csn_mutex_lock(&bus);
  ctrl = (ctrl & ~mask) | v;
  csn_mutex_unlock(&bus);
}

static void *irq_thread(void *arg) {
  int v;
  (void)arg;
#ifdef FIXED
  csn_mutex_lock(&ops);
#endif
  v = reg_read();
  if (v & FLAG)
    reg_write(v & ~FLAG); /* stale without the ops lock */
#ifdef FIXED
  csn_mutex_unlock(&ops);
#endif
  return 0;
}

static void *op_thread(void *arg) {
  (void)arg;
  csn_mutex_lock(&ops);
  reg_update(AIE, AIE);
  csn_mutex_unlock(&ops);
  csn_serial_result(0); /* the op returned success */
  return 0;
}

int main(void) {
  csn_thread_t a, b;

  csn_mutex_init(&bus);
  csn_mutex_init(&ops);
  csn_thread_create(&a, irq_thread, 0);
  csn_thread_create(&b, op_thread, 0);
  csn_thread_join(&a);
  csn_thread_join(&b);
  csn_serial_result(reg_read());
  return 0;
}
