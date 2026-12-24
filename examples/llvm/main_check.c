/* A property checked in main, with abort() (#453).
 *
 * setup_port() keeps its option template static, and a port with the
 * FAST flag overrides the template's default. Nothing sets it back, so
 * a later port without the flag gets the fast default too. main sets up
 * a fast port, then a plain one, and checks the plain port's value.
 *
 * The search of main reaches the abort; the replay calls the source's
 * main (renamed in the harness, whose own main calls it) and confirms
 * the abort: no sanitizer reports a SIGABRT. Before #453 the harness
 * called itself and the replay was a stack overflow, confirmed whatever
 * main did.
 */
#include <stdlib.h>

#define FAST 1
#define DEFAULT_DELAY 0
#define FAST_DELAY 32

struct port {
	int flags;
	int delay;
};

struct option {
	int def;
};

static void setup_port(struct port *p)
{
	static struct option opt = { .def = DEFAULT_DELAY };

	if (p->flags & FAST)
		opt.def = FAST_DELAY; /* never set back */
	p->delay = opt.def;
}

int main(void)
{
	struct port fast = { .flags = FAST };
	struct port plain = { .flags = 0 };

	setup_port(&fast);
	setup_port(&plain);
	if (plain.delay != DEFAULT_DELAY)
		abort(); /* the plain port got the fast default */
	return 0;
}
