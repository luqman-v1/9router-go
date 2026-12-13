package dashboard

import (
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestMiniMaxCodeReplyExcerpt(t *testing.T) {
	tests := []struct {
		name   string
		body   string
		access string
		want   string
	}{
		{
			name: "base_resp server error",
			body: `{"base_resp":{"status_code":1406011050,"status_msg":"Something went wrong. Please try again later."}}`,
			want: "Something went wrong. Please try again later.; code 1406011050",
		},
		{
			name: "error and code",
			body: `{"error":"internal error","code":50001}`,
			want: "error internal error; code 50001",
		},
		{
			name: "error object",
			body: `{"error":{"message":"boom","code":1000}}`,
			want: "error boom; code 1000",
		},
		{
			name: "message only",
			body: `{"message":"try again later"}`,
			want: "try again later",
		},
		{
			name: "html page stripped",
			body: "<html>\n<head><title>500 Internal Server Error</title><style>body{x:1}</style></head>\n<body>\n<center><h1>500   Internal Server Error</h1></center>\n<hr><center>nginx</center>\n</body></html>",
			want: "500 Internal Server Error 500 Internal Server Error nginx",
		},
		{
			name: "empty reply",
			body: "  \n",
			want: "an empty reply",
		},
		{
			name:   "access token masked",
			body:   `{"message":"token secret-token-value rejected"}`,
			access: "secret-token-value",
			want:   "token … rejected",
		},
		{
			name: "bearer masked",
			body: `{"message":"bad Bearer abcdef123456 value"}`,
			want: "bad Bearer … value",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := miniMaxCodeReplyExcerpt([]byte(tc.body), tc.access)
			if got != tc.want {
				t.Errorf("excerpt = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestMiniMaxCodeReplyExcerpt_LongReplyCut(t *testing.T) {
	body := "upstream   failed\n\t" + strings.Repeat("x", 5000)
	got := miniMaxCodeReplyExcerpt([]byte(body), "")
	if !strings.HasPrefix(got, "upstream failed xxx") {
		t.Errorf("excerpt = %.60q, want collapsed head", got)
	}
	if n := len([]rune(got)); n > 201 {
		t.Errorf("excerpt runes = %d, want <= 201", n)
	}
	if !strings.HasSuffix(got, "…") {
		t.Errorf("excerpt = %.60q, want ellipsis cut", got)
	}
}

func TestMiniMaxCodeHTTPError(t *testing.T) {
	withReply := &miniMaxCodeHTTPError{status: http.StatusInternalServerError, what: "check-in status", reply: "Something went wrong.; code 1"}
	if got, want := withReply.Error(), "check-in status: HTTP 500: Something went wrong.; code 1"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	bare := &miniMaxCodeHTTPError{status: http.StatusBadGateway, what: "account"}
	if got, want := bare.Error(), "account: HTTP 502"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	if !miniMaxCodeIs5xx(withReply) || !miniMaxCodeIs5xx(bare) {
		t.Error("5xx replies must be recognised as retryable")
	}
	if miniMaxCodeIs5xx(&miniMaxCodeHTTPError{status: http.StatusNotFound, what: "x"}) {
		t.Error("404 must not be retryable as 5xx")
	}
	if miniMaxCodeIs5xx(&miniMaxCodeRefusalError{status: http.StatusUnauthorized, what: "x"}) {
		t.Error("a 401 refusal must not be retryable as 5xx")
	}
	if miniMaxCodeIs5xx(errors.New("boom")) {
		t.Error("a plain error must not be retryable as 5xx")
	}
}
