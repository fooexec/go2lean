/* A read that fails leaves its result unset, and the caller ignores the
 * error (#439): poll_status branches on an uninitialised value. The model
 * reports undefined behaviour at the branch; ASan and UBSan cannot see it,
 * so the replay used to call it spurious. MemorySanitizer confirms it.
 */
static int read_reg(int ok, int *v) {
  if (ok) {
    *v = 7;
    return 0;
  }
  return -1;
}

int poll_status(int ok) {
  int v;
  read_reg(ok, &v); /* the error is ignored */
  if (v & 1)
    return 1;
  return 0;
}
