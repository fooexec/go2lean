// Arithmetic on a null pointer (#506). C makes p + n undefined for a null
// p and a nonzero n, and UBSan's pointer-overflow check fails at the
// arithmetic itself: a driver that never mapped its registers fails when
// it computes a register's address, before any access. The model reports
// undefined behaviour at the getelementptr, for C that leanhunter compiled
// itself (at -O0, where no address is computed ahead of a null check), so
// ack() is confirmed even though the stub writel() never touches memory.
// ack_checked() tests the mapping first and holds; so does taking the
// address of the first field, at offset 0.
#include <stddef.h>

struct regs {
    int pad[15];
    int ids;
};

static struct regs *base; /* mapped at probe time, if ever */

#define writel(v, a) ((void)(v), (void)(a))

void ack(void) { writel(1, &base->ids); }

void ack_checked(void) {
    if (base)
        writel(1, &base->ids);
}

int first_is_base(void) { return (void *)&base->pad[0] == (void *)base; }
