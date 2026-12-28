/* A lost update that no data race shows: each access to the device's
 * control register is one bus transaction under the bus lock, so the
 * accesses never race, but the interrupt path reads the register, handles
 * the event and writes the value it read back with the event's flag
 * cleared. An op that sets the alarm-enable bit under the subsystem lock
 * between the two loses it: the op returned success and the bit is clear.
 *
 * main states the property after both threads: an enable that returned 0
 * left the bit set. countersign's concurrent search reports the schedule that
 * breaks it (an abort in main), and the replay runs the real program on
 * that schedule (the shim's CSN_SCHEDULE) and sees the same abort (#427).
 * The shape is a real kernel driver's, an RTC whose interrupt thread
 * writes its control register back without the core's ops lock.
 */
#include <stdlib.h>
#include "csn.h"

#define FLAG 0x08 /* the event's flag, cleared by writing 0 */
#define AIE 0x02  /* alarm interrupt enable */

static csn_mutex_t bus;    /* one transaction at a time */
static csn_mutex_t ops;    /* the subsystem's lock around ops */
static int ctrl = FLAG;    /* the event has fired */
static int enable_ret = -1;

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
  v = reg_read();
  if (v & FLAG)
    reg_write(v & ~FLAG); /* stale: drops a bit set since the read */
  return 0;
}

static void *op_thread(void *arg) {
  (void)arg;
  csn_mutex_lock(&ops);
  reg_update(AIE, AIE);
  enable_ret = 0;
  csn_mutex_unlock(&ops);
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
  if (enable_ret == 0 && !(ctrl & AIE))
    abort(); /* the enable succeeded and the bit is gone */
  return 0;
}
