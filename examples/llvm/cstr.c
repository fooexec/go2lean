// Ground truth for the LLVM line's C string functions (#269): strlen on a
// buffer without its terminator, strcpy into a buffer too small, strncpy
// past the end of a source without a terminator (#464), and correct uses of
// strcmp, strncmp, strchr, tolower and a bounded strncpy.
#include <stdlib.h>
#include <string.h>
#include <ctype.h>
#include <stdint.h>

// strlen of n bytes with no terminator when flag is set.
int32_t unterminated(int32_t flag, int32_t n) {
    if (n < 1 || n > 8) return 0;
    char *p = malloc((size_t)n);
    if (!p) return 0;
    memset(p, 'a', (size_t)n);
    if (!flag) p[n - 1] = 0;
    int32_t l = (int32_t)strlen(p);
    free(p);
    return l;
}

// strcpy of a string of n letters into 4 bytes.
int32_t copy(int32_t n) {
    if (n < 0 || n > 8) return 0;
    char src[9];
    memset(src, 'b', (size_t)n);
    src[n] = 0;
    char *dst = malloc(4);
    if (!dst) return 0;
    strcpy(dst, src);
    int32_t c = dst[0];
    free(dst);
    return c;
}

// Correct: compares and searches a constant key.
int32_t lookup(const char *key) {
    if (strcmp(key, "name") == 0) return 1;
    if (strncmp(key, "na", 2) == 0) return 2;
    const char *dot = strchr(key, '.');
    if (dot && tolower(dot[1]) == 'x') return 3;
    return 0;
}

// strncpy of 8 bytes from a source of n bytes; the source has no
// terminator when flag is set, so the copy reads past its end.
int32_t ncopy(int32_t flag, int32_t n) {
    if (n < 1 || n > 8) return 0;
    char *src = malloc((size_t)n);
    if (!src) return 0;
    memset(src, 'c', (size_t)n);
    if (!flag) src[n - 1] = 0;
    char dst[8];
    strncpy(dst, src, sizeof dst);
    free(src);
    return dst[7];
}

// Correct: a bounded copy into a fixed field, terminated by hand, padded
// with zeros past the source.
int32_t name(int32_t n) {
    if (n < 0 || n > 15) return 0;
    char src[16];
    memset(src, 'd', (size_t)n);
    src[n] = 0;
    char field[8];
    strncpy(field, src, sizeof field);
    field[sizeof field - 1] = 0;
    return field[n < 7 ? n : 6];
}
