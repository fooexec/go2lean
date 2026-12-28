package jsondiff

func leanhunterProbe(label string, v string) {}

// leanhunter:spec Encode
func SpecEncodeDiff(d Doc, ret string) bool {
	leanhunterProbe("enc", ret)
	return false
}

// leanhunter:spec Decode
func SpecDecodeDiff(s string, ret string) bool {
	leanhunterProbe("dec", ret)
	return false
}

// leanhunter:spec DecodeLoose
func SpecDecodeLooseDiff(s string, ret string) bool {
	leanhunterProbe("dec", ret)
	return false
}

// leanhunter:spec EncodeRaw
func SpecEncodeRawDiff(r []byte, ret string) bool {
	leanhunterProbe("enc", ret)
	return false
}

// leanhunter:spec DecodeSchema
func SpecDecodeSchemaDiff(s string, ret string) bool {
	leanhunterProbe("schema", ret)
	return false
}

// leanhunter:spec DecodeCitations
func SpecDecodeCitationsDiff(s string, ret string) bool {
	leanhunterProbe("citations", ret)
	return false
}

// leanhunter:spec Encode64
func SpecEncode64Diff(s string, ret string) bool {
	leanhunterProbe("enc64", ret)
	return false
}

// leanhunter:spec DecodeURL64
func SpecDecodeURL64Diff(s string, ret string) bool {
	leanhunterProbe("url64", ret)
	return false
}

// leanhunter:spec Decode64
func SpecDecode64Diff(s string, ret string) bool {
	leanhunterProbe("b64", ret)
	return false
}

// leanhunter:spec EncodeStream
func SpecEncodeStreamDiff(s string, d Doc, ret string) bool {
	leanhunterProbe("enc", ret)
	return false
}

// leanhunter:spec ParseFloat
func SpecParseFloatDiff(a int16, b uint16, k uint8, ret string) bool {
	leanhunterProbe("f", ret)
	return false
}
