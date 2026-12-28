package stringcmpdiff

func countersignProbe(label string, v string) {}

// countersign:spec Compare
func SpecCompareDiff(s, t string, ret string) bool {
	countersignProbe("v", ret)
	return false
}
