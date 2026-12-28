package urldiff

func leanhunterProbe(label string, v string) {}

// leanhunter:spec Parts
func SpecPartsDiff(i int, ret string) bool {
	leanhunterProbe("url", ret)
	return false
}

// leanhunter:spec Raw
func SpecRawDiff(s string, ret string) bool {
	leanhunterProbe("url", ret)
	return false
}

// leanhunter:spec Provider
func SpecProviderDiff(i int, ret string) bool {
	leanhunterProbe("url", ret)
	return false
}
