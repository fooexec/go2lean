package numdiff

func countersignProbe(label string, v string) {}

// countersign:spec Any
func SpecAnyDiff(i, j int, ret string) bool {
	countersignProbe("num", ret)
	return false
}

// countersign:spec Field
func SpecFieldDiff(i, j int, ret string) bool {
	countersignProbe("num", ret)
	return false
}
