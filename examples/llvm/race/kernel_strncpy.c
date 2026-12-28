/* A setup path that copies a name with strncpy (#464), then publishes a
 * buffer that a handler reads without a lock: the race the model must
 * still find. strncpy was not modelled, so every schedule used to stop
 * at the copy and the run was inconclusive.
 */
#include <stdlib.h>
#include <string.h>

#include "csn_kernel.h"

struct dev {
  char name[16];
  int *buf;
};

static struct dev dev;

static void setup(struct dev *d, const char *name) {
  strncpy(d->name, name, sizeof(d->name));
  d->buf = calloc(4, sizeof(int));
}

static void *probe(void *arg) {
  setup(&dev, arg);
  return 0;
}

static void *handler(void *arg) {
  (void)arg;
  int *b = dev.buf;
  if (b)
    b[0]++;
  return 0;
}

int main(void) {
  csn_thread_t p, h;
  static char name[] = "adapter";

  csn_thread_create(&p, probe, name);
  csn_thread_create(&h, handler, 0);
  csn_thread_join(&p);
  csn_thread_join(&h);
  free(dev.buf);
  return 0;
}
