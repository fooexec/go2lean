/* C11 atomics are atomic ops of the model (#455). A writer stores a flag
 * through an _Atomic int while a reader loads it, and two threads count
 * with atomic_fetch_add on another: no data race (ThreadSanitizer agrees),
 * and the count is 2 on every schedule, because the model runs an
 * atomicrmw's load, add and store with no other thread in between. */
#include <stdatomic.h>
#include <stdlib.h>

#include "g2l.h"

static _Atomic int flag;
static _Atomic int count;
static int seen;

static void *writer(void *arg)
{
	(void)arg;
	flag = 1;
	atomic_fetch_add(&count, 1);
	return NULL;
}

static void *reader(void *arg)
{
	(void)arg;
	seen = flag;
	atomic_fetch_add(&count, 1);
	return NULL;
}

int main(void)
{
	g2l_thread_t a, b;

	g2l_thread_create(&a, writer, NULL);
	g2l_thread_create(&b, reader, NULL);
	g2l_thread_join(&a);
	g2l_thread_join(&b);
	if (seen != 0 && seen != 1)
		abort();
	if (atomic_load(&count) != 2)
		abort();
	return 0;
}
