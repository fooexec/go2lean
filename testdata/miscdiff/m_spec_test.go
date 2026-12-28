package miscdiff

func leanhunterProbe(label string, v string) {}

// leanhunter:spec Kind
func SpecKindDiff(i int, ret string) bool {
	leanhunterProbe("misc", ret)
	return false
}

// leanhunter:spec KindAny
func SpecKindAnyDiff(v any, ret string) bool {
	leanhunterProbe("misc", ret)
	return false
}

// leanhunter:spec UTF16
func SpecUTF16Diff(r1, r2 int32, s string, ret string) bool {
	leanhunterProbe("misc", ret)
	return false
}
