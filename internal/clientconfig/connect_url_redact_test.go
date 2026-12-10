package clientconfig

import (
	"errors"
	"strings"
	"testing"
)

func TestValidateConnectURL_SchemeHintRedactsPassword(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{name: "custom userinfo before scheme sep", raw: "admin:supersecret@host://api"},
		{name: "http prefix in userinfo", raw: "http:supersecret@host://api"},
		{name: "https prefix in userinfo", raw: "https:supersecret@host://api"},
		{name: "empty user with colon password", raw: ":supersecret@host://api"},
	}

	opts := ConnectURLOptions{AssertPublic: noNetwork(t)}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ValidateConnectURL(tc.raw, opts)
			if !errors.Is(err, ErrUnsupportedScheme) {
				t.Fatalf("ValidateConnectURL(%q) err = %v, want errors.Is(ErrUnsupportedScheme)", tc.raw, err)
			}
			if strings.Contains(err.Error(), "supersecret") {
				t.Fatalf("ValidateConnectURL(%q) err leaked password: %q", tc.raw, err.Error())
			}
		})
	}
}

func TestSchemeHint_StopsAtColon(t *testing.T) {
	cases := []struct {
		prefix string
		want   string
	}{
		{prefix: "admin:supersecret@host", want: "admin"},
		{prefix: ":supersecret@host", want: ""},
		{prefix: "ftp", want: "ftp"},
	}
	for _, tc := range cases {
		if got := schemeHint(tc.prefix); got != tc.want {
			t.Errorf("schemeHint(%q) = %q, want %q", tc.prefix, got, tc.want)
		}
	}
}
