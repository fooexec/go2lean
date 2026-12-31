/* kernel_irqoff.c on one CPU with preemption disabled only (#398): a hard handler still interrupts. */
#define LHT_UP
#define PREEMPT_ONLY
#include "kernel_irqoff.c"
