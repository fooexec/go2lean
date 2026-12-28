package urldiff

func countersignProbe(label string, v string) {}

// countersign:spec Parts
func SpecPartsDiff(i int, ret string) bool {
	countersignProbe("url", ret)
	return false
}

// countersign:spec Raw
func SpecRawDiff(s string, ret string) bool {
	countersignProbe("url", ret)
	return false
}

// countersign:spec Provider
func SpecProviderDiff(i int, ret string) bool {
	countersignProbe("url", ret)
	return false
}
