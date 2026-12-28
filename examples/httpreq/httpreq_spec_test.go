package httpreq

import "io"

// countersign:spec Build
// SpecBuildMethodDefaultsToGET: an empty method means GET (Go documents
// "" as meaning "GET"), when the URL itself parses - Build can also fail
// on the URL, independent of the method.
func SpecBuildMethodDefaultsToGET(method, rawURL string, body io.Reader, ret string, err error) bool {
	if method == "" && err == nil {
		return ret == "GET"
	}
	return true
}

// countersign:spec Build
// SpecBuildRejectsNonTokenMethod: a method holding a byte outside RFC
// 2616's token characters (the space and colon the search itself found,
// #256) is never accepted.
func SpecBuildRejectsNonTokenMethod(method, rawURL string, body io.Reader, ret string, err error) bool {
	for i := 0; i < len(method); i++ {
		if !isTokenByte(method[i]) {
			return err != nil
		}
	}
	return true
}

func isTokenByte(b byte) bool {
	switch {
	case 'A' <= b && b <= 'Z', 'a' <= b && b <= 'z', '0' <= b && b <= '9':
		return true
	}
	switch b {
	case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
		return true
	}
	return false
}
