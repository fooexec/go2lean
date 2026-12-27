// Ground truth for panic sites (#462). scale() shifts by a negative amount
// on line 10, which makes poison in the model; the branch on it, line 11,
// is the undefined behaviour. The model names line 11 and adds `poison
// from` line 10, the line UBSan's replay names. quotient() divides by zero
// on its third line (line 19), not its block's first.
#include <stdint.h>

int32_t scale(int32_t x, int32_t s) {
    if (s >= 0) return 0;
    int32_t y = x << s;
    if (y > 0)
        return 1;
    return 0;
}

int32_t quotient(int32_t a, int32_t b) {
    int32_t c = a & 0xff;
    int32_t d = c | 1;
    return d / b;
}
