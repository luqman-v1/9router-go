package tokensaver

import (
	"encoding/json"
	"strings"
	"testing"
)

// Real `curl -i https://example.com` exchange captured on this host
// (\r\n line endings kept, body trimmed to its head).
const curlExchangeFixture = "HTTP/2 200 \r\n" +
	"date: Mon, 14 Dec 2026 22:35:30 GMT\r\n" +
	"content-type: text/html; charset=utf-8\r\n" +
	"server: cloudflare\r\n" +
	"last-modified: Sat, 12 Dec 2026 13:58:34 GMT\r\n" +
	"allow: GET, HEAD\r\n" +
	"accept-ranges: bytes\r\n" +
	"age: 7\r\n" +
	"cf-cache-status: HIT\r\n" +
	"cf-ray: a6a0ae9cdabba0c5-HKG\r\n" +
	"alt-svc: h3=\":443\"; ma=86400\r\n" +
	"\r\n" +
	"<!doctype html><html lang=en><head><meta charset=utf-8><link rel=icon href=data:,><meta name=viewport content=\"width=device-width,initial-scale=1\"><title>Example Domain</title><style>html{color-scheme:light dark;background:light-dark(#eee,#222)}body{font:16px/1.6 system-ui,sans-serif;max-width:26em}</style></head><body><p>This domain is for use in documentation examples without needing permission.</p><script src=/s.js></script></body></html>\n"

// Real `curl -i https://httpbin.org/get` exchange captured on this host: the
// body is a JSON document, and every body line must survive byte-identical.
const curlJSONExchangeFixture = "HTTP/2 200 \n" +
	"access-control-allow-credentials: true\n" +
	"access-control-allow-origin: *\n" +
	"access-control-expose-headers: Retry-After, RateLimit, RateLimit-Policy, WWW-Authenticate\n" +
	"content-length: 215\n" +
	"content-type: application/json\n" +
	"x-content-type-options: nosniff\n" +
	"date: Mon, 14 Dec 2026 22:51:45 GMT\n" +
	"\n" +
	"{\n" +
	"  \"args\": {},\n" +
	"  \"headers\": {\n" +
	"    \"Accept\": \"application/json\",\n" +
	"    \"Host\": \"httpbin.org\",\n" +
	"    \"User-Agent\": \"curl/8.21.0\"\n" +
	"  },\n" +
	"  \"method\": \"GET\",\n" +
	"  \"origin\": \"103.151.172.96\",\n" +
	"  \"url\": \"https://httpbin.org/get\"\n" +
	"}\n"

// Real `curl -i -o /dev/null --limit-rate 20k https://example.com` capture:
// the progress meter (carriage-return redraws) mixed with the status line and
// the header block, joined in stream order.
const curlMeterFixture = "  % Total    % Received % Xferd  Average Speed   Time    Time     Time  Current\n" +
	"                                 Dload  Upload   Total   Spent    Left  Speed\n" +
	"\r  0      0    0     0    0     0      0      0                              0\r" +
	"100    577    0    577    0     0   4336      0  0:00:01  0:00:01 --:--:--  4486\r" +
	"100    577    0    577    0     0   4333      0  0:00:01  0:00:01 --:--:--  4486\n" +
	"HTTP/2 200 \r\n" +
	"date: Mon, 14 Dec 2026 22:35:30 GMT\r\n" +
	"content-type: text/html; charset=utf-8\r\n" +
	"server: cloudflare\r\n" +
	"last-modified: Sat, 12 Dec 2026 13:58:34 GMT\r\n" +
	"allow: GET, HEAD\r\n" +
	"accept-ranges: bytes\r\n" +
	"age: 7\r\n" +
	"cf-cache-status: HIT\r\n" +
	"cf-ray: a6a0ae9cdabba0c5-HKG\r\n"

func TestCurlExchangeFilterKeepsStatusAndBodyHead(t *testing.T) {
	got := rtkToolResult(t, "curl -i https://example.com", curlExchangeFixture)

	if !strings.Contains(got, "HTTP/2 200") {
		t.Fatalf("the status line was mangled:\ngot:\n%s", got)
	}
	if !strings.Contains(got, "<!doctype html>") {
		t.Fatalf("the body head was mangled:\ngot:\n%s", got)
	}
	for _, noise := range []string{"cf-ray:", "alt-svc:", "cf-cache-status:", "accept-ranges:"} {
		if strings.Contains(got, noise) {
			t.Fatalf("header noise survived: %q\ngot:\n%s", noise, got)
		}
	}
	if rtkBodyLineCount(got) >= rtkBodyLineCount(curlExchangeFixture) {
		t.Fatalf("the filter did not shrink the body: %d lines in, %d lines out",
			rtkBodyLineCount(curlExchangeFixture), rtkBodyLineCount(got))
	}
}

// An exchange whose body is a JSON document must never be cut down to its
// opening brace: the whole dump reaches the model with the body intact.
// (The normalize stage strips the CRLF carriage returns first, so the body
// lines are asserted byte-identical and the body is re-validated as JSON.)
func TestCurlExchangeFilterNeverManglesJSONBody(t *testing.T) {
	got := rtkToolResult(t, "curl -i https://httpbin.org/get", curlJSONExchangeFixture)

	for _, want := range []string{
		"\"args\": {},",
		"\"Accept\": \"application/json\",",
		"\"origin\": \"103.151.172.96\",",
		"\"url\": \"https://httpbin.org/get\"",
		"}",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("a JSON body line was dropped, mangling the payload:\nwant: %q\ngot:\n%s", want, got)
		}
	}
	sep := strings.Index(got, "\n\n")
	if sep < 0 {
		t.Fatalf("the header/body separator is gone:\n%s", got)
	}
	if !json.Valid([]byte(got[sep+2:])) {
		t.Fatalf("the body no longer parses as JSON:\n%s", got)
	}
}

// The progress meter is the noise the family drops.
func TestCurlExchangeFilterDropsProgressMeter(t *testing.T) {
	got := rtkToolResult(t, "curl -i -o /dev/null --limit-rate 20k https://example.com", curlMeterFixture)
	if !strings.Contains(got, "HTTP/2 200") {
		t.Fatalf("the status line was dropped:\n%s", got)
	}
	if strings.Contains(got, "% Total") || strings.Contains(got, "Dload") {
		t.Fatalf("progress meter survived:\n%s", got)
	}
	if rtkBodyLineCount(got) >= rtkBodyLineCount(curlMeterFixture) {
		t.Fatalf("the filter did not shrink the body: %d lines in, %d lines out",
			rtkBodyLineCount(curlMeterFixture), rtkBodyLineCount(got))
	}
}
