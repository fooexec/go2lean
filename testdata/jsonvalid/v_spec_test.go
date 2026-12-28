package jsonvalid

func countersignProbe(label string, v string) {}

// countersign:spec Valid
func SpecValidDiff(i, j int, ret string) bool {
	countersignProbe("valid", ret)
	return false
}

// countersign:spec Bytes
func SpecBytesDiff(b []byte, ret string) bool {
	countersignProbe("valid", ret)
	return false
}
