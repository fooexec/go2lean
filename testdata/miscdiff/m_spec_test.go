package miscdiff

func countersignProbe(label string, v string) {}

// countersign:spec Kind
func SpecKindDiff(i int, ret string) bool {
	countersignProbe("misc", ret)
	return false
}

// countersign:spec KindAny
func SpecKindAnyDiff(v any, ret string) bool {
	countersignProbe("misc", ret)
	return false
}

// countersign:spec UTF16
func SpecUTF16Diff(r1, r2 int32, s string, ret string) bool {
	countersignProbe("misc", ret)
	return false
}
