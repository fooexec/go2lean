package convdiff

func countersignProbe(label string, v string) {}

// countersign:spec Int
func SpecIntDiff(i int, ret string) bool {
	countersignProbe("conv", ret)
	return false
}

// countersign:spec Uint
func SpecUintDiff(i int, ret string) bool {
	countersignProbe("conv", ret)
	return false
}

// countersign:spec Bool
func SpecBoolDiff(i int, ret string) bool {
	countersignProbe("conv", ret)
	return false
}

// countersign:spec Format
func SpecFormatDiff(n int64, ret string) bool {
	countersignProbe("conv", ret)
	return false
}

// countersign:spec Round
func SpecRoundDiff(n int64, base int, ret string) bool {
	countersignProbe("conv", ret)
	return false
}
