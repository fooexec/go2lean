package convdiff

func leanhunterProbe(label string, v string) {}

// leanhunter:spec Int
func SpecIntDiff(i int, ret string) bool {
	leanhunterProbe("conv", ret)
	return false
}

// leanhunter:spec Uint
func SpecUintDiff(i int, ret string) bool {
	leanhunterProbe("conv", ret)
	return false
}

// leanhunter:spec Bool
func SpecBoolDiff(i int, ret string) bool {
	leanhunterProbe("conv", ret)
	return false
}

// leanhunter:spec Format
func SpecFormatDiff(n int64, ret string) bool {
	leanhunterProbe("conv", ret)
	return false
}

// leanhunter:spec Round
func SpecRoundDiff(n int64, base int, ret string) bool {
	leanhunterProbe("conv", ret)
	return false
}
