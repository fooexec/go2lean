/* Pointer arithmetic against a static object (#456): (char *)p - (char *)&d
 * subtracts a ptrtoint of the global d, the shape container_of on a static
 * object compiles to. The model gives the address, so the difference is
 * the field's offset; no schedule gets stuck. */
#include <stddef.h>
#include <stdlib.h>

#include "g2l.h"

struct dev {
	int pad;
	int field;
};

static struct dev d;
static long off;

static void *worker(void *arg)
{
	int *p = arg;

	off = (char *)p - (char *)&d;
	return NULL;
}

int main(void)
{
	g2l_thread_t a;

	g2l_thread_create(&a, worker, &d.field);
	g2l_thread_join(&a);
	if (off != offsetof(struct dev, field))
		abort();
	return 0;
}
