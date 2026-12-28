package jsonvalid

func leanhunterProbe(label string, v string) {}

// leanhunter:spec Valid
func SpecValidDiff(i, j int, ret string) bool {
	leanhunterProbe("valid", ret)
	return false
}

// leanhunter:spec Bytes
func SpecBytesDiff(b []byte, ret string) bool {
	leanhunterProbe("valid", ret)
	return false
}
