// Package httpreq is a ground-truth package for net/http.NewRequestWithContext
// (#256): go-retryablehttp, cenkalti/backoff and avast/retry-go build the
// request they resend with it. Unmodelled, the frontend picked results Go
// never returns (even a nil *Request on success), and a later field read
// panicked: a spurious verdict, not a real one.
package httpreq

import (
	"context"
	"io"
	"net/http"
)

// Build is a retry client's own request construction: NewRequestWithContext,
// then the method a caller reads back before resending the request.
func Build(method, rawURL string, body io.Reader) (string, error) {
	req, err := http.NewRequestWithContext(context.Background(), method, rawURL, body)
	if err != nil {
		return "", err
	}
	return req.Method, nil
}
