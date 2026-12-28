package jsondiff

func countersignProbe(label string, v string) {}

// countersign:spec Encode
func SpecEncodeDiff(d Doc, ret string) bool {
	countersignProbe("enc", ret)
	return false
}

// countersign:spec Decode
func SpecDecodeDiff(s string, ret string) bool {
	countersignProbe("dec", ret)
	return false
}

// countersign:spec DecodeLoose
func SpecDecodeLooseDiff(s string, ret string) bool {
	countersignProbe("dec", ret)
	return false
}

// countersign:spec EncodeRaw
func SpecEncodeRawDiff(r []byte, ret string) bool {
	countersignProbe("enc", ret)
	return false
}

// countersign:spec DecodeSchema
func SpecDecodeSchemaDiff(s string, ret string) bool {
	countersignProbe("schema", ret)
	return false
}

// countersign:spec DecodeCitations
func SpecDecodeCitationsDiff(s string, ret string) bool {
	countersignProbe("citations", ret)
	return false
}

// countersign:spec Encode64
func SpecEncode64Diff(s string, ret string) bool {
	countersignProbe("enc64", ret)
	return false
}

// countersign:spec DecodeURL64
func SpecDecodeURL64Diff(s string, ret string) bool {
	countersignProbe("url64", ret)
	return false
}

// countersign:spec Decode64
func SpecDecode64Diff(s string, ret string) bool {
	countersignProbe("b64", ret)
	return false
}

// countersign:spec EncodeStream
func SpecEncodeStreamDiff(s string, d Doc, ret string) bool {
	countersignProbe("enc", ret)
	return false
}

// countersign:spec ParseFloat
func SpecParseFloatDiff(a int16, b uint16, k uint8, ret string) bool {
	countersignProbe("f", ret)
	return false
}
