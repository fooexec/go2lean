package stdaudit

func countersignProbe(label string, v string) {}

// countersign:spec HasPrefix
func SpecHasPrefixDiff(s, t string, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec HasSuffix
func SpecHasSuffixDiff(s, t string, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec Contains
func SpecContainsDiff(s, t string, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec Index
func SpecIndexDiff(s, t string, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec LastIndex
func SpecLastIndexDiff(s, t string, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec IndexByte
func SpecIndexByteDiff(s string, c byte, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec LastIndexByte
func SpecLastIndexByteDiff(s string, c byte, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec Count
func SpecCountDiff(s, t string, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec EqualFold
func SpecEqualFoldDiff(s, t string, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec TrimSpace
func SpecTrimSpaceDiff(s string, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec TrimPrefix
func SpecTrimPrefixDiff(s, t string, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec TrimSuffix
func SpecTrimSuffixDiff(s, t string, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec Trim
func SpecTrimDiff(s, t string, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec TrimLeft
func SpecTrimLeftDiff(s, t string, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec TrimRight
func SpecTrimRightDiff(s, t string, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec ToLower
func SpecToLowerDiff(s string, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec ToUpper
func SpecToUpperDiff(s string, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec ReplaceAll
func SpecReplaceAllDiff(s, t, u string, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec Split
func SpecSplitDiff(s, t string, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec Fields
func SpecFieldsDiff(s string, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec Repeat
func SpecRepeatDiff(s string, n uint8, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec Cut
func SpecCutDiff(s, t string, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec Atoi
func SpecAtoiDiff(s string, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec Itoa
func SpecItoaDiff(n int, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec ParseInt
func SpecParseIntDiff(s string, base uint8, bits uint8, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec ParseUint
func SpecParseUintDiff(s string, base uint8, bits uint8, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec ParseBool
func SpecParseBoolDiff(s string, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec FormatInt
func SpecFormatIntDiff(n int64, base uint8, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec FormatUint
func SpecFormatUintDiff(n uint64, base uint8, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec decodeRune
func SpecDecodeRuneDiff(p []byte, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec decodeRuneInString
func SpecDecodeRuneInStringDiff(s string, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec decodeLastRuneInString
func SpecDecodeLastRuneInStringDiff(s string, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec runeCount
func SpecRuneCountDiff(p []byte, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec validString
func SpecValidStringDiff(s string, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec decode3
func SpecDecode3Diff(a, c, d byte, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec decodeHi
func SpecDecodeHiDiff(a, c, d byte, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec decodeStrHi
func SpecDecodeStrHiDiff(a, c, d byte, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec Uvarint4
func SpecUvarint4Diff(a, c, d, e byte, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec Uvarint11
func SpecUvarint11Diff(a, e byte, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec Varint3
func SpecVarint3Diff(a, c, e byte, ret string) bool {
	countersignProbe("v", ret)
	return false
}

// countersign:spec PutUvarint
func SpecPutUvarintDiff(x uint64, ret string) bool {
	countersignProbe("v", ret)
	return false
}
