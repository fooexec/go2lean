package semantics

import (
	"context"
	"io"
	"net/http"
	"strings"
)

// countersign's own tests of package httpmodel: net/http.NewRequest and
// NewRequestWithContext build a real *http.Request, as go-retryablehttp,
// backoff and retry-go rely on when they build the request they resend
// (#256).

// An empty method means GET, and the usual fields read back.
func testHTTPNewRequestDefaultsToGET() bool {
	req, err := http.NewRequest("", "http://example.com/path?q=1", nil)
	return err == nil && req.Method == "GET" && req.URL.Path == "/path" &&
		req.URL.RawQuery == "q=1" && req.Host == "example.com" && req.Header != nil && req.Body == nil
}

// A method outside RFC 2616's token characters (the space and colon the
// search itself found before #256's fix) is rejected, not accepted with
// a method field the program never passed.
func testHTTPNewRequestRejectsBadMethod() bool {
	_, err1 := http.NewRequestWithContext(context.Background(), "BAD METHOD", "http://x", nil)
	_, err2 := http.NewRequestWithContext(context.Background(), "GET", "http://x", nil)
	return err1 != nil && err2 == nil
}

// A body that is also an io.ReadCloser is kept as is (not wrapped);
// another io.Reader is wrapped to be one, so Body is never nil.
func testHTTPNewRequestBody() bool {
	rc := io.NopCloser(strings.NewReader("hi"))
	req1, err1 := http.NewRequest("POST", "http://example.com", rc)
	req2, err2 := http.NewRequest("POST", "http://example.com", strings.NewReader("bye"))
	return err1 == nil && req1.Body == rc && err2 == nil && req2.Body != nil
}

// An invalid URL fails before the method is even checked for one that
// would also be bad (Go parses the URL and returns its own error).
func testHTTPNewRequestBadURL() bool {
	_, err := http.NewRequestWithContext(context.Background(), "GET", "://bad", nil)
	return err != nil
}
