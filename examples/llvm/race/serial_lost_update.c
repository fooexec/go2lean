/* lost_update.c without its hand-written check (#472): the property is
 * linearizability. The op marks what it returns and main, after the joins,
 * the register it reads (lht_serial_result). Run one at a time, either
 * order ends with the alarm-enable bit set (the interrupt path clears its
 * flag, the op sets its bit); the schedule on which the interrupt path
 * writes back the value it read before the op's update ends with the bit
 * clear, an outcome no order gives, and leanhunter reports it as
 * not_linearizable. The replay runs the real program on that schedule with
 * the serial outcomes in LHT_SERIAL, and the shim sees the same mismatch.
 * serial_lost_update_fixed.c takes the ops lock in the interrupt path.
 */
#include "lht.h"

#define FLAG 0x08 /* the event's flag, cleared by writing 0 */
#define AIE 0x02  /* alarm interrupt enable */

static lht_mutex_t bus; /* one transaction at a time */
static lht_mutex_t ops; /* the subsystem's lock around ops */
static int ctrl = FLAG; /* the event has fired */

static int reg_read(void) {
  int v;
  lht_mutex_lock(&bus);
  v = ctrl;
  lht_mutex_unlock(&bus);
  return v;
}

static void reg_write(int v) {
  lht_mutex_lock(&bus);
  ctrl = v;
  lht_mutex_unlock(&bus);
}

static void reg_update(int mask, int v) {
  lht_mutex_lock(&bus);
  ctrl = (ctrl & ~mask) | v;
  lht_mutex_unlock(&bus);
}

static void *irq_thread(void *arg) {
  int v;
  (void)arg;
#ifdef FIXED
  lht_mutex_lock(&ops);
#endif
  v = reg_read();
  if (v & FLAG)
    reg_write(v & ~FLAG); /* stale without the ops lock */
#ifdef FIXED
  lht_mutex_unlock(&ops);
#endif
  return 0;
}

static void *op_thread(void *arg) {
  (void)arg;
  lht_mutex_lock(&ops);
  reg_update(AIE, AIE);
  lht_mutex_unlock(&ops);
  lht_serial_result(0); /* the op returned success */
  return 0;
}

int main(void) {
  lht_thread_t a, b;

  lht_mutex_init(&bus);
  lht_mutex_init(&ops);
  lht_thread_create(&a, irq_thread, 0);
  lht_thread_create(&b, op_thread, 0);
  lht_thread_join(&a);
  lht_thread_join(&b);
  lht_serial_result(reg_read());
  return 0;
}
