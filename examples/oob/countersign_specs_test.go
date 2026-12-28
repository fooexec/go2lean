package oob

// countersign:spec Last
// SpecLastEmpty: an empty slice yields 0.
func SpecLastEmpty(xs []int, ret int) bool {
	if len(xs) != 0 {
		return true
	}
	return ret == 0
}

// countersign:spec Last
// SpecLastIsLast: for a non-empty slice the result is its last element.
func SpecLastIsLast(xs []int, ret int) bool {
	if len(xs) == 0 {
		return true
	}
	return ret == xs[len(xs)-1]
}

// countersign:spec Clamp
// SpecClampIdempotent: clamping a clamped value changes nothing.
func SpecClampIdempotent(v, lo, hi int, ret int) bool {
	if lo > hi {
		return true
	}
	return Clamp(ret, lo, hi) == ret
}

// countersign:spec Clamp
// SpecClampIdentity: a value already inside [lo, hi] is returned unchanged.
func SpecClampIdentity(v, lo, hi int, ret int) bool {
	if lo > hi || v < lo || v > hi {
		return true
	}
	return ret == v
}
