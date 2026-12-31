// leanhunter-llvm-flags: -engine exhaustive
/* Sequence locks (#398). Two writers store a value as two halves under
 * write_seqlock(); a reader reads both in a read_seqbegin()/read_seqretry()
 * loop and checks that they come from one write. The reader's plain reads
 * race with the writes in C terms, and the retry is what makes them
 * correct: the shim keeps only an attempt no writer overlapped, so the
 * search exhausts with no race and no torn pair. kernel_seqcount_writers.c
 * has the writers use the bare seqcount without the lock the kernel
 * requires around its write sections: the two writers race (confirmed).
 */
#include <stdlib.h>
#include "lht_kernel.h"

static DEFINE_SEQLOCK(tl);
static int lo, hi;

static void *writer(void *arg) {
  int v = (int)(long)arg;
#ifdef UNSERIALISED
  write_seqcount_begin(&tl.seqcount);
#else
  write_seqlock(&tl);
#endif
  lo = v;
  hi = v;
#ifdef UNSERIALISED
  write_seqcount_end(&tl.seqcount);
#else
  write_sequnlock(&tl);
#endif
  return 0;
}

static void *reader(void *arg) {
  unsigned seq;
  int a, b;
  (void)arg;
  do {
    seq = read_seqbegin(&tl);
    a = lo;
    b = hi;
  } while (read_seqretry(&tl, seq));
  if (a != b)
    abort(); /* a torn pair */
  return 0;
}

int main(void) {
  lht_thread_t w1, w2, r;

  lht_thread_create(&w1, writer, (void *)1L);
  lht_thread_create(&w2, writer, (void *)2L);
  lht_thread_create(&r, reader, 0);
  lht_thread_join(&w1);
  lht_thread_join(&w2);
  lht_thread_join(&r);
  return 0;
}
