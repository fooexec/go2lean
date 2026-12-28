// Package httpmodel is the model of net/http.NewRequest and
// NewRequestWithContext (#256): the frontend type-checks this file into
// the program it translates and makes calls of those two functions call
// NewRequest and NewRequestWithContext here. It builds the real
// *http.Request (so a caller's own reads of Method, URL, Header, Body and
// Host, as the backoffs and go-retryablehttp read them, see the struct Go
// builds), with net/url's own model of Parse for the URL and the same
// method validation Go documents (RFC 2616 token characters). The
// request's Context is not modelled (an unexported field no other package
// can set): it reads as context.Background(), as a request given a nil
// context would, and ContentLength and GetBody are not set from the
// body's type, as NewRequestWithContext sets them for a *bytes.Buffer,
// *bytes.Reader or *strings.Reader. It is not used by countersign itself.
package httpmodel

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// NewRequest stands for net/http.NewRequest.
func NewRequest(method, rawURL string, body io.Reader) (*http.Request, error) {
	return NewRequestWithContext(context.Background(), method, rawURL, body)
}

// NewRequestWithContext stands for net/http.NewRequestWithContext.
func NewRequestWithContext(ctx context.Context, method, rawURL string, body io.Reader) (*http.Request, error) {
	if method == "" {
		// Go documents "" as meaning "GET" for Request.Method.
		method = "GET"
	}
	if !validMethod(method) {
		return nil, fmt.Errorf("net/http: invalid method %q", method)
	}
	if ctx == nil {
		return nil, fmt.Errorf("net/http: nil Context")
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	// The host's colon:port should be normalized (Issue 14836): on u too,
	// as NewRequestWithContext leaves it, not just on the copy in Host.
	u.Host = removeEmptyPort(u.Host)
	var rc io.ReadCloser
	if v, ok := body.(io.ReadCloser); ok {
		rc = v
	} else if body != nil {
		rc = io.NopCloser(body)
	}
	return &http.Request{
		Method:     method,
		URL:        u,
		Proto:      "HTTP/1.1",
		ProtoMajor: 1,
		ProtoMinor: 1,
		Header:     make(http.Header),
		Body:       rc,
		Host:       u.Host,
	}, nil
}

// removeEmptyPort strips the empty port in "host:" to "host", as
// NewRequestWithContext does (RFC 3986 Section 6.2.3).
func removeEmptyPort(host string) string {
	if strings.LastIndex(host, ":") > strings.LastIndex(host, "]") {
		return strings.TrimSuffix(host, ":")
	}
	return host
}

// validMethod is Go's isToken: every byte of method is an RFC 2616 token
// character (net/http's own check calls httpguts.ValidHeaderFieldName,
// over the same fixed table).
func validMethod(method string) bool {
	if method == "" {
		return false
	}
	for i := 0; i < len(method); i++ {
		if !isTokenByte(method[i]) {
			return false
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
