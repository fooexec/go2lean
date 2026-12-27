/* kernel_sleep_window.c with the fix: the lock held across the select,
 * the sleep and the read (#473). */
#define FIXED
#include "kernel_sleep_window.c"
