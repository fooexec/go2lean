/* A spec's catch of a missing check (#338). decode() reads up to MAXOPS
 * two-byte operators into the caller's array, as FRR's FlowSpec decoder
 * does (CVE-2026-37457 was its bound written `>` where `>=` was due). The
 * spec decodes any buffer into an array of MAXOPS and lets the model
 * judge the writes; it names no expected value. The mutation check drops
 * each guard of decode() that leaves it early, and relaxes the bound it
 * tests by one: the spec catches the array bound dropped or relaxed (a
 * write past the array) and the loop's bound on the buffer dropped or
 * relaxed (a read past it), and not the end-of-list guard dropped (decode
 * then reads on to the buffer's end, within bounds): `catches 4 of 5`.
 */
#define MAXOPS 2
#define SPEC __attribute__((annotate("leanhunter:spec")))

struct op {
  unsigned char code, val;
};

static int decode(const unsigned char *buf, unsigned len, struct op *out) {
  unsigned i = 0, n = 0;
  while (i + 1 < len) {
    if (n >= MAXOPS)
      return -1;
    out[n].code = buf[i];
    out[n].val = buf[i + 1];
    n++;
    if (buf[i] & 0x80) /* the end-of-list bit */
      return (int)n;
    i += 2;
  }
  return (int)n;
}

SPEC int spec_decode_in_bounds(const unsigned char *buf, unsigned len) {
  struct op ops[MAXOPS];
  decode(buf, len, ops);
  return 1;
}
