/* serial_lost_update.c with the interrupt path under the ops lock: every
 * schedule ends as one of the serial orders does (#472). */
#define FIXED
#include "serial_lost_update.c"
