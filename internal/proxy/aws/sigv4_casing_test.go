package aws

import (
	"strings"
	"testing"
)

func TestSignRequestAt_MixedCaseCallerHeadersNormalized(t *testing.T) {
	ts := pinnedSigningTime(t)

	baselineOpts := bedrockSignOptions()
	baselineOpts.Credentials.SessionToken = "tok-fresh-secret"
	baseline, err := SignRequestAt(baselineOpts, ts)
	if err != nil {
		t.Fatalf("baseline SignRequestAt() error = %v", err)
	}

	opts := bedrockSignOptions()
	opts.Credentials.SessionToken = "tok-fresh-secret"
	opts.Headers = map[string]string{
		"Content-Type":         "application/json",
		"Host":                 "wrong.example",
		"X-Amz-Date":           "19990101T000000Z",
		"X-Amz-Security-Token": "stale-token",
		"Authorization":        "stale-auth",
		"authorization":        "stale-lower-auth",
	}

	got, err := SignRequestAt(opts, ts)
	if err != nil {
		t.Fatalf("SignRequestAt() error = %v", err)
	}

	wantSignedHeaders := "SignedHeaders=content-type;host;x-amz-date;x-amz-security-token"
	if !strings.Contains(got[authorizationHeader], wantSignedHeaders) {
		t.Fatalf("Authorization = %q, want %q without duplicate header names", got[authorizationHeader], wantSignedHeaders)
	}
	if got[authorizationHeader] != baseline[authorizationHeader] {
		t.Fatalf("Authorization =\n  %q\nwant baseline\n  %q", got[authorizationHeader], baseline[authorizationHeader])
	}

	counts := map[string]int{}
	for name := range got {
		counts[strings.ToLower(name)]++
	}
	for lower, n := range counts {
		if n != 1 {
			t.Errorf("returned headers contain %d casing variants for %q: %v", n, lower, got)
		}
	}
}

func TestCanonicalHeaders_DeduplicatesMixedCaseNames(t *testing.T) {
	canonical, signed := canonicalHeaders(map[string]string{
		"X-Custom":     "first",
		"x-custom":     "second",
		"Content-Type": "application/json",
	})

	if signed != "content-type;x-custom" {
		t.Fatalf("signed = %q, want %q", signed, "content-type;x-custom")
	}
	wantCanonical := "content-type:application/json\nx-custom:first,second\n"
	if canonical != wantCanonical {
		t.Fatalf("canonical =\n%q\nwant\n%q", canonical, wantCanonical)
	}
}

func TestRedactSignedHeaders_CaseInsensitive(t *testing.T) {
	headers := map[string]string{
		"authorization":        "AWS4-HMAC-SHA256 Credential=AKID/20250101/us-east-1/bedrock/aws4_request, SignedHeaders=host, Signature=deadbeef",
		"X-Amz-Security-Token": "secret-session-token-1",
		"X-AMZ-SECURITY-TOKEN": "secret-session-token-2",
		"Content-Type":         "application/json",
	}

	redacted := RedactSignedHeaders(headers)

	if strings.Contains(redacted["authorization"], "deadbeef") || !strings.Contains(redacted["authorization"], "Signature=<redacted>") {
		t.Errorf("lowercase authorization signature was not redacted: %q", redacted["authorization"])
	}
	if redacted["X-Amz-Security-Token"] != "<redacted>" {
		t.Errorf("X-Amz-Security-Token = %q, want <redacted>", redacted["X-Amz-Security-Token"])
	}
	if redacted["X-AMZ-SECURITY-TOKEN"] != "<redacted>" {
		t.Errorf("X-AMZ-SECURITY-TOKEN = %q, want <redacted>", redacted["X-AMZ-SECURITY-TOKEN"])
	}
	if redacted["Content-Type"] != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", redacted["Content-Type"])
	}
	if headers["X-Amz-Security-Token"] != "secret-session-token-1" {
		t.Errorf("RedactSignedHeaders mutated caller map")
	}
}
