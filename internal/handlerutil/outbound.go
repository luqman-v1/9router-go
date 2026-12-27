package handlerutil

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"regexp"
)

// outboundURLPattern accepts an absolute http(s) URL with a host and no
// whitespace or control characters.
var outboundURLPattern = regexp.MustCompile(`^https?://[^\s/?#]+[^\s]*$`)

// NewOutboundRequest validates rawURL and builds the request from the checked
// value, so every upstream dial shares one outbound-URL check.
func NewOutboundRequest(ctx context.Context, method, rawURL string, body io.Reader) (*http.Request, error) {
	if !outboundURLPattern.MatchString(rawURL) {
		return nil, fmt.Errorf("outbound URL rejected: %q", rawURL)
	}
	return http.NewRequestWithContext(ctx, method, rawURL, body)
}
