// leanhunter-llvm-flags: -harness -engine exhaustive -cflags -DFIXED
/* kernel_harness_tasklet.c with remove() freeing the interrupt before it
 * kills the tasklet (#396): no handler runs after free_irq() returns, so
 * nothing schedules the tasklet after tasklet_kill(), and every schedule
 * of the generated harness ends without a use after free. */
#include "kernel_harness_tasklet.c"
