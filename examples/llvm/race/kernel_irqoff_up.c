// leanhunter-llvm-flags: -engine exhaustive
/* kernel_irqoff.c on one CPU (#398): the interrupt-disabled section keeps the handler out. */
#define LHT_UP
#include "kernel_irqoff.c"
