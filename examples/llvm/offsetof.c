// Ground truth for a constant getelementptr on a null pointer base
// (#350): FRR's LSA/TLV parsers address a wire field's byte position this
// way. stddef.h's own offsetof is evaluated by Clang's frontend before it
// reaches LLVM IR, so this uses the "poor man's" &((T*)0)->field form a
// hand-written offsetof macro compiles to: ptrtoint(gep(null, idxs)), and
// a sum of two for a nested field.
#include <stddef.h>
#include <stdint.h>

#define SPEC __attribute__((annotate("countersign:spec")))
#define MY_OFFSETOF(type, field) ((size_t)&(((type *)0)->field))

struct hdr {
    uint8_t flags;
    uint32_t len;
};

struct inner {
    uint8_t x;
    uint16_t y;
};

struct outer {
    uint32_t pad;
    struct inner part;
};

static uint16_t read_u16_le(const uint8_t *p) { return (uint16_t)p[0] | (uint16_t)p[1] << 8; }
static uint32_t read_u32_le(const uint8_t *p) {
    return (uint32_t)p[0] | (uint32_t)p[1] << 8 | (uint32_t)p[2] << 16 | (uint32_t)p[3] << 24;
}

// offsetof(struct hdr, len): ptrtoint(gep(null, hdr, 1)). No length check
// of its own (the caller's job): confirmed, a real over-read when buf is
// shorter than sizeof(struct hdr).
uint32_t hdr_len(const uint8_t *buf) { return read_u32_le(buf + MY_OFFSETOF(struct hdr, len)); }

// offsetof(struct outer, part) + offsetof(struct inner, y): a sum of two,
// combined as plain integer arithmetic before the one pointer add (the
// shape that reaches the model as a constant ptrtoint(gep(null, ...))
// added to another, rather than two sequential pointer GEPs).
uint16_t outer_y(const uint8_t *buf) {
    size_t off = MY_OFFSETOF(struct outer, part) + MY_OFFSETOF(struct inner, y);
    return read_u16_le(buf + off);
}

// Must hold: offsetof folds to the same byte position as the hand-picked
// literal it names, once the buffer is long enough.
SPEC int32_t spec_hdr_len_matches(const uint8_t *buf, size_t len) {
    if (len < sizeof(struct hdr)) return 1;
    return hdr_len(buf) == read_u32_le(buf + 4);
}

SPEC int32_t spec_outer_y_matches(const uint8_t *buf, size_t len) {
    if (len < sizeof(struct outer)) return 1;
    return outer_y(buf) == read_u16_le(buf + 6);
}
