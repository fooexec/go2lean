package numdiff

func leanhunterProbe(label string, v string) {}

// leanhunter:spec Any
func SpecAnyDiff(i, j int, ret string) bool {
	leanhunterProbe("num", ret)
	return false
}

// leanhunter:spec Field
func SpecFieldDiff(i, j int, ret string) bool {
	leanhunterProbe("num", ret)
	return false
}
