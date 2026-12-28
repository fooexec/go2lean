package stdaudit

func leanhunterProbe(label string, v string) {}

// leanhunter:spec HasPrefix
func SpecHasPrefixDiff(s, t string, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec HasSuffix
func SpecHasSuffixDiff(s, t string, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec Contains
func SpecContainsDiff(s, t string, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec Index
func SpecIndexDiff(s, t string, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec LastIndex
func SpecLastIndexDiff(s, t string, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec IndexByte
func SpecIndexByteDiff(s string, c byte, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec LastIndexByte
func SpecLastIndexByteDiff(s string, c byte, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec Count
func SpecCountDiff(s, t string, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec EqualFold
func SpecEqualFoldDiff(s, t string, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec TrimSpace
func SpecTrimSpaceDiff(s string, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec TrimPrefix
func SpecTrimPrefixDiff(s, t string, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec TrimSuffix
func SpecTrimSuffixDiff(s, t string, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec Trim
func SpecTrimDiff(s, t string, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec TrimLeft
func SpecTrimLeftDiff(s, t string, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec TrimRight
func SpecTrimRightDiff(s, t string, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec ToLower
func SpecToLowerDiff(s string, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec ToUpper
func SpecToUpperDiff(s string, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec ReplaceAll
func SpecReplaceAllDiff(s, t, u string, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec Split
func SpecSplitDiff(s, t string, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec Fields
func SpecFieldsDiff(s string, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec Repeat
func SpecRepeatDiff(s string, n uint8, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec Cut
func SpecCutDiff(s, t string, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec Atoi
func SpecAtoiDiff(s string, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec Itoa
func SpecItoaDiff(n int, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec ParseInt
func SpecParseIntDiff(s string, base uint8, bits uint8, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec ParseUint
func SpecParseUintDiff(s string, base uint8, bits uint8, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec ParseBool
func SpecParseBoolDiff(s string, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec FormatInt
func SpecFormatIntDiff(n int64, base uint8, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec FormatUint
func SpecFormatUintDiff(n uint64, base uint8, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec decodeRune
func SpecDecodeRuneDiff(p []byte, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec decodeRuneInString
func SpecDecodeRuneInStringDiff(s string, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec decodeLastRuneInString
func SpecDecodeLastRuneInStringDiff(s string, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec runeCount
func SpecRuneCountDiff(p []byte, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec validString
func SpecValidStringDiff(s string, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec decode3
func SpecDecode3Diff(a, c, d byte, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec decodeHi
func SpecDecodeHiDiff(a, c, d byte, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec decodeStrHi
func SpecDecodeStrHiDiff(a, c, d byte, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec Uvarint4
func SpecUvarint4Diff(a, c, d, e byte, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec Uvarint11
func SpecUvarint11Diff(a, e byte, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec Varint3
func SpecVarint3Diff(a, c, e byte, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}

// leanhunter:spec PutUvarint
func SpecPutUvarintDiff(x uint64, ret string) bool {
	leanhunterProbe("v", ret)
	return false
}
